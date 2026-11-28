// Package reminder 实现提醒规则的校验、触发时刻推算与作业生成。
//
// 与既有领域包的分工：
//
//   - 本包只回答「什么时候该响」，不回答「怎么发出去」。发是 notify 包的
//     事，调度是 server 里那个循环的事。这样拆的理由是三者变化频率差很多：
//     规则随需求变，渠道随外部服务变，调度策略基本不动。
//   - 本包不引用 task / event 包。提醒的宿主是一个「有排期的资源」，
//     把它的排期摊平成 Resource 结构传进来即可，避免出现
//     reminder ↔ task ↔ event 的三角依赖。
//
// 时间口径（与 plan 包一致，不重新发明）：
//
//   - 日期精度的排期没有钟点。「11 月 27 日到期」当天几点提醒？由用户
//     指定的本地墙钟时刻决定（at_local，默认 09:00）。它必须存 HH:MM
//     而不是时间戳——夏令时切换日存时间戳会漂成 08:00 或 10:00。
//   - 分钟精度的排期有钟点，提前量直接按实际时长减。
//   - 所有推算都按资源自己的时区做，不跟随请求方的偏好。
package reminder

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
)

// ResourceType 是提醒挂载的资源类型。
type ResourceType string

const (
	ResourceTask  ResourceType = "task"
	ResourceEvent ResourceType = "event"
)

// Valid 判断资源类型是否受支持。
func (t ResourceType) Valid() bool {
	return t == ResourceTask || t == ResourceEvent
}

// TriggerKind 是提醒的触发方式。
type TriggerKind string

const (
	// TriggerBeforeStart 在计划开始前若干分钟。
	TriggerBeforeStart TriggerKind = "before_start"
	// TriggerBeforeEnd 在截止前若干分钟。日期精度时指「截止那一格的
	// 本地提醒时刻」之前若干分钟。
	TriggerBeforeEnd TriggerKind = "before_end"
	// TriggerAtTime 在一个固定的绝对时刻。用于「11 月 28 日 14:00 提醒我」
	// 这种与排期无关的一次性提醒。
	TriggerAtTime TriggerKind = "at_time"
)

// Valid 判断触发方式是否受支持。
func (k TriggerKind) Valid() bool {
	return k == TriggerBeforeStart || k == TriggerBeforeEnd || k == TriggerAtTime
}

// String 让触发方式能被日志和错误信息原样打印。
func (k TriggerKind) String() string { return string(k) }

// DefaultLocalTime 是日期精度排期的缺省提醒时刻。
//
// 选 09:00 而不是 00:00：零点提醒等于「前一天晚上就该看到」，
// 而大部分人打开待办的时间是上班之后。
const DefaultLocalTime = "09:00"

// Resource 是一条提醒所依托的资源的排期信息。
//
// 它是 task.Task 与 event.Event 的公共投影。刻意不传整个实体：
// 提醒只需要知道「什么时候开始、什么时候截止、在哪个时区」，
// 多给它那些字段只会让这个包有机会悄悄依赖上别的领域的内部结构。
type Resource struct {
	Type ResourceType
	ID   string
	// Title 用于通知内容。为空时调用方应给一个兜底标题。
	Title string
	// ProjectID 只对任务有意义，日程为空。
	ProjectID string

	// 下面四组字段描述排期。HasStart / HasEnd 为 false 表示那一端没排。
	//
	// 不能用零值判断：日期精度时 StartDate 非空但 StartAt 为空，
	// 而「没排期」是两者都空。混在一起判会把「11 月 27 日」当成
	// 「没排期」而静默跳过提醒。
	HasStart  bool
	StartDate string // 日期精度：YYYY-MM-DD
	StartAt   string // 分钟精度：RFC 3339
	StartTZ   string

	HasEnd  bool
	EndDate string
	EndAt   string
	EndTZ   string

	// OccurrenceKey 是重复系列的这一次发生的标识，非重复资源为空。
	// 它进入作业的去重键，否则「每周三 09:00」只有第一周会响。
	OccurrenceKey string
	// SeriesID 只用于把作业归到同一条系列上，便于批量失效。
	SeriesID string
}

// Rule 是一条提醒规则。
type Rule struct {
	ID           string       `json:"id"`
	ResourceType ResourceType `json:"resourceType"`
	ResourceID   string       `json:"resourceId"`
	ProjectID    string       `json:"projectId,omitempty"`
	TriggerKind  TriggerKind  `json:"triggerKind"`
	// OffsetMinutes 是提前量，仅 before_start / before_end 使用。
	OffsetMinutes *int `json:"offsetMinutes,omitempty"`
	// AtLocal 有两种含义，由 TriggerKind 决定：
	//   at_time      → 提醒的绝对时刻（RFC 3339）
	//   before_*     → 日期精度排期下的本地提醒时刻（HH:MM）
	//
	// 一个字段两种含义看着不干净，但拆成两列会让「日期精度下提前 30 分钟
	// 从 09:00 起算」这件事变成三列的联动，而它们从来不会同时有意义。
	AtLocal string `json:"atLocal,omitempty"`
	// Channels 是渠道标识列表。站内通知固定为 "inapp"。
	Channels []string `json:"channels"`
	Enabled  bool     `json:"enabled"`
	// SnoozedUntil 是「临时忽略到某个时刻」，非空且在未来时不生成作业。
	SnoozedUntil *string `json:"snoozedUntil,omitempty"`
	Version      int     `json:"version"`
	CreatedAt    string  `json:"createdAt"`
	UpdatedAt    string  `json:"updatedAt"`
}

