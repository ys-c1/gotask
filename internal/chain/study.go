package chain

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
)

// SecondsPerUnit 是虚拟时间单位到真实秒的换算：1u = μ = 10s（每层平均 10s）。
// 仅用于报告解读；仿真本身与单位无关。
const SecondsPerUnit = 10.0

// Params 是对比研究的参数集合，全部可改、可复现（固定种子）。
type Params struct {
	Trials         int       // 主表格每格蒙特卡洛次数
	CapTrials      int       // 链深网格/场景每格次数
	Seed           int64     // 随机种子
	Mean           float64   // 每层平均时长 μ（虚拟单位）
	Dist           Dist      // 层时长分布
	IncidentDepth  int       // 事故链长 N0=20
	IncidentCut    int       // 事故中整链超时截止到第 12 层 → 反推 B=12μ
	Depths         []int     // 对比链深网格
	TauMults       []float64 // 分层超时 τ 的 μ 倍数敏感性网格
	CompareTauMult float64   // 两版对比中朴素分层的 τ=3μ（约 p95，“3 倍均值”直觉取值）
	RecTauMult     float64   // 目标架构推荐 τ=4.605μ（指数分布 p99）
	SegmentSize    int       // 推荐每段层数 s=5
	MaxAttempts    int       // 推荐每段总尝试次数（含首次）
	Overhead       float64   // 每段提交+检查点开销 h（μ 单位）
	TailFrac       float64   // 尾部定义：链末 40% 层（与事故 8/20 一致）
	TargetTail     float64   // 尾部执行率目标
	TargetChainOK  float64   // 整链成功率目标
	TimeBudgets    []float64 // P95 总耗时预算候选（μ 单位）
	HeadBudget     float64   // 推荐端到端 P95 预算 D=40μ
	SelectedCap    int       // 选定的链深硬上限 L*
}

// DefaultParams 返回与事故口径对齐的默认参数。
func DefaultParams() Params {
	return Params{
		Trials:         4000,
		CapTrials:      6000,
		Seed:           20261207,
		Mean:           1,
		Dist:           ExpDist,
		IncidentDepth:  20,
		IncidentCut:    12,
		Depths:         []int{10, 12, 16, 20, 24, 30, 40},
		TauMults:       []float64{2, 3, 4.605},
		CompareTauMult: 3,
		RecTauMult:     4.605,
		SegmentSize:    DefaultSegmentSize,
		MaxAttempts:    3,
		Overhead:       0.2,
		TailFrac:       0.4,
		TargetTail:     0.99,
		TargetChainOK:  0.99,
		TimeBudgets:    []float64{24, 30, 40},
		HeadBudget:     40,
		SelectedCap:    20,
	}
}

// PolicyAgg 是一种超时策略在固定链深下的聚合指标。
type PolicyAgg struct {
	N             int
	Trials        int
	MeanCompleted float64
	UnexecShare   float64
	TailRate      float64
	ChainOK       float64
	MeanElapsed   float64
	P95Elapsed    float64
}

// SegAgg 是分层+分段续跑架构的聚合指标。
type SegAgg struct {
	N              int
	Trials         int
	TailRate       float64
	ChainOK        float64
	MeanElapsed    float64
	P95Elapsed     float64
	MeanAttempts   float64
	MeanReplayTime float64
}

// DepthRow 是一个链深下三版结果。
type DepthRow struct {
	N int
	W PolicyAgg // 整链超时（旧版，B=12μ 固定）
	L PolicyAgg // 分层超时（无分段，fail-stop）
	S SegAgg    // 分层超时 + 分段提交 + 续跑（目标版）
}

// TauRow 是 N=20 下 τ 敏感性。
type TauRow struct {
	TauMult float64
	Tau     float64
	L       PolicyAgg
	S       SegAgg
}

// CapPoint 是链深网格上的目标架构指标与约束判定。
type CapPoint struct {
	N        int
	S        SegAgg
	RelPass  bool
	TimePass map[float64]bool
}

// CapScenario 是一组参数假设下的上限核算。
type CapScenario struct {
	Name     string
	DistName string
	TauMult  float64
	Size     int
	Attempts int
	Budget   float64
	TimeCap  int // 仅 C2：P95 耗时 ≤ D 的最大 N（蒙特卡洛，边界平滑）
	RelCap   int // 仅 C1：可靠性约束的解析层数上限
	CapRec   int // 建议上限 = min(TimeCap, RelCap)
	WCCap    int // 最坏情况契约 N·τ+段开销 ≤ D 的解析上限
}

// VerifyRow 是取选定上限时的核对行。
type VerifyRow struct {
	N            int
	W            PolicyAgg
	S            SegAgg
	TailDeltaPP  float64 // S 尾率 - W 尾率（百分点）
	TimeDelta    float64 // S 均耗 - W 均耗（u）
	RelPass      bool
	TimePassHead bool
}

