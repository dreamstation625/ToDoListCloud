package backup

import (
	"archive/zip"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
)

// VerifyReport 是一次完整校验的结论。
type VerifyReport struct {
	Manifest Manifest
	// PackagesBytes 是包的实际大小，用来和磁盘上文件的大小对照。
	SizeBytes int64
	// CheckedFiles 是实际比对过哈希的条目数。
	CheckedFiles int
	// MissingInArchive 是清单声明了、zip 里却没有的条目。
	MissingInArchive []string
	// HashMismatch 是大小或哈希对不上的条目。
	HashMismatch []string
	// IntegrityCheck 是快照库 PRAGMA integrity_check 的输出。
	IntegrityCheck string
}

// OpenErr 表示「打开阶段就失败」，即文件不是备份包。
//
// 与校验失败分开是因为两者的用户动作完全不同：打开失败说明选错了
// 文件或文件损坏到连 zip 目录都读不出来；校验失败说明它长得像备份包
// 但内容对不上，通常意味着传输中被改过。两者最终都用
// backup.verify_failed 这个错误码对外（客户端处置相同），但日志、
// 测试断言与提示语需要能区分，所以这里通过错误文本里的标记判断。
//
// 不新增一个错误码的原因：客户端对这两种情况的动作是一样的
// （换一个文件重试），多一个码只会多一条无意义的分支。
func OpenErr(err error) bool {
	return apierr.CodeOf(err) == apierr.BackupNotAPackage
}

// VerifyFile 全量校验一个备份包。
//
// 顺序是「便宜的先做」：先看格式版本（读一次清单），再逐个比对大小与
// 哈希（要解压全量），最后才打开库跑 PRAGMA integrity_check。
// 25 GB 的包如果格式版本就不认识，没必要先花几分钟解压。
func VerifyFile(p string) error {
	_, err := Inspect(p, true)
	return err
}

// Inspect 校验一个备份包并返回详细报告。
//
// full=false 时只做结构校验（格式版本、清单可解析、数据库条目存在），
// 适用于「列表里读摘要」；full=true 时额外比对每个条目的哈希并跑
// 数据库完整性检查，适用于「恢复前」。列表页不该为每次刷新解压 25 GB。
func Inspect(p string, full bool) (VerifyReport, error) {
	var rep VerifyReport

	zr, m, err := Open(p)
	if err != nil {
		return rep, err
	}
	defer zr.Close()

	rep.Manifest = m

	if m.FormatVersion != FormatVersion {
		// 认识的只有当前这一个版本。更大说明包来自更新的程序，
		// 更小说明包太旧、结构已经不是现在这套。两种都拒绝，
		// 但提示里要带上具体版本号，否则用户只能猜。
		return rep, apierr.Wrap(apierr.BackupFormatUnsupported,
			fmt.Sprintf("备份包格式版本 %d 不受支持（本程序支持 %d）",
				m.FormatVersion, FormatVersion), nil)
	}

	if fi, err := os.Stat(p); err == nil {
		rep.SizeBytes = fi.Size()
	}

	// 数据库条目必须在。缺了它这个包就没有恢复价值。
	if entryFor(zr, databaseName) == nil {
		return rep, apierr.Wrap(apierr.BackupVerifyFailed,
			"备份包内缺少数据库文件", nil)
	}

	if !full {
		// 结构检查还包含「清单声明的附件在 zip 里都存在」：
		// 这只需要读 zip 目录，不用解压，很便宜。
		for _, f := range m.Files {
			if f.Kind == KindAttachment && entryFor(zr, f.Path) == nil {
				rep.MissingInArchive = append(rep.MissingInArchive, f.Path)
			}
		}
		if len(rep.MissingInArchive) > 0 {
			return rep, apierr.Wrap(apierr.BackupVerifyFailed,
				fmt.Sprintf("备份包内缺少 %d 个清单声明的附件", len(rep.MissingInArchive)), nil)
		}
		return rep, nil
	}

	// 全量：逐个条目比对大小与哈希。
	for _, f := range m.Files {
		zf := entryFor(zr, f.Path)
		if zf == nil {
			if f.Kind == KindDatabase {
				return rep, apierr.Wrap(apierr.BackupVerifyFailed,
					"备份包内缺少数据库文件: "+f.Path, nil)
			}
			rep.MissingInArchive = append(rep.MissingInArchive, f.Path)
			continue
		}
		if int64(zf.UncompressedSize64) != f.SizeBytes {
			rep.HashMismatch = append(rep.HashMismatch,
				fmt.Sprintf("%s: 大小 %d ≠ 清单 %d", f.Path, zf.UncompressedSize64, f.SizeBytes))
			continue
		}
		sum, err := hashZipEntry(zf)
		if err != nil {
			return rep, apierr.Wrap(apierr.BackupVerifyFailed,
				"读取备份包条目失败: "+f.Path, err)
		}
		if sum != f.SHA256 {
			rep.HashMismatch = append(rep.HashMismatch,
				fmt.Sprintf("%s: 哈希不符", f.Path))
			continue
		}
		rep.CheckedFiles++
	}

	if len(rep.MissingInArchive) > 0 || len(rep.HashMismatch) > 0 {
		return rep, apierr.Wrap(apierr.BackupVerifyFailed,
			fmt.Sprintf("备份包校验不通过：缺 %d 个文件，%d 个哈希或大小不符",
				len(rep.MissingInArchive), len(rep.HashMismatch)), nil)
	}

	// 最后才碰数据库。integrity_check 会读全库并校验每个索引与页面，
	// 是这一串检查里最慢的一步，放在最后意味着前面的问题不必等它。
	db, cleanup, err := extractDatabase(zr)
	if err != nil {
		return rep, apierr.Wrap(apierr.BackupVerifyFailed, "无法读取备份包内的数据库", err)
	}
	defer cleanup()

	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return rep, apierr.Wrap(apierr.BackupVerifyFailed, "数据库完整性检查失败", err)
	}
	rep.IntegrityCheck = integrity
	if integrity != "ok" {
		return rep, apierr.Wrap(apierr.BackupVerifyFailed,
			"数据库完整性检查未通过: "+integrity, nil)
	}

	// 顺带核对清单里的计数与库内实际是否一致。这一步能抓到「清单是
	// 从另一份数据算出来的」这类串包问题——两个包的哈希各自都对，
	// 但配错了清单。
	if len(m.Counts) > 0 {
		actual, err := countsFrom(db)
		if err != nil {
			return rep, apierr.Wrap(apierr.BackupVerifyFailed, "读取备份内实体计数失败", err)
		}
		for table, want := range m.Counts {
			if got := actual[table]; got != want {
				return rep, apierr.Wrap(apierr.BackupVerifyFailed,
					fmt.Sprintf("备份清单与数据库不一致：%s 应为 %d，实际 %d", table, want, got), nil)
			}
		}
	}

	return rep, nil
}

