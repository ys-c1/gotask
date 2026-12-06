// Package budget 做端到端超时总预算分配、各层“超时 × 重试次数”约束核对，
// 以及约束内外端到端上界的差值验证。
//
// 口径约定（与任务陈述一致）：
//   - 每层最坏耗时贡献 w_i = TimeoutMS * Retries，即“该层超时与重试次数之积”。
//     题设“外部依赖超时 2 秒、内部重试 5 次、最坏等 10 秒”对应 w_ext = 2000*5 = 10000ms。
//     这里 Retries 直接取上界公式中的乘数（按题设 2×5=10 的口径；若把“重试 5 次”
//     理解为 5 次额外重试即 6 次尝试，所有结论只会更紧，见报告中的说明）。
//   - 顺序关键路径的可证明端到端上界：
//     U = Σ_i (w_i + QueueMS_i + BackoffMS_i)，
//     其中 QueueMS 是连接池排队上界，BackoffMS 是指数退避睡眠总和。
//   - 嵌套独立重试的组合放大包络（题设“各层…之积”的跨层连乘读法）：
//     ProductEnvelope = Π_i w_i；叶节点尝试放大 StormAttempts = Π_i Retries。
//   - 合并(merge)与回写(writeback)是必须先从总预算切出的固定段；
//     连接池按层预留 c_i >= PeakConc_i，排队代价 q_i 计入上界。
package budget

import (
	"fmt"
	"math/big"
	"sort"
	"strings"

	"gotask/internal/retry"
)

// Class 是预算单元的类别。
type Class string

const (
	// ClassCall 是参与“超时 × 重试”放大的调用层。
	ClassCall Class = "call"
	// ClassMerge 是结果合并段（单尝试固定开销，需显式预算）。
	ClassMerge Class = "merge"
	// ClassWriteback 是结果回写段（单尝试固定开销，需显式预算）。
	ClassWriteback Class = "writeback"
)

// Layer 是端到端链路上的一层配置。所有时长单位为毫秒。
type Layer struct {
	Key    string // 层标识，如 external
	Name   string // 中文名
	Module string // 对应仓库模块或部署位置
	Class  Class  // 类别

	TimeoutMS int // t_i：单次尝试超时
	Retries   int // r_i：重试次数乘数（题设上界公式口径，r_i >= 1）

	PoolSize int // c_i：按层预留的连接/工作槽容量；0 表示该层无资源池
	PeakConc int // p_i：峰值并发需求，池预留必须 c_i >= p_i

	QueueMS   int // q_i：连接池排队等待上界（超时计时之外的等待也要预算）
	BackoffMS int // k_i：重试退避睡眠总和
	SliceMS   int // a_i：总预算分配给该层的切片（未分配为 0）

	Source string // 取值来源（题设/仓库默认/审计假设）
}

// ProductMS 返回该层“超时 × 重试次数”的最坏贡献 w_i = t_i*r_i。
func (l Layer) ProductMS() int { return l.TimeoutMS * l.Retries }

// NeedMS 返回该层完整最坏耗时：超时重试乘积 + 排队 + 退避。
func (l Layer) NeedMS() int { return l.ProductMS() + l.QueueMS + l.BackoffMS }

// Limit 是单层约束（约束集合 C 的逐层部分）。
type Limit struct {
	MaxTimeoutMS int // T_i^max：单次超时上限
	MaxRetries   int // R_i^max：重试乘数上限
	MaxQueueMS   int // Q_i^max：排队上界上限
	MinPool      int // C_i^min：按层池预留下限（取峰值并发）
}

// Budget 是总预算与约束集合 C 的常量部分。
type Budget struct {
	TotalMS             int              // B：调度器端到端判死总预算
	PoolFleetTotal      int              // P：全部按层池容量之和的上限
	MinMergeSliceMS     int              // M_min：合并段保底切片
	MinWritebackSliceMS int              // W_min：回写段保底切片
	HeadroomMinMS       int              // H_min：必须保留的调度/抖动裕量
	MaxStormAttempts    int              // R_storm：Π r_i 的嵌套放大上限
	Limits              map[string]Limit // 逐层约束
}

