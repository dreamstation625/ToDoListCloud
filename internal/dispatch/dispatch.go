// Package dispatch 把到期的提醒作业投递到各个通知渠道。
//
// 分工：reminder 包决定「什么时候该响」，notify 包决定「怎么发出去」，
// 本包决定「什么时候去发、发之前再核对什么、失败之后怎么收尾」。
//
// 三个包都不互相依赖具体实现：本包只依赖它们的接口，因此可以完全
// 用假实现测出「发送前二次核对」「停机补发」「退避上限」这些行为，
// 不需要真起数据库或真发 HTTP。
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/notify"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
)

// JobStore 是调度器需要的作业存储能力。
//
// 只列它真正用到的方法，而不是照抄 reminder.Store 的全部：接口窄，
// 测试里的假实现才能短。
type JobStore interface {
	// Claim 取走一批到期作业并标成 sending。
	Claim(limit int) ([]reminder.DueJob, error)
	// MarkSent 标成已发送。
	MarkSent(id, response string) error
	// MarkFailed 记录失败并按退避安排重试。
	MarkFailed(id string, attempts int, reason, response string, retryable bool) error
}

// ResourceLoader 按资源类型与编号取当前的排期与状态。
//
// 调度器要用它在发送前二次核对。返回 false 表示资源已不存在
// （被删了），此时作业应当作废而不是发送。
type ResourceLoader interface {
	LoadResource(t reminder.ResourceType, id string) (reminder.Resource, bool, error)
}

// RuleLoader 按编号取当前的规则。
type RuleLoader interface {
	LoadRule(id string) (reminder.Rule, bool, error)
}

// Options 是调度器的依赖。
type Options struct {
	Jobs      JobStore
	Rules     RuleLoader
	Resources ResourceLoader
	Registry  *notify.Registry
	Log       *slog.Logger
	// PublicURL 用于生成通知里的跳转链接。
	PublicURL string
	// Limit 是每轮取走的作业上限。
	Limit int
}

// Dispatcher 是投递循环。
type Dispatcher struct {
	opt Options

	// 串行化每一轮，避免上一轮没跑完就叠下一轮。
	//
	// 不靠「设一个 running 标志位再跳过」：那会让本轮被静默丢弃，
	// 而作业还在队列里，下一轮本来也会取到，只是这一次的延迟不可预期。
	// 用互斥锁让第二轮等第一轮结束，行为更可预测。
	mu sync.Mutex
}

// New 构造调度器。
func New(opt Options) *Dispatcher {
	if opt.Limit <= 0 {
		opt.Limit = 50
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	return &Dispatcher{opt: opt}
}

// maxLate 是一条普通提醒「还值得发」的最大滞后。
//
// 超过它的提醒直接作废而不是补发。理由：
//
//   - 手机没网两小时，然后收到「会议 15 分钟后开始」——会议已经开完了，
//     这条通知只有负面作用。
//   - 停机一晚后恢复，如果补发全部历史提醒，用户会被几十条昨天的
//     提醒淹没，而其中大部分已经失去意义。
//
// 6 小时：覆盖「夜里停了、早上起来恢复」这个最常见的场景，
// 同时排除「跨天补发」这种明显无意义的补发。
const maxLate = 6 * time.Hour

// Run 启动投递循环，直到 ctx 结束。
//
// 启动时先补发一次：停机期间到期的作业不能直接跳过——「昨晚关机，
// 今早开机才收到昨天下午的提醒」比「永远收不到」好得多，只要它
// 还在 maxLate 之内。
func (d *Dispatcher) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}

	// 等一秒再开始，让 HTTP 先起来。补发可能要发几十条外部请求，
	// 没必要让页面在这些请求跑完前一直等不到响应。
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Second):
	}

	d.Tick(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			d.opt.Log.Info("提醒投递循环已停止")
			return
		case <-ticker.C:
			d.Tick(ctx)
		}
	}
}

// Tick 跑一轮投递。导出是为了让测试与验收脚本能主动推一轮。
func (d *Dispatcher) Tick(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()

	jobs, err := d.opt.Jobs.Claim(d.opt.Limit)
	if err != nil {
		d.opt.Log.Warn("取到期提醒作业失败", "error", err)
		return
	}
	if len(jobs) == 0 {
		return
	}

	var sent, skipped, failed int
	for _, job := range jobs {
		if ctx.Err() != nil {
			// 进程要关了。剩下的作业留在 sending 状态，5 分钟后由
			// Claim 的超时回收重新捡起来。
			break
		}
		switch d.deliver(ctx, job) {
		case outcomeSent:
			sent++
		case outcomeSkipped:
			skipped++
		case outcomeFailed:
			failed++
		}
	}

	d.opt.Log.Info("提醒投递完成",
		"claimed", len(jobs), "sent", sent, "skipped", skipped, "failed", failed)
}

