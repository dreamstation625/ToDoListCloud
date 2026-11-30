package server

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/web"
)

// staticHandler 提供嵌入的前端资源。
//
// 前端是单页应用：命中静态文件就返回文件，否则回退到 index.html，
// 由前端路由接管。未知的 /api/ 路径不参与回退，保持接口语义。
func (s *Server) staticHandler() http.Handler {
	sub, err := web.FS()
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "前端资源不可用："+err.Error(), http.StatusInternalServerError)
		})
	}
	fileServer := http.FileServer(http.FS(sub))

	// 前端是否可用在启动时就已确定，这里算一次即可。
	// 缺 index.html 说明二进制编译时没有前端产物，所有页面请求都会落到
	// 同一个 404，不必每个请求都去 fs 里探一次。
	hasIndex := web.HasIndex()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// 未知的接口路径返回统一的 JSON 错误，而不是 HTML 404。
			// 否则前端按 content-type 分支处理，方法不匹配时还会看到一页 HTML。
			apierr.Write(w, apierr.New(apierr.NotFound, "接口不存在: "+r.URL.Path))
			return
		}

		clean := path.Clean(r.URL.Path)
		if clean == "/" {
			serveIndex(w, r, sub, hasIndex)
			return
		}

		name := strings.TrimPrefix(clean, "/")

		/*
		 * 以点开头的文件不对外提供，直接 404。
		 *
		 * 现实来源：web/dist/.gitkeep 是入库的占位文件，`go:embed all:dist`
		 * 会把它打进二进制（all: 前缀正是为了包含点开头的文件，否则空 dist
		 * 目录没法满足 embed 的「必须匹配到文件」要求）。于是它成了一个
		 * 能直接访问的静态资源——`GET /.gitkeep` 会返回 200 和构建说明文字。
		 * 内容本身无害，但没有理由把仓库内部说明暴露到公网。
		 *
		 * 不落进下面的 SPA 回退，是因为那样会返回一页 index.html，
		 * 浏览器会把 /.gitkeep 当网页渲染；直接 404 语义更准确。
		 * 同一规则顺带挡住 .DS_Store、.env 之类误入 dist 的文件。
		 */
		if hasDotSegment(name) {
			http.NotFound(w, r)
			return
		}

		if f, err := sub.Open(name); err == nil {
			st, statErr := f.Stat()
			f.Close()

			setStaticCache(w, name)

			/*
			 * 大文本资源（lute.min.js 3.7MB、katex 270KB）必须压缩。
			 *
			 * 这不是「顺手优化」：Vditor 的 Markdown 渲染器 lute 是
			 * 3.7MB 的纯文本 JS，Vditor 在运行时用 <script> 去拉它。
			 * 不压缩时一次冷启动要传 3.7MB，把编辑器卡在空灰框上十几秒
			 * ——这正是「首次访问编辑器有时候加载慢」的直接原因。
			 * gzip 之后 3.7MB → 593KB（实测，约 84%），同一份资源。
			 *
			 * 只对后缀白名单里的文本资源压。图片、字体、wasm 已经是
			 * 压缩格式，再压一遍只会更慢。
			 */
			if statErr == nil && shouldCompress(r, name, st.Size()) {
				gz := &gzipResponseWriter{ResponseWriter: w}
				defer gz.Close()
				fileServer.ServeHTTP(gz, r)
				return
			}

			fileServer.ServeHTTP(w, r)
			return
		}

		serveIndex(w, r, sub, hasIndex)
	})
}

// hasDotSegment 报告路径中是否存在以点开头的段（按 / 切分）。
//
// 只看段首而不是「包含点」，是因为 assets/index-Ds8EcSvJ.js 这类产物
// 文件名里合法地含有多个点；真正要挡的是 .gitkeep、.DS_Store、.env
// 这种整段以点开头的隐藏文件。中间段也检查，避免 dist/.git/xxx 之类
// 的多层穿越。
func hasDotSegment(name string) bool {
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// setStaticCache 设置静态资源的缓存策略。
func setStaticCache(w http.ResponseWriter, name string) {
	switch {
	case strings.HasPrefix(name, "assets/"):
		// vite 产物带内容哈希，改内容必改文件名，可以永久缓存。
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	case strings.HasPrefix(name, "vditor/"):
		/*
		 * 自托管的 Vditor 渲染资源（含 3.7MB 的 lute）。
		 *
		 * 这里的文件名不带哈希，而 go:embed 的成员**没有修改时间**
		 * （全为零值），所以既发不出 Last-Modified 也发不出可用的
		 * ETag——浏览器没有重新验证的凭据，只能靠 max-age。
		 *
		 * 因此取值要平衡两件事：太短则每次打开详情都要重下 593KB，
		 * 太长则升级 Vditor 后旧文件留在缓存里，表现是编辑器白框。
		 * 一天是折中：日常使用只有当天第一次付这笔传输，升级后最坏
		 * 情况一天内自愈。真要立刻生效，强制刷新即可。
		 */
		w.Header().Set("Cache-Control", "public, max-age=86400")
	default:
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
}

// compressibleExt 是值得 gzip 的静态资源后缀。
//
// 全部是文本格式。图片（png/jpg/webp/svg 之外的二进制）、字体
// （woff2 已内置压缩）、wasm 都不在内——对它们套 gzip 是纯亏。
var compressibleExt = map[string]bool{
	".js":   true,
	".mjs":  true,
	".css":  true,
	".html": true,
	".json": true,
	".map":  true,
	".svg":  true,
	".txt":  true,
	".xml":  true,
	".yaml": true,
	".yml":  true,
}

// minCompressSize 是启用压缩的最小体积。更小的响应头开销大于收益。
const minCompressSize = 1024

// shouldCompress 判断这个请求是否值得压缩。
func shouldCompress(r *http.Request, name string, size int64) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if size < minCompressSize {
		return false
	}
	if !compressibleExt[strings.ToLower(path.Ext(name))] {
		return false
	}
	/*
	 * 带 Range 的请求不压缩。
	 *
	 * ServeContent 按**未压缩**的字节区间算 Content-Range，而我们是在
	 * 它之后再做 gzip，区间与实体就对不上了，客户端会拿到错位的数据。
	 * 这类请求本就少见（音视频拖动），让它们走原样即可。
	 */
	if r.Header.Get("Range") != "" {
		return false
	}
	return acceptsGzip(r.Header.Get("Accept-Encoding"))
}

// acceptsGzip 解析 Accept-Encoding，含 gzip 即可。
//
// 不处理 q=0 这种「显式拒绝」的边角：浏览器不会这么发，
// 为一个不存在的客户端写分支只会多一条没人测过的路径。
func acceptsGzip(ae string) bool {
	for _, part := range strings.Split(ae, ",") {
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]), "gzip") {
			return true
		}
	}
	return false
}

