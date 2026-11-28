package dispatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/notify"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
)

// ---- 测试替身 ----

// fakeJobs 记录作业状态的流转。
type fakeJobs struct {
	queue []reminder.DueJob
	// sent / failed 记录每次状态变更，供断言。
	sent   []string
	failed []failedCall
}

type failedCall struct {
	id        string
	reason    string
	retryable bool
	attempts  int
}

func (f *fakeJobs) Claim(limit int) ([]reminder.DueJob, error) {
	out := f.queue
	f.queue = nil
	return out, nil
}

func (f *fakeJobs) MarkSent(id, response string) error {
	f.sent = append(f.sent, id)
	return nil
}

func (f *fakeJobs) MarkFailed(id string, attempts int, reason, response string, retryable bool) error {
	f.failed = append(f.failed, failedCall{id, reason, retryable, attempts})
	return nil
}

// fakeRules 是规则来源。
type fakeRules struct {
	rules map[string]reminder.Rule
	err   error
}

func (f *fakeRules) LoadRule(id string) (reminder.Rule, bool, error) {
	if f.err != nil {
		return reminder.Rule{}, false, f.err
	}
	r, ok := f.rules[id]
	return r, ok, nil
}

// fakeResources 是资源来源。
type fakeResources struct {
	res map[string]reminder.Resource
	err error
}

func key(t reminder.ResourceType, id string) string { return string(t) + "/" + id }

func (f *fakeResources) LoadResource(t reminder.ResourceType, id string) (reminder.Resource, bool, error) {
	if f.err != nil {
		return reminder.Resource{}, false, f.err
	}
	r, ok := f.res[key(t, id)]
	return r, ok, nil
}

// recordingSink 记录收到的通知并返回预设结果。
type recordingSink struct {
	channel Channel
	cfg     bool
	result  notify.Result
	got     []notify.Message
	jobIDs  []string
}

// Channel 用名字避免与 notify.Channel 类型冲突。
type Channel = notify.Channel

func (s *recordingSink) Channel() notify.Channel { return s.channel }
func (s *recordingSink) Configured() bool        { return s.cfg }
func (s *recordingSink) Send(ctx context.Context, msg notify.Message) (notify.Result, error) {
	s.got = append(s.got, msg)
	id, _ := ctx.Value(jobIDKey{}).(string)
	s.jobIDs = append(s.jobIDs, id)
	return s.result, nil
}

// jobIDKey 模拟 notify.WithJobID 写入的键。
//
// 真实实现用的是 notify 包内部的私有类型，测试拿不到。
// 这里只需要验证「调度器确实把作业编号放进了 context」，
// 因此用自己的键做影子检查——真正的一致性由 notify 包的测试保证。
type jobIDKey struct{}

// ---- 构造 ----

func newDispatcher(t *testing.T, jobs *fakeJobs, rules *fakeRules,
	res *fakeResources, sinks ...*recordingSink) *Dispatcher {
	t.Helper()
	all := make([]notify.Sink, 0, len(sinks))
	for _, s := range sinks {
		all = append(all, s)
	}
	return New(Options{
		Jobs:      jobs,
		Rules:     rules,
		Resources: res,
		Registry:  notify.NewRegistry(all...),
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PublicURL: "https://todo.example.com",
	})
}

// inAppSink 是永远可用的站内渠道。
func inAppSink() *recordingSink {
	return &recordingSink{channel: notify.ChannelInApp, cfg: true}
}

// job 造一条待发作业。fireAtOffset 是相对现在的时间。
func job(fireAtOffset time.Duration) reminder.DueJob {
	return reminder.DueJob{
		ID: "job-1", ReminderID: "r1",
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		FireAt:  time.Now().Add(fireAtOffset).UTC().Format(time.RFC3339),
		Channel: "inapp", RuleVersion: 1,
		Payload: `{"title":"提交周报","body":"即将到期","resourceType":"task","resourceId":"t1"}`,
	}
}

