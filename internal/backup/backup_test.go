package backup_test

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/backup"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

type env struct {
	dataDir string
	attach  string
	temp    string
	bdir    string
	pools   *db.Pools
	mgr     *backup.Manager
	store   *backup.Store
	tasks   *task.Store
}

func newEnv(t *testing.T) *env {
	t.Helper()

	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	attach := filepath.Join(dataDir, "attachments")
	temp := filepath.Join(dataDir, "tmp")
	bdir := filepath.Join(dataDir, "backups")
	for _, d := range []string{dataDir, attach, temp, bdir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("创建目录 %s: %v", d, err)
		}
	}

	path := filepath.Join(dataDir, "app.sqlite")
	pools, err := db.Open(db.Options{Path: path, ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      path,
		SnapshotDir: filepath.Join(dataDir, "snapshots"),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}

	ts := "2026-11-27T00:00:00Z"
	if _, err := pools.Write().Exec(
		`INSERT INTO users(id, username, password_hash, created_at, updated_at)
		 VALUES (1,'owner','x',?,?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := pools.Write().Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES ('inbox', NULL, ?, 1, 0, 1, ?, ?)`, project.InboxName, ts, ts); err != nil {
		t.Fatal(err)
	}

	e := &env{
		dataDir: dataDir, attach: attach, temp: temp, bdir: bdir,
		pools: pools,
		tasks: task.NewStore(pools),
	}
	e.mgr = backup.NewManager(backup.Options{
		Pools:          pools,
		DataDir:        dataDir,
		AttachmentsDir: attach,
		TempDir:        temp,
		BackupDir:      bdir,
		AppVersion:     "1.2.3",
	})
	e.store = backup.NewStore(pools, bdir)
	return e
}

// seedAttachment 直接落一个附件文件与记录，绕过 HTTP 层。
func (e *env) seedAttachment(t *testing.T, taskID, id, key, content string) {
	t.Helper()
	full := filepath.Join(e.attach, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := "2026-11-27T00:00:00Z"
	if _, err := e.pools.Write().Exec(`
		INSERT INTO attachments(id, task_id, name, storage_key, media_type, size_bytes,
		                        sha256, preview_state, created_at)
		VALUES (?, ?, ?, ?, 'text/plain', ?, 'deadbeef', 'none', ?)`,
		id, taskID, id+".txt", key, len(content), ts); err != nil {
		t.Fatal(err)
	}
}

func (e *env) mkTask(t *testing.T, title string) string {
	t.Helper()
	tk, err := e.tasks.Create(task.CreateInput{ProjectID: "inbox", Title: title})
	if err != nil {
		t.Fatalf("建任务: %v", err)
	}
	return tk.ID
}

// readZip 读包内一个条目。
func readZip(t *testing.T, p, name string) []byte {
	t.Helper()
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatalf("打开包: %v", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("打开条目 %s: %v", name, err)
			}
			defer rc.Close()
			// 必须 io.ReadAll 而不是「按 UncompressedSize64 开缓冲读一次」：
			// zip 里的数据是 deflate 压缩流，单次 Read 只保证读到一个
			// 非空块，不保证读满。按一次读满写，遇到压缩率高的包会拿到
			// 截断内容，且错误是 nil——测试会因为一个假原因通过。
			out, err := io.ReadAll(rc)
			if err != nil {
				t.Fatalf("读取条目 %s: %v", name, err)
			}
			return out
		}
	}
	t.Fatalf("包里没有条目 %s", name)
	return nil
}

