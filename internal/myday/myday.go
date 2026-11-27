// Package myday 实现「我的一天」首页。
//
// 三条来源合并去重，规则都在需求文档里定死了，这里逐条落实：
//   - 今日任务：计划开始 ≤ 今天 且 计划完成 ≥ 今天，状态为未完成。
//     跨多日的任务在覆盖到的每一天都出现；只填一端时按该端点判断。
//   - 逾期任务：截止已过且仍未完成，条数受配置限制。
//   - 今日日程：与今天有交集的日程。
//
// 所有「今天」都按实例配置的时区计算，不是 UTC 也不是服务器本地时区。
// 这是最容易出错的地方：UTC+8 的早上 8 点之前，UTC 日期还是前一天，
// 用 UTC 判断会让用户在早晨打开首页时看到昨天的清单。
package myday

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// Pools 是本包对连接池的最小依赖。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Store 提供「我的一天」的读写操作。
type Store struct {
	pools Pools
	loc   *time.Location
}

// NewStore 构造「我的一天」存储。loc 决定「今天」的边界。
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

// Item 是首页里的一条内容。
//
// 用 Task 直接承载，避免为了首页再定义一套字段映射；
// Source 标明它来自哪条规则，前端据此分组或打标。
type Item struct {
	task.Task
	// Sources 可能同时命中多条规则（例如既在今日计划里又已逾期）。
	// 合并去重后仍保留全部来源，便于界面解释「为什么它在这里」。
	Sources []string `json:"sources"`
	// Picked 表示这条是手动加入的。
	Picked bool `json:"picked"`
}

// 来源标识。
const (
	SourceScheduled = "scheduled"
	SourceOverdue   = "overdue"
	SourceEvent     = "event"
	SourcePicked    = "picked"
)

// Result 是首页返回结构。
type Result struct {
	// Date 是本次查询对应的本地日期。
	Date  string `json:"date"`
	Items []Item `json:"items"`
	// ScheduledCount / OverdueCount 让前端能分别渲染分组，
	// 而不必自己再从 Sources 里统计。
	ScheduledCount int `json:"scheduledCount"`
	OverdueCount   int `json:"overdueCount"`
	// OverdueTotal 是逾期总数。超过配置条数时前端显示「查看全部」入口。
	OverdueTotal int `json:"overdueTotal"`
	// HasMoreOverdue 表示逾期列表被截断。
	HasMoreOverdue bool `json:"hasMoreOverdue"`
	// CarriedOver 是前一天手动加入但仍未完成的任务，用于首次打开时提示。
	CarriedOver []Item `json:"carriedOver,omitempty"`
}

// Options 控制首页查询。
type Options struct {
	// OverdueLimit 是逾期任务在首页的最大条数，<=0 用默认 10。
	OverdueLimit int
	// Date 覆盖「今天」，便于测试与查看历史。留空用当前本地日期。
	Date string
}

