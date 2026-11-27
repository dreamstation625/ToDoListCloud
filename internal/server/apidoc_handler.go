package server

import (
	"net/http"

	"github.com/dreamstation625/ToDoListCloud/api/apidoc"
)

// handleOpenAPI 输出 OpenAPI 文档原文。
//
// 放在无需登录的路由下：接口说明本身不含数据，交付物要求提供可机器读取的规范，
// 让后续 PC 与移动端在拿到账号前就能对接。
func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(apidoc.Spec)
}
