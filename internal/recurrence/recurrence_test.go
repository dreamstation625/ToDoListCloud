package recurrence

import (
	"testing"
	"time"
)

// 统一用纽约时区测夏令时：那里 3 月第二个周日 02:00 跳 03:00，
// 11 月第一个周日 02:00 回 01:00，一年两次切换，边界最容易暴露问题。
const nyTZ = "America/New_York"

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("加载时区 %s: %v", name, err)
	}
	return loc
}

// anchorAt 在指定时区构造锚点。时间用 "2006-01-02 15:04" 书写。
func anchorAt(t *testing.T, tz, wall string, allDay bool) Anchor {
	t.Helper()
	loc := mustLoc(t, tz)
	parsed, err := time.ParseInLocation("2006-01-02 15:04", wall, loc)
	if err != nil {
		t.Fatalf("构造锚点 %q: %v", wall, err)
	}
	return Anchor{At: parsed, TimeZone: tz, AllDay: allDay}
}

// TestParseRejectsInvalid 覆盖规则校验：非法输入必须被挡住，
// 而不是在推演阶段才炸出奇怪的结果。
func TestParseRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"空串", ""},
		{"纯空白", "   "},
		{"不是 JSON", "daily"},
		{"未知类型", `{"kind":"hourly"}`},
		{"缺 kind", `{}`},
		{"未知字段", `{"kind":"daily","foo":1}`},
		{"每周但没有星期", `{"kind":"weekly"}`},
		{"星期越界 0", `{"kind":"weekly","weekdays":[0]}`},
		{"星期越界 8", `{"kind":"weekly","weekdays":[8]}`},
		{"星期重复", `{"kind":"weekly","weekdays":[1,1]}`},
		{"每月日期为 0", `{"kind":"monthly","dayOfMonth":0}`},
		{"每月日期 32", `{"kind":"monthly","dayOfMonth":32}`},
		{"每年月份 13", `{"kind":"yearly","month":13,"dayOfMonth":1}`},
		{"每年日期为 0", `{"kind":"yearly","month":1,"dayOfMonth":0}`},
		{"完成后重复缺单位", `{"kind":"after_completion","interval":3}`},
		{"完成后重复单位非法", `{"kind":"after_completion","interval":3,"unit":"week"}`},
		{"完成后重复间隔为 0", `{"kind":"after_completion","unit":"day"}`},
		{"间隔为负", `{"kind":"daily","interval":-1}`},
		{"次数上限为负", `{"kind":"daily","count":-1}`},
		{"结束日期格式错", `{"kind":"daily","until":"2026/01/01"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse(c.raw); err == nil {
				t.Errorf("期望报错，却解析成功：%s", c.raw)
			} else if _, ok := err.(*ErrInvalidRule); !ok {
				t.Errorf("错误类型应为 *ErrInvalidRule，得到 %T", err)
			}
		})
	}
}

// TestParseAcceptsValid 确认合法规则能往返序列化，
// 因为规则要以 JSON 存进 recurrence_series.rule。
func TestParseAcceptsValid(t *testing.T) {
	cases := []string{
		`{"kind":"daily"}`,
		`{"kind":"daily","interval":3}`,
		`{"kind":"weekly","weekdays":[1,3,5]}`,
		`{"kind":"monthly","dayOfMonth":31}`,
		`{"kind":"yearly","month":2,"dayOfMonth":29}`,
		`{"kind":"monthly_last_weekday"}`,
		`{"kind":"after_completion","interval":3,"unit":"day"}`,
		`{"kind":"after_completion","interval":6,"unit":"hour"}`,
		`{"kind":"daily","until":"2026-12-31","count":10}`,
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			r, err := Parse(raw)
			if err != nil {
				t.Fatalf("期望解析成功，却报错 %v", err)
			}
			// 往返一致：String 出来的结果必须还能解析回来且语义相同。
			again, err := Parse(r.String())
			if err != nil {
				t.Fatalf("二次解析失败：%v", err)
			}
			if again.Kind != r.Kind {
				t.Errorf("往返后类型变了：%s -> %s", r.Kind, again.Kind)
			}
		})
	}
}

// TestDailyAcrossDST 是这一层最关键的回归：跨越夏令时切换时，
// 本地墙钟时刻必须保持不变。写成 Add(24h) 会在这里漂成 08:00。
func TestDailyAcrossDST(t *testing.T) {
	// 2026-03-08 是纽约夏令时开始日（当天 02:00 直接跳到 03:00）。
	a := anchorAt(t, nyTZ, "2026-03-06 09:00", false)
	rule := Rule{Kind: Daily}

	want := []string{
		"2026-03-06 09:00",
		"2026-03-07 09:00",
		"2026-03-08 09:00", // 切换日，仍应是 09:00
		"2026-03-09 09:00",
		"2026-03-10 09:00",
	}
	loc := mustLoc(t, nyTZ)
	for i, w := range want {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if got := occ.At.In(loc).Format("2006-01-02 15:04"); got != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, got)
		}
	}
}

// TestDailyAcrossDSTBackward 测秋季回拨：11 月 1 日 02:00 退回 01:00，
// 那天有 25 小时。加固定 24 小时会让后续时刻提前一小时。
func TestDailyAcrossDSTBackward(t *testing.T) {
	a := anchorAt(t, nyTZ, "2026-10-31 09:00", false)
	rule := Rule{Kind: Daily}
	loc := mustLoc(t, nyTZ)

	want := []string{"2026-10-31 09:00", "2026-11-01 09:00", "2026-11-02 09:00", "2026-11-03 09:00"}
	for i, w := range want {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if got := occ.At.In(loc).Format("2006-01-02 15:04"); got != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, got)
		}
	}
}

// TestDailyInterval 检查间隔天数。
func TestDailyInterval(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 08:30", false)
	rule := Rule{Kind: Daily, Interval: 3}

	occ, ok, err := Next(rule, a, 3)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	// 锚点算第 1 次，隔 3 天：11-27 → 11-30 → 12-03。
	if got := occ.LocalDate; got != "2026-12-03" {
		t.Errorf("第 3 次应为 2026-12-03，得到 %s", got)
	}
}

// TestWeeklyMultipleWeekdays 是「每周一三五」的核心回归。
// 常见错误是每次只跨一周，导致只生成周一。
func TestWeeklyMultipleWeekdays(t *testing.T) {
	// 2026-11-27 是周五。
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 10:00", false)
	rule := Rule{Kind: Weekly, Weekdays: []int{1, 3, 5}}

	want := []string{
		"2026-11-27", // 周五（锚点本身）
		"2026-11-30", // 周一
		"2026-12-02", // 周三
		"2026-12-04", // 周五
		"2026-12-07", // 周一
	}
	for i, w := range want {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if occ.LocalDate != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, occ.LocalDate)
		}
	}
}

// TestWeeklyIntervalTwoWeeks 检查隔周重复。
func TestWeeklyIntervalTwoWeeks(t *testing.T) {
	// 2026-11-27 周五，规则「隔周的周一」。
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 10:00", false)
	rule := Rule{Kind: Weekly, Weekdays: []int{1}, Interval: 2}

	occ, ok, err := Next(rule, a, 2)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	// 锚点算第 1 次（虽然是周五，规则只看后续推进），第 2 次应是隔一周的周一。
	// 11-27 之后的周一有 11-30 和 12-07，interval=2 取 12-07。
	if got := occ.LocalDate; got != "2026-12-07" {
		t.Errorf("隔周周一应为 2026-12-07，得到 %s", got)
	}
}

// TestMonthlySkipsMissingDay 是需求 §9 的口径：遇到没有该日期的月份
// 整月跳过，不要压到月末。
func TestMonthlySkipsMissingDay(t *testing.T) {
	// 1 月 31 日起，每月 31 日：2 月、4 月、6 月等都要跳过。
	a := anchorAt(t, "Asia/Shanghai", "2026-01-31 09:00", false)
	rule := Rule{Kind: Monthly, DayOfMonth: 31}

	want := []string{"2026-01-31", "2026-03-31", "2026-05-31", "2026-07-31"}
	for i, w := range want {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if occ.LocalDate != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, occ.LocalDate)
		}
	}
}

// TestMonthlyDay29NonLeapYear 检查每月 29 日：非闰年的 2 月要跳过。
func TestMonthlyDay29NonLeapYear(t *testing.T) {
	// 2027 不是闰年，2 月只有 28 天。
	a := anchorAt(t, "Asia/Shanghai", "2027-01-29 09:00", false)
	rule := Rule{Kind: Monthly, DayOfMonth: 29}

	want := []string{"2027-01-29", "2027-03-29"} // 跳过 2 月
	for i, w := range want {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if occ.LocalDate != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, occ.LocalDate)
		}
	}
}

// TestYearlyLeapDay 检查每年 2 月 29 日：只有闰年才有，其余年份跳过。
func TestYearlyLeapDay(t *testing.T) {
	// 2028 是闰年。
	a := anchorAt(t, "Asia/Shanghai", "2028-02-29 09:00", false)
	rule := Rule{Kind: Yearly, Month: 2, DayOfMonth: 29}

	occ, ok, err := Next(rule, a, 2)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	// 2029–2031 都不是闰年，下一次是 2032-02-29。
	if got := occ.LocalDate; got != "2032-02-29" {
		t.Errorf("第二次闰日应为 2032-02-29，得到 %s", got)
	}
}

// TestYearlyNormal 检查普通年度重复。
func TestYearlyNormal(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-06-15 14:00", false)
	rule := Rule{Kind: Yearly, Month: 6, DayOfMonth: 15}

	for i, w := range []string{"2026-06-15", "2027-06-15", "2028-06-15"} {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if occ.LocalDate != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, occ.LocalDate)
		}
	}
}

// TestMonthlyLastWeekday 覆盖「每月最后一个工作日」。
// 关键是月份最后一天落在周末时要退到周五。
func TestMonthlyLastWeekday(t *testing.T) {
	// 2026-10-31 是周六，所以 10 月的最后一个工作日是 10-30 周五。
	// 2026-11-30 是周一，就是最后一个工作日。
	// 2026-01-31 是周六 → 01-30 周五。
	cases := []struct {
		year  int
		month time.Month
		want  string
	}{
		{2026, time.January, "2026-01-30"},  // 31 日周六
		{2026, time.February, "2026-02-27"}, // 28 日周六
		{2026, time.May, "2026-05-29"},      // 31 日周日
		{2026, time.October, "2026-10-30"},  // 31 日周六
		{2026, time.November, "2026-11-30"}, // 30 日周一
		{2026, time.December, "2026-12-31"}, // 31 日周四
	}
	loc := mustLoc(t, "Asia/Shanghai")
	for _, c := range cases {
		got := lastWeekdayOf(c.year, c.month, loc)
		if s := got.Format("2006-01-02"); s != c.want {
			t.Errorf("%d 年 %d 月最后一个工作日应为 %s，得到 %s",
				c.year, c.month, c.want, s)
		}
	}
}

// TestMonthlyLastWeekdaySequence 检查逐月推进的连续性。
func TestMonthlyLastWeekdaySequence(t *testing.T) {
	// 从 2026-01-30（1 月最后一个工作日）出发。
	a := anchorAt(t, "Asia/Shanghai", "2026-01-30 17:00", false)
	rule := Rule{Kind: MonthlyLastWeekday}

	want := []string{
		"2026-01-30",
		"2026-02-27",
		"2026-03-31", // 31 日周二
		"2026-04-30", // 30 日周四
	}
	for i, w := range want {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if occ.LocalDate != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, occ.LocalDate)
		}
	}
}

// TestUntilStops 检查结束日期：越过之后不再有发生。
func TestUntilStops(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 09:00", false)
	rule := Rule{Kind: Daily, Until: "2026-11-29"}

	// 11-27、11-28、11-29 共三次。
	for i, w := range []string{"2026-11-27", "2026-11-28", "2026-11-29"} {
		occ, ok, err := Next(rule, a, i+1)
		if err != nil || !ok {
			t.Fatalf("第 %d 次: ok=%v err=%v", i+1, ok, err)
		}
		if occ.LocalDate != w {
			t.Errorf("第 %d 次应为 %s，得到 %s", i+1, w, occ.LocalDate)
		}
	}
	// 第 4 次（11-30）应越过结束日期。
	_, ok, err := Next(rule, a, 4)
	if !PastUntil(err) {
		t.Errorf("第 4 次应返回 PastUntil 错误，得到 ok=%v err=%v", ok, err)
	}
}

// TestCountStops 检查次数上限。
func TestCountStops(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 09:00", false)
	rule := Rule{Kind: Daily, Count: 3}

	for i := 1; i <= 3; i++ {
		_, ok, err := Next(rule, a, i)
		if err != nil || !ok {
			t.Fatalf("第 %d 次应当存在: ok=%v err=%v", i, ok, err)
		}
	}
	_, ok, err := Next(rule, a, 4)
	if err != nil {
		t.Fatalf("超过次数不应报错，只应返回不存在: %v", err)
	}
	if ok {
		t.Error("超过次数上限后不应再返回发生")
	}
}

// TestOccurrenceKeyIsStableAcrossDST 是去重的基础：
// 同一本地时刻在夏令时切换日可能对应两个绝对时刻，
// 用绝对时刻做 key 会让去重失效。这里确认 key 只由本地时刻决定。
func TestOccurrenceKeyIsStableAcrossDST(t *testing.T) {
	// 2026-11-01 纽约回拨，01:00–01:59 出现两次。
	a := anchorAt(t, nyTZ, "2026-10-31 01:30", false)
	rule := Rule{Kind: Daily}

	first, ok, err := Next(rule, a, 1)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	second, ok, err := Next(rule, a, 2)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}

	// 两次是不同日期，key 必须不同。
	if first.Key == second.Key {
		t.Errorf("不同日期不应共享 key：%s", first.Key)
	}
	// key 应等于本地日期时刻的字符串形式。
	if want := first.At.In(mustLoc(t, nyTZ)).Format("2006-01-02T15:04"); first.Key != want {
		t.Errorf("key 应为本地时刻 %s，得到 %s", want, first.Key)
	}
	// 同一次发生重复推算必须得到同一个 key，这是幂等物化的前提。
	again, _, _ := Next(rule, a, 1)
	if again.Key != first.Key {
		t.Errorf("同一次发生的 key 不稳定：%s vs %s", first.Key, again.Key)
	}
}

// TestAllDayUsesLocalMidnight 检查全天条目归到本地零点，
// 且 key 只保留日期。
func TestAllDayUsesLocalMidnight(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 15:40", true)
	rule := Rule{Kind: Daily}

	occ, ok, err := Next(rule, a, 1)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	loc := mustLoc(t, "Asia/Shanghai")
	local := occ.At.In(loc)
	if local.Hour() != 0 || local.Minute() != 0 {
		t.Errorf("全天条目应为本地零点，得到 %s", local.Format("2006-01-02 15:04"))
	}
	if occ.Key != "2026-11-27" {
		t.Errorf("全天条目的 key 应为日期，得到 %s", occ.Key)
	}
}

// TestNextRejectsCompletionBased 确认完成后重复不能按序号推算。
func TestNextRejectsCompletionBased(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 09:00", false)
	rule := Rule{Kind: AfterCompletion, Interval: 3, Unit: UnitDay}

	if _, _, err := Next(rule, a, 1); err == nil {
		t.Error("完成后重复按序号推算应当报错")
	}
}

// TestNextAfterCompletionDays 检查按天推进：完成于 23:50 时，
// 下一次也应是 23:50，而不是被归整到零点。
func TestNextAfterCompletionDays(t *testing.T) {
	a := anchorAt(t, "Asia/Shanghai", "2026-11-27 09:00", false)
	rule := Rule{Kind: AfterCompletion, Interval: 3, Unit: UnitDay}
	loc := mustLoc(t, "Asia/Shanghai")

	completed := time.Date(2026, 11, 27, 23, 50, 0, 0, loc)
	occ, err := NextAfterCompletion(rule, a, completed)
	if err != nil {
		t.Fatalf("推算失败: %v", err)
	}
	if got := occ.At.In(loc).Format("2006-01-02 15:04"); got != "2026-11-30 23:50" {
		t.Errorf("应为 2026-11-30 23:50，得到 %s", got)
	}
}

// TestNextAfterCompletionHoursAcrossDST 检查按小时推进用的是绝对时长：
// 跨夏令时切换时，「6 小时后」必须是真的 6 小时。
func TestNextAfterCompletionHoursAcrossDST(t *testing.T) {
	a := anchorAt(t, nyTZ, "2026-03-08 00:00", false)
	rule := Rule{Kind: AfterCompletion, Interval: 6, Unit: UnitHour}
	loc := mustLoc(t, nyTZ)

	// 2026-03-08 01:00 EST（UTC-5）= 06:00 UTC，+6 小时绝对时长 = 12:00 UTC，
	// 此时已切到 EDT（UTC-4），所以本地是 08:00。
	// 若按「本地日历加 6 小时」的错误口径，会得到 07:00 —— 差的就是被跳过的那个小时。
	completed := time.Date(2026, 3, 8, 1, 0, 0, 0, loc)
	occ, err := NextAfterCompletion(rule, a, completed)
	if err != nil {
		t.Fatalf("推算失败: %v", err)
	}
	if d := occ.At.Sub(completed); d != 6*time.Hour {
		t.Errorf("应恰好过 6 小时，实际 %v", d)
	}
	if got := occ.At.In(loc).Format("15:04"); got != "08:00" {
		t.Errorf("本地时刻应为 08:00，得到 %s", got)
	}
}

// TestPreviewWindowIsLeftClosedRightOpen 检查窗口口径 [from, to)。
func TestPreviewWindowIsLeftClosedRightOpen(t *testing.T) {
	loc := mustLoc(t, "Asia/Shanghai")
	a := Anchor{
		At:       time.Date(2026, 11, 27, 9, 0, 0, 0, loc),
		TimeZone: "Asia/Shanghai",
	}
	rule := Rule{Kind: Daily}

	from := time.Date(2026, 11, 28, 0, 0, 0, 0, loc)
	to := time.Date(2026, 11, 30, 0, 0, 0, 0, loc)

	got, err := Preview(rule, a, from, to, 100)
	if err != nil {
		t.Fatalf("预览失败: %v", err)
	}
	// 11-28 09:00 在窗口内；11-30 09:00 已超出 to（左闭右开）。
	want := []string{"2026-11-28", "2026-11-29"}
	if len(got) != len(want) {
		t.Fatalf("应为 %d 条，得到 %d 条: %+v", len(want), len(got), got)
	}
	for i, w := range want {
		if got[i].LocalDate != w {
			t.Errorf("第 %d 条应为 %s，得到 %s", i+1, w, got[i].LocalDate)
		}
	}
}

// TestPreviewRespectsLimit 检查条数上限，防止「每天」规则拉出十年数据。
func TestPreviewRespectsLimit(t *testing.T) {
	loc := mustLoc(t, "Asia/Shanghai")
	a := Anchor{
		At:       time.Date(2026, 1, 1, 9, 0, 0, 0, loc),
		TimeZone: "Asia/Shanghai",
	}
	rule := Rule{Kind: Daily}
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	to := time.Date(2036, 1, 1, 0, 0, 0, 0, loc) // 十年

	got, err := Preview(rule, a, from, to, 7)
	if err != nil {
		t.Fatalf("预览失败: %v", err)
	}
	if len(got) != 7 {
		t.Errorf("应被截断到 7 条，得到 %d 条", len(got))
	}
}

// TestPreviewCompletionBasedIsEmpty 检查完成后重复预览返回空而不是猜值。
func TestPreviewCompletionBasedIsEmpty(t *testing.T) {
	loc := mustLoc(t, "Asia/Shanghai")
	a := Anchor{At: time.Now().In(loc), TimeZone: "Asia/Shanghai"}
	rule := Rule{Kind: AfterCompletion, Interval: 3, Unit: UnitDay}

	got, err := Preview(rule, a, time.Now(), time.Now().Add(30*24*time.Hour), 10)
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("完成后重复无法预览，应返回空，得到 %d 条", len(got))
	}
}

// TestPreviewRejectsBadWindow 检查窗口反向时明确报错。
func TestPreviewRejectsBadWindow(t *testing.T) {
	loc := mustLoc(t, "Asia/Shanghai")
	a := Anchor{At: time.Now().In(loc), TimeZone: "Asia/Shanghai"}
	rule := Rule{Kind: Daily}

	now := time.Now()
	if _, err := Preview(rule, a, now, now, 10); err == nil {
		t.Error("窗口起点等于终点应当报错")
	}
	if _, err := Preview(rule, a, now, now.Add(-24*time.Hour), 10); err == nil {
		t.Error("窗口起点晚于终点应当报错")
	}
}

// TestUnknownTimeZone 检查时区非法时报错，而不是 panic。
func TestUnknownTimeZone(t *testing.T) {
	a := Anchor{At: time.Now(), TimeZone: "Mars/Olympus"}
	if _, _, err := Next(Rule{Kind: Daily}, a, 1); err == nil {
		t.Error("未知时区应当报错")
	}
}

// TestAddMonthsNoOverflow 直接测「年月进位」：这是 Monthly 跳过小月的基础，
// 若改用 time.AddDate，1 月 31 日加一月会溢出成 3 月 3 日。
func TestAddMonthsNoOverflow(t *testing.T) {
	cases := []struct {
		y     int
		m     time.Month
		n     int
		wantY int
		wantM time.Month
	}{
		{2026, time.January, 1, 2026, time.February},
		{2026, time.December, 1, 2027, time.January},
		{2026, time.January, 12, 2027, time.January},
		{2026, time.January, 24, 2028, time.January},
		{2026, time.March, -1, 2026, time.February},
		{2026, time.January, -1, 2025, time.December},
	}
	for _, c := range cases {
		gotY, gotM := addMonths(c.y, c.m, c.n)
		if gotY != c.wantY || gotM != c.wantM {
			t.Errorf("addMonths(%d, %d, %d) = %d-%d，期望 %d-%d",
				c.y, c.m, c.n, gotY, gotM, c.wantY, c.wantM)
		}
	}
}

// TestWeekdayNumConversion 检查 ISO 编号与 time.Weekday 的互转，
// 周日容易在这里错位（Go 里周日是 0，ISO 里是 7）。
func TestWeekdayNumConversion(t *testing.T) {
	cases := []struct {
		w    time.Weekday
		want int
	}{
		{time.Monday, 1},
		{time.Friday, 5},
		{time.Saturday, 6},
		{time.Sunday, 7},
	}
	for _, c := range cases {
		if got := weekdayNum(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).
			AddDate(0, 0, int(c.w)-int(time.Sunday))); got != c.want {
			t.Errorf("%v 应转为 %d，得到 %d", c.w, c.want, got)
		}
		if got := weekdayFromNum(c.want); got != c.w {
			t.Errorf("%d 应转回 %v，得到 %v", c.want, c.w, got)
		}
	}
}

// TestPreviewAllDayOverridesFormatInference 是一条真实 bug 的回归测试。
//
// 现象：日期精度的重复系列，已经物化的那一次又被当成未到期的虚拟发生
// 画了一遍，日历上同一件事出现两次。
//
// 根因：系列存库后 anchor_at 一律是 RFC 3339（库里不存「只有日期」这种
// 半截值），预览把库里的值原样丢回来时，isDateOnly 恒为 false，日期精度
// 被算成分钟精度，生成的发生标识是 "2026-11-25T00:00" 而不是
// "2026-11-25"——与库里已物化的 key 全部对不上，去重表就此失效。
//
// 这个 bug 只在「日期精度 + 已有物化发生」同时成立时复现，
// 纯分钟精度的测试完全测不出来。
func TestPreviewAllDayOverridesFormatInference(t *testing.T) {
	s := &Store{}
	rule := Rule{Kind: Daily}.String()
	// 库里读出来的锚点长这样：本地零点，但序列化成 UTC 的 RFC 3339。
	const dbAnchor = "2026-11-24T16:00:00Z"

	t.Run("不传 allDay 时按格式推断，得到分钟精度的 key", func(t *testing.T) {
		occs, err := s.Preview(PreviewRequest{
			Rule: rule, TimeZone: "Asia/Shanghai", Anchor: dbAnchor,
			From: "2026-11-25", To: "2026-11-27",
		})
		if err != nil {
			t.Fatalf("预览: %v", err)
		}
		// 这正是 bug 的表现形态：key 带着 T00:00，与库里的日期 key 对不上。
		if len(occs) == 0 || occs[0].Key != "2026-11-25T00:00" {
			t.Fatalf("按格式推断应得到分钟精度 key，得到 %+v", occs)
		}
	})

	t.Run("显式传 allDay 时得到日期精度的 key", func(t *testing.T) {
		allDay := true
		occs, err := s.Preview(PreviewRequest{
			Rule: rule, TimeZone: "Asia/Shanghai", Anchor: dbAnchor,
			AllDay: &allDay,
			From:   "2026-11-25", To: "2026-11-27",
		})
		if err != nil {
			t.Fatalf("预览: %v", err)
		}
		if len(occs) == 0 {
			t.Fatal("应当有发生")
		}
		// 与 keyFor 在 AllDay 为真时的口径一致，这样才能命中库里的物化记录。
		if occs[0].Key != "2026-11-25" {
			t.Errorf("日期精度的 key 应为 2026-11-25，得到 %s", occs[0].Key)
		}
		if occs[0].PlannedDate != "2026-11-25" {
			t.Errorf("本地日期应为 2026-11-25，得到 %s", occs[0].PlannedDate)
		}
	})

	t.Run("显式传 allDay=false 时不被日期格式纠正回来", func(t *testing.T) {
		notAllDay := false
		occs, err := s.Preview(PreviewRequest{
			Rule: rule, TimeZone: "Asia/Shanghai", Anchor: "2026-11-25",
			AllDay: &notAllDay,
			From:   "2026-11-25", To: "2026-11-27",
		})
		if err != nil {
			t.Fatalf("预览: %v", err)
		}
		if len(occs) == 0 || occs[0].Key != "2026-11-25T00:00" {
			t.Fatalf("显式的 allDay=false 应当胜过日期格式推断，得到 %+v", occs)
		}
	})
}
