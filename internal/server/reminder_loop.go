package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/dispatch"
	"github.com/dreamstation625/ToDoListCloud/internal/event"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/reminder"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// 本文件把 dispatch 包的接口接到真实存储上。
//
// 三个适配器都不含业务判断：「怎么算逾期」「哪个任务该催」属于 task 包，
// 这里只做「把接口翻译成 SQL / 方法调用」。分开的好处是调度逻辑
// 可以完全用假实现测（见 dispatch 包的测试），不依赖数据库。

// ---- 资源加载 ----

// reminderResourceLoader 按资源类型取当前排期。
//
// 实现 dispatch.ResourceLoader。返回 false 表示资源已被删除。
type reminderResourceLoader struct {
	tasks  *task.Store
	events *event.Store
}

// LoadResource 读一个资源的当前排期。
func (l *reminderResourceLoader) LoadResource(t reminder.ResourceType,
	id string) (reminder.Resource, bool, error) {
	switch t {
	case reminder.ResourceTask:
		got, err := l.tasks.Get(id)
		if err != nil {
			if apierr.CodeOf(err) == apierr.NotFound {
				// 删了。不是错误，是「这条提醒没意义了」。
				return reminder.Resource{}, false, nil
			}
			return reminder.Resource{}, false, err
		}
		return resourceOfTask(got), true, nil

	case reminder.ResourceEvent:
		got, err := l.events.Get(id)
		if err != nil {
			if apierr.CodeOf(err) == apierr.NotFound {
				return reminder.Resource{}, false, nil
			}
			return reminder.Resource{}, false, err
		}
		return resourceOfEvent(got), true, nil
	}
	return reminder.Resource{}, false, nil
}

// resourceOfTask 把任务投影成提醒需要的排期信息。
//
// 这一步是 dispatch 与 task 两个包之间唯一的耦合点，集中在一处
// 便于核对字段：排期有三种精度（无、日期、分钟），四组字段必须
// 一对一搬过来，漏一个就会让某一类提醒静默不响。
func resourceOfTask(t task.Task) reminder.Resource {
	r := reminder.Resource{
		Type: reminder.ResourceTask, ID: t.ID, Title: t.Title,
		ProjectID: t.ProjectID,
	}
	applyPlan(&r, true, t.PlannedStart)
	applyPlan(&r, false, t.PlannedEnd)
	return r
}

// resourceOfEvent 把日程投影成提醒需要的排期信息。
func resourceOfEvent(e event.Event) reminder.Resource {
	r := reminder.Resource{
		Type: reminder.ResourceEvent, ID: e.ID, Title: e.Title,
	}
	if e.AllDay {
		if e.StartDate != nil {
			r.HasStart = true
			r.StartDate = *e.StartDate
			r.StartTZ = e.TimeZone
		}
		if e.EndDate != nil {
			r.HasEnd = true
			r.EndDate = *e.EndDate
			r.EndTZ = e.TimeZone
		}
		return r
	}
	if e.StartAt != nil {
		r.HasStart = true
		r.StartAt = *e.StartAt
		r.StartTZ = e.TimeZone
	}
	if e.EndAt != nil {
		r.HasEnd = true
		r.EndAt = *e.EndAt
		r.EndTZ = e.TimeZone
	}
	return r
}

// applyPlan 把 plan.Value 搬到 Resource 的开始端或截止端。
func applyPlan(r *reminder.Resource, start bool, v *plan.Value) {
	if v == nil {
		return
	}
	if start {
		r.HasStart = true
		r.StartDate = v.Date
		r.StartAt = v.At
		r.StartTZ = v.TZ
		return
	}
	r.HasEnd = true
	r.EndDate = v.Date
	r.EndAt = v.At
	r.EndTZ = v.TZ
}

// ---- 规则加载 ----

// reminderRuleLoader 读规则。
type reminderRuleLoader struct {
	store *reminder.Store
}

// LoadRule 读一条规则。不存在时返回 false 而不是错误。
func (l *reminderRuleLoader) LoadRule(id string) (reminder.Rule, bool, error) {
	r, err := l.store.Get(id)
	if err != nil {
		if apierr.CodeOf(err) == apierr.NotFound {
			return reminder.Rule{}, false, nil
		}
		return reminder.Rule{}, false, err
	}
	return r, true, nil
}

