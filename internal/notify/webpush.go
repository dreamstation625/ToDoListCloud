package notify

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// ---- VAPID 密钥 ----

// VAPID 是 Web Push 的服务器身份密钥。
//
// 用 VAPID 而不是老的 GCM：2020 年后 Chrome、Firefox、Edge 都只认
// VAPID 的 Authorization 头，旧的 gcm_sender_id 方式已被移除。
// 密钥必须持久化——每次启动重新生成会让所有已有订阅立刻失效，
// 浏览器端收到 403 后不会自动重订，用户只会觉得「推送再也不响了」。
type VAPID struct {
	private *ecdsa.PrivateKey
	// PublicKey 是 base64url（无填充）的未压缩 P-256 公钥，
	// 直接交给浏览器的 applicationServerKey。
	PublicKey string
	Subject   string
}

// vapidFileName 是密钥的落盘文件名。
const vapidFileName = "vapid.json"

// vapidFile 是密钥的磁盘表示。
type vapidFile struct {
	// D 是私钥的 big-endian 字节（base64url）。存 D 而不是 PEM：
	// 这里不需要与其它系统交换密钥，省掉一次 ASN.1 解析。
	D         string `json:"d"`
	PublicKey string `json:"publicKey"`
	Subject   string `json:"subject"`
	CreatedAt string `json:"createdAt"`
}

// LoadOrCreateVAPID 读取或生成 VAPID 密钥对。
//
// subject 是联系地址（mailto: 或 https: URL），推送服务在认为
// 发送方滥用时会用它联系。为空时给一个占位值并明确记下来——
// 苹果的推送服务对 subject 校验较严，空值会被拒。
func LoadOrCreateVAPID(dir, subject string) (*VAPID, error) {
	if strings.TrimSpace(subject) == "" {
		subject = "mailto:admin@localhost"
	}
	path := filepath.Join(dir, vapidFileName)

	if raw, err := os.ReadFile(path); err == nil {
		var f vapidFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("解析 VAPID 密钥文件 %s: %w", path, err)
		}
		key, err := decodeVAPIDPrivate(f.D)
		if err != nil {
			return nil, fmt.Errorf("解析 VAPID 私钥 %s: %w", path, err)
		}
		pub := f.PublicKey
		if pub == "" {
			pub = base64.RawURLEncoding.EncodeToString(elliptic.Marshal(
				key.Curve, key.X, key.Y))
		}
		return &VAPID{private: key, PublicKey: pub, Subject: f.Subject}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取 VAPID 密钥文件: %w", err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成 VAPID 密钥: %w", err)
	}
	v := &VAPID{
		private: key,
		PublicKey: base64.RawURLEncoding.EncodeToString(elliptic.Marshal(
			key.Curve, key.X, key.Y)),
		Subject: subject,
	}
	f := vapidFile{
		D:         base64.RawURLEncoding.EncodeToString(key.D.Bytes()),
		PublicKey: v.PublicKey,
		Subject:   subject,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 VAPID 密钥: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建密钥目录: %w", err)
	}
	// 0600：私钥可以被它签发任意推送，等同于一份长期凭据。
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return nil, fmt.Errorf("写入 VAPID 密钥: %w", err)
	}
	return v, nil
}

// decodeVAPIDPrivate 从 big-endian 字节还原私钥。
func decodeVAPIDPrivate(s string) (*ecdsa.PrivateKey, error) {
	d, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	curve := elliptic.P256()
	key := new(ecdsa.PrivateKey)
	key.PublicKey.Curve = curve
	key.D = new(big.Int).SetBytes(d)
	key.PublicKey.X, key.PublicKey.Y = curve.ScalarBaseMult(d)
	if key.PublicKey.X == nil {
		return nil, errors.New("私钥不在 P-256 曲线上")
	}
	return key, nil
}