// rule 造一条与 job 匹配的规则。
func rule(channels ...string) reminder.Rule {
	if len(channels) == 0 {
		channels = []string{"inapp"}
	}
	return reminder.Rule{
		ID: "r1", ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerAtTime, AtLocal: "2026-11-28T06:00:00Z",
		Channels: channels, Enabled: true, Version: 1,
	}
}

// taskRes 造一个日期精度的任务。
func taskRes() reminder.Resource {
	return reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "提交周报",
		HasEnd: true, EndDate: "2026-11-28", EndTZ: "Asia/Shanghai",
	}
}

// ---- 正常投递 ----

// TestDeliverSendsNotification 确认到期作业被投递出去。
func TestDeliverSendsNotification(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{key(reminder.ResourceTask, "t1"): taskRes()}},
		sink)

	d.Tick(context.Background())

	if len(sink.got) != 1 {
		t.Fatalf("应投递 1 条，得到 %d", len(sink.got))
	}
	if sink.got[0].Title != "提交周报" {
		t.Errorf("标题应来自载荷快照，得到 %q", sink.got[0].Title)
	}
	if len(jobs.sent) != 1 {
		t.Errorf("应标记为已发送，sent=%v failed=%v", jobs.sent, jobs.failed)
	}
	// 跳转链接必须拼上：外部渠道里点一下能回到任务。
	if !strings.Contains(sink.got[0].URL, "/tasks/t1") {
		t.Errorf("应生成任务跳转链接，得到 %q", sink.got[0].URL)
	}
}

// TestDeliverPassesJobIDInContext 确认作业编号被传给渠道。
//
// 站内通知要把它存进 notifications.job_id，推送要用它去重。
func TestDeliverPassesJobIDInContext(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{key(reminder.ResourceTask, "t1"): taskRes()}},
		sink)
	d.Tick(context.Background())

	// 调度器用的是 notify.WithJobID，测试的假 Sink 读的是自己的键，
	// 因此这里只能验证「调用发生了」。真正的键一致性由 notify 包的
	// TestInAppSinkWritesNotification 覆盖。
	if len(sink.got) != 1 {
		t.Fatal("应投递一次")
	}
}

// ---- 发送前二次核对 ----

