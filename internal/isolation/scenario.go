package isolation

import (
	"fmt"
	"math"
	"math/rand"
	"sort"

	"gotask/internal/model"
)

// Source 标记写入来源。
type Source string

const (
	// SourceLive 实时写入。
	SourceLive Source = "live"
	// SourceBackfill 回填写入（携带旧快照值）。
	SourceBackfill Source = "backfill"
)

// Mode 是仿真模式（两版主对照 + 两个消融）。
type Mode string

const (
	// ModeUnisolated 不隔离：无窗口裁剪、无队列，回填按原计划直接 LWW 覆盖。
	ModeUnisolated Mode = "unisolated"
	// ModeIsolated 完整隔离：时间窗口裁剪 + 闸门队列回放。
	ModeIsolated Mode = "isolated"
	// ModeWindowOnly 消融：只做时间窗口裁剪，实时写不进队列。
	ModeWindowOnly Mode = "window_only"
	// ModeQueueOnly 消融：只做闸门队列，不做窗口裁剪（WindowSec 不生效）。
	ModeQueueOnly Mode = "queue_only"
)

// Write 是一条写入事件。时间单位均为秒。
type Write struct {
	Seq int `json:"-"`
	// Table 表名。
	Table string `json:"table"`
	// Key 主键/桶键（表内唯一命名空间）。
	Key string `json:"key"`
	// Source 来源。
	Source Source `json:"source"`
	// At 原始墙钟时间：实时写=到达时刻；回填=该分片写落地时刻。
	At int `json:"at"`
	// ApplyAt 实际参与 last-write-wins 回放的时间；队列回放后可能晚于 At。
	ApplyAt int `json:"applyAt"`
	// RangeAt 目标数据分区水位（分区覆盖的最新事件时间）：
	// 无桶表取记录事件时间；桶表取桶结束时间。窗口隔离以此为准。
	RangeAt int `json:"rangeAt"`
	// DataAt 载荷自身的数据时间（回填快照 as-of，通常更旧）。
	DataAt int `json:"dataAt"`
	// Gen 值版本，越大越新；陈旧回填的 Gen 低于被覆盖的实时值。
	Gen int `json:"gen"`
	// CostSec 该写的处理耗时，用于回填工作量核算。
	CostSec int `json:"costSec"`

	// 队列诊断字段。
	Queued    bool `json:"queued,omitempty"`
	EnqueueAt int  `json:"enqueueAt,omitempty"`
	ReleaseAt int  `json:"releaseAt,omitempty"`
}

// TableSpec 是单张表的 workload 参数。所有参数均可配——
// 现场不存在唯一一组参数，报告用扫描给出参数区间与推荐。
type TableSpec struct {
	// Name 表名，必须与 Config.Policies 的键一致。
	Name string
	// Tier 表级。
	Tier Tier
	// LiveN 实时写入条数（分母）。
	LiveN int
	// KeyPool 普通键池大小（无桶表）。
	KeyPool int
	// BucketSec 时间桶粒度秒数；>0 时键含桶与维度（汇总表）。
	BucketSec int
	// DimPool 桶内维度基数。
	DimPool int
	// ArrivalJitter 实时到达节拍的抖动比例 [0,1]。
	ArrivalJitter float64
	// LagSec 回填写到竞争键相对分区水位的滞后均值（事故标定 600s≈10 分钟）。
	LagSec int
	// JitterSec 回填延迟的有界抖动幅度 ±J。
	JitterSec int
	// JitterAddSec 扫描时额外叠加的抖动幅度 ±（由 Sweep 注入）。
	JitterAddSec int
	// Cover 进入回填竞争集合的实时记录比例（事故实测输出约 0.28，此处为标定输入）。
	Cover float64
	// StaleSec 回填快照比实时数据旧的秒数（旧值幅度）。
	StaleSec int
	// WriteCostSec 每条回填写的平均处理耗时（秒）。
	WriteCostSec float64
	// SafeWrites 与实时键不相交的安全回填写条数（历史冷分区，构成本轮回填主体工作量）。
	SafeWrites int
	// SafeSpanSec 安全回填写在墙钟上的铺开跨度。
	SafeSpanSec int
}

// Params 是一次仿真的完整参数。
type Params struct {
	// Seed 随机种子（确定性复现）。
	Seed int64
	// HorizonSec 实时流观察窗长度。
	HorizonSec int
	// RunStartSec 回填运行锚点 T0（相对时钟原点，通常为 0）。
	RunStartSec int
	// Tables 各表 workload。
	Tables []TableSpec
	// Mode 仿真模式；Run 也接受显式 mode 覆盖。
	Mode Mode
}

