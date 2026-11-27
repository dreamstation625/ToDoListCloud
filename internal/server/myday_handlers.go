package server

import (
	"net/http"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/myday"
)

// handleMyDay 返回首页内容：今日任务、逾期任务与手动加入的合并结果。
func (s *Server) handleMyDay(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.myday.Get(myday.Options{
		OverdueLimit: s.cfg.OverdueLimit,
		Date:         q.Get("date"),
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleMyDayPick 手动把任务加入清单。
func (s *Server) handleMyDayPick(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaskID string `json:"taskId"`
		Date   string `json:"date"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if body.TaskID == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 taskId").
			WithFields(map[string]string{"taskId": "必填"}))
		return
	}
	if err := s.myday.Pick(body.Date, body.TaskID); err != nil {
		apierr.Write(w, err)
		return
	}
	s.writeMyDay(w, r, body.Date)
}

// handleMyDayRemove 从清单移出手动加入的任务。
func (s *Server) handleMyDayRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.myday.Unpick(r.URL.Query().Get("date"), r.PathValue("id")); err != nil {
		apierr.Write(w, err)
		return
	}
	s.writeMyDay(w, r, r.URL.Query().Get("date"))
}

// handleMyDayDismiss 让任务当天不再自动出现。
func (s *Server) handleMyDayDismiss(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaskID string `json:"taskId"`
		Date   string `json:"date"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if body.TaskID == "" {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 taskId").
			WithFields(map[string]string{"taskId": "必填"}))
		return
	}
	if err := s.myday.Dismiss(body.Date, body.TaskID); err != nil {
		apierr.Write(w, err)
		return
	}
	s.writeMyDay(w, r, body.Date)
}

// handleMyDayUndismiss 撤销当天压制。
func (s *Server) handleMyDayUndismiss(w http.ResponseWriter, r *http.Request) {
	if err := s.myday.ClearDismiss(r.URL.Query().Get("date"), r.PathValue("id")); err != nil {
		apierr.Write(w, err)
		return
	}
	s.writeMyDay(w, r, r.URL.Query().Get("date"))
}

// handleMyDayCarryOver 把前一天未完成的手动任务搬到今天。
//
// 只搬调用方点名的那些。忽略的不传，任务留在原项目，不会丢失。
func (s *Server) handleMyDayCarryOver(w http.ResponseWriter, r *http.Request) {
	var body struct {
		From    string   `json:"from"`
		To      string   `json:"to"`
		TaskIDs []string `json:"taskIds"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	n, err := s.myday.CarryOver(body.From, body.To, body.TaskIDs)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 搬完直接把今天的首页返回，省掉前端一次往返。
	res, err := s.myday.Get(myday.Options{OverdueLimit: s.cfg.OverdueLimit, Date: body.To})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"carried": n, "myDay": res})
}

// writeMyDay 在写操作之后返回最新的首页内容。
//
// 让每个变更接口都带回整份首页，前端不必再发一次 GET，
// 也避免了「本地状态推测」导致的界面与实际不一致。
func (s *Server) writeMyDay(w http.ResponseWriter, r *http.Request, date string) {
	res, err := s.myday.Get(myday.Options{OverdueLimit: s.cfg.OverdueLimit, Date: date})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
