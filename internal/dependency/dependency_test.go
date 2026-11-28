package dependency_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/dependency"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
)

type env struct {
	store   *dependency.Store
	pools   *db.Pools
	project string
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
		 VALUES ('p1', NULL, '测试项目', 0, 0, 1, ?, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	_ = project.InboxName // 保持与 task 测试同样的初始化顺序

	return &env{store: dependency.NewStore(pools), pools: pools, project: "p1"}
}

// addTask 直接落一条任务，绕过 task 包的校验——这里只关心依赖图，
// 不需要业务层的其余不变量。
func (e *env) addTask(t *testing.T, id, title string, status string) {
	t.Helper()
	ts := "2026-11-27T00:00:00Z"
	if _, err := e.pools.Write().Exec(
		`INSERT INTO tasks(id, project_id, title, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`, id, e.project, title, status, ts, ts); err != nil {
		t.Fatalf("插入任务 %s: %v", id, err)
	}
}

// schedule 给任务排上绝对时间区间。
func (e *env) schedule(t *testing.T, id, start, end string) {
	t.Helper()
	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET start_kind='date_time', start_at=?, end_kind='date_time', end_at=?
		  WHERE id = ?`, start, end, id); err != nil {
		t.Fatalf("排期 %s: %v", id, err)
	}
}

func codeIs(err error, want apierr.Code) bool {
	return apierr.CodeOf(err) == want
}

// TestAddRejectsSelfReference 自指应当被拒绝。
func TestAddRejectsSelfReference(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "任务 A", "not_started")

	if _, err := e.store.Add("a", "a"); !codeIs(err, apierr.DependencySelfReference) {
		t.Errorf("应为 self_reference，得到 %v", err)
	}
}

// TestAddRejectsDuplicate 重复添加同一条边应当被拒绝。
func TestAddRejectsDuplicate(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")

	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatalf("首次添加应成功: %v", err)
	}
	if _, err := e.store.Add("a", "b"); !codeIs(err, apierr.DependencyDuplicate) {
		t.Errorf("应为 duplicate，得到 %v", err)
	}
}

// TestAddRejectsMissingTask 任务不存在时应当报 not_found，
// 而不是留下一条指向虚空的边。
func TestAddRejectsMissingTask(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")

	if _, err := e.store.Add("a", "ghost"); !codeIs(err, apierr.TaskNotFound) {
		t.Errorf("后续任务不存在应为 task.not_found，得到 %v", err)
	}
	if _, err := e.store.Add("ghost", "a"); !codeIs(err, apierr.TaskNotFound) {
		t.Errorf("前置任务不存在应为 task.not_found，得到 %v", err)
	}
}

// TestAddRejectsTwoCycle 二元环：A→B 之后再 B→A 必须被挡住。
func TestAddRejectsTwoCycle(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")

	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatalf("首次添加: %v", err)
	}
	if _, err := e.store.Add("b", "a"); !codeIs(err, apierr.DependencyCycle) {
		t.Errorf("二元环应为 cycle，得到 %v", err)
	}
}

// TestAddRejectsThreeCycle 三元环 A→B→C→A。
//
// 这是只查「直接反边」会漏掉的经典情况：C→A 的反边不存在，
// 但 A→B→C 已经能从 A 走到 C，加上 C→A 就闭合成环了。
func TestAddRejectsThreeCycle(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"a", "b", "c"} {
		e.addTask(t, id, id, "not_started")
	}

	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatalf("A→B: %v", err)
	}
	if _, err := e.store.Add("b", "c"); err != nil {
		t.Fatalf("B→C: %v", err)
	}
	if _, err := e.store.Add("c", "a"); !codeIs(err, apierr.DependencyCycle) {
		t.Errorf("三元环应为 cycle，得到 %v", err)
	}
}

// TestAddRejectsLongCycle 长链末端回指链首也要被挡住。
func TestAddRejectsLongCycle(t *testing.T) {
	e := newEnv(t)
	ids := []string{"a", "b", "c", "d", "e", "f"}
	for _, id := range ids {
		e.addTask(t, id, id, "not_started")
	}
	for i := 0; i < len(ids)-1; i++ {
		if _, err := e.store.Add(ids[i], ids[i+1]); err != nil {
			t.Fatalf("加边 %s→%s: %v", ids[i], ids[i+1], err)
		}
	}
	if _, err := e.store.Add("f", "a"); !codeIs(err, apierr.DependencyCycle) {
		t.Errorf("长链成环应为 cycle，得到 %v", err)
	}
}

// TestDiamondIsAllowed 菱形依赖不是环，必须允许：
// A→B、A→C、B→D、C→D。
func TestDiamondIsAllowed(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"a", "b", "c", "d"} {
		e.addTask(t, id, id, "not_started")
	}
	edges := [][2]string{{"a", "b"}, {"a", "c"}, {"b", "d"}, {"c", "d"}}
	for _, ed := range edges {
		if _, err := e.store.Add(ed[0], ed[1]); err != nil {
			t.Errorf("菱形依赖 %s→%s 应允许，却报 %v", ed[0], ed[1], err)
		}
	}
}

// TestRemove 删除边；再删一次应当报 not_found。
func TestRemove(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")
	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}

	if err := e.store.Remove("a", "b"); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if err := e.store.Remove("a", "b"); !codeIs(err, apierr.NotFound) {
		t.Errorf("重复删除应为 not_found，得到 %v", err)
	}
}

// TestListBlocked 检查 blocked 判定：前置未完成 → blocked。
func TestListBlocked(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")
	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}

	n, err := e.store.List("b")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !n.Blocked {
		t.Error("前置未完成时 blocked 应为 true")
	}
	if len(n.Predecessors) != 1 || n.Predecessors[0].ID != "a" {
		t.Errorf("前置应为 [a]，得到 %+v", n.Predecessors)
	}

	// A 完成之后不再挡路。
	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET status='completed' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	n, err = e.store.List("b")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if n.Blocked {
		t.Error("前置完成后 blocked 应为 false")
	}
}

// TestListCanceledPredecessorDoesNotBlock 取消的前置不再挡路：
// 它永远不会被完成了，卡着没有意义。
func TestListCanceledPredecessorDoesNotBlock(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "canceled")
	e.addTask(t, "b", "B", "not_started")
	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}

	n, err := e.store.List("b")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if n.Blocked {
		t.Error("已取消的前置不应挡住后续任务")
	}
}

// TestListBlocking 当前任务未完成时挡住后续。
func TestListBlocking(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "in_progress")
	e.addTask(t, "b", "B", "not_started")
	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}

	n, err := e.store.List("a")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !n.Blocking {
		t.Error("未完成且有后续时 blocking 应为 true")
	}
	if len(n.Successors) != 1 || n.Successors[0].ID != "b" {
		t.Errorf("后续应为 [b]，得到 %+v", n.Successors)
	}
}

// TestListMissingTask 不存在的任务应当报 not_found。
func TestListMissingTask(t *testing.T) {
	e := newEnv(t)
	if _, err := e.store.List("ghost"); !codeIs(err, apierr.TaskNotFound) {
		t.Errorf("应为 task.not_found，得到 %v", err)
	}
}

// TestEnsureStartable 开工前的前置校验。
func TestEnsureStartable(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")
	e.addTask(t, "c", "C", "completed")
	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Add("c", "b"); err != nil {
		t.Fatal(err)
	}

	// A 未完成，B 不能开工。C 已完成不算。
	if err := e.store.EnsureStartable("b"); !codeIs(err, apierr.DependencyUnscheduled) {
		t.Errorf("应为 dependency.unscheduled，得到 %v", err)
	}

	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET status='completed' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if err := e.store.EnsureStartable("b"); err != nil {
		t.Errorf("前置全部完成后应可开工，得到 %v", err)
	}
}

// TestEnsureStartableNoDependency 没有前置时永远可开工。
func TestEnsureStartableNoDependency(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	if err := e.store.EnsureStartable("a"); err != nil {
		t.Errorf("无前置应可开工，得到 %v", err)
	}
}

// TestDetectConflictsOverlap 区间重叠要被抓到。
func TestDetectConflictsOverlap(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "已有任务", "not_started")
	e.schedule(t, "a", "2026-11-27T01:00:00Z", "2026-11-27T03:00:00Z")

	start, _ := time.Parse(time.RFC3339, "2026-11-27T02:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T04:00:00Z")

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 1 || got[0].TaskID != "a" {
		t.Errorf("应命中任务 a，得到 %+v", got)
	}
}

// TestDetectConflictsTouchingIsNotOverlap 首尾相接不算冲突：
// 11:00–12:00 与 12:00–13:00 是背靠背，不是重叠。
func TestDetectConflictsTouchingIsNotOverlap(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "已有任务", "not_started")
	e.schedule(t, "a", "2026-11-27T01:00:00Z", "2026-11-27T02:00:00Z")

	start, _ := time.Parse(time.RFC3339, "2026-11-27T02:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T03:00:00Z")

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("首尾相接不应算冲突，得到 %+v", got)
	}
}

// TestDetectConflictsExcludesSelf 改期时要排除自己，否则每次都会跟自己冲突。
func TestDetectConflictsExcludesSelf(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "自己", "not_started")
	e.schedule(t, "a", "2026-11-27T01:00:00Z", "2026-11-27T03:00:00Z")

	start, _ := time.Parse(time.RFC3339, "2026-11-27T01:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T03:00:00Z")

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{
		ExcludeTaskID: "a", Start: start, End: end,
	})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("排除自身后不应有冲突，得到 %+v", got)
	}
}

// TestDetectConflictsIgnoresClosed 已完成与已取消的任务不占用时间。
func TestDetectConflictsIgnoresClosed(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "done", "已完成", "completed")
	e.addTask(t, "cancel", "已取消", "canceled")
	e.schedule(t, "done", "2026-11-27T01:00:00Z", "2026-11-27T03:00:00Z")
	e.schedule(t, "cancel", "2026-11-27T01:00:00Z", "2026-11-27T03:00:00Z")

	start, _ := time.Parse(time.RFC3339, "2026-11-27T01:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T03:00:00Z")

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("已完成/已取消不该算冲突，得到 %+v", got)
	}
}

// TestDetectConflictsIgnoresUnscheduled 只排了一端的任务不参与冲突判定。
func TestDetectConflictsIgnoresUnscheduled(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "half", "只排了开始", "not_started")
	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET start_kind='date_time', start_at='2026-11-27T01:00:00Z' WHERE id='half'`); err != nil {
		t.Fatal(err)
	}

	start, _ := time.Parse(time.RFC3339, "2026-11-27T01:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T03:00:00Z")

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("未完整排期的任务不应算冲突，得到 %+v", got)
	}
}

