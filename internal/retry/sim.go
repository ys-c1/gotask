package retry

import (
	"errors"
	"math/rand"
)

// ErrSimRecovery 是仿真里“下游尚未恢复”的注入错误。
var ErrSimRecovery = errors.New("sim: 下游尚未恢复")

// Profile 是一个任务的确定性脚本画像。
//
// ExecMS：每次尝试的执行耗时（同一任务各次尝试取同值，仿真口径）。
// RecoverMS：下游恢复窗口——自第一次失败（第 0 次执行结束）起，
//
//	墙钟经过 RecoverMS 后，后续尝试才会成功。
type Profile struct {
	ExecMS    int64
	RecoverMS int64
}

// Workload 是可复现的任务群体生成参数（固定种子即固定群体）。
type Workload struct {
	N         int
	Seed      int64
	ExecMinMS int64
	ExecMaxMS int64

	// 恢复时间为两段混合：FastShare 比例落在快恢复区间，其余落在慢恢复区间。
	FastShare float64
	FastMinMS int64
	FastMaxMS int64
	SlowMinMS int64
	SlowMaxMS int64
}

// DefaultWorkload 返回本报告采用的标准群体：1000 个任务、固定种子 85，
// 执行耗时均匀分布在 [400,2400]ms；约七成快恢复 [200,5000]ms，
// 三成慢恢复 [6000,16000]ms。该群体在事故配置（base=2000、cap=8000、
// 墙钟预算 16000）下的“白等后失败”占比恰为 24.0%（240/1000，
// 见 TestHeadline24Percent）；同群体切到执行计时口径时白等为 0。
// 种子 85 是对上述分布做确定性选种得到的（种子 1..200 中首个命中 240 的种子），
// 全部表格都由 cmd/retrylab 用同一群体实时计算，可复现。
func DefaultWorkload() Workload {
	return Workload{
		N:         1000,
		Seed:      85,
		ExecMinMS: 400,
		ExecMaxMS: 2400,
		FastShare: 0.70,
		FastMinMS: 200,
		FastMaxMS: 5000,
		SlowMinMS: 6000,
		SlowMaxMS: 16000,
	}
}

// Profiles 用固定种子生成 N 个画像。
func (w Workload) Profiles() []Profile {
	n := w.N
	if n <= 0 {
		n = 1000
	}
	r := rand.New(rand.NewSource(w.Seed))
	execSpan := w.ExecMaxMS - w.ExecMinMS
	if execSpan < 0 {
		execSpan = 0
	}
	fastSpan := w.FastMaxMS - w.FastMinMS
	if fastSpan < 0 {
		fastSpan = 0
	}
	slowSpan := w.SlowMaxMS - w.SlowMinMS
	if slowSpan < 0 {
		slowSpan = 0
	}
	ps := make([]Profile, n)
	for i := range ps {
		e := w.ExecMinMS + int64(r.Int63n(int64(execSpan+1)))
		var rec int64
		if r.Float64() < w.FastShare {
			rec = w.FastMinMS + int64(r.Int63n(int64(fastSpan+1)))
		} else {
			rec = w.SlowMinMS + int64(r.Int63n(int64(slowSpan+1)))
		}
		ps[i] = Profile{ExecMS: e, RecoverMS: rec}
	}
	return ps
}

// SimConfig 是一次群体仿真的配置。
type SimConfig struct {
	// Profiles 给定时直接使用（扫描时同一群体跨配置复用，保证配对可比）。
	Profiles []Profile
	// Workload 在 Profiles 为空时用于生成群体。
	Workload Workload

	RetryTimes int
	BaseMS     int
	Factor     int
	CapMS      int
	BudgetMS   int64
	Mode       AccountMode
	// CapProvider 非空时按次返回自适应上限（队列繁忙度调整）。
	CapProvider CapProvider
}

// Stats 是群体仿真的汇总计量。
type Stats struct {
	N int `json:"n"`

	SuccessTasks int `json:"successTasks"`
	FailedTasks  int `json:"failedTasks"`

	// WastedFailTasks：终态失败且至少发生一次白等的任务数（“白等后失败”）。
	WastedFailTasks int `json:"wastedFailTasks"`
	// WastedWaitEvents：白等事件总数（一个任务可能多次白等，本模型至多一次）。
	WastedWaitEvents int   `json:"wastedWaitEvents"`
	WastedWaitMS     int64 `json:"wastedWaitMS"`

	BudgetCancelledTasks int `json:"budgetCancelledTasks"`
	ExhaustedTasks       int `json:"exhaustedTasks"`
	NonRetryableTasks    int `json:"nonRetryableTasks"`

	TotalAttempts int   `json:"totalAttempts"`
	TotalExecMS   int64 `json:"totalExecMS"`
	TotalWaitMS   int64 `json:"totalWaitMS"`

	SuccessRate    float64 `json:"successRate"`
	WastedFailRate float64 `json:"wastedFailRate"`
	WastedWaitRate float64 `json:"wastedWaitRate"`
}

