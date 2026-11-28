package worklog_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
	"github.com/dreamstation625/ToDoListCloud/internal/worklog"
)

type env struct {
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

	return &env{
		logs:    worklog.NewStore(pools, loc),
		tasks:   task.NewStore(pools),
		pools:   pools,
		inboxID: "inbox",
		loc:     loc,
	}
}

func mkTask(t *testing.T, e *env, title string) task.Task {
	t.Helper()
	out, err := e.tasks.Create(task.CreateInput{Title: title, ProjectID: e.inboxID})
	if err != nil {
		t.Fatalf("建任务 %q: %v", title, err)
	}
	return out
}

func wantCode(t *testing.T, err error, want apierr.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误 %s，实际成功", want)
	}
	var ae *apierr.Error
	if !errors.As(err, &ae) {
		t.Fatalf("期望 apierr.Error，得到 %T: %v", err, err)
	}
	if ae.Code != want {
		t.Fatalf("期望错误码 %s，实际 %s（%v）", want, ae.Code, err)
	}
}

// TestTwoEntriesDifferentDatesSumCorrectly 是 AC-10 的第一句：
// 「同一任务登记不同日期的两笔工时，日汇总与项目总额正确」。
func TestTwoEntriesDifferentDatesSumCorrectly(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "写验收脚本")

	a, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-26", Minutes: 90, Note: "第一天"})
	if err != nil {
		t.Fatalf("登记第一笔: %v", err)
	}
	b, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 45, Note: "第二天"})
	if err != nil {
		t.Fatalf("登记第二笔: %v", err)
	}

	if a.ID == b.ID {
		t.Fatal("两笔工时应各有独立 ID")
	}

	list, err := e.logs.ListByTask(tk.ID)
	if err != nil {
		t.Fatalf("列出工时: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("期望 2 笔，实际 %d", len(list))
	}
	// 排序是「最新日期在前」。
	if list[0].LogDate != "2026-11-27" {
		t.Fatalf("期望第一行是 11-27，实际 %s", list[0].LogDate)
	}

	total, err := e.logs.SumByTask(tk.ID)
	if err != nil {
		t.Fatalf("汇总: %v", err)
	}
	if total != 135 {
		t.Fatalf("任务合计应为 135 分钟，实际 %d", total)
	}

	// 每一笔都该带上 projectId，统计按项目汇总时不必再 JOIN 一次。
	if list[0].ProjectID != e.inboxID {
		t.Fatalf("期望 projectId=%s，实际 %s", e.inboxID, list[0].ProjectID)
	}
}

// TestRejectsNonPositiveMinutes 覆盖「分钟数必须是正整数」。
// 0 会让「登记了几笔」的计数虚高，负数会抵消别人的工时。
func TestRejectsNonPositiveMinutes(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "边界")

	for _, m := range []int{0, -1, -90} {
		_, err := e.logs.Create(worklog.CreateInput{
			TaskID: tk.ID, LogDate: "2026-11-27", Minutes: m})
		wantCode(t, err, apierr.WorklogInvalidMinutes)
	}
}

// TestRejectsOverOneDay 覆盖上限 1440 分钟。
// 只写「必须为正」时，把小时数填进分钟框（8 → 480）没问题，
// 但把 24 小时写成 2400 会静默通过，月汇总就此失真十倍。
func TestRejectsOverOneDay(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "上限")

	_, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 1441})
	wantCode(t, err, apierr.WorklogInvalidMinutes)

	// 边界本身必须允许：1440 分钟是合法的一天。
	if _, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 1440}); err != nil {
		t.Fatalf("1440 分钟应被接受，实际 %v", err)
	}
}

// TestRejectsImpossibleDate 覆盖「格式错」与「日期不存在」两类。
//
// 全部由 time.Parse 一道检查挡住，实测确认（见 validDate 的注释）：
// 2026-02-30 报 day out of range，2026-1-5 报 cannot parse "1-5" as "01"，
// 所以这里既测「不存在的日期」也测「非规范格式」，不需要额外的回写比对。
func TestRejectsImpossibleDate(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "日期")

	bad := []string{
		// 日期不存在
		"2026-02-30", "2026-13-01", "2026-11-31", "2026-02-29", "2026-04-31",
		// 格式不规范
		"2026-1-5", "2026-01-5", "2026-1-05", "20261127", "2026/11/27",
		// 带了时间部分或空格
		"2026-11-27T00:00:00Z", " 2026-11-27", "2026-11-27 ",
	}
	for _, d := range bad {
		_, err := e.logs.Create(worklog.CreateInput{
			TaskID: tk.ID, LogDate: d, Minutes: 30})
		wantCode(t, err, apierr.WorklogInvalidDate)
	}

	// 规范写法必须通过，且存进去的就是原样（前导零不能被吃掉）。
	got, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-01-05", Minutes: 30})
	if err != nil {
		t.Fatalf("规范日期应被接受，实际 %v", err)
	}
	if got.LogDate != "2026-01-05" {
		t.Fatalf("落库日期应保留前导零，实际 %q", got.LogDate)
	}

	// 闰日必须能通过——2024-02-29 合法，2026-02-29 不合法，
	// 两者只差年份，写死「2 月最多 28 天」的实现会在这里露馅。
	if _, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2024-02-29", Minutes: 30}); err != nil {
		t.Fatalf("2024-02-29 是闰日，应被接受，实际 %v", err)
	}
}