// Input 是新建与修改规则的入参。
type Input struct {
	ResourceType  ResourceType
	ResourceID    string
	ProjectID     string
	TriggerKind   TriggerKind
	OffsetMinutes *int
	AtLocal       string
	Channels      []string
	Enabled       *bool
}

// ChannelInApp 是站内通知的渠道标识。
//
// 它不是一个 notification_channels 表里的记录：站内通知不需要任何
// 外部配置，把它做成可删除的渠道会让用户误以为关掉它就「不提醒了」。
const ChannelInApp = "inapp"

// normalize 校验并规范化入参。Create 与 Update 都走这里，
// 保证「什么算合法提醒」只有一处定义。
func normalize(in Input) (Input, error) {
	if !in.ResourceType.Valid() {
		return in, apierr.New(apierr.ReminderInvalidTarget, "提醒只能挂在任务或日程上").
			WithFields(map[string]string{"resourceType": "应为 task 或 event"})
	}
	if strings.TrimSpace(in.ResourceID) == "" {
		return in, apierr.New(apierr.ReminderInvalidTarget, "必须提供 resourceId").
			WithFields(map[string]string{"resourceId": "必填"})
	}
	if !in.TriggerKind.Valid() {
		return in, apierr.New(apierr.ReminderInvalidTarget,
			"triggerKind 应为 before_start、before_end 或 at_time").
			WithFields(map[string]string{"triggerKind": "取值不在允许范围内"})
	}

	switch in.TriggerKind {
	case TriggerBeforeStart, TriggerBeforeEnd:
		if in.OffsetMinutes == nil {
			return in, apierr.New(apierr.InvalidArgument,
				"提前提醒必须提供 offsetMinutes").
				WithFields(map[string]string{"offsetMinutes": "必填"})
		}
		// 上限一年：负数是「延后提醒」，在语义上说不通；
		// 超过一年的提前量必然是把单位填错了（填了秒或天）。
		if *in.OffsetMinutes < 0 || *in.OffsetMinutes > 366*24*60 {
			return in, apierr.New(apierr.InvalidArgument,
				"offsetMinutes 应在 0 到 527040（一年）之间").
				WithFields(map[string]string{"offsetMinutes": "超出合理范围"})
		}
		// 日期精度排期没有钟点，必须有一个本地提醒时刻兜底。
		at := strings.TrimSpace(in.AtLocal)
		if at == "" {
			at = DefaultLocalTime
		}
		if _, _, err := parseClock(at); err != nil {
			return in, apierr.New(apierr.InvalidArgument,
				"atLocal 应为 HH:MM 形式的本地时刻").
				WithFields(map[string]string{"atLocal": err.Error()})
		}
		in.AtLocal = at

	case TriggerAtTime:
		raw := strings.TrimSpace(in.AtLocal)
		if raw == "" {
			return in, apierr.New(apierr.InvalidArgument,
				"at_time 提醒必须提供 atLocal 作为绝对时刻").
				WithFields(map[string]string{"atLocal": "必填，RFC 3339"})
		}
		if _, err := time.Parse(time.RFC3339, raw); err != nil {
			return in, apierr.New(apierr.InvalidArgument,
				"at_time 的 atLocal 应为 RFC 3339 时间戳: "+raw).
				WithFields(map[string]string{"atLocal": "格式应为 2026-11-28T06:00:00Z"})
		}
		in.AtLocal = raw
		// at_time 与排期无关，提前量没有意义。静默清掉而不是报错：
		// 前端从「提前」切到「指定时刻」时常常还留着旧值。
		in.OffsetMinutes = nil
	}

	channels, err := normalizeChannels(in.Channels)
	if err != nil {
		return in, err
	}
	in.Channels = channels
	return in, nil
}

// normalizeChannels 去重、去空、保序。
//
// 保序而不是排序：用户勾选渠道的顺序就是他心里的优先级，
// 站内通知应当先到，排序会把这个信息丢掉。
func normalizeChannels(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			continue
		}
		if !ValidChannel(c) {
			return nil, apierr.New(apierr.ReminderInvalidTarget,
				"不支持的渠道: "+c).
				WithFields(map[string]string{"channels": "渠道标识不在允许范围内"})
		}
		seen[c] = true
		out = append(out, c)
	}
	if len(out) == 0 {
		// 空渠道的提醒等于不提醒。允许它在库里存在只会让用户
		// 「设了提醒但从来没响」并且查不出原因。
		return nil, apierr.New(apierr.ReminderInvalidTarget,
			"至少选择一个渠道").
			WithFields(map[string]string{"channels": "至少一项"})
	}
	return out, nil
}

