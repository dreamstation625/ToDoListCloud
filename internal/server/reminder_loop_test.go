package server

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/dispatch"
)

// 本文件是「真的连数据库」的那一层测试。
//
// 存在的理由很具体：dispatch 包的测试全用假实现，覆盖不到 SQL。
// 而这一轮里连续踩到两个只有真实数据库才会暴露的错误——
//   - 列名写错（planned_end_date 而不是 end_date），
//   - 催办作业往 NOT NULL 外键里塞空串。
// 两者都能编译通过、单元测试全绿，却会在第一次真实催办时炸掉。
// 因此这里用真库跑一遍 SQL。

// newTestPools 建一个跑完迁移的临时库。
func newTestPools(t *testing.T) *db.Pools {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	pools, err := db.Open(db.Options{Path: path, ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })
	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath: path, SnapshotDir: filepath.Join(dir, "snapshots"), AppVersion: "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}
	return pools
}

// seedOverdueTask 造一条已逾期、已开催办的任务。
//
// 项目用 OR IGNORE：一个测试里可能播多条任务，它们共享同一个项目，
// 而 projects 上有「同父级下名称唯一」的约束。
func seedOverdueTask(t *testing.T, pools *db.Pools, id, endDate, tz, nudgeLocal string) {
	t.Helper()
	ts := time.Now().UTC().Format(time.RFC3339)
	_, err := pools.Write().Exec(`INSERT OR IGNORE INTO projects
		(id, name, is_inbox, sort_order, version, created_at, updated_at)
		VALUES ('p1','测试项目',0,0,1,?,?)`, ts, ts)
	if err != nil {
		t.Fatalf("建项目: %v", err)
	}
	// start_kind 留空表示「没排开始时间」——0001 的 CHECK 只允许
	// date / date_time，用 'none' 会违反约束。
	_, err = pools.Write().Exec(`INSERT INTO tasks
		(id, project_id, title, body, status, priority, end_kind,
		 end_date, end_tz, estimate_minutes, version, created_at, updated_at,
		 nudge_enabled, nudge_local)
		VALUES (?, 'p1', '逾期任务', '', 'not_started', 0, 'date',
		 ?, ?, 0, 1, ?, ?, 1, ?)`,
		id, endDate, tz, ts, ts, nudgeLocal)
	if err != nil {
		t.Fatalf("建任务: %v", err)
	}
}

// TestNudgeSourceQuery 确认催办查询的 SQL 在真库上跑得通。
//
// 这条测试的价值就是它会挡住「列名写错」这类只有运行时才暴露的错误。
func TestNudgeSourceQuery(t *testing.T) {
	pools := newTestPools(t)
	// 三天前到期，本地催办时刻 09:00。
	seedOverdueTask(t, pools, "t1", "2026-11-25", "Asia/Shanghai", "09:00")

	src := &nudgeSource{pools: pools, channels: func(string) []string { return nil }}
	// 用中午的时刻：已过 09:00。
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) // 北京 20:00
	cands, err := src.DueForNudge(now)
	if err != nil {
		t.Fatalf("催办查询失败（很可能是 SQL 列名或条件写错）: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("应查出 1 条待催办任务，得到 %d", len(cands))
	}
	if cands[0].TaskID != "t1" || cands[0].Title != "逾期任务" {
		t.Errorf("字段没对上: %+v", cands[0])
	}
	if cands[0].DueAt == "" {
		t.Error("应给出截止时刻，通知正文要用它")
	}
}

// TestNudgeSourceSkipsNotDueYet 确认今天还没到催办时刻时不催。
func TestNudgeSourceSkipsNotDueYet(t *testing.T) {
	pools := newTestPools(t)
	seedOverdueTask(t, pools, "t1", "2026-11-25", "Asia/Shanghai", "09:00")

	src := &nudgeSource{pools: pools, channels: func(string) []string { return nil }}
	// 北京 07:00，还没到 09:00。
	now := time.Date(2026, 11, 27, 23, 0, 0, 0, time.UTC)
	cands, err := src.DueForNudge(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Errorf("还没到催办时刻不该催，得到 %d 条", len(cands))
	}
}

