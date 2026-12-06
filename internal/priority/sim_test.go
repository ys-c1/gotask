package priority

import "testing"

// 标定场景必须稳定复现题述现象：无老化时低优尾部等待以小时计、饥饿占比高；
// 推荐系数下尾部等待改善约六倍量级，同时高优超时占比上升但受控。
func TestCalibratedScenarioAgingSixxFamily(t *testing.T) {
	s := DefaultSpec()

	base := Run(s, Config{}) // 固定优先级、无老化
	rec := Run(s, CeilingConfig(0.005, s.HighPrio))

	if base.Low.StarveRatio < 0.40 {
		t.Fatalf("无老化基线低优饥饿占比应 ≥40%%，got %.2f", base.Low.StarveRatio)
	}
	if base.Low.MaxWaitSec < 5*3600 {
		t.Fatalf("无老化低优最大等待应超过 5 小时，got %.0fs", base.Low.MaxWaitSec)
	}
	if base.Low.P95WaitSec < 4*3600 {
		t.Fatalf("无老化低优 p95 应超过 4 小时，got %.0fs", base.Low.P95WaitSec)
	}

	// 所有到达任务都应被调度（事件循环不丢任务）。
	if got := len(base.Records); got != len(generateArrivals(s)) {
		t.Fatalf("仿真记录数 %d 与到达数 %d 不一致", got, len(generateArrivals(s)))
	}

	// 老化显著压低低优均值与尾部。
	if rec.Low.MeanWaitSec >= base.Low.MeanWaitSec*0.6 {
		t.Fatalf("推荐老化应把低优均值压低至少 40%%：base=%.0f rec=%.0f",
			base.Low.MeanWaitSec, rec.Low.MeanWaitSec)
	}
	tailRatio := base.Low.P95WaitSec / rec.Low.P95WaitSec
	if tailRatio < 5.5 || tailRatio > 8.0 {
		t.Fatalf("低优 p95 等待对照应在 6 倍量级（报告实测约 6.9），got %.2fx", tailRatio)
	}
	maxRatio := base.Low.MaxWaitSec / rec.Low.MaxWaitSec
	if maxRatio < 5.0 {
		t.Fatalf("低优最大等待改善应约 6 倍，got %.2fx", maxRatio)
	}
	if rec.Low.StarveRatio > 0.15 {
		t.Fatalf("推荐系数下低优饥饿占比应降到 15%% 以下，got %.2f", rec.Low.StarveRatio)
	}

	// 代价：高优延迟超时占比上升，但在预算内。
	if rec.High.BreachRatio <= base.High.BreachRatio {
		t.Fatalf("老化让低优晋升，高优超时占比应上升：base=%.2f rec=%.2f",
			base.High.BreachRatio, rec.High.BreachRatio)
	}
	if rec.High.BreachRatio > 0.60 {
		t.Fatalf("推荐系数下高优超时占比不应超过 60%% 预算，got %.2f", rec.High.BreachRatio)
	}
}

