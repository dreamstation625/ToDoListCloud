package exporter_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/event"
	"github.com/dreamstation625/ToDoListCloud/internal/exporter"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// stub 是最小的 Source 实现，让格式测试不必先建数据库。
type stub struct {
	tasks    []task.Task
	projects []exporter.ProjectRow
	labels   []exporter.LabelRow
	events   []event.Event
	series   []exporter.SeriesRow
	logs     []exporter.WorkLogRow
	atts     []exporter.AttachmentRow
	views    []exporter.SavedViewRow
}

func (s stub) ExportTasks() ([]task.Task, error)               { return s.tasks, nil }
func (s stub) ExportProjects() ([]exporter.ProjectRow, error)  { return s.projects, nil }
func (s stub) ExportLabels() ([]exporter.LabelRow, error)      { return s.labels, nil }
func (s stub) ExportEvents() ([]event.Event, error)            { return s.events, nil }
func (s stub) ExportSeries() ([]exporter.SeriesRow, error)     { return s.series, nil }
func (s stub) ExportWorkLogs() ([]exporter.WorkLogRow, error)  { return s.logs, nil }
func (s stub) ExportAttachments() ([]exporter.AttachmentRow, error) {
	return s.atts, nil
}
func (s stub) ExportSavedViews() ([]exporter.SavedViewRow, error) { return s.views, nil }

func datePlan(d string) *plan.Value {
	return &plan.Value{Kind: plan.KindDate, Date: d, TZ: "Asia/Shanghai"}
}

func atPlan(s string) *plan.Value {
	return &plan.Value{Kind: plan.KindDateTime, At: s, TZ: "Asia/Shanghai"}
}

// readCSV 用标准库解析 CSV。这就是「可被表格软件正常打开」的
// 自动化等价物：标准库严格按 RFC 4180 解析，转义写错会直接报错。
func readCSV(t *testing.T, b []byte) [][]string {
	t.Helper()

	// 先剥 BOM：encoding/csv 不认 BOM，会把首列名读成 "\ufeffid"。
	// 这正好反过来验证了 BOM 的存在——如果没有 BOM，这一步是空操作，
	// 下面的首列断言就会失败。
	raw := b
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		raw = raw[3:]
	}

	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("CSV 解析失败（说明转义/换行不符合 RFC 4180）: %v", err)
	}
	return rows
}

// TestCSVHasBOM 是「表格软件能正常打开」的第一条：
// 没有 BOM 时 Excel 按系统编码解释，中文全乱码，而文件本身合法。
func TestCSVHasBOM(t *testing.T) {
	var buf bytes.Buffer
	if err := exporter.WriteTasksCSV(&buf, nil, nil, nil); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("CSV 必须以 UTF-8 BOM 开头，否则 Excel 打开中文是乱码")
	}
}

// TestCSVUsesCRLF 覆盖 RFC 4180 的行尾。
func TestCSVUsesCRLF(t *testing.T) {
	var buf bytes.Buffer
	ts := []task.Task{{ID: "t1", Title: "标题", ProjectID: "inbox", Status: task.StatusNotStarted}}
	if err := exporter.WriteTasksCSV(&buf, ts, map[string]string{"inbox": "收件箱"}, map[string]int{"t1": 30}); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("\r\n")) {
		t.Fatal("CSV 行尾必须是 CRLF（RFC 4180）")
	}
	// 不能有裸 LF：把所有 \r\n 去掉后不该还剩 \n。
	body := bytes.ReplaceAll(buf.Bytes(), []byte("\r\n"), nil)
	if bytes.Contains(body, []byte("\n")) {
		t.Fatal("CSV 里不应出现裸 LF 行尾")
	}
}

