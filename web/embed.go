// Package web 承载前端构建产物，通过 embed 打进二进制。
package web

import (
	"embed"
	"io/fs"
)

// Dist 是 web/dist 下的静态资源。
// 使用 all: 前缀以包含以点或下划线开头的文件。
//
//go:embed all:dist
var Dist embed.FS

// FS 返回以 dist 为根的只读文件系统。
func FS() (fs.FS, error) {
	return fs.Sub(Dist, "dist")
}

// HasIndex 报告 dist 里是否真的有 index.html。
//
// 单独判断这一项，是因为 go:embed 只保证 dist 目录存在，不保证里面
// 是有效产物。仓库里有一个 dist/.gitkeep 让「没构建前端也能编译通过」，
// 此时二进制是完好的、API 也全可用，只是没有界面。启动时据此给出
// 明确警告，比让用户打开页面看到 404 好得多。
func HasIndex() bool {
	sub, err := FS()
	if err != nil {
		return false
	}
	f, err := sub.Open("index.html")
	if err != nil {
		return false
	}
	f.Close()
	return true
}
