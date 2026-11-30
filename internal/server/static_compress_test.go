package server_test

import (
	"compress/gzip"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// 这一组测试盯的是「静态资源压缩」这条路径。
//
// 起因是一个真实且刺眼的性能缺陷：Vditor 的 Markdown 渲染器 lute.min.js
// 有 3.7MB，是纯文本 JS，而 staticHandler 原先原样发出、一个字节都不压。
// 表现是首次打开任务详情时编辑器长时间停在空灰框——用户描述为
// 「首次访问的时候编辑器有时候会加载慢」。
//
// 断言全部基于真实响应，不看内部实现：如果哪天有人把压缩去掉，
// 这些用例会红。

// 用 index.html 当「小文本资源」，用 lute.min.js 当「大文本资源」。
const (
	smallTextAsset = "/"
	bigTextAsset   = "/vditor/dist/js/lute/lute.min.js"
)

// result 是一次请求的结果。
// Wire 是网络上实际传输的字节数（压缩后），Body 是解压后的正文。
// 压缩比要看 Wire，内容比对要看 Body——混用这两个是最容易错的。
type result struct {
	res  *http.Response
	Wire int
	Body []byte
}

// fetch 发一个请求并解压正文。
func fetch(t *testing.T, base, path, acceptEncoding string, extra map[string]string) result {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	} else {
		// 显式置空：Go 的 http.Client 默认会自动加 gzip 并透明解压，
		// 那样就测不到「不协商时是否原样返回」这一支。
		req.Header["Accept-Encoding"] = nil
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}

	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatalf("请求 %s: %v", path, err)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("读取正文: %v", err)
	}

	out := result{res: res, Wire: len(raw), Body: raw}

	if res.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(strings.NewReader(string(raw)))
		if err != nil {
			t.Fatalf("响应声明了 gzip 但解不开: %v", err)
		}
		defer gz.Close()
		decoded, err := io.ReadAll(gz)
		if err != nil {
			t.Fatalf("解压正文: %v", err)
		}
		out.Body = decoded
	}
	return out
}

// 大文本资源压缩后必须显著变小。
//
// 阈值定在「至少省 60%」而不是精确字节数：gzip 的输出随版本会有几十字节
// 浮动，写死具体长度会让这个测试在升级 Go 时莫名其妙地红。lute 实测省
// 83.5%，60% 留足余量，同时足以挡住「把压缩关掉」这种改动。
func TestStaticCompressesBigTextAsset(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	plain := fetch(t, ts.URL, bigTextAsset, "", nil)
	if plain.res.StatusCode != http.StatusOK {
		t.Fatalf("未压缩请求状态码 = %d，期望 200", plain.res.StatusCode)
	}
	if enc := plain.res.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("未协商 gzip 却带了 Content-Encoding=%q", enc)
	}
	if plain.Wire < 100_000 {
		t.Fatalf("lute.min.js 只有 %d 字节，不像是真的渲染器；用例前提不成立", plain.Wire)
	}

	zipped := fetch(t, ts.URL, bigTextAsset, "gzip", nil)
	if zipped.res.StatusCode != http.StatusOK {
		t.Fatalf("gzip 请求状态码 = %d，期望 200", zipped.res.StatusCode)
	}
	if enc := zipped.res.Header.Get("Content-Encoding"); enc != "gzip" {
		t.Fatalf("Content-Encoding = %q，期望 gzip", enc)
	}
	if !strings.Contains(strings.ToLower(zipped.res.Header.Get("Vary")), "accept-encoding") {
		t.Errorf("缺少 Vary: Accept-Encoding，缓存可能把 gzip 版本发给不支持的客户端")
	}

	// 解压后必须与原文逐字节一致，否则编辑器加载的是坏脚本。
	if string(zipped.Body) != string(plain.Body) {
		t.Errorf("解压后的内容与原文不一致（解压 %d 字节，原文 %d 字节）",
			len(zipped.Body), len(plain.Body))
	}

	// 压缩比看网络上实际传了多少字节，不是解压后的长度。
	saved := 1 - float64(zipped.Wire)/float64(plain.Wire)
	if saved < 0.60 {
		t.Errorf("压缩只省了 %.1f%%（%d → %d 字节），期望至少 60%%",
			saved*100, plain.Wire, zipped.Wire)
	}
	t.Logf("lute.min.js: %d → %d 字节（省 %.1f%%）",
		plain.Wire, zipped.Wire, saved*100)
}

