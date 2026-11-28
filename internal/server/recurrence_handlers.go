package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/recurrence"
)

// rulePayload 是请求里的 `rule` 字段，**两种写法都接受**。
//
// 为什么两种都收：响应里 `series.rule` 是一个 JSON 对象（`recurrence.Rule`
// 直接序列化），但请求里历史上要求传「对象的 JSON 字符串」，因为领域层
// `Parse` 吃的是字符串。于是同一个字段在同一份 API 里一进一出两种形态：
//
//	POST 时： "rule": "{\"kind\":\"weekly\",\"weekdays\":[1,3,5]}"
//	GET  时： "rule": {"kind":"weekly","weekdays":[1,3,5]}
//
// 这个不对称对调用方是实打实的坑——把读到的对象原样回传会得到
// 「不是合法的规则对象」，而错误信息不会告诉他要先 stringify 一次。
// 本仓库的阶段 4 验收脚本就是这样包的：先 json.dumps 再嵌进请求体。
//
// 两种都收之后，这条不对称对调用方就无害了；内部仍统一成字符串交给
// 领域层，`Parse` 的严格校验（含 DisallowUnknownFields）一行不改。
type rulePayload struct {
	// raw 是最终交给 recurrence.Parse 的字符串。
	raw string
}

// UnmarshalJSON 接收对象或字符串。
func (p *rulePayload) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		p.raw = ""
		return nil
	}

	// 字符串形态：取引号里的内容作为规则 JSON 原文。
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		p.raw = s
		return nil
	}

	// 对象形态：原样作为规则 JSON 原文。不重新编码——重新编码会把
	// 未知字段一起带过去，让 Parse 的 DisallowUnknownFields 失去意义。
	if trimmed[0] == '{' {
		p.raw = string(trimmed)
		return nil
	}

	return fmt.Errorf("rule 必须是对象或对象的 JSON 字符串，实际是 %s", trimmed)
}

// String 返回给领域层的规则字符串。
func (p rulePayload) String() string { return p.raw }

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
		ResourceType string      `json:"resourceType"`
		ResourceID   string      `json:"resourceId"`
		ProjectID    string      `json:"projectId"`
		Rule         rulePayload `json:"rule"`
		TimeZone     string      `json:"timeZone"`
		AnchorAt     string      `json:"anchorAt"`
		AllDay       *bool       `json:"allDay"`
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
		Rule:         body.Rule.String(),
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
		Rule     rulePayload `json:"rule"`
		TimeZone string      `json:"timeZone"`
		AnchorAt string      `json:"anchorAt"`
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
		Rule:     body.Rule.String(),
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
	if rule, err := recurrence.Parse(body.Rule.String()); err == nil {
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
