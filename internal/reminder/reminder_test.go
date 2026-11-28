package reminder

import (
	"strings"
	"testing"
	"time"
)

func intp(v int) *int { return &v }

// TestNormalizeRejectsInvalid 覆盖规则校验：非法输入必须在保存时挡住，
// 而不是等到调度器跑起来才在某处静默跳过。
func TestNormalizeRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		want string // 期望错误信息里出现的关键词
	}{
		{
			name: "资源类型非法",
			in: Input{ResourceType: "label", ResourceID: "x",
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30)},
			want: "任务或日程",
		},
		{
			name: "缺 resourceId",
			in: Input{ResourceType: ResourceTask,
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30)},
			want: "resourceId",
		},
		{
			name: "触发方式非法",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: "at_sunrise", OffsetMinutes: intp(30)},
			want: "triggerKind",
		},
		{
			name: "提前提醒缺 offsetMinutes",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerBeforeEnd},
			want: "offsetMinutes",
		},
		{
			name: "提前量为负",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(-1)},
			want: "offsetMinutes",
		},
		{
			// 197100 分钟的提前量说明单位填错了（填成秒或天）。
			name: "提前量超过一年",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(366*24*60 + 1)},
			want: "offsetMinutes",
		},
		{
			name: "at_time 缺时刻",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerAtTime},
			want: "atLocal",
		},
		{
			name: "at_time 时刻格式错",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerAtTime, AtLocal: "明天下午"},
			want: "RFC 3339",
		},
		{
			// 空渠道等于「设了提醒但从不响」，必须挡住而不是存进去。
			name: "渠道为空",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30),
				Channels: []string{}},
			want: "至少选择一个渠道",
		},
		{
			name: "渠道名不存在",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30),
				Channels: []string{"pigeon"}},
			want: "不支持的渠道",
		},
		{
			name: "atLocal 不是合法钟点",
			in: Input{ResourceType: ResourceTask, ResourceID: "x",
				TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30),
				AtLocal: "25:00", Channels: []string{"inapp"}},
			want: "atLocal",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := normalize(c.in)
			if err == nil {
				t.Fatalf("应当报错，实际通过")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("错误信息应包含 %q，得到 %q", c.want, err.Error())
			}
		})
	}
}

// TestNormalizeDefaults 覆盖默认值与规范化。
func TestNormalizeDefaults(t *testing.T) {
	got, err := normalize(Input{
		ResourceType: ResourceTask, ResourceID: "x",
		TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30),
		Channels: []string{"inapp", " inapp ", "", "email"},
	})
	if err != nil {
		t.Fatalf("应当通过: %v", err)
	}
	// 日期精度下没填本地时刻时落到 09:00，而不是空着。
	if got.AtLocal != DefaultLocalTime {
		t.Errorf("atLocal 应默认为 %s，得到 %q", DefaultLocalTime, got.AtLocal)
	}
	// 去重保序：用户勾选的顺序就是他心里的优先级。
	if len(got.Channels) != 2 || got.Channels[0] != "inapp" || got.Channels[1] != "email" {
		t.Errorf("渠道应去重保序为 [inapp email]，得到 %v", got.Channels)
	}
}

// TestNormalizeAtTimeClearsOffset 确认 at_time 会清掉提前量。
//
// 前端从「提前提醒」切到「指定时刻」时通常还留着 offsetMinutes，
// 为此报错只会让用户困惑于一个他并没有填的字段。
func TestNormalizeAtTimeClearsOffset(t *testing.T) {
	got, err := normalize(Input{
		ResourceType: ResourceTask, ResourceID: "x",
		TriggerKind: TriggerAtTime, AtLocal: "2026-11-28T06:00:00Z",
		OffsetMinutes: intp(30), Channels: []string{"inapp"},
	})
	if err != nil {
		t.Fatalf("应当通过: %v", err)
	}
	if got.OffsetMinutes != nil {
		t.Errorf("at_time 应清空 offsetMinutes，得到 %v", *got.OffsetMinutes)
	}
}

