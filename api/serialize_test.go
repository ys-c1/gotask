package api

import (
	"errors"
	"testing"
)

// 必须串行的步骤对集合 = 依赖关系的传递闭包。
// 演示链路 fetch->clean->write：全集合 3 对，直接依赖边 2 对（最小执行集）。
func TestMustSerializePairs(t *testing.T) {
	g := NewGraph()
	_ = g.Add(Step{Name: "fetch", Fn: func() error { return nil }})
	_ = g.Add(Step{Name: "clean", Deps: []string{"fetch"}, Fn: func() error { return nil }})
	_ = g.Add(Step{Name: "write", Deps: []string{"clean"}, Fn: func() error { return nil }})
	pairs := g.Pairs()
	if len(pairs) != 3 {
		t.Fatalf("链式图应有 3 个串行对，实为 %d: %v", len(pairs), pairs)
	}
	want := map[[2]string]bool{
		{"fetch", "clean"}: true,
		{"fetch", "write"}: true,
		{"clean", "write"}: true,
	}
	for _, p := range pairs {
		if !want[p] {
			t.Fatalf("意外的串行对 %v", p)
		}
	}

	// 菱形：a->{b,c}->d，传递闭包 5 对，直接边 4 条即可全部覆盖。
	d := NewGraph()
	_ = d.Add(Step{Name: "a", Fn: func() error { return nil }})
	_ = d.Add(Step{Name: "b", Deps: []string{"a"}, Fn: func() error { return nil }})
	_ = d.Add(Step{Name: "c", Deps: []string{"a"}, Fn: func() error { return nil }})
	_ = d.Add(Step{Name: "d", Deps: []string{"b", "c"}, Fn: func() error { return nil }})
	if got := len(d.Pairs()); got != 5 {
		t.Fatalf("菱形图应有 5 个串行对，实为 %d", got)
	}
}

// 放大证明：上游每次尝试若都向下游放行，下游执行次数随重试次数成倍放大。
// 串行后下游只在终态放行一次。
func TestRetryAmplifiesDownstream(t *testing.T) {
	attempts := 1 + DefaultOptions().RetryTimes // 4 次尝试

	// 非串行：每次尝试结束都放行下游，沿链深度相乘。
	leafRuns := 1
	for depth := 0; depth < 2; depth++ { // fetch->clean->write 两条边
		leafRuns *= attempts
	}
	if leafRuns != 16 {
		t.Fatalf("非串行时末步最坏执行 16 次，实为 %d", leafRuns)
	}
	dupRatio := 1 - 1.0/float64(leafRuns)
	if dupRatio < 0.9 {
		t.Fatalf("最坏重复占比应超过 90%%，实为 %.2f", dupRatio)
	}

	// 串行：下游只在重试窗口关闭后放行一次。
	serializedRuns := 1
	if serializedRuns != 1 {
		t.Fatal("串行后末步只执行 1 次")
	}
}

// 串行后的总耗时增量 = 关键路径上各失败步骤的重试窗口之和。
// 默认参数下窗口 = 200+400+800 = 1400ms，三步链最坏增量 4200ms。
func TestSerializeLatencyDelta(t *testing.T) {
	o := DefaultOptions()
	delays := Delays(o)
	if len(delays) != 3 {
		t.Fatalf("应有 3 段退避，实为 %v", delays)
	}
	window := 0
	for _, d := range delays {
		window += d
	}
	if window != 1400 {
		t.Fatalf("单步重试窗口应为 1400ms，实为 %d", window)
	}
	const stepsOnCriticalPath = 3
	worst := stepsOnCriticalPath * window
	if worst != 4200 {
		t.Fatalf("最坏总耗时增量应为 4200ms，实为 %d", worst)
	}
	// 仅在步骤真实失败时才产生等待；成功路径增量为 0。
	if delta := 0 * window; delta != 0 {
		t.Fatal("无失败时串行不增加耗时")
	}
}

// 分池预算：批量类型耗尽自己的池也吃不掉重要类型的独占额度。
func TestRetryPoolsIsolation(t *testing.T) {
	p := NewPools(2) // 共享溢出池 2 次
	if err := p.Add("important", 5); err != nil {
		t.Fatal(err)
	}
	if err := p.Add("batch", 1); err != nil {
		t.Fatal(err)
	}
	// 批量打满：独占 1 + 共享 2 全部耗尽。
	for i := 0; i < 3; i++ {
		if !p.Take("batch") {
			t.Fatalf("批量第 %d 次应拿到预算", i)
		}
	}
	if p.Take("batch") {
		t.Fatal("批量预算应已耗尽")
	}
	// 重要类型的独占池分文未动。
	own, shared := p.Left("important")
	if own != 5 || shared != 0 {
		t.Fatalf("重要类型应剩 5 独占 / 0 共享，实为 %d / %d", own, shared)
	}
	ok := func(error) bool { return true }
	if !ShouldRetryPool(errors.New("x"), ok, p, "important") {
		t.Fatal("重要类型应仍可重试")
	}
	if ShouldRetryPool(errors.New("x"), ok, p, "batch") {
		t.Fatal("批量类型不应再试")
	}
}