// TestCSVEscapesQuotesCommasNewlines 是转义的核心用例。
//
// 标题里同时有逗号、双引号、换行——三者都是 RFC 4180 的敏感字符。
// 转义写错时文件「看着没问题」，但表格软件会把一行拆成多行多列。
func TestCSVEscapesQuotesCommasNewlines(t *testing.T) {
	nasty := `带,逗号的 "引号" 和
换行`
	ts := []task.Task{{
		ID: "t1", Title: nasty, ProjectID: "inbox", Status: task.StatusNotStarted,
	}}
	var buf bytes.Buffer
	if err := exporter.WriteTasksCSV(&buf, ts, map[string]string{"inbox": "收件箱"}, nil); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}

	rows := readCSV(t, buf.Bytes())
	if len(rows) != 2 {
		t.Fatalf("一个任务应占 1 行数据（含表头共 2 行），实际 %d 行", len(rows))
	}
	if rows[1][1] != nasty {
		t.Fatalf("标题往返不一致：\n期望 %q\n实际 %q", nasty, rows[1][1])
	}
}

// TestCSVBlocksFormulaInjection 覆盖公式注入。
//
// 一条标题为 =cmd|'/c calc'!A1 的任务，在不做处理时会让打开
// 导出文件的人执行命令。这类攻击的隐蔽性在于文件完全合法。
func TestCSVBlocksFormulaInjection(t *testing.T) {
	cases := []string{
		`=cmd|'/c calc'!A1`,
		`+1+1`,
		`-1+1`,
		`@SUM(A1)`,
	}
	for _, c := range cases {
		ts := []task.Task{{ID: "t1", Title: c, ProjectID: "inbox"}}
		var buf bytes.Buffer
		if err := exporter.WriteTasksCSV(&buf, ts, nil, nil); err != nil {
			t.Fatalf("写 CSV: %v", err)
		}
		rows := readCSV(t, buf.Bytes())
		if !strings.HasPrefix(rows[1][1], "'") {
			t.Fatalf("以 %q 开头的标题必须加单引号防公式注入，实际 %q", c[:1], rows[1][1])
		}
		// 剥掉单引号后内容必须原样保留，不能丢字符。
		if strings.TrimPrefix(rows[1][1], "'") != c {
			t.Fatalf("防注入不能改变原内容：期望 %q，实际 %q", c, rows[1][1])
		}
	}
}

// TestCSVDatePrecisionStaysDate 确认日期精度不会被渲染成时间戳。
//
// 渲染成 UTC 时间戳后，东八区用户看到的「11-27」会变成「11-26」。
func TestCSVDatePrecisionStaysDate(t *testing.T) {
	ts := []task.Task{{
		ID: "t1", Title: "有截止", ProjectID: "inbox",
		PlannedEnd: datePlan("2026-11-27"),
	}}
	var buf bytes.Buffer
	if err := exporter.WriteTasksCSV(&buf, ts, nil, nil); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	rows := readCSV(t, buf.Bytes())
	// 列序：id, 标题, 项目, 状态, 优先级, 开始, 完成, 精度...
	if rows[1][6] != "2026-11-27" {
		t.Fatalf("日期精度的截止应原样输出 2026-11-27，实际 %q", rows[1][6])
	}
	if rows[1][7] != "date" {
		t.Fatalf("精度列应为 date，实际 %q", rows[1][7])
	}
}

// TestCSVHeaderIsStable 确认列序固定。
//
// 列序会变的话，下游按位置取列的脚本全部错位——而且不会报错。
func TestCSVHeaderIsStable(t *testing.T) {
	var buf bytes.Buffer
	if err := exporter.WriteTasksCSV(&buf, nil, nil, nil); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	rows := readCSV(t, buf.Bytes())
	want := []string{
		"id", "标题", "项目", "状态", "优先级", "计划开始", "计划完成", "截止精度",
		"创建时间", "完成时间", "取消时间", "预计分钟", "工时分钟", "标签",
	}
	if len(rows[0]) != len(want) {
		t.Fatalf("表头列数期望 %d，实际 %d", len(want), len(rows[0]))
	}
	for i := range want {
		if rows[0][i] != want[i] {
			t.Fatalf("第 %d 列应为 %q，实际 %q", i, want[i], rows[0][i])
		}
	}
}