func TestCreateProducesVerifiablePackage(t *testing.T) {
	e := newEnv(t)
	tk := e.mkTask(t, "写备份测试")
	e.seedAttachment(t, tk, "att1", "ab/att1.txt", "hello 备份")

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}
	if res.Manifest.FormatVersion != backup.FormatVersion {
		t.Fatalf("格式版本 = %d, 期望 %d", res.Manifest.FormatVersion, backup.FormatVersion)
	}
	if res.Manifest.AppVersion != "1.2.3" {
		t.Fatalf("应用版本 = %q", res.Manifest.AppVersion)
	}
	if got := res.Manifest.Counts["tasks"]; got != 1 {
		t.Fatalf("清单里 tasks = %d, 期望 1", got)
	}
	if got := res.Manifest.Counts["attachments"]; got != 1 {
		t.Fatalf("清单里 attachments = %d, 期望 1", got)
	}
	if len(res.Manifest.Files) != 2 {
		t.Fatalf("清单条目 = %d, 期望 2（数据库 + 1 附件）", len(res.Manifest.Files))
	}

	// 包里的数据库条目必须是真数据库：能打开、有那张任务表。
	if _, err := os.Stat(res.Path); err != nil {
		t.Fatalf("包不存在: %v", err)
	}
	if err := backup.VerifyFile(res.Path); err != nil {
		t.Fatalf("自校验失败: %v", err)
	}

	// 附件内容原样在包里。
	body := readZip(t, res.Path, "attachments/ab/att1.txt")
	if string(body) != "hello 备份" {
		t.Fatalf("包内附件内容 = %q", string(body))
	}
}

func TestManifestIsReadableAndCountsPersisted(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "任务一")
	e.mkTask(t, "任务二")

	res, err := e.mgr.Create(backup.KindScheduled)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	zr, m, err := backup.Open(res.Path)
	if err != nil {
		t.Fatalf("打开包: %v", err)
	}
	zr.Close()

	if m.Kind != backup.KindScheduled {
		t.Fatalf("清单 kind = %q", m.Kind)
	}
	if m.Counts["tasks"] != 2 {
		t.Fatalf("清单 tasks = %d, 期望 2", m.Counts["tasks"])
	}
	// 清单本身是合法 JSON，字段名固定。外部工具可能读它。
	raw := readZip(t, res.Path, "manifest.json")
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("清单不是合法 JSON: %v", err)
	}
	for _, k := range []string{"formatVersion", "appVersion", "createdAt", "files", "counts"} {
		if _, ok := probe[k]; !ok {
			t.Fatalf("清单缺字段 %q", k)
		}
	}
}

