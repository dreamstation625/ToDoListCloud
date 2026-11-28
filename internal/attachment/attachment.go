// Package attachment 实现附件的写入、读取与回收。
//
// 三条硬约束决定了这里的写法：
//
//   - 文件先落在同卷临时目录，校验通过后才移动到最终路径，再提交数据库记录。
//     跨卷 rename 会失败，所以临时目录必须与附件目录同卷（都在数据目录下）。
//   - 正文引用以 attachment://<id> 形式出现，移除附件时靠它判断引用影响。
//   - 附件在任务进回收站时不删，只有任务被彻底删除才清理物理文件。
//     因此这里用 deleted_at 而不是立刻删记录：任务删除时把 task_id 置空并写
//     deleted_at，文件还在；恢复任务时按 storage_key 反查即可复用同一份文件。
package attachment

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// shardLen 是 sha256 十六进制串取前缀的长度，用作目录分片。
//
// 取 2 位得到 256 个目录：一个长期使用的个人实例按 25 GB 附件估算，
// 平均每目录不到 100 MB，单目录内文件数也可控。取 1 位会挤在 16 个目录里，
// 取 4 位又会让备份和清理多扫几百个空目录。
const shardLen = 2

// maxNameLen 是原始文件名的最大字符数。
//
// 按字符而不是字节：中文文件名 60 个字符在 UTF-8 下是 180 字节，
// 按字节限制会把正常的十几字中文名直接拒掉。
const maxNameLen = 120

// Attachment 是对外的附件描述。
type Attachment struct {
	ID           string `json:"id"`
	TaskID       string `json:"taskId"`
	Name         string `json:"name"`
	MediaType    string `json:"mediaType"`
	SizeBytes    int64  `json:"sizeBytes"`
	SHA256       string `json:"sha256"`
	PreviewState string `json:"previewState"`
	CreatedAt    string `json:"createdAt"`

	// 由调用方按部署信息填充，不是库里的列。
	URL        string `json:"url,omitempty"`
	PreviewURL string `json:"previewUrl,omitempty"`
}

// Store 提供附件的持久化与文件操作。
type Store struct {
	pools   Pools
	dir     string
	tempDir string
	maxSize int64
	// pause 在物理删除文件前取得读锁。备份流程会拿写锁，
	// 保证「取快照 + 打包附件」这段窗口里没有文件被删掉。
	//
	// 为 nil 时视为不暂停（测试里构造 Store 往往不关心这件事）。
	pause Pauser
}

// Pauser 是与备份门控对接的最小接口。
//
// 只声明 Allow() 而不是直接依赖 backup.Gate，是为了让 attachment 包
// 不认识 backup 包——两者互相 import 会成环（backup 要读附件目录索引，
// attachment 要暂停删除）。用接口把方向定成单向。
type Pauser interface {
	// Allow 返回一个释放函数；在备份进行期间它会阻塞到备份结束。
	Allow() func()
}

// Pools 是附件包对连接池的最小依赖。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Options 是构造 Store 需要的配置。
type Options struct {
	AttachmentsDir string
	TempDir        string
	MaxBytes       int64
	// Pause 可选。给定后在删除物理文件前先等备份结束。
	Pause Pauser
}

// NewStore 构造附件存储。
func NewStore(pools Pools, opt Options) *Store {
	return &Store{
		pools:   pools,
		dir:     opt.AttachmentsDir,
		tempDir: opt.TempDir,
		maxSize: opt.MaxBytes,
		pause:   opt.Pause,
	}
}

// SetPauser 在 Store 构造后接上门控。
// 构造顺序上 Server 要先有附件存储才能建备份管理器，所以只能用 setter。
func (s *Store) SetPauser(p Pauser) { s.pause = p }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// StorageKey 决定文件在附件目录下的位置。
//
// 按 sha256 分片，但文件名带附件 id：早期版本只用 sha256 做键，
// 结果是 storage_key 有 UNIQUE 约束，两个任务上传同一份内容会在
// 写入时直接失败（除非引入跨任务共享 + 引用计数）。个人实例里
// 重复上传同一文件的概率很低，为它换来一套引用计数和「共享文件何时
// 才能删」的判断不值得——直接让每个附件各占一份文件，删除逻辑就只是
// 「删自己那一个」，没有歧义。
//
// sha256 仍用于两件事：完整性校验，以及 Office 预览缓存的定位。
func StorageKey(id, sum, name string) string {
	ext := sanitizeExt(path.Ext(name))
	return path.Join(sum[:shardLen], id+ext)
}

