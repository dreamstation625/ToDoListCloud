package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
)

// Service 提供登录、会话校验与 CSRF 保护。
type Service struct {
	pools        *db.Pools
	secureCookie bool
	// 登录失败限流：按用户名 + 来源 IP 计数。
	limiter *attemptLimiter
}

// NewService 构造认证服务。
func NewService(pools *db.Pools, secureCookie bool) *Service {
	return &Service{
		pools:        pools,
		secureCookie: secureCookie,
		limiter:      newAttemptLimiter(5, 15*time.Minute),
	}
}

// LoginResult 是登录成功后的返回内容。
type LoginResult struct {
	Token     string
	CSRFToken string
	ExpiresAt time.Time
	Username  string
}

// Login 校验凭据并创建会话。
func (s *Service) Login(ctx context.Context, username, password, userAgent, remoteIP string) (*LoginResult, error) {
	key := strings.ToLower(username) + "|" + remoteIP
	if !s.limiter.allow(key) {
		return nil, apierr.New(apierr.RateLimited, "登录尝试过于频繁，请稍后再试")
	}

	var (
		userID int64
		stored string
	)
	err := s.pools.Read().QueryRowContext(ctx,
		`SELECT id, password_hash FROM users WHERE username = ?`, username).Scan(&userID, &stored)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.limiter.fail(key)
			// 不区分「用户不存在」与「密码错误」，避免枚举账号。
			return nil, apierr.New(apierr.Unauthorized, "用户名或密码错误")
		}
		return nil, fmt.Errorf("查询使用者: %w", err)
	}

	ok, err := VerifyPassword(stored, password)
	if err != nil {
		return nil, fmt.Errorf("校验密码: %w", err)
	}
	if !ok {
		s.limiter.fail(key)
		return nil, apierr.New(apierr.Unauthorized, "用户名或密码错误")
	}
	s.limiter.reset(key)

	raw, digest, err := newToken()
	if err != nil {
		return nil, fmt.Errorf("生成会话令牌: %w", err)
	}
	csrf, err := newCSRFToken()
	if err != nil {
		return nil, fmt.Errorf("生成 CSRF 令牌: %w", err)
	}

	now := time.Now().UTC()
	expires := now.Add(SessionTTL)
	if _, err := s.pools.Write().ExecContext(ctx,
		`INSERT INTO sessions(id, user_id, created_at, expires_at, user_agent, remote_ip)
		 VALUES (?,?,?,?,?,?)`,
		digest, userID, now.Format(time.RFC3339), expires.Format(time.RFC3339), userAgent, remoteIP); err != nil {
		return nil, fmt.Errorf("写入会话: %w", err)
	}

	return &LoginResult{Token: raw, CSRFToken: csrf, ExpiresAt: expires, Username: username}, nil
}

// Logout 撤销当前会话。
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	_, err := s.pools.Write().ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339), tokenDigest(rawToken))
	return err
}

// Resolve 用原始令牌换取会话信息。过期或已撤销返回 nil。
func (s *Service) Resolve(ctx context.Context, rawToken string) (*Session, error) {
	if rawToken == "" {
		return nil, nil
	}
	var (
		userID     int64
		username   string
		expiresStr string
		revoked    sql.NullString
	)
	err := s.pools.Read().QueryRowContext(ctx,
		`SELECT s.user_id, u.username, s.expires_at, s.revoked_at
		   FROM sessions s JOIN users u ON u.id = s.user_id
		  WHERE s.id = ?`, tokenDigest(rawToken)).Scan(&userID, &username, &expiresStr, &revoked)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("查询会话: %w", err)
	}
	if revoked.Valid && revoked.String != "" {
		return nil, nil
	}

	expires, err := time.Parse(time.RFC3339, expiresStr)
	if err != nil {
		return nil, fmt.Errorf("解析会话到期时间: %w", err)
	}
	if time.Now().UTC().After(expires) {
		return nil, nil
	}

	return &Session{ID: tokenDigest(rawToken), UserID: userID, Username: username, ExpiresAt: expires}, nil
}

