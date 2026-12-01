package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/server"
)

// newSetupServer 起一个「还没有任何账号」的干净实例，并暴露配置以便
// 单独改 Bootstrap* 字段。与 newTestServer 的区别是它返回 srv 本体，
// 可以测 BootstrapFromEnv 这类不走 HTTP 的路径。
func newSetupServer(t *testing.T, tweak func(*config.Config)) (*httptest.Server, *server.Server) {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Config{
		DataDir:            dir,
		Listen:             "127.0.0.1:0",
		TimeZone:           "Asia/Shanghai",
		MaxUploadBytes:     1 << 20,
		TrashRetentionDays: 30,
		OverdueLimit:       10,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	cfg = cfg.WithDerivedPaths()
	if err := cfg.Prepare(); err != nil {
		t.Fatalf("准备目录: %v", err)
	}

	pools, err := db.Open(db.Options{Path: cfg.DBPath(), ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      cfg.DBPath(),
		SnapshotDir: cfg.SnapshotDir(),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(cfg, pools, log, server.BuildInfo{Version: "test"})
	ts := httptest.NewServer(srv.Routes())
	t.Cleanup(ts.Close)
	return ts, srv
}

func getSetupState(t *testing.T, base string) map[string]any {
	t.Helper()
	res, err := http.Get(base + "/api/v1/setup")
	if err != nil {
		t.Fatalf("GET /api/v1/setup: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/setup 状态 = %d，期望 200", res.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	return body
}

// 干净实例必须报告「需要初始化」，这是前端决定显示哪个形态的唯一依据。
func TestSetupNeedsSetupOnFreshInstance(t *testing.T) {
	ts, _ := newSetupServer(t, nil)

	body := getSetupState(t, ts.URL)
	if body["needsSetup"] != true {
		t.Fatalf("新实例 needsSetup 应为 true，实际 %v", body["needsSetup"])
	}
	if body["defaultTimeZone"] != "Asia/Shanghai" {
		t.Errorf("defaultTimeZone = %v，期望 Asia/Shanghai", body["defaultTimeZone"])
	}
	// 没配 env 引导时，前端不该提示「管理员已配好账号」。
	if body["bootstrapConfigured"] != false {
		t.Errorf("未配置引导时 bootstrapConfigured 应为 false，实际 %v", body["bootstrapConfigured"])
	}
}

// 创建账号后：立刻能拿到会话，且状态翻转成 false。
//
// 这两件事必须一起成立。只创建会话不翻转状态的话，前端会认为还需要
// 初始化，把人弹回设置页；只翻转状态不发会话的话，用户填完表单又得
// 再登录一次。
func TestSetupCreatesAccountAndSession(t *testing.T) {
	ts, _ := newSetupServer(t, nil)

	payload, _ := json.Marshal(map[string]string{
		"username": "owner",
		"password": "TestPassw0rd!",
		"timeZone": "Asia/Shanghai",
	})
	res, err := http.Post(ts.URL+"/api/v1/setup", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/v1/setup: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("状态 = %d，期望 201；响应 %s", res.StatusCode, b)
	}

	// 会话 Cookie 必须已经下发。
	cookies := res.Cookies()
	if len(cookies) == 0 {
		t.Fatal("创建成功后没有下发会话 Cookie，用户会被要求再登录一次")
	}

	// 用这条会话能直接访问 /api/v1/me，说明确实登录态成立。
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/me", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	meRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/me: %v", err)
	}
	defer meRes.Body.Close()
	if meRes.StatusCode != http.StatusOK {
		t.Fatalf("刚创建的会话访问 /me 状态 = %d，期望 200", meRes.StatusCode)
	}

	// 状态要翻转。
	body := getSetupState(t, ts.URL)
	if body["needsSetup"] != false {
		t.Fatalf("创建后 needsSetup 应为 false，实际 %v", body["needsSetup"])
	}
}

// 已经有了账号时必须拒绝，而且**不能**改动已有密码。
//
// 这是安全上最关键的一条：这个端点免鉴权，如果它能重复执行，
// 任何人都能在知道地址的情况下直接换掉管理员密码。
func TestSetupRejectedAfterInitialized(t *testing.T) {
	ts, _ := newSetupServer(t, nil)

	first, _ := json.Marshal(map[string]string{
		"username": "owner", "password": "TestPassw0rd!", "timeZone": "UTC",
	})
	res, err := http.Post(ts.URL+"/api/v1/setup", "application/json", bytes.NewReader(first))
	if err != nil {
		t.Fatalf("首次创建: %v", err)
	}
	res.Body.Close()

	second, _ := json.Marshal(map[string]string{
		"username": "intruder", "password": "AnotherPassw0rd!", "timeZone": "UTC",
	})
	res2, err := http.Post(ts.URL+"/api/v1/setup", "application/json", bytes.NewReader(second))
	if err != nil {
		t.Fatalf("二次创建: %v", err)
	}
	defer res2.Body.Close()
	if res2.StatusCode != http.StatusConflict {
		t.Fatalf("重复初始化状态 = %d，期望 409", res2.StatusCode)
	}

	// 原账号仍能登录，说明密码没被覆盖。
	login, _ := json.Marshal(map[string]string{"username": "owner", "password": "TestPassw0rd!"})
	loginRes, err := http.Post(ts.URL+"/api/v1/sessions", "application/json", bytes.NewReader(login))
	if err != nil {
		t.Fatalf("原账号登录: %v", err)
	}
	defer loginRes.Body.Close()
	if loginRes.StatusCode != http.StatusCreated {
		t.Fatalf("原账号登录状态 = %d，期望 201（密码不该被覆盖）", loginRes.StatusCode)
	}

	// 入侵者那个账号不该存在。
	badLogin, _ := json.Marshal(map[string]string{"username": "intruder", "password": "AnotherPassw0rd!"})
	badRes, err := http.Post(ts.URL+"/api/v1/sessions", "application/json", bytes.NewReader(badLogin))
	if err != nil {
		t.Fatalf("入侵账号登录: %v", err)
	}
	defer badRes.Body.Close()
	if badRes.StatusCode == http.StatusCreated {
		t.Fatal("第二次提交的账号竟然能登录，说明账号被重复创建了")
	}
}

// 密码太短要报字段级错误，而不是 500 或静默成功。
func TestSetupRejectsShortPassword(t *testing.T) {
	ts, _ := newSetupServer(t, nil)

	payload, _ := json.Marshal(map[string]string{
		"username": "owner", "password": "short", "timeZone": "UTC",
	})
	res, err := http.Post(ts.URL+"/api/v1/setup", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/v1/setup: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("短密码状态 = %d，期望 400", res.StatusCode)
	}

	var body struct {
		Code   string            `json:"code"`
		Fields map[string]string `json:"fields"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if body.Fields["password"] == "" {
		t.Errorf("缺少 password 字段级错误，前端无法把红字标到那一格：%+v", body)
	}

	// 失败了就不能留下半个账号，否则实例会认为已初始化、而用户没有可用密码。
	state := getSetupState(t, ts.URL)
	if state["needsSetup"] != true {
		t.Fatal("创建失败后不应留下账号，needsSetup 应仍为 true")
	}
}

// 空用户名要报字段级错误。
func TestSetupRejectsEmptyUsername(t *testing.T) {
	ts, _ := newSetupServer(t, nil)

	payload, _ := json.Marshal(map[string]string{
		"username": "   ", "password": "TestPassw0rd!", "timeZone": "UTC",
	})
	res, err := http.Post(ts.URL+"/api/v1/setup", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/v1/setup: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("空用户名状态 = %d，期望 400", res.StatusCode)
	}
}

// 环境变量引导：启动时自动建号，之后页面上不再需要设置。
func TestBootstrapFromEnvCreatesAccount(t *testing.T) {
	ts, srv := newSetupServer(t, func(c *config.Config) {
		c.BootstrapUsername = "envuser"
		c.BootstrapPassword = "EnvPassw0rd!"
	})

	if err := srv.BootstrapFromEnv(t.Context()); err != nil {
		t.Fatalf("BootstrapFromEnv: %v", err)
	}

	body := getSetupState(t, ts.URL)
	if body["needsSetup"] != false {
		t.Fatalf("引导后 needsSetup 应为 false，实际 %v", body["needsSetup"])
	}
	if body["bootstrapConfigured"] != true {
		t.Errorf("配置了引导时 bootstrapConfigured 应为 true，实际 %v", body["bootstrapConfigured"])
	}

	// 真的能用 env 里的密码登录。
	login, _ := json.Marshal(map[string]string{"username": "envuser", "password": "EnvPassw0rd!"})
	res, err := http.Post(ts.URL+"/api/v1/sessions", "application/json", bytes.NewReader(login))
	if err != nil {
		t.Fatalf("登录: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("env 账号登录状态 = %d，期望 201", res.StatusCode)
	}
}

// 引导只跑一次：第二次调用不能覆盖已有账号的密码。
//
// 这条防的是「用户改过密码，重启一次就退回初始密码」——
// env 是首次建号的手段，不是每次启动都重置密码的手段。
func TestBootstrapFromEnvDoesNotOverwrite(t *testing.T) {
	ts, srv := newSetupServer(t, func(c *config.Config) {
		c.BootstrapUsername = "envuser"
		c.BootstrapPassword = "EnvPassw0rd!"
	})

	if err := srv.BootstrapFromEnv(t.Context()); err != nil {
		t.Fatalf("首次 BootstrapFromEnv: %v", err)
	}

	// 用户自己改了密码。
	login, _ := json.Marshal(map[string]string{"username": "envuser", "password": "EnvPassw0rd!"})
	res, err := http.Post(ts.URL+"/api/v1/sessions", "application/json", bytes.NewReader(login))
	if err != nil {
		t.Fatalf("登录: %v", err)
	}
	var cookies []*http.Cookie
	if res.StatusCode == http.StatusCreated {
		cookies = res.Cookies()
	}
	res.Body.Close()
	if len(cookies) == 0 {
		t.Fatal("无法登录，后续步骤无法进行")
	}

	// 再跑一次引导（模拟重启）。
	if err := srv.BootstrapFromEnv(t.Context()); err != nil {
		t.Fatalf("再次 BootstrapFromEnv: %v", err)
	}

	// 原密码仍然有效。
	login2, _ := json.Marshal(map[string]string{"username": "envuser", "password": "EnvPassw0rd!"})
	res2, err := http.Post(ts.URL+"/api/v1/sessions", "application/json", bytes.NewReader(login2))
	if err != nil {
		t.Fatalf("重新登录: %v", err)
	}
	defer res2.Body.Close()
	if res2.StatusCode != http.StatusCreated {
		t.Fatal("重启后 env 密码失效了，说明引导覆盖了已有账号")
	}
}

// 没配 env 时引导应当什么都不做，而不是报错或建一个空账号。
func TestBootstrapFromEnvNoOpWhenUnset(t *testing.T) {
	ts, srv := newSetupServer(t, nil)

	if err := srv.BootstrapFromEnv(t.Context()); err != nil {
		t.Fatalf("未配置时 BootstrapFromEnv 不应报错: %v", err)
	}
	body := getSetupState(t, ts.URL)
	if body["needsSetup"] != true {
		t.Fatal("没配 env 时不该建号，needsSetup 应仍为 true")
	}
}

// 配置校验：只填一半必须启动即失败，不能静默忽略。
//
// 这是最容易踩的一脚——只配用户名时实例会一路正常跑到设置页，
// 看起来「env 配了但没生效」，而实际是漏了一个变量。
func TestConfigRejectsHalfBootstrap(t *testing.T) {
	t.Setenv("TODOLIST_BOOTSTRAP_USER", "someone")
	t.Setenv("TODOLIST_BOOTSTRAP_PASSWORD", "")

	_, err := config.Load()
	if err == nil {
		t.Fatal("只配用户名时 Load 应当报错")
	}
	if !strings.Contains(err.Error(), "必须同时设置") {
		t.Errorf("错误信息没说清原因: %v", err)
	}
}

// 引导密码太短也应在配置阶段就被挡住。
func TestConfigRejectsShortBootstrapPassword(t *testing.T) {
	t.Setenv("TODOLIST_BOOTSTRAP_USER", "someone")
	t.Setenv("TODOLIST_BOOTSTRAP_PASSWORD", "short")

	_, err := config.Load()
	if err == nil {
		t.Fatal("引导密码过短时 Load 应当报错")
	}
	if !strings.Contains(err.Error(), "10") {
		t.Errorf("错误信息没提长度要求: %v", err)
	}
}