// outcome 是单条作业的处理结果。
type outcome int

const (
	outcomeSent outcome = iota
	outcomeSkipped
	outcomeFailed
)

// deliver 投递一条作业。
func (d *Dispatcher) deliver(ctx context.Context, job reminder.DueJob) outcome {
	// 发送前二次核对。这一步不能省：
	//
	// Claim 只保证「这是一条到期的作业」，不保证它现在仍然有意义。
	// 作业入队到真正发送之间可能隔了几小时（停机、拥塞），期间任务
	// 可能被完成、被删、被改期，规则可能被停用。
	//
	// 不核对的后果都很具体：任务已经标完成，十分钟后又收到「即将到期」；
	// 任务被删了，收到一条点开是 404 的通知。
	reason, ok := d.recheck(job)
	if !ok {
		// 用不可重试的失败把它推进终态，原因写清楚。
		//
		// 不直接静默丢弃：界面上「这条提醒为什么没发」需要可查。
		if err := d.opt.Jobs.MarkFailed(job.ID, job.Attempts, reason, "", false); err != nil {
			d.opt.Log.Warn("作废提醒作业失败", "job", job.ID, "error", err)
			return outcomeFailed
		}
		return outcomeSkipped
	}

	msg := d.messageFor(job)
	// 把作业编号放进 context，站内通知与推送去重都要用它。
	cctx := notify.WithJobID(ctx, job.ID)

	res, err := d.opt.Registry.Send(cctx, notify.Channel(job.Channel), msg)
	if err != nil {
		// 渠道未配置这类情况：不重试，但原因要留下。
		if errors.Is(err, notify.ErrNotConfigured) {
			_ = d.opt.Jobs.MarkFailed(job.ID, job.Attempts, res.Detail, "", false)
			return outcomeFailed
		}
		// 其它内部错误（读库失败等）按可重试处理。
		_ = d.opt.Jobs.MarkFailed(job.ID, job.Attempts,
			"投递失败: "+err.Error(), res.Response, true)
		return outcomeFailed
	}

	if res.Detail != "" {
		if err := d.opt.Jobs.MarkFailed(job.ID, job.Attempts,
			res.Detail, res.Response, res.Retryable); err != nil {
			d.opt.Log.Warn("记录投递失败状态失败", "job", job.ID, "error", err)
		}
		if res.Retryable {
			d.opt.Log.Info("提醒投递失败，已安排重试",
				"job", job.ID, "channel", job.Channel,
				"attempt", job.Attempts+1, "reason", res.Detail)
		} else {
			d.opt.Log.Warn("提醒投递被拒绝，不再重试",
				"job", job.ID, "channel", job.Channel, "reason", res.Detail)
		}
		return outcomeFailed
	}

	if err := d.opt.Jobs.MarkSent(job.ID, res.Response); err != nil {
		d.opt.Log.Warn("标记作业已发送失败", "job", job.ID, "error", err)
		return outcomeFailed
	}
	return outcomeSent
}

// recheck 核对作业现在是否仍然值得发送。返回 (原因, 是否可以发)。
func (d *Dispatcher) recheck(job reminder.DueJob) (string, bool) {
	fireAt, err := time.Parse(time.RFC3339, job.FireAt)
	if err != nil {
		return "触发时刻无法解析: " + job.FireAt, false
	}

	// 太旧的普通提醒不再补发。
	//
	// 只对「有意义的普通提醒」放宽到 maxLate；逾期催办不在这里判断，
	// 它有自己的「每天最多一次」规则（见 nudge.go）。催办作业的
	// ReminderID 为空，走下面的独立分支。
	if job.ReminderID != "" {
		if late := time.Since(fireAt); late > maxLate {
			return "提醒已过期 " + late.Round(time.Minute).String() + "，不再补发", false
		}
	}

	// ReminderID 为空表示这是一条催办作业（0005 把该列改为可空，
	// 催办没有对应的提醒规则）。它不该去查规则——查了必然查不到，
	// 会被误判成「规则已删除」而整批丢弃。
	if job.ReminderID != "" {
		reason, ok := d.checkRule(job)
		if !ok {
			return reason, false
		}
	}

	// 资源可能已完成、已取消、已删除。
	res, ok, err := d.opt.Resources.LoadResource(job.ResourceType, job.ResourceID)
	if err != nil {
		d.opt.Log.Warn("核对提醒目标失败，按仍有效处理",
			"job", job.ID, "resource", job.ResourceID, "error", err)
		return "", true
	}
	if !ok {
		return "提醒对应的任务或日程已不存在", false
	}

	// 催办作业核对到这里为止：它不依赖排期时刻，只需要「任务还活着」。
	// 是否仍然逾期、是否已开启催办，由催办来源每轮重新判断。
	if job.ReminderID == "" {
		return "", true
	}

	// 普通提醒还要确认触发时刻与当前排期仍对得上。
	rule, _, _ := d.opt.Rules.LoadRule(job.ReminderID)
	if err := d.checkStillAccurate(job, rule, res); err != nil {
		return err.Error(), false
	}
	return "", true
}

