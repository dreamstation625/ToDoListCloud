package attachment_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/attachment"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

type env struct {
	store   *attachment.Store
	tasks   *task.Store
	pools   *db.Pools
	dir     string
	tempDir string
	taskID  string
	title   string
}

func newEnv(t *testing.T) *env {
	t.Helper()

	dir := t.TempDir()
	attDir := filepath.Join(dir, "attachments")
	tempDir := filepath.Join(dir, "tmp")
	for _, d := range []string{attDir, tempDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	pools, err := db.Open(db.Options{Path: filepath.Join(dir, "app.sqlite"), ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      filepath.Join(dir, "app.sqlite"),
		SnapshotDir: filepath.Join(dir, "snapshots"),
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

	tsk := task.NewStore(pools)
	created, err := tsk.Create(task.CreateInput{Title: "带附件的任务"})
	if err != nil {
		t.Fatalf("建任务: %v", err)
	}

	return &env{
		store: attachment.NewStore(pools, attachment.Options{
			AttachmentsDir: attDir,
			TempDir:        tempDir,
			MaxBytes:       1 << 20, // 1 MiB，便于测超限
		}),
		tasks:   tsk,
		pools:   pools,
		dir:     attDir,
		tempDir: tempDir,
		taskID:  created.ID,
		title:   created.Title,
	}
}

// upload 是测试用的上传助手。
func (e *env) upload(t *testing.T, name, declared string, content []byte) attachment.Attachment {
	t.Helper()
	a, err := e.store.Upload(attachment.UploadInput{
		TaskID:   e.taskID,
		Name:     name,
		Declared: declared,
		Size:     int64(len(content)),
		Content:  bytes.NewReader(content),
	})
	if err != nil {
		t.Fatalf("上传 %s: %v", name, err)
	}
	return a
}

func errOf(err error) error { return err }

// TestUploadWritesFileAndRecord 确认正常上传的落盘位置与记录一致。
func TestUploadWritesFileAndRecord(t *testing.T) {
	e := newEnv(t)
	content := []byte("hello attachment")
	a := e.upload(t, "笔记.txt", "text/plain", content)

	if a.Name != "笔记.txt" {
		t.Fatalf("文件名应保持原样，得到 %q", a.Name)
	}
	if a.MediaType != "text/plain" {
		t.Fatalf("媒体类型应为 text/plain，得到 %q", a.MediaType)
	}
	if a.SizeBytes != int64(len(content)) {
		t.Fatalf("大小应为 %d，得到 %d", len(content), a.SizeBytes)
	}
	sum := sha256.Sum256(content)
	if a.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("哈希不符")
	}
	if a.PreviewState != "ready" {
		t.Fatalf("纯文本应可直接预览，得到 %q", a.PreviewState)
	}

	// 文件必须真的在，且在 sha256 分片目录下。
	key := attachment.StorageKey(a.ID, a.SHA256, a.Name)
	got, err := os.ReadFile(e.store.RelPath(key))
	if err != nil {
		t.Fatalf("读取落盘文件: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("落盘内容与上传内容不一致")
	}

	list, err := e.store.ListByTask(e.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("列表应只有刚上传的附件，得到 %d 条", len(list))
	}
}

// TestUploadRejectsOversize 确认超限被拒且不留下临时文件。
func TestUploadRejectsOversize(t *testing.T) {
	e := newEnv(t)
	// 声明大小未超限，但实际内容超限：只有边写边数的实现才能拦住。
	big := bytes.Repeat([]byte("x"), 1<<20+100)
	_, err := e.store.Upload(attachment.UploadInput{
		TaskID:  e.taskID,
		Name:    "大文件.bin",
		Size:    100, // 故意谎报
		Content: bytes.NewReader(big),
	})
	if got := apierr.CodeOf(err); got != apierr.AttachmentTooLarge {
		t.Fatalf("应返回 AttachmentTooLarge，得到 %v", err)
	}

	// 临时目录必须干净：失败的上传不能留下 .part 文件。
	entries, err := os.ReadDir(e.tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("失败上传残留了 %d 个临时文件", len(entries))
	}

	list, _ := e.store.ListByTask(e.taskID)
	if len(list) != 0 {
		t.Fatalf("失败上传不应产生记录，得到 %d 条", len(list))
	}
}

// TestUploadRejectsDuplicateName 确认同一任务下同名被拒。
//
// 附件区按名字展示，重名会让用户分不清点哪个，因此在写入时拦下。
func TestUploadRejectsDuplicateName(t *testing.T) {
	e := newEnv(t)
	e.upload(t, "同名.txt", "text/plain", []byte("first"))

	_, err := e.store.Upload(attachment.UploadInput{
		TaskID:  e.taskID,
		Name:    "同名.txt",
		Content: bytes.NewReader([]byte("second")),
	})
	if got := apierr.CodeOf(err); got != apierr.InvalidArgument {
		t.Fatalf("同名应被拒（InvalidArgument），得到 %v", err)
	}
	if err != nil && !strings.Contains(err.Error(), "同名") {
		t.Fatalf("错误信息应说明是同名冲突，得到 %v", err)
	}
}

// TestSameContentGetsSeparateFiles 确认相同内容的两次上传各占一份文件。
//
// 早期实现按 sha256 命名文件，storage_key 因此有 UNIQUE 约束，
// 同一份内容第二次上传会撞唯一约束而失败。要么引入跨任务共享
// 加引用计数，要么让每个附件独占一份。这里选了后者：个人实例里
// 重复上传同一文件的概率很低，而引用计数会引入「这份文件到底
// 还有没有人用」的判断，删任务时只要算错就变死链。
func TestSameContentGetsSeparateFiles(t *testing.T) {
	e := newEnv(t)
	content := []byte("same bytes")
	a1 := e.upload(t, "a.txt", "text/plain", content)
	a2 := e.upload(t, "b.txt", "text/plain", content)

	// 内容相同，sha256 必须相同（完整性校验与预览缓存都靠它）。
	if a1.SHA256 != a2.SHA256 {
		t.Fatal("相同内容应得到相同哈希")
	}
	if a1.ID == a2.ID {
		t.Fatal("两次上传应是两条独立记录")
	}

	// 但存储键不同：各占一份文件。
	k1 := attachment.StorageKey(a1.ID, a1.SHA256, a1.Name)
	k2 := attachment.StorageKey(a2.ID, a2.SHA256, a2.Name)
	if k1 == k2 {
		t.Fatalf("两个附件不应共用同一个存储键: %q", k1)
	}
	for _, k := range []string{k1, k2} {
		if _, err := os.Stat(e.store.RelPath(k)); err != nil {
			t.Fatalf("文件应存在 %s: %v", k, err)
		}
	}
}

// TestNormalizeNameStripsPath 确认文件名里的路径被剥掉。
//
// 浏览器在畸形 multipart 头里可能带出整条路径，直接当文件名用
// 会跳出附件目录。
func TestNormalizeNameStripsPath(t *testing.T) {
	e := newEnv(t)
	a := e.upload(t, "../../etc/passwd", "text/plain", []byte("x"))
	if a.Name != "passwd" {
		t.Fatalf("应只剩最后一段，得到 %q", a.Name)
	}
	// 落盘路径必须在附件目录之内。
	key := attachment.StorageKey(a.ID, a.SHA256, a.Name)
	if strings.Contains(key, "..") {
		t.Fatalf("存储键不应含 ..，得到 %q", key)
	}
}

// TestUploadRejectsDeletedTask 确认回收站里的任务不能加附件。
func TestUploadRejectsDeletedTask(t *testing.T) {
	e := newEnv(t)
	cur, err := e.tasks.Get(e.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tasks.Delete(e.taskID, cur.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}

	_, err = e.store.Upload(attachment.UploadInput{
		TaskID:  e.taskID,
		Name:    "x.txt",
		Content: bytes.NewReader([]byte("x")),
	})
	if got := apierr.CodeOf(err); got != apierr.InvalidArgument {
		t.Fatalf("回收站任务加附件应被拒，得到 %v", err)
	}
}

// TestMediaTypeFallback 确认扩展名给不出类型时退回内容嗅探。
func TestMediaTypeFallback(t *testing.T) {
	e := newEnv(t)
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 100))
	// 扩展名是 .dat，mime 库不认识，只能靠嗅探。
	a := e.upload(t, "图片.dat", "application/octet-stream", png)
	if a.MediaType != "image/png" {
		t.Fatalf("应嗅探出 image/png，得到 %q", a.MediaType)
	}
	if a.PreviewState != "ready" {
		t.Fatalf("图片应可直接预览，得到 %q", a.PreviewState)
	}
}

// TestOfficeIsPending 确认三种 Office 格式进入待转换状态而不是 unsupported。
func TestOfficeIsPending(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"报告.docx", "表格.xlsx", "演示.pptx"} {
		a := e.upload(t, name, "", []byte("PK\x03\x04fake"))
		if a.PreviewState != "pending" {
			t.Fatalf("%s 应进入 pending，得到 %q", name, a.PreviewState)
		}
	}
}

// TestCountReferences 确认正文引用计数。
func TestCountReferences(t *testing.T) {
	body := "看这张 ![图](attachment://abc123) 和再引用一次 ![图](attachment://abc123)"
	if got := attachment.CountReferences(body, "abc123"); got != 2 {
		t.Fatalf("应数到 2 处引用，得到 %d", got)
	}
	if got := attachment.CountReferences(body, "nope"); got != 0 {
		t.Fatalf("不存在的引用应为 0，得到 %d", got)
	}
	if got := attachment.CountReferences("", "abc123"); got != 0 {
		t.Fatalf("空正文应为 0，得到 %d", got)
	}
}

// TestPurgeWithAttachments 是这次修复的核心回归。
//
// 原实现的 Purge 里写的是 `UPDATE attachments SET task_id = NULL`，
// 而 0001 建表时该列是 NOT NULL，实测必然失败：
//
//	constraint failed: NOT NULL constraint failed: attachments.task_id (1299)
//
// 也就是说「彻底删除一条带附件的任务」这一步根本走不通。
// 0003 放宽了该约束，并补写 deleted_at，让回收有据可依。
func TestPurgeWithAttachments(t *testing.T) {
	e := newEnv(t)
	a := e.upload(t, "要清理的.txt", "text/plain", []byte("bye"))

	// 接线：任务彻底删除后由附件包回收物理文件。
	e.tasks.SetReclaimHook(func(keys []string) {
		if _, errs := e.store.Reclaim(keys); len(errs) > 0 {
			t.Errorf("回收失败: %v", errs)
		}
	})

	cur, err := e.tasks.Get(e.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tasks.Delete(e.taskID, cur.Version); err != nil {
		t.Fatalf("删除任务: %v", err)
	}

	key := attachment.StorageKey(a.ID, a.SHA256, a.Name)
	path := e.store.RelPath(key)

	// 进回收站阶段：文件必须还在，附件记录也还在（只是 task_id 置空了）。
	// 这是 AC-13「任务彻底删除前附件保持可预览」的前提。
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("任务在回收站时文件不应被删: %v", err)
	}

	if err := e.tasks.Purge(e.taskID); err != nil {
		t.Fatalf("彻底删除带附件的任务不应失败: %v", err)
	}

	// 彻底删除之后：文件必须没了。
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("彻底删除后文件应被清理，stat err = %v", err)
	}
	// 记录也应没了。
	var n int
	if err := e.pools.Read().QueryRow(`SELECT COUNT(*) FROM attachments WHERE id = ?`, a.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("彻底删除后不应残留附件记录，得到 %d 条", n)
	}
}

