package auth

import (
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("生成哈希: %v", err)
	}

	ok, err := VerifyPassword(hash, "correct-horse-battery")
	if err != nil {
		t.Fatalf("校验哈希: %v", err)
	}
	if !ok {
		t.Fatal("正确密码应通过校验")
	}

	ok, err = VerifyPassword(hash, "wrong-password")
	if err != nil {
		t.Fatalf("校验哈希: %v", err)
	}
	if ok {
		t.Fatal("错误密码不应通过校验")
	}
}

func TestHashPasswordIsSalted(t *testing.T) {
	a, err := HashPassword("same-password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := HashPassword("same-password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("相同密码两次哈希应因随机盐而不同")
	}
}

func TestVerifyPasswordRejectsMalformed(t *testing.T) {
	cases := []string{
		"",
		"plaintext",
		"$argon2id$v=19$m=65536,t=3,p=2$onlyonepart",
		"$bcrypt$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
		"$argon2id$v=99$m=65536,t=3,p=2$c2FsdA$aGFzaA",
	}
	for _, c := range cases {
		if _, err := VerifyPassword(c, "anything"); err == nil {
			t.Errorf("格式 %q 应被拒绝", c)
		}
	}
}

func TestTokenDigestIsStable(t *testing.T) {
	a := tokenDigest("token-value")
	b := tokenDigest("token-value")
	if a != b {
		t.Error("同一令牌的摘要应稳定")
	}
	if a == tokenDigest("other-value") {
		t.Error("不同令牌的摘要不应相同")
	}
}
