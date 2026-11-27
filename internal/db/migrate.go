package db

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migration 是一条按编号排序的迁移。
type Migration struct {
	Version int
	Name    string
	SQL     string
	// NoTx 表示该迁移不能放进事务（例如需要重建表并自行控制步骤）。
	NoTx bool
}

// LoadMigrations 读取内嵌的迁移文件。文件名形如 0001_init.sql。
func LoadMigrations() ([]Migration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("读取迁移目录: %w", err)
	}

	var out []Migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".sql")
		parts := strings.SplitN(base, "_", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("迁移文件名 %q 不符合 NNNN_name.sql", e.Name())
		}
		ver, err := strconv.Atoi(parts[0])
		if err != nil {
			return nil, fmt.Errorf("迁移文件 %q 的编号无效: %w", e.Name(), err)
		}
		body, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("读取迁移 %q: %w", e.Name(), err)
		}
		out = append(out, Migration{
			Version: ver,
			Name:    parts[1],
			SQL:     string(body),
			NoTx:    strings.Contains(string(body), "-- migrate:notx"),
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i := 1; i < len(out); i++ {
		if out[i].Version == out[i-1].Version {
			return nil, fmt.Errorf("迁移编号重复: %d", out[i].Version)
		}
	}
	return out, nil
}

// MigrateOptions 描述迁移所需的外部信息。
type MigrateOptions struct {
	// DBPath 是数据库文件路径，用于生成快照。
	DBPath string
	// SnapshotDir 是快照落地目录。
	SnapshotDir string
	// AppVersion 写入快照文件名，便于回退时确认对应版本。
	AppVersion string
	// SnapshotKeep 是快照保留份数。<=0 表示不清理。
	// 快照是一份完整的数据库副本，不设上限会随升级次数量无限膨胀，
	// 把数据盘吃满之后下一次迁移连快照都写不出来，反而堵死升级。
	SnapshotKeep int
	// Logf 用于输出进度，可为 nil。
	Logf func(format string, args ...any)
}

// MigrateResult 汇报本次迁移的结果。
type MigrateResult struct {
	Applied      []int
	SnapshotPath string
}

// Migrate 按顺序执行尚未应用的迁移。
//
// 存在待执行迁移时，先复制数据库文件（含 WAL 与 SHM）到快照目录，再执行迁移。
// 任一条失败即回滚该条并返回错误，调用方应据此拒绝启动。
func Migrate(p *Pools, opts MigrateOptions) (MigrateResult, error) {
	var res MigrateResult
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}

	migrations, err := LoadMigrations()
	if err != nil {
		return res, err
	}

	writeDB := p.Write()
	if err := ensureMigrationTable(writeDB); err != nil {
		return res, err
	}

	applied, err := appliedVersions(writeDB)
	if err != nil {
		return res, err
	}

	var pending []Migration
	for _, m := range migrations {
		if !applied[m.Version] {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return res, nil
	}

	// 有实质变更才做快照，避免每次启动都产生无用文件。
	snap, err := snapshotDatabase(writeDB, opts.DBPath, opts.SnapshotDir, opts.AppVersion, pending[0].Version)
	if err != nil {
		return res, fmt.Errorf("迁移前快照失败，已中止: %w", err)
	}
	res.SnapshotPath = snap
	logf("迁移前快照已生成: %s", snap)

	// 先轮转旧快照，再执行迁移：若迁移失败，本次这份快照一定还在，
	// 不会被清理逻辑误删（它是最新的一份，本身就在保留窗口内）。
	if opts.SnapshotKeep > 0 {
		removed, err := pruneSnapshots(opts.SnapshotDir, opts.SnapshotKeep)
		if err != nil {
			// 清理失败不影响迁移安全，只记一条日志，不阻断启动。
			logf("清理旧快照失败（不影响迁移）: %v", err)
		} else if len(removed) > 0 {
			logf("已清理 %d 份旧快照: %v", len(removed), removed)
		}
	}

	for _, m := range pending {
		logf("执行迁移 %04d_%s", m.Version, m.Name)
		if err := applyOne(writeDB, m); err != nil {
			return res, fmt.Errorf("迁移 %04d_%s 失败: %w（快照保留在 %s）", m.Version, m.Name, err, snap)
		}
		res.Applied = append(res.Applied, m.Version)
	}
	return res, nil
}

func ensureMigrationTable(db *sql.DB) error {
	const ddl = `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("创建迁移记录表: %w", err)
	}
	return nil
}

func appliedVersions(db *sql.DB) (map[int]bool, error) {
	rows, err := db.Query(`SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("读取已应用迁移: %w", err)
	}
	defer rows.Close()

	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

func applyOne(db *sql.DB, m Migration) error {
	if m.NoTx {
		if _, err := db.Exec(m.SQL); err != nil {
			return err
		}
		_, err := db.Exec(`INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
			m.Version, m.Name, time.Now().UTC().Format(time.RFC3339))
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(m.SQL); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
		m.Version, m.Name, time.Now().UTC().Format(time.RFC3339)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// snapshotDatabase 用 SQLite 在线备份能力取一致快照，导出为独立数据库文件。
// 相比直接拷贝文件，它不受并发写入影响，也不会因 WAL 未合并而丢数据。
func snapshotDatabase(db *sql.DB, dbPath, snapshotDir, appVersion string, nextVersion int) (string, error) {
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		return "", err
	}

	stamp := time.Now().Format("20060102-150405")
	name := fmt.Sprintf("pre-migrate-%s-v%s-before-%04d.sqlite", stamp, sanitizeVersion(appVersion), nextVersion)
	target := filepath.Join(snapshotDir, name)

	if _, err := db.Exec(`VACUUM INTO ?`, target); err != nil {
		return "", fmt.Errorf("VACUUM INTO 失败: %w", err)
	}

	// 校验快照可读，避免留下一个损坏文件让人误以为可以回退。
	uri, err := sqliteURI(target)
	if err != nil {
		return "", fmt.Errorf("解析快照路径: %w", err)
	}
	check, err := sql.Open("sqlite", uri+"?_pragma=query_only(1)")
	if err != nil {
		return "", fmt.Errorf("打开快照校验: %w", err)
	}
	defer check.Close()

	var integrity string
	if err := check.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return "", fmt.Errorf("快照完整性检查: %w", err)
	}
	if integrity != "ok" {
		return "", fmt.Errorf("快照完整性检查未通过: %s", integrity)
	}
	return target, nil
}

// snapshotPrefix 是迁移快照的文件名前缀，轮转时据此识别，避免误删用户手动放进来的文件。
const snapshotPrefix = "pre-migrate-"

// pruneSnapshots 只保留最近 keep 份迁移快照，返回被删除的文件名。
//
// 只处理符合 pre-migrate-*.sqlite 命名的文件，目录里其它东西一律不碰。
// 按文件名排序即可代表时间顺序：文件名里的时间戳是 20060102-150405，
// 字典序与时间序一致，不依赖 mtime（复制/恢复会打乱 mtime）。
func pruneSnapshots(dir string, keep int) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, snapshotPrefix) && strings.HasSuffix(name, ".sqlite") {
			names = append(names, name)
		}
	}
	if len(names) <= keep {
		return nil, nil
	}

	sort.Strings(names)
	stale := names[:len(names)-keep]

	var removed []string
	for _, name := range stale {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return removed, fmt.Errorf("删除快照 %s: %w", name, err)
		}
		removed = append(removed, name)
	}
	return removed, nil
}

func ensureLeadingSlash(p string) string {
	p = filepath.ToSlash(p)
	if strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + p
}

// sqliteURI 把文件路径转成 modernc.org/sqlite 可用的 file: URI。
// Windows 下必须三斜杠形式，且相对路径要先转绝对路径。
func sqliteURI(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return "file://" + ensureLeadingSlash(abs), nil
}

func sanitizeVersion(v string) string {
	if v == "" {
		return "dev"
	}
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// copyFile 是给备份流程复用的简单文件复制。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
