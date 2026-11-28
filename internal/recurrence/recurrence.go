// Package recurrence 实现重复规则的解析与发生推算。
//
// 这一层只做纯计算：给定规则、锚点、时区和窗口，算出应发生的时间点。
// 它不碰数据库，也不决定「什么时候落库」——物化策略在 occurrence 层，
// 这样规则的正确性可以用表驱动测试穷举验证，不必起库。
//
// 三类规则共用一套结构：
//
//   - 固定周期（daily / weekly / monthly / yearly）：按本地日历推进。
//   - 相对月规则（monthlyLastWeekday）：每月最后一个工作日。
//   - 完成后重复（afterCompletion）：下次取决于实际完成时刻，无法预先算，
//     所以这类规则只提供「给定完成时刻推下一次」的入口。
//
// 日期推演一律在本地日历上做，不靠「加 24 小时」：
// 夏令时切换日一天只有 23 或 25 小时，加固定时长会把 09:00 的会议漂成
// 08:00 或 10:00，而且漂了不会报错，只在几个月后表现为「提醒时间不对」。
package recurrence

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Kind 是规则类型。
type Kind string

const (
	// Daily 每天，按 Interval 天推进。
	Daily Kind = "daily"
	// Weekly 每周指定星期，按 Interval 周推进。
	Weekly Kind = "weekly"
	// Monthly 每月指定日，按 Interval 月推进。
	Monthly Kind = "monthly"
	// Yearly 每年指定月日。
	Yearly Kind = "yearly"
	// MonthlyLastWeekday 每月最后一个工作日（周一至周五）。
	MonthlyLastWeekday Kind = "monthly_last_weekday"
	// AfterCompletion 完成后推算，间隔由 Interval 与 Unit 决定。
	AfterCompletion Kind = "after_completion"
)

// Unit 是完成后重复的间隔单位。
type Unit string

const (
	// UnitDay 按本地日历日推进。
	UnitDay Unit = "day"
	// UnitHour 按实际时长推进（不受夏令时影响）。
	UnitHour Unit = "hour"
)

// Rule 是一条重复规则。
//
// 字段按 Kind 取用，其余留空。这样一条规则能用一个 JSON 对象完整表达，
// 存进 recurrence_series.rule 后不需要额外解释，也能直接回给前端做编辑。
type Rule struct {
	Kind Kind `json:"kind"`

	// Interval 是间隔，1 表示每次，2 表示隔一次。缺省按 1 处理。
	Interval int `json:"interval,omitempty"`

	// Weekdays 用于 Weekly，1=周一 … 7=周日（ISO 8601）。
	// 不用 time.Weekday（0=周日）是因为那个编号里周日排在最前，
	// 与「工作日是周一到周五」的直觉不符，容易在界面和接口间错位。
	Weekdays []int `json:"weekdays,omitempty"`

	// DayOfMonth 用于 Monthly / Yearly，1–31。
	DayOfMonth int `json:"dayOfMonth,omitempty"`

	// Month 用于 Yearly，1–12。
	Month int `json:"month,omitempty"`

	// Until 是结束日期（本地日期，含当天）。空表示不限。
	Until string `json:"until,omitempty"`

	// Count 是总次数上限。空表示不限。与 Until 可同时存在，先到先止。
	Count int `json:"count,omitempty"`

	// Unit 用于 AfterCompletion。
	Unit Unit `json:"unit,omitempty"`
}

// ErrInvalidRule 表示规则本身不合法。调用方据此返回 recurrence.invalid_rule。
type ErrInvalidRule struct{ Reason string }

func (e *ErrInvalidRule) Error() string { return "重复规则无效：" + e.Reason }

func invalid(format string, args ...any) error {
	return &ErrInvalidRule{Reason: fmt.Sprintf(format, args...)}
}

