package myday_test

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/myday"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

type env struct {
	store   *myday.Store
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
		store:   myday.NewStore(pools, loc),
		tasks:   task.NewStore(pools),
		pools:   pools,
		inboxID: "inbox",
		loc:     loc,
	}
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

// mkWithRange 建一条带计划区间的任务，端点按实例时区的日期给出。
func mkWithRange(t *testing.T, e *env, title, startDate, endDate string) task.Task {
	t.Helper()
	in := task.CreateInput{Title: title, ProjectID: e.inboxID}
	if startDate != "" {
		in.Start = dateValue(startDate, e.loc)
	}
	if endDate != "" {
		in.End = dateValue(endDate, e.loc)
	}
	out, err := e.tasks.Create(in)
	if err != nil {
		t.Fatalf("建任务 %q: %v", title, err)
	}
	return out
}

func dateValue(date string, loc *time.Location) *plan.Value {
	return &plan.Value{Kind: plan.KindDate, Date: date, TZ: loc.String()}
}

// TestTodayUsesInstanceTimeZone 是本包最关键的约定：
// UTC+8 的早上 8 点之前，UTC 日期还是前一天，
// 用 UTC 判断会让用户早晨打开首页时看到昨天的清单。
func TestTodayUsesInstanceTimeZone(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	// 构造一个「UTC 日期与本地日期不同」的时刻：UTC 2026-12-01 20:00
	// 对应上海时间 2026-12-02 04:00。
	utcMoment := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	localDate := utcMoment.In(e.loc).Format("2006-01-02")
	if localDate != "2026-12-02" {
		t.Fatalf("前提算错了，本地日期应为 2026-12-02，实际 %s", localDate)
	}
	if got := utcMoment.UTC().Format("2006-01-02"); got == localDate {
		t.Fatal("这个时刻的 UTC 日期与本地日期相同，测不出问题")
	}

	// 只在这一天有计划的断言：若实现用 UTC 日期，查询 2026-12-02 会查不到。
	if _, err := e.tasks.Create(task.CreateInput{
		Title:     "凌晨的任务",
		ProjectID: e.inboxID,
		Start:     dateValue("2026-12-02", e.loc),
		End:       dateValue("2026-12-02", e.loc),
	}); err != nil {
		t.Fatal(err)
	}

	res, err := e.store.Get(myday.Options{Date: localDate})
	if err != nil {
		t.Fatalf("读取首页: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("本地 2026-12-02 应看到 1 条，实际 %d", len(res.Items))
	}
	if res.Items[0].Title != "凌晨的任务" {
		t.Errorf("内容不符: %q", res.Items[0].Title)
	}
	if res.Date != localDate {
		t.Errorf("返回日期应为 %s，实际 %s", localDate, res.Date)
	}
}

// TestScheduledCoversWholeRange 跨多日的任务在覆盖到的每一天都出现。
func TestScheduledCoversWholeRange(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	mkWithRange(t, e, "三天任务", "2026-12-01", "2026-12-03")

	for _, day := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
		res, err := e.store.Get(myday.Options{Date: day})
		if err != nil {
			t.Fatalf("%s 读首页: %v", day, err)
		}
		if len(res.Items) != 1 {
			t.Errorf("%s 应命中 1 条，实际 %d", day, len(res.Items))
		}
		if res.ScheduledCount != 1 {
			t.Errorf("%s 的 scheduledCount 应为 1，实际 %d", day, res.ScheduledCount)
		}
	}
	for _, day := range []string{"2026-11-30", "2026-12-04"} {
		res, err := e.store.Get(myday.Options{Date: day})
		if err != nil {
			t.Fatalf("%s 读首页: %v", day, err)
		}
		// 只数「排期命中」的，不数逾期。
		//
		// 逾期判定用的是真实 time.Now()，而这里查的是写死的日期。
		// 一旦当前时间越过 2026-12-03，这条任务就同时成为逾期项，
		// 混进 11-30 和 12-04 的结果里——本测试会随着日历翻页莫名其妙变红
		// （2026-12-05 就真的红了）。本测试要验的是「排期覆盖区间」，
		// 逾期是另一条规则的产物，不该参与这里的断言。
		var scheduled int
		for _, it := range res.Items {
			for _, src := range it.Sources {
				if src == myday.SourceScheduled {
					scheduled++
					break
				}
			}
		}
		if scheduled != 0 {
			t.Errorf("%s 不该被排期命中，实际 %d 条", day, scheduled)
		}
	}
}

