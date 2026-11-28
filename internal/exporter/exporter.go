// Package exporter 实现三种一次性导出：CSV、JSON、ICS。
//
// AC-14 的判定标准是「能被外部工具正常读取」，不是「能下载下来」。
// 三种格式各有一组「不做就坏、坏了还不报错」的规范细节，这里逐条落实：
//
//	CSV  —— UTF-8 BOM（没有它 Excel 打开中文全是乱码）、CRLF、
//	         RFC 4180 的引号转义（字段里有逗号/引号/换行时必须整体加引号，
//	         内部引号翻倍）、以 =+-@ 开头的字段要防公式注入
//	ICS  —— CRLF 行尾（RFC 5545 硬要求）、每行不超过 75 字节且折行时
//	         续行以单个空格开头、UID 稳定、全天事件用 VALUE=DATE
//	JSON —— 必须带各实体的 count 以便核对，且列表一律 [] 不能是 null
//
// 三种导出都不提供订阅地址（需求明确「一次性下载」）：订阅会带来
// 「客户端每隔几分钟拉一次」的流量与鉴权问题，而 V1 不需要。
package exporter

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/event"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// Pools 未直接使用，保留给未来需要绕过 Store 的查询。
type Pools interface {
	Write() interface{ Close() error }
}

// Source 是导出所需的数据来源。用接口而不是直接持有各 Store，
// 是为了让测试能塞入受控样本，不必先建一整套数据库。
type Source interface {
	ExportTasks() ([]task.Task, error)
	ExportProjects() ([]ProjectRow, error)
	ExportLabels() ([]LabelRow, error)
	ExportEvents() ([]event.Event, error)
	ExportSeries() ([]SeriesRow, error)
	ExportWorkLogs() ([]WorkLogRow, error)
	ExportAttachments() ([]AttachmentRow, error)
	ExportSavedViews() ([]SavedViewRow, error)
}

// ProjectRow 是导出用的项目行。
type ProjectRow struct {
	ID        string  `json:"id"`
	ParentID  *string `json:"parentId"`
	Name      string  `json:"name"`
	IsInbox   bool    `json:"isInbox"`
	SortOrder int     `json:"sortOrder"`
}

// LabelRow 是标签行。
type LabelRow struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// SeriesRow 是重复系列行。
type SeriesRow struct {
	ID           string  `json:"id"`
	ResourceType string  `json:"resourceType"`
	ResourceID   string  `json:"resourceId"`
	ProjectID    string  `json:"projectId"`
	Rule         any     `json:"rule"`
	TimeZone     string  `json:"timeZone"`
	AnchorAt     string  `json:"anchorAt"`
	UntilAt      *string `json:"untilAt"`
	State        string  `json:"state"`
	AllDay       bool    `json:"allDay"`
}

// WorkLogRow 是工时行。
type WorkLogRow struct {
	ID      string `json:"id"`
	TaskID  string `json:"taskId"`
	LogDate string `json:"logDate"`
	Minutes int    `json:"minutes"`
	Note    string `json:"note"`
}

// AttachmentRow 是附件元数据行。导出不含附件二进制内容——
// 那是备份的职责，导出面向「拿去做分析」而不是「搬迁实例」。
type AttachmentRow struct {
	ID        string `json:"id"`
	TaskID    string `json:"taskId"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"createdAt"`
}

// SavedViewRow 是保存视图行。
type SavedViewRow struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Filter any    `json:"filter"`
	Sort   any    `json:"sort"`
}

// ---- CSV ----

// csvHeader 是任务 CSV 的列。顺序固定：列序会变的话，
// 下游按位置取列的脚本全部错位。
var csvHeader = []string{
	"id", "标题", "项目", "状态", "优先级",
	"计划开始", "计划完成", "截止精度",
	"创建时间", "完成时间", "取消时间",
	"预计分钟", "工时分钟", "标签",
}