// checkRule 核对规则本身是否仍然有效。
func (d *Dispatcher) checkRule(job reminder.DueJob) (string, bool) {
	rule, ok, err := d.opt.Rules.LoadRule(job.ReminderID)
	if err != nil {
		// 读不到不等于不存在，宁可发出去也不要因一次读库抖动丢掉提醒。
		d.opt.Log.Warn("核对提醒规则失败，按仍有效处理",
			"job", job.ID, "reminder", job.ReminderID, "error", err)
		return "", true
	}
	if !ok {
		return "提醒规则已被删除", false
	}
	if !rule.Enabled {
		return "提醒规则已停用", false
	}
	// 版本变了说明用户改过规则，这条作业是按旧规则算出来的。
	if rule.Version != job.RuleVersion {
		return "提醒规则已更新（版本 " + itoa(job.RuleVersion) +
			" → " + itoa(rule.Version) + "），按新规则重排", false
	}
	// 渠道被从规则里移除了。
	if !containsString(rule.Channels, job.Channel) {
		return "该渠道已从提醒规则中移除", false
	}
	return "", true
}

// checkStillAccurate 确认作业的触发时刻与当前排期仍然对得上。
func (d *Dispatcher) checkStillAccurate(job reminder.DueJob,
	rule reminder.Rule, res reminder.Resource) error {
	// at_time 与排期无关，永远准确。
	if rule.TriggerKind == reminder.TriggerAtTime {
		return nil
	}
	fire, ok := rule.Compute(res)
	if !ok {
		return errors.New("提醒规则无法再算出触发时刻")
	}
	if fire.Reason != "" {
		return errors.New(fire.Reason)
	}
	want := fire.At.UTC().Format(time.RFC3339)
	if want != job.FireAt {
		// 排期变了。旧作业作废，新的由 Update 那边重排。
		return errors.New("排期已变更（原定 " + job.FireAt + "，现应为 " + want + "），按新排期重排")
	}
	return nil
}

// messageFor 把作业载荷转成通知内容。
func (d *Dispatcher) messageFor(job reminder.DueJob) notify.Message {
	var p struct {
		Title        string `json:"title"`
		Body         string `json:"body"`
		ResourceType string `json:"resourceType"`
		ResourceID   string `json:"resourceId"`
	}
	if job.Payload != "" {
		_ = json.Unmarshal([]byte(job.Payload), &p)
	}
	if p.Title == "" {
		// 载荷坏了也不要发一条空标题——接收方会以为是自己系统出错。
		p.Title = "待办提醒"
	}
	if p.ResourceType == "" {
		p.ResourceType = string(job.ResourceType)
	}
	if p.ResourceID == "" {
		p.ResourceID = job.ResourceID
	}

	return notify.MessageFor(p.Title, p.Body, p.ResourceType, p.ResourceID,
		d.linkFor(p.ResourceType, p.ResourceID))
}

// linkFor 生成通知里的跳转地址。
//
// 没有配置 PublicURL 时返回空：相对路径在钉钉、邮件这类外部渠道里
// 点了不会有反应，不如不发链接——一个点了没反应的链接比没有链接
// 更让人困惑。
func (d *Dispatcher) linkFor(resType, resID string) string {
	if d.opt.PublicURL == "" || resID == "" {
		return ""
	}
	switch resType {
	case string(reminder.ResourceTask):
		return d.opt.PublicURL + "/tasks/" + resID
	case string(reminder.ResourceEvent):
		return d.opt.PublicURL + "/calendar?event=" + resID
	}
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
