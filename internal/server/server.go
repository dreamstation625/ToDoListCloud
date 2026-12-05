package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/attachment"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
	"github.com/dreamstation625/ToDoListCloud/internal/backup"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/convert"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/dependency"
	"github.com/dreamstation625/ToDoListCloud/internal/event"
	"github.com/dreamstation625/ToDoListCloud/internal/myday"
	"github.com/dreamstation625/ToDoListCloud/internal/notify"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/recurrence"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
	"github.com/dreamstation625/ToDoListCloud/internal/update"
	"github.com/dreamstation625/ToDoListCloud/internal/view"
	"github.com/dreamstation625/ToDoListCloud/web"
)

// Server 汇聚 HTTP 层依赖。
type Server struct {
	cfg   config.Config
	pools *db.Pools
	log   *slog.Logger
	// logCloser 是日志文件的句柄（轮转写入器）。
	//
	// 必须持有它：恢复时的数据根切换要靠两次目录 rename 完成，而
	// Windows 上只要目录里还有任何一个打开的文件，整目录 rename 就会
	// Access is denied。日志默认落在 <dataRoot>/logs/app.log，恢复流程
	// 本身也在写日志，句柄必然开着——不关就 100% 切换失败。
	//
	// 关闭后由 reinitComponents 按新数据根重新打开。
	logCloser io.Closer
	// logOpener 按新数据根重建 logger；由 cmd 注入，见 SetLogCloser。
	logOpener   func(dataDir string) (*slog.Logger, io.Closer, error)
	auth        *auth.Service
	projects    *project.Store
	tasks       *task.Store
	views       *view.Store
	myday       *myday.Store
	attachments *attachment.Store
	events      *event.Store
	deps        *dependency.Store
	series      *recurrence.Store
	reminders   *reminder.Store
	notify      *notify.Config
	converter   convert.Converter
	// converting 记录正在转换中的附件 ID。
	//
	// 上传后异步转换，而列表接口也会对 pending 的补转换。两者可能同时
	// 盯上同一条：不加去重就会起两个 LibreOffice 进程转同一个文件，
	// 白白吃掉并发位（默认只有 2 个），把别的作业挤在后面。
	//
	// 只存内存：转换本身幂等，进程重启后 pending 会由列表请求重新触发，
	// 不需要持久化。
	converting *sync.Map
	start      time.Time
	build      BuildInfo

	// updates 检查上游有没有更新的正式版本。
	//
	// 检查由服务端发起：自托管实例常常部署在没有外网出口的内网里，
	// 浏览器能出网不代表服务端能，反过来服务端能出网时浏览器必然
	// 也能拿到结果。缓存在 Checker 内部，不占进程外资源。
	updates *update.Checker

	// 备份与恢复。backups 负责包的生成/校验/保留，
	// backupState 负责「恢复中」这类跨请求的进程内状态。
	backups      *backup.Manager
	backupStore  *backup.Store
	backupGate   *backup.Gate
	restoreState *restoreState
	// restores 记录已上传并预检通过的包，等待用户确认。
	restores *restoreQueue
}

// BuildInfo 是编译期注入的版本信息。
type BuildInfo struct {
	Version string
	Commit  string
	BuiltAt string
	// FrontendAt 是前端产物的构建时间。为 "unknown" 说明是直接 go build
	// 编出来的，前端时间没有注入——此时很可能嵌的是历史遗留的旧产物。
	FrontendAt string
}

