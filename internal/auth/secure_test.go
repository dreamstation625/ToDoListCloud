package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestIsSecureRequest 覆盖协议判断的四条路径。
//
// 这组用例的价值不在于「测了一个 if」，而在于钉住一个后果很重的
// 约定：判断偏保守（该带 Secure 却没带）只是少一层保护；判断偏激进
// （不该带却带了）会让 HTTP 用户直接登不上，且现象是「登录 201 却
// 立刻掉回登录页」，几乎无法从界面反推到原因。
func TestIsSecureRequest(t *testing.T) {
	cases := []struct {
		name     string
		tls      bool
		header   string
		trust    bool
		fallback string
		want     bool
	}{
		{name: "直连 TLS", tls: true, trust: false, fallback: "", want: true},
		{name: "直连 TLS 时忽略转发头", tls: true, header: "http", trust: true, fallback: "", want: true},
		{name: "反代声明 https", header: "https", trust: true, fallback: "", want: true},
		{name: "反代声明 http", header: "http", trust: true, fallback: "https", want: false},
		{name: "反代声明多段取第一段", header: "https, http", trust: true, fallback: "", want: true},
		{name: "反代声明大小写不敏感", header: "HTTPS", trust: true, fallback: "", want: true},
		{name: "不信任代理时忽略转发头", header: "https", trust: false, fallback: "", want: false},
		{name: "纯 HTTP 无任何线索", trust: false, fallback: "", want: false},
		{name: "兜底为 http", trust: false, fallback: "http", want: false},
		{name: "兜底为 https", trust: false, fallback: "https", want: true},
		{name: "无法识别的转发头落到兜底", header: "gopher", trust: true, fallback: "https", want: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			if c.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if c.header != "" {
				r.Header.Set("X-Forwarded-Proto", c.header)
			}
			if got := IsSecureRequest(r, c.trust, c.fallback); got != c.want {
				t.Errorf("IsSecureRequest = %v，期望 %v", got, c.want)
			}
		})
	}
}

// TestCookieNameSwitchesOnSecure 钉住 __Host- 前缀的约束。
//
// 浏览器强制要求 __Host- 必须同时满足 Secure + Path=/ + 无 Domain，
// 在 HTTP 下用这个名字会**静默丢弃**整个 Cookie。所以名字必须和
// Secure 标记严格同步，不能各判各的。
func TestCookieNameSwitchesOnSecure(t *testing.T) {
	if got := cookieName(true); got != CookieName {
		t.Errorf("Secure 时应使用 %s，得到 %s", CookieName, got)
	}
	if got := cookieName(false); got != PlainCookieName {
		t.Errorf("非 Secure 时应使用 %s，得到 %s", PlainCookieName, got)
	}
	if CookieName == PlainCookieName {
		t.Fatal("两种 Cookie 名不能相同，否则切换协议时无法区分")
	}
}

// newTestService 造一个不碰数据库的服务实例。
// Cookie 相关逻辑不需要 pools，传 nil 即可。
func newTestService(mode CookieSecureMode, trustProxy bool, fallback string) *Service {
	return NewService(nil, Options{
		CookieSecure:   mode,
		TrustProxy:     trustProxy,
		FallbackScheme: fallback,
	})
}