// gzipResponseWriter 在首次写出头时挂上压缩相关的头。
//
// 为什么不在包住之前就设好 Content-Encoding：那时还不知道下游会返回
// 200 还是 304。对 304 加 Content-Encoding 是错的（没有实体）。
type gzipResponseWriter struct {
	http.ResponseWriter
	gz       *gzip.Writer
	hdrSet   bool
	wroteHdr bool
	// skip 为真表示这次响应不压缩，原因见 WriteHeader。
	skip bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHdr {
		return
	}
	g.wroteHdr = true

	// 只有 200 才压。304/206/404 要么没有实体，要么内容与协商不符。
	if code != http.StatusOK {
		g.skip = true
		g.ResponseWriter.WriteHeader(code)
		return
	}

	h := g.Header()
	/*
	 * Content-Length 必须去掉。下游 ServeContent 设的是**未压缩**长度，
	 * 而我们马上要写出更短的字节——留着它，浏览器会照原长度读，
	 * 结果就是响应被截断或一直转圈。
	 */
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	// 变体维度：缓存不能把 gzip 版本发给不支持 gzip 的客户端。
	h.Add("Vary", "Accept-Encoding")
	g.hdrSet = true
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.wroteHdr {
		g.WriteHeader(http.StatusOK)
	}
	if g.skip {
		return g.ResponseWriter.Write(b)
	}
	if g.gz == nil {
		/*
		 * 用默认压缩等级（-1，实际是 6）。对 lute 这种纯 JS，
		 * 9 级只比 6 级小约 4%，却慢三倍多——每次请求都付这个 CPU
		 * 不划算，而 4% 在 593KB 上是 24KB。
		 */
		gz, err := gzip.NewWriterLevel(g.ResponseWriter, gzip.DefaultCompression)
		if err != nil {
			// 理论上不会发生（等级合法）。真发生了就退化成功不压缩。
			return g.ResponseWriter.Write(b)
		}
		g.gz = gz
	}
	return g.gz.Write(b)
}

// Close 收尾压缩流。由 staticHandler 用 defer 调用。
func (g *gzipResponseWriter) Close() error {
	if g.gz != nil {
		return g.gz.Close()
	}
	return nil
}

// serveIndex 返回单页应用入口。
func serveIndex(w http.ResponseWriter, r *http.Request, sub fs.FS, hasIndex bool) {
	if !hasIndex {
		// 这条路径的正常触发方式是「直接 go build 而没先构建前端」。
		// 报错必须能指导修复，否则用户看到的是打开页面一片空白。
		http.Error(w, strings.Join([]string{
			"前端尚未构建：二进制里没有 index.html。",
			"",
			"请在仓库根目录执行一键构建（会先构建前端再编译二进制）：",
			"    ./build.sh            # macOS / Linux / Git Bash",
			"    build.bat             # Windows cmd / PowerShell",
		}, "\n"), http.StatusNotFound)
		return
	}

	data, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		http.Error(w, "读取 index.html 失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// index.html 不缓存，保证升级后立即拿到新资源清单。
	w.Header().Set("Cache-Control", "no-cache")

	/*
	 * index.html 也走压缩。它只有几百字节，但它是首屏的串行环节：
	 * 省下的绝对量不大，好处是不必为「哪些资源压、哪些不压」记例外。
	 *
	 * 带 Range 的请求不压，理由与 shouldCompress 里那条一致：
	 * ServeContent 是按传入实体的字节区间算 Content-Range 的，
	 * 传进去的是压缩后的字节，客户端请求的却是原始资源的区间，
	 * 两者对不上。实测过：不加这个判断，range 请求会返回
	 * `Content-Range: bytes 0-99/292` + `Content-Encoding: gzip`，
	 * 292 是压缩后的长度——客户端拿到的片段是错的。
	 */
	if r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		var buf bytes.Buffer
		gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
		if err == nil {
			if _, wErr := gz.Write(data); wErr == nil {
				if cErr := gz.Close(); cErr == nil {
					w.Header().Set("Content-Encoding", "gzip")
					w.Header().Add("Vary", "Accept-Encoding")
					w.Header().Del("Content-Length")
					http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(buf.Bytes()))
					return
				}
			}
		}
	}

	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(data))
}