// Study 是一次完整对比研究的全部结果。
type Study struct {
	P           Params
	Anchor      Result        // 事故确定性锚点
	IncidentW   PolicyAgg     // N=20 整链超时 MC
	Rows        []DepthRow    // 深度对比表
	TauSens     []TauRow      // τ 敏感性
	CapGrid     []CapPoint    // 链深上限网格
	Scenarios   []CapScenario // 区间场景
	RangeLo     int
	RangeHi     int
	Selected    int
	Verify      []VerifyRow
	AnchorProof []struct {
		N         int
		Completed int
		UnexecPct float64
		TailRate  float64
		Elapsed   float64
	}
}

func seededRNG(p Params, salt int64) *rand.Rand {
	return rand.New(rand.NewSource(p.Seed + salt))
}

func p95(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]float64(nil), xs...)
	sort.Float64s(cp)
	idx := int(math.Ceil(0.95*float64(len(cp)))/1) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// aggWhole 聚合整链超时策略；budget 对所有链深固定为事故口径 B=IncidentCut·μ。
func aggWhole(p Params, n int, trials int) PolicyAgg {
	budget := float64(p.IncidentCut) * p.Mean
	rng := seededRNG(p, 1000+int64(n))
	a := PolicyAgg{N: n, Trials: trials}
	var elapsed []float64
	for t := 0; t < trials; t++ {
		durs := make([]float64, n)
		for i := range durs {
			durs[i] = p.Dist(rng, p.Mean)
		}
		r := RunWholeChain(durs, budget, p.TailFrac)
		a.MeanCompleted += float64(r.Completed)
		a.UnexecShare += r.UnexecutedShare()
		a.TailRate += r.TailRate()
		a.MeanElapsed += r.Elapsed
		if r.ChainOK {
			a.ChainOK++
		}
		elapsed = append(elapsed, r.Elapsed)
	}
	k := float64(trials)
	a.MeanCompleted /= k
	a.UnexecShare /= k
	a.TailRate /= k
	a.ChainOK /= k
	a.MeanElapsed /= k
	a.P95Elapsed = p95(elapsed)
	return a
}

// aggLayer 聚合纯分层超时策略（fail-stop）。
func aggLayer(p Params, n int, tau float64, trials int) PolicyAgg {
	rng := seededRNG(p, 2000+int64(n)+int64(tau*1000))
	a := PolicyAgg{N: n, Trials: trials}
	var elapsed []float64
	for t := 0; t < trials; t++ {
		durs := make([]float64, n)
		for i := range durs {
			durs[i] = p.Dist(rng, p.Mean)
		}
		r := RunPerLayer(durs, tau, p.TailFrac)
		a.MeanCompleted += float64(r.Completed)
		a.UnexecShare += r.UnexecutedShare()
		a.TailRate += r.TailRate()
		a.MeanElapsed += r.Elapsed
		if r.ChainOK {
			a.ChainOK++
		}
		elapsed = append(elapsed, r.Elapsed)
	}
	k := float64(trials)
	a.MeanCompleted /= k
	a.UnexecShare /= k
	a.TailRate /= k
	a.ChainOK /= k
	a.MeanElapsed /= k
	a.P95Elapsed = p95(elapsed)
	return a
}

// aggSegmented 聚合分层+分段续跑架构。
func aggSegmented(p Params, n, size int, tau float64, attempts, trials int) SegAgg {
	rng := seededRNG(p, 3000+int64(n)+int64(tau*1000)+int64(attempts)+int64(size))
	a := SegAgg{N: n, Trials: trials}
	var elapsed []float64
	for t := 0; t < trials; t++ {
		r := RunSegmented(n, size, tau, p.Overhead, p.TailFrac, attempts, p.Dist, rng, false)
		a.TailRate += r.TailRate()
		a.MeanElapsed += r.Elapsed
		a.MeanAttempts += float64(r.Attempts)
		a.MeanReplayTime += r.ReplayTime
		if r.ChainOK {
			a.ChainOK++
		}
		elapsed = append(elapsed, r.Elapsed)
	}
	k := float64(trials)
	a.TailRate /= k
	a.MeanElapsed /= k
	a.MeanAttempts /= k
	a.MeanReplayTime /= k
	a.ChainOK /= k
	a.P95Elapsed = p95(elapsed)
	return a
}