// New 构造 Server。
func New(cfg config.Config, pools *db.Pools, log *slog.Logger, build BuildInfo) *Server {
	// 时区在 config.Validate 里已经校验过，这里失败属不可达，
	// 但仍退化成 UTC 而不是 panic：一个坏的时区配置不该让整个实例无法启动。
	loc, err := time.LoadLocation(cfg.TimeZone)
	if err != nil {
		log.Warn("时区无法识别，回退 UTC", "timeZone", cfg.TimeZone, "error", err)
		loc = time.UTC
	}

	tasks := task.NewStore(pools)
	attachments := attachment.NewStore(pools, attachment.Options{
		AttachmentsDir: cfg.AttachmentsDir(),
		TempDir:        cfg.TempDir(),
		MaxBytes:       cfg.MaxUploadBytes,
	})
	deps := dependency.NewStore(pools)

	// 开工前校验前置是否都完成。用回调接线，让 task 与 dependency
	// 两个领域包互不相识——它们各自只需要连接池。
	tasks.SetStartGuard(deps.EnsureStartable)

	// 彻底删除任务时清理物理文件。用回调而不是让 task 直接依赖
	// attachment 包，避免两个包互相 import 成环。
	tasks.SetReclaimHook(func(keys []string) {
		removed, errs := attachments.Reclaim(keys)
		if len(errs) > 0 {
			// 文件残留比误删安全，记日志让后续清理再试，不影响删除结果。
			log.Warn("附件物理清理未完全成功", "removed", removed, "errors", len(errs), "first", errs[0])
			return
		}
		if removed > 0 {
			log.Info("已清理附件文件", "count", removed)
		}
	})

	// 重复物化需要能建任务，也需要能改系列的进度，两者都在这里接线。
	series := recurrence.NewStore(pools)
	series.SetSpawner(func(in recurrence.SpawnInput) (string, error) {
		t, err := tasks.Create(task.CreateInput{
			ProjectID: in.ProjectID,
			Title:     in.Title,
			Body:      in.Body,
			Start:     in.Start,
			End:       in.End,
			Estimate:  in.Estimate,
		})
		if err != nil {
			return "", err
		}
		return t.ID, nil
	})

	// 通知渠道。装配失败（例如 VAPID 密钥写不下去）不让实例起不来：
	// notify.Build 内部已把密钥失败降级为「push 不可用」，
	// 另外五个渠道与整个待办功能仍然可用。
	notif := notify.Build(notify.Options{
		Pools:     pools,
		ConfigDir: cfg.DataDir,
		Subject:   vapidSubject(cfg),
	})
	if notif.VAPIDErr != nil {
		log.Warn("浏览器推送密钥不可用，Web Push 渠道将被跳过",
			"error", notif.VAPIDErr)
	}

	// 备份门控要在附件存储之后、备份管理器之前建好：
	// 附件的物理删除持有它的读锁，备份打包持有写锁。
	backupGate := backup.NewGate()
	attachments.SetPauser(backupGate)

	s := &Server{
		cfg:   cfg,
		pools: pools,
		log:   log,
		auth: auth.NewService(pools, auth.Options{
			CookieSecure:   auth.CookieSecureMode(cfg.CookieSecure),
			TrustProxy:     cfg.TrustProxy,
			FallbackScheme: cfg.Scheme(),
		}),
		projects:    project.NewStore(pools),
		tasks:       tasks,
		views:       view.NewStore(pools),
		myday:       myday.NewStore(pools, loc),
		attachments: attachments,
		events:      event.NewStore(pools),
		deps:        deps,
		series:      series,
		reminders:   reminder.NewStore(pools),
		notify:      notif,
		converter:   newConverter(cfg, log),
		start:       time.Now(),
		build:       build,

		backupGate:  backupGate,
		backupStore: backup.NewStore(pools, cfg.BackupDir()),
		backups: backup.NewManager(backup.Options{
			Pools:          pools,
			DataDir:        cfg.DataDir,
			AttachmentsDir: cfg.AttachmentsDir(),
			TempDir:        cfg.TempDir(),
			BackupDir:      cfg.BackupDir(),
			AppVersion:     build.Version,
			Gate:           backupGate,
		}),
		restoreState: &restoreState{},
		restores:     newRestoreQueue(),
		converting:   &sync.Map{},

		updates: update.New(),
	}
	s.attachReminderHook()
	return s
}

