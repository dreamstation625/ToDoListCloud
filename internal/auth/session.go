package auth

import (
	"crypto/rand"
	"encoding/base64"
	"time"
)

// Session 是一次登录产生的服务端会话。
type Session struct {
	// ID 是令牌摘要，作为主键。
	ID        string
	UserID    int64
	Username  string
	ExpiresAt time.Time
	CSRFToken string
}

// CookieName 是会话 Cookie 名。
const CookieName = "__Host-tdc_session"

// DevCookieName 在未启用安全传输时使用。
// __Host- 前缀要求 Secure，HTTP 环境下浏览器会拒绝写入，因此分两个名字。
const DevCookieName = "tdc_session"

// CSRFCookieName 保存双提交令牌的 Cookie 副本。
const CSRFCookieName = "tdc_csrf"

// SessionTTL 是会话有效期。
const SessionTTL = 30 * 24 * time.Hour

// newCSRFToken 生成双提交令牌。
func newCSRFToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
