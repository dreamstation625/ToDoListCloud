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

func TestPruneSnapshotsKeepsNewestAndIgnoresForeignFiles(t *testing.T) {
	dir := t.TempDir()

	// 文件名里的时间戳是 20060102-150405，字典序即时间序，
	// 所以这里故意乱序创建，验证按名字而不是 mtime 排序。
	names := []string{
		"pre-migrate-20260101-000000-v1-before-0002.sqlite",
		"pre-migrate-20260301-000000-v3-before-0004.sqlite",
		"pre-migrate-20260201-000000-v2-before-0003.sqlite",
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatalf("造测试文件: %v", err)
		}
	}
	// 非快照文件必须原样保留，不能因为清理把用户手放的备份删掉。
	foreign := filepath.Join(dir, "手动备份.sqlite")
	if err := os.WriteFile(foreign, []byte("x"), 0o644); err != nil {
		t.Fatalf("造非快照文件: %v", err)
	}

	removed, err := pruneSnapshots(dir, 2)
	if err != nil {
		t.Fatalf("轮转失败: %v", err)
	}
	if len(removed) != 1 || removed[0] != names[0] {
		t.Fatalf("期望只删最旧的一份 %s，实际 %v", names[0], removed)
	}

	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录: %v", err)
	}
	got := map[string]bool{}
	for _, e := range left {
		got[e.Name()] = true
	}
	if got[names[0]] {
		t.Error("最旧的快照应被删除")
	}
	for _, n := range names[1:] {
		if !got[n] {
			t.Errorf("较新的快照 %s 不应被删除", n)
		}
	}
	if !got["手动备份.sqlite"] {
		t.Error("非快照命名的文件不应被清理")
	}
}

func TestPruneSnapshotsNoopWhenWithinLimit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pre-migrate-20260101-000000-v1-before-0002.sqlite"), []byte("x"), 0o644); err != nil {
		t.Fatalf("造测试文件: %v", err)
	}
	removed, err := pruneSnapshots(dir, 5)
	if err != nil {
		t.Fatalf("轮转失败: %v", err)
	}
	if len(removed) != 0 {
		t.Errorf("未超限不应删除任何文件，实际 %v", removed)
	}

	// 目录不存在时不应报错：全新安装第一次迁移时快照目录由 Migrate 自己创建。
	removed, err = pruneSnapshots(filepath.Join(dir, "nope"), 5)
	if err != nil {
		t.Errorf("目录不存在不应报错: %v", err)
	}
	if len(removed) != 0 {
		t.Errorf("目录不存在时不应有删除记录，实际 %v", removed)
	}
}

func TestMigrateFailureKeepsSnapshotAndRefusesToApply(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	p := openTestPools(t, path)

	snapDir := filepath.Join(dir, "snapshots")
	if _, err := Migrate(p, MigrateOptions{
		DBPath: path, SnapshotDir: snapDir, AppVersion: "v1", SnapshotKeep: 3,
	}); err != nil {
		t.Fatalf("首次迁移失败: %v", err)
	}

	// 第二条迁移必然失败：重复建表。
	// 直接调 applyOne 无法覆盖「快照已生成 → 迁移失败」这条路径，
	// 所以这里单独验证快照在失败后依然可读、且版本未落库。
	if err := ensureMigrationTable(p.Write()); err != nil {
		t.Fatalf("建迁移表: %v", err)
	}
	snap, err := snapshotDatabase(p.Write(), path, snapDir, "v2", 3)
	if err != nil {
		t.Fatalf("生成快照: %v", err)
	}

	// 取一个必然还没被占用的版本号，而不是写死 3。
	// 这里原本写的是 3，等 0003 迁移真正落地后，真实的 3 号已经应用成功，
	// 再插一条同号的假迁移就会被唯一约束拦下，测试以「版本冲突」失败，
	// 表达的却不是它想测的「迁移失败后回滚」。用最大版本 + 1 才稳定。
	var nextVer int
	if err := p.Read().QueryRow(`SELECT IFNULL(MAX(version), 0) + 1 FROM schema_migrations`).Scan(&nextVer); err != nil {
		t.Fatalf("取下一个迁移版本号: %v", err)
	}

	bad := Migration{Version: nextVer, Name: "bad", SQL: `CREATE TABLE t_probe(id INTEGER); CREATE TABLE t_probe(id INTEGER);`}
	if err := applyOne(p.Write(), bad); err == nil {
		t.Fatal("期望迁移失败")
	}

	if _, err := os.Stat(snap); err != nil {
		t.Fatalf("迁移失败后快照必须保留: %v", err)
	}
	var count int
	if err := p.Read().QueryRow(`SELECT count(*) FROM schema_migrations WHERE version = ?`, nextVer).Scan(&count); err != nil {
		t.Fatalf("查询迁移记录: %v", err)
	}
	if count != 0 {
		t.Error("失败迁移不应落版本记录")
	}

	// 快照必须是一份可独立打开、且保留迁移前状态的完整副本。
	uri, err := sqliteURI(snap)
	if err != nil {
		t.Fatalf("解析快照路径: %v", err)
	}
	check, err := sql.Open("sqlite", uri+"?_pragma=query_only(1)")
	if err != nil {
		t.Fatalf("打开快照: %v", err)
	}
	defer check.Close()

	var integrity string
	if err := check.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatalf("完整性检查: %v", err)
	}
	if integrity != "ok" {
		t.Errorf("快照完整性检查未通过: %s", integrity)
	}
	var tableCount int
	if err := check.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 't_probe'`).Scan(&tableCount); err != nil {
		t.Fatalf("查询快照: %v", err)
	}
	if tableCount != 0 {
		t.Error("快照不应包含失败迁移的任何痕迹")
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
