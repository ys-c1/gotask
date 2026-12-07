package report

import (
	"strings"
	"testing"
	"time"

	"gotask/internal/schedule"
)

// 两版摊开核对：朴素本地版（不处理跳变）与 UTC 版各算一遍，
// 并给出跳变日窗口口径的合计占比。
func TestSplitAndNaive(t *testing.T) {
	for _, tc := range []struct {
		zone string
		hour int
		min  int
	}{
		{"Europe/Berlin", 2, 30},
		{"America/New_York", 1, 30},
		{"Australia/Sydney", 2, 30},
		{"Asia/Shanghai", 2, 30},
	} {
		cs, err := Year(tc.zone, tc.hour, tc.min, 2026)
		if err != nil {
			t.Fatal(err)
		}
		naive, err := CountNaive(schedule.Spec{Zone: tc.zone, Hour: tc.hour, Min: tc.min}, 2026)
		if err != nil {
			t.Fatal(err)
		}
		naive.Version = "按本地(不处理跳变)"
		t.Logf("%s %02d:%02d", tc.zone, tc.hour, tc.min)
		for _, l := range Lines(cs) {
			t.Logf("  %s", l)
		}
		t.Logf("  %s", NaiveLines(naive))
	}
}

// 窗口口径：凌晨 0–5 点每半小时，秋季跳变日漏跑+重跑 = 2/12 = 16.7%。
func TestNaiveWindow(t *testing.T) {
	sp := schedule.Spec{Zone: "Europe/Berlin", Times: schedule.HalfHours(0, 5)}
	e, err := schedule.Expose(sp, time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	got := float64(len(e.Missing)+len(e.Duplicated)) / float64(e.Planned) * 100
	if got < 16 || got > 17 {
		t.Fatalf("窗口口径应约一成七，实为 %.1f%%（漏跑 %d，重跑 %d，计划 %d）",
			got, len(e.Missing), len(e.Duplicated), e.Planned)
	}
}

func TestJumpLine(t *testing.T) {
	r, err := schedule.AuditYear(schedule.Spec{Zone: "Europe/Berlin", Hour: 2, Min: 30}, 2026)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.JumpDays {
		if l := JumpLine(f); !strings.Contains(l, "跳过") || !strings.Contains(l, "重跑") {
			t.Fatalf("跳变日应能对账：%s", l)
		}
	}
}
