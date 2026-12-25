package server

import (
	"context"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/notify"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
)

// 提醒、通知中心与渠道配置的 HTTP 层。
//
// 三者放在一个文件里，是因为它们在同一条链路上：规则产作业、作业走渠道、
// 渠道的结果落成通知。分开成三个文件后，「一条提醒为什么没发」这个问题
// 要在三个文件之间来回跳。

// ---- 提醒规则 ----

// handleListReminders 列出任务的提醒规则。
//
// 顺带把每条规则「算不算得出触发时刻」一起返回。界面必须能区分
// 「没有规则」与「有规则但不会响」：后者是用户设了提醒却收不到的唯一
// 可解释来源，不告诉他就只能猜。
func (s *Server) handleListReminders(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.tasks.Get(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	rules, err := s.reminders.List(reminder.ResourceTask, id)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  withFireInfo(rules, resourceOfTask(t)),
		"events": []any{},
	})
}

// fireInfo 是一条规则的「会响吗」补充信息。
type fireInfo struct {
	NextFireAt string `json:"nextFireAt,omitempty"`
	// SkipReason 非空表示这条规则算不出时刻，提醒不会响。
	SkipReason string `json:"skipReason,omitempty"`
}

// withFireInfo 给规则附上触发时刻或跳过原因。
//
// 不把这两个字段塞进 reminder.Rule：Rule 是持久化结构的映射，而
// 「下一次什么时候响」是随当前排期与时间变化的派生值，混进去会让
// 「读到的 Rule 与库里的一致」这个不变量失效。
func withFireInfo(rules []reminder.Rule, res reminder.Resource) []map[string]any {
	out := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		item := map[string]any{"rule": rule}
		fire, ok := rule.Compute(res)
		info := fireInfo{}
		switch {
		case !ok:
			info.SkipReason = "规则的触发方式无法识别"
		case fire.Reason != "":
			info.SkipReason = fire.Reason
		case !rule.Enabled:
			info.SkipReason = "规则已停用"
		default:
			info.NextFireAt = fire.At.UTC().Format(time.RFC3339)
		}
		item["fire"] = info
		out = append(out, item)
	}
	return out
}

// reminderInput 是新建与修改规则的请求体。
//
// OffsetMinutes 用指针：0 是合法值（「正好在那一刻提醒」），
// 用值类型无法区分「没传」与「传了 0」。
type reminderInput struct {
	TriggerKind   string   `json:"triggerKind"`
	OffsetMinutes *int     `json:"offsetMinutes"`
	AtLocal       string   `json:"atLocal"`
	Channels      []string `json:"channels"`
	Enabled       *bool    `json:"enabled"`
	Version       *int     `json:"version"`
}

// handleCreateReminder 给任务加一条提醒。
func (s *Server) handleCreateReminder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.tasks.Get(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	var body reminderInput
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	rule, err := s.reminders.Create(reminder.Input{
		ResourceType:  reminder.ResourceTask,
		ResourceID:    id,
		ProjectID:     t.ProjectID,
		TriggerKind:   reminder.TriggerKind(body.TriggerKind),
		OffsetMinutes: body.OffsetMinutes,
		AtLocal:       body.AtLocal,
		Channels:      body.Channels,
		Enabled:       body.Enabled,
	}, resourceOfTask(t))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.reminderView(rule, resourceOfTask(t)))
}

