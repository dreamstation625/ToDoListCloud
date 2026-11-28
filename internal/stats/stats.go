// Package stats 实现统计指标。
//
// 四个端点按指标拆分（summary / trend / completion / workload），
// 不做一个「一次返回全部」的万能接口：统计页的每个卡片都独立刷新，
// 合在一起会让改一个筛选就得重算全部四项。
//
// 统计口径上有四条硬约束，都是踩过或差点踩到的：
//
//  1. **必须附加 `deleted_at IS NULL`**。开发文档 2.1 明确列了统计
//     在内——漏加条件不会有任何报错，只会让「已完成 120 项」里混进
//     回收站里的任务，而且数字看起来完全合理。
//
//  2. **虚拟发生绝不进统计**。重复系列的未到期发生只在 /gantt 与
//     /calendar 里出现（它们代表排期预览，不是已存在的事实）。
//     这一条在数据层天然成立：虚拟发生在 recurrence_series 里算出来，
//     根本没有 tasks 行。所以统计只要查 tasks 就不会误收——但反过来，
//     如果有人「为了显示完整」去 JOIN 系列表，就会立刻破坏这条边界。
//
//  3. **已取消不算完成，也不算未完成**。取消是独立状态：
//     算进完成率会让「完成率」虚高，算进未完成会让「待办还有 30 项」
//     里躺着用户主动放弃的东西。因此 total 里含 canceled，
//     但 openCount / completedCount 都不含它，并且单独给出 canceledCount。
//
//  4. **「按时完成」用完成时的截止快照**。任务完成后再改期，
//     当时是否按时这件事不能被改写（开发文档 2 节：原本完成时的
//     按时判断仍按当时快照计算）。所以判按时要比 completed_due_at，
//     不能用当前的 end 字段。
package stats