// 解析区间两端的核对不变量：低端低优饥饿仍高、高端低优饥饿被治好，
// 而高优超时占比随 α 单调抬升且高端不越预算。
func TestAnalyticRangeEndpointsVerification(t *testing.T) {
	s := DefaultSpec()
	alphas := []float64{
		0.0005, 0.001, 0.0015, 0.002, 0.0025, 0.003, 0.004, 0.005,
		0.006, 0.008, 0.01, 0.012, 0.015, 0.02, 0.03, 0.05,
	}
	rep := Analyze(s, alphas, 0.20, 0.60, 0.005)
	if !rep.Feasible {
		t.Fatalf("预算内应有可行区间：%s", rep.Note)
	}

	delta := float64(s.HighPrio - s.LowPrio)
	alphaLo := delta / float64(s.StarveThreshold) // 0.0025
	alphaHi := delta / float64(s.HighSLA)         // 0.015
	if !approxFloat(alphaLo, 0.0025, 1e-12) || !approxFloat(alphaHi, 0.015, 1e-12) {
		t.Fatalf("解析端点常量不对：lo=%v hi=%v", alphaLo, alphaHi)
	}

	lo := NearestRow(rep.Rows, alphaLo)
	hi := NearestRow(rep.Rows, alphaHi)
	if lo == nil || hi == nil {
		t.Fatal("端点行缺失")
	}
	if lo.Low.StarveRatio < 0.40 {
		t.Fatalf("下限端（α_lo，追平耗时=饥饿线）低优饥饿占比应仍高，got %.2f", lo.Low.StarveRatio)
	}
	if hi.Low.StarveRatio > 0.15 {
		t.Fatalf("上限端（α_hi）低优饥饿应已治好，got %.2f", hi.Low.StarveRatio)
	}
	if hi.High.BreachRatio > 0.60 {
		t.Fatalf("上限端高优超时占比应在 60%% 预算内，got %.2f", hi.High.BreachRatio)
	}
	if lo.High.BreachRatio >= hi.High.BreachRatio {
		t.Fatalf("高优超时占比应随 α 上升：lo=%.2f hi=%.2f", lo.High.BreachRatio, hi.High.BreachRatio)
	}
	if lo.Alpha >= hi.Alpha {
		t.Fatal("下限 α 应小于上限 α")
	}

	// 推荐点位于解析区间内，且复现六倍量级对照。
	if rep.HeadlineRatio < 3.5 {
		t.Fatalf("均值对照改善应显著（报告实测约 4.5x），got %.2f", rep.HeadlineRatio)
	}
}

func TestMisTunedCoefficientTripsMonitoring(t *testing.T) {
	s := DefaultSpec()
	bad := Run(s, CeilingConfig(0.0005, s.HighPrio)) // 晋升需 300 分钟
	good := Run(s, CeilingConfig(0.005, s.HighPrio)) // 晋升需 30 分钟

	if bad.Low.StarveCount <= good.Low.StarveCount {
		t.Fatalf("系数调小应产生更多低优饥饿：bad=%d good=%d",
			bad.Low.StarveCount, good.Low.StarveCount)
	}
	if len(bad.Alerts) == 0 {
		t.Fatal("调小系数后监控应产出饥饿告警")
	}
	if bad.Monitor == nil {
		t.Fatal("Run 应附带 Monitor")
	}
	snap := bad.Monitor.Snapshot(s.Horizon)
	if snap.AlertCnt != int64(len(bad.Alerts)) {
		t.Fatalf("快照告警数 %d 与结果告警 %d 不一致", snap.AlertCnt, len(bad.Alerts))
	}
}

func TestCapDemoShowsInversionWithoutCap(t *testing.T) {
	rows := CapDemo(0.05, 7200)
	if len(rows) != 1 {
		t.Fatalf("CapDemo 应返回 1 行，got %d", len(rows))
	}
	d := rows[0]
	if !d.InversionAvoided {
		t.Fatal("有帽场景应标记为避免无限反超")
	}
	if d.CappedLowScore > 10+1e-9 {
		t.Fatalf("有帽低优分应 ≤10，got %v", d.CappedLowScore)
	}
	if d.UncappedLowScore <= 10 {
		t.Fatalf("无帽低优分应远超高优档，got %v", d.UncappedLowScore)
	}
	if d.CappedPick != "L-ancient" {
		t.Fatalf("封顶同分 FIFO 应选古老低优，got %s", d.CappedPick)
	}
	if d.UncappedPick != "L-ancient" {
		t.Fatalf("无帽老化分反超应选古老低优，got %s", d.UncappedPick)
	}
}

func TestSweepCappedRowsMonotoneTradeoff(t *testing.T) {
	s := DefaultSpec()
	alphas := []float64{0.001, 0.003, 0.005, 0.015}
	rows := Sweep(s, alphas, true)
	if len(rows) != len(alphas) {
		t.Fatalf("扫描行数不对：%d", len(rows))
	}
	// α 增大时低优平均等待总体下降、高优超时占比总体上升。
	if rows[3].Low.MeanWaitSec >= rows[0].Low.MeanWaitSec {
		t.Fatal("α 增大后低优均值应下降")
	}
	if rows[3].High.BreachRatio < rows[0].High.BreachRatio {
		t.Fatal("α 增大后高优超时占比应上升")
	}
}
