package server_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/api/apidoc"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/server"
)

// newTestServer 起一个真实的 HTTP 处理器与临时数据库。
func newTestServer(t *testing.T) *httptest.Server {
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
	return ts
}

// TestAllSpecPathsAreRouted 校验 OpenAPI 里声明的每条路由与每个方法都真实存在。
//
// 这是最容易失守的地方：加了接口忘了写文档，或删了接口文档没跟上，
// 外部接入方按文档调用就会 404。这里按文档里的方法逐条发请求，
// 只要返回「接口不存在」就说明文档与实现脱节。
func TestAllSpecPathsAreRouted(t *testing.T) {
	ts := newTestServer(t)

	spec := string(apidoc.Spec)
	if !strings.Contains(spec, "openapi: 3.1.0") {
		t.Fatal("规范版本应为 OpenAPI 3.1")
	}

	type route struct{ method, path string }
	var routes []route

	var curPath string
	for _, line := range strings.Split(spec, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))

		// 顶层缩进两格的 /xxx: 是路径声明。
		if indent == 2 && strings.HasPrefix(trimmed, "/") && strings.HasSuffix(trimmed, ":") {
			p := strings.TrimSuffix(trimmed, ":")
			if strings.HasPrefix(p, "/api/") || p == "/healthz" {
				curPath = p
			} else {
				curPath = ""
			}
			continue
		}
		if curPath == "" || indent != 4 {
			continue
		}
		// 路径下缩进四格的 HTTP 方法。
		for _, verb := range []string{"get:", "post:", "patch:", "delete:", "put:"} {
			if trimmed == verb {
				routes = append(routes, route{
					method: strings.ToUpper(strings.TrimSuffix(verb, ":")),
					path:   curPath,
				})
			}
		}
	}
	if len(routes) == 0 {
		t.Fatal("未能从文档中解析出任何路由")
	}

	for _, rt := range routes {
		// 把路径参数替换成占位值，只关心路由与方法是否注册。
		concrete := strings.NewReplacer("{id}", "nonexistent").Replace(rt.path)

		req, err := http.NewRequest(rt.method, ts.URL+concrete, strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("构造请求: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", "dummy")

		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", rt.method, concrete, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		// 未登录时会话校验先拦下，返回 401；只要不是「接口不存在」就算路由已注册。
		if resp.StatusCode == http.StatusNotFound &&
			strings.Contains(string(body), "接口不存在") {
			t.Errorf("文档中的 %s %s 未实现：%s", rt.method, rt.path, strings.TrimSpace(string(body)))
		}
	}
}

// TestHealthzAndMeta 覆盖无需登录的探针与元信息端点。
func TestHealthzAndMeta(t *testing.T) {
	ts := newTestServer(t)

	resp, err := ts.Client().Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("健康检查应返回 200，得到 %d", resp.StatusCode)
	}

	resp2, err := ts.Client().Get(ts.URL + "/api/v1/meta")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	body, _ := io.ReadAll(resp2.Body)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("元信息应返回 200，得到 %d", resp2.StatusCode)
	}
	if !strings.Contains(string(body), `"apiVersion":"v1"`) {
		t.Errorf("元信息应包含 apiVersion: %s", body)
	}
}

// TestProtectedEndpointsRequireAuth 确认业务端点未登录一律 401，
// 且不泄露资源是否存在。
func TestProtectedEndpointsRequireAuth(t *testing.T) {
	ts := newTestServer(t)

	endpoints := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/tasks"},
		{http.MethodPost, "/api/v1/tasks"},
		{http.MethodGet, "/api/v1/tasks/abc"},
		{http.MethodPatch, "/api/v1/tasks/abc"},
		{http.MethodDelete, "/api/v1/tasks/abc?version=1"},
		{http.MethodPost, "/api/v1/tasks/abc/complete"},
		{http.MethodPost, "/api/v1/tasks/abc/cancel"},
		{http.MethodPost, "/api/v1/tasks/abc/reopen"},
		{http.MethodGet, "/api/v1/projects"},
		{http.MethodPost, "/api/v1/projects"},
		{http.MethodGet, "/api/v1/me"},
	}

	for _, e := range endpoints {
		req, err := http.NewRequest(e.method, ts.URL+e.path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", e.method, e.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s 未登录应返回 401，得到 %d", e.method, e.path, resp.StatusCode)
		}
	}
}

// TestSecurityHeaders 确认通用安全响应头都在。
func TestSecurityHeaders(t *testing.T) {
	ts := newTestServer(t)

	resp, err := ts.Client().Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "same-origin",
	}
	for k, v := range want {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("响应头 %s 应为 %q，得到 %q", k, v, got)
		}
	}
}

// TestOpenAPIEndpoint 确认规范可以从运行中的实例取到。
func TestOpenAPIEndpoint(t *testing.T) {
	ts := newTestServer(t)

	resp, err := ts.Client().Get(ts.URL + "/api/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("应返回 200，得到 %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "yaml") {
		t.Errorf("Content-Type 应为 yaml，得到 %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "openapi: 3.1.0") {
		t.Error("响应内容不是 OpenAPI 规范")
	}
}
