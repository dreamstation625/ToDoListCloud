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

// CookieName 是会话 Cookie 名，用于安全传输（HTTPS）。
const CookieName = "__Host-tdc_session"

// PlainCookieName 用于非安全传输（明文 HTTP）。
//
// __Host- 前缀是浏览器强制的：必须同时满足 Secure + Path=/ + 无 Domain，
// 缺任一条浏览器会静默丢弃整个 Cookie。所以在 HTTP 下只能用不带前缀的名字。
// 这不是「调试专用」——纯 HTTP 部署（内网直连、没上证书的小规模自建）走的就是
// 这个名字，功能与前者完全一致，只是少了 Secure 这一层传输保护。
const PlainCookieName = "tdc_session"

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
