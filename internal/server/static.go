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
	sub, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "前端资源不可用", http.StatusInternalServerError)
		})
	}
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// 未知的接口路径返回统一的 JSON 错误，而不是 HTML 404。
			// 否则前端按 content-type 分支处理，方法不匹配时还会看到一页 HTML。
			apierr.Write(w, apierr.New(apierr.NotFound, "接口不存在: "+r.URL.Path))
			return
		}

		clean := path.Clean(r.URL.Path)
		if clean == "/" {
			serveIndex(w, r, sub)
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

		serveIndex(w, r, sub)
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request, sub fs.FS) {
	data, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		http.Error(w, "前端尚未构建", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// index.html 不缓存，保证升级后立即拿到新资源清单。
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(data))
}
