// Package chain 回答深链超时分配与分段提交两个问题：
//
//   - sim.go：用虚拟时间（单位归一化为每层平均时长 μ=1）复现
//     “整链一个超时”与“每层独立超时”两版策略，并仿真分段提交 +
//     段级检查点续跑的效果；
//   - study.go：固定种子的蒙特卡洛对比、链深上限区间核算与报告渲染；
//   - segment.go：段号规划、检查点存储与“失败后从上一已提交段续跑”的编排；
//   - runner.go：把 dag.Graph 适配为分段执行后端。
//
// 所有时间均为离散虚拟单位，避免真实 sleep 带来的不确定性；
// 报告中给出与真实秒数的换算（默认 1 单位 = 10s，即 μ=10s/层）。
package chain

import (
	"fmt"
	"math"
	"math/rand"
)

// Policy 是超时分配方式。
type Policy int

const (
	// WholeChain 整条链共用一个截止时间：预算从第 1 层起累计消耗，
	// 预算耗尽处之后的层永远拿不到执行时间。
	WholeChain Policy = iota
	// PerLayer 每层拥有独立截止时间：任意一层都有完整的超时切片，
	// 不存在跨层累计饥饿。
	PerLayer
)

// Dist 生成单层服务时长（虚拟时间单位，均值由 mean 给出）。
type Dist func(r *rand.Rand, mean float64) float64

// ExpDist 指数分布（均值 mean，CV=1），队列服务时间的经典模型。
func ExpDist(r *rand.Rand, mean float64) float64 {
	if mean <= 0 {
		return 0
	}
	return -mean * math.Log(1-r.Float64())
}

// EqualDist 确定性时长，每层恰好 mean，用于解析锚点核算。
func EqualDist(_ *rand.Rand, mean float64) float64 { return mean }

// LognormDist 对数正态分布，均值 mean、变异系数 CV=1（σ²=ln2），
// 用于检验指数假设之外的高波动服务时间下的上限稳健性。
func LognormDist(r *rand.Rand, mean float64) float64 {
	if mean <= 0 {
		return 0
	}
	sigma := math.Sqrt(math.Ln2) // CV=1 → σ² = ln(1+CV²) = ln2
	muLog := math.Log(mean) - sigma*sigma/2
	return math.Exp(muLog + sigma*r.NormFloat64())
}

// Result 是一条链在一种超时策略下的单次仿真结果。
type Result struct {
	Policy        Policy
	Depth         int
	Completed     int     // 完整跑完的层数
	CompletedIdx  []int   // 完整完成层的 0-based 下标
	TimedOutLayer int     // 因超时被终止的层（1-based；0 表示无）
	NotStartedAt  int     // 因预算耗尽而未启动的第一层（1-based；0 表示无）
	Elapsed       float64 // 实际消耗的虚拟时间
	ChainOK       bool    // 全部层完成
	TailLen       int     // 尾部集合层数
	TailExecuted  int     // 尾部集合中完整完成的层数
}

// TailRate 返回尾部步骤执行率（0..1）。
func (r *Result) TailRate() float64 {
	if r.TailLen == 0 {
		return 1
	}
	return float64(r.TailExecuted) / float64(r.TailLen)
}

// UnexecutedShare 返回未执行层占整条链的比例（事故指标，N=20 时应为 0.40）。
func (r *Result) UnexecutedShare() float64 {
	if r.Depth == 0 {
		return 0
	}
	return 1 - float64(r.Completed)/float64(r.Depth)
}

func markTail(r *Result, tailStart int) {
	for _, idx := range r.CompletedIdx {
		if idx >= tailStart {
			r.TailExecuted++
		}
	}
}

// RunWholeChain 仿真“整链一个超时预算 budget”的旧版策略。
//
// 逐层累计时长：某层能在剩余预算内完成则继续；某层执行到预算点仍未完成，
// 则该层在预算点被终止（总耗时记为 budget）；预算恰好耗尽后下一层不再启动。
func RunWholeChain(durs []float64, budget, tailFrac float64) Result {
	n := len(durs)
	tailLen := int(math.Ceil(tailFrac * float64(n)))
	tailStart := n - tailLen
	r := Result{Policy: WholeChain, Depth: n, TailLen: tailLen}
	elapsed := 0.0
	for i, d := range durs {
		if elapsed >= budget {
			r.NotStartedAt = i + 1
			break
		}
		if elapsed+d <= budget {
			elapsed += d
			r.Completed++
			r.CompletedIdx = append(r.CompletedIdx, i)
			continue
		}
		// 该层在整链预算点被超时杀掉。
		r.TimedOutLayer = i + 1
		r.Elapsed = budget
		markTail(&r, tailStart)
		return r
	}
	r.Elapsed = elapsed
	r.ChainOK = r.Completed == n
	markTail(&r, tailStart)
	return r
}

