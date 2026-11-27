package project_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
)

// newStore 建一个真实 SQLite 库，跑完迁移后返回存储。
// 搜索索引的测试也走这条路径，确保迁移和真实运行一致。
func newStore(t *testing.T) (*project.Store, *db.Pools) {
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

	// 收件箱与账号一起建立，这里直接插入最小数据。
	ts := "2026-11-27T00:00:00Z"
	if _, err := pools.Write().Exec(
		`INSERT INTO users(id, username, password_hash, created_at, updated_at)
		 VALUES (1, 'owner', 'x', ?, ?)`, ts, ts); err != nil {
		t.Fatalf("建账号: %v", err)
	}
	if _, err := pools.Write().Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES ('inbox', NULL, ?, 1, 0, 1, ?, ?)`, project.InboxName, ts, ts); err != nil {
		t.Fatalf("建收件箱: %v", err)
	}

	return project.NewStore(pools), pools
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
		t.Fatalf("期望错误码 %s，得到 %s（%s）", want, ae.Code, ae.Message)
	}
}

func TestCreateAndNest(t *testing.T) {
	s, _ := newStore(t)

	root, err := s.Create(project.CreateInput{Name: "工作"})
	if err != nil {
		t.Fatalf("建根项目: %v", err)
	}
	if root.ParentID != nil {
		t.Error("根项目的父级应为空")
	}

	l2, err := s.Create(project.CreateInput{Name: "发布", ParentID: &root.ID})
	if err != nil {
		t.Fatalf("建二级项目: %v", err)
	}
	l3, err := s.Create(project.CreateInput{Name: "素材", ParentID: &l2.ID})
	if err != nil {
		t.Fatalf("建三级项目: %v", err)
	}

	got, err := s.Get(l3.ID, false)
	if err != nil {
		t.Fatalf("读取三级项目: %v", err)
	}
	if got.ParentID == nil || *got.ParentID != l2.ID {
		t.Errorf("三级项目的父级应为 %s", l2.ID)
	}

	desc, err := s.DescendantIDs(root.ID)
	if err != nil {
		t.Fatalf("查下级: %v", err)
	}
	if len(desc) != 2 {
		t.Errorf("应有两个下级项目，得到 %v", desc)
	}
}

func TestInboxIsProtected(t *testing.T) {
	s, _ := newStore(t)

	inbox, err := s.Inbox()
	if err != nil {
		t.Fatalf("读收件箱: %v", err)
	}
	if !inbox.IsInbox {
		t.Error("收件箱标记未设置")
	}

	// 收件箱不允许改名。
	newName := "其他"
	_, err = s.Update(project.UpdateInput{ID: inbox.ID, Name: &newName, Version: inbox.Version})
	wantCode(t, err, apierr.InvalidArgument)

	// 收件箱不允许删除。
	wantCode(t, s.Delete(inbox.ID, inbox.Version), apierr.InvalidArgument)
}

func TestSiblingNameMustBeUnique(t *testing.T) {
	s, _ := newStore(t)

	a, err := s.Create(project.CreateInput{Name: "同名"})
	if err != nil {
		t.Fatal(err)
	}

	// 同一父级下重名应被拒绝。
	_, err = s.Create(project.CreateInput{Name: "同名"})
	wantCode(t, err, apierr.ProjectNameConflict)

	// 不同父级下可以重名。
	if _, err := s.Create(project.CreateInput{Name: "同名", ParentID: &a.ID}); err != nil {
		t.Fatalf("不同父级下应允许同名: %v", err)
	}

	// 前后空白不算不同名字。
	_, err = s.Create(project.CreateInput{Name: "  同名  "})
	wantCode(t, err, apierr.ProjectNameConflict)
}

func TestMoveRejectsCycle(t *testing.T) {
	s, _ := newStore(t)

	a, _ := s.Create(project.CreateInput{Name: "A"})
	b, _ := s.Create(project.CreateInput{Name: "B", ParentID: &a.ID})
	c, _ := s.Create(project.CreateInput{Name: "C", ParentID: &b.ID})

	// 把 A 移到自己的孙子下面，构成环。
	_, err := s.Update(project.UpdateInput{
		ID: a.ID, ParentID: project.NewParent(&c.ID), Version: a.Version,
	})
	wantCode(t, err, apierr.ProjectCycle)

	// 移到自己下面同样被拒绝。
	_, err = s.Update(project.UpdateInput{
		ID: a.ID, ParentID: project.NewParent(&a.ID), Version: a.Version,
	})
	wantCode(t, err, apierr.ProjectCycle)

	// 合法的移动：把 C 提到根级。
	moved, err := s.Update(project.UpdateInput{
		ID: c.ID, ParentID: project.NewParent(nil), Version: c.Version,
	})
	if err != nil {
		t.Fatalf("移到根级应成功: %v", err)
	}
	if moved.ParentID != nil {
		t.Error("移到根级后父级应为空")
	}
}

func TestDeleteRequiresEmptyProject(t *testing.T) {
	s, pools := newStore(t)

	p, _ := s.Create(project.CreateInput{Name: "带任务的"})
	ts := "2026-11-27T00:00:00Z"
	if _, err := pools.Write().Exec(
		`INSERT INTO tasks(id, project_id, title, created_at, updated_at)
		 VALUES (?, ?, '一个任务', ?, ?)`, idgen.New(), p.ID, ts, ts); err != nil {
		t.Fatalf("插入任务: %v", err)
	}

	err := s.Delete(p.ID, p.Version)
	wantCode(t, err, apierr.ProjectNotEmpty)

	// 带子项目时同样拒绝。
	q, _ := s.Create(project.CreateInput{Name: "带子项目的"})
	if _, err := s.Create(project.CreateInput{Name: "子", ParentID: &q.ID}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, s.Delete(q.ID, q.Version), apierr.ProjectNotEmpty)

	// 空项目可以删除，并立即从列表消失。
	e, _ := s.Create(project.CreateInput{Name: "空的"})
	if err := s.Delete(e.ID, e.Version); err != nil {
		t.Fatalf("删除空项目: %v", err)
	}
	if _, err := s.Get(e.ID, false); err == nil {
		t.Error("删除后不应再读到")
	}
	if _, err := s.Get(e.ID, true); err != nil {
		t.Errorf("回收站中应仍可读到: %v", err)
	}
}

func TestRestoreDetachesFromDeletedParent(t *testing.T) {
	s, _ := newStore(t)

	parent, _ := s.Create(project.CreateInput{Name: "父"})
	child, _ := s.Create(project.CreateInput{Name: "子", ParentID: &parent.ID})

	// 先删子，再删父，然后单独恢复子。
	if err := s.Delete(child.ID, child.Version); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(parent.ID, parent.Version); err != nil {
		t.Fatal(err)
	}

	restored, err := s.Restore(child.ID)
	if err != nil {
		t.Fatalf("恢复子项目: %v", err)
	}
	if restored.ParentID != nil {
		t.Error("父项目仍在回收站时，子项目应提升为根级")
	}
}

func TestRestoreRenamesOnConflict(t *testing.T) {
	s, _ := newStore(t)

	orig, _ := s.Create(project.CreateInput{Name: "项目"})
	if err := s.Delete(orig.ID, orig.Version); err != nil {
		t.Fatal(err)
	}
	// 删除后名称占用解除，可以新建同名项目。
	if _, err := s.Create(project.CreateInput{Name: "项目"}); err != nil {
		t.Fatalf("删除后应允许同名: %v", err)
	}

	restored, err := s.Restore(orig.ID)
	if err != nil {
		t.Fatalf("恢复重名项目: %v", err)
	}
	if restored.Name == "项目" {
		t.Error("恢复时应因重名自动改名")
	}
	if restored.Name != "项目 (2)" {
		t.Errorf("期望改名为「项目 (2)」，得到 %q", restored.Name)
	}
}

func TestUpdateVersionConflict(t *testing.T) {
	s, _ := newStore(t)

	p, _ := s.Create(project.CreateInput{Name: "项目"})
	name := "改名后"
	updated, err := s.Update(project.UpdateInput{ID: p.ID, Name: &name, Version: p.Version})
	if err != nil {
		t.Fatalf("改名: %v", err)
	}
	if updated.Version != p.Version+1 {
		t.Errorf("版本应递增到 %d，得到 %d", p.Version+1, updated.Version)
	}

	// 用旧版本再改一次应冲突。
	name2 := "再改"
	_, err = s.Update(project.UpdateInput{ID: p.ID, Name: &name2, Version: p.Version})
	wantCode(t, err, apierr.VersionConflict)
}

func TestSortOrderAppendsWithinSiblings(t *testing.T) {
	s, _ := newStore(t)

	root, _ := s.Create(project.CreateInput{Name: "根"})
	a, _ := s.Create(project.CreateInput{Name: "A", ParentID: &root.ID})
	b, _ := s.Create(project.CreateInput{Name: "B", ParentID: &root.ID})

	if !(a.SortOrder < b.SortOrder) {
		t.Errorf("同级应按创建顺序排列，A=%d B=%d", a.SortOrder, b.SortOrder)
	}

	// 移到新父级后追加到目标同级末尾。
	other, _ := s.Create(project.CreateInput{Name: "另一个根"})
	moved, err := s.Update(project.UpdateInput{
		ID: a.ID, ParentID: project.NewParent(&other.ID), Version: a.Version,
	})
	if err != nil {
		t.Fatalf("移动: %v", err)
	}
	if moved.SortOrder != 0 {
		t.Errorf("移动到空父级下应为 0，得到 %d", moved.SortOrder)
	}
}
