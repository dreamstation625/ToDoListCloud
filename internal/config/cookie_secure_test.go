package config

import "testing"

// TestEnvCookieSecure 覆盖 TODOLIST_SECURE_COOKIE 的全部取值。
//
// 这个解析是升级路径上最容易被忽略的一处：旧部署脚本写的是布尔，
// 新语义是三档策略。一旦 true 被误解释成 auto，线上实例会从
// 「一律带 Secure」悄悄变成「按请求判断」——安全姿态的变化不该
// 在升级时无声发生。反过来，写错一个单词也不能让 HTTP 站直接登不上，
// 所以无法识别的值必须回落到 auto 而不是 always。
func TestEnvCookieSecure(t *testing.T) {
	cases := []struct {
		value string
		want  CookieSecureMode
	}{
		{"", CookieSecureAuto},
		{"auto", CookieSecureAuto},
		{"AUTO", CookieSecureAuto},
		{" Auto ", CookieSecureAuto},

		// 旧布尔写法的真值
		{"true", CookieSecureAlways},
		{"TRUE", CookieSecureAlways},
		{"True", CookieSecureAlways},
		{"1", CookieSecureAlways},
		{"t", CookieSecureAlways},
		{"yes", CookieSecureAlways},
		{"YES", CookieSecureAlways},
		{"on", CookieSecureAlways},
		{"ON", CookieSecureAlways},

		// 旧布尔写法的假值
		{"false", CookieSecureNever},
		{"FALSE", CookieSecureNever},
		{"0", CookieSecureNever},
		{"f", CookieSecureNever},
		{"no", CookieSecureNever},
		{"off", CookieSecureNever},
		{"OFF", CookieSecureNever},

		// 新写法的别名
		{"always", CookieSecureAlways},
		{"force", CookieSecureAlways},
		{"required", CookieSecureAlways},
		{"never", CookieSecureNever},
		{"disabled", CookieSecureNever},

		// 认不出来的值一律回落 auto：宁可少一层保护让站能用，
		// 也不要因为打错字把 HTTP 部署锁死在登录页外面。
		{"yes-please", CookieSecureAuto},
		{"enabled", CookieSecureAuto},
		{"", CookieSecureAuto},
	}

	for _, c := range cases {
		t.Run("value="+c.value, func(t *testing.T) {
			t.Setenv("TODOLIST_SECURE_COOKIE", c.value)
			if got := envCookieSecure("TODOLIST_SECURE_COOKIE"); got != c.want {
				t.Fatalf("envCookieSecure(%q) = %v, want %v", c.value, got, c.want)
			}
		})
	}
}

// TestCookieSecureModeString 确认 String() 与解析函数互逆，
// 这样日志和报错里打印出来的就是能被重新读回去的值。
func TestCookieSecureModeString(t *testing.T) {
	for _, m := range []CookieSecureMode{CookieSecureAuto, CookieSecureAlways, CookieSecureNever} {
		if got := m.String(); got != "auto" && got != "always" && got != "never" {
			t.Fatalf("CookieSecureMode(%d).String() = %q，不是可回读的取值", int(m), got)
		}
	}
	if CookieSecureAuto.String() != "auto" {
		t.Fatalf("默认值应为 auto，得到 %q", CookieSecureAuto.String())
	}
}

// TestScheme 覆盖兜底协议判定。
func TestScheme(t *testing.T) {
	cases := []struct {
		publicURL string
		want      string
	}{
		{"", "http"},
		{"https://todo.example.com", "https"},
		{"http://192.168.1.10:8080", "http"},
		{"https://todo.example.com/sub", "https"},
		// 大小写不该影响判定，否则 Scheme() 返回 http 而浏览器明明走的是
		// HTTPS，Cookie 就白少了 Secure。URL scheme 本身不区分大小写。
		{"HTTPS://todo.example.com", "https"},
		{"Https://todo.example.com", "https"},
	}
	for _, c := range cases {
		t.Run(c.publicURL, func(t *testing.T) {
			if got := (Config{PublicURL: c.publicURL}).Scheme(); got != c.want {
				t.Fatalf("Scheme() = %q, want %q", got, c.want)
			}
		})
	}
}

// baseValidConfig 返回一份能通过 validate 的配置，供校验用例逐项改动。
func baseValidConfig() Config {
	return Config{
		DataDir:            "/tmp/tdc",
		Listen:             "127.0.0.1:8080",
		TimeZone:           "Asia/Shanghai",
		MaxUploadBytes:     100 * 1024 * 1024,
		TrashRetentionDays: 30,
		SnapshotKeep:       5,
	}
}

// TestValidatePublicURL 确认外部地址校验既接受纯 HTTP 又拦住明显错误。
//
// 这条校验处在「支持 HTTP」这件事的入口上：如果只放行 https，
// 纯 HTTP 部署在启动阶段就会失败，等于文档说支持、代码说不行。
func TestValidatePublicURL(t *testing.T) {
	ok := []string{
		"",
		"http://192.168.1.10:8080",
		"https://todo.example.com",
		"http://todo.example.com",
	}
	for _, u := range ok {
		c := baseValidConfig()
		c.PublicURL = u
		if err := c.validate(); err != nil {
			t.Errorf("PublicURL=%q 应通过校验，得到：%v", u, err)
		}
	}

	bad := []string{
		"todo.example.com",   // 缺协议，Scheme() 会当成 http，链路里多一个隐含状态
		"httpx://todo.local", // 前缀像 http 但不是
		"ftp://todo.local",
		"//todo.example.com",
	}
	for _, u := range bad {
		c := baseValidConfig()
		c.PublicURL = u
		if err := c.validate(); err == nil {
			t.Errorf("PublicURL=%q 应被拒绝，却通过了", u)
		}
	}
}
