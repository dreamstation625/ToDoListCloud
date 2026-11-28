package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// webhookSink 是钉钉、飞书、通用 Webhook 三者的共同实现。
//
// 三者都是「POST 一个 JSON 到一个地址」，差别只在请求体格式与
// 成功判定的方式。合并成一个实现而不是写三遍：HTTP 层（超时、
// 状态码判定、响应摘要）完全一致，分开写必然出现三处不一致的
// 重试判断。
type webhookSink struct {
	kind   Channel
	source ConfigSource
}

// NewWebhookSink 构造一个 webhook 类渠道。
func NewWebhookSink(kind Channel, source ConfigSource) Sink {
	return &webhookSink{kind: kind, source: source}
}

// httpClient 是所有外部渠道共用的 HTTP 客户端。
//
// 不设 Timeout 字段：超时由 Registry.Send 的 context 统一控制。
// 两处都设会让「到底是哪个超时生效」变成需要读两处代码才能回答的问题，
// 而排查超时故障时这个答案很关键。
var httpClient = &http.Client{
	// 不跟随重定向：webhook 地址被重定向通常意味着配置错了，
	// 跟随会带着凭据（可能含 token）去一个未经确认的地址。
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Channel 返回渠道标识。
func (s *webhookSink) Channel() Channel { return s.kind }

// Configured 表示至少有一份可用配置。
func (s *webhookSink) Configured() bool {
	cfgs, err := s.source.EnabledByKind(s.kind)
	return err == nil && len(cfgs) > 0
}

// Send 发往该类型的全部启用配置。
//
// 全部而不是第一条：「这事要通知到我和同事」是常见需求，只发第一条
// 会让人以为第二份配置没生效，而界面上它明明显示「已启用」。
func (s *webhookSink) Send(ctx context.Context, msg Message) (Result, error) {
	cfgs, err := s.source.EnabledByKind(s.kind)
	if err != nil {
		return Result{Retryable: true,
			Detail: "读取渠道配置失败: " + clip(err.Error(), 200)}, nil
	}
	if len(cfgs) == 0 {
		return Result{Detail: "该渠道没有启用的配置"}, nil
	}

	var okCount int
	var retryable bool
	var firstErr string
	for _, cfg := range cfgs {
		res, err := s.sendOne(ctx, cfg, msg)
		if err != nil {
			// 序列化类内部错误：记下来但继续发下一份。
			retryable = true
			if firstErr == "" {
				firstErr = clip(err.Error(), 200)
			}
			continue
		}
		if res.Detail == "" {
			okCount++
			continue
		}
		if res.Retryable {
			retryable = true
		}
		if firstErr == "" {
			firstErr = res.Detail
		}
	}
	return multiResult(okCount, len(cfgs), retryable, firstErr, "已发送"), nil
}

// Test 向该类型的全部启用配置发一条测试通知。
func (s *webhookSink) Test(ctx context.Context, msg Message) (bool, string) {
	cfgs, err := s.source.EnabledByKind(s.kind)
	if err != nil {
		return false, "读取渠道配置失败: " + err.Error()
	}
	if len(cfgs) == 0 {
		return false, "该渠道没有启用的配置"
	}
	var okCount int
	var reasons []string
	for _, cfg := range cfgs {
		res, err := s.sendOne(ctx, cfg, msg)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		if res.Detail != "" {
			reasons = append(reasons, res.Detail)
			continue
		}
		okCount++
	}
	if okCount > 0 {
		return true, fmt.Sprintf("已发送到 %d/%d 份配置", okCount, len(cfgs))
	}
	return false, "全部配置发送失败: " + strings.Join(reasons, "; ")
}

// sendOne 向一份配置投递。
func (s *webhookSink) sendOne(ctx context.Context, cfg ChannelConfig, msg Message) (Result, error) {
	target := strings.TrimSpace(cfg.Config["url"])
	if target == "" {
		// 缺地址属于配置错，重试无益。
		return Result{Detail: "未配置 webhook 地址"}, nil
	}

	// 钉钉加签必须在每次发送时现场算：签名里含 timestamp，
	// 钉钉只接受 1 小时内的签名。缓存下来会在第二个小时开始全量失败，
	// 而且错误信息是「sign 不匹配」，看不出是时效问题。
	if s.kind == ChannelDingTalk {
		signed, err := signDingTalkURL(target, cfg.Config["secret"])
		if err != nil {
			return Result{Detail: "钉钉加签失败: " + err.Error()}, nil
		}
		target = signed
	}

	var body []byte
	var err error
	switch s.kind {
	case ChannelDingTalk:
		body, err = dingTalkBody(msg)
	case ChannelFeishu:
		body, err = feishuBody(msg)
	default:
		body, err = genericBody(msg, cfg.Config)
	}
	if err != nil {
		// 序列化失败是本地问题，不是对端拒绝。重试也没用。
		return Result{Detail: "构造请求体失败: " + err.Error()}, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		// 地址本身不合法，配置错了，重试无益。
		return Result{Detail: "webhook 地址无效: " + err.Error()}, nil
	}
	req.Header.Set("Content-Type", "application/json")
	// 钉钉与飞书都支持自定义 User-Agent 白名单，给一个可辨识的值。
	req.Header.Set("User-Agent", "ToDoListCloud/1.0 (+notification)")

	resp, err := httpClient.Do(req)
	if err != nil {
		// 网络层失败一律可重试：DNS 抖动、连接被重置、对端临时不可达。
		return Result{Retryable: true, Detail: "请求失败: " + clip(err.Error(), 200)}, nil
	}
	defer func() { _ = resp.Body.Close() }()

	// 只读前 4KB：错误时对端可能返回整页 HTML，全读会把内存和入库都撑坏。
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpFailure(resp.StatusCode, raw), nil
	}

	// 关键：钉钉与飞书**即使 HTTP 200 也可能返回业务错误**。
	//
	// 钉钉用 errcode/errmsg，飞书用 code/msg（旧版）或 StatusCode（新版）。
	// 只看 HTTP 状态码会把「token 无效」当成发送成功，用户以为通知发出去了，
	// 实际一条都没到——这是这类集成最常见的一个假成功。
	if err := checkBusinessError(s.kind, raw); err != nil {
		return *err, nil
	}

	return Result{Response: clip(string(raw), 300)}, nil
}

