package notify

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
)

// TestEncryptPayloadRoundTrip 确认加密结果能被对端按 RFC 8291 解出来。
//
// 这是整个 Web Push 实现里唯一无法靠「看起来对」验证的部分：头部字段
// 顺序、info 字符串、填充分隔符任一处写错，推送服务只会回 400 或让
// 浏览器静默丢弃，服务端完全看不到内容不对。因此测试端完整实现一遍
// 解密侧，用真实的密钥交换把明文取回来。
func TestEncryptPayloadRoundTrip(t *testing.T) {
	// 模拟浏览器：生成自己的 ECDH 密钥对与 16 字节 auth secret。
	curve := ecdh.P256()
	uaPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uaPub := uaPriv.PublicKey().Bytes()
	authSecret := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, authSecret); err != nil {
		t.Fatal(err)
	}

	plaintext := []byte(`{"title":"提交周报","body":"今天 18:00 到期"}`)
	body, err := encryptPayload(plaintext,
		base64.RawURLEncoding.EncodeToString(uaPub),
		base64.RawURLEncoding.EncodeToString(authSecret))
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}

	// 解析 RFC 8188 头部。
	if len(body) < 21 {
		t.Fatalf("载荷过短: %d 字节", len(body))
	}
	salt := body[:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	idLen := int(body[20])
	if rs != recordSize {
		t.Errorf("rs 应为 %d，得到 %d", recordSize, rs)
	}
	if idLen != 65 {
		t.Fatalf("keyid 应为 65 字节（未压缩 P-256 公钥），得到 %d", idLen)
	}
	asPubRaw := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]

	// 解密侧：用浏览器私钥与推送到来的临时公钥做 ECDH。
	asPub, err := curve.NewPublicKey(asPubRaw)
	if err != nil {
		t.Fatalf("临时公钥无效: %v", err)
	}
	shared, err := uaPriv.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}

	// info 的顺序必须是 uaPub 在前、asPub 在后（RFC 8291 §3.4）。
	keyInfo := append([]byte("WebPush: info\x00"), uaPub...)
	keyInfo = append(keyInfo, asPubRaw...)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, string(keyInfo), 32)
	if err != nil {
		t.Fatal(err)
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		t.Fatal(err)
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	got, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("解密失败（说明加密侧与规范有偏差）: %v", err)
	}

	// 去掉末尾的填充分隔符 0x02。
	if len(got) == 0 || got[len(got)-1] != 0x02 {
		t.Fatalf("末尾缺少 0x02 填充分隔符，浏览器会一直等待后续记录")
	}
	got = got[:len(got)-1]

	if !bytes.Equal(got, plaintext) {
		t.Errorf("明文不一致\n  期望: %s\n  得到: %s", plaintext, got)
	}
}

// TestEncryptPayloadRejectsBadKeys 确认坏订阅密钥被明确拒绝而不是崩溃。
func TestEncryptPayloadRejectsBadKeys(t *testing.T) {
	cases := []struct {
		name   string
		p256dh string
		auth   string
	}{
		{"公钥不是 base64", "!!!!", base64.RawURLEncoding.EncodeToString(make([]byte, 16))},
		{"公钥长度不对", base64.RawURLEncoding.EncodeToString(make([]byte, 33)),
			base64.RawURLEncoding.EncodeToString(make([]byte, 16))},
		{"auth 不是 16 字节", base64.RawURLEncoding.EncodeToString(make([]byte, 65)),
			base64.RawURLEncoding.EncodeToString(make([]byte, 8))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := encryptPayload([]byte("x"), c.p256dh, c.auth); err == nil {
				t.Fatal("应拒绝非法订阅密钥")
			}
		})
	}
}

// TestEncryptPayloadTooLarge 确认超长内容在本地就被拦住。
func TestEncryptPayloadTooLarge(t *testing.T) {
	curve := ecdh.P256()
	k, _ := curve.GenerateKey(rand.Reader)
	big := bytes.Repeat([]byte("A"), maxPayload+1)
	_, err := encryptPayload(big,
		base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()),
		base64.RawURLEncoding.EncodeToString(make([]byte, 16)))
	if err == nil {
		t.Fatal("超长载荷应被拒绝")
	}
	if !strings.Contains(err.Error(), "过长") {
		t.Errorf("错误信息应说明过长，得到: %v", err)
	}
}