// Get 组装首页内容。
func (s *Store) Get(opts Options) (Result, error) {
	date := opts.Date
	if date == "" {
		date = s.Today()
	} else if _, err := time.Parse("2006-01-02", date); err != nil {
		return Result{}, apierr.New(apierr.InvalidArgument, "日期必须是 YYYY-MM-DD 形式").
			WithFields(map[string]string{"date": "格式为 YYYY-MM-DD"})
	}

	limit := opts.OverdueLimit
	if limit <= 0 {
		limit = 10
	}

	// 当天边界换算成 UTC 微秒，与 tasks.end_sort 的存储口径一致。
	dayStart, dayEnd, err := dayBounds(date, s.loc)
	if err != nil {
		return Result{}, err
	}

	// 当天的压制集合，自动来源要排除它们。
	// 压制只在当天有效，第二天若仍在区间内会自然重新出现。
	suppressed, err := s.entries(date, "dismissed")
	if err != nil {
		return Result{}, err
	}
	picked, err := s.entries(date, "picked")
	if err != nil {
		return Result{}, err
	}

	items := map[string]*Item{}
	order := []string{}

	add := func(t task.Task, source string) {
		if it, ok := items[t.ID]; ok {
			for _, s := range it.Sources {
				if s == source {
					return
				}
			}
			it.Sources = append(it.Sources, source)
			return
		}
		it := &Item{Task: t, Sources: []string{source}}
		items[t.ID] = it
		order = append(order, t.ID)
	}

	// ---- 今日任务 ----
	//
	// 判定「覆盖今天」用绝对时刻区间与当天窗口取交集：
	// 开始有值则要求 start_sort < 当天结束，结束有值则要求 end_sort >= 当天开始。
	//
	// 两端都用严格不等式（不带等号）是为了与 task.List 的日期窗口口径一致：
	// 日期型截止点写入时换算成「次日本地零点」（见 plan.DueInstant），
	// 也就是说「12 月 3 日截止」在库里是 12 月 4 日零点。若这里再用
	// end_sort >= 当天结束，12 月 3 日就会一直被算到 12 月 4 日，
	// 和列表里按 12-03 筛选出来的结果对不上。
	//
	// 只填一端时另一侧不参与条件，正好满足「只填一端按该端点判断」。
	scheduled, err := s.queryTasks(`
		t.deleted_at IS NULL
		AND t.status IN ('not_started','in_progress')
		AND (t.start_sort IS NULL OR t.start_sort < ?)
		AND (t.end_sort   IS NULL OR t.end_sort   > ?)
		AND (t.start_sort IS NOT NULL OR t.end_sort IS NOT NULL)`,
		dayEnd, dayStart)
	if err != nil {
		return Result{}, err
	}
	scheduledCount := 0
	for _, t := range scheduled {
		if suppressed[t.ID] {
			continue
		}
		add(t, SourceScheduled)
		scheduledCount++
	}

	// ---- 逾期任务 ----
	//
	// 逾期不按当天窗口判断，只看「截止已过且未完成」。
	// 首页只放前 limit 条，总数单独统计供「查看全部」使用。
	// 用秒级时间戳与 end_sort 的存储单位保持一致。
	nowSec := time.Now().UTC().Unix()
	overdue, err := s.queryTasks(`
		t.deleted_at IS NULL
		AND t.open_first = 1
		AND t.end_sort IS NOT NULL AND t.end_sort < ?
		ORDER BY t.end_sort ASC
		LIMIT ?`, nowSec, limit)
	if err != nil {
		return Result{}, err
	}

	var overdueTotal int
	if err := s.pools.Read().QueryRow(`
		SELECT count(*) FROM tasks t
		 WHERE t.deleted_at IS NULL AND t.open_first = 1
		   AND t.end_sort IS NOT NULL AND t.end_sort < ?`, nowSec).Scan(&overdueTotal); err != nil {
		return Result{}, fmt.Errorf("统计逾期任务: %w", err)
	}

	overdueCount := 0
	for _, t := range overdue {
		if suppressed[t.ID] {
			continue
		}
		add(t, SourceOverdue)
		overdueCount++
	}

	// ---- 手动加入 ----
	//
	// 手动选择即使已被判定为逾期也照常显示，且不受压制影响：
	// 压制作用于「自动出现」，用户手动挑进来的不该被自动规则藏掉。
	for id := range picked {
		t, err := task.NewStore(s.pools).Get(id)
		if err != nil {
			// 任务可能已被删除，跳过而不是让整个首页失败。
			if apierr.CodeOf(err) == apierr.TaskNotFound {
				continue
			}
			return Result{}, err
		}
		add(t, SourcePicked)
		if it := items[t.ID]; it != nil {
			it.Picked = true
		}
	}

	out := Result{
		Date:           date,
		Items:          make([]Item, 0, len(order)),
		ScheduledCount: scheduledCount,
		OverdueCount:   overdueCount,
		OverdueTotal:   overdueTotal,
		HasMoreOverdue: overdueTotal > overdueCount,
	}
	for _, id := range order {
		out.Items = append(out.Items, *items[id])
	}

	// ---- 前一天未完成的手动任务 ----
	//
	// 只在前一天存在手动加入且仍未完成的条目时返回，前端据此提示一次。
	// 忽略后任务留在原项目，不会丢失——这里只做提示，不搬动数据。
	if prev := prevDate(date); prev != "" {
		prevPicked, err := s.entries(prev, "picked")
		if err != nil {
			return Result{}, err
		}
		for id := range prevPicked {
			if _, ok := picked[id]; ok {
				continue // 今天已经手动加过了，不必再提示
			}
			t, err := task.NewStore(s.pools).Get(id)
			if err != nil {
				continue
			}
			if t.Status.IsOpen() {
				out.CarriedOver = append(out.CarriedOver, Item{Task: t, Sources: []string{SourcePicked}, Picked: true})
			}
		}
	}

	return out, nil
}

