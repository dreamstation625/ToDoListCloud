// Command todolistcloud 是应用的单一入口。
//
// 子命令：
//
//	serve            启动服务（默认）
//	init-user        初始化使用者账号
//	reset-password   重置密码并撤销所有会话
//	probe            运行技术验证
//	version          打印版本信息
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	// 把 IANA 时区数据库打进二进制。
	// 不依赖宿主系统是否装了 tzdata：精简 Linux 镜像和部分 Windows 环境
	// 缺少 zoneinfo，缺了它 time.LoadLocation 会直接失败，服务无法启动。
	_ "time/tzdata"

	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/logging"
	"github.com/dreamstation625/ToDoListCloud/internal/probe"
	"github.com/dreamstation625/ToDoListCloud/internal/server"
)

// 由构建脚本通过 -ldflags 注入。
var (
	version = "dev"
	commit  = "none"
	builtAt = "unknown"
)

func main() {
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd = args[0]
		args = args[1:]
	}

	var err error
	switch cmd {
	case "serve":
		err = runServe(args)
	case "probe":
		err = runProbe(args)
	case "version":
		fmt.Printf("todolistcloud %s (commit %s, built %s, %s/%s)\n",
			version, commit, builtAt, runtime.GOOS, runtime.GOARCH)
	case "init-user":
		err = runInitUser(args)
	case "reset-password":
		err = runResetPassword(args)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n\n", cmd)
		usage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`用法: todolistcloud [子命令] [参数]

子命令:
  serve             启动 HTTP 服务（默认）
  init-user         初始化使用者账号
  reset-password    重置密码并撤销所有会话
  probe             运行第 0 阶段技术验证
  version           打印版本信息

配置通过环境变量提供，见 .env.example。
`)
}

// runServe 启动服务并处理优雅关闭。
func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dataDir := fs.String("data", "", "数据目录，覆盖 TODOLIST_DATA_DIR")
	listen := fs.String("listen", "", "监听地址，覆盖 TODOLIST_LISTEN")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
		cfg = cfg.WithDerivedPaths()
	}
	if *listen != "" {
		cfg.Listen = *listen
	}

	if err := cfg.Prepare(); err != nil {
		return err
	}

	log, closer, err := logging.NewLogger(cfg.LogDir, "app", cfg.LogMaxBytes, cfg.LogBackups, slog.LevelInfo)
	if err != nil {
		return fmt.Errorf("初始化日志: %w", err)
	}
	defer closer.Close()

	log.Info("启动 ToDoListCloud", "version", version, "dataDir", cfg.DataDir, "listen", cfg.Listen)

	if err := ensureLocalFS(cfg.DataDir); err != nil {
		return err
	}

	pools, err := db.Open(db.Options{Path: cfg.DBPath(), ReadConns: 6})
	if err != nil {
		return fmt.Errorf("打开数据库: %w", err)
	}
	defer pools.Close()

	res, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:       cfg.DBPath(),
		SnapshotDir:  cfg.SnapshotDir(),
		AppVersion:   version,
		SnapshotKeep: cfg.SnapshotKeep,
		Logf: func(format string, a ...any) {
			log.Info(fmt.Sprintf(format, a...))
		},
	})
	if err != nil {
		return fmt.Errorf("数据库迁移失败: %w", err)
	}
	if len(res.Applied) > 0 {
		log.Info("迁移完成", "versions", res.Applied, "snapshot", res.SnapshotPath)
	}

	srv := server.New(cfg, pools, log, server.BuildInfo{Version: version, Commit: commit, BuiltAt: builtAt})

	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		// 上传大文件需要较长的写超时，按附件上限的保守估计设置。
		WriteTimeout: 10 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("开始监听", "addr", cfg.Listen)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-errc:
		return fmt.Errorf("监听失败: %w", err)
	case sig := <-sigc:
		log.Info("收到退出信号，开始优雅关闭", "signal", sig.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("优雅关闭超时: %w", err)
	}
	log.Info("已停止")
	return nil
}

// runProbe 执行第 0 阶段的技术验证。
func runProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	dir := fs.String("dir", "tmp/probe", "验证用临时目录")
	writers := fs.Int("writers", 4, "并发写协程数")
	if err := fs.Parse(args); err != nil {
		return err
	}

	results, err := probe.Run(*dir, *writers)
	if err != nil {
		return err
	}

	failed := 0
	for _, r := range results {
		mark := "PASS"
		if !r.OK {
			mark = "FAIL"
			failed++
		}
		fmt.Printf("[%s] %s\n       %s\n", mark, r.Name, r.Detail)
	}

	fmt.Println("\n事务锁模式对照（读后写，两个独立连接池并发）:")
	for _, r := range probe.CompareTxLock(*dir) {
		fmt.Println("  " + r.String())
	}

	if failed > 0 {
		return fmt.Errorf("%d 项验证未通过", failed)
	}
	return nil
}