// attachReminderHook 把提醒重排接到任务存储上。
//
// 必须在返回 Server 之前调用：任务的 Create / Update / transition / Delete
// 都会在事务里查这个钩子，没接上就等于「改期之后提醒还是按旧时刻响」。
func (s *Server) attachReminderHook() {
	s.tasks.SetReminderHook(func(tx *sql.Tx, t task.Task, closed bool) (int, error) {
		return s.reminders.ResyncInTx(tx, resourceOfTask(t), closed)
	})
}

// SetLogCloser 登记日志文件句柄，供恢复时的数据根切换关闭，
// 并同时登记一个「按新数据根重开」的工厂。
//
// 由 cmd 在装配阶段注入（它拿得到 NewLogger 返回的 closer）。
// 不注入时恢复仍能工作，但 Windows 上会在第一次 rename 失败——
// 所以这是一条必须接上的线，而不是可选优化。
//
// opener 收到的参数是新的数据根；它要返回新的 logger 与新的 closer，
// server 会把它们换上，并负责在下次切换时关掉新的 closer。
func (s *Server) SetLogCloser(c io.Closer, opener func(dataDir string) (*slog.Logger, io.Closer, error)) {
	s.logCloser = c
	s.logOpener = opener
}

// reopenLog 在数据根换好之后，把日志文件按新路径重新打开。
func (s *Server) reopenLog(cfg config.Config) error {
	if s.logOpener == nil {
		return nil
	}
	lg, closer, err := s.logOpener(cfg.DataDir)
	if err != nil {
		return err
	}
	s.log = lg
	s.logCloser = closer
	return nil
}

// logWithFallback 在日志句柄已关闭的情况下也要能说一句话。
//
// 恢复流程中途会关闭日志文件（Windows 上不关就无法 rename 目录），
// 这段窗口里的错误只能走控制台。slog 的 handler 持有的是已经 Close
// 的 writer，继续写会拿到 "file already closed"，所以先换一个只写
// 控制台的临时 logger，而不是硬着头皮往旧 handler 里写。
func (s *Server) logWithFallback(level, msg string, err error) {
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})
	tmp := slog.New(h)
	switch level {
	case "Error":
		tmp.Error(msg, "error", err)
	default:
		tmp.Warn(msg, "error", err)
	}
}

// vapidSubject 生成 VAPID 的联系地址。
//
// 优先用外部地址（推送服务在判定滥用时会给这个地址发信），
// 没配时退回一个 mailto 占位——苹果的推送服务会校验 sub 非空。
func vapidSubject(cfg config.Config) string {
	if cfg.PublicURL != "" {
		return cfg.PublicURL
	}
	return "mailto:admin@localhost"
}

// newConverter 决定用哪个 Office 转换器。
//
// 没装 LibreOffice 时退回 Nop：附件上传下载照常工作，只是 Office
// 预览状态落到 unsupported。可选组件缺失不能拖死核心功能。
// 转换器配置目录放在数据目录下，避免写到系统临时目录后被清理策略带走。
func newConverter(cfg config.Config, log *slog.Logger) convert.Converter {
	lo := convert.NewLibreOffice(convert.CIOptions{
		Binary:     cfg.LibreOfficePath,
		ProfileDir: filepath.Join(cfg.DataDir, "lo-profile"),
		Timeout:    convert.DefaultTimeout,
	})
	if lo.Available() {
		log.Info("Office 预览转换器就绪", "converter", lo.Name())
		return lo
	}
	log.Info("未检测到 LibreOffice，Office 文件将不支持在线预览（可下载）")
	return convert.Nop{}
}