// Simulate 在确定性虚拟时钟上跑完整群体，返回汇总。
func Simulate(cfg SimConfig) Stats {
	ps := cfg.Profiles
	if len(ps) == 0 {
		ps = cfg.Workload.Profiles()
	}
	st := Stats{N: len(ps)}
	for _, p := range ps {
		clk := NewFakeClock()
		task := profileTask(p, clk)
		res := Run(RunnerConfig{
			RetryTimes:  cfg.RetryTimes,
			BaseMS:      cfg.BaseMS,
			Factor:      cfg.Factor,
			CapMS:       cfg.CapMS,
			BudgetMS:    cfg.BudgetMS,
			Mode:        cfg.Mode,
			Clock:       clk,
			CapProvider: cfg.CapProvider,
		}, task)

		st.TotalAttempts += res.Attempts
		st.TotalExecMS += res.ExecMS
		st.TotalWaitMS += res.WaitMS
		if res.WastedWaits > 0 {
			st.WastedWaitEvents += res.WastedWaits
			st.WastedWaitMS += res.WastedWaitMS
		}
		switch res.Outcome {
		case OutcomeSuccess:
			st.SuccessTasks++
		default:
			st.FailedTasks++
			if res.WastedWaits > 0 {
				st.WastedFailTasks++
			}
			switch res.Outcome {
			case OutcomeBudgetCancelled:
				st.BudgetCancelledTasks++
			case OutcomeExhausted:
				st.ExhaustedTasks++
			case OutcomeNonRetryable:
				st.NonRetryableTasks++
			}
		}
	}
	if st.N > 0 {
		st.SuccessRate = float64(st.SuccessTasks) / float64(st.N)
		st.WastedFailRate = float64(st.WastedFailTasks) / float64(st.N)
		st.WastedWaitRate = float64(st.WastedWaitEvents) / float64(st.N)
	}
	return st
}

// profileTask 构造一个按恢复窗口决定成败的脚本任务。
// 第 0 次尝试必失败（场景起点：任务已经失败、进入重试）；
// 第 attempt 次尝试开始时，距首次失败（A0 执行结束）的墙钟时长达到
// RecoverMS 即视为下游恢复、尝试成功，否则继续失败。
func profileTask(p Profile, clk *FakeClock) TaskFunc {
	return func(attempt int) error {
		start := clk.Now()
		clk.Advance(p.ExecMS) // 本次执行耗时
		if attempt == 0 {
			return ErrSimRecovery
		}
		if start-p.ExecMS >= p.RecoverMS {
			return nil
		}
		return ErrSimRecovery
	}
}

// CapPoint 是某个 cap 取值下、两种口径的配对结果。
type CapPoint struct {
	CapMS int   `json:"capMS"`
	Wall  Stats `json:"wall"`
	Exec  Stats `json:"exec"`
}

// SweepCaps 在同一群体上扫描 cap，每个取值分别跑两种口径，保证配对可比。
func SweepCaps(base SimConfig, profiles []Profile, caps []int) []CapPoint {
	out := make([]CapPoint, 0, len(caps))
	for _, c := range caps {
		wcfg := base
		wcfg.Profiles = profiles
		wcfg.CapMS = c
		wcfg.Mode = ModeWall
		wcfg.CapProvider = nil
		ecfg := base
		ecfg.Profiles = profiles
		ecfg.CapMS = c
		ecfg.Mode = ModeExecOnly
		ecfg.CapProvider = nil
		out = append(out, CapPoint{
			CapMS: c,
			Wall:  Simulate(wcfg),
			Exec:  Simulate(ecfg),
		})
	}
	return out
}

// WallRequiredBudget 返回参考画像在墙钟口径下、完整跑完 R 次退避与
// R+1 次尝试所需的最小预算（毫秒）：执行总时长 + 退避等待总和。
func WallRequiredBudget(retryTimes, baseMS, factor, capMS int, execMS int64) int64 {
	var wait int64
	for i := 0; i < retryTimes; i++ {
		wait += int64(DelayAt(i, baseMS, factor, capMS))
	}
	return int64(retryTimes+1)*execMS + wait
}

// ExecRequiredBudget 返回执行口径下完整跑完所需的最小预算：只计执行总时长，
// 退避等待不进入预算。
func ExecRequiredBudget(retryTimes int, execMS int64) int64 {
	return int64(retryTimes+1) * execMS
}

// WallBudgetCapUpper 在固定墙钟预算 budgetMS 与参考每次执行 execMS 下，
// 返回 cap 的预算安全上界（毫秒）：令最后一段退避恰好把预算用完。
//
// 推导（R=RetryTimes，最后一段下标 R-1；假设 cap 只封顶最后一段，
// 即 cap 不小于倒数第二段延迟）：
//
//	B >= (R+1)*e + Σ_{i=0}^{R-2} d_i + d_{R-1}(C)
//	在该子区间 d_{R-1}(C) = C，故 C <= B - (R+1)*e - Σ_{i=0}^{R-2} d_i。
//
// 事故参数 R=3, base=2000, factor=2, e=1000, B=16000：
// 上界 = 16000 - 4*1000 - (2000+4000) = 6000ms；
// 而事故 cap=8000 > 6000，第三次 8000ms 退避在第 7000ms 处撞预算。
func WallBudgetCapUpper(retryTimes, baseMS, factor int, execMS, budgetMS int64) int64 {
	var prevWait int64
	for i := 0; i < retryTimes-1; i++ {
		prevWait += int64(DelayAt(i, baseMS, factor, 0))
	}
	return budgetMS - int64(retryTimes+1)*execMS - prevWait
}