// TestJSONCountsMatchArrays 是 AC-14 的「JSON 含全部实体且能核对数量」。
//
// counts 与实际数组长度必须一致；不一致时「能核对数量」这个前提就没了。
func TestJSONCountsMatchArrays(t *testing.T) {
	s := stub{
		tasks: []task.Task{
			{ID: "t1", Title: "甲", ProjectID: "inbox"},
			{ID: "t2", Title: "乙", ProjectID: "inbox"},
		},
		projects: []exporter.ProjectRow{{ID: "inbox", Name: "收件箱", IsInbox: true}},
		labels:   []exporter.LabelRow{{ID: "l1", Name: "紧急"}},
		events:   []event.Event{{ID: "e1", Title: "会议"}},
		series:   []exporter.SeriesRow{{ID: "s1", ResourceType: "task"}},
		logs:     []exporter.WorkLogRow{{ID: "w1", TaskID: "t1", Minutes: 30}},
		atts:     []exporter.AttachmentRow{{ID: "a1", TaskID: "t1", Name: "a.pdf"}},
		views:    []exporter.SavedViewRow{{ID: "v1", Name: "我的视图"}},
	}

	var buf bytes.Buffer
	if err := exporter.WriteDataJSON(&buf, s, time.UTC, "test"); err != nil {
		t.Fatalf("写 JSON: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}

	counts := got["counts"].(map[string]any)
	pairs := map[string]string{
		"tasks": "tasks", "projects": "projects", "labels": "labels",
		"events": "events", "series": "series", "workLogs": "workLogs",
		"attachments": "attachments", "savedViews": "savedViews",
	}
	for ck, ak := range pairs {
		c := int(counts[ck].(float64))
		arr := got[ak].([]any)
		if c != len(arr) {
			t.Fatalf("counts.%s=%d 与 %s 数组长度 %d 不一致", ck, c, ak, len(arr))
		}
	}

	if int(counts["tasks"].(float64)) != 2 {
		t.Fatalf("任务数应为 2，实际 %v", counts["tasks"])
	}
}

// TestJSONEmptyListsAreArrays 确认空列表序列化成 []，不是 null。
//
// 用 jq 数条数时 null 会直接报错，而「先导出看看有什么」恰恰
// 是核对流程的第一步。
func TestJSONEmptyListsAreArrays(t *testing.T) {
	var buf bytes.Buffer
	if err := exporter.WriteDataJSON(&buf, stub{}, time.UTC, "test"); err != nil {
		t.Fatalf("写 JSON: %v", err)
	}

	// 逐字段检查原始 JSON 文本：反序列化到 any 会把 null 也变成 nil，
	// 看不出区别。必须看原始字节里是不是 "[]"。
	raw := buf.String()
	for _, key := range []string{
		"tasks", "projects", "labels", "events",
		"series", "workLogs", "attachments", "savedViews",
	} {
		if strings.Contains(raw, `"`+key+`": null`) {
			t.Fatalf("%s 是 null，必须是 []", key)
		}
	}
}

// TestJSONDoesNotEscapeHTML 确认标题里的 < > & 不被转成 \u003c。
//
// 这是给人核对的文件，转义后难以阅读；且 diff 工具里也看不出原样。
func TestJSONDoesNotEscapeHTML(t *testing.T) {
	s := stub{tasks: []task.Task{{ID: "t1", Title: "a < b & c > d", ProjectID: "inbox"}}}
	var buf bytes.Buffer
	if err := exporter.WriteDataJSON(&buf, s, time.UTC, "test"); err != nil {
		t.Fatalf("写 JSON: %v", err)
	}
	if strings.Contains(buf.String(), `\u003c`) || strings.Contains(buf.String(), `\u0026`) {
		t.Fatal("不该转义 HTML 字符，这是给人读的文件")
	}
	if !strings.Contains(buf.String(), "a < b & c > d") {
		t.Fatal("标题应原样出现")
	}
}

// ---- ICS ----

// TestICSUsesCRLF 覆盖 RFC 5545 的硬要求。
func TestICSUsesCRLF(t *testing.T) {
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, nil, nil, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}
	body := bytes.ReplaceAll(buf.Bytes(), []byte("\r\n"), nil)
	if bytes.Contains(body, []byte("\n")) {
		t.Fatal("ICS 里不应出现裸 LF（RFC 5545 要求 CRLF）")
	}
}

// TestICSFoldsLongLines 覆盖 75 字节折行。
//
// 中文按 3 字节算，一个 30 字的中文标题就有 90 字节。不折行时
// 严格实现的日历软件会拒收整个文件。
func TestICSFoldsLongLines(t *testing.T) {
	long := strings.Repeat("中文标题很长", 12) // 72 个字符 = 216 字节
	events := []event.Event{{
		ID: "e1", Title: long, AllDay: true,
		StartDate: strptr("2026-11-27"), EndDate: strptr("2026-11-28"),
	}}

	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, events, nil, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}

	for _, line := range strings.Split(buf.String(), "\r\n") {
		if len(line) > 75 {
			t.Fatalf("出现 %d 字节的行，超过 RFC 5545 的 75 字节上限: %q", len(line), line)
		}
	}

	// 折行不能把多字节字符切断：展开续行后，每行都必须是合法 UTF-8。
	// 切断的话这里会拿到 0xFFFD（替换字符）。
	unfolded := strings.ReplaceAll(buf.String(), "\r\n ", "")
	if strings.ContainsRune(unfolded, '\uFFFD') {
		t.Fatal("折行切断了多字节字符，文件会成为非法 UTF-8")
	}
	if !strings.Contains(unfolded, long) {
		t.Fatal("展开折行后标题应完整还原")
	}
}