// ValidChannel 判断渠道标识是否在允许范围内。
//
// 与 notify 包的注册表保持一致，但不 import 它：这个校验会被 HTTP 层
// 在创建规则时调用，而 notify 包要 import 网络库与加密库，
// 没必要让一条纯校验路径背上那些依赖。
func ValidChannel(c string) bool {
	switch c {
	case ChannelInApp, "webpush", "email", "dingtalk", "feishu", "webhook":
		return true
	}
	return false
}

// parseClock 解析 HH:MM。
func parseClock(s string) (hour, minute int, err error) {
	t, e := time.Parse("15:04", s)
	if e != nil {
		return 0, 0, errors.New("应为 HH:MM，例如 09:00")
	}
	return t.Hour(), t.Minute(), nil
}

// ---- 触发时刻推算 ----

// FireTime 是推算出来的一个触发时刻。
type FireTime struct {
	// At 是绝对时刻（UTC）。
	At time.Time
	// Reason 为空表示正常；非空时说明这次提醒被跳过，内容是原因。
	// 它不是错误：某一端没排期是正常状态，不该让整批作业生成失败。
	Reason string
}

// Compute 按规则算出这条提醒的触发时刻。
//
// 返回 ok=false 表示这次没有触发时刻（例如任务没排期、或 at_time 已过期）。
// 返回 ok=true 但 Reason 非空表示「算出来了但该跳过」，两种情况调用方
// 都要区分对待：前者是「没什么可做」，后者是「有规则但无法执行」，
// 界面上应当显示后者让用户知道提醒不会响。
func (r Rule) Compute(res Resource) (fire FireTime, ok bool) {
	switch r.TriggerKind {
	case TriggerAtTime:
		at, err := time.Parse(time.RFC3339, r.AtLocal)
		if err != nil {
			return FireTime{Reason: "提醒时刻格式无效"}, true
		}
		return FireTime{At: at.UTC()}, true

	case TriggerBeforeStart:
		return r.relativeTo(res, true)
	case TriggerBeforeEnd:
		return r.relativeTo(res, false)
	}
	return FireTime{}, false
}

// relativeTo 按开始端或截止端算出触发时刻。
func (r Rule) relativeTo(res Resource, useStart bool) (fire FireTime, ok bool) {
	offset := 0
	if r.OffsetMinutes != nil {
		offset = *r.OffsetMinutes
	}

	var base time.Time
	var err error

	if useStart {
		if !res.HasStart {
			return FireTime{Reason: "任务尚未设置计划开始时间，无法按开始时间提醒"}, true
		}
		base, err = anchorOf(res.StartDate, res.StartAt, res.StartTZ, r.AtLocal)
	} else {
		if !res.HasEnd {
			return FireTime{Reason: "任务尚未设置计划完成时间，无法按截止时间提醒"}, true
		}
		base, err = anchorOf(res.EndDate, res.EndAt, res.EndTZ, r.AtLocal)
	}
	if err != nil {
		return FireTime{Reason: "排期时间无法解析: " + err.Error()}, true
	}

	return FireTime{At: base.Add(-time.Duration(offset) * time.Minute).UTC()}, true
}

// anchorOf 把「日期精度或分钟精度的一端」摊成一个绝对时刻。
//
// 日期精度时的口径：取那一天的本地 atLocal 时刻。
// 为什么不是当日零点或次日零点：
//   - 当日零点：提醒会在半夜响。
//   - 次日零点（即截止点）：那是「逾期的那一刻」，此时提醒已经晚了，
//     用户看到时任务已经变红。
//
// 而 atLocal 是用户自己填的「我希望什么时候被提醒」，两者都对不上，
// 只有它是对的。提前量在此基础上再减。
func anchorOf(date, at, tz, atLocal string) (time.Time, error) {
	if strings.TrimSpace(at) != "" {
		return time.Parse(time.RFC3339, at)
	}
	if strings.TrimSpace(date) == "" {
		return time.Time{}, errors.New("日期与时刻都为空")
	}
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, fmt.Errorf("无法识别的时区 %s", tz)
	}
	day, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("日期格式应为 YYYY-MM-DD: %s", date)
	}
	h, m, err := parseClock(atLocal)
	if err != nil {
		return time.Time{}, err
	}
	// 用 time.Date 而不是 day.Add(h小时+m分钟)：后者在夏令时切换日会
	// 落到不存在的本地时刻或重复时刻上，而 time.Date 会按当地规则规范化。
	return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, loc), nil
}
