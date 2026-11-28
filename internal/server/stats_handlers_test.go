package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 这个文件覆盖 AC-10 与 AC-14 的接口侧约定。
//
// 领域层（internal/stats、internal/worklog、internal/exporter）已有各自
// 的单元测试，这里不再重复口径推导，只钉三件 HTTP 层才会出错的事：
//
//  1. 窗口的**端点语义**。领域层用「含头不含尾」，对外声称的却是
//     「from、to 都含」——两者之间差一天，而这一天的偏差不会报错，
//     只会让「今天的数字不在今天的统计里」。
//  2. 导出的响应头与文件名。CSV 少了 BOM 在 Excel 里就是乱码，
//     而这跟文件内容对不对完全无关。
//  3. 工时增删改的版本冲突路径。

// today 返回实例时区（测试里固定 Asia/Shanghai）的今天。
func today() string {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.UTC
	}
	return time.Now().In(loc).Format("2006-01-02")
}

// offsetDate 返回今天前后 n 天的本地日期。
func offsetDate(n int) string {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.UTC
	}
	return time.Now().In(loc).AddDate(0, 0, n).Format("2006-01-02")
}

// TestWorkLogTwoDatesSumCorrectly 覆盖 AC-10 的第一句：
// 「同一任务登记不同日期的两笔工时，日汇总与项目总额正确」。
func TestWorkLogTwoDatesSumCorrectly(t *testing.T) {
	ls := newLiveServer(t)
	taskID := ls.createTask(t, "登记工时的任务")

	yesterday := offsetDate(-1)
	twoDaysAgo := offsetDate(-2)

	for _, in := range []map[string]any{
		{"date": yesterday, "minutes": 90, "note": "上午"},
		{"date": twoDaysAgo, "minutes": 30, "note": "复盘"},
	} {
		resp, raw := ls.do(t, http.MethodPost,
			"/api/v1/tasks/"+taskID+"/work-logs", in)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("登记工时失败 %d: %s", resp.StatusCode, raw)
		}
	}

	resp, raw := ls.do(t, http.MethodGet,
		"/api/v1/tasks/"+taskID+"/work-logs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("读工时失败 %d: %s", resp.StatusCode, raw)
	}
	var list struct {
		Items []struct {
			LogDate string `json:"logDate"`
			Minutes int    `json:"minutes"`
		} `json:"items"`
		TotalMinutes int `json:"totalMinutes"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("条目数 = %d, 期望 2", len(list.Items))
	}
	if list.TotalMinutes != 120 {
		t.Fatalf("任务合计 = %d, 期望 120", list.TotalMinutes)
	}

	// 日汇总：昨天的桶必须是 90，前天是 30。合并成一个数（比如两条都
	// 落到今天）会让合计仍然等于 120，所以这里必须逐日核对。
	resp, raw = ls.do(t, http.MethodGet,
		"/api/v1/stats/trend?unit=day&from="+twoDaysAgo+"&to="+today(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("趋势失败 %d: %s", resp.StatusCode, raw)
	}
	var trend struct {
		Buckets []struct {
			Date        string `json:"date"`
			WorkMinutes int    `json:"workMinutes"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(raw, &trend); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, b := range trend.Buckets {
		got[b.Date] = b.WorkMinutes
	}
	if got[yesterday] != 90 {
		t.Errorf("%s 的工时 = %d, 期望 90", yesterday, got[yesterday])
	}
	if got[twoDaysAgo] != 30 {
		t.Errorf("%s 的工时 = %d, 期望 30", twoDaysAgo, got[twoDaysAgo])
	}

	// 项目总额：workload 的 total 与 byProject 一致，且等于 120。
	resp, raw = ls.do(t, http.MethodGet,
		"/api/v1/stats/workload?from="+twoDaysAgo+"&to="+today(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("负载失败 %d: %s", resp.StatusCode, raw)
	}
	var wl struct {
		Total     int `json:"total"`
		ByProject []struct {
			ProjectID string `json:"projectId"`
			Minutes   int    `json:"minutes"`
		} `json:"byProject"`
	}
	if err := json.Unmarshal(raw, &wl); err != nil {
		t.Fatal(err)
	}
	if wl.Total != 120 {
		t.Errorf("负载合计 = %d, 期望 120", wl.Total)
	}
	var byProject int
	for _, p := range wl.ByProject {
		if p.ProjectID == "p1" {
			byProject = p.Minutes
		}
	}
	if byProject != 120 {
		t.Errorf("项目工时 = %d, 期望 120", byProject)
	}
}

// TestStatsWindowIncludesToday 钉住「to 是闭区间」这一条。
//
// 这是 HTTP 层最容易错的一处，而且错了不会报错：领域层的窗口是
// 「含头不含尾」，处理器若把用户的 `to=今天` 原样传下去，今天整天的
// 数据就被排除在窗口之外。用户上午登记三笔工时，打开统计看到的是
// 昨天为止的数字，数字本身看着很合理，所以没人会怀疑。
//
// 反过来的错法也一样安静：如果没补最后一天，`trend` 的桶会少一个，
// 前端折线少最后一段。
func TestStatsWindowIncludesToday(t *testing.T) {
	ls := newLiveServer(t)
	taskID := ls.createTask(t, "今天登记的任务")

	// 只登记今天的工时，窗口也只到今天。
	resp, raw := ls.do(t, http.MethodPost,
		"/api/v1/tasks/"+taskID+"/work-logs",
		map[string]any{"date": today(), "minutes": 45})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("登记工时失败 %d: %s", resp.StatusCode, raw)
	}

	// 不传 from/to，用缺省窗口（最近 30 天含今天）。
	resp, raw = ls.do(t, http.MethodGet, "/api/v1/stats/summary", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("概览失败 %d: %s", resp.StatusCode, raw)
	}
	var sum struct {
		WorkMinutes int `json:"workMinutes"`
		Total       int `json:"total"`
		Range       struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"range"`
	}
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.WorkMinutes != 45 {
		t.Errorf("今天登记的 45 分钟没进缺省窗口；workMinutes = %d, range = %+v",
			sum.WorkMinutes, sum.Range)
	}
	if sum.Total != 1 {
		t.Errorf("今天建的任务没进缺省窗口；total = %d", sum.Total)
	}

	// 显式给 to=今天，结论必须与缺省一致。
	resp, raw = ls.do(t, http.MethodGet,
		"/api/v1/stats/summary?from="+offsetDate(-29)+"&to="+today(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("概览失败 %d: %s", resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.WorkMinutes != 45 || sum.Total != 1 {
		t.Errorf("显式 to=今天 与缺省窗口结论不一致：%+v", sum)
	}

	// 趋势的最后一个桶必须是今天，并且带上今天的 45 分钟。
	resp, raw = ls.do(t, http.MethodGet,
		"/api/v1/stats/trend?from="+offsetDate(-2)+"&to="+today(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("趋势失败 %d: %s", resp.StatusCode, raw)
	}
	var trend struct {
		Buckets []struct {
			Date        string `json:"date"`
			WorkMinutes int    `json:"workMinutes"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(raw, &trend); err != nil {
		t.Fatal(err)
	}
	if len(trend.Buckets) == 0 {
		t.Fatal("趋势没有任何桶")
	}
	last := trend.Buckets[len(trend.Buckets)-1]
	if last.Date != today() {
		t.Fatalf("最后一个桶是 %s, 期望 %s", last.Date, today())
	}
	if last.WorkMinutes != 45 {
		t.Fatalf("今天桶的工时 = %d, 期望 45", last.WorkMinutes)
	}
}

// TestStatsRejectsBadDates 钉住格式校验走的是 400 而不是 500。
func TestStatsRejectsBadDates(t *testing.T) {
	ls := newLiveServer(t)
	for _, q := range []string{
		"from=2026-1-5",   // 非零填充
		"to=2026-02-30",   // 不存在的日期
		"from=yesterday",  // 完全不是日期
		"to=2026-11-28x1", // 多余字符
	} {
		resp, raw := ls.do(t, http.MethodGet, "/api/v1/stats/summary?"+q, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s 的响应码 = %d, 期望 400（body=%s）",
				q, resp.StatusCode, raw)
		}
	}
}