// Routes 返回完整的路由表。
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// 公开端点。
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /api/v1/meta", s.handleMeta)
	mux.HandleFunc("GET /api/v1/openapi.yaml", s.handleOpenAPI)
	mux.HandleFunc("POST /api/v1/sessions", s.handleLogin)
	// 首启设置。两个端点都必须免鉴权：首启时还没有任何账号可以验，
	// 而「能不能用」这件事只能靠「库里有多少使用者」来判断——这条
	// 判断在 Service.Setup 的事务里做，不依赖调用方是谁。
	mux.HandleFunc("GET /api/v1/setup", s.handleGetSetup)
	mux.HandleFunc("POST /api/v1/setup", s.handleSetup)
	// 退出允许在会话已失效时调用，CSRF 在处理器内部按需校验。
	mux.HandleFunc("DELETE /api/v1/sessions/current", s.handleLogout)

	// 需要登录的端点。
	mux.HandleFunc("GET /api/v1/me", s.requireAuth(s.handleMe))
	mux.HandleFunc("PATCH /api/v1/preferences", s.requireAuth(s.handlePatchPreferences))
	// 检查更新。要登录：这是给已登录用户看的通知，匿名暴露等于把
	// 「这个实例在哪个版本」和「上游仓库地址」白送给任何扫端口的。
	mux.HandleFunc("GET /api/v1/update", s.requireAuth(s.handleCheckUpdate))
	// 改密码。走 POST 是因为它带条件（旧密码）且有副作用（撤销其他会话），
	// 不是「把某个字段改成新值」，见 handleChangePassword 里的说明。
	mux.HandleFunc("POST /api/v1/me/password", s.requireAuth(s.handleChangePassword))

	// 项目树。
	mux.HandleFunc("GET /api/v1/projects", s.requireAuth(s.handleListProjects))
	mux.HandleFunc("POST /api/v1/projects", s.requireAuth(s.handleCreateProject))
	mux.HandleFunc("GET /api/v1/projects/{id}", s.requireAuth(s.handleGetProject))
	mux.HandleFunc("PATCH /api/v1/projects/{id}", s.requireAuth(s.handlePatchProject))
	mux.HandleFunc("DELETE /api/v1/projects/{id}", s.requireAuth(s.handleDeleteProject))

	// 任务。状态转换使用专用端点。
	mux.HandleFunc("GET /api/v1/tasks", s.requireAuth(s.handleListTasks))
	mux.HandleFunc("POST /api/v1/tasks", s.requireAuth(s.handleCreateTask))
	mux.HandleFunc("GET /api/v1/tasks/{id}", s.requireAuth(s.handleGetTask))
	mux.HandleFunc("PATCH /api/v1/tasks/{id}", s.requireAuth(s.handlePatchTask))
	mux.HandleFunc("DELETE /api/v1/tasks/{id}", s.requireAuth(s.handleDeleteTask))
	mux.HandleFunc("POST /api/v1/tasks/{id}/complete", s.requireAuth(s.handleCompleteTask))
	mux.HandleFunc("POST /api/v1/tasks/{id}/cancel", s.requireAuth(s.handleCancelTask))
	mux.HandleFunc("POST /api/v1/tasks/{id}/reopen", s.requireAuth(s.handleReopenTask))
	mux.HandleFunc("POST /api/v1/tasks/{id}/start", s.requireAuth(s.handleStartTask))

	// 任务依赖。DELETE 把前置放在查询参数里：一条边有两个端点，
	// 路径只能承载其中一个。
	mux.HandleFunc("GET /api/v1/tasks/{id}/dependencies", s.requireAuth(s.handleListDependencies))
	mux.HandleFunc("POST /api/v1/tasks/{id}/dependencies", s.requireAuth(s.handleAddDependency))
	mux.HandleFunc("DELETE /api/v1/tasks/{id}/dependencies", s.requireAuth(s.handleRemoveDependency))
	// 排期冲突检查。与甘特图共用同一套重叠判定。
	mux.HandleFunc("GET /api/v1/tasks/{id}/conflicts", s.requireAuth(s.handleTaskConflicts))

	// 甘特图与日历。两者都按日期窗口查询，未到期的重复发生只在这两个
	// 接口出现，带 occurrenceKey 与 virtual 标记，没有独立 id。
	mux.HandleFunc("GET /api/v1/gantt", s.requireAuth(s.handleGantt))
	mux.HandleFunc("GET /api/v1/calendar", s.requireAuth(s.handleCalendar))

	// 日程。
	mux.HandleFunc("GET /api/v1/events", s.requireAuth(s.handleListEvents))
	mux.HandleFunc("POST /api/v1/events", s.requireAuth(s.handleCreateEvent))
	mux.HandleFunc("GET /api/v1/events/{id}", s.requireAuth(s.handleGetEvent))
	mux.HandleFunc("PATCH /api/v1/events/{id}", s.requireAuth(s.handlePatchEvent))
	mux.HandleFunc("DELETE /api/v1/events/{id}", s.requireAuth(s.handleDeleteEvent))

	// 重复系列。预览不落库，界面与 API 共用同一个入口。
	mux.HandleFunc("GET /api/v1/recurrence-series", s.requireAuth(s.handleListSeries))
	mux.HandleFunc("POST /api/v1/recurrence-series", s.requireAuth(s.handleCreateSeries))
	mux.HandleFunc("POST /api/v1/recurrence-series/preview", s.requireAuth(s.handlePreviewSeries))
	mux.HandleFunc("GET /api/v1/recurrence-series/{id}", s.requireAuth(s.handleGetSeries))
	mux.HandleFunc("POST /api/v1/recurrence-series/{id}/pause", s.requireAuth(s.handlePauseSeries))
	mux.HandleFunc("POST /api/v1/recurrence-series/{id}/resume", s.requireAuth(s.handleResumeSeries))
	mux.HandleFunc("GET /api/v1/recurrence-series/{id}/occurrences", s.requireAuth(s.handleListOccurrences))

	// 回收站。恢复与彻底删除分开：前者可撤销，后者不可逆。
	mux.HandleFunc("GET /api/v1/trash", s.requireAuth(s.handleListTrash))
	mux.HandleFunc("DELETE /api/v1/trash", s.requireAuth(s.handlePurgeTrash))
	mux.HandleFunc("POST /api/v1/trash/{id}/restore", s.requireAuth(s.handleRestoreTask))
	mux.HandleFunc("DELETE /api/v1/trash/{id}", s.requireAuth(s.handlePurgeTask))

	// 保存视图。run 用当前数据重新执行，不存结果。
	mux.HandleFunc("GET /api/v1/saved-views", s.requireAuth(s.handleListViews))
	mux.HandleFunc("POST /api/v1/saved-views", s.requireAuth(s.handleCreateView))
	mux.HandleFunc("POST /api/v1/saved-views/reorder", s.requireAuth(s.handleReorderViews))
	mux.HandleFunc("GET /api/v1/saved-views/{id}", s.requireAuth(s.handleGetView))
	mux.HandleFunc("PATCH /api/v1/saved-views/{id}", s.requireAuth(s.handlePatchView))
	mux.HandleFunc("DELETE /api/v1/saved-views/{id}", s.requireAuth(s.handleDeleteView))
	mux.HandleFunc("GET /api/v1/saved-views/{id}/run", s.requireAuth(s.handleRunView))

	// 我的一天。每个变更接口都返回整份首页，避免前端推测本地状态。
	mux.HandleFunc("GET /api/v1/my-day", s.requireAuth(s.handleMyDay))
	mux.HandleFunc("POST /api/v1/my-day/pick", s.requireAuth(s.handleMyDayPick))
	mux.HandleFunc("POST /api/v1/my-day/dismiss", s.requireAuth(s.handleMyDayDismiss))
	mux.HandleFunc("POST /api/v1/my-day/carry-over", s.requireAuth(s.handleMyDayCarryOver))
	mux.HandleFunc("DELETE /api/v1/my-day/{id}", s.requireAuth(s.handleMyDayRemove))
	mux.HandleFunc("DELETE /api/v1/my-day/{id}/dismiss", s.requireAuth(s.handleMyDayUndismiss))

	// 附件。预览与下载分开：下载强制 attachment，预览内联。
	// 两者都走认证，附件不是公开资源。
	mux.HandleFunc("GET /api/v1/tasks/{id}/attachments", s.requireAuth(s.handleListTaskAttachments))
	mux.HandleFunc("POST /api/v1/tasks/{id}/attachments", s.requireAuth(s.handleUploadAttachment))
	mux.HandleFunc("GET /api/v1/attachments/{id}", s.requireAuth(s.handleDownloadAttachment))
	mux.HandleFunc("GET /api/v1/attachments/{id}/preview", s.requireAuth(s.handlePreviewAttachment))
	mux.HandleFunc("DELETE /api/v1/attachments/{id}", s.requireAuth(s.handleDeleteAttachment))

	// 提醒规则。规则挂在任务上；日程的提醒走同一个存储但目前不开放
	// HTTP（V1 的界面只给任务配提醒，日程提醒在领域层已支持）。
	mux.HandleFunc("GET /api/v1/tasks/{id}/reminders", s.requireAuth(s.handleListReminders))
	mux.HandleFunc("POST /api/v1/tasks/{id}/reminders", s.requireAuth(s.handleCreateReminder))
	// 发送历史与规则分开：前者只读，用于回答「这条提醒为什么没发」。
	mux.HandleFunc("GET /api/v1/tasks/{id}/reminder-jobs", s.requireAuth(s.handleReminderJobs))
	mux.HandleFunc("PATCH /api/v1/reminders/{id}", s.requireAuth(s.handlePatchReminder))
	mux.HandleFunc("DELETE /api/v1/reminders/{id}", s.requireAuth(s.handleDeleteReminder))
	mux.HandleFunc("POST /api/v1/reminders/{id}/snooze", s.requireAuth(s.handleSnoozeReminder))

	// 通知中心。已读操作分单条与全部：界面上「全部标已读」是最高频的。
	mux.HandleFunc("GET /api/v1/notifications", s.requireAuth(s.handleListNotifications))
	mux.HandleFunc("POST /api/v1/notifications/read-all", s.requireAuth(s.handleMarkAllNotificationsRead))
	mux.HandleFunc("POST /api/v1/notifications/{id}/read", s.requireAuth(s.handleMarkNotificationRead))

	// 渠道配置。测试投递是 POST 到固定子路径，不对 /channels 做
	// 特殊分支——「用 POST 表示动作」与本项目其它端点一致。
	mux.HandleFunc("GET /api/v1/channels", s.requireAuth(s.handleListChannels))
	mux.HandleFunc("POST /api/v1/channels", s.requireAuth(s.handleCreateChannel))
	mux.HandleFunc("POST /api/v1/channels/test", s.requireAuth(s.handleTestChannel))
	mux.HandleFunc("PATCH /api/v1/channels/{id}", s.requireAuth(s.handlePatchChannel))
	mux.HandleFunc("DELETE /api/v1/channels/{id}", s.requireAuth(s.handleDeleteChannel))

	// Web Push。公钥、订阅与设备列表。
	mux.HandleFunc("GET /api/v1/push/public-key", s.requireAuth(s.handlePushPublicKey))
	mux.HandleFunc("POST /api/v1/push/subscriptions", s.requireAuth(s.handleSubscribePush))
	mux.HandleFunc("GET /api/v1/push/subscriptions", s.requireAuth(s.handleListPushSubscriptions))
	mux.HandleFunc("DELETE /api/v1/push/subscriptions", s.requireAuth(s.handleUnsubscribePush))

	// 逾期催办。任务上开关与时刻，项目上渠道。
	mux.HandleFunc("GET /api/v1/tasks/{id}/nudge", s.requireAuth(s.handleGetTaskNudge))
	mux.HandleFunc("PATCH /api/v1/tasks/{id}/nudge", s.requireAuth(s.handlePatchTaskNudge))
	mux.HandleFunc("PATCH /api/v1/projects/{id}/nudge", s.requireAuth(s.handlePatchProjectNudge))

	// 工时。按任务挂在子路径下：工时的所有者是任务，
	// 单独一条 /work-logs/{id} 只在改和删时用到。
	mux.HandleFunc("GET /api/v1/tasks/{id}/work-logs", s.requireAuth(s.handleListWorkLogs))
	mux.HandleFunc("POST /api/v1/tasks/{id}/work-logs", s.requireAuth(s.handleCreateWorkLog))
	mux.HandleFunc("PATCH /api/v1/work-logs/{id}", s.requireAuth(s.handlePatchWorkLog))
	mux.HandleFunc("DELETE /api/v1/work-logs/{id}", s.requireAuth(s.handleDeleteWorkLog))

	// 统计。四条分开，各自带 from/to 窗口。
	mux.HandleFunc("GET /api/v1/stats/summary", s.requireAuth(s.handleStatsSummary))
	mux.HandleFunc("GET /api/v1/stats/trend", s.requireAuth(s.handleStatsTrend))
	mux.HandleFunc("GET /api/v1/stats/completion", s.requireAuth(s.handleStatsCompletion))
	mux.HandleFunc("GET /api/v1/stats/workload", s.requireAuth(s.handleStatsWorkload))

	// 导出。一次性下载，不提供订阅地址。
	mux.HandleFunc("GET /api/v1/exports/tasks.csv", s.requireAuth(s.handleExportTasks))
	mux.HandleFunc("GET /api/v1/exports/data.json", s.requireAuth(s.handleExportData))
	mux.HandleFunc("GET /api/v1/exports/calendar.ics", s.requireAuth(s.handleExportCalendar))

	// 备份。生成同步执行，下载走 Content-Disposition。
	mux.HandleFunc("GET /api/v1/backups", s.requireAuth(s.handleListBackups))
	mux.HandleFunc("POST /api/v1/backups", s.requireAuth(s.handleCreateBackup))
	mux.HandleFunc("GET /api/v1/backups/{id}/download", s.requireAuth(s.handleDownloadBackup))
	mux.HandleFunc("DELETE /api/v1/backups/{id}", s.requireAuth(s.handleDeleteBackup))
	mux.HandleFunc("PATCH /api/v1/backup-settings", s.requireAuth(s.handlePatchBackupSettings))

	// 恢复。上传预检与确认执行严格分开：预检只读，确认才动数据。
	mux.HandleFunc("GET /api/v1/backup-restores", s.requireAuth(s.handleListRestores))
	mux.HandleFunc("POST /api/v1/backup-restores", s.requireAuth(s.handleUploadRestore))
	mux.HandleFunc("POST /api/v1/backup-restores/{id}/confirm", s.requireAuth(s.handleConfirmRestore))

	// 静态资源与单页应用回退。
	mux.Handle("GET /", s.staticHandler())

	return s.withMiddleware(mux)
}

