package retry

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// ---- 退避序列 ----

func TestDelaysExponentialWithCap(t *testing.T) {
	// 题目事故口径：base=2s，第三次退避正好 8s。
	got := Delays(3, 2000, 8000)
	want := []int{2000, 4000, 8000}
	if len(got) != len(want) {
		t.Fatalf("退避序列长度不对：%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("退避序列应为 %v，实为 %v", want, got)
		}
	}
	if d := DelayAt(2, 2000, 2, 8000); d != 8000 {
		t.Fatalf("第三次退避应为 8000ms，实为 %d", d)
	}
	// cap 会把每一段都压到上限（与 Delays 的既有语义一致）。
	if got := Delays(3, 2000, 2000); len(got) != 3 || got[0] != 2000 || got[1] != 2000 || got[2] != 2000 {
		t.Fatalf("cap=2000 时三段都应是 2000：%v", got)
	}
	if got := DelaysFactor(2, 100, 3, 0); len(got) != 2 || got[0] != 100 || got[1] != 300 {
		t.Fatalf("倍率 3 的序列不对：%v", got)
	}
	if Delays(0, 100, 100) != nil || Delays(2, 0, 100) != nil {
		t.Fatal("非法参数应返回 nil")
	}
}

// ---- 锚点事故：8s 退避、第 7s 预算到点、重试取消 ----

// anchorTask 是锚点脚本：每次执行 1000ms；前 3 次尝试（下标 0..2）失败，
// 第 4 次（下标 3）本会成功。返回调用记录与虚拟时钟。
func anchorTask() (*FakeClock, *[]int, TaskFunc) {
	clk := NewFakeClock()
	calls := &[]int{}
	task := func(attempt int) error {
		*calls = append(*calls, attempt)
		clk.Advance(1000)
		if attempt >= 3 {
			return nil
		}
		return ErrSimRecovery
	}
	return clk, calls, task
}

func TestAnchorIncidentWallAccounting(t *testing.T) {
	clk, calls, task := anchorTask()
	r := Run(RunnerConfig{
		RetryTimes: 3, BaseMS: 2000, Factor: 2, CapMS: 8000,
		BudgetMS: 16000, Mode: ModeWall, Clock: clk,
	}, task)

	if r.Outcome != OutcomeBudgetCancelled {
		t.Fatalf("墙钟口径应预算取消，终态=%s", r.Outcome)
	}
	if got := fmtCalls(calls); got != "0,1,2" {
		t.Fatalf("第 4 次尝试不应被调用，实际调用=%s", got)
	}
	if r.Attempts != 3 {
		t.Fatalf("应只执行 3 次尝试，实为 %d", r.Attempts)
	}
	if r.CancelledAttempt != 3 {
		t.Fatalf("被取消的应是下标 3 的重试，实为 %d", r.CancelledAttempt)
	}
	if r.WastedWaits != 1 || r.WastedWaitMS != 7000 {
		t.Fatalf("应记 1 次白等、实际等待 7000ms，实为 %d 次/%dms", r.WastedWaits, r.WastedWaitMS)
	}
	if r.ExecMS != 3000 || r.WaitMS != 13000 { // 2000+4000+7000
		t.Fatalf("执行合计应 3000、等待合计应 13000，实为 %d/%d", r.ExecMS, r.WaitMS)
	}
	if r.EndAtMS != 16000 {
		t.Fatalf("预算应在虚拟时刻 16000 到点，结束时刻=%d", r.EndAtMS)
	}
	var trunc *Event
	for i := range r.Events {
		if r.Events[i].Kind == EventBackoffTruncated {
			trunc = &r.Events[i]
		}
	}
	if trunc == nil {
		t.Fatal("应存在 backoff_truncated 事件")
	}
	if trunc.DelayMS != 8000 || trunc.WaitedMS != 7000 || trunc.AtMS != 16000 {
		t.Fatalf("截断事件应为计划 8000/实等 7000/时刻 16000，实为 %+v", trunc)
	}
}

func TestAnchorCorrectedExecAccounting(t *testing.T) {
	clk, calls, task := anchorTask()
	r := Run(RunnerConfig{
		RetryTimes: 3, BaseMS: 2000, Factor: 2, CapMS: 8000,
		BudgetMS: 16000, Mode: ModeExecOnly, Clock: clk,
	}, task)

	if r.Outcome != OutcomeSuccess || r.SucceededAttempt != 3 {
		t.Fatalf("执行口径下第 4 次尝试应成功，终态=%s 成功下标=%d", r.Outcome, r.SucceededAttempt)
	}
	if got := fmtCalls(calls); got != "0,1,2,3" {
		t.Fatalf("应调用全部 4 次尝试，实际=%s", got)
	}
	if r.WastedWaits != 0 {
		t.Fatalf("执行口径不应有白等，实为 %d", r.WastedWaits)
	}
	if r.ExecMS != 4000 || r.WaitMS != 14000 || r.EndAtMS != 18000 {
		t.Fatalf("应执行 4000、等待 14000、结束 18000，实为 %d/%d/%d", r.ExecMS, r.WaitMS, r.EndAtMS)
	}
	if r.Budget.ChargedMS() != 4000 {
		t.Fatalf("执行预算只应计执行 4000ms，Charged=%d", r.Budget.ChargedMS())
	}
}