// WriteTasksCSV 输出任务列表 CSV。
func WriteTasksCSV(w io.Writer, tasks []task.Task, projectNames map[string]string, workMinutes map[string]int) error {
	// UTF-8 BOM。不加的话 Excel 会按系统默认编码（中文 Windows 是 GBK）
	// 解释字节，中文标题全变乱码，而文件本身完全合法——
	// 这是「能被表格软件正常打开」与「能下载」的实际区别。
	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}

	cw := csv.NewWriter(w)
	// 用 CRLF：RFC 4180 要求，且 Excel 对纯 LF 的兼容性看版本。
	// Go 的 csv.Writer 默认就是 \n，必须显式改。
	cw.UseCRLF = true

	if err := cw.Write(csvHeader); err != nil {
		return err
	}

	for _, t := range tasks {
		// 标签拼成一列，用分号分隔：格子里放 JSON 数组会让
		// 「按标签筛选」在表格软件里变成手工解析。
		labels := make([]string, 0, len(t.Labels))
		for _, l := range t.Labels {
			labels = append(labels, l.Name)
		}

		row := []string{
			safeCell(t.ID),
			safeCell(t.Title),
			safeCell(projectNames[t.ProjectID]),
			safeCell(string(t.Status)),
			safeCell(fmt.Sprint(t.Priority)),
			safeCell(planCell(toPlanValue(t.PlannedStart))),
			safeCell(planCell(toPlanValue(t.PlannedEnd))),
			safeCell(planKind(toPlanValue(t.PlannedEnd))),
			safeCell(t.CreatedAt),
			safeCell(deref(t.CompletedAt)),
			safeCell(deref(t.CanceledAt)),
			safeCell(intPtrCell(t.EstimateMinutes)),
			safeCell(fmt.Sprint(workMinutes[t.ID])),
			safeCell(strings.Join(labels, "; ")),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}

	cw.Flush()
	return cw.Error()
}

// safeCell 防公式注入。
//
// 以 = + - @ 开头的单元格会被 Excel/Sheets 当公式执行。任务标题
// 是用户可控的自由文本，一条叫 `=cmd|'/c calc'!A1` 的任务足以在
// 打开导出文件的机器上执行命令。这类攻击在导出功能里非常经典，
// 而它不会让文件「看起来有问题」——恰恰相反，文件完全正常。
//
// 通用做法是在前面加一个单引号，让表格软件按文本处理。
func safeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// planValue 是 plan.Value 的最小投影。
//
// 用投影而不是直接 import plan：exporter 需要的只是「哪种精度 + 值」，
// 让它依赖完整的时间语义包会把两个模块耦在一个用不到的方向上。
type planValue struct {
	Kind string
	Date string
	At   string
	TZ   string
}

// toPlanValue 把 plan.Value 投影成本包的窄类型。nil 原样传递。
func toPlanValue(p *plan.Value) *planValue {
	if p == nil {
		return nil
	}
	return &planValue{
		Kind: string(p.Kind),
		Date: p.Date,
		At:   p.At,
		TZ:   p.TZ,
	}
}

// planCell 把计划值渲染成可读字符串。
//
// 日期精度只给日期，分钟精度给带时区的完整时刻。把两者都渲染成
// 时间戳会让「11 月 27 日」变成「11-27T16:00:00Z」，用户在东八区
// 看到的日期会差一天。
func planCell(p *planValue) string {
	if p == nil {
		return ""
	}
	if p.Kind == "date" {
		return p.Date
	}
	return p.At
}

func planKind(p *planValue) string {
	if p == nil {
		return ""
	}
	return p.Kind
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func intPtrCell(v *int) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(*v)
}

// ---- JSON ----

// Counts 是各实体的条数，让核对变成一道简单算术而不是逐条数。
type Counts struct {
	Tasks       int `json:"tasks"`
	Projects    int `json:"projects"`
	Labels      int `json:"labels"`
	Events      int `json:"events"`
	Series      int `json:"series"`
	WorkLogs    int `json:"workLogs"`
	Attachments int `json:"attachments"`
	SavedViews  int `json:"savedViews"`
}