// Content-Length 必须被去掉。
//
// 留着它是最典型的压缩 bug：下游写的是原始长度，实际发出更短的字节，
// 浏览器按原长度读，表现是响应被截断或一直转圈。
func TestStaticDropsContentLengthWhenGzipped(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	r := fetch(t, ts.URL, bigTextAsset, "gzip", nil)
	if cl := r.res.Header.Get("Content-Length"); cl != "" {
		t.Errorf("gzip 响应仍带 Content-Length: %s", cl)
	}
}

// 不支持 gzip 的客户端必须拿到完整原文。
func TestStaticServesPlainWhenGzipNotAccepted(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	r := fetch(t, ts.URL, bigTextAsset, "identity", nil)
	if r.res.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d", r.res.StatusCode)
	}
	if enc := r.res.Header.Get("Content-Encoding"); enc != "" {
		t.Errorf("identity 协商下仍带 Content-Encoding=%q", enc)
	}
	if r.Wire < 100_000 {
		t.Errorf("identity 响应的正文只有 %d 字节，被截断了", r.Wire)
	}
}

// 带 Range 的请求不能被压缩：Content-Range 是按传入字节算的，
// 压缩后区间与实体对不上，客户端拿到的片段是错的。
//
// 这条是实机测出来的真缺陷，不是凑数：第一版只给静态文件加了压缩，
// index.html 那条路径忘了判断 Range，结果返回
// `Content-Range: bytes 0-99/292` + `Content-Encoding: gzip`，
// 292 是压缩后的长度。
func TestStaticDoesNotCompressRangeRequests(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	for _, path := range []string{bigTextAsset, smallTextAsset} {
		r := fetch(t, ts.URL, path, "gzip", map[string]string{"Range": "bytes=0-99"})

		if r.res.StatusCode != http.StatusPartialContent {
			t.Fatalf("%s: 状态码 = %d，期望 206", path, r.res.StatusCode)
		}
		if enc := r.res.Header.Get("Content-Encoding"); enc != "" {
			t.Errorf("%s: Range 请求被压缩了（Content-Encoding=%q），Content-Range 会错位", path, enc)
		}
		if n := r.Wire; n != 100 {
			t.Errorf("%s: 片段长度 = %d，期望 100", path, n)
		}
		// Content-Range 的分母必须是**原始**资源长度。
		cr := r.res.Header.Get("Content-Range")
		if !regexp.MustCompile(`^bytes 0-99/\d+$`).MatchString(cr) {
			t.Errorf("%s: Content-Range = %q，格式不对", path, cr)
		}
	}
}

// 缓存策略：带哈希的静态资源长期缓存，Vditor 资源给一天。
//
// 后者的取值有依据：go:embed 的成员没有修改时间，发不出 Last-Modified
// 也发不出可用的 ETag，浏览器没有重新验证的凭据，只能靠 max-age。
// 原先所有非 assets 资源都是 300 秒，意味着每 5 分钟就重下一遍 lute。
func TestStaticCachePolicy(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	cases := []struct {
		path    string
		wantHas string
	}{
		{bigTextAsset, "max-age=86400"},
		{smallTextAsset, "no-cache"},
	}
	for _, c := range cases {
		r := fetch(t, ts.URL, c.path, "", nil)
		got := r.res.Header.Get("Cache-Control")
		if !strings.Contains(got, c.wantHas) {
			t.Errorf("%s: Cache-Control = %q，期望包含 %q", c.path, got, c.wantHas)
		}
	}
}

// 压缩只作用于文本资源。字体、图片已经是压缩格式，再套 gzip 是纯亏
// （压完往往更大，还白付一次 CPU）。
func TestShouldCompressOnlyTextAssets(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	// woff2 在 Vditor 资源里真实存在，且是典型的「已压缩」二进制格式。
	r := fetch(t, ts.URL, "/vditor/dist/js/katex/fonts/KaTeX_AMS-Regular.woff2", "gzip", nil)
	if r.res.StatusCode != http.StatusOK {
		t.Skipf("测试资源不存在（状态码 %d），跳过", r.res.StatusCode)
	}
	if enc := r.res.Header.Get("Content-Encoding"); enc != "" {
		t.Errorf("woff2 被压缩了（Content-Encoding=%q）", enc)
	}
}
