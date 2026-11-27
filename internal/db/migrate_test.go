package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func openTestPools(t *testing.T, path string) *Pools {
	t.Helper()
	p, err := Open(Options{Path: path, ReadConns: 2})
	if err != nil {
		t.Fatalf("打开连接池: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestMigrateCreatesSchemaAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	p := openTestPools(t, path)

	snapDir := filepath.Join(dir, "snapshots")
	res, err := Migrate(p, MigrateOptions{
		DBPath:      path,
		SnapshotDir: snapDir,
		AppVersion:  "test",
	})
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if len(res.Applied) == 0 {
		t.Fatal("期望应用至少一条迁移")
	}
	if res.SnapshotPath == "" {
		t.Fatal("期望生成迁移前快照")
	}
	if _, err := os.Stat(res.SnapshotPath); err != nil {
		t.Fatalf("快照文件不存在: %v", err)
	}

	// 收件箱之外的核心表都应存在。
	for _, table := range []string{"users", "projects", "tasks", "events", "work_logs", "attachments", "task_fts"} {
		var name string
		err := p.Read().QueryRow(`SELECT name FROM sqlite_master WHERE name = ?`, table).Scan(&name)
		if err != nil {
			t.Errorf("表 %s 不存在: %v", table, err)
		}
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	p := openTestPools(t, path)

	opts := MigrateOptions{DBPath: path, SnapshotDir: filepath.Join(dir, "snapshots"), AppVersion: "test"}
	first, err := Migrate(p, opts)
	if err != nil {
		t.Fatalf("首次迁移失败: %v", err)
	}

	second, err := Migrate(p, opts)
	if err != nil {
		t.Fatalf("重复迁移失败: %v", err)
	}
	if len(second.Applied) != 0 {
		t.Errorf("重复迁移不应再应用任何版本，实际为 %v", second.Applied)
	}
	if second.SnapshotPath != "" {
		t.Error("无待执行迁移时不应生成快照")
	}
	if len(first.Applied) == 0 {
		t.Fatal("首次迁移应有应用记录")
	}
}

func TestApplyOneRollsBackOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	p := openTestPools(t, path)

	if err := ensureMigrationTable(p.Write()); err != nil {
		t.Fatalf("建迁移表: %v", err)
	}

	// 前半句合法、后半句非法的迁移必须整体回滚。
	bad := Migration{
		Version: 9001,
		Name:    "bad",
		SQL:     `CREATE TABLE probe_ok(id INTEGER); CREATE TABLE probe_ok(id INTEGER);`,
	}
	if err := applyOne(p.Write(), bad); err == nil {
		t.Fatal("期望迁移失败")
	}

	var name string
	err := p.Read().QueryRow(`SELECT name FROM sqlite_master WHERE name = 'probe_ok'`).Scan(&name)
	if err == nil {
		t.Error("失败迁移不应留下已创建的表")
	} else if err != sql.ErrNoRows {
		t.Errorf("查询表时出现意外错误: %v", err)
	}

	// 失败迁移也不应写入版本记录。
	var count int
	if err := p.Read().QueryRow(`SELECT count(*) FROM schema_migrations WHERE version = 9001`).Scan(&count); err != nil {
		t.Fatalf("查询迁移记录: %v", err)
	}
	if count != 0 {
		t.Error("失败迁移不应记录版本")
	}
}

func TestPoolsEnforceImmediateTransaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	p := openTestPools(t, path)

	if _, err := p.Write().Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatalf("建表: %v", err)
	}

	tx, err := p.Write().Begin()
	if err != nil {
		t.Fatalf("开启事务: %v", err)
	}
	defer tx.Rollback()

	// immediate 模式下 BEGIN 就已持有写锁，另一连接无法同时开启写事务。
	other, err := Open(Options{Path: path, ReadConns: 1, BusyTimeoutMS: 200})
	if err != nil {
		t.Fatalf("打开第二个连接池: %v", err)
	}
	defer other.Close()

	if _, err := other.Write().Exec(`INSERT INTO t(v) VALUES ('x')`); err == nil {
		t.Error("期望第二个写连接在锁被占用时失败")
	}
}
