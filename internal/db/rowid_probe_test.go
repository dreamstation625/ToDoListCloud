package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestRowidStabilityUnderVacuum 检查没有 INTEGER PRIMARY KEY 的表在 VACUUM 后
// rowid 是否保持不变。搜索索引按 rowid 关联任务，若 VACUUM 会重排 rowid，
// 索引就会指向错误的任务。
func TestRowidStabilityUnderVacuum(t *testing.T) {
	dir := t.TempDir()
	dsn, err := sqliteURI(filepath.Join(dir, "rowid.sqlite"))
	if err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	mustExec(t, db, `CREATE TABLE tasks(id TEXT PRIMARY KEY, title TEXT NOT NULL)`)

	ids := []string{"a", "b", "c", "d"}
	for _, id := range ids {
		mustExec(t, db, `INSERT INTO tasks(id, title) VALUES (?, ?)`, id, "t-"+id)
	}
	mustExec(t, db, `DELETE FROM tasks WHERE id = 'b'`)

	before := rowids(t, db)

	mustExec(t, db, `VACUUM`)

	after := rowids(t, db)

	for id, r := range before {
		if after[id] != r {
			t.Errorf("VACUUM 改变了任务 %s 的 rowid: %d -> %d", id, r, after[id])
		}
	}
	if len(after) != len(before) {
		t.Errorf("行数变化: %d -> %d", len(before), len(after))
	}
	t.Logf("VACUUM 前 rowid=%v，后 rowid=%v", before, after)
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("执行 %q: %v", q, err)
	}
}

func rowids(t *testing.T, db *sql.DB) map[string]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT id, rowid FROM tasks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	out := map[string]int64{}
	for rows.Next() {
		var id string
		var r int64
		if err := rows.Scan(&id, &r); err != nil {
			t.Fatal(err)
		}
		out[id] = r
	}
	return out
}