// Config 是一份完整的各层配置清单。
type Config struct {
	Name       string
	Allocated  bool // 是否已按总预算切片（约束内计划为 true）
	HeadroomMS int  // 显式保留的总预算裕量 H
	Layers     []Layer
}

// Violation 是一条约束违例。
type Violation struct {
	LayerKey  string
	LayerName string
	Clause    string // timeout / retries / queue / pool / slice
	Detail    string
	OverMS    int // 预算类违例的超出毫秒数（池类为 0）
}

// Report 是一次约束核对的结果。
type Report struct {
	Name string
	B    int

	Layers int // 清单层数

	PureBoundMS    int // U_pure = Σ w_i（各层超时×重试之积的顺序和）
	FullBoundMS    int // U_full = Σ (w_i + q_i + k_i)（含排队与退避）
	QueueTotalMS   int
	BackoffTotalMS int

	StormAttempts   int    // Π r_i
	ProductEnvelope string // Π w_i 的精确十进制字符串（跨层连乘包络）
	PoolReserved    int    // Σ c_i
	PeakConcurrency int    // Σ p_i

	LayerViolations  []Violation
	GlobalViolations []string

	// OverBudgetKeys 是命中预算类条款（timeout/retries/queue/slice）的层。
	OverBudgetKeys []string

	Feasible bool
}

// BackoffSum 按与 internal/retry.Delays 相同的指数退避规则，
// 返回 attempts 次尝试之间（attempts-1 个间隔）的退避总和。
func BackoffSum(attempts, baseMS, capMS int) int {
	if attempts <= 1 || baseMS <= 0 {
		return 0
	}
	ds := retry.Delays(attempts-1, baseMS, capMS)
	sum := 0
	for _, d := range ds {
		sum += d
	}
	return sum
}

// CrossProduct 返回 Π_i w_i（各层超时×重试乘积的跨层连乘）。
func CrossProduct(layers []Layer) *big.Int {
	p := big.NewInt(1)
	for _, l := range layers {
		p.Mul(p, big.NewInt(int64(l.ProductMS())))
	}
	return p
}

// DefaultBudget 返回本次审计采用的总预算与约束集合。
//
// 总预算 B=8000ms：题设事实是外部链最坏 10s 而“调度器早把任务判死”，
// 即判死时限 B < 10000ms。取 B=8000ms 作为可分配的端到端总预算
// （8s SLA；核对器对任意 B 都成立，可用 -budget 覆盖）。
func DefaultBudget() Budget {
	return Budget{
		TotalMS:             8000,
		PoolFleetTotal:      160,
		MinMergeSliceMS:     600,
		MinWritebackSliceMS: 1000,
		HeadroomMinMS:       200,
		MaxStormAttempts:    8,
		Limits: map[string]Limit{
			"event":     {MaxTimeoutMS: 300, MaxRetries: 1, MaxQueueMS: 60, MinPool: 6},
			"dag":       {MaxTimeoutMS: 900, MaxRetries: 1, MaxQueueMS: 120, MinPool: 12},
			"mq":        {MaxTimeoutMS: 500, MaxRetries: 2, MaxQueueMS: 120, MinPool: 10},
			"external":  {MaxTimeoutMS: 1200, MaxRetries: 2, MaxQueueMS: 250, MinPool: 20},
			"quota":     {MaxTimeoutMS: 500, MaxRetries: 1, MaxQueueMS: 60, MinPool: 3},
			"merge":     {MaxTimeoutMS: 800, MaxRetries: 1, MaxQueueMS: 120, MinPool: 6},
			"writeback": {MaxTimeoutMS: 1200, MaxRetries: 1, MaxQueueMS: 300, MinPool: 16},
			"store":     {MaxTimeoutMS: 700, MaxRetries: 1, MaxQueueMS: 100, MinPool: 8},
			"cache":     {MaxTimeoutMS: 200, MaxRetries: 1, MaxQueueMS: 30, MinPool: 12},
			"metrics":   {MaxTimeoutMS: 250, MaxRetries: 1, MaxQueueMS: 30, MinPool: 1},
		},
	}
}