// TestSharedContentDoesNotCrossDelete 确认删掉一个任务不会碰到别的任务的附件。
//
// 两个任务上传了同一份内容（sha256 相同）。因为存储键带附件 id，
// 它们是两份独立文件，删其中一个只影响自己。
func TestSharedContentDoesNotCrossDelete(t *testing.T) {
	e := newEnv(t)
	content := []byte("shared content")

	a1 := e.upload(t, "第一份.txt", "text/plain", content)

	// 第二个任务传同一份内容。
	other, err := e.tasks.Create(task.CreateInput{Title: "另一个任务"})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := e.store.Upload(attachment.UploadInput{
		TaskID:   other.ID,
		Name:     "第二份.txt",
		Declared: "text/plain",
		Size:     int64(len(content)),
		Content:  bytes.NewReader(content),
	})
	if err != nil {
		t.Fatalf("第二次上传: %v", err)
	}

	e.tasks.SetReclaimHook(func(keys []string) {
		_, _ = e.store.Reclaim(keys)
	})

	cur, _ := e.tasks.Get(e.taskID)
	if err := e.tasks.Delete(e.taskID, cur.Version); err != nil {
		t.Fatal(err)
	}
	if err := e.tasks.Purge(e.taskID); err != nil {
		t.Fatalf("彻底删除: %v", err)
	}

	// 第一个任务的文件应被清理。
	k1 := attachment.StorageKey(a1.ID, a1.SHA256, a1.Name)
	if _, err := os.Stat(e.store.RelPath(k1)); !os.IsNotExist(err) {
		t.Fatalf("被彻底删除的任务，其附件文件应清理，stat err = %v", err)
	}
	// 第二个任务的文件必须完好无损。
	k2 := attachment.StorageKey(a2.ID, a2.SHA256, a2.Name)
	if _, err := os.Stat(e.store.RelPath(k2)); err != nil {
		t.Fatalf("另一个任务的同内容文件不该受影响: %v", err)
	}
}