// sanitizeExt 只保留安全字符，避免用户上传的文件名带路径分隔符或控制字符
// 一路带进磁盘路径。
func sanitizeExt(ext string) string {
	if ext == "" || len(ext) > 12 {
		return ""
	}
	for _, r := range ext {
		if !(r == '.' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return ""
		}
	}
	return ext
}

// RelPath 返回 storage_key 对应的绝对路径。
func (s *Store) RelPath(key string) string {
	return filepath.Join(s.dir, filepath.FromSlash(key))
}

// normalizeName 清理原始文件名，只保留最后一段，去掉控制字符。
func normalizeName(name string) (string, error) {
	// 浏览器在畸形 multipart 头里可能带出整条路径，只取最后一段。
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)

	if name == "" || name == "." || name == "/" {
		return "", apierr.New(apierr.InvalidArgument, "文件名不能为空")
	}
	if n := len([]rune(name)); n > maxNameLen {
		return "", apierr.New(apierr.InvalidArgument, "文件名过长").
			WithFields(map[string]string{"name": fmt.Sprintf("最多 %d 个字符", maxNameLen)})
	}
	return name, nil
}

// detectMediaType 判定媒体类型。
//
// 优先看用户声明的 Content-Type，但它不可信：浏览器对不认识的类型
// 一律发 application/octet-stream，有些客户端干脆乱填。因此先按扩展名
// 取一份可靠结果，扩展名给不出时再退回快照内容嗅探。
func detectMediaType(declared, name string, head []byte) string {
	if t := mime.TypeByExtension(strings.ToLower(path.Ext(name))); t != "" {
		// mime 库会带上 charset 参数，统一裁掉，由响应头按需决定。
		if mt, _, err := mime.ParseMediaType(t); err == nil {
			return mt
		}
		return t
	}
	if declared != "" && declared != "application/octet-stream" {
		if mt, _, err := mime.ParseMediaType(declared); err == nil {
			return mt
		}
	}
	if len(head) > 0 {
		if t := http.DetectContentType(head); t != "" {
			if mt, _, err := mime.ParseMediaType(t); err == nil {
				return mt
			}
		}
	}
	return "application/octet-stream"
}

// Sniff 读取文件开头用于类型判定的字节数，够 http.DetectContentType 用即可。
const sniffLen = 512

// UploadInput 是上传附件的入参。
type UploadInput struct {
	TaskID   string
	Name     string
	Declared string
	Size     int64
	Content  io.Reader
	MaxBytes int64 // 覆盖 Store 的默认上限；0 表示用默认值
}