// checkBusinessError 检查 HTTP 200 响应里的业务错误。
//
// 返回 nil 表示真的成功。返回非 nil 时已经填好了 Retryable。
func checkBusinessError(kind Channel, raw []byte) *Result {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		// 响应不是 JSON。对通用 webhook 来说这很正常（对方可能返回
		// 纯文本 "ok"），对钉钉/飞书来说说明地址指错了地方。
		if kind == ChannelWebhook {
			return nil
		}
		return &Result{
			Detail:   "对端返回的不是 JSON，地址可能不是机器人接口",
			Response: clip(string(raw), 300),
		}
	}

	switch kind {
	case ChannelDingTalk:
		// 钉钉：errcode 为 0 才是成功。
		if v, ok := m["errcode"]; ok {
			code := toInt(v)
			if code != 0 {
				msg := str(m["errmsg"])
				// 130101 等是 token/签名问题，属于配置错，重试无益。
				// 限流类（如 410100）值得重试。
				return &Result{
					Retryable: isDingTalkRetryable(code),
					Detail:    fmt.Sprintf("钉钉返回错误 %d: %s", code, clip(msg, 200)),
					Response:  clip(string(raw), 300),
				}
			}
		}

	case ChannelFeishu:
		// 飞书有两套响应格式，都要认：
		//   旧版：{"code":0,"msg":"success"}
		//   新版：{"StatusCode":0,"StatusMessage":"success"}
		// 只认其中一种会让另一半用户的失败被当成成功。
		if v, ok := m["code"]; ok {
			if code := toInt(v); code != 0 {
				return &Result{
					Retryable: code == 11232, // 频率限制
					Detail:    fmt.Sprintf("飞书返回错误 %d: %s", code, clip(str(m["msg"]), 200)),
					Response:  clip(string(raw), 300),
				}
			}
		}
		if v, ok := m["StatusCode"]; ok {
			if code := toInt(v); code != 0 {
				return &Result{
					Retryable: code == 11232,
					Detail: fmt.Sprintf("飞书返回错误 %d: %s",
						code, clip(str(m["StatusMessage"]), 200)),
					Response: clip(string(raw), 300),
				}
			}
		}
	}
	return nil
}

