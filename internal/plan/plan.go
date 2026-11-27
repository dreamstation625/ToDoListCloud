// Package plan 定义计划时间的表示与转换规则。
//
// 计划字段有两档精度：日期与分钟。日期型保存 YYYY-MM-DD 加 IANA 时区，
// 分钟型保存 RFC 3339 时间戳加所选时区。两者可以混用，因此不合并成单一时间戳，
// 否则「11 月 27 日完成」会被强行落成某个具体时刻，跨时区时显示偏移。
package plan

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Kind 是精度标记。
type Kind string

const (
	KindDate     Kind = "date"
	KindDateTime Kind = "date_time"
)

// Value 是一个计划时间点。
//
// Date 与 At 互斥：KindDate 时只用 Date，KindDateTime 时只用 At。
// TZ 记录写入时选择的时区，用于回显与截止点计算。
type Value struct {
	Kind Kind   `json:"kind"`
	Date string `json:"date,omitempty"`
	At   string `json:"at,omitempty"`
	TZ   string `json:"timeZone,omitempty"`
}

// Parse 校验并规范化一个计划时间点。
func Parse(kind Kind, date, at, tz string) (Value, error) {
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Value{}, fmt.Errorf("无法识别的时区 %s", tz)
	}

	switch kind {
	case KindDate:
		at = ""
		if date == "" {
			return Value{}, fmt.Errorf("日期型计划时间必须提供日期")
		}
		if _, err := time.ParseInLocation("2006-01-02", date, loc); err != nil {
			return Value{}, fmt.Errorf("日期格式应为 YYYY-MM-DD: %s", date)
		}
		return Value{Kind: KindDate, Date: date, TZ: tz}, nil

	case KindDateTime:
		date = ""
		if at == "" {
			return Value{}, fmt.Errorf("分钟型计划时间必须提供时间戳")
		}
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return Value{}, fmt.Errorf("时间格式应为 RFC 3339: %s", at)
		}
		return Value{Kind: KindDateTime, At: t.UTC().Format(time.RFC3339), TZ: tz}, nil

	default:
		return Value{}, fmt.Errorf("精度只能是 date 或 date_time")
	}
}

// StartInstant 返回计划开始对应的绝对时刻。
// 日期型按当日本地零点解释。
func (v Value) StartInstant() (time.Time, error) {
	return v.instant(false)
}

// DueInstant 返回该时间点作为「截止」时的绝对时刻。
// 日期型按次日本地零点解释：也就是说「11 月 27 日完成」到 11 月 28 日才逾期。
func (v Value) DueInstant() (time.Time, error) {
	return v.instant(true)
}

func (v Value) instant(asDue bool) (time.Time, error) {
	if v.IsZero() {
		return time.Time{}, fmt.Errorf("计划时间为空")
	}
	loc, err := time.LoadLocation(v.TZ)
	if err != nil {
		return time.Time{}, fmt.Errorf("无法识别的时区 %s", v.TZ)
	}

	switch v.Kind {
	case KindDate:
		t, err := time.ParseInLocation("2006-01-02", v.Date, loc)
		if err != nil {
			return time.Time{}, err
		}
		if asDue {
			// 逐日求下一个零点，而不是加 24 小时，
			// 这样夏令时切换日仍然落在本地零点。
			return nextMidnight(t, loc), nil
		}
		return t, nil

	case KindDateTime:
		t, err := time.Parse(time.RFC3339, v.At)
		if err != nil {
			return time.Time{}, err
		}
		return t, nil

	default:
		return time.Time{}, fmt.Errorf("未知精度 %q", v.Kind)
	}
}

// nextMidnight 返回该时刻所在日期的下一个本地零点。
func nextMidnight(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	y, m, d := local.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, loc)
}

// IsZero 判断是否为空值。
func (v Value) IsZero() bool {
	return v.Kind == ""
}

// Equal 比较两个计划时间点是否表示同一时刻与同一精度。
func (v Value) Equal(o Value) bool {
	return v.Kind == o.Kind && v.Date == o.Date && v.At == o.At
}

// String 用于日志和调试。
func (v Value) String() string {
	if v.IsZero() {
		return "<empty>"
	}
	if v.Kind == KindDate {
		return v.Date + "(" + v.TZ + ")"
	}
	return v.At + "(" + v.TZ + ")"
}

// LocalDate 返回该时间点在指定时区下的本地日期。
func LocalDate(t time.Time, tz string) string {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	return t.In(loc).Format("2006-01-02")
}

// TodayIn 返回指定时区的今天。
func TodayIn(tz string) string {
	return LocalDate(time.Now(), tz)
}

// Scan 实现 sql.Scanner，从数据库读取计划时间点。
// 数据库按 kind/date/at/tz 四列存储，这里用 "kind|date|at|tz" 承载。
func (v *Value) Scan(src any) error {
	if src == nil {
		*v = Value{}
		return nil
	}
	s, ok := src.(string)
	if !ok {
		return fmt.Errorf("计划时间字段类型不受支持: %T", src)
	}
	parts := strings.SplitN(s, "|", 4)
	if len(parts) != 4 {
		return fmt.Errorf("计划时间字段格式错误: %q", s)
	}
	if parts[0] == "" {
		*v = Value{}
		return nil
	}
	*v = Value{Kind: Kind(parts[0]), Date: parts[1], At: parts[2], TZ: parts[3]}
	return nil
}

// Value 实现 driver.Valuer。
func (v Value) Value() (driver.Value, error) {
	if v.IsZero() {
		return nil, nil
	}
	return strings.Join([]string{string(v.Kind), v.Date, v.At, v.TZ}, "|"), nil
}

// MarshalJSON 输出结构化对象，空值为 null。
func (v Value) MarshalJSON() ([]byte, error) {
	if v.IsZero() {
		return []byte("null"), nil
	}
	type alias Value
	return json.Marshal(alias(v))
}

// UnmarshalJSON 读取结构化对象，null 视为空。
func (v *Value) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*v = Value{}
		return nil
	}
	type alias Value
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*v = Value(a)
	return nil
}
