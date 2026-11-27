package server

import (
	"net/http"
	"strconv"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// handleListTrash 列出回收站内容。
//
// 与 GET /tasks 分开而不是加个 includeDeleted 开关：
// 两者的可见范围、排序语义和权限检查都不同，混在一个端点里
// 迟早会出现「某处忘了排除已删除」的问题。
func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := task.TrashFilter{
		ProjectID: q.Get("projectId"),
		Search:    q.Get("search"),
		Cursor:    q.Get("cursor"),
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "limit 必须是正整数"))
			return
		}
		f.Limit = n
	}

	res, err := s.tasks.ListTrash(f)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleRestoreTask 从回收站恢复任务。
//
// 不要求 version：恢复的对象是「已删除」状态，前端手上那份数据的
// version 已经因为删除动作 +1，再要求回传只会制造无意义的 409。
func (s *Server) handleRestoreTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.tasks.Restore(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// handlePurgeTask 彻底删除单条回收站任务，不可撤销。
func (s *Server) handlePurgeTask(w http.ResponseWriter, r *http.Request) {
	if err := s.tasks.Purge(r.PathValue("id")); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePurgeTrash 清空回收站。一次最多清一批，返回本次实际删除条数，
// 前端可重复调用直到返回 0。
func (s *Server) handlePurgeTrash(w http.ResponseWriter, r *http.Request) {
	n, err := s.tasks.PurgeAll(r.URL.Query().Get("projectId"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purged": n})
}