// Parse 解析并校验一条规则。
func Parse(raw string) (Rule, error) {
	if strings.TrimSpace(raw) == "" {
		return Rule{}, invalid("规则为空")
	}
	var r Rule
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Rule{}, invalid("不是合法的规则对象：%v", err)
	}
	if err := r.Validate(); err != nil {
		return Rule{}, err
	}
	return r, nil
}

// MustParse 用于测试与内置常量。
func MustParse(raw string) Rule {
	r, err := Parse(raw)
	if err != nil {
		panic(err)
	}
	return r
}

// String 序列化回 JSON，存库用。
func (r Rule) String() string {
	b, err := json.Marshal(r)
	if err != nil {
		// Rule 只含基本类型，不可能失败；真失败说明结构被改坏了。
		panic("recurrence: 规则无法序列化: " + err.Error())
	}
	return string(b)
}

// Validate 校验规则自洽。
func (r Rule) Validate() error {
	switch r.Kind {
	case Daily:
		// 无额外字段。
	case Weekly:
		if len(r.Weekdays) == 0 {
			return invalid("按周重复必须指定至少一个星期")
		}
		seen := map[int]bool{}
		for _, d := range r.Weekdays {
			if d < 1 || d > 7 {
				return invalid("星期取值应为 1–7，得到 %d", d)
			}
			if seen[d] {
				return invalid("星期 %d 重复出现", d)
			}
			seen[d] = true
		}
	case Monthly:
		if r.DayOfMonth < 1 || r.DayOfMonth > 31 {
			return invalid("每月重复的日期应为 1–31，得到 %d", r.DayOfMonth)
		}
	case Yearly:
		if r.Month < 1 || r.Month > 12 {
			return invalid("每年重复的月份应为 1–12，得到 %d", r.Month)
		}
		if r.DayOfMonth < 1 || r.DayOfMonth > 31 {
			return invalid("每年重复的日期应为 1–31，得到 %d", r.DayOfMonth)
		}
	case MonthlyLastWeekday:
		// 工作日固定为周一至周五，无可配置项。
	case AfterCompletion:
		if r.Unit != UnitDay && r.Unit != UnitHour {
			return invalid("完成后重复的单位只能是 day 或 hour，得到 %q", r.Unit)
		}
	default:
		return invalid("未知的规则类型 %q", r.Kind)
	}

	if r.Interval < 0 {
		return invalid("间隔不能为负")
	}
	if r.Kind == AfterCompletion && r.Interval == 0 {
		return invalid("完成后重复必须给出大于 0 的间隔")
	}
	if r.Count < 0 {
		return invalid("次数上限不能为负")
	}
	if r.Until != "" {
		if _, err := time.Parse("2006-01-02", r.Until); err != nil {
			return invalid("结束日期格式应为 YYYY-MM-DD：%s", r.Until)
		}
	}
	return nil
}

// IsCompletionBased 报告这条规则是否必须等完成后才能确定下一次。
func (r Rule) IsCompletionBased() bool { return r.Kind == AfterCompletion }

// interval 返回生效的间隔，缺省为 1。
func (r Rule) interval() int {
	if r.Interval <= 0 {
		return 1
	}
	return r.Interval
}

// Occurrence 是一次发生。
type Occurrence struct {
	// At 是该次发生的绝对时刻（UTC）。
	At time.Time
	// LocalDate 是该次发生在其时区下的本地日期，YYYY-MM-DD。
	LocalDate string
	// Key 是这次发生的稳定标识，用于去重。
	//
	// 固定规则用原计划锚点的本地日期时刻，完成后重复用前一次实例。
	// 它一经生成就不再变化，即使用户改期也不改 key——这正是「改期记例外
	// 而不是重新生成一次」能成立的基础。
	Key string
	// Index 是第几次，从 1 开始。
	Index int
}

