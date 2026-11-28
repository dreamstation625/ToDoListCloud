package task_test

import (
	"testing"
)

// TestPurgeRemovesOrphanSeries 彻底删除模板任务时，它的重复系列要一起走。
//
// 背景：recurrence_series 没有指向 tasks 的外键（它指向任务或日程，
// 单列无法建外键），所以删任务不会级联删系列。留下的系列会被后台
// 作业继续物化，表现为「删掉的任务每天又冒出来一条」。
func TestPurgeRemovesOrphanSeries(t *testing.T) {
	e := newEnv(t)

	tpl := mkTask(t, e, "重复任务的模板")
	insertSeries(t, e, "s1", tpl.ID)

	if err := e.store.Delete(tpl.ID, tpl.Version); err != nil {
		t.Fatalf("删除模板: %v", err)
	}
	if err := e.store.Purge(tpl.ID); err != nil {
		t.Fatalf("彻底删除: %v", err)
	}

	if n := countSeries(t, e, "s1"); n != 0 {
		t.Fatalf("没有其它实例的系列应被清掉，仍剩 %d 条", n)
	}
}

// TestPurgeKeepsSeriesWithOtherInstances 已生成过实例的系列要保留。
//
// 那些实例是历史事实，删掉等于抹掉记录。系列本身此时确实没有模板
// 可复制了，但那是一个可观测的失败（物化时模板缺失），比静默删掉
// 整段历史更好。
func TestPurgeKeepsSeriesWithOtherInstances(t *testing.T) {
	e := newEnv(t)

	tpl := mkTask(t, e, "模板")
	inst := mkTask(t, e, "已生成的实例")
	insertSeries(t, e, "s2", tpl.ID)
	insertOccurrence(t, e, "s2", "2026-11-27", inst.ID)

	if err := e.store.Delete(tpl.ID, tpl.Version); err != nil {
		t.Fatalf("删除模板: %v", err)
	}
	if err := e.store.Purge(tpl.ID); err != nil {
		t.Fatalf("彻底删除: %v", err)
	}

	if n := countSeries(t, e, "s2"); n != 1 {
		t.Fatalf("还有实例的系列应保留，得到 %d 条", n)
	}
}

// ---- 辅助 ----

func insertSeries(t *testing.T, e *env, id, resourceID string) {
	t.Helper()
	ts := "2026-11-27T00:00:00Z"
	if _, err := e.pools.Write().Exec(
		`INSERT INTO recurrence_series(id, resource_type, resource_id, project_id,
		        rule, time_zone, anchor_at, state, generation, all_day,
		        version, created_at, updated_at)
		 VALUES (?, 'task', ?, ?, ?, 'Asia/Shanghai', ?, 'active', 0, 1, 1, ?, ?)`,
		id, resourceID, e.inboxID,
		`{"kind":"daily"}`, ts, ts, ts); err != nil {
		t.Fatalf("插入系列 %s: %v", id, err)
	}
}

func insertOccurrence(t *testing.T, e *env, seriesID, key, resourceID string) {
	t.Helper()
	ts := "2026-11-27T00:00:00Z"
	if _, err := e.pools.Write().Exec(
		`INSERT INTO recurrence_occurrences(series_id, occurrence_key, planned_at,
		        resource_id, state, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'materialized', ?, ?)`,
		seriesID, key, ts, resourceID, ts, ts); err != nil {
		t.Fatalf("插入发生: %v", err)
	}
}

func countSeries(t *testing.T, e *env, id string) int {
	t.Helper()
	var n int
	if err := e.pools.Read().QueryRow(
		`SELECT count(*) FROM recurrence_series WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("统计系列: %v", err)
	}
	return n
}
