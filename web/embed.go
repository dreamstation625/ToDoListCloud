// Package web 承载前端构建产物，通过 embed 打进二进制。
package web

import "embed"

// Dist 是 web/dist 下的静态资源。
// 使用 all: 前缀以包含以点或下划线开头的文件。
//
//go:embed all:dist
var Dist embed.FS