// AsIs 返回“现状”配置清单：各层超时/重试独立设置、未按总预算分配。
//
// 数值来源：external 的 2000ms/5 次来自题设；retry 退避参数来自
// api.DefaultOptions（RetryTimes=3, BaseMS=200, CapMS=5000, Budget=10）；
// 其余层为该骨架系统在部署中常见的独立取值（审计夹具，全部由代码固化并被测试核对）。
// 10 层中恰好 dag/mq/external/writeback 4 层命中预算类约束 → 4/10 = 40%。
func AsIs() Config {
	bo := func(attempts int) int { return BackoffSum(attempts, 200, 5000) }
	layers := []Layer{
		{Key: "event", Name: "事件匹配/去重/积压丢弃", Module: "internal/event", Class: ClassCall,
			TimeoutMS: 200, Retries: 1, PoolSize: 8, PeakConc: 6, QueueMS: 50,
			Source: "event 包为内存处理；超时独立设置"},
		{Key: "dag", Name: "DAG 步骤执行(fetch/clean/write)", Module: "internal/dag", Class: ClassCall,
			TimeoutMS: 1500, Retries: 2, PoolSize: 16, PeakConc: 12, QueueMS: 100, BackoffMS: bo(2),
			Source: "dag.Run 当前无超时/重试；按部署自设 1.5s×2"},
		{Key: "mq", Name: "事件总线投递", Module: "部署层 MQ 生产者", Class: ClassCall,
			TimeoutMS: 800, Retries: 3, PoolSize: 12, PeakConc: 10, QueueMS: 150, BackoffMS: bo(3),
			Source: "独立设置的生产者超时与重试"},
		{Key: "external", Name: "外部依赖调用", Module: "外部 HTTP 依赖（题设）", Class: ClassCall,
			TimeoutMS: 2000, Retries: 5, PoolSize: 10, PeakConc: 20, QueueMS: 300, BackoffMS: bo(5),
			Source: "题设：超时 2s、内部重试 5 次 → 2×5=10s；池用共享默认值未按层预留"},
		{Key: "quota", Name: "配额借调/回收", Module: "internal/quota", Class: ClassCall,
			TimeoutMS: 300, Retries: 1, PoolSize: 4, PeakConc: 3, QueueMS: 40,
			Source: "quota 包为内存操作"},
		{Key: "merge", Name: "结果/事件合并", Module: "合并段（新增预算单元）", Class: ClassMerge,
			TimeoutMS: 700, Retries: 1, PoolSize: 8, PeakConc: 6, QueueMS: 100,
			Source: "合并未单独切预算，超时随手设置"},
		{Key: "writeback", Name: "结果回写(持久化/状态)", Module: "回写段 + DB 连接池", Class: ClassWriteback,
			TimeoutMS: 2500, Retries: 2, PoolSize: 8, PeakConc: 16, QueueMS: 250, BackoffMS: bo(2),
			Source: "回写未预留预算；DB 池为默认小池"},
		{Key: "store", Name: "去重表/恢复快照存储", Module: "event.Dedup / quota.Snapshot", Class: ClassCall,
			TimeoutMS: 600, Retries: 1, PoolSize: 10, PeakConc: 8, QueueMS: 80,
			Source: "状态存储访问超时"},
		{Key: "cache", Name: "热点缓存读取", Module: "部署层缓存池", Class: ClassCall,
			TimeoutMS: 150, Retries: 1, PoolSize: 16, PeakConc: 12, QueueMS: 20,
			Source: "缓存读取"},
		{Key: "metrics", Name: "指标/日志上报(尽力而为)", Module: "部署层观测", Class: ClassCall,
			TimeoutMS: 120, Retries: 1, PoolSize: 2, PeakConc: 1, QueueMS: 10,
			Source: "观测上报，不阻塞主路径的保守取值"},
	}
	return Config{Name: "现状：各层超时独立设置、未按总预算分配", Allocated: false, Layers: layers}
}