import (
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// Pools 是本包对连接池的最小依赖。
//
// 统计一律走读句柄（query_only）：长统计查询不该阻塞唯一写连接，
// 而且读句柄有多个连接，统计页并发刷新四个卡片不会互相排队。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Store 提供统计查询。
type Store struct {
	pools Pools
	loc   *time.Location
}

// NewStore 构造统计存储。loc 决定「今天」与按日分桶的边界。
func NewStore(pools Pools, loc *time.Location) *Store {
	if loc == nil {
		loc = time.Local
	}
	return &Store{pools: pools, loc: loc}
}

// Today 返回实例时区下的今天。
func (s *Store) Today() string {
	return time.Now().In(s.loc).Format("2006-01-02")
}

// Range 是统计的时间窗口。From/To 都是本地日期，From 含、To 不含。
type Range struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// resolve 给窗口补默认值，并校验顺序。
//
// 默认窗口是最近 30 天（含今天）。不设上限的风险很实际：一次
// 「从 2020 年到现在」的按日趋势会返回两千多个桶，前端图画不出来、
// 请求也慢，而用户真正想看的就是最近这段。
func (s *Store) resolve(from, to string) (Range, error) {
	today := time.Now().In(s.loc)
	if to == "" {
		to = today.AddDate(0, 0, 1).Format("2006-01-02") // 含今天，所以加一天
	}
	if from == "" {
		from = today.AddDate(0, 0, -29).Format("2006-01-02")
	}
	if from >= to {
		return Range{}, fmt.Errorf("起始日期必须早于结束日期")
	}
	// 上限 366 天：一年足够看年度趋势，再多按日给桶没有意义。
	f, err := time.Parse("2006-01-02", from)
	if err != nil {
		return Range{}, fmt.Errorf("起始日期格式错误")
	}
	t, err := time.Parse("2006-01-02", to)
	if err != nil {
		return Range{}, fmt.Errorf("结束日期格式错误")
	}
	if t.Sub(f) > 366*24*time.Hour {
		return Range{}, fmt.Errorf("统计窗口不能超过 366 天")
	}
	return Range{From: from, To: to}, nil
}

// Summary 是概览指标。
type Summary struct {
	Range Range `json:"range"`

	Total     int `json:"total"`
	Open      int `json:"open"`
	Completed int `json:"completed"`
	Canceled  int `json:"canceled"`
	Overdue   int `json:"overdue"`

	// WithDue 是「有截止时间」的任务数，让「逾期率」有分母。
	// 没有它时，用户看到「逾期 5 项」不知道该除以什么。
	WithDue int `json:"withDue"`

	// OnTime / Late 统计已完成任务里按时与迟到的条数。
	// 分母是「已完成且有截止快照」的那些，不是全部已完成。
	OnTime int `json:"onTime"`
	Late   int `json:"late"`

	// WorkMinutes 是窗口内登记的工时合计。
	WorkMinutes int `json:"workMinutes"`
	// EstimateMinutes 是窗口内任务的预计工时合计（只含有估时的）。
	EstimateMinutes int `json:"estimateMinutes"`
}

// row 是内部用的任务扁平表示，避免在聚合时反复解析 plan.Value。
type row struct {
	id             string
	projectID      string
	status         task.Status
	completedAt    sql.NullString
	completedDueAt sql.NullString
	endKind        sql.NullString
	endDate        sql.NullString
	endAt          sql.NullString
	endTZ          sql.NullString
	createdAt      string
	estimate       sql.NullInt64
}

// loadTasks 读取与窗口相关的任务。
//
// 「相关」的定义是：**创建于窗口内，或完成于窗口内**。
//
//   - 只按创建时间过滤，会漏掉「上个月创建、本周完成」的任务，
//     而「本周完成了什么」恰恰是用户最想看的那一格。
//   - 只按完成时间过滤，则「现在还有多少待办」这类当前状态指标会
//     只剩本周完成的那些，完全没有意义。
//
// 两者取并集。已取消的任务同样按这两个时间归属计入。
//
// from/to 是本地日期，created_at / completed_at 存 UTC 时间戳，
// 转换必须按实例时区做：东八区早上 8 点之前 UTC 还是前一天，
// 用 UTC 边界会把「今天新建的任务」算到昨天。
func (s *Store) loadTasks(from, to string) ([]row, error) {
	fromT, err := time.ParseInLocation("2006-01-02", from, s.loc)
	if err != nil {
		return nil, fmt.Errorf("解析起始日期: %w", err)
	}
	toT, err := time.ParseInLocation("2006-01-02", to, s.loc)
	if err != nil {
		return nil, fmt.Errorf("解析结束日期: %w", err)
	}
	fromUTC := fromT.UTC().Format(time.RFC3339)
	toUTC := toT.UTC().Format(time.RFC3339)

	rows, err := s.pools.Read().Query(`
		SELECT id, project_id, status, completed_at, completed_due_at,
		       end_kind, end_date, end_at, end_tz, created_at, estimate_minutes
		FROM tasks
		WHERE deleted_at IS NULL
		  AND ( (created_at >= ? AND created_at < ?)
		     OR (completed_at IS NOT NULL AND completed_at >= ? AND completed_at < ?) )`,
		fromUTC, toUTC, fromUTC, toUTC)
	if err != nil {
		return nil, fmt.Errorf("查询任务: %w", err)
	}
	defer rows.Close()

	// 返回空切片而不是 nil：前端对数组做 .length，null 会在渲染时炸。
	out := []row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.projectID, &r.status, &r.completedAt,
			&r.completedDueAt, &r.endKind, &r.endDate, &r.endAt, &r.endTZ,
			&r.createdAt, &r.estimate); err != nil {
			return nil, fmt.Errorf("读取任务: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// plannedEnd 把三列还原成 plan.Value。没有截止时间时返回 nil。
func (r row) plannedEnd() *plan.Value {
	if !r.endKind.Valid {
		return nil
	}
	v := &plan.Value{Kind: plan.Kind(r.endKind.String), TZ: r.endTZ.String}
	if r.endKind.String == string(plan.KindDate) {
		v.Date = r.endDate.String
	} else {
		v.At = r.endAt.String
	}
	if v.IsZero() {
		return nil
	}
	return v
}

// asTask 投影出 task.Task，只为复用 isOverdue 的判定口径。
//
// 自己再写一遍「未完成且有截止且已过期」看着更简单，但那意味着
// 两套逾期口径并存，日期精度「次日零点」的规则只要有一处漏改，
// 统计与列表就会给出不同的逾期数——这种不一致极难被发现。
func (r row) asTask() task.Task {
	t := task.Task{
		ID:        r.id,
		ProjectID: r.projectID,
		Status:    r.status,
		CreatedAt: r.createdAt,
	}
	if pe := r.plannedEnd(); pe != nil {
		t.PlannedEnd = pe
	}
	if r.completedAt.Valid {
		v := r.completedAt.String
		t.CompletedAt = &v
	}
	return t
}

// Summary 计算概览指标。
func (s *Store) Summary(from, to string) (Summary, error) {
	rng, err := s.resolve(from, to)
	if err != nil {
		return Summary{}, err
	}

	rows, err := s.loadTasks(rng.From, rng.To)
	if err != nil {
		return Summary{}, err
	}

	now := time.Now()
	out := Summary{Range: rng}

	for _, r := range rows {
		out.Total++
		switch r.status {
		case task.StatusCompleted:
			out.Completed++
		case task.StatusCanceled:
			out.Canceled++
		default:
			out.Open++
		}

		if r.plannedEnd() != nil {
			out.WithDue++
		}

		// 逾期只对当前仍未完成的任务有意义。
		if task.IsOverdue(r.asTask(), now) {
			out.Overdue++
		}

		// 按时/迟到：只看已完成且有截止快照的。
		if r.status == task.StatusCompleted && r.completedDueAt.Valid && r.completedAt.Valid {
			ca, err1 := time.Parse(time.RFC3339, r.completedAt.String)
			due, err2 := time.Parse(time.RFC3339, r.completedDueAt.String)
			if err1 == nil && err2 == nil {
				if !ca.After(due) {
					out.OnTime++
				} else {
					out.Late++
				}
			}
		}

		if r.estimate.Valid {
			out.EstimateMinutes += int(r.estimate.Int64)
		}
	}

	// 工时合计按 log_date 落窗口，且只算未删除任务上的。
	var work sql.NullInt64
	err = s.pools.Read().QueryRow(`
		SELECT SUM(w.minutes)
		FROM work_logs w
		JOIN tasks t ON t.id = w.task_id
		WHERE t.deleted_at IS NULL AND w.log_date >= ? AND w.log_date < ?`,
		rng.From, rng.To).Scan(&work)
	if err != nil {
		return Summary{}, fmt.Errorf("汇总工时: %w", err)
	}
	out.WorkMinutes = int(work.Int64)

	return out, nil
}

// Bucket 是趋势里的一个点。
type Bucket struct {
	// Date 是桶的起始本地日期（YYYY-MM-DD）。按周聚合时是那周的周一。
	Date string `json:"date"`

	// Created / Completed 是当天新建与完成的任务数。
	Created   int `json:"created"`
	Completed int `json:"completed"`
	// WorkMinutes 是当天登记的工时分钟数。
	WorkMinutes int `json:"workMinutes"`
}

// Trend 是时间趋势。
type Trend struct {
	Range Range `json:"range"`
	// Unit 是分桶粒度：day 或 week。
	Unit    string   `json:"unit"`
	Buckets []Bucket `json:"buckets"`
}

// Trend 返回按日或按周的趋势。
//
// 空桶必须补 0 而不是省略：前端按桶的个数画折线，中间少一天会让
// 折线直接把两端的点连起来，看起来像「那天有数据」。补零是让
// 「没有活动」这件事在图上可见。
func (s *Store) Trend(from, to, unit string) (Trend, error) {
	rng, err := s.resolve(from, to)
	if err != nil {
		return Trend{}, err
	}
	if unit == "" {
		unit = "day"
	}
	if unit != "day" && unit != "week" {
		return Trend{}, fmt.Errorf("unit 只能是 day 或 week")
	}

	rows, err := s.loadTasks(rng.From, rng.To)
	if err != nil {
		return Trend{}, err
	}

	// 以本地日期为键的计数器。
	created := map[string]int{}
	completed := map[string]int{}
	for _, r := range rows {
		if d := s.localDate(r.createdAt); d != "" {
			if d >= rng.From && d < rng.To {
				created[d]++
			}
		}
		if r.completedAt.Valid {
			if d := s.localDate(r.completedAt.String); d != "" {
				if d >= rng.From && d < rng.To {
					completed[d]++
				}
			}
		}
	}

	work := map[string]int{}
	wrows, err := s.pools.Read().Query(`
		SELECT w.log_date, SUM(w.minutes)
		FROM work_logs w
		JOIN tasks t ON t.id = w.task_id
		WHERE t.deleted_at IS NULL AND w.log_date >= ? AND w.log_date < ?
		GROUP BY w.log_date`, rng.From, rng.To)
	if err != nil {
		return Trend{}, fmt.Errorf("按日汇总工时: %w", err)
	}
	for wrows.Next() {
		var d string
		var m sql.NullInt64
		if err := wrows.Scan(&d, &m); err != nil {
			wrows.Close()
			return Trend{}, fmt.Errorf("读取工时汇总: %w", err)
		}
		work[d] = int(m.Int64)
	}
	wrows.Close()
	if err := wrows.Err(); err != nil {
		return Trend{}, err
	}

	// 按粒度铺满整个窗口，缺失的桶补 0。
	out := Trend{Range: rng, Unit: unit, Buckets: []Bucket{}}
	start, _ := time.ParseInLocation("2006-01-02", rng.From, s.loc)
	end, _ := time.ParseInLocation("2006-01-02", rng.To, s.loc)

	if unit == "week" {
		// 对齐到周一。Go 的 Weekday 里周日是 0，要映射成 7 才对。
		wd := int(start.Weekday())
		if wd == 0 {
			wd = 7
		}
		start = start.AddDate(0, 0, -(wd - 1))
	}

	for d := start; d.Before(end); {
		key := d.Format("2006-01-02")
		b := Bucket{Date: key}
		if unit == "day" {
			b.Created = created[key]
			b.Completed = completed[key]
			b.WorkMinutes = work[key]
			d = d.AddDate(0, 0, 1)
		} else {
			// 一周内的七天累加。注意累加时要用日期算术而不是加 7*24h：
			// 夏令时切换周只有 167 或 169 小时。
			for i := 0; i < 7; i++ {
				d2 := d.AddDate(0, 0, i)
				k2 := d2.Format("2006-01-02")
				b.Created += created[k2]
				b.Completed += completed[k2]
				b.WorkMinutes += work[k2]
			}
			d = d.AddDate(0, 0, 7)
		}
		out.Buckets = append(out.Buckets, b)
	}
	return out, nil
}

// localDate 把 UTC 时间戳转成实例时区下的本地日期。
func (s *Store) localDate(ts string) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ""
	}
	return t.In(s.loc).Format("2006-01-02")
}

// ProjectBreakdown 是单个项目的完成情况。
type ProjectBreakdown struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Total       int    `json:"total"`
	Completed   int    `json:"completed"`
	Canceled    int    `json:"canceled"`
	// Rate 是完成率（0~1），分母是 total - canceled。
	// 把取消的算进分母会让「放弃了 10 项」看起来像「完成率下降」，
	// 而用户主动取消不代表效率低。
	Rate float64 `json:"rate"`
}