// Upload 流式写入一个附件并返回记录。
//
// 顺序是固定的：写临时文件 → 算哈希并校验大小 → 移动到最终路径 → 写记录。
// 任何一步失败都清理临时文件；移动到最终路径之后若记录写入失败，
// 也只删自己刚移过去的文件（前提是没有别的记录引用它）。
func (s *Store) Upload(in UploadInput) (Attachment, error) {
	name, err := normalizeName(in.Name)
	if err != nil {
		return Attachment{}, err
	}

	limit := s.maxSize
	if in.MaxBytes > 0 {
		limit = in.MaxBytes
	}
	// 先用声明的大小快速拒绝，避免白写一遍大文件；
	// 但真正可信的是下面边写边数出来的字节数。
	if in.Size > limit {
		return Attachment{}, tooLarge(limit)
	}

	if err := os.MkdirAll(s.tempDir, 0o755); err != nil {
		return Attachment{}, fmt.Errorf("创建临时目录: %w", err)
	}
	tmp, err := os.CreateTemp(s.tempDir, "upload-*.part")
	if err != nil {
		return Attachment{}, fmt.Errorf("创建临时文件: %w", err)
	}
	tmpName := tmp.Name()
	// 正常路径下这个文件已被 rename 走，Remove 会失败（文件不存在），
	// 忽略即可；异常路径下它负责兜底清理。
	defer func() {
		tmp.Close()
		os.Remove(tmpName)
	}()

	h := sha256.New()
	// 多读 1 字节用来判断是否超限：LimitReader 到上限就停，
	// 分不清「刚好等于上限」和「远超上限」，多读一个字节就分得清了。
	written, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(in.Content, limit+1))
	if err != nil {
		return Attachment{}, fmt.Errorf("写入临时文件: %w", err)
	}
	if written > limit {
		return Attachment{}, tooLarge(limit)
	}
	if written == 0 {
		return Attachment{}, apierr.New(apierr.InvalidArgument, "文件内容为空")
	}
	if err := tmp.Sync(); err != nil {
		return Attachment{}, fmt.Errorf("落盘: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Attachment{}, fmt.Errorf("关闭临时文件: %w", err)
	}

	// 类型判定要读文件头，单独打开而不是回头 Seek 同一个句柄：
	// 上面已经 Close 了，句柄状态不值得为了让代码短一点去维护。
	head := make([]byte, sniffLen)
	if f, err := os.Open(tmpName); err == nil {
		n, _ := io.ReadFull(f, head)
		head = head[:n]
		f.Close()
	}
	mediaType := detectMediaType(in.Declared, name, head)

	sum := hex.EncodeToString(h.Sum(nil))
	a := Attachment{
		ID:           idgen.New(),
		TaskID:       in.TaskID,
		Name:         name,
		MediaType:    mediaType,
		SizeBytes:    written,
		SHA256:       sum,
		PreviewState: initialPreviewState(mediaType),
		CreatedAt:    now(),
	}
	key := StorageKey(a.ID, sum, name)
	dst := s.RelPath(key)

	// 目标是 attachment id 命名的，不会与别的附件撞车，直接搬过去。
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return Attachment{}, fmt.Errorf("创建附件目录: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return Attachment{}, fmt.Errorf("移动附件到最终路径: %w", err)
	}
	if err := os.Chmod(dst, 0o640); err != nil {
		return Attachment{}, fmt.Errorf("设置附件权限: %w", err)
	}

	if err := s.insert(a, key); err != nil {
		// 记录没写成就把刚搬过去的文件删掉，避免留下无记录的孤儿文件。
		_ = os.Remove(dst)
		return Attachment{}, err
	}
	return a, nil
}

// initialPreviewState 给出附件创建时的预览状态。
//
// 浏览器原生能显示的格式直接标 ready，不需要任何转换进程；
// 需要转换的标 pending，由转换作业推进；明确不支持的标 unsupported。
func initialPreviewState(mediaType string) string {
	switch {
	case strings.HasPrefix(mediaType, "image/"),
		strings.HasPrefix(mediaType, "audio/"),
		strings.HasPrefix(mediaType, "video/"),
		mediaType == "text/plain",
		mediaType == "text/markdown",
		mediaType == "application/pdf":
		return "ready"
	case mediaType == "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		mediaType == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		mediaType == "application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return "pending"
	default:
		return "unsupported"
	}
}

func tooLarge(limit int64) error {
	return apierr.New(apierr.AttachmentTooLarge,
		fmt.Sprintf("文件超过 %d MiB 上限", limit/(1024*1024))).
		WithFields(map[string]string{"size": fmt.Sprintf("最大 %d 字节", limit)})
}

// insert 写入附件记录。
func (s *Store) insert(a Attachment, storageKey string) error {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	// 任务必须存在且未删除：往回收站里的任务挂附件会让恢复后的引用变得难以追踪。
	var deleted sql.NullString
	err = tx.QueryRow(`SELECT deleted_at FROM tasks WHERE id = ?`, a.TaskID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.TaskNotFound, "任务不存在")
	}
	if err != nil {
		return fmt.Errorf("读取任务: %w", err)
	}
	if deleted.Valid {
		return apierr.New(apierr.InvalidArgument, "回收站中的任务不能添加附件")
	}

	_, err = tx.Exec(`
		INSERT INTO attachments
			(id, task_id, name, storage_key, media_type, size_bytes, sha256, preview_state, preview_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`,
		a.ID, a.TaskID, a.Name, storageKey, a.MediaType, a.SizeBytes, a.SHA256, a.PreviewState, a.CreatedAt)
	if err != nil {
		// storage_key 带附件 id，不会撞车；能撞的只有
		// uq_attachments_task_name（同一任务下同名未删除）。按列名判断，
		// 不要笼统匹配 "UNIQUE constraint failed"——那样任何唯一索引
		// 冲突都会被解释成「同名」，排查时会被误导。
		if strings.Contains(err.Error(), "uq_attachments_task_name") ||
			(strings.Contains(err.Error(), "UNIQUE constraint failed") &&
				strings.Contains(err.Error(), "attachments.name")) {
			return apierr.New(apierr.InvalidArgument, "同一任务下已有同名附件").
				WithFields(map[string]string{"name": "换一个文件名，或先移除已有的同名附件"})
		}
		return fmt.Errorf("写入附件记录: %w", err)
	}
	return tx.Commit()
}

