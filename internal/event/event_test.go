package event_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
	"github.com/dreamstation625/ToDoListCloud/internal/event"
)

func newStore(t *testing.T) *event.Store {
	t.Helper()
	dir := t.TempDir()
	pools, err := db.Open(db.Options{Path: filepath.Join(dir, "app.sqlite"), ReadConns: 2})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })

	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:      filepath.Join(dir, "app.sqlite"),
		SnapshotDir: filepath.Join(dir, "snapshots"),
		AppVersion:  "test",
	}); err != nil {
		t.Fatalf("迁移: %v", err)
	}
	return event.NewStore(pools)
}

// 全天日程：只给开始日期时应自动落成一天，结束日期为次日。
func TestCreateAllDayDefaultsToSingleDay(t *testing.T) {
	s := newStore(t)

	e, err := s.Create(event.Input{
		Title:     "项目评审",
		AllDay:    true,
		StartDate: "2026-11-27",
	})
	if err != nil {
		t.Fatalf("新建全天日程: %v", err)
	}
	if !e.AllDay {
		t.Fatal("应为全天日程")
	}
	if e.EndDate == nil || *e.EndDate != "2026-11-28" {
		t.Fatalf("结束日期应为次日 2026-11-28，得到 %v", e.EndDate)
	}
	if e.StartAt != nil || e.EndAt != nil {
		t.Fatal("全天日程不应带时刻字段")
	}
	if e.TimeZone != event.DefaultTimeZone {
		t.Fatalf("时区应取缺省值，得到 %q", e.TimeZone)
	}
}

// 跨日全天日程：27 到 29 表示 27、28 两天。
func TestCreateAllDaySpan(t *testing.T) {
	s := newStore(t)

	e, err := s.Create(event.Input{
		Title:     "季度演练",
		AllDay:    true,
		StartDate: "2026-11-27",
		EndDate:   "2026-11-29",
	})
	if err != nil {
		t.Fatalf("新建跨日日程: %v", err)
	}
	if *e.EndDate != "2026-11-29" {
		t.Fatalf("结束日期不应被改写，得到 %q", *e.EndDate)
	}

	b, err := e.Bounds()
	if err != nil {
		t.Fatalf("计算边界: %v", err)
	}
	if got := b.End.Sub(b.Start); got != 48*time.Hour {
		t.Fatalf("跨度应为 48 小时，得到 %v", got)
	}
}

// 结束日期不晚于开始日期要报错，而不是静默成一个空日程。
func TestCreateAllDayRejectsEmptyRange(t *testing.T) {
	s := newStore(t)

	for _, end := range []string{"2026-11-27", "2026-11-20"} {
		_, err := s.Create(event.Input{
			Title:     "评审",
			AllDay:    true,
			StartDate: "2026-11-27",
			EndDate:   end,
		})
		if err == nil {
			t.Fatalf("结束日期 %s 应被拒绝", end)
		}
		if code := apierr.CodeOf(err); code != apierr.InvalidArgument {
			t.Fatalf("错误码应为 invalid_argument，得到 %s", code)
		}
	}
}

// 定时日程：结束早于开始应报错；只给开始时间时按零长存。
func TestCreateTimed(t *testing.T) {
	s := newStore(t)

	e, err := s.Create(event.Input{
		Title:   "周会",
		StartAt: "2026-11-27T02:00:00Z",
		EndAt:   "2026-11-27T03:00:00Z",
	})
	if err != nil {
		t.Fatalf("新建定时日程: %v", err)
	}
	if e.StartDate != nil || e.EndDate != nil {
		t.Fatal("定时日程不应带日期字段")
	}

	_, err = s.Create(event.Input{
		Title:   "倒着开的会",
		StartAt: "2026-11-27T03:00:00Z",
		EndAt:   "2026-11-27T02:00:00Z",
	})
	if code := apierr.CodeOf(err); code != apierr.InvalidArgument {
		t.Fatalf("倒序区间应报 invalid_argument，得到 %v", err)
	}

	// 只有开始时间：结束时间落成同一个时刻，Bounds 会给 1 秒宽限。
	open, err := s.Create(event.Input{
		Title:   "待定结束",
		StartAt: "2026-11-28T02:00:00Z",
	})
	if err != nil {
		t.Fatalf("新建单端日程: %v", err)
	}
	b, err := open.Bounds()
	if err != nil {
		t.Fatalf("计算边界: %v", err)
	}
	if !b.End.After(b.Start) {
		t.Fatal("零长日程应有一个正宽度，否则永远查不出来")
	}
}