// TestNudgeSourceSkipsNotOverdue 确认今天到期的任务还不算逾期。
//
// 日期精度的截止是「那一天结束时」。按当天零点算会让用户
// 在到期日一早就收到「已逾期」，而实际还有一整天。
func TestNudgeSourceSkipsNotOverdue(t *testing.T) {
	pools := newTestPools(t)
	seedOverdueTask(t, pools, "t1", "2026-11-28", "Asia/Shanghai", "09:00")

	src := &nudgeSource{pools: pools, channels: func(string) []string { return nil }}
	now := time.Date(2026, 11, 28, 4, 0, 0, 0, time.UTC) // 北京 12:00，到期日当天
	cands, err := src.DueForNudge(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Errorf("到期日当天不该算逾期，得到 %d 条", len(cands))
	}
}

// TestNudgeSourceSkipsCompletedAndCanceled 确认完成或取消后停止催办。
//
// 这正是需求 AC-08 的「取消任务后停止催办」。
func TestNudgeSourceSkipsCompletedAndCanceled(t *testing.T) {
	pools := newTestPools(t)
	seedOverdueTask(t, pools, "t1", "2026-11-25", "Asia/Shanghai", "09:00")
	seedOverdueTask(t, pools, "t2", "2026-11-25", "Asia/Shanghai", "09:00")
	if _, err := pools.Write().Exec(
		`UPDATE tasks SET status = 'completed' WHERE id = 't1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pools.Write().Exec(
		`UPDATE tasks SET status = 'canceled' WHERE id = 't2'`); err != nil {
		t.Fatal(err)
	}

	src := &nudgeSource{pools: pools, channels: func(string) []string { return nil }}
	cands, err := src.DueForNudge(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Errorf("完成或取消后应停止催办，得到 %d 条", len(cands))
	}
}

// TestNudgeSourceSkipsTrashed 确认回收站里的任务不催办。
func TestNudgeSourceSkipsTrashed(t *testing.T) {
	pools := newTestPools(t)
	seedOverdueTask(t, pools, "t1", "2026-11-25", "Asia/Shanghai", "09:00")
	if _, err := pools.Write().Exec(
		`UPDATE tasks SET deleted_at = ? WHERE id = 't1'`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	src := &nudgeSource{pools: pools, channels: func(string) []string { return nil }}
	cands, err := src.DueForNudge(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Errorf("回收站里的任务不该催办，得到 %d 条", len(cands))
	}
}

// TestNudgeJobInsertWithNullReminder 确认催办作业能插进真库。
//
// 这条挡的是「往 NOT NULL 外键里塞空串」这类错误：
// 外键是开着的，空串指向不存在的 reminders 记录，插入会直接失败。
func TestNudgeJobInsertWithNullReminder(t *testing.T) {
	pools := newTestPools(t)
	seedOverdueTask(t, pools, "t1", "2026-11-25", "Asia/Shanghai", "09:00")

	store := &nudgeStore{pools: pools, now: func() time.Time {
		return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	}}
	jobID, err := store.CreateNudgeJob(dispatchCandidate("t1"), "inapp", `{"title":"逾期任务"}`)
	if err != nil {
		t.Fatalf("催办作业插入失败: %v", err)
	}
	if jobID == "" {
		t.Fatal("应返回作业编号")
	}

	var reminderID *string
	var resourceID, channel, dedupe string
	err = pools.Read().QueryRow(`SELECT reminder_id, resource_id, channel, dedupe_key
		FROM reminder_jobs WHERE id = ?`, jobID).
		Scan(&reminderID, &resourceID, &channel, &dedupe)
	if err != nil {
		t.Fatalf("读回作业: %v", err)
	}
	if reminderID != nil {
		t.Errorf("催办作业的 reminder_id 应为 NULL，得到 %q", *reminderID)
	}
	if resourceID != "t1" || channel != "inapp" {
		t.Errorf("字段不对: resource=%s channel=%s", resourceID, channel)
	}
	// 去重键必须带本地日期，否则「每天催一次」会变成「只催一次」。
	if !strings.Contains(dedupe, "2026-11-28") {
		t.Errorf("去重键应含本地日期，得到 %q", dedupe)
	}
}

// TestNudgeDedupeSameDay 确认同一天不会重复建作业。
func TestNudgeDedupeSameDay(t *testing.T) {
	pools := newTestPools(t)
	seedOverdueTask(t, pools, "t1", "2026-11-25", "Asia/Shanghai", "09:00")

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store := &nudgeStore{pools: pools, now: func() time.Time { return now }}

	if _, err := store.CreateNudgeJob(dispatchCandidate("t1"), "inapp", `{}`); err != nil {
		t.Fatal(err)
	}
	done, err := store.AlreadyNudged("t1", "2026-11-28")
	if err != nil {
		t.Fatalf("去重查询失败: %v", err)
	}
	if !done {
		t.Fatal("同一天的催办应被识别为已发")
	}

	// 再插一次：靠 UNIQUE(dedupe_key) 挡掉，不应报错也不应多一行。
	if _, err := store.CreateNudgeJob(dispatchCandidate("t1"), "inapp", `{}`); err != nil {
		t.Fatalf("重复建作业不该报错: %v", err)
	}
	var n int
	if err := pools.Read().QueryRow(
		`SELECT COUNT(*) FROM reminder_jobs WHERE resource_id = 't1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("同一天同一渠道应只有 1 条作业，得到 %d", n)
	}

	// 第二天应当可以再建。
	store.now = func() time.Time { return now.Add(24 * time.Hour) }
	done, err = store.AlreadyNudged("t1", "2026-11-29")
	if err != nil {
		t.Fatal(err)
	}
	if done {
		t.Error("第二天应还没催过")
	}
}