func TestSameTaskLargeBudgetBothModesSucceed(t *testing.T) {
	for _, mode := range []AccountMode{ModeWall, ModeExecOnly} {
		clk, _, task := anchorTask()
		r := Run(RunnerConfig{
			RetryTimes: 3, BaseMS: 2000, CapMS: 8000,
			BudgetMS: 100000, Mode: mode, Clock: clk,
		}, task)
		if r.Outcome != OutcomeSuccess {
			t.Fatalf("mode=%s 预算充足时应成功，终态=%s", mode, r.Outcome)
		}
		if r.WastedWaits != 0 {
			t.Fatalf("mode=%s 预算充足时不应白等", mode)
		}
	}
}

// ---- 时间预算两版记账 ----

func TestTimeBudgetModes(t *testing.T) {
	wall := NewTimeBudget(16000, ModeWall)
	wall.ChargeExec(3000)
	wall.ChargeWait(13000)
	if wall.ChargedMS() != 16000 || !wall.Exhausted() || wall.RemainingMS() != 0 {
		t.Fatalf("墙钟口径应计执行+等待并耗尽：charged=%d rem=%d", wall.ChargedMS(), wall.RemainingMS())
	}
	exec := NewTimeBudget(16000, ModeExecOnly)
	exec.ChargeExec(3000)
	exec.ChargeWait(13000) // 等待只累计观测，不进 Charged
	if exec.ChargedMS() != 3000 || exec.Exhausted() || exec.RemainingMS() != 13000 {
		t.Fatalf("执行口径应只计执行：charged=%d rem=%d", exec.ChargedMS(), exec.RemainingMS())
	}
	if ModeWall.Label() == "" || ModeExecOnly.String() != "exec-only" {
		t.Fatal("口径标签异常")
	}
}

// ---- 24% 头条：锁定标准群体与种子 85 的确定性结果 ----

func lockedProfiles(t *testing.T) []Profile {
	t.Helper()
	wl := DefaultWorkload()
	if wl.N != 1000 || wl.Seed != 85 {
		t.Fatalf("标准群体参数被改动：N=%d seed=%d", wl.N, wl.Seed)
	}
	return wl.Profiles()
}

func baselineCfg(ps []Profile, mode AccountMode, capMS int) SimConfig {
	return SimConfig{
		Profiles: ps, RetryTimes: 3, BaseMS: 2000, Factor: 2,
		CapMS: capMS, BudgetMS: 16000, Mode: mode,
	}
}

func TestHeadline24Percent(t *testing.T) {
	ps := lockedProfiles(t)
	wall := Simulate(baselineCfg(ps, ModeWall, 8000))
	exec := Simulate(baselineCfg(ps, ModeExecOnly, 8000))

	if wall.WastedFailTasks != 240 || wall.WastedFailRate != 0.24 {
		t.Fatalf("墙钟口径白等后失败应为 240/1000=24%%，实为 %d (%.4f)", wall.WastedFailTasks, wall.WastedFailRate)
	}
	if wall.WastedWaitEvents != 240 {
		t.Fatalf("白等事件总数应为 240，实为 %d", wall.WastedWaitEvents)
	}
	if wall.SuccessTasks != 752 || wall.BudgetCancelledTasks != 240 || wall.ExhaustedTasks != 8 {
		t.Fatalf("墙钟基线计数被改动：success=%d cancel=%d exhausted=%d",
			wall.SuccessTasks, wall.BudgetCancelledTasks, wall.ExhaustedTasks)
	}
	if exec.WastedFailTasks != 0 || exec.WastedWaitEvents != 0 {
		t.Fatalf("执行口径不应有白等失败，实为 %d 任务/%d 事件", exec.WastedFailTasks, exec.WastedWaitEvents)
	}
	if exec.SuccessTasks != 990 || exec.ExhaustedTasks != 10 || exec.BudgetCancelledTasks != 0 {
		t.Fatalf("执行基线计数被改动：success=%d exhausted=%d cancel=%d",
			exec.SuccessTasks, exec.ExhaustedTasks, exec.BudgetCancelledTasks)
	}
}

// ---- 搭配区间与两端差值 ----

