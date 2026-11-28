package server

import (
	"bytes"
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
		if f, err := sub.Open(name); err == nil {
			f.Close()
			// 带内容哈希的静态资源可以长期缓存，其余短缓存。
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=300")
			}
			fileServer.ServeHTTP(w, r)
			return
		}

		serveIndex(w, r, sub, hasIndex)
	})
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
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(data))
}