func (p Params) validate() error {
	if p.HorizonSec <= 0 {
		return fmt.Errorf("%w: HorizonSec 必须为正", model.ErrBadOption)
	}
	if len(p.Tables) == 0 {
		return fmt.Errorf("%w: 至少配置一张表", model.ErrBadOption)
	}
	names := map[string]bool{}
	for i, t := range p.Tables {
		if t.Name == "" {
			return fmt.Errorf("%w: 第 %d 张表表名为空", model.ErrBadOption, i)
		}
		if names[t.Name] {
			return fmt.Errorf("%w: 表 %s 重复", model.ErrBadOption, t.Name)
		}
		names[t.Name] = true
		if t.Tier != TierFlow && t.Tier != TierSummary {
			return fmt.Errorf("%w: 表 %s 表级非法", model.ErrBadOption, t.Name)
		}
		if t.LiveN <= 0 {
			return fmt.Errorf("%w: 表 %s LiveN 必须为正", model.ErrBadOption, t.Name)
		}
		if t.Cover < 0 || t.Cover > 1 {
			return fmt.Errorf("%w: 表 %s Cover 必须在 [0,1]", model.ErrBadOption, t.Name)
		}
		if t.LagSec < 0 || t.JitterSec < 0 || t.JitterAddSec < 0 || t.StaleSec < 0 ||
			t.KeyPool < 0 || t.DimPool < 0 || t.BucketSec < 0 || t.SafeWrites < 0 || t.SafeSpanSec < 0 {
			return fmt.Errorf("%w: 表 %s 存在负参数", model.ErrBadOption, t.Name)
		}
		if t.ArrivalJitter < 0 || t.ArrivalJitter > 1 {
			return fmt.Errorf("%w: 表 %s ArrivalJitter 必须在 [0,1]", model.ErrBadOption, t.Name)
		}
	}
	return nil
}

// Scenario 是一次确定性生成的 workload；同种子同参数生成完全相同的事件流，
// 因此「两版对照」是配对实验。
type Scenario struct {
	Params Params
	// Live 全部实时写入（按表生成、表内按到达时间有序）。
	Live []*Write
	// BF 全部回填写入：Race=与实时键竞争的陈旧写，Safe=冷分区安全写。
	BF []*Write
}

// Generate 按参数生成确定性 workload。
func Generate(p Params) (*Scenario, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewSource(p.Seed))
	s := &Scenario{Params: p}
	seq := 0

	for ti := range p.Tables {
		sp := p.Tables[ti]
		genByKey := map[string]int{}

		// 1) 实时写入到达时间：围绕均匀节拍加有界抖动，排序后保证表内时间有序。
		times := make([]int, sp.LiveN)
		gap := float64(p.HorizonSec) / float64(sp.LiveN)
		for i := 0; i < sp.LiveN; i++ {
			base := int(float64(i)*gap + gap/2)
			jit := (rng.Float64()*2 - 1) * gap * sp.ArrivalJitter
			at := base + int(jit)
			if at < 0 {
				at = 0
			}
			if at >= p.HorizonSec {
				at = p.HorizonSec - 1
			}
			times[i] = at
		}
		sort.Ints(times)

		live := make([]*Write, sp.LiveN)
		for i, at := range times {
			key, rangeAt := sp.keyAndRange(rng, at)
			genByKey[key]++
			ingestLag := rng.Intn(21) // 0..20s 摄入延迟
			dataAt := at - ingestLag
			w := &Write{
				Seq: seq, Table: sp.Name, Key: key, Source: SourceLive,
				At: at, ApplyAt: at, RangeAt: rangeAt, DataAt: dataAt,
				Gen: genByKey[key],
			}
			seq++
			live[i] = w
			s.Live = append(s.Live, w)
		}

		// 2) 竞争回填写：按 Cover 精确抽取实时记录（种子置换，条数确定），
		//    为每条构造一个同键、更旧版本、延迟约 LagSec（带抖动）落地的回填写。
		m := int(math.Round(sp.Cover * float64(sp.LiveN)))
		if m > sp.LiveN {
			m = sp.LiveN
		}
		perm := rng.Perm(sp.LiveN)
		for k := 0; k < m; k++ {
			L := live[perm[k]]
			amp := sp.JitterSec + sp.JitterAddSec
			delay := sp.LagSec
			if amp > 0 {
				delay += int((rng.Float64()*2 - 1) * float64(amp))
			}
			if delay < 30 {
				delay = 30
			}
			// 回填按分区水位调度：At = RangeAt + 滞后 + 抖动。
			bfAt := L.RangeAt + delay
			cost := sp.writeCost(rng)
			bw := &Write{
				Seq: seq, Table: sp.Name, Key: L.Key, Source: SourceBackfill,
				At: bfAt, ApplyAt: bfAt, RangeAt: L.RangeAt,
				DataAt:  L.DataAt - sp.StaleSec, // 快照更旧 => 改回旧值
				Gen:     L.Gen - 1,              // 版本更旧 => 陈旧覆盖
				CostSec: cost,
			}
			seq++
			s.BF = append(s.BF, bw)
		}

		// 3) 安全回填写：历史冷分区、独立键命名空间，与实时键不相交，
		//    只贡献回填工作量与耗时，不产生覆盖。
		safeSpan := sp.SafeSpanSec
		if safeSpan <= 0 {
			safeSpan = 1
		}
		keyPool := sp.KeyPool
		if keyPool <= 0 {
			keyPool = 1024
		}
		for i := 0; i < sp.SafeWrites; i++ {
			at := p.RunStartSec + rng.Intn(safeSpan)
			rangeAt := p.RunStartSec - 3600 - rng.Intn(86400) // T0 前 1h~25h 的冷分区
			cost := sp.writeCost(rng)
			bw := &Write{
				Seq: seq, Table: sp.Name,
				Key:    fmt.Sprintf("old/%s/k%d", sp.Name, rng.Intn(keyPool)),
				Source: SourceBackfill,
				At:     at, ApplyAt: at, RangeAt: rangeAt, DataAt: rangeAt,
				Gen: 1, CostSec: cost,
			}
			seq++
			s.BF = append(s.BF, bw)
		}
	}
	return s, nil
}