// withMiddleware 串起恢复、请求日志和通用安全头。
func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			if v := recover(); v != nil {
				s.log.Error("请求处理发生 panic", "panic", v, "path", r.URL.Path)
				if !rec.wrote {
					apierr.Write(rec, apierr.Wrap(apierr.InternalUnexpected, "服务内部错误", nil))
				}
			}
			s.log.Info("请求",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"duration", time.Since(start).Round(time.Millisecond).String(),
			)
		}()

		h := rec.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		// HSTS 只在本次请求确实走 HTTPS 时才发。
		//
		// 这是个不能错的头：浏览器收到之后会把这个域名的所有 HTTP
		// 请求永久改写成 HTTPS（在 max-age 之内），而且用户无法在
		// 界面上撤销。如果纯 HTTP 部署也发它，等于给站点埋了一颗
		// 定时炸弹 —— 一年之内连「临时用 HTTP 访问一下」都做不到。
		if s.isSecure(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		// 恢复期间拒绝写入。
		//
		// 放在中间件而不是每个处理器里：漏掉一个处理器就是一个
		// 「恢复窗口里写进旧库」的口子，而这类漏检很难靠代码审查
		// 发现——新增端点的人不会想到还要加这一句。
		//
		// 放行的两类：
		//   - GET/HEAD/OPTIONS：读请求照常，界面上至少还能看到旧数据；
		//   - 恢复自身的确认端点：它必须能在闸门关着的时候进来，
		//     否则恢复永远无法启动（自己把自己锁在外面）。
		if s.restoreState.isBlocked() && isWriteMethod(r.Method) && !isRestoreEndpoint(r) {
			apierr.Write(rec, apierr.New(apierr.RestoreInProgress, s.restoreState.message()))
			return
		}

		next.ServeHTTP(rec, r)
	})
}

