package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// releaseJSON 造一个 GitHub /releases/latest 的响应体。
func releaseJSON(tag, name, body string, prerelease bool) string {
	b, _ := json.Marshal(map[string]any{
		"tag_name":     tag,
		"name":         name,
		"body":         body,
		"html_url":     "https://github.com/" + Repo + "/releases/tag/" + tag,
		"prerelease":   prerelease,
		"draft":        false,
		"published_at": "2026-09-01T10:00:00Z",
		"assets": []map[string]any{
			{"name": "todolistcloud-v1.2.0-linux-amd64.tar.gz", "size": 7610185, "browser_download_url": "https://example.com/a.tar.gz"},
			{"name": "SHA256SUMS", "size": 215, "browser_download_url": "https://example.com/sums"},
		},
	})
	return string(b)
}

// newTestChecker 指向一个临时服务器，并把 TTL 调成 0 以便观察每次请求。
func newTestChecker(t *testing.T, h http.HandlerFunc, ttl time.Duration) *Checker {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(WithBaseURL(srv.URL), WithTTL(ttl))
}

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		// 核心用例：字符串比较会把 1.10.0 判成小于 1.9.0。
		{"1.10.0", "1.9.0", true},
		{"1.9.0", "1.10.0", false},
		{"2.0.0", "1.99.99", true},
		{"1.0.1", "1.0.0", true},
		{"1.0.0", "1.0.0", false},
		{"1.0", "1.0.0", false}, // 缺段按 0 补，视作相等
		{"1.0.1", "1.0", true},  // 补 0 后 1.0.1 > 1.0.0
		{"1.2.3.4", "1.2.3", true},
		{"0.0.1", "0.0.0", true},
	}
	for _, c := range cases {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v, 期望 %v", c.a, c.b, got, c.want)
		}
	}
}

func TestNormalize(t *testing.T) {
	ok := map[string]string{
		"v1.2.0":        "1.2.0",
		"1.2.0":         "1.2.0",
		"  v1.2.0  ":    "1.2.0",
		"v1.2.0-rc1":    "1.2.0",
		"v1.2.0+build5": "1.2.0",
		"v0.1.1":        "0.1.1",
	}
	for in, want := range ok {
		if got := normalize(in); got != want {
			t.Errorf("normalize(%q) = %q, 期望 %q", in, got, want)
		}
	}

	// 认不出的必须返回空串，而不是猜一个默认值——猜出来的假版本
	// 会和真实版本比出荒唐的结论。
	bad := []string{"", "dev", "dev-build", "dev-build-24-g2b0bcc1", "v", "v1", "v1.x.0", "v..0", "release-1.2.3"}
	for _, in := range bad {
		if got := normalize(in); got != "" {
			t.Errorf("normalize(%q) = %q, 期望空串", in, got)
		}
	}
}

func TestCheckAvailable(t *testing.T) {
	var hits int32
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Header.Get("User-Agent") == "" {
			t.Error("请求缺少 User-Agent，GitHub 会返回 403")
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Errorf("X-GitHub-Api-Version = %q", got)
		}
		if !strings.HasSuffix(r.URL.Path, "/releases/latest") {
			t.Errorf("请求路径 = %q", r.URL.Path)
		}
		w.Write([]byte(releaseJSON("v1.2.0", "v1.2.0 补丁", "## 修复\n- 某个 bug", false)))
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if !rel.Available {
		t.Fatalf("应有新版本，实际 Available=false（Error=%q）", rel.Error)
	}
	if rel.Version != "v1.2.0" {
		t.Errorf("Version = %q", rel.Version)
	}
	if rel.Current != "v1.0.0" {
		t.Errorf("Current = %q", rel.Current)
	}
	if !strings.Contains(rel.Notes, "某个 bug") {
		t.Errorf("Notes = %q", rel.Notes)
	}
	if rel.URL == "" {
		t.Error("URL 为空")
	}
	if len(rel.Assets) != 2 {
		t.Errorf("Assets 数量 = %d, 期望 2", len(rel.Assets))
	}
	if rel.PublishedAt.IsZero() {
		t.Error("PublishedAt 为空")
	}
	if rel.CheckedAt.IsZero() {
		t.Error("CheckedAt 为空")
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Errorf("请求次数 = %d, 期望 1", hits)
	}
}