// Recommended 返回约束集合内的推荐配置：先切合并/回写/排队/退避裕量，
// 再把剩余预算按关键路径权重切成各层 SliceMS；重试只在外部依赖层保留 2 次乘数，
// 消除跨层嵌套重试的连乘放大；连接池按峰值并发逐层预留。
func Recommended() Config {
	// 退避策略收紧为 base=100ms, cap=1000ms（仅 external 保留 r=2，一个间隔 100ms）。
	extBackoff := BackoffSum(2, 100, 1000)
	layers := []Layer{
		{Key: "event", Name: "事件匹配/去重/积压丢弃", Module: "internal/event", Class: ClassCall,
			TimeoutMS: 150, Retries: 1, PoolSize: 8, PeakConc: 6, QueueMS: 40, SliceMS: 400,
			Source: "约束内：t≤300,r=1；切片 400"},
		{Key: "dag", Name: "DAG 步骤执行(fetch/clean/write)", Module: "internal/dag", Class: ClassCall,
			TimeoutMS: 600, Retries: 1, PoolSize: 16, PeakConc: 12, QueueMS: 100, SliceMS: 900,
			Source: "约束内：编排层不做隐式重试（重试收敛到 external）；切片 900"},
		{Key: "mq", Name: "事件总线投递", Module: "部署层 MQ 生产者", Class: ClassCall,
			TimeoutMS: 300, Retries: 1, PoolSize: 12, PeakConc: 10, QueueMS: 100, SliceMS: 700,
			Source: "约束内：生产者重试关闭/交由 Broker 确认；切片 700"},
		{Key: "external", Name: "外部依赖调用", Module: "外部 HTTP 依赖（题设）", Class: ClassCall,
			TimeoutMS: 900, Retries: 2, PoolSize: 24, PeakConc: 20, QueueMS: 200, BackoffMS: extBackoff, SliceMS: 2600,
			Source: "约束内：t=0.9s、r=2 → w=1800；池预留 24≥峰值20；切片 2600"},
		{Key: "quota", Name: "配额借调/回收", Module: "internal/quota", Class: ClassCall,
			TimeoutMS: 200, Retries: 1, PoolSize: 4, PeakConc: 3, QueueMS: 30, SliceMS: 300,
			Source: "约束内：切片 300"},
		{Key: "merge", Name: "结果/事件合并", Module: "合并段（显式预留）", Class: ClassMerge,
			TimeoutMS: 600, Retries: 1, PoolSize: 8, PeakConc: 6, QueueMS: 100, SliceMS: 800,
			Source: "先切合并段保底 600，实配切片 800"},
		{Key: "writeback", Name: "结果回写(持久化/状态)", Module: "回写段 + DB 连接池", Class: ClassWriteback,
			TimeoutMS: 800, Retries: 1, PoolSize: 20, PeakConc: 16, QueueMS: 250, SliceMS: 1200,
			Source: "先切回写段保底 1000，实配切片 1200；幂等回写替代重试；DB 池 20≥16"},
		{Key: "store", Name: "去重表/恢复快照存储", Module: "event.Dedup / quota.Snapshot", Class: ClassCall,
			TimeoutMS: 400, Retries: 1, PoolSize: 10, PeakConc: 8, QueueMS: 60, SliceMS: 500,
			Source: "约束内：切片 500"},
		{Key: "cache", Name: "热点缓存读取", Module: "部署层缓存池", Class: ClassCall,
			TimeoutMS: 100, Retries: 1, PoolSize: 16, PeakConc: 12, QueueMS: 20, SliceMS: 200,
			Source: "约束内：切片 200"},
		{Key: "metrics", Name: "指标/日志上报(尽力而为)", Module: "部署层观测", Class: ClassCall,
			TimeoutMS: 80, Retries: 1, PoolSize: 2, PeakConc: 1, QueueMS: 10, SliceMS: 100,
			Source: "约束内：切片 100"},
	}
	return Config{
		Name:       "约束内：总预算切分 + 逐层约束 + 按层池预留",
		Allocated:  true,
		HeadroomMS: 300, // 调度/GC/抖动裕量 H
		Layers:     layers,
	}
}

// SliceOf 返回指定层的切片。
func SliceOf(cfg Config, key string) int {
	for _, l := range cfg.Layers {
		if l.Key == key {
			return l.SliceMS
		}
	}
	return 0
}

