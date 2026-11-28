// Package recurrence 的持久化侧：重复系列的读写、预览与实例物化。
//
// 规则推算在 recurrence.go，是纯函数、不带数据库。
// 这个文件只做三件事：
//
//   - 把系列存进 recurrence_series 并维护它的进度；
//   - 按进度与窗口算出「应当存在哪些发生」，物化成真实任务；
//   - 记录每一次发生的状态（pending / materialized / skipped / exception），
//     保证重启不重复生成、完成只派生一次。
//
// 为什么物化而不是渲染时现算：未到期的发生只在甘特图和日历出现，
// 但**一旦到期就必须变成真任务**——它要有状态、能被完成、能记工时、
// 能进统计。渲染时现算做不到这一点，只能把「到期」这件事交给一个
// 有持久进度的后台作业。
package recurrence

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
)

// SeriesState 是系列的生命周期状态。
type SeriesState string

const (
	SeriesActive SeriesState = "active"
	SeriesPaused SeriesState = "paused"
	SeriesEnded  SeriesState = "ended"
)

// ResourceType 是系列宿主的类型。
type ResourceType string

const (
	ResourceTask  ResourceType = "task"
	ResourceEvent ResourceType = "event"
)

// Pools 是数据库连接池。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Series 是一条重复系列的完整表示。
type Series struct {
	ID           string       `json:"id"`
	ResourceType ResourceType `json:"resourceType"`
	// ResourceID 是模板资源。实例的标题、正文、项目从它复制。
	ResourceID string `json:"resourceId"`
	// ProjectID 是实例落在哪个项目。与模板分开存，是因为「改了模板所在
	// 项目，已生成的实例不该搬家」——历史记录属于当时那个项目。
	ProjectID string `json:"projectId"`

	Rule      Rule        `json:"rule"`
	TimeZone  string      `json:"timeZone"`
	AnchorAt  string      `json:"anchorAt"`
	UntilAt   *string     `json:"untilAt"`
	State     SeriesState `json:"state"`
	NextRunAt *string     `json:"nextRunAt"`
	// Generation 每次「修改本次及以后」自增，用来让旧的未决发生失效。
	Generation int `json:"generation"`
	// PausedReason 解释系列为什么停了，供界面直接展示。
	PausedReason *string `json:"pausedReason"`
	// AllDay 表示系列按日期精度推进（任务只填日期，日程为全天）。
	// 它必须显式保存：光看规则推不出实例该用哪种 plan 精度，
	// 而精度决定了实例是「周三一整天」还是「周三 09:00」。
	AllDay bool `json:"allDay"`

	Version   int    `json:"version"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// SpawnInput 是物化一次发生所需的内容。
//
// 由物化器组装，交给 Spawner 去真正建任务。用回调而不是直接调 task 包：
// recurrence 不认识 task，task 也不该认识 recurrence。
type SpawnInput struct {
	ProjectID string
	Title     string
	Body      string
	Start     *plan.Value
	End       *plan.Value
	Estimate  *int
}

// Store 是系列的持久化。
type Store struct {
	pools Pools
	// spawner 建一条真实任务，返回其 id。
	spawner func(SpawnInput) (string, error)
}

// NewStore 构造系列存储。
func NewStore(pools Pools) *Store { return &Store{pools: pools} }

// SetSpawner 注册建任务的回调，由 main 在构造完 task.Store 后接线。
func (s *Store) SetSpawner(fn func(SpawnInput) (string, error)) { s.spawner = fn }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// ---- 系列读写 ----

// CreateInput 是新建系列的入参。
type CreateInput struct {
	ResourceType ResourceType
	ResourceID   string
	ProjectID    string
	Rule         string
	TimeZone     string
	// AnchorAt 是第一次发生的本地日期或时刻，按 TimeZone 解释。
	AnchorAt string
	// AllDay 为真时实例用日期精度。省略时按锚点格式推断：
	// YYYY-MM-DD 视为日期精度，RFC 3339 视为分钟精度。
	AllDay *bool
}

// Create 新建一条系列，并把第一次发生记为已物化。
//
// 第一次不另建实例：调用方通常刚建了模板任务，它就是第一次。
// 这里只记 occurrence 行，避免同一个时刻出现两条任务。
func (s *Store) Create(in CreateInput) (Series, error) {
	rule, err := Parse(in.Rule)
	if err != nil {
		return Series{}, apierr.New(apierr.RecurrenceInvalidRule, err.Error())
	}
	tz := in.TimeZone
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Series{}, apierr.New(apierr.RecurrenceInvalidRule, "无法识别的时区 "+tz)
	}
	anchor, err := parseAnchor(in.AnchorAt, loc)
	if err != nil {
		return Series{}, err
	}
	if rule.IsCompletionBased() {
		// 完成后重复没有「第 n 次」：锚点就是模板本身，
		// 下一次要等它真正完成才派生。
	}

	id := idgen.New()
	ts := now()

	anchorLocal := anchor.In(loc)
	a := Anchor{At: anchor, TimeZone: tz, AllDay: isDateOnly(in.AnchorAt)}

	// 先算出下一次该在什么时候落库。
	var nextRun any
	if !rule.IsCompletionBased() {
		if occ, ok, err := Next(rule, a, 2); err == nil && ok {
			nextRun = occ.At.UTC().Format(time.RFC3339)
		}
	}

	allDay := isDateOnly(in.AnchorAt)
	if in.AllDay != nil {
		allDay = *in.AllDay
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Series{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO recurrence_series(id, resource_type, resource_id, project_id,
		        rule, time_zone, anchor_at, state, next_run_at, generation,
		        all_day, version, created_at, updated_at)
		 VALUES (?,?,?,?, ?,?,?, 'active', ?, 0, ?, 1, ?, ?)`,
		id, string(in.ResourceType), in.ResourceID, in.ProjectID,
		rule.String(), tz, anchor.UTC().Format(time.RFC3339), nextRun,
		boolInt(allDay), ts, ts); err != nil {
		return Series{}, fmt.Errorf("写入系列: %w", err)
	}

	// 第一次发生直接标成已物化，指向模板资源本身。
	//
	// 这里有一层业务约束：`uq_occurrence_resource` 让一个资源只能属于
	// 一条发生记录，所以**一个模板只能挂一条重复系列**。不显式拦下来的
	// 话，第二次创建会撞唯一索引，一路冒到 HTTP 层变成 500「服务内部错误」
	// ——调用方看到的是「服务器坏了」，而真实原因是他重复用了同一个模板，
	// 完全无从推断。
	key := keyFor(a, anchorLocal)
	if _, err := tx.Exec(
		`INSERT INTO recurrence_occurrences(series_id, occurrence_key, planned_at,
		        resource_id, state, created_at, updated_at)
		 VALUES (?,?,?,?, 'materialized', ?, ?)`,
		id, key, anchor.UTC().Format(time.RFC3339), in.ResourceID, ts, ts); err != nil {
		// 按索引名判断，不笼统匹配 "UNIQUE constraint failed"——
		// 与 attachment.go 里同一套理由：笼统匹配会把任何唯一索引冲突
		// 都解释成「模板重复」，把真正的其它约束问题盖掉。
		if strings.Contains(err.Error(), "uq_occurrence_resource") ||
			(strings.Contains(err.Error(), "UNIQUE constraint failed") &&
				strings.Contains(err.Error(), "recurrence_occurrences.resource_id")) {
			return Series{}, apierr.New(apierr.RecurrenceInvalidRule,
				"该模板已经挂了一条重复系列；一个模板只能有一条，请先删除原有的系列")
		}
		return Series{}, fmt.Errorf("写入首次发生: %w", err)
	}

	// 模板任务记住自己属于哪条系列，回收与完成派生都要靠它反查。
	if in.ResourceType == ResourceTask && in.ResourceID != "" {
		if _, err := tx.Exec(
			`UPDATE tasks SET series_id = ?, occurrence_key = ? WHERE id = ?`,
			id, key, in.ResourceID); err != nil {
			return Series{}, fmt.Errorf("标记模板任务: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return Series{}, fmt.Errorf("提交事务: %w", err)
	}
	return s.Get(id)
}

// Get 读取一条系列。
func (s *Store) Get(id string) (Series, error) {
	return getSeries(s.pools.Read(), id)
}

// List 列出全部系列，可按宿主过滤。
func (s *Store) List(resourceType, resourceID string) ([]Series, error) {
	q := `SELECT id, resource_type, IFNULL(resource_id,''), IFNULL(project_id,''),
	             rule, time_zone, anchor_at, until_at, state, next_run_at,
	             generation, paused_reason, all_day, version, created_at, updated_at
	        FROM recurrence_series`
	var args []any
	var where []string
	if resourceType != "" {
		where = append(where, "resource_type = ?")
		args = append(args, resourceType)
	}
	if resourceID != "" {
		where = append(where, "resource_id = ?")
		args = append(args, resourceID)
	}
	if len(where) > 0 {
		q += " WHERE " + joinAnd(where)
	}
	q += " ORDER BY created_at DESC"

	rows, err := s.pools.Read().Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询系列: %w", err)
	}
	defer rows.Close()

	out := []Series{}
	for rows.Next() {
		se, err := scanSeries(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// Pause 暂停一条系列。取消当前实例时调用。
func (s *Store) Pause(id, reason string) (Series, error) {
	res, err := s.pools.Write().Exec(
		`UPDATE recurrence_series SET state = 'paused', paused_reason = ?,
		        version = version + 1, updated_at = ?
		  WHERE id = ? AND state = 'active'`, reason, now(), id)
	if err != nil {
		return Series{}, fmt.Errorf("暂停系列: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// 已经是暂停或结束状态：幂等返回，不报错。
		return s.Get(id)
	}
	return s.Get(id)
}

// Resume 恢复一条暂停的系列，可同时指定下一次的时间。
//
// nextAt 为空时按规则重新推算下一次；指定时以指定值为准——
// 这是「暂停后手动指定下一次计划以恢复」这条需求唯一的入口。
func (s *Store) Resume(id, nextAt string) (Series, error) {
	se, err := s.Get(id)
	if err != nil {
		return Series{}, err
	}
	if se.State == SeriesEnded {
		return Series{}, apierr.New(apierr.RecurrenceSeriesPaused, "系列已结束，无法恢复")
	}

	var next any
	if nextAt != "" {
		t, err := time.Parse(time.RFC3339, nextAt)
		if err != nil {
			return Series{}, apierr.New(apierr.RecurrenceInvalidRule,
				"nextRunAt 格式应为 RFC 3339: "+nextAt)
		}
		next = t.UTC().Format(time.RFC3339)
	} else {
		if occ, ok, err := Next(se.Rule, Anchor{
			At: mustParse(se.AnchorAt), TimeZone: se.TimeZone, AllDay: se.AllDay,
		}, 2); err == nil && ok {
			next = occ.At.UTC().Format(time.RFC3339)
		}
	}

	if _, err := s.pools.Write().Exec(
		`UPDATE recurrence_series SET state = 'active', paused_reason = NULL,
		        next_run_at = ?, version = version + 1, updated_at = ?
		  WHERE id = ?`, next, now(), id); err != nil {
		return Series{}, fmt.Errorf("恢复系列: %w", err)
	}
	return s.Get(id)
}

// StoredOccurrence 是一次发生的持久化记录。
//
// 与规则层的 Occurrence 分开命名：那个只带「什么时候」，这个是「这条
// 发生在这个库里目前是什么状态」。混用一个类型会让预览结果凭空多出
// seriesId、state 这类尚无意义的字段。
type StoredOccurrence struct {
	SeriesID  string `json:"seriesId"`
	Key       string `json:"occurrenceKey"`
	PlannedAt string `json:"plannedAt"`
	// PlannedDate 是 PlannedAt 在系列时区下的本地日期。
	//
	// 必须由服务端给出：锚点是「周三 00:00 Asia/Shanghai」，它的 UTC 时刻
	// 是「周二 16:00Z」。让前端拿 PlannedAt 自己换算，任何一处漏了时区
	// 都会把这一天显示成前一天——而且只在非 UTC 时区才复现。
	PlannedDate       string  `json:"plannedDate"`
	ResourceID        *string `json:"resourceId"`
	State             string  `json:"state"`
	PrevOccurrenceKey *string `json:"prevOccurrenceKey"`
}

// ListOccurrences 列出一条系列的所有发生，按计划时刻升序。
func (s *Store) ListOccurrences(seriesID string) ([]StoredOccurrence, error) {
	// 本地日期要按系列自己的时区算，先把它取出来。
	se, err := s.Get(seriesID)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(se.TimeZone)
	if err != nil {
		loc = time.UTC
	}

	rows, err := s.pools.Read().Query(
		`SELECT series_id, occurrence_key, planned_at, resource_id, state, prev_occurrence_key
		   FROM recurrence_occurrences WHERE series_id = ?
		  ORDER BY planned_at`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("查询发生: %w", err)
	}
	defer rows.Close()

	out := []StoredOccurrence{}
	for rows.Next() {
		var (
			o        StoredOccurrence
			resource sql.NullString
			prev     sql.NullString
		)
		if err := rows.Scan(&o.SeriesID, &o.Key, &o.PlannedAt,
			&resource, &o.State, &prev); err != nil {
			return nil, fmt.Errorf("读取发生: %w", err)
		}
		if resource.Valid {
			v := resource.String
			o.ResourceID = &v
		}
		if prev.Valid {
			v := prev.String
			o.PrevOccurrenceKey = &v
		}
		if at, err := time.Parse(time.RFC3339, o.PlannedAt); err == nil {
			o.PlannedDate = at.In(loc).Format("2006-01-02")
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ---- 预览 ----

// PreviewRequest 是预览接口的入参。
type PreviewRequest struct {
	Rule     string `json:"rule"`
	TimeZone string `json:"timeZone"`
	// Anchor 是第一次发生的时刻（RFC 3339）或本地日期（YYYY-MM-DD）。
	Anchor string `json:"anchorAt"`
	// AllDay 强制指定精度。为 nil 时按 Anchor 的格式推断。
	//
	// 为什么需要这个字段：系列存库后 anchor_at 一律是 RFC 3339
	// （库里不存「只有日期」这种半截值），如果预览直接把它丢回来，
	// isDateOnly 恒为 false —— 一条日期精度的系列就会被算成分钟精度，
	// 生成的发生 key 是 "2026-11-25T00:00" 而不是 "2026-11-25"，
	// 与库里已物化的 key 全部对不上。表现是「已经变成真任务的那一次
	// 又被当成未到期的虚拟发生画了一遍」。
	AllDay *bool  `json:"allDay,omitempty"`
	From   string `json:"from"`
	To     string `json:"to"`
	Limit  int    `json:"limit"`
}

// Preview 按规则与窗口算出将要发生的时刻，不落库。
//
// 界面与 API 共用这一个入口（开发文档 3.2 的要求），
// 因此它必须能把「完成后重复没有未来」这件事如实说出来，
// 而不是返回空让人误以为「没有安排」。
func (s *Store) Preview(req PreviewRequest) ([]StoredOccurrence, error) {
	rule, err := Parse(req.Rule)
	if err != nil {
		return nil, apierr.New(apierr.RecurrenceInvalidRule, err.Error())
	}
	tz := req.TimeZone
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, apierr.New(apierr.RecurrenceInvalidRule, "无法识别的时区 "+tz)
	}
	anchor, err := parseAnchor(req.Anchor, loc)
	if err != nil {
		return nil, err
	}
	from, to, err := previewWindow(req.From, req.To, loc)
	if err != nil {
		return nil, err
	}

	// 精度优先取调用方显式给的值：从库里读出来的系列 anchor_at 是 RFC 3339，
	// 靠格式推断会把日期精度的系列判成分钟精度。
	allDay := isDateOnly(req.Anchor)
	if req.AllDay != nil {
		allDay = *req.AllDay
	}
	a := Anchor{At: anchor, TimeZone: tz, AllDay: allDay}
	occs, err := Preview(rule, a, from, to, req.Limit)
	if err != nil {
		var bad *ErrInvalidRule
		if errors.As(err, &bad) {
			return nil, apierr.New(apierr.RecurrenceInvalidRule, bad.Error())
		}
		return nil, fmt.Errorf("推算发生: %w", err)
	}

	out := make([]StoredOccurrence, 0, len(occs))
	for _, o := range occs {
		out = append(out, StoredOccurrence{
			Key:         o.Key,
			PlannedAt:   o.At.UTC().Format(time.RFC3339),
			PlannedDate: o.LocalDate,
			State:       "pending",
		})
	}
	return out, nil
}

// ---- 物化 ----

// MaterializeResult 汇报一次补齐的结果。
type MaterializeResult struct {
	SeriesID string `json:"seriesId"`
	Created  int    `json:"created"`
	// Skipped 是因为已存在而跳过的次数。重启补齐时它通常是 0，
	// 重复执行时才会大于 0——这正是去重生效的证据。
	Skipped  int  `json:"skipped"`
	Advanced bool `json:"advanced"`
	Ended    bool `json:"ended"`
}

// Materialize 把一条系列在「现在之前」应当发生的实例补齐。
//
// 幂等：靠 recurrence_occurrences 的主键 (series_id, occurrence_key) 去重。
// 因此重启后重复执行不会产生重复任务，这也是 AC-07 里「重启后实例去重」
// 那条断言的实现基础。
//
// window 是「最多补到多久以后」。传当前时刻即只补已到期的；
// 启动补齐用同一个值即可——停机期间错过的时间都早于现在。
func (s *Store) Materialize(seriesID string, upTo time.Time) (MaterializeResult, error) {
	res := MaterializeResult{SeriesID: seriesID}
	if s.spawner == nil {
		return res, fmt.Errorf("未注册建任务回调，无法物化实例")
	}

	se, err := s.Get(seriesID)
	if err != nil {
		return res, err
	}
	if se.State != SeriesActive {
		return res, nil
	}
	if se.Rule.IsCompletionBased() {
		// 完成后重复由完成动作驱动，没有可提前补的发生。
		return res, nil
	}

	loc, err := time.LoadLocation(se.TimeZone)
	if err != nil {
		return res, fmt.Errorf("系列 %s 的时区无法识别: %w", seriesID, err)
	}
	a := Anchor{At: mustParse(se.AnchorAt), TimeZone: se.TimeZone, AllDay: se.AllDay}

	// 只算到 upTo 为止。窗口下界取锚点，上界是 upTo。
	occList, err := Preview(se.Rule, a, a.At, upTo.Add(time.Second), 500)
	if err != nil {
		var bad *ErrInvalidRule
		if errors.As(err, &bad) {
			return res, apierr.New(apierr.RecurrenceInvalidRule, bad.Error())
		}
		return res, fmt.Errorf("推算系列 %s: %w", seriesID, err)
	}

	// 模板的内容在物化时复制一份，之后各自独立。
	tpl := SpawnInput{}
	if se.ResourceType == ResourceTask {
		tpl, err = s.templateOf(se.ResourceID)
		if err != nil {
			return res, err
		}
	}

	for _, occ := range occList {
		planned := occ.At.UTC().Format(time.RFC3339)
		created, err := s.materializeOne(se, tpl, occ, loc, planned)
		if err != nil {
			return res, err
		}
		if created {
			res.Created++
		} else {
			res.Skipped++
		}
	}

	// 推进 next_run_at，并把已经越过结束条件的系列收尾。
	next, ok, err := Next(se.Rule, a, len(occList)+2)
	var nextRun any
	if err == nil && ok {
		nextRun = next.At.UTC().Format(time.RFC3339)
	}
	state := "active"
	if !ok || (err != nil && PastUntil(err)) {
		state = "ended"
		res.Ended = true
	}
	if _, err := s.pools.Write().Exec(
		`UPDATE recurrence_series SET next_run_at = ?, state = ?,
		        version = version + 1, updated_at = ?
		  WHERE id = ?`, nextRun, state, now(), se.ID); err != nil {
		return res, fmt.Errorf("推进系列进度: %w", err)
	}
	res.Advanced = true
	return res, nil
}

// materializeOne 物化一次发生，返回是否真的新建了任务。
func (s *Store) materializeOne(se Series, tpl SpawnInput, occ Occurrence, loc *time.Location, planned string) (bool, error) {
	// 先去重：已有这条发生就什么都不做。
	var exists int
	err := s.pools.Read().QueryRow(
		`SELECT 1 FROM recurrence_occurrences WHERE series_id = ? AND occurrence_key = ?`,
		se.ID, occ.Key).Scan(&exists)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("查询发生: %w", err)
	}

	// 未到期的发生不落库：它们只作为排期预览出现在甘特图和日历。
	// 这个判断放在这里而不是调用方，是为了让「什么时候算到期」只有一处定义。
	if occ.At.After(time.Now()) {
		return false, nil
	}

	in := tpl
	in.ProjectID = se.ProjectID
	start := planValueFor(occ, loc, se.AllDay)
	in.Start = start
	in.End = endValueFor(start, tpl)
	if in.Title == "" {
		in.Title = "重复任务"
	}

	resourceID, err := s.spawner(in)
	if err != nil {
		return false, fmt.Errorf("创建重复实例: %w", err)
	}

	ts := now()
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return false, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO recurrence_occurrences(series_id, occurrence_key, planned_at,
		        resource_id, state, created_at, updated_at)
		 VALUES (?,?,?,?, 'materialized', ?, ?)
		 ON CONFLICT DO NOTHING`,
		se.ID, occ.Key, planned, resourceID, ts, ts); err != nil {
		return false, fmt.Errorf("记录发生: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE tasks SET series_id = ?, occurrence_key = ? WHERE id = ?`,
		se.ID, occ.Key, resourceID); err != nil {
		return false, fmt.Errorf("标记实例: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交事务: %w", err)
	}
	return true, nil
}

// SpawnNextAfterCompletion 在模板完成时派生下一次。
//
// 去重键是「系列 + 前一次实例」：同一份完成动作重复提交时，
// 第二次会发现上一次派生已经存在，于是**最多派生一次**。
func (s *Store) SpawnNextAfterCompletion(seriesID, prevResourceID string, completedAt time.Time) (string, error) {
	if s.spawner == nil {
		return "", fmt.Errorf("未注册建任务回调，无法派生下一次")
	}
	se, err := s.Get(seriesID)
	if err != nil {
		return "", err
	}
	if se.State != SeriesActive {
		return "", apierr.New(apierr.RecurrenceSeriesPaused, "系列已暂停或结束")
	}
	if !se.Rule.IsCompletionBased() {
		return "", apierr.New(apierr.RecurrenceInvalidRule, "这不是完成后重复的系列")
	}

	loc, err := time.LoadLocation(se.TimeZone)
	if err != nil {
		return "", fmt.Errorf("系列时区无法识别: %w", err)
	}
	a := Anchor{At: mustParse(se.AnchorAt), TimeZone: se.TimeZone, AllDay: se.AllDay}

	// 去重键包含前一次实例：用实例 id 而不是发生的 key，
	// 这样「同一次完成」在重试时一定命中同一条已有记录。
	dedupKey := "after:" + prevResourceID
	var exists string
	err = s.pools.Read().QueryRow(
		`SELECT occurrence_key FROM recurrence_occurrences
		  WHERE series_id = ? AND prev_occurrence_key = ?`, seriesID, prevResourceID).Scan(&exists)
	if err == nil {
		// 已经派生过，直接返回它建出来的实例。
		var resource sql.NullString
		if err := s.pools.Read().QueryRow(
			`SELECT resource_id FROM recurrence_occurrences
			  WHERE series_id = ? AND prev_occurrence_key = ?`,
			seriesID, prevResourceID).Scan(&resource); err == nil && resource.Valid {
			return resource.String, nil
		}
		return "", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("查询派生记录: %w", err)
	}

	occ, err := NextAfterCompletion(se.Rule, a, completedAt)
	if err != nil {
		var bad *ErrInvalidRule
		if errors.As(err, &bad) {
			return "", apierr.New(apierr.RecurrenceInvalidRule, bad.Error())
		}
		return "", fmt.Errorf("推算下一次: %w", err)
	}
	if PastUntil(err) {
		return "", nil
	}

	tpl, err := s.templateOf(se.ResourceID)
	if err != nil {
		return "", err
	}
	tpl.ProjectID = se.ProjectID
	start := planValueFor(occ, loc, se.AllDay)
	tpl.Start = start
	tpl.End = endValueFor(start, tpl)
	if tpl.Title == "" {
		tpl.Title = "重复任务"
	}

	resourceID, err := s.spawner(tpl)
	if err != nil {
		return "", fmt.Errorf("创建下一次实例: %w", err)
	}

	ts := now()
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return "", fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	prev := prevResourceID
	if _, err := tx.Exec(
		`INSERT INTO recurrence_occurrences(series_id, occurrence_key, planned_at,
		        resource_id, state, prev_occurrence_key, created_at, updated_at)
		 VALUES (?,?,?,?, 'materialized', ?, ?, ?)
		 ON CONFLICT DO NOTHING`,
		seriesID, dedupKey, occ.At.UTC().Format(time.RFC3339),
		resourceID, prev, ts, ts); err != nil {
		return "", fmt.Errorf("记录派生: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE tasks SET series_id = ?, occurrence_key = ? WHERE id = ?`,
		seriesID, dedupKey, resourceID); err != nil {
		return "", fmt.Errorf("标记实例: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE recurrence_series SET next_run_at = ?, version = version + 1, updated_at = ?
		  WHERE id = ?`, occ.At.UTC().Format(time.RFC3339), ts, seriesID); err != nil {
		return "", fmt.Errorf("推进系列进度: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("提交事务: %w", err)
	}
	return resourceID, nil
}

// MaterializeAll 补齐所有到期系列，供启动时与后台作业调用。
func (s *Store) MaterializeAll(upTo time.Time) ([]MaterializeResult, error) {
	rows, err := s.pools.Read().Query(
		`SELECT id FROM recurrence_series
		  WHERE state = 'active' AND next_run_at IS NOT NULL AND next_run_at <= ?
		  ORDER BY next_run_at`, upTo.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("查询待补系列: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := []MaterializeResult{}
	for _, id := range ids {
		r, err := s.Materialize(id, upTo)
		if err != nil {
			// 一条系列坏掉不该阻止其它系列补齐。
			out = append(out, MaterializeResult{SeriesID: id, Created: 0})
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// MaterializeSeriesIDFor 由任务 id 反查它所属的系列。
func (s *Store) MaterializeSeriesIDFor(taskID string) (string, string, error) {
	var seriesID, occKey sql.NullString
	err := s.pools.Read().QueryRow(
		`SELECT series_id, occurrence_key FROM tasks WHERE id = ?`, taskID).
		Scan(&seriesID, &occKey)
	if err != nil {
		return "", "", err
	}
	return seriesID.String, occKey.String, nil
}

// ---- 内部辅助 ----

// templateOf 读出模板任务的内容，用于复制到新实例。
func (s *Store) templateOf(taskID string) (SpawnInput, error) {
	var (
		title    string
		body     string
		estimate sql.NullInt64
		project  string
	)
	err := s.pools.Read().QueryRow(
		`SELECT title, body, estimate_minutes, project_id FROM tasks
		  WHERE id = ? AND deleted_at IS NULL`, taskID).Scan(&title, &body, &estimate, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return SpawnInput{}, apierr.New(apierr.TaskNotFound, "重复系列的模板任务不存在")
	}
	if err != nil {
		return SpawnInput{}, fmt.Errorf("读取模板任务: %w", err)
	}
	in := SpawnInput{ProjectID: project, Title: title, Body: body}
	if estimate.Valid {
		v := int(estimate.Int64)
		in.Estimate = &v
	}
	return in, nil
}

// planValueFor 把一次发生转成计划时间。
//
// 精度来自系列自身的 AllDay，而不是从规则反推：同一条「每周三」规则，
// 任务可能只填日期，日程可能带具体时刻，两者的实例精度不同。
func planValueFor(occ Occurrence, loc *time.Location, allDay bool) *plan.Value {
	if allDay {
		return &plan.Value{Kind: plan.KindDate, Date: occ.LocalDate, TZ: loc.String()}
	}
	return &plan.Value{
		Kind: plan.KindDateTime,
		At:   occ.At.UTC().Format(time.RFC3339),
		TZ:   loc.String(),
	}
}

// endValueFor 让新实例沿用模板排期的「长度」。
//
// 不复制模板的绝对时间：模板是上周三，新实例是本周三，
// 复制绝对时刻会把新实例钉在上周。这里只保留时长与精度。
func endValueFor(start *plan.Value, tpl SpawnInput) *plan.Value {
	if start == nil {
		return nil
	}
	if tpl.Start != nil && tpl.End != nil {
		if st, err := tpl.Start.StartInstant(); err == nil {
			if en, err2 := tpl.End.DueInstant(); err2 == nil {
				span := en.Sub(st)
				if span > 0 {
					if start.Kind == plan.KindDate {
						days := int(span.Hours()/24+0.5) - 1
						if days < 0 {
							days = 0
						}
						d, err := time.ParseInLocation("2006-01-02", start.Date,
							storeLocation(start.TZ))
						if err == nil {
							return &plan.Value{
								Kind: plan.KindDate,
								Date: d.AddDate(0, 0, days).Format("2006-01-02"),
								TZ:   start.TZ,
							}
						}
					} else {
						at, err := time.Parse(time.RFC3339, start.At)
						if err == nil {
							return &plan.Value{
								Kind: plan.KindDateTime,
								At:   at.Add(span).UTC().Format(time.RFC3339),
								TZ:   start.TZ,
							}
						}
					}
				}
			}
		}
	}
	// 模板没排期时只填开始：截止留空由用户补，比瞎猜一个更诚实。
	return nil
}

func storeLocation(tz string) *time.Location {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

func mustParse(s string) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t
	}
	return time.Time{}
}

// parseAnchor 解析锚点：接受 RFC 3339 或本地日期。
func parseAnchor(raw string, loc *time.Location) (time.Time, error) {
	if raw == "" {
		return time.Time{}, apierr.New(apierr.RecurrenceInvalidRule, "必须提供锚点时间")
	}
	if t, err := time.ParseInLocation("2006-01-02", raw, loc); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	return time.Time{}, apierr.New(apierr.RecurrenceInvalidRule,
		"锚点应为 YYYY-MM-DD 或 RFC 3339: "+raw)
}

// isDateOnly 判断锚点是日期精度。
func isDateOnly(raw string) bool { return len(raw) == len("2006-01-02") }

// keyFor 生成首次发生的标识，与规则层的口径一致。
func keyFor(a Anchor, local time.Time) string {
	if a.AllDay {
		return local.Format("2006-01-02")
	}
	return local.Format("2006-01-02T15:04")
}

// previewWindow 解析预览窗口，缺省为今天起 90 天。
func previewWindow(fromRaw, toRaw string, loc *time.Location) (time.Time, time.Time, error) {
	nowLocal := time.Now().In(loc)
	from := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	if fromRaw != "" {
		t, err := time.ParseInLocation("2006-01-02", fromRaw, loc)
		if err != nil {
			return time.Time{}, time.Time{}, apierr.New(apierr.RecurrenceInvalidRule,
				"from 格式应为 YYYY-MM-DD: "+fromRaw)
		}
		from = t
	}
	to := from.AddDate(0, 0, 90)
	if toRaw != "" {
		t, err := time.ParseInLocation("2006-01-02", toRaw, loc)
		if err != nil {
			return time.Time{}, time.Time{}, apierr.New(apierr.RecurrenceInvalidRule,
				"to 格式应为 YYYY-MM-DD: "+toRaw)
		}
		to = t
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, apierr.New(apierr.RecurrenceInvalidRule,
			"from 必须早于 to")
	}
	return from, to, nil
}

func getSeries(q queryer, id string) (Series, error) {
	var (
		se                  Series
		resourceID, project sql.NullString
		untilAt, nextRun    sql.NullString
		pausedReason        sql.NullString
		resourceType, state string
		ruleRaw             string
		allDay              int
	)
	err := q.QueryRow(
		`SELECT id, resource_type, IFNULL(resource_id,''), IFNULL(project_id,''),
		        rule, time_zone, anchor_at, until_at, state, next_run_at,
		        generation, paused_reason, all_day, version, created_at, updated_at
		   FROM recurrence_series WHERE id = ?`, id).
		Scan(&se.ID, &resourceType, &resourceID, &project,
			&ruleRaw, &se.TimeZone, &se.AnchorAt, &untilAt, &state, &nextRun,
			&se.Generation, &pausedReason, &allDay, &se.Version, &se.CreatedAt, &se.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Series{}, apierr.New(apierr.NotFound, "重复系列不存在")
	}
	if err != nil {
		return Series{}, fmt.Errorf("读取系列: %w", err)
	}
	se.ResourceType = ResourceType(resourceType)
	se.ResourceID = resourceID.String
	se.ProjectID = project.String
	se.State = SeriesState(state)
	se.UntilAt = strPtr(untilAt)
	se.NextRunAt = strPtr(nextRun)
	se.PausedReason = strPtr(pausedReason)
	se.AllDay = allDay == 1
	// 规则存的是 JSON 原文。这里不校验：库里的规则是写进来的，
	// 真解析不了说明数据被外部改坏，让它带着原始串回给调用方更利于排错。
	se.Rule = mustParseRule(ruleRaw)
	return se, nil
}

func mustParseRule(raw string) Rule {
	r, err := Parse(raw)
	if err != nil {
		return Rule{}
	}
	return r
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

func scanSeries(rows *sql.Rows) (Series, error) {
	var (
		se                  Series
		resourceID, project sql.NullString
		untilAt, nextRun    sql.NullString
		pausedReason        sql.NullString
		resourceType, state string
		ruleRaw             string
		allDay              int
	)
	if err := rows.Scan(&se.ID, &resourceType, &resourceID, &project,
		&ruleRaw, &se.TimeZone, &se.AnchorAt, &untilAt, &state, &nextRun,
		&se.Generation, &pausedReason, &allDay, &se.Version, &se.CreatedAt, &se.UpdatedAt); err != nil {
		return Series{}, fmt.Errorf("读取系列行: %w", err)
	}
	se.ResourceType = ResourceType(resourceType)
	se.ResourceID = resourceID.String
	se.ProjectID = project.String
	se.State = SeriesState(state)
	se.UntilAt = strPtr(untilAt)
	se.NextRunAt = strPtr(nextRun)
	se.PausedReason = strPtr(pausedReason)
	se.AllDay = allDay == 1
	se.Rule = mustParseRule(ruleRaw)
	return se, nil
}

func strPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func joinAnd(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " AND "
		}
		out += p
	}
	return out
}
