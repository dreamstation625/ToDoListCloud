package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
)

type ctxKey int

const (
	ctxSession ctxKey = iota
)

// sessionFrom 取出中间件注入的会话。
func sessionFrom(ctx context.Context) *auth.Session {
	s, _ := ctx.Value(ctxSession).(*auth.Session)
	return s
}

// requireAuth 包裹需要登录的处理器。
// 未登录一律 401，不区分资源是否存在，避免泄露信息。
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.auth.Resolve(r.Context(), s.auth.TokenFromRequest(r))
		if err != nil {
			s.log.Error("解析会话失败", "error", err)
			apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "会话校验失败", err))
			return
		}
		if sess == nil {
			apierr.Write(w, apierr.New(apierr.Unauthorized, "请先登录"))
			return
		}
		if err := auth.CheckCSRF(r); err != nil {
			apierr.Write(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxSession, sess)))
	}
}

// handleLogin 处理 POST /api/v1/sessions。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if strings.TrimSpace(body.Username) == "" || body.Password == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "用户名和密码均不能为空").
			WithFields(map[string]string{"username": "必填", "password": "必填"}))
		return
	}

	res, err := s.auth.Login(r.Context(), body.Username, body.Password,
		r.UserAgent(), auth.ClientIP(r, s.cfg.TrustProxy))
	if err != nil {
		apierr.Write(w, err)
		return
	}

	s.auth.SetCookies(w, r, res)
	writeJSON(w, http.StatusCreated, map[string]any{
		"username":  res.Username,
		"expiresAt": res.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		"csrfToken": res.CSRFToken,
	})
}

// handleLogout 处理 DELETE /api/v1/sessions/current。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	token := s.auth.TokenFromRequest(r)
	if sess, err := s.auth.Resolve(r.Context(), token); err != nil || sess == nil {
		// 已经失效的会话直接清 Cookie 即可，不必报错。
		s.auth.ClearCookies(w, r)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if err := auth.CheckCSRF(r); err != nil {
		apierr.Write(w, err)
		return
	}
	if err := s.auth.Logout(r.Context(), token); err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "退出失败", err))
		return
	}
	s.auth.ClearCookies(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// handleMe 处理 GET /api/v1/me，返回当前身份与偏好。
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())

	var (
		timeZone     string
		theme        string
		ganttWarn    int
		overdueLimit int
	)
	err := s.pools.Read().QueryRowContext(r.Context(),
		`SELECT time_zone, theme, gantt_warn, overdue_limit FROM preferences WHERE user_id = ?`,
		sess.UserID).Scan(&timeZone, &theme, &ganttWarn, &overdueLimit)
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "读取偏好失败", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"username": sess.Username,
		"preferences": map[string]any{
			"timeZone":     timeZone,
			"theme":        theme,
			"ganttWarn":    ganttWarn == 1,
			"overdueLimit": overdueLimit,
		},
	})
}

// handlePatchPreferences 处理 PATCH /api/v1/preferences。
func (s *Server) handlePatchPreferences(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())

	var body struct {
		TimeZone     *string `json:"timeZone"`
		Theme        *string `json:"theme"`
		GanttWarn    *bool   `json:"ganttWarn"`
		OverdueLimit *int    `json:"overdueLimit"`
		Version      *int    `json:"version"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	var (
		timeZone     string
		theme        string
		ganttWarn    int
		overdueLimit int
		version      int
	)
	err := s.pools.Read().QueryRowContext(r.Context(),
		`SELECT time_zone, theme, gantt_warn, overdue_limit, version FROM preferences WHERE user_id = ?`,
		sess.UserID).Scan(&timeZone, &theme, &ganttWarn, &overdueLimit, &version)
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "读取偏好失败", err))
		return
	}

	if body.Version != nil && *body.Version != version {
		apierr.Write(w, apierr.New(apierr.VersionConflict, "偏好已被其他设备修改，请刷新后重试"))
		return
	}

	fields := map[string]string{}
	if body.TimeZone != nil {
		if err := validateTimeZone(*body.TimeZone); err != nil {
			fields["timeZone"] = err.Error()
		} else {
			timeZone = *body.TimeZone
		}
	}
	if body.Theme != nil {
		switch *body.Theme {
		case "light", "dark", "system":
			theme = *body.Theme
		default:
			fields["theme"] = "只能是 light、dark 或 system"
		}
	}
	if body.GanttWarn != nil {
		if *body.GanttWarn {
			ganttWarn = 1
		} else {
			ganttWarn = 0
		}
	}
	if body.OverdueLimit != nil {
		if *body.OverdueLimit < 0 || *body.OverdueLimit > 200 {
			fields["overdueLimit"] = "取值范围为 0 到 200"
		} else {
			overdueLimit = *body.OverdueLimit
		}
	}
	if len(fields) > 0 {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "部分字段无效").WithFields(fields))
		return
	}

	res, err := s.pools.Write().ExecContext(r.Context(),
		`UPDATE preferences SET time_zone = ?, theme = ?, gantt_warn = ?, overdue_limit = ?,
		        version = version + 1, updated_at = ?
		  WHERE user_id = ? AND version = ?`,
		timeZone, theme, ganttWarn, overdueLimit, nowRFC3339(), sess.UserID, version)
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "更新偏好失败", err))
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apierr.Write(w, apierr.New(apierr.VersionConflict, "偏好已被其他设备修改，请刷新后重试"))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"timeZone":     timeZone,
		"theme":        theme,
		"ganttWarn":    ganttWarn == 1,
		"overdueLimit": overdueLimit,
		"version":      version + 1,
	})
}

// decodeJSON 统一解析请求体，限制大小并拒绝未知字段。
func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return apierr.Wrap(apierr.InvalidArgument, "请求体不是合法的 JSON 或包含未知字段", err)
	}
	return nil
}