// DataExport 是全量导出结构。
type DataExport struct {
	// FormatVersion 让导入方能在结构变化时明确拒绝，而不是猜。
	FormatVersion int    `json:"formatVersion"`
	App           string `json:"app"`
	ExportedAt    string `json:"exportedAt"`
	TimeZone      string `json:"timeZone"`

	Counts      Counts          `json:"counts"`
	Tasks       []task.Task     `json:"tasks"`
	Projects    []ProjectRow    `json:"projects"`
	Labels      []LabelRow      `json:"labels"`
	Events      []event.Event   `json:"events"`
	Series      []SeriesRow     `json:"series"`
	WorkLogs    []WorkLogRow    `json:"workLogs"`
	Attachments []AttachmentRow `json:"attachments"`
	SavedViews  []SavedViewRow  `json:"savedViews"`
}

// WriteDataJSON 输出全量 JSON。
func WriteDataJSON(w io.Writer, src Source, loc *time.Location, appVersion string) error {
	if loc == nil {
		loc = time.Local
	}

	tasks, err := src.ExportTasks()
	if err != nil {
		return fmt.Errorf("导出任务: %w", err)
	}
	projects, err := src.ExportProjects()
	if err != nil {
		return fmt.Errorf("导出项目: %w", err)
	}
	labels, err := src.ExportLabels()
	if err != nil {
		return fmt.Errorf("导出标签: %w", err)
	}
	events, err := src.ExportEvents()
	if err != nil {
		return fmt.Errorf("导出行程: %w", err)
	}
	series, err := src.ExportSeries()
	if err != nil {
		return fmt.Errorf("导出重复系列: %w", err)
	}
	logs, err := src.ExportWorkLogs()
	if err != nil {
		return fmt.Errorf("导出工时: %w", err)
	}
	atts, err := src.ExportAttachments()
	if err != nil {
		return fmt.Errorf("导出附件: %w", err)
	}
	views, err := src.ExportSavedViews()
	if err != nil {
		return fmt.Errorf("导出保存视图: %w", err)
	}

	out := DataExport{
		FormatVersion: 1,
		App:           appVersion,
		ExportedAt:    time.Now().UTC().Format(time.RFC3339),
		TimeZone:      loc.String(),
		Counts: Counts{
			Tasks: len(tasks), Projects: len(projects), Labels: len(labels),
			Events: len(events), Series: len(series), WorkLogs: len(logs),
			Attachments: len(atts), SavedViews: len(views),
		},
		Tasks: tasks, Projects: projects, Labels: labels, Events: events,
		Series: series, WorkLogs: logs, Attachments: atts, SavedViews: views,
	}

	// 列表字段一律保证非 nil：序列化成 null 会让「用 jq 数条数」
	// 在这几个字段上直接失败，而这恰好是核对流程的第一步。
	ensureNonNil(&out)

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	// 不转义 HTML：标题里的 < > & 变成 \u003c 之类会让文件
	// 在文本编辑器里难以阅读，而这是给人核对用的文件。
	enc.SetEscapeHTML(false)
	return enc.Encode(out)
}

func ensureNonNil(d *DataExport) {
	if d.Tasks == nil {
		d.Tasks = []task.Task{}
	}
	if d.Projects == nil {
		d.Projects = []ProjectRow{}
	}
	if d.Labels == nil {
		d.Labels = []LabelRow{}
	}
	if d.Events == nil {
		d.Events = []event.Event{}
	}
	if d.Series == nil {
		d.Series = []SeriesRow{}
	}
	if d.WorkLogs == nil {
		d.WorkLogs = []WorkLogRow{}
	}
	if d.Attachments == nil {
		d.Attachments = []AttachmentRow{}
	}
	if d.SavedViews == nil {
		d.SavedViews = []SavedViewRow{}
	}
}

// ---- ICS ----

// icalDateTime 是 DTSTAMP 等字段需要的格式：UTC 基本格式。
func icalDateTime(t time.Time) string {
	return t.UTC().Format("20060102T150405Z")
}

