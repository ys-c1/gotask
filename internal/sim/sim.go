// Package sim 用确定性蒙特卡洛模拟核对各档默认动作的代价。
//
// 两个经验锚点来自生产观测，本包的参数经过标定可复现它们：
//   - 全局默认通过：超时单中 12% 是本应拒绝的坏单（误放行）；
//   - 全局默认拒绝：超时单平均阻塞时长是默认通过的 4 倍。
//
// 在此之上对同一批请求分别跑「全局通过 / 全局拒绝 / 分档策略」，
// 逐档输出误放行率与阻塞时长，并给出相对两个极端基线的差值。
package sim

import (
	"math/rand"
	"sort"

	"gotask/internal/approval"
	"gotask/internal/model"
)

// Calib 是单个风险档的标定参数，全部来自生产观测的分档拆解。
type Calib struct {
	// Share 该档占总请求的比例，各档之和应为 1。
	Share float64
	// TimeoutRate 该档审批超时的概率。
	TimeoutRate float64
	// BadFrac 超时单中「本应拒绝」的坏单占比。
	BadFrac float64
	// RemediateSec 自动拒绝后整改并重新提交所需秒数。
	RemediateSec float64
	// ExpectAct 该档在被测策略下应落下的动作，用于校验抽样与策略边界一致。
	ExpectAct string
	// AmountLo/AmountHi 该档金额的抽样区间（含）。
	AmountLo, AmountHi int64
	// BlastLo/BlastHi 该档影响面的抽样区间（含）。
	BlastLo, BlastHi int
}

// Config 是一次模拟的全部输入。
type Config struct {
	N            int
	Seed         int64
	TimeoutSec   float64 // 闸门超时阈值，所有档共用的基础等待
	EscalateSec  float64 // 升级处置的额外耗时
	EscalateMiss float64 // 升级链路残余漏判率
	Calib        map[string]Calib
	Policy       approval.Policy
}

// TierStat 是单档核对结果，时长单位秒。
type TierStat struct {
	Tier            string
	Action          string
	Requests        int
	Expired         int
	FalsePass       int     // 分档策略下的误放行笔数
	WouldReject     int     // 同批在全局通过下会被误放行的笔数
	FalsePassRate   float64 // 误放行 / 超时单
	GlobalPassFPR   float64 // 全局通过在同档的误放行率（=BadFrac）
	BlockSec        float64 // 分档策略下超时单平均阻塞
	GlobalPassBlock float64 // 全局通过在同档的阻塞（=TimeoutSec）
	GlobalRejBlock  float64 // 全局拒绝在同档的阻塞（=Timeout+Remediate）
	// 差值
	DeltaFalsePassVsPass float64 // 全局通过误放行率 − 分档误放行率（正值=挽回）
	DeltaBlockVsPass     float64 // 分档阻塞 − 全局通过阻塞（正值=多花）
	DeltaBlockVsReject   float64 // 全局拒绝阻塞 − 分档阻塞（正值=省下）
}

// Result 是整次模拟结果。
type Result struct {
	TotalN              int
	ExpiredN            int
	Tiers               []TierStat
	GlobalPassFalseRate float64 // 锚点一：全局通过 误放行/超时单
	GlobalRejBlock      float64 // 锚点二：全局拒绝平均阻塞
	GlobalPassBlock     float64
	TieredFalseRate     float64
	TieredBlock         float64
}

