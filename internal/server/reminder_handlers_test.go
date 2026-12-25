package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/notify"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// 本文件测「提醒能否真的被发出去」这条链路上的行为。
//
// 重点不在字段校验（那在 reminder 包里已有单元测试），而在三件只有
// 接上真实存储与路由才会暴露的事：
//   - 改期后提醒作业是否跟着重排（开发文档 3.3 的同事务要求）；
//   - 完成、取消或删除后待发作业是否被作废；
//   - 提醒与通知接口返回的 JSON 是否带上了界面需要的派生态。
//
// 处理器直接调用而不经 Routes()：那一层套着认证与 CSRF，与本文件
// 要验证的东西无关，走一遍只会让失败信息变成 401 而不是真正的原因。

// newDispatchTestServer 起一个带临时库的 Server。
func newDispatchTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		DataDir:            dir,
		Listen:             "127.0.0.1:0",
		TimeZone:           "Asia/Shanghai",
		MaxUploadBytes:     1 << 20,
		TrashRetentionDays: 30,
		OverdueLimit:       10,
	}
	cfg = cfg.WithDerivedPaths()
	if err := cfg.Prepare(); err != nil {
		t.Fatalf("准备目录: %v", err)
	}
	pools := newTestPools(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(cfg, pools, log, BuildInfo{Version: "test"})
}

// seedTask 造一条项目内的任务，截止日在 daysFromNow 天后。
func seedTask(t *testing.T, s *Server, id string, daysFromNow int) {
	t.Helper()
	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.pools.Write().Exec(`INSERT OR IGNORE INTO projects
		(id, name, is_inbox, sort_order, version, created_at, updated_at)
		VALUES ('p1','测试项目',0,0,1,?,?)`, ts, ts); err != nil {
		t.Fatalf("建项目: %v", err)
	}
	due := time.Now().AddDate(0, 0, daysFromNow).Format("2006-01-02")
	if _, err := s.pools.Write().Exec(`INSERT INTO tasks
		(id, project_id, title, body, status, priority, end_kind,
		 end_date, end_tz, estimate_minutes, version, created_at, updated_at)
		VALUES (?, 'p1', '待提醒的任务', '', 'not_started', 0, 'date',
		 ?, 'Asia/Shanghai', 0, 1, ?, ?)`, id, due, ts, ts); err != nil {
		t.Fatalf("建任务 %s: %v", id, err)
	}
}

// addRule 给任务加一条「截止前 minutes 分钟」的提醒，返回规则编号。
func addRule(t *testing.T, s *Server, taskID string, minutes int) string {
	t.Helper()
	got, err := s.tasks.Get(taskID)
	if err != nil {
		t.Fatalf("读任务: %v", err)
	}
	rule, err := s.reminders.Create(reminder.Input{
		ResourceType:  reminder.ResourceTask,
		ResourceID:    taskID,
		ProjectID:     got.ProjectID,
		TriggerKind:   reminder.TriggerBeforeEnd,
		OffsetMinutes: &minutes,
		AtLocal:       "09:00",
		Channels:      []string{"inapp"},
	}, resourceOfTask(got))
	if err != nil {
		t.Fatalf("建提醒: %v", err)
	}
	return rule.ID
}

// pendingFire 返回该任务当前待发作业的触发时刻，没有则返回空串。
//
// 只认 pending：sent 与 canceled 都不算「还会响」。重开时作业应当从
// canceled 复活成 pending，这里能直接测出它有没有复活成功。
func pendingFire(t *testing.T, s *Server, taskID string) string {
	t.Helper()
	var fire string
	err := s.pools.Read().QueryRow(`SELECT fire_at FROM reminder_jobs
		WHERE resource_type = 'task' AND resource_id = ?
		  AND state = 'pending' LIMIT 1`, taskID).Scan(&fire)
	if err != nil {
		return ""
	}
	return fire
}

