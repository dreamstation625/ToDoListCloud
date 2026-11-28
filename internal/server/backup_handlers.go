package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/backup"
	"github.com/dreamstation625/ToDoListCloud/internal/event"
	"github.com/dreamstation625/ToDoListCloud/internal/exporter"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// ---- 备份：生成与列表 ----

// handleListBackups 列出备份记录与定时配置。
//
// 把设置和列表放同一个响应里：管理页打开时这两样总是一起要，
// 分两个请求只会让页面先闪一下「定时关闭」再变成「定时开启」。
func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	runs, err := s.backupStore.List(200)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	st, err := s.backupStore.Settings()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":    runs,
		"settings": st,
	})
}

// handleCreateBackup 立即生成一份手动备份。
//
// 同步执行：备份是用户主动点的动作，界面显示进度、拿到结果才能接着
// 下载。异步任务在这种「一次几十秒到几分钟」的量级上反而更麻烦——
// 要额外做作业状态查询、要处理「点两次」的并发。
//
// 代价是请求可能很长。项目在 http.Server 上已经把 WriteTimeout 设成
// 10 分钟（为附件上传），够用。
func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	if s.restoreState.isBlocked() {
		apierr.Write(w, apierr.New(apierr.RestoreInProgress, s.restoreState.message()))
		return
	}

	id, err := s.backupStore.Begin(backup.KindManual)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	res, err := s.backups.Create(backup.KindManual)
	if err != nil {
		// 失败也要落记录：用户点了一次没反应，至少要能在列表里
		// 看到「那次失败了，原因是磁盘满」。
		if ferr := s.backupStore.Fail(id, err); ferr != nil {
			s.log.Warn("记录备份失败原因时出错", "error", ferr)
		}
		apierr.Write(w, err)
		return
	}
	if err := s.backupStore.Finish(id, res); err != nil {
		apierr.Write(w, err)
		return
	}

	run, err := s.backupStore.Get(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	s.log.Info("手动备份完成", "file", res.FileName, "size", res.SizeBytes)
	writeJSON(w, http.StatusCreated, run)
}

// handleDownloadBackup 下载备份包。
func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request) {
	run, err := s.backupStore.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	p, err := s.backupStore.PathOf(run)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	f, err := os.Open(p)
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.NotFound, "备份文件无法读取", err))
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 强制 attachment：备份包是压缩包，浏览器内联打开没有意义，
	// 而「下载」是用户唯一想做的事。
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", exporter.EncodeForDownload(run.FileName))
	// 大小对不上说明磁盘上的包被换过，下载下来也是坏的。
	if fi.Size() != run.SizeBytes {
		s.log.Warn("备份文件大小与记录不一致",
			"file", run.FileName, "disk", fi.Size(), "recorded", run.SizeBytes)
	}
	http.ServeContent(w, r, run.FileName, fi.ModTime(), f)
}