func TestCheckAlreadyLatest(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v1.0.0", "", "", false)))
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Available {
		t.Error("版本相同时不该提示有更新")
	}
	if rel.Error != "" {
		t.Errorf("不该产生错误: %q", rel.Error)
	}
	if rel.Status != StatusLatest {
		t.Errorf("Status = %q, 期望 %q", rel.Status, StatusLatest)
	}
	// 「已是最新」的面板要能显示「上游也是 v1.0.0」，所以 Latest 必须填。
	if rel.Latest != "v1.0.0" {
		t.Errorf("Latest = %q, 期望 v1.0.0", rel.Latest)
	}
	// 没有更新时不该把发行说明塞给前端。
	if rel.Notes != "" || rel.Version != "" {
		t.Errorf("无更新时不应回填内容: %+v", rel)
	}
}

// 四种状态必须能区分开。
//
// 这条测试的存在理由：只有 available 一个布尔位时，「已是最新」
// 「查不到」「dev 构建」三者长得完全一样，而界面上版本号是常驻可点的，
// 用户点开看到的结论如果都写成「已是最新」，就是在说假话——
// 一台连不上外网的机器会告诉用户「你的升级检查工作正常」。
func TestStatusDistinguishesCases(t *testing.T) {
	cases := []struct {
		name    string
		current string
		status  int // httptest 里用的状态码，0 表示返回正常 release
		tag     string
		want    string
	}{
		{"有更新", "v1.0.0", 0, "v1.2.0", StatusUpdate},
		{"已是最新", "v1.2.0", 0, "v1.2.0", StatusLatest},
		{"当前比上游还新", "v9.0.0", 0, "v1.2.0", StatusLatest},
		{"dev 构建", "dev", 0, "v1.2.0", StatusUnsupported},
		{"空版本号", "", 0, "v1.2.0", StatusUnsupported},
		{"版本号非 vX.Y.Z", "abc", 0, "v1.2.0", StatusUnsupported},
		{"连不上 / 404", "v1.0.0", http.StatusNotFound, "", StatusUnavailable},
		{"配额耗尽", "v1.0.0", http.StatusForbidden, "", StatusUnavailable},
		{"服务端 500", "v1.0.0", http.StatusInternalServerError, "", StatusUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					return
				}
				w.Write([]byte(releaseJSON(tc.tag, "", "", false)))
			}, time.Hour)

			rel := c.Check(context.Background(), tc.current)
			if rel.Status != tc.want {
				t.Errorf("Status = %q, 期望 %q", rel.Status, tc.want)
			}
			// available 必须与 status 严格对应，不能各自为政。
			if rel.Available != (tc.want == StatusUpdate) {
				t.Errorf("Available = %v 与 Status = %q 不一致", rel.Available, rel.Status)
			}
			// releasesUrl 任何状态下都要有，否则「已是最新」的面板里
			// 没有任何可点的出口。
			if rel.ReleasesURL == "" {
				t.Error("ReleasesURL 不该为空")
			}
		})
	}
}

// 「查不到」时绝不能声称「已是最新」。
//
// 这是最容易写错、也最容易被用户当真的一处：Latest 字段若在失败
// 路径上被填成当前版本，前端就会显示「上游 v1.0.0，你就是 v1.0.0」。
func TestUnavailableDoesNotClaimLatest(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Status != StatusUnavailable {
		t.Fatalf("Status = %q, 期望 %q", rel.Status, StatusUnavailable)
	}
	if rel.Latest != "" {
		t.Errorf("查不到时 Latest 必须为空，实际 %q——否则前端会显示成「已是最新」", rel.Latest)
	}
}

// 预发布不算「已是最新」：我们查到了东西，但它不是可比基准。
func TestPrereleaseIsNotLatest(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v2.0.0", "试验版", "x", true)))
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Status == StatusLatest {
		t.Error("预发布不该被判成「已是最新」")
	}
	if rel.Status != StatusUnavailable {
		t.Errorf("Status = %q, 期望 %q", rel.Status, StatusUnavailable)
	}
}

