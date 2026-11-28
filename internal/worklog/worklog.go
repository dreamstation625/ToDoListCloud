// Package worklog 实现任务的工时登记。
//
// 工时的形状很窄（任务、日期、分钟数、备注），但有三处容易做错，
// 这里都在一开始定死：
//
//  1. **日期是本地日历日，不是时间戳**。`log_date` 存 `YYYY-MM-DD`。
//     存 UTC 时间戳会让「11 月 28 日加班到 23:00」在东八区被算成
//     11 月 27 日——用户的日汇总就此错一天，而且没有任何报错。
//
//  2. **分钟数是正整数**。0 和负数没有意义，允许它们会让「日汇总」
//     出现 0 分钟的记录、让「登记了几笔」这个计数虚高。数据库层有
//     CHECK 约束兜底，领域层也校验一次：数据库的 CHECK 违反只会返回
//     一句英文的 constraint failed，前端拿不到可用信息。
//
//  3. **工时随任务一起软删**。任务进回收站后，它的工时不能再出现在
//     统计里——否则「本周投入 20 小时」里会混进一个已经删掉的任务。
//     工时不单独标记删除（开发文档 2.1），一律 JOIN tasks 判定。
package worklog

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// Pools 是本包对连接池的最小依赖。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Store 提供工时的读写操作。
type Store struct {
	pools Pools
	loc   *time.Location
}

// NewStore 构造工时存储。loc 决定「今天」是哪一天。
func NewStore(pools Pools, loc *time.Location) *Store {
	if loc == nil {
		loc = time.Local
	}
	return &Store{pools: pools, loc: loc}
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// Today 返回实例时区下的今天，格式 YYYY-MM-DD。
func (s *Store) Today() string {
	return time.Now().In(s.loc).Format("2006-01-02")
}

// Entry 是一条工时记录。
type Entry struct {
	ID        string `json:"id"`
	TaskID    string `json:"taskId"`
	ProjectID string `json:"projectId"`
	// LogDate 是本地日历日（YYYY-MM-DD）。
	LogDate   string `json:"logDate"`
	Minutes   int    `json:"minutes"`
	Note      string `json:"note"`
	Version   int    `json:"version"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// CreateInput 是登记工时的入参。
//
// 日期允许留空，默认落到「今天」：绝大多数登记发生在当天，
// 逼调用方每次传日期只会让它传错。
type CreateInput struct {
	TaskID  string
	LogDate string
	Minutes int
	Note    string
}

// UpdateInput 是修改工时的入参。nil 表示该字段不改。
type UpdateInput struct {
	LogDate *string
	Minutes *int
	Note    *string
	Version int
}

// validDate 校验 YYYY-MM-DD 且是真实存在的日期。
//
// 只调一次 time.Parse 就够，不需要再「格式化回写比对」。这一点是实测
// 确认的，不是推断：layout 为 "2006-01-02" 时 Parse 是严格的，下面这些
// 全部被拒——非规范格式 "2026-1-5"（cannot parse "1-5" as "01"）、
// 不存在的日期 "2026-02-30"（day out of range）、带时间部分
// "2026-11-27T00:00:00Z"（extra text）、带首尾空格同理。
//
// 所以不要再加 `t.Format(...) == s` 之类的第二道比对：它永远为真、
// 永远不会失败，看着像防线其实测不出任何东西，反而会让人以为
// 「这里已经防住了 X」而停止追查。
func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// errWorklogNotFound 用于区分「没有这条工时」与「数据库出错」。
var errWorklogNotFound = errors.New("工时记录不存在")

// Create 为任务登记一笔工时。
func (s *Store) Create(in CreateInput) (Entry, error) {
	if in.TaskID == "" {
		return Entry{}, apierr.New(apierr.InvalidArgument, "缺少任务 ID")
	}
	if in.Minutes <= 0 {
		// 上限 24 小时：一天登记超过 1440 分钟几乎必然是填错单位
		// （把「小时」直接填进分钟）或误输入。不设上限时，一个
		// 多打一个 0 的记录会把月汇总抬高十倍，而且看不出是错的。
		return Entry{}, apierr.New(apierr.WorklogInvalidMinutes,
			"工时分钟数必须是正整数")
	}
	if in.Minutes > 1440 {
		return Entry{}, apierr.New(apierr.WorklogInvalidMinutes,
			"单笔工时不能超过 1440 分钟（24 小时）")
	}

	date := in.LogDate
	if date == "" {
		date = s.Today()
	}
	if !validDate(date) {
		return Entry{}, apierr.New(apierr.WorklogInvalidDate,
			"工时日期格式应为 YYYY-MM-DD，且必须是真实存在的日期")
	}

	db := s.pools.Write()

	// 任务必须存在且未删除。软删的任务不准再登记——否则用户会在
	// 回收站里看不见的任务上继续堆工时，而统计里它们又被过滤掉，
	// 变成「登记成功但哪里都找不到」。
	var exists int
	err := db.QueryRow(
		`SELECT COUNT(1) FROM tasks WHERE id = ? AND deleted_at IS NULL`, in.TaskID).Scan(&exists)
	if err != nil {
		return Entry{}, fmt.Errorf("查询任务: %w", err)
	}
	if exists == 0 {
		return Entry{}, apierr.New(apierr.TaskNotFound, "任务不存在或已删除")
	}

	var projectID string
	if err := db.QueryRow(`SELECT project_id FROM tasks WHERE id = ?`, in.TaskID).
		Scan(&projectID); err != nil {
		return Entry{}, fmt.Errorf("读取任务项目: %w", err)
	}

	id := idgen.New()
	ts := nowUTC()
	_, err = db.Exec(`INSERT INTO work_logs
		(id, task_id, log_date, minutes, note, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?)`,
		id, in.TaskID, date, in.Minutes, in.Note, ts, ts)
	if err != nil {
		return Entry{}, fmt.Errorf("写入工时: %w", err)
	}

	return Entry{
		ID: id, TaskID: in.TaskID, ProjectID: projectID,
		LogDate: date, Minutes: in.Minutes, Note: in.Note,
		Version: 1, CreatedAt: ts, UpdatedAt: ts,
	}, nil
}

// ListByTask 返回某个任务的全部工时，最新的在前。
func (s *Store) ListByTask(taskID string) ([]Entry, error) {
	rows, err := s.pools.Read().Query(`
		SELECT w.id, w.task_id, t.project_id, w.log_date, w.minutes, w.note,
		       w.version, w.created_at, w.updated_at
		FROM work_logs w
		JOIN tasks t ON t.id = w.task_id
		WHERE w.task_id = ? AND t.deleted_at IS NULL
		ORDER BY w.log_date DESC, w.created_at DESC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("查询工时: %w", err)
	}
	defer rows.Close()

	// 返回空切片而不是 nil：前端直接 .length/.map，nil 序列化成 null
	// 会在渲染时抛异常，而这个任务很可能只是还没登记过工时。
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.TaskID, &e.ProjectID, &e.LogDate,
			&e.Minutes, &e.Note, &e.Version, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取工时: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SumByTask 返回某个任务的工时合计（分钟）。
func (s *Store) SumByTask(taskID string) (int, error) {
	var total sql.NullInt64
	err := s.pools.Read().QueryRow(`
		SELECT SUM(w.minutes)
		FROM work_logs w
		JOIN tasks t ON t.id = w.task_id
		WHERE w.task_id = ? AND t.deleted_at IS NULL`, taskID).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("汇总工时: %w", err)
	}
	return int(total.Int64), nil
}

