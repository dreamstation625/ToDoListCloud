package server_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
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
//
// 注意这个方向只能测出「文档写了、实现没有」。反方向（实现加了、
// 文档没写）它一点反应都没有——那条由 TestEveryRouteIsDocumented 补。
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

// TestEveryRouteIsDocumented 校验反方向：实现里的每条路由都写进了规范。
//
// TestAllSpecPathsAreRouted 只能抓到「文档写了、实现没有」，因为它的
// 判定依据是「按文档发请求拿到 404」。实现多出一个端点时，文档里没有
// 那一条，测试压根不会去请求它，于是红不了。
//
// 这个方向的实际危害不小：新端点没人知道、没人用，却真实开着；等到
// 某天有人从代码里发现它，它的语义已经和当初设计时不一样了。
//
// 实现方式：从 server.go 的 handleFunc 字面量里抽出 (方法, 路径)，
// 与规范里的集合做差。抽字面量而不是起一个真实实例去反射路由表，
// 是因为 net/http 的 ServeMux 不暴露注册表；而 server.go 里那句
// 注册语句就是唯一的真相来源，正则抓它是稳的。
func TestEveryRouteIsDocumented(t *testing.T) {
	spec := string(apidoc.Spec)
	documented := map[string]bool{}

	var curPath string
	for _, line := range strings.Split(spec, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))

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
		for _, verb := range []string{"get:", "post:", "patch:", "delete:", "put:"} {
			if trimmed == verb {
				documented[strings.ToUpper(strings.TrimSuffix(verb, ":"))+" "+curPath] = true
			}
		}
	}

	// 从 server.go 抽注册语句。这里读源码文件而不是导出常量：
	// 注册表就在那个函数里，另抄一份常量等于维护两份真相。
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("读取 server.go: %v", err)
	}
	re := regexp.MustCompile(`mux\.HandleFunc\("(GET|POST|PATCH|DELETE|PUT) (/[^"]+)"`)
	registered := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		registered[m[1]+" "+m[2]] = true
	}
	if len(registered) == 0 {
		t.Fatal("没能从 server.go 解析出任何路由，正则可能失效了")
	}

	var missing []string
	for rt := range registered {
		// /healthz 与静态资源不走 /api 前缀，规范里只登记 /healthz。
		if rt == "GET /healthz" {
			if documented[rt] {
				continue
			}
		}
		if !documented[rt] {
			missing = append(missing, rt)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("以下路由已在 server.go 注册但未写入 OpenAPI：\n  %s",
			strings.Join(missing, "\n  "))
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
		// 检查更新要登录：这是给已登录用户看的通知，匿名暴露等于把
		// 「这个实例在哪个版本」和上游仓库地址白送给任何扫端口的。
		{http.MethodGet, "/api/v1/update"},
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