func TestPairIntervalEndpointsAndAnalyticBounds(t *testing.T) {
	// 解析边界（锚点参考画像 e=1000, B=16000）。
	if got := WallBudgetCapUpper(3, 2000, 2, 1000, 16000); got != 6000 {
		t.Fatalf("墙钟预算安全 cap 上界应为 6000，实为 %d", got)
	}
	if got := WallRequiredBudget(3, 2000, 2, 8000, 1000); got != 18000 {
		t.Fatalf("C=8000 墙钟所需预算应为 18000，实为 %d", got)
	}
	if got := ExecRequiredBudget(3, 1000); got != 4000 {
		t.Fatalf("执行口径所需预算应为 4000，实为 %d", got)
	}

	ps := lockedProfiles(t)
	// 自适应区间两端：忙端 2000、闲端 8000。
	loWall := Simulate(baselineCfg(ps, ModeWall, 2000))
	hiWall := Simulate(baselineCfg(ps, ModeWall, 8000))
	loExec := Simulate(baselineCfg(ps, ModeExecOnly, 2000))
	hiExec := Simulate(baselineCfg(ps, ModeExecOnly, 8000))

	// 低端（忙端）：两口径一致，零白等，成功率 78.1%。
	if loWall.WastedWaitEvents != 0 || loWall.SuccessTasks != 781 {
		t.Fatalf("忙端 C=2000 墙钟应为 0 白等/781 成功，实为 %d/%d", loWall.WastedWaitEvents, loWall.SuccessTasks)
	}
	if loExec.WastedWaitEvents != 0 || loExec.SuccessTasks != 781 {
		t.Fatalf("忙端 C=2000 执行口径应为 0 白等/781 成功，实为 %d/%d", loExec.WastedWaitEvents, loExec.SuccessTasks)
	}
	// 高端（闲端）：墙钟 240 白等、成功率反降到 752；执行口径零白等、成功率 990。
	if hiWall.WastedWaitEvents != 240 || hiWall.SuccessTasks != 752 {
		t.Fatalf("闲端 C=8000 墙钟应为 240 白等/752 成功，实为 %d/%d", hiWall.WastedWaitEvents, hiWall.SuccessTasks)
	}
	if hiExec.WastedWaitEvents != 0 || hiExec.SuccessTasks != 990 {
		t.Fatalf("闲端 C=8000 执行口径应为 0 白等/990 成功，实为 %d/%d", hiExec.WastedWaitEvents, hiExec.SuccessTasks)
	}
	// 题目要求的“区间两端差值”。
	if dWaste := hiWall.WastedWaitEvents - loWall.WastedWaitEvents; dWaste != 240 {
		t.Fatalf("墙钟两端白等差值应为 +240，实为 %d", dWaste)
	}
	if dSR := hiWall.SuccessRate - loWall.SuccessRate; dSR >= 0 {
		t.Fatalf("墙钟口径放开上限成功率应下降，Δ=%+.4f", dSR)
	}
	if execCountDelta := hiExec.SuccessTasks - loExec.SuccessTasks; execCountDelta != 209 {
		t.Fatalf("执行口径两端成功任务差应为 +209（990-781），实为 %d", execCountDelta)
	}
	if dSR := hiExec.SuccessRate - loExec.SuccessRate; dSR < 0.2089 || dSR > 0.2091 {
		t.Fatalf("执行口径两端成功率差应为 +20.9pp，实为 %+.4f", dSR)
	}

	// 群体实测墙钟零白等上限（网格）为 3000。
	grid := []int{1000, 1500, 2000, 3000, 4000, 5000, 6000, 7000, 8000}
	points := SweepCaps(baselineCfg(ps, ModeWall, 0), ps, grid)
	ceil := -1
	for _, p := range points {
		if p.Wall.WastedFailTasks == 0 && p.CapMS > ceil {
			ceil = p.CapMS
		}
	}
	if ceil != 3000 {
		t.Fatalf("群体墙钟零白等 cap 上限应为 3000，实为 %d", ceil)
	}
	p3000 := Simulate(baselineCfg(ps, ModeWall, 3000))
	if p3000.WastedWaitEvents != 0 || p3000.SuccessTasks != 845 {
		t.Fatalf("安全带高端 C=3000 应为 0 白等/845 成功，实为 %d/%d", p3000.WastedWaitEvents, p3000.SuccessTasks)
	}
}

// ---- 队列繁忙度自适应 cap ----

