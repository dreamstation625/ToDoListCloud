package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/notify"
)

// 逾期催办。
//
// 它和普通提醒是两个机制，刻意不共用同一条代码路径：
//
//	普通提醒   —— 一次性。入队时就固定了触发时刻，发完即终态。
//	逾期催办   —— 持续性的。任务只要「到期未完成」，每天都要催一次，
//	              完成、取消或关闭催办才停止。
//
// 把催办硬塞进提醒规则会让 trigger_kind 多出一种语义完全不同的取值
// （它没有「提前多少」也没有「指定时刻」，而是「每天到这个点看看」），
// 之后每个用到 trigger_kind 的地方都要分支。

// NudgeCandidate 是一条需要催办的任务。
type NudgeCandidate struct {
	TaskID    string
	ProjectID string
	Title     string
	// DueAt 是截止时刻（绝对时间），供通知正文使用。
	DueAt string
	// Channels 是任务所属项目配置的催办渠道；为空时只用站内通知。
	Channels []string
	// TimeZone 是任务自己的时区。
	//
	// 它决定「今天是哪天」——去重键用的是任务时区下的本地日期。
	// 刻意**不**提供一个 LocalDate 字段：一旦调用方塞进一个固定的
	// 日期值，去重键就永远命中同一天，表现为「催过一次后再也不催」。
	// 日期由调度器按 TimeZone 与当前时刻算，只有一处来源。
	TimeZone string
}

// NudgeSource 提供需要催办的任务。
//
// 由 server 层用真实的任务查询实现。定义成接口而不是直接查库：
// 「哪些任务算逾期」牵涉到任务状态、完成状态、回收站、父任务等
// 一堆业务判断，那些属于 task 包；本包只负责「每天催一次」的节奏。
type NudgeSource interface {
	// DueForNudge 返回当前时刻应当催办、且今天还没催过的任务。
	//
	// 实现方负责「到期未完成 + 开了催办 + 到了本地催办时刻」这一层过滤；
	// 本包再按本地日期去重。两层都要做：前者决定「该不该催」，
	// 后者保证「一天只催一次」，即使在两轮之间重复返回也不会重复发。
	DueForNudge(now time.Time) ([]NudgeCandidate, error)
}

// NudgeDedupe 记录催办已发送。
//
// 用「任务 + 本地日期」做键，正是开发文档要求的口径。
// 不能用「任务 + 24 小时」：那会让「每天 09:00 催」在夏令时切换日
// 变成 08:00 或 10:00，而用户设的是「每天 09:00」。
type NudgeDedupe interface {
	// AlreadyNudged 返回这条任务在指定本地日期是否已催过。
	AlreadyNudged(taskID, localDate string) (bool, error)
	// RecordNudge 记录一次催办。
	RecordNudge(taskID, localDate, jobID string) error
}

// NudgeJobCreator 把一条催办登记成作业，复用已有的作业表与投递路径。
//
// 走作业表而不是直接调 Registry：这样催办也有「重试、退避、发送状态、
// 失败原因」这些能力，界面上与普通提醒用同一个视图，不必为它再写
// 一套状态显示。
type NudgeJobCreator interface {
	CreateNudgeJob(c NudgeCandidate, channel string, payload string) (jobID string, err error)
}

// Nudge 是催办循环。
type Nudge struct {
	source NudgeSource
	dedupe NudgeDedupe
	jobs   NudgeJobCreator
	reg    *notify.Registry
	// timeZone 是实例的默认时区，用于任务自己没设时区的情况。
	timeZone string
}

// NewNudge 构造催办循环。
func NewNudge(src NudgeSource, dedupe NudgeDedupe, jobs NudgeJobCreator,
	reg *notify.Registry, timeZone string) *Nudge {
	if timeZone == "" {
		timeZone = "Asia/Shanghai"
	}
	return &Nudge{source: src, dedupe: dedupe, jobs: jobs, reg: reg, timeZone: timeZone}
}