// handlePatchReminder 修改一条提醒规则。
//
// 修改是完整替换语义：渠道、触发方式、提前量都要求给全。理由是这几项
// 互相约束（切到 at_time 时 offsetMinutes 会被清掉），部分更新会让
// 「用户以为保留了旧提前量、实际被清空」这种状态出现。
func (s *Server) handlePatchReminder(w http.ResponseWriter, r *http.Request) {
	ruleID := r.PathValue("id")
	cur, err := s.reminders.Get(ruleID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	var body reminderInput
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	version := cur.Version
	if body.Version != nil {
		version = *body.Version
	}
	if version != cur.Version {
		apierr.Write(w, apierr.New(apierr.VersionConflict,
			"提醒已被修改，请刷新后重试"))
		return
	}

	res, err := s.loadResource(cur.ResourceType, cur.ResourceID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	rule, err := s.reminders.Update(ruleID, reminder.Input{
		ResourceType:  cur.ResourceType,
		ResourceID:    cur.ResourceID,
		ProjectID:     cur.ProjectID,
		TriggerKind:   reminder.TriggerKind(body.TriggerKind),
		OffsetMinutes: body.OffsetMinutes,
		AtLocal:       body.AtLocal,
		Channels:      body.Channels,
		Enabled:       body.Enabled,
	}, version, res)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.reminderView(rule, res))
}

// handleDeleteReminder 删除一条提醒规则。
//
// version 走查询参数，与项目里其它 DELETE 一致（DELETE 通常没有请求体）。
func (s *Server) handleDeleteReminder(w http.ResponseWriter, r *http.Request) {
	version, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 version 查询参数").
			WithFields(map[string]string{"version": "必填，整数"}))
		return
	}
	if err := s.reminders.Delete(r.PathValue("id"), version); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSnoozeReminder 把一条提醒延后到指定时刻。
