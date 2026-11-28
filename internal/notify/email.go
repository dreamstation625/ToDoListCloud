package notify

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// emailSink 通过部署者配置的 SMTP 服务器发信。
//
// 为什么不用 smtp.SendMail：它只支持「明文 + 可选 STARTTLS」这一种形态，
// 而 465 端口的隐式 TLS（连上就握手，不说 STARTTLS）是最常见的一种配置。
// 用它就会让一批用户配好 465 后永远发不出去，且错误信息是
// "timeout"——完全看不出是加密方式选错了。
type emailSink struct {
	source ConfigSource
}

// NewEmailSink 构造邮件渠道。
func NewEmailSink(source ConfigSource) Sink { return &emailSink{source: source} }

// Channel 返回渠道标识。
func (s *emailSink) Channel() Channel { return ChannelEmail }

// Configured 表示至少有一份配置能被完整解析。
//
// 用「能被解析」而不只是「记录存在」：地址写错属于配置问题，
// 应当在一眼可见的地方体现为未配置，而不是等到半夜发不出去。
func (s *emailSink) Configured() bool {
	cfgs, err := s.source.EnabledByKind(ChannelEmail)
	if err != nil {
		return false
	}
	for _, c := range cfgs {
		if _, err := parseSMTPConfig(c.Config); err == nil {
			return true
		}
	}
	return false
}

