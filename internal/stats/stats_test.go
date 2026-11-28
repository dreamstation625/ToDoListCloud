package stats_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/stats"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
	"github.com/dreamstation625/ToDoListCloud/internal/worklog"
)

type env struct {
	stats   *stats.Store
	logs    *worklog.Store
	tasks   *task.Store
	pools   *db.Pools
	inboxID string
	loc     *time.Location
}

func newEnv(t *testing.T, zone string) *env {
	t.Helper()

	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatalf("加载时区 %s: %v", zone, err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	pools, err := db.Open(db.Options{Path: path, ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      path,
		SnapshotDir: filepath.Join(dir, "snapshots"),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}

	ts := "2026-11-27T00:00:00Z"
	if _, err := pools.Write().Exec(
		`INSERT INTO users(id, username, password_hash, created_at, updated_at)
		 VALUES (1,'owner','x',?,?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := pools.Write().Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES ('inbox', NULL, ?, 1, 0, 1, ?, ?)`, project.InboxName, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := pools.Write().Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES ('p1', NULL, '项目一', 0, 1, 1, ?, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}

	return &env{
		stats:   stats.NewStore(pools, loc),
		logs:    worklog.NewStore(pools, loc),
		tasks:   task.NewStore(pools),
		pools:   pools,
		inboxID: "inbox",
		loc:     loc,
	}
}

func dateValue(date string, loc *time.Location) *plan.Value {
	return &plan.Value{Kind: plan.KindDate, Date: date, TZ: loc.String()}
}

func mkTask(t *testing.T, e *env, project, title, dueDate string) task.Task {
	t.Helper()
	in := task.CreateInput{Title: title, ProjectID: project}
	if dueDate != "" {
		in.End = dateValue(dueDate, e.loc)
	}
	out, err := e.tasks.Create(in)
	if err != nil {
		t.Fatalf("建任务 %q: %v", title, err)
	}
	return out
}

// TestCancelledIsNeitherOpenNorCompleted 是 AC-10 里「已取消」这一类的口径。
//
// 取消是独立状态：
//   - 算进完成 → 完成率虚高
//   - 算进未完成 → 「待办还有 N 项」里躺着用户主动放弃的东西
func TestCancelledIsNeitherOpenNorCompleted(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	a := mkTask(t, e, e.inboxID, "会取消的", "")
	b := mkTask(t, e, e.inboxID, "正常待办", "")
	if _, err := e.tasks.Cancel(a.ID); err != nil {
		t.Fatalf("取消任务: %v", err)
	}

	sum, err := e.stats.Summary("", "")
	if err != nil {
		t.Fatalf("概览: %v", err)
	}

	if sum.Total != 2 {
		t.Fatalf("总数应含已取消，期望 2，实际 %d", sum.Total)
	}
	if sum.Canceled != 1 {
		t.Fatalf("已取消应为 1，实际 %d", sum.Canceled)
	}
	if sum.Open != 1 {
		t.Fatalf("未完成不应含已取消，期望 1，实际 %d", sum.Open)
	}
	if sum.Completed != 0 {
		t.Fatalf("已取消不算完成，期望 0，实际 %d", sum.Completed)
	}
	_ = b

	// 完成率的分母要排除已取消，否则「放弃了 10 项」会显示成效率下降。
	cmp, err := e.stats.Completion("", "")
	if err != nil {
		t.Fatalf("完成率: %v", err)
	}
	if cmp.Overall != 0 {
		t.Fatalf("一个未完成 + 一个取消，完成率应为 0，实际 %v", cmp.Overall)
	}
}

// TestTaskWithoutDueIsNotOverdue 是「无截止」这一类的口径。
//
// 没有截止时间的任务永远不逾期——它没有「应该做完的时刻」，
// 把它算进逾期会让逾期数字随「随手记下的事」一起膨胀。
func TestTaskWithoutDueIsNotOverdue(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	mkTask(t, e, e.inboxID, "没有截止", "")
	mkTask(t, e, e.inboxID, "截止在昨天", "2020-01-01")

	sum, err := e.stats.Summary("", "")
	if err != nil {
		t.Fatalf("概览: %v", err)
	}
	if sum.Total != 2 {
		t.Fatalf("总数期望 2，实际 %d", sum.Total)
	}
	if sum.WithDue != 1 {
		t.Fatalf("有截止的应为 1，实际 %d", sum.WithDue)
	}
	if sum.Overdue != 1 {
		t.Fatalf("只有过了截止日期的才算逾期，期望 1，实际 %d", sum.Overdue)
	}
}

// TestCompletedTaskNotOverdue 确认完成后不再逾期。
//
// 与 task 包的判定一致：逾期只对未完成的任务有意义。
func TestCompletedTaskNotOverdue(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tk := mkTask(t, e, e.inboxID, "早该做完但做完了", "2020-01-01")
	if _, err := e.tasks.Complete(tk.ID); err != nil {
		t.Fatalf("完成任务: %v", err)
	}

	sum, err := e.stats.Summary("", "")
	if err != nil {
		t.Fatalf("概览: %v", err)
	}
	if sum.Overdue != 0 {
		t.Fatalf("已完成不应算逾期，实际 %d", sum.Overdue)
	}
	if sum.Completed != 1 {
		t.Fatalf("已完成应为 1，实际 %d", sum.Completed)
	}
}

// TestOnTimeUsesCompletionSnapshot 是最容易做错的一条：
// 「按时完成」必须比完成时的截止快照，而不是当前截止时间。
//
// 场景：截止 2020-01-01 的任务在逾期状态下完成（迟到），
// 之后用户把截止改到 2030 年。此时看当前截止是「按时」，
// 但事实是它当时迟到了。开发文档 2 节明确规定按当时的快照算。
func TestOnTimeUsesCompletionSnapshot(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tk := mkTask(t, e, e.inboxID, "迟到的任务", "2020-01-01")
	done, err := e.tasks.Complete(tk.ID)
	if err != nil {
		t.Fatalf("完成任务: %v", err)
	}
	if done.CompletedDueAt == nil {
		t.Fatal("完成时应写入截止快照")
	}

	// 完成后改期到很远的将来。
	// UpdateInput.End 是 **plan.Value：外层 nil 表示「不改」，内层 nil 表示
	// 「清空」，所以这里要先取地址再传。
	future := "2030-01-01"
	fv := dateValue(future, e.loc)
	if _, err := e.tasks.Update(task.UpdateInput{
		ID: tk.ID, End: &fv, Version: done.Version,
	}); err != nil {
		t.Fatalf("改期: %v", err)
	}

	sum, err := e.stats.Summary("", "")
	if err != nil {
		t.Fatalf("概览: %v", err)
	}
	if sum.Late != 1 || sum.OnTime != 0 {
		t.Fatalf("当时迟到的任务改期后仍应算迟到，实际 onTime=%d late=%d",
			sum.OnTime, sum.Late)
	}
}

// TestWorkMinutesSumInWindow 覆盖工时进入统计。
func TestWorkMinutesSumInWindow(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, e.inboxID, "有工时的任务", "")

	today := time.Now().In(e.loc).Format("2006-01-02")
	for _, m := range []int{30, 45} {
		if _, err := e.logs.Create(worklog.CreateInput{
			TaskID: tk.ID, LogDate: today, Minutes: m}); err != nil {
			t.Fatalf("登记工时: %v", err)
		}
	}

	sum, err := e.stats.Summary("", "")
	if err != nil {
		t.Fatalf("概览: %v", err)
	}
	if sum.WorkMinutes != 75 {
		t.Fatalf("工时合计期望 75，实际 %d", sum.WorkMinutes)
	}

	// 软删任务后，它的工时不应再计入统计。
	if err := e.tasks.Delete(tk.ID, tk.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}
	sum2, err := e.stats.Summary("", "")
	if err != nil {
		t.Fatalf("软删后概览: %v", err)
	}
	if sum2.WorkMinutes != 0 {
		t.Fatalf("任务进回收站后工时不应计入，实际 %d", sum2.WorkMinutes)
	}
	if sum2.Total != 0 {
		t.Fatalf("任务进回收站后不应计入总数，实际 %d", sum2.Total)
	}
}

// TestTrendFillsEmptyBuckets 确认空桶补 0 而不是省略。
//
// 中间少一天会让前端折线把两端直接连起来，看起来像「那天有数据」。
func TestTrendFillsEmptyBuckets(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	mkTask(t, e, e.inboxID, "随便一条", "")

	// 用固定窗口避开「今天」的不确定性：5 天窗口，应有 5 个桶。
	tr, err := e.stats.Trend("2026-11-01", "2026-11-06", "day")
	if err != nil {
		t.Fatalf("趋势: %v", err)
	}
	if len(tr.Buckets) != 5 {
		t.Fatalf("5 天窗口应有 5 个桶，实际 %d", len(tr.Buckets))
	}
	if tr.Buckets[0].Date != "2026-11-01" {
		t.Fatalf("首个桶应是 2026-11-01，实际 %s", tr.Buckets[0].Date)
	}
	if tr.Buckets[4].Date != "2026-11-05" {
		t.Fatalf("末个桶应是 2026-11-05（To 不含），实际 %s", tr.Buckets[4].Date)
	}

	// 每个桶的三个数字都必须存在且为 0（不是缺字段）。
	for _, b := range tr.Buckets {
		if b.Created != 0 || b.Completed != 0 || b.WorkMinutes != 0 {
			t.Fatalf("空桶 %s 应全为 0，实际 %+v", b.Date, b)
		}
	}
}

// TestTrendWeekAlignsToMonday 确认按周聚合对齐到周一。
//
// 2026-11-01 是周日。若按「周日是一周起点」实现，这个窗口的第一桶
// 会是 11-01 而不是 10-26（它的周一），于是「本周」的含义前后不一致。
func TestTrendWeekAlignsToMonday(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tr, err := e.stats.Trend("2026-11-01", "2026-11-15", "week")
	if err != nil {
		t.Fatalf("趋势: %v", err)
	}
	if len(tr.Buckets) == 0 {
		t.Fatal("周趋势不该为空")
	}
	// 11-01 是周日，它所属周的周一是 10-26。
	if tr.Buckets[0].Date != "2026-10-26" {
		t.Fatalf("周桶应对齐到周一 2026-10-26，实际 %s", tr.Buckets[0].Date)
	}
	// 每个后续桶都相差 7 天。
	for i := 1; i < len(tr.Buckets); i++ {
		prev, _ := time.Parse("2006-01-02", tr.Buckets[i-1].Date)
		cur, _ := time.Parse("2006-01-02", tr.Buckets[i].Date)
		if cur.Sub(prev) != 7*24*time.Hour {
			t.Fatalf("桶 %d 与上一个相差应为 7 天，实际 %v", i, cur.Sub(prev))
		}
	}
}

// TestTrendRejectsBadUnit 确认非法粒度被拒，而不是静默当成 day。
func TestTrendRejectsBadUnit(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	if _, err := e.stats.Trend("", "", "month"); err == nil {
		t.Fatal("unit=month 应被拒绝")
	}
}

// TestRangeRejectsInverted 确认窗口顺序校验。
func TestRangeRejectsInverted(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	if _, err := e.stats.Summary("2026-11-10", "2026-11-01"); err == nil {
		t.Fatal("起始晚于结束应被拒绝")
	}
	if _, err := e.stats.Summary("2026-11-01", "2026-11-01"); err == nil {
		t.Fatal("空窗口应被拒绝")
	}
}

// TestRangeRejectsTooWide 确认 366 天上限。
//
// 不设上限时，一次「2020 年到现在」的按日趋势会返回两千多个桶，
// 前端画不出来、请求也慢，而用户真正想看的就是最近这段。
func TestRangeRejectsTooWide(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	if _, err := e.stats.Summary("2020-01-01", "2026-11-01"); err == nil {
		t.Fatal("超过 366 天的窗口应被拒绝")
	}
}

// TestWorkloadByProject 覆盖工时负载。
func TestWorkloadByProject(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	a := mkTask(t, e, "p1", "项目一的任务", "")
	b := mkTask(t, e, e.inboxID, "收件箱的任务", "")
	today := time.Now().In(e.loc).Format("2006-01-02")

	if _, err := e.logs.Create(worklog.CreateInput{
		TaskID: a.ID, LogDate: today, Minutes: 120}); err != nil {
		t.Fatalf("登记: %v", err)
	}
	if _, err := e.logs.Create(worklog.CreateInput{
		TaskID: b.ID, LogDate: today, Minutes: 30}); err != nil {
		t.Fatalf("登记: %v", err)
	}

	w, err := e.stats.Workload("", "")
	if err != nil {
		t.Fatalf("负载: %v", err)
	}
	if w.Total != 150 {
		t.Fatalf("合计期望 150，实际 %d", w.Total)
	}
	if len(w.ByProject) != 2 {
		t.Fatalf("应有两个项目，实际 %d", len(w.ByProject))
	}
	// 降序：项目一 120 在前。
	if w.ByProject[0].Minutes != 120 || w.ByProject[0].ProjectName != "项目一" {
		t.Fatalf("首个项目应是「项目一」120 分钟，实际 %+v", w.ByProject[0])
	}
	// 项目名必须填上，否则热力图的图例是一串 ID。
	if w.ByProject[0].ProjectName == "" {
		t.Fatal("应带上项目名")
	}
}

// TestEmptyResultsAreSlicesNotNil 确认所有列表字段是 []，不是 null。
func TestEmptyResultsAreSlicesNotNil(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tr, err := e.stats.Trend("2026-11-01", "2026-11-02", "day")
	if err != nil {
		t.Fatalf("趋势: %v", err)
	}
	if tr.Buckets == nil {
		t.Fatal("buckets 必须是 []，不能是 nil")
	}

	cmp, err := e.stats.Completion("", "")
	if err != nil {
		t.Fatalf("完成率: %v", err)
	}
	if cmp.Projects == nil {
		t.Fatal("projects 必须是 []，不能是 nil")
	}

	w, err := e.stats.Workload("", "")
	if err != nil {
		t.Fatalf("负载: %v", err)
	}
	if w.ByProject == nil || w.Cells == nil {
		t.Fatal("byProject / cells 必须是 []，不能是 nil")
	}
}
