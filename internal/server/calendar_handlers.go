package server

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/event"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/recurrence"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// ---- 日程 CRUD ----

// eventBody 是日程的请求体。
//
// 日期与时刻两组字段同时接受，由 allDay 决定哪组生效。这与库里
// 互斥的存储方式一致，也让前端在两种精度间切换时不必换端点。
type eventBody struct {
	Title     string  `json:"title"`
	Note      string  `json:"note"`
	AllDay    bool    `json:"allDay"`
	StartDate *string `json:"startDate"`
	EndDate   *string `json:"endDate"`
	StartAt   *string `json:"startAt"`
	EndAt     *string `json:"endAt"`
	TimeZone  string  `json:"timeZone"`
	Version   *int    `json:"version"`
}

func (b eventBody) input() event.Input {
	in := event.Input{
		Title:    b.Title,
		Note:     b.Note,
		AllDay:   b.AllDay,
		TimeZone: b.TimeZone,
	}
	if b.StartDate != nil {
		in.StartDate = *b.StartDate
	}
	if b.EndDate != nil {
		in.EndDate = *b.EndDate
	}
	if b.StartAt != nil {
		in.StartAt = *b.StartAt
	}
	if b.EndAt != nil {
		in.EndAt = *b.EndAt
	}
	return in
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "limit 必须是正整数"))
			return
		}
		limit = n
	}
	list, err := s.events.List(limit)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleCreateEvent(w http.ResponseWriter, r *http.Request) {
	var body eventBody
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	e, err := s.events.Create(body.input())
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

func (s *Server) handleGetEvent(w http.ResponseWriter, r *http.Request) {
	e, err := s.events.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) handlePatchEvent(w http.ResponseWriter, r *http.Request) {
	var body eventBody
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if body.Version == nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 version").
			WithFields(map[string]string{"version": "必填"}))
		return
	}
	e, err := s.events.Update(r.PathValue("id"), body.input(), *body.Version)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) handleDeleteEvent(w http.ResponseWriter, r *http.Request) {
	v, err := versionFromQuery(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := s.events.Delete(r.PathValue("id"), v); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 日历 ----

// calendarCell 是日历上一个格子的内容。
//
// 任务与日程放在同一个列表里但带 type 区分，是因为周视图的每一格
// 都要按时间顺序混排——分成两个数组前端还得再归并一次。
type calendarCell struct {
	Kind string `json:"type"` // "task" | "event"
	ID   string `json:"id"`

	Title  string `json:"title"`
	Status string `json:"status,omitempty"`

	AllDay    bool    `json:"allDay"`
	StartDate *string `json:"startDate"`
	EndDate   *string `json:"endDate"`
	StartAt   *string `json:"startAt"`
	EndAt     *string `json:"endAt"`

	// StartDateLocal 是按窗口时区换算后的开始日期，前端直接用它决定
	// 落在哪一格，不必自己再做一次时区换算。
	StartDateLocal string `json:"startDateLocal"`
	EndDateLocal   string `json:"endDateLocal"`

	// Unplanned 只对任务有意义：只排了一端的任务按那一端展示。
	Unplanned bool `json:"unplanned,omitempty"`
	// Conflict 表示与同项目其它任务重叠（仅任务）。
	Conflict  bool   `json:"conflict,omitempty"`
	ProjectID string `json:"projectId,omitempty"`

	// Virtual 与 OccurrenceKey 是重复系列的未到期发生。
	//
	// 这类条目只有发生标识，没有独立的任务或日程编号：它们代表
	// 排期预览，尚未成为事实，因此不出现在任务列表、搜索和统计里。
	Virtual       bool   `json:"virtual,omitempty"`
	OccurrenceKey string `json:"occurrenceKey,omitempty"`
	SeriesID      string `json:"seriesId,omitempty"`
}

type calendarResult struct {
	From  string         `json:"from"`
	To    string         `json:"to"`
	Items []calendarCell `json:"items"`
	// Today 是窗口时区下的今天，前端用来高亮，也用来判断「已过期」。
	Today string `json:"today"`

	// Truncated 表示窗口内的条目多到撞上了查询上限，返回的只是前若干条。
	//
	// 为什么要显式告诉前端：日历从「一周」扩到「半年」之后，窗口里的条目
	// 数量差了两个数量级。撞上上限时如果不作声，表现就是「某几个月的格子
	// 空着」——用户会以为那段时间真的没安排任务，而不是数据被截了。
	// 这种「看起来正常」的错误比报错难查得多，所以宁可多说一句。
	Truncated bool `json:"truncated,omitempty"`
}

// calendarWindowTaskLimit 是日历一次能取的任务上限。
//
// 取 2000 而不是沿用列表的 200：半年的窗口里堆几百条任务是常态，
// 拿列表上限去截窗口查询会让日历静默丢条目。这个数与 task.maxWindowLimit
// 对齐，取更大的值没有意义——store 会在那里再夹一次。
const calendarWindowTaskLimit = 2000

// handleCalendar 返回日期窗口内的任务与日程。
//
// 任务与日程在这里汇合——这是全项目唯一同时读两个领域的地方，
// 所以两边的区间口径必须对齐：都是左闭右开。
func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tz := q.Get("timeZone")
	if tz == "" {
		tz = s.cfg.TimeZone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "无法识别的时区 "+tz))
		return
	}
	from, to, err := parseWindow(q.Get("from"), q.Get("to"), loc)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	out := calendarResult{
		From:  from.Format("2006-01-02"),
		To:    to.Format("2006-01-02"),
		Items: []calendarCell{},
		Today: time.Now().In(loc).Format("2006-01-02"),
	}

	// ---- 任务 ----
	//
	// 用区间交集而不是按截止点筛：日历要的是「这一天出现过什么」，
	// 起止都在窗口外但跨过窗口的任务同样要画。
	tasks, err := s.tasks.InWindow(task.WindowQuery{
		ProjectID:  q.Get("projectId"),
		IncludeSub: q.Get("includeSubprojects") == "true",
		From:       from,
		To:         to,
		Limit:      calendarWindowTaskLimit,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	for _, t := range tasks {
		out.Items = append(out.Items, taskToCell(t, loc))
	}
	// 拿满即视为可能有截断。这里只能「可能」：正好 2000 条时多报一次
	// 提示，比漏报一次要好——前者只是多一句话，后者是看不见的缺数据。
	if len(tasks) >= calendarWindowTaskLimit {
		out.Truncated = true
	}

	// ---- 日程 ----
	events, err := s.events.InWindow(event.WindowQuery{From: from, To: to})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	for _, e := range events {
		out.Items = append(out.Items, eventToCell(e, loc))
	}

	// ---- 重复系列的未到期发生 ----
	//
	// 这类条目是排期预览，不是既成事实：只有 occurrenceKey 和 virtual 标记，
	// 没有独立 id。它们只在这里和甘特图出现，/tasks、搜索与统计一律不返回
	// ——否则「还没发生的事」会污染完成率与逾期数。
	//
	// 已经物化的发生不在这里重复出现：它已经变成真任务，走上面的任务分支。
	virtual, err := s.virtualOccurrences(from, to, loc)
	if err != nil {
		// 预览算不出来不该让整天的日历打不开。
		s.log.Warn("计算重复预览失败", "error", err)
	}
	out.Items = append(out.Items, virtual...)

	writeJSON(w, http.StatusOK, out)
}

// virtualOccurrences 算出窗口内尚未物化的重复发生，转成日历格子。
func (s *Server) virtualOccurrences(from, to time.Time, loc *time.Location) ([]calendarCell, error) {
	seriesList, err := s.series.List("", "")
	if err != nil {
		return nil, err
	}

	out := []calendarCell{}
	for _, se := range seriesList {
		if se.State != recurrence.SeriesActive {
			continue
		}
		// 完成后重复没有可预览的未来，跳过。
		if se.Rule.IsCompletionBased() {
			continue
		}

		// 已经物化的 key 集合，用来过滤「已经变成真任务」的那些。
		occRows, err := s.series.ListOccurrences(se.ID)
		if err != nil {
			return nil, err
		}
		materialized := make(map[string]bool, len(occRows))
		for _, o := range occRows {
			materialized[o.Key] = true
		}

		tplTitle := ""
		if se.ResourceID != "" {
			if t, err := s.tasks.Get(se.ResourceID); err == nil {
				tplTitle = t.Title
			}
		}
		if tplTitle == "" {
			tplTitle = "重复任务"
		}

		occs, err := s.series.Preview(recurrence.PreviewRequest{
			Rule:     se.Rule.String(),
			TimeZone: se.TimeZone,
			Anchor:   se.AnchorAt,
			// 显式传精度：se.AnchorAt 是 RFC 3339，靠格式推断会把日期
			// 精度的系列算成分钟精度，生成的 key 与库里已物化的对不上。
			AllDay: &se.AllDay,
			From:   from.Format("2006-01-02"),
			To:     to.Format("2006-01-02"),
			Limit:  200,
		})
		if err != nil {
			continue
		}
		for _, o := range occs {
			if materialized[o.Key] {
				continue // 已经物化成真任务，走任务分支。
			}
			at, err := time.Parse(time.RFC3339, o.PlannedAt)
			if err != nil {
				continue
			}
			dateLocal := at.In(loc).Format("2006-01-02")
			startAt := o.PlannedAt
			out = append(out, calendarCell{
				Kind:           "task",
				Title:          tplTitle,
				AllDay:         se.AllDay,
				StartAt:        &startAt,
				EndAt:          &startAt,
				StartDateLocal: dateLocal,
				EndDateLocal:   dateLocal,
				ProjectID:      se.ProjectID,
				Virtual:        true,
				OccurrenceKey:  o.Key,
				SeriesID:       se.ID,
			})
		}
	}
	return out, nil
}

func eventToCell(e event.Event, loc *time.Location) calendarCell {
	c := calendarCell{
		Kind:      "event",
		ID:        e.ID,
		Title:     e.Title,
		AllDay:    e.AllDay,
		StartDate: e.StartDate,
		EndDate:   e.EndDate,
		StartAt:   e.StartAt,
		EndAt:     e.EndAt,
	}
	if b, err := e.Bounds(); err == nil {
		c.StartDateLocal = b.Start.In(loc).Format("2006-01-02")
		// 全天日程的结束是排他边界，展示时退一天才是「最后一天」。
		last := b.End
		if e.AllDay {
			last = last.AddDate(0, 0, -1)
		}
		c.EndDateLocal = last.In(loc).Format("2006-01-02")
	}
	return c
}

func taskToCell(t task.Task, loc *time.Location) calendarCell {
	c := calendarCell{
		Kind:      "task",
		ID:        t.ID,
		Title:     t.Title,
		Status:    string(t.Status),
		ProjectID: t.ProjectID,
	}
	// 只排了一端时按那一端展示，不与「未排期」混同。
	switch {
	case t.PlannedStart != nil:
		c.AllDay = t.PlannedStart.Kind == plan.KindDate
		if c.AllDay {
			v := t.PlannedStart.Date
			c.StartDate = &v
		} else {
			v := t.PlannedStart.At
			c.StartAt = &v
		}
	}
	if t.PlannedEnd != nil {
		if t.PlannedEnd.Kind == plan.KindDate {
			v := t.PlannedEnd.Date
			c.EndDate = &v
		} else {
			v := t.PlannedEnd.At
			c.EndAt = &v
		}
	}
	c.Unplanned = t.PlannedStart == nil || t.PlannedEnd == nil

	if t.PlannedStart != nil {
		if st, err := t.PlannedStart.StartInstant(); err == nil {
			c.StartDateLocal = st.In(loc).Format("2006-01-02")
		}
	}
	if c.StartDateLocal == "" && t.PlannedEnd != nil {
		// 只有完成时间时落在截止那一格。
		if en, err := t.PlannedEnd.DueInstant(); err == nil {
			c.StartDateLocal = en.AddDate(0, 0, -1).In(loc).Format("2006-01-02")
		}
	}
	if c.EndDateLocal == "" {
		c.EndDateLocal = c.StartDateLocal
		if t.PlannedEnd != nil && t.PlannedEnd.Kind == plan.KindDate && t.PlannedEnd.Date != "" {
			c.EndDateLocal = t.PlannedEnd.Date
		}
	}
	return c
}

func firstOr(q url.Values, key, fallback string) string {
	if v, ok := q[key]; ok && len(v) > 0 && v[0] != "" {
		return v[0]
	}
	return fallback
}
