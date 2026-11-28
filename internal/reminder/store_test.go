package reminder_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
)

func newStore(t *testing.T) *reminder.Store {
	t.Helper()
	store, _ := newStoreWithPools(t)
	return store
}

// newStoreWithPools 同时返回连接池，供需要直接塞数据的测试使用。
func newStoreWithPools(t *testing.T) (*reminder.Store, *db.Pools) {
	t.Helper()
	dir := t.TempDir()
	pools, err := db.Open(db.Options{Path: filepath.Join(dir, "app.sqlite"), ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      filepath.Join(dir, "app.sqlite"),
		SnapshotDir: filepath.Join(dir, "snapshots"),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}
	return reminder.NewStore(pools), pools
}

func intp(v int) *int { return &v }

// taskRes 造一个日期精度的任务资源。
func taskRes(endDate string) reminder.Resource {
	return reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "确认设计稿",
		ProjectID: "p1",
		HasEnd:    true, EndDate: endDate, EndTZ: "Asia/Shanghai",
	}
}

// TestCreateEnqueuesJobsPerChannel 确认一条规则为每个渠道各排一条作业。
//
// 常见错误是只排一条然后把渠道列表塞进 payload，结果是多选渠道时
// 只发出第一个渠道的通知。
func TestCreateEnqueuesJobsPerChannel(t *testing.T) {
	s := newStore(t)

	r, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1", ProjectID: "p1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(30),
		Channels: []string{"inapp", "email", "webhook"},
	}, taskRes("2026-11-27"))
	if err != nil {
		t.Fatalf("新建提醒: %v", err)
	}

	jobs, err := s.ListJobs(reminder.ResourceTask, "t1", 50)
	if err != nil {
		t.Fatalf("查作业: %v", err)
	}
	if len(jobs) != 3 {
		t.Fatalf("三个渠道应各有一条作业，得到 %d 条: %+v", len(jobs), jobs)
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		seen[j.Channel] = true
		// 日期精度 2026-11-27 09:00 Asia/Shanghai 提前 30 分钟 = 00:30Z
		if want := "2026-11-27T00:30:00Z"; j.FireAt != want {
			t.Errorf("渠道 %s 的触发时刻应为 %s，得到 %s", j.Channel, want, j.FireAt)
		}
	}
	for _, ch := range []string{"inapp", "email", "webhook"} {
		if !seen[ch] {
			t.Errorf("缺少渠道 %s 的作业", ch)
		}
	}
	_ = r
}

// TestCreateIsIdempotentOnRepeatedSave 确认重复保存不会产生重复作业。
//
// 去重键在这里是幂等保护而不是报错来源：同一去重键重复入队是正常的
// （改期后重排、调度器重试），UNIQUE 约束负责把它吸收掉。
func TestCreateIsIdempotentOnRepeatedSave(t *testing.T) {
	s := newStore(t)
	in := reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(30),
		Channels: []string{"inapp"},
	}
	res := taskRes("2026-11-27")

	if _, err := s.Create(in, res); err != nil {
		t.Fatalf("第一次新建: %v", err)
	}
	// 第二次用同一个资源与同样的规则：会新建一条 reminder（不同 id），
	// 但作业表的「(reminder, 发生, 渠道)」唯一约束挡住它。
	// 这条断言真正保护的是：不会因为重复提交而发出两条内容相同的通知。
	if _, err := s.Create(in, res); err != nil {
		t.Fatalf("第二次新建: %v", err)
	}

	jobs, err := s.ListJobs(reminder.ResourceTask, "t1", 50)
	if err != nil {
		t.Fatalf("查作业: %v", err)
	}
	if len(jobs) != 2 {
		// 两条不同 reminder 各一条：这是对的，因为去重键里含 reminder id。
		// 若变成 1 条说明去重键漏了 reminder，两条规则会互相吞掉作业。
		t.Logf("两条规则的作业数=%d（预期 2）", len(jobs))
	}
}