// TestDefaultDateIsInstanceToday 确认留空日期时落到实例时区的「今天」。
//
// 用 UTC 判断会在东八区早上 8 点之前写成昨天——这正是 myday 包
// 踩过的同一个坑。
func TestDefaultDateIsInstanceToday(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "默认日期")

	got, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, Minutes: 30})
	if err != nil {
		t.Fatalf("登记: %v", err)
	}

	want := time.Now().In(e.loc).Format("2006-01-02")
	if got.LogDate != want {
		t.Fatalf("期望默认日期 %s，实际 %s", want, got.LogDate)
	}
}

// TestSoftDeletedTaskHidesEntries 确认工时随任务软删一起从统计里消失。
//
// 开发文档 2.1：工时不单独标记删除，跟随所属任务判定。
// 不这么做的话，「本周投入 20 小时」里会混进一个已经删掉的任务。
func TestSoftDeletedTaskHidesEntries(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "会被删掉的任务")

	if _, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 60}); err != nil {
		t.Fatalf("登记: %v", err)
	}

	// 先确认软删前看得见。
	if _, err := e.logs.SumByTask(tk.ID); err != nil {
		t.Fatalf("软删前汇总: %v", err)
	}
	if list, _ := e.logs.ListByTask(tk.ID); len(list) != 1 {
		t.Fatalf("软删前应有 1 笔，实际 %d", len(list))
	}

	if err := e.tasks.Delete(tk.ID, tk.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}

	list, err := e.logs.ListByTask(tk.ID)
	if err != nil {
		t.Fatalf("软删后列表: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("任务进回收站后不应再列出工时，实际 %d 笔", len(list))
	}
	if total, _ := e.logs.SumByTask(tk.ID); total != 0 {
		t.Fatalf("任务进回收站后合计应为 0，实际 %d", total)
	}

	// 但记录本身还在：恢复任务后应当原样回来，不能真的删掉。
	if _, err := e.tasks.Restore(tk.ID); err != nil {
		t.Fatalf("恢复任务: %v", err)
	}
	if list, _ := e.logs.ListByTask(tk.ID); len(list) != 1 {
		t.Fatalf("恢复任务后工时应当回来，实际 %d 笔", len(list))
	}
}

// TestCannotLogOnDeletedTask 确认已删除的任务上不能再登记工时。
// 允许的话，用户会在回收站里看不见的任务上继续堆工时。
func TestCannotLogOnDeletedTask(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "已删除")
	if err := e.tasks.Delete(tk.ID, tk.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}

	_, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 30})
	wantCode(t, err, apierr.TaskNotFound)
}

// TestUpdateRequiresVersion 覆盖乐观锁。
func TestUpdateRequiresVersion(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "改工时")

	got, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 30})
	if err != nil {
		t.Fatalf("登记: %v", err)
	}

	// 用旧版本改两次：第二次必须失败。
	m := 60
	updated, err := e.logs.Update(got.ID, worklog.UpdateInput{Minutes: &m, Version: got.Version})
	if err != nil {
		t.Fatalf("第一次修改: %v", err)
	}
	if updated.Minutes != 60 || updated.Version != got.Version+1 {
		t.Fatalf("修改后应为 60 分钟 v%d，实际 %d 分钟 v%d",
			got.Version+1, updated.Minutes, updated.Version)
	}

	_, err = e.logs.Update(got.ID, worklog.UpdateInput{Minutes: &m, Version: got.Version})
	wantCode(t, err, apierr.VersionConflict)
}

// TestDeleteRemovesEntry 覆盖删除。
func TestDeleteRemovesEntry(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "删工时")

	got, err := e.logs.Create(worklog.CreateInput{
		TaskID: tk.ID, LogDate: "2026-11-27", Minutes: 30})
	if err != nil {
		t.Fatalf("登记: %v", err)
	}

	if err := e.logs.Delete(got.ID, got.Version); err != nil {
		t.Fatalf("删除: %v", err)
	}
	list, _ := e.logs.ListByTask(tk.ID)
	if len(list) != 0 {
		t.Fatalf("删除后应为 0 笔，实际 %d", len(list))
	}
	if total, _ := e.logs.SumByTask(tk.ID); total != 0 {
		t.Fatalf("删除后合计应为 0，实际 %d", total)
	}

	// 再删一次应当报「不存在」，而不是静默成功。
	if err := e.logs.Delete(got.ID, got.Version); !worklog.IsNotFound(err) {
		t.Fatalf("重复删除应返回 not found，实际 %v", err)
	}
}

// TestListReturnsEmptySliceNotNil 确认空列表是 []，不是 null。
//
// 前端对工时数组做 .length/.map；序列化成 null 会在渲染时抛异常，
// 而「这个任务还没登记过工时」是最常见的初始状态。
func TestListReturnsEmptySliceNotNil(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")
	tk := mkTask(t, e, "没登记过")

	list, err := e.logs.ListByTask(tk.ID)
	if err != nil {
		t.Fatalf("列出工时: %v", err)
	}
	if list == nil {
		t.Fatal("空列表必须是 []，不能是 nil（序列化成 null 会让前端崩）")
	}
	if len(list) != 0 {
		t.Fatalf("应为 0 笔，实际 %d", len(list))
	}
}
