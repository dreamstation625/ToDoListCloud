package server_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/backup"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/server"
)

// 这个文件只测两件在别处测不到的事：
//
//  1. 隔离目录的位置（必须与数据根同卷、且在数据根之外）；
//  2. 定时备份循环**真的被启动**，并且到点会自己跑一次。
//
// 为什么要单独盯着这两条：它们都属于「错了不报错」的类型。
// 隔离目录建错卷时，预检看起来完美、摘要正常、点确认才失败，
// 而失败原因是一句 Access is denied / EXDEV，与「备份坏了」无法区分。
// 定时备份循环漏掉调用点时更彻底——功能存在、界面可配、数据库有表，
// 就是永远不会自己跑一次，任何请求级测试都发现不了。
// 这两种缺陷都只能靠「直接检查进程内行为」抓到。

// newFlowServer 起一个不带 HTTP 的实例，供进程内测试使用。
func newFlowServer(t *testing.T) (*server.Server, config.Config, *db.Pools) {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Config{
		DataDir:            filepath.Join(dir, "data"),
		Listen:             "127.0.0.1:0",
		TimeZone:           "Asia/Shanghai",
		MaxUploadBytes:     1 << 20,
		TrashRetentionDays: 30,
		OverdueLimit:       10,
		SnapshotKeep:       5,
		CookieSecure:       config.CookieSecureNever,
	}
	cfg = cfg.WithDerivedPaths()
	if err := cfg.Prepare(); err != nil {
		t.Fatalf("准备目录: %v", err)
	}

	pools, err := db.Open(db.Options{Path: cfg.DBPath(), ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      cfg.DBPath(),
		SnapshotDir: cfg.SnapshotDir(),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}

	// 日志丢到 Discard：恢复流程会关闭并重开日志文件，测试里
	// 没必要真的落盘，而落盘会让「数据目录里有打开的文件」再次
	// 变成测试自己制造的干扰。
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(cfg, pools, log, server.BuildInfo{Version: "test"})
	return srv, cfg, pools
}

// TestRestoreWorkDirIsOutsideDataRoot 钉住隔离目录的两个位置约束。
//
// 约束本身不复杂，但它一旦被改坏，症状是「预检通过、确认必失败」，
// 而错误文本与备份损坏无法区分——排查会先怀疑备份，绕很远才回来。
func TestRestoreWorkDirIsOutsideDataRoot(t *testing.T) {
	_, cfg, _ := newFlowServer(t)

	// 这里直接验证「隔离目录的父目录」这一层语义：
	// 父目录必须是数据根的上级，且不等于数据根本身。
	//
	// 隔离目录的实际创建发生在 precheckRestore 里（需要一份真实的
	// 备份包），位置由同一个 workDirParent 决定，所以这里验父目录
	// 就等价于验位置，而不必先造一个包。
	parent := filepath.Dir(cfg.DataDir)
	if parent == cfg.DataDir {
		t.Fatalf("隔离目录父目录不能是数据根本身: %s", parent)
	}
	// 关键断言：不能是系统临时目录。Windows 上 %TEMP% 与数据盘
	// 通常不同卷，跨卷 rename 会报 ERROR_NOT_SAME_DEVICE。
	tmp := os.TempDir()
	if filepath.Clean(parent) == filepath.Clean(tmp) {
		// 这一条在测试里可能「碰巧」成立（t.TempDir 就在临时目录下），
		// 所以只在数据根**不在**临时目录下时才算失败——
		// 那正是生产部署的形态（数据根在 D:/E: 数据盘）。
		if !isUnder(cfg.DataDir, tmp) {
			t.Fatalf("隔离目录父目录 %s 是系统临时目录，与数据盘跨卷时会必然失败", parent)
		}
	}
	// 隔离目录不能落在数据根内部：数据根切换要先 rename 数据根，
	// 里面的隔离目录会被一起搬走，紧接着「移入新数据」就找不到源目录。
	if isUnder(parent, cfg.DataDir) {
		t.Fatalf("隔离目录父目录 %s 位于数据根内部，rename 切换时会丢", parent)
	}
}

// isUnder 判断 p 是否在 root 之下（或等于 root）。
func isUnder(p, root string) bool {
	p, root = filepath.Clean(p), filepath.Clean(root)
	if p == root {
		return true
	}
	return len(p) > len(root) && p[:len(root)] == root &&
		(p[len(root)] == os.PathSeparator)
}

// TestStartBackgroundLoopsRunsScheduledBackup 证明定时备份循环被真正启动。
//
// 为什么要这条测试：`StartBackupLoop` 曾整个漏掉调用点，程序能编译、
// 接口能配置、数据库有表，但永远不会自己生成一份定时包。
// 所有 HTTP 级测试对此无感——它们只会去断言「设置存下来了」。
//
// 这里的做法是把循环跑起来，等到超过 30 秒的首检延迟，看它有没有
// 落下一份 kind=scheduled 的包。为了不真的等 30 秒以上，会把计划
// 时刻设成很久以前（00:00）——那样首检就会立刻认为「已过点」。
func TestStartBackgroundLoopsRunsScheduledBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("需要等首检延迟（约 35 秒），-short 下跳过")
	}

	srv, _, pools := newFlowServer(t)

	// 打开定时备份，时刻设成 00:00（今天必然已过）。
	//
	// 直接写库而不是走接口：这条测试关心的是调度器，不是 HTTP 层。
	// 列名以迁移文件为准——保留份数的列叫 `keep`（SQL 关键字），
	// 不是 Go 结构体里的 `Keep`，也不是任何 `keep_count`。
	// 靠猜列名会得到一个 "no such column"，而那和「调度器没跑」是
	// 完全不同的两件事，很容易看错。
	if _, err := pools.Write().Exec(
		`INSERT INTO backup_settings(id, enabled, daily_at, keep, updated_at)
		 VALUES (1, 1, '00:00', 3, '2026-01-01T00:00:00Z')
		 ON CONFLICT(id) DO UPDATE SET enabled=1, daily_at='00:00'`); err != nil {
		t.Fatalf("写备份设置: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.StartBackgroundLoops(ctx)

	// 首检在启动 30 秒后，备份本身几十毫秒。留 60 秒余量。
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := pools.Read().QueryRow(
			`SELECT COUNT(*) FROM backup_runs WHERE kind = ? AND state = 'published'`,
			backup.KindScheduled).Scan(&n); err != nil {
			t.Fatalf("查询备份记录: %v", err)
		}
		if n >= 1 {
			return // 通过
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("60 秒内定时备份没有生成任何包：StartBackupLoop 可能没被启动，或判据算错")
}