func TestCorruptedPackageIsRejected(t *testing.T) {
	e := newEnv(t)
	tk := e.mkTask(t, "会被篡改的任务")
	e.seedAttachment(t, tk, "att1", "ab/att1.txt", strings.Repeat("x", 4096))

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	// 情形一：把包的某一截抹掉。zip 目录在文件尾部，抹中间会让
	// 某个条目的数据对不上（或者整个包读不出来）。
	data, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(e.bdir, "corrupted.zip")
	dirty := append([]byte(nil), data...)
	for i := len(dirty) / 3; i < len(dirty)/3+64 && i < len(dirty); i++ {
		dirty[i] ^= 0xFF
	}
	if err := os.WriteFile(bad, dirty, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backup.VerifyFile(bad); err == nil {
		t.Fatal("被篡改的包竟然通过了校验")
	}
}

func TestTamperedHashIsRejected(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "哈希校验")

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	// 重打一个包：内容全对，但清单里数据库的哈希改掉一个字符。
	// 这模拟的正是「文件看起来完好、实际内容与声明不符」。
	src, err := zip.OpenReader(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	out := filepath.Join(e.bdir, "tampered.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)

	for _, zf := range src.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf []byte
		if zf.Name == "manifest.json" {
			m := decodeManifest(t, rc)
			// 改数据库那个条目的哈希。
			done := false
			for i := range m.Files {
				if m.Files[i].Kind == backup.KindDatabase {
					m.Files[i].SHA256 = strings.Repeat("0", 64)
					done = true
				}
			}
			if !done {
				t.Fatal("清单里没有数据库条目")
			}
			buf, err = json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			rc.Close()
		} else {
			buf, err = io.ReadAll(rc)
			if err != nil {
				t.Fatalf("读条目: %v", err)
			}
			rc.Close()
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	err = backup.VerifyFile(out)
	if err == nil {
		t.Fatal("清单哈希被改过的包竟然通过了校验")
	}
	// 必须是「校验失败」而不是「不是备份包」：这段提示语会直接
	// 展示给用户，两者对应的处置完全不同。
	if backup.OpenErr(err) {
		t.Fatalf("应判定为校验失败而非格式错误: %v", err)
	}
}

func decodeManifest(t *testing.T, rc interface{ Read([]byte) (int, error) }) backup.Manifest {
	t.Helper()
	var m backup.Manifest
	if err := json.NewDecoder(rc).Decode(&m); err != nil {
		t.Fatalf("解析清单: %v", err)
	}
	return m
}

func TestUnknownFormatVersionRejected(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "版本检查")

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	src, err := zip.OpenReader(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	out := filepath.Join(e.bdir, "future.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, zf := range src.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf []byte
		if zf.Name == "manifest.json" {
			m := decodeManifest(t, rc)
			m.FormatVersion = 99
			buf, err = json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			rc.Close()
		} else {
			buf, err = io.ReadAll(rc)
			if err != nil {
				t.Fatalf("读条目: %v", err)
			}
			rc.Close()
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	zw.Close()
	f.Close()

	if err := backup.VerifyFile(out); err == nil {
		t.Fatal("未来版本的包竟然通过了校验")
	}
}

func TestNotABackupIsRejected(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.bdir, "random.zip")
	if err := os.WriteFile(p, []byte("this is not a zip file at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := backup.VerifyFile(p)
	if err == nil {
		t.Fatal("随便一个文件竟然通过了校验")
	}
	if !backup.OpenErr(err) {
		t.Fatalf("应判定为「不是备份包」，实际: %v", err)
	}
}

func TestMissingAttachmentIsRecordedNotFatal(t *testing.T) {
	e := newEnv(t)
	tk := e.mkTask(t, "少一个附件")
	e.seedAttachment(t, tk, "att1", "ab/att1.txt", "在的")
	e.seedAttachment(t, tk, "att2", "cd/att2.txt", "会被删掉")

	// 把第二个文件从磁盘上抹掉，但保留数据库记录。
	// 这模拟的是「文件被误删 / 磁盘丢了一块」，而不是正常路径。
	if err := os.Remove(filepath.Join(e.attach, "cd", "att2.txt")); err != nil {
		t.Fatal(err)
	}

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("缺文件不该让整份备份失败: %v", err)
	}
	if len(res.Manifest.MissingAttachments) != 1 {
		t.Fatalf("缺失附件 = %v, 期望 1 条", res.Manifest.MissingAttachments)
	}
	if res.Manifest.MissingAttachments[0] != "att2" {
		t.Fatalf("缺失的是 %q, 期望 att2", res.Manifest.MissingAttachments[0])
	}
	// 包本身仍然可用。
	if err := backup.VerifyFile(res.Path); err != nil {
		t.Fatalf("自校验失败: %v", err)
	}
	// 计数只算真打进包的。
	if got := res.Manifest.Counts["attachments"]; got != 2 {
		// 数据库里的记录仍是 2 条，这是对的：清单的 counts 说的是
		// 「库里有多少」；实际打包数量看 Files。
		t.Fatalf("清单 attachments 计数 = %d, 期望 2（数据库口径）", got)
	}
}

func TestTempFileIsNotLeftBehind(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "临时文件检查")
	if _, err := e.mgr.Create(backup.KindManual); err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	entries, err := os.ReadDir(e.temp)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".tmp") {
			t.Fatalf("临时目录里留下了 %s", en.Name())
		}
		if strings.HasSuffix(en.Name(), ".sqlite") {
			t.Fatalf("临时目录里留下了快照 %s", en.Name())
		}
	}
}

func TestPauseBlocksAttachmentRemoval(t *testing.T) {
	e := newEnv(t)
	gate := e.mgr.Gate()

	release := gate.Pause()

	acquired := make(chan struct{})
	go func() {
		r := gate.Allow()
		close(acquired)
		r()
	}()

	select {
	case <-acquired:
		t.Fatal("暂停期间仍然允许了物理删除")
	case <-time.After(80 * time.Millisecond):
		// 期望：卡住。
	}

	release()

	select {
	case <-acquired:
		// 恢复后放行。
	case <-time.After(2 * time.Second):
		t.Fatal("恢复后仍然不让清理")
	}
}

func TestPackageNameIsAsciiSafe(t *testing.T) {
	at := time.Date(2026, 11, 27, 3, 4, 5, 0, time.UTC)
	n := backup.PackageName(backup.KindManual, at, "v1.2.3 中文")
	if strings.ContainsAny(n, `/\:*?"<>| `) {
		t.Fatalf("文件名含非法字符: %s", n)
	}
	if !strings.HasSuffix(n, ".zip") {
		t.Fatalf("文件名缺扩展名: %s", n)
	}
	// 同一秒连点两次不能同名，否则后一份会覆盖前一份。
	if n == backup.PackageName(backup.KindManual, at, "v1.2.3 中文") {
		t.Fatal("同一秒内的两次备份生成了同名文件")
	}
}

func TestManifestCountsStableAcrossRuns(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "A")
	e.mkTask(t, "B")

	r1, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // 让时间戳至少差一秒
	r2, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatal(err)
	}

	// 清单里的条目顺序必须稳定，否则两次同数据的包没法 diff。
	if len(r1.Manifest.Files) != len(r2.Manifest.Files) {
		t.Fatalf("两次条目数不同: %d vs %d", len(r1.Manifest.Files), len(r2.Manifest.Files))
	}
	for i := range r1.Manifest.Files {
		if r1.Manifest.Files[i].Path != r2.Manifest.Files[i].Path {
			t.Fatalf("第 %d 个条目顺序不同: %s vs %s",
				i, r1.Manifest.Files[i].Path, r2.Manifest.Files[i].Path)
		}
	}
}