// Send 通过全部启用配置发信。
//
// 多份配置的用途是「发给多个收件人组」（例如「我」和「项目组」），
// 因此每份都要发。只要有一份成功就算作业成功。
func (s *emailSink) Send(ctx context.Context, msg Message) (Result, error) {
	cfgs, err := s.source.EnabledByKind(ChannelEmail)
	if err != nil {
		return Result{Retryable: true,
			Detail: "读取邮件配置失败: " + clip(err.Error(), 200)}, nil
	}
	if len(cfgs) == 0 {
		return Result{Detail: "没有启用的邮件配置"}, nil
	}

	var okCount int
	var retryable bool
	var firstErr string
	for _, cfg := range cfgs {
		res, err := s.sendOne(ctx, cfg, msg)
		if err != nil {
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

// Test 向全部启用配置发一封测试信。
func (s *emailSink) Test(ctx context.Context, msg Message) (bool, string) {
	cfgs, err := s.source.EnabledByKind(ChannelEmail)
	if err != nil {
		return false, "读取邮件配置失败: " + err.Error()
	}
	if len(cfgs) == 0 {
		return false, "没有启用的邮件配置"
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

// smtpConfig 是从渠道配置里解析出来的连接参数。
type smtpConfig struct {
	host string
	addr string
	// implicitTLS 表示连上就握手（465 端口）。
	implicitTLS bool
	// startTLS 表示先明文握手、再升级（587 / 25 端口）。
	startTLS bool
	username string
	password string
	from     *mail.Address
	to       []*mail.Address
}

// parseSMTPConfig 解析并校验 SMTP 配置。
//
// 在这里就把地址解析成 mail.Address 而不是等到发送时：地址写错属于
// 配置问题，应当让 Configured() 为 false，界面上一眼能看见「未配置」，
// 而不是等到半夜提醒该发时才发现。
func parseSMTPConfig(c map[string]string) (smtpConfig, error) {
	var sc smtpConfig
	sc.host = strings.TrimSpace(c["host"])
	if sc.host == "" {
		return sc, errors.New("缺少 SMTP 服务器地址")
	}

	port := strings.TrimSpace(c["port"])
	if port == "" {
		port = "587"
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		return sc, fmt.Errorf("SMTP 端口无效: %s", port)
	}
	sc.addr = net.JoinHostPort(sc.host, port)

	// 加密方式。留空时按端口推断：465 是隐式 TLS，其余走 STARTTLS。
	// 让用户必须显式选一次的话，绝大多数人会照抄别人的配置而现在
	// 不知道 465 与 587 的差别，推断比让他们猜更可靠。
	switch strings.ToLower(strings.TrimSpace(c["tls"])) {
	case "ssl", "tls", "implicit":
		sc.implicitTLS = true
	case "starttls":
		sc.startTLS = true
	case "none", "plain":
		// 明确选择明文。仅对「本机或内网中继」有意义，但必须允许：
		// 有些公司的内网中继确实不支持任何 TLS。
	case "":
		if port == "465" {
			sc.implicitTLS = true
		} else {
			sc.startTLS = true
		}
	default:
		return sc, fmt.Errorf("tls 取值应为 ssl、starttls 或 none，得到 %s", c["tls"])
	}

	fromRaw := strings.TrimSpace(c["from"])
	if fromRaw == "" {
		return sc, errors.New("缺少发件人地址")
	}
	from, err := mail.ParseAddress(fromRaw)
	if err != nil {
		return sc, fmt.Errorf("发件人地址无效: %s", fromRaw)
	}
	sc.from = from

	// 收件人支持多个：逗号或分号分隔都认。分号是 Outlook 的习惯，
	// 只认逗号会让从 Outlook 粘过来的地址被当成一个非法地址。
	toRaw := strings.NewReplacer(";", ",", "，", ",").Replace(c["to"])
	for _, part := range strings.Split(toRaw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, err := mail.ParseAddress(part)
		if err != nil {
			return sc, fmt.Errorf("收件人地址无效: %s", part)
		}
		sc.to = append(sc.to, a)
	}
	if len(sc.to) == 0 {
		return sc, errors.New("缺少收件人地址")
	}

	sc.username = c["username"]
	sc.password = c["password"]
	return sc, nil
}

// sendOne 通过一份配置发一封纯文本邮件。
func (s *emailSink) sendOne(ctx context.Context, cfg ChannelConfig, msg Message) (Result, error) {
	sc, err := parseSMTPConfig(cfg.Config)
	if err != nil {
		// 配置问题，重试无益。
		return Result{Detail: err.Error()}, nil
	}

	payload := buildMailPayload(sc, msg)

	// SMTP 不认 context，只能靠连接的 deadline。用 ctx 的截止时间
	// 而不是自己算一个：Registry 已经统一设了 30 秒，这里若再算一遍，
	// 两处数值不一致时排查「到底谁先超时」要多读一个文件。
	deadline := deadlineOf(ctx)
	d := &net.Dialer{Deadline: deadline}
	rawConn, err := d.DialContext(ctx, "tcp", sc.addr)
	if err != nil {
		// 连不上通常是网络或对端故障，值得重试。
		return Result{Retryable: true, Detail: "连接 SMTP 服务器失败: " + clip(err.Error(), 200)}, nil
	}

	tlsCfg := &tls.Config{
		ServerName: sc.host,
		// 1.2 起步：主流邮件服务早已支持，低于它的握手失败
		// 本身就是「对端太旧」的可靠信号。
		MinVersion: tls.VersionTLS12,
	}

	var conn net.Conn = rawConn
	if sc.implicitTLS {
		tc := tls.Client(rawConn, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return Result{Retryable: true,
				Detail: "TLS 握手失败: " + clip(err.Error(), 200)}, nil
		}
		conn = tc
	}
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, sc.host)
	if err != nil {
		_ = conn.Close()
		return smtpFailure(err), nil
	}
	// Close 是幂等的：Quit 成功后再 Close 只是关闭底层连接。
	// 不 defer Quit——Quit 会发 QUIT 指令并等回复，在已经出错的
	// 路径上它自己也会失败，反而盖掉真正的错误。
	defer func() { _ = client.Close() }()

	if !sc.implicitTLS && sc.startTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return Result{Retryable: true,
					Detail: "STARTTLS 失败: " + clip(err.Error(), 200)}, nil
			}
		}
		// 对端不支持 STARTTLS 时继续用明文发。
		// 这不是疏忽：25 端口的内网中继普遍如此，硬拦会让它们完全不可用。
		// 若用户名密码非空，下面的 PlainAuth 会在非加密连接上主动拒绝，
		// 凭据不会以明文出网。
	}

	if sc.username != "" {
		if ok, _ := client.Extension("AUTH"); !ok {
			return Result{
				Detail: "SMTP 服务器不支持认证，但配置里填了用户名",
			}, nil
		}
		// PlainAuth 在非 TLS 连接上会返回 "unencrypted connection"，
		// 除非目标是 localhost。这正是我们要的：宁可发不出去，
		// 也不把密码明文送出去。
		if err := client.Auth(smtp.PlainAuth("", sc.username, sc.password, sc.host)); err != nil {
			return smtpFailure(err), nil
		}
	}

	if err := client.Mail(sc.from.Address); err != nil {
		return smtpFailure(err), nil
	}
	for _, to := range sc.to {
		if err := client.Rcpt(to.Address); err != nil {
			return smtpFailure(err), nil
		}
	}
	w, err := client.Data()
	if err != nil {
		return smtpFailure(err), nil
	}
	if _, err := w.Write(payload); err != nil {
		_ = w.Close()
		return smtpFailure(err), nil
	}
	if err := w.Close(); err != nil {
		return smtpFailure(err), nil
	}

	// Quit 失败不作为投递失败：邮件已经在 DATA 阶段被服务器接收，
	// 此后 QUIT 只是礼貌性收尾。把它当失败会导致「邮件已发出去但
	// 作业被标成失败并重发」，用户收到两封一样的邮件。
	_ = client.Quit()

	return Result{Response: "SMTP 接受投递"}, nil
}

// buildMailPayload 构造 RFC 5322 报文。
func buildMailPayload(sc smtpConfig, msg Message) []byte {
	subject := msg.Title
	body := msg.Body
	if msg.URL != "" {
		if body != "" {
			body += "\r\n\r\n"
		}
		body += msg.URL
	}
	if body == "" {
		body = subject
	}

	toAddrs := make([]string, 0, len(sc.to))
	for _, a := range sc.to {
		toAddrs = append(toAddrs, a.String())
	}

	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", sc.from.String())
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(toAddrs, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", encodeHeader(subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	// 正文必须 base64：很多 SMTP 服务器不支持 8BITMIME，直接放 UTF-8
	// 会让中文在各家客户端里变成乱码，且服务器可能悄悄把第 8 位置零。
	b.WriteString("Content-Transfer-Encoding: base64\r\n")
	b.WriteString("Auto-Submitted: auto-generated\r\n")
	b.WriteString("\r\n")
	b.WriteString(wrapBase64(base64.StdEncoding.EncodeToString([]byte(body)), 76))
	b.WriteString("\r\n")
	return []byte(b.String())
}

// encodeHeader 按需对头部值做 RFC 2047 编码。
//
// 只在含非 ASCII 字符时编码：纯 ASCII 标题编码后在各家客户端里
// 都是一串 =?UTF-8?B?...?=，可读性反而变差。
func encodeHeader(s string) string {
	// 头注入防护：标题来自任务名，用户完全可以输入换行。
	// 不清理就能伪造 From / Bcc 等任意头。
	s = sanitizeHeader(s)
	if s == "" {
		return "(无标题)"
	}
	if isASCII(s) {
		return s
	}
	return mime.BEncoding.Encode("UTF-8", s)
}

// sanitizeHeader 去掉头部值里的换行与制表符。
func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return false
		}
	}
	return true
}