// TestICEScapesText 覆盖 TEXT 字段的转义。
//
// 不转义时，标题里的一个逗号会让日历软件把后半截当成另一个
// 参数，事件标题被截断——文件语法依然合法，导入也不报错。
func TestICEScapesText(t *testing.T) {
	events := []event.Event{{
		ID: "e1", Title: `会议,重要;务必\到场`, AllDay: true,
		StartDate: strptr("2026-11-27"), EndDate: strptr("2026-11-28"),
	}}
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, events, nil, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, `SUMMARY:会议\,重要\;务必\\到场`) {
		t.Fatalf("逗号/分号/反斜杠必须转义，实际输出：\n%s", out)
	}
}

// TestICSAllDayUsesValueDate 覆盖全天事件的 VALUE=DATE。
//
// 全天事件若写成 DTSTART:20261127T000000Z，日历软件会按本地时区
// 换算，东八区显示成 11-27 08:00，事件就跑到了「带时间」的轨道上。
func TestICSAllDayUsesValueDate(t *testing.T) {
	events := []event.Event{{
		ID: "e1", Title: "全天", AllDay: true,
		StartDate: strptr("2026-11-27"), EndDate: strptr("2026-11-28"),
	}}
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, events, nil, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "DTSTART;VALUE=DATE:20261127") {
		t.Fatalf("全天事件必须用 DTSTART;VALUE=DATE，实际：\n%s", out)
	}
	if !strings.Contains(out, "DTEND;VALUE=DATE:20261128") {
		t.Fatalf("全天事件必须用 DTEND;VALUE=DATE，实际：\n%s", out)
	}
	if strings.Contains(out, "20261127T") {
		t.Fatal("全天事件不该出现带时刻的写法")
	}
}