// Check 按约束集合 C 核对一份配置，返回完整报告。
func Check(cfg Config, b Budget) Report {
	r := Report{Name: cfg.Name, B: b.TotalMS, Layers: len(cfg.Layers)}
	prod := big.NewInt(1)
	storm := 1
	budgetClause := map[string]bool{}

	for _, l := range cfg.Layers {
		w := l.ProductMS()
		r.PureBoundMS += w
		r.FullBoundMS += l.NeedMS()
		r.QueueTotalMS += l.QueueMS
		r.BackoffTotalMS += l.BackoffMS
		if l.Retries > 0 {
			storm *= l.Retries
		}
		prod.Mul(prod, big.NewInt(int64(w)))
		r.PoolReserved += l.PoolSize
		r.PeakConcurrency += l.PeakConc

		lim, ok := b.Limits[l.Key]
		if !ok {
			r.GlobalViolations = append(r.GlobalViolations,
				fmt.Sprintf("层 %s 缺少逐层约束定义", l.Key))
			continue
		}
		if l.TimeoutMS > lim.MaxTimeoutMS {
			r.LayerViolations = append(r.LayerViolations, Violation{
				LayerKey: l.Key, LayerName: l.Name, Clause: "timeout",
				Detail: fmt.Sprintf("t=%dms > T_max=%dms", l.TimeoutMS, lim.MaxTimeoutMS),
				OverMS: l.TimeoutMS - lim.MaxTimeoutMS,
			})
			budgetClause[l.Key] = true
		}
		if l.Retries > lim.MaxRetries {
			r.LayerViolations = append(r.LayerViolations, Violation{
				LayerKey: l.Key, LayerName: l.Name, Clause: "retries",
				Detail: fmt.Sprintf("r=%d > R_max=%d（该层 w=%dms）", l.Retries, lim.MaxRetries, w),
			})
			budgetClause[l.Key] = true
		}
		if l.QueueMS > lim.MaxQueueMS {
			r.LayerViolations = append(r.LayerViolations, Violation{
				LayerKey: l.Key, LayerName: l.Name, Clause: "queue",
				Detail: fmt.Sprintf("q=%dms > Q_max=%dms", l.QueueMS, lim.MaxQueueMS),
				OverMS: l.QueueMS - lim.MaxQueueMS,
			})
			budgetClause[l.Key] = true
		}
		if l.PoolSize < lim.MinPool {
			r.LayerViolations = append(r.LayerViolations, Violation{
				LayerKey: l.Key, LayerName: l.Name, Clause: "pool",
				Detail: fmt.Sprintf("池预留 c=%d < 峰值/下限 C_min=%d（高峰会先排队）", l.PoolSize, lim.MinPool),
			})
		}
		if cfg.Allocated {
			if l.SliceMS <= 0 {
				r.LayerViolations = append(r.LayerViolations, Violation{
					LayerKey: l.Key, LayerName: l.Name, Clause: "slice",
					Detail: "未分配预算切片 a=0",
				})
				budgetClause[l.Key] = true
			} else if need := l.NeedMS(); need > l.SliceMS {
				r.LayerViolations = append(r.LayerViolations, Violation{
					LayerKey: l.Key, LayerName: l.Name, Clause: "slice",
					Detail: fmt.Sprintf("完整最坏 need=%dms > 切片 a=%dms", need, l.SliceMS),
					OverMS: need - l.SliceMS,
				})
				budgetClause[l.Key] = true
			}
		}
	}

	r.StormAttempts = storm
	r.ProductEnvelope = prod.String()

	// C6：全局可证明上界 ≤ B（用含排队/退避的完整上界做硬门）。
	if r.FullBoundMS > b.TotalMS {
		r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
			"全局上界 U_full=%dms > 总预算 B=%dms，溢出 %dms（题设纯乘积和 U_pure=%dms）",
			r.FullBoundMS, b.TotalMS, r.FullBoundMS-b.TotalMS, r.PureBoundMS))
	}
	// C8：嵌套重试放大（重试次数连乘）上限。
	if r.StormAttempts > b.MaxStormAttempts {
		r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
			"嵌套重试放大 Πr=%d > R_storm=%d：各层独立重试会连乘放大", r.StormAttempts, b.MaxStormAttempts))
	}
	// C4 全局池容量。
	if r.PoolReserved > b.PoolFleetTotal {
		r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
			"各层池预留之和 Σc=%d > 池总预算 P=%d", r.PoolReserved, b.PoolFleetTotal))
	}

	if cfg.Allocated {
		sumSlice := 0
		for _, l := range cfg.Layers {
			sumSlice += l.SliceMS
		}
		// C7：切片 + 显式裕量 = 总预算（分配表必须闭合）。
		if sumSlice+cfg.HeadroomMS != b.TotalMS {
			r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
				"预算分割不闭合：Σa=%d + H=%d = %d ≠ B=%d",
				sumSlice, cfg.HeadroomMS, sumSlice+cfg.HeadroomMS, b.TotalMS))
		}
		if m := SliceOf(cfg, "merge"); m < b.MinMergeSliceMS {
			r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
				"合并段切片 a_merge=%d < 保底 M_min=%d", m, b.MinMergeSliceMS))
		}
		if w := SliceOf(cfg, "writeback"); w < b.MinWritebackSliceMS {
			r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
				"回写段切片 a_writeback=%d < 保底 W_min=%d", w, b.MinWritebackSliceMS))
		}
		if cfg.HeadroomMS < b.HeadroomMinMS {
			r.GlobalViolations = append(r.GlobalViolations, fmt.Sprintf(
				"调度裕量 H=%d < H_min=%d", cfg.HeadroomMS, b.HeadroomMinMS))
		}
	} else {
		r.GlobalViolations = append(r.GlobalViolations,
			"现状配置未按总预算切片（Allocated=false）：各层超时独立设置，合并/回写/排队/退避均无显式预算段")
	}

	keys := make([]string, 0, len(budgetClause))
	for k := range budgetClause {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	r.OverBudgetKeys = keys
	r.Feasible = len(r.LayerViolations) == 0 && len(r.GlobalViolations) == 0
	return r
}