// TestDetectConflictsRejectsBadRange 非法区间要报 invalid_range。
func TestDetectConflictsRejectsBadRange(t *testing.T) {
	e := newEnv(t)
	start, _ := time.Parse(time.RFC3339, "2026-11-27T03:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T01:00:00Z")

	if _, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end}); !codeIs(err, apierr.TaskInvalidRange) {
		t.Errorf("应为 task.invalid_range，得到 %v", err)
	}
	// 零长度区间同样非法。
	if _, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: start}); !codeIs(err, apierr.TaskInvalidRange) {
		t.Errorf("零长度区间应为 task.invalid_range，得到 %v", err)
	}
}

// TestDetectConflictsFindsDatePrecision 日期型排期的任务必须能被检出。
//
// 这是回归测试：早先的实现只读 start_at，而日期型任务的开始落在
// start_date、start_at 为 NULL，于是「11 月 27 日一整天的任务」
// 在冲突检测里完全不存在——检测恒返回空，比报错更糟。
func TestDetectConflictsFindsDatePrecision(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "day", "整天任务", "not_started")
	// 11-27 全天：截止点按次日本地零点算。
	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET start_kind='date', start_date='2026-11-27', start_tz='Asia/Shanghai',
		        end_kind='date',   end_date='2026-11-27',   end_tz='Asia/Shanghai'
		  WHERE id='day'`); err != nil {
		t.Fatal(err)
	}

	// 同一天下午的候选区间，应当命中。
	loc, _ := time.LoadLocation("Asia/Shanghai")
	start := time.Date(2026, 11, 27, 14, 0, 0, 0, loc)
	end := start.Add(time.Hour)

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 1 || got[0].TaskID != "day" {
		t.Fatalf("日期型排期应被检出，得到 %+v", got)
	}

	// 次日不应命中。
	next := time.Date(2026, 11, 28, 14, 0, 0, 0, loc)
	got, err = e.store.DetectConflicts(dependency.ConflictQuery{Start: next, End: next.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("次日不应命中，得到 %+v", got)
	}
}

// TestDetectConflictsFindsStaleSortColumns sort 列为空的行走兜底精算。
//
// 只有经任务包写入才会算 start_sort / end_sort。导入、旧数据或直接
// 写 SQL 的路径会留下 NULL，此时若只按 sort 过滤，这些任务会静默
// 从冲突结果里消失。
func TestDetectConflictsFindsStaleSortColumns(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "stale", "旧数据任务", "not_started")
	e.schedule(t, "stale", "2026-11-27T01:00:00Z", "2026-11-27T03:00:00Z")
	// 清掉 sort 列，模拟未经任务包写入的数据。
	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET start_sort=NULL, end_sort=NULL WHERE id='stale'`); err != nil {
		t.Fatal(err)
	}

	start, _ := time.Parse(time.RFC3339, "2026-11-27T02:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-11-27T04:00:00Z")

	got, err := e.store.DetectConflicts(dependency.ConflictQuery{Start: start, End: end})
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if len(got) != 1 || got[0].TaskID != "stale" {
		t.Fatalf("sort 列为空的记录也应被检出，得到 %+v", got)
	}
}

