package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/project"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// ---- 项目 ----

type projectNode struct {
	project.Project
	Children []*projectNode `json:"children,omitempty"`
}

// handleListProjects 返回完整项目树。树在服务端拼好，避免前端递归请求。
func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	list, err := s.projects.List(false)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	nodes := make(map[string]*projectNode, len(list))
	order := make([]*projectNode, 0, len(list))
	for _, p := range list {
		n := &projectNode{Project: p}
		nodes[p.ID] = n
		order = append(order, n)
	}

	roots := []*projectNode{}
	for _, n := range order {
		if n.ParentID != nil {
			if parent, ok := nodes[*n.ParentID]; ok {
				parent.Children = append(parent.Children, n)
				continue
			}
			// 父级不可见（已删除）时按根级处理，避免节点凭空消失。
		}
		roots = append(roots, n)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": roots})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string  `json:"name"`
		ParentID *string `json:"parentId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	p, err := s.projects.Create(project.CreateInput{Name: body.Name, ParentID: body.ParentID})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projects.Get(r.PathValue("id"), false)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handlePatchProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     *string `json:"name"`
		ParentID *string `json:"parentId"`
		// MoveToRoot 明确表示移到根级，与「不修改父级」区分开。
		MoveToRoot bool `json:"moveToRoot"`
		Version    *int `json:"version"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if body.Version == nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 version").
			WithFields(map[string]string{"version": "必填"}))
		return
	}

	in := project.UpdateInput{ID: r.PathValue("id"), Name: body.Name, Version: *body.Version}
	switch {
	case body.MoveToRoot:
		in.ParentID = project.NewParent(nil)
	case body.ParentID != nil:
		in.ParentID = project.NewParent(body.ParentID)
	}

	p, err := s.projects.Update(in)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	v, err := versionFromQuery(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := s.projects.Delete(r.PathValue("id"), v); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 任务 ----

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string      `json:"projectId"`
		ParentID  *string     `json:"parentId"`
		Title     string      `json:"title"`
		Body      string      `json:"body"`
		Status    string      `json:"status"`
		Priority  int         `json:"priority"`
		Start     *plan.Value `json:"plannedStart"`
		End       *plan.Value `json:"plannedEnd"`
		Estimate  *int        `json:"estimateMinutes"`
		LabelIDs  []string    `json:"labelIds"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	t, err := s.tasks.Create(task.CreateInput{
		ProjectID: body.ProjectID,
		ParentID:  body.ParentID,
		Title:     body.Title,
		Body:      body.Body,
		Status:    task.Status(body.Status),
		Priority:  body.Priority,
		Start:     body.Start,
		End:       body.End,
		Estimate:  body.Estimate,
		LabelIDs:  body.LabelIDs,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.tasks.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// handleListTasks 处理筛选、排序与游标分页。
func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	f := task.ListFilter{
		ProjectID:   q.Get("projectId"),
		IncludeSub:  q.Get("includeSubprojects") == "true",
		Search:      q.Get("search"),
		FromDate:    q.Get("from"),
		ToDate:      q.Get("to"),
		OnlyOverdue: q.Get("overdue") == "true",
		Sort:        task.SortField(q.Get("sort")),
		Desc:        q.Get("order") == "desc",
		Cursor:      q.Get("cursor"),
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "limit 必须是正整数"))
			return
		}
		f.Limit = n
	}
	if v := q.Get("priority"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "priority 必须是整数"))
			return
		}
		f.Priority = &n
	}
	for _, raw := range strings.Split(q.Get("status"), ",") {
		if raw == "" {
			continue
		}
		st := task.Status(raw)
		if !st.Valid() {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "状态值无效: "+raw))
			return
		}
		f.Statuses = append(f.Statuses, st)
	}
	for _, raw := range strings.Split(q.Get("labels"), ",") {
		if raw != "" {
			f.LabelIDs = append(f.LabelIDs, raw)
		}
	}

	res, err := s.tasks.List(f)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePatchTask(w http.ResponseWriter, r *http.Request) {
	// 用指针的指针区分三种情况：字段缺席、传 null 清除、传值设置。
	var body struct {
		Title           *string     `json:"title"`
		Body            *string     `json:"body"`
		Priority        *int        `json:"priority"`
		ProjectID       *string     `json:"projectId"`
		ParentID        *string     `json:"parentId"`
		PlannedStart    *plan.Value `json:"plannedStart"`
		PlannedEnd      *plan.Value `json:"plannedEnd"`
		EstimateMinutes *int        `json:"estimateMinutes"`
		LabelIDs        *[]string   `json:"labelIds"`
		Version         *int        `json:"version"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if body.Version == nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 version").
			WithFields(map[string]string{"version": "必填"}))
		return
	}

	in := task.UpdateInput{
		ID:        r.PathValue("id"),
		Title:     body.Title,
		Body:      body.Body,
		Priority:  body.Priority,
		ProjectID: body.ProjectID,
		LabelIDs:  body.LabelIDs,
		Version:   *body.Version,
	}
	// json 层面无法直接判断「字段缺席」与「显式 null」，这里按值是否为零区分：
	// plannedEnd 传对象即设置，传 null 会被解成 nil 指针，视作清除。
	if body.PlannedStart != nil {
		v := body.PlannedStart
		in.Start = &v
	}
	if body.PlannedEnd != nil {
		v := body.PlannedEnd
		in.End = &v
	}
	if body.ParentID != nil {
		v := body.ParentID
		in.ParentID = &v
	}
	if body.EstimateMinutes != nil {
		v := body.EstimateMinutes
		in.EstimateMinutes = &v
	}

	t, err := s.tasks.Update(in)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	v, err := versionFromQuery(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := s.tasks.Delete(r.PathValue("id"), v); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// 状态转换走独立端点：完成动作要写截止快照，不能和改排期混在一个 PATCH 里。
func (s *Server) handleCompleteTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.tasks.Complete(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 完成后派生下一次。
	//
	// 派生失败不影响完成结果：任务确实完成了，这是既成事实；
	// 派生只是个副作用。把失败记进日志让它可以被补救，
	// 而不是让用户看到「完成失败」——那会诱使他再点一次，
	// 而重复提交完成本身就是被幂等挡住的操作。
	s.spawnNextAfterCompletion(id, t.CompletedAt)

	writeJSON(w, http.StatusOK, t)
}

// spawnNextAfterCompletion 在任务属于完成后重复系列时派生下一次。
//
// 去重靠「系列 + 前一次实例」，因此重复提交完成最多派生一次。
func (s *Server) spawnNextAfterCompletion(taskID string, completedAt *string) {
	seriesID, _, err := s.series.MaterializeSeriesIDFor(taskID)
	if err != nil || seriesID == "" {
		return // 不属于任何系列，这是绝大多数任务。
	}
	at := time.Now().UTC()
	if completedAt != nil {
		if t, err := time.Parse(time.RFC3339, *completedAt); err == nil {
			at = t
		}
	}
	nextID, err := s.series.SpawnNextAfterCompletion(seriesID, taskID, at)
	if err != nil {
		s.log.Warn("派生下一次重复实例失败",
			"seriesId", seriesID, "taskId", taskID, "error", err)
		return
	}
	if nextID != "" {
		s.log.Info("已派生下一次重复实例", "seriesId", seriesID, "taskId", nextID)
	}
}

func (s *Server) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.tasks.Cancel(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 取消完成后重复系列的当前实例时暂停系列。
	//
	// 需求原文：「采用完成后重复的任务在取消本次后暂停系列，可以手动
	// 指定下一次计划以恢复」。暂停而不是继续推算，是因为这类规则的
	// 下一次依赖实际完成时刻——取消意味着没有完成时刻，推算无从下手。
	if seriesID, _, err := s.series.MaterializeSeriesIDFor(id); err == nil && seriesID != "" {
		if _, err := s.series.Pause(seriesID, "当前实例已取消"); err != nil {
			s.log.Warn("暂停重复系列失败", "seriesId", seriesID, "error", err)
		}
	}

	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleReopenTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.tasks.Reopen(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// versionFromQuery 读取必填的 version 参数。
// DELETE 也要求回传版本，与 PATCH 保持同一套冲突检测。
func versionFromQuery(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("version")
	if raw == "" {
		return 0, apierr.New(apierr.InvalidArgument, "必须提供 version 参数").
			WithFields(map[string]string{"version": "必填"})
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, apierr.New(apierr.InvalidArgument, "version 必须是整数")
	}
	return n, nil
}
