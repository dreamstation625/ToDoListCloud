package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/stats"
	"github.com/dreamstation625/ToDoListCloud/internal/worklog"
)

// ---- 工时 ----

// handleListWorkLogs 列出某个任务的工时记录。
func (s *Server) handleListWorkLogs(w http.ResponseWriter, r *http.Request) {
	list, err := s.logs().ListByTask(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	total, err := s.logs().SumByTask(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	// 列表与合计一起给：界面总是同时显示「记了哪几笔」和「一共多久」，
	// 分两个请求会让数字在慢网下先于列表出现再跳一下。
	writeJSON(w, http.StatusOK, map[string]any{
		"items":        list,
		"totalMinutes": total,
	})
}

func (s *Server) handleCreateWorkLog(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Date    string `json:"date"`
		Minutes int    `json:"minutes"`
		Note    string `json:"note"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	e, err := s.logs().Create(worklog.CreateInput{
		TaskID:  r.PathValue("id"),
		LogDate: body.Date,
		Minutes: body.Minutes,
		Note:    body.Note,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

func (s *Server) handlePatchWorkLog(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Date    *string `json:"date"`
		Minutes *int    `json:"minutes"`
		Note    *string `json:"note"`
		Version *int    `json:"version"`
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
	e, err := s.logs().Update(r.PathValue("id"), worklog.UpdateInput{
		LogDate: body.Date,
		Minutes: body.Minutes,
		Note:    body.Note,
		Version: *body.Version,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) handleDeleteWorkLog(w http.ResponseWriter, r *http.Request) {
	version, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "必须提供 version 查询参数"))
		return
	}
	if err := s.logs().Delete(r.PathValue("id"), version); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 统计 ----
//
// 四个端点分开而不是合成一个 /stats：需求明确「统计按指标拆分，
// 避免单次请求返回无关数据」。界面上这四块也是各自刷新的——
// 改了工时只影响 workload，不该把完成率也重算一遍。

// statsWindow 解析统计窗口，返回内部语义的 (from, to)。
//
// 对外的语义是「from 与 to 都含尾」，也就是用户说 `to=2026-11-28`
// 时会统计到 11 月 28 日当天。内部（stats.Store）用的是「含头不含尾」，
// 所以这里把 to 加一天再交出去。
//
// 这一步不能省。省掉的后果是：缺省 `to` 取今天，而内部把它当成
// 「今天 00:00 之前」，于是**今天一整天都不在窗口里**——用户上午
// 登记了三笔工时，打开统计看到的是昨天为止的数字，却没有任何报错。
// 这类错一天的问题最难被发现，因为数字看着是合理的。
//
// 缺省是「最近 30 天（含今天）」。不默认全量：全量统计在 5 万条任务
// 上要扫全表，而用户真正关心的总是某个时间段。
//
// 这里只做格式校验（交给 time.Parse），不做「from 必须早于 to」的
// 额外判断：那个判断在领域层的 resolve 里已经做了一次，重复一遍
// 会出现「两个地方各判一套、改了一处忘另一处」的经典问题。
func (s *Server) statsWindow(r *http.Request) (from, to string, err error) {
	q := r.URL.Query()
	loc := s.location()
	today := time.Now().In(loc)

	to = strings.TrimSpace(q.Get("to"))
	if to == "" {
		to = today.Format("2006-01-02")
	}
	toT, perr := time.ParseInLocation("2006-01-02", to, loc)
	if perr != nil {
		return "", "", apierr.New(apierr.InvalidArgument, "to 应为 YYYY-MM-DD")
	}

	from = strings.TrimSpace(q.Get("from"))
	if from == "" {
		from = toT.AddDate(0, 0, -29).Format("2006-01-02")
	}
	if _, perr := time.Parse("2006-01-02", from); perr != nil {
		return "", "", apierr.New(apierr.InvalidArgument, "from 应为 YYYY-MM-DD")
	}
	return from, toT.AddDate(0, 0, 1).Format("2006-01-02"), nil
}

func (s *Server) handleStatsSummary(w http.ResponseWriter, r *http.Request) {
	from, to, err := s.statsWindow(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	out, err := s.statsStore().Summary(from, to)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStatsTrend(w http.ResponseWriter, r *http.Request) {
	from, to, err := s.statsWindow(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	unit := strings.TrimSpace(r.URL.Query().Get("unit"))
	out, err := s.statsStore().Trend(from, to, unit)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStatsCompletion(w http.ResponseWriter, r *http.Request) {
	from, to, err := s.statsWindow(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	out, err := s.statsStore().Completion(from, to)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStatsWorkload(w http.ResponseWriter, r *http.Request) {
	from, to, err := s.statsWindow(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	out, err := s.statsStore().Workload(from, to)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// logs / statsStore 是懒构造的领域存储。
//
// 都只依赖连接池，没有需要恢复后重建的路径状态，因此每次取用现建
// 一个即可——它们的构造是几个字段赋值，比维护「恢复后要重建」的
// 生命周期简单得多。
func (s *Server) logs() *worklog.Store {
	return worklog.NewStore(s.pools, s.location())
}

func (s *Server) statsStore() *stats.Store {
	return stats.NewStore(s.pools, s.location())
}