// Get 读取单条工时。
func (s *Store) Get(id string) (Entry, error) {
	var e Entry
	err := s.pools.Read().QueryRow(`
		SELECT w.id, w.task_id, t.project_id, w.log_date, w.minutes, w.note,
		       w.version, w.created_at, w.updated_at
		FROM work_logs w
		JOIN tasks t ON t.id = w.task_id
		WHERE w.id = ? AND t.deleted_at IS NULL`, id).
		Scan(&e.ID, &e.TaskID, &e.ProjectID, &e.LogDate, &e.Minutes,
			&e.Note, &e.Version, &e.CreatedAt, &e.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, errWorklogNotFound
	}
	if err != nil {
		return Entry{}, fmt.Errorf("读取工时: %w", err)
	}
	return e, nil
}

// IsNotFound 供上层判断是否是不存在的错误。
func IsNotFound(err error) bool { return errors.Is(err, errWorklogNotFound) }

// Update 修改工时。版本不符返回冲突。
func (s *Store) Update(id string, in UpdateInput) (Entry, error) {
	cur, err := s.Get(id)
	if err != nil {
		return Entry{}, err
	}
	if in.Version != cur.Version {
		return Entry{}, apierr.New(apierr.VersionConflict,
			fmt.Sprintf("工时已被修改，当前版本 v%d", cur.Version))
	}

	date, minutes, note := cur.LogDate, cur.Minutes, cur.Note
	if in.LogDate != nil {
		if !validDate(*in.LogDate) {
			return Entry{}, apierr.New(apierr.WorklogInvalidDate,
				"工时日期格式应为 YYYY-MM-DD，且必须是真实存在的日期")
		}
		date = *in.LogDate
	}
	if in.Minutes != nil {
		if *in.Minutes <= 0 || *in.Minutes > 1440 {
			return Entry{}, apierr.New(apierr.WorklogInvalidMinutes,
				"单笔工时必须是 1 到 1440 之间的整数分钟")
		}
		minutes = *in.Minutes
	}
	if in.Note != nil {
		note = *in.Note
	}

	ts := nowUTC()
	res, err := s.pools.Write().Exec(`UPDATE work_logs
		SET log_date = ?, minutes = ?, note = ?, version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?`, date, minutes, note, ts, id, cur.Version)
	if err != nil {
		return Entry{}, fmt.Errorf("更新工时: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 读与写之间被别人改掉了，或记录已被删除。
		return Entry{}, apierr.New(apierr.VersionConflict, "工时已被修改")
	}

	return s.Get(id)
}

// Delete 删除一条工时。必须回传版本。
func (s *Store) Delete(id string, version int) error {
	cur, err := s.Get(id)
	if err != nil {
		return err
	}
	if version != cur.Version {
		return apierr.New(apierr.VersionConflict,
			fmt.Sprintf("工时已被修改，当前版本 v%d", cur.Version))
	}
	res, err := s.pools.Write().Exec(
		`DELETE FROM work_logs WHERE id = ? AND version = ?`, id, version)
	if err != nil {
		return fmt.Errorf("删除工时: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apierr.New(apierr.VersionConflict, "工时已被修改")
	}
	return nil
}