// extractDatabase 把包内数据库解出来放到一个临时文件，只读打开。
//
// 为什么必须落盘：modernc.org/sqlite 的驱动按文件名打开，没有内存文件
// 句柄的入口；另外 integrity_check 要随机读页，在 zip 流上做不到。
// 临时文件放在系统临时目录而不是数据目录：它不参与数据根切换，
// 与备份/恢复的语义无关。
func extractDatabase(zr *zip.ReadCloser) (*sql.DB, func(), error) {
	zf := entryFor(zr, databaseName)
	if zf == nil {
		return nil, func() {}, errors.New("缺少数据库条目")
	}
	rc, err := zf.Open()
	if err != nil {
		return nil, func() {}, err
	}
	defer rc.Close()

	f, err := os.CreateTemp("", "todolist-verify-*.sqlite")
	if err != nil {
		return nil, func() {}, err
	}
	tmp := f.Name()
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		os.Remove(tmp)
		return nil, func() {}, err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return nil, func() {}, err
	}

	db, err := openReadOnly(tmp)
	if err != nil {
		os.Remove(tmp)
		return nil, func() {}, err
	}
	return db, func() {
		db.Close()
		os.Remove(tmp)
	}, nil
}

// hashZipEntry 计算一个 zip 条目解压后的 sha256。
func hashZipEntry(zf *zip.File) (string, error) {
	rc, err := zf.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	sum, _, err := hashReader(rc)
	return sum, err
}

// openReadOnly 以只读方式打开一个 SQLite 文件。
//
// query_only 不是可选项：备份校验不该有任何机会改动被校验的文件。
// 少了它，SQLite 打开 WAL 模式的库时会顺手建 -wal/-shm 两个伴生文件，
// 在只读介质上直接失败，在有写权限的目录里则留下垃圾。
func openReadOnly(p string) (*sql.DB, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, err
	}
	uri := "file://" + ensureLeadingSlash(abs) + "?_pragma=query_only(1)"
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// readAttachmentIndex 从快照库里读附件索引。
//
// 只取需要的三列：storage_key 决定文件在哪，id 用于清单里的核对。
// 不 JOIN tasks——已删除任务的附件记录仍然要被备份走（用户在回收站里
// 还有可能恢复），用 deleted_at 过滤会把它们丢掉。
//
// 但**孤儿**记录（task_id IS NULL 且带 deleted_at）是一个例外：它们
// 已经被彻底删除、只等物理清理，恢复后也用不上。把它们打进包只会让
// 备份体积虚增，并且恢复时有记录找不到文件。
func readAttachmentIndex(db *sql.DB) ([]attachIndexEntry, error) {
	rows, err := db.Query(`
		SELECT id, storage_key FROM attachments
		WHERE NOT (task_id IS NULL AND deleted_at IS NOT NULL)
		ORDER BY storage_key`)
	if err != nil {
		return nil, fmt.Errorf("读取附件索引: %w", err)
	}
	defer rows.Close()

	var out []attachIndexEntry
	for rows.Next() {
		var e attachIndexEntry
		if err := rows.Scan(&e.ID, &e.StorageKey); err != nil {
			return nil, fmt.Errorf("读取附件行: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// countsFrom 从快照库里数一遍各实体条数。
//
// 只数「应该被备份走」的东西，不数会话、投递作业这类运行态：
// 恢复后它们本来就该重算，数出来只会让用户困惑「为什么恢复完
// 通知少了 200 条」。推送订阅也不数——它绑定的是实例密钥与设备，
// 跨实例恢复后本来就失效，需求里也明确要在新环境重新授权。
func countsFrom(db *sql.DB) (map[string]int64, error) {
	tables := []string{
		"projects", "tasks", "events", "labels", "task_labels",
		"saved_views", "my_day_entries", "task_dependencies",
		"recurrence_series", "recurrence_occurrences", "work_logs",
		"attachments", "reminders",
	}
	out := make(map[string]int64, len(tables))
	for _, t := range tables {
		var n int64
		// 表名来自上面这个常量列表，不是外部输入，拼进 SQL 安全。
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + t).Scan(&n); err != nil {
			return nil, fmt.Errorf("统计 %s: %w", t, err)
		}
		out[t] = n
	}
	return out, nil
}

// ensureLeadingSlash 让 Windows 盘符路径能拼成合法的 file: URI。
func ensureLeadingSlash(p string) string {
	p = filepath.ToSlash(p)
	if len(p) > 0 && p[0] == '/' {
		return p
	}
	return "/" + p
}
