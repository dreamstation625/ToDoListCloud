package server_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/notify"
)

const testSecret = "fixture-only-private-value"

func TestChannelCredentialsWriteOnly(t *testing.T) {
	ls := newLiveServer(t)
	store := notify.NewChannelStore(ls.pools)
	const channels = "/api/v1/channels"
	for _, tc := range []struct {
		kind   string
		config map[string]string
		hidden []string
	}{
		{"email", map[string]string{"host": "smtp.example.invalid", "from": "a@example.invalid", "to": "b@example.invalid", "password": testSecret}, []string{"password"}},
		{"dingtalk", map[string]string{"url": "https://example.invalid/" + testSecret, "secret": testSecret}, []string{"url", "secret"}},
		{"feishu", map[string]string{"url": "https://example.invalid/" + testSecret}, []string{"url"}},
		{"webhook", map[string]string{"url": "https://example.invalid/" + testSecret, "wrapKey": "data"}, []string{"url"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			resp, raw := ls.do(t, http.MethodPost, channels, map[string]any{"kind": tc.kind, "config": tc.config})
			if resp.StatusCode != http.StatusCreated || bytes.Contains(raw, []byte(testSecret)) {
				t.Fatalf("新增渠道失败或响应包含凭据，状态 %d", resp.StatusCode)
			}
			var c struct {
				ID           string
				Config       map[string]string
				SavedSecrets []string
				Version      int
			}
			if err := json.Unmarshal(raw, &c); err != nil || c.Config == nil || c.ID == "" {
				t.Fatalf("配置响应无效: %v", err)
			}
			for _, k := range tc.hidden {
				if _, ok := c.Config[k]; ok || !slices.Contains(c.SavedSecrets, k) {
					t.Errorf("字段 %s 未正确隐藏或未标明已保存", k)
				}
			}
			if err := store.RecordTest(c.ID, false, "old error "+testSecret); err != nil {
				t.Fatal(err)
			}
			resp, raw = ls.do(t, http.MethodGet, channels, nil)
			if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(c.ID)) || bytes.Contains(raw, []byte(testSecret)) {
				t.Fatal("列表丢失配置或泄露凭据")
			}
			body := map[string]any{"kind": tc.kind, "name": "改名", "config": c.Config, "version": c.Version}
			resp, raw = ls.do(t, http.MethodPatch, channels+"/"+c.ID, body)
			if resp.StatusCode != http.StatusOK || bytes.Contains(raw, []byte(testSecret)) {
				t.Fatalf("编辑失败或响应包含凭据，状态 %d", resp.StatusCode)
			}
			got, err := store.Get(c.ID)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.config {
				if got.Config[k] != v {
					t.Errorf("改名丢失字段 %s", k)
				}
			}
			if tc.kind != "email" {
				return
			}
			c.Config["host"] = "new.example.invalid"
			body["version"] = got.Version
			resp, _ = ls.do(t, http.MethodPatch, channels+"/"+c.ID, body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatal("不能把旧密码带到新服务器")
			}
			for _, value := range []string{"updated-" + testSecret, ""} {
				c.Config["password"] = value
				resp, raw = ls.do(t, http.MethodPatch, channels+"/"+c.ID, body)
				if resp.StatusCode != http.StatusOK || bytes.Contains(raw, []byte(testSecret)) {
					t.Fatal("修改或清除凭据失败")
				}
				got, err = store.Get(c.ID)
				if err != nil || got.Config["password"] != value {
					t.Fatal("凭据未按要求更新")
				}
				body["version"] = got.Version
			}
		})
	}
}

func TestBackupExcludesInstanceData(t *testing.T) {
	ls := newLiveServer(t)
	store := notify.NewChannelStore(ls.pools)
	cfg, err := store.Create(notify.ChannelInput{Kind: notify.ChannelWebhook, Config: map[string]string{"url": "https://example.invalid/" + testSecret}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.pools.Write().Exec(`INSERT INTO push_subscriptions(id,endpoint,p256dh,auth,created_at)
		VALUES ('device','https://example.invalid/push','key',?,'2026-01-01')`, testSecret); err != nil {
		t.Fatal(err)
	}
	pkg := ls.makePackage(t)
	z, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := z.Open("db/app.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil || len(data) == 0 || bytes.Contains(data, []byte(testSecret)) || bytes.Contains(data, []byte(cfg.ID)) {
		t.Fatal("备份数据库缺失或残留通知凭据")
	}
	// 创建备份不能改变正在使用的渠道和会话。
	if _, err := store.Get(cfg.ID); err != nil {
		t.Fatal(err)
	}
	if resp, _ := ls.do(t, http.MethodGet, "/api/v1/tasks", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("生成备份后无法读取任务，状态 %d", resp.StatusCode)
	}
}

func TestRestoreSanitizesLegacyDataBeforeSwitch(t *testing.T) {
	for _, broken := range []bool{false, true} {
		name := "旧包"
		if broken {
			name = "清理失败"
		}
		t.Run(name, func(t *testing.T) {
			source, target := newLiveServer(t), newLiveServer(t)
			source.createTask(t, "导入的任务")
			resp, raw := target.uploadRestore(t, "legacy.zip", source.makePackage(t))
			var pre struct{ RestoreID string }
			if resp.StatusCode != http.StatusCreated || json.Unmarshal(raw, &pre) != nil || pre.RestoreID == "" {
				t.Fatal("预检失败")
			}
			// 模拟旧包在隔离库中残留的会话、推送订阅与可用渠道。
			staged, err := db.Open(db.Options{Path: filepath.Join(findRestoreDir(t, target), "app.sqlite"), ReadConns: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer staged.Close()
			if _, err := staged.Write().Exec(`INSERT INTO sessions(id,user_id,created_at,expires_at) VALUES ('old',1,'2026-01-01','2099-01-01');
				INSERT INTO push_subscriptions(id,endpoint,p256dh,auth,created_at) VALUES ('dev','https://example.invalid','x','y','2026-01-01')`); err != nil {
				t.Fatal(err)
			}
			if _, err := notify.NewChannelStore(staged).Create(notify.ChannelInput{Kind: notify.ChannelWebhook, Config: map[string]string{"url": "https://example.invalid/" + testSecret}}); err != nil {
				t.Fatal(err)
			}
			if broken {
				if _, err := staged.Write().Exec("DROP TABLE sessions"); err != nil {
					t.Fatal(err)
				}
			}
			if err := staged.Close(); err != nil {
				t.Fatal(err)
			}
			resp, raw = target.do(t, http.MethodPost, "/api/v1/backup-restores/"+pre.RestoreID+"/confirm", nil)
			if broken {
				if resp.StatusCode < 400 || bytes.Contains(raw, []byte(`"sessionsRevoked":true`)) {
					t.Fatal("清理失败仍报告成功")
				}
				if r, _ := target.do(t, http.MethodGet, "/api/v1/tasks", nil); r.StatusCode != http.StatusOK {
					t.Fatalf("预检失败后无法读取原库任务，状态 %d", r.StatusCode)
				}
				var n int
				if err := target.pools.Read().QueryRow("SELECT COUNT(*) FROM tasks").Scan(&n); err != nil || n != 0 {
					t.Fatal("原库被替换")
				}
				return
			}
			if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"sessionsRevoked":true`)) {
				t.Fatalf("恢复失败，状态 %d", resp.StatusCode)
			}
			for _, table := range []string{"sessions", "notification_channels", "push_subscriptions"} {
				var n int
				if err := target.pools.Read().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
					t.Errorf("%s 清理失败: %v", table, err)
				}
			}
		})
	}
}