// TestLoadGraph 整图读取只含项目内的边。
func TestLoadGraph(t *testing.T) {
	e := newEnv(t)
	ts := "2026-11-27T00:00:00Z"
	if _, err := e.pools.Write().Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES ('p2', NULL, '另一个项目', 0, 1, 1, ?, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")
	e.addTask(t, "x", "X 在别处", "not_started")
	if _, err := e.pools.Write().Exec(`UPDATE tasks SET project_id='p2' WHERE id='x'`); err != nil {
		t.Fatal(err)
	}

	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}
	// 跨项目的边允许存在，但不该出现在项目 p1 的图里。
	if _, err := e.store.Add("b", "x"); err != nil {
		t.Fatalf("跨项目依赖应可建立: %v", err)
	}

	g, err := e.store.Load("p1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(g.Nodes) != 2 {
		t.Errorf("项目 p1 应有 2 个节点，得到 %d", len(g.Nodes))
	}
	if len(g.Edges) != 1 {
		t.Errorf("项目 p1 应有 1 条边（跨项目的被过滤），得到 %d: %+v", len(g.Edges), g.Edges)
	}
}

// TestDeletedTaskDropsOutOfGraph 软删除的任务不该出现在依赖图与邻接表里。
func TestDeletedTaskDropsOutOfGraph(t *testing.T) {
	e := newEnv(t)
	e.addTask(t, "a", "A", "not_started")
	e.addTask(t, "b", "B", "not_started")
	if _, err := e.store.Add("a", "b"); err != nil {
		t.Fatal(err)
	}

	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET deleted_at='2026-11-28T00:00:00Z' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}

	g, err := e.store.Load("p1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(g.Nodes) != 1 {
		t.Errorf("软删除后应只剩 1 个节点，得到 %d", len(g.Nodes))
	}
	if len(g.Edges) != 0 {
		t.Errorf("软删除后不应有边，得到 %d", len(g.Edges))
	}

	n, err := e.store.List("b")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(n.Predecessors) != 0 {
		t.Errorf("软删除的前置不该出现，得到 %+v", n.Predecessors)
	}
	if n.Blocked {
		t.Error("前置被删除后不应再 blocked")
	}
}
