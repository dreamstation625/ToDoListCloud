package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/attachment"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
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
	"github.com/dreamstation625/ToDoListCloud/internal/view"
	"github.com/dreamstation625/ToDoListCloud/web"
)

// Server 汇聚 HTTP 层依赖。
type Server struct {
	cfg         config.Config
	pools       *db.Pools
	log         *slog.Logger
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
	start       time.Time
	build       BuildInfo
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
	// 退出允许在会话已失效时调用，CSRF 在处理器内部按需校验。
	mux.HandleFunc("DELETE /api/v1/sessions/current", s.handleLogout)

	// 需要登录的端点。
	mux.HandleFunc("GET /api/v1/me", s.requireAuth(s.handleMe))
	mux.HandleFunc("PATCH /api/v1/preferences", s.requireAuth(s.handlePatchPreferences))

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

		next.ServeHTTP(rec, r)
	})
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