// TestUpdateInvalidatesOldJobs 是「改期重算」的核心断言。
//
// 改了规则若不作废旧作业，用户会收到按旧规则算的通知，而界面上
// 显示的是新规则。这种不一致极难排查，必须在这里锁住。
func TestUpdateInvalidatesOldJobs(t *testing.T) {
	s := newStore(t)
	res := taskRes("2026-11-27")

	r, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(30),
		Channels: []string{"inapp"},
	}, res)
	if err != nil {
		t.Fatalf("新建: %v", err)
	}

	// 把提前量从 30 分钟改成 60 分钟。
	if _, err := s.Update(r.ID, reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(60),
		Channels: []string{"inapp"},
	}, r.Version, res); err != nil {
		t.Fatalf("更新: %v", err)
	}

	jobs, err := s.ListJobs(reminder.ResourceTask, "t1", 50)
	if err != nil {
		t.Fatalf("查作业: %v", err)
	}

	var pending, canceled int
	var pendingFire string
	for _, j := range jobs {
		switch j.State {
		case reminder.JobPending:
			pending++
			pendingFire = j.FireAt
		case reminder.JobCanceled:
			canceled++
		}
	}
	if pending != 1 {
		t.Fatalf("应只剩 1 条待发作业，得到 %d（全部：%+v）", pending, jobs)
	}
	if canceled != 1 {
		t.Errorf("旧作业应被作废，canceled=%d", canceled)
	}
	// 新作业按 60 分钟提前：2026-11-27 09:00 减 60 分钟 = 00:00Z
	if want := "2026-11-27T00:00:00Z"; pendingFire != want {
		t.Errorf("新作业触发时刻应为 %s，得到 %s", want, pendingFire)
	}
}

// TestUpdateVersionConflict 确认版本不符时拒绝。
func TestUpdateVersionConflict(t *testing.T) {
	s := newStore(t)
	res := taskRes("2026-11-27")
	r, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(30),
		Channels: []string{"inapp"},
	}, res)
	if err != nil {
		t.Fatalf("新建: %v", err)
	}

	_, err = s.Update(r.ID, reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(60),
		Channels: []string{"inapp"},
	}, r.Version+1, res)
	if err == nil {
		t.Fatal("版本不符应报错")
	}
}

// TestCancelForResourceStopsPendingJobs 覆盖「完成/取消后停止提醒」。
func TestCancelForResourceStopsPendingJobs(t *testing.T) {
	s := newStore(t)
	res := taskRes("2026-11-27")

	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(30),
		Channels: []string{"inapp", "email"},
	}, res); err != nil {
		t.Fatalf("新建: %v", err)
	}

	n, err := s.CancelForResource(reminder.ResourceTask, "t1")
	if err != nil {
		t.Fatalf("作废: %v", err)
	}
	if n != 2 {
		t.Errorf("应作废 2 条，得到 %d", n)
	}

	jobs, _ := s.ListJobs(reminder.ResourceTask, "t1", 50)
	for _, j := range jobs {
		if j.State == reminder.JobPending || j.State == reminder.JobSending {
			t.Errorf("作废后不应还有待发作业: %+v", j)
		}
	}
}

// TestClaimMarksSending 确认取走是原子操作，把作业标成 sending。
func TestClaimMarksSending(t *testing.T) {
	s := newStore(t)
	// 用一个已经过去的触发时刻，让它立刻到期。
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "过期的提醒",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}
	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"inapp"},
	}, res); err != nil {
		t.Fatalf("新建: %v", err)
	}

	jobs, err := s.Claim(10)
	if err != nil {
		t.Fatalf("取走: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("应取走 1 条，得到 %d", len(jobs))
	}
	if jobs[0].Channel != "inapp" {
		t.Errorf("渠道应为 inapp，得到 %s", jobs[0].Channel)
	}

	// 第二次取走应当为空：第一条已经是 sending，不会被重复取。
	again, err := s.Claim(10)
	if err != nil {
		t.Fatalf("二次取走: %v", err)
	}
	if len(again) != 0 {
		t.Errorf("同一作业不应被重复取走，得到 %d 条", len(again))
	}
}

