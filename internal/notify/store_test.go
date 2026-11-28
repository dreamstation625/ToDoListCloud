package notify_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/notify"
)

// newPools 建一个跑完全部迁移的临时库。
func newPools(t *testing.T) *db.Pools {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	pools, err := db.Open(db.Options{Path: path, ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath: path, SnapshotDir: filepath.Join(dir, "snapshots"), AppVersion: "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}
	return pools
}

// TestInAppSinkWritesNotification 确认站内通知落库。
func TestInAppSinkWritesNotification(t *testing.T) {
	pools := newPools(t)
	store := notify.NewNotificationStore(pools)
	sink := notify.NewInAppSink(pools)

	ctx := notify.WithJobID(context.Background(), "job-1")
	res, err := sink.Send(ctx, notify.Message{
		Title: "提交周报", Body: "今天 18:00 到期",
		ResourceType: "task", ResourceID: "t1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Detail != "" {
		t.Fatalf("站内通知不应失败: %s", res.Detail)
	}

	list, err := store.List(notify.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("应有 1 条通知，得到 %d", len(list))
	}
	n := list[0]
	if n.Title != "提交周报" || n.ResourceID != "t1" {
		t.Errorf("通知内容不对: %+v", n)
	}
	// 作业编号必须存下来：界面要能显示「这条通知是哪次投递发的」。
	if n.JobID != "job-1" {
		t.Errorf("应记录作业编号，得到 %q", n.JobID)
	}
	if n.Channel != "inapp" {
		t.Errorf("应记录渠道，得到 %q", n.Channel)
	}
	if n.Read {
		t.Error("新通知应是未读")
	}
}

// TestNotificationUnreadFirst 确认未读优先于时间倒序。
//
// 通知中心的用途是「看看还有什么没处理」，纯时间倒序会让一条读过
// 五次的老通知压住一条新提醒。
func TestNotificationUnreadFirst(t *testing.T) {
	pools := newPools(t)
	store := notify.NewNotificationStore(pools)
	sink := notify.NewInAppSink(pools)
	ctx := context.Background()

	// 造三条：先读掉中间那条，剩最早与最新未读。
	for _, title := range []string{"最早", "中间", "最新"} {
		if _, err := sink.Send(ctx, notify.Message{Title: title}); err != nil {
			t.Fatal(err)
		}
		// created_at 只到秒，不隔开会让三条的排序不确定。
		time.Sleep(1100 * time.Millisecond)
	}

	all, err := store.List(notify.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("应有 3 条，得到 %d", len(all))
	}
	if _, err := store.MarkRead(all[0].ID); err != nil { // all[0] 是最新
		t.Fatal(err)
	}

	got, err := store.List(notify.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	// 未读两条在前（最早、中间），已读的「最新」被压到末尾。
	if got[len(got)-1].Title != "最新" {
		t.Errorf("已读的应排在最后，实际顺序: %v", titles(got))
	}
	if got[0].Read {
		t.Error("前两条应为未读")
	}
}

func titles(ns []notify.Notification) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, n.Title)
	}
	return out
}

// TestNotificationMarkReadIdempotent 确认重复标已读不报错也不刷新时间。
func TestNotificationMarkReadIdempotent(t *testing.T) {
	pools := newPools(t)
	store := notify.NewNotificationStore(pools)
	sink := notify.NewInAppSink(pools)

	if _, err := sink.Send(context.Background(), notify.Message{Title: "x"}); err != nil {
		t.Fatal(err)
	}
	list, _ := store.List(notify.NotificationFilter{})
	id := list[0].ID

	first, err := store.MarkRead(id)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	second, err := store.MarkRead(id)
	if err != nil {
		t.Fatalf("重复标已读不该报错: %v", err)
	}
	if first.ReadAt != second.ReadAt {
		t.Error("重复标已读不该刷新时间戳（会丢掉「第一次读到」这个信息）")
	}
}

// TestNotificationMarkReadNotFound 确认不存在的通知返回 404。
func TestNotificationMarkReadNotFound(t *testing.T) {
	store := notify.NewNotificationStore(newPools(t))
	_, err := store.MarkRead("nope")
	if err == nil {
		t.Fatal("应报错")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Errorf("应为 not found 语义，得到: %v", err)
	}
}

// TestNotificationUnreadCount 确认未读数准确。
func TestNotificationUnreadCount(t *testing.T) {
	pools := newPools(t)
	store := notify.NewNotificationStore(pools)
	sink := notify.NewInAppSink(pools)

	for i := 0; i < 3; i++ {
		if _, err := sink.Send(context.Background(), notify.Message{Title: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.UnreadCount(); err != nil || n != 3 {
		t.Fatalf("应有 3 条未读，得到 %d (err=%v)", n, err)
	}
	if n, err := store.MarkAllRead(); err != nil || n != 3 {
		t.Fatalf("应标记 3 条，得到 %d (err=%v)", n, err)
	}
	if n, _ := store.UnreadCount(); n != 0 {
		t.Errorf("全部标记后应为 0，得到 %d", n)
	}
}

// TestNotificationListEmptyIsArray 确认空列表是 [] 而不是 null。
//
// 序列化成 null 会让前端从「长度为 0」变成「为 null」两个分支，
// 这是本项目已经踩过的坑，所有列表方法都返回空切片。
func TestNotificationListEmptyIsArray(t *testing.T) {
	store := notify.NewNotificationStore(newPools(t))
	got, err := store.List(notify.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("空结果必须是 []T{}，不能是 nil")
	}
	if len(got) != 0 {
		t.Errorf("应是空列表，得到 %d 条", len(got))
	}
}

// TestNotificationCursorPaging 确认复合游标翻页不重不漏。
func TestNotificationCursorPaging(t *testing.T) {
	pools := newPools(t)
	store := notify.NewNotificationStore(pools)
	sink := notify.NewInAppSink(pools)

	want := []string{}
	for i := 0; i < 3; i++ {
		title := "n" + string(rune('a'+i))
		want = append(want, title)
		if _, err := sink.Send(context.Background(), notify.Message{Title: title}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
	}

	seen := []string{}
	cursor := ""
	for {
		page, err := store.List(notify.NotificationFilter{Limit: 1, BeforeID: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		seen = append(seen, page[0].Title)
		cursor = page[0].ID
		if len(seen) > 10 {
			t.Fatal("翻页没有终止，游标无效")
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("应翻出 %d 条，得到 %d: %v", len(want), len(seen), seen)
	}
	// 时间倒序：最新的在前。
	if seen[0] != "nc" || seen[2] != "na" {
		t.Errorf("翻页顺序不对: %v", seen)
	}
}

// TestChannelValidation 覆盖渠道配置的必填与保留字校验。
func TestChannelValidation(t *testing.T) {
	pools := newPools(t)
	store := notify.NewChannelStore(pools)

	cases := []struct {
		name    string
		in      notify.ChannelInput
		wantErr bool
		reason  string
	}{
		{
			name: "邮件缺 host",
			in: notify.ChannelInput{Kind: notify.ChannelEmail,
				Config: map[string]string{"from": "a@b.c", "to": "d@e.f"}},
			wantErr: true, reason: "host",
		},
		{
			name: "邮件齐备",
			in: notify.ChannelInput{Kind: notify.ChannelEmail,
				Config: map[string]string{"host": "smtp.qq.com", "from": "a@b.c", "to": "d@e.f"}},
		},
		{
			name: "webhook 缺地址",
			in: notify.ChannelInput{Kind: notify.ChannelDingTalk,
				Config: map[string]string{}},
			wantErr: true, reason: "webhook 地址",
		},
		{
			name: "webhook 地址不带协议",
			in: notify.ChannelInput{Kind: notify.ChannelFeishu,
				Config: map[string]string{"url": "oapi.dingtalk.com/x"}},
			wantErr: true, reason: "http",
		},
		{
			name: "保留字",
			in: notify.ChannelInput{Kind: notify.ChannelWebhook,
				Config: map[string]string{"url": "https://x.y/z", "kind": "evil"}},
			wantErr: true, reason: "保留",
		},
		{
			name: "站内不能作为配置创建",
			in: notify.ChannelInput{Kind: notify.ChannelInApp,
				Config: map[string]string{}},
			wantErr: true, reason: "不需要配置",
		},
		{
			name: "未知类型",
			in: notify.ChannelInput{Kind: notify.Channel("carrier-pigeon"),
				Config: map[string]string{}},
			wantErr: true, reason: "不支持",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := store.Create(c.in)
			if c.wantErr {
				if err == nil {
					t.Fatal("应报错")
				}
				if c.reason != "" && !strings.Contains(err.Error(), c.reason) {
					t.Errorf("错误信息应提到 %q，得到: %v", c.reason, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
		})
	}
}

// TestChannelUpdateClearsTestResult 确认改配置后「上次测试成功」被清掉。
//
// 不清的后果：界面显示「测试通过 ✓」但凭据已经换成错的，
// 用户以为通道正常，直到某天提醒真的没送到。
func TestChannelUpdateClearsTestResult(t *testing.T) {
	pools := newPools(t)
	store := notify.NewChannelStore(pools)

	c, err := store.Create(notify.ChannelInput{
		Kind:   notify.ChannelDingTalk,
		Config: map[string]string{"url": "https://oapi.dingtalk.com/robot/send?access_token=a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTest(c.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastTestOK == nil || !*got.LastTestOK {
		t.Fatal("应记录测试成功")
	}

	updated, err := store.Update(c.ID, notify.ChannelInput{
		Kind:   notify.ChannelDingTalk,
		Config: map[string]string{"url": "https://oapi.dingtalk.com/robot/send?access_token=b"},
	}, got.Version)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastTestOK != nil || updated.LastTestedAt != "" {
		t.Error("改了配置后上次测试结论必须清空")
	}
}

// TestChannelVersionConflict 确认版本不符返回冲突。
func TestChannelVersionConflict(t *testing.T) {
	pools := newPools(t)
	store := notify.NewChannelStore(pools)

	c, err := store.Create(notify.ChannelInput{
		Kind:   notify.ChannelWebhook,
		Config: map[string]string{"url": "https://example.com/hook"},
	})
	if err != nil {
		t.Fatal(err)
	}
	in := notify.ChannelInput{
		Kind:   notify.ChannelWebhook,
		Config: map[string]string{"url": "https://example.com/hook2"},
	}
	if _, err := store.Update(c.ID, in, c.Version); err != nil {
		t.Fatal(err)
	}
	// 用旧版本再改一次必须失败。
	if _, err := store.Update(c.ID, in, c.Version); err == nil {
		t.Fatal("旧版本修改应冲突")
	} else if !strings.Contains(err.Error(), "修改") {
		t.Errorf("应为版本冲突语义，得到: %v", err)
	}
}

// TestChannelEnabledByKind 确认只返回同类且启用的配置。
func TestChannelEnabledByKind(t *testing.T) {
	pools := newPools(t)
	store := notify.NewChannelStore(pools)

	on := true
	off := false
	if _, err := store.Create(notify.ChannelInput{
		Kind: notify.ChannelDingTalk, Enabled: &on,
		Config: map[string]string{"url": "https://e.com/a"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(notify.ChannelInput{
		Kind: notify.ChannelDingTalk, Enabled: &off,
		Config: map[string]string{"url": "https://e.com/b"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(notify.ChannelInput{
		Kind: notify.ChannelFeishu, Enabled: &on,
		Config: map[string]string{"url": "https://e.com/c"},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := store.EnabledByKind(notify.ChannelDingTalk)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("应只有 1 条启用中的钉钉配置，得到 %d", len(got))
	}
	if got[0].Config["url"] != "https://e.com/a" {
		t.Errorf("取错了配置: %+v", got[0])
	}
}

// TestChannelListEmptyIsArray 确认空渠道列表不是 null。
func TestChannelListEmptyIsArray(t *testing.T) {
	got, err := notify.NewChannelStore(newPools(t)).List()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("空结果必须是 []T{}")
	}
}

// ---- Web Push 订阅 ----

// TestPushSubscribeUpsert 确认同一 endpoint 重复订阅不报错。
//
// 浏览器重复 subscribe() 会返回同一份订阅，重复插入撞 UNIQUE
// 会让前端报一个用户看不懂的错。
func TestPushSubscribeUpsert(t *testing.T) {
	pools := newPools(t)
	store := notify.NewPushStore(pools)

	endpoint := "https://fcm.googleapis.com/wp/abc"
	first, err := store.Save(endpoint, "BPubKeyValue", "authSecretValue", "Chrome/120")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Save(endpoint, "BPubKeyValue", "authSecretValue", "Chrome/121")
	if err != nil {
		t.Fatalf("重复订阅不该报错: %v", err)
	}
	if first.ID != second.ID {
		t.Error("同一端点应复用同一条记录，否则历史失败计数会丢")
	}
	if second.UserAgent != "Chrome/121" {
		t.Error("应更新 User-Agent")
	}

	list, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("应只有 1 条订阅，得到 %d", len(list))
	}
}

// TestPushSubscribeRejectsBadInput 确认非法订阅被拒绝。
func TestPushSubscribeRejectsBadInput(t *testing.T) {
	store := notify.NewPushStore(newPools(t))
	cases := []struct{ name, endpoint, p256dh, auth string }{
		{"空端点", "", "k", "a"},
		{"端点无协议", "fcm.googleapis.com/wp/1", "k", "a"},
		{"缺公钥", "https://fcm.googleapis.com/wp/1", "", "a"},
		{"缺 auth", "https://fcm.googleapis.com/wp/1", "k", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := store.Save(c.endpoint, c.p256dh, c.auth, ""); err == nil {
				t.Fatal("应拒绝非法订阅")
			}
		})
	}
}

// TestPushGoneSubscriptionRemoved 确认 410 之后订阅被摘掉。
//
// 不摘的后果：每次广播都要为一个已死的端点白等一次超时，
// 拖慢的是整批作业，而且现象是「其它设备的通知也变慢了」。
func TestPushGoneSubscriptionRemoved(t *testing.T) {
	pools := newPools(t)
	store := notify.NewPushStore(pools)

	sub, err := store.Save("https://fcm.googleapis.com/wp/dead", "BPub", "AuthSecret16Byte", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFailed(sub.ID, true); err != nil {
		t.Fatal(err)
	}
	list, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("410 之后该订阅不应再参与广播，仍有 %d 条", len(list))
	}
}

// TestPushRepeatedFailureRemoved 确认连续失败 5 次后摘除。
func TestPushRepeatedFailureRemoved(t *testing.T) {
	pools := newPools(t)
	store := notify.NewPushStore(pools)

	sub, err := store.Save("https://fcm.googleapis.com/wp/flaky", "BPub", "AuthSecret16Byte", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if err := store.MarkFailed(sub.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := store.List()
	if len(list) != 1 {
		t.Fatalf("失败 4 次还不该摘除，得到 %d 条", len(list))
	}
	if err := store.MarkFailed(sub.ID, false); err != nil {
		t.Fatal(err)
	}
	list, _ = store.List()
	if len(list) != 0 {
		t.Error("失败 5 次应摘除，否则每轮都白等一个超时")
	}
}

// TestPushMarkOKResetsFailCount 确认成功一次就清零。
func TestPushMarkOKResetsFailCount(t *testing.T) {
	pools := newPools(t)
	store := notify.NewPushStore(pools)

	sub, err := store.Save("https://fcm.googleapis.com/wp/ok", "BPub", "AuthSecret16Byte", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		_ = store.MarkFailed(sub.ID, false)
	}
	if err := store.MarkOK(sub.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := store.List()
	if len(list) != 1 {
		t.Fatal("成功之后应仍然有效")
	}
	if list[0].FailCount != 0 {
		t.Errorf("成功后失败计数应清零，得到 %d", list[0].FailCount)
	}
	if list[0].LastOKAt == "" {
		t.Error("应记录最后成功时间")
	}
}

// TestPushDeliveryDedupe 确认「同一作业已推过的设备」被记下来。
//
// 这是「三台设备里一台失败要重试」场景的关键：没有这张表，
// 重试会把已经收到的两台再推一遍。
func TestPushDeliveryDedupe(t *testing.T) {
	pools := newPools(t)
	store := notify.NewPushStore(pools)

	sub, err := store.Save("https://fcm.googleapis.com/wp/1", "BPub", "AuthSecret16Byte", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDelivered("job-1", sub.ID); err != nil {
		t.Fatal(err)
	}
	// 重复记录是幂等的。
	if err := store.MarkDelivered("job-1", sub.ID); err != nil {
		t.Fatal(err)
	}

	got, err := store.Delivered("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if !got[sub.ID] {
		t.Error("应记录这台设备已收到 job-1")
	}
	other, _ := store.Delivered("job-2")
	if other[sub.ID] {
		t.Error("不同作业之间不应串")
	}
}

// TestPushDeleteByEndpoint 确认浏览器退订能清掉记录。
func TestPushDeleteByEndpoint(t *testing.T) {
	pools := newPools(t)
	store := notify.NewPushStore(pools)

	endpoint := "https://fcm.googleapis.com/wp/bye"
	if _, err := store.Save(endpoint, "BPub", "AuthSecret16Byte", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteByEndpoint(endpoint); err != nil {
		t.Fatal(err)
	}
	list, _ := store.List()
	if len(list) != 0 {
		t.Error("退订后不应残留订阅")
	}
}

// TestBuildRegistersAllChannels 确认装配后六个渠道都在。
func TestBuildRegistersAllChannels(t *testing.T) {
	pools := newPools(t)
	cfg := notify.Build(notify.Options{
		Pools: pools, ConfigDir: t.TempDir(), Subject: "mailto:a@b.c",
	})
	if cfg.VAPIDErr != nil {
		t.Fatalf("密钥应能生成: %v", cfg.VAPIDErr)
	}
	if cfg.VAPID == nil {
		t.Fatal("应拿到 VAPID")
	}

	statuses := cfg.Registry.Statuses()
	if len(statuses) != 6 {
		t.Fatalf("应有 6 个渠道，得到 %d", len(statuses))
	}
	// 站内永远可用；外部渠道在没有任何配置/订阅时不可用。
	//
	// Web Push 特别要注意：只有密钥、没有任何设备订阅时也算不可用。
	// 否则界面显示「已就绪」，用户会一直等一个永远不会出现的通知，
	// 而实际缺的那一步（在浏览器里点「允许通知」）在服务端看不见。
	for _, st := range statuses {
		if st.Channel == notify.ChannelInApp {
			if !st.Configured {
				t.Error("站内通知必须永远可用（它是断网时唯一的兜底）")
			}
			continue
		}
		if st.Configured {
			t.Errorf("渠道 %s 在没有配置时不应显示可用", st.Channel)
		}
		if st.Reason == "" {
			t.Errorf("渠道 %s 不可用时必须给出原因", st.Channel)
		}
	}
}

// TestBuildSurvivesVAPIDFailure 确认密钥加载失败不阻止服务启动。
//
// 「因为密钥文件权限不对导致整个待办应用打不开」是不可接受的：
// 另外五个渠道仍然可用。
func TestBuildSurvivesVAPIDFailure(t *testing.T) {
	pools := newPools(t)
	// 用一个已存在的普通文件当目录，必然失败。
	f := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := notify.Build(notify.Options{
		Pools: pools, ConfigDir: filepath.Join(f, "sub"), Subject: "mailto:a@b.c",
	})
	if cfg.VAPIDErr == nil {
		t.Skip("此平台的路径语义让该场景不成立")
	}
	if cfg.Registry == nil {
		t.Fatal("密钥失败时注册表仍必须建好")
	}
	if !cfg.Registry.Configured(notify.ChannelInApp) {
		t.Error("站内通知不应受密钥失败影响")
	}
}