// authorization 生成某个推送端点的 Authorization 头。
//
// 每次发送时现算而不是缓存：JWT 的 exp 上限是 24 小时，而缓存一个
// 长寿命 JWT 意味着泄露一次就能被用很久。这里签 12 小时，
// 每次发送重新签的代价只是一次 ECDSA 签名（微秒级）。
func (v *VAPID) authorization(endpoint string) (string, error) {
	aud, err := originOf(endpoint)
	if err != nil {
		return "", err
	}
	header := map[string]string{"typ": "JWT", "alg": "ES256"}
	claims := map[string]any{
		"aud": aud,
		"exp": time.Now().Add(12 * time.Hour).Unix(),
		"sub": v.Subject,
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." +
		base64.RawURLEncoding.EncodeToString(cb)

	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, v.private, digest[:])
	if err != nil {
		return "", fmt.Errorf("签名 VAPID JWT: %w", err)
	}
	// JWS 要求 r 与 s 各固定 32 字节（P-256），不能是变长的 big.Int 编码。
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])

	return fmt.Sprintf("vapid t=%s.%s, k=%s",
		signingInput, base64.RawURLEncoding.EncodeToString(sig), v.PublicKey), nil
}

// originOf 取端点的 scheme://host，作为 JWT 的 aud。
//
// 必须是 origin 而不是完整 URL：推送服务校验 aud 时按 origin 比对，
// 带上路径会被判为 "BadJwtToken"，而错误信息不会告诉你是 aud 写错了。
func originOf(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("推送端点无效: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("推送端点缺少协议或主机: %s", endpoint)
	}
	return u.Scheme + "://" + u.Host, nil
}

// ---- RFC 8291 载荷加密 ----

// recordSize 是 aes128gcm 的单条记录上限。
//
// 4096 是规范推荐值。我们的载荷远小于它，因此永远只有一条记录，
// 不必实现分片。
const recordSize = 4096

// maxPayload 是明文的实际上限。
//
// 减去：16 字节认证标签、1 字节填充分隔符、86 字节头部（16 salt +
// 4 rs + 1 idlen + 65 keyid）。超了就对端拒收，因此在本地先拦，
// 报错信息比推送服务的 413 可读得多。
const maxPayload = recordSize - 16 - 1 - 86

// encryptPayload 按 RFC 8291 加密一条推送内容。
//
// p256dh 与 auth 来自浏览器 PushSubscription.toJSON().keys。
// 手工实现而不是引库的原因：算法本身只有二十行，而引一个
// webpush 库会连带引一整套 HTTP 栈——和本包已有的 Registry
// 超时/重试语义打架。
func encryptPayload(plaintext []byte, p256dhB64, authB64 string) ([]byte, error) {
	if len(plaintext) > maxPayload {
		return nil, fmt.Errorf("推送内容过长（%d 字节，上限 %d）", len(plaintext), maxPayload)
	}

	uaPubRaw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p256dhB64, "="))
	if err != nil {
		return nil, fmt.Errorf("订阅的公钥不是合法的 base64url: %w", err)
	}
	authSecret, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(authB64, "="))
	if err != nil {
		return nil, fmt.Errorf("订阅的 auth 不是合法的 base64url: %w", err)
	}
	if len(authSecret) != 16 {
		return nil, fmt.Errorf("订阅的 auth 应为 16 字节，得到 %d", len(authSecret))
	}

	curve := ecdh.P256()
	uaPub, err := curve.NewPublicKey(uaPubRaw)
	if err != nil {
		return nil, fmt.Errorf("订阅的公钥不在 P-256 曲线上: %w", err)
	}
	eph, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	asPubRaw := eph.PublicKey().Bytes() // 未压缩，65 字节

	ecdhSecret, err := eph.ECDH(uaPub)
	if err != nil {
		return nil, fmt.Errorf("ECDH 计算失败: %w", err)
	}

	// RFC 8291 §3.4：先把 ECDH 结果按 auth secret 做一次 HKDF，
	// 得到的 IKM 才是 RFC 8188 的输入。跳过这一步会让对端解不出来，
	// 而推送服务只回 400，不告诉你是哪一步错了。
	keyInfo := append([]byte("WebPush: info\x00"), uaPubRaw...)
	keyInfo = append(keyInfo, asPubRaw...)
	ikm, err := hkdf.Key(sha256.New, ecdhSecret, authSecret, string(keyInfo), 32)
	if err != nil {
		return nil, fmt.Errorf("派生 IKM: %w", err)
	}

	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, fmt.Errorf("派生 CEK: %w", err)
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, fmt.Errorf("派生 nonce: %w", err)
	}

	// 填充分隔符 0x02 表示「这是最后一条记录」。漏掉它，浏览器会认为
	// 后面还有记录，一直等下去而不显示通知。
	body := append(append([]byte{}, plaintext...), 0x02)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nil, nonce, body, nil)

	// 头部：salt(16) | rs(4) | idlen(1) | keyid(asPub 65)
	out := make([]byte, 0, 16+4+1+len(asPubRaw)+len(ciphertext))
	out = append(out, salt...)
	var rs [4]byte
	binary.BigEndian.PutUint32(rs[:], recordSize)
	out = append(out, rs[:]...)
	out = append(out, byte(len(asPubRaw)))
	out = append(out, asPubRaw...)
	out = append(out, ciphertext...)
	return out, nil
}