// isDingTalkRetryable 判断钉钉的业务错误码是否值得重试。
//
// 410100 是「发送太快」，属于限流，退避后能成功；
// 其余（token 无效、关键词不匹配、超出群成员数）都是配置问题。
func isDingTalkRetryable(code int) bool {
	switch code {
	case 410100, 130102:
		return true
	}
	return false
}

// dingTalkBody 构造钉钉机器人的请求体。
func dingTalkBody(msg Message) ([]byte, error) {
	text := msg.Title
	if msg.Body != "" {
		text += "\n" + msg.Body
	}
	if msg.URL != "" {
		text += "\n" + msg.URL
	}
	body := map[string]any{
		"msgtype": "text",
		"text":    map[string]string{"content": text},
	}
	return json.Marshal(body)
}

// signDingTalkURL 给钉钉地址加上 timestamp 与 sign 参数。
//
// 钉钉的「加签」安全设置要求把 timestamp + "\n" + secret 用 HMAC-SHA256
// 算出 sign 附在 URL 上，然后 base64。secret 为空时表示该机器人
// 用的是「自定义关键词」或「IP 白名单」方式，不加签也能发。
func signDingTalkURL(raw, secret string) (string, error) {
	if secret == "" {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	q := u.Query()
	q.Set("timestamp", ts)
	q.Set("sign", sign)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// feishuBody 构造飞书机器人的请求体。
func feishuBody(msg Message) ([]byte, error) {
	text := msg.Title
	if msg.Body != "" {
		text += "\n" + msg.Body
	}
	if msg.URL != "" {
		text += "\n" + msg.URL
	}
	// 用 post 而不是 text：post 支持标题行，通知看起来是「一条消息」
	// 而不是一堆挤在一起的文字。
	body := map[string]any{
		"msg_type": "post",
		"content": map[string]any{
			"post": map[string]any{
				"zh_cn": map[string]any{
					"title": msg.Title,
					"content": [][]map[string]string{
						{{"tag": "text", "text": text}},
					},
				},
			},
		},
	}
	return json.Marshal(body)
}

// genericBody 构造通用 Webhook 的请求体。
//
// 字段名用最常见的约定（title/body/url/resourceType/resourceId），
// 让接收方能直接使用而不必先写一层映射。也允许自定义包装字段名
// （config.wrapKey），应对「我的接口要 {"text": "..."}」这类要求。
func genericBody(msg Message, cfg map[string]string) ([]byte, error) {
	payload := map[string]any{
		"title":        msg.Title,
		"body":         msg.Body,
		"url":          msg.URL,
		"resourceType": msg.ResourceType,
		"resourceId":   msg.ResourceID,
		"text":         strings.TrimSpace(msg.Title + " " + msg.Body),
	}
	// 自定义包装：把整个 payload 塞进某个字段下。
	// 有些接收端（如 Slack incoming webhook）要求 {"text": "..."}，
	// 用这个开关就能对上，而不必为每种格式写一个 Sink。
	if key := cfg["wrapKey"]; key != "" {
		return json.Marshal(map[string]any{key: payload})
	}
	return json.Marshal(payload)
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		i, _ := strconv.Atoi(n)
		return i
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}
