package schedule

import (
	"testing"
)

// 两版摊开：按本地存储 vs 按 UTC 存储，核对漏跑与重跑条数。
//
// 全年占比很小是正常的；跳变日窗口口径（见 window_test.go）才会到一成七。
func TestTwoVersionsSplit(t *testing.T) {
	for _, tc := range []struct {
		zone string
		h, m int
	}{
		{"America/New_York", 2, 30},
		{"America/New_York", 1, 30},
		{"Europe/Berlin", 2, 30},
		{"Australia/Sydney", 2, 30},
		{"Pacific/Auckland", 2, 30},
		{"Asia/Shanghai", 2, 30},
	} {
		local, err := AuditYear(Spec{Zone: tc.zone, Hour: tc.h, Min: tc.m}, 2026)
		if err != nil {
			t.Fatal(err)
		}
		utc, err := AuditYear(Spec{Zone: "UTC", Hour: tc.h, Min: tc.m}, 2026)
		if err != nil {
			t.Fatal(err)
		}
		total := local.Affected + utc.Affected
		t.Logf("%s %02d:%02d 本地漏跑 %d 重跑 %d；UTC 版漏跑 %d 重跑 %d；两版合计 %d，占全年 %.2f%%",
			tc.zone, tc.h, tc.m, local.Missed, local.Repeated, utc.Missed, utc.Repeated, total, local.Ratio()*100)
	}
}