// queryTasks 执行一条返回任务的查询，条件片段由调用方给出。
func (s *Store) queryTasks(where string, args ...any) ([]task.Task, error) {
	q := `SELECT t.id, t.project_id, t.parent_id, t.title, t.body, t.status, t.priority,
	             t.start_kind, t.start_date, t.start_at, t.start_tz,
	             t.end_kind, t.end_date, t.end_at, t.end_tz,
	             t.completed_at, t.completed_due_at, t.canceled_at, t.estimate_minutes,
	             t.version, t.created_at, t.updated_at
	        FROM tasks t WHERE ` + where

	rows, err := s.pools.Read().Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询首页任务: %w", err)
	}
	defer rows.Close()

	out := []task.Task{}
	for rows.Next() {
		var (
			t                           task.Task
			status                      string
			parentID                    sql.NullString
			sk, sd, sa, stz             sql.NullString
			ek, ed, ea, etz             sql.NullString
			completedAt, completedDueAt sql.NullString
			canceledAt                  sql.NullString
			estimate                    sql.NullInt64
		)
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &parentID, &t.Title, &t.Body, &status, &t.Priority,
			&sk, &sd, &sa, &stz,
			&ek, &ed, &ea, &etz,
			&completedAt, &completedDueAt, &canceledAt, &estimate,
			&t.Version, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取首页任务: %w", err)
		}
		t.Status = task.Status(status)
		if parentID.Valid {
			v := parentID.String
			t.ParentID = &v
		}
		t.PlannedStart = task.MakePlan(sk.String, sd.String, sa.String, stz.String)
		t.PlannedEnd = task.MakePlan(ek.String, ed.String, ea.String, etz.String)
		if completedAt.Valid {
			v := completedAt.String
			t.CompletedAt = &v
		}
		if completedDueAt.Valid {
			v := completedDueAt.String
			t.CompletedDueAt = &v
		}
		if canceledAt.Valid {
			v := canceledAt.String
			t.CanceledAt = &v
		}
		if estimate.Valid {
			v := int(estimate.Int64)
			t.EstimateMinutes = &v
		}
		t.Overdue = task.IsOverdue(t, time.Now())
		out = append(out, t)
	}
	return out, rows.Err()
}

// entries 读取某天的手动加入或压制记录。
func (s *Store) entries(date, kind string) (map[string]bool, error) {
	rows, err := s.pools.Read().Query(
		`SELECT task_id FROM my_day_entries WHERE local_date = ? AND kind = ?`, date, kind)
	if err != nil {
		return nil, fmt.Errorf("读取我的一天记录: %w", err)
	}
	defer rows.Close()

	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// Pick 把任务手动加入某天的清单。
func (s *Store) Pick(date, taskID string) error {
	if date == "" {
		date = s.Today()
	}
	if err := s.requireLiveTask(taskID); err != nil {
		return err
	}
	return s.upsert(date, taskID, "picked")
}

// Dismiss 让任务当天不再自动出现在首页。第二天若仍在区间内会重新出现。
func (s *Store) Dismiss(date, taskID string) error {
	if date == "" {
		date = s.Today()
	}
	if err := s.requireLiveTask(taskID); err != nil {
		return err
	}
	return s.upsert(date, taskID, "dismissed")
}

// requireLiveTask 确认任务存在且未被删除。
//
// 只写一行 SELECT id 而不是「查到就用」：目的是给出明确的 404，
// 而不是让外键在插入时才报一个用户看不懂的错误。
func (s *Store) requireLiveTask(taskID string) error {
	var id string
	err := s.pools.Read().QueryRow(
		`SELECT id FROM tasks WHERE id = ? AND deleted_at IS NULL`, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.TaskNotFound, "任务不存在")
	}
	if err != nil {
		return fmt.Errorf("读取任务: %w", err)
	}
	return nil
}

