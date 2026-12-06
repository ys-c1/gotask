// Package overload 解决事件积压下的过载控制：价值感知丢弃、分级反压，
// 以及反压与丢弃之间的切换阈值区间。
//
// 核心次序（可由测试 TestBackpressurePrecedence 逐条核对）：
//
//  1. 未到高压水位        -> 直接准入；
//  2. 高压且源可降速      -> 分级反压（L1→L2→L3），只阻塞/限速，不丢；
//  3. 阻塞时长进入 [Soft, Hard) 区间 -> 反压降档加深，仍不丢；
//  4. 阻塞时长 >= Hard     -> 反压预算耗尽，才回到丢弃（bp_block_timeout）；
//  5. 源声明不可降速       -> 没有反压可用，队列满时直接走价值感知丢弃。
//
// 因此“只要上游还能被压住就不该丢”是一条被代码路径与仿真不变量共同保证
// 的性质：BP 模式下的每条丢弃记录都必须属于第 4 或第 5 类。
//
// 所有时间均为整数 tick（与 internal/event、internal/gate 的 now 约定一致），
// 一个 tick 的实际时长由调用方解释（事故报告取 1 tick = 100ms）。
package overload

import (
	"errors"

	"gotask/internal/model"
)

// 事件价值分档。Value 是入队时控制器可见的价值分（越高越不该丢）；
// Truth 是事后由下游/对账确认的真实价值，只用于回放判对错，不参与裁决。
const (
	ValueLow    = 1 // 低价值：埋点、日志、可重放的批量事件
	ValueMedium = 2 // 中价值：普通业务事件
	ValueHigh   = 3 // 高价值：支付、风控、履约等不可轻易丢失的事件
)

// HighValueThreshold 是“高价值事件”的判定线：Value >= 该值即高价值。
const HighValueThreshold = ValueHigh

// ThrottleKind 声明上游源是否支持反压降速。
type ThrottleKind int

const (
	// ThrottleNone 表示源不能降速：同步调用方没有流控通道，阻塞超过其
	// 自身 deadline 反而制造故障。这类源在队列满时不经过反压，直接进入
	// 价值感知丢弃——“不能降速的才丢”。
	ThrottleNone ThrottleKind = iota
	// ThrottleRate 表示源支持分级限速/阻塞等待：控制器可以按档压低其
	// 注入速率，或让其发送调用阻塞到队列腾出空间。
	ThrottleRate
)

// String 返回中文名称，用于报告与日志。
func (k ThrottleKind) String() string {
	switch k {
	case ThrottleNone:
		return "不可降速"
	case ThrottleRate:
		return "可降速"
	default:
		return "未知"
	}
}

// Source 是一个上游事件源的静态画像。
type Source struct {
	Name string
	Kind ThrottleKind
	// BaseRate 是该源在事故窗口内的基准注入速率（事件/tick），
	// 仅用于生成语料与档位速率换算；控制器的档位速率见 Config.GradeRates。
	BaseRate int
}

// Event 是队列中的一条事件。快照字段会原样写进 DropRecord，
// 保证事后不依赖内存状态也能回放裁决。
type Event struct {
	ID        string `json:"id"`
	Topic     string `json:"topic"`
	Source    string `json:"source"`
	Value     int    `json:"value"`      // 控制器可见价值分 1..3
	Truth     int    `json:"truth"`      // 事后确认的真实价值 1..3（回放判定用）
	EnqueueAt int    `json:"enqueue_at"` // 到达控制器的 tick（语料 At）
	TTL       int    `json:"ttl"`        // 存活窗口（tick）；<=0 表示不过期
	Payload   string `json:"payload,omitempty"`
}

// Expired 报告在 now 时刻事件是否已过存活窗口。
func (e Event) Expired(now int) bool {
	return e.TTL > 0 && now-e.EnqueueAt >= e.TTL
}

// HighValue 报告是否为高价值事件（以控制器可见分判定）。
func (e Event) HighValue() bool { return e.Value >= HighValueThreshold }

// TruthHigh 报告事后确认是否为高价值。
func (e Event) TruthHigh() bool { return e.Truth >= HighValueThreshold }

// DropReason 是丢弃原因枚举，决定回放时如何解释这条记录。
type DropReason string

const (
	// ReasonLegacyTailDrop：旧版只看入队时间的尾丢——队列满时丢掉
	// 当前到达的那一条，完全不看价值、不做反压。事故基线。
	ReasonLegacyTailDrop DropReason = "legacy_tail_drop"
	// ReasonValueEvict：价值感知淘汰——为给更高价值事件腾位，
	// 从已排队事件中淘汰最该丢的受害者（过期优先，其次价值最低）。
	ReasonValueEvict DropReason = "value_aware_evict"
	// ReasonUnthrottleable：源声明不可降速，队列满且无反压可用，
	// 按价值感知规则丢弃（可能是到达者，也可能是被淘汰的队首低价值项）。
	ReasonUnthrottleable DropReason = "unthrottleable_overflow"
	// ReasonBPTimeout：可降速源的事件在反压中阻塞时长达到 HardTicks
	// 上沿，反压预算耗尽，按阈值规则回到丢弃。
	ReasonBPTimeout DropReason = "bp_block_timeout"
)

// Mode 是两版对照策略。
type Mode int

const (
	// ModeDropOnly 是“只丢弃”基线：FIFO 有界队列 + 满则尾丢，
	// 与事故现场的旧行为一致（丢弃只看入队时间）。
	ModeDropOnly Mode = iota
	// ModeBackpressure 是“先反压”新版：分级反压优先，阈值区间切换，
	// 不得已才价值感知丢弃，且每条丢弃留可回放记录。
	ModeBackpressure
)