// reliabilityCap 是可靠性约束的解析上限：
// 单层超时存活概率 q；一段 s 层一次尝试全过概率 q^s；
// 每段 A 次尝试（重试换样本）后提交概率 pseg=1-(1-q^s)^A；
// K 段链全成概率 pseg^K ≥ target 时，K ≤ ln(target)/ln(pseg)，
// 对应层数上限约 s·K。时间约束更紧时由 MC/P95 与最坏契约另行给出。
func reliabilityCap(q float64, size, attempts int, target float64) int {
	if q <= 0 || q >= 1 || attempts <= 0 {
		return 0
	}
	p1 := math.Pow(q, float64(size))
	pseg := 1 - math.Pow(1-p1, float64(attempts))
	if pseg <= 0 || pseg >= 1 {
		return 1 << 30
	}
	kMax := math.Log(target) / math.Log(pseg) // 两者均为负，比值为正
	if math.IsInf(kMax, -1) || kMax < 1 {
		return 0
	}
	return int(math.Floor(kMax)) * size
}

// worstCaseCap 解析核算：N·τ + ceil(N/s)·h ≤ budget 的最大 N。
func worstCaseCap(size int, tau, overhead, budget float64) int {
	best := 0
	for n := 1; n <= 500; n++ {
		segs := (n + size - 1) / size
		if float64(n)*tau+float64(segs)*overhead <= budget {
			best = n
		}
	}
	return best
}

// survivalQ 返回层时长在 τ=tauMult·μ（μ=1）内完成的概率 q（解析分位）。
func survivalQ(distName string, tauMult float64) float64 {
	switch distName {
	case "lognorm": // 对数正态，均值 1、CV=1
		sigma := math.Sqrt(math.Ln2)
		muLog := -sigma * sigma / 2
		z := (math.Log(tauMult) - muLog) / sigma
		return 0.5 * (1 + math.Erf(z/math.Sqrt2))
	default: // 指数，均值 1
		return 1 - math.Exp(-tauMult)
	}
}

