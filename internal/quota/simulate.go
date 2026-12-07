package quota

import (
	"sort"
)

// 标准核对场景的标定常量（时间单位为 tick，1 tick = 1 分钟）。
const (
	// CanonicalFrom 缩容前组上限：一百。
	CanonicalFrom = 100
	// CanonicalTo 业务组把配额缩到：四十。
	CanonicalTo = 40
	// CanonicalUsed 缩容瞬间组内已用：八十。
	CanonicalUsed = 80
	// CanonicalDrainRate 在跑任务的自然完成速率：每 tick 释放 2 个槽位。
	CanonicalDrainRate = 2
	// CanonicalDrainTicks 80 个在跑任务按 2/tick 均匀完成，共 40 个 tick。
	CanonicalDrainTicks = 40
	// CanonicalCohort 缩容时刻到达的新任务数：100。
	CanonicalCohort = 100
	// CanonicalTaskDuration 每个新任务占用 1 个槽位的 tick 数：15。
	CanonicalTaskDuration = 15
	// CanonicalSLA 新任务准入时延上限：50 tick；超过即记为“被卡住”。
	CanonicalSLA = 50
	// CanonicalHorizon 仿真观测上限，足够所有任务完成准入。
	CanonicalHorizon = 200
)

// SimTask 是仿真队列中的一个新任务。
type SimTask struct {
	ID       int
	Arrive   int
	Duration int
}

// Workload 描述缩容时刻的负载：StartUsed 个已占用槽位、
// Releases[t] 为第 t 个 tick 初自然完成的旧任务数、Tasks 为新到达队列。
type Workload struct {
	StartUsed int
	Releases  []int
	Tasks     []SimTask
	Horizon   int
}

// CapFunc 给出 t 时刻的有效准入上限。
type CapFunc func(t int) int

// HardCap 硬缩轨迹：所有时刻上限恒为 target。
func HardCap(target int) CapFunc {
	return func(int) int { return target }
}

// SoftDrainCap 软缩回落轨迹：有效上限从 start 沿线性曲线（向上取整）
// 在 ticks 个 tick 内收敛到 target；收敛后恒为 target。
// 回落期间上限始终高于或等于实际占用的下降节奏，准入不会整体关闭。
func SoftDrainCap(start, target, ticks int) CapFunc {
	if ticks <= 0 || start <= target {
		return HardCap(target)
	}
	return func(t int) int {
		if t >= ticks {
			return target
		}
		// 整数向上取整，与核对脚本保持一致的确定性。
		num := float64(start) + float64(target-start)*float64(t)/float64(ticks)
		c := int(num)
		if float64(c) < num {
			c++
		}
		return c
	}
}

// CapStep 是分批轨迹中的一个上限台阶。
type CapStep struct {
	At  int
	Cap int
}

// StepCap 构造分批上限轨迹：t 时刻取 At<=t 的最后一个台阶。
func StepCap(steps []CapStep) CapFunc {
	ordered := append([]CapStep(nil), steps...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].At < ordered[j].At })
	return func(t int) int {
		cap := ordered[0].Cap
		for _, s := range ordered {
			if t >= s.At {
				cap = s.Cap
			}
		}
		return cap
	}
}

// TaskResult 是单个任务的仿真结果。
type TaskResult struct {
	ID       int
	Arrive   int
	Duration int
	AdmitAt  int // 实际准入 tick；Horizon 内未准入为 -1
	Wait     int // 准入等待 = AdmitAt-Arrive；未准入截尾为 Horizon-Arrive
	Admitted bool
}

// SimResult 是一次仿真的完整结果。
type SimResult struct {
	Tasks        []TaskResult
	FirstAdmitAt int // 第一个新任务准入的 tick；无准入为 -1
	ClearAt      int // 最后一个任务准入的 tick；有未准入为 -1
	UsedEnd      int
}

// Simulate 按 tick 推进离散仿真：
// 每个 tick 先释放到期任务（旧任务计划 + 已准入新任务到期），
// 再入队到达任务，然后按 FIFO 用当前上限接纳任务，直到 Horizon。
func Simulate(w Workload, capOf CapFunc) *SimResult {
	res := &SimResult{FirstAdmitAt: -1, ClearAt: -1}
	used := w.StartUsed
	completions := map[int]int{} // tick -> 该 tick 初释放的新任务槽位数
	arrivals := map[int][]int{}  // arrive tick -> w.Tasks 下标列表
	for i, t := range w.Tasks {
		arrivals[t.Arrive] = append(arrivals[t.Arrive], i)
	}
	// FIFO 队列存 w.Tasks 的下标。
	queue := make([]int, 0, len(w.Tasks))
	admitAt := map[int]int{}
	for t := 0; t <= w.Horizon; t++ {
		// 1) 到期释放
		rel := 0
		if t < len(w.Releases) {
			rel += w.Releases[t]
		}
		rel += completions[t]
		used -= rel
		if used < 0 {
			used = 0
		}
		// 2) 到达入队（按下标顺序，保证 FIFO 确定）
		for _, idx := range arrivals[t] {
			queue = append(queue, idx)
		}
		// 3) 按上限准入
		cap := capOf(t)
		for len(queue) > 0 && used < cap {
			idx := queue[0]
			queue = queue[1:]
			task := w.Tasks[idx]
			used++
			admitAt[idx] = t
			if res.FirstAdmitAt < 0 {
				res.FirstAdmitAt = t
			}
			completions[t+task.Duration]++
		}
	}
	// 汇总
	res.Tasks = make([]TaskResult, 0, len(w.Tasks))
	lastAdmit := -1
	for i, task := range w.Tasks {
		if at, ok := admitAt[i]; ok {
			res.Tasks = append(res.Tasks, TaskResult{
				ID: task.ID, Arrive: task.Arrive, Duration: task.Duration,
				AdmitAt: at, Wait: at - task.Arrive, Admitted: true,
			})
			if at > lastAdmit {
				lastAdmit = at
			}
		} else {
			res.Tasks = append(res.Tasks, TaskResult{
				ID: task.ID, Arrive: task.Arrive, Duration: task.Duration,
				AdmitAt: -1, Wait: w.Horizon - task.Arrive, Admitted: false,
			})
		}
	}
	if len(queue) == 0 && lastAdmit >= 0 {
		res.ClearAt = lastAdmit
	}
	res.UsedEnd = used
	return res
}

