package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestFTS5DeleteSupport 验证两件事：
//  1. 无内容表（content=”）是否支持按 rowid 删除；
//  2. 普通 FTS5 表能否挂在 tasks.rowid 上做删除。
//
// 结论决定 task_fts 的建表方式：无内容表省一半存储，但旧版 SQLite
// 不支持 DELETE，只能靠 'delete' 命令回传原文，而原文我们并不保留。
func TestFTS5DeleteSupport(t *testing.T) {
	dir := t.TempDir()
	dsn, err := sqliteURI(filepath.Join(dir, "fts.sqlite"))
	if err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(`CREATE TABLE tasks(
		id TEXT PRIMARY KEY, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE VIRTUAL TABLE fts_cl
		USING fts5(content, content='', tokenize='unicode61')`); err != nil {
		t.Fatalf("创建无内容 FTS5 表失败（编译期可能未启用 FTS5）: %v", err)
	}

	if _, err := db.Exec(`INSERT INTO tasks(id, body) VALUES ('a','发布会材料')`); err != nil {
		t.Fatal(err)
	}
	var rowid int64
	if err := db.QueryRow(`SELECT rowid FROM tasks WHERE id='a'`).Scan(&rowid); err != nil {
		t.Fatalf("tasks 表没有可用的 rowid: %v", err)
	}

	if _, err := db.Exec(`INSERT INTO fts_cl(rowid, content) VALUES (?, ?)`,
		rowid, "发布 布会 会材 材料"); err != nil {
		t.Fatalf("写入无内容索引失败: %v", err)
	}

	var n int
	if err := db.QueryRow(`SELECT count(*) FROM fts_cl WHERE fts_cl MATCH ?`, `"发布"`).Scan(&n); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("索引未命中，得到 %d 条", n)
	}

	// 关键验证：无内容表按 rowid 删除。
	_, delErr := db.Exec(`DELETE FROM fts_cl WHERE rowid = ?`, rowid)
	t.Logf("无内容表 DELETE 结果: %v", delErr)

	if delErr == nil {
		if err := db.QueryRow(`SELECT count(*) FROM fts_cl WHERE fts_cl MATCH ?`, `"发布"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("删除后仍能命中 %d 条", n)
		}
		t.Log("结论：无内容 FTS5 表支持按 rowid 删除")
	} else {
		t.Log("结论：无内容 FTS5 表不支持按 rowid 删除，需改为普通 FTS5 表")
	}

	// 普通 FTS5 表作为对照，确认删除方式可用。
	if _, err := db.Exec(`CREATE VIRTUAL TABLE fts_plain
		USING fts5(content, tokenize='unicode61')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fts_plain(rowid, content) VALUES (?, ?)`,
		rowid, "发布 布会 会材 材料"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM fts_plain WHERE rowid = ?`, rowid); err != nil {
		t.Fatalf("普通 FTS5 表应支持按 rowid 删除: %v", err)
	}
}
