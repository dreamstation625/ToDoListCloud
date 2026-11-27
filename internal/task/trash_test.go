package task_test

import (
	"testing"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// mkTask 建一条落在收件箱的任务。
func mkTask(t *testing.T, e *env, title string) task.Task {
	t.Helper()
	out, err := e.store.Create(task.CreateInput{Title: title, ProjectID: e.inboxID})
	if err != nil {
		t.Fatalf("建任务 %q: %v", title, err)
	}
	return out
}

func TestTrashListsOnlyDeletedAndHidesCascadedChildren(t *testing.T) {
	e := newEnv(t)

	parent := mkTask(t, e, "父任务")
	child, err := e.store.Create(task.CreateInput{
		Title: "子任务", ProjectID: e.inboxID, ParentID: &parent.ID,
	})
	if err != nil {
		t.Fatalf("建子任务: %v", err)
	}
	alive := mkTask(t, e, "活着的任务")

	if err := e.store.Delete(parent.ID, parent.Version); err != nil {
		t.Fatalf("删除父任务: %v", err)
	}

	res, err := e.store.ListTrash(task.TrashFilter{})
	if err != nil {
		t.Fatalf("列回收站: %v", err)
	}

	// 父任务和子任务都进了回收站，但子任务不该单独占一行——
	// 它在界面上挂在父任务下面，恢复父任务时一起回来。
	if len(res.Items) != 2 {
		t.Fatalf("回收站应有两项（父+子），实际 %d", len(res.Items))
	}
	foundParent, foundChild := false, false
	for _, it := range res.Items {
		switch it.ID {
		case parent.ID:
			foundParent = true
			if it.DeletedByTask != nil {
				t.Error("父任务是主动删除的，DeletedByTask 应为空")
			}
		case child.ID:
			foundChild = true
			if it.DeletedByTask == nil || *it.DeletedByTask != parent.ID {
				t.Errorf("子任务应记录因父任务而删，实际 %v", it.DeletedByTask)
			}
		case alive.ID:
			t.Error("活着的任务不应出现在回收站")
		}
	}
	if !foundParent || !foundChild {
		t.Error("回收站应同时包含父任务与子任务")
	}
	if res.Total != 2 {
		t.Errorf("total 应为 2，实际 %d", res.Total)
	}
}

func TestRestoreParentBringsBackChildren(t *testing.T) {
	e := newEnv(t)

	parent := mkTask(t, e, "父任务")
	child, err := e.store.Create(task.CreateInput{
		Title: "子任务", ProjectID: e.inboxID, ParentID: &parent.ID,
	})
	if err != nil {
		t.Fatalf("建子任务: %v", err)
	}
	if err := e.store.Delete(parent.ID, parent.Version); err != nil {
		t.Fatalf("删除父任务: %v", err)
	}

	restored, err := e.store.Restore(parent.ID)
	if err != nil {
		t.Fatalf("恢复父任务: %v", err)
	}
	if restored.ID != parent.ID {
		t.Errorf("恢复的应是父任务自身")
	}

	// 子任务应一并回来，且父级关系不断。
	got, err := e.store.Get(child.ID)
	if err != nil {
		t.Fatalf("子任务未一并恢复: %v", err)
	}
	if got.ParentID == nil || *got.ParentID != parent.ID {
		t.Errorf("恢复后子任务的父级关系应保持，实际 %v", got.ParentID)
	}

	// 回收站应已清空。
	res, err := e.store.ListTrash(task.TrashFilter{})
	if err != nil {
		t.Fatalf("列回收站: %v", err)
	}
	if len(res.Items) != 0 {
		t.Errorf("恢复后回收站应为空，实际 %d 项", len(res.Items))
	}
}

func TestRestoreChildFromTrashPromotesToTopLevel(t *testing.T) {
	e := newEnv(t)

	parent := mkTask(t, e, "父任务")
	child, err := e.store.Create(task.CreateInput{
		Title: "子任务", ProjectID: e.inboxID, ParentID: &parent.ID,
	})
	if err != nil {
		t.Fatalf("建子任务: %v", err)
	}
	if err := e.store.Delete(parent.ID, parent.Version); err != nil {
		t.Fatalf("删除父任务: %v", err)
	}

	// 只恢复子任务：父任务仍在回收站，子任务必须提为顶层，
	// 否则会出现「可见任务挂在不可见父级下」，前端渲染时整条消失。
	restored, err := e.store.Restore(child.ID)
	if err != nil {
		t.Fatalf("恢复子任务: %v", err)
	}
	if restored.ParentID != nil {
		t.Errorf("父任务仍在回收站时，子任务应提为顶层，实际父级 %v", restored.ParentID)
	}
}

func TestPurgeRefusesAliveTask(t *testing.T) {
	e := newEnv(t)
	alive := mkTask(t, e, "活着的任务")

	// 直接彻底删除活任务会让「误点删除」失去挽回余地，必须拒绝。
	err := e.store.Purge(alive.ID)
	if err == nil {
		t.Fatal("期望拒绝彻底删除未删除的任务")
	}
	if apierr.CodeOf(err) != apierr.InvalidArgument {
		t.Errorf("期望 InvalidArgument，实际 %v", apierr.CodeOf(err))
	}

	if _, err := e.store.Get(alive.ID); err != nil {
		t.Errorf("被拒绝后任务应仍然存在: %v", err)
	}
}

func TestPurgeRemovesTaskAndCascadedChildren(t *testing.T) {
	e := newEnv(t)

	parent := mkTask(t, e, "父任务")
	child, err := e.store.Create(task.CreateInput{
		Title: "子任务", ProjectID: e.inboxID, ParentID: &parent.ID,
	})
	if err != nil {
		t.Fatalf("建子任务: %v", err)
	}
	if err := e.store.Delete(parent.ID, parent.Version); err != nil {
		t.Fatalf("删除父任务: %v", err)
	}

	if err := e.store.Purge(parent.ID); err != nil {
		t.Fatalf("彻底删除: %v", err)
	}

	// 两条都应从库里消失，包括数据库行本身而不只是标记。
	for _, id := range []string{parent.ID, child.ID} {
		var n int
		if err := e.pools.Read().QueryRow(`SELECT count(*) FROM tasks WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatalf("查询任务: %v", err)
		}
		if n != 0 {
			t.Errorf("任务 %s 应被物理删除", id)
		}
		// 搜索索引不能留下孤儿行。
		if err := e.pools.Read().QueryRow(
			`SELECT count(*) FROM task_fts WHERE rowid = (SELECT rowid FROM tasks WHERE id = ?)`, id).Scan(&n); err != nil {
			t.Fatalf("查询索引: %v", err)
		}
		if n != 0 {
			t.Errorf("任务 %s 的搜索索引残留", id)
		}
	}

	res, err := e.store.ListTrash(task.TrashFilter{})
	if err != nil {
		t.Fatalf("列回收站: %v", err)
	}
	if len(res.Items) != 0 {
		t.Errorf("彻底删除后回收站应为空，实际 %d 项", len(res.Items))
	}
}

func TestPurgeAllEmptiesTrash(t *testing.T) {
	e := newEnv(t)

	for i := 0; i < 3; i++ {
		tk := mkTask(t, e, "待清理")
		if err := e.store.Delete(tk.ID, tk.Version); err != nil {
			t.Fatalf("删除任务: %v", err)
		}
	}

	n, err := e.store.PurgeAll("")
	if err != nil {
		t.Fatalf("清空回收站: %v", err)
	}
	if n != 3 {
		t.Errorf("应清空 3 条，实际 %d", n)
	}

	res, err := e.store.ListTrash(task.TrashFilter{})
	if err != nil {
		t.Fatalf("列回收站: %v", err)
	}
	if len(res.Items) != 0 || res.Total != 0 {
		t.Errorf("清空后回收站应为空，实际 %d 项 / total=%d", len(res.Items), res.Total)
	}
}

func TestTrashPaginationCoversAllItems(t *testing.T) {
	e := newEnv(t)

	const total = 7
	for i := 0; i < total; i++ {
		tk := mkTask(t, e, "条目")
		if err := e.store.Delete(tk.ID, tk.Version); err != nil {
			t.Fatalf("删除任务: %v", err)
		}
	}

	// 每页 3 条翻到底，不能重复也不能遗漏。同一秒内删除多条时
	// deleted_at 相同，靠 id 兜底才能稳定翻页。
	seen := map[string]int{}
	cursor := ""
	pages := 0
	for {
		res, err := e.store.ListTrash(task.TrashFilter{Limit: 3, Cursor: cursor})
		if err != nil {
			t.Fatalf("列回收站: %v", err)
		}
		for _, it := range res.Items {
			seen[it.ID]++
		}
		pages++
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
		if pages > 10 {
			t.Fatal("翻页未终止")
		}
	}

	if len(seen) != total {
		t.Errorf("应翻到 %d 条，实际 %d", total, len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("条目 %s 出现 %d 次，应恰好 1 次", id, n)
		}
	}
}

func TestTrashSearchEscapesWildcards(t *testing.T) {
	e := newEnv(t)

	a := mkTask(t, e, "进度 100% 完成")
	b := mkTask(t, e, "进度 100 完成")
	for _, tk := range []task.Task{a, b} {
		if err := e.store.Delete(tk.ID, tk.Version); err != nil {
			t.Fatalf("删除任务: %v", err)
		}
	}

	// % 必须当字面量处理，否则「100%」会变成「100 后跟任意内容」，
	// 把「进度 100 完成」也搜出来。
	res, err := e.store.ListTrash(task.TrashFilter{Search: "100%"})
	if err != nil {
		t.Fatalf("搜索回收站: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("应只命中 1 条，实际 %d", len(res.Items))
	}
	if res.Items[0].ID != a.ID {
		t.Errorf("应命中带百分号的那条")
	}
}

func TestPurgeExpiredRespectsRetention(t *testing.T) {
	e := newEnv(t)

	old := mkTask(t, e, "很久以前删除")
	if err := e.store.Delete(old.ID, old.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}
	// 把删除时间改到 40 天前，模拟超过 30 天保留期。
	if _, err := e.pools.Write().Exec(
		`UPDATE tasks SET deleted_at = '2026-01-01T00:00:00Z' WHERE id = ?`, old.ID); err != nil {
		t.Fatalf("改写删除时间: %v", err)
	}

	recent := mkTask(t, e, "刚删除")
	if err := e.store.Delete(recent.ID, recent.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}

	n, err := e.store.PurgeExpired(30)
	if err != nil {
		t.Fatalf("清理过期条目: %v", err)
	}
	if n != 1 {
		t.Errorf("应只清理 1 条过期条目，实际 %d", n)
	}

	res, err := e.store.ListTrash(task.TrashFilter{})
	if err != nil {
		t.Fatalf("列回收站: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != recent.ID {
		t.Errorf("保留期内的条目应留下，实际 %+v", res.Items)
	}

	// 保留期为 0 表示不自动清理，直接跳过。
	if n, err := e.store.PurgeExpired(0); err != nil || n != 0 {
		t.Errorf("保留期为 0 时不应清理，实际 n=%d err=%v", n, err)
	}
}