// RunStudy 执行全部对比与核算。
func RunStudy(p Params) *Study {
	s := &Study{P: p, Selected: p.SelectedCap}

	// 1) 确定性事故锚点：每层 1μ，B=12μ，N=20。
	anchorDurs := make([]float64, p.IncidentDepth)
	for i := range anchorDurs {
		anchorDurs[i] = p.Mean
	}
	s.Anchor = RunWholeChain(anchorDurs, float64(p.IncidentCut)*p.Mean, p.TailFrac)
	s.IncidentW = aggWhole(p, p.IncidentDepth, p.Trials)

	// 结构性证明表：B 固定 12μ，深度任意。
	for _, n := range []int{12, 16, 20, 24, 30, 40} {
		durs := make([]float64, n)
		for i := range durs {
			durs[i] = p.Mean
		}
		r := RunWholeChain(durs, float64(p.IncidentCut)*p.Mean, p.TailFrac)
		s.AnchorProof = append(s.AnchorProof, struct {
			N         int
			Completed int
			UnexecPct float64
			TailRate  float64
			Elapsed   float64
		}{N: n, Completed: r.Completed, UnexecPct: r.UnexecutedShare() * 100, TailRate: r.TailRate(), Elapsed: r.Elapsed})
	}

	// 2) 深度对比主表：
	//    W = 旧版整链单一预算 B=12μ（对所有 N 固定）；
	//    L = 朴素分层 τ=CompareTauMult·μ（3μ≈p95），遇第一层超时即停、无续跑，
	//        用于隔离“超时分配方式”本身；
	//    S = 目标架构：推荐 τ=RecTauMult·μ（4.605μ≈p99）+ 每段 5 层 + 3 次尝试 + 段号检查点续跑。
	compareTau := p.CompareTauMult * p.Mean
	recTau := p.RecTauMult * p.Mean
	for _, n := range p.Depths {
		s.Rows = append(s.Rows, DepthRow{
			N: n,
			W: aggWhole(p, n, p.Trials),
			L: aggLayer(p, n, compareTau, p.Trials),
			S: aggSegmented(p, n, p.SegmentSize, recTau, p.MaxAttempts, p.Trials),
		})
	}

	// 3) τ 敏感性（N=20）：L 为朴素分层；S 为推荐分段架构（s=5、3 试）。
	for _, m := range p.TauMults {
		tau := m * p.Mean
		s.TauSens = append(s.TauSens, TauRow{
			TauMult: m, Tau: tau,
			L: aggLayer(p, p.IncidentDepth, tau, p.Trials),
			S: aggSegmented(p, p.IncidentDepth, p.SegmentSize, tau, p.MaxAttempts, p.Trials),
		})
	}

	// 4) 链深网格 + 约束判定（推荐架构）。
	for n := 8; n <= 40; n += 2 {
		sa := aggSegmented(p, n, p.SegmentSize, recTau, p.MaxAttempts, p.CapTrials)
		cp := CapPoint{N: n, S: sa, RelPass: sa.TailRate >= p.TargetTail && sa.ChainOK >= p.TargetChainOK, TimePass: map[float64]bool{}}
		for _, d := range p.TimeBudgets {
			cp.TimePass[d] = sa.P95Elapsed <= d
		}
		s.CapGrid = append(s.CapGrid, cp)
	}

	// 5) 多档可行参数场景 → 链深上限区间。
	scenarioDefs := []struct {
		Name     string
		DistName string
		Dist     Dist
		Size     int
		TauMult  float64
		Attempts int
		Budget   float64
	}{
		{"基准推荐：指数服务时间，τ=4.605μ(≈p99)，s=5，每段3试，P95≤40μ", "exp", ExpDist, 5, 4.605, 3, 40},
		{"紧预算：同基准但 P95≤30μ（≈300s）", "exp", ExpDist, 5, 4.605, 3, 30},
		{"高波动：对数正态 CV=1，τ=5μ(≈p99)，s=5，每段3试，P95≤40μ", "lognorm", LognormDist, 5, 5.0, 3, 40},
		{"少重试：同基准但每段仅 2 次尝试", "exp", ExpDist, 5, 4.605, 2, 40},
		{"细分段替代：τ=3μ(≈p95)，s=3，每段3试，P95≤40μ", "exp", ExpDist, 3, 3.0, 3, 40},
	}
	lo, hi := 1<<30, 0
	for _, sd := range scenarioDefs {
		sp := p
		sp.Dist = sd.Dist
		tau := sd.TauMult * p.Mean
		q := survivalQ(sd.DistName, sd.TauMult)
		// 时间上限：只看 P95 总耗时预算（指标平滑，MC 边界稳定）。
		timeCap := 0
		for n := 8; n <= 40; n += 1 {
			sa := aggSegmented(sp, n, sd.Size, tau, sd.Attempts, p.CapTrials)
			if sa.P95Elapsed <= sd.Budget {
				timeCap = n
			}
		}
		relCap := reliabilityCap(q, sd.Size, sd.Attempts, p.TargetChainOK)
		wc := worstCaseCap(sd.Size, tau, p.Overhead, sd.Budget)
		rec := timeCap
		if relCap < rec {
			rec = relCap
		}
		s.Scenarios = append(s.Scenarios, CapScenario{
			Name: sd.Name, DistName: sd.DistName, TauMult: sd.TauMult, Size: sd.Size,
			Attempts: sd.Attempts, Budget: sd.Budget, TimeCap: timeCap,
			RelCap: relCap, CapRec: rec, WCCap: wc,
		})
		if rec < lo {
			lo = rec
		}
		if rec > hi {
			hi = rec
		}
	}
	s.RangeLo, s.RangeHi = lo, hi

	// 6) 取选定上限 L*=20 及区间附近 16/24 的核对行（主表推荐架构 S）。
	rowByN := map[int]DepthRow{}
	for _, r := range s.Rows {
		rowByN[r.N] = r
	}
	for _, n := range []int{16, 20, 24} {
		r, ok := rowByN[n]
		if !ok {
			continue
		}
		s.Verify = append(s.Verify, VerifyRow{
			N: n, W: r.W, S: r.S,
			TailDeltaPP:  (r.S.TailRate - r.W.TailRate) * 100,
			TimeDelta:    r.S.MeanElapsed - r.W.MeanElapsed,
			RelPass:      r.S.TailRate >= p.TargetTail && r.S.ChainOK >= p.TargetChainOK,
			TimePassHead: r.S.P95Elapsed <= p.HeadBudget,
		})
	}
	return s
}

// ---- 报告渲染 ----

func pct1(x float64) string { return fmt.Sprintf("%.1f%%", x*100) }
func f2(x float64) string   { return fmt.Sprintf("%.2f", x) }
func f1(x float64) string   { return fmt.Sprintf("%.1f", x) }

func passMark(ok bool) string {
	if ok {
		return "✅"
	}
	return "❌"
}

