package dag_test

import (
	"context"
	"fmt"
	"testing"

	"gotask/internal/cancel"
	"gotask/internal/dag"
	"gotask/internal/model"
)

// 本文件把两个量固定下来：
//   - 检查点密度：一次执行平均经过多少个检查点（entry + write）；
//   - 取消延迟：取消信号置位 → 执行器返回之间，还剩几个步骤区间。
//
// 结论关系：延迟上限 ≈ 1/密度（以步骤区间计）。入口检查点把延迟从“剩余整个
// 图”压到“不超过一个步骤区间”，但区间内的写仍会落下；写前检查点不改变延迟，
// 只把区间内的那一次写移出延迟窗口。

// TestCancelPositionSweep 在真实执行器上遍历取消落点：取消后不再完成任何
// 步骤，且取消后写入为 0。
func TestCancelPositionSweep(t *testing.T) {
	const n = 10
	for at := 0; at < n; at++ {
		at := at
		var writes int
		g := dag.New()
		c := cancel.New(context.Background())
		for i := 0; i < n; i++ {
			i := i
			_ = g.Add(model.Step{Name: fmt.Sprintf("s%02d", i), Effects: []string{"db.put"},
				Fn: func(ctx context.Context) error {
					if i == at {
						c.Cancel() // 用户取消在步骤 i 内部、落笔之前到达
					}
					return g.Write(ctx, func() error { writes++; return nil })
				}})
		}
		run, _ := g.Run(c.Context(), nil)
		if !run.Cancelled {
			t.Fatalf("at=%d: 未标记取消", at)
		}
		if writes != at {
			t.Fatalf("at=%d: 取消后仍写入，writes=%d 期望=%d", at, writes, at)
		}
		// 取消在步骤 at 的落笔前到达，被该步骤的写前检查点拦下：
		// 该步骤记为 Interrupted，不再进入 at+1 及之后任何一步。
		if len(run.Done) != at {
			t.Fatalf("at=%d: 取消后不应再完成步骤：%v", at, run.Done)
		}
		if at < n-1 && run.Stopped != "" {
			t.Fatalf("at=%d: 取消应在写前检查点被拦下，不应进入下一步：stopped=%q", at, run.Stopped)
		}
	}
}

// sim 是执行器的离散模型：每步耗时 step，取消置位在区间中点，写发生在区间末尾。
type sim struct {
	delay   float64 // 取消置位到返回的耗时
	writes  int     // 取消置位之后落下的写
	checks  int
	entered int
}

type mode int

const (
	modeNone  mode = iota // 只有调度层置位，执行层无检查点
	modeEntry             // 每步入口检查
	modeWrite             // 入口 + 写前检查
)

func run1(m mode, n, step, cancelAt int) sim {
	var s sim
	clock, cancelClock := 0, -1
	for i := 0; i < n; i++ {
		if m != modeNone {
			s.checks++
			if cancelClock >= 0 {
				break // 入口检查拦下，不进入此步
			}
		}
		s.entered++
		clock += step
		if cancelClock < 0 && clock >= cancelAt {
			cancelClock = clock
		}
		if m == modeWrite {
			s.checks++
			if cancelClock >= 0 {
				break // 写前检查拦下，不落笔
			}
		}
		if cancelClock >= 0 {
			s.writes++ // 取消之后发生的写
		}
	}
	if cancelClock < 0 {
		return s
	}
	// 延迟 = 取消置位时刻 → 执行器返回（下一个检查点或全部步骤结束）。
	s.delay = float64(clock - cancelAt)
	if m == modeNone {
		s.delay = float64(n*step - cancelAt)
	}
	return s
}