// isWriteMethod 判断是否属于「会改数据」的方法。
func isWriteMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// isRestoreEndpoint 判断是否是恢复流程自己的端点。
//
// 只放行确认这一个：上传（POST /backup-restores）在恢复期间没有意义，
// 而确认必须放行，否则闸门会把执行恢复的那次请求本身拒掉。
func isRestoreEndpoint(r *http.Request) bool {
	p := r.URL.Path
	return r.Method == http.MethodPost &&
		len(p) > len("/api/v1/backup-restores/") &&
		p[:len("/api/v1/backup-restores/")] == "/api/v1/backup-restores/" &&
		len(p) > len("/confirm") &&
		p[len(p)-len("/confirm"):] == "/confirm"
}

// isSecure 判断本次请求是否经由安全传输到达。
//
// 认证包已经有一份同样的判断（Cookie 要用），这里复用它而不是
// 再写一遍：两处逻辑一旦漂移，会出现「Cookie 带了 Secure 但没发
// HSTS」这种半吊子状态，排查起来比两边都错还麻烦。
func (s *Server) isSecure(r *http.Request) bool {
	return auth.IsSecureRequest(r, s.cfg.TrustProxy, s.cfg.Scheme())
}

// handleHealth 返回进程与数据库的可用状态，供部署探针使用。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	body := map[string]any{
		"status":  "ok",
		"version": s.build.Version,
		"uptime":  time.Since(s.start).Round(time.Second).String(),
	}

	if err := s.pools.Read().QueryRowContext(ctx, `SELECT 1`).Scan(new(int)); err != nil {
		body["status"] = "degraded"
		body["database"] = "unavailable"
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	body["database"] = "ok"

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(body)
}

