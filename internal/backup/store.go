package backup

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// Run 是一条备份记录。
type Run struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	State           string `json:"state"`
	FileName        string `json:"fileName,omitempty"`
	SizeBytes       int64  `json:"sizeBytes"`
	SHA256          string `json:"sha256,omitempty"`
	AppVersion      string `json:"appVersion,omitempty"`
	FormatVersion   int    `json:"formatVersion"`
	AttachmentCount int    `json:"attachmentCount"`
	TaskCount       int    `json:"taskCount"`
	Error           string `json:"error,omitempty"`
	CreatedAt       string `json:"createdAt"`
	PublishedAt     string `json:"publishedAt,omitempty"`
}

// settings 是定时备份配置。
type Settings struct {
	Enabled   bool   `json:"enabled"`
	DailyAt   string `json:"dailyAt"`
	Keep      int    `json:"keep"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// DefaultSettings 返回与迁移里初始行一致的默认值。
func DefaultSettings() Settings {
	return Settings{Enabled: false, DailyAt: "03:00", Keep: 7}
}

// Store 负责备份记录的持久化与保留策略。
type Store struct {
	pools Pools
	dir   string
}

// NewStore 构造记录存储。
func NewStore(pools Pools, backupDir string) *Store {
	return &Store{pools: pools, dir: backupDir}
}

// Begin 写一条 pending 记录，返回其 id。
//
// 先落 pending 再开始打包，而不是等打完再插一行：万一备份过程中
// 进程被杀，用户下次进来能看到「有一次备份在 10:00 开始但没完成」，
// 而不是什么都没有——后者会让人以为定时备份从未触发。
func (s *Store) Begin(kind string) (string, error) {
	id := idgen.New()
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.pools.Write().Exec(
		`INSERT INTO backup_runs(id, kind, state, created_at) VALUES (?, ?, 'pending', ?)`,
		id, kind, now)
	if err != nil {
		return "", fmt.Errorf("创建备份记录: %w", err)
	}
	return id, nil
}

// Finish 把一条 pending 记录改成 published 并补齐元数据。
func (s *Store) Finish(id string, r Result) error {
	_, err := s.pools.Write().Exec(
		`UPDATE backup_runs SET state = 'published', file_name = ?, size_bytes = ?,
		        sha256 = ?, app_version = ?, format_version = ?,
		        attachment_count = ?, task_count = ?, published_at = ?
		 WHERE id = ?`,
		r.FileName, r.SizeBytes, r.SHA256, r.Manifest.AppVersion,
		r.Manifest.FormatVersion,
		countAttachments(r.Manifest), r.Manifest.Counts["tasks"],
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("更新备份记录: %w", err)
	}
	return nil
}

// countAttachments 数清单里实际打包成功的附件条目。
//
// 用打包结果而不是数据库里的附件总数：磁盘上丢了的文件没进包，
// 报一个虚高的数字会让用户在恢复后以为附件全回来了。
func countAttachments(m Manifest) int {
	n := 0
	for _, f := range m.Files {
		if f.Kind == KindAttachment {
			n++
		}
	}
	return n
}

// Fail 把记录标成失败并记下原因。错误信息要给用户看，所以只留摘要。
func (s *Store) Fail(id string, cause error) error {
	msg := "备份失败"
	if cause != nil {
		msg = cause.Error()
	}
	// 数据库里只留前 500 个字符：完整堆栈进日志，界面展示不需要它，
	// 而一个超长错误串会把列表页撑破。
	if len(msg) > 500 {
		msg = msg[:500]
	}
	_, err := s.pools.Write().Exec(
		`UPDATE backup_runs SET state = 'failed', error = ? WHERE id = ?`, msg, id)
	if err != nil {
		return fmt.Errorf("更新备份记录: %w", err)
	}
	return nil
}

// Get 按 id 取一条记录。
func (s *Store) Get(id string) (Run, error) {
	var r Run
	err := s.pools.Read().QueryRow(`
		SELECT id, kind, state, file_name, size_bytes, IFNULL(sha256,''),
		       IFNULL(app_version,''), format_version, attachment_count,
		       task_count, IFNULL(error,''), created_at, IFNULL(published_at,'')
		FROM backup_runs WHERE id = ?`, id).
		Scan(&r.ID, &r.Kind, &r.State, &r.FileName, &r.SizeBytes, &r.SHA256,
			&r.AppVersion, &r.FormatVersion, &r.AttachmentCount,
			&r.TaskCount, &r.Error, &r.CreatedAt, &r.PublishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, apierr.New(apierr.NotFound, "备份不存在")
	}
	if err != nil {
		return Run{}, fmt.Errorf("读取备份记录: %w", err)
	}
	return r, nil
}

// List 按时间倒序列出备份记录。
func (s *Store) List(limit int) ([]Run, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pools.Read().Query(`
		SELECT id, kind, state, file_name, size_bytes, IFNULL(sha256,''),
		       IFNULL(app_version,''), format_version, attachment_count,
		       task_count, IFNULL(error,''), created_at, IFNULL(published_at,'')
		FROM backup_runs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("列出备份: %w", err)
	}
	defer rows.Close()

	// 空列表返回 []，不是 null：前端直接 map 时 null 会炸。
	out := []Run{}
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.Kind, &r.State, &r.FileName, &r.SizeBytes, &r.SHA256,
			&r.AppVersion, &r.FormatVersion, &r.AttachmentCount,
			&r.TaskCount, &r.Error, &r.CreatedAt, &r.PublishedAt); err != nil {
			return nil, fmt.Errorf("读取备份行: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PathOf 返回一条记录的包在磁盘上的绝对路径。
//
// 只信任数据库里的 file_name，不接受调用方传路径：这条链路的输入
// 来自 HTTP，任何「用户可控的路径片段」都会变成任意文件下载。
// 另外再核对一次 file_name 不含分隔符，防止历史数据里混进异常值。
func (s *Store) PathOf(r Run) (string, error) {
	if r.FileName == "" || r.State != "published" {
		return "", apierr.New(apierr.NotFound, "备份文件不存在")
	}
	if filepath.Base(r.FileName) != r.FileName {
		return "", apierr.New(apierr.NotFound, "备份文件名无效")
	}
	p := filepath.Join(s.dir, r.FileName)
	if _, err := os.Stat(p); err != nil {
		if os.IsNotExist(err) {
			return "", apierr.New(apierr.NotFound, "备份文件不存在")
		}
		return "", err
	}
	return p, nil
}

// Delete 删除一条备份记录与它的文件。
func (s *Store) Delete(id string) error {
	r, err := s.Get(id)
	if err != nil {
		return err
	}
	// 先删文件再删记录：反过来会留下一个没人认领的文件，
	// 而记录没了就再也无法定位它。
	if p, perr := s.PathOf(r); perr == nil {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除备份文件: %w", err)
		}
	}
	if _, err := s.pools.Write().Exec(`DELETE FROM backup_runs WHERE id = ?`, id); err != nil {
		return fmt.Errorf("删除备份记录: %w", err)
	}
	return nil
}

// Prune 对已发布的定时包执行保留策略，返回被删除的记录 id。
//
// 三条边界写死在这里：
//   - 只处理 kind='scheduled' AND state='published'。手动包永远不动：
//     用户点「立即备份」存下来的东西，不该被自动清理掉。
//   - 失败的记录单独清理（超过一定时间就删），否则反复失败会攒出
//     一屏红色的历史，把真正的备份埋掉。
//   - 删除顺序是先文件后记录，删不掉的保留记录下次再试。
func (s *Store) Prune(keep int) ([]string, error) {
	if keep <= 0 {
		keep = 1
	}

	rows, err := s.pools.Read().Query(`
		SELECT id, file_name FROM backup_runs
		WHERE kind = 'scheduled' AND state = 'published'
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("列出待清理备份: %w", err)
	}
	type row struct{ id, name string }
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var removed []string
	for i := keep; i < len(all); i++ {
		r := all[i]
		// 文件删不掉就整条跳过，不要把记录删掉——否则文件变成孤儿，
		// 磁盘空间永远收不回来，而界面上已经看不到它了。
		if r.name != "" && filepath.Base(r.name) == r.name {
			p := filepath.Join(s.dir, r.name)
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				continue
			}
		}
		if _, err := s.pools.Write().Exec(`DELETE FROM backup_runs WHERE id = ?`, r.id); err != nil {
			return removed, fmt.Errorf("删除备份记录: %w", err)
		}
		removed = append(removed, r.id)
	}
	return removed, nil
}

// PruneStalePending 清理长时间停在 pending 的记录。
//
// 这类记录来自「备份过程中进程被杀」。不清理的话，界面会永远显示
// 一次进行中的备份，而它再也不会完成。
func (s *Store) PruneStalePending(before time.Time) (int, error) {
	res, err := s.pools.Write().Exec(
		`DELETE FROM backup_runs WHERE state = 'pending' AND created_at < ?`,
		before.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("清理未完成备份记录: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Settings 读取定时配置。缺少记录时返回默认值，不报错。
func (s *Store) Settings() (Settings, error) {
	var st Settings
	err := s.pools.Read().QueryRow(
		`SELECT enabled, daily_at, keep, updated_at FROM backup_settings WHERE id = 1`).
		Scan(&st.Enabled, &st.DailyAt, &st.Keep, &st.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("读取备份设置: %w", err)
	}
	return st, nil
}

// SaveSettings 写入定时配置。
//
// daily_at 只接受 HH:MM。不做「顺手纠正」——用户把 25:00 输进来时，
// 静默改成 23:00 或者 03:00 都比报错更难排查。
func (s *Store) SaveSettings(st Settings) error {
	if _, _, err := parseDailyAt(st.DailyAt); err != nil {
		return apierr.Wrap(apierr.InvalidArgument, "备份时间格式应为 HH:MM", err)
	}
	if st.Keep < 1 || st.Keep > 365 {
		return apierr.New(apierr.InvalidArgument, "保留份数应在 1 到 365 之间")
	}
	_, err := s.pools.Write().Exec(`
		INSERT INTO backup_settings(id, enabled, daily_at, keep, updated_at)
		VALUES (1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		    enabled = excluded.enabled,
		    daily_at = excluded.daily_at,
		    keep = excluded.keep,
		    updated_at = excluded.updated_at`,
		st.Enabled, st.DailyAt, st.Keep, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("保存备份设置: %w", err)
	}
	return nil
}

// parseDailyAt 校验并拆解 HH:MM。
//
// 先卡长度再解析。「15」这个 layout 在 time.Parse 里能接受一位数小时，
// 所以 "3:00" 会被解析成 03:00 通过——它在语义上没错，但存进去之后
// 界面上回显的是 "3:00"，与 setter 期望的格式不一致，前端 toggler
// 拿它做字符串比较就会静默失败。所以这里显式要求 5 个字符。
func parseDailyAt(s string) (hour, minute int, err error) {
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, fmt.Errorf("时间格式应为 HH:MM，实际 %q", s)
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, 0, err
	}
	return t.Hour(), t.Minute(), nil
}

// DueAt 返回给定时刻之后最近的一次计划执行时刻。
//
// 语义是「今天的时间点还没过就今天，过了就明天」。
// 用日历加法而不是加 24 小时：夏令时切换日一天可能是 23 或 25 小时，
// 加固定时长会让执行时刻逐步漂移，几次之后就从 03:00 漂到 02:00。
func DueAt(st Settings, now time.Time, loc *time.Location) time.Time {
	h, m, err := parseDailyAt(st.DailyAt)
	if err != nil {
		h, m = 3, 0
	}
	n := now.In(loc)
	due := time.Date(n.Year(), n.Month(), n.Day(), h, m, 0, 0, loc)
	if !due.After(n) {
		due = time.Date(n.Year(), n.Month(), n.Day()+1, h, m, 0, 0, loc)
	}
	return due
}