// Completion 是完成率视图。
type Completion struct {
	Range Range `json:"range"`

	// Overall 是全窗口的完成率，口径同上。
	Overall float64 `json:"overall"`
	// OnTimeRate 是「按时完成」占比，分母是已完成且有截止快照的。
	OnTimeRate float64 `json:"onTimeRate"`

	Projects []ProjectBreakdown `json:"projects"`
}

// Completion 计算完成率，并按项目拆分。
func (s *Store) Completion(from, to string) (Completion, error) {
	rng, err := s.resolve(from, to)
	if err != nil {
		return Completion{}, err
	}

	rows, err := s.loadTasks(rng.From, rng.To)
	if err != nil {
		return Completion{}, err
	}

	// 项目名一次查出来，避免每个项目单独查一次（N+1）。
	names := map[string]string{}
	nrows, err := s.pools.Read().Query(
		`SELECT id, name FROM projects WHERE deleted_at IS NULL`)
	if err != nil {
		return Completion{}, fmt.Errorf("查询项目: %w", err)
	}
	for nrows.Next() {
		var id, name string
		if err := nrows.Scan(&id, &name); err != nil {
			nrows.Close()
			return Completion{}, fmt.Errorf("读取项目: %w", err)
		}
		names[id] = name
	}
	nrows.Close()

	agg := map[string]*ProjectBreakdown{}
	var total, completed, canceled int
	var onTimeEligible, onTime int

	for _, r := range rows {
		p := agg[r.projectID]
		if p == nil {
			p = &ProjectBreakdown{ProjectID: r.projectID, ProjectName: names[r.projectID]}
			agg[r.projectID] = p
		}
		total++
		p.Total++
		switch r.status {
		case task.StatusCompleted:
			completed++
			p.Completed++
		case task.StatusCanceled:
			canceled++
			p.Canceled++
		}

		if r.status == task.StatusCompleted && r.completedDueAt.Valid && r.completedAt.Valid {
			ca, e1 := time.Parse(time.RFC3339, r.completedAt.String)
			due, e2 := time.Parse(time.RFC3339, r.completedDueAt.String)
			if e1 == nil && e2 == nil {
				onTimeEligible++
				if !ca.After(due) {
					onTime++
				}
			}
		}
	}

	out := Completion{Range: rng, Projects: []ProjectBreakdown{}}
	if denom := total - canceled; denom > 0 {
		out.Overall = float64(completed) / float64(denom)
	}
	if onTimeEligible > 0 {
		out.OnTimeRate = float64(onTime) / float64(onTimeEligible)
	}

	for _, p := range agg {
		if denom := p.Total - p.Canceled; denom > 0 {
			p.Rate = float64(p.Completed) / float64(denom)
		}
		out.Projects = append(out.Projects, *p)
	}
	// 按总量降序，再看项目名，保证同一批数据每次的顺序一致。
	// 不排序的话 map 遍历顺序随机，前端图表的颜色会每次刷新都跳。
	sort.Slice(out.Projects, func(i, j int) bool {
		if out.Projects[i].Total != out.Projects[j].Total {
			return out.Projects[i].Total > out.Projects[j].Total
		}
		return out.Projects[i].ProjectName < out.Projects[j].ProjectName
	})

	return out, nil
}