// Unpick 从某天的清单移出手动加入的任务。
func (s *Store) Unpick(date, taskID string) error {
	if date == "" {
		date = s.Today()
	}
	if _, err := s.pools.Write().Exec(
		`DELETE FROM my_day_entries WHERE local_date = ? AND task_id = ? AND kind = 'picked'`,
		date, taskID); err != nil {
		return fmt.Errorf("移出我的一天: %w", err)
	}
	return nil
}

// ClearDismiss 撤销当天的压制，让任务重新自动出现。
func (s *Store) ClearDismiss(date, taskID string) error {
	if date == "" {
		date = s.Today()
	}
	if _, err := s.pools.Write().Exec(
		`DELETE FROM my_day_entries WHERE local_date = ? AND task_id = ? AND kind = 'dismissed'`,
		date, taskID); err != nil {
		return fmt.Errorf("撤销压制: %w", err)
	}
	return nil
}

// CarryOver 把前一天未完成的手动任务搬到今天。
//
// 只搬调用方指定的那些：忽略（不传）的任务留在原项目，不会丢失。
// 前一天的手动记录保留不动，这样「昨天我做了哪些」仍然可查。
func (s *Store) CarryOver(fromDate, toDate string, taskIDs []string) (int, error) {
	if fromDate == "" || toDate == "" {
		return 0, apierr.New(apierr.InvalidArgument, "必须提供 from 与 to 日期")
	}
	if _, err := time.Parse("2006-01-02", fromDate); err != nil {
		return 0, apierr.New(apierr.InvalidArgument, "from 日期格式无效")
	}
	if _, err := time.Parse("2006-01-02", toDate); err != nil {
		return 0, apierr.New(apierr.InvalidArgument, "to 日期格式无效")
	}

	prev, err := s.entries(fromDate, "picked")
	if err != nil {
		return 0, err
	}

	n := 0
	for _, id := range taskIDs {
		if !prev[id] {
			// 只允许搬前一天确实手动加入过的任务，避免这个接口
			// 变成「任意任务随便塞进今天」的后门。
			continue
		}
		if err := s.Pick(toDate, id); err != nil {
			if apierr.CodeOf(err) == apierr.TaskNotFound {
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// upsert 写入一条手动记录。
//
// 同一 (日期, 任务) 是主键，所以「先压制再手动加入」会发生冲突。
// 这里用覆盖语义：最后一次操作生效，符合用户直觉。
func (s *Store) upsert(date, taskID, kind string) error {
	if _, err := s.pools.Write().Exec(
		`INSERT INTO my_day_entries(local_date, task_id, kind, created_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(local_date, task_id) DO UPDATE SET kind = excluded.kind, created_at = excluded.created_at`,
		date, taskID, kind, nowUTC()); err != nil {
		return fmt.Errorf("写入我的一天记录: %w", err)
	}
	return nil
}

// dayBounds 返回本地日期对应的 UTC 秒区间 [start, end)。
//
// 单位必须是秒：tasks.start_sort / end_sort 由 task.sortColumns 用
// `t.UTC().Unix()` 写入，是秒级时间戳。这里若用 UnixMicro 会差 6 个数量级，
// 表现为「区间比较恒真或恒假」——所有任务都被判为覆盖当天，或一条都不命中。
//
// 逐日推算而不是加减 24 小时：夏令时切换日只有 23 或 25 小时，
// 用固定 24 小时会让边界落在错误的一天。
func dayBounds(date string, loc *time.Location) (start, end int64, err error) {
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return 0, 0, apierr.New(apierr.InvalidArgument, "日期格式无效")
	}
	next := d.AddDate(0, 0, 1)
	return d.UTC().Unix(), next.UTC().Unix(), nil
}

// prevDate 返回前一天的日期串，解析失败返回空串。
func prevDate(date string) string {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return ""
	}
	return d.AddDate(0, 0, -1).Format("2006-01-02")
}

// NewID 生成记录主键，供需要独立 id 的场景使用。
func NewID() string { return idgen.New() }