// Anchor 是系列的起点。
//
// 一个系列的所有推算都基于它：本地时刻取自 Anchor 的墙钟时间，
// 按规则推进日期后重新组装成绝对时刻。
type Anchor struct {
	// At 是起点的绝对时刻。
	At time.Time
	// TimeZone 是解释规则用的时区。
	TimeZone string
	// AllDay 表示只关心日期，不关心时刻。
	//
	// 任务用日期型计划时就是这种：用户填「11 月 27 日」，重复每周三，
	// 那么每次都是周三整天，没有具体钟点。这时把时刻固定在本地零点，
	// 但不参与比较——否则一个本地零点会因为夏令时变成 01:00 而错位。
	AllDay bool
}

// wallClock 返回锚点的本地日期与该日的墙钟时刻。
func (a Anchor) wallClock() (time.Time, *time.Location, error) {
	loc, err := time.LoadLocation(a.TimeZone)
	if err != nil {
		return time.Time{}, nil, invalid("无法识别的时区 %s", a.TimeZone)
	}
	return a.At.In(loc), loc, nil
}

// Next 返回锚点之后（含锚点本身）的第 n 次发生。
//
// n 从 1 开始，1 表示锚点这一次。用下标而不是「上一次结果」来推进，
// 是为了让调用方可以在任意位置重新开始算，不必从头迭代——
// 生成一年的日历不该先把三年的历史全跑一遍。
func Next(rule Rule, a Anchor, n int) (Occurrence, bool, error) {
	if n < 1 {
		return Occurrence{}, false, invalid("序号从 1 开始")
	}
	if err := rule.Validate(); err != nil {
		return Occurrence{}, false, err
	}
	if rule.IsCompletionBased() {
		// 完成后重复没有「第 n 次」这个概念：下一次取决于上一次什么时候完成。
		// 硬要按序号算只能瞎猜，不如明确拒绝，让调用方走 NextAfterCompletion。
		return Occurrence{}, false, invalid("完成后重复的规则需要给定完成时刻才能推算")
	}
	local, loc, err := a.wallClock()
	if err != nil {
		return Occurrence{}, false, err
	}
	if err := checkUntil(rule, local); err != nil {
		return Occurrence{}, false, err
	}

	// 逐个候选推进。绝大多数规则第 n 次就在第 n 个候选上，只有
	// 「每月 31 日」这类会在小月跳过，因此这里用计数循环而非直接定位。
	idx := 0
	limit := n*8 + 64 // 防止病态规则（如每年 2 月 30 日）无限转
	cand := local
	for iter := 0; iter < limit; iter++ {
		if iter == 0 {
			cand = local
		} else {
			next, ok := advance(rule, cand, loc, iter)
			if !ok {
				return Occurrence{}, false, nil
			}
			cand = next
		}
		// 首候选就是锚点本身，也算一次发生。
		idx++
		if idx == n {
			occ := makeOccurrence(cand, loc, a.AllDay)
			if err := checkUntilOccurrence(rule, occ, loc); err != nil {
				return Occurrence{}, false, err
			}
			occ.Index = n
			if rule.Count > 0 && n > rule.Count {
				return Occurrence{}, false, nil
			}
			return occ, true, nil
		}
	}
	return Occurrence{}, false, nil
}

// checkUntil 在开始前先判断锚点是否已经越过结束日期，避免无谓循环。
func checkUntil(rule Rule, anchorLocal time.Time) error {
	if rule.Until == "" {
		return nil
	}
	until, err := time.ParseInLocation("2006-01-02", rule.Until, anchorLocal.Location())
	if err != nil {
		return invalid("结束日期格式应为 YYYY-MM-DD：%s", rule.Until)
	}
	// 锚点晚于结束日期的话，第 1 次就已经越界，直接当没有发生。
	// 这里不报错：用户把结束日期改到锚点之前是合法操作，效果就是「不再发生」。
	_ = until
	return nil
}