func TestAdaptiveCapEndpointsAndMonotonic(t *testing.T) {
	if got := AdaptiveCap(8000, 2000, 0); got != 8000 {
		t.Fatalf("空闲应取闲端 8000，实为 %d", got)
	}
	if got := AdaptiveCap(8000, 2000, 1); got != 2000 {
		t.Fatalf("满载应取忙端 2000，实为 %d", got)
	}
	cases := map[float64]int{0.1: 7400, 0.25: 6500, 0.5: 5000, 0.75: 3500, 0.9: 2600}
	for load, want := range cases {
		if got := AdaptiveCap(8000, 2000, load); got != want {
			t.Fatalf("load=%.2f cap 应为 %d，实为 %d", load, want, got)
		}
	}
	// load 越界截断。
	if AdaptiveCap(8000, 2000, -0.5) != 8000 || AdaptiveCap(8000, 2000, 1.5) != 2000 {
		t.Fatal("load 应截断到 [0,1]")
	}
	// 两端写反时归一化（大值=闲端、小值=忙端）。
	if got := AdaptiveCap(2000, 8000, 0.5); got != 5000 {
		t.Fatalf("反向端点应归一化，实为 %d", got)
	}
	// 单调不增。
	prev := AdaptiveCap(8000, 2000, 0)
	for i := 1; i <= 20; i++ {
		cur := AdaptiveCap(8000, 2000, float64(i)/20)
		if cur > prev {
			t.Fatalf("cap 应随繁忙度单调缩短：load=%.2f cap=%d > prev=%d", float64(i)/20, cur, prev)
		}
		prev = cur
	}
}

func TestQueueLoadAndProviderRereads(t *testing.T) {
	if QueueLoad(0, 100) != 0 || QueueLoad(100, 100) != 1 || QueueLoad(50, 100) != 0.5 {
		t.Fatal("队列繁忙度计算错误")
	}
	if QueueLoad(10, 0) != 1 {
		t.Fatal("容量未知应按满载保守处理")
	}
	if got := CapForQueue(8000, 2000, 80, 100); got != 3200 { // 8000-6000*0.8
		t.Fatalf("深度 80/容量 100 时 cap 应为 3200，实为 %d", got)
	}
	// Provider 每次退避前重读负载：队列从闲变忙，cap 立即缩短。
	load := 0.0
	p := QueueCapProvider(8000, 2000, func() float64 { return load })
	if p(0) != 8000 {
		t.Fatalf("初始空闲 cap 应为 8000，实为 %d", p(0))
	}
	load = 1.0
	if p(2) != 2000 {
		t.Fatalf("队列转满载后 cap 应为 2000，实为 %d", p(2))
	}
	// 接入群体仿真：恒定满载 provider 等价于固定 cap=2000（墙钟零白等/781 成功）。
	ps := lockedProfiles(t)
	provider := QueueCapProvider(8000, 2000, func() float64 { return 1 })
	st := Simulate(SimConfig{
		Profiles: ps, RetryTimes: 3, BaseMS: 2000, Factor: 2, BudgetMS: 16000,
		Mode: ModeWall, CapProvider: provider,
	})
	if st.WastedWaitEvents != 0 || st.SuccessTasks != 781 {
		t.Fatalf("满载自适应应等价 cap=2000：白等=%d 成功=%d", st.WastedWaitEvents, st.SuccessTasks)
	}
	// 恒定空闲 provider 等价于固定 cap=8000（240 白等/752 成功）。
	idleProvider := QueueCapProvider(8000, 2000, func() float64 { return 0 })
	stIdle := Simulate(SimConfig{
		Profiles: ps, RetryTimes: 3, BaseMS: 2000, Factor: 2, BudgetMS: 16000,
		Mode: ModeWall, CapProvider: idleProvider,
	})
	if stIdle.WastedWaitEvents != 240 || stIdle.SuccessTasks != 752 {
		t.Fatalf("空闲自适应应等价 cap=8000：白等=%d 成功=%d", stIdle.WastedWaitEvents, stIdle.SuccessTasks)
	}
}

// ---- 执行器杂项 ----

func TestRunFirstAttemptSuccess(t *testing.T) {
	r := Run(RunnerConfig{RetryTimes: 3, BaseMS: 2000, BudgetMS: 16000, Mode: ModeWall, Clock: NewFakeClock()},
		func(attempt int) error { return nil })
	if r.Outcome != OutcomeSuccess || r.Attempts != 1 || r.SucceededAttempt != 0 || r.WastedWaits != 0 {
		t.Fatalf("首次成功不应重试：%+v", r)
	}
}

func TestRunNonRetryableStops(t *testing.T) {
	boom := errors.New("不可重试")
	r := Run(RunnerConfig{
		RetryTimes: 3, BaseMS: 2000, BudgetMS: 16000, Mode: ModeWall, Clock: NewFakeClock(),
		Recoverable: func(err error) bool { return !errors.Is(err, boom) },
	}, func(attempt int) error { return boom })
	if r.Outcome != OutcomeNonRetryable || r.Attempts != 1 {
		t.Fatalf("不可重试错误应立即终止：outcome=%s attempts=%d", r.Outcome, r.Attempts)
	}
}

func fmtCalls(calls *[]int) string {
	parts := make([]string, len(*calls))
	for i, c := range *calls {
		parts[i] = strconv.Itoa(c)
	}
	return strings.Join(parts, ",")
}