func TestCheckDevBuildSkipsRequest(t *testing.T) {
	var hits int32
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Write([]byte(releaseJSON("v9.9.9", "", "", false)))
	}, time.Hour)

	for _, cur := range []string{"dev", "dev-build", "", "  "} {
		rel := c.Check(context.Background(), cur)
		if rel.Available {
			t.Errorf("当前版本 %q 时不该提示更新（dev 可能已包含未发版改动）", cur)
		}
		if rel.Error != "" {
			t.Errorf("当前版本 %q 不该产生错误: %q", cur, rel.Error)
		}
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Errorf("dev 构建不该发起任何请求，实际 %d 次", hits)
	}
}

func TestCheckPrereleaseIgnored(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v2.0.0", "试验版", "x", true)))
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Available {
		t.Error("预发布版本不该提示更新")
	}
}

func TestCheckHTTPErrorIsSilent(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"404 没有正式发布", http.StatusNotFound, `{"message":"Not Found"}`},
		{"403 配额耗尽", http.StatusForbidden, `{"message":"rate limit"}`},
		{"500 服务端错误", http.StatusInternalServerError, `oops`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}, time.Hour)

			rel := c.Check(context.Background(), "v1.0.0")
			if rel.Available {
				t.Error("HTTP 出错时不该提示更新")
			}
			// 关键：错误必须体现在 Error 字段供日志用，但 Available
			// 保持 false，这样前端什么都不显示。
			if rel.Error == "" {
				t.Error("Error 应记录失败原因，便于排查")
			}
		})
	}
}

func TestCheckMalformedJSON(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name": `)) // 截断的 JSON
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Available {
		t.Error("畸形 JSON 不该被当成有新版本")
	}
	if rel.Error == "" {
		t.Error("应记录解析失败原因")
	}
}