// TestReclaimIgnoresMissingFile 确认文件已不存在时不报错也不 panic。
func TestReclaimIgnoresMissingFile(t *testing.T) {
	e := newEnv(t)
	// 没有任何记录引用这个 key，且文件本来就不存在。
	removed, errs := e.store.Reclaim([]string{"ab/deadbeef.txt"})
	if len(errs) > 0 {
		t.Fatalf("文件不存在不算错误: %v", errs)
	}
	_ = removed
}

// TestDeleteIsSoftAndHidesFromList 确认移除附件是软删除，列表立即不显示。
func TestDeleteIsSoftAndHidesFromList(t *testing.T) {
	e := newEnv(t)
	a := e.upload(t, "待移除.txt", "text/plain", []byte("tmp"))

	if err := e.store.Delete(a.ID); err != nil {
		t.Fatalf("移除附件: %v", err)
	}

	list, err := e.store.ListByTask(e.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("移除后列表应为空，得到 %d 条", len(list))
	}

	// 但记录还在：正文可能还引用它，且任务恢复需要文件可用。
	key := attachment.StorageKey(a.ID, a.SHA256, a.Name)
	if _, err := os.Stat(e.store.RelPath(key)); err != nil {
		t.Fatalf("软删除不应立即删文件: %v", err)
	}
}