// ---- 催办来源 ----

// dbPools 是连接池接口，与其它领域包保持一致。
//
// 不直接用 *db.Pools：这里只需要两个取池方法，接口窄一点，
// 测试里也更容易替。
type dbPools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// nudgeSource 从任务表里找逾期未完成、且开了催办的任务。
type nudgeSource struct {
	pools dbPools
	// channels 按项目取催办渠道。由接线处注入，避免本类型依赖项目包。
	channels func(projectID string) []string
}

// DueForNudge 返回应当催办的任务。
//
// 三条筛选条件，缺一不可：
//
//  1. 开了催办（nudge_enabled = 1）；
//  2. 有截止时间且已过（否则不叫逾期）；
//  3. 未完成、未取消（完成或取消后停止催办，这正是需求的要求）。
//
// 另外排除回收站里的任务（deleted_at 非空）。
// 「到了本地催办时刻」也在这里判掉——它需要读库里的 nudge_local，
// 放在查询之后用 Go 算，比写进 SQL 更可读（SQL 里算时区很容易出错）。
//
// 列名注意：0001 里任务排期的物理列是 end_date / end_at / end_tz
// （对应 Go 侧的 PlannedEnd），不是 planned_end_*。
func (s *nudgeSource) DueForNudge(now time.Time) ([]dispatch.NudgeCandidate, error) {
	rows, err := s.pools.Read().Query(`SELECT
			id, IFNULL(project_id,''), title,
			IFNULL(end_date,''), IFNULL(end_at,''),
			IFNULL(end_tz,''), IFNULL(nudge_local,'09:00')
		FROM tasks
		WHERE nudge_enabled = 1
		  AND deleted_at IS NULL
		  AND status NOT IN ('completed','canceled')
		  AND (end_at IS NOT NULL OR end_date IS NOT NULL)`)
	if err != nil {
		return nil, fmt.Errorf("查询待催办任务: %w", err)
	}
	defer rows.Close()

	out := []dispatch.NudgeCandidate{}
	for rows.Next() {
		var id, projectID, title, endDate, endAt, tz, local string
		if err := rows.Scan(&id, &projectID, &title, &endDate, &endAt, &tz, &local); err != nil {
			return nil, fmt.Errorf("读取待催办任务: %w", err)
		}

		dueAt, ok := dueInstant(endDate, endAt, tz)
		if !ok || !dueAt.Before(now) {
			continue // 没到期，还不催。
		}
		if !passedLocalClock(now, tz, local) {
			continue // 今天还没到点。
		}

		out = append(out, dispatch.NudgeCandidate{
			TaskID: id, ProjectID: projectID, Title: title,
			DueAt:    dueAt.UTC().Format(time.RFC3339),
			TimeZone: tz,
			Channels: s.channels(projectID),
		})
	}
	return out, rows.Err()
}

// dueInstant 把截止时间摊成绝对时刻。
//
// 日期精度的截止是「那一天结束时」，即次日零点——与 plan 包的口径一致：
// 日期精度下「11 月 28 日到期」在 28 日当天都还没逾期，29 日零点才算。
// 若按当天零点算，用户会在 28 日一早就收到「已逾期」，而实际上还有一整天。
func dueInstant(date, at, tz string) (time.Time, bool) {
	if at != "" {
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	if date == "" {
		return time.Time{}, false
	}
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, false
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return time.Time{}, false
	}
	return d.AddDate(0, 0, 1), true
}

// passedLocalClock 判断「现在」是否已过任务本地时区的催办时刻。
//
// 时区无法识别时**返回 true**（照催），而不是静默回退到 UTC：
//
// 回退到 UTC 会让「每天 09:00 催」在北京时区变成 17:00 才催，偏移
// 八小时，用户完全无法理解。而在无法判断时选择「催」而不是「不催」，
// 是因为催多了用户能看见也能关掉，催漏了（因为一个时区字符串写错
// 就永远收不到）用户只会以为功能坏了。
func passedLocalClock(now time.Time, tz, local string) bool {
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return true
	}
	if local == "" {
		local = "09:00"
	}
	hh, mm, err := parseClockValue(local)
	if err != nil {
		return true
	}
	n := now.In(loc)
	return n.Hour() > hh || (n.Hour() == hh && n.Minute() >= mm)
}