// RunPerLayer 仿真“每层独立超时 tau”的分层策略（遇第一层超时即停，无分段续跑）。
//
// 层时长 d<=tau 视为正常完成；d>tau 时该层在 tau 点被终止并消耗 tau，
// 链 fail-stop，后续层不执行。
func RunPerLayer(durs []float64, tau, tailFrac float64) Result {
	n := len(durs)
	tailLen := int(math.Ceil(tailFrac * float64(n)))
	tailStart := n - tailLen
	r := Result{Policy: PerLayer, Depth: n, TailLen: tailLen}
	elapsed := 0.0
	for i, d := range durs {
		if d <= tau {
			elapsed += d
			r.Completed++
			r.CompletedIdx = append(r.CompletedIdx, i)
			continue
		}
		elapsed += tau
		r.TimedOutLayer = i + 1
		r.Elapsed = elapsed
		markTail(&r, tailStart)
		return r
	}
	r.Elapsed = elapsed
	r.ChainOK = r.Completed == n
	markTail(&r, tailStart)
	return r
}

// segRange 是仿真用的段区间（0-based，左闭右开）。
type segRange struct {
	No    int
	Start int
	End   int
}

func ranges(n, size int) []segRange {
	if size <= 0 || size > n {
		size = n
	}
	var out []segRange
	no := 1
	for start := 0; start < n; start += size {
		end := start + size
		if end > n {
			end = n
		}
		out = append(out, segRange{No: no, Start: start, End: end})
		no++
	}
	return out
}

// SegResult 是“分层超时 + 分段提交 + 段级续跑”目标架构的单次仿真结果。
type SegResult struct {
	Depth          int
	SegmentSize    int
	Segments       int // 总段数
	CommittedSegs  int // 已完整提交的段数
	FailedSegment  int // 耗尽尝试后仍失败的段号（1-based；0 表示全部成功）
	ChainOK        bool
	TailLen        int
	TailExecuted   int
	Elapsed        float64 // 总虚拟耗时（含段开销与重试）
	Attempts       int     // 所有段的尝试次数合计
	ReplayedLayers int     // 重试中被整段重跑的层数累计
	ReplayTime     float64 // 重试重复执行消耗的时间
}

// TailRate 尾部层最终被提交的比例。
func (s *SegResult) TailRate() float64 {
	if s.TailLen == 0 {
		return 1
	}
	return float64(s.TailExecuted) / float64(s.TailLen)
}

// RunSegmented 仿真目标架构：
//
//   - 链按 size 层切段，段号从 1 开始（与 PlanSegments 同一套切分）；
//   - 每段一次提交，提交/检查点开销 overhead 计入耗时；
//   - 段内每层独立超时 tau；段内任一层超时则本段本次尝试失败；
//   - 段最多尝试 maxAttempts 次；默认每次重试重新抽取层时长（瞬时故障），
//     persistent=true 时复用基准样本（持续慢层，重试不能救回）；
//   - 段成功后提交段号前进（检查点）；段耗尽尝试则链停在该段，
//     检查点停在上一已提交段——对应生产代码 Orchestrator 的 Resume 入口。
func RunSegmented(n, size int, tau, overhead, tailFrac float64, maxAttempts int, dist Dist, rng *rand.Rand, persistent bool) SegResult {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	rs := ranges(n, size)
	tailLen := int(math.Ceil(tailFrac * float64(n)))
	tailStart := n - tailLen
	sr := SegResult{Depth: n, SegmentSize: size, Segments: len(rs), TailLen: tailLen}

	// 每层的基准时长；persistent 时重试复用它。
	base := make([]float64, n)
	for i := range base {
		base[i] = dist(rng, 1)
	}

	committedLayers := 0
	for _, seg := range rs {
		segOK := false
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			sr.Attempts++
			sr.Elapsed += overhead // 每次段提交都有段号登记与检查点开销
			segTime := 0.0
			attempted := 0
			failed := false
			for i := seg.Start; i < seg.End; i++ {
				d := base[i]
				if !persistent && attempt > 1 {
					d = dist(rng, 1) // 重试拿到新样本
				}
				attempted++
				if d <= tau {
					segTime += d
					continue
				}
				// 层超时：等到 tau 后本段本次尝试失败。
				segTime += tau
				failed = true
				break
			}
			sr.Elapsed += segTime
			if !failed {
				segOK = true
				break
			}
			// 失败尝试中已执行的层（含超时层）在下一次尝试整段重跑。
			sr.ReplayedLayers += attempted
			sr.ReplayTime += segTime
		}
		if !segOK {
			sr.FailedSegment = seg.No
			sr.CommittedSegs = seg.No - 1
			break
		}
		sr.CommittedSegs = seg.No
		committedLayers = seg.End
	}
	sr.ChainOK = sr.FailedSegment == 0
	// 已提交段构成拓扑前缀；尾部集合中落在已提交前缀内的层即“尾部已执行”。
	for i := tailStart; i < n; i++ {
		if i < committedLayers {
			sr.TailExecuted++
		}
	}
	return sr
}

// ChainName 生成第 no 层的规范步骤名（L01、L12、L20）。
func ChainName(no int) string { return fmt.Sprintf("L%02d", no) }