// handleMeta 返回实例的基本信息，前端启动时读取。
func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":    s.build.Version,
		"commit":     s.build.Commit,
		"builtAt":    s.build.BuiltAt,
		"timeZone":   s.cfg.TimeZone,
		"apiVersion": "v1",
		// 前端产物的构建时间与是否存在，用于排查「界面是旧的」这类问题。
		// 部署后不用登服务器看文件时间，一个 GET /api/v1/meta 就能确认
		// 二进制里装的是哪一次构建的前端。
		"frontendBuiltAt": s.build.FrontendAt,
		"frontendPresent": web.HasIndex(),
		// 本实例能否把 Office 三类转成可预览的 PDF。
		//
		// 转换器是可选组件：没装 LibreOffice 时 Office 附件只能下载。
		// 把这个能力暴露出去，前端才能提前说明「本实例不支持 Office
		// 在线预览」，而不是等用户点开发现一片空白；验收脚本也能据此
		// 判断该断言「转换成功」还是「降级为 unsupported」。
		"officePreview": s.converter.Available(),
	})
}

// handleCheckUpdate 返回有没有比当前运行的版本更新的正式发布。
//
// 失败一律降级成 available=false：这个检查是页面加载时的顺带动作，
// 用户没有主动要求过。绝大多数自托管实例根本没有外网出口，或者
// 运营商把 api.github.com 拦了——这种情况下弹一句「检查更新失败」
// 除了制造困惑没有任何用处。失败原因只进服务端日志。
func (s *Server) handleCheckUpdate(w http.ResponseWriter, r *http.Request) {
	rel := s.updates.Check(r.Context(), s.build.Version)
	if rel.Error != "" {
		s.log.Debug("检查更新未成功", "error", rel.Error, "current", s.build.Version)
	}
	writeJSON(w, http.StatusOK, rel)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// statusRecorder 记录响应状态码与是否已经写过响应。
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wrote {
		return
	}
	r.status = code
	r.wrote = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.wrote = true
	}
	return r.ResponseWriter.Write(b)
}
