package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckCSRFAllowsSafeMethods(t *testing.T) {
	for _, m := range []string{"GET", "HEAD", "OPTIONS"} {
		r := httptest.NewRequest(m, "/api/v1/tasks", nil)
		if err := CheckCSRF(r); err != nil {
			t.Errorf("%s 不应校验 CSRF: %v", m, err)
		}
	}
}

func TestCheckCSRFRequiresMatchingToken(t *testing.T) {
	const token = "csrf-abc123"

	// 缺少请求头。
	r := httptest.NewRequest("POST", "/api/v1/tasks", nil)
	r.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
	if err := CheckCSRF(r); err == nil {
		t.Error("缺少请求头时应拒绝")
	}

	// 缺少 Cookie。
	r = httptest.NewRequest("POST", "/api/v1/tasks", nil)
	r.Header.Set(CSRFHeader, token)
	if err := CheckCSRF(r); err == nil {
		t.Error("缺少 Cookie 时应拒绝")
	}

	// 两者不匹配。
	r = httptest.NewRequest("POST", "/api/v1/tasks", nil)
	r.Header.Set(CSRFHeader, token)
	r.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "different"})
	if err := CheckCSRF(r); err == nil {
		t.Error("令牌不匹配时应拒绝")
	}

	// 正常通过。
	r = httptest.NewRequest("POST", "/api/v1/tasks", nil)
	r.Header.Set(CSRFHeader, token)
	r.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
	if err := CheckCSRF(r); err != nil {
		t.Errorf("匹配时应通过: %v", err)
	}
}

func TestAttemptLimiterBlocksAfterMax(t *testing.T) {
	l := newAttemptLimiter(3, time.Minute)
	const key = "user|1.2.3.4"

	for i := 0; i < 3; i++ {
		if !l.allow(key) {
			t.Fatalf("第 %d 次尝试应放行", i+1)
		}
		l.fail(key)
	}
	if l.allow(key) {
		t.Error("超过上限后应拒绝")
	}

	// 成功登录后重置计数。
	l.reset(key)
	if !l.allow(key) {
		t.Error("重置后应重新放行")
	}
}

func TestAttemptLimiterWindowExpires(t *testing.T) {
	l := newAttemptLimiter(1, 20*time.Millisecond)
	const key = "user|1.2.3.4"

	l.fail(key)
	if l.allow(key) {
		t.Fatal("窗口内应拒绝")
	}
	time.Sleep(40 * time.Millisecond)
	if !l.allow(key) {
		t.Error("窗口过期后应放行")
	}
}

func TestClientIPRespectsTrustProxy(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.5:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")

	if got := ClientIP(r, false); got != "10.0.0.5" {
		t.Errorf("不信任代理时应取 RemoteAddr，得到 %s", got)
	}
	if got := ClientIP(r, true); got != "10.0.0.1" {
		t.Errorf("应取最后一跳代理追加的地址，得到 %s", got)
	}
	r.Header.Add("X-Forwarded-For", " ::ffff:192.0.2.1 ")
	if got := ClientIP(r, true); got != "192.0.2.1" {
		t.Errorf("多行转发头应取末行并归一化 IP，得到 %s", got)
	}
	r.Header.Set("X-Real-IP", "203.0.113.1")
	for _, invalid := range []string{"", "not-an-ip", "203.0.113.9,", "fe80::1%zone"} {
		r.Header.Set("X-Forwarded-For", invalid)
		if got := ClientIP(r, true); got != "10.0.0.5" {
			t.Errorf("无有效转发地址时应使用连接地址，得到 %s", got)
		}
	}
}