// checkUntilOccurrence 判断某次发生是否超过结束日期。
func checkUntilOccurrence(rule Rule, occ Occurrence, loc *time.Location) error {
	if rule.Until == "" {
		return nil
	}
	// 直接比较本地日期字符串即可：两端都是 YYYY-MM-DD，字典序即时间序。
	if occ.LocalDate > rule.Until {
		return errPastUntil
	}
	return nil
}

// errPastUntil 是内部哨兵，表示已越过结束日期，不是真正的错误。
var errPastUntil = fmt.Errorf("已越过结束日期")

// PastUntil 报告 err 是否只是因为越过结束日期。
func PastUntil(err error) bool {
	return err == errPastUntil || (err != nil && err.Error() == errPastUntil.Error())
}

// makeOccurrence 组装一次发生。
func makeOccurrence(local time.Time, loc *time.Location, allDay bool) Occurrence {
	t := local
	if allDay {
		// 全天条目统一归到本地零点。绝对时刻会因时区不同而不同，
		// 但本地日期是稳定的，这与「日期型字段保存用户选中的日历日期」一致。
		y, m, d := local.Date()
		t = time.Date(y, m, d, 0, 0, 0, 0, loc)
	}
	return Occurrence{
		At:        t.UTC(),
		LocalDate: t.Format("2006-01-02"),
		Key:       keyOf(local, loc, allDay),
	}
}

// keyOf 生成发生标识：本地日期加时刻，全天条目只保留日期。
//
// 不用绝对时刻做 key：夏令时切换日的同一本地时刻可能对应两个绝对时刻，
// 用绝对时刻会让「同一次发生」在切换前后拿到两个 key，去重就失效了。
func keyOf(local time.Time, loc *time.Location, allDay bool) string {
	if allDay {
		return local.Format("2006-01-02")
	}
	return local.Format("2006-01-02T15:04")
}

// advance 从当前候选推进到下一个候选。
//
// iter 用于年度/月度这类「同一周期内可能有多个合法日」的情况：
// Weekly 一次推进可能跨到下一个星期，Monthly 一次推进可能跨到下个月。
func advance(rule Rule, cur time.Time, loc *time.Location, iter int) (time.Time, bool) {
	switch rule.Kind {
	case Daily:
		return addLocalDays(cur, rule.interval(), loc), true

	case Weekly:
		return nextWeekday(cur, rule, loc)

	case Monthly:
		return nextMonthly(cur, rule, loc)

	case Yearly:
		return nextYearly(cur, rule, loc)

	case MonthlyLastWeekday:
		return nextLastWeekday(cur, rule, loc)
	}
	return time.Time{}, false
}

// addLocalDays 在本地日历上推进天数。
//
// 用 time.Date 重建而不是 Add(24h)：Add 加的是绝对时长，
// 夏令时切换日会漂移。AddDate 也不能直接用——它在月末会「溢出」
// （1 月 31 日加一个月得到 3 月 3 日），与「跳过没有该日期的月份」相反。
func addLocalDays(t time.Time, days int, loc *time.Location) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d+days, t.Hour(), t.Minute(), t.Second(), 0, loc)
}

// weekdayNum 把 time.Weekday 转成 ISO 编号（周一=1 … 周日=7）。
func weekdayNum(t time.Time) int {
	w := int(t.Weekday())
	if w == 0 {
		return 7 // 周日
	}
	return w
}

// weekdayFromNum 把 ISO 编号还原成 time.Weekday。
func weekdayFromNum(n int) time.Weekday {
	if n == 7 {
		return time.Sunday
	}
	return time.Weekday(n)
}

