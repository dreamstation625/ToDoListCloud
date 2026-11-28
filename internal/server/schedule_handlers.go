package server

import (
	"net/http"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
	"github.com/dreamstation625/ToDoListCloud/internal/dependency"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// ---- 任务依赖 ----

// handleListDependencies 返回某个任务两侧的依赖与阻塞状态。
func (s *Server) handleListDependencies(w http.ResponseWriter, r *http.Request) {
	n, err := s.deps.List(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

// handleAddDependency 建立一条「前置完成 → 后续开始」的边。
//
// 请求体两种写法都接受：
//
//	{"predecessorId":"a","successorId":"b"}
//	{"predecessorId":"a"}      // 挂在路径任务之后，路径任务即后续
//
// 第二种更贴合界面：用户在任务 B 的详情页里挑一个前置，不需要
// 同时在请求里重复 B 的 ID。
func (s *Server) handleAddDependency(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PredecessorID string `json:"predecessorId"`
		SuccessorID   string `json:"successorId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	pathID := r.PathValue("id")
	successor := body.SuccessorID
	if successor == "" {
		successor = pathID
	}
	if body.PredecessorID == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 predecessorId").
			WithFields(map[string]string{"predecessorId": "必填"}))
		return
	}
	// 路径任务与请求体不一致时拒绝，而不是猜用户想连哪一条：
	// 静默按其中一边执行会让界面上的连线与数据库里的边对不上。
	if body.SuccessorID != "" && body.SuccessorID != pathID {
		apierr.Write(w, apierr.New(apierr.InvalidArgument,
			"successorId 与路径中的任务不一致").
			WithFields(map[string]string{"successorId": "应省略，或与路径任务相同"}))
		return
	}

	e, err := s.deps.Add(body.PredecessorID, successor)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

// handleRemoveDependency 删除一条依赖边。
// 被依赖方放在查询参数里，因为一条边有两个端点，路径里只能放一个。
func (s *Server) handleRemoveDependency(w http.ResponseWriter, r *http.Request) {
	pred := r.URL.Query().Get("predecessorId")
	if pred == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 predecessorId 查询参数").
			WithFields(map[string]string{"predecessorId": "必填"}))
		return
	}
	if err := s.deps.Remove(pred, r.PathValue("id")); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 排期冲突 ----

// handleTaskConflicts 检查某条任务的排期与同项目其它任务是否重叠。
//
// 是否「只提示不阻止」由偏好里的 ganttWarn 决定，但那个开关的含义是
// 「界面上是否显示提示」，不是「要不要检测」。接口总是如实返回冲突，
// 让调用方自己决定拿它做什么——把开关塞进后端会让关闭提示后连数据
// 都查不到，与其他视图的一致性就断了。
func (s *Server) handleTaskConflicts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.tasks.Get(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 两端必须都有排期才能判重叠。只排一端时不是「没冲突」，
	// 而是「判断不了」，两者要分开告诉前端。
	if t.PlannedStart == nil || t.PlannedEnd == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"conflicts":      []dependency.Conflict{},
			"unscheduled":    true,
			"warnEnabled":    s.preferenceBool(r, "gantt_warn", true),
			"conflictReason": "任务缺少完整的开始与完成时间，无法判断冲突",
		})
		return
	}
	start, err := t.PlannedStart.StartInstant()
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.TaskInvalidRange, "计划开始时间无效", err))
		return
	}
	end, err := t.PlannedEnd.DueInstant()
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.TaskInvalidRange, "计划完成时间无效", err))
		return
	}

	conflicts, err := s.deps.DetectConflicts(dependency.ConflictQuery{
		ExcludeTaskID: id, Start: start, End: end,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conflicts":   conflicts,
		"unscheduled": false,
		"warnEnabled": s.preferenceBool(r, "gantt_warn", true),
	})
}

// preferenceBool 读一个布尔型个人偏好。
//
// 只用于不影响写结果的展示类开关（甘特冲突提示、主题等）。
// 读不到时返回 fallback 而不是报错：让一个偏好把整个接口打成 500
// 是不划算的。写路径上的版本校验仍然严格。
func (s *Server) preferenceBool(r *http.Request, column string, fallback bool) bool {
	// column 来自代码常量而非用户输入，这里只做一次白名单断言，
	// 防止以后有人图省事把查询参数直接拼进来。
	switch column {
	case "gantt_warn":
	default:
		return fallback
	}
	sess, ok := authSessionFrom(r)
	if !ok {
		return fallback
	}
	var v int
	if err := s.pools.Read().QueryRow(
		`SELECT `+column+` FROM preferences WHERE user_id = ?`, sess.UserID).Scan(&v); err != nil {
		return fallback
	}
	return v == 1
}

// ---- 甘特图查询 ----

// ganttBar 是甘特图上的一条任务条。
type ganttBar struct {
	ID        string  `json:"id"`
	ProjectID string  `json:"projectId"`
	ParentID  *string `json:"parentId"`
	Title     string  `json:"title"`
	Status    string  `json:"status"`
	Priority  int     `json:"priority"`

	// StartDate/EndDate 是日期精度时的本地日期，定时精度时为 null。
	// 前端画条时优先用这两个，避免自己反算时区。
	StartDate *string `json:"startDate"`
	EndDate   *string `json:"endDate"`
	// StartAt/EndAt 是绝对时刻，无排期的一端为 null。
	StartAt *string `json:"startAt"`
	EndAt   *string `json:"endAt"`
	// AllDay 表示这条任务的排期是日期精度。
	AllDay bool `json:"allDay"`

	// Unplanned 表示开始或完成缺一端，无法画成一条完整的条。
	Unplanned bool `json:"unplanned"`
	// Conflict 标出这条任务与同项目其它任务重叠。
	Conflict bool `json:"conflict,omitempty"`
}

// ganttWindow 是甘特图的查询窗口与结果。
type ganttWindow struct {
	ProjectID string      `json:"projectId"`
	From      string      `json:"from"`
	To        string      `json:"to"`
	Bars      []ganttBar  `json:"bars"`
	Edges     []ganttEdge `json:"edges"`
	// Unplanned 是窗口外的未排期任务，单独列出，界面上放在底部待排区。
	Unplanned []ganttBar `json:"unplanned"`
	// Virtual 是尚未物化的重复发生。与 Bars 分开而不是混在一起：
	// 它们没有 id，前端拖动行为不同（要建正式记录而非改已有任务）。
	Virtual []virtualBar `json:"virtual"`
	// Warnings 是依赖排期冲突（前置完成晚于后续开始）。
	Warnings []ganttWarning `json:"warnings"`
	// WarnEnabled 是个人偏好里甘特冲突提示的开关。
	// 关闭时仍然返回 Warnings，由前端决定不显示——不显示和不知道是两件事。
	WarnEnabled bool `json:"warnEnabled"`
}

// virtualBar 是甘特图上的一个虚拟发生。
type virtualBar struct {
	ganttBar
	Virtual       bool   `json:"virtual"`
	OccurrenceKey string `json:"occurrenceKey"`
	SeriesID      string `json:"seriesId"`
}

// ganttEdge 是一条依赖连线。
type ganttEdge struct {
	PredecessorID string `json:"predecessorId"`
	SuccessorID   string `json:"successorId"`
}

// ganttWarning 是一次「前置还没做完，后面就要开始」的排期告警。
type ganttWarning struct {
	PredecessorID string `json:"predecessorId"`
	SuccessorID   string `json:"successorId"`
	Reason        string `json:"reason"`
	// Missing 表示两端有一端没排期，因此无法比较。
	Missing bool `json:"missing,omitempty"`
}

// handleGantt 返回某项目在日期窗口内的甘特数据。
//
// 窗口按用户时区的本地日期给出，转成绝对时刻后与任务排期比较。
// 不做分页：一个屏幕能显示的任务是有限的，翻页在这里只会让「整个项目
// 的全貌」这件事失去意义。上限靠窗口长度和项目规模控制。
func (s *Server) handleGantt(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	projectID := q.Get("projectId")
	if projectID == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 projectId").
			WithFields(map[string]string{"projectId": "必填"}))
		return
	}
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
	outIncludeSub := q.Get("includeSubprojects") == "true"

	// 先取项目内全部任务，再分「窗口内」与「未排期」。
	// 甘特图需要未排期任务来做待排区，所以不能只查窗口内的。
	all, err := s.tasks.List(task.ListFilter{
		ProjectID:  projectID,
		IncludeSub: q.Get("includeSubprojects") == "true",
		Limit:      2000,
		Sort:       task.SortPlannedStart,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}

	graph, err := s.deps.Load(projectID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	byID := make(map[string]dependency.Node, len(graph.Nodes))
	for _, n := range graph.Nodes {
		byID[n.ID] = n
	}

	out := ganttWindow{
		ProjectID:   projectID,
		From:        from.Format("2006-01-02"),
		To:          to.Format("2006-01-02"),
		Bars:        []ganttBar{},
		Virtual:     []virtualBar{},
		Edges:       []ganttEdge{},
		Unplanned:   []ganttBar{},
		Warnings:    []ganttWarning{},
		WarnEnabled: s.preferenceBool(r, "gantt_warn", true),
	}
	for _, e := range graph.Edges {
		out.Edges = append(out.Edges, ganttEdge{PredecessorID: e.PredecessorID, SuccessorID: e.SuccessorID})
	}

	// 先把所有任务转成 bar，顺便记下绝对区间供冲突与告警判定。
	type span struct {
		start, end time.Time
		ok         bool
	}
	spans := make(map[string]span, len(all.Items))
	bars := make([]ganttBar, 0, len(all.Items))
	for _, t := range all.Items {
		b := ganttBar{
			ID:        t.ID,
			ProjectID: t.ProjectID,
			ParentID:  t.ParentID,
			Title:     t.Title,
			Status:    string(t.Status),
			Priority:  t.Priority,
		}
		var sp span
		if t.PlannedStart != nil {
			b.AllDay = t.PlannedStart.Kind == plan.KindDate
			if b.AllDay {
				v := t.PlannedStart.Date
				b.StartDate = &v
			} else {
				v := t.PlannedStart.At
				b.StartAt = &v
			}
			if st, err := t.PlannedStart.StartInstant(); err == nil {
				sp.start = st
				sp.ok = true
			}
		}
		if t.PlannedEnd != nil {
			if t.PlannedEnd.Kind == plan.KindDate {
				v := t.PlannedEnd.Date
				b.EndDate = &v
			} else {
				v := t.PlannedEnd.At
				b.EndAt = &v
			}
			if en, err := t.PlannedEnd.DueInstant(); err == nil {
				sp.end = en
				sp.ok = sp.ok && true
			} else {
				sp.ok = false
			}
		} else {
			sp.ok = false
		}
		// 两端都有才是完整排期。
		if t.PlannedStart == nil || t.PlannedEnd == nil {
			sp.ok = false
		}
		// 日期型截止的 DueInstant 是次日零点，画条要减去它才对得上「这一天」。
		if sp.ok && t.PlannedEnd != nil && t.PlannedEnd.Kind == plan.KindDate {
			sp.end = sp.end.AddDate(0, 0, -1)
		}
		spans[t.ID] = sp
		b.Unplanned = !sp.ok
		bars = append(bars, b)
	}

	// 冲突标记：只看有完整排期的任务，两两不能比，按窗口内的区间查一次。
	for i := range bars {
		if bars[i].Unplanned {
			continue
		}
		sp := spans[bars[i].ID]
		conflicts, err := s.deps.DetectConflicts(dependency.ConflictQuery{
			ExcludeTaskID: bars[i].ID, Start: sp.start, End: sp.end,
		})
		if err != nil {
			apierr.Write(w, err)
			return
		}
		// 只标同项目内的冲突：跨项目的重叠是真实的资源冲突，
		// 但画在这张图上会让用户找不到冲突对方，所以这轮先不标。
		for _, c := range conflicts {
			if c.ProjectID == bars[i].ProjectID {
				bars[i].Conflict = true
				break
			}
		}
	}

	for _, b := range bars {
		if b.Unplanned {
			out.Unplanned = append(out.Unplanned, b)
			continue
		}
		sp := spans[b.ID]
		// 与窗口有交集才画。左闭右开。
		if sp.end.Before(from) || !sp.start.Before(to) {
			continue
		}
		out.Bars = append(out.Bars, b)
	}

	// 本项目内未到期的重复发生：与日历同一口径，只在这两个接口出现。
	// 甘特图上它们没有 id，前端拖动时应当建正式记录而不是改一个不存在的任务。
	virtual, err := s.virtualOccurrences(from, to, loc)
	if err != nil {
		s.log.Warn("计算甘特图重复预览失败", "error", err)
	}
	for _, c := range virtual {
		if c.ProjectID != projectID && !outIncludeSub {
			continue
		}
		b := ganttBar{
			ProjectID: c.ProjectID,
			Title:     c.Title,
			Status:    string(task.StatusNotStarted),
			StartAt:   c.StartAt,
			EndAt:     c.EndAt,
			AllDay:    c.AllDay,
		}
		if c.AllDay {
			d := c.StartDateLocal
			b.StartDate = &d
			e := c.EndDateLocal
			b.EndDate = &e
		}
		out.Virtual = append(out.Virtual, virtualBar{
			ganttBar:      b,
			Virtual:       true,
			OccurrenceKey: c.OccurrenceKey,
			SeriesID:      c.SeriesID,
		})
	}

	// 依赖告警：前置的计划完成晚于后续的计划开始。
	for _, e := range graph.Edges {
		p, okP := spans[e.PredecessorID]
		su, okS := spans[e.SuccessorID]
		if !okP || !okS || !p.ok || !su.ok {
			out.Warnings = append(out.Warnings, ganttWarning{
				PredecessorID: e.PredecessorID,
				SuccessorID:   e.SuccessorID,
				Missing:       true,
				Reason:        "依赖缺少完整排期，补齐时间后才能判断是否冲突",
			})
			continue
		}
		if p.end.After(su.start) {
			out.Warnings = append(out.Warnings, ganttWarning{
				PredecessorID: e.PredecessorID,
				SuccessorID:   e.SuccessorID,
				Reason:        "前置任务的计划完成晚于后续任务的计划开始",
			})
		}
	}

	writeJSON(w, http.StatusOK, out)
}

// parseWindow 解析 from/to 日期窗口，缺省为今天起 30 天。
//
// 用本地日期而不是时间戳做入参：甘特图与日历的窗口都是「看哪几天」，
// 让前端自己算零点会在夏令时切换日错一小时。
func parseWindow(fromRaw, toRaw string, loc *time.Location) (time.Time, time.Time, error) {
	nowLocal := time.Now().In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)

	from := today
	if fromRaw != "" {
		t, err := time.ParseInLocation("2006-01-02", fromRaw, loc)
		if err != nil {
			return time.Time{}, time.Time{}, apierr.New(
				apierr.InvalidArgument, "from 格式应为 YYYY-MM-DD: "+fromRaw)
		}
		from = t
	}
	to := from.AddDate(0, 0, 30)
	if toRaw != "" {
		t, err := time.ParseInLocation("2006-01-02", toRaw, loc)
		if err != nil {
			return time.Time{}, time.Time{}, apierr.New(
				apierr.InvalidArgument, "to 格式应为 YYYY-MM-DD: "+toRaw)
		}
		to = t
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, apierr.New(
			apierr.InvalidArgument, "from 必须早于 to").
			WithFields(map[string]string{"from": "必须早于 to"})
	}
	// 窗口上限一年：再长就超出「项目排期总览」的用途，只会拖慢查询。
	if to.After(from.AddDate(1, 0, 0)) {
		return time.Time{}, time.Time{}, apierr.New(
			apierr.InvalidArgument, "窗口最长一年")
	}
	return from, to, nil
}

// authSessionFrom 取当前请求的会话。复用 auth_handlers 里已有的
// sessionFrom，避免两处各自维护一个上下文键。
func authSessionFrom(r *http.Request) (*auth.Session, bool) {
	s := sessionFrom(r.Context())
	return s, s != nil
}