// String 返回策略中文名。
func (m Mode) String() string {
	switch m {
	case ModeDropOnly:
		return "只丢弃(基线)"
	case ModeBackpressure:
		return "先反压+分级+价值丢弃"
	default:
		return "未知"
	}
}

// Config 是过载控制器与仿真的唯一参数入口。
//
// 阈值区间由两个阻塞时长刻画（单位 tick）：
//
//	SoftTicks = T_lo：阻塞达到该值，反压从 L1 升入分级加深区；
//	HardTicks = T_hi：阻塞达到该值，反压让位给丢弃。
//
// 切换阈值区间即 [SoftTicks, HardTicks]：区间内不是“反压/丢弃”二选一，
// 而是 L2→L3 逐级降速的过渡带；区间两端的策略代价由 EndpointCheck 核对。
type Config struct {
	// Cap 是主队列容量。事故场景积压到 20000 条即触顶，取 20000。
	Cap int `json:"cap"`
	// SoftMark 是高压水位（队列长度）。达到后对可降速源启动反压，
	// 默认取 Cap*4/5；<=0 时用默认。
	SoftMark int `json:"soft_mark"`
	// Drain 是消费恢复后的速率（事件/tick）。
	Drain int `json:"drain"`
	// StallTicks 是事故窗口内下游消费停滞的 tick 数：前 StallTicks 个
	// tick Drain 按 0 处理（下游故障/堆积未恢复），之后按 Drain 恢复。
	// 事故正是在消费停滞后积压触顶、开始丢弃。
	StallTicks int `json:"stall_ticks"`
	// SoftTicks 是切换区间下沿 T_lo（阻塞 tick）。
	SoftTicks int `json:"soft_ticks"`
	// HardTicks 是切换区间上沿 T_hi（阻塞 tick）。必须 > SoftTicks。
	HardTicks int `json:"hard_ticks"`
	// EscalStep 是区间内每升一档所需的额外阻塞 tick；<=0 时取
	// (Hard-Soft)/2，使区间内恰好经过 L2、L3 两档加深。
	EscalStep int `json:"escal_step"`
	// GradeRates 是各反压档每 tick 每源允许的新注入速率（事件/tick），
	// 下标 0 = L0 不限速（用一个足够大的值表示），其后随档位递减。
	// 长度至少 4。
	GradeRates []int `json:"grade_rates"`
	// TickMS 是一个 tick 对应的毫秒数，仅用于报告换算，不影响逻辑。
	TickMS int `json:"tick_ms"`
}

// DefaultConfig 返回事故场景的标准参数：20000 容量、1 tick=100ms、
// 事故停滞窗口 100 tick，切换区间 [40,140] tick = [4s,14s]（上沿取扫描
// 膝点：此阈值下误丢已触底为 0，且略高于实测最大阻塞 125 tick），
// 四档限速（L0 不限，L1 接近源基准速率，L2/L3 逐级压到约一半/四分之一）。
func DefaultConfig() Config {
	return Config{
		Cap:        20000,
		SoftMark:   16000,
		Drain:      60,
		StallTicks: 100,
		SoftTicks:  40,
		HardTicks:  140,
		EscalStep:  40,
		GradeRates: []int{100000, 40, 20, 10},
		TickMS:     100,
	}
}

// Validate 检查参数并返回归一化后的配置（补默认值）。
func (c Config) Validate() (Config, error) {
	if c.Cap <= 0 {
		return c, errors.New("overload: Cap 必须为正")
	}
	if c.Drain <= 0 {
		return c, errors.New("overload: Drain 必须为正")
	}
	if c.SoftMark <= 0 {
		c.SoftMark = c.Cap * 4 / 5
	}
	if c.SoftMark > c.Cap {
		return c, errors.New("overload: SoftMark 不能大于 Cap")
	}
	if c.SoftTicks <= 0 || c.HardTicks <= 0 {
		return c, errors.New("overload: 阈值必须为正")
	}
	if c.HardTicks <= c.SoftTicks {
		return c, errors.New("overload: HardTicks 必须大于 SoftTicks 才能构成区间")
	}
	if c.EscalStep <= 0 {
		c.EscalStep = (c.HardTicks - c.SoftTicks) / 2
		if c.EscalStep <= 0 {
			c.EscalStep = 1
		}
	}
	if c.TickMS <= 0 {
		c.TickMS = 100
	}
	if len(c.GradeRates) < 2 {
		c.GradeRates = []int{100000, 60, 30}
	}
	for _, r := range c.GradeRates {
		if r <= 0 {
			return c, errors.New("overload: GradeRates 必须为正")
		}
	}
	return c, nil
}

// GradeFor 返回某源在给定最老阻塞时长 age 下应处的反压档（下标）。
//
//	age < Soft            -> 1（L1 轻度降速；未高压时调用方直接用 0）
//	Soft <= age < Hard    -> 2..len-1，随 age 每 EscalStep 升一档
//	age >= Hard           -> len(GradeRates)（越界信号：应转丢弃）
func (c Config) GradeFor(age int) int {
	if age < c.SoftTicks {
		return 1
	}
	if age >= c.HardTicks {
		return len(c.GradeRates) // 超过最后一档之后的“丢弃区”标记
	}
	g := 2 + (age-c.SoftTicks)/c.EscalStep
	if g > len(c.GradeRates)-1 {
		g = len(c.GradeRates) - 1
	}
	return g
}

// TickDurationMS 把 tick 数换算成毫秒。
func (c Config) TickDurationMS(ticks int) int { return ticks * c.TickMS }

// ErrEmptyCorpus 是语料为空时的错误（复用 model.ErrBadOption 语义）。
var ErrEmptyCorpus = model.ErrBadOption
