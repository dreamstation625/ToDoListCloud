package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// RotatingWriter 按大小轮转日志文件。
//
// 自实现而不依赖 logrotate，是因为 Windows 上没有等价机制，
// 而自托管二进制长期运行必须自己管住日志体积。
type RotatingWriter struct {
	mu       sync.Mutex
	dir      string
	prefix   string
	maxBytes int64
	backups  int

	file *os.File
	size int64

	// closed 一旦置位就再也不重新打开文件。
	//
	// 没有这个标志时 Close 是无效的：Write 里有 `if w.file == nil { 重新打开 }`，
	// 于是「关闭 → 写下一行日志 → 文件又被打开」。恢复流程正好踩在这里
	// ——它要关掉日志才能 rename 数据目录，而它自己正在写日志，
	// 请求中间还夹着访问日志。结果就是关了个寂寞，rename 依旧
	// Access is denied。
	//
	// 置位后 Write 变成丢弃（返回成功，不报错）：日志丢了总比
	// 数据换不过去好，而且这段时间的日志已经由调用方改走控制台。
	closed bool
}

// NewRotatingWriter 创建轮转写入器。maxBytes 为单文件上限，backups 为保留份数。
func NewRotatingWriter(dir, prefix string, maxBytes int64, backups int) (*RotatingWriter, error) {
	if maxBytes <= 0 {
		maxBytes = 20 << 20
	}
	if backups < 1 {
		backups = 5
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建日志目录: %w", err)
	}

	w := &RotatingWriter{dir: dir, prefix: prefix, maxBytes: maxBytes, backups: backups}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingWriter) path() string {
	return filepath.Join(w.dir, w.prefix+".log")
}

func (w *RotatingWriter) open() error {
	f, err := os.OpenFile(w.path(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("打开日志文件: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.file = f
	w.size = info.Size()
	return nil
}

// Write 实现 io.Writer。超过上限时先轮转再写。
func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	// 已关闭就丢弃。不要重新打开，也不要报错：调用方可能正是在
	// 切换数据根的路径上，一个错误会掩盖真正的原因。
	if w.closed {
		return len(p), nil
	}

	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}

	if w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotate(); err != nil {
			// 轮转失败时继续写入当前文件，避免日志彻底丢失。
			// 体积在此后由下一次轮转尝试收敛。
			_ = err
		}
	}

	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

// rotate 把当前文件改名为带序号的备份，并丢弃超出保留份数的旧文件。
func (w *RotatingWriter) rotate() error {
	if w.file != nil {
		if err := w.file.Sync(); err != nil {
			return err
		}
		if err := w.file.Close(); err != nil {
			return err
		}
		w.file = nil
	}

	// 依次后移：.log.4 -> .log.5，...，.log -> .log.1
	for i := w.backups - 1; i >= 1; i-- {
		from := fmt.Sprintf("%s.%d", w.path(), i)
		to := fmt.Sprintf("%s.%d", w.path(), i+1)
		if _, err := os.Stat(from); err == nil {
			_ = os.Remove(to)
			if err := os.Rename(from, to); err != nil {
				return err
			}
		}
	}

	if err := os.Rename(w.path(), w.path()+".1"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return w.open()
}

// Close 同步并关闭当前文件。
//
// 关闭之后 Write 变成丢弃，**不会**重新打开文件。这条语义是
// 数据根切换的前提：Windows 上目录里有任何打开的文件就无法 rename，
// 而「关闭后又被下一行日志打开」会让关闭完全失效。
func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Sync()
	if cerr := w.file.Close(); err == nil {
		err = cerr
	}
	w.file = nil
	return err
}

// NewLogger 创建同时写文件和控制台的 logger。
// 无控制台（例如作为 Windows 服务运行）时只写文件。
func NewLogger(dir, prefix string, maxBytes int64, backups int, level slog.Level) (*slog.Logger, io.Closer, error) {
	rw, err := NewRotatingWriter(dir, prefix, maxBytes, backups)
	if err != nil {
		return nil, nil, err
	}

	var out io.Writer = rw
	if hasConsole() {
		out = io.MultiWriter(rw, os.Stderr)
	}

	h := slog.NewTextHandler(out, &slog.HandlerOptions{Level: level})
	return slog.New(h), rw, nil
}

// RetainedFiles 列出当前目录中该前缀的日志文件，供诊断命令使用。
func (w *RotatingWriter) RetainedFiles() ([]string, error) {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if len(name) >= len(w.prefix) && name[:len(w.prefix)] == w.prefix {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}
