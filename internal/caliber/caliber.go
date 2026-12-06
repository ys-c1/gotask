// Package caliber 定义任务队列成功率的「指标口径」：字段集合、口径版本注册、
// 主链(main)与补偿(compensation)的拆分统计，以及向旧混合口径 v1 的无损回溯。
//
// 事故模型：旧看板只有一个混合口径 success-rate-v1.0，分子把主链成功与补偿成功
// 加在一起、分母取主链任务基数，且明细里没有 chain_kind 判别字段，于是主链真实
// 成功率 90% 被补偿成功抬到看板的 99%，9 个百分点的差额全部来自补偿。
// 新口径 success-rate-v2.0 把主链与补偿拆成两条独立统计线；同时 v2 保留 v1 的
// 等价投影（LegacyEquivalent / Fetch(VersionV1)），使拆分后的报表仍能逐格回溯
// 历史报表，两期之间、新旧口径之间都可对比。
package caliber

import (
	"errors"
	"fmt"
	"sort"
)

// ErrUnknownVersion 表示「报表按版本取数」时请求了未注册（或已下线）的口径版本。
var ErrUnknownVersion = errors.New("未注册的指标口径版本")

// 口径版本号。版本一经发布即冻结：公式或字段集合的任何变更都必须发布新版本，
// 报表行与报表文件一律携带 caliber_version，取数时显式指定版本。
const (
	// VersionV1 旧混合口径（frozen-legacy）：
	//	分母 D1 = 当期主链任务数（chain_kind=main 的 task_id 数）
	//	分子 N1 = 主链成功数 + 补偿成功数（补偿成功按 parent_task_id 计入其主任务）
	// 缺陷：补偿成功被当成队列任务成功，主链与补偿在同一公式里混合。
	VersionV1 = "success-rate-v1.0"

	// VersionV2 新拆分口径（current）：
	//	主链成功率  = 主链成功 / 主链任务数
	//	补偿成功率  = 补偿成功 / 补偿执行数（独立成线，不再混入主链）
	//	并提供 v1 等价投影用于回溯。
	VersionV2 = "success-rate-v2.0"

	// CurrentVersion 是当前报表默认取数版本。
	CurrentVersion = VersionV2
)

// 报表行的链路作用域取值（ReportRow.ChainScope）。
const (
	ScopeMixed        = "mixed"        // v1：主链+补偿混合的旧口径行
	ScopeMain         = "main"         // v2：主链成功率行
	ScopeCompensation = "compensation" // v2：补偿链成功率行
)

// ChainKind 是明细记录的链路类型——拆分口径的核心判别字段 chain_kind 的取值域。
type ChainKind string

const (
	ChainMain         ChainKind = "main"         // 主链：任务自身的 DAG 执行
	ChainCompensation ChainKind = "compensation" // 补偿链：主链失败后的逆序补偿/兜底执行
)

// Outcome 是一次链路执行的终态枚举（outcome 字段取值域）。
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailed  Outcome = "failed"
)

// 两期报表的期间标识与展示标签。
const (
	PeriodW48 = "P2026W48" // 上期：2026 年第 48 周
	PeriodW49 = "P2026W49" // 当期：2026 年第 49 周
	PeriodAll = "ALL"      // 两期合计行

	LabelW48 = "2026-W48 上期(2026-11-23~11-29)"
	LabelW49 = "2026-W49 当期(2026-11-30~2026-12-06)"
	LabelAll = "两期合计(W48+W49)"

	// ReportDate 是本批报表的出表日；用常量而非墙上时钟，保证产物可复现。
	ReportDate = "2026-12-07"
)

// PeriodLabel 返回期间的中文标签，未知期间回退为 ID 本身。
func PeriodLabel(period string) string {
	switch period {
	case PeriodW48:
		return LabelW48
	case PeriodW49:
		return LabelW49
	case PeriodAll:
		return LabelAll
	default:
		return period
	}
}

// FieldID 标识指标口径字段集合中的一个字段。
type FieldID string