// TestVAPIDAuthorization 确认 JWT 的结构与 aud 正确。
func TestVAPIDAuthorization(t *testing.T) {
	v, err := LoadOrCreateVAPID(t.TempDir(), "mailto:test@example.com")
	if err != nil {
		t.Fatal(err)
	}

	hdr, err := v.authorization("https://fcm.googleapis.com/wp/abc123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hdr, "vapid t=") {
		t.Fatalf("Authorization 头格式不对: %s", hdr)
	}
	if !strings.Contains(hdr, ", k="+v.PublicKey) {
		t.Error("Authorization 头缺少 k=（VAPID 公钥）")
	}

	// 取出 JWT 的 claims 段解码，核对 aud 是 origin 而不是完整 URL。
	jwt := strings.TrimSuffix(strings.Fields(strings.TrimPrefix(hdr, "vapid t="))[0], ",")
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 应为三段，得到 %d 段", len(parts))
	}
	cb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(cb, &claims); err != nil {
		t.Fatal(err)
	}
	if got := claims["aud"]; got != "https://fcm.googleapis.com" {
		t.Errorf("aud 应为 origin，得到 %v（带路径会被推送服务判为 BadJwtToken）", got)
	}
	if got := claims["sub"]; got != "mailto:test@example.com" {
		t.Errorf("sub 应为配置的联系地址，得到 %v", got)
	}
}

// TestVAPIDPersisted 确认密钥跨进程稳定。
//
// 这条是「推送在某次重启后全体失效」的直接防线：每次启动重新生成
// 密钥不会报任何错，只是所有已有订阅静默失效。
func TestVAPIDPersisted(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreateVAPID(dir, "mailto:a@b.c")
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateVAPID(dir, "mailto:a@b.c")
	if err != nil {
		t.Fatal(err)
	}
	if first.PublicKey != second.PublicKey {
		t.Fatal("重启后公钥变了，所有已有订阅会失效")
	}

	// 私钥一致才说明真的读回了文件，而不是重新生成了一对碰巧同名的。
	sig1, err := first.authorization("https://push.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	sig2, err := second.authorization("https://push.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	if sig1 == sig2 {
		// 签名内含随机 k，两次相同反而是异常。这里只是确认都能签。
		t.Log("两次签名相同（预期不同，但 ECDSA 随机化可能在不同实现下表现不同）")
	}
}

// TestVAPIDOriginRequired 确认端点缺少协议时被拒绝。
func TestVAPIDOriginRequired(t *testing.T) {
	v, err := LoadOrCreateVAPID(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.authorization("fcm.googleapis.com/wp/1"); err == nil {
		t.Fatal("缺少协议的端点应被拒绝")
	}
	if v.Subject == "" {
		t.Error("subject 为空时应给默认值，否则苹果推送会拒收")
	}
}

// ---- webhook 业务错误判定 ----

// TestCheckBusinessError 覆盖「HTTP 200 但业务失败」这个最常见的假成功。
func TestCheckBusinessError(t *testing.T) {
	cases := []struct {
		name      string
		kind      Channel
		body      string
		wantErr   bool
		retryable bool
	}{
		{
			name: "钉钉成功",
			kind: ChannelDingTalk, body: `{"errcode":0,"errmsg":"ok"}`,
		},
		{
			name: "钉钉 token 无效不可重试",
			kind: ChannelDingTalk, body: `{"errcode":300001,"errmsg":"token is not exist"}`,
			wantErr: true, retryable: false,
		},
		{
			name: "钉钉限流可重试",
			kind: ChannelDingTalk, body: `{"errcode":410100,"errmsg":"send too fast"}`,
			wantErr: true, retryable: true,
		},
		{
			name: "飞书旧版成功",
			kind: ChannelFeishu, body: `{"code":0,"msg":"success"}`,
		},
		{
			name: "飞书旧版失败",
			kind: ChannelFeishu, body: `{"code":19001,"msg":"param error"}`,
			wantErr: true, retryable: false,
		},
		{
			name: "飞书新版成功",
			kind: ChannelFeishu, body: `{"StatusCode":0,"StatusMessage":"success"}`,
		},
		{
			name: "飞书新版失败",
			kind: ChannelFeishu, body: `{"StatusCode":9499,"StatusMessage":"bad request"}`,
			wantErr: true, retryable: false,
		},
		{
			name: "飞书频率限制可重试",
			kind: ChannelFeishu, body: `{"code":11232,"msg":"frequency limit"}`,
			wantErr: true, retryable: true,
		},
		{
			name: "通用 webhook 返回纯文本视为成功",
			kind: ChannelWebhook, body: `ok`,
		},
		{
			name: "钉钉返回非 JSON 说明地址指错了",
			kind: ChannelDingTalk, body: `<html>404</html>`,
			wantErr: true, retryable: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkBusinessError(c.kind, []byte(c.body))
			if c.wantErr && got == nil {
				t.Fatal("应判定为业务错误，实际判成成功")
			}
			if !c.wantErr && got != nil {
				t.Fatalf("应判定为成功，实际报错: %s", got.Detail)
			}
			if got != nil && got.Retryable != c.retryable {
				t.Errorf("可重试性应为 %v，得到 %v（%s）",
					c.retryable, got.Retryable, got.Detail)
			}
		})
	}
}