// Run 启动催办循环。
//
// 轮询间隔取 5 分钟而不是 1 分钟：催办的粒度是「天」，晚 5 分钟
// 完全无感；而它的查询要扫「所有开了催办且逾期未完成的任务」，
// 比普通提醒的「取几条到期作业」重得多。
func (n *Nudge) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(2 * time.Second):
	}

	n.Tick(ctx, time.Now())

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n.Tick(ctx, time.Now())
		}
	}
}

// Tick 跑一轮催办。导出供测试与验收脚本使用。
func (n *Nudge) Tick(ctx context.Context, now time.Time) {
	cands, err := n.source.DueForNudge(now)
	if err != nil {
		return
	}

	for _, c := range cands {
		if ctx.Err() != nil {
			return
		}
		// 本地日期永远按「当前时刻 + 任务时区」算。
		//
		// 必须用任务自己的时区而不是服务器时区：一个设在洛杉矶
		// 时区的任务，它的「今天」和服务器所在时区的「今天」
		// 可能差一天，用错了就会在同一天催两次或者漏一天。
		date := localDateOf(now, c.TimeZone, n.timeZone)

		done, err := n.dedupe.AlreadyNudged(c.TaskID, date)
		if err != nil {
			// 查不到去重记录时保守跳过本轮，而不是「不确定就再发一次」。
			// 催办重复比催办晚一天更让人烦。
			continue
		}
		if done {
			continue
		}

		channels := c.Channels
		if len(channels) == 0 {
			// 没配渠道时只用站内通知。
			//
			// 不是「不发」：催办的价值在于「你有个任务一直没做完」，
			// 这条信息至少该留在通知中心里被看见。
			channels = []string{string(notify.ChannelInApp)}
		}

		var created bool
		for _, ch := range channels {
			// 渠道不可用就跳过，不为它建作业。建了也是必然失败，
			// 只会让界面上一堆红色失败记录淹没真正的问题。
			if !n.reg.Configured(notify.Channel(ch)) {
				continue
			}
			if _, err := n.jobs.CreateNudgeJob(c, ch, nudgePayload(c)); err != nil {
				continue
			}
			created = true
		}
		if !created {
			// 一个渠道都发不出去时不记录去重，下一轮还能再试。
			// 若在这里记录，用户配好渠道后当天就再也催不到了。
			continue
		}

		// 去重记录与作业创建不放在同一个事务里：CreateNudgeJob 已经在
		// 自己的事务里保证「同一天同一渠道只建一条作业」（靠唯一索引），
		// 这里再记一次日期是第二道防线——它挡住的是「作业被删掉后
		// 又重新生成」这种情况。
		_ = n.dedupe.RecordNudge(c.TaskID, date, "")
	}
}

// nudgePayload 组装催办通知的内容。
func nudgePayload(c NudgeCandidate) string {
	title := c.Title
	if title == "" {
		title = "待办任务"
	}
	body := "这个任务已逾期仍未完成"
	if c.DueAt != "" {
		if t, err := time.Parse(time.RFC3339, c.DueAt); err == nil {
			body = "任务已于 " + t.Format("1 月 2 日 15:04") + " 到期，逾期未完成"
		}
	}
	return fmt.Sprintf(
		`{"title":%q,"body":%q,"resourceType":"task","resourceId":%q,"projectId":%q,"nudge":true}`,
		title, body, c.TaskID, c.ProjectID)
}

// localDateOf 按任务时区算本地日期，时区无效时回退到实例默认时区。
func localDateOf(now time.Time, taskTZ, defaultTZ string) string {
	tz := taskTZ
	if tz == "" {
		tz = defaultTZ
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc, err = time.LoadLocation(defaultTZ)
		if err != nil {
			loc = time.UTC
		}
	}
	return now.In(loc).Format("2006-01-02")
}