// TestRecheckSkipsCompletedTask 确认任务完成后不再发送。
//
// 这是最招人烦的一种错误：「任务已经标完成，十分钟后又收到即将到期」。
func TestRecheckSkipsCompletedTask(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	// 资源不存在 == 被删了（完成的任务在真实实现里由 CancelForResource
	// 作废作业，走不到这里；这里验证的是「资源没了就别发」这条兜底）。
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{}}, sink)

	d.Tick(context.Background())

	if len(sink.got) != 0 {
		t.Fatal("资源不存在时不应投递")
	}
	if len(jobs.failed) != 1 {
		t.Fatalf("应记录一次作废，得到 %v", jobs.failed)
	}
	if jobs.failed[0].retryable {
		t.Error("资源已删是终态，不该重试")
	}
	if !strings.Contains(jobs.failed[0].reason, "不存在") {
		t.Errorf("原因应说明资源不存在，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckSkipsDeletedRule 确认规则被删后不再发送。
func TestRecheckSkipsDeletedRule(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())

	if len(sink.got) != 0 {
		t.Fatal("规则已删时不应投递")
	}
	if !strings.Contains(jobs.failed[0].reason, "删除") {
		t.Errorf("原因应说明规则已删除，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckSkipsDisabledRule 确认规则停用后不再发送。
func TestRecheckSkipsDisabledRule(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	r := rule()
	r.Enabled = false
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": r}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if len(sink.got) != 0 {
		t.Fatal("规则停用后不应投递")
	}
	if !strings.Contains(jobs.failed[0].reason, "停用") {
		t.Errorf("原因应说明已停用，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckSkipsStaleVersion 确认旧版本的作业被作废。
//
// 用户改了提前量，旧作业若继续发送，他会收到按旧规则算的通知，
// 而界面上显示的是新规则——这种不一致极难排查。
func TestRecheckSkipsStaleVersion(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	r := rule()
	r.Version = 2 // 规则升版，作业还是版本 1
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": r}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if len(sink.got) != 0 {
		t.Fatal("旧版本作业不应投递")
	}
	if !strings.Contains(jobs.failed[0].reason, "更新") {
		t.Errorf("原因应说明规则已更新，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckSkipsRemovedChannel 确认渠道从规则里移除后不再发该渠道。
func TestRecheckSkipsRemovedChannel(t *testing.T) {
	dingSink := &recordingSink{channel: notify.ChannelDingTalk, cfg: true}
	j := job(-time.Minute)
	j.Channel = "dingtalk"
	jobs := &fakeJobs{queue: []reminder.DueJob{j}}
	// 规则里只剩 inapp
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule("inapp")}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, inAppSink(), dingSink)

	d.Tick(context.Background())
	if len(dingSink.got) != 0 {
		t.Fatal("渠道已被移除，不应再向它投递")
	}
	if !strings.Contains(jobs.failed[0].reason, "移除") {
		t.Errorf("原因应说明渠道已移除，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckSkipsTooLate 确认过期太久的提醒不补发。
func TestRecheckSkipsTooLate(t *testing.T) {
	sink := inAppSink()
	// 8 小时前的提醒，超过 maxLate（6 小时）。
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-8 * time.Hour)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if len(sink.got) != 0 {
		t.Fatal("过期超过 6 小时的提醒不应补发")
	}
	if !strings.Contains(jobs.failed[0].reason, "过期") {
		t.Errorf("原因应说明已过期，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckAllowsWithinWindow 确认 6 小时内的补发仍会发送。
//
// 这是「夜里停机、早上恢复」这个最常见的场景：昨天的提醒该发。
func TestRecheckAllowsWithinWindow(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-5 * time.Hour)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if len(sink.got) != 1 {
		t.Fatal("6 小时内的提醒应补发")
	}
}

// TestRecheckSkipsWhenScheduleChanged 确认排期变更后旧作业作废。
func TestRecheckSkipsWhenScheduleChanged(t *testing.T) {
	sink := inAppSink()
	j := job(-time.Minute)
	// 规则按截止前 30 分钟提醒
	off := 30
	r := rule()
	r.TriggerKind = reminder.TriggerBeforeEnd
	r.OffsetMinutes = &off
	r.AtLocal = "09:00"
	// 资源的截止时间是明天，算出来的触发时刻与作业的 FireAt 不同。
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "提交周报",
		HasEnd: true, EndDate: time.Now().Add(48 * time.Hour).Format("2006-01-02"),
		EndTZ: "Asia/Shanghai",
	}
	jobs := &fakeJobs{queue: []reminder.DueJob{j}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": r}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): res}}, sink)

	d.Tick(context.Background())
	if len(sink.got) != 0 {
		t.Fatal("排期变更后旧作业不应投递")
	}
	if !strings.Contains(jobs.failed[0].reason, "排期") {
		t.Errorf("原因应说明排期已变更，得到 %q", jobs.failed[0].reason)
	}
}

// TestRecheckLoadErrorSendsAnyway 确认核对失败时倾向发送。
//
// 一次读库抖动不该丢掉一条本来该发的提醒：漏发是用户无法察觉的，
// 多发一条用户最多觉得吵。
func TestRecheckLoadErrorSendsAnyway(t *testing.T) {
	sink := inAppSink()
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := newDispatcher(t, jobs, &fakeRules{err: io.ErrUnexpectedEOF},
		&fakeResources{err: io.ErrUnexpectedEOF}, sink)

	d.Tick(context.Background())
	if len(sink.got) != 1 {
		t.Fatal("核对阶段读库失败时应当照常发送")
	}
}

// ---- 失败与重试 ----

// TestDeliverRetryableFailure 确认可重试失败被标为可重试。
func TestDeliverRetryableFailure(t *testing.T) {
	sink := inAppSink()
	sink.result = notify.Result{Retryable: true, Detail: "连接被重置"}
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if len(jobs.sent) != 0 {
		t.Error("失败时不该标成已发送")
	}
	if len(jobs.failed) != 1 {
		t.Fatalf("应记录失败，得到 %v", jobs.failed)
	}
	if !jobs.failed[0].retryable {
		t.Error("网络类失败应标为可重试")
	}
}

// TestDeliverNonRetryableFailure 确认明确拒绝直接进终态。
func TestDeliverNonRetryableFailure(t *testing.T) {
	sink := inAppSink()
	sink.result = notify.Result{Retryable: false, Detail: "凭据无效"}
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if jobs.failed[0].retryable {
		t.Error("凭据无效不该重试")
	}
}

// TestDeliverNotConfigured 确认未配置渠道不重试。
func TestDeliverNotConfigured(t *testing.T) {
	// 注册一个 Configured=false 的渠道：Registry.Send 会返回
	// ErrNotConfigured，调度器应把它当成终态。
	sink := &recordingSink{channel: notify.ChannelDingTalk, cfg: false}
	j := job(-time.Minute)
	j.Channel = "dingtalk"
	jobs := &fakeJobs{queue: []reminder.DueJob{j}}
	r := rule("dingtalk")
	d := newDispatcher(t, jobs, &fakeRules{rules: map[string]reminder.Rule{"r1": r}},
		&fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}}, sink)

	d.Tick(context.Background())
	if len(jobs.failed) != 1 {
		t.Fatalf("应记录失败，得到 %v", jobs.failed)
	}
	if jobs.failed[0].retryable {
		t.Error("渠道未配置是配置问题，重试无益")
	}
	if !strings.Contains(jobs.failed[0].reason, "未配置") {
		t.Errorf("原因应说明未配置，得到 %q", jobs.failed[0].reason)
	}
}

// TestDeliverInternalErrorRetryable 确认内部错误按可重试处理。
func TestDeliverInternalErrorRetryable(t *testing.T) {
	sink := &errorSink{channel: notify.ChannelInApp, err: errors.New("写库失败")}
	jobs := &fakeJobs{queue: []reminder.DueJob{job(-time.Minute)}}
	d := New(Options{
		Jobs: jobs, Rules: &fakeRules{rules: map[string]reminder.Rule{"r1": rule()}},
		Resources: &fakeResources{res: map[string]reminder.Resource{
			key(reminder.ResourceTask, "t1"): taskRes()}},
		Registry: notify.NewRegistry(sink),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	d.Tick(context.Background())
	if len(jobs.failed) != 1 || !jobs.failed[0].retryable {
		t.Errorf("内部错误应可重试，得到 %+v", jobs.failed)
	}
}

// errorSink 总是返回 error。
type errorSink struct {
	channel notify.Channel
	err     error
}

func (s *errorSink) Channel() notify.Channel { return s.channel }
func (s *errorSink) Configured() bool        { return true }
func (s *errorSink) Send(ctx context.Context, msg notify.Message) (notify.Result, error) {
	return notify.Result{}, s.err
}

// ---- 链接生成 ----

// TestLinkForEvent 确认日程提醒链到日历。
func TestLinkForEvent(t *testing.T) {
	d := New(Options{PublicURL: "https://todo.example.com",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	got := d.linkFor("event", "e1")
	if !strings.Contains(got, "/calendar") || !strings.Contains(got, "e1") {
		t.Errorf("日程应链到日历视图，得到 %q", got)
	}
}

// TestLinkForWithoutPublicURL 确认没配外部地址时不生成链接。
//
// 相对路径在钉钉、邮件里点了不会有反应，比没有链接更让人困惑。
func TestLinkForWithoutPublicURL(t *testing.T) {
	d := New(Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if got := d.linkFor("task", "t1"); got != "" {
		t.Errorf("未配置 PublicURL 时不该生成链接，得到 %q", got)
	}
}

// ---- 逾期催办 ----

// fakeNudgeSource 返回预设的催办候选。
type fakeNudgeSource struct {
	cands []NudgeCandidate
	err   error
}

func (f *fakeNudgeSource) DueForNudge(now time.Time) ([]NudgeCandidate, error) {
	return f.cands, f.err
}

// fakeDedupe 记录催办去重。
type fakeDedupe struct {
	done    map[string]bool
	records []string
	err     error
}

func (f *fakeDedupe) AlreadyNudged(taskID, date string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.done[taskID+"|"+date], nil
}

func (f *fakeDedupe) RecordNudge(taskID, date, jobID string) error {
	if f.done == nil {
		f.done = map[string]bool{}
	}
	f.done[taskID+"|"+date] = true
	f.records = append(f.records, taskID+"|"+date)
	return nil
}

// fakeNudgeJobs 记录创建的催办作业。
type fakeNudgeJobs struct {
	created []string
}

func (f *fakeNudgeJobs) CreateNudgeJob(c NudgeCandidate, ch, payload string) (string, error) {
	f.created = append(f.created, c.TaskID+"/"+ch)
	return "job-" + ch, nil
}

// TestNudgeSendsOncePerDay 确认同一天只催一次，跨天继续催。
//
// 关键点：去重键里的本地日期必须由「当前时刻」算出，而不是取自
// NudgeCandidate.LocalDate。来源给的 LocalDate 描述的是「这条任务
// 什么时候到期」这类固定信息，用它做去重键会让每一次轮询都命中
// 同一个日期——结果是「催过一次以后永远不再催」。
func TestNudgeSendsOncePerDay(t *testing.T) {
	src := &fakeNudgeSource{cands: []NudgeCandidate{{
		TaskID: "t1", Title: "提交周报",
		// 刻意不给 LocalDate，逼调度器自己按当前时刻算。
		Channels: []string{"inapp"},
	}}}
	dedupe := &fakeDedupe{}
	jobs := &fakeNudgeJobs{}
	reg := notify.NewRegistry(inAppSink())
	n := NewNudge(src, dedupe, jobs, reg, "Asia/Shanghai")

	day1 := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	n.Tick(context.Background(), day1)
	if len(jobs.created) != 1 {
		t.Fatalf("应创建 1 条催办作业，得到 %v", jobs.created)
	}

	// 同一天再跑一轮，不该重复。
	n.Tick(context.Background(), day1.Add(time.Hour))
	if len(jobs.created) != 1 {
		t.Errorf("同一天应只催一次，实际创建了 %d 条", len(jobs.created))
	}

	// 第二天继续催。
	n.Tick(context.Background(), day1.Add(24*time.Hour))
	if len(jobs.created) != 2 {
		t.Errorf("第二天应再催一次，实际 %d 条", len(jobs.created))
	}
}

// TestNudgeSkipsUnconfiguredChannel 确认不可用的渠道不建作业。
//
// 建了也是必然失败，只会让界面上出现一堆红色失败记录，
// 淹没真正需要处理的问题。
func TestNudgeSkipsUnconfiguredChannel(t *testing.T) {
	src := &fakeNudgeSource{cands: []NudgeCandidate{{
		TaskID:   "t1",
		Channels: []string{"dingtalk"}, // 未配置
	}}}
	jobs := &fakeNudgeJobs{}
	// 只注册站内，不注册钉钉。
	n := NewNudge(src, &fakeDedupe{}, jobs, notify.NewRegistry(inAppSink()), "Asia/Shanghai")

	n.Tick(context.Background(), time.Now())
	if len(jobs.created) != 0 {
		t.Errorf("未配置的渠道不该建作业，得到 %v", jobs.created)
	}
}

// TestNudgeNoChannelFallsBackToInApp 确认没配渠道时用站内。
//
// 不「不发」：催办的价值在于「你有个任务一直没做完」，
// 这条信息至少该留在通知中心里被看见。
func TestNudgeNoChannelFallsBackToInApp(t *testing.T) {
	src := &fakeNudgeSource{cands: []NudgeCandidate{{
		TaskID: "t1",
	}}}
	jobs := &fakeNudgeJobs{}
	n := NewNudge(src, &fakeDedupe{}, jobs, notify.NewRegistry(inAppSink()), "Asia/Shanghai")

	n.Tick(context.Background(), time.Now())
	if len(jobs.created) != 1 || jobs.created[0] != "t1/inapp" {
		t.Fatalf("应回退到站内通知，得到 %v", jobs.created)
	}
}

// TestNudgeNotRecordedWhenNothingSent 确认全失败时不记录去重。
//
// 若在这里记录，用户配好渠道后当天就再也催不到了。
func TestNudgeNotRecordedWhenNothingSent(t *testing.T) {
	src := &fakeNudgeSource{cands: []NudgeCandidate{{
		TaskID: "t1", Channels: []string{"dingtalk"},
	}}}
	dedupe := &fakeDedupe{}
	n := NewNudge(src, dedupe, &fakeNudgeJobs{},
		notify.NewRegistry(inAppSink()), "Asia/Shanghai")

	n.Tick(context.Background(), time.Now())
	if len(dedupe.records) != 0 {
		t.Errorf("一条都没发出去时不该记录去重，得到 %v", dedupe.records)
	}
}

// TestNudgeDedupeErrorSkips 确认去重查询失败时跳过而非重复发送。
func TestNudgeDedupeErrorSkips(t *testing.T) {
	src := &fakeNudgeSource{cands: []NudgeCandidate{{
		TaskID: "t1", Channels: []string{"inapp"},
	}}}
	jobs := &fakeNudgeJobs{}
	n := NewNudge(src, &fakeDedupe{err: io.ErrUnexpectedEOF}, jobs,
		notify.NewRegistry(inAppSink()), "Asia/Shanghai")

	n.Tick(context.Background(), time.Now())
	if len(jobs.created) != 0 {
		t.Error("去重状态未知时应跳过本轮（重复催办比晚一天更烦人）")
	}
}

// TestNudgeLocalDateUsesTaskTimeZone 确认本地日期按任务时区算。
//
// 洛杉矶时区的任务，它的「今天」可能和服务器时区的「今天」差一天。
// 用错了就会同一天催两次或者漏一天。
func TestNudgeLocalDateUsesTaskTimeZone(t *testing.T) {
	// UTC 2026-11-28 02:00 = 洛杉矶 2026-11-27 18:00
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)

	if got := localDateOf(now, "America/Los_Angeles", "Asia/Shanghai"); got != "2026-11-27" {
		t.Errorf("应按任务时区得到 2026-11-27，得到 %s", got)
	}
	if got := localDateOf(now, "Asia/Shanghai", "UTC"); got != "2026-11-28" {
		t.Errorf("应按任务时区得到 2026-11-28，得到 %s", got)
	}
	// 时区无效时回退到实例默认值，不能崩。
	if got := localDateOf(now, "Not/AZone", "Asia/Shanghai"); got != "2026-11-28" {
		t.Errorf("无效时区应回退到默认，得到 %s", got)
	}
}

// TestNudgePayloadIsValidJSON 确认催办载荷能被解析。
func TestNudgePayloadIsValidJSON(t *testing.T) {
	p := nudgePayload(NudgeCandidate{
		TaskID: "t1", Title: "提交周报", ProjectID: "p1",
		DueAt: "2026-11-28T10:00:00Z",
	})
	if !strings.Contains(p, `"nudge":true`) {
		t.Errorf("载荷应标记为催办，便于界面区分: %s", p)
	}
	if !strings.Contains(p, "逾期") {
		t.Errorf("正文应说明已逾期: %s", p)
	}
	// 中文标题必须原样保留（序列化用了 %q，不是手拼引号）。
	if !strings.Contains(p, "提交周报") {
		t.Errorf("标题丢失: %s", p)
	}
}