// parseClockValue 解析 HH:MM。
func parseClockValue(s string) (int, int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, 0, err
	}
	return t.Hour(), t.Minute(), nil
}

// ---- 催办作业与去重 ----

// nudgeStore 把催办登记成作业，并负责按本地日期去重。
//
// 作业与去重放在同一个类型里，是因为它们是同一件事的两面：
// 作业行的 dedupe_key 里就带着本地日期，去重查询直接查它。
// 拆成两个类型会让「去重键怎么拼」在两处各写一遍，一旦不一致
// 就会出现「作业建了但去重查不到」，表现为每天催好几次。
type nudgeStore struct {
	pools dbPools
	// now 可替换，供测试注入固定时刻。
	now func() time.Time
}

// nudgeKeyPrefix 是催办作业去重键的固定前缀。
//
// 与普通提醒的键（以规则编号开头）区分开：普通提醒的键第一段是
// reminder_id（一个 UUID），催办的第一段是字面量 "nudge"，
// 两者永远不会撞。
const nudgeKeyPrefix = "nudge"

// dedupeKey 拼催办的去重键：nudge \x1f 任务 \x1f 本地日期 \x1f 渠道。
func nudgeDedupeKey(taskID, localDate, channel string) string {
	return strings.Join([]string{nudgeKeyPrefix, taskID, localDate, channel}, "\x1f")
}

// CreateNudgeJob 在作业表里插一条催办作业。
//
// reminder_id 写 NULL：催办没有对应的提醒规则。0005 已把这一列改为
// 可空，正是因为「插一个空串」在实际数据库上会违反外键约束
// （外键是开着的，空串指向一条不存在的 reminders 记录）。
func (s *nudgeStore) CreateNudgeJob(cand dispatch.NudgeCandidate,
	channel, payload string) (string, error) {
	now := s.clock()
	ts := now.UTC().Format(time.RFC3339)
	id := idgen.New()
	key := nudgeDedupeKey(cand.TaskID, localDateIn(now, cand.TimeZone), channel)

	_, err := s.pools.Write().Exec(`INSERT OR IGNORE INTO reminder_jobs
		(id, reminder_id, resource_type, resource_id, occurrence_key,
		 fire_at, next_attempt_at, channel, dedupe_key, rule_version,
		 state, attempts, payload, updated_at)
		VALUES (?, NULL, 'task', ?, NULL, ?, ?, ?, ?, 0, 'pending', 0, ?, ?)`,
		id, cand.TaskID, ts, ts, channel, key, payload, ts)
	if err != nil {
		return "", fmt.Errorf("创建催办作业: %w", err)
	}
	return id, nil
}

// AlreadyNudged 查这条任务今天是否已催过。
//
// 查作业表而不是新建一张表：去重键里已经含了本地日期，
// 按前缀查一次就够，多一张表要多一处清理逻辑。
func (s *nudgeStore) AlreadyNudged(taskID, localDate string) (bool, error) {
	pattern := strings.Join([]string{nudgeKeyPrefix, taskID, localDate, ""}, "\x1f") + "%"
	var one int
	err := s.pools.Read().QueryRow(`SELECT 1 FROM reminder_jobs
		WHERE dedupe_key LIKE ? LIMIT 1`, pattern).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查询催办记录: %w", err)
	}
	return true, nil
}

// RecordNudge 不需要额外动作。
//
// 作业行本身就是记录：CreateNudgeJob 插进去的那一行，其 dedupe_key
// 已带本地日期，AlreadyNudged 直接查它。留空实现而不是删掉这个方法，
// 是为了让 dispatch 包的接口语义保持完整。
func (s *nudgeStore) RecordNudge(taskID, localDate, jobID string) error { return nil }