// escapeICal 转义 ICS 文本字段。
//
// RFC 5545 规定 TEXT 值里的反斜杠、分号、逗号必须转义，
// 换行必须写成字面量 \n。不转义时，标题里一个逗号就会让日历
// 软件把后半截当成另一个参数，事件标题被截断——而文件语法上
// 依然合法，导入也不报错。
func escapeICal(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case ';':
			b.WriteString(`\;`)
		case ',':
			b.WriteString(`\,`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			// 丢弃：CRLF 由行尾统一处理，正文里的 CR 没有意义。
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// foldLine 按 RFC 5545 折行：每行不超过 75 字节，续行以单个空格开头。
//
// 按**字节**而不是字符折行：中文一个字符 3 字节，按字符折行会让
// 一行达到 225 字节，超出限制。但也因此不能从中间切断一个 UTF-8
// 字符——切断了就是非法字节序列，日历软件会拒收整个文件。
func foldLine(line string) string {
	const limit = 75
	if len(line) <= limit {
		return line
	}

	var b strings.Builder
	b.WriteString(line[:limit])
	rest := line[limit:]
	for len(rest) > 0 {
		// 续行可用 74 字节（首字节被前导空格占用）。
		n := 74
		if n > len(rest) {
			n = len(rest)
		}
		// 避免切断多字节字符：若切点落在 UTF-8 续字节上就往前退。
		for n > 0 && n < len(rest) && (rest[n]&0xC0) == 0x80 {
			n--
		}
		b.WriteString("\r\n ")
		b.WriteString(rest[:n])
		rest = rest[n:]
	}
	return b.String()
}

// WriteCalendarICS 输出 ICS 日历。
//
// 只导出日程与「有明确时间点」的任务：
//   - 只有日期精度的任务按全天事件导出（VALUE=DATE）
//   - 有分钟精度的任务按定时事件导出
//   - 两者都没有的（纯待办、没有排期）不导出——日历软件里放一堆
//     没有时间的条目没有意义，反而把日历撑乱
func WriteCalendarICS(w io.Writer, events []event.Event, tasks []task.Task, loc *time.Location, appVersion string) error {
	if loc == nil {
		loc = time.Local
	}
	now := icalDateTime(time.Now())

	var b strings.Builder
	line := func(s string) {
		b.WriteString(foldLine(s))
		b.WriteString("\r\n") // RFC 5545 硬要求 CRLF
	}

	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//ToDoListCloud//" + escapeICal(appVersion) + "//CN")
	line("CALSCALE:GREGORIAN")
	line("METHOD:PUBLISH")
	// 让日历软件知道事件时间的时区语义。X-WR-TIMEZONE 虽非标准，
	// 但 Apple/Google/Outlook 都认，缺了它全天事件容易被平移一天。
	line("X-WR-TIMEZONE:" + escapeICal(loc.String()))

	// 日程：全天用 DATE，定时用 UTC 时刻。
	for _, e := range events {
		line("BEGIN:VEVENT")
		// UID 必须稳定且全局唯一。用固定前缀 + 实例内 ID：
		// 每次导出重新生成随机 UID 会让日历软件把同一个事件当成
		// 新事件反复插入，导入十次就有十条。
		line("UID:event-" + e.ID + "@todolistcloud")
		line("DTSTAMP:" + now)
		line("SUMMARY:" + escapeICal(e.Title))
		if e.Note != "" {
			line("DESCRIPTION:" + escapeICal(e.Note))
		}

		if e.AllDay {
			// 全天事件的 DTEND 是排他的，与内部的 EndDate 语义一致。
			start := deref(e.StartDate)
			end := deref(e.EndDate)
			if start != "" {
				line("DTSTART;VALUE=DATE:" + icalDate(start))
			}
			if end != "" {
				line("DTEND;VALUE=DATE:" + icalDate(end))
			}
		} else {
			if e.StartAt != nil {
				if t, err := time.Parse(time.RFC3339, *e.StartAt); err == nil {
					line("DTSTART:" + icalDateTime(t))
				}
			}
			if e.EndAt != nil {
				if t, err := time.Parse(time.RFC3339, *e.EndAt); err == nil {
					line("DTEND:" + icalDateTime(t))
				}
			}
		}
		line("END:VEVENT")
	}

	// 任务：只导出有排期的。
	for _, t := range tasks {
		if t.PlannedStart == nil && t.PlannedEnd == nil {
			continue
		}
		line("BEGIN:VTODO")
		line("UID:task-" + t.ID + "@todolistcloud")
		line("DTSTAMP:" + now)
		line("SUMMARY:" + escapeICal(t.Title))
		if t.Body != "" {
			line("DESCRIPTION:" + escapeICal(t.Body))
		}
		// 状态映射：VCALENDAR 的 VTODO 用 STATUS + PERCENT。
		switch t.Status {
		case task.StatusCompleted:
			line("STATUS:COMPLETED")
			line("PERCENT-COMPLETE:100")
			if t.CompletedAt != nil {
				if ts, err := time.Parse(time.RFC3339, *t.CompletedAt); err == nil {
					line("COMPLETED:" + icalDateTime(ts))
				}
			}
		case task.StatusCanceled:
			line("STATUS:CANCELLED")
		case task.StatusInProgress:
			line("STATUS:IN-PROCESS")
			line("PERCENT-COMPLETE:50")
		default:
			line("STATUS:NEEDS-ACTION")
		}
		line("PRIORITY:" + icalPriority(t.Priority))

		if t.PlannedStart != nil {
			writeTaskDate(&b, "DTSTART", toPlanValue(t.PlannedStart), line)
		}
		if t.PlannedEnd != nil {
			// 截止时间在 VTODO 里是 DUE，不是 DTEND——
			// 写成 DTEND 会被日历软件当成「事件结束时刻」，
			// 任务提醒就完全失效了。
			writeTaskDate(&b, "DUE", toPlanValue(t.PlannedEnd), line)
		}
		line("END:VTODO")
	}

	line("END:VCALENDAR")

	_, err := io.WriteString(w, b.String())
	return err
}

// writeTaskDate 按计划精度写 DTSTART / DUE。
func writeTaskDate(_ *strings.Builder, prop string, p *planValue, line func(string)) {
	if p.Kind == "date" {
		line(prop + ";VALUE=DATE:" + icalDate(p.Date))
		return
	}
	if ts, err := time.Parse(time.RFC3339, p.At); err == nil {
		line(prop + ":" + icalDateTime(ts))
	}
}

// icalDate 把 YYYY-MM-DD 转成 ICS 的日期格式 YYYYMMDD。
func icalDate(s string) string {
	return strings.ReplaceAll(s, "-", "")
}

// icalPriority 把内部优先级（0..3）映射到 ICS 的 0..9。
//
// ICS 里 9 是「最低」，1 是「最高」，0 是「未定义」。直接传内部
// 数值会让最高优先级变成最低——日历里看起来完全反了。
func icalPriority(p int) string {
	switch p {
	case 3:
		return "1"
	case 2:
		return "3"
	case 1:
		return "5"
	default:
		return "0"
	}
}

// ---- 编码辅助 ----

// EncodeForDownload 生成 RFC 5987 的 Content-Disposition。
//
// 中文文件名必须走 filename*，直接塞进 filename= 会因头部不是
// ASCII 而被浏览器/代理丢弃或乱码。这里同时给出 ASCII 回退名。
//
// filename* 的值是 **百分号编码**（ext-value 的 pct-encoded），
// 不是 base64；用 base64 会得到一个看起来像文件名、点开却是
// 乱码的东西，而且没有任何报错。
func EncodeForDownload(filename string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7E || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, filename)

	// UTF-8 字节逐一百分号编码，只保留 attr-char。
	var enc strings.Builder
	for _, b := range []byte(filename) {
		if isAttrChar(b) {
			enc.WriteByte(b)
		} else {
			fmt.Fprintf(&enc, "%%%02X", b)
		}
	}

	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
		ascii, enc.String())
}

// isAttrChar 判断该字节能否在 filename* 里原样出现。
// 依据 RFC 5987 的 attr-char 定义：ALPHA / DIGIT / !#$&+-.^_`|~
func isAttrChar(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	switch b {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
