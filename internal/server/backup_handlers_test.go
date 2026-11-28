package server_test

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/auth"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/server"
)

// liveServer 是一个带登录态的测试实例。
//
// 与 newTestServer 的区别：这里需要保持 Cookie 与会话，因为恢复
// 与备份都要求认证，而 CSRF 令牌要求先登录拿 Cookie。
type liveServer struct {
	ts    *httptest.Server
	cli   *http.Client
	cfg   config.Config
	pools *db.Pools
	// csrf 是登录返回的双提交令牌，所有写请求都要带上。
	csrf string
}

// newLiveServer 起一个已登录的测试实例。
func newLiveServer(t *testing.T) *liveServer {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Config{
		DataDir:            dir,
		Listen:             "127.0.0.1:0",
		TimeZone:           "Asia/Shanghai",
		MaxUploadBytes:     8 << 20,
		TrashRetentionDays: 30,
		OverdueLimit:       10,
		SnapshotKeep:       5,
		CookieSecure:       config.CookieSecureNever,
	}
	cfg = cfg.WithDerivedPaths()
	if err := cfg.Prepare(); err != nil {
		t.Fatalf("准备目录: %v", err)
	}

	pools, err := db.Open(db.Options{Path: cfg.DBPath(), ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      cfg.DBPath(),
		SnapshotDir: cfg.SnapshotDir(),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}

	// 直接写使用者与项目，绕开 init-user 命令。密码用真实的
	// argon2 哈希，否则登录接口会拒绝——测试必须走真实的登录链路，
	// 不能伪造会话，否则「恢复后撤销会话」这一条就测不到了。
	hash, err := auth.HashPassword("test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	ts := "2026-11-27T00:00:00Z"
	if _, err := pools.Write().Exec(
		`INSERT INTO users(id, username, password_hash, created_at, updated_at)
		 VALUES (1,'owner',?,?,?)`, hash, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := pools.Write().Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES ('p1', NULL, '项目一', 0, 1, 1, ?, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(cfg, pools, log, server.BuildInfo{Version: "test"})
	tsrv := httptest.NewServer(srv.Routes())
	t.Cleanup(tsrv.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	ls := &liveServer{
		ts: tsrv, cli: &http.Client{Jar: jar}, cfg: cfg, pools: pools,
	}
	ls.login(t)
	return ls
}

// login 走真实登录接口，拿到会话 Cookie 与 CSRF 令牌。
func (l *liveServer) login(t *testing.T) {
	t.Helper()
	resp, raw := l.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{
		"username": "owner", "password": "test-password-123",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("登录失败 %d: %s", resp.StatusCode, raw)
	}
	var out struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	l.csrf = out.CSRFToken
}

// do 发一个请求，可选 JSON 体。
func (l *liveServer) do(t *testing.T, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, l.ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// 双提交令牌：服务端对比 Cookie 与这个头。
	if l.csrf != "" {
		req.Header.Set("X-CSRF-Token", l.csrf)
	}
	resp, err := l.cli.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

// createTask 通过 HTTP 建一条任务，返回 id。
func (l *liveServer) createTask(t *testing.T, title string) string {
	t.Helper()
	resp, raw := l.do(t, http.MethodPost, "/api/v1/tasks", map[string]any{
		"projectId": "p1", "title": title,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("建任务失败 %d: %s", resp.StatusCode, raw)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out.ID
}

// TestBackupCreateAndDownload 覆盖 AC-11 的「实际生成手动备份」。
//
// 这条走完整的 HTTP 链路：建任务 → POST /backups → GET 列表 →
// 下载包 → 校验包能打开且清单里有那条任务。
func TestBackupCreateAndDownload(t *testing.T) {
	ls := newLiveServer(t)
	ls.createTask(t, "备份里的任务")

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/backups", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("生成备份失败 %d: %s", resp.StatusCode, raw)
	}
	var run struct {
		ID        string `json:"id"`
		State     string `json:"state"`
		FileName  string `json:"fileName"`
		SizeBytes int64  `json:"sizeBytes"`
		TaskCount int    `json:"taskCount"`
	}
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	if run.State != "published" {
		t.Fatalf("状态 = %q, 期望 published", run.State)
	}
	if run.TaskCount != 1 {
		t.Fatalf("任务数 = %d, 期望 1", run.TaskCount)
	}
	if run.SizeBytes <= 0 {
		t.Fatalf("包大小 = %d", run.SizeBytes)
	}

	// 列表里能看到它，并且带定时设置。
	resp, raw = ls.do(t, http.MethodGet, "/api/v1/backups", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("列表失败 %d: %s", resp.StatusCode, raw)
	}
	var list struct {
		Items    []map[string]any `json:"items"`
		Settings struct {
			Enabled bool   `json:"enabled"`
			DailyAt string `json:"dailyAt"`
			Keep    int    `json:"keep"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("列表长度 = %d", len(list.Items))
	}
	if list.Settings.DailyAt != "03:00" || list.Settings.Keep != 7 {
		t.Fatalf("默认设置 = %+v", list.Settings)
	}

	// 下载。
	resp, pkg := ls.do(t, http.MethodGet, "/api/v1/backups/"+run.ID+"/download", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("下载失败 %d: %s", resp.StatusCode, pkg)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "zip") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	// 包必须是完整 zip：以 PK 开头，且大小与列表里报的一致。
	if len(pkg) < 4 || string(pkg[:2]) != "PK" {
		t.Fatalf("下载到的不是 zip（前 4 字节 %q）", pkg[:min(4, len(pkg))])
	}
	if int64(len(pkg)) != run.SizeBytes {
		t.Fatalf("下载大小 %d ≠ 记录大小 %d", len(pkg), run.SizeBytes)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestRestorePrecheckRejectsBrokenPackage 覆盖 AC-11 的后半句：
// 「损坏的备份在预检时被拒绝」。
func TestRestorePrecheckRejectsBrokenPackage(t *testing.T) {
	ls := newLiveServer(t)
	ls.createTask(t, "预检任务")

	// 情形一：根本不是 zip。
	resp, raw := ls.uploadRestore(t, "not-a-backup.zip", []byte("这不是备份包"))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("非备份包返回 %d, 期望 422: %s", resp.StatusCode, raw)
	}
	var e struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	// 「选错文件」现在有独立错误码，见 apierr 的注释：
	// 对客户端仍是 422，只是服务端日志里能区分「传错了」和「包坏了」。
	if e.Code != "backup.not_a_package" {
		t.Fatalf("错误码 = %q, 期望 backup.not_a_package", e.Code)
	}

	// 情形二：合法 zip、有清单、但格式版本不认识。
	pkg := ls.makePackage(t)
	bad := repackWithFormatVersion(t, pkg, 99)
	resp, raw = ls.uploadRestore(t, "future.zip", bad)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("未来版本返回 %d, 期望 415: %s", resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	if e.Code != "backup.format_unsupported" {
		t.Fatalf("错误码 = %q, 期望 backup.format_unsupported", e.Code)
	}
}

// TestRestoreOverwritesAndRevokesSessions 覆盖恢复的完整链路。
//
// 场景：建任务 A → 备份 → 再建任务 B → 恢复那份备份
// 期望：A 还在、B 没了；恢复后原会话失效（写请求被拒）。
func TestRestoreOverwritesAndRevokesSessions(t *testing.T) {
	ls := newLiveServer(t)
	ls.createTask(t, "恢复前就有的任务")

	pkg := ls.makePackage(t)

	// 备份之后再建一条，它应该在恢复后消失。
	ls.createTask(t, "备份之后才建的")

	// 上传预检。
	resp, raw := ls.uploadRestore(t, "good.zip", pkg)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("预检失败 %d: %s", resp.StatusCode, raw)
	}
	var pre struct {
		RestoreID string `json:"restoreId"`
		Summary   struct {
			FormatVersion   int              `json:"formatVersion"`
			Counts          map[string]int64 `json:"counts"`
			Warnings        []string         `json:"warnings"`
			AttachmentFiles int              `json:"attachmentFiles"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}
	if pre.RestoreID == "" {
		t.Fatal("没有返回 restoreId")
	}
	if pre.Summary.Counts["tasks"] != 1 {
		t.Fatalf("摘要里任务数 = %d, 期望 1", pre.Summary.Counts["tasks"])
	}
	// 摘要必须有警告项：恢复会覆盖数据这件事必须在确认前说清楚。
	if len(pre.Summary.Warnings) == 0 {
		t.Fatal("摘要里没有任何警告项")
	}

	// 确认恢复。
	resp, raw = ls.do(t, http.MethodPost,
		"/api/v1/backup-restores/"+pre.RestoreID+"/confirm", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("确认恢复失败 %d: %s", resp.StatusCode, raw)
	}
	var done struct {
		Restored           bool   `json:"restored"`
		RequiresReauth     bool   `json:"requiresReauth"`
		PreRestoreSnapshot string `json:"preRestoreSnapshot"`
	}
	if err := json.Unmarshal(raw, &done); err != nil {
		t.Fatal(err)
	}
	if !done.Restored || !done.RequiresReauth {
		t.Fatalf("恢复结果 = %+v", done)
	}

	// 响应里报告的那份「恢复前快照」必须真的在磁盘上。
	//
	// 这条断言看着琐碎，但它挡的是一类后果很重的缺陷：快照生成在旧数据根
	// 里，而切换成功后整个旧数据根会被删掉。于是接口欢快地报告了一个
	// 「已为你保留快照」的路径，文件却不存在——恢复本身成功、数据也对，
	// 所有别的断言都绿，只有那份「万一要回退」的保险静默消失了。
	// 等到真的需要回退时才会发现，而那时已经没有第二次机会。
	if done.PreRestoreSnapshot == "" {
		t.Fatal("响应里没有 preRestoreSnapshot，用户无从知道该用哪份快照回退")
	}
	if st, err := os.Stat(done.PreRestoreSnapshot); err != nil {
		t.Fatalf("响应宣告的快照不存在：%s (%v)", done.PreRestoreSnapshot, err)
	} else if st.Size() == 0 {
		t.Fatalf("快照是空文件：%s", done.PreRestoreSnapshot)
	}
	// 不仅要存在，还要落在**新**数据根里：旧数据根马上就没了。
	if !strings.HasPrefix(done.PreRestoreSnapshot, ls.cfg.DataDir) {
		t.Fatalf("快照不在新数据根内：%s（数据根 %s）", done.PreRestoreSnapshot, ls.cfg.DataDir)
	}
	// 并且是一份能打开的数据库，不是被截断的半个文件。
	if !snapshotIsHealthy(t, done.PreRestoreSnapshot) {
		t.Fatalf("快照不是可用的数据库：%s", done.PreRestoreSnapshot)
	}

	// 数据确实换回来了：只剩备份时的那一条。
	var n int
	if err := ls.pools.Read().QueryRow(
		`SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("恢复后任务数 = %d, 期望 1", n)
	}
	// 而且必须是备份里那一条，不是后来建的那条。
	var title string
	if err := ls.pools.Read().QueryRow(
		`SELECT title FROM tasks WHERE deleted_at IS NULL`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if title != "恢复前就有的任务" {
		t.Fatalf("恢复后的任务是 %q", title)
	}

	// 会话被撤销：再用旧 Cookie 发写请求应当 401。
	resp, _ = ls.do(t, http.MethodPost, "/api/v1/tasks", map[string]any{
		"projectId": "p1", "title": "恢复后不该能建",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("恢复后旧会话仍可用，返回 %d", resp.StatusCode)
	}
}

// snapshotIsHealthy 用一个只读连接打开快照并跑一次 integrity_check。
//
// 只判 os.Stat 不够：一份被截断的 SQLite 文件大小照样大于 0，
// 而它会让人以为「能回退」。真正要证明的是它还是个能读的库。
func snapshotIsHealthy(t *testing.T, path string) bool {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+path+"?_pragma=query_only(1)")
	if err != nil {
		return false
	}
	defer conn.Close()
	var res string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&res); err != nil {
		return false
	}
	return res == "ok"
}

// TestRestoreKeepsDataWhenPackageIsUseless 覆盖「恢复失败保留原数据」。
//
// 做法：上传一个能通过预检的包，但在确认之前把它解压出来的数据库
// 换成垃圾——模拟「预检时还好、真要切换时文件坏了」。
// 期望：返回错误，且原有数据一条不少。
func TestRestoreKeepsDataWhenPackageUsableCheckFails(t *testing.T) {
	ls := newLiveServer(t)
	ls.createTask(t, "必须活下来的任务")

	pkg := ls.makePackage(t)
	resp, raw := ls.uploadRestore(t, "good.zip", pkg)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("预检失败 %d: %s", resp.StatusCode, raw)
	}
	var pre struct {
		RestoreID string `json:"restoreId"`
	}
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}

	// 直接把隔离目录里的数据库换成垃圾。
	//
	// 位置从 cfg.DataDir 推，**不要扫 os.TempDir()**。
	// 隔离目录现在建在数据根的父目录下（`<DataDir>.restore-*`），
	// 因为 rename 要求同卷：建在系统临时目录时，「数据根在 D:/E: 数据盘」
	// 的部署上最后一步 rename 必然失败（EXDEV / ERROR_NOT_SAME_DEVICE）。
	// 扫系统临时目录的写法会一个也找不到，然后 t.Skip 掉——
	// 测试显示「跳过」而不是「失败」，于是一个真实回归被静默放过去。
	//
	// 上一版就是这样：断言全部生效时它在跑（能删掉隔离库），
	// 一改成同卷隔离目录，它就 Skip 了，而测试报告里看起来毫无变化。
	workDir := ""
	parent := filepath.Dir(ls.cfg.DataDir)
	prefix := filepath.Base(ls.cfg.DataDir) + ".restore-"
	if entries, err := os.ReadDir(parent); err == nil {
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			p := filepath.Join(parent, e.Name())
			if _, err := os.Stat(filepath.Join(p, "app.sqlite")); err != nil {
				continue
			}
			workDir = p
			break
		}
	}
	if workDir == "" {
		t.Fatalf("没找到隔离目录（应在 %s 下以 %s 开头）", parent, prefix)
	}
	dbp := filepath.Join(workDir, "app.sqlite")
	if err := os.WriteFile(dbp, []byte("garbage not a database"), 0o644); err != nil {
		t.Fatal(err)
	}

	resp, raw = ls.do(t, http.MethodPost,
		"/api/v1/backup-restores/"+pre.RestoreID+"/confirm", nil)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("坏数据竟然恢复成功: %s", raw)
	}
	t.Logf("确认恢复返回 %d: %s", resp.StatusCode, raw)

	// 原数据必须还在。
	var n int
	if err := ls.pools.Read().QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil {
		t.Fatalf("恢复失败后数据库不可读: %v", err)
	}
	if n != 1 {
		t.Fatalf("恢复失败后任务数 = %d, 期望 1（原数据应完好）", n)
	}

	// 而且必须能继续写入——回滚之后实例要能正常工作。
	resp, raw = ls.do(t, http.MethodPost, "/api/v1/tasks", map[string]any{
		"projectId": "p1", "title": "回滚后新建的任务",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("回滚后无法写入 %d: %s", resp.StatusCode, raw)
	}
}

// ---- 辅助 ----

// uploadRestore 上传一个备份包做预检。
func (l *liveServer) uploadRestore(t *testing.T, name string, body []byte) (*http.Response, []byte) {
	t.Helper()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodPost, l.ts.URL+"/api/v1/backup-restores", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if l.csrf != "" {
		req.Header.Set("X-CSRF-Token", l.csrf)
	}
	resp, err := l.cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

// makePackage 通过 HTTP 生成一份备份并把包内容读回来。
func (l *liveServer) makePackage(t *testing.T) []byte {
	t.Helper()

	resp, raw := l.do(t, http.MethodPost, "/api/v1/backups", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("生成备份失败 %d: %s", resp.StatusCode, raw)
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	resp, pkg := l.do(t, http.MethodGet, "/api/v1/backups/"+run.ID+"/download", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("下载备份失败 %d: %s", resp.StatusCode, pkg)
	}
	return pkg
}

// repackWithFormatVersion 复制一个包，只把清单里的格式版本改掉。
//
// 这是构造「合法 zip + 不认识的格式」最直接的办法：
// 靠改字节猜格式版本字段的位置既脆弱又容易把包改坏，
// 重新打包一遍反而更可控。
func repackWithFormatVersion(t *testing.T, pkg []byte, version int) []byte {
	t.Helper()

	src, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		t.Fatalf("解析包: %v", err)
	}

	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, zf := range src.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if zf.Name == "manifest.json" {
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
			m["formatVersion"] = version
			body, err = json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	// 必须取拷贝：out.Bytes() 指向的缓冲在 out 被回收后仍在使用，
	// 而这里要把它传出去。
	res := make([]byte, out.Len())
	copy(res, out.Bytes())
	return res
}

// TestRestoreHealthCheckFailureRollsBack 专门覆盖「健康检查失败 → 回滚」。
//
// 与 TestRestoreKeepsDataWhenPackageUsableCheckFails 的分工：
// 那一条把数据库换成垃圾，失败在「打开」阶段（驱动直接报
// "file is not a database"），走的是 reopenPools 的错误分支。
// 这一条保留一个**能打开、能通过迁移**的库，但把 tasks 表删掉——
// 打开成功、迁移认为无需动作、然后健康检查在查 tasks 时失败。
//
// 这两条必须分开存在：把前者当成健康检查的用例，会让「健康检查
// 真的在起作用」这个断言看起来是绿的，而实际上一条路径都没走到。
func TestRestoreHealthCheckFailureRollsBack(t *testing.T) {
	ls := newLiveServer(t)
	ls.createTask(t, "回滚后必须还在")

	pkg := ls.makePackage(t)
	resp, raw := ls.uploadRestore(t, "good.zip", pkg)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("预检失败 %d: %s", resp.StatusCode, raw)
	}
	var pre struct {
		RestoreID string `json:"restoreId"`
	}
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}

	// 找到隔离目录，把库里的 tasks 表删掉。
	dir := findRestoreDir(t, ls)
	dbPath := filepath.Join(dir, "app.sqlite")
	{
		pools, err := db.Open(db.Options{Path: dbPath, ReadConns: 1})
		if err != nil {
			t.Fatalf("打开隔离库: %v", err)
		}
		// 关掉外键约束才能删被引用的表。
		if _, err := pools.Write().Exec(`PRAGMA foreign_keys=OFF`); err != nil {
			pools.Close()
			t.Fatalf("关外键: %v", err)
		}
		if _, err := pools.Write().Exec(`DROP TABLE tasks`); err != nil {
			pools.Close()
			t.Fatalf("删 tasks 表: %v", err)
		}
		if err := pools.Close(); err != nil {
			t.Fatalf("关闭隔离库: %v", err)
		}
	}

	resp, raw = ls.do(t, http.MethodPost,
		"/api/v1/backup-restores/"+pre.RestoreID+"/confirm", nil)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("缺表的库竟然恢复成功: %s", raw)
	}
	var e struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	// 必须报「健康检查失败」而不是预检失败：这一条就是在测这个分支。
	if e.Code != "restore.health_check_failed" {
		t.Fatalf("错误码 = %q, 期望 restore.health_check_failed", e.Code)
	}

	// 原数据完好，且实例能继续用。
	var n int
	if err := ls.pools.Read().QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil {
		t.Fatalf("回滚后数据库不可读: %v", err)
	}
	if n != 1 {
		t.Fatalf("回滚后任务数 = %d, 期望 1", n)
	}
	resp, raw = ls.do(t, http.MethodGet, "/api/v1/tasks", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("回滚后列表接口不可用 %d: %s", resp.StatusCode, raw)
	}
}

// findRestoreDir 找到**最近一次**上传产生的隔离解压目录。
//
// 不能「找到第一个就返回」：上一次失败的恢复可能留下一个残缺目录，
// 而系统临时目录在同一个进程内是共享的。取 mtime 最新的那个才是
// 这一次的。这也顺带说明：残留目录必须被清掉，否则测试之间会互相
// 污染——生产环境同理，只是表现为磁盘越用越少。
func findRestoreDir(t *testing.T, ls *liveServer) string {
	t.Helper()

	// 隔离目录在**数据根的父目录**下，名字是 `<DataDir 名>.restore-*`。
	//
	// 不能扫 os.TempDir()：rename 要求同卷，所以隔离目录必须跟数据根
	// 同卷、且在数据根之外，而 t.TempDir() 在不同平台上未必等于
	// 系统临时目录（Windows 上它是 %TEMP% 下的子目录，Linux 上是
	// /tmp/TestXxx）。按 DataDir 推算才是唯一与实现一致的定位方式。
	//
	// 找不到时必须是 Fatal 而不是 Skip：跳过会让「健康检查回滚」这个
	// 关键路径在 CI 上静默消失，而报告里只显示「跳过」，看起来很正常。
	parent := filepath.Dir(ls.cfg.DataDir)
	prefix := filepath.Base(ls.cfg.DataDir) + ".restore-"
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatalf("读取隔离目录父目录失败: %v", err)
	}
	best := ""
	var bestAt time.Time
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		dir := filepath.Join(parent, e.Name())
		fi, err := os.Stat(filepath.Join(dir, "app.sqlite"))
		if err != nil {
			continue
		}
		if best == "" || fi.ModTime().After(bestAt) {
			best = dir
			bestAt = fi.ModTime()
		}
	}
	if best == "" {
		t.Fatalf("没找到隔离解压目录（应在 %s 下以 %s 开头）", parent, prefix)
	}
	return best
}
