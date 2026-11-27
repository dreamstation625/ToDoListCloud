package task_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

type env struct {
	store    *task.Store
	projects *project.Store
	pools    *db.Pools
	inboxID  string
}

func newEnv(t *testing.T) *env {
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
		store:    task.NewStore(pools),
		projects: project.NewStore(pools),
		pools:    pools,
		inboxID:  "inbox",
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
		t.Fatalf("期望 %s，得到 %s（%s）", want, ae.Code, ae.Message)
	}
}

func datePlan(t *testing.T, d string) *plan.Value {
	t.Helper()
	v, err := plan.Parse(plan.KindDate, d, "", "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return &v
}

func TestTitleOnlyCreateLandsInInbox(t *testing.T) {
	e := newEnv(t)

	got, err := e.store.Create(task.CreateInput{Title: "  只填标题  "})
	if err != nil {
		t.Fatalf("新建: %v", err)
	}
	if got.ProjectID != e.inboxID {
		t.Errorf("省略项目应归入收件箱，得到 %s", got.ProjectID)
	}
	if got.Title != "只填标题" {
		t.Errorf("标题应去掉首尾空白，得到 %q", got.Title)
	}
	if got.Status != task.StatusNotStarted {
		t.Errorf("初始状态应为待开始，得到 %s", got.Status)
	}
	if got.Version != 1 {
		t.Errorf("初始版本应为 1，得到 %d", got.Version)
	}

	// 空标题必须拒绝。
	_, err = e.store.Create(task.CreateInput{Title: "   "})
	wantCode(t, err, apierr.TaskTitleRequired)
}

func TestSubtaskIsSingleLevel(t *testing.T) {
	e := newEnv(t)

	parent, _ := e.store.Create(task.CreateInput{Title: "父任务"})
	child, err := e.store.Create(task.CreateInput{Title: "子任务", ParentID: &parent.ID})
	if err != nil {
		t.Fatalf("建一级子任务: %v", err)
	}
	if child.ParentID == nil || *child.ParentID != parent.ID {
		t.Fatal("子任务的父级设置错误")
	}

	// 二级子任务必须拒绝。
	_, err = e.store.Create(task.CreateInput{Title: "孙任务", ParentID: &child.ID})
	wantCode(t, err, apierr.TaskNestedSubtask)

	// 父任务详情能看到子任务完成数。
	detail, err := e.store.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.ChildCount != 1 || detail.DoneChildCount != 0 {
		t.Errorf("子任务统计错误: %d/%d", detail.DoneChildCount, detail.ChildCount)
	}
	if _, err := e.store.Complete(child.ID); err != nil {
		t.Fatal(err)
	}
	detail, _ = e.store.Get(parent.ID)
	if detail.DoneChildCount != 1 {
		t.Errorf("完成后已完成子任务数应为 1，得到 %d", detail.DoneChildCount)
	}
}

func TestParentAndChildMustShareProject(t *testing.T) {
	e := newEnv(t)

	p1, _ := e.projects.Create(project.CreateInput{Name: "项目一"})
	p2, _ := e.projects.Create(project.CreateInput{Name: "项目二"})

	parent, _ := e.store.Create(task.CreateInput{Title: "父", ProjectID: p1.ID})

	// 父子跨项目应拒绝。
	_, err := e.store.Create(task.CreateInput{
		Title: "子", ProjectID: p2.ID, ParentID: &parent.ID,
	})
	wantCode(t, err, apierr.TaskParentCrossProject)
}

func TestMovingParentCarriesChildren(t *testing.T) {
	e := newEnv(t)

	p1, _ := e.projects.Create(project.CreateInput{Name: "源项目"})
	p2, _ := e.projects.Create(project.CreateInput{Name: "目标项目"})

	parent, _ := e.store.Create(task.CreateInput{Title: "父", ProjectID: p1.ID})
	child, _ := e.store.Create(task.CreateInput{Title: "子", ProjectID: p1.ID, ParentID: &parent.ID})

	moved, err := e.store.Update(task.UpdateInput{
		ID: parent.ID, ProjectID: &p2.ID, Version: parent.Version,
	})
	if err != nil {
		t.Fatalf("移动父任务: %v", err)
	}
	if moved.ProjectID != p2.ID {
		t.Errorf("父任务应移到目标项目，得到 %s", moved.ProjectID)
	}

	// 子任务应跟随。
	gotChild, err := e.store.Get(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotChild.ProjectID != p2.ID {
		t.Errorf("子任务应随父任务移动，仍在 %s", gotChild.ProjectID)
	}
	if gotChild.ParentID == nil || *gotChild.ParentID != parent.ID {
		t.Error("子任务的父级关系不应断开")
	}
}

func TestSubtaskCannotChangeProjectAlone(t *testing.T) {
	e := newEnv(t)

	p1, _ := e.projects.Create(project.CreateInput{Name: "项目一"})
	p2, _ := e.projects.Create(project.CreateInput{Name: "项目二"})
	parent, _ := e.store.Create(task.CreateInput{Title: "父", ProjectID: p1.ID})
	child, _ := e.store.Create(task.CreateInput{Title: "子", ProjectID: p1.ID, ParentID: &parent.ID})

	_, err := e.store.Update(task.UpdateInput{
		ID: child.ID, ProjectID: &p2.ID, Version: child.Version,
	})
	wantCode(t, err, apierr.TaskParentCrossProject)
}

func TestStatusTransitionsRecordTimestamps(t *testing.T) {
	e := newEnv(t)

	tk, _ := e.store.Create(task.CreateInput{
		Title: "有截止的任务", End: datePlan(t, "2026-11-27"),
	})

	done, err := e.store.Complete(tk.ID)
	if err != nil {
		t.Fatalf("完成: %v", err)
	}
	if done.Status != task.StatusCompleted {
		t.Errorf("状态应为已完成，得到 %s", done.Status)
	}
	if done.CompletedAt == nil {
		t.Error("应记录完成时刻")
	}
	if done.CompletedDueAt == nil {
		t.Fatal("应记录完成时的截止快照")
	}
	// 日期型截止是次日零点。
	wantDue := "2026-11-27T16:00:00Z" // 2026-11-28 00:00 +08:00
	if *done.CompletedDueAt != wantDue {
		t.Errorf("截止快照应为 %s，得到 %s", wantDue, *done.CompletedDueAt)
	}

	// 重复完成是幂等的，不刷新时刻。
	again, err := e.store.Complete(tk.ID)
	if err != nil {
		t.Fatalf("重复完成: %v", err)
	}
	if *again.CompletedAt != *done.CompletedAt {
		t.Error("重复完成不应刷新完成时刻")
	}

	// 已完成不能直接取消。
	_, err = e.store.Cancel(tk.ID)
	wantCode(t, err, apierr.TaskInvalidTransition)

	// 重新打开清除完成与截止标记。
	reopened, err := e.store.Reopen(tk.ID)
	if err != nil {
		t.Fatalf("重新打开: %v", err)
	}
	if reopened.Status != task.StatusNotStarted {
		t.Errorf("重新打开后应为待开始，得到 %s", reopened.Status)
	}
	if reopened.CompletedAt != nil || reopened.CompletedDueAt != nil {
		t.Error("重新打开应清除完成标记与截止快照")
	}

	// 取消记录取消时刻。
	canceled, err := e.store.Cancel(tk.ID)
	if err != nil {
		t.Fatalf("取消: %v", err)
	}
	if canceled.Status != task.StatusCanceled || canceled.CanceledAt == nil {
		t.Error("取消应记录状态与时刻")
	}
}

func TestCompletedDueSnapshotSurvivesReschedule(t *testing.T) {
	e := newEnv(t)

	tk, _ := e.store.Create(task.CreateInput{Title: "改期测试", End: datePlan(t, "2026-11-27")})
	done, _ := e.store.Complete(tk.ID)
	snapshot := *done.CompletedDueAt

	// 完成后改期，截止快照不应变化：统计仍按当时判断是否按时。
	later := datePlan(t, "2026-12-31")
	updated, err := e.store.Update(task.UpdateInput{
		ID: tk.ID, End: &later, Version: done.Version,
	})
	if err != nil {
		t.Fatalf("改期: %v", err)
	}
	if updated.CompletedDueAt == nil || *updated.CompletedDueAt != snapshot {
		t.Errorf("截止快照不应随改期变化: %v -> %v", snapshot, updated.CompletedDueAt)
	}
}

func TestOverdueFollowsDatePrecision(t *testing.T) {
	e := newEnv(t)

	past := datePlan(t, "2020-01-01")
	tk, _ := e.store.Create(task.CreateInput{Title: "早就过期", End: past})
	if !tk.Overdue {
		t.Error("过去的日期型截止应判为逾期")
	}

	future := datePlan(t, "2099-01-01")
	tk2, _ := e.store.Create(task.CreateInput{Title: "还没到", End: future})
	if tk2.Overdue {
		t.Error("未来的截止不应逾期")
	}

	// 完成后不算逾期。
	done, _ := e.store.Complete(tk.ID)
	if done.Overdue {
		t.Error("已完成的任务不算逾期")
	}
}

func TestRangeValidation(t *testing.T) {
	e := newEnv(t)

	start := datePlan(t, "2026-11-27")
	end := datePlan(t, "2026-11-20")

	_, err := e.store.Create(task.CreateInput{Title: "起止颠倒", Start: start, End: end})
	wantCode(t, err, apierr.TaskInvalidRange)
}

func TestDeleteCascadesToSubtasks(t *testing.T) {
	e := newEnv(t)

	parent, _ := e.store.Create(task.CreateInput{Title: "父"})
	child1, _ := e.store.Create(task.CreateInput{Title: "子一", ParentID: &parent.ID})
	child2, _ := e.store.Create(task.CreateInput{Title: "子二", ParentID: &parent.ID})

	if err := e.store.Delete(parent.ID, parent.Version); err != nil {
		t.Fatalf("删除父任务: %v", err)
	}

	// 三个任务都应从默认查询消失。
	for _, id := range []string{parent.ID, child1.ID, child2.ID} {
		if _, err := e.store.Get(id); err == nil {
			t.Errorf("任务 %s 应已删除", id)
		}
	}

	// 回收站里能查到，且子任务带删除来源。
	var byParent int
	if err := e.pools.Read().QueryRow(
		`SELECT count(*) FROM tasks WHERE deleted_by_task = ? AND deleted_at IS NOT NULL`,
		parent.ID).Scan(&byParent); err != nil {
		t.Fatal(err)
	}
	if byParent != 2 {
		t.Errorf("应有两个子任务标记为随父删除，得到 %d", byParent)
	}
}

func TestRestoreParentBringsChildrenBack(t *testing.T) {
	e := newEnv(t)

	parent, _ := e.store.Create(task.CreateInput{Title: "父"})
	child, _ := e.store.Create(task.CreateInput{Title: "子", ParentID: &parent.ID})

	e.store.Delete(parent.ID, parent.Version)

	if _, err := e.store.Restore(parent.ID); err != nil {
		t.Fatalf("恢复父任务: %v", err)
	}

	gotChild, err := e.store.Get(child.ID)
	if err != nil {
		t.Fatalf("子任务应一并恢复: %v", err)
	}
	if gotChild.ParentID == nil || *gotChild.ParentID != parent.ID {
		t.Error("恢复后子任务的父级关系应保持")
	}
}

func TestRestoreChildAlonePromotesToTopLevel(t *testing.T) {
	e := newEnv(t)

	parent, _ := e.store.Create(task.CreateInput{Title: "父"})
	child, _ := e.store.Create(task.CreateInput{Title: "子", ParentID: &parent.ID})

	// 先删子再删父，父子都在回收站。单独恢复父任务会连带恢复子任务，
	// 所以这里只删父（子随级联进回收站），然后单独恢复子任务。
	e.store.Delete(parent.ID, parent.Version)
	if _, err := e.store.Restore(child.ID); err != nil {
		t.Fatalf("单独恢复子任务: %v", err)
	}

	got, err := e.store.Get(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ParentID != nil {
		t.Error("父任务仍在回收站时，子任务应提升为顶层")
	}
	// 提升后父任务仍是删除状态。
	if _, err := e.store.Get(parent.ID); err == nil {
		t.Error("父任务不应被连带恢复")
	}
}

func TestRestoreFallsBackToInboxWhenProjectGone(t *testing.T) {
	e := newEnv(t)

	p, _ := e.projects.Create(project.CreateInput{Name: "会被删的项目"})
	tk, _ := e.store.Create(task.CreateInput{Title: "任务", ProjectID: p.ID})

	e.store.Delete(tk.ID, tk.Version)
	if err := e.projects.Delete(p.ID, p.Version); err != nil {
		t.Fatalf("删项目: %v", err)
	}

	restored, err := e.store.Restore(tk.ID)
	if err != nil {
		t.Fatalf("恢复任务: %v", err)
	}
	if restored.ProjectID != e.inboxID {
		t.Errorf("原项目已删除时应回归收件箱，得到 %s", restored.ProjectID)
	}
}

func TestSearchFindsChineseSubstring(t *testing.T) {
	e := newEnv(t)

	if _, err := e.store.Create(task.CreateInput{
		Title: "整理第三季度发布说明",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Create(task.CreateInput{
		Title: "修复附件预览失败的问题",
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		q    string
		want int
	}{
		{"发布", 1},
		{"附件", 1},
		{"季度", 1},
		{"说明", 1},
		{"不存在的内容", 0},
		{"材料准备", 0},
	}
	for _, c := range cases {
		res, err := e.store.List(task.ListFilter{Search: c.q})
		if err != nil {
			t.Fatalf("搜索 %q: %v", c.q, err)
		}
		if len(res.Items) != c.want {
			t.Errorf("搜索 %q 命中 %d 条，期望 %d", c.q, len(res.Items), c.want)
		}
	}
}

func TestSearchIndexFollowsBodyUpdates(t *testing.T) {
	e := newEnv(t)

	tk, _ := e.store.Create(task.CreateInput{Title: "标题", Body: "旧的正文内容"})

	res, _ := e.store.List(task.ListFilter{Search: "旧"})
	if len(res.Items) != 1 {
		t.Fatalf("应能搜到旧正文，得到 %d 条", len(res.Items))
	}

	body := "换成了新说明"
	if _, err := e.store.Update(task.UpdateInput{
		ID: tk.ID, Body: &body, Version: tk.Version,
	}); err != nil {
		t.Fatalf("改正文: %v", err)
	}

	res, _ = e.store.List(task.ListFilter{Search: "旧"})
	if len(res.Items) != 0 {
		t.Error("改正文后旧内容不应再被搜到")
	}
	res, _ = e.store.List(task.ListFilter{Search: "新说明"})
	if len(res.Items) != 1 {
		t.Error("应能搜到新正文")
	}
}

func TestDeletedTaskLeavesSearchIndex(t *testing.T) {
	e := newEnv(t)

	tk, _ := e.store.Create(task.CreateInput{Title: "独一无二的关键词"})
	e.store.Delete(tk.ID, tk.Version)

	res, err := e.store.List(task.ListFilter{Search: "独一无二"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 0 {
		t.Error("已删除任务不应出现在搜索结果中")
	}

	// 恢复后重新可搜。
	if _, err := e.store.Restore(tk.ID); err != nil {
		t.Fatal(err)
	}
	res, _ = e.store.List(task.ListFilter{Search: "独一无二"})
	if len(res.Items) != 1 {
		t.Error("恢复后应重新可搜")
	}
}

func TestListPaginationIsStable(t *testing.T) {
	e := newEnv(t)

	// 造 12 条计划完成时间各不相同的任务。
	for i := 0; i < 12; i++ {
		day := fmt.Sprintf("2026-12-%02d", i+1)
		if _, err := e.store.Create(task.CreateInput{
			Title: fmt.Sprintf("任务%02d", i), End: datePlan(t, day),
		}); err != nil {
			t.Fatal(err)
		}
	}

	seen := map[string]bool{}
	var cursor string
	pages := 0
	for {
		res, err := e.store.List(task.ListFilter{Limit: 5, Cursor: cursor})
		if err != nil {
			t.Fatalf("第 %d 页: %v", pages+1, err)
		}
		if res.Total != 12 {
			t.Errorf("总数应为 12，得到 %d", res.Total)
		}
		for _, it := range res.Items {
			if seen[it.ID] {
				t.Errorf("任务 %s 在翻页中重复出现", it.ID)
			}
			seen[it.ID] = true
		}
		pages++
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
		if pages > 10 {
			t.Fatal("翻页没有终止")
		}
	}
	if len(seen) != 12 {
		t.Errorf("应翻到 12 条，实际 %d 条", len(seen))
	}
	if pages != 3 {
		t.Errorf("每页 5 条应翻 3 页，实际 %d 页", pages)
	}
}

func TestDefaultOrderPutsOpenTasksFirst(t *testing.T) {
	e := newEnv(t)

	// 已完成的先建，未完成的后建，验证默认顺序由状态决定而非创建时间。
	done, _ := e.store.Create(task.CreateInput{
		Title: "已完成", End: datePlan(t, "2026-12-01"),
	})
	if _, err := e.store.Complete(done.ID); err != nil {
		t.Fatal(err)
	}
	open, _ := e.store.Create(task.CreateInput{
		Title: "未完成", End: datePlan(t, "2026-12-31"),
	})

	res, err := e.store.List(task.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("应有 2 条，得到 %d", len(res.Items))
	}
	if res.Items[0].ID != open.ID {
		t.Errorf("未完成任务应排在前面，实际首条是 %q", res.Items[0].Title)
	}
}

func TestSortByPriorityDesc(t *testing.T) {
	e := newEnv(t)

	low, _ := e.store.Create(task.CreateInput{Title: "低", Priority: -1})
	high, _ := e.store.Create(task.CreateInput{Title: "高", Priority: 2})
	mid, _ := e.store.Create(task.CreateInput{Title: "中", Priority: 0})

	res, err := e.store.List(task.ListFilter{Sort: task.SortPriority, Desc: true})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{res.Items[0].ID, res.Items[1].ID, res.Items[2].ID}
	want := []string{high.ID, mid.ID, low.ID}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("优先级降序错误: 得到 %v，期望 %v", got, want)
		}
	}
}

func TestInvalidSortFieldRejected(t *testing.T) {
	e := newEnv(t)
	_, err := e.store.List(task.ListFilter{Sort: task.SortField("body")})
	wantCode(t, err, apierr.InvalidArgument)
}

func TestFilterByStatusAndLabel(t *testing.T) {
	e := newEnv(t)

	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := e.pools.Write().Exec(
		`INSERT INTO labels(id, name, color, version) VALUES ('l1','紧急','#f00',1)`); err != nil {
		t.Fatal(err)
	}
	_ = ts

	withLabel, _ := e.store.Create(task.CreateInput{Title: "带标签", LabelIDs: []string{"l1"}})
	without, _ := e.store.Create(task.CreateInput{Title: "无标签"})
	e.store.Complete(without.ID)

	res, err := e.store.List(task.ListFilter{LabelIDs: []string{"l1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != withLabel.ID {
		t.Fatalf("按标签筛选错误，得到 %d 条", len(res.Items))
	}
	if len(res.Items[0].Labels) == 0 {
		t.Error("列表项应带标签")
	}

	res, err = e.store.List(task.ListFilter{Statuses: []task.Status{task.StatusCompleted}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != without.ID {
		t.Fatalf("按状态筛选错误，得到 %d 条", len(res.Items))
	}
}

func TestVersionConflictOnUpdate(t *testing.T) {
	e := newEnv(t)

	tk, _ := e.store.Create(task.CreateInput{Title: "原名"})
	title := "改名"
	updated, err := e.store.Update(task.UpdateInput{
		ID: tk.ID, Title: &title, Version: tk.Version,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != tk.Version+1 {
		t.Errorf("版本应递增，得到 %d", updated.Version)
	}

	title2 := "又改"
	_, err = e.store.Update(task.UpdateInput{ID: tk.ID, Title: &title2, Version: tk.Version})
	wantCode(t, err, apierr.VersionConflict)

	// 删除也用同样的版本校验。
	wantCode(t, e.store.Delete(tk.ID, tk.Version), apierr.VersionConflict)
}

func TestIncludeSubprojectsFilter(t *testing.T) {
	e := newEnv(t)

	root, _ := e.projects.Create(project.CreateInput{Name: "根"})
	sub, _ := e.projects.Create(project.CreateInput{Name: "子", ParentID: &root.ID})

	if _, err := e.store.Create(task.CreateInput{Title: "根任务", ProjectID: root.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Create(task.CreateInput{Title: "子任务", ProjectID: sub.ID}); err != nil {
		t.Fatal(err)
	}

	only, err := e.store.List(task.ListFilter{ProjectID: root.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(only.Items) != 1 {
		t.Errorf("不含子项目时应只有 1 条，得到 %d", len(only.Items))
	}

	withSub, err := e.store.List(task.ListFilter{ProjectID: root.ID, IncludeSub: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(withSub.Items) != 2 {
		t.Errorf("含子项目时应有 2 条，得到 %d", len(withSub.Items))
	}
}

func TestOverdueFilter(t *testing.T) {
	e := newEnv(t)

	e.store.Create(task.CreateInput{Title: "过期", End: datePlan(t, "2020-06-01")})
	e.store.Create(task.CreateInput{Title: "未到期", End: datePlan(t, "2099-06-01")})
	e.store.Create(task.CreateInput{Title: "无截止"})

	res, err := e.store.List(task.ListFilter{OnlyOverdue: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].Title != "过期" {
		t.Errorf("逾期筛选错误，得到 %d 条", len(res.Items))
	}
}
