package api

import "testing"

func TestAgingFacadeQueuePromotion(t *testing.T) {
	q := NewPriorityQueue(CeilingAgingConfig(0.05, 10))
	q.Push(AgingItem{ID: "L", Class: "low", Priority: 1, EnqueuedAt: 0})
	q.Push(AgingItem{ID: "H", Class: "high", Priority: 10, EnqueuedAt: 7200})
	if got := q.Pop(7200).ID; got != "L" {
		t.Fatalf("api 门面老化晋升裁决异常：got %s", got)
	}
}

func TestAgingFacadeAnalysis(t *testing.T) {
	s := DefaultAgingSpec()
	alphas := []float64{0.0025, 0.003, 0.005, 0.015}
	rep := AnalyzeAgingRange(s, alphas, 0.20, 0.60, 0.005)
	if !rep.Feasible {
		t.Fatalf("api 门面区间分析应可行：%s", rep.Note)
	}
	if rep.HeadlineRatio < 3 {
		t.Fatalf("六倍量级对照异常：ratio=%.2f", rep.HeadlineRatio)
	}

	mon := NewAgingMonitor(s.StarveThreshold, s.StarveThreshold)
	q := NewPriorityQueue(AgingConfig{})
	it := q.Push(AgingItem{ID: "old", Class: "low", Priority: 1, EnqueuedAt: 0})
	mon.ObserveSubmit(it)
	if fresh := mon.Scan(s.StarveThreshold, q); len(fresh) != 1 {
		t.Fatalf("监控应产出 1 条饥饿告警，got %d", len(fresh))
	}
	if body := mon.RenderPrometheus(); len(body) == 0 {
		t.Fatal("Prometheus 输出不应为空")
	}

	demo := AgingCapDemoRows(0.05, 7200)
	if len(demo) != 1 || !demo[0].InversionAvoided {
		t.Fatal("上限对照演示结果异常")
	}
}