const (
	FPeriod     FieldID = "period"          // period_id 报表期（两期分列/对比的分区键）
	FTenant     FieldID = "tenant_id"       // 租户/命名空间
	FJob        FieldID = "job_id"          // 作业/DAG 标识
	FBatch      FieldID = "batch_no"        // 调度批次号（轮次/数据日期）
	FTask       FieldID = "task_id"         // 队列任务业务标识：主链分母的计数单元
	FEvent      FieldID = "event_id"        // 明细流水唯一标识（技术主键）
	FParentTask FieldID = "parent_task_id"  // 补偿任务回溯指向的主链任务 ID
	FChain      FieldID = "chain_kind"      // 链路类型 main/compensation：拆分开关
	FPhase      FieldID = "phase"           // 主链步骤名 / 补偿动作名（DAG 逆序补偿）
	FOutcome    FieldID = "outcome"         // 终态 success/failed：成功率分子判定
	FRun        FieldID = "run_id"          // 执行实例 ID（每次执行换新，技术字段）
	FAttempt    FieldID = "attempt_no"      // 第几次尝试（重试观测，不改变终态口径）
	FFinishedAt FieldID = "finished_at"     // 终态完成时刻（期间归属/排序）
	FEtlBatch   FieldID = "etl_batch"       // 入仓批次（技术治理字段）
	FCaliberVer FieldID = "caliber_version" // 报表行口径版本号（报表治理字段）
)

// FieldLayer 标注字段在口径中的层次。
type FieldLayer string

const (
	LayerIdentity   FieldLayer = "identity"   // 粒度与业务身份
	LayerDimension  FieldLayer = "dimension"  // 维度下钻
	LayerLink       FieldLayer = "link"       // 主链↔补偿关联
	LayerMeasure    FieldLayer = "measure"    // 度量与判定
	LayerGovernance FieldLayer = "governance" // 口径版本治理
	LayerTechnical  FieldLayer = "technical"  // 技术/观测（随行，不参与口径分组）
)

// FieldMeta 是口径字段集合的权威说明，文本报告与 JSON 报告共用。
type FieldMeta struct {
	ID            FieldID    `json:"id"`
	Column        string     `json:"column"` // 物理列名
	Layer         FieldLayer `json:"layer"`
	RequiredInV2  bool       `json:"required_in_v2"` // 是否为 v2 口径必含字段
	ValueDomain   string     `json:"value_domain"`   // 取值域/示例
	Meaning       string     `json:"meaning"`        // 字段语义
	MissingEffect string     `json:"missing_effect"` // 缺失或未采集时的具体后果
}