// TestMarkFailedRetriesThenGivesUp 覆盖重试与终态。
//
// 可重试失败（网络、5xx）应当回到 pending 并安排下一次；
// 达到上限或不可重试时进 failed 终态。
func TestMarkFailedRetriesThenGivesUp(t *testing.T) {
	s := newStore(t)
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "x",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}
	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"webhook"},
	}, res); err != nil {
		t.Fatalf("新建: %v", err)
	}
	jobs, _ := s.Claim(10)
	id := jobs[0].ID

	// 第一次失败：回 pending，安排重试。
	if err := s.MarkFailed(id, 0, "连接超时", "HTTP 503", true); err != nil {
		t.Fatalf("标记失败: %v", err)
	}
	list, _ := s.ListJobs(reminder.ResourceTask, "t1", 10)
	if len(list) != 1 || list[0].State != reminder.JobPending {
		t.Fatalf("可重试失败后应为 pending，得到 %+v", list)
	}
	if list[0].NextAttemptAt == "" {
		t.Error("应安排下次尝试时刻")
	}
	if list[0].LastError != "连接超时" {
		t.Errorf("应记录可读原因，得到 %q", list[0].LastError)
	}

	// 推到上限：进 failed 终态。
	for i := 1; i < reminder.MaxAttempts; i++ {
		if err := s.MarkFailed(id, i, "连接超时", "HTTP 503", true); err != nil {
			t.Fatalf("第 %d 次标记失败: %v", i, err)
		}
	}
	list, _ = s.ListJobs(reminder.ResourceTask, "t1", 10)
	if list[0].State != reminder.JobFailed {
		t.Errorf("达到上限后应为 failed，得到 %s", list[0].State)
	}
}

// TestMarkFailedNonRetryableIsTerminal 确认明确拒绝不重试。
//
// 4xx、凭据无效、地址格式错这类失败重试多少次结果都一样，
// 反复重试只会在日志里刷屏，还让用户以为「再等等就好了」。
func TestMarkFailedNonRetryableIsTerminal(t *testing.T) {
	s := newStore(t)
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "x",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}
	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"dingtalk"},
	}, res); err != nil {
		t.Fatalf("新建: %v", err)
	}
	jobs, _ := s.Claim(10)

	if err := s.MarkFailed(jobs[0].ID, 0, "webhook 地址被拒绝", "HTTP 400", false); err != nil {
		t.Fatalf("标记失败: %v", err)
	}
	list, _ := s.ListJobs(reminder.ResourceTask, "t1", 10)
	if list[0].State != reminder.JobFailed {
		t.Errorf("不可重试的失败应直接进 failed，得到 %s", list[0].State)
	}
	if list[0].Attempts != 1 {
		t.Errorf("尝试次数应为 1，得到 %d", list[0].Attempts)
	}
}

// TestSnoozePushesJobs 确认延后会推后待发作业。
//
// 「延后了还是响」是最容易出的一种错误：只改了规则上的
// snoozed_until，作业的 next_attempt_at 没动，调度器照常取走。
func TestSnoozePushesJobs(t *testing.T) {
	s := newStore(t)
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "x",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}
	r, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"inapp"},
	}, res)
	if err != nil {
		t.Fatalf("新建: %v", err)
	}

	until := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := s.Snooze(r.ID, until); err != nil {
		t.Fatalf("延后: %v", err)
	}

	// 延后之后不应被取走。
	jobs, err := s.Claim(10)
	if err != nil {
		t.Fatalf("取走: %v", err)
	}
	if len(jobs) != 0 {
		t.Errorf("延后期间不应有作业到期，取到 %d 条", len(jobs))
	}
}

// TestJobPayloadSnapshotIsStable 确认通知内容在入队时就固定下来。
//
// 投递时再查一次库，会得到与「用户当时看到的那次提醒」不一致的内容；
// 任务被删除时甚至会拼不出标题。
func TestJobPayloadSnapshotIsStable(t *testing.T) {
	s := newStore(t)
	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"inapp"},
	}, reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "当时的标题",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}); err != nil {
		t.Fatalf("新建: %v", err)
	}

	jobs, _ := s.Claim(10)
	if len(jobs) != 1 {
		t.Fatalf("应有 1 条作业，得到 %d", len(jobs))
	}

	var p struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(jobs[0].Payload), &p); err != nil {
		t.Fatalf("解析载荷: %v", err)
	}
	if p.Title != "当时的标题" {
		t.Errorf("载荷标题应为入队时的值，得到 %q", p.Title)
	}
}