// ListByTask 返回任务的全部未删除附件，按创建时间排。
func (s *Store) ListByTask(taskID string) ([]Attachment, error) {
	rows, err := s.pools.Read().Query(`
		SELECT id, IFNULL(task_id, ''), name, media_type, size_bytes, sha256, preview_state, created_at
		  FROM attachments
		 WHERE task_id = ? AND deleted_at IS NULL
		 ORDER BY created_at, name`, taskID)
	if err != nil {
		return nil, fmt.Errorf("查询附件: %w", err)
	}
	defer rows.Close()

	out := []Attachment{}
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.ID, &a.TaskID, &a.Name, &a.MediaType,
			&a.SizeBytes, &a.SHA256, &a.PreviewState, &a.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取附件行: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Get 按 id 取附件，同时返回 storage_key 供读取文件用。
//
// 已软删除的附件对普通读取不可见：任务进回收站后附件仍可预览，
// 那条路径由 trash 专用查询走，不受这里限制。
// Get 读取一条未删除的附件。
//
// 必须带 `deleted_at IS NULL`：Delete 是软删除（只写 deleted_at），
// 不过滤的话已移除的附件仍然能下载、能预览。实测现象是
// DELETE 返回 204 之后 GET 还回 200，用户以为删掉了、实际还拿得到。
// 对「移除附件」这种带隐私预期的操作，这属于权限层面的缺陷。
func (s *Store) Get(id string) (Attachment, string, error) {
	var (
		a   Attachment
		key string
	)
	err := s.pools.Read().QueryRow(`
		SELECT id, IFNULL(task_id, ''), name, storage_key, media_type, size_bytes, sha256, preview_state, created_at
		  FROM attachments
		 WHERE id = ? AND deleted_at IS NULL`, id).
		Scan(&a.ID, &a.TaskID, &a.Name, &key, &a.MediaType, &a.SizeBytes, &a.SHA256, &a.PreviewState, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, "", apierr.New(apierr.AttachmentNotFound, "附件不存在")
	}
	if err != nil {
		return Attachment{}, "", fmt.Errorf("读取附件: %w", err)
	}
	return a, key, nil
}

// OpenFile 打开附件的原始文件。
func (s *Store) OpenFile(key string) (*os.File, error) {
	f, err := os.Open(s.RelPath(key))
	if err != nil {
		if os.IsNotExist(err) {
			// 记录在而文件没了，是数据损坏而不是 404：
			// 归为 404 会让用户以为附件被删了，实际是磁盘出问题。
			return nil, fmt.Errorf("附件文件缺失: %s", key)
		}
		return nil, err
	}
	return f, nil
}

// Delete 移除一个附件记录。
//
// 走软删除而不是直接删：正文里可能还引用着它，且任务恢复需要文件还在。
// 物理文件由 Reclaim 在记录被真正清掉后回收。
func (s *Store) Delete(id string) error {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	var taskID sql.NullString
	err = tx.QueryRow(`SELECT task_id FROM attachments WHERE id = ? AND deleted_at IS NULL`, id).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.AttachmentNotFound, "附件不存在")
	}
	if err != nil {
		return fmt.Errorf("读取附件: %w", err)
	}

	if _, err := tx.Exec(`UPDATE attachments SET deleted_at = ? WHERE id = ?`, now(), id); err != nil {
		return fmt.Errorf("标记附件删除: %w", err)
	}
	return tx.Commit()
}