// Run 执行确定性模拟并逐档汇总。
func Run(cfg Config) (Result, error) {
	if cfg.N <= 0 {
		return Result{}, model.ErrBadOption
	}
	rng := rand.New(rand.NewSource(cfg.Seed))
	tiers := orderedTiers(cfg.Calib)
	// 预算各档累计权重，保证 Share 之和为 1。
	cum := make([]float64, len(tiers))
	var totalShare float64
	for i, t := range tiers {
		totalShare += cfg.Calib[t].Share
		cum[i] = totalShare
	}
	if totalShare < 0.999 || totalShare > 1.001 {
		return Result{}, model.ErrBadPolicy
	}
	agg := map[string]*TierStat{}
	for _, t := range tiers {
		agg[t] = &TierStat{Tier: t}
	}

	globalPassFalse := 0
	globalRejBlockSum := 0.0
	globalPassBlockSum := 0.0
	tieredFalse := 0
	tieredBlockSum := 0.0
	expiredTotal := 0

	for i := 0; i < cfg.N; i++ {
		tierName := pickTier(rng, tiers, cum)
		cb := cfg.Calib[tierName]
		if rng.Float64() >= cb.TimeoutRate {
			continue // 按时审批，不进入超时统计
		}
		amount := cb.AmountLo + rng.Int63n(cb.AmountHi-cb.AmountLo+1)
		blast := cb.BlastLo + rng.Intn(cb.BlastHi-cb.BlastLo+1)
		// 跨维就高：一半请求让金额落在本档、影响面下沉到更低档；
		// 另一半反之。两维都在本档区间也合法（i==本档时）。
		if rng.Intn(2) == 0 && cb.BlastLo > 0 {
			blast = rng.Intn(cb.BlastLo)
		} else if cb.AmountLo > 0 {
			amount = rng.Int63n(cb.AmountLo)
		}
		bad := rng.Float64() < cb.BadFrac
		st := agg[tierName]
		st.Requests++
		st.Expired++
		expiredTotal++

		// 两个全局基线
		globalPassBlockSum += cfg.TimeoutSec
		globalRejBlockSum += cfg.TimeoutSec + cb.RemediateSec
		if bad {
			globalPassFalse++
		}

		// 分档策略：抽样区间设计上必命中本档，再核对动作与标定一致。
		act, hit, err := cfg.Policy.Decide(model.Change{Amount: amount, BlastRadius: blast})
		if err != nil {
			return Result{}, err
		}
		if hit.Name != tierName || act != cb.ExpectAct {
			// 抽样分布与策略边界/动作不一致属于标定错误，直接暴露而不是静默错档。
			return Result{}, model.ErrBadPolicy
		}
		st.Action = act
		falsePass := false
		var block float64
		switch act {
		case approval.AutoApprove:
			falsePass = bad
			block = cfg.TimeoutSec
		case approval.Escalate:
			// 升级仍有残余漏判：坏单按漏判率放行
			falsePass = bad && rng.Float64() < cfg.EscalateMiss
			block = cfg.TimeoutSec + cfg.EscalateSec
		case approval.AutoReject:
			falsePass = false
			block = cfg.TimeoutSec + cb.RemediateSec
		}
		if falsePass {
			st.FalsePass++
			tieredFalse++
		}
		if bad {
			st.WouldReject++
		}
		st.BlockSec += block
		tieredBlockSum += block
	}

	res := Result{TotalN: cfg.N, ExpiredN: expiredTotal}
	for _, name := range tiers {
		st := agg[name]
		cb := cfg.Calib[name]
		if st.Expired > 0 {
			st.FalsePassRate = float64(st.FalsePass) / float64(st.Expired)
			st.GlobalPassFPR = cb.BadFrac
			st.BlockSec /= float64(st.Expired)
		}
		st.GlobalPassBlock = cfg.TimeoutSec
		st.GlobalRejBlock = cfg.TimeoutSec + cb.RemediateSec
		st.DeltaFalsePassVsPass = st.GlobalPassFPR - st.FalsePassRate
		st.DeltaBlockVsPass = st.BlockSec - st.GlobalPassBlock
		st.DeltaBlockVsReject = st.GlobalRejBlock - st.BlockSec
		res.Tiers = append(res.Tiers, *st)
	}
	if expiredTotal > 0 {
		res.GlobalPassFalseRate = float64(globalPassFalse) / float64(expiredTotal)
		res.GlobalPassBlock = globalPassBlockSum / float64(expiredTotal)
		res.GlobalRejBlock = globalRejBlockSum / float64(expiredTotal)
		res.TieredFalseRate = float64(tieredFalse) / float64(expiredTotal)
		res.TieredBlock = tieredBlockSum / float64(expiredTotal)
	}
	return res, nil
}