// TestNudgeChannelsParsing 确认项目上的渠道串被正确解析。
func TestNudgeChannelsParsing(t *testing.T) {
	pools := newTestPools(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := pools.Write().Exec(`INSERT INTO projects
		(id, name, is_inbox, sort_order, version, created_at, updated_at, nudge_channels)
		VALUES ('p1','项目',0,0,1,?,?,'dingtalk, email ,bogus;feishu')`,
		ts, ts); err != nil {
		t.Fatal(err)
	}

	s := &Server{pools: pools}
	got := s.channelsForProject("p1")
	want := []string{"dingtalk", "email", "feishu"}
	if len(got) != len(want) {
		t.Fatalf("应解析出 %d 个渠道，得到 %v", len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个应为 %s，得到 %s", i, want[i], got[i])
		}
	}
	// 未配置的任务返回空，由催办回退到站内通知。
	if got := s.channelsForProject(""); got != nil {
		t.Errorf("空项目号应返回 nil，得到 %v", got)
	}
}

// TestDueInstantDatePrecision 确认日期精度的截止是次日零点。
func TestDueInstantDatePrecision(t *testing.T) {
	got, ok := dueInstant("2026-11-28", "", "Asia/Shanghai")
	if !ok {
		t.Fatal("应能解析")
	}
	// 2026-11-29 00:00 北京时间 = 2026-11-28 16:00 UTC
	want := time.Date(2026, 11, 28, 16, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("日期精度截止应为次日零点，得到 %s（期望 %s）",
			got.UTC(), want)
	}
}

// TestPassedLocalClock 确认催办时刻判断。
func TestPassedLocalClock(t *testing.T) {
	// 北京 09:30
	now := time.Date(2026, 11, 28, 1, 30, 0, 0, time.UTC)
	if !passedLocalClock(now, "Asia/Shanghai", "09:00") {
		t.Error("09:30 已过 09:00，应催")
	}
	if passedLocalClock(now, "Asia/Shanghai", "10:00") {
		t.Error("09:30 未过 10:00，不该催")
	}
	// 时区无效时选择「催」而不是「不催」：催多了用户能关掉，
	// 催漏了（因为一个时区字符串写错就永远收不到）用户只会以为坏了。
	if !passedLocalClock(now, "Bad/Zone", "09:00") {
		t.Error("无效时区应照催而不是永不催办")
	}
	// 催办时刻本身写错时同理。
	if !passedLocalClock(now, "Asia/Shanghai", "not-a-clock") {
		t.Error("无效的催办时刻应照催")
	}
}

// dispatchCandidate 造一个催办候选。
func dispatchCandidate(taskID string) dispatch.NudgeCandidate {
	return dispatch.NudgeCandidate{
		TaskID: taskID, ProjectID: "p1", Title: "逾期任务",
		TimeZone: "Asia/Shanghai",
	}
}