// TestGetHidesDeleted 回归：已移除的附件不能再被取到。
//
// 原缺陷：Delete 只写 deleted_at（软删除），但 Get 的 SQL 没有
// `deleted_at IS NULL` 条件。表现是 DELETE 返回 204 之后 GET 依然
// 200 且能拿到文件——用户以为删掉了，实际随时还能下载。
// 对「移除附件」这种带隐私预期的操作，这是权限层面的漏洞，
// 不是「行为不一致」这种轻描淡写的小问题。
func TestGetHidesDeleted(t *testing.T) {
	e := newEnv(t)
	a := e.upload(t, "要删掉的.txt", "text/plain", []byte("秘密"))

	if _, _, err := e.store.Get(a.ID); err != nil {
		t.Fatalf("删除前应能读到: %v", err)
	}

	if err := e.store.Delete(a.ID); err != nil {
		t.Fatalf("移除附件: %v", err)
	}

	_, _, err := e.store.Get(a.ID)
	if got := apierr.CodeOf(err); got != apierr.AttachmentNotFound {
		t.Fatalf("移除后 Get 应返回 AttachmentNotFound，得到 code=%v err=%v", got, err)
	}

	// 再删一次也应当是「不存在」，不能因为 deleted_at 已写就静默成功。
	if err := e.store.Delete(a.ID); apierr.CodeOf(err) != apierr.AttachmentNotFound {
		t.Fatalf("重复移除应返回 AttachmentNotFound，得到 %v", err)
	}
}

// TestGetMissing 确认取不存在的附件返回附件专用错误码。
func TestGetMissing(t *testing.T) {
	e := newEnv(t)
	_, _, err := e.store.Get("nope")
	if got := apierr.CodeOf(err); got != apierr.AttachmentNotFound {
		t.Fatalf("应返回 AttachmentNotFound，得到 %v", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatal("不应把业务错误混成文件系统错误")
	}
}

// fakePauser 模拟备份门控：blocked 为真时 Allow 会一直等。
type fakePauser struct {
	mu       sync.Mutex
	blocked  bool
	released chan struct{}
	entered  chan struct{}
}

func (p *fakePauser) Allow() func() {
	p.mu.Lock()
	blocked := p.blocked
	if !blocked {
		p.mu.Unlock()
		return func() {}
	}
	p.mu.Unlock()

	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.released
	return func() {}
}

// TestReclaimWaitsForBackup 验证备份期间物理删除被挡住。
//
// 这条不能只看「Reclaim 返回了 removed=0」：那也可能是文件本来就不存在。
// 必须确认它**确实卡住了**，并且在放行之后真的删掉了文件。
func TestReclaimWaitsForBackup(t *testing.T) {
	e := newEnv(t)
	s := e.store

	// 造一条没有记录引用的孤儿文件。
	key := "ab/orphan.txt"
	full := s.RelPath(key)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &fakePauser{blocked: true, released: make(chan struct{}), entered: make(chan struct{}, 1)}
	s.SetPauser(p)

	done := make(chan struct{})
	go func() {
		s.Reclaim([]string{key})
		close(done)
	}()

	// 期望：卡在「等备份结束」这一步。
	select {
	case <-p.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Reclaim 没有走到门控，可能绕过了暂停逻辑")
	}
	select {
	case <-done:
		t.Fatal("备份期间竟然删掉了文件")
	case <-time.After(80 * time.Millisecond):
	}

	close(p.released)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("放行后仍未完成清理")
	}

	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatal("放行后文件没有被删掉")
	}
}