func TestCreateRejectsEmptyTitleAndBadZone(t *testing.T) {
	s := newStore(t)

	_, err := s.Create(event.Input{AllDay: true, StartDate: "2026-11-27"})
	if code := apierr.CodeOf(err); code != apierr.InvalidArgument {
		t.Fatalf("空标题应报 invalid_argument，得到 %v", err)
	}

	_, err = s.Create(event.Input{
		Title: "x", AllDay: true, StartDate: "2026-11-27", TimeZone: "Mars/Olympus",
	})
	if code := apierr.CodeOf(err); code != apierr.InvalidArgument {
		t.Fatalf("非法时区应报 invalid_argument，得到 %v", err)
	}
}

// 窗口查询：左闭右开，首尾相接不算命中。
func TestInWindowHalfOpen(t *testing.T) {
	s := newStore(t)

	// 11-27 全天（区间 [27 00:00, 28 00:00)）。
	if _, err := s.Create(event.Input{
		Title: "一天活动", AllDay: true, StartDate: "2026-11-27",
	}); err != nil {
		t.Fatal(err)
	}
	// 11-28 09:00–10:00 定时。
	if _, err := s.Create(event.Input{
		Title:   "次日会议",
		StartAt: "2026-11-28T01:00:00Z",
		EndAt:   "2026-11-28T02:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")

	// 只看 27 日：应只命中全天那条。
	from := time.Date(2026, 11, 27, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 0, 1)
	got, err := s.InWindow(event.WindowQuery{From: from, To: to})
	if err != nil {
		t.Fatalf("查询窗口: %v", err)
	}
	if len(got) != 1 || got[0].Title != "一天活动" {
		t.Fatalf("27 日应只命中全天活动，得到 %d 条", len(got))
	}

	// 28 日窗口：全天那条已经在结束边界上被排除，只剩会议。
	from28 := to
	to28 := from28.AddDate(0, 0, 1)
	got, err = s.InWindow(event.WindowQuery{From: from28, To: to28})
	if err != nil {
		t.Fatalf("查询窗口: %v", err)
	}
	if len(got) != 1 || got[0].Title != "次日会议" {
		t.Fatalf("28 日应只命中会议，得到 %d 条", len(got))
	}
}

// 跨日日程在中间那一天也要出现——这正是「今天日程」需要的语义。
func TestInWindowCrossDay(t *testing.T) {
	s := newStore(t)

	if _, err := s.Create(event.Input{
		Title: "两天演练", AllDay: true, StartDate: "2026-11-27", EndDate: "2026-11-29",
	}); err != nil {
		t.Fatal(err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	for _, day := range []int{27, 28} {
		from := time.Date(2026, 11, day, 0, 0, 0, 0, loc)
		got, err := s.InWindow(event.WindowQuery{From: from, To: from.AddDate(0, 0, 1)})
		if err != nil {
			t.Fatalf("查询 %d 日: %v", day, err)
		}
		if len(got) != 1 {
			t.Fatalf("%d 日应命中跨日日程，得到 %d 条", day, len(got))
		}
	}

	// 29 日不在区间内。
	from := time.Date(2026, 11, 29, 0, 0, 0, 0, loc)
	got, err := s.InWindow(event.WindowQuery{From: from, To: from.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("29 日不应命中，得到 %d 条", len(got))
	}
}

// 时区按记录自己的时区解释：UTC 建的日程在上海时区仍落在同一天。
func TestBoundsUsesRecordTimeZone(t *testing.T) {
	s := newStore(t)

	// 纽约时间 11-27 20:00 = UTC 11-28 01:00。若按上海解释会落到 28 日。
	e, err := s.Create(event.Input{
		Title:    "纽约晚间通话",
		StartAt:  "2026-11-28T01:00:00Z",
		EndAt:    "2026-11-28T02:00:00Z",
		TimeZone: "America/New_York",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Bounds()
	if err != nil {
		t.Fatal(err)
	}
	ny, _ := time.LoadLocation("America/New_York")
	if got := b.Start.In(ny).Format("2006-01-02 15:04"); got != "2026-11-27 20:00" {
		t.Fatalf("应按记录时区显示为 11-27 20:00，得到 %s", got)
	}
}

// 更新与删除都要求版本匹配。
func TestUpdateAndDeleteVersion(t *testing.T) {
	s := newStore(t)

	e, err := s.Create(event.Input{
		Title: "待改", AllDay: true, StartDate: "2026-11-27",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 版本不符。
	if _, err := s.Update(e.ID, event.Input{
		Title: "改标题", AllDay: true, StartDate: "2026-11-27",
	}, e.Version+5); apierr.CodeOf(err) != apierr.VersionConflict {
		t.Fatalf("版本不符应报 409，得到 %v", err)
	}

	updated, err := s.Update(e.ID, event.Input{
		Title: "已改", AllDay: false,
		StartAt: "2026-11-27T02:00:00Z", EndAt: "2026-11-27T03:00:00Z",
	}, e.Version)
	if err != nil {
		t.Fatalf("更新: %v", err)
	}
	if updated.Title != "已改" || updated.AllDay {
		t.Fatalf("更新未生效: %+v", updated)
	}
	// 换精度时旧字段必须被清干净。
	if updated.StartDate != nil || updated.EndDate != nil {
		t.Fatal("改成定时后不应残留日期字段")
	}
	if updated.Version != e.Version+1 {
		t.Fatalf("版本应自增到 %d，得到 %d", e.Version+1, updated.Version)
	}

	if err := s.Delete(e.ID, e.Version); apierr.CodeOf(err) != apierr.VersionConflict {
		t.Fatalf("用旧版本删除应报 409，得到 %v", err)
	}
	if err := s.Delete(e.ID, updated.Version); err != nil {
		t.Fatalf("删除: %v", err)
	}
	if _, err := s.Get(e.ID); apierr.CodeOf(err) != apierr.NotFound {
		t.Fatalf("删除后应查不到，得到 %v", err)
	}
}

// 夏令时：纽约 3 月的切换日当天只有 23 小时，全天日程仍是「那一天」。
func TestAllDayAcrossDST(t *testing.T) {
	s := newStore(t)

	// 2026-03-08 是美东夏令时开始日。
	e, err := s.Create(event.Input{
		Title: "切换日", AllDay: true, StartDate: "2026-03-08", TimeZone: "America/New_York",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Bounds()
	if err != nil {
		t.Fatal(err)
	}
	if got := b.End.Sub(b.Start); got != 23*time.Hour {
		t.Fatalf("切换日应只有 23 小时，得到 %v", got)
	}
	// 但本地日期仍是完整的一天。
	ny, _ := time.LoadLocation("America/New_York")
	if got := b.Start.In(ny).Format("2006-01-02 15:04"); got != "2026-03-08 00:00" {
		t.Fatalf("应从本地零点开始，得到 %s", got)
	}
	if got := b.End.In(ny).Format("2006-01-02 15:04"); got != "2026-03-09 00:00" {
		t.Fatalf("应到次日本地零点结束，得到 %s", got)
	}
}
