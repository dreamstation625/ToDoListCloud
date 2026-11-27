// Package apidoc 只做一件事：把 api/openapi.yaml 打包进二进制，
// 供契约测试直接读取，也可以在运行时对外提供机器可读的接口说明。
package apidoc

import (
	_ "embed"
)

// Spec 是 OpenAPI 3.1 文档全文。
//
//go:embed openapi.yaml
var Spec []byte