// TestSingleSidedPlanUsesThatEnd 只填一端时按该端点判断。
func TestSingleSidedPlanUsesThatEnd(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	mkWithRange(t, e, "只有截止", "", "2026-12-05")
	mkWithRange(t, e, "只有开始", "2026-12-06", "")

	for day, want := range map[string]string{"2026-12-05": "只有截止", "2026-12-06": "只有开始"} {
		res, err := e.store.Get(myday.Options{Date: day})
		if err != nil {
			t.Fatal(err)
		}
		// 逾期项按实际时钟合并进首页。这里只验证排期命中的任务。
		var scheduled []string
		for _, item := range res.Items {
			if slices.Contains(item.Sources, myday.SourceScheduled) {
				scheduled = append(scheduled, item.Title)
			}
		}
		if !slices.Equal(scheduled, []string{want}) {
			t.Fatalf("%s 应只命中「%s」，实际 %v", day, want, scheduled)
		}
	}
}

// TestCompletedTasksNotScheduled 已完成与已取消的任务不进入今日任务。
func TestCompletedTasksNotScheduled(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	done := mkWithRange(t, e, "已完成", "2026-12-02", "2026-12-02")
	if _, err := e.tasks.Complete(done.ID); err != nil {
		t.Fatalf("完成任务: %v", err)
	}
	canceled := mkWithRange(t, e, "已取消", "2026-12-02", "2026-12-02")
	if _, err := e.tasks.Cancel(canceled.ID); err != nil {
		t.Fatalf("取消任务: %v", err)
	}

	res, err := e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 0 {
		t.Errorf("完成与取消的任务不应出现，实际 %+v", titles(res.Items))
	}
}

// TestDismissHidesForDayOnly 压制只在当天有效。
//
// 若实现把压制写成永久标记，用户第二天就再也不会看到这条该做的事，
// 而这种「任务凭空消失」最难被发现。
func TestDismissHidesForDayOnly(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	// 一条覆盖三天的任务，压制中间那天。
	tk := mkWithRange(t, e, "连续任务", "2026-12-01", "2026-12-03")

	if err := e.store.Dismiss("2026-12-02", tk.ID); err != nil {
		t.Fatalf("压制: %v", err)
	}

	res, err := e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 0 {
		t.Errorf("当天应被压制，实际 %+v", titles(res.Items))
	}

	// 前一天与后一天都要照常出现。
	for _, day := range []string{"2026-12-01", "2026-12-03"} {
		res, err := e.store.Get(myday.Options{Date: day})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 {
			t.Errorf("%s 不该受压制影响，实际 %d 条", day, len(res.Items))
		}
	}

	// 撤销压制后当天重新出现。
	if err := e.store.ClearDismiss("2026-12-02", tk.ID); err != nil {
		t.Fatalf("撤销压制: %v", err)
	}
	res, err = e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Errorf("撤销压制后应重新出现，实际 %d 条", len(res.Items))
	}
}

// TestPickedIsNotSuppressed 压制作用于「自动出现」，
// 用户手动挑进来的不该被自动规则藏掉。
func TestPickedIsNotSuppressed(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	mkWithRange(t, e, "被手动加入", "2026-12-02", "2026-12-02")
	res, err := e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Items[0].ID

	// 先压制再手动加入：主键相同，(日期, 任务) 的覆盖语义让最后一次操作生效。
	if err := e.store.Dismiss("2026-12-02", id); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Pick("2026-12-02", id); err != nil {
		t.Fatalf("手动加入: %v", err)
	}

	res, err = e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("手动加入后应出现，实际 %d 条", len(res.Items))
	}
	if !res.Items[0].Picked {
		t.Error("应标记为手动加入")
	}
	hasPicked := false
	for _, s := range res.Items[0].Sources {
		if s == myday.SourcePicked {
			hasPicked = true
		}
	}
	if !hasPicked {
		t.Errorf("sources 应包含 picked，实际 %v", res.Items[0].Sources)
	}
}

