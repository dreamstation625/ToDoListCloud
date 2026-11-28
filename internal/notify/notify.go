// Package notify 实现通知渠道的投递。
//
// 分三层：
//
//	Sink     —— 一个渠道的投递实现（站内、Web Push、邮件、钉钉、飞书、Webhook）
//	Registry —— 按渠道标识找到对应的 Sink
//	Dispatcher —— 按作业去调 Sink，并负责把结果翻译成「可重试 / 不可重试」
//
// 为什么把「可重试」的判断放在本包而不是调度器：只有渠道自己知道
// 一次失败是网络抖动还是凭据错了。让调度器拿着一个 error 去猜，
// 结果一定是「凭据错了也重试 4 次」这种噪音。
package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Channel 是渠道标识，与 reminder.ValidChannel 的取值一一对应。
type Channel string

const (
	ChannelInApp    Channel = "inapp"
	ChannelWebPush  Channel = "webpush"
	ChannelEmail    Channel = "email"
	ChannelDingTalk Channel = "dingtalk"
	ChannelFeishu   Channel = "feishu"
	ChannelWebhook  Channel = "webhook"
)

// Message 是一条待投递的通知。
//
// 字段刻意很少：渠道之间的交集就这么大。需要更多信息的渠道
// （例如 Web Push 的图标、邮件的 HTML 正文）自己从 Title/Body 派生，
// 不要往这里加只对一个渠道有意义的字段——那会让其他五个实现
// 都携带一堆用不上的数据。
type Message struct {
	Title string
	Body  string
	// ResourceType 与 ResourceID 用于生成跳转链接，也用于
	// 「这条通知是关于哪个任务」的展示。
	ResourceType string
	ResourceID   string
	// URL 是点开通知后的跳转地址。由调用方按 PublicURL 拼好；
	// 为空表示没有可跳转的目标（例如纯文本提醒）。
	URL string
}

// Result 是一次投递的结果。
type Result struct {
	// Retryable 表示这次失败重试有意义。
	//
	// true  —— 网络超时、连接被重置、对端 5xx、限流。
	// false —— 地址格式错、凭据无效、对端 4xx（除 408/429）。
	//
	// 这个区分直接决定作业会不会反复重试，判断错了的后果都很具体：
	// 该重试的判成 false 会丢通知，不该重试的判成 true 会在日志里刷屏。
	Retryable bool
	// Detail 是给人看的简短原因（会进 last_error 字段）。
	Detail string
	// Response 是原始响应摘要（HTTP 状态码 + 前若干字节），
	// 供界面上「能查看发送状态和可读原因」。
	Response string
}

// ErrNotConfigured 表示该渠道没有可用的配置。
//
// 它与投递失败不同：渠道没配是「这台实例没启用它」，不是错误。
// 调度器据此把作业标成 failed 并写一条可读原因，但不报警。
var ErrNotConfigured = errors.New("渠道未配置")

// Sink 是一个渠道的投递实现。
//
// 约定：实现方**不要**自己重试。重试由调度器按退避统一安排，
// 在 Sink 里再套一层重试会让「最多试 4 次」变成 4×N 次，
// 并且日志里的尝试次数与实际不符。
type Sink interface {
	// Channel 返回渠道标识。
	Channel() Channel
	// Configured 表示这个渠道当前是否可用。
	//
	// 站内通知永远可用；外部渠道取决于有没有启用的配置记录。
	Configured() bool
	// Send 投递一条通知。
	Send(ctx context.Context, msg Message) (Result, error)
}

// Timeout 是单次投递的超时。
//
// 30 秒：外部机器人接口正常在几百毫秒内返回，慢到 30 秒基本可以判死。
// 比这更长会让一批作业的发送串行阻塞，拖住整轮调度。
const Timeout = 30 * time.Second

// Registry 是渠道注册表。
type Registry struct {
	sinks map[Channel]Sink
}

// NewRegistry 构造注册表。
func NewRegistry(sinks ...Sink) *Registry {
	r := &Registry{sinks: make(map[Channel]Sink, len(sinks))}
	for _, s := range sinks {
		r.sinks[s.Channel()] = s
	}
	return r
}

// Get 按渠道标识取实现。
func (r *Registry) Get(c Channel) (Sink, bool) {
	s, ok := r.sinks[c]
	return s, ok
}

// Configured 返回某个渠道是否可用。未注册的渠道视为不可用。
func (r *Registry) Configured(c Channel) bool {
	s, ok := r.sinks[c]
	return ok && s.Configured()
}