func (s *Server) handleSnoozeReminder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// Until 为空表示取消延后，立刻恢复正常提醒。
		Until string `json:"until"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	rule, err := s.reminders.Snooze(r.PathValue("id"), body.Until)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	res, err := s.loadResource(rule.ResourceType, rule.ResourceID)
	if err != nil {
		writeJSON(w, http.StatusOK, s.reminderView(rule, reminder.Resource{
			Type: rule.ResourceType, ID: rule.ResourceID,
		}))
		return
	}
	writeJSON(w, http.StatusOK, s.reminderView(rule, res))
}

// handleReminderJobs 返回某任务的提醒发送历史。
//
// 需求要求「外部渠道失败时能查看发送状态和可读原因」。这个接口是那句话
// 的唯一落点。历史错误可能含完整端点地址，不向客户端回传原始响应。
func (s *Server) handleReminderJobs(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "limit 必须是正整数"))
			return
		}
		limit = n
	}
	jobs, err := s.reminders.ListJobs(reminder.ResourceTask, r.PathValue("id"), limit)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	for i := range jobs {
		jobs[i].LastResponse = ""
		if strings.Contains(jobs[i].LastError, "://") {
			jobs[i].LastError = "投递失败，请在设置中重新测试渠道"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

// reminderView 给规则附上触发信息后返回。
func (s *Server) reminderView(rule reminder.Rule, res reminder.Resource) map[string]any {
	fire, ok := rule.Compute(res)
	info := fireInfo{}
	switch {
	case !ok:
		info.SkipReason = "规则的触发方式无法识别"
	case fire.Reason != "":
		info.SkipReason = fire.Reason
	case !rule.Enabled:
		info.SkipReason = "规则已停用"
	default:
		info.NextFireAt = fire.At.UTC().Format(time.RFC3339)
	}
	return map[string]any{"rule": rule, "fire": info}
}

// loadResource 按类型取资源投影，供规则推算触发时刻。
func (s *Server) loadResource(t reminder.ResourceType, id string) (reminder.Resource, error) {
	loader := &reminderResourceLoader{tasks: s.tasks, events: s.events}
	res, ok, err := loader.LoadResource(t, id)
	if err != nil {
		return reminder.Resource{}, err
	}
	if !ok {
		return reminder.Resource{}, apierr.New(apierr.NotFound, "提醒对应的任务或日程不存在")
	}
	return res, nil
}

// ---- 通知中心 ----

// handleListNotifications 返回通知列表。
//
// 顺带带上未读数：界面的红点与列表要一致，分成两次请求会出现「列表空了
// 但红点还在」或者反过来。一次返回，两者永远同源。
func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "limit 必须是正整数"))
			return
		}
		limit = n
	}
	items, err := s.notify.Notifs.List(notify.NotificationFilter{
		UnreadOnly: q.Get("unread") == "1" || q.Get("unread") == "true",
		Limit:      limit,
		BeforeID:   q.Get("cursor"),
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	unread, err := s.notify.Notifs.UnreadCount()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"unread": unread,
	})
}

// handleMarkNotificationRead 把一条通知标为已读。
func (s *Server) handleMarkNotificationRead(w http.ResponseWriter, r *http.Request) {
	n, err := s.notify.Notifs.MarkRead(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	unread, _ := s.notify.Notifs.UnreadCount()
	writeJSON(w, http.StatusOK, map[string]any{"item": n, "unread": unread})
}

// handleMarkAllNotificationsRead 全部标为已读。
func (s *Server) handleMarkAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	n, err := s.notify.Notifs.MarkAllRead()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": n, "unread": 0})
}

// ---- 渠道配置 ----

// 只把可显示的字段交给客户端。旧版测试结果可能含带令牌的 URL。
type channelResponse struct {
	notify.ChannelConfig
	SavedSecrets []string `json:"savedSecrets,omitempty"`
}

func publicChannel(c notify.ChannelConfig) channelResponse {
	cfg := c.Config
	c.Config = make(map[string]string)
	var visible []string
	switch c.Kind {
	case notify.ChannelEmail:
		visible = []string{"host", "port", "tls", "username", "from", "to"}
	case notify.ChannelWebhook:
		visible = []string{"wrapKey"}
	}
	for _, key := range visible {
		if v, ok := cfg[key]; ok {
			c.Config[key] = v
		}
	}
	c.LastTestErr = ""
	if c.LastTestOK != nil && !*c.LastTestOK {
		c.LastTestErr = "上次测试失败，请重新测试查看原因"
	}
	out := channelResponse{ChannelConfig: c}
	for _, key := range []string{"password", "secret", "url"} {
		if cfg[key] != "" {
			out.SavedSecrets = append(out.SavedSecrets, key)
		}
	}
	return out
}

// handleListChannels 返回渠道配置与每个渠道的可用状态。
//
// 两份数据一起返回：界面要显示「邮件已配置 ✓ / 浏览器推送：尚无设备订阅」。
// 只有配置列表的话，用户配好了仍然收不到时看不出差在哪。
func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.notify.Channels.List()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	items := make([]channelResponse, 0, len(list))
	for _, c := range list {
		items = append(items, publicChannel(c))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"items":    items,
		"statuses": s.notifierStatuses(),
	})
}

// channelInput 是新建与修改渠道配置的请求体。
//
// TargetID 只在测试接口上用（`POST /channels/test`），其余字段在
// 「测试某个具体配置」时被忽略。不把 TargetID 拆到单独的请求体里：
// 前端复用同一个表单模型，拆开会让「测哪条配置」这件事多一次
// 状态同步。
type channelInput struct {
	Kind     string            `json:"kind"`
	Name     string            `json:"name"`
	Config   map[string]string `json:"config"`
	Enabled  *bool             `json:"enabled"`
	Version  *int              `json:"version"`
	TargetID string            `json:"targetId"`
}

// handleCreateChannel 新建一条渠道配置。
func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var body channelInput
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	cfg, err := s.notify.Channels.Create(notify.ChannelInput{
		Kind:    notify.Channel(body.Kind),
		Name:    body.Name,
		Config:  body.Config,
		Enabled: body.Enabled,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, publicChannel(cfg))
}

// 同一渠道省略密钥表示保留，显式空串表示清除。不得把旧凭据转交新的目标。
func (body *channelInput) keepSecrets(cur notify.ChannelConfig) error {
	if notify.Channel(body.Kind) != cur.Kind {
		return nil
	}
	if body.Config == nil {
		body.Config = make(map[string]string)
	}
	for _, key := range []string{"password", "url", "secret"} {
		if _, supplied := body.Config[key]; !supplied && cur.Config[key] != "" {
			if key == "password" && cur.Kind == notify.ChannelEmail {
				for _, field := range []string{"host", "port", "username", "tls"} {
					if body.Config[field] != cur.Config[field] {
						return apierr.New(apierr.InvalidArgument, "修改 SMTP 连接或账号时，请重新填写或清除密码")
					}
				}
			}
			if key == "secret" && cur.Kind == notify.ChannelDingTalk && body.Config["url"] != cur.Config["url"] {
				return apierr.New(apierr.InvalidArgument, "更换钉钉地址时，请重新填写或清除加签密钥")
			}
			body.Config[key] = cur.Config[key]
		}
	}
	return nil
}

// handlePatchChannel 修改一条渠道配置。
func (s *Server) handlePatchChannel(w http.ResponseWriter, r *http.Request) {
	var body channelInput
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	id := r.PathValue("id")
	cur, err := s.notify.Channels.Get(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := body.keepSecrets(cur); err != nil {
		apierr.Write(w, err)
		return
	}
	version := cur.Version
	if body.Version != nil {
		version = *body.Version
	}
	cfg, err := s.notify.Channels.Update(id, notify.ChannelInput{
		Kind:    notify.Channel(body.Kind),
		Name:    body.Name,
		Config:  body.Config,
		Enabled: body.Enabled,
	}, version)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, publicChannel(cfg))
}

// handleDeleteChannel 删除渠道配置。
func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	version, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 version 查询参数").
			WithFields(map[string]string{"version": "必填，整数"}))
		return
	}
	if err := s.notify.Channels.Delete(r.PathValue("id"), version); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTestChannel 发一条测试通知。
//
// 需求明确要求「成功和失败均会反馈」，因此这里**永远返回 200**，
// 除非请求本身不合法。把发送失败包成 4xx/5xx 会让前端只能显示
// 「请求失败」，而用户真正需要看到的是渠道返回的那句话
// （「token 无效」「收件人不存在」）。
//
// 测试结果同时写入渠道配置的 last_test_*，界面上不用重新拉一次列表。
func (s *Server) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	var body channelInput
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	ch := notify.Channel(body.Kind)
	if ch == "" {
		ch = notify.Channel(r.PathValue("id"))
	}
	if ch == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供渠道类型").
			WithFields(map[string]string{"kind": "必填"}))
		return
	}

	// 只测一条具体配置时，先确认它存在——否则「测试通过」会让人
	// 以为一条不存在的配置也能用。
	if body.TargetID != "" {
		if _, err := s.notify.Channels.Get(body.TargetID); err != nil {
			apierr.Write(w, err)
			return
		}
	}

	// 测试投递不能让请求一直挂着：渠道实现内部有 30 秒超时，
	// 这里再套一层总闸，防止某个渠道的 Dial 卡在不可达的地址上。
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()

	ok, reason := s.notify.Registry.Test(ctx, ch, body.TargetID)
	if body.TargetID != "" {
		_ = s.notify.Channels.RecordTest(body.TargetID, ok, reason)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      ok,
		"reason":  reason,
		"channel": string(ch),
	})
}

// ---- Web Push ----

// handlePushPublicKey 返回 VAPID 公钥，供浏览器 subscribe() 使用。
//
// 公钥不是秘密（它本来就是发给每个浏览器的），单独一个不需要
// 认证的端点会让 CSRF 与登录态判断变复杂，因此仍走认证。
func (s *Server) handlePushPublicKey(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{
		"available": s.notify.VAPID != nil,
	}
	if s.notify.VAPID != nil {
		body["publicKey"] = s.notify.VAPID.PublicKey
		body["subject"] = s.notify.VAPID.Subject
	}
	if s.notify.VAPIDErr != nil {
		// 把原因交出去，运维据此定位（通常是密钥文件权限）。
		body["reason"] = s.notify.VAPIDErr.Error()
	}
	count, _ := s.notify.Push.Count()
	body["subscriptions"] = count
	writeJSON(w, http.StatusOK, body)
}

// handleSubscribePush 登记一台设备的推送订阅。
func (s *Server) handleSubscribePush(w http.ResponseWriter, r *http.Request) {
	if s.notify.VAPID == nil {
		apierr.Write(w, apierr.New(apierr.ChannelCredentialsMissing,
			"本实例未启用浏览器推送（服务端推送密钥不可用）"))
		return
	}
	var body struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	sub, err := s.notify.Push.Save(body.Endpoint, body.Keys.P256DH,
		body.Keys.Auth, r.UserAgent())
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InvalidArgument, "推送订阅无效", err))
		return
	}
	writeJSON(w, http.StatusCreated, sub)
}

// handleUnsubscribePush 按端点删除订阅。
//
// 浏览器在 unsubscribe() 之后拿不到原来的 id，只能拿到 endpoint，
// 因此这里按端点删。查参数而不是路径参数：endpoint 是一个完整 URL，
// 放进路径要做一次编码，编码方式稍有不一致（+ 与 %2B）就删不掉。
func (s *Server) handleUnsubscribePush(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if strings.TrimSpace(body.Endpoint) == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 endpoint").
			WithFields(map[string]string{"endpoint": "必填"}))
		return
	}
	if err := s.notify.Push.DeleteByEndpoint(body.Endpoint); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleListPushSubscriptions 列出本实例已登记的推送设备。
//
// endpoint 只返回前缀：完整端点本身就能发起推送（配合已泄露的
// 订阅密钥），没必要在界面上原样显示，而界面上只需要认出「哪台设备」。
func (s *Server) handleListPushSubscriptions(w http.ResponseWriter, r *http.Request) {
	subs, err := s.notify.Push.List()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	out := make([]map[string]any, 0, len(subs))
	for _, sub := range subs {
		out = append(out, map[string]any{
			"id":        sub.ID,
			"endpoint":  maskEndpoint(sub.Endpoint),
			"userAgent": sub.UserAgent,
			"createdAt": sub.CreatedAt,
			"lastOkAt":  sub.LastOKAt,
			"failCount": sub.FailCount,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// maskEndpoint 只保留推送端点的主机名，隐藏后面的凭据部分。
func maskEndpoint(endpoint string) string {
	u, err := neturl.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "…"
	}
	return u.Host + "/…"
}

// ---- 催办开关 ----

// handlePatchTaskNudge 打开或关闭任务的逾期催办。
//
// 催办的时刻与开关都在任务上，渠道在项目上。分成两个接口而不是合并：
// 「这个任务要不要催」是任务属性，「催到哪去」是项目策略，
// 合并会让改「要不要催」必须连带传一遍项目渠道。
func (s *Server) handlePatchTaskNudge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool  `json:"enabled"`
		Local   string `json:"local"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	id := r.PathValue("id")
	if _, err := s.tasks.Get(id); err != nil {
		apierr.Write(w, err)
		return
	}
	if body.Local != "" {
		if _, err := time.Parse("15:04", body.Local); err != nil {
			apierr.Write(w, apierr.New(apierr.InvalidArgument,
				"local 应为 HH:MM 形式的本地时刻").
				WithFields(map[string]string{"local": "例如 09:00"}))
			return
		}
	}

	sets := []string{"updated_at = ?"}
	args := []any{nowRFC3339()}
	if body.Enabled != nil {
		v := 0
		if *body.Enabled {
			v = 1
		}
		sets = append(sets, "nudge_enabled = ?")
		args = append(args, v)
	}
	if body.Local != "" {
		sets = append(sets, "nudge_local = ?")
		args = append(args, body.Local)
	}
	if len(sets) == 1 {
		apierr.Write(w, apierr.New(apierr.InvalidArgument,
			"至少要提供 enabled 或 local 中的一项"))
		return
	}
	args = append(args, id)
	if _, err := s.pools.Write().Exec(
		`UPDATE tasks SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "更新催办设置失败", err))
		return
	}

	// 关闭催办时把当天已排的催办作业一起作废。
	//
	// 不作废的话，用户关掉催办的那一刻队列里可能已经有一条 pending，
	// 几秒后它照样会发出去——用户会认为「开关没生效」。
	if body.Enabled != nil && !*body.Enabled {
		if _, err := s.pools.Write().Exec(`UPDATE reminder_jobs
			SET state = 'canceled', updated_at = ?
			WHERE resource_type = 'task' AND resource_id = ?
			  AND reminder_id IS NULL AND state IN ('pending','sending')`,
			nowRFC3339(), id); err != nil {
			apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "作废催办作业失败", err))
			return
		}
	}

	writeJSON(w, http.StatusOK, s.nudgeView(id))
}

// handleGetTaskNudge 读任务的催办设置。
func (s *Server) handleGetTaskNudge(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.nudgeView(r.PathValue("id")))
}

// nudgeView 组装任务的催办视图。
//
// 带上 channels 与 effectiveChannels：前者是项目配置的，后者是实际会用的
// （未配置时回退站内）。界面据此显示「催办将发到：站内通知（默认）」，
// 而不是让用户以为「没配渠道所以不催」。
func (s *Server) nudgeView(taskID string) map[string]any {
	var enabled, local, projectID string
	err := s.pools.Read().QueryRow(`SELECT
			CAST(nudge_enabled AS TEXT), IFNULL(nudge_local,'09:00'),
			IFNULL(project_id,'')
		FROM tasks WHERE id = ?`, taskID).Scan(&enabled, &local, &projectID)
	if err != nil {
		// 任务取不到时也要给完整的响应形状。
		//
		// 只返回 enabled/local 两个字段会让前端在某些分支上读到
		// undefined 的 channels——而「催办发到哪」这句话恰恰是
		// 用户最需要看到的。形状恒定比字段少更省事。
		return map[string]any{
			"taskId":            taskID,
			"enabled":           false,
			"local":             "09:00",
			"projectId":         "",
			"channels":          []string{},
			"effectiveChannels": []string{string(notify.ChannelInApp)},
		}
	}
	channels := s.channelsForProject(projectID)
	effective := channels
	if len(effective) == 0 {
		effective = []string{string(notify.ChannelInApp)}
	}
	if channels == nil {
		// JSON 里要出现 []，不能是 null。前端对它 .length / .map，
		// null 会在那个分支里直接抛错。
		channels = []string{}
	}
	return map[string]any{
		"taskId":            taskID,
		"enabled":           enabled == "1",
		"local":             local,
		"projectId":         projectID,
		"channels":          channels,
		"effectiveChannels": effective,
	}
}

// handlePatchProjectNudge 设置项目的催办渠道。
func (s *Server) handlePatchProjectNudge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Channels []string `json:"channels"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	for _, ch := range body.Channels {
		if !reminder.ValidChannel(ch) {
			apierr.Write(w, apierr.New(apierr.InvalidArgument,
				"不支持的渠道: "+ch).
				WithFields(map[string]string{"channels": "含未知渠道标识"}))
			return
		}
	}
	id := r.PathValue("id")
	res, err := s.pools.Write().Exec(`UPDATE projects SET nudge_channels = ?,
		version = version + 1, updated_at = ? WHERE id = ?`,
		strings.Join(body.Channels, ","), nowRFC3339(), id)
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "更新催办渠道失败", err))
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apierr.Write(w, apierr.New(apierr.ProjectNotFound, "项目不存在"))
		return
	}
	p, err := s.projects.Get(id, false)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projectId":         p.ID,
		"channels":          body.Channels,
		"effectiveChannels": orDefault(body.Channels, string(notify.ChannelInApp)),
	})
}

// orDefault 空列表时给出兜底值，用于说明「实际会发到哪」。
func orDefault(v []string, def string) []string {
	if len(v) > 0 {
		return v
	}
	return []string{def}
}

// ---- 接线 ----