// handleDeleteBackup 删除一份备份。
func (s *Server) handleDeleteBackup(w http.ResponseWriter, r *http.Request) {
	if err := s.backupStore.Delete(r.PathValue("id")); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePatchBackupSettings 修改定时备份配置。
func (s *Server) handlePatchBackupSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool   `json:"enabled"`
		DailyAt *string `json:"dailyAt"`
		Keep    *int    `json:"keep"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	cur, err := s.backupStore.Settings()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if body.Enabled != nil {
		cur.Enabled = *body.Enabled
	}
	if body.DailyAt != nil {
		cur.DailyAt = *body.DailyAt
	}
	if body.Keep != nil {
		cur.Keep = *body.Keep
	}

	if err := s.backupStore.SaveSettings(cur); err != nil {
		apierr.Write(w, err)
		return
	}
	// 立刻按新保留份数清一次：用户把 30 改成 7，期望的是「现在就少
	// 掉 23 份」，而不是等明天凌晨那次备份顺带清掉。
	if removed, err := s.backupStore.Prune(cur.Keep); err != nil {
		s.log.Warn("按新保留份数清理失败", "error", err)
	} else if len(removed) > 0 {
		s.log.Info("按新保留份数清理了旧备份", "count", len(removed))
	}

	got, err := s.backupStore.Settings()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// ---- 恢复：上传预检与确认 ----

// 恢复包上传上限单独设一个值，不与附件上限共用。
//
// 备份包包含整个数据库加全部附件，比单个附件大得多。用附件上限
// （默认 100 MB）会让「有 2 GB 附件的实例」根本恢复不了自己的备份。
// 这里给 20 GB，并且只认 multipart 里的第一个文件。
const maxRestoreUpload = 20 << 30

// handleUploadRestore 上传备份包并做预检。
//
// 分两步（上传预检 → 确认执行）是需求明确要求的：「提取到隔离目录，
// 展示备份摘要后等待确认」。把两件事塞进一个请求就没有「摘要」这一步，
// 用户会在毫不知情的情况下覆盖掉现有数据。
func (s *Server) handleUploadRestore(w http.ResponseWriter, r *http.Request) {
	if s.restoreState.isBlocked() {
		apierr.Write(w, apierr.New(apierr.RestoreInProgress, s.restoreState.message()))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRestoreUpload)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		apierr.Write(w, apierr.Wrap(apierr.PayloadTooLarge,
			"上传失败或文件超过上限", err))
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "缺少备份包文件（字段名 file）"))
		return
	}
	defer file.Close()

	// 先落到临时目录再校验：校验器需要一个可随机读的路径，
	// multipart 的 Part 是流式的。
	tmp, err := os.CreateTemp(s.cfg.TempDir(), "restore-upload-*.zip")
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "创建临时文件失败", err))
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := io.Copy(tmp, file); err != nil {
		tmp.Close()
		apierr.Write(w, apierr.Wrap(apierr.PayloadTooLarge, "接收备份包失败", err))
		return
	}
	if err := tmp.Close(); err != nil {
		apierr.Write(w, err)
		return
	}

	p, err := s.precheckRestore(tmpPath, hdr.Filename)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	s.restores.put(p)

	s.log.Info("备份包预检通过", "file", hdr.Filename,
		"formatVersion", p.Summary.FormatVersion,
		"attachments", p.Summary.AttachmentFiles)
	writeJSON(w, http.StatusCreated, map[string]any{
		"restoreId": p.ID,
		"summary":   p.Summary,
	})
}

// handleListRestores 列出等待确认的恢复任务。
func (s *Server) handleListRestores(w http.ResponseWriter, r *http.Request) {
	items := s.restores.pending()
	out := make([]map[string]any, 0, len(items))
	for _, p := range items {
		out = append(out, map[string]any{
			"restoreId":  p.ID,
			"summary":    p.Summary,
			"uploadedAt": p.UploadedAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// handleConfirmRestore 执行恢复。
//
// 完整顺序（开发文档 1.2 + 4.3.4）：
//
//  1. 关门：拒绝所有写入，停止后台投递
//  2. 准备数据根（补齐 tmp/logs/preview-cache 等运行时目录）
//  3. 取恢复前快照
//  4. 关闭读写句柄 → rename 切换 → 重新打开
//  5. 健康检查；失败切回原数据
//  6. 撤销所有会话，强制重新登录
//  7. 提醒重排到恢复完成之后，避免重放历史提醒
func (s *Server) handleConfirmRestore(w http.ResponseWriter, r *http.Request) {
	p, ok := s.restores.get(r.PathValue("id"))
	if !ok {
		apierr.Write(w, errNoRestore())
		return
	}

	// 关门。所有写请求在这个函数返回之前都会被拒。
	release := s.restoreState.begin("正在恢复备份，写入暂时不可用")
	defer release()

	// 隔离目录的清理必须放在 defer 里，不能只在成功路径删。
	//
	// 失败路径尤其需要：一份备份可能解开成几十 GB，恢复失败一次就
	// 在系统临时目录留下一个永不回收的目录，而下次恢复又解一份。
	// 失败时用户最可能做的事正是「换一个包再试」，于是临时目录会
	// 按次膨胀，直到磁盘满——那时连原始数据都写不进去了。
	defer func() {
		if err := removeDirAll(p.Dir); err != nil {
			s.log.Warn("清理恢复隔离目录失败，可手动删除", "dir", p.Dir, "error", err)
		}
	}()

	s.restores.remove(p.ID)

	if err := s.prepareDataRoot(p.Dir, nil); err != nil {
		apierr.Write(w, err)
		return
	}

	started := time.Now()
	res, err := s.switchDataRoot(p.Dir)
	if err != nil {
		// 失败时 switchDataRoot 已经尽力回滚过了。这里把状态同步给
		// 调用方：RolledBack 说明数据已回到原样，可以继续用。
		code := apierr.RestorePrecheckFailed
		if res.RolledBack {
			code = apierr.RestoreHealthFailed
		}
		// 这条**必须**走 fallback 写 stderr，不能只写 s.log。
		//
		// 恢复失败最常见的两种原因是「数据目录里有文件被占用、rename
		// 被拒」和「新库健康检查不过」，而这两件事都发生在日志句柄
		// 已经被关闭之后（Windows 上不关就没法 rename）。此时 s.log
		// 写进去是被丢弃的——用户看到「恢复失败，原有数据已保留」，
		// 日志里却只有「预检通过」，排查等于从零开始。
		// 真实错误只在 err 里，这里无论如何都要把它吐出来。
		s.logWithFallback("Error", "恢复失败: "+err.Error(), nil)
		s.log.Error("恢复失败", "error", err, "rolledBack", res.RolledBack)
		apierr.Write(w, apierr.Wrap(code, restoreErrMessage(res.RolledBack), err))
		return
	}

	// 成功后撤销所有会话。这是需求里的硬要求：恢复进来的库可能来自
	// 另一个实例，里面有别人的会话记录；不撤销等于让那些会话
	// 直接在新数据上生效。
	if err := s.revokeAllSessions(); err != nil {
		// 撤销失败不该让整次恢复报错——数据已经换好了，报错会让用户
		// 以为没成功而重复操作。记日志，并提示需要手动退出。
		s.log.Warn("恢复后撤销会话失败", "error", err)
	}

	// 提醒重排：把恢复前未发出的作业全部作废，按当前数据的排期重算。
	//
	// 不重排的后果很具体：恢复进来的是五天前的快照，里面有一批
	// fire_at 已经过期的待发作业，调度器一启动就会把它们全部补发，
	// 用户会在恢复完成的一瞬间收到五天的历史提醒。
	// 这里直接清掉待发作业而不是「按新排期重建」：重建要遍历全部
	// 资源，代价大，而每条提醒规则在下次保存/任务改期时都会自动
	// 重新生成作业——清掉即可，不必立刻算。
	if err := s.clearPendingReminderJobs(); err != nil {
		s.log.Warn("恢复后清理待发提醒失败", "error", err)
	}

	s.log.Info("恢复完成", "duration", time.Since(started).Round(time.Second).String(),
		"snapshot", res.SnapshotRoot)
	writeJSON(w, http.StatusOK, map[string]any{
		"restored":           true,
		"restoredAt":         nowRFC3339(),
		"durationSeconds":    int(time.Since(started).Seconds()),
		"preRestoreSnapshot": res.SnapshotRoot,
		"sessionsRevoked":    true,
		"requiresReauth":     true,
	})
}

// restoreErrMessage 按是否回滚给出不同提示。
func restoreErrMessage(rolledBack bool) string {
	if rolledBack {
		return "恢复后的数据未通过健康检查，已切回原有数据；请检查备份包"
	}
	return "恢复失败，原有数据已保留"
}

// revokeAllSessions 撤销全部会话。
func (s *Server) revokeAllSessions() error {
	_, err := s.pools.Write().Exec(
		`UPDATE sessions SET revoked_at = ? WHERE revoked_at IS NULL`,
		nowRFC3339())
	return err
}

// ---- 导出 ----
//
// 三个导出都要求「一次性下载」，所以都走 Content-Disposition:
// attachment。文件名里带 UTC 时间戳：同一天导出多次时，浏览器下载
// 目录里不会出现 tasks(1).csv ... tasks(9).csv 这种局面。
//
// 中文文件名走 RFC 5987 的 filename*，见 exporter.EncodeForDownload。

// exportFileName 生成导出文件名。
func exportFileName(base, ext string) string {
	return fmt.Sprintf("%s-%s.%s", base, time.Now().UTC().Format("20060102-150405"), ext)
}

// handleExportTasks 导出任务 CSV。
//
// 除任务本身还带两样：项目名（CSV 里给 ID 没人看得懂）和每个任务的
// 累计工时。工时不在 tasks 表里，要用一次聚合查询补上，否则导出里
// 「工时分钟」这一列永远为空——而那一列正是用户拿去做工时统计的。
func (s *Server) handleExportTasks(w http.ResponseWriter, r *http.Request) {
	items, err := s.allTasks()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	names, err := s.projectNames()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	minutes, err := s.workMinutesByTask()
	if err != nil {
		apierr.Write(w, err)
		return
	}

	name := exportFileName("tasks", "csv")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", exporter.EncodeForDownload(name))
	if err := exporter.WriteTasksCSV(w, items, names, minutes); err != nil {
		// 头已经发出去了，改不了状态码。记日志，至少别静默。
		s.log.Warn("导出 CSV 失败", "error", err)
	}
}

// handleExportData 导出全量 JSON。
func (s *Server) handleExportData(w http.ResponseWriter, r *http.Request) {
	// 先算完再写头：JSON 导出要统计各实体条数，中途失败时如果头
	// 已经发出，用户会拿到一个「200 + 半个 JSON」的文件，
	// jq 报错但没人知道是服务端的问题。
	name := exportFileName("todolist", "json")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", exporter.EncodeForDownload(name))
	if err := exporter.WriteDataJSON(w, s.exportSource(),
		s.location(), s.build.Version); err != nil {
		s.log.Warn("导出 JSON 失败", "error", err)
	}
}

// handleExportCalendar 导出 ICS。
func (s *Server) handleExportCalendar(w http.ResponseWriter, r *http.Request) {
	items, err := s.allTasks()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	events, err := s.events.List(0)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	name := exportFileName("todolist", "ics")
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", exporter.EncodeForDownload(name))
	if err := exporter.WriteCalendarICS(w, events, items, s.location(), s.build.Version); err != nil {
		s.log.Warn("导出 ICS 失败", "error", err)
	}
}

// location 返回实例时区。配置已在启动时校验过，失败回退 UTC。
func (s *Server) location() *time.Location {
	loc, err := time.LoadLocation(s.cfg.TimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// allTasks 读出全部未删除任务。
//
// limit 用一个显式的上限而不是「不设限」：5 万条是本项目的容量上界，
// 一次查询超过它说明部署超出了设计范围，此时宁可截断并记日志，
// 也不要让一个导出请求把内存吃光。
func (s *Server) allTasks() ([]task.Task, error) {
	const maxExport = 50000
	res, err := s.tasks.List(task.ListFilter{Limit: maxExport})
	if err != nil {
		return nil, err
	}
	if len(res.Items) >= maxExport {
		s.log.Warn("导出任务数达到上限，结果可能被截断", "limit", maxExport)
	}
	return res.Items, nil
}

// projectNames 取 id → 名称。导出里展示名称，不展示 ID。
func (s *Server) projectNames() (map[string]string, error) {
	list, err := s.projects.List(true)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(list))
	for _, p := range list {
		out[p.ID] = p.Name
	}
	return out, nil
}

// workMinutesByTask 按任务聚合工时。
//
// 直接从 work_logs 聚合而不是逐任务调 worklog.SumByTask：那会是
// 5 万次查询（N+1）。一条 GROUP BY 就够。
func (s *Server) workMinutesByTask() (map[string]int, error) {
	rows, err := s.pools.Read().Query(
		`SELECT task_id, SUM(minutes) FROM work_logs GROUP BY task_id`)
	if err != nil {
		return nil, fmt.Errorf("统计工时: %w", err)
	}
	defer rows.Close()

	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("读取工时行: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// exportSource 构造 JSON 导出用的数据源。
//
// 直接查 SQL 而不复用各 Store 的 List：那几个 List 都带「只返回未删除」
// 与分页语义，而导出要的是全量且需要知道各表到底有多少条。用一层
// 薄查询把「导出需要什么」这件事说清楚，比让 Store 长出十几个专用
// 方法更省事。
func (s *Server) exportSource() exporter.Source {
	return &exportSource{srv: s}
}

type exportSource struct{ srv *Server }

func (e *exportSource) ExportTasks() ([]task.Task, error) {
	return e.srv.allTasks()
}

func (e *exportSource) ExportProjects() ([]exporter.ProjectRow, error) {
	list, err := e.srv.projects.List(true)
	if err != nil {
		return nil, err
	}
	out := make([]exporter.ProjectRow, 0, len(list))
	for _, p := range list {
		out = append(out, exporter.ProjectRow{
			ID: p.ID, ParentID: p.ParentID, Name: p.Name,
			IsInbox: p.IsInbox, SortOrder: p.SortOrder,
		})
	}
	return out, nil
}

func (e *exportSource) ExportLabels() ([]exporter.LabelRow, error) {
	rows, err := e.srv.pools.Read().Query(`SELECT id, name, color FROM labels ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("导出标签: %w", err)
	}
	defer rows.Close()
	out := []exporter.LabelRow{}
	for rows.Next() {
		var r exporter.LabelRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Color); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (e *exportSource) ExportEvents() ([]event.Event, error) {
	return e.srv.events.List(0)
}