// Statuses 返回全部渠道的可用状态，供界面显示「哪些渠道能发」。
//
// 返回的顺序固定，不用 map 迭代顺序：界面上的渠道列表来回跳
// 会让人以为配置发生了变化。
func (r *Registry) Statuses() []ChannelStatus {
	order := []Channel{
		ChannelInApp, ChannelWebPush, ChannelEmail,
		ChannelDingTalk, ChannelFeishu, ChannelWebhook,
	}
	out := make([]ChannelStatus, 0, len(order))
	for _, c := range order {
		st := ChannelStatus{Channel: c, Configured: r.Configured(c)}
		sink, registered := r.sinks[c]
		switch {
		case !registered:
			st.Reason = "该渠道未启用"
		case !st.Configured:
			// 不可用的渠道也可能有一句更准确的解释。
			//
			// Web Push 是这里唯一的例子：它的「配置」分散在服务端密钥
			// 与每台浏览器的授权上，只报一句「尚未配置或已停用」会让
			// 用户去翻服务端配置，而真正缺的那一步是「去浏览器里点允许」。
			// 有 detail 就用它当原因，没有才退回通用说法。
			if d, ok := sink.(detailer); ok {
				if msg := d.Detail(); msg != "" {
					st.Reason = msg
					break
				}
			}
			st.Reason = "尚未配置或已停用"
		default:
			// 已就绪时补一句「还需要做什么」。
			//
			// Web Push 是唯一需要这类提示的渠道：它的「配置」不在服务端，
			// 而在每台浏览器的授权上。只显示「已就绪」会让用户以为
			// 通知会自己出现，而实际要做的只是去点一次「允许通知」。
			if d, ok := sink.(detailer); ok {
				st.Detail = d.Detail()
			}
		}
		out = append(out, st)
	}
	return out
}

// ChannelStatus 是一个渠道的可用状态。
type ChannelStatus struct {
	Channel    Channel `json:"channel"`
	Configured bool    `json:"configured"`
	// Reason 为不可用时的可读解释，可用时为空。
	Reason string `json:"reason,omitempty"`
	// Detail 为可用时仍需注意的补充说明（例如「尚无设备订阅」）。
	Detail string `json:"detail,omitempty"`
}

// detailer 是能给出「可用但需要注意」说明的渠道。
type detailer interface {
	Detail() string
}

// Send 投递一条通知，把实现方返回的 error 翻译成 Result。
//
// 约定 Sink 的两种返回方式：
//   - (Result{}, nil)                  成功
//   - (Result{Detail:...}, nil)        失败，失败原因在 Result 里
//   - (Result{}, err)                  失败，err 是内部错误（如序列化失败）
//
// 为什么允许「err 为 nil 但实际失败」：HTTP 4xx 不是 Go 意义上的错误，
// 它是渠道给的一个明确答复。把它包成 error 会让调用方需要拆
// 错误字符串来判断可重试性，那是最不可靠的一种做法。
func (r *Registry) Send(ctx context.Context, c Channel, msg Message) (Result, error) {
	s, ok := r.sinks[c]
	if !ok {
		return Result{Detail: "未知渠道 " + string(c)}, nil
	}
	if !s.Configured() {
		return Result{Detail: "渠道 " + string(c) + " 尚未配置"}, ErrNotConfigured
	}

	// 统一加超时。用 context.WithTimeout 而不是让每个 Sink 自己设：
	// 漏设一个就会出现「某个渠道挂住导致整轮调度卡死」，
	// 而且现象是「其它渠道的提醒也不来了」，极难定位到具体是哪个。
	cctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	res, err := s.Send(cctx, msg)
	if err != nil {
		// 超时要单独判：context 的 DeadlineExceeded 是可重试的，
		// 而其他 context 错误（被上层取消）不是。
		if errors.Is(err, context.DeadlineExceeded) {
			return Result{Retryable: true, Detail: "投递超时"}, nil
		}
		return Result{Retryable: true, Detail: err.Error()}, nil
	}
	if res.Detail != "" && !res.Retryable {
		// 明确失败：Retryable 已经是 false，原样返回。
		return res, nil
	}
	if res.Detail != "" {
		return res, nil
	}
	return Result{}, nil
}