func TestCheckpointDensityVsCancelDelay(t *testing.T) {
	const n, step = 16, 10
	_ = n
	_ = step

	// 每个模式在 0..n*step 的取消相位上取平均（相位按 step 划分）。
	phases := n
	type agg struct{ delay, writes, checks float64 }
	sums := map[mode]*agg{modeNone: {}, modeEntry: {}, modeWrite: {}}

	for _, m := range []mode{modeNone, modeEntry, modeWrite} {
		var totDelay float64
		var totWrites float64
		var totChecks float64
		for k := 0; k < phases; k++ {
			cancelAt := k*step + step/2
			s := run1(m, n, step, cancelAt)
			totDelay += s.delay
			totWrites += float64(s.writes)
			totChecks += float64(s.checks)
		}
		sums[m] = &agg{
			delay:  totDelay / float64(phases),
			writes: totWrites / float64(phases),
			checks: totChecks / float64(phases),
		}
	}

	names := map[mode]string{modeNone: "none", modeEntry: "entry", modeWrite: "write"}
	for _, m := range []mode{modeNone, modeEntry, modeWrite} {
		a := sums[m]
		t.Logf("%-5s 检查点/次=%.1f 延迟/步=%.1f 取消后写=%.2f",
			names[m], a.checks, a.delay/step, a.writes)
	}

	// 关系 1：无执行层检查点，延迟随图长增长（近似取一半图长）。
	if got := sums[modeNone].delay / step; got < 6 {
		t.Fatalf("none 模式延迟应接近图的一半，实为 %.1f 步", got)
	}
	// 关系 2：入口检查点把平均延迟压到 ≤ 0.5 步（区间中点取消的期望值），
	// 上限是 1 个步骤区间。
	if got := sums[modeEntry].delay / step; got > 0.5 {
		t.Fatalf("entry 模式平均延迟应 ≤0.5 步，实为 %.1f", got)
	}
	// 关系 3：写前检查点不改变延迟（检查点仍只在区间两端），却把取消后写入归零。
	if sums[modeWrite].delay != sums[modeEntry].delay {
		t.Fatalf("write 模式不应改变延迟：%.1f vs %.1f",
			sums[modeWrite].delay, sums[modeEntry].delay)
	}
	if sums[modeWrite].writes != 0 {
		t.Fatalf("write 模式取消后写入应为 0，实为 %.2f", sums[modeWrite].writes)
	}
	// 关系 4：入口模式下区间内的写仍会落下，这就是“取消后仍写入”的来源；其占比
	// = 取消相位落在区间中点的比例，不是零，也随区间变短而下降。
	if sums[modeEntry].writes == 0 {
		t.Fatalf("entry 模式应暴露残留写入，模拟不成立")
	}
	// 关系 5：密度递增。
	if !(sums[modeEntry].checks > sums[modeNone].checks && sums[modeWrite].checks > sums[modeEntry].checks) {
		t.Fatalf("检查点密度应 none<entry<write：%+v", sums)
	}
}

// TestDensityLatencyTable 把密度与延迟次数列成表，便于核对“密度提高 → 延迟的
// 步骤次数下降”，并给出写前检查点对残留写入的消除量。
func TestDensityLatencyTable(t *testing.T) {
	steps := []int{4, 8, 16, 32}
	for _, n := range steps {
		var dNone, dEntry, wEntry, wWrite, cNone, cEntry, cWrite float64
		for k := 0; k < n; k++ {
			at := k*10 + 5
			a := run1(modeNone, n, 10, at)
			b := run1(modeEntry, n, 10, at)
			c := run1(modeWrite, n, 10, at)
			dNone += a.delay / 10
			dEntry += b.delay / 10
			wEntry += float64(b.writes)
			wWrite += float64(c.writes)
			cNone += float64(a.checks)
			cEntry += float64(b.checks)
			cWrite += float64(c.checks)
		}
		N := float64(n)
		t.Logf("图长=%2d  延迟: none≈%4.1f步 entry≈%.2f步 | "+
			"密度: none=%.1f entry=%.1f write=%.1f | 取消后写: entry=%.2f write=%.2f",
			n, dNone/N, dEntry/N,
			cNone/N, cEntry/N, cWrite/N, wEntry/N, wWrite/N)
	}
}