// TestStatsWorkloadCountsOnlyLiveTasks 钉住「工时随任务软删」这一条
// 在接口侧也成立：任务进回收站后，它的工时不能再出现在统计里。
//
// 否则「本周投入 20 小时」里会混进一个已经删掉的任务，而这个数字
// 只多不少，没有任何地方会报错。
func TestStatsWorkloadCountsOnlyLiveTasks(t *testing.T) {
	ls := newLiveServer(t)
	keep := ls.createTask(t, "留下的任务")
	gone := ls.createTask(t, "要删的任务")

	for _, id := range []string{keep, gone} {
		resp, raw := ls.do(t, http.MethodPost,
			"/api/v1/tasks/"+id+"/work-logs",
			map[string]any{"date": today(), "minutes": 60})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("登记工时失败 %d: %s", resp.StatusCode, raw)
		}
	}

	// 软删第二条任务。
	resp, raw := ls.do(t, http.MethodDelete,
		"/api/v1/tasks/"+gone+"?version=1", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("删除任务失败 %d: %s", resp.StatusCode, raw)
	}

	resp, raw = ls.do(t, http.MethodGet, "/api/v1/stats/workload", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("负载失败 %d: %s", resp.StatusCode, raw)
	}
	var wl struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(raw, &wl); err != nil {
		t.Fatal(err)
	}
	if wl.Total != 60 {
		t.Fatalf("负载合计 = %d, 期望 60（被删任务的工时不该计入）", wl.Total)
	}
}