// wrapBase64 把 base64 按固定宽度折行。
//
// 不折行的 base64 违反 RFC 2045 的 76 字符限制，部分老邮件服务器
// 会拒收或者截断。
func wrapBase64(s string, width int) string {
	if width <= 0 || len(s) <= width {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + len(s)/width*2)
	for len(s) > width {
		b.WriteString(s[:width])
		b.WriteString("\r\n")
		s = s[width:]
	}
	b.WriteString(s)
	return b.String()
}

// smtpFailure 把 SMTP 层的错误翻译成 Result。
//
// SMTP 的回复码语义与 HTTP 相反着记才不会混：
//   - 4xx 是「现在不行，稍后再试」——邮箱满、灰度名单、并发限制，重试有意义。
//   - 5xx 是「永远不行」——用户不存在、认证失败、被拉黑，重试只会刷日志。
//
// 这跟 HTTP 恰好相反（HTTP 的 4xx 是永久、5xx 是暂时），
// 所以在 email.go 里绝不能复用 isRetryableStatus。
func smtpFailure(err error) Result {
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		return Result{
			Retryable: tpErr.Code >= 400 && tpErr.Code < 500,
			Detail: fmt.Sprintf("SMTP 返回 %d: %s",
				tpErr.Code, clip(tpErr.Msg, 200)),
		}
	}
	// 不是 SMTP 协议层的错误：连接被重置、读超时、DNS 抖动，
	// 都属于网络问题，值得重试。
	return Result{Retryable: true, Detail: "SMTP 通信失败: " + clip(err.Error(), 200)}
}

// deadlineOf 从 context 取截止时间，取不到时按统一超时兜底。
func deadlineOf(ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Now().Add(Timeout)
}
