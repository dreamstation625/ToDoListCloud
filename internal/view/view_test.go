package view_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
	"github.com/dreamstation625/ToDoListCloud/internal/view"
)

type env struct {
	store   *view.Store
	tasks   *task.Store
	pools   *db.Pools
	inboxID string
}

func newEnv(t *testing.T) *env {
	t.Helper()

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
		store:   view.NewStore(pools),
		tasks:   task.NewStore(pools),
		pools:   pools,
		inboxID: "inbox",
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

// TestCreateAndListViews 覆盖最基本的写入与侧栏顺序。
func TestCreateAndListViews(t *testing.T) {
	e := newEnv(t)

	first, err := e.store.Create(view.CreateInput{
		Name:   "本周到期",
		Filter: view.Filter{ToDate: "2026-12-04", Sort: "plannedEnd"},
	})
	if err != nil {
		t.Fatalf("创建视图: %v", err)
	}
	if first.ID == "" {
		t.Error("视图应有 id")
	}
	if first.Version != 1 {
		t.Errorf("新建视图版本应为 1，实际 %d", first.Version)
	}
	if first.Position != 0 {
		t.Errorf("第一个视图位置应为 0，实际 %d", first.Position)
	}
	if first.Filter.ToDate != "2026-12-04" {
		t.Errorf("筛选条件未回读正确: %+v", first.Filter)
	}

	second, err := e.store.Create(view.CreateInput{Name: "高优先级", Filter: view.Filter{Priority: intPtr(2)}})
	if err != nil {
		t.Fatalf("创建第二个视图: %v", err)
	}
	if second.Position != 1 {
		t.Errorf("第二个视图位置应为 1，实际 %d", second.Position)
	}

	list, err := e.store.List()
	if err != nil {
		t.Fatalf("列视图: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("应有 2 个视图，实际 %d", len(list))
	}
	if list[0].ID != first.ID || list[1].ID != second.ID {
		t.Error("列表应按 position 升序返回")
	}
}

// TestPriorityZeroSurvivesRoundTrip 确认 priority=0 不会被当成「没设置」。
//
// 这是这套结构里最容易写错的地方：如果用值类型 + omitempty，
// 用户保存「只看普通优先级」的视图，读回来会变成「不按优先级过滤」。
func TestPriorityZeroSurvivesRoundTrip(t *testing.T) {
	e := newEnv(t)

	v, err := e.store.Create(view.CreateInput{Name: "普通优先级", Filter: view.Filter{Priority: intPtr(0)}})
	if err != nil {
		t.Fatalf("创建视图: %v", err)
	}

	got, err := e.store.Get(v.ID)
	if err != nil {
		t.Fatalf("读取视图: %v", err)
	}
	if got.Filter.Priority == nil {
		t.Fatal("priority=0 读回来仍是 0，但指针不应为 nil")
	}
	if *got.Filter.Priority != 0 {
		t.Errorf("priority 应为 0，实际 %d", *got.Filter.Priority)
	}

	// 反证：真的没设置优先级时，指针必须为 nil。
	plain := view.Filter{Search: "abc"}
	if plain.Priority != nil {
		t.Error("未设置 priority 时应为 nil")
	}
}

// TestDuplicateNameRejected 同名视图会让侧栏出现两个同样标签的条目，
// 用户无法分辨，必须在写入时就拒绝。
func TestDuplicateNameRejected(t *testing.T) {
	e := newEnv(t)

	if _, err := e.store.Create(view.CreateInput{Name: "重要"}); err != nil {
		t.Fatalf("创建视图: %v", err)
	}
	_, err := e.store.Create(view.CreateInput{Name: "  重要  "})
	wantCode(t, err, apierr.InvalidArgument)
}

// TestInvalidFilterRejected 覆盖写入前校验：存进一份永远查不出结果的视图
// 比直接报错更难排查。
func TestInvalidFilterRejected(t *testing.T) {
	e := newEnv(t)

	cases := []struct {
		name   string
		filter view.Filter
	}{
		{"无效状态", view.Filter{Statuses: []string{"done"}}},
		{"无效排序字段", view.Filter{Sort: "deadline"}},
		{"日期格式错误", view.Filter{FromDate: "2026/12/01"}},
		{"时间戳当日期", view.Filter{ToDate: "2026-12-01T00:00:00Z"}},
		{"起始晚于结束", view.Filter{FromDate: "2026-12-10", ToDate: "2026-12-01"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.store.Create(view.CreateInput{Name: c.name, Filter: c.filter})
			wantCode(t, err, apierr.InvalidArgument)
		})
	}
}

// TestUpdateBumpsVersionAndDetectsConflict 覆盖乐观锁。
func TestUpdateBumpsVersionAndDetectsConflict(t *testing.T) {
	e := newEnv(t)

	v, err := e.store.Create(view.CreateInput{Name: "初版", Filter: view.Filter{Search: "a"}})
	if err != nil {
		t.Fatalf("创建视图: %v", err)
	}

	newName := "改名后"
	upd, err := e.store.Update(view.UpdateInput{ID: v.ID, Name: &newName, Version: v.Version})
	if err != nil {
		t.Fatalf("更新视图: %v", err)
	}
	if upd.Version != v.Version+1 {
		t.Errorf("版本应递增到 %d，实际 %d", v.Version+1, upd.Version)
	}
	if upd.Name != newName {
		t.Errorf("名称应为 %q，实际 %q", newName, upd.Name)
	}
	if upd.Filter.Search != "a" {
		t.Error("只改名称时筛选条件应保持不变")
	}

	// 用过期的版本号再改一次，必须报冲突而不是静默覆盖。
	_, err = e.store.Update(view.UpdateInput{ID: v.ID, Name: &newName, Version: v.Version})
	wantCode(t, err, apierr.VersionConflict)
}

// TestReorderValidatesPermutation 顺序必须是一个完整排列。
func TestReorderValidatesPermutation(t *testing.T) {
	e := newEnv(t)

	a, err := e.store.Create(view.CreateInput{Name: "A"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.store.Create(view.CreateInput{Name: "B"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.store.Create(view.CreateInput{Name: "C"})
	if err != nil {
		t.Fatal(err)
	}

	// 少传一个：会留下位置未定义的视图。
	wantCode(t, e.store.Reorder([]string{a.ID, b.ID}), apierr.InvalidArgument)
	// 重复一项：说明前端状态已与服务端不一致。
	wantCode(t, e.store.Reorder([]string{a.ID, a.ID, b.ID}), apierr.InvalidArgument)
	// 空列表。
	wantCode(t, e.store.Reorder(nil), apierr.InvalidArgument)

	if err := e.store.Reorder([]string{c.ID, a.ID, b.ID}); err != nil {
		t.Fatalf("重排: %v", err)
	}
	list, err := e.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if list[0].ID != c.ID || list[1].ID != a.ID || list[2].ID != b.ID {
		t.Error("重排后顺序不符")
	}
}

// TestDeleteThenRunReturnsNotFound 确认删掉之后执行会给出明确 404。
func TestDeleteThenRunReturnsNotFound(t *testing.T) {
	e := newEnv(t)

	v, err := e.store.Create(view.CreateInput{Name: "待删"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Delete(v.ID); err != nil {
		t.Fatalf("删除视图: %v", err)
	}
	if err := e.store.Delete(v.ID); err == nil {
		t.Error("重复删除应返回 404")
	} else {
		wantCode(t, err, apierr.NotFound)
	}

	_, err = e.store.Run(v.ID, 10, "")
	wantCode(t, err, apierr.NotFound)
}

// TestRunUsesCurrentData 确认「保存的视图重新打开能看到最新结果」
// 是天然成立的——视图只存条件，执行时用当前数据重新查询。
func TestRunUsesCurrentData(t *testing.T) {
	e := newEnv(t)

	for _, title := range []string{"写周报", "写月报", "修 bug"} {
		if _, err := e.tasks.Create(task.CreateInput{Title: title, ProjectID: e.inboxID}); err != nil {
			t.Fatalf("建任务 %q: %v", title, err)
		}
	}

	v, err := e.store.Create(view.CreateInput{Name: "写报告", Filter: view.Filter{Search: "写"}})
	if err != nil {
		t.Fatalf("创建视图: %v", err)
	}

	res, err := e.store.Run(v.ID, 50, "")
	if err != nil {
		t.Fatalf("执行视图: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("应匹配 2 条，实际 %d", len(res.Items))
	}

	// 新建一条同样命中的任务，再执行一次应立即包含它。
	if _, err := e.tasks.Create(task.CreateInput{Title: "写测试", ProjectID: e.inboxID}); err != nil {
		t.Fatal(err)
	}
	res2, err := e.store.Run(v.ID, 50, "")
	if err != nil {
		t.Fatalf("再次执行视图: %v", err)
	}
	if len(res2.Items) != 3 {
		t.Errorf("视图重新执行应看到最新数据，期望 3 条，实际 %d", len(res2.Items))
	}
}

// TestCreateMissingNameRejected 覆盖名称校验。
func TestCreateMissingNameRejected(t *testing.T) {
	e := newEnv(t)

	wantCode(t, errOf(e.store.Create(view.CreateInput{Name: "   "})), apierr.InvalidArgument)

	// 超长要按「字符数」算，不是字节数：61 个汉字是 183 字节，
	// 按字节判定会把 21 个汉字就拒掉，中文用户会觉得莫名其妙。
	tooLong := strings.Repeat("长", 61)
	wantCode(t, errOf(e.store.Create(view.CreateInput{Name: tooLong})), apierr.InvalidArgument)

	// 边界：正好 60 个字符应当通过。
	if _, err := e.store.Create(view.CreateInput{Name: strings.Repeat("长", 60)}); err != nil {
		t.Errorf("60 个字符应当接受，实际 %v", err)
	}

	// 名称首尾空白应被剥掉，而不是当成不同名字。这里与已存在的
	// 60 字视图比较：加空白后仍应判为重名。
	_, err := e.store.Create(view.CreateInput{Name: "  " + strings.Repeat("长", 60) + "  "})
	wantCode(t, err, apierr.InvalidArgument)
}

// TestCorruptFilterDegradesToEmpty 单条筛选条件损坏不该让整个侧栏打不开。
func TestCorruptFilterDegradesToEmpty(t *testing.T) {
	e := newEnv(t)

	v, err := e.store.Create(view.CreateInput{Name: "会坏掉", Filter: view.Filter{Search: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pools.Write().Exec(`UPDATE saved_views SET filter = '{坏掉的 JSON' WHERE id = ?`, v.ID); err != nil {
		t.Fatal(err)
	}

	list, err := e.store.List()
	if err != nil {
		t.Fatalf("列视图不应因单条损坏而失败: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("应返回 1 条，实际 %d", len(list))
	}
	if list[0].Name != "会坏掉" {
		t.Error("名称应正常读出")
	}
	if list[0].Filter.Search != "" {
		t.Error("损坏的筛选条件应退化为空条件")
	}
}

func intPtr(v int) *int { return &v }

func errOf[T any](_ T, err error) error { return err }