// TestIsRetryableStatus 确认 HTTP 状态码的分级。
func TestIsRetryableStatus(t *testing.T) {
	cases := map[int]bool{
		400: false, 401: false, 403: false, 404: false,
		408: true, // 超时
		429: true, // 限流
		500: true, 502: true, 503: true,
	}
	for code, want := range cases {
		if got := isRetryableStatus(code); got != want {
			t.Errorf("HTTP %d 应为 retryable=%v，得到 %v", code, want, got)
		}
	}
}

// TestSMTPRetryabilityInverted 确认 SMTP 的 4xx/5xx 语义与 HTTP 相反。
//
// 这条容易写错：HTTP 里 4xx 是永久错、5xx 是暂时错；SMTP 恰好相反。
// 把 isRetryableStatus 套到 SMTP 上会让「邮箱满」被永久放弃、
// 而「用户不存在」被重试 4 次。
func TestSMTPRetryabilityInverted(t *testing.T) {
	cases := []struct {
		code      int
		retryable bool
	}{
		{421, true},  // 服务暂不可用
		{450, true},  // 邮箱暂时不可用
		{452, true},  // 存储空间不足
		{550, false}, // 用户不存在
		{553, false}, // 地址格式错
		{535, false}, // 认证失败
	}
	for _, c := range cases {
		res := smtpFailure(&textproto.Error{Code: c.code, Msg: "test"})
		if res.Retryable != c.retryable {
			t.Errorf("SMTP %d 应为 retryable=%v，得到 %v（%s）",
				c.code, c.retryable, res.Retryable, res.Detail)
		}
	}
}

