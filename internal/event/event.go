// Package event 实现日程（Event）的读写与窗口查询。
//
// 日程与任务刻意分开：日程不参与任务统计、不进搜索索引、不属于任何项目。
// 两者只在甘特图和日历这两个「排期视图」里汇合，因此本包不引用 task 包，
// 避免出现 task ↔ event 的互相依赖。
//
// 时间口径（与 plan 包一致，不重新发明一套）：
//
//   - 全天日程用左闭右开的本地日期区间 [startDate, endDate)。
//     「11 月 27 日一整天」存 startDate=2026-11-27、endDate=2026-11-28。
//     界面显示为一天，但存储上是两个不同的日期——这是为了支持跨天日程
//     （演练两天 = 27 到 29）时不用引入第二套语义。
//   - 定时日程用 RFC 3339 时间戳，同样左闭右开。
//   - 时区按记录自己的 TimeZone 解释，不跟随请求方的偏好：
//     出差时建的日程，回家后仍应显示在出差当地的那一天。
package event

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// DefaultTimeZone 是新建日程的缺省时区。
const DefaultTimeZone = "Asia/Shanghai"

// Pools 是数据库连接池，与 task / dependency 包保持同一种形状。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Event 是一条日程。
type Event struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Note  string `json:"note"`

	// AllDay 为真时用 StartDate/EndDate，为假时用 StartAt/EndAt。
	// 两组字段互斥，另一组输出为 null。
	AllDay bool `json:"allDay"`

	// StartDate 与 EndDate 是本地日期 YYYY-MM-DD。
	// 全天日程的 EndDate 是排他的：一日活动的 EndDate 是次日。
	StartDate *string `json:"startDate"`
	EndDate   *string `json:"endDate"`

	// StartAt 与 EndAt 是 RFC 3339 的 UTC 时间戳。
	StartAt *string `json:"startAt"`
	EndAt   *string `json:"endAt"`

	TimeZone  string `json:"timeZone"`
	Version   int    `json:"version"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// Input 是新建与更新的入参。
//
// 新建时 AllDay 与两组字段一起给出；更新时本包用完整替换语义
// （见 Update），因此同样要求给全，避免「改了半天时区，日期却还是全天」
// 这种半新半旧的状态。
type Input struct {
	Title     string
	Note      string
	AllDay    bool
	StartDate string
	EndDate   string
	StartAt   string
	EndAt     string
	TimeZone  string
}

// Store 是日程的持久化。
type Store struct{ pools Pools }

// NewStore 构造日程存储。
func NewStore(pools Pools) *Store { return &Store{pools: pools} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// ---- 时间口径 ----

// normalize 校验并规范化入参，返回可直接入库的四列。
//
// 这一步是整包唯一的时间校验点：Create 与 Update 都走它，
// 保证「什么算合法日程」只有一处定义。
func normalize(in Input) (Input, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return in, apierr.New(apierr.InvalidArgument, "日程标题不能为空").
			WithFields(map[string]string{"title": "必填"})
	}
	if len([]rune(in.Title)) > 500 {
		return in, apierr.New(apierr.InvalidArgument, "日程标题不能超过 500 字").
			WithFields(map[string]string{"title": "最多 500 字"})
	}

	tz := strings.TrimSpace(in.TimeZone)
	if tz == "" {
		tz = DefaultTimeZone
	}
	// 时区只在此处校验一次：后面 Bounds 会重新加载，因为它是从库里
	// 读出来的记录上的时区，可能与本次入参不同（例如读旧数据）。
	if _, err := time.LoadLocation(tz); err != nil {
		return in, apierr.New(apierr.InvalidArgument, "无法识别的时区 "+tz).
			WithFields(map[string]string{"timeZone": "应为 IANA 时区名，例如 Asia/Shanghai"})
	}
	in.TimeZone = tz

	if in.AllDay {
		// 全天日程只认日期。时刻字段被静默丢弃而不是报错：
		// 前端从「定时」切到「全天」时常常还留着旧值，为此报错只会
		// 让用户困惑于一个他并没有填的字段。
		in.StartAt, in.EndAt = "", ""
		if in.StartDate == "" {
			return in, apierr.New(apierr.InvalidArgument, "全天日程必须提供开始日期").
				WithFields(map[string]string{"startDate": "必填"})
		}
		if in.EndDate == "" {
			// 只给一个日期时按「一整天」处理，结束日期落次日。
			// 这是最常见的输入，要求调用方自己算次日只会增加出错面。
			d, err := parseDate(in.StartDate)
			if err != nil {
				return in, err
			}
			in.EndDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
		start, err := parseDate(in.StartDate)
		if err != nil {
			return in, err
		}
		end, err := parseDate(in.EndDate)
		if err != nil {
			return in, err
		}
		if !end.After(start) {
			return in, apierr.New(apierr.InvalidArgument, "全天日程的结束日期必须晚于开始日期").
				WithFields(map[string]string{"endDate": "左闭右开：一日活动的结束日期为次日"})
		}
		return in, nil
	}

	// 定时日程只认时刻。
	in.StartDate, in.EndDate = "", ""
	if in.StartAt == "" {
		return in, apierr.New(apierr.InvalidArgument, "定时日程必须提供开始时间").
			WithFields(map[string]string{"startAt": "必填"})
	}
	start, err := time.Parse(time.RFC3339, in.StartAt)
	if err != nil {
		return in, apierr.New(apierr.InvalidArgument, "开始时间格式应为 RFC 3339: "+in.StartAt).
			WithFields(map[string]string{"startAt": "格式应为 RFC 3339"})
	}
	end := start
	if in.EndAt != "" {
		end, err = time.Parse(time.RFC3339, in.EndAt)
		if err != nil {
			return in, apierr.New(apierr.InvalidArgument, "结束时间格式应为 RFC 3339: "+in.EndAt).
				WithFields(map[string]string{"endAt": "格式应为 RFC 3339"})
		}
	}
	if end.Before(start) {
		return in, apierr.New(apierr.InvalidArgument, "日程的结束时间不能早于开始时间").
			WithFields(map[string]string{"endAt": "不能早于开始时间"})
	}
	in.StartAt = start.UTC().Format(time.RFC3339)
	// 未给结束时间时按零长日程存，区间查询仍能命中（见 Bounds）。
	in.EndAt = end.UTC().Format(time.RFC3339)
	return in, nil
}

func parseDate(s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, apierr.New(apierr.InvalidArgument, "日期格式应为 YYYY-MM-DD: "+s).
			WithFields(map[string]string{"date": "格式应为 YYYY-MM-DD"})
	}
	return t, nil
}

// Bound 是一条日程在绝对时间轴上的左右端点，用于窗口查询与排序。
//
// 全天日程按记录自己的时区把本地日期换算成绝对时刻：
// 开始 = 开始日当地零点，结束 = 结束日当地零点（本来就是次日的零点，
// 因此左闭右开自然成立，不需要再加一天）。
type Bound struct {
	Start time.Time
	End   time.Time
}

// Bounds 计算日程的绝对时间边界。
func (e Event) Bounds() (Bound, error) {
	loc, err := time.LoadLocation(e.TimeZone)
	if err != nil {
		return Bound{}, fmt.Errorf("日程 %s 的时区 %q 无法识别", e.ID, e.TimeZone)
	}

	if e.AllDay {
		if e.StartDate == nil || e.EndDate == nil {
			return Bound{}, fmt.Errorf("全天日程 %s 缺少日期", e.ID)
		}
		start, err := time.ParseInLocation("2006-01-02", *e.StartDate, loc)
		if err != nil {
			return Bound{}, fmt.Errorf("日程 %s 的开始日期无效: %w", e.ID, err)
		}
		end, err := time.ParseInLocation("2006-01-02", *e.EndDate, loc)
		if err != nil {
			return Bound{}, fmt.Errorf("日程 %s 的结束日期无效: %w", e.ID, err)
		}
		return Bound{Start: start, End: end}, nil
	}

	if e.StartAt == nil {
		return Bound{}, fmt.Errorf("定时日程 %s 缺少开始时间", e.ID)
	}
	start, err := time.Parse(time.RFC3339, *e.StartAt)
	if err != nil {
		return Bound{}, fmt.Errorf("日程 %s 的开始时间无效: %w", e.ID, err)
	}
	end := start
	if e.EndAt != nil {
		if end, err = time.Parse(time.RFC3339, *e.EndAt); err != nil {
			return Bound{}, fmt.Errorf("日程 %s 的结束时间无效: %w", e.ID, err)
		}
	}
	// 零长日程（只有开始时间）在重叠判断里会永远「不算重叠」，
	// 因为 start < end' AND end > start' 在 end == start 时退化成
	// 严格包含判断。给它一个极小的宽限期让它能被窗口命中。
	if !end.After(start) {
		end = start.Add(time.Second)
	}
	return Bound{Start: start, End: end}, nil
}

// ---- 读写 ----

// Create 新建一条日程。
func (s *Store) Create(in Input) (Event, error) {
	in, err := normalize(in)
	if err != nil {
		return Event{}, err
	}

	id := idgen.New()
	ts := now()
	if _, err := s.pools.Write().Exec(
		`INSERT INTO events(id, title, note, is_all_day,
		        start_date, end_date, start_at, end_at,
		        time_zone, version, created_at, updated_at)
		 VALUES (?,?,?,?, ?,?,?,?, ?, 1, ?, ?)`,
		id, in.Title, in.Note, boolInt(in.AllDay),
		nullStr(in.StartDate), nullStr(in.EndDate), nullStr(in.StartAt), nullStr(in.EndAt),
		in.TimeZone, ts, ts); err != nil {
		return Event{}, fmt.Errorf("写入日程: %w", err)
	}
	return s.Get(id)
}

// Get 读取单条日程。
func (s *Store) Get(id string) (Event, error) {
	return getOne(s.pools.Read(), id)
}

func getOne(q queryer, id string) (Event, error) {
	var (
		e                  Event
		isAllDay           int
		startDate, endDate sql.NullString
		startAt, endAt     sql.NullString
	)
	err := q.QueryRow(
		`SELECT id, title, note, is_all_day,
		        start_date, end_date, start_at, end_at,
		        time_zone, version, created_at, updated_at
		   FROM events WHERE id = ?`, id).
		Scan(&e.ID, &e.Title, &e.Note, &isAllDay,
			&startDate, &endDate, &startAt, &endAt,
			&e.TimeZone, &e.Version, &e.CreatedAt, &e.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, apierr.New(apierr.NotFound, "日程不存在")
	}
	if err != nil {
		return Event{}, fmt.Errorf("读取日程: %w", err)
	}
	e.AllDay = isAllDay == 1
	e.StartDate = strPtr(startDate)
	e.EndDate = strPtr(endDate)
	e.StartAt = strPtr(startAt)
	e.EndAt = strPtr(endAt)
	return e, nil
}

// Update 完整替换一条日程的字段。
//
// 这里刻意不用「部分更新」：日程的两套时间字段互斥，部分更新的语义
// 会退化成「传 startDate 但忘传 allDay 就把一条定时日程改成半全天」。
// 前端本来就拿着完整对象在编辑，整体提交更不容易错。
func (s *Store) Update(id string, in Input, version int) (Event, error) {
	in, err := normalize(in)
	if err != nil {
		return Event{}, err
	}

	res, err := s.pools.Write().Exec(
		`UPDATE events SET title = ?, note = ?, is_all_day = ?,
		        start_date = ?, end_date = ?, start_at = ?, end_at = ?,
		        time_zone = ?, version = version + 1, updated_at = ?
		  WHERE id = ? AND version = ?`,
		in.Title, in.Note, boolInt(in.AllDay),
		nullStr(in.StartDate), nullStr(in.EndDate), nullStr(in.StartAt), nullStr(in.EndAt),
		in.TimeZone, now(), id, version)
	if err != nil {
		return Event{}, fmt.Errorf("更新日程: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Event{}, fmt.Errorf("读取影响行数: %w", err)
	}
	if n == 0 {
		// 分清「不存在」与「版本不符」：两者动作不同，
		// 一个该刷新视图，一个该先读一次。
		if _, err := s.Get(id); err != nil {
			return Event{}, err
		}
		return Event{}, apierr.New(apierr.VersionConflict, "日程已被修改，请刷新后重试")
	}
	return s.Get(id)
}

// Delete 删除一条日程。日程没有回收站，删除即消失。
func (s *Store) Delete(id string, version int) error {
	res, err := s.pools.Write().Exec(
		`DELETE FROM events WHERE id = ? AND version = ?`, id, version)
	if err != nil {
		return fmt.Errorf("删除日程: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取影响行数: %w", err)
	}
	if n == 0 {
		if _, err := s.Get(id); err != nil {
			return err
		}
		return apierr.New(apierr.VersionConflict, "日程已被修改，请刷新后重试")
	}
	return nil
}

// ---- 窗口查询 ----

// WindowQuery 是窗口查询的入参。
//
// From 与 To 是绝对时刻，左闭右开，由调用方按用户时区把日期窗口换算好
// 再传进来。这样本包不必知道「用户想看哪一天」这种界面问题。
type WindowQuery struct {
	From time.Time
	To   time.Time
	// Limit 为 0 时用缺省值。窗口查询不分页——一个月的日程不可能多到
	// 需要翻页，硬塞游标只会让前端多一层状态。
	Limit int
}

const (
	defaultLimit = 500
	maxLimit     = 2000
)

// InWindow 返回与 [From, To) 有交集的日程，按开始时刻升序。
//
// 重叠判定在 SQL 里做（start < to AND end > from），不在内存里两两比较。
// 全天日程没有绝对时刻列，因此用本地日期与窗口的本地日期做粗筛：
// 先用日期窗口把候选缩到「可能相关的那几天」，再在内存里用 Bounds
// 精确判断——这样日期型的比较走 idx_events_start_date，不必全表扫。
func (s *Store) InWindow(q WindowQuery) ([]Event, error) {
	if !q.From.Before(q.To) {
		return nil, apierr.New(apierr.InvalidArgument, "窗口的起点必须早于终点").
			WithFields(map[string]string{"from": "必须早于 to"})
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	fromStr := q.From.UTC().Format(time.RFC3339)
	toStr := q.To.UTC().Format(time.RFC3339)
	// 日期型的粗筛边界放宽一天：日程自己的时区可能与窗口时区不同，
	// 本地日期会前后偏移一天。粗筛只用来减少候选，精确判断交给 Bounds。
	fromDate := q.From.UTC().AddDate(0, 0, -1).Format("2006-01-02")
	toDate := q.To.UTC().AddDate(0, 0, 1).Format("2006-01-02")

	rows, err := s.pools.Read().Query(
		`SELECT id, title, note, is_all_day,
		        start_date, end_date, start_at, end_at,
		        time_zone, version, created_at, updated_at
		   FROM events
		  WHERE (is_all_day = 0
		         AND start_at IS NOT NULL
		         AND start_at < ?
		         AND IFNULL(NULLIF(end_at,''), start_at) >= ?)
		     OR (is_all_day = 1
		         AND start_date IS NOT NULL
		         AND start_date < ?
		         AND IFNULL(end_date, start_date) >= ?)
		  ORDER BY IFNULL(start_at, start_date), id
		  LIMIT ?`,
		toStr, fromStr, toDate, fromDate, limit)
	if err != nil {
		return nil, fmt.Errorf("查询日程窗口: %w", err)
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		// 精确判定：SQL 里那条 OR 只做粗筛，真正的左闭右开在这里。
		b, err := e.Bounds()
		if err != nil {
			// 单条数据坏了不该让整天的日历打不开。
			continue
		}
		if !b.Start.Before(q.To) || !b.End.After(q.From) {
			continue
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历日程窗口: %w", err)
	}
	return out, nil
}

// List 返回全部日程，按开始时刻倒序，用于「日程管理」列表。
func (s *Store) List(limit int) ([]Event, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	rows, err := s.pools.Read().Query(
		`SELECT id, title, note, is_all_day,
		        start_date, end_date, start_at, end_at,
		        time_zone, version, created_at, updated_at
		   FROM events
		  ORDER BY IFNULL(start_at, start_date) DESC, id DESC
		  LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("查询日程: %w", err)
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- 内部辅助 ----

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

func scanEvent(rows *sql.Rows) (Event, error) {
	var (
		e                  Event
		isAllDay           int
		startDate, endDate sql.NullString
		startAt, endAt     sql.NullString
	)
	if err := rows.Scan(&e.ID, &e.Title, &e.Note, &isAllDay,
		&startDate, &endDate, &startAt, &endAt,
		&e.TimeZone, &e.Version, &e.CreatedAt, &e.UpdatedAt); err != nil {
		return Event{}, fmt.Errorf("读取日程行: %w", err)
	}
	e.AllDay = isAllDay == 1
	e.StartDate = strPtr(startDate)
	e.EndDate = strPtr(endDate)
	e.StartAt = strPtr(startAt)
	e.EndAt = strPtr(endAt)
	return e, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func strPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}
