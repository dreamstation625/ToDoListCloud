package server

import (
	"net/http"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/recurrence"
)

// handleStartTask 把任务置为进行中。
//
// 状态转换里只有这一条需要外部前置条件（前置任务都已完成），
// 因此单独一个端点，与 complete/cancel/reopen 并列。
func (s *Server) handleStartTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// 先看这条任务是不是完成后重复系列的当前实例。
	// 若是，开工本身不影响派生——派生发生在完成时刻。
	t, err := s.tasks.Start(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// handleCreateSeries 为一条任务挂上重复规则。
func (s *Server) handleCreateSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ResourceType string `json:"resourceType"`
		ResourceID   string `json:"resourceId"`
		ProjectID    string `json:"projectId"`
		Rule         string `json:"rule"`
		TimeZone     string `json:"timeZone"`
		AnchorAt     string `json:"anchorAt"`
		AllDay       *bool  `json:"allDay"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	rt := recurrence.ResourceType(body.ResourceType)
	if rt == "" {
		rt = recurrence.ResourceTask
	}
	if rt != recurrence.ResourceTask && rt != recurrence.ResourceEvent {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "resourceType 只能是 task 或 event"))
		return
	}
	if body.ResourceID == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 resourceId").
			WithFields(map[string]string{"resourceId": "必填"}))
		return
	}

	se, err := s.series.Create(recurrence.CreateInput{
		ResourceType: rt,
		ResourceID:   body.ResourceID,
		ProjectID:    body.ProjectID,
		Rule:         body.Rule,
		TimeZone:     body.TimeZone,
		AnchorAt:     body.AnchorAt,
		AllDay:       body.AllDay,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, se)
}

func (s *Server) handleListSeries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.series.List(q.Get("resourceType"), q.Get("resourceId"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleGetSeries(w http.ResponseWriter, r *http.Request) {
	se, err := s.series.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, se)
}

// handlePreviewSeries 按规则与窗口算出将来的发生，不落库。
//
// 这是「界面与 API 使用同一个重复预览接口」那条要求的唯一实现：
// 前端画预览、验收脚本断言「每月最后一个工作日」都调它。
func (s *Server) handlePreviewSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Rule     string `json:"rule"`
		TimeZone string `json:"timeZone"`
		AnchorAt string `json:"anchorAt"`
		// AllDay 显式指定精度。省略时按 anchorAt 的格式推断——
		// 传 "2026-11-25" 是日期精度，传 RFC 3339 是分钟精度。
		// 显式传的必要性见 recurrence.PreviewRequest.AllDay 的注释。
		AllDay *bool  `json:"allDay,omitempty"`
		From   string `json:"from"`
		To     string `json:"to"`
		Limit  int    `json:"limit"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	occs, err := s.series.Preview(recurrence.PreviewRequest{
		Rule:     body.Rule,
		TimeZone: body.TimeZone,
		Anchor:   body.AnchorAt,
		AllDay:   body.AllDay,
		From:     body.From,
		To:       body.To,
		Limit:    body.Limit,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	// 完成后重复没有可预览的未来：返回空列表并显式标记，
	// 让前端提示「完成后自动生成下一次」而不是画一条空时间轴。
	completionBased := false
	if rule, err := recurrence.Parse(body.Rule); err == nil {
		completionBased = rule.IsCompletionBased()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"occurrences":     occs,
		"completionBased": completionBased,
	})
}

func (s *Server) handleListOccurrences(w http.ResponseWriter, r *http.Request) {
	list, err := s.series.ListOccurrences(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handlePauseSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	// 允许空体：暂停是个动作，原因只是可选的解释。
	_ = decodeJSON(r, &body)
	se, err := s.series.Pause(r.PathValue("id"), body.Reason)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, se)
}

func (s *Server) handleResumeSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		NextRunAt string `json:"nextRunAt"`
	}
	// 空体表示「按规则重新推算下一次」，这正是最常见的用法。
	_ = decodeJSON(r, &body)
	se, err := s.series.Resume(r.PathValue("id"), body.NextRunAt)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, se)
}