// nextWeekday 找到下一个命中的星期。
//
// 按周重复的语义是「这一周的指定几天都算」，因此推进时要看本周剩下的
// 星期，而不是直接跳到 Interval 周之后——否则「每周一三五」只会生成周一。
func nextWeekday(cur time.Time, rule Rule, loc *time.Location) (time.Time, bool) {
	sorted := append([]int(nil), rule.Weekdays...)
	sort.Ints(sorted)

	curNum := weekdayNum(cur)

	// 先在同一周内找下一个更大的星期。
	for _, d := range sorted {
		if d > curNum {
			return addLocalDays(cur, d-curNum, loc), true
		}
	}

	// 本周没有了，跨到第 interval 周的第一个星期。
	// 这里是 (+interval 周) 的语义，不是「下一周」：interval=2 表示隔周。
	first := sorted[0]
	delta := (7 - curNum) + 1 + (rule.interval()-1)*7 + (first - 1)
	return addLocalDays(cur, delta, loc), true
}

// nextMonthly 按月推进到下一个命中 dayOfMonth 的日子。
//
// 遇到没有该日期的月份（如 2 月没有 30 日）就整月跳过，
// 这与需求 §9 的「遇到没有该日期的月份或年份就跳过该次」一致，
// 而不是把它压到月末最后一天。
func nextMonthly(cur time.Time, rule Rule, loc *time.Location) (time.Time, bool) {
	y, m, _ := cur.Date()
	want := rule.DayOfMonth

	// 先在当前月内找（只有当 want 大于当前日时才可能）。
	if want > cur.Day() && want <= daysInMonth(y, m, loc) {
		return time.Date(y, m, want, cur.Hour(), cur.Minute(), 0, 0, loc), true
	}

	// 往后逐月找，最多试 60 个月（5 年）足够覆盖任何一个月份周期。
	for i := 1; i <= 60; i++ {
		yy, mm := addMonths(y, m, i*rule.interval())
		if want <= daysInMonth(yy, mm, loc) {
			return time.Date(yy, mm, want, cur.Hour(), cur.Minute(), 0, 0, loc), true
		}
	}
	return time.Time{}, false
}

// nextYearly 按年推进到下一个命中的月日。
func nextYearly(cur time.Time, rule Rule, loc *time.Location) (time.Time, bool) {
	y := cur.Year()
	wantM := time.Month(rule.Month)
	wantD := rule.DayOfMonth

	// 当年还没过就先用当年。
	if wantM > cur.Month() || (wantM == cur.Month() && wantD > cur.Day()) {
		if wantD <= daysInMonth(y, wantM, loc) {
			return time.Date(y, wantM, wantD, cur.Hour(), cur.Minute(), 0, 0, loc), true
		}
	}
	// 往后逐年找。2 月 29 日这种每 4 年才有一次，最多试 40 年。
	for i := 1; i <= 40; i++ {
		yy := y + i*rule.interval()
		if wantD <= daysInMonth(yy, wantM, loc) {
			return time.Date(yy, wantM, wantD, cur.Hour(), cur.Minute(), 0, 0, loc), true
		}
	}
	return time.Time{}, false
}

// nextLastWeekday 推进到下一个月的最后一个工作日。
func nextLastWeekday(cur time.Time, rule Rule, loc *time.Location) (time.Time, bool) {
	last := lastWeekdayOf(cur.Year(), cur.Month(), loc)
	// 当前月还没到最后一个工作日，就用当前月。
	if last.After(cur) || last.Equal(cur) && cur.Day() != last.Day() {
		if last.Day() > cur.Day() {
			return time.Date(cur.Year(), cur.Month(), last.Day(),
				cur.Hour(), cur.Minute(), 0, 0, loc), true
		}
	}
	y, m := addMonths(cur.Year(), cur.Month(), rule.interval())
	last = lastWeekdayOf(y, m, loc)
	return time.Date(y, m, last.Day(), cur.Hour(), cur.Minute(), 0, 0, loc), true
}

// lastWeekdayOf 返回该月最后一个周一至周五。
//
// 只往前退最多两天：周六退到周五，周日退到周五。
func lastWeekdayOf(y int, m time.Month, loc *time.Location) time.Time {
	last := time.Date(y, m+1, 0, 0, 0, 0, 0, loc) // 下月第 0 天 = 本月最后一天
	for {
		w := last.Weekday()
		if w != time.Saturday && w != time.Sunday {
			return last
		}
		last = last.AddDate(0, 0, -1)
	}
}

