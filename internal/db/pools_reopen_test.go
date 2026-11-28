package db_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/internal/db"
)

// TestReopenAfterFailureIsUsable 覆盖「Reopen 失败后还能再 Reopen 」。
//
// 这条对应恢复流程的关键路径：确认恢复时会先关闭句柄、把新数据换进
// 数据根、再重开。新数据如果打不开（备份包里的库是坏的），必须能
// 切回原路径重开——如果失败一次之后池就永久坏掉，回滚也就无从谈起，
// 用户会得到一个「恢复失败且实例再也起不来」的终局。
//
// 曾经的 bug 就在这里：Reopen 没有补默认值，调用方只传 Path 时
// BusyTimeoutMS 是 0，DSN 成了 busy_timeout(0)，每次重开都失败，
// 报错是「busy_timeout 未生效，实际为 0」——完全指不到真正的字段。
func TestReopenAfterFailureIsUsable(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.sqlite")
	bad := filepath.Join(dir, "bad.sqlite")

	p, err := db.Open(db.Options{Path: good, ReadConns: 2})
	if err != nil {
		t.Fatalf("打开: %v", err)
	}
	defer p.Close()

	if _, err := p.Write().Exec(`CREATE TABLE t(x INTEGER)`); err != nil {
		t.Fatalf("建表: %v", err)
	}
	if _, err := p.Write().Exec(`INSERT INTO t(x) VALUES (42)`); err != nil {
		t.Fatalf("写入: %v", err)
	}

	// 一个不是数据库的文件。
	if err := os.WriteFile(bad, []byte("garbage not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.Reopen(db.Options{Path: bad, ReadConns: 2}); err == nil {
		t.Fatal("打开垃圾文件竟然成功了")
	}

	// 关键：失败之后必须能回到可用的库，而且数据还在。
	if err := p.Reopen(db.Options{Path: good, ReadConns: 2}); err != nil {
		t.Fatalf("失败后重开原库仍失败: %v", err)
	}
	var n int
	if err := p.Read().QueryRow(`SELECT x FROM t`).Scan(&n); err != nil {
		t.Fatalf("重开后读不到数据: %v", err)
	}
	if n != 42 {
		t.Fatalf("读到的值 = %d, 期望 42", n)
	}
	// 写也要能用：恢复回滚之后实例必须完全正常。
	if _, err := p.Write().Exec(`INSERT INTO t(x) VALUES (43)`); err != nil {
		t.Fatalf("重开后无法写入: %v", err)
	}
}

// TestReopenUsesDefaults 直接盯住默认值这件事。
//
// 只传 Path 是最容易被调用方写出来的形式（恢复流程正是这样），
// 它必须能正常工作。
func TestReopenUsesDefaults(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.sqlite")
	b := filepath.Join(dir, "b.sqlite")

	p, err := db.Open(db.Options{Path: a})
	if err != nil {
		t.Fatalf("打开: %v", err)
	}
	defer p.Close()

	// 只给 Path，不填 ReadConns 与 BusyTimeoutMS。
	if err := p.Reopen(db.Options{Path: b}); err != nil {
		t.Fatalf("只传 Path 的 Reopen 失败: %v", err)
	}
	var s string
	if err := p.Write().QueryRow(`PRAGMA journal_mode`).Scan(&s); err != nil {
		t.Fatalf("读 journal_mode: %v", err)
	}
	if s != "wal" {
		t.Fatalf("journal_mode = %q, 期望 wal", s)
	}
	var timeout int
	if err := p.Write().QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("读 busy_timeout: %v", err)
	}
	if timeout <= 0 {
		t.Fatalf("busy_timeout = %d，默认值没有生效", timeout)
	}
}
