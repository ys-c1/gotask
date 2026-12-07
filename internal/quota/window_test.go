package quota

import "testing"

func TestDefaultCalendarWindowAndPeak(t *testing.T) {
	cal := DefaultBusinessCalendar()
	cases := []struct {
		name string
		at   Clock
		want bool
	}{
		{"周一早高峰10:30禁动", Clock{Day: 1, Minute: 10*60 + 30}, false},
		{"周一夜间02:30可动", Clock{Day: 1, Minute: 2*60 + 30}, true},
		{"周二夜间04:59可动", Clock{Day: 2, Minute: 4*60 + 59}, true},
		{"周一05:00窗口边界外", Clock{Day: 1, Minute: 5 * 60}, false},
		{"周一午间12:30可动", Clock{Day: 1, Minute: 12*60 + 30}, true},
		{"周一12:00整午间窗起点", Clock{Day: 1, Minute: 12 * 60}, true},
		{"周一13:00整午间窗结束", Clock{Day: 1, Minute: 13 * 60}, false},
		{"周一晚高峰16:00禁动", Clock{Day: 1, Minute: 16 * 60}, false},
		{"周一18:30高峰后但无窗口", Clock{Day: 1, Minute: 18*60 + 30}, false},
		{"周六15:00周末窗可动", Clock{Day: 6, Minute: 15 * 60}, true},
		{"周日10:00周末窗起点", Clock{Day: 7, Minute: 10 * 60}, true},
		{"周六03:00不在任何窗口", Clock{Day: 6, Minute: 3 * 60}, false},
		{"周日18:00周末窗结束边界", Clock{Day: 7, Minute: 18 * 60}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cal.Allows(tc.at); got != tc.want {
				t.Fatalf("Allows(%s)=%v， want %v；原因：%s", tc.at, got, tc.want, cal.DenyReason(tc.at))
			}
		})
	}
}

func TestNextAllowedSkipsPeakAndJumpsDay(t *testing.T) {
	cal := DefaultBusinessCalendar()
	// 周一 10:30（早高峰内）之后的第一个允许时刻是当天 12:00 午间窗起点。
	got, ok := cal.NextAllowed(Clock{Day: 1, Minute: 10*60 + 30})
	if !ok || got != (Clock{Day: 1, Minute: 12 * 60}) {
		t.Fatalf("周一10:30 后下一允许时刻=%s ok=%v， want 周一 12:00", got, ok)
	}
	// 周一 13:30（午间窗已过、晚高峰未到？13:30 不在高峰[14,18)，但也不在窗口）
	// 下一个允许时刻是周二 02:00 夜间窗起点。
	got, ok = cal.NextAllowed(Clock{Day: 1, Minute: 13*60 + 30})
	if !ok || got != (Clock{Day: 2, Minute: 2 * 60}) {
		t.Fatalf("周一13:30 后下一允许时刻=%s ok=%v， want 周二 02:00", got, ok)
	}
	// 周五 19:00 之后：周末窗周六 10:00。
	got, ok = cal.NextAllowed(Clock{Day: 5, Minute: 19 * 60})
	if !ok || got != (Clock{Day: 6, Minute: 10 * 60}) {
		t.Fatalf("周五19:00 后下一允许时刻=%s ok=%v， want 周六 10:00", got, ok)
	}
}

func TestClockAddMinuteWeekWrap(t *testing.T) {
	c := Clock{Day: 7, Minute: 23*60 + 59}.AddMinute(1)
	if c != (Clock{Day: 1, Minute: 0}) {
		t.Fatalf("跨周滚动错误：%+v", c)
	}
	if got := (Clock{Day: 1, Minute: 630}).String(); got != "周一 10:30" {
		t.Fatalf("时钟渲染错误：%s", got)
	}
}