// WorkloadCell 是工时负载的一个格子：某天某个项目投入了多少。
type WorkloadCell struct {
	Date        string `json:"date"`
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Minutes     int    `json:"minutes"`
}

// Workload 是工时负载。
type Workload struct {
	Range Range `json:"range"`
	// Total 是窗口内工时合计。
	Total int `json:"total"`
	// ByProject 是按项目汇总，降序。
	ByProject []ProjectWorkload `json:"byProject"`
	// Cells 是按日按项目的明细，供热力图用。
	Cells []WorkloadCell `json:"cells"`
}

// ProjectWorkload 是单项目的工时汇总。
type ProjectWorkload struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Minutes     int    `json:"minutes"`
}

// Workload 计算工时负载。
//
// 只看工时，不看预计工时：「负载」问的是已经投入了多少，
// 预计工时属于「计划」，两者混在一张图上会让用户分不清
// 哪个是事实、哪个是打算。
func (s *Store) Workload(from, to string) (Workload, error) {
	rng, err := s.resolve(from, to)
	if err != nil {
		return Workload{}, err
	}

	rows, err := s.pools.Read().Query(`
		SELECT w.log_date, t.project_id, p.name, SUM(w.minutes)
		FROM work_logs w
		JOIN tasks t ON t.id = w.task_id
		JOIN projects p ON p.id = t.project_id
		WHERE t.deleted_at IS NULL AND w.log_date >= ? AND w.log_date < ?
		GROUP BY w.log_date, t.project_id
		ORDER BY w.log_date, p.name`, rng.From, rng.To)
	if err != nil {
		return Workload{}, fmt.Errorf("查询工时负载: %w", err)
	}
	defer rows.Close()

	out := Workload{Range: rng, ByProject: []ProjectWorkload{}, Cells: []WorkloadCell{}}
	byProject := map[string]*ProjectWorkload{}
	order := []string{}

	for rows.Next() {
		var cell WorkloadCell
		if err := rows.Scan(&cell.Date, &cell.ProjectID, &cell.ProjectName, &cell.Minutes); err != nil {
			return Workload{}, fmt.Errorf("读取工时负载: %w", err)
		}
		out.Cells = append(out.Cells, cell)
		out.Total += cell.Minutes

		p := byProject[cell.ProjectID]
		if p == nil {
			p = &ProjectWorkload{ProjectID: cell.ProjectID, ProjectName: cell.ProjectName}
			byProject[cell.ProjectID] = p
			order = append(order, cell.ProjectID)
		}
		p.Minutes += cell.Minutes
	}
	if err := rows.Err(); err != nil {
		return Workload{}, err
	}

	for _, id := range order {
		out.ByProject = append(out.ByProject, *byProject[id])
	}
	sort.SliceStable(out.ByProject, func(i, j int) bool {
		if out.ByProject[i].Minutes != out.ByProject[j].Minutes {
			return out.ByProject[i].Minutes > out.ByProject[j].Minutes
		}
		return out.ByProject[i].ProjectName < out.ByProject[j].ProjectName
	})

	return out, nil
}
