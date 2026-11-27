// Package idgen 生成资源主键。
//
// 主键用 96 位随机数的 base32 编码，而不是自增整数：
// 客户端在离线或网络重试时可能重复提交，随机主键让同一请求幂等重放不会
// 覆盖别人的记录；同时避免把「第 N 个任务」这种信息暴露在 URL 里。
package idgen

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
)

// New 返回一个 16 字节的随机标识，URL 安全且不含填充。
func New() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败意味着系统熵源不可用，此时没有安全的降级方案。
		panic(fmt.Sprintf("生成标识失败: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// NewOrErr 与 New 相同，但把熵源失败作为错误返回，供需要显式处理的调用方使用。
func NewOrErr() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成标识失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