func TestCheckMissingTag(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"无 tag"}`))
	}, time.Hour)

	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Available {
		t.Error("没有 tag_name 时不该提示更新")
	}
	if rel.Error == "" {
		t.Error("应记录原因")
	}
}

func TestCacheHitReducesRequests(t *testing.T) {
	var hits int32
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Write([]byte(releaseJSON("v1.2.0", "", "", false)))
	}, time.Hour)

	for i := 0; i < 5; i++ {
		rel := c.Check(context.Background(), "v1.0.0")
		if !rel.Available {
			t.Fatalf("第 %d 次检查应可用", i)
		}
	}
	// 匿名配额只有 60 次/小时/IP，5 次刷新就打 5 次的话几台设备
	// 就能把配额吃光。
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("缓存命中时请求次数 = %d, 期望 1", n)
	}
}

func TestCacheExpires(t *testing.T) {
	var hits int32
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Write([]byte(releaseJSON("v1.2.0", "", "", false)))
	}, 20*time.Millisecond)

	c.Check(context.Background(), "v1.0.0")
	time.Sleep(40 * time.Millisecond)
	c.Check(context.Background(), "v1.0.0")

	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Errorf("TTL 过期后应重新请求，请求次数 = %d, 期望 2", n)
	}
}

// CheckedAt 必须是「数据什么时候取到的」，不是本次请求的时刻。
//
// 两者在缓存命中时会差出几十分钟，而这个字段直接显示给用户
// （「检查于 21:05」）。若按请求时刻返回，界面上永远写着「刚刚检查」，
// 用户就没法据此判断要不要手动重查——缓存会把这句话变成常态化谎言。
func TestCheckedAtIsFetchTimeNotRequestTime(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v1.2.0", "", "", false)))
	}, time.Hour)

	first := c.Check(context.Background(), "v1.0.0")
	if first.CheckedAt.IsZero() {
		t.Fatal("第一次检查应带上抓取时刻")
	}

	// 缓存命中。中间隔一段真实时间，若实现回填 time.Now() 就会露馅。
	time.Sleep(30 * time.Millisecond)
	second := c.Check(context.Background(), "v1.0.0")

	if !second.CheckedAt.Equal(first.CheckedAt) {
		t.Errorf("缓存命中时 CheckedAt 不该变：第一次 %v，第二次 %v",
			first.CheckedAt, second.CheckedAt)
	}
}

// 失败后的退避是「没有外网出口」这一最常见部署场景的关键：
// 不挡一下的话每次页面刷新都要白等一次超时。
func TestFailBackoff(t *testing.T) {
	var hits int32
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}, time.Hour)

	for i := 0; i < 3; i++ {
		rel := c.Check(context.Background(), "v1.0.0")
		if rel.Available {
			t.Fatal("失败时不该提示更新")
		}
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("失败退避期内请求次数 = %d, 期望 1", n)
	}
}

// 退避只对失败生效：成功的结果按 ttl 计，不能被退避期缩短。
func TestSuccessNotLimitedByBackoff(t *testing.T) {
	var hits int32
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Write([]byte(releaseJSON("v1.2.0", "", "", false)))
	}, time.Hour)

	first := c.Check(context.Background(), "v1.0.0")
	if !first.Available {
		t.Fatal("应可用")
	}
	// 退避期（5 分钟）远小于 ttl（1 小时）。若实现把成功条目也按
	// 退避期判过期，这里会重新发请求。
	time.Sleep(10 * time.Millisecond)
	second := c.Check(context.Background(), "v1.0.0")
	if !second.Available {
		t.Fatal("第二次也应可用")
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("成功结果应按 ttl 缓存，请求次数 = %d, 期望 1", n)
	}
}

// publishedAt 不能出现 0001-01-01。
//
// 用 time.Time 而非指针时，Available=false 的空结果会被序列化成
// `"publishedAt":"0001-01-01T00:00:00Z"`，前端把它当真实日期渲染成
// 「1 年 1 月 1 日」。这个字段必须是「有就出现、没有就不出现」。
func TestPublishedAtOmitsZero(t *testing.T) {
	// 无更新 -> 空结果
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v1.0.0", "", "", false)))
	}, time.Hour)
	rel := c.Check(context.Background(), "v1.0.0")

	b, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "0001-01-01") {
		t.Errorf("空结果的 JSON 里出现了零值日期: %s", b)
	}
	if strings.Contains(string(b), "publishedAt") {
		t.Errorf("无更新时不该有 publishedAt 字段: %s", b)
	}

	// 有更新时应当有
	c2 := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v1.2.0", "", "", false)))
	}, time.Hour)
	rel2 := c2.Check(context.Background(), "v1.0.0")
	b2, _ := json.Marshal(rel2)
	if !strings.Contains(string(b2), `"publishedAt":"2026-09-01T10:00:00Z"`) {
		t.Errorf("有更新时应带上 publishedAt: %s", b2)
	}
}

// 网络层的失败（连不上）同样必须安静，且不能 panic。
func TestNetworkFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // 立刻关掉，连接必然失败

	c := New(WithBaseURL(url), WithTTL(time.Hour))
	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Available {
		t.Error("连不上时不该提示更新")
	}
	if rel.Error == "" {
		t.Error("应记录连接失败原因")
	}
}

// 不跟随跳转：3xx 意味着可能被劫持或代理改写。
func TestNoRedirectFollowing(t *testing.T) {
	var jumped int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/evil", http.StatusFound)
	})
	mux.HandleFunc("/evil", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&jumped, 1)
		w.Write([]byte(releaseJSON("v9.9.9", "", "", false)))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(WithBaseURL(srv.URL), WithTTL(time.Hour))
	rel := c.Check(context.Background(), "v1.0.0")
	if rel.Available {
		t.Error("不该跟随跳转并采信跳转后的内容")
	}
	if atomic.LoadInt32(&jumped) != 0 {
		t.Error("发生了跳转跟随")
	}
}

// 并发调用必须安全；配合 -race 跑。
func TestConcurrentChecks(t *testing.T) {
	c := newTestChecker(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(releaseJSON("v1.2.0", "", "", false)))
	}, 0) // TTL=0 让每次调用都尽量走网络，压到锁上

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Check(context.Background(), "v1.0.0")
		}()
	}
	wg.Wait()
}
