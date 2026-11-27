package plan

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDateKindDueIsNextMidnight(t *testing.T) {
	v, err := Parse(KindDate, "2026-11-27", "", "Asia/Shanghai")
	if err != nil {
		t.Fatalf("解析: %v", err)
	}

	start, err := v.StartInstant()
	if err != nil {
		t.Fatalf("取开始时刻: %v", err)
	}
	if got := start.Format("2006-01-02 15:04:05"); got != "2026-11-27 00:00:00" {
		t.Errorf("日期型开始应为当日零点，得到 %s", got)
	}

	due, err := v.DueInstant()
	if err != nil {
		t.Fatalf("取截止时刻: %v", err)
	}
	// 「11 月 27 日完成」到 11 月 28 日 00:00 才算逾期。
	if got := due.Format("2006-01-02 15:04:05"); got != "2026-11-28 00:00:00" {
		t.Errorf("日期型截止应为次日零点，得到 %s", got)
	}
}

func TestDateTimeKindUsesExactInstant(t *testing.T) {
	v, err := Parse(KindDateTime, "", "2026-11-27T09:30:00Z", "Asia/Shanghai")
	if err != nil {
		t.Fatalf("解析: %v", err)
	}

	start, _ := v.StartInstant()
	due, _ := v.DueInstant()
	if !start.Equal(due) {
		t.Error("分钟型开始与截止应为同一时刻")
	}
	// UTC 09:30 对应上海 17:30。
	if got := start.In(time.FixedZone("CST", 8*3600)).Format("15:04"); got != "17:30" {
		t.Errorf("时区换算错误，得到 %s", got)
	}
}

func TestDueAcrossDSTUsesLocalMidnight(t *testing.T) {
	// 2026-03-08 是美国夏令时开始日。若用「加 24 小时」计算次零点，
	// 会得到 01:00 而不是 00:00。
	v, err := Parse(KindDate, "2026-03-08", "", "America/New_York")
	if err != nil {
		t.Fatalf("解析: %v", err)
	}
	due, err := v.DueInstant()
	if err != nil {
		t.Fatalf("取截止时刻: %v", err)
	}
	loc, _ := time.LoadLocation("America/New_York")
	local := due.In(loc)
	if local.Hour() != 0 || local.Minute() != 0 {
		t.Errorf("夏令时切换日的截止应为本地零点，得到 %s", local.Format(time.RFC3339))
	}
	if got := local.Format("2006-01-02"); got != "2026-03-09" {
		t.Errorf("次日日期应为 2026-03-09，得到 %s", got)
	}
}

func TestParseRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		kind Kind
		date string
		at   string
		tz   string
	}{
		{"日期格式错误", KindDate, "2026/11/27", "", "Asia/Shanghai"},
		{"日期为空", KindDate, "", "", "Asia/Shanghai"},
		{"时间戳格式错误", KindDateTime, "", "2026-11-27 09:30", "Asia/Shanghai"},
		{"时间戳为空", KindDateTime, "", "", "Asia/Shanghai"},
		{"时区无效", KindDate, "2026-11-27", "", "Mars/Olympus"},
		{"精度未知", Kind("week"), "2026-11-27", "", "Asia/Shanghai"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse(c.kind, c.date, c.at, c.tz); err == nil {
				t.Error("应拒绝非法输入")
			}
		})
	}
}

func TestValueRoundTripsThroughDatabase(t *testing.T) {
	orig, err := Parse(KindDateTime, "", "2026-11-27T01:30:00Z", "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}

	dbv, err := orig.Value()
	if err != nil {
		t.Fatalf("转 DB 值: %v", err)
	}

	var restored Value
	if err := restored.Scan(dbv); err != nil {
		t.Fatalf("从 DB 读取: %v", err)
	}
	if !restored.Equal(orig) {
		t.Errorf("往返后不一致: %+v -> %+v", orig, restored)
	}
}

func TestZeroValueRoundTripsAsNull(t *testing.T) {
	var v Value
	dbv, err := v.Value()
	if err != nil {
		t.Fatal(err)
	}
	if dbv != nil {
		t.Errorf("空值应写为 NULL，得到 %v", dbv)
	}

	encoded, _ := json.Marshal(v)
	if string(encoded) != "null" {
		t.Errorf("空值应序列化为 null，得到 %s", encoded)
	}

	var restored Value
	if err := restored.Scan(nil); err != nil {
		t.Fatalf("读取 NULL: %v", err)
	}
	if !restored.IsZero() {
		t.Error("NULL 应还原为空值")
	}
}

func TestLocalDateAndToday(t *testing.T) {
	// UTC 2026-11-27 20:00 在上海已是 11 月 28 日。
	instant := time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)
	if got := LocalDate(instant, "Asia/Shanghai"); got != "2026-11-28" {
		t.Errorf("上海本地日期应为 2026-11-28，得到 %s", got)
	}
	if got := LocalDate(instant, "UTC"); got != "2026-11-27" {
		t.Errorf("UTC 本地日期应为 2026-11-27，得到 %s", got)
	}

	today := TodayIn("Asia/Shanghai")
	if _, err := time.Parse("2006-01-02", today); err != nil {
		t.Errorf("今天的格式不正确: %s", today)
	}
}