// TestReminderResyncsAfterReschedule 是开发文档 3.3 那条硬要求的回归测试。
//
// 任务改期后，队列里旧时刻的作业必须失效、按新排期重算。不做的话现象是
// 「改了截止日，提醒还在旧时间响」；而更糟的一种是：旧作业先发出去、
// 新作业又被去重键挡住，于是新时刻的提醒彻底消失。
func TestReminderResyncsAfterReschedule(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)
	addRule(t, s, "t1", 30)

	before := pendingFire(t, s, "t1")
	if before == "" {
		t.Fatal("建完提醒后应立即有一条待发作业")
	}

	// 走真实的 Update 路径改期（带 version），触发事务内重排。
	cur, err := s.tasks.Get("t1")
	if err != nil {
		t.Fatalf("读任务: %v", err)
	}
	newEnd := plan.Value{
		Kind: plan.KindDate,
		Date: time.Now().AddDate(0, 0, 37).Format("2006-01-02"),
		TZ:   "Asia/Shanghai",
	}
	end := &newEnd
	if _, err := s.tasks.Update(task.UpdateInput{
		ID: "t1", End: &end, Version: cur.Version,
	}); err != nil {
		t.Fatalf("改期: %v", err)
	}

	after := pendingFire(t, s, "t1")
	if after == "" {
		t.Fatal("改期后应有一条新的待发作业")
	}
	if after == before {
		t.Fatalf("改期后触发时刻应变化：改前 %s，改后仍是 %s", before, after)
	}
}

// TestReminderCanceledOnComplete 验证「完成后停止提醒」。
func TestReminderCanceledOnComplete(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)
	addRule(t, s, "t1", 30)
	if pendingFire(t, s, "t1") == "" {
		t.Fatal("建完提醒后应有待发作业")
	}

	if _, err := s.tasks.Complete("t1"); err != nil {
		t.Fatalf("完成任务: %v", err)
	}
	if got := pendingFire(t, s, "t1"); got != "" {
		t.Fatalf("任务完成后待发作业应被作废，实际仍有 %s 的作业", got)
	}
}

// TestReminderRescheduledOnReopen 验证重开后提醒能恢复。
//
// 这条容易被忽略：完成时作业被作废了，重开时若不重排，任务就永远
// 收不到提醒——而用户的操作是「撤销完成」，预期是原样回来。
func TestReminderRescheduledOnReopen(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)
	addRule(t, s, "t1", 30)

	if _, err := s.tasks.Complete("t1"); err != nil {
		t.Fatalf("完成任务: %v", err)
	}
	if pendingFire(t, s, "t1") != "" {
		t.Fatal("完成后不应有待发作业")
	}
	if _, err := s.tasks.Reopen("t1"); err != nil {
		t.Fatalf("重开任务: %v", err)
	}
	if pendingFire(t, s, "t1") == "" {
		t.Fatal("重开后提醒应重新排上，否则这条任务的提醒永久失效")
	}
}

// TestTaskDeleteCancelsSubtaskReminders 验证删除父任务时子任务提醒一起作废。
//
// 只处理顶层任务的话，删掉父任务后子任务仍在一个看不见的层级上，
// 它的提醒却继续响——用户完全找不到这条通知是从哪来的。
func TestTaskDeleteCancelsSubtaskReminders(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)

	ts := time.Now().UTC().Format(time.RFC3339)
	due := time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	if _, err := s.pools.Write().Exec(`INSERT INTO tasks
		(id, project_id, parent_id, title, body, status, priority, end_kind,
		 end_date, end_tz, estimate_minutes, version, created_at, updated_at)
		VALUES ('t2','p1','t1','子任务','','not_started',0,'date',
		 ?, 'Asia/Shanghai', 0, 1, ?, ?)`, due, ts, ts); err != nil {
		t.Fatalf("建子任务: %v", err)
	}
	addRule(t, s, "t1", 30)
	addRule(t, s, "t2", 30)
	if pendingFire(t, s, "t2") == "" {
		t.Fatal("子任务应有待发作业")
	}

	cur, err := s.tasks.Get("t1")
	if err != nil {
		t.Fatalf("读父任务: %v", err)
	}
	if err := s.tasks.Delete("t1", cur.Version); err != nil {
		t.Fatalf("删除父任务: %v", err)
	}
	if got := pendingFire(t, s, "t2"); got != "" {
		t.Fatalf("父任务被删后子任务的待发作业应作废，实际仍有 %s", got)
	}
}

