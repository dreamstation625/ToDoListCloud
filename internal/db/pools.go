package db

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// Pools 持有读、写两个连接池。
//
// 写池只保留一个连接并携带 _txlock=immediate，保证写事务在 BEGIN 时就取写锁。
// 缺少这一项时，DEFERRED 事务会先以读者身份开启，写入时才尝试升级，
// 若期间有其他提交则直接返回 SQLITE_BUSY 且不触发 busy_timeout。
// 读池设置 query_only，避免误写，并允许多连接并发读取。
type Pools struct {
	write *sql.DB
	read  *sql.DB

	mu     sync.RWMutex
	dbPath string
	dsn    string
}

// Options 是打开连接池所需的参数。
type Options struct {
	// Path 是数据库文件路径。
	Path string
	// ReadConns 是读连接池上限，取值为 1 时会退化为单连接。
	ReadConns int
	// BusyTimeoutMS 是写冲突时的排队时长。
	BusyTimeoutMS int
}

// Open 创建读写连接池并验证关键 pragma 已生效。
func Open(opts Options) (*Pools, error) {
	opts = opts.withDefaults()
	p := &Pools{dbPath: opts.Path}

	if err := p.openLocked(opts); err != nil {
		return nil, err
	}
	return p, nil
}

// withDefaults 补齐零值参数。
//
// 单独抽出来是因为 Open 与 Reopen 都必须走它。曾经只有 Open 做了
// 这一步，Reopen 直接把调用方给的结构体透传下去：调用方只填了
// Path 和 ReadConns 时 BusyTimeoutMS 是 0，DSN 里就成了
// busy_timeout(0)，随后「校验 busy_timeout」必然失败。
//
// 这个 bug 的形态很难查：错误是「busy_timeout 未生效，实际为 0」，
// 看起来像 pragma 没被驱动接受，而真正的原因在一个不相干的字段上。
// 只有恢复流程真正跑起来才会撞到——静态检查与单元测试都覆盖不到。
func (o Options) withDefaults() Options {
	if o.ReadConns < 1 {
		o.ReadConns = 4
	}
	if o.BusyTimeoutMS <= 0 {
		o.BusyTimeoutMS = 5000
	}
	return o
}

func (p *Pools) openLocked(opts Options) error {
	// Windows 上 file:E:/x 会被解析成无效的 URI authority（E: 被当成主机名），
	// 必须写成 file:///E:/x。另外相对路径会按 URI 根解析成盘根目录下的路径，
	// 所以先转绝对路径。
	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return fmt.Errorf("解析数据库路径: %w", err)
	}
	path := filepath.ToSlash(abs)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	base := "file://" + path + "?_pragma=journal_mode(WAL)" +
		fmt.Sprintf("&_pragma=busy_timeout(%d)", opts.BusyTimeoutMS) +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=cache_size(-64000)" +
		"&_pragma=journal_size_limit(67108864)"

	writeDB, err := sql.Open("sqlite", base+"&_txlock=immediate")
	if err != nil {
		return fmt.Errorf("打开写连接池: %w", err)
	}
	// 单写连接：所有写入与后台作业共用，从结构上消除写-写冲突。
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	readDB, err := sql.Open("sqlite", base+"&_pragma=query_only(1)")
	if err != nil {
		writeDB.Close()
		return fmt.Errorf("打开读连接池: %w", err)
	}
	readDB.SetMaxOpenConns(opts.ReadConns)
	readDB.SetMaxIdleConns(opts.ReadConns)
	readDB.SetConnMaxLifetime(0)

	// 逐个确认关键配置真的落到了连接上，避免 DSN 参数拼错却静默降级。
	var journal, timeout, fk int
	var journalStr string
	if err := writeDB.QueryRow(`PRAGMA journal_mode`).Scan(&journalStr); err != nil {
		writeDB.Close()
		readDB.Close()
		return fmt.Errorf("校验 journal_mode: %w", err)
	}
	if err := writeDB.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		writeDB.Close()
		readDB.Close()
		return fmt.Errorf("校验 busy_timeout: %w", err)
	}
	if err := writeDB.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		writeDB.Close()
		readDB.Close()
		return fmt.Errorf("校验 foreign_keys: %w", err)
	}
	_ = journal
	if journalStr != "wal" {
		writeDB.Close()
		readDB.Close()
		return fmt.Errorf("journal_mode 未生效，实际为 %q", journalStr)
	}
	if timeout <= 0 {
		writeDB.Close()
		readDB.Close()
		return fmt.Errorf("busy_timeout 未生效，实际为 %d", timeout)
	}
	if fk != 1 {
		writeDB.Close()
		readDB.Close()
		return fmt.Errorf("foreign_keys 未生效，实际为 %d", fk)
	}

	p.write, p.read = writeDB, readDB
	return nil
}

// Write 返回写池。只应用于写入、迁移和需要事务的操作。
func (p *Pools) Write() *sql.DB {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.write
}

// Read 返回读池。列表、搜索和统计应使用它。
func (p *Pools) Read() *sql.DB {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.read
}

// Close 关闭两个池。读池先关，避免 query_only 连接挡住后续切换。
func (p *Pools) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	var firstErr error
	if p.read != nil {
		if err := p.read.Close(); err != nil {
			firstErr = err
		}
		p.read = nil
	}
	if p.write != nil {
		if err := p.write.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		p.write = nil
	}
	return firstErr
}

// Reopen 关闭现有连接并按新路径重开。恢复备份切换数据根时使用。
//
// 两步都可能失败，且失败后的状态必须可用：
//   - 关闭失败：句柄已部分关闭，调用方应视作「不可用」。
//   - 打开失败：此时池里没有任何句柄，返回错误让调用方决定
//     （恢复流程会据此回滚并重新打开旧路径）。
//
// 注意打开失败后 p.write/p.read 仍为 nil，再调一次 Reopen 是安全的：
// Close 对 nil 是空操作。
func (p *Pools) Reopen(opts Options) error {
	if err := p.Close(); err != nil {
		return err
	}
	if err := p.openLocked(opts.withDefaults()); err != nil {
		return err
	}
	return nil
}