// Delta 是约束内外端到端耗时核对结果。
type Delta struct {
	Out Report
	In  Report

	PureDeltaMS int // U_pure(外) - U_pure(内)
	FullDeltaMS int // U_full(外) - U_full(内)

	PureSavedPct float64
	FullSavedPct float64

	OutOverflowMS int // U_full(外) - B（>0 表示判死必然先发生）
	InSlackMS     int // B - U_full(内)

	AnchorOutMS int // 现状 external 的 w（题设锚点，应为 10000）
	AnchorInMS  int // 推荐 external 的 w
}

// Compare 核对约束外（现状）与约束内（推荐）两份配置的端到端耗时差值。
func Compare(out, in Config, b Budget) Delta {
	ro := Check(out, b)
	ri := Check(in, b)
	d := Delta{Out: ro, In: ri}
	d.PureDeltaMS = ro.PureBoundMS - ri.PureBoundMS
	d.FullDeltaMS = ro.FullBoundMS - ri.FullBoundMS
	if ro.PureBoundMS > 0 {
		d.PureSavedPct = float64(d.PureDeltaMS) / float64(ro.PureBoundMS) * 100
	}
	if ro.FullBoundMS > 0 {
		d.FullSavedPct = float64(d.FullDeltaMS) / float64(ro.FullBoundMS) * 100
	}
	d.OutOverflowMS = ro.FullBoundMS - b.TotalMS
	d.InSlackMS = b.TotalMS - ri.FullBoundMS
	for _, l := range out.Layers {
		if l.Key == "external" {
			d.AnchorOutMS = l.ProductMS()
		}
	}
	for _, l := range in.Layers {
		if l.Key == "external" {
			d.AnchorInMS = l.ProductMS()
		}
	}
	return d
}

// Sec 把毫秒格式化为秒字符串（保留两位小数，去掉多余的 0）。
func Sec(ms int) string {
	s := fmt.Sprintf("%.2f", float64(ms)/1000)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s + "s"
}