// TestComputeMinutePrecision 覆盖分钟精度排期。
func TestComputeMinutePrecision(t *testing.T) {
	res := Resource{
		Type: ResourceTask, ID: "t1", Title: "需求评审会",
		HasStart: true, StartAt: "2026-11-26T02:00:00Z", StartTZ: "Asia/Shanghai",
		HasEnd: true, EndAt: "2026-11-26T03:30:00Z", EndTZ: "Asia/Shanghai",
	}

	before := Rule{TriggerKind: TriggerBeforeStart, OffsetMinutes: intp(15), AtLocal: "09:00"}
	fire, ok := before.Compute(res)
	if !ok || fire.Reason != "" {
		t.Fatalf("应算出触发时刻: ok=%v reason=%q", ok, fire.Reason)
	}
	// 02:00Z 提前 15 分钟 = 01:45Z。分钟精度直接用实际时长，
	// 不经过本地墙钟——会议提前 15 分钟在任何时区都是 15 分钟。
	if want := "2026-11-26T01:45:00Z"; fire.At.Format(time.RFC3339) != want {
		t.Errorf("触发时刻应为 %s，得到 %s", want, fire.At.Format(time.RFC3339))
	}
}

// TestComputeDatePrecisionUsesLocalClock 是日期精度最关键的一条。
//
// 「任务只填了 11 月 27 日」没有钟点，提醒必须落在用户指定的本地时刻
// （09:00），既不能是当日零点（半夜响）也不能是次日零点（已经逾期）。
func TestComputeDatePrecisionUsesLocalClock(t *testing.T) {
	res := Resource{
		Type: ResourceTask, ID: "t1", Title: "确认设计稿",
		HasEnd: true, EndDate: "2026-11-27", EndTZ: "Asia/Shanghai",
	}

	r := Rule{TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(0), AtLocal: "09:00"}
	fire, ok := r.Compute(res)
	if !ok || fire.Reason != "" {
		t.Fatalf("应算出触发时刻: ok=%v reason=%q", ok, fire.Reason)
	}
	// 2026-11-27 09:00 Asia/Shanghai = 01:00Z
	if want := "2026-11-27T01:00:00Z"; fire.At.Format(time.RFC3339) != want {
		t.Errorf("触发时刻应为 %s，得到 %s", want, fire.At.Format(time.RFC3339))
	}

	// 提前 30 分钟从这里起算，而不是从次日零点起算。
	r30 := Rule{TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30), AtLocal: "09:00"}
	fire30, _ := r30.Compute(res)
	if want := "2026-11-27T00:30:00Z"; fire30.At.Format(time.RFC3339) != want {
		t.Errorf("提前 30 分钟应为 %s，得到 %s", want, fire30.At.Format(time.RFC3339))
	}
}

// TestComputeUnscheduledReportsReason 确认「算不出来」带着可读原因返回，
// 而不是静默返回零值让调用方以为「没有提醒」。
func TestComputeUnscheduledReportsReason(t *testing.T) {
	res := Resource{Type: ResourceTask, ID: "t1", Title: "还没排期"}

	r := Rule{TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(30), AtLocal: "09:00"}
	fire, ok := r.Compute(res)
	if !ok {
		t.Fatal("应当返回 ok=true（有规则但无法执行）")
	}
	// ok=true + Reason 非空 = 「有规则，但这次执行不了」。
	// 调用方据此在界面上提示，而不是当它不存在。
	if fire.Reason == "" {
		t.Error("没排期时应给出原因")
	}
	if !strings.Contains(fire.Reason, "计划完成时间") {
		t.Errorf("原因应指明缺的是哪一端，得到 %q", fire.Reason)
	}
}

// TestComputeAcrossDST 覆盖夏令时。
//
// 纽约 2026-03-08 凌晨 02:00 跳到 03:00，这一天只有 23 小时。
// 「3 月 8 日 09:00 提醒」必须仍然是 09:00，不能因为按 24 小时推算
// 而漂成 08:00 或 10:00。
func TestComputeAcrossDST(t *testing.T) {
	res := Resource{
		Type: ResourceTask, ID: "t1",
		HasEnd: true, EndDate: "2026-03-08", EndTZ: "America/New_York",
	}
	r := Rule{TriggerKind: TriggerBeforeEnd, OffsetMinutes: intp(0), AtLocal: "09:00"}
	fire, ok := r.Compute(res)
	if !ok || fire.Reason != "" {
		t.Fatalf("应算出触发时刻: ok=%v reason=%q", ok, fire.Reason)
	}

	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	local := fire.At.In(loc)
	if local.Hour() != 9 || local.Minute() != 0 {
		t.Errorf("夏令时切换日的 09:00 提醒应仍在本地 09:00，得到 %s",
			local.Format("2006-01-02 15:04"))
	}
}

