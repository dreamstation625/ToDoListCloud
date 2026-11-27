package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// Server 汇聚 HTTP 层依赖。
type Server struct {
	cfg      config.Config
	pools    *db.Pools
	log      *slog.Logger
	auth     *auth.Service
	projects *project.Store
	tasks    *task.Store
	start    time.Time
	build    BuildInfo
}

// BuildInfo 是编译期注入的版本信息。
type BuildInfo struct {
	Version string
	Commit  string
	BuiltAt string
}

// New 构造 Server。
func New(cfg config.Config, pools *db.Pools, log *slog.Logger, build BuildInfo) *Server {
	return &Server{
		cfg:      cfg,
		pools:    pools,
		log:      log,
		auth:     auth.NewService(pools, cfg.SecureCookie),
		projects: project.NewStore(pools),
		tasks:    task.NewStore(pools),
		start:    time.Now(),
		build:    build,
	}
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
		if s.cfg.SecureCookie {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		next.ServeHTTP(rec, r)
	})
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
