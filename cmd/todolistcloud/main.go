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
	"io"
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
	"github.com/dreamstation625/ToDoListCloud/web"
)

// 由构建脚本通过 -ldflags 注入。
var (
	version = "dev"
	commit  = "none"
	builtAt = "unknown"
	// frontendAt 是前端产物的构建时间，由构建脚本读 web/dist 的 mtime 注入。
	//
	// 单独记这一项，是因为「二进制是新编的、里面装的前端却是旧的」这种
	// 状态毫无征兆：编译成功、启动正常、界面能开，只是内容落后于源码。
	// 有了它，version 命令和启动日志就能直接看出前端是什么时候构建的，
	// 与二进制自身的 builtAt 一比就知道有没有脱节。
	frontendAt = "unknown"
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
		fmt.Printf("frontend built %s\n", frontendAt)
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
	// 单列一行前端构建时间：与上面的 builtAt 对照即可发现「前端没重建」。
	log.Info("前端产物", "builtAt", frontendAt)

	// 前端是否可用在编译期就定死了（embed 进二进制）。这里提前在日志里
	// 说一句，是为了避免「服务起来了、API 正常、打开页面一片空白」这种
	// 最难自查的状态：用户通常先怀疑浏览器或反代，而不是二进制没嵌前端。
	if !web.HasIndex() {
		log.Warn("二进制内没有前端产物，页面不可用（API 仍正常）。" +
			"请在仓库根目录执行 ./build.sh 或 build.bat 重新构建")
	}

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

	srv := server.New(cfg, pools, log, server.BuildInfo{
		Version:    version,
		Commit:     commit,
		BuiltAt:    builtAt,
		FrontendAt: frontendAt,
	})

	// 把日志句柄交给 server，让恢复流程在切换数据根之前能关掉它。
	//
	// 为什么必须接这根线：数据根切换靠的是两次目录 rename，而 Windows 上
	// 只要目录里还有任何打开的文件，整目录 rename 就 Access is denied。
	// 日志默认在 <dataRoot>/logs/app.log，恢复流程自己也在写日志，
	// 句柄必然开着——不关就是 100% 切换失败，而用户看到的是
	// 「恢复失败，原有数据已保留」，完全想不到问题出在日志文件上。
	//
	// opener 让 server 在换完数据根后按新路径重开日志。这里重新算一遍
	// cfg.LogDir 而不是沿用旧的：新数据根在别的盘上时，旧路径已经不存在。
	srv.SetLogCloser(closer, func(dataDir string) (*slog.Logger, io.Closer, error) {
		// 必须走 WithDerivedPaths：LogDir 是由 DataDir 推导出来的，
		// 只改 DataDir 的话日志还会写回旧目录——而那个目录已经被
		// rename 成 .before-xxx 了，等于恢复后日志凭空断了。
		next := cfg
		next.DataDir = dataDir
		next = next.WithDerivedPaths()
		return logging.NewLogger(next.LogDir, "app", next.LogMaxBytes, next.LogBackups, slog.LevelInfo)
	})

	// 按环境变量建号（若配了且库里还没有账号）。
	//
	// 放在起 HTTP 之前：这样从第一个请求进来开始，实例的状态就是
	// 确定的——要么有账号（登录），要么没有（首启设置页）。如果放到
	// 服务起来之后异步做，中间那段窗口里界面上会先显示「创建账号」，
	// 用户填完提交却发现账号已经存在了。
	//
	// 失败直接终止启动。密码太短之类的配置错误，让人看不见地起一个
	// 半残实例，比启动失败难排查得多。
	if err := srv.BootstrapFromEnv(context.Background()); err != nil {
		return err
	}

	// 后台循环：重复物化、提醒投递、逾期催办。
	//
	// 顺序与依赖有讲究：
	//   - 重复物化必须最先跑，否则「刚物化出来的任务」的提醒要多等一轮；
	//   - 提醒投递在它之后，每次投递前还会二次核对任务状态；
	//   - 催办独立成一条，它按天而不是按分钟判断。
	//
	// 为什么必须有启动补齐：停机期间到期的发生与提醒都不会自己冒出来。
	// 没有这一步，服务器半夜重启一次，第二天就少了一整批重复任务与
	// 一批提醒，而且少得无声无息——这正是 AC-07 要求「重启后实例去重」、
	// 开发文档 3.3 要求「补发有意义的普通提醒」的原因：
	// 既要补齐，又不能补出重复。
	bgCtx, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()
	srv.StartBackgroundLoops(bgCtx)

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