// TestSetCookiesMatchesRequestProtocol 验证登录写的 Cookie 与本次
// 请求的协议一致。这是「HTTP 也能登录」这条需求的核心断言。
func TestSetCookiesMatchesRequestProtocol(t *testing.T) {
	res := &LoginResult{Token: "tok", CSRFToken: "csrf"}

	collect := func(s *Service, r *http.Request) map[string]*http.Cookie {
		w := httptest.NewRecorder()
		s.SetCookies(w, r, res)
		out := map[string]*http.Cookie{}
		for _, c := range w.Result().Cookies() {
			out[c.Name] = c
		}
		return out
	}

	t.Run("纯 HTTP 不带 Secure 且用非前缀名", func(t *testing.T) {
		s := newTestService(SecureAuto, false, "http")
		got := collect(s, httptest.NewRequest("POST", "/api/v1/sessions", nil))
		c, ok := got[PlainCookieName]
		if !ok {
			t.Fatalf("应写入 %s，实际得到 %v", PlainCookieName, keys(got))
		}
		if c.Secure {
			t.Error("HTTP 下的 Cookie 不能带 Secure，否则浏览器会丢弃")
		}
		if _, ok := got[CookieName]; ok {
			t.Errorf("HTTP 下不应出现 %s", CookieName)
		}
		// CSRF Cookie 名固定，不随协议变。
		if _, ok := got[CSRFCookieName]; !ok {
			t.Error("缺少 CSRF Cookie")
		}
	})

	t.Run("HTTPS 带 Secure 且用 Host 前缀名", func(t *testing.T) {
		s := newTestService(SecureAuto, true, "http")
		r := httptest.NewRequest("POST", "/api/v1/sessions", nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		got := collect(s, r)
		c, ok := got[CookieName]
		if !ok {
			t.Fatalf("应写入 %s，实际得到 %v", CookieName, keys(got))
		}
		if !c.Secure {
			t.Error("HTTPS 下的会话 Cookie 必须带 Secure")
		}
		// CSRF Cookie 在 HTTPS 下同样要带 Secure，否则等于给降级攻击留口子。
		if !got[CSRFCookieName].Secure {
			t.Error("HTTPS 下的 CSRF Cookie 也必须带 Secure")
		}
	})

	t.Run("同一实例两种协议各自正确", func(t *testing.T) {
		// 这是本需求的关键场景：内网直连 HTTP + 外网反代 HTTPS，
		// 同一个进程要同时把两边都伺候好。
		s := newTestService(SecureAuto, true, "http")

		r1 := httptest.NewRequest("POST", "/api/v1/sessions", nil)
		r1.Header.Set("X-Forwarded-Proto", "http")
		if got := collect(s, r1); got[PlainCookieName] == nil {
			t.Fatal("HTTP 请求应拿到非前缀 Cookie")
		}

		r2 := httptest.NewRequest("POST", "/api/v1/sessions", nil)
		r2.Header.Set("X-Forwarded-Proto", "https")
		if got := collect(s, r2); got[CookieName] == nil {
			t.Fatal("HTTPS 请求应拿到 __Host- Cookie")
		}
	})

	t.Run("强制 always 在 HTTP 下也带 Secure", func(t *testing.T) {
		s := newTestService(SecureAlways, false, "http")
		got := collect(s, httptest.NewRequest("POST", "/api/v1/sessions", nil))
		if got[CookieName] == nil || !got[CookieName].Secure {
			t.Error("always 策略下必须使用带 Secure 的 __Host- Cookie")
		}
	})

	t.Run("强制 never 在 HTTPS 下也不带 Secure", func(t *testing.T) {
		s := newTestService(SecureNever, true, "https")
		r := httptest.NewRequest("POST", "/api/v1/sessions", nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		got := collect(s, r)
		if got[PlainCookieName] == nil {
			t.Fatalf("never 策略下应使用 %s，实际得到 %v", PlainCookieName, keys(got))
		}
		if got[PlainCookieName].Secure {
			t.Error("never 策略下不能带 Secure")
		}
	})
}

// TestClearCookiesCoversBothNames 验证退出时两种名字都清。
//
// 只清当前协议那一个的话，用户在 HTTP/HTTPS 间切换过一次之后
// 会残留另一个 Cookie，TokenFromRequest 可能读到它，表现为
// 「退出后刷新又变回已登录」。
func TestClearCookiesCoversBothNames(t *testing.T) {
	for _, fallback := range []string{"http", "https"} {
		s := newTestService(SecureAuto, false, fallback)
		w := httptest.NewRecorder()
		s.ClearCookies(w, httptest.NewRequest("DELETE", "/api/v1/sessions/current", nil))

		seen := map[string]bool{}
		for _, c := range w.Result().Cookies() {
			seen[c.Name] = true
			if c.MaxAge >= 0 {
				t.Errorf("%s 的 MaxAge 应为负（表示立即删除），得到 %d", c.Name, c.MaxAge)
			}
		}
		for _, name := range []string{CookieName, PlainCookieName, CSRFCookieName} {
			if !seen[name] {
				t.Errorf("fallback=%s 时未清除 %s", fallback, name)
			}
		}
	}
}

// TestTokenFromRequestAcceptsBothNames 验证切换协议后会话仍可用。
func TestTokenFromRequestAcceptsBothNames(t *testing.T) {
	s := newTestService(SecureAuto, false, "http")

	// 请求走 HTTP，但 Cookie 是之前 HTTPS 会话留下的 __Host- 名。
	r := httptest.NewRequest("GET", "/api/v1/me", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: "from-https"})
	if got := s.TokenFromRequest(r); got != "from-https" {
		t.Errorf("应能读到另一种名字的 Cookie，得到 %q", got)
	}

	// 反过来也一样：HTTPS 请求读到旧的非前缀名。
	s2 := newTestService(SecureAuto, true, "http")
	r2 := httptest.NewRequest("GET", "/api/v1/me", nil)
	r2.Header.Set("X-Forwarded-Proto", "https")
	r2.AddCookie(&http.Cookie{Name: PlainCookieName, Value: "from-http"})
	if got := s2.TokenFromRequest(r2); got != "from-http" {
		t.Errorf("应能读到另一种名字的 Cookie，得到 %q", got)
	}

	// 首选名字优先。
	r3 := httptest.NewRequest("GET", "/api/v1/me", nil)
	r3.AddCookie(&http.Cookie{Name: PlainCookieName, Value: "primary"})
	r3.AddCookie(&http.Cookie{Name: CookieName, Value: "secondary"})
	if got := s.TokenFromRequest(r3); got != "primary" {
		t.Errorf("应优先当前协议对应的名字，得到 %q", got)
	}
}

func keys(m map[string]*http.Cookie) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