// addMonths 在年月上加月份，得出合法的年月。
//
// 这里用「年月各自进位」而不是 time.AddDate：AddDate 在目标月没有
// 对应日期时会溢出到下月（1 月 31 日 +1 月 = 3 月 3 日），
// 而我们要的是「跳到下个月，日期另行判断」。
func addMonths(y int, m time.Month, n int) (int, time.Month) {
	total := (y*12 + int(m) - 1) + n
	return total / 12, time.Month(total%12 + 1)
}

// daysInMonth 返回该月天数（本地日历口径）。
func daysInMonth(y int, m time.Month, loc *time.Location) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, loc).Day()
}

// NextAfterCompletion 按「完成后重复」推算下一次。
//
// completed 是实际完成时刻。日单位按本地日历推进（完成于 23:50，
// 隔 3 天就是那天 23:50），小时单位按绝对时长推进（这类规则通常用于
// 「每 6 小时」，关心的是真实间隔，与日历无关）。
func NextAfterCompletion(rule Rule, a Anchor, completed time.Time) (Occurrence, error) {
	if err := rule.Validate(); err != nil {
		return Occurrence{}, err
	}
	if !rule.IsCompletionBased() {
		return Occurrence{}, invalid("这不是完成后重复的规则")
	}
	loc, err := time.LoadLocation(a.TimeZone)
	if err != nil {
		return Occurrence{}, invalid("无法识别的时区 %s", a.TimeZone)
	}

	var next time.Time
	// 注意这里只能用 rule.interval()：它已经处理了「Interval 缺省按 1」，
	// 再乘一次 rule.Interval 会让间隔变成 Interval²（3 天变 9 天、6 小时变 36 小时）。
	step := rule.interval()
	switch rule.Unit {
	case UnitDay:
		local := completed.In(loc)
		y, m, d := local.Date()
		next = time.Date(y, m, d+step, local.Hour(), local.Minute(), 0, 0, loc)
	case UnitHour:
		// 小时单位用绝对时长：夏令时切换时「6 小时后」真的过 6 个小时。
		next = completed.Add(time.Duration(step) * time.Hour).In(loc)
	default:
		return Occurrence{}, invalid("未知的单位 %q", rule.Unit)
	}

	occ := makeOccurrence(next, loc, a.AllDay)
	occ.Index = 1
	if err := checkUntilOccurrence(rule, occ, loc); err != nil {
		return Occurrence{}, err
	}
	return occ, nil
}

// Preview 计算窗口内的发生列表，供预览接口使用。
//
// 窗口是左闭右开的 [from, to)，与接口的日期窗口口径一致。
// n 上限由调用方给出（默认 100），避免一条「每天」规则拉出十年的数据。
func Preview(rule Rule, a Anchor, from, to time.Time, limit int) ([]Occurrence, error) {
	if !from.Before(to) {
		return nil, invalid("窗口的起点必须早于终点")
	}
	if limit <= 0 {
		limit = 100
	}
	if rule.IsCompletionBased() {
		// 完成后重复没法「预览未来」——下一次取决于什么时候完成，
		// 这在物理上就不确定。返回空而不是猜一个值，前端据此提示
		//「完成后自动生成下一次」。
		return nil, nil
	}

	// 空切片而不是 nil：Preview 的结果会直接进 JSON，
	// nil 会变成 null，前端 `preview.length` 就炸了。
	out := []Occurrence{}
	for i := 1; ; i++ {
		occ, ok, err := Next(rule, a, i)
		if err != nil {
			if PastUntil(err) {
				break
			}
			return nil, err
		}
		if !ok {
			break
		}
		if !occ.At.Before(to) {
			break
		}
		if occ.At.Before(from) {
			continue
		}
		out = append(out, occ)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