// TestOverdueLimitTruncatesButCountsAll 首页只放前 N 条，
// 但要给出总数，前端才能显示「查看全部」。
func TestOverdueLimitTruncatesButCountsAll(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	// 造 5 条已过期的任务。截止时间统一用「昨天」，保证无论何时跑都逾期。
	yesterday := time.Now().In(e.loc).AddDate(0, 0, -1)
	past := &plan.Value{
		Kind: plan.KindDateTime,
		At:   yesterday.Format(time.RFC3339),
		TZ:   e.loc.String(),
	}
	for i := 0; i < 5; i++ {
		if _, err := e.tasks.Create(task.CreateInput{
			Title:     "逾期任务",
			ProjectID: e.inboxID,
			End:       past,
		}); err != nil {
			t.Fatalf("建逾期任务: %v", err)
		}
	}

	res, err := e.store.Get(myday.Options{OverdueLimit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.OverdueCount != 2 {
		t.Errorf("首页应只展示 2 条，实际 %d", res.OverdueCount)
	}
	if res.OverdueTotal != 5 {
		t.Errorf("逾期总数应为 5，实际 %d", res.OverdueTotal)
	}
	if !res.HasMoreOverdue {
		t.Error("被截断时 hasMoreOverdue 应为 true")
	}

	// limit 足够大时不截断。
	res, err = e.store.Get(myday.Options{OverdueLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.OverdueCount != 5 || res.HasMoreOverdue {
		t.Errorf("limit=10 应完整返回 5 条且不标记截断，实际 %d / %v",
			res.OverdueCount, res.HasMoreOverdue)
	}
}

// TestSourcesMergeWithoutDuplicates 同一条任务命中多条规则只出现一次，
// 但 sources 保留全部来源，便于界面解释「为什么它在这里」。
func TestSourcesMergeWithoutDuplicates(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	// 今天到期且已过截止点：既属于今日任务，也属于逾期。
	now := time.Now().In(e.loc)
	justPast := now.Add(-2 * time.Hour)
	mkTask := task.CreateInput{
		Title:     "既今日又逾期",
		ProjectID: e.inboxID,
		Start:     dateValue(now.Format("2006-01-02"), e.loc),
		End: &plan.Value{
			Kind: plan.KindDateTime,
			At:   justPast.UTC().Format(time.RFC3339),
			TZ:   e.loc.String(),
		},
	}
	if _, err := e.tasks.Create(mkTask); err != nil {
		t.Fatal(err)
	}

	res, err := e.store.Get(myday.Options{OverdueLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("同一任务应合并成一条，实际 %d", len(res.Items))
	}
	srcs := map[string]bool{}
	for _, s := range res.Items[0].Sources {
		srcs[s] = true
	}
	if !srcs[myday.SourceScheduled] || !srcs[myday.SourceOverdue] {
		t.Errorf("sources 应同时含 scheduled 与 overdue，实际 %v", res.Items[0].Sources)
	}
	if len(res.Items[0].Sources) != 2 {
		t.Errorf("来源不应重复，实际 %v", res.Items[0].Sources)
	}
}

// TestCarryOverOnlyMovesGivenTasks 只搬调用方点名的那些，
// 没传的任务留在原项目不会丢失。
func TestCarryOverOnlyMovesGivenTasks(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	a, err := e.tasks.Create(task.CreateInput{Title: "要搬的", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.tasks.Create(task.CreateInput{Title: "不搬的", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}

	if err := e.store.Pick("2026-12-01", a.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Pick("2026-12-01", b.ID); err != nil {
		t.Fatal(err)
	}

	n, err := e.store.CarryOver("2026-12-01", "2026-12-02", []string{a.ID})
	if err != nil {
		t.Fatalf("搬迁: %v", err)
	}
	if n != 1 {
		t.Errorf("应搬 1 条，实际 %d", n)
	}

	// 昨天的记录保留不动，「昨天我做了哪些」仍然可查。
	res, err := e.store.Get(myday.Options{Date: "2026-12-01"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 {
		t.Errorf("昨天的记录应保留 2 条，实际 %d", len(res.Items))
	}

	// 今天只有被点名的那条。
	res, err = e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != a.ID {
		t.Errorf("今天应只有被点名的那条，实际 %+v", titles(res.Items))
	}

	// 任务本身在项目里都还在，一条没丢。
	list, err := e.tasks.List(task.ListFilter{ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 {
		t.Errorf("任务不该因搬迁而减少，实际 %d", list.Total)
	}
}

// TestCarryOverRejectsUnpicked 这个接口不能变成「任意任务随便塞进今天」的后门。
func TestCarryOverRejectsUnpicked(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tk, err := e.tasks.Create(task.CreateInput{Title: "从没加过", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}

	n, err := e.store.CarryOver("2026-12-01", "2026-12-02", []string{tk.ID})
	if err != nil {
		t.Fatalf("搬迁: %v", err)
	}
	if n != 0 {
		t.Errorf("没手动加入过的任务不该被搬，实际搬了 %d 条", n)
	}
}

// TestCarriedOverHintForYesterdayLeftovers 前一天手动加入且仍未完成的任务
// 在新的一天提示一次，但只做提示、不搬动数据。
func TestCarriedOverHintForYesterdayLeftovers(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tk, err := e.tasks.Create(task.CreateInput{Title: "昨天没做完", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Pick("2026-12-01", tk.ID); err != nil {
		t.Fatal(err)
	}

	res, err := e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CarriedOver) != 1 {
		t.Fatalf("应提示 1 条，实际 %d", len(res.CarriedOver))
	}
	if res.CarriedOver[0].ID != tk.ID {
		t.Errorf("提示的任务不符: %+v", res.CarriedOver[0].ID)
	}

	// 忽略之后就不再提示：今天手动加入过它，不该再劝一次。
	if err := e.store.Pick("2026-12-02", tk.ID); err != nil {
		t.Fatal(err)
	}
	res, err = e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CarriedOver) != 0 {
		t.Errorf("今天已加入过就不该再提示，实际 %d 条", len(res.CarriedOver))
	}

	// 已完成的也不提示。
	tk2, err := e.tasks.Create(task.CreateInput{Title: "昨天做完了", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Pick("2026-12-01", tk2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tasks.Complete(tk2.ID); err != nil {
		t.Fatal(err)
	}
	res, err = e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range res.CarriedOver {
		if it.ID == tk2.ID {
			t.Error("已完成的任务不该出现在跨日提示里")
		}
	}
}

// TestPickMissingTaskReturns404 明确 404，而不是让外键在插入时才报错。
func TestPickMissingTaskReturns404(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	wantCode(t, e.store.Pick("2026-12-02", "nope"), apierr.TaskNotFound)
	wantCode(t, e.store.Dismiss("2026-12-02", "nope"), apierr.TaskNotFound)
}

// TestUnpickKeepsTask 移出清单只撤记录，任务仍在原项目。
func TestUnpickKeepsTask(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tk, err := e.tasks.Create(task.CreateInput{Title: "移出后还在", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Pick("2026-12-02", tk.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Unpick("2026-12-02", tk.ID); err != nil {
		t.Fatalf("移出: %v", err)
	}

	res, err := e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 0 {
		t.Errorf("移出后首页不该再有它，实际 %d 条", len(res.Items))
	}
	if _, err := e.tasks.Get(tk.ID); err != nil {
		t.Errorf("任务本身应仍在: %v", err)
	}
}

// TestDeletedTaskSkippedWithoutFailing 任务被删后首页不该整体失败。
func TestDeletedTaskSkippedWithoutFailing(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	tk, err := e.tasks.Create(task.CreateInput{Title: "会被删掉", ProjectID: e.inboxID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Pick("2026-12-02", tk.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.tasks.Delete(tk.ID, tk.Version); err != nil {
		t.Fatal(err)
	}

	res, err := e.store.Get(myday.Options{Date: "2026-12-02"})
	if err != nil {
		t.Fatalf("已删除任务不该让首页失败: %v", err)
	}
	if len(res.Items) != 0 {
		t.Errorf("已删除任务不该出现，实际 %d 条", len(res.Items))
	}
}

// TestInvalidDateRejected 覆盖日期格式校验。
func TestInvalidDateRejected(t *testing.T) {
	e := newEnv(t, "Asia/Shanghai")

	for _, bad := range []string{"2026/12/02", "2026-12-02T00:00:00Z", "12-02-2026"} {
		_, err := e.store.Get(myday.Options{Date: bad})
		wantCode(t, err, apierr.InvalidArgument)
	}
}

// TestDayBoundsAcrossDST 逐日推算而不是加减 24 小时：
// 夏令时切换日只有 23 或 25 小时，用固定 24 小时会让边界落错一天。
func TestDayBoundsAcrossDST(t *testing.T) {
	// 美东 2026-03-08 是夏令时开始日（只有 23 小时）。
	e := newEnv(t, "America/New_York")

	d := time.Date(2026, 3, 8, 0, 0, 0, 0, e.loc)
	next := d.AddDate(0, 0, 1)
	hours := next.Sub(d).Hours()
	if hours != 23 {
		t.Fatalf("前提算错了，2026-03-08 应只有 23 小时，实际 %.0f", hours)
	}

	// 该日建的任务必须只出现在该日，不漏到前后天。
	//
	// 只看 scheduled 来源：2026-03 早已过去，这条任务同时也是逾期的，
	// 而逾期不按当天窗口判断，所以它会出现在任何一天的首页里。
	mkWithRange(t, e, "夏令时当天的任务", "2026-03-08", "2026-03-08")

	for _, day := range []string{"2026-03-07", "2026-03-08", "2026-03-09"} {
		res, err := e.store.Get(myday.Options{Date: day})
		if err != nil {
			t.Fatalf("%s 读首页: %v", day, err)
		}
		want := 0
		if day == "2026-03-08" {
			want = 1
		}
		if got := countScheduled(res.Items); got != want {
			t.Errorf("%s 应有 %d 条计划命中，实际 %d", day, want, got)
		}
	}
}

// countScheduled 只数命中「今日任务」规则的条目。
// 逾期任务不按当天窗口判断，会出现在任何一天的首页里，统计时要排除。
func countScheduled(items []myday.Item) int {
	n := 0
	for _, it := range items {
		for _, s := range it.Sources {
			if s == myday.SourceScheduled {
				n++
				break
			}
		}
	}
	return n
}

func titles(items []myday.Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Title)
	}
	return out
}
