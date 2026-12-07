package schedule

import (
	"testing"
	"time"
)

// “一成七”的核对口径：春季跳变日漏跑 2 条（不存在读数的整点与半点），
// 秋季跳变日重跑 2 条（重复读数的整点与半点），合计 4 条；
// 两天各 12 轮，合计 24 条计划，4/24 = 16.7%。
//
// 也就是说，用户看到的一成七是“两个跳变日合计”的窗口口径，
// 不是全年 365 天的口径（全年会摊薄到 0.5% 以下）。
func TestSeventeenPercentWindow(t *testing.T) {
	sp := Spec{Zone: "Europe/Berlin", Times: HalfHours(0, 5)}
	var affected, planned int
	for _, d := range []time.Time{
		time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
	} {
		dp, err := PlanDay(sp, d)
		if err != nil {
			t.Fatal(err)
		}
		planned += len(sp.Times)
		for _, s := range dp.Slots {
			if s.Skip || s.Kind == KindFallSecond {
				affected++
			}
		}
	}
	got := float64(affected) / float64(planned) * 100
	if got < 16 || got > 17 {
		t.Fatalf("跳变日窗口应约一成七，实为 %.1f%%（%d/%d）", got, affected, planned)
	}
	t.Logf("两个跳变日：漏跑+重跑 %d 条 / 计划 %d 条 = %.1f%%", affected, planned, got)
}

// 同一口径下，上海没有夏令时，任何两天都不受影响。
func TestWindowNoDST(t *testing.T) {
	sp := Spec{Zone: "Asia/Shanghai", Times: HalfHours(0, 5)}
	affected := 0
	for _, d := range []time.Time{
		time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
	} {
		dp, err := PlanDay(sp, d)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range dp.Slots {
			if s.Skip || s.Kind == KindFallSecond {
				affected++
			}
		}
	}
	if affected != 0 {
		t.Fatalf("固定时区不应受影响，实为 %d", affected)
	}
}