// BlockedBySLA 返回等待时长严格超过 sla 的任务（即被卡住的任务），按等待升序。
func (r *SimResult) BlockedBySLA(sla int) []TaskResult {
	var out []TaskResult
	for _, t := range r.Tasks {
		if t.Wait > sla {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Wait != out[j].Wait {
			return out[i].Wait < out[j].Wait
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// WaitDistribution 统计等待时长 -> 任务数。
func WaitDistribution(ts []TaskResult) map[int]int {
	m := map[int]int{}
	for _, t := range ts {
		m[t.Wait]++
	}
	return m
}

// WaitStats 是一组任务等待时长的汇总（均值用整数分子/分母表达，避免浮点歧义）。
type WaitStats struct {
	Count  int
	Min    int
	Max    int
	Sum    int
	AvgNum int
	AvgDen int
}

// Stats 计算等待统计；空集返回零值。
func (r *SimResult) Stats() WaitStats {
	s := WaitStats{AvgDen: len(r.Tasks), Count: len(r.Tasks)}
	for i, t := range r.Tasks {
		if i == 0 || t.Wait < s.Min {
			s.Min = t.Wait
		}
		if t.Wait > s.Max {
			s.Max = t.Wait
		}
		s.Sum += t.Wait
	}
	if s.Count > 0 {
		s.AvgNum, s.AvgDen = s.Sum, s.Count
	}
	return s
}

// BlockStats 是某策略版本的卡住核对结果。
type BlockStats struct {
	Name         string
	Strategy     string
	Sim          *SimResult
	SLA          int
	Blocked      []TaskResult
	BlockedCount int
	BlockRatio   float64
	FirstAdmit   int
	ClearAt      int
	BlockMin     int
	BlockMax     int
	BlockSum     int
	WaitAvg      float64
	BlockAvg     float64
	Distribution map[int]int
}

// CanonicalWorkload 返回标定的标准场景负载（与分析报告/演示共用同一份事实）。
func CanonicalWorkload() Workload {
	releases := make([]int, CanonicalDrainTicks+1)
	for t := 1; t <= CanonicalDrainTicks; t++ {
		releases[t] = CanonicalDrainRate
	}
	tasks := make([]SimTask, CanonicalCohort)
	for i := range tasks {
		tasks[i] = SimTask{ID: i, Arrive: 0, Duration: CanonicalTaskDuration}
	}
	return Workload{
		StartUsed: CanonicalUsed,
		Releases:  releases,
		Tasks:     tasks,
		Horizon:   CanonicalHorizon,
	}
}

// CanonicalBatchSteps 是合规分批轨迹：100→80（t=0）、80→60（t=20）、60→40（t=40），
// 每批削 20，与在用额度的自然回落节奏对齐。
func CanonicalBatchSteps() []CapStep {
	return []CapStep{{At: 0, Cap: 80}, {At: 20, Cap: 60}, {At: 40, Cap: CanonicalTo}}
}

// CanonicalComparison 跑硬缩 / 软缩 / 合规分批三版对照，
// 复现“硬缩三成任务被卡、软缩与分批零卡住”的可证明结论。
func CanonicalComparison() []BlockStats {
	w := CanonicalWorkload()
	variants := []struct {
		name     string
		strategy string
		cap      CapFunc
	}{
		{"硬缩（条件外：一次性 100→40，高峰，无分批）", "hard-once", HardCap(CanonicalTo)},
		{"软缩（允许在用 80 自然回落，上限 80→40 收敛）", "soft-drain", SoftDrainCap(CanonicalUsed, CanonicalTo, CanonicalDrainTicks)},
		{"合规分批（100→80→60→40，每批 20，对齐回落节奏）", "batched", StepCap(CanonicalBatchSteps())},
	}
	out := make([]BlockStats, 0, len(variants))
	for _, v := range variants {
		sim := Simulate(w, v.cap)
		blocked := sim.BlockedBySLA(CanonicalSLA)
		bs := BlockStats{
			Name:         v.name,
			Strategy:     v.strategy,
			Sim:          sim,
			SLA:          CanonicalSLA,
			Blocked:      blocked,
			BlockedCount: len(blocked),
			BlockRatio:   float64(len(blocked)) / float64(CanonicalCohort),
			FirstAdmit:   sim.FirstAdmitAt,
			ClearAt:      sim.ClearAt,
			Distribution: WaitDistribution(blocked),
		}
		st := sim.Stats()
		bs.WaitAvg = float64(st.Sum) / float64(st.Count)
		if len(blocked) > 0 {
			bs.BlockMin = blocked[0].Wait
			bs.BlockMax = blocked[len(blocked)-1].Wait
			for _, t := range blocked {
				bs.BlockSum += t.Wait
			}
			bs.BlockAvg = float64(bs.BlockSum) / float64(len(blocked))
		}
		out = append(out, bs)
	}
	return out
}
