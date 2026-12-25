package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// argon2 参数。修改时必须保留旧哈希的解析能力，否则已有账号无法登录。
const (
	memoryKiB  = 64 * 1024
	iterations = 3
	threads    = 2
	keyLen     = 32
	saltLen    = 16
)

// ValidPasswordLength 按 Unicode 码点校验新密码。登录时仍按原字节验证已有密码。
func ValidPasswordLength(password string) bool {
	return utf8.RuneCountInString(password) >= MinPasswordLen
}

// HashPassword 生成 Argon2id 哈希。
// 格式：$argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, iterations, memoryKiB, threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, memoryKiB, iterations, threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword 校验密码。返回 false 表示不匹配，error 表示哈希本身无法解析。
func VerifyPassword(encoded, password string) (bool, error) {
	parts := strings.Split(encoded, "$")
	// 首项为空串，因此期望 6 段。
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("密码哈希格式不受支持")
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return false, fmt.Errorf("解析哈希版本: %w", err)
	}
	if version != argon2.Version {
		return false, fmt.Errorf("哈希版本 %d 与当前实现不兼容", version)
	}

	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false, fmt.Errorf("解析哈希参数: %w", err)
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("解析盐值: %w", err)
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, fmt.Errorf("解析哈希值: %w", err)
	}

	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// newToken 生成随机令牌，返回原文与 SHA-256 摘要。
// 数据库只存摘要，泄露数据库文件也无法直接冒用会话。
func newToken() (raw, digest string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, tokenDigest(raw), nil
}

func tokenDigest(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
