package backup

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Pools 是备份包对连接池的最小依赖。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Options 是构造 Manager 需要的配置。
type Options struct {
	Pools Pools
	// DataDir 是数据根。附件目录、临时目录也在它下面。
	DataDir string
	// AttachmentsDir 是原始附件目录。
	AttachmentsDir string
	// TempDir 是与附件同卷的临时目录。
	TempDir string
	// BackupDir 是备份包落地目录。
	BackupDir string
	// AppVersion 写进清单，恢复前用于提示跨版本差异。
	AppVersion string
	// Gate 用来在备份期间暂停附件物理删除。
	Gate *Gate
	// Now 可注入，便于测试时间相关行为。
	Now func() time.Time
}

// Manager 负责备份的生成、校验、发布、保留与删除。
type Manager struct {
	pools   Pools
	dataDir string
	attach  string
	temp    string
	dir     string
	version string
	gate    *Gate
	now     func() time.Time
}

// NewManager 构造备份管理器。
func NewManager(opt Options) *Manager {
	now := opt.Now
	if now == nil {
		now = time.Now
	}
	gate := opt.Gate
	if gate == nil {
		gate = NewGate()
	}
	return &Manager{
		pools:   opt.Pools,
		dataDir: opt.DataDir,
		attach:  opt.AttachmentsDir,
		temp:    opt.TempDir,
		dir:     opt.BackupDir,
		version: opt.AppVersion,
		gate:    gate,
		now:     now,
	}
}

// Gate 暴露门控，供附件清理方在删文件前取得读锁。
func (m *Manager) Gate() *Gate { return m.gate }

// BackupDir 返回备份包目录。
func (m *Manager) BackupDir() string { return m.dir }

// Result 是一次备份生成的结果。
type Result struct {
	FileName  string
	Path      string
	SizeBytes int64
	SHA256    string
	Manifest  Manifest
}

// Create 生成一份备份包。
//
// 流程按顺序做这些事，每一步的顺序都有原因：
//
//  1. **先暂停物理删除**，再取数据库快照。反过来的话，两次动作之间
//     有窗口能删掉一个刚被快照索引到的附件。
//  2. **VACUUM INTO** 到一个临时库文件。这一步由 SQLite 在内部读事务里
//     完成，输出的是已 checkpoint、自包含的库文件——直接拷 app.sqlite
//     在 WAL 模式下会丢最近提交的页。
//  3. 从快照库里读附件索引（不是从活库）。活库在上一步之后可能又变了，
//     用活库的索引会让「包里的数据库」与「包里的附件」对不上。
//  4. 逐个读附件、写 zip、重算哈希。
//  5. 写清单，关闭，校验，再 rename 到正式位置。
func (m *Manager) Create(kind string) (Result, error) {
	started := m.now().UTC()

	release := m.gate.Pause()
	defer release()

	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return Result{}, fmt.Errorf("创建备份目录: %w", err)
	}
	if err := os.MkdirAll(m.temp, 0o755); err != nil {
		return Result{}, fmt.Errorf("创建临时目录: %w", err)
	}

	// 清理前的快照含实例凭据，使用仅当前账号可访问的临时目录。
	work, err := os.MkdirTemp(m.temp, "backup-snapshot-")
	if err != nil {
		return Result{}, fmt.Errorf("创建快照目录: %w", err)
	}
	defer os.RemoveAll(work)
	snapPath := filepath.Join(work, "app.sqlite")

	if err := m.snapshot(snapPath); err != nil {
		return Result{}, err
	}

	// 从快照库读索引与计数。只读打开，避免顺手把它写成另一个状态。
	snap, err := openReadOnly(snapPath)
	if err != nil {
		return Result{}, fmt.Errorf("打开快照: %w", err)
	}
	defer snap.Close()

	entries, err := readAttachmentIndex(snap)
	if err != nil {
		return Result{}, err
	}
	cnts, err := countsFrom(snap)
	if err != nil {
		return Result{}, err
	}

	name := PackageName(kind, started, m.version)
	arc, err := CreateArchive(m.temp, name)
	if err != nil {
		return Result{}, err
	}

	// 数据库本体作为第一个条目。
	dbEntry, err := addFile(arc, snapPath, databaseName, KindDatabase, "", "")
	if err != nil {
		arc.Abort()
		return Result{}, fmt.Errorf("打包数据库: %w", err)
	}
	files := []FileEntry{dbEntry}

	// 附件。
	attachFiles, missing, err := collectAttachments(m.attach, entries, arc)
	if err != nil {
		arc.Abort()
		return Result{}, err
	}
	files = append(files, attachFiles...)

	sortFiles(files)

	// 时间戳既在文件名里也在清单里，两者必须同一个值。中途再调一次
	// now() 会让「包名说 10:00、清单说 10:01」，排查时对不上。
	// 所以 name 在上面就由 started 算好，这里只复用。
	mf := Manifest{
		FormatVersion:      FormatVersion,
		AppVersion:         m.version,
		CreatedAt:          started.Format(time.RFC3339),
		Kind:               kind,
		Files:              files,
		Counts:             cnts,
		MissingAttachments: missing,
	}
	tmp, err := arc.Commit(mf)
	if err != nil {
		return Result{}, err
	}

	// 发布前先自校验：一个连自己都读不回来的包，不该出现在备份列表里。
	// 这一步的代价是重读一遍包（解压 + 算哈希），比「用户三个月后
	// 恢复时才发现包是坏的」便宜太多。
	if err := VerifyFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return Result{}, err
	}

	final, err := Publish(tmp, m.dir, name)
	if err != nil {
		_ = os.Remove(tmp)
		return Result{}, err
	}

	sum, size, err := hashFile(final)
	if err != nil {
		return Result{}, fmt.Errorf("计算包哈希: %w", err)
	}

	return Result{
		FileName:  name,
		Path:      final,
		SizeBytes: size,
		SHA256:    sum,
		Manifest:  mf,
	}, nil
}