// TestMalformedDatabaseRejected 专门覆盖「哈希全对、但库本身是坏的」。
//
// 这条不能靠篡改测试合并：篡改包在哈希比对那一步就被拦下了，
// 根本走不到打开数据库、跑 integrity_check 的代码路径。
// 想验证 integrity_check 真的在起作用，必须构造一个
// 「清单哈希与内容一致、但内容不是有效 SQLite」的包。
func TestMalformedDatabaseRejected(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "坏库检查")

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	src, err := zip.OpenReader(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	out := filepath.Join(e.bdir, "baddb.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)

	var m backup.Manifest
	for _, zf := range src.File {
		if zf.Name == "manifest.json" {
			rc, err := zf.Open()
			if err != nil {
				t.Fatal(err)
			}
			m = decodeManifest(t, rc)
			rc.Close()
			break
		}
	}
	if len(m.Files) == 0 {
		t.Fatal("没读到清单")
	}

	for _, zf := range src.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf []byte
		if zf.Name == "db/app.sqlite" {
			// 合法的 SQLite 头，后面全是垃圾。这正是「文件存在、
			// 尺寸对得上、哈希也对，但读不出表」的形态。
			buf = append([]byte("SQLite format 3\x00"), bytesRepeat(0x41, 4096)...)
			for i := range m.Files {
				if m.Files[i].Kind == backup.KindDatabase {
					m.Files[i].SizeBytes = int64(len(buf))
					m.Files[i].SHA256 = sha256Hex(buf)
				}
			}
		} else if zf.Name == "manifest.json" {
			// 清单最后再写，这里先占位跳过。
			rc.Close()
			continue
		} else {
			buf, err = io.ReadAll(rc)
			if err != nil {
				t.Fatalf("读条目: %v", err)
			}
		}
		rc.Close()

		w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Deflate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	err = backup.VerifyFile(out)
	if err == nil {
		t.Fatal("哈希一致但库是坏的包竟然通过了校验")
	}
	t.Logf("拦下它的错误: %v", err)
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

// TestCountsMismatchRejected 覆盖「清单计数与库内实际不一致」。
//
// 这是串包检测：两个包的哈希各自都对，但配了对方的清单。
// 只核对包内哈希是不够的——那种错误恰恰每个字节都自洽。
func TestCountsMismatchRejected(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "计数核对")

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	src, err := zip.OpenReader(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	out := filepath.Join(e.bdir, "counts.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)

	for _, zf := range src.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf []byte
		if zf.Name == "manifest.json" {
			m := decodeManifest(t, rc)
			m.Counts["tasks"] = m.Counts["tasks"] + 7
			buf, err = json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			rc.Close()
		} else {
			buf, err = io.ReadAll(rc)
			if err != nil {
				t.Fatalf("读条目: %v", err)
			}
			rc.Close()
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if err := backup.VerifyFile(out); err == nil {
		t.Fatal("清单计数与库内不一致的包竟然通过了校验")
	}
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// TestCorruptBTreePageRejected 覆盖「库能打开、但内部页面结构损坏」。
//
// 与 TestMalformedDatabaseRejected 的区别：那条改的是整个文件（连 SQLite
// 头都不对），驱动在第一次查询时就报 "file is not a database"，走不到
// integrity_check 的结果判定。这一条保留合法文件头、只破坏第二个 B-tree
// 页的页类型字节，SQLite 能打开它，随后 integrity_check 会返回一串
// 「Page 2: unknown page type」之类的具体问题文本——这正是那个分支
// 存在的意义：不是拦住「根本不是数据库」，而是拦住「是数据库但坏了」。
func TestCorruptBTreePageRejected(t *testing.T) {
	e := newEnv(t)
	// 多写几条，确保库不只一页。
	for i := 0; i < 200; i++ {
		e.mkTask(t, "填充任务，让数据库有多页")
	}

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成备份: %v", err)
	}

	src, err := zip.OpenReader(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	var m backup.Manifest
	var dbBytes []byte
	for _, zf := range src.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		switch zf.Name {
		case "manifest.json":
			m = decodeManifest(t, rc)
		case "db/app.sqlite":
			dbBytes, err = io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
		}
		rc.Close()
	}
	if len(dbBytes) < 8192 || len(m.Files) == 0 {
		t.Fatalf("拿到的数据库太小（%d 字节），无法构造多页场景", len(dbBytes))
	}

	// 页大小在 header 偏移 16，大端 2 字节；1 代表 65536。
	pageSize := int(dbBytes[16])<<8 | int(dbBytes[17])
	if pageSize == 1 {
		pageSize = 65536
	}
	if pageSize < 512 || len(dbBytes) < 2*pageSize {
		t.Fatalf("页大小 %d / 文件 %d 字节，构造不出第二页", pageSize, len(dbBytes))
	}
	// 第二个 B-tree 页的第一个字节是页类型：2/5/10/13 合法。
	// 改成 0 是非法值，integrity_check 会点名它。
	dbBytes[pageSize] = 0

	for i := range m.Files {
		if m.Files[i].Kind == backup.KindDatabase {
			m.Files[i].SizeBytes = int64(len(dbBytes))
			m.Files[i].SHA256 = sha256Hex(dbBytes)
		}
	}

	out := filepath.Join(e.bdir, "badpage.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{"db/app.sqlite", "manifest.json"} {
		var buf []byte
		if name == "manifest.json" {
			buf, err = json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			buf = dbBytes
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	// 附件条目原样带过去，否则包会因为缺文件被判失败，
	// 测的就不是页面损坏这条路径了。
	for _, zf := range src.File {
		if zf.Name == "manifest.json" || zf.Name == "db/app.sqlite" {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		buf, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	err = backup.VerifyFile(out)
	if err == nil {
		t.Fatal("B-tree 页损坏的包竟然通过了校验")
	}
	t.Logf("拦下它的错误: %v", err)
	// 必须不是「打不开」那一类：那说明改动破坏了文件头，
	// 测的是另一条路径。
	if strings.Contains(err.Error(), "not a database") {
		t.Fatalf("构造的包退化成「根本不是数据库」了，没有测到页面损坏: %v", err)
	}
}

// ---- 记录与保留策略 ----

func TestStoreLifecycle(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "记录生命周期")

	id, err := e.store.Begin(backup.KindManual)
	if err != nil {
		t.Fatalf("开始: %v", err)
	}
	r, err := e.store.Get(id)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	if r.State != "pending" {
		t.Fatalf("初始状态 = %q, 期望 pending", r.State)
	}

	res, err := e.mgr.Create(backup.KindManual)
	if err != nil {
		t.Fatalf("生成: %v", err)
	}
	if err := e.store.Finish(id, res); err != nil {
		t.Fatalf("完成: %v", err)
	}

	r, err = e.store.Get(id)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	if r.State != "published" || r.FileName != res.FileName {
		t.Fatalf("完成后 = %+v", r)
	}
	if r.TaskCount != 1 {
		t.Fatalf("任务计数 = %d, 期望 1", r.TaskCount)
	}
	// 附件数为 0 时不该出现「包里有附件其实没有」的假数据。
	if r.AttachmentCount != 0 {
		t.Fatalf("附件计数 = %d, 期望 0", r.AttachmentCount)
	}

	p, err := e.store.PathOf(r)
	if err != nil {
		t.Fatalf("取路径: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("路径指向的文件不存在: %v", err)
	}

	if err := e.store.Delete(id); err != nil {
		t.Fatalf("删除: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("删除记录后文件仍在")
	}
	if _, err := e.store.Get(id); err == nil {
		t.Fatal("删除后仍能读到记录")
	}
}

func TestFailRecordsReason(t *testing.T) {
	e := newEnv(t)
	id, err := e.store.Begin(backup.KindScheduled)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Fail(id, errBoom{}); err != nil {
		t.Fatalf("标记失败: %v", err)
	}
	r, err := e.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "failed" {
		t.Fatalf("状态 = %q", r.State)
	}
	if !strings.Contains(r.Error, "磁盘满了") {
		t.Fatalf("失败原因 = %q", r.Error)
	}
	// 失败的记录不能被下载：它没有文件。
	if _, err := e.store.PathOf(r); err == nil {
		t.Fatal("失败记录竟然给出了可下载路径")
	}
}

type errBoom struct{}

func (errBoom) Error() string { return "磁盘满了: no space left on device" }

func TestPruneOnlyTouchesScheduledPublished(t *testing.T) {
	e := newEnv(t)
	e.mkTask(t, "保留策略")

	// 造 3 份定时包 + 2 份手动包，各自由 store 记录。
	mk := func(kind string) string {
		res, err := e.mgr.Create(kind)
		if err != nil {
			t.Fatalf("生成 %s: %v", kind, err)
		}
		id, err := e.store.Begin(kind)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.store.Finish(id, res); err != nil {
			t.Fatal(err)
		}
		// 拉开 created_at，让「最近 N 份」有确定的排序。
		time.Sleep(1100 * time.Millisecond)
		return id
	}
	auto1 := mk(backup.KindScheduled)
	auto2 := mk(backup.KindScheduled)
	auto3 := mk(backup.KindScheduled)
	man1 := mk(backup.KindManual)
	man2 := mk(backup.KindManual)

	removed, err := e.store.Prune(2)
	if err != nil {
		t.Fatalf("清理: %v", err)
	}
	if len(removed) != 1 || removed[0] != auto1 {
		t.Fatalf("被清理的 = %v, 期望只有最早的那份定时包 %s", removed, auto1)
	}

	// 定时包剩 2 份，手动包一份没动。
	for _, id := range []string{auto2, auto3, man1, man2} {
		if _, err := e.store.Get(id); err != nil {
			t.Fatalf("记录 %s 被误删: %v", id, err)
		}
	}
	if _, err := e.store.Get(auto1); err == nil {
		t.Fatal("最早那份定时包仍在")
	}
}

func TestPruneKeepsRecordWhenFileUndeletable(t *testing.T) {
	e := newEnv(t)
	res, err := e.mgr.Create(backup.KindScheduled)
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.store.Begin(backup.KindScheduled)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Finish(id, res); err != nil {
		t.Fatal(err)
	}

	// 把文件锁住不现实跨平台，改为把 file_name 指向一个目录：
	// os.Remove 对非空目录会失败，正好模拟「删不掉」。
	other := e.mkTask(t, "占位")
	_ = other
	dir := filepath.Join(e.bdir, "occupied")
	if err := os.MkdirAll(filepath.Join(dir, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pools.Write().Exec(
		`UPDATE backup_runs SET file_name = ? WHERE id = ?`, "occupied", id); err != nil {
		t.Fatal(err)
	}

	// keep=0 会让它进入清理范围。
	if _, err := e.store.Prune(0); err != nil {
		t.Fatalf("清理: %v", err)
	}
	if _, err := e.store.Get(id); err != nil {
		t.Fatalf("文件删不掉时不应删除记录（否则文件变孤儿）: %v", err)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	e := newEnv(t)

	st, err := e.store.Settings()
	if err != nil {
		t.Fatalf("读默认设置: %v", err)
	}
	if st.Enabled || st.DailyAt != "03:00" || st.Keep != 7 {
		t.Fatalf("默认设置 = %+v，与迁移里的初始行不一致", st)
	}

	want := backup.Settings{Enabled: true, DailyAt: "04:30", Keep: 14}
	if err := e.store.SaveSettings(want); err != nil {
		t.Fatalf("保存: %v", err)
	}
	got, err := e.store.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.DailyAt != "04:30" || got.Keep != 14 {
		t.Fatalf("保存后 = %+v", got)
	}

	// 非法时间不该被静默纠正。
	if err := e.store.SaveSettings(backup.Settings{DailyAt: "25:00", Keep: 7}); err == nil {
		t.Fatal("25:00 竟然被接受了")
	}
	if err := e.store.SaveSettings(backup.Settings{DailyAt: "3:00", Keep: 7}); err == nil {
		t.Fatal("3:00 竟然被接受了（应要求 HH:MM）")
	}
	if err := e.store.SaveSettings(backup.Settings{DailyAt: "03:00", Keep: 0}); err == nil {
		t.Fatal("保留 0 份竟然被接受了")
	}

	// 失败之后设置仍是上一次成功的值，不能被半截写入污染。
	got, _ = e.store.Settings()
	if got.Keep != 14 {
		t.Fatalf("非法保存污染了已有设置: %+v", got)
	}
}

func TestDueAtUsesCalendarDay(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	st := backup.Settings{DailyAt: "03:00", Keep: 7}

	// 凌晨 1 点：今天的 3 点还没到。
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, loc)
	due := backup.DueAt(st, now, loc)
	if due.Format(time.RFC3339) != "2026-11-27T03:00:00+08:00" {
		t.Fatalf("due = %s", due.Format(time.RFC3339))
	}

	// 已经过了 3 点：排到明天。
	now = time.Date(2026, 11, 27, 4, 0, 0, 0, loc)
	due = backup.DueAt(st, now, loc)
	if due.Format(time.RFC3339) != "2026-11-28T03:00:00+08:00" {
		t.Fatalf("due = %s", due.Format(time.RFC3339))
	}

	// 正好是 3:00:00 那一刻：已经「到了」，排明天。否则会在同一秒内
	// 反复触发同一份备份。
	now = time.Date(2026, 11, 27, 3, 0, 0, 0, loc)
	due = backup.DueAt(st, now, loc)
	if due.Format(time.RFC3339) != "2026-11-28T03:00:00+08:00" {
		t.Fatalf("到点那一刻 due = %s，应排到明天", due.Format(time.RFC3339))
	}
}