// SetCookies 写入会话与 CSRF Cookie。
//
// SameSite=Lax 而非 Strict：从邮件或聊天里的链接进入时仍能带上会话，
// 不会出现「已登录却要求重新登录」。跨站写请求由双提交令牌拦截。
func (s *Service) SetCookies(w http.ResponseWriter, r *LoginResult) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(),
		Value:    r.Token,
		Path:     "/",
		Expires:  r.ExpiresAt,
		HttpOnly: true,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
	// CSRF 令牌需要被前端 JavaScript 读取后放进请求头，
	// 因此不能设 HttpOnly；它的价值在于攻击者读不到（同源策略）。
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    r.CSRFToken,
		Path:     "/",
		Expires:  r.ExpiresAt,
		HttpOnly: false,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookies 清除会话 Cookie。
func (s *Service) ClearCookies(w http.ResponseWriter) {
	for _, name := range []string{s.cookieName(), CookieName, DevCookieName, CSRFCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   s.secureCookie,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func (s *Service) cookieName() string {
	if s.secureCookie {
		return CookieName
	}
	return DevCookieName
}

// TokenFromRequest 从 Cookie 读取会话令牌。
func (s *Service) TokenFromRequest(r *http.Request) string {
	if c, err := r.Cookie(s.cookieName()); err == nil && c.Value != "" {
		return c.Value
	}
	// 兼容两种名字，便于在 HTTP 与 HTTPS 之间切换调试。
	for _, name := range []string{CookieName, DevCookieName} {
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

// CSRFHeader 是前端回传双提交令牌的请求头。
const CSRFHeader = "X-CSRF-Token"

// CheckCSRF 校验双提交令牌：请求头中的值必须与 Cookie 中的值一致。
func CheckCSRF(r *http.Request) error {
	if isSafeMethod(r.Method) {
		return nil
	}
	header := r.Header.Get(CSRFHeader)
	if header == "" {
		return apierr.New(apierr.CSRFFailed, "缺少 CSRF 令牌")
	}
	cookie, err := r.Cookie(CSRFCookieName)
	if err != nil || cookie.Value == "" {
		return apierr.New(apierr.CSRFFailed, "会话缺少 CSRF 令牌，请重新登录")
	}
	if subtleCompare(header, cookie.Value) != 1 {
		return apierr.New(apierr.CSRFFailed, "CSRF 令牌不匹配")
	}
	return nil
}

func isSafeMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

func subtleCompare(a, b string) int {
	if len(a) != len(b) {
		return 0
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	if diff == 0 {
		return 1
	}
	return 0
}

// ClientIP 解析来源地址。仅在明确信任代理时读取转发头。
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if v := r.Header.Get("X-Forwarded-For"); v != "" {
			if i := strings.IndexByte(v, ','); i > 0 {
				return strings.TrimSpace(v[:i])
			}
			return strings.TrimSpace(v)
		}
		if v := r.Header.Get("X-Real-IP"); v != "" {
			return strings.TrimSpace(v)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// attemptLimiter 是固定窗口的失败计数，防止在线暴力猜解。
type attemptLimiter struct {
	mu       sync.Mutex
	max      int
	window   time.Duration
	entries  map[string]*attemptEntry
	lastGC   time.Time
	gcPeriod time.Duration
}

type attemptEntry struct {
	count int
	until time.Time
}

func newAttemptLimiter(max int, window time.Duration) *attemptLimiter {
	return &attemptLimiter{
		max:      max,
		window:   window,
		entries:  map[string]*attemptEntry{},
		lastGC:   time.Now(),
		gcPeriod: 10 * time.Minute,
	}
}

func (l *attemptLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gcLocked()

	e, ok := l.entries[key]
	if !ok {
		return true
	}
	if time.Now().After(e.until) {
		delete(l.entries, key)
		return true
	}
	return e.count < l.max
}

func (l *attemptLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.entries[key]
	now := time.Now()
	if !ok || now.After(e.until) {
		l.entries[key] = &attemptEntry{count: 1, until: now.Add(l.window)}
		return
	}
	e.count++
	e.until = now.Add(l.window)
}

func (l *attemptLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *attemptLimiter) gcLocked() {
	now := time.Now()
	if now.Sub(l.lastGC) < l.gcPeriod {
		return
	}
	for k, e := range l.entries {
		if now.After(e.until) {
			delete(l.entries, k)
		}
	}
	l.lastGC = now
}