// ---- 订阅存储 ----

// PushSubscription 是一台设备的推送订阅。
type PushSubscription struct {
	ID        string `json:"id"`
	Endpoint  string `json:"endpoint"`
	P256DH    string `json:"p256dh"`
	Auth      string `json:"auth"`
	UserAgent string `json:"userAgent,omitempty"`
	CreatedAt string `json:"createdAt"`
	LastOKAt  string `json:"lastOkAt,omitempty"`
	FailCount int    `json:"failCount"`
}

// PushStore 读写推送订阅。
type PushStore struct{ pools Pools }

// NewPushStore 构造订阅存储。
func NewPushStore(pools Pools) *PushStore { return &PushStore{pools: pools} }

// Save 登记一台设备的订阅。
//
// 按 endpoint 做 upsert：浏览器在同一个 endpoint 上重复 subscribe()
// 会返回同一份订阅，重复插入会撞 UNIQUE 并让前端报一个没意义的错。
// 复用已有行而不是重新插入，也保住了它的失败计数历史。
func (s *PushStore) Save(endpoint, p256dh, auth, userAgent string) (PushSubscription, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return PushSubscription{}, errors.New("缺少推送端点")
	}
	if _, err := originOf(endpoint); err != nil {
		return PushSubscription{}, err
	}
	if strings.TrimSpace(p256dh) == "" || strings.TrimSpace(auth) == "" {
		return PushSubscription{}, errors.New("订阅缺少 p256dh 或 auth 密钥")
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	// failed_at 置空等于「重新激活」：用户重装了浏览器又点了一次允许，
	// 这台设备就该重新可用，不该因为历史失败被永久跳过。
	if _, err := s.pools.Write().Exec(`INSERT INTO push_subscriptions
		(id, endpoint, p256dh, auth, user_agent, created_at, failed_at, fail_count)
		VALUES (?,?,?,?,?,?,NULL,0)
		ON CONFLICT(endpoint) DO UPDATE SET
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			user_agent = excluded.user_agent,
			failed_at = NULL`,
		idgen.New(), endpoint, p256dh, auth, nullIfEmpty(userAgent), ts); err != nil {
		return PushSubscription{}, fmt.Errorf("保存推送订阅: %w", err)
	}

	var sub PushSubscription
	err := s.pools.Read().QueryRow(`SELECT id, endpoint, p256dh, auth,
			IFNULL(user_agent,''), created_at, IFNULL(last_ok_at,''), fail_count
		FROM push_subscriptions WHERE endpoint = ?`, endpoint).
		Scan(&sub.ID, &sub.Endpoint, &sub.P256DH, &sub.Auth,
			&sub.UserAgent, &sub.CreatedAt, &sub.LastOKAt, &sub.FailCount)
	if err != nil {
		return PushSubscription{}, fmt.Errorf("读取推送订阅: %w", err)
	}
	return sub, nil
}