// clip 截断过长的字符串，保留开头用于诊断。
//
// 外部接口出错时可能返回整页 HTML，原样入库会把日志表和界面撑坏。
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	// 去掉换行：多行内容在 last_error 这类单行字段里显示会很乱。
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// isRetryableStatus 判断 HTTP 状态码是否值得重试。
//
// 408（超时）与 429（限流）虽然是 4xx，但它们是 transient 的；
// 其余 4xx 表示请求本身有问题（地址错、凭据错、参数错），重试无益。
// 5xx 一律重试——对端临时故障是最常见的一种失败。
func isRetryableStatus(code int) bool {
	switch {
	case code == 408 || code == 429:
		return true
	case code >= 500:
		return true
	case code >= 400:
		return false
	}
	// 2xx/3xx 不算失败，调用方不应走到这里；保守起见当作可重试。
	return true
}

// httpFailure 把一次 HTTP 失败整理成 Result。
func httpFailure(code int, body []byte) Result {
	return Result{
		Retryable: isRetryableStatus(code),
		Detail:    fmt.Sprintf("对端返回 HTTP %d", code),
		Response:  clip(string(body), 500),
	}
}

// ConfigSource 提供某类渠道的启用配置。
//
// 为什么不把配置直接塞进 Sink：同类渠道可以配多条（两个钉钉群、
// 收发两个邮箱），投递时应当全部发。若 Sink 在构造时固定一份配置，
// 要么只能支持一条，要么每改一次配置就得重建整个注册表。
type ConfigSource interface {
	EnabledByKind(kind Channel) ([]ChannelConfig, error)
}

// multiResult 汇总「同一种渠道发往多份配置」的结果。
//
// 只要有一份成功就算这条作业成功：一个钉钉群地址失效不该让另一个群
// 也收不到。全部失败时，只有全部失败都可重试才判可重试——其中一条
// 是「地址写错了」，重试它永远没用。
func multiResult(okCount, total int, retryable bool, firstErr, okNote string) Result {
	if okCount > 0 {
		note := okNote
		if total > 1 {
			note = fmt.Sprintf("%s（%d/%d 份配置成功）", okNote, okCount, total)
		}
		return Result{Response: note}
	}
	if firstErr == "" {
		firstErr = "没有可用的渠道配置"
	}
	return Result{Retryable: retryable, Detail: firstErr}
}

// testable 是支持「发一条测试通知」的渠道。
//
// 不是所有渠道都需要实现它：站内通知写库即成功，没有「凭据」可测，
// 给它加一个 Test 方法只会让界面多出一个没意义的按钮。
type testable interface {
	Test(ctx context.Context, msg Message) (ok bool, reason string)
}

// Test 向指定渠道发一条测试通知。
//
// 需求要求「成功和失败均会反馈」，因此这里不返回 error 而是返回
// (ok, reason)：失败原因是给用户看的正文，不是程序错误。
//
// cfgID 为空表示测试该类型的全部配置（同类渠道可以配多条）。
func (r *Registry) Test(ctx context.Context, c Channel, cfgID string) (bool, string) {
	s, ok := r.sinks[c]
	if !ok {
		return false, "该渠道未启用"
	}
	if !s.Configured() {
		return false, "该渠道尚未配置，请先填写配置后再测试"
	}

	if t, ok := s.(testable); ok {
		cctx, cancel := context.WithTimeout(ctx, Timeout)
		defer cancel()
		return t.Test(cctx, testMessage(c))
	}

	cctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	res, err := s.Send(cctx, testMessage(c))
	if err != nil {
		return false, err.Error()
	}
	if res.Detail != "" {
		return false, res.Detail
	}
	return true, "测试通知已发送"
}

// testMessage 是测试投递的内容。
//
// 标题与正文都写明「测试」：这个渠道可能是一个几十人的群，而消息
// 在手机通知栏里常常只显示正文，只标标题的话被预览时看不出是测试。
func testMessage(c Channel) Message {
	return Message{
		Title: "ToDoList 测试通知",
		Body:  "这是一条测试通知。如果你看到它，说明「" + channelLabel(c) + "」渠道配置正确。",
	}
}

// channelLabel 返回渠道的中文名，用于界面与测试消息。
func channelLabel(c Channel) string {
	switch c {
	case ChannelInApp:
		return "站内通知"
	case ChannelWebPush:
		return "浏览器推送"
	case ChannelEmail:
		return "邮件"
	case ChannelDingTalk:
		return "钉钉机器人"
	case ChannelFeishu:
		return "飞书机器人"
	case ChannelWebhook:
		return "Webhook"
	}
	return string(c)
}
