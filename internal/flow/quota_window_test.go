package flow

import "testing"

// 一天 24 小时：08:00-20:00 白天配额 20，20:00-次日 08:00 夜间配额 8。
func dayNightTable(t *testing.T) *TimeTable {
	t.Helper()
	tb, err := NewTimeTable([]Window{
		{Start: 0, Quota: 8},   // 夜间
		{Start: 8, Quota: 20},  // 白天
		{Start: 20, Quota: 8},  // 回到夜间
	}, 24)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestTimeTableQuotaAt(t *testing.T) {
	tb := dayNightTable(t)
	cases := []struct {
		hour int
		want int
	}{
		{0, 8},   // 凌晨，夜间
		{7, 8},   // 切换前最后一小时
		{8, 20},  // 白天起点
		{12, 20}, // 正午
		{19, 20}, // 白天最后一小时
		{20, 8},  // 夜间起点
		{23, 8},  // 深夜
		{24, 8},  // 跨天，等价于 hour 0
		{32, 20}, // 次日 08:00
	}
	for _, c := range cases {
		got, err := tb.QuotaAt(c.hour)
		if err != nil || got != c.want {
			t.Fatalf("QuotaAt(%d)=%d err=%v，期望 %d", c.hour, got, err, c.want)
		}
	}
}

func TestTimeTableNextChange(t *testing.T) {
	tb := dayNightTable(t)
	cases := []struct {
		now       int
		wantAt    int
		wantQuota int
	}{
		{0, 8, 20},   // 凌晨等天亮
		{7, 8, 20},
		{8, 20, 8},   // 刚进白天，下一次切换是入夜
		{19, 20, 8},
		{20, 24, 8},  // 入夜后，下一次切换在次日 0 点（仍是夜间 8）
		{23, 24, 8},
		{24, 32, 20}, // 次日凌晨等天亮
	}
	for _, c := range cases {
		at, q, ok := tb.NextChangeAt(c.now)
		if !ok || at != c.wantAt || q != c.wantQuota {
			t.Fatalf("NextChangeAt(%d)=(%d,%d,%v)，期望 (%d,%d,true)",
				c.now, at, q, ok, c.wantAt, c.wantQuota)
		}
	}
}

func TestTimeTableSortsWindows(t *testing.T) {
	// 乱序传入也要能查，构造时自动排序。
	tb, err := NewTimeTable([]Window{
		{Start: 20, Quota: 8},
		{Start: 8, Quota: 20},
		{Start: 0, Quota: 8},
	}, 24)
	if err != nil {
		t.Fatal(err)
	}
	if q, _ := tb.QuotaAt(12); q != 20 {
		t.Fatalf("乱序窗口查表错误：%d", q)
	}
}

func TestTimeTableValidation(t *testing.T) {
	if _, err := NewTimeTable(nil, 24); err == nil {
		t.Fatal("空窗口应报错")
	}
	if _, err := NewTimeTable([]Window{{Start: 0, Quota: 0}}, 24); err == nil {
		t.Fatal("配额非正应报错")
	}
	if _, err := NewTimeTable([]Window{{Start: 24, Quota: 8}}, 24); err == nil {
		t.Fatal("循环窗口起点越界应报错")
	}
	if _, err := NewTimeTable([]Window{
		{Start: 0, Quota: 8}, {Start: 0, Quota: 20},
	}, 24); err == nil {
		t.Fatal("起点重复应报错")
	}
}

func TestTimeTableNonCyclic(t *testing.T) {
	// 不循环的时间轴：一次性活动期配额。
	tb, err := NewTimeTable([]Window{
		{Start: 10, Quota: 5},
		{Start: 30, Quota: 2},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tb.QuotaAt(5); err == nil {
		t.Fatal("早于首个窗口应报错")
	}
	if q, _ := tb.QuotaAt(10); q != 5 {
		t.Fatalf("hour10 应=5，实得 %d", q)
	}
	if q, _ := tb.QuotaAt(29); q != 5 {
		t.Fatalf("hour29 应沿用 5，实得 %d", q)
	}
	if q, _ := tb.QuotaAt(100); q != 2 {
		t.Fatalf("hour100 应=2，实得 %d", q)
	}
	if _, _, ok := tb.NextChangeAt(100); ok {
		t.Fatal("最后窗口之后不应再有切换点")
	}
}