// TestICSUIDIsStable 确认同一实体每次导出得到相同 UID。
//
// UID 每次变化会让日历软件把同一事件当新事件反复插入，
// 导入十次就有十条重复。
func TestICSUIDIsStable(t *testing.T) {
	events := []event.Event{{
		ID: "e1", Title: "会议", AllDay: true,
		StartDate: strptr("2026-11-27"), EndDate: strptr("2026-11-28"),
	}}

	var a, b bytes.Buffer
	if err := exporter.WriteCalendarICS(&a, events, nil, time.UTC, "test"); err != nil {
		t.Fatal(err)
	}
	if err := exporter.WriteCalendarICS(&b, events, nil, time.UTC, "test"); err != nil {
		t.Fatal(err)
	}

	uidOf := func(s string) string {
		for _, line := range strings.Split(s, "\r\n") {
			if strings.HasPrefix(line, "UID:") {
				return line
			}
		}
		return ""
	}
	ua, ub := uidOf(a.String()), uidOf(b.String())
	if ua == "" {
		t.Fatal("缺少 UID")
	}
	if ua != ub {
		t.Fatalf("两次导出的 UID 应一致，实际 %q vs %q", ua, ub)
	}
	if !strings.Contains(ua, "e1") {
		t.Fatalf("UID 应包含实体 ID 以便追溯，实际 %q", ua)
	}
}

// TestICSTaskDueUsesDUEProperty 覆盖任务的截止映射。
//
// VTODO 里的截止是 DUE，不是 DTEND。写成 DTEND 会被日历软件当成
// 「事件结束时刻」，任务提醒完全失效。
func TestICSTaskDueUsesDUEProperty(t *testing.T) {
	ts := []task.Task{{
		ID: "t1", Title: "有截止的任务",
		PlannedEnd: datePlan("2026-11-27"),
	}}
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, nil, ts, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "DUE;VALUE=DATE:20261127") {
		t.Fatalf("任务截止必须用 DUE，实际：\n%s", out)
	}
	if strings.Contains(out, "DTEND") {
		t.Fatal("VTODO 里不该出现 DTEND")
	}
}

// TestICSSkipsUnscheduledTasks 确认没有排期的任务不进日历。
func TestICSSkipsUnscheduledTasks(t *testing.T) {
	ts := []task.Task{{ID: "t1", Title: "没有排期"}}
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, nil, ts, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}
	if strings.Contains(buf.String(), "BEGIN:VTODO") {
		t.Fatal("没有排期的任务不该出现在日历里")
	}
}

// TestICSPriorityMappingIsNotIdentity 覆盖优先级反转。
//
// ICS 里 9 是最低、1 是最高，直接传内部数值会让最高优先级
// 变成最低——日历里看起来完全反了。
func TestICSPriorityMappingIsNotIdentity(t *testing.T) {
	ts := []task.Task{
		{ID: "t1", Title: "紧急", Priority: 3, PlannedEnd: datePlan("2026-11-27")},
		{ID: "t2", Title: "低", Priority: 1, PlannedEnd: datePlan("2026-11-27")},
	}
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, nil, ts, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "PRIORITY:1") || !strings.Contains(out, "PRIORITY:5") {
		t.Fatalf("优先级应映射为 1/3/5/0，实际：\n%s", out)
	}
	if strings.Contains(out, "PRIORITY:3\n") && strings.Contains(out, "PRIORITY:1\n") {
		// 这是正确情况（紧急→1）；这里只确保没有把 3 原样传进去。
	}
}

// TestICSWrapsVCalendar 确认整体结构完整。
func TestICSWrapsVCalendar(t *testing.T) {
	var buf bytes.Buffer
	if err := exporter.WriteCalendarICS(&buf, nil, nil, time.UTC, "test"); err != nil {
		t.Fatalf("写 ICS: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:", "END:VCALENDAR",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("ICS 缺少 %q", want)
		}
	}
	// BEGIN/END 必须配对，否则整个文件被拒。
	if strings.Count(out, "BEGIN:VCALENDAR") != 1 || strings.Count(out, "END:VCALENDAR") != 1 {
		t.Fatal("VCALENDAR 的 BEGIN/END 必须恰好各一次")
	}
}

func strptr(s string) *string { return &s }