func orderedTiers(m map[string]Calib) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// pickTier 按累计权重抽一个档名。
func pickTier(rng *rand.Rand, tiers []string, cum []float64) string {
	r := rng.Float64()
	for i, c := range cum {
		if r <= c {
			return tiers[i]
		}
	}
	return tiers[len(tiers)-1]
}

// MainCalib 主流程标定参数，锚定全局通过误放行≈12%、全局拒绝阻塞≈4x。
// 金额/影响面区间与 approval.DefaultMainConfig 的边界严格对齐。
func MainCalib() map[string]Calib {
	return map[string]Calib{
		"L1": {Share: 0.70, TimeoutRate: 0.20, BadFrac: 0.07, RemediateSec: 2700,
			ExpectAct: approval.AutoApprove, AmountLo: 0, AmountHi: approval.DefaultAmountL2,
			BlastLo: 0, BlastHi: approval.DefaultBlastL2},
		"L2": {Share: 0.20, TimeoutRate: 0.15, BadFrac: 0.18, RemediateSec: 18000,
			ExpectAct: approval.Escalate, AmountLo: approval.DefaultAmountL2 + 1, AmountHi: approval.DefaultAmountL3,
			BlastLo: approval.DefaultBlastL2 + 1, BlastHi: approval.DefaultBlastL3},
		"L3": {Share: 0.08, TimeoutRate: 0.10, BadFrac: 0.55, RemediateSec: 79200,
			ExpectAct: approval.AutoReject, AmountLo: approval.DefaultAmountL3 + 1, AmountHi: approval.DefaultAmountL4,
			BlastLo: approval.DefaultBlastL3 + 1, BlastHi: approval.DefaultBlastL4},
		"L4": {Share: 0.02, TimeoutRate: 0.08, BadFrac: 0.90, RemediateSec: 244800,
			ExpectAct: approval.AutoReject, AmountLo: approval.DefaultAmountL4 + 1, AmountHi: approval.DefaultAmountL4 * 10,
			BlastLo: approval.DefaultBlastL4 + 1, BlastHi: approval.DefaultBlastL4 * 10},
	}
}

// SubflowCalib 子流程标定参数：流量小、坏单率系统性更高，最松动作只到升级。
// 区间与 approval.DefaultSubflowConfig 对齐。
func SubflowCalib() map[string]Calib {
	return map[string]Calib{
		"S1": {Share: 0.55, TimeoutRate: 0.22, BadFrac: 0.15, RemediateSec: 10800,
			ExpectAct: approval.Escalate, AmountLo: 0, AmountHi: approval.DefaultSubAmountL2,
			BlastLo: 0, BlastHi: approval.DefaultSubBlastL2},
		"S2": {Share: 0.35, TimeoutRate: 0.16, BadFrac: 0.45, RemediateSec: 57600,
			ExpectAct: approval.AutoReject, AmountLo: approval.DefaultSubAmountL2 + 1, AmountHi: approval.DefaultSubAmountL3,
			BlastLo: approval.DefaultSubBlastL2 + 1, BlastHi: approval.DefaultSubBlastL3},
		"S3": {Share: 0.10, TimeoutRate: 0.10, BadFrac: 0.80, RemediateSec: 172800,
			ExpectAct: approval.AutoReject, AmountLo: approval.DefaultSubAmountL3 + 1, AmountHi: approval.DefaultSubAmountL3 * 10,
			BlastLo: approval.DefaultSubBlastL3 + 1, BlastHi: approval.DefaultSubBlastL3 * 10},
	}
}