// Count 返回可用订阅数，供界面与 Configured 判断。
func (s *PushStore) Count() (int, error) {
	var n int
	err := s.pools.Read().QueryRow(
		`SELECT COUNT(*) FROM push_subscriptions WHERE failed_at IS NULL`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计推送订阅: %w", err)
	}
	return n, nil
}

// List 列出可用的订阅。
//
// 过滤 failed_at：410/404 之后被摘除的订阅不该再参与广播。
func (s *PushStore) List() ([]PushSubscription, error) {
	rows, err := s.pools.Read().Query(`SELECT id, endpoint, p256dh, auth,
			IFNULL(user_agent,''), created_at, IFNULL(last_ok_at,''), fail_count
		FROM push_subscriptions WHERE failed_at IS NULL
		ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("查询推送订阅: %w", err)
	}
	defer rows.Close()

	out := []PushSubscription{}
	for rows.Next() {
		var sub PushSubscription
		if err := rows.Scan(&sub.ID, &sub.Endpoint, &sub.P256DH, &sub.Auth,
			&sub.UserAgent, &sub.CreatedAt, &sub.LastOKAt, &sub.FailCount); err != nil {
			return nil, fmt.Errorf("读取推送订阅: %w", err)
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// Delete 删除一条订阅（用户主动退订）。
func (s *PushStore) Delete(id string) error {
	res, err := s.pools.Write().Exec(`DELETE FROM push_subscriptions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除推送订阅: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apierr.New(apierr.NotFound, "推送订阅不存在")
	}
	return nil
}

// DeleteByEndpoint 按端点删除，供浏览器退订时使用。
func (s *PushStore) DeleteByEndpoint(endpoint string) error {
	_, err := s.pools.Write().Exec(
		`DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	if err != nil {
		return fmt.Errorf("删除推送订阅: %w", err)
	}
	return nil
}

// MarkOK 记录一次成功投递。
func (s *PushStore) MarkOK(id string) error {
	_, err := s.pools.Write().Exec(`UPDATE push_subscriptions
		SET last_ok_at = ?, fail_count = 0, failed_at = NULL WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("记录推送成功: %w", err)
	}
	return nil
}

// MarkFailed 记录一次失败。
//
// gone=true 表示推送服务明确答复「这个订阅不存在了」（404/410），
// 此时直接标记失效，不再参与后续广播。
//
// 连续失败 5 次也摘除：网络抖动不会连续五次，连续五次多半是设备
// 已经卸载而推送服务仍保留着端点，继续发只是每轮都白等一个超时。
func (s *PushStore) MarkFailed(id string, gone bool) error {
	ts := time.Now().UTC().Format(time.RFC3339)
	// 一条语句同时处理两种摘除条件。分成两条判断会让「先读 fail_count
	// 再写回」出现并发缝隙：两台调度器同时读到 4，各自写回 5，实际是 6。
	_, err := s.pools.Write().Exec(`UPDATE push_subscriptions
		SET failed_at = CASE
		        WHEN ? = 1 THEN ?
		        WHEN fail_count + 1 >= 5 THEN ?
		        ELSE failed_at
		    END,
		    fail_count = fail_count + 1
		WHERE id = ?`, boolToInt(gone), ts, ts, id)
	if err != nil {
		return fmt.Errorf("记录推送失败: %w", err)
	}
	return nil
}

// MarkDelivered 记录「这条作业已经推给这台设备」。
func (s *PushStore) MarkDelivered(jobID, subID string) error {
	if jobID == "" {
		return nil
	}
	_, err := s.pools.Write().Exec(`INSERT OR IGNORE INTO push_deliveries
		(job_id, subscription_id, sent_at) VALUES (?,?,?)`,
		jobID, subID, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("记录推送投递: %w", err)
	}
	return nil
}