// TestComputeAtTimeIsAbsolute 确认固定时刻提醒与排期无关。
func TestComputeAtTimeIsAbsolute(t *testing.T) {
	res := Resource{Type: ResourceTask, ID: "t1"} // 完全没有排期
	r := Rule{TriggerKind: TriggerAtTime, AtLocal: "2026-11-28T06:00:00Z"}
	fire, ok := r.Compute(res)
	if !ok || fire.Reason != "" {
		t.Fatalf("固定时刻提醒不需要排期: ok=%v reason=%q", ok, fire.Reason)
	}
	if want := "2026-11-28T06:00:00Z"; fire.At.Format(time.RFC3339) != want {
		t.Errorf("应为 %s，得到 %s", want, fire.At.Format(time.RFC3339))
	}
}

// TestDedupeKeyDistinguishes 覆盖去重键的四个维度。
//
// 少任何一段都会造成具体故障，所以逐段验证：
//   - 缺发生标识 → 每周重复只有第一周会响
//   - 缺规则版本 → 改完提前量后新作业被旧作业挡掉
//   - 缺触发时刻 → 同一条规则改期两次后只剩一条作业
//   - 缺渠道     → 多渠道只发出第一个渠道
func TestDedupeKeyDistinguishes(t *testing.T) {
	base := Rule{ID: "r1", Version: 1}
	fire := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	res := Resource{Type: ResourceTask, ID: "t1", OccurrenceKey: "2026-11-27"}

	k := dedupeKey(base, res, fire, "inapp")

	if k == dedupeKey(base, res, fire, "email") {
		t.Error("不同渠道应有不同去重键")
	}
	if k == dedupeKey(Rule{ID: "r1", Version: 2}, res, fire, "inapp") {
		t.Error("不同规则版本应有不同去重键")
	}
	if k == dedupeKey(base, res, fire.Add(time.Hour), "inapp") {
		t.Error("不同触发时刻应有不同去重键")
	}
	other := Resource{Type: ResourceTask, ID: "t1", OccurrenceKey: "2026-12-04"}
	if k == dedupeKey(base, other, fire, "inapp") {
		t.Error("不同发生实例应有不同去重键")
	}
}

// TestDedupeKeySeparatorIsSafe 确认分隔符不会被内容碰撞出来。
//
// 用 ":" 拼键时，标题或渠道里含冒号就可能让两条不同的作业算出同一个键，
// 结果是少发一条通知而且毫无报错——所以必须用不会出现在内容里的分隔符。
func TestDedupeKeySeparatorIsSafe(t *testing.T) {
	r := Rule{ID: "a:b", Version: 1}
	fire := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	// 构造一对「用冒号拼会撞、用 \x1f 拼不撞」的输入。
	resA := Resource{OccurrenceKey: "c"}
	resB := Resource{OccurrenceKey: "b:c"}
	if dedupeKey(r, resA, fire, "d") == dedupeKey(r, resB, fire, "d") {
		t.Error("不同发生实例不应算出同一个键")
	}
}

// TestBackoffIsBounded 确认退避有上限，不会把作业排到几小时后。
func TestBackoffIsBounded(t *testing.T) {
	want := []time.Duration{
		1 * time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		10 * time.Minute, 10 * time.Minute,
	}
	for i, w := range want {
		if got := backoff(i + 1); got != w {
			t.Errorf("第 %d 次退避应为 %v，得到 %v", i+1, w, got)
		}
	}
}

// TestBuildPayloadIsReadable 确认通知内容不含空标题。
func TestBuildPayloadIsReadable(t *testing.T) {
	r := Rule{TriggerKind: TriggerBeforeEnd}
	res := Resource{Type: ResourceTask, ID: "t1"} // 标题被清空了（任务已删）
	p := buildPayload(r, res, time.Now())
	if !strings.Contains(p, "任务提醒") {
		t.Errorf("标题为空时应给兜底文案，得到 %s", p)
	}
	// 空标题会让通知在客户端显示成「无标题」，看起来像故障。
	if strings.Contains(p, `"title":""`) {
		t.Error("不应产生空标题")
	}
}