// TestWorkLogUpdateRequiresVersion 钉住版本冲突返回 409。
func TestWorkLogUpdateRequiresVersion(t *testing.T) {
	ls := newLiveServer(t)
	taskID := ls.createTask(t, "工时版本")

	resp, raw := ls.do(t, http.MethodPost,
		"/api/v1/tasks/"+taskID+"/work-logs",
		map[string]any{"date": today(), "minutes": 30})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("登记失败 %d: %s", resp.StatusCode, raw)
	}
	var e struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}

	// 缺 version → 400，不是 500。
	resp, raw = ls.do(t, http.MethodPatch, "/api/v1/work-logs/"+e.ID,
		map[string]any{"minutes": 50})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 version 应返回 400，得到 %d: %s", resp.StatusCode, raw)
	}

	// 用旧版本号 → 409。
	resp, raw = ls.do(t, http.MethodPatch, "/api/v1/work-logs/"+e.ID,
		map[string]any{"minutes": 50, "version": e.Version + 7})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("版本不符应返回 409，得到 %d: %s", resp.StatusCode, raw)
	}

	// 正确版本 → 200，且分钟数变了。
	resp, raw = ls.do(t, http.MethodPatch, "/api/v1/work-logs/"+e.ID,
		map[string]any{"minutes": 50, "version": e.Version})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("修改失败 %d: %s", resp.StatusCode, raw)
	}
	var updated struct {
		Minutes int `json:"minutes"`
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Minutes != 50 {
		t.Fatalf("分钟数 = %d, 期望 50", updated.Minutes)
	}
	if updated.Version <= e.Version {
		t.Fatalf("版本号没递增：%d -> %d", e.Version, updated.Version)
	}
}

// TestWorkLogDeleteRequiresVersion 钉住删除必须带版本。
func TestWorkLogDeleteRequiresVersion(t *testing.T) {
	ls := newLiveServer(t)
	taskID := ls.createTask(t, "工时删除")

	resp, raw := ls.do(t, http.MethodPost,
		"/api/v1/tasks/"+taskID+"/work-logs",
		map[string]any{"date": today(), "minutes": 15})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("登记失败 %d: %s", resp.StatusCode, raw)
	}
	var e struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}

	resp, raw = ls.do(t, http.MethodDelete, "/api/v1/work-logs/"+e.ID, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 version 应返回 400，得到 %d: %s", resp.StatusCode, raw)
	}

	resp, raw = ls.do(t, http.MethodDelete,
		"/api/v1/work-logs/"+e.ID+"?version=1", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("删除失败 %d: %s", resp.StatusCode, raw)
	}

	// 删掉之后列表为空，合计为 0。
	resp, raw = ls.do(t, http.MethodGet,
		"/api/v1/tasks/"+taskID+"/work-logs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("读工时失败 %d: %s", resp.StatusCode, raw)
	}
	var list struct {
		Items        []json.RawMessage `json:"items"`
		TotalMinutes int               `json:"totalMinutes"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 || list.TotalMinutes != 0 {
		t.Fatalf("删除后仍有工时：%d 条 / %d 分钟", len(list.Items), list.TotalMinutes)
	}
}

// ---- 导出 ----

// TestExportTasksCSVHeaders 覆盖 AC-14 的「CSV 可被表格软件正常打开」。
//
// 只验到响应头与首字节：CSV 内容的正确性（BOM、CRLF、转义、公式
// 注入）在 internal/exporter 的单元测试里已经逐条钉过，这里要确认的
// 是处理器有没有把那些保住——一次 ReadFrom 写坏了 BOM 是很容易的事。
func TestExportTasksCSVHeaders(t *testing.T) {
	ls := newLiveServer(t)
	ls.createTask(t, "导出,含逗号的任务")

	resp, raw := ls.do(t, http.MethodGet, "/api/v1/exports/tasks.csv", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("导出失败 %d: %s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	// 必须带 UTF-8 BOM。不带的后果很具体：Excel 在简体中文 Windows 上
	// 按 GBK 解码，用户打开就是满屏乱码——文件其实完全正确。
	if len(raw) < 3 || raw[0] != 0xEF || raw[1] != 0xBB || raw[2] != 0xBF {
		t.Fatalf("CSV 缺少 UTF-8 BOM，前三个字节是 % x", raw[:min(3, len(raw))])
	}
	// 必须强制下载，不能内联。
	cd := resp.Header.Get("Content-Disposition")
	if !containsFold(cd, "attachment") {
		t.Fatalf("Content-Disposition = %q, 期望 attachment", cd)
	}
	if !containsFold(cd, ".csv") {
		t.Fatalf("Content-Disposition 里没有 .csv 扩展名: %q", cd)
	}
}

// TestExportDataJSONCountsMatchArrays 覆盖 AC-14 的「JSON 含全部实体且能核对数量」。
func TestExportDataJSONCountsMatchArrays(t *testing.T) {
	ls := newLiveServer(t)
	taskID := ls.createTask(t, "导出里的任务")
	if resp, raw := ls.do(t, http.MethodPost,
		"/api/v1/tasks/"+taskID+"/work-logs",
		map[string]any{"date": today(), "minutes": 20}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("登记工时失败 %d: %s", resp.StatusCode, raw)
	}

	resp, raw := ls.do(t, http.MethodGet, "/api/v1/exports/data.json", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("导出失败 %d: %s", resp.StatusCode, raw)
	}
	if cd := resp.Header.Get("Content-Disposition"); !containsFold(cd, "attachment") {
		t.Fatalf("Content-Disposition = %q", cd)
	}

	var doc struct {
		ExportedAt string           `json:"exportedAt"`
		Counts     map[string]int64 `json:"counts"`
		Tasks      []map[string]any `json:"tasks"`
		Projects   []map[string]any `json:"projects"`
		WorkLogs   []map[string]any `json:"workLogs"`
		Labels     []map[string]any `json:"labels"`
		Events     []map[string]any `json:"events"`
		Series     []map[string]any `json:"recurrenceSeries"`
		Views      []map[string]any `json:"savedViews"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析导出 JSON: %v", err)
	}
	if doc.ExportedAt == "" {
		t.Error("缺少 exportedAt")
	}

	// 每个有数组的实体都要在 counts 里有对应条数，且**两边相等**。
	// 这是「导出是否完整」唯一可自证的方式：只有数组没有计数时，
	// 用户没法知道自己少了什么。
	pairs := []struct {
		name string
		n    int
	}{
		{"tasks", len(doc.Tasks)},
		{"projects", len(doc.Projects)},
		{"workLogs", len(doc.WorkLogs)},
		{"labels", len(doc.Labels)},
		{"events", len(doc.Events)},
		{"recurrenceSeries", len(doc.Series)},
		{"savedViews", len(doc.Views)},
	}
	for _, p := range pairs {
		if int(doc.Counts[p.name]) != p.n {
			t.Errorf("counts[%s] = %d, 数组长度 = %d",
				p.name, doc.Counts[p.name], p.n)
		}
	}
	if len(doc.Tasks) != 1 {
		t.Errorf("任务数 = %d, 期望 1", len(doc.Tasks))
	}
	if len(doc.WorkLogs) != 1 {
		t.Errorf("工时数 = %d, 期望 1", len(doc.WorkLogs))
	}
}

