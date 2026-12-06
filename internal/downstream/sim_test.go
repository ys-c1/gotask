package downstream

import "testing"

// 饱和场景：100 worker、下游每 tick 只放 20、每 tick 到达 100。
func saturatedConfig() Config {
	return Config{Workers: 100, Quota: 20, Arrival: 100, Ticks: 200, Service: 1}
}

func TestLinkedNeverRejected(t *testing.T) {
	m := Run(func() Config {
		c := saturatedConfig()
		c.Link = true
		return c
	}())
	if m.Concurrency != 20 {
		t.Fatalf("联动有效并发应=20，实得 %d", m.Concurrency)
	}
	if m.Rejected != 0 {
		t.Fatalf("联动版打回应为 0，实得 %d（占比 %.4f）", m.Rejected, m.RejectRatio())
	}
	if m.MaxInflight > 20 {
		t.Fatalf("联动版在途数不得超过配额，峰值=%d", m.MaxInflight)
	}
	if m.Accepted != m.Attempts {
		t.Fatalf("零打回时成功数应等于尝试数：%d vs %d", m.Accepted, m.Attempts)
	}
}

func TestUnlinkedRejects(t *testing.T) {
	m := Run(func() Config {
		c := saturatedConfig()
		c.Link = false
		return c
	}())
	if m.Concurrency != 100 {
		t.Fatalf("不联动有效并发应=worker=100，实得 %d", m.Concurrency)
	}
	if m.Rejected == 0 {
		t.Fatal("不联动版必然出现限流打回")
	}
	// 稳态每 tick 尝试 100、放行 20、打回 80，打回占比 0.8。
	if r := m.RejectRatio(); r < 0.79 || r > 0.81 {
		t.Fatalf("打回占比应约 0.8，实得 %.4f", r)
	}
	if m.MaxInflight != 100 {
		t.Fatalf("不联动在途峰值应=worker 100，实得 %d", m.MaxInflight)
	}
}

func TestSameThroughputFewerAttempts(t *testing.T) {
	linked, unlinked := Compare(saturatedConfig())
	// 两版下游都只放 20/tick，稳态吞吐一致；联动版靠少发请求避免打回。
	if linked.Accepted != unlinked.Accepted {
		t.Fatalf("两版成功吞吐应一致：%d vs %d", linked.Accepted, unlinked.Accepted)
	}
	if linked.Attempts >= unlinked.Attempts {
		t.Fatalf("联动版尝试数应显著更少：%d vs %d", linked.Attempts, unlinked.Attempts)
	}
	if unlinked.RejectRatio()-linked.RejectRatio() < 0.5 {
		t.Fatalf("两版打回占比差应很大：%.4f vs %.4f",
			linked.RejectRatio(), unlinked.RejectRatio())
	}
}

// TestRejectRatioOneThird 复现“打回占比约三分之一”的工况：
// 每 tick 尝试 30、配额 20，则打回 10，占比 10/30 ≈ 0.333。
func TestRejectRatioOneThird(t *testing.T) {
	// worker=30、到达=30、不联动 => 稳态在途 30、打回 10。
	c := Config{Workers: 30, Quota: 20, Arrival: 30, Ticks: 300, Service: 1, Link: false}
	m := Run(c)
	if r := m.RejectRatio(); r < 0.32 || r > 0.34 {
		t.Fatalf("打回占比应约 1/3，实得 %.4f", r)
	}
	// 同样到达率改成联动：有效并发=20，打回归零。
	c.Link = true
	linked := Run(c)
	if linked.Rejected != 0 {
		t.Fatalf("联动版打回应为 0，实得 %d", linked.Rejected)
	}
}

// TestUsableRange 扫并发度，配额固定 20，验证可用区间 [1,20]：
// 区间内零打回、吞吐随并发度线性上升；越过 20 后吞吐封顶、打回随并发度上升。
func TestUsableRange(t *testing.T) {
	const quota, arrival, ticks, service = 20, 100, 200, 1
	type row struct {
		concurrency int
		accepted    int
		rejected    int
		ratio       float64
	}
	var rows []row
	for c := 1; c <= 40; c++ {
		// worker 直接取并发度；Link=false 让有效并发=worker，便于逐点扫描。
		m := Run(Config{Workers: c, Quota: quota, Arrival: arrival, Ticks: ticks, Service: service})
		rows = append(rows, row{c, m.Accepted, m.Rejected, m.RejectRatio()})
	}

	for _, r := range rows {
		if r.concurrency <= quota && r.rejected != 0 {
			t.Fatalf("并发度 %d 在配额内不应有打回，实得 %d", r.concurrency, r.rejected)
		}
		if r.concurrency > quota && r.rejected == 0 {
			t.Fatalf("并发度 %d 超过配额必然打回", r.concurrency)
		}
	}

	// 区间左端点 c=1：吞吐最低。
	lo := rows[0]
	// 区间右端点 c=20：吞吐达到配额上限，且仍是零打回的最后一个点。
	edge := rows[quota-1]
	// 越界点 c=21：吞吐不再增长，开始出现打回。
	over := rows[quota]

	if lo.accepted != ticks*1 {
		t.Fatalf("左端 c=1 吞吐应=每 tick 1，实得 %d", lo.accepted)
	}
	if edge.accepted != ticks*quota {
		t.Fatalf("右端 c=20 吞吐应顶到配额 %d/tick，实得 %d", quota, edge.accepted)
	}
	if edge.rejected != 0 {
		t.Fatalf("右端 c=20 仍应零打回，实得 %d", edge.rejected)
	}
	if over.accepted != edge.accepted {
		t.Fatalf("越过配额后吞吐不应再涨：%d vs %d", over.accepted, edge.accepted)
	}
	if over.rejected <= 0 {
		t.Fatal("c=21 应已出现打回")
	}

	// 区间两端吞吐差：右端比左端多 (quota-1)*ticks；打回占比两端都为 0。
	if got := edge.accepted - lo.accepted; got != (quota-1)*ticks {
		t.Fatalf("区间两端吞吐差应为 %d，实得 %d", (quota-1)*ticks, got)
	}
	if lo.ratio != 0 || edge.ratio != 0 {
		t.Fatalf("可用区间两端打回占比都应为 0：%.4f vs %.4f", lo.ratio, edge.ratio)
	}
}

func TestMetricsHelpers(t *testing.T) {
	var m Metrics
	if m.RejectRatio() != 0 || m.Throughput(10) != 0 {
		t.Fatal("零值指标的辅助函数应安全返回 0")
	}
	m = Metrics{Accepted: 20, Rejected: 10, Attempts: 30}
	if r := m.RejectRatio(); r < 0.333 || r > 0.334 {
		t.Fatalf("打回占比应=1/3，实得 %.4f", r)
	}
	if tp := m.Throughput(5); tp != 4 {
		t.Fatalf("吞吐应=4/tick，实得 %.2f", tp)
	}
}