// keyAndRange 生成键与目标分区水位。
// 桶表键 = 表内 时间桶 × 维度；RangeAt 取桶结束（分区覆盖的最新时间），
// 这样「不碰未闭合/年轻桶」的窗口语义才正确。
func (sp TableSpec) keyAndRange(rng *rand.Rand, at int) (string, int) {
	if sp.BucketSec > 0 {
		bucketStart := at / sp.BucketSec * sp.BucketSec
		bucketEnd := bucketStart + sp.BucketSec
		dimPool := sp.DimPool
		if dimPool <= 0 {
			dimPool = 1
		}
		dim := rng.Intn(dimPool)
		return fmt.Sprintf("bucket:%d:dim%d", bucketStart, dim), bucketEnd
	}
	pool := sp.KeyPool
	if pool <= 0 {
		pool = 1024
	}
	if rng.Float64() < 0.3 {
		hot := pool
		if hot > 64 {
			hot = 64
		}
		return fmt.Sprintf("hot/k%d", rng.Intn(hot)), at
	}
	return fmt.Sprintf("k%d", rng.Intn(pool)), at
}

func (sp TableSpec) writeCost(rng *rand.Rand) int {
	mean := sp.WriteCostSec
	if mean <= 0 {
		mean = 1
	}
	// 0.5x~1.5x 均值的整数秒处理耗时。
	c := int(math.Round(mean * (0.5 + rng.Float64())))
	if c < 1 {
		c = 1
	}
	return c
}

// CanonicalParams 返回事故标定的基准场景：
// 观察窗 1 小时、4 张表（2 流水 + 2 汇总）、流水滞后 600s（10 分钟）。
//
// Cover 是「实时记录中其键落入回填陈旧写竞争集合」的潜参数。现场实测的是输出
// 覆盖占比 28%；由于同键多次回填在 LWW 回放中折叠（产出率约 0.89），Cover 标定
// 为 0.32 时不隔离仿真的多种子均值约 28.4%（canonical 种子约 28.5%）。
// 因此 28% 是仿真输出、不是写死的结论；改种子/参数会得到略有波动的实测值。
func CanonicalParams(seed int64) Params {
	return Params{
		Seed:        seed,
		HorizonSec:  3600,
		RunStartSec: 0,
		Tables: []TableSpec{
			{
				Name: "flow_event", Tier: TierFlow, LiveN: 2400, KeyPool: 3000,
				ArrivalJitter: 0.25, LagSec: 600, JitterSec: 120,
				Cover: 0.32, StaleSec: 60, WriteCostSec: 1,
				SafeWrites: 1200, SafeSpanSec: 1200,
			},
			{
				Name: "flow_order", Tier: TierFlow, LiveN: 1200, KeyPool: 1200,
				ArrivalJitter: 0.2, LagSec: 600, JitterSec: 120,
				Cover: 0.32, StaleSec: 120, WriteCostSec: 1.5,
				SafeWrites: 600, SafeSpanSec: 900,
			},
			{
				Name: "sum_order_minute", Tier: TierSummary, LiveN: 900,
				BucketSec: 60, DimPool: 24, ArrivalJitter: 0.15,
				LagSec: 1200, JitterSec: 300, Cover: 0.32, StaleSec: 300, WriteCostSec: 2,
				SafeWrites: 300, SafeSpanSec: 1800,
			},
			{
				Name: "sum_daily", Tier: TierSummary, LiveN: 300,
				BucketSec: 3600, DimPool: 60, ArrivalJitter: 0.1,
				LagSec: 1200, JitterSec: 300, Cover: 0.32, StaleSec: 900, WriteCostSec: 3,
				SafeWrites: 60, SafeSpanSec: 2400,
			},
		},
	}
}