// TestParseSMTPConfig 覆盖配置解析的常见错配。
func TestParseSMTPConfig(t *testing.T) {
	cases := []struct {
		name    string
		cfg     map[string]string
		wantErr bool
		tls     string
	}{
		{
			name: "465 端口默认隐式 TLS",
			cfg: map[string]string{
				"host": "smtp.qq.com", "port": "465",
				"from": "a@qq.com", "to": "b@qq.com",
			},
			tls: "implicit",
		},
		{
			name: "587 端口默认 STARTTLS",
			cfg: map[string]string{
				"host": "smtp.qq.com", "port": "587",
				"from": "a@qq.com", "to": "b@qq.com",
			},
			tls: "starttls",
		},
		{
			name: "缺 host",
			cfg: map[string]string{
				"from": "a@qq.com", "to": "b@qq.com",
			},
			wantErr: true,
		},
		{
			name: "发件人格式错",
			cfg: map[string]string{
				"host": "smtp.qq.com", "from": "not-an-email", "to": "b@qq.com",
			},
			wantErr: true,
		},
		{
			name: "收件人用分号分隔也认",
			cfg: map[string]string{
				"host": "smtp.qq.com", "from": "a@qq.com",
				"to": "b@qq.com; c@qq.com",
			},
		},
		{
			name: "端口非法",
			cfg: map[string]string{
				"host": "smtp.qq.com", "port": "abc",
				"from": "a@qq.com", "to": "b@qq.com",
			},
			wantErr: true,
		},
		{
			name: "tls 取值非法",
			cfg: map[string]string{
				"host": "smtp.qq.com", "tls": "weird",
				"from": "a@qq.com", "to": "b@qq.com",
			},
			wantErr: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc, err := parseSMTPConfig(c.cfg)
			if c.wantErr {
				if err == nil {
					t.Fatal("应报错")
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			switch c.tls {
			case "implicit":
				if !sc.implicitTLS {
					t.Error("应走隐式 TLS")
				}
			case "starttls":
				if !sc.startTLS {
					t.Error("应走 STARTTLS")
				}
			}
		})
	}
}

// TestEmailHeaderInjection 确认标题里的换行不会伪造头部。
//
// 任务标题是用户输入。允许换行进入头部就能伪造 From / Bcc，
// 把一封提醒变成一封任意来源的邮件。
func TestEmailHeaderInjection(t *testing.T) {
	got := encodeHeader("正常标题\r\nBcc: victim@example.com")
	if strings.Contains(got, "\r") || strings.Contains(got, "\n") {
		t.Fatalf("头部值里仍有换行，可被注入: %q", got)
	}
}

// TestWrapBase64 确认正文折行符合 RFC 2045。
func TestWrapBase64(t *testing.T) {
	s := strings.Repeat("QUJD", 100) // 400 字符
	wrapped := wrapBase64(s, 76)
	for _, line := range strings.Split(wrapped, "\r\n") {
		if len(line) > 76 {
			t.Errorf("折行后仍有超过 76 字符的行（%d 字符），部分服务器会截断", len(line))
		}
	}
	if strings.ReplaceAll(wrapped, "\r\n", "") != s {
		t.Error("折行破坏了 base64 内容")
	}
}

// ---- 渠道注册表 ----

// fakeSource 是测试用的配置源。
type fakeSource struct {
	cfgs map[Channel][]ChannelConfig
	err  error
}

func (f *fakeSource) EnabledByKind(k Channel) ([]ChannelConfig, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := f.cfgs[k]
	if out == nil {
		return []ChannelConfig{}, nil
	}
	return out, nil
}

// TestWebhookSendsToAllConfigs 确认同类渠道的多份配置全部收到。
func TestWebhookSendsToAllConfigs(t *testing.T) {
	var hits []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer ts.Close()

	src := &fakeSource{cfgs: map[Channel][]ChannelConfig{
		ChannelDingTalk: {
			{Kind: ChannelDingTalk, Enabled: true,
				Config: map[string]string{"url": ts.URL + "/group-a"}},
			{Kind: ChannelDingTalk, Enabled: true,
				Config: map[string]string{"url": ts.URL + "/group-b"}},
		},
	}}
	sink := NewWebhookSink(ChannelDingTalk, src)
	res, err := sink.Send(t.Context(), Message{Title: "提醒", Body: "到期"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Detail != "" {
		t.Fatalf("不应失败: %s", res.Detail)
	}
	if len(hits) != 2 {
		t.Fatalf("两个钉钉群都应收到，实际只有 %d 次请求: %v", len(hits), hits)
	}
}

// TestWebhookPartialFailureStillSucceeds 确认一份配置坏掉不影响另一份。
func TestWebhookPartialFailureStillSucceeds(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer bad.Close()

	src := &fakeSource{cfgs: map[Channel][]ChannelConfig{
		ChannelDingTalk: {
			{Kind: ChannelDingTalk, Enabled: true, Config: map[string]string{"url": bad.URL}},
			{Kind: ChannelDingTalk, Enabled: true, Config: map[string]string{"url": good.URL}},
		},
	}}
	sink := NewWebhookSink(ChannelDingTalk, src)
	res, _ := sink.Send(t.Context(), Message{Title: "提醒"})
	if res.Detail != "" {
		t.Fatalf("有一份成功时整条作业应算成功，得到: %s", res.Detail)
	}
}

// TestRegistryConfigured 确认未配置的渠道被识别出来且给出原因。
func TestRegistryConfigured(t *testing.T) {
	src := &fakeSource{}
	reg := NewRegistry(
		NewWebhookSink(ChannelDingTalk, src),
		NewWebhookSink(ChannelFeishu, src),
	)
	if reg.Configured(ChannelDingTalk) {
		t.Error("没有配置记录时应判为未配置")
	}

	statuses := reg.Statuses()
	if len(statuses) != 6 {
		t.Fatalf("应始终返回六个渠道（顺序固定），得到 %d 个", len(statuses))
	}
	if statuses[0].Channel != ChannelInApp {
		t.Errorf("顺序应固定以 inapp 开头，得到 %s", statuses[0].Channel)
	}
	for _, st := range statuses {
		if !st.Configured && st.Reason == "" {
			t.Errorf("渠道 %s 未配置却没给出原因", st.Channel)
		}
	}
}

// TestRegistrySendNotConfigured 确认未配置渠道返回可读原因而非崩溃。
func TestRegistrySendNotConfigured(t *testing.T) {
	reg := NewRegistry(NewWebhookSink(ChannelDingTalk, &fakeSource{}))
	_, err := reg.Send(t.Context(), ChannelDingTalk, Message{Title: "x"})
	if err == nil {
		t.Fatal("未配置渠道应返回 ErrNotConfigured")
	}
	if !strings.Contains(err.Error(), "未配置") {
		t.Errorf("错误应是「未配置」语义，得到: %v", err)
	}
}

// TestRegistryUnknownChannel 确认未知渠道不 panic。
func TestRegistryUnknownChannel(t *testing.T) {
	reg := NewRegistry()
	res, err := reg.Send(t.Context(), Channel("nope"), Message{Title: "x"})
	if err != nil {
		t.Errorf("未知渠道不应返回 error: %v", err)
	}
	if res.Detail == "" {
		t.Error("未知渠道应给出原因")
	}
}

// TestConfigSourceErrorIsRetryable 确认配置读取失败按可重试处理。
func TestConfigSourceErrorIsRetryable(t *testing.T) {
	src := &fakeSource{err: io.ErrUnexpectedEOF}
	sink := NewWebhookSink(ChannelDingTalk, src)
	res, err := sink.Send(t.Context(), Message{Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Retryable {
		t.Error("读配置失败通常是数据库瞬时问题，应可重试")
	}
}

// TestSignDingTalkURL 确认加签产出 timestamp 与 sign 参数。
func TestSignDingTalkURL(t *testing.T) {
	raw := "https://oapi.dingtalk.com/robot/send?access_token=abc"
	signed, err := signDingTalkURL(raw, "SECxyz")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(signed, "timestamp=") || !strings.Contains(signed, "sign=") {
		t.Fatalf("加签后应含 timestamp 与 sign: %s", signed)
	}
	// 原有的 access_token 不能丢。
	if !strings.Contains(signed, "access_token=abc") {
		t.Error("加签覆盖了原有的 access_token")
	}

	// secret 为空时不加签（该机器人用的是关键词或 IP 白名单方式）。
	plain, err := signDingTalkURL(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if plain != raw {
		t.Error("secret 为空时不应改变地址")
	}
}

// TestGenericBodyWrapKey 确认自定义包装生效。
func TestGenericBodyWrapKey(t *testing.T) {
	b, err := genericBody(Message{Title: "t", Body: "b"},
		map[string]string{"wrapKey": "text"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["text"]; !ok {
		t.Fatalf("应包装在 text 字段下: %s", b)
	}
}

// TestTestMessageExplicit 确认测试通知的内容写明是测试。
func TestTestMessageExplicit(t *testing.T) {
	msg := testMessage(ChannelDingTalk)
	if !strings.Contains(msg.Title, "测试") || !strings.Contains(msg.Body, "测试") {
		t.Errorf("测试通知必须自报身份（可能发到几十人的群里）: %+v", msg)
	}
}