// TestCancelTaskStopsPendingNudge 验证 AC-08 的「取消任务后停止催办」。
//
// 这一条与上面几条不同的地方在于：普通提醒的作废与催办作业的作废
// 走的是两套筛选条件——催办作业的 reminder_id 是 NULL，而改期时的
// 作废逻辑刻意跳过这类行（否则一次改期就把当天还没发的催办清掉）。
// 结果就是「关闭资源」这条路径若沿用作废函数，取消任务之后队列里
// 那条催办仍会在下一轮投递出去，用户取消完任务几分钟后又收到
// 「这个任务已逾期仍未完成」。
func TestCancelTaskStopsPendingNudge(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", -3) // 截止在三天前，已经逾期

	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.pools.Write().Exec(`INSERT INTO reminder_jobs
		(id, reminder_id, resource_type, resource_id, occurrence_key,
		 fire_at, next_attempt_at, channel, dedupe_key, rule_version,
		 state, attempts, payload, updated_at)
		VALUES ('nj1', NULL, 'task', 't1', NULL, ?, ?, 'inapp',
		        'nudge/1/t1', 0, 'pending', 0, '{}', ?)`, ts, ts, ts); err != nil {
		t.Fatalf("造催办作业: %v", err)
	}

	if _, err := s.tasks.Cancel("t1"); err != nil {
		t.Fatalf("取消任务: %v", err)
	}

	var state string
	if err := s.pools.Read().QueryRow(
		`SELECT state FROM reminder_jobs WHERE id = 'nj1'`).Scan(&state); err != nil {
		t.Fatalf("读作业: %v", err)
	}
	if state != "canceled" {
		t.Fatalf("取消任务后催办作业应作废，实际状态 %q", state)
	}
}

// TestRescheduleKeepsPendingNudge 是上一条的反向约束。
//
// 改期时不能把催办一起清掉：任务改了截止日、仍然逾期，当天该催的
// 还是要催。两条测试合起来才把「谁该清、谁不该清」钉住，
// 只写其中一条都可以用「全都清」或「全都不清」错误地满足。
func TestRescheduleKeepsPendingNudge(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)

	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.pools.Write().Exec(`INSERT INTO reminder_jobs
		(id, reminder_id, resource_type, resource_id, occurrence_key,
		 fire_at, next_attempt_at, channel, dedupe_key, rule_version,
		 state, attempts, payload, updated_at)
		VALUES ('nj1', NULL, 'task', 't1', NULL, ?, ?, 'inapp',
		        'nudge/2/t1', 0, 'pending', 0, '{}', ?)`, ts, ts, ts); err != nil {
		t.Fatalf("造催办作业: %v", err)
	}

	cur, err := s.tasks.Get("t1")
	if err != nil {
		t.Fatalf("读任务: %v", err)
	}
	newEnd := plan.Value{
		Kind: plan.KindDate,
		Date: time.Now().AddDate(0, 0, 37).Format("2006-01-02"),
		TZ:   "Asia/Shanghai",
	}
	end := &newEnd
	if _, err := s.tasks.Update(task.UpdateInput{
		ID: "t1", End: &end, Version: cur.Version,
	}); err != nil {
		t.Fatalf("改期: %v", err)
	}

	var state string
	if err := s.pools.Read().QueryRow(
		`SELECT state FROM reminder_jobs WHERE id = 'nj1'`).Scan(&state); err != nil {
		t.Fatalf("读作业: %v", err)
	}
	if state != "pending" {
		t.Fatalf("改期不该作废催办作业，实际状态 %q", state)
	}
}

