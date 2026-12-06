package priority

import "testing"

// TestSaturatedHighQueueMakesLowWaitUnbounded 复现题述核心因果：
// 高优到达占满服务能力且有早晨积压时，无老化的低优在一天窗口内全部无法
// 启动（等待无界的有限窗口表现）；加入封顶老化后大量低优被晋升到当天启动，
// 最大等待也大幅压缩。
func TestSaturatedHighQueueMakesLowWaitUnbounded(t *testing.T) {
	s := SaturationSpec()

	base := Run(s, Config{})
	aged := Run(s, CeilingConfig(0.005, s.HighPrio))

	baseLowTotal := base.Low.Total
	agedLowTotal := aged.Low.Total
	if baseLowTotal == 0 || baseLowTotal != agedLowTotal {
		t.Fatalf("两类策略的低优任务数应一致且非零：base=%d aged=%d", baseLowTotal, agedLowTotal)
	}
	t.Logf("饱和场景：无老化 low 当天未启动 %d/%d，低优最大等待 %.1fh；老化后当天未启动 %d/%d，低优最大等待 %.2fh",
		base.Low.DayUnstarted, baseLowTotal, base.Low.MaxWaitSec/3600,
		aged.Low.DayUnstarted, agedLowTotal, aged.Low.MaxWaitSec/3600)

	// 无老化：高优持续有货，全部低优在一天内无法启动（无界饥饿的窗口证据）。
	if base.Low.DayUnstarted < baseLowTotal*8/10 {
		t.Fatalf("无老化饱和高优下应至少 80%% 低优当天未启动，got %d/%d",
			base.Low.DayUnstarted, baseLowTotal)
	}
	if base.Low.MaxWaitSec < 20*3600 {
		t.Fatalf("无老化低优最大等待应超过 20h（跨天积压），got %.1fh", base.Low.MaxWaitSec/3600)
	}
	// 老化：当天未启动低优削减一半以上，且最大等待相对基线压缩一半以上。
	if aged.Low.DayUnstarted >= base.Low.DayUnstarted/2 {
		t.Fatalf("封顶老化应把当天未启动低优削减一半以上：base=%d aged=%d",
			base.Low.DayUnstarted, aged.Low.DayUnstarted)
	}
	if aged.Low.MaxWaitSec >= base.Low.MaxWaitSec*0.5 {
		t.Fatalf("老化后低优最大等待应至少压缩一半：base=%.1fh aged=%.1fh",
			base.Low.MaxWaitSec/3600, aged.Low.MaxWaitSec/3600)
	}
}