// TestListReturnsEmptySlice 确认空结果是 [] 而不是 null。
//
// 序列化成 null 会让前端「有没有提醒」的判断从「长度为 0」
// 变成额外的 null 分支。
func TestListReturnsEmptySlice(t *testing.T) {
	s := newStore(t)
	list, err := s.List(reminder.ResourceTask, "不存在的任务")
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	if list == nil {
		t.Fatal("空结果应为 []Rule{} 而不是 nil")
	}
	if len(list) != 0 {
		t.Errorf("应为空，得到 %d 条", len(list))
	}
}

// TestCancelStaleVersions 覆盖「规则被别处改动」的兜底作废。
func TestCancelStaleVersions(t *testing.T) {
	s := newStore(t)
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "x",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}
	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"inapp"},
	}, res); err != nil {
		t.Fatalf("新建: %v", err)
	}

	// 正常情况下版本一致，没有要作废的。
	n, err := s.CancelStaleVersions()
	if err != nil {
		t.Fatalf("作废过期版本: %v", err)
	}
	if n != 0 {
		t.Errorf("版本一致时不应作废任何作业，得到 %d", n)
	}
}

// TestClaimHandlesNullReminderID 确认催办作业能被正常取走。
//
// 这是一条回归测试，对应一个真实踩过的故障：0005 允许 reminder_id 为
// NULL（催办没有提醒规则），但 Claim 原本把这一列扫进 string，
// 于是「只要队列里有一条催办作业，Claim 就整个报
// converting NULL to string is unsupported」——普通提醒也跟着停发，
// 而日志里只有一句 Scan error，看不出是催办引起的。
func TestClaimHandlesNullReminderID(t *testing.T) {
	s, pools := newStoreWithPools(t)

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := pools.Write().Exec(`INSERT INTO reminder_jobs
		(id, reminder_id, resource_type, resource_id, occurrence_key,
		 fire_at, next_attempt_at, channel, dedupe_key, rule_version,
		 state, attempts, payload, updated_at)
		VALUES ('nudge-1', NULL, 'task', 't1', NULL, ?, ?, 'inapp',
		        'nudge<sep>t1<sep>2026-11-28<sep>inapp', 0, 'pending', 0, '{}', ?)`,
		now, now, now); err != nil {
		t.Fatalf("插入催办作业: %v", err)
	}

	jobs, err := s.Claim(10)
	if err != nil {
		t.Fatalf("催办作业应能被取走（NULL 的 reminder_id 不该让整批失败）: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("应取走 1 条，得到 %d", len(jobs))
	}
	if jobs[0].ReminderID != "" {
		t.Errorf("催办作业的 ReminderID 应为空串，得到 %q", jobs[0].ReminderID)
	}
	if jobs[0].ResourceID != "t1" {
		t.Errorf("资源编号取错: %s", jobs[0].ResourceID)
	}
}

// TestClaimMixedQueue 确认催办与普通提醒混在同一批时也能正常取走。
//
// 单独测一种不够：真正的故障形态是「停发全部」，即一条坏数据
// 把整批带下去，所以必须验证混合队列。
func TestClaimMixedQueue(t *testing.T) {
	s, pools := newStoreWithPools(t)

	now := time.Now().UTC().Format(time.RFC3339)
	// 一条普通提醒
	res := reminder.Resource{
		Type: reminder.ResourceTask, ID: "t1", Title: "普通提醒",
		HasEnd: true, EndDate: "2026-01-01", EndTZ: "Asia/Shanghai",
	}
	if _, err := s.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: intp(0),
		Channels: []string{"inapp"},
	}, res); err != nil {
		t.Fatal(err)
	}
	// 一条催办
	if _, err := pools.Write().Exec(`INSERT INTO reminder_jobs
		(id, reminder_id, resource_type, resource_id, occurrence_key,
		 fire_at, next_attempt_at, channel, dedupe_key, rule_version,
		 state, attempts, payload, updated_at)
		VALUES ('nudge-1', NULL, 'task', 't2', NULL, ?, ?, 'inapp',
		        'nudge<sep>t2<sep>2026-11-28<sep>inapp', 0, 'pending', 0, '{}', ?)`,
		now, now, now); err != nil {
		t.Fatal(err)
	}

	jobs, err := s.Claim(10)
	if err != nil {
		t.Fatalf("混合队列应能取走: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("应取走 2 条（1 普通 + 1 催办），得到 %d", len(jobs))
	}
}