// TestReminderListReportsSkipReason 验证「有规则但不会响」能被界面看见。
//
// 任务没排期时规则算不出触发时刻。此时不能只说「没有提醒」——
// 用户设了提醒，却永远不会收到，必须告诉他原因。
func TestReminderListReportsSkipReason(t *testing.T) {
	s := newDispatchTestServer(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.pools.Write().Exec(`INSERT OR IGNORE INTO projects
		(id, name, is_inbox, sort_order, version, created_at, updated_at)
		VALUES ('p1','测试项目',0,0,1,?,?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	// 不设任何排期。
	if _, err := s.pools.Write().Exec(`INSERT INTO tasks
		(id, project_id, title, body, status, priority, estimate_minutes,
		 version, created_at, updated_at)
		VALUES ('t1','p1','没排期的任务','','not_started',0,0,1,?,?)`,
		ts, ts); err != nil {
		t.Fatal(err)
	}
	got, err := s.tasks.Get("t1")
	if err != nil {
		t.Fatal(err)
	}
	minutes := 30
	if _, err := s.reminders.Create(reminder.Input{
		ResourceType: reminder.ResourceTask, ResourceID: "t1", ProjectID: "p1",
		TriggerKind: reminder.TriggerBeforeEnd, OffsetMinutes: &minutes,
		AtLocal: "09:00", Channels: []string{"inapp"},
	}, resourceOfTask(got)); err != nil {
		t.Fatalf("建提醒: %v", err)
	}

	var res struct {
		Items []struct {
			Rule struct {
				ID string `json:"id"`
			} `json:"rule"`
			Fire struct {
				NextFireAt string `json:"nextFireAt"`
				SkipReason string `json:"skipReason"`
			} `json:"fire"`
		} `json:"items"`
	}
	callHandler(t, s, http.MethodGet, "/api/v1/tasks/t1/reminders", "t1", nil, &res)
	if len(res.Items) != 1 {
		t.Fatalf("应返回 1 条规则，实际 %d", len(res.Items))
	}
	if res.Items[0].Fire.SkipReason == "" {
		t.Fatal("没排期时必须给出 skipReason，否则用户无法理解提醒为什么不响")
	}
	if res.Items[0].Fire.NextFireAt != "" {
		t.Fatal("算不出时刻时不应给出 nextFireAt")
	}
}

// TestChannelTestAlwaysReportsReason 验证「成功和失败均会反馈」。
//
// 失败的渠道也必须返回 200 + ok:false + 原因，而不是 4xx。包成
// 4xx 的话前端只能显示「请求失败」，用户看不到「token 无效」这类
// 真正能指导他改配置的信息。
func TestChannelTestAlwaysReportsReason(t *testing.T) {
	s := newDispatchTestServer(t)

	// 本地高位端口：连接被立刻拒绝而不是等到超时，测试不会拖 30 秒。
	cfg, err := s.notify.Channels.Create(notify.ChannelInput{
		Kind:   notify.ChannelWebhook,
		Config: map[string]string{"url": "http://127.0.0.1:1/hook?token=private-test-value"},
	})
	if err != nil {
		t.Fatalf("建渠道: %v", err)
	}

	var res struct {
		OK     bool   `json:"ok"`
		Reason string `json:"reason"`
	}
	callHandler(t, s, http.MethodPost, "/api/v1/channels/test", "",
		map[string]any{"kind": "webhook", "targetId": cfg.ID}, &res)
	if res.OK {
		t.Fatal("连不通的地址不该报告成功")
	}
	if res.Reason == "" {
		t.Fatal("失败必须给出可读原因，否则用户不知道改哪里")
	}
	if strings.Contains(res.Reason, "private-test-value") {
		t.Fatal("失败响应包含 Webhook 令牌")
	}

	// 结论要落到配置上，界面刷新列表就能看到上次测试的结果。
	got, err := s.notify.Channels.Get(cfg.ID)
	if err != nil {
		t.Fatalf("读渠道: %v", err)
	}
	if got.LastTestOK == nil || *got.LastTestOK {
		t.Fatal("失败结论应被记录为 false")
	}
}

// TestPushPublicKeyReportsAvailability 验证密钥不可用时界面能拿到原因。
func TestPushPublicKeyReportsAvailability(t *testing.T) {
	s := newDispatchTestServer(t)
	var res map[string]any
	callHandler(t, s, http.MethodGet, "/api/v1/push/public-key", "", nil, &res)
	if _, ok := res["available"]; !ok {
		t.Fatal("必须报告 available，前端据此决定是否尝试订阅")
	}
	if res["available"] == true && res["publicKey"] == nil {
		t.Fatal("可用时必须给出公钥，否则浏览器无法订阅")
	}
	if _, ok := res["subscriptions"]; !ok {
		t.Fatal("必须给出订阅数：0 台设备时界面要提示「去浏览器里允许通知」")
	}
}

// TestNotificationCenterFlow 覆盖通知中心的读、单条已读与全部已读。
func TestNotificationCenterFlow(t *testing.T) {
	s := newDispatchTestServer(t)

	// 经站内渠道写一条，模拟一次真实投递的结果。
	if _, err := s.notify.Registry.Send(notify.WithJobID(
		t.Context(), "job-1"), notify.ChannelInApp, notify.Message{
		Title: "逾期催办验证", Body: "逾期未完成",
		ResourceType: "task", ResourceID: "t1",
	}); err != nil {
		t.Fatalf("写站内通知: %v", err)
	}

	var list struct {
		Items  []map[string]any `json:"items"`
		Unread int              `json:"unread"`
	}
	callHandler(t, s, http.MethodGet, "/api/v1/notifications", "", nil, &list)
	if len(list.Items) != 1 || list.Unread != 1 {
		t.Fatalf("应有一条未读通知，实际 items=%d unread=%d", len(list.Items), list.Unread)
	}
	id, _ := list.Items[0]["id"].(string)
	if id == "" {
		t.Fatal("通知必须带 id，界面要靠它标已读")
	}

	var marked struct {
		Unread int `json:"unread"`
	}
	callHandler(t, s, http.MethodPost, "/api/v1/notifications/"+id+"/read", id, nil, &marked)
	if marked.Unread != 0 {
		t.Fatalf("标已读后未读数应为 0，实际 %d", marked.Unread)
	}

	var all struct {
		Unread int `json:"unread"`
	}
	callHandler(t, s, http.MethodPost, "/api/v1/notifications/read-all", "", nil, &all)
	if all.Unread != 0 {
		t.Fatalf("全部标已读后未读数应为 0，实际 %d", all.Unread)
	}
}

// TestTaskNudgeToggle 验证催办开关落到库上，并且关闭时清掉待发作业。
func TestTaskNudgeToggle(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)

	var view map[string]any
	callHandler(t, s, http.MethodPatch, "/api/v1/tasks/t1/nudge", "t1",
		map[string]any{"enabled": true, "local": "08:30"}, &view)
	if view["enabled"] != true || view["local"] != "08:30" {
		t.Fatalf("催办设置未生效: %+v", view)
	}
	// 没配项目渠道时应回退站内，而不是空列表——空列表会让用户以为不催。
	eff, _ := view["effectiveChannels"].([]any)
	if len(eff) != 1 || eff[0] != "inapp" {
		t.Fatalf("默认应回退站内通知，实际 %v", view["effectiveChannels"])
	}

	// 造一条待发的催办作业，关掉催办后它必须被作废。
	ts := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.pools.Write().Exec(`INSERT INTO reminder_jobs
		(id, reminder_id, resource_type, resource_id, fire_at, next_attempt_at,
		 channel, dedupe_key, rule_version, state, attempts, updated_at)
		VALUES ('j1', NULL, 'task', 't1', ?, ?, 'inapp', 'nudge-key', 0, 'pending', 0, ?)`,
		ts, ts, ts); err != nil {
		t.Fatalf("造催办作业: %v", err)
	}
	callHandler(t, s, http.MethodPatch, "/api/v1/tasks/t1/nudge", "t1",
		map[string]any{"enabled": false}, nil)

	var state string
	if err := s.pools.Read().QueryRow(
		`SELECT state FROM reminder_jobs WHERE id = 'j1'`).Scan(&state); err != nil {
		t.Fatalf("读作业: %v", err)
	}
	if state != "canceled" {
		t.Fatalf("关闭催办后待发作业应作废，实际 state=%s", state)
	}
}

// TestProjectNudgeChannels 验证项目催办渠道的校验与回显。
func TestProjectNudgeChannels(t *testing.T) {
	s := newDispatchTestServer(t)
	seedTask(t, s, "t1", 30)

	var view map[string]any
	callHandler(t, s, http.MethodPatch, "/api/v1/projects/p1/nudge", "p1",
		map[string]any{"channels": []string{"inapp", "email"}}, &view)
	eff, _ := view["effectiveChannels"].([]any)
	if len(eff) != 2 {
		t.Fatalf("应回显两个渠道，实际 %v", view["effectiveChannels"])
	}

	// 未知渠道必须被拒绝：写进库里只会在催办时被静默忽略，
	// 用户会以为「配了邮件但从来没收到」。
	rec := callHandlerRaw(t, s, http.MethodPatch, "/api/v1/projects/p1/nudge", "p1",
		map[string]any{"channels": []string{"telegram"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知渠道应返回 400，实际 %d：%s", rec.Code, rec.Body.String())
	}
}

// TestWebPushStatusExplainsMissingSubscription 验证 Web Push 的不可用原因
// 说的是「去浏览器里点允许」，而不是笼统的「尚未配置」。
//
// 这条差别看着只是文案，实际决定用户去哪修：说「尚未配置」，他会去翻
// 服务端配置文件——而那里根本没有可改的东西，密钥已经就绪，缺的只是
// 某台设备上的那次授权点击。
func TestWebPushStatusExplainsMissingSubscription(t *testing.T) {
	s := newDispatchTestServer(t)
	if s.notify.VAPID == nil {
		t.Skip("本实例没有可用的 VAPID 密钥，跳过推送状态检查")
	}

	var res struct {
		Statuses []struct {
			Channel    string `json:"channel"`
			Configured bool   `json:"configured"`
			Reason     string `json:"reason"`
		} `json:"statuses"`
	}
	callHandler(t, s, http.MethodGet, "/api/v1/channels", "", nil, &res)

	var found bool
	for _, st := range res.Statuses {
		if st.Channel != "webpush" {
			continue
		}
		found = true
		if st.Configured {
			t.Fatal("没有任何设备订阅时，Web Push 不该报告已就绪")
		}
		if !strings.Contains(st.Reason, "设备订阅") {
			t.Fatalf("不可用原因应指向「没有设备订阅」，实际 %q", st.Reason)
		}
	}
	if !found {
		t.Fatal("渠道状态里没有 webpush：界面会显示不出这一项")
	}
}

// TestNotificationUnreadFilter 验证 unread 筛选与未读数各自独立。
//
// 未读数是全量的、筛选只影响列表。若两者绑在一起，「只看未读」的列表
// 为空时红点也会跟着消失，用户会以为消息丢了。
func TestNotificationUnreadFilter(t *testing.T) {
	s := newDispatchTestServer(t)
	for i, title := range []string{"第一条", "第二条"} {
		if _, err := s.notify.Registry.Send(notify.WithJobID(t.Context(), "job-x"),
			notify.ChannelInApp, notify.Message{
				Title: title, Body: "正文", ResourceType: "task", ResourceID: "t1",
			}); err != nil {
			t.Fatalf("写第 %d 条通知: %v", i, err)
		}
	}

	var all struct {
		Items  []map[string]any `json:"items"`
		Unread int              `json:"unread"`
	}
	callHandler(t, s, http.MethodGet, "/api/v1/notifications", "", nil, &all)
	if len(all.Items) != 2 || all.Unread != 2 {
		t.Fatalf("应有 2 条通知 2 条未读，实际 items=%d unread=%d", len(all.Items), all.Unread)
	}

	id, _ := all.Items[0]["id"].(string)
	callHandler(t, s, http.MethodPost, "/api/v1/notifications/"+id+"/read", id, nil, nil)

	var unreadOnly struct {
		Items  []map[string]any `json:"items"`
		Unread int              `json:"unread"`
	}
	// 查询串由 handler 自己从 r.URL 读，这里直接给出带参数的路径。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications?unread=1", nil)
	rec := httptest.NewRecorder()
	s.handleListNotifications(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("只看未读应返回 200，实际 %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &unreadOnly); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if len(unreadOnly.Items) != 1 {
		t.Fatalf("标掉一条后未读列表应剩 1 条，实际 %d", len(unreadOnly.Items))
	}
	if unreadOnly.Unread != 1 {
		t.Fatalf("未读数应剩 1，实际 %d", unreadOnly.Unread)
	}
}

// TestNudgeViewAlwaysHasChannels 验证催办视图的字段形状恒定。
//
// 前端对 channels 直接 .map / .length。任务取不到时若返回的 map 里
// 少了这几个键，模板会在 undefined 上抛错——而那一刻用户看到的
// 是整个详情面板白掉，不是「催办信息没加载」。
func TestNudgeViewAlwaysHasChannels(t *testing.T) {
	s := newDispatchTestServer(t)
	var view map[string]any
	callHandler(t, s, http.MethodGet, "/api/v1/tasks/does-not-exist/nudge",
		"does-not-exist", nil, &view)

	for _, key := range []string{"enabled", "local", "channels", "effectiveChannels"} {
		if _, ok := view[key]; !ok {
			t.Fatalf("催办视图缺少 %q：%+v", key, view)
		}
	}
	raw, err := json.Marshal(view["channels"])
	if err != nil {
		t.Fatal(err)
	}
	// 必须是 []，不能是 null。JSON null 到前端就是 null，
	// 而 null.map 会直接抛异常。
	if string(raw) != "[]" {
		t.Fatalf("channels 应为空数组而不是 %s", raw)
	}
}

// ---- 辅助 ----

// callHandler 直接调用处理器并解析响应，状态码非 2xx 即失败。
func callHandler(t *testing.T, s *Server, method, path, id string, body, out any) {
	t.Helper()
	rec := callHandlerRaw(t, s, method, path, id, body)
	if rec.Code < 200 || rec.Code >= 300 {
		t.Fatalf("%s %s 期望 2xx，实际 %d：%s", method, path, rec.Code, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("解析 %s %s 的响应: %v\n%s", method, path, err, rec.Body.String())
		}
	}
}

// callHandlerRaw 按路径分派到对应处理器，不经过认证中间件。
//
// 用一张显式的方法表而不是真实 mux：真实 mux 外面套着会话与 CSRF 校验，
// 与本文件要验证的行为无关，失败信息会淹没在 401 里。
func callHandlerRaw(t *testing.T, s *Server, method, path, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("编码请求体: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()

	switch {
	case method == http.MethodGet && path == "/api/v1/notifications":
		s.handleListNotifications(rec, req)
	case method == http.MethodPost && path == "/api/v1/notifications/read-all":
		s.handleMarkAllNotificationsRead(rec, req)
	case method == http.MethodPost && len(path) > len("/api/v1/notifications/"):
		s.handleMarkNotificationRead(rec, req)
	case method == http.MethodGet && path == "/api/v1/channels":
		s.handleListChannels(rec, req)
	case path == "/api/v1/channels/test":
		s.handleTestChannel(rec, req)
	case method == http.MethodGet && path == "/api/v1/push/public-key":
		s.handlePushPublicKey(rec, req)
	case method == http.MethodGet && strings.HasPrefix(path, "/api/v1/tasks/") &&
		strings.HasSuffix(path, "/reminders"):
		s.handleListReminders(rec, req)
	case strings.HasPrefix(path, "/api/v1/tasks/") && strings.HasSuffix(path, "/nudge"):
		if method == http.MethodGet {
			s.handleGetTaskNudge(rec, req)
		} else {
			s.handlePatchTaskNudge(rec, req)
		}
	case strings.HasPrefix(path, "/api/v1/projects/") && strings.HasSuffix(path, "/nudge"):
		s.handlePatchProjectNudge(rec, req)
	default:
		t.Fatalf("测试未登记的处理器: %s %s", method, path)
	}
	return rec
}