// Delivered 返回这条作业已经成功推送过的设备集合。
func (s *PushStore) Delivered(jobID string) (map[string]bool, error) {
	out := map[string]bool{}
	if jobID == "" {
		return out, nil
	}
	rows, err := s.pools.Read().Query(
		`SELECT subscription_id FROM push_deliveries WHERE job_id = ?`, jobID)
	if err != nil {
		return nil, fmt.Errorf("查询推送投递记录: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ---- 渠道实现 ----

// pushSink 通过 Web Push 把通知推到已订阅的浏览器。
type pushSink struct {
	vapid *VAPID
	subs  *PushStore
}

// NewPushSink 构造 Web Push 渠道。vapid 为 nil 表示密钥不可用。
func NewPushSink(vapid *VAPID, subs *PushStore) Sink {
	return &pushSink{vapid: vapid, subs: subs}
}

// Channel 返回渠道标识。
func (s *pushSink) Channel() Channel { return ChannelWebPush }

// Configured 要求密钥就绪，且至少有一台设备订阅过。
//
// 为什么要求有订阅：只有密钥没有设备时，这个渠道发出去必然失败。
// 把它显示成「已就绪」会让用户以为通知会自己出现，而实际要做的
// 只是在浏览器里点一次「允许通知」——那一步在服务端看不见。
func (s *pushSink) Configured() bool {
	if s.vapid == nil || s.subs == nil {
		return false
	}
	n, err := s.subs.Count()
	if err != nil {
		return false
	}
	return n > 0
}

// Detail 说明当前已有几台设备订阅。
func (s *pushSink) Detail() string {
	if s.vapid == nil || s.subs == nil {
		return ""
	}
	n, err := s.subs.Count()
	if err != nil || n == 0 {
		return "尚无设备订阅：请用支持推送的浏览器打开本页并允许通知"
	}
	return fmt.Sprintf("已订阅 %d 台设备", n)
}

// Send 向所有未收到过这条作业的设备推送。
func (s *pushSink) Send(ctx context.Context, msg Message) (Result, error) {
	if s.vapid == nil {
		return Result{Detail: "推送密钥不可用"}, nil
	}
	subs, err := s.subs.List()
	if err != nil {
		return Result{Retryable: true, Detail: "读取推送订阅失败: " + clip(err.Error(), 200)}, nil
	}
	if len(subs) == 0 {
		// 明确写出原因。这条作业会进 failed 终态并在界面显示，
		// 用户因此知道「不是没设提醒，是这台实例没有设备订阅」。
		return Result{Detail: "没有已订阅的浏览器设备"}, nil
	}

	// jobID 来自调度器。为空时（例如界面上的即时测试）不做去重，
	// 每台设备都会收到——那条路径本来就只发一次。
	jobID, _ := ctx.Value(ctxKeyJobID{}).(string)
	already := map[string]bool{}
	if jobID != "" {
		already, err = s.subs.Delivered(jobID)
		if err != nil {
			// 查不到投递记录时保守地继续发：宁可重复一次，
			// 也不要因为一次读库失败而静默全部漏发。
			already = map[string]bool{}
		}
	}

	plain, err := json.Marshal(map[string]any{
		"title":        msg.Title,
		"body":         msg.Body,
		"url":          msg.URL,
		"resourceType": msg.ResourceType,
		"resourceId":   msg.ResourceID,
	})
	if err != nil {
		return Result{Detail: "构造推送内容失败: " + err.Error()}, nil
	}

	var okCount, skipped int
	var retryable bool
	var firstErr string

	for _, sub := range subs {
		if already[sub.ID] {
			skipped++
			continue
		}
		if ctx.Err() != nil {
			// 上层超时。已经发出去的不回滚，剩下的留待重试。
			retryable = true
			if firstErr == "" {
				firstErr = "投递超时"
			}
			break
		}

		res := s.sendOne(ctx, sub, plain)
		switch {
		case res.ok:
			okCount++
			_ = s.subs.MarkOK(sub.ID)
			_ = s.subs.MarkDelivered(jobID, sub.ID)
		default:
			if res.retryable {
				retryable = true
			}
			if firstErr == "" {
				firstErr = res.detail
			}
			_ = s.subs.MarkFailed(sub.ID, res.gone)
		}
	}

	switch {
	case okCount > 0:
		return Result{Response: fmt.Sprintf("已推送 %d 台设备", okCount)}, nil
	case skipped == len(subs):
		// 全部设备都收到过了。这是重试路径上的正常结果。
		return Result{Response: "全部设备此前已收到"}, nil
	default:
		return Result{Retryable: retryable, Detail: firstErr}, nil
	}
}

// pushOutcome 是单台设备的投递结果。
type pushOutcome struct {
	ok        bool
	retryable bool
	gone      bool
	detail    string
}

// sendOne 向一台设备推送。
func (s *pushSink) sendOne(ctx context.Context, sub PushSubscription, plain []byte) pushOutcome {
	body, err := encryptPayload(plain, sub.P256DH, sub.Auth)
	if err != nil {
		// 密钥坏了，这条订阅永远发不成功。按失效处理，摘掉。
		return pushOutcome{gone: true, detail: "订阅密钥无效: " + clip(err.Error(), 150)}
	}

	auth, err := s.vapid.authorization(sub.Endpoint)
	if err != nil {
		return pushOutcome{gone: true, detail: "端点无效: " + clip(err.Error(), 150)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return pushOutcome{gone: true, detail: "请求构造失败: " + clip(err.Error(), 150)}
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	// 消息等级。high 表示「立刻送达」，用于提醒这种有时效的通知；
	// 默认的 normal 在设备省电模式下可能延后数小时。
	req.Header.Set("Urgency", "high")

	resp, err := httpClient.Do(req)
	if err != nil {
		return pushOutcome{retryable: true, detail: "推送请求失败: " + clip(err.Error(), 150)}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return pushOutcome{ok: true}
	}

	// 404 与 410：浏览器已经作废了这条订阅（清缓存、卸载、换设备）。
	// 必须摘掉，否则每次广播都白等一次——而且这类端点的请求往往
	// 直接超时，拖慢的是一整批作业。
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return pushOutcome{gone: true,
			detail: fmt.Sprintf("推送服务表示订阅已失效（HTTP %d）", resp.StatusCode)}
	}

	// 401/403：VAPID 签名被拒。多数是 aud 与端点不匹配或密钥换了，
	// 重试无益，且原因应当完整保留——这是最难自查的一类失败。
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return pushOutcome{
			detail: fmt.Sprintf("推送服务拒绝了凭据（HTTP %d）: %s",
				resp.StatusCode, clip(string(raw), 200)),
		}
	}

	return pushOutcome{
		retryable: isRetryableStatus(resp.StatusCode),
		detail:    fmt.Sprintf("推送服务返回 HTTP %d", resp.StatusCode),
	}
}

// Test 发一条测试通知给所有订阅设备，供配置页的「发送测试」使用。
//
// 与 Send 的差别：不走作业、不记录投递、要求至少一台成功。
// 配置页需要的是「现在到底通不通」，因此把每台设备的结果都返回，
// 让人能看出是「全都失败」还是「部分设备失效」。
func (s *pushSink) Test(ctx context.Context, msg Message) (bool, string) {
	if s.vapid == nil {
		return false, "推送密钥不可用"
	}
	subs, err := s.subs.List()
	if err != nil {
		return false, "读取推送订阅失败: " + err.Error()
	}
	if len(subs) == 0 {
		return false, "没有已订阅的浏览器设备，请先在浏览器里允许通知"
	}
	plain, _ := json.Marshal(map[string]any{
		"title": msg.Title, "body": msg.Body, "url": msg.URL,
	})
	var okCount int
	var reasons []string
	for _, sub := range subs {
		out := s.sendOne(ctx, sub, plain)
		if out.ok {
			okCount++
			continue
		}
		reasons = append(reasons, out.detail)
	}
	if okCount > 0 {
		return true, fmt.Sprintf("已推送到 %d/%d 台设备", okCount, len(subs))
	}
	return false, "全部设备推送失败: " + strings.Join(reasons, "; ")
}

// boolToInt 把布尔转成 SQLite 需要的 0/1。
//
// 不直接用 bool 是因为部分驱动会把 bool 绑成 'true'/'false' 字符串，
// 而 CASE WHEN 'true' = 1 恒为假——这个坑在测试里不会暴露，
// 只在真实数据库上静默走错分支。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