// FieldCatalog 是「指标口径字段集合」的权威定义，顺序即报告中的规范顺序。
// 前 11 个为明细事实字段，caliber_version 为报表行治理字段；
// event_id/run_id/attempt_no/finished_at/etl_batch 是随行技术字段，
// 可用于去重、排序与审计，但不得替代 task_id/chain_kind 进入口径定义。
var FieldCatalog = []FieldMeta{
	{
		ID: FPeriod, Column: "period_id", Layer: LayerIdentity, RequiredInV2: true,
		ValueDomain:   "P2026W48 / P2026W49",
		Meaning:       "报表期标识；成功率按期间分区出表，两期对比与差异条数核对的主键。",
		MissingEffect: "两期被合并成一个数，无法分列核对 W48/W49 报表差异，历史与当期无法按期间对齐。",
	},
	{
		ID: FTask, Column: "task_id", Layer: LayerIdentity, RequiredInV2: true,
		ValueDomain:   "T-W48-0001（主链任务）/ CT-W48-0090（补偿任务）",
		Meaning:       "队列任务业务标识；主链行的 task_id 是分母的计数单元（一个主链任务=一个分母单位）。",
		MissingEffect: "分母无法按任务去重计数，成功率退化为流水行数比，重试/补偿会让分母随执行次数膨胀。",
	},
	{
		ID: FChain, Column: "chain_kind", Layer: LayerIdentity, RequiredInV2: true,
		ValueDomain:   "main | compensation",
		Meaning:       "链路类型判别字段；v2 据此把主链与补偿拆成两条统计线，是本次口径拆分的核心字段。",
		MissingEffect: "没有它就只能回到 v1 混合口径：99.00% 看板值无法拆出 90.00% 主链值，9pp 差额无法归因（本事故根因）。",
	},
	{
		ID: FParentTask, Column: "parent_task_id", Layer: LayerLink, RequiredInV2: true,
		ValueDomain:   "主链任务 task_id；主链行为空",
		Meaning:       "补偿任务回溯指针：补偿成功归属到它所救援的那个主链任务，也是 v1↔v2 桥接的归集键。",
		MissingEffect: "198 条补偿成功（W48 90 + W49 108）无法归集到主任务，差额桥接断裂，v1 旧报表无法从新明细回溯复算。",
	},
	{
		ID: FOutcome, Column: "outcome", Layer: LayerMeasure, RequiredInV2: true,
		ValueDomain:   "success | failed（终态枚举）",
		Meaning:       "链路执行终态；分子只统计 outcome=success 的终态行，枚举外取值必须在入仓校验拒绝。",
		MissingEffect: "分子判定无唯一依据，成功/失败可被各看板自行解释，口径不可复现。",
	},
	{
		ID: FCaliberVer, Column: "caliber_version", Layer: LayerGovernance, RequiredInV2: true,
		ValueDomain:   "success-rate-v1.0 / success-rate-v2.0",
		Meaning:       "报表行携带的口径版本号；版本不可变，报表按版本取数，口径变更只发新版本。",
		MissingEffect: "口径变更无版本留痕，历史 99% 报表与当期 90% 报表无法区分是口径变了还是质量变了。",
	},
	{
		ID: FTenant, Column: "tenant_id", Layer: LayerDimension, RequiredInV2: true,
		ValueDomain:   "t-a / t-b",
		Meaning:       "租户/命名空间，支持多租户隔离下钻与分租户核对。",
		MissingEffect: "跨租户任务被合并统计，单租户的主链恶化会被其他租户掩盖。",
	},
	{
		ID: FJob, Column: "job_id", Layer: LayerDimension, RequiredInV2: true,
		ValueDomain:   "dag-ingest / dag-transform / dag-settle / dag-quota / dag-report",
		Meaning:       "作业/DAG 标识，对应编排骨架中的 DAG；可按作业定位主链失败集中点。",
		MissingEffect: "只能看全局数，无法把 9pp 差额或主链失败定位到具体 DAG。",
	},
	{
		ID: FBatch, Column: "batch_no", Layer: LayerDimension, RequiredInV2: true,
		ValueDomain:   "B-20261123 … B-20261204（工作日调度批次）",
		Meaning:       "业务批次号（调度轮次/数据日期），与 schedule 补跑轮次对齐；同批次重跑不改变批次身份。",
		MissingEffect: "不同调度轮次（含停机补跑）被混在一起，无法按批次核对两期差异。",
	},
	{
		ID: FPhase, Column: "phase", Layer: LayerDimension, RequiredInV2: true,
		ValueDomain:   "ingest/transform/write/aggregate；补偿行为 compensate:<phase>",
		Meaning:       "主链步骤名或补偿动作名，对应 model.Step.Name 与 DAG 逆序补偿动作。",
		MissingEffect: "无法区分是哪个主链步骤失败、补偿动作落在哪一步，补偿占比无法按阶段归因。",
	},
	{
		ID: FEvent, Column: "event_id", Layer: LayerTechnical, RequiredInV2: false,
		ValueDomain:   "EV-M-W48-0001 / EV-C-W48-0090",
		Meaning:       "明细流水唯一键，用于去重与回放审计；不参与口径分组。",
		MissingEffect: "重复入仓无法识别，可能同一终态被计两次。",
	},
	{
		ID: FRun, Column: "run_id", Layer: LayerTechnical, RequiredInV2: false,
		ValueDomain:   "run-main-W48-0001",
		Meaning:       "执行实例 ID；每次重试/补偿都换新，只用于追踪单次执行，禁止当作任务粒度键。",
		MissingEffect: "若把 run_id 放进分母键，重跑会把同一任务拆成多个分母单位（参考写回键教训）。",
	},
	{
		ID: FAttempt, Column: "attempt_no", Layer: LayerTechnical, RequiredInV2: false,
		ValueDomain:   "1..N（指数退避/预算内重试）",
		Meaning:       "尝试序号；口径以任务终态 outcome 为准，attempt 仅用于重试行为分析。",
		MissingEffect: "无法分析重试预算消耗，但不影响终态成功率口径。",
	},
	{
		ID: FFinishedAt, Column: "finished_at", Layer: LayerTechnical, RequiredInV2: false,
		ValueDomain:   "Unix 秒：W48 基址 2026-11-23T00:00Z、W49 2026-11-30T00:00Z，按序号 +60s",
		Meaning:       "终态完成时刻，用于期间归属校验与排序；期间以 period_id 为准。",
		MissingEffect: "跨期边界事件的归属无法审计。",
	},
	{
		ID: FEtlBatch, Column: "etl_batch", Layer: LayerTechnical, RequiredInV2: false,
		ValueDomain:   "ETL-P2026W48-D",
		Meaning:       "入仓/报表生成批次，用于数据管道对账与重跑覆盖。",
		MissingEffect: "报表重算与历史快照无法按管道批次追溯。",
	},
}

// RequiredV2Fields 返回 v2 口径必含字段的规范有序集合（字段集合的答案）。
func RequiredV2Fields() []FieldID {
	out := make([]FieldID, 0, len(FieldCatalog))
	for _, f := range FieldCatalog {
		if f.RequiredInV2 {
			out = append(out, f.ID)
		}
	}
	return out
}