// snapshot 用 SQLite 在线备份能力导出一致快照。
//
// VACUUM INTO 而不是 ATTACH + backup：现代 sqlite 驱动已支持前者，
// 它一句 SQL 就能拿到自包含库文件，且在内部读事务里完成，不需要
// 自己管分页循环。代价是它只能整库导出（没有增量），对单实例
// 25 GB 附件的规模完全够用——数据库本身通常只有几百 MB。
func (m *Manager) snapshot(target string) error {
	if _, err := m.pools.Write().Exec(`VACUUM INTO ?`, target); err != nil {
		return fmt.Errorf("导出数据库快照: %w", err)
	}
	return SanitizeCopy(target)
}

// SanitizeCopy 只用于备份副本和待恢复的隔离库。旧版 ZIP 可能保留有效会话、
// 通知凭据和含端点地址的错误记录。清理失败时禁止打包或切换到此库。
func SanitizeCopy(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: ensureLeadingSlash(abs), RawQuery: "mode=rw&_pragma=secure_delete(ON)&_pragma=journal_mode(DELETE)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("打开备份副本: %w", err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		"DELETE FROM sessions",
		"DELETE FROM notification_channels",
		"DELETE FROM push_subscriptions",
		"DELETE FROM push_deliveries",
		"UPDATE reminder_jobs SET last_error = NULL, last_response = NULL WHERE last_error IS NOT NULL OR last_response IS NOT NULL",
	} {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("清理备份中的实例数据: %w", err)
		}
	}
	var remaining bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions)
		OR EXISTS(SELECT 1 FROM notification_channels)
		OR EXISTS(SELECT 1 FROM push_subscriptions)`).Scan(&remaining); err != nil {
		return fmt.Errorf("核验备份清理结果: %w", err)
	}
	if remaining {
		return fmt.Errorf("备份副本中仍有会话或通知凭据")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// 重建副本，防止从闲置页或记录间隙读到已删除的凭据。
	if _, err := db.Exec("VACUUM"); err != nil {
		return fmt.Errorf("整理备份副本: %w", err)
	}
	return db.Close()
}

// addFile 把一个磁盘文件作为条目写进包里。
func addFile(arc *Archive, src, name, kind, attachmentID, storageKey string) (FileEntry, error) {
	f, err := os.Open(src)
	if err != nil {
		return FileEntry{}, err
	}
	defer f.Close()
	return arc.Add(name, kind, attachmentID, storageKey, f)
}
