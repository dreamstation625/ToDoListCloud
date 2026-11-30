package server_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// 这一组盯的是「点开头的文件不该被当静态资源发出去」。
//
// 起因是个真实的信息泄漏：web/dist/.gitkeep 为了满足 `go:embed all:dist`
// 的「目录非空」要求而入库，all: 前缀让它一起进了二进制，于是
// `GET /.gitkeep` 返回 200，把构建脚本的内部说明原文发给了任何访客。
// 内容本身不含机密，但仓库内部实现细节没必要暴露在公网。
//
// 断言的是「不可达」这个结果，不绑定具体状态码实现。

// dotPathCases 是所有不该被提供的路径。
//
// 除了 .gitkeep 本身，还覆盖：
//   - .DS_Store / .env：macOS 与本地开发最容易误入 dist 的隐藏文件
//   - 中间段带点：防止将来出现 dist/.cache/xxx 这类目录被穿透
//   - assets/ 下的点文件：产物目录里同样不该有点开头的文件
var dotPathCases = []string{
	"/.gitkeep",
	"/.DS_Store",
	"/.env",
	"/.cache/secret.txt",
	"/assets/.hidden.js",
}

func TestStaticHidesDotFiles(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	for _, path := range dotPathCases {
		t.Run(path, func(t *testing.T) {
			got := fetch(t, ts.URL, path, "", nil)

			// 关键断言：不能是 200。这里刻意不写死 404，
			// 因为把点文件改成「回退 index.html」也是安全的
			// （至少没暴露内容），别让实现细节绑死。
			if got.res.StatusCode == http.StatusOK {
				t.Fatalf("GET %s 返回 200，点开头的文件被当静态资源提供了（正文 %d 字节）",
					path, got.Wire)
			}

			// 无论走哪个分支，都不能把 .gitkeep 的说明文字发出去。
			if body := string(got.Body); strings.Contains(body, "Placeholder so go:embed") ||
				strings.Contains(body, "keep-dist-dir") {
				t.Fatalf("GET %s 的响应正文泄漏了 dist 占位文件内容: %.120q", path, body)
			}
		})
	}
}

// assetJSRef 匹配 index.html 里对 JS 产物的引用。
// 产物名形如 /assets/index-Ds8EcSvJ.js，含多个点。
var assetJSRef = regexp.MustCompile(`/assets/[A-Za-z0-9_.-]+\.js`)

// 正常资源不能被这条规则误伤。
//
// assets/ 下的产物文件名里有多个点（index-Ds8EcSvJ.js），只看「包含点」
// 会把它们全挡掉——那会让整个前端 404。这个用例就是守这条线。
func TestStaticStillServesDottedAssetNames(t *testing.T) {
	ts := newTestServer(t)
	defer ts.Close()

	root := fetch(t, ts.URL, "/", "", nil)
	if root.res.StatusCode != http.StatusOK {
		t.Fatalf("GET / 返回 %d，期望 200", root.res.StatusCode)
	}

	// 从 index.html 里取真实产物名，避免写死会随构建变化的哈希。
	name := assetJSRef.FindString(string(root.Body))
	if name == "" {
		t.Skip("index.html 里没有 /assets/*.js 引用，跳过（可能前端未构建）")
	}

	asset := fetch(t, ts.URL, name, "", nil)
	if asset.res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s 返回 %d，带点的正常产物被误伤", name, asset.res.StatusCode)
	}
	if ct := asset.res.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("%s 的 Content-Type = %q，不像 JS 产物", name, ct)
	}
}