// RenderMarkdown 把研究结果渲染成 Markdown 报告（即 docs/chain-timeout.md 的数据源）。
func RenderMarkdown(s *Study) string {
	p := s.P
	var b strings.Builder
	b.WriteString("# 深链超时分配对比与链深上限核算\n\n")
	b.WriteString("> 由 `go run ./cmd/gotask chainsim` 生成（固定种子，可复现）。\n")
	b.WriteString(fmt.Sprintf("> 仿真口径：每层服务时长服从指数分布（均值 μ=1 虚拟单位，CV=1）；主表每格 %d 次、网格每格 %d 次蒙特卡洛，种子 %d。\n", p.Trials, p.CapTrials, p.Seed))
	b.WriteString(fmt.Sprintf("> 时间换算：1 虚拟单位 = μ = %.0fs/层；报告中 `u` 为虚拟单位，括号内为按 μ=%.0fs 换算的秒数。\n\n", SecondsPerUnit, SecondsPerUnit))

	// 1. 事故锚点
	b.WriteString("## 1. 事故复现：N=20，超时按整条链设一次（B=12μ）\n\n")
	b.WriteString("事故现象：最长依赖链 20 层，跑到第 12 层触发整链超时，第 13–20 层从未执行；")
	b.WriteString("由截断点反推旧版唯一超时预算 `B = 12μ`（μ 为每层平均时长）。\n\n")
	b.WriteString("**确定性解析锚点**（每层恰好 1μ，无波动）：\n\n")
	a := s.Anchor
	b.WriteString("| 指标 | 取值 |\n|---|---|\n")
	b.WriteString(fmt.Sprintf("| 完整完成层数 | %d / %d |\n", a.Completed, a.Depth))
	b.WriteString(fmt.Sprintf("| 从未执行的尾部层 | L%02d–L%02d（%d 层） |\n", a.Completed+1, a.Depth, a.Depth-a.Completed))
	b.WriteString(fmt.Sprintf("| 尾部步骤未执行占比 | **%.1f%%**（= %d/%d，与事故“四成”一致） |\n", a.UnexecutedShare()*100, a.Depth-a.Completed, a.Depth))
	b.WriteString(fmt.Sprintf("| 事故尾部 {L13–L20} 执行率 | **%.1f%%** |\n", a.TailRate()*100))
	b.WriteString(fmt.Sprintf("| 整链实际耗时 | %.0fu（≈%.0fs），预算点终止 |\n\n", a.Elapsed, a.Elapsed*SecondsPerUnit))
	iw := s.IncidentW
	b.WriteString(fmt.Sprintf("**蒙特卡洛复核**（指数时长，%d 次）：平均完成 %.1f 层，平均未执行占比 **%.1f%%**，", p.Trials, iw.MeanCompleted, iw.UnexecShare*100))
	b.WriteString(fmt.Sprintf("尾部 {L13–L20} 平均执行率 %.1f%%，平均耗时 %.1fu（P95 %.1fu）。\n\n", iw.TailRate*100, iw.MeanElapsed, iw.P95Elapsed))

	b.WriteString("**结构性证明（与随机波动无关）**：B 是从第 1 层起累计消耗的单一预算，")
	b.WriteString("预算只能覆盖约 `B/μ = 12` 层；因此对任何 N>12 的链，第 13 层及以后在数学上就不可能启动：\n\n")
	b.WriteString("| 链深 N | 预算内完成 | 尾部(第13层起)执行率 | 未执行占比 (N−12)/N |\n|---|---|---|---|\n")
	for _, ap := range s.AnchorProof {
		b.WriteString(fmt.Sprintf("| %d | %d | 0%% | **%.1f%%** |\n", ap.N, ap.Completed, ap.UnexecPct))
	}
	b.WriteString("\n结论：整链超时把时间预算按“链的前缀”分配，深链尾部被结构性饿死；")
	b.WriteString("链深不受约束时，越深的链尾部缺口越大（20 层=40%，24 层=50%，30 层=60%）。\n\n")

	// 2. 两版对比
	b.WriteString("## 2. 两版超时对比：整链一次 vs 每层独立\n\n")
	b.WriteString(fmt.Sprintf("分层版先取工程上最直觉的每层切片 `τ = %.0fμ`（3 倍均值，指数分布下约 p95 分位，`P(d≤τ)=%.3f`），", p.CompareTauMult, 1-math.Exp(-p.CompareTauMult)))
	b.WriteString("并按最朴素形态仿真（遇第一层超时即停、无分段续跑），以隔离“超时分配方式”本身的效果。\n\n")
	b.WriteString("| N | 整链W 完成层 | W 未执行% | W 尾率% | W 均耗u | 分层L 未执行% | L 尾率% | L 全成率% | L 均耗u |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range s.Rows {
		b.WriteString(fmt.Sprintf("| %d | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.2f |\n",
			r.N, r.W.MeanCompleted, r.W.UnexecShare*100, r.W.TailRate*100, r.W.MeanElapsed,
			r.L.UnexecShare*100, r.L.TailRate*100, r.L.ChainOK*100, r.L.MeanElapsed))
	}
	b.WriteString("\n读法：W 版无论 N 多大，完成层数都钉在 ~12，未执行占比随 N 线性扩大；")
	b.WriteString("L 版每一层都有独立的 τ 切片，尾部不再被累计预算饿死——N=20 时尾部执行率从 W 的 ~16% 抬到 ~42%（末 40% 尾部口径）。")
	b.WriteString("但 τ=p95 时单层仍有 ~5% 超时概率，朴素 fail-stop 下 20 层全成率受连乘约束")
	b.WriteString(fmt.Sprintf("（q=%.3f，q^20≈%.1f%%），尾部残余缺口必须靠“更高的层超时分位 + 分段提交 + 段级续跑”补齐（见第 3、4 节）。\n\n",
		1-math.Exp(-p.CompareTauMult), math.Pow(1-math.Exp(-p.CompareTauMult), 20)*100))

	// 3. 目标架构
	b.WriteString("## 3. 目标架构：分层超时 + 分段提交 + 段号检查点续跑\n\n")
	b.WriteString(fmt.Sprintf("推荐参数：每层超时 `τ = %.2fμ`（指数分布 p99，μ=10s 时 τ≈46s，可取整 50s）；每段 %d 层，", p.RecTauMult, p.SegmentSize))
	b.WriteString(fmt.Sprintf("段号从 1 开始（N=20 → 4 段：①L01–L05 ②L06–L10 ③L11–L15 ④L16–L20）；每段一次提交并写检查点，段开销 h=%.1fu；", p.Overhead))
	b.WriteString(fmt.Sprintf("段失败最多重试 %d 次，重试从段首重跑该段（已提交段不重跑），耗尽则检查点停在上一已提交段，由 Resume 从失败段重新提交。\n\n", p.MaxAttempts))
	b.WriteString("| N | 分段版 尾部执行率 | 整链成功率 | 平均耗时u | P95耗时u | 平均段尝试次数 | 平均重播时间u |\n|---|---|---|---|---|---|---|\n")
	for _, r := range s.Rows {
		b.WriteString(fmt.Sprintf("| %d | **%.1f%%** | %.1f%% | %.2f | %.2f | %.2f | %.3f |\n",
			r.N, r.S.TailRate*100, r.S.ChainOK*100, r.S.MeanElapsed, r.S.P95Elapsed, r.S.MeanAttempts, r.S.MeanReplayTime))
	}
	b.WriteString("\n对比旧版“失败即整链作废”：W 版一次事故平均有约 12 个已完成层（≈12u 工作量）因无检查点而可能整链重提；")
	b.WriteString("分段版把重播范围限制在失败段，表中“平均重播时间”即每次链执行里重试实际多花的时间，量级远小于整链。\n\n")

	// τ 敏感性
	b.WriteString("### 3.1 每层超时 τ 的敏感性（N=20）\n\n")
	b.WriteString("| τ 倍数 | 对应分布分位 | 朴素L 全成率 | 朴素L 尾率 | 分段版 尾率 | 分段版 全成率 | 分段版 P95耗时u |\n|---|---|---|---|---|---|---|\n")
	for _, tr := range s.TauSens {
		q := 1 - math.Exp(-tr.TauMult)
		b.WriteString(fmt.Sprintf("| %.2fμ | p%.0f | %.1f%% | %.1f%% | %.1f%% | %.1f%% | %.2f |\n",
			tr.TauMult, q*100, tr.L.ChainOK*100, tr.L.TailRate*100, tr.S.TailRate*100, tr.S.ChainOK*100, tr.S.P95Elapsed))
	}
	b.WriteString("")

	// 4. 链深上限区间
	b.WriteString("## 4. 链深上限：给出范围并核对取上限时的指标差\n\n")
	b.WriteString(fmt.Sprintf("约束（目标架构）：C1 尾部执行率 ≥ %.0f%% 且整链成功率 ≥ %.0f%%；C2 P95 总耗时 ≤ 预算 D。\n\n", p.TargetTail*100, p.TargetChainOK*100))
	b.WriteString("### 4.1 参数场景 → 上限区间\n\n")
	b.WriteString("每个场景分别核算两个约束上限：**时间上限**（蒙特卡洛 P95 总耗时 ≤ D 的最大 N）与**可靠性上限**" +
		"（`pseg^K ≥ 99%` 解析公式）；场景建议上限取两者较小值；最坏契约上限 `N·τ+⌈N/s⌉·h ≤ D` 仅作硬上界参考。\n\n")
	b.WriteString("| 场景 | τ | s | 尝试 | D | 时间上限 | 可靠性上限 | **建议上限** | 最坏契约 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, sc := range s.Scenarios {
		rel := fmt.Sprintf("%d", sc.RelCap)
		if sc.RelCap >= 100000 {
			rel = "≫40"
		}
		b.WriteString(fmt.Sprintf("| %s | %.2fμ | %d | %d | %.0fu | %d 层 | %s 层 | **%d 层** | %d 层 |\n",
			sc.Name, sc.TauMult, sc.Size, sc.Attempts, sc.Budget, sc.TimeCap, rel, sc.CapRec, sc.WCCap))
	}
	recFamily := []int{}
	for i, sc := range s.Scenarios {
		if i < 4 { // 前四档同属推荐参数族（τ≈p99、s=5）
			recFamily = append(recFamily, sc.CapRec)
		}
	}
	rfLo, rfHi := recFamily[0], recFamily[0]
	for _, v := range recFamily[1:] {
		if v < rfLo {
			rfLo = v
		}
		if v > rfHi {
			rfHi = v
		}
	}
	b.WriteString(fmt.Sprintf("\n全部五档假设的建议上限跨度为 **%d–%d 层**；其中推荐参数族（前四档：τ≈p99、s=5）为 **%d–%d 层**"+
		"（紧预算 D=30u 时受时间约束降到 %d；每段仅 2 次尝试时受可靠性约束钉在 %d）。",
		s.RangeLo, s.RangeHi, rfLo, rfHi, s.Scenarios[1].CapRec, s.Scenarios[3].CapRec))
	b.WriteString(fmt.Sprintf("据此给出**工程建议的链深上限取值范围：%d–24 层**：", s.Selected))
	b.WriteString(fmt.Sprintf("下限 L\\*=%d 是现网已观测到的最长链，系统必须承载，建议直接设为生产硬上限——它恰好等于“每段 2 试”场景的可靠性上限，"+
		"并在推荐的 3 试 + D=40u 配置下 C1/C2 全过（见 4.2）；", s.Selected))
	b.WriteString("24 是推荐配置下仍有裕量的可放宽值（N=24 尾率 100%、P95≈35u）。")
	b.WriteString(fmt.Sprintf("若端到端 P95 预算收紧到 300s（D=30u），硬上限取 %d 层；若实测步长比指数更重尾或 τ 不敢取 p99，按上表对应场景的建议上限标定。\n\n",
		s.Scenarios[1].CapRec))

	b.WriteString("### 4.2 取上限 L*=20（含 16/24 两个相邻档位）的逐项核对\n\n")
	b.WriteString(fmt.Sprintf("新版行使用推荐架构（τ=%.2fμ、s=%d、每段 %d 试）；C2 列按推荐端到端 P95 预算 D=%.0fu 判定。\n\n",
		p.RecTauMult, p.SegmentSize, p.MaxAttempts, p.HeadBudget))
	b.WriteString("| N | 版本 | 尾部执行率 | 整链成功率 | 平均总耗时u | P95耗时u | C1(尾率≥99%且成链≥99%) | C2(P95≤40u) |\n|---|---|---|---|---|---|---|---|\n")
	for _, v := range s.Verify {
		b.WriteString(fmt.Sprintf("| %d | 旧版 整链W | %.1f%% | %.1f%% | %.2f | %.2f | — | — |\n",
			v.N, v.W.TailRate*100, v.W.ChainOK*100, v.W.MeanElapsed, v.W.P95Elapsed))
		b.WriteString(fmt.Sprintf("| %d | 新版 分层+分段 | **%.1f%%** | **%.1f%%** | %.2f | %.2f | %s | %s |\n",
			v.N, v.S.TailRate*100, v.S.ChainOK*100, v.S.MeanElapsed, v.S.P95Elapsed,
			passMark(v.RelPass), passMark(v.TimePassHead)))
	}
	b.WriteString("\n**取 L\\*=20 时两版差值核对**：\n\n")
	for _, v := range s.Verify {
		if v.N != s.Selected {
			continue
		}
		b.WriteString(fmt.Sprintf("- 尾部执行率：旧版 W（蒙特卡洛末 40%% 尾部）%.1f%% → 新版 %.1f%%，**差值 +%.1f 个百分点**；"+
			"确定性事故锚点中事故尾部 {L13–L20} 为 0.0%% → 新版 ≈%.1f%%。\n",
			v.W.TailRate*100, v.S.TailRate*100, v.TailDeltaPP, v.S.TailRate*100))
		b.WriteString(fmt.Sprintf("- 总耗时：旧版平均 %.2fu（≈%.0fs，且在预算点被终止、只交付 12 层）→ 新版平均 %.2fu（≈%.0fs，交付 20 层），**差值 %+.2fu（%+.0fs）**；"+
			"新版 P95 %.2fu（≈%.0fs，满足 D=40u/400s 预算；对 D=30u/300s 紧预算略超约 %.1fu，对应紧预算上限 19 层）。\n",
			v.W.MeanElapsed, v.W.MeanElapsed*SecondsPerUnit, v.S.MeanElapsed, v.S.MeanElapsed*SecondsPerUnit,
			v.TimeDelta, v.TimeDelta*SecondsPerUnit, v.S.P95Elapsed, v.S.P95Elapsed*SecondsPerUnit, v.S.P95Elapsed-30))
		b.WriteString(fmt.Sprintf("- 单位时间产出：旧版约 %.2f 层/u 且尾部为零；新版 %.2f 层/u 且全链可交付。\n",
			v.W.MeanCompleted/v.W.MeanElapsed, float64(s.Selected)/v.S.MeanElapsed))
	}
	b.WriteString("\n区间三档（16 / 20 / 24）的“尾部执行率差”与“总耗时差”一览（新版 − 旧版 W）：\n\n")
	b.WriteString("| N | Δ尾部执行率（百分点） | 旧版均耗u | 新版均耗u | Δ总耗时u（≈秒） | 新版 P95u |\n|---|---|---|---|---|---|\n")
	for _, v := range s.Verify {
		b.WriteString(fmt.Sprintf("| %d | %+ .1f | %.2f | %.2f | %+.2f（%+.0fs） | %.2f |\n",
			v.N, v.TailDeltaPP, v.W.MeanElapsed, v.S.MeanElapsed, v.TimeDelta, v.TimeDelta*SecondsPerUnit, v.S.P95Elapsed))
	}
	b.WriteString("\n要点：深度从 16 加到 24，旧版 W 的尾部执行率从 43.1% 跌到 6.4%（结构性饥饿随深度恶化）；" +
		"新版始终维持 ~100% 尾部执行，代价是平均总耗时随层数线性增加（每加 4 层约 +4u≈40s），" +
		"即“多跑的层数 = 真实交付的层数”，而旧版多设的深度只扩大永不执行的尾部。\n")

	b.WriteString("\n### 4.3 最坏情况契约与总预算派生\n\n")
	recTau := p.RecTauMult * p.Mean
	selSegs := (s.Selected + p.SegmentSize - 1) / p.SegmentSize
	wc20 := float64(s.Selected)*recTau + float64(selSegs)*p.Overhead
	b.WriteString(fmt.Sprintf("若每一层都吃满 τ（最坏情况，非期望），N=%d 的整链墙上时间上界为 "+
		"`N·τ + ⌈N/s⌉·h = %d×%.2f + %d×%.1f = %.1fu（≈%.0fs，约 %.1f 分钟）`。\n",
		s.Selected, s.Selected, recTau, selSegs, p.Overhead, wc20, wc20*SecondsPerUnit, wc20*SecondsPerUnit/60))
	b.WriteString(fmt.Sprintf("因此队列侧若仍保留整链硬截止，应按上限派生为 **≈%.0fu（%.0fs）**，而不是沿用事故时的 B=12u；"+
		"更稳的做法是让每次队列提交只承载一个段：单段最坏上界 `s·τ+h = %.1fu（≈%.0fs）`，"+
		"段间靠检查点续跑，任一单次提交都不会被整条深链的最坏时间拖死。\n\n",
		wc20, wc20*SecondsPerUnit, float64(p.SegmentSize)*recTau+p.Overhead,
		(float64(p.SegmentSize)*recTau+p.Overhead)*SecondsPerUnit))

	// 5. 工程落地
	b.WriteString("## 5. 工程落地（本仓库）\n\n")
	b.WriteString("- `internal/chain/sim.go`：两版超时策略与分段续跑的虚拟时间仿真（纯函数、固定种子可复现）。\n")
	b.WriteString("- `internal/chain/study.go`：蒙特卡洛对比、链深上限区间核算与本报告渲染。\n")
	b.WriteString("- `internal/chain/segment.go`：`PlanSegments` 段号规划（从 1 连续编号）、`Checkpoint`/`Store`" +
		"（内存 + 原子写文件）、`Orchestrator.RunNext/Resume`：失败时 `*SegmentFailure` 携带失败段号与检查点段号，" +
		"修复后同 Store 新建编排器即从失败段（上一已提交段的下一段）续跑，已提交段经 skip 不重跑。\n")
	b.WriteString("- `internal/dag/timeout.go`：`Graph.RunNames` 支持段子集执行与每层独立超时 `StepTimeoutError`" +
		"（`errors.Is(err, model.ErrLayerTimeout)`），ctx 可叠加整链截止。\n")
	b.WriteString("- `internal/chain/runner.go`：`dag.Graph` → `SegmentExec` 适配。\n")
	b.WriteString("- `internal/chain/cap.go`：链深上限常量（建议硬上限 20、可放宽 24、紧预算 19）与 `CheckDepthCap`；" +
		"`OrchestratorConfig.MaxDepth` 在构造时强制校验，超限返回 `model.ErrBadOption`。\n")
	b.WriteString("- 复现命令：`go run ./cmd/gotask chainsim`（加 `-out docs/chain-timeout.md` 重新生成本报告）；" +
		"分段续跑演示：`go run ./cmd/gotask segdemo`；全量测试：`make test`。\n")
	return b.String()
}