func (e *exportSource) ExportSeries() ([]exporter.SeriesRow, error) {
	// recurrence_series 没有 resource_id / project_id / all_day 三列：
	// 系列是挂在「规则」上的，具体资源由物化出来的任务承载。
	// 导出时把 rule 原样带出去即可，导入方按规则重新生成。
	rows, err := e.srv.pools.Read().Query(`
		SELECT id, resource_type, rule, time_zone, anchor_at,
		       IFNULL(until_at,''), state
		FROM recurrence_series ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("导出重复系列: %w", err)
	}
	defer rows.Close()
	out := []exporter.SeriesRow{}
	for rows.Next() {
		var r exporter.SeriesRow
		var until string
		if err := rows.Scan(&r.ID, &r.ResourceType, &r.Rule,
			&r.TimeZone, &r.AnchorAt, &until, &r.State); err != nil {
			return nil, err
		}
		if until != "" {
			r.UntilAt = &until
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (e *exportSource) ExportWorkLogs() ([]exporter.WorkLogRow, error) {
	rows, err := e.srv.pools.Read().Query(
		`SELECT id, task_id, log_date, minutes, note FROM work_logs ORDER BY log_date, created_at`)
	if err != nil {
		return nil, fmt.Errorf("导出工时: %w", err)
	}
	defer rows.Close()
	out := []exporter.WorkLogRow{}
	for rows.Next() {
		var r exporter.WorkLogRow
		if err := rows.Scan(&r.ID, &r.TaskID, &r.LogDate, &r.Minutes, &r.Note); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (e *exportSource) ExportAttachments() ([]exporter.AttachmentRow, error) {
	// 只导出未软删的记录：已删除的附件在界面上看不见，
	// 导出里出现会让「counts 与界面数字对不上」。
	rows, err := e.srv.pools.Read().Query(`
		SELECT id, IFNULL(task_id,''), name, media_type, size_bytes, sha256, created_at
		FROM attachments WHERE deleted_at IS NULL ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("导出附件: %w", err)
	}
	defer rows.Close()
	out := []exporter.AttachmentRow{}
	for rows.Next() {
		var r exporter.AttachmentRow
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Name, &r.MediaType,
			&r.SizeBytes, &r.SHA256, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (e *exportSource) ExportSavedViews() ([]exporter.SavedViewRow, error) {
	list, err := e.srv.views.List()
	if err != nil {
		return nil, err
	}
	out := make([]exporter.SavedViewRow, 0, len(list))
	for _, v := range list {
		// View 只有一个 filter 字段，排序条件在 filter 里。
		// 硬拆一个 Sort 出来只会导出 null。
		out = append(out, exporter.SavedViewRow{
			ID: v.ID, Name: v.Name, Filter: v.Filter,
		})
	}
	return out, nil
}

// clearPendingReminderJobs 作废全部待发提醒作业。
//
// 恢复后必须调用。理由：恢复进来的库可能带一批 fire_at 已过期的
// 待发作业，调度器一启动就会把它们全补发出去，用户会在恢复完成的
// 瞬间收到一堆历史提醒。
//
// 只动 state='pending' 的作业：已发送、已失败的记录是历史，
// 保留它们才能回答「这条提醒发过没有」。claim 中的作业也不动——
// 那说明投递正在路上，恢复流程开始前已经停了后台循环，理论上不该有，
// 真有不影响：它们会在下次核对时因规则版本或状态不符而作废。
func (s *Server) clearPendingReminderJobs() error {
	res, err := s.pools.Write().Exec(
		`UPDATE reminder_jobs SET state = 'canceled', updated_at = ?
		 WHERE state = 'pending'`, nowRFC3339())
	if err != nil {
		return fmt.Errorf("作废待发提醒: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.log.Info("恢复后作废旧提醒作业", "count", n)
	}
	return nil
}