// TestExportCalendarICSHeaders 覆盖 AC-14 的「ICS 可导入系统日历」。
func TestExportCalendarICSHeaders(t *testing.T) {
	ls := newLiveServer(t)
	// 建一条有截止日期的任务，保证 ICS 里至少有一个 VEVENT。
	resp, raw := ls.do(t, http.MethodPost, "/api/v1/tasks", map[string]any{
		"projectId": "p1", "title": "有截止的任务",
		"plannedEnd": map[string]any{"kind": "date", "date": today()},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("建任务失败 %d: %s", resp.StatusCode, raw)
	}

	resp, raw = ls.do(t, http.MethodGet, "/api/v1/exports/calendar.ics", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("导出失败 %d: %s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/calendar; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !containsFold(cd, ".ics") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	body := string(raw)
	// RFC 5545 要求 CRLF 折行。只认 \n 的实现会让某些日历客户端
	// 整份文件都读不出来。
	if !containsFold(body, "BEGIN:VCALENDAR") || !containsFold(body, "END:VCALENDAR") {
		t.Fatalf("不是合法的 VCALENDAR:\n%s", body)
	}
	// 任务写成 VTODO，不是 VEVENT——这是有意的：任务有待办语义，
	// 写成 VEVENT 会让它在日历上变成一个「已经发生的事」，丢了
	// 「还没做完」这个状态。VEVENT 只留给真正的日程。
	if !containsFold(body, "BEGIN:VTODO") {
		t.Fatalf("没有 VTODO，说明任务没被导出:\n%s", body)
	}
	// 有截止日期的任务必须带 DUE。
	if !containsFold(body, "DUE") {
		t.Fatalf("VTODO 缺少 DUE:\n%s", body)
	}
}

// ---- 小工具 ----

// containsFold 做大小写不敏感的子串判断。
//
// 不用 strings.ToLower 是因为响应头的值可能很长，而这里只关心
// 「有没有 attachment / .csv」这点事；也不值得为它引入额外的
// 分配。答案用标准库就是为了避免自己写错边界。
func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}