func (s *nudgeStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// localDateIn 按指定时区算本地日期。
//
// 时区无法识别时**返回空串**而不是回退到 UTC：空串会让去重查询
// 查不到「已催过」的记录，从而每轮都催一次——现象很明确（一天收
// 十几次催办），比回退到 UTC 造成的「偶尔漏一天」更容易被发现。
// 静默回退的坏处在于它的错误形态是「看起来正常但日期差一天」。
func localDateIn(now time.Time, tz string) string {
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return ""
	}
	return now.In(loc).Format("2006-01-02")
}

// ---- 接线 ----

// StartBackgroundLoops 启动全部后台循环。
//
// 顺序有意为之：先物化重复实例（新任务要先存在），再投递提醒。
// 反过来会有一分钟窗口，期间「刚物化出来的任务」的提醒还没作业。
func (s *Server) StartBackgroundLoops(ctx context.Context) {
	// 清理上次进程被杀时留下的恢复隔离目录。必须在这里、循环启动之前
	// 做：正在进行的恢复也有同名前缀的目录，而此刻还没有任何恢复在跑。
	s.cleanupStaleRestoreDirs()

	s.StartRecurrenceLoop(ctx)

	// 定时备份循环不受通知渠道影响，所以放在 notify 判空之前——
	// 上一版把它漏在更外面，压根没有调用点，于是「定时备份」这个功能
	// 在界面上能配置、在数据库里有记录格式，但永远不会自己跑一次。
	// 这类「配了没生效」的缺陷不会有任何报错，只能靠验收里真的等出
	// 一份定时包来发现。
	s.StartBackupLoop(ctx)

	if s.notify == nil {
		s.log.Warn("通知渠道未初始化，提醒与催办不启动")
		return
	}

	d := dispatch.New(dispatch.Options{
		Jobs:      s.reminders,
		Rules:     &reminderRuleLoader{store: s.reminders},
		Resources: &reminderResourceLoader{tasks: s.tasks, events: s.events},
		Registry:  s.notify.Registry,
		Log:       s.log,
		PublicURL: s.cfg.PublicURL,
	})
	go d.Run(ctx, 30*time.Second)

	nudgeStore := &nudgeStore{pools: s.pools}
	nudge := dispatch.NewNudge(
		&nudgeSource{pools: s.pools, channels: s.channelsForProject},
		nudgeStore, nudgeStore,
		s.notify.Registry,
		s.cfg.TimeZone,
	)
	go nudge.Run(ctx, 5*time.Minute)
}

// channelsForProject 返回项目上配置的催办渠道。
//
// V1 的催办渠道跟着项目的独立设置走；没配就返回空，
// 由催办逻辑回退到站内通知（不「不发」）。
func (s *Server) channelsForProject(projectID string) []string {
	if projectID == "" {
		return nil
	}
	var raw string
	err := s.pools.Read().QueryRow(
		`SELECT IFNULL(nudge_channels,'') FROM projects WHERE id = ?`, projectID).
		Scan(&raw)
	if err != nil || raw == "" {
		return nil
	}
	out := []string{}
	for _, p := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' '
	}) {
		if reminder.ValidChannel(p) {
			out = append(out, p)
		}
	}
	return out
}

// notifierStatuses 供 HTTP 层报告渠道可用状态。
func (s *Server) notifierStatuses() []notifyChannelStatus {
	if s.notify == nil {
		return []notifyChannelStatus{}
	}
	out := []notifyChannelStatus{}
	for _, st := range s.notify.Registry.Statuses() {
		out = append(out, notifyChannelStatus{
			Channel: string(st.Channel), Configured: st.Configured,
			Reason: st.Reason, Detail: st.Detail,
		})
	}
	return out
}

// notifyChannelStatus 是渠道状态的传输形态。
//
// 单独定义而不是直接用 notify.ChannelStatus：后者带 json tag，
// 直接暴露会让「渠道标识是 notify 包的私有约定」这件事漏到 HTTP
// 契约上，之后改包内部结构就会变成破坏性变更。
type notifyChannelStatus struct {
	Channel    string `json:"channel"`
	Configured bool   `json:"configured"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
}
