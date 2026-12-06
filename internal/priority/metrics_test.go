package priority

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMonitorStarvationScanCooldownAndStats(t *testing.T) {
	m := NewMonitor(100, 100) // 饥饿阈值 100s，同组冷却 100s
	q := New(Config{})
	it := q.Push(Item{ID: "L1", Class: "low", Priority: 1, EnqueuedAt: 0})
	m.ObserveSubmit(it)

	if fresh := m.Scan(50, q); len(fresh) != 0 {
		t.Fatalf("未达阈值不应告警，got %d", len(fresh))
	}
	fresh := m.Scan(100, q)
	if len(fresh) != 1 {
		t.Fatalf("达到阈值应产生 1 条告警，got %d", len(fresh))
	}
	a := fresh[0]
	if a.Kind != AlertStarvation || a.ID != "L1" || a.Wait != 100 || a.Threshold != 100 {
		t.Fatalf("告警内容不对：%+v", a)
	}
	// 冷却期内不重复告警。
	if fresh := m.Scan(150, q); len(fresh) != 0 {
		t.Fatalf("冷却期内不应重复告警，got %d", len(fresh))
	}
	// 越过冷却后再次扫描仍积压则再告。
	if fresh := m.Scan(201, q); len(fresh) != 1 {
		t.Fatalf("冷却结束后应再次告警，got %d", len(fresh))
	}

	popped := q.Pop(200)
	m.ObservePop(popped, 200, 200, 1.0) // score=base=1，老化未生效

	snap := m.Snapshot(200)
	st := snap.Stats["low"]
	if st == nil {
		t.Fatal("应有 low 分组统计")
	}
	if st.Submitted != 1 || st.Served != 1 || st.WaitSum != 200 || st.WaitMax != 200 {
		t.Fatalf("累计统计不对：%+v", st)
	}
	if st.Starved != 1 {
		t.Fatalf("等待 200s 应计 1 次饥饿，got %d", st.Starved)
	}
	if st.Aged != 0 {
		t.Fatalf("有效分等于基础分不应计老化生效，got %d", st.Aged)
	}
	if snap.AlertCnt != 2 {
		t.Fatalf("告警总数应为 2，got %d", snap.AlertCnt)
	}
}

func TestMonitorObservePopCountsAged(t *testing.T) {
	m := NewMonitor(3600, 3600)
	it := &Item{ID: "L", Class: "low", Priority: 1}
	m.ObservePop(it, 1800, 1800, 7.0) // 老化分 7 > 基础 1，但未达饥饿线
	snap := m.Snapshot(1800)
	st := snap.Stats["low"]
	if st.Aged != 1 || st.Starved != 0 || st.Served != 1 {
		t.Fatalf("老化计数不对：%+v", st)
	}
	if got := st.MeanWait(); !approxFloat(got, 1800, 1e-9) {
		t.Fatalf("平均等待不对：%v", got)
	}
}

func TestMonitorSinkPrometheusAndHandler(t *testing.T) {
	var sinks []Alert
	m := NewMonitor(60, 60)
	m.SetSink(func(a Alert) { sinks = append(sinks, a) })

	q := New(Config{})
	q.Push(Item{ID: "L-x", Class: "low", Priority: 1, EnqueuedAt: 0})
	q.Push(Item{ID: "H-y", Class: "high", Priority: 10, EnqueuedAt: 0})
	m.Scan(61, q) // low 与 high 都等了 61s；阈值 60，两组各告一次

	if len(sinks) != 2 {
		t.Fatalf("sink 应收到 2 条告警，got %d", len(sinks))
	}

	body := m.RenderPrometheus()
	for _, want := range []string{
		"gotask_priority_tasks_submitted_total",
		"gotask_priority_tasks_served_total",
		"gotask_priority_wait_seconds_sum",
		"gotask_priority_wait_seconds_max",
		"gotask_priority_starved_total",
		"gotask_priority_aged_total",
		"gotask_priority_queue_depth",
		"gotask_priority_queue_max_wait_seconds",
		"gotask_priority_starvation_alerts_total 2",
		`class="low"`, `class="high"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Prometheus 输出缺少 %q\n---\n%s", want, body)
		}
	}

	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("/metrics 应返回 200，got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("Content-Type 不对：%s", ct)
	}
	if !strings.Contains(rec.Body.String(), "gotask_priority_starvation_alerts_total 2") {
		t.Fatal("HTTP /metrics 内容不对")
	}
}

func TestMonitorScanClearsEmptyGroupGauges(t *testing.T) {
	m := NewMonitor(10, 10)
	q := New(Config{})
	q.Push(Item{ID: "L", Class: "low", Priority: 1, EnqueuedAt: 0})
	m.Scan(100, q)
	if st := m.Snapshot(100).Stats["low"]; st.QueueDepth != 1 || st.MaxQueueWait != 100 {
		t.Fatalf("积压 gauge 应反映队列：%+v", st)
	}
	q.Pop(100)
	m.Scan(101, q) // 队列已空
	if st := m.Snapshot(101).Stats["low"]; st.QueueDepth != 0 || st.MaxQueueWait != 0 {
		t.Fatalf("队列清空后 gauge 应归零：%+v", st)
	}
}
