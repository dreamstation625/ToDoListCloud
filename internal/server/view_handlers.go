package server

import (
	"net/http"
	"strconv"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/view"
)

// handleListViews 返回侧栏的保存视图列表。
func (s *Server) handleListViews(w http.ResponseWriter, r *http.Request) {
	list, err := s.views.List()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleCreateView(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string      `json:"name"`
		Filter view.Filter `json:"filter"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	v, err := s.views.Create(view.CreateInput{Name: body.Name, Filter: body.Filter})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handleGetView(w http.ResponseWriter, r *http.Request) {
	v, err := s.views.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handlePatchView(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    *string      `json:"name"`
		Filter  *view.Filter `json:"filter"`
		Version *int         `json:"version"`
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
	v, err := s.views.Update(view.UpdateInput{
		ID:      r.PathValue("id"),
		Name:    body.Name,
		Filter:  body.Filter,
		Version: *body.Version,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteView(w http.ResponseWriter, r *http.Request) {
	if err := s.views.Delete(r.PathValue("id")); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleReorderViews 重排侧栏顺序。
func (s *Server) handleReorderViews(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	if err := s.views.Reorder(body.IDs); err != nil {
		apierr.Write(w, err)
		return
	}
	// 返回重排后的完整列表，前端不必再发一次 GET。
	list, err := s.views.List()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// handleRunView 执行保存视图，返回当前数据下的结果。
func (s *Server) handleRunView(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "limit 必须是正整数"))
			return
		}
		limit = n
	}
	res, err := s.views.Run(r.PathValue("id"), limit, q.Get("cursor"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
