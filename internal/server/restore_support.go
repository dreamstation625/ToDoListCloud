package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/attachment"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
)

// newAttachmentStore 按给定配置新建附件存储。
//
// 抽成函数而不是在 reinitComponents 里内联：初始构造与恢复后重建
// 必须用完全一样的参数，否则会出现「恢复前上传的附件落在 A 目录、
// 恢复后去 B 目录找」这种极难发现的错位。
func newAttachmentStore(pools *db.Pools, cfg config.Config) *attachment.Store {
	return attachment.NewStore(pools, attachment.Options{
		AttachmentsDir: cfg.AttachmentsDir(),
		TempDir:        cfg.TempDir(),
		MaxBytes:       cfg.MaxUploadBytes,
	})
}

// ---- 文件系统小工具 ----
//
// 不在各处直接调 os.Rename/os.RemoveAll：恢复流程对这些动作的
// 失败后果特别敏感（数据目录被移到一半），集中在这里才能保证
// 每一处都有同样的错误包装与同样的日志上下文。

// renameDir 改名一个目录，目标已存在时报错而不是覆盖。
//
// Linux 上 os.Rename 换目录是原子的；Windows 上换目录也走 MoveFileEx，
// 但目标存在时会失败。这里不先删目标：先删就有了一段「两边都不在」
// 的窗口，而目标按理不该存在（带时间戳的名字）。
func renameDir(from, to string) error {
	if _, err := os.Stat(to); err == nil {
		return fmt.Errorf("目标目录已存在: %s", to)
	}
	return os.Rename(from, to)
}

func mkdirAll(dir string) error { return os.MkdirAll(dir, 0o755) }

func removeFile(p string) error { return os.Remove(p) }

func removeDirAll(dir string) error { return os.RemoveAll(dir) }

// copyDir 递归复制目录，保留文件内容与权限。
//
// 只用于「把解压出来的数据目录搬到最终位置」这类内部动作，
// 不处理符号链接（数据根下不应有），遇到就跳过并计入 skipped。
func copyDir(src, dst string) (skipped int, err error) {
	return skipped, filepath.Walk(src, func(p string, info os.FileInfo, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		if info.Mode()&os.ModeSymlink != 0 {
			skipped++
			return nil
		}
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			skipped++
			return nil
		}
		return copyOne(p, target, info.Mode().Perm())
	})
}

func copyOne(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ---- 恢复队列 ----

// preparedRestore 是一份已经通过预检、等待确认的备份。
type preparedRestore struct {
	ID string `json:"id"`
	// Dir 是解压出来的数据目录，确认后被整体换进数据根。
	Dir string `json:"-"`
	// Report 是预检结论，直接返回给前端做摘要展示。
	Summary RestoreSummary `json:"summary"`
	// ExpiresAt 之后自动清理。上传的包可能很大，不设过期会越攒越多。
	ExpiresAt time.Time `json:"expiresAt"`
	// UploadedAt
	UploadedAt time.Time `json:"uploadedAt"`
}

// RestoreSummary 是恢复前展示给用户的摘要。
type RestoreSummary struct {
	FileName           string           `json:"fileName"`
	FormatVersion      int              `json:"formatVersion"`
	AppVersion         string           `json:"appVersion"`
	CreatedAt          string           `json:"createdAt"`
	Kind               string           `json:"kind"`
	PackageBytes       int64            `json:"packageBytes"`
	Counts             map[string]int64 `json:"counts"`
	AttachmentFiles    int              `json:"attachmentFiles"`
	VerifiedFiles      int              `json:"verifiedFiles"`
	MissingAttachments []string         `json:"missingAttachments,omitempty"`
	// Warnings 是「能恢复但要知道」的事项：附件缺失、版本不同、
	// 渠道凭据需要重填。不阻断恢复，但必须在确认页上说出来。
	Warnings []string `json:"warnings"`
	// ExpiresAt 让前端能提示「这次上传 30 分钟内有效」。
	ExpiresAt string `json:"expiresAt"`
}

// restoreQueue 保存等待确认的恢复任务。
//
// 内存里存而不是落库：预检结果是临时态，进程重启后用户重新上传即可。
// 落库反而要处理「重启后磁盘上还有一堆解压目录」的清理问题。
type restoreQueue struct {
	items map[string]*preparedRestore
	ttl   time.Duration
}

func newRestoreQueue() *restoreQueue {
	return &restoreQueue{items: map[string]*preparedRestore{}, ttl: 30 * time.Minute}
}

func (q *restoreQueue) put(p *preparedRestore) {
	q.sweep()
	q.items[p.ID] = p
}

func (q *restoreQueue) get(id string) (*preparedRestore, bool) {
	p, ok := q.items[id]
	if !ok || time.Now().After(p.ExpiresAt) {
		return nil, false
	}
	return p, true
}

func (q *restoreQueue) remove(id string) {
	delete(q.items, id)
}

// sweep 清掉过期项并删掉它们的解压目录。
func (q *restoreQueue) sweep() {
	now := time.Now()
	for id, p := range q.items {
		if now.After(p.ExpiresAt) {
			_ = removeDirAll(p.Dir)
			delete(q.items, id)
		}
	}
}

// pending 返回未过期的项，用于列表接口。
func (q *restoreQueue) pending() []*preparedRestore {
	out := []*preparedRestore{}
	for _, p := range q.items {
		if time.Now().Before(p.ExpiresAt) {
			out = append(out, p)
		}
	}
	return out
}

// errNoRestore 表示确认时那份预检结果已经不存在（过期或被用掉了）。
func errNoRestore() error {
	return apierr.New(apierr.RestorePrecheckFailed,
		"恢复任务已过期或已被使用，请重新上传备份包")
}

var errRestoreInProgress = errors.New("已有恢复在进行中")