// FieldMetaByID 按 ID 取字段说明。
func FieldMetaByID(id FieldID) (FieldMeta, bool) {
	for _, f := range FieldCatalog {
		if f.ID == id {
			return f, true
		}
	}
	return FieldMeta{}, false
}

// Caliber 是一个已发布的指标口径版本：公式说明、计量粒度与依赖字段集合。
type Caliber struct {
	Version      string    `json:"version"`                 // 版本号（不可变）
	Name         string    `json:"name"`                    // 口径名称
	Status       string    `json:"status"`                  // frozen-legacy | current
	Grain        string    `json:"grain"`                   // 计量粒度
	Formula      string    `json:"formula"`                 // 人类可读公式
	FieldSet     []FieldID `json:"field_set"`               // 取数依赖的字段集合（有序）
	SplitChains  bool      `json:"split_chains"`            // 是否拆分主链/补偿
	LegacyMirror string    `json:"legacy_mirror,omitempty"` // v2 可回溯的旧版本
	PublishedAt  string    `json:"published_at"`
}

// V1Caliber 注册旧混合口径（冻结）。
func V1Caliber() Caliber {
	return Caliber{
		Version:     VersionV1,
		Name:        "任务队列成功率·混合口径（主链+补偿同池）",
		Status:      "frozen-legacy",
		Grain:       "报表期 × 队列任务基数；无 chain_kind 维度",
		Formula:     "rate_v1 = (COUNT(main.outcome=success) + COUNT(compensation.outcome=success)) / COUNT(main 任务)",
		FieldSet:    []FieldID{FPeriod, FTask, FChain, FParentTask, FOutcome, FCaliberVer},
		SplitChains: false,
		PublishedAt: "2026-09-01",
	}
}

// V2Caliber 注册新拆分口径（当前）。
func V2Caliber() Caliber {
	return Caliber{
		Version:      VersionV2,
		Name:         "任务队列成功率·主链/补偿拆分口径",
		Status:       "current",
		Grain:        "报表期 × chain_kind 链路线；主链以 task_id 为分母单元，补偿以补偿任务为单元",
		Formula:      "rate_main = COUNT(main.success)/COUNT(main)；rate_comp = COUNT(comp.success)/COUNT(comp)；rate_v1_equiv = rate_main + COUNT(comp.success)/COUNT(main)",
		FieldSet:     RequiredV2Fields(),
		SplitChains:  true,
		LegacyMirror: VersionV1,
		PublishedAt:  ReportDate,
	}
}

// Registry 是口径版本注册表：报表按版本取数的唯一入口。
type Registry struct {
	calibers map[string]Caliber
	order    []string
	current  string
}

// NewRegistry 建注册表并登记 v1（历史冻结）与 v2（当前）。
func NewRegistry() *Registry {
	r := &Registry{calibers: map[string]Caliber{}, current: CurrentVersion}
	_ = r.Register(V1Caliber())
	_ = r.Register(V2Caliber())
	return r
}

// Register 登记一个口径版本；重复版本号报错（版本不可变，变更请发新版本）。
func (r *Registry) Register(c Caliber) error {
	if c.Version == "" {
		return errors.New("口径版本号不能为空")
	}
	if _, exists := r.calibers[c.Version]; exists {
		return fmt.Errorf("口径版本 %s 已注册且不可覆盖；口径变更请发布新版本", c.Version)
	}
	r.calibers[c.Version] = c
	r.order = append(r.order, c.Version)
	return nil
}

// Get 按版本号取口径；未知版本返回 ErrUnknownVersion。
func (r *Registry) Get(version string) (Caliber, error) {
	c, ok := r.calibers[version]
	if !ok {
		return Caliber{}, fmt.Errorf("%w: %q（已注册: %v）", ErrUnknownVersion, version, r.Versions())
	}
	return c, nil
}

// MustGet 取版本，未知时 panic；仅用于已知常量的内部路径。
func (r *Registry) MustGet(version string) Caliber {
	c, err := r.Get(version)
	if err != nil {
		panic(err)
	}
	return c
}

// Current 返回当前生效口径。
func (r *Registry) Current() Caliber { return r.MustGet(r.current) }

// Versions 返回已注册版本号（按注册顺序）。
func (r *Registry) Versions() []string {
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// History 返回口径版本历史（按版本号排序，便于报表展示变更轨迹）。
func (r *Registry) History() []Caliber {
	vs := append([]string(nil), r.order...)
	sort.Strings(vs)
	out := make([]Caliber, 0, len(vs))
	for _, v := range vs {
		out = append(out, r.calibers[v])
	}
	return out
}
