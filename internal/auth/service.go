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
	pools *db.Pools
	// cookieSecure 是 Cookie 的 Secure 策略。注意它不再是一个
	// 「全局开/关」，而是一个策略：auto 时要看每个请求的协议。
	cookieSecure CookieSecureMode
	// fallbackScheme 是请求本身无法判断协议时的兜底。
	// 来自 TODOLIST_PUBLIC_URL，通常是 "http" 或 "https"。
	fallbackScheme string
	// trustProxy 决定要不要采信 X-Forwarded-Proto。
	// 与 ClientIP 用的是同一个开关，语义一致：只在上游可信时才读转发头。
	trustProxy bool
	// 登录失败限流：按用户名 + 来源 IP 计数。
	limiter *attemptLimiter
}

// CookieSecureMode 与 config 里的同名类型一一对应。
//
// 在 auth 包内重新声明一份而不是直接引用 config：认证包不该依赖
// 整个配置包（配置包还会拉着 path/filepath、tzdata 之类的东西进
// 依赖图），两边都保持对「三档策略」这一个概念的独立表达即可。
type CookieSecureMode int

const (
	// SecureAuto 按每个请求的实际协议决定。默认。
	SecureAuto CookieSecureMode = iota
	// SecureAlways 一律带 Secure。
	SecureAlways
	// SecureNever 一律不带 Secure。
	SecureNever
)

// Options 是构造认证服务的可选参数。
//
// 用结构体而不是继续加位置参数：后面再加「Cookie 前缀可配」
// 之类的选项时，调用方不必跟着改签名。
type Options struct {
	// CookieSecure 是 Cookie 的 Secure 策略，零值即 SecureAuto。
	CookieSecure CookieSecureMode
	// TrustProxy 为真时才采信 X-Forwarded-Proto。
	TrustProxy bool
	// FallbackScheme 在请求既无 TLS 也无转发头时兜底，默认 "http"。
	FallbackScheme string
}

// NewService 构造认证服务。
func NewService(pools *db.Pools, opts Options) *Service {
	scheme := opts.FallbackScheme
	if scheme == "" {
		scheme = "http"
	}
	return &Service{
		pools:          pools,
		cookieSecure:   opts.CookieSecure,
		fallbackScheme: strings.ToLower(scheme),
		trustProxy:     opts.TrustProxy,
		limiter:        newAttemptLimiter(5, 15*time.Minute),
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
//
// 需要 r 是因为 Secure 现在是按请求判定的：同一个实例可能同时被
// https:// 和 http:// 访问（内网直连 + 外网反代），Secure 只能跟着
// 本次连接走。写死 true 会让 HTTP 那边登录不上，写死 false 又会让
// HTTPS 那边丢掉这层保护。
func (s *Service) SetCookies(w http.ResponseWriter, r *http.Request, res *LoginResult) {
	secure := s.secureFor(r)
	name := cookieName(secure)
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    res.Token,
		Path:     "/",
		Expires:  res.ExpiresAt,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	// CSRF 令牌需要被前端 JavaScript 读取后放进请求头，
	// 因此不能设 HttpOnly；它的价值在于攻击者读不到（同源策略）。
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    res.CSRFToken,
		Path:     "/",
		Expires:  res.ExpiresAt,
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookies 清除会话 Cookie。
//
// 两种名字都要清：浏览器不区分 Secure 与否，只要名字对就会覆盖。
// 只清当前策略那一个的话，用户在 HTTP/HTTPS 之间切换过一次之后
// 会两个残留 Cookie 同时存在，TokenFromRequest 可能读到旧的那个。
func (s *Service) ClearCookies(w http.ResponseWriter, r *http.Request) {
	secure := s.secureFor(r)
	for _, name := range []string{CookieName, PlainCookieName, CSRFCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			// 清理时 Secure 跟着本次请求走：HTTP 响应里带 Secure 的
			// 清除指令，浏览器同样会拒绝执行，Cookie 就清不掉了。
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

// cookieName 按是否需要 Secure 选择 Cookie 名。
//
// __Host- 前缀是浏览器强制的：必须 Secure + Path=/ + 无 Domain。
// 在 HTTP 下用这个名字浏览器直接丢弃，所以两种场景必须用两个名字。
func cookieName(secure bool) string {
	if secure {
		return CookieName
	}
	return PlainCookieName
}

// secureFor 判断本次请求该不该给 Cookie 加 Secure。
func (s *Service) secureFor(r *http.Request) bool {
	switch s.cookieSecure {
	case SecureAlways:
		return true
	case SecureNever:
		return false
	}
	return IsSecureRequest(r, s.trustProxy, s.fallbackScheme)
}

// TokenFromRequest 从 Cookie 读取会话令牌。
func (s *Service) TokenFromRequest(r *http.Request) string {
	// 先读当前策略对应的那一个，再兜底读另一个：
	// 用户在 HTTP 与 HTTPS 之间切换（比如先内网直连、后走反代）时，
	// 两边留下的 Cookie 名不同，只认一个会出现「明明有会话却要求登录」。
	primary := cookieName(s.secureFor(r))
	if c, err := r.Cookie(primary); err == nil && c.Value != "" {
		return c.Value
	}
	other := cookieName(!s.secureFor(r))
	if c, err := r.Cookie(other); err == nil && c.Value != "" {
		return c.Value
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

// IsSecureRequest 判断这次请求是否经由安全传输到达。
//
// 三条线索，按可靠性排序：
//
//  1. r.TLS != nil —— 进程自己终止了 TLS。最可靠，无条件下结论。
//  2. X-Forwarded-Proto: https —— 反代终止 TLS 后转发明文。只有当
//     上游确实是自己人时才可信，所以同样受 trustProxy 约束。
//  3. 都没有 —— 按 fallbackScheme 兜底（来自 TODOLIST_PUBLIC_URL）。
//
// 这里刻意不「一律当 HTTPS」也不「一律当 HTTP」：前者会让纯 HTTP
// 部署无法登录，后者会让 HTTPS 部署少一层 Cookie 保护。判断错了
// 用户看到的是「登录成功但立刻掉回登录页」，极难自查，所以按请求判。
//
// 注意 X-Forwarded-Proto 是可被客户端伪造的头，只在 trustProxy 为真
// 时采信。伪造它的后果是让服务端给 Cookie 加 Secure —— 攻击者只能
// 把自己的 Cookie 弄丢，没有可利用的方向。
func IsSecureRequest(r *http.Request, trustProxy bool, fallbackScheme string) bool {
	if r.TLS != nil {
		return true
	}
	if trustProxy {
		if p := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); p != "" {
			// 反代链路上可能写成 "https,http" 这样的多段值，取第一段。
			if i := strings.IndexByte(p, ','); i > 0 {
				p = strings.TrimSpace(p[:i])
			}
			if p == "https" || p == "wss" {
				return true
			}
			if p == "http" || p == "ws" {
				return false
			}
		}
	}
	return strings.EqualFold(fallbackScheme, "https")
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
