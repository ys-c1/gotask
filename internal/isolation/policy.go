// Package isolation 验证回填与实时写入之间的时间窗口隔离。
//
// 背景事故：实时记录刚写入，约十分钟后被回填任务用旧快照按主键覆盖改回旧值，
// 现场实测被覆盖的实时数据占比约 28%。根因是回填的目标时间范围没有避开
// 实时写入的尾部窗口，且回填写入是无条件 last-write-wins。
//
// 本包在同一份确定性 workload 上摊开两版（另含两个消融版）：
//   - unisolated：不隔离，回填直接覆盖；
//   - isolated：按表名配置的时间窗口裁剪 + 隔离期实时写进入闸门队列、结束后 FIFO 回放；
//   - window_only / queue_only：两个机制各自单独生效的消融对照。
//
// 设计约束（对应需求）：
//   - 隔离窗口按表名配置，按表级分级：流水表（flow，追加/幂等为主）可放宽，
//     汇总表（summary，按时间桶重算整桶覆盖）必须严格守住；
//   - 所有参数均可配，参数没有唯一值，结论由抖动扫描的峰值占比支撑；
//   - 抖动后的峰值一律用占比（被覆盖实时条数 / 实时总条数）衡量，不看绝对条数。
package isolation

import (
	"fmt"
	"sort"

	"gotask/internal/model"
)

// Tier 是表的分级。
type Tier string

const (
	// TierFlow 流水表：事件/订单流水，追加或按业务键幂等更新，
	// 实时迟到窗口短，隔离窗口可以放宽。
	TierFlow Tier = "flow"
	// TierSummary 汇总表：按分钟/日桶重算并整桶覆盖，
	// 受桶闭合、迟到数据、重算排队影响，隔离窗口必须严格。
	TierSummary Tier = "summary"
)

// Policy 是单张表的隔离策略，按表名在 Config.Policies 中配置。
type Policy struct {
	// Table 表名（配置键）。
	Table string `json:"table"`
	// Tier 表级：flow / summary。
	Tier Tier `json:"tier"`
	// WindowSec 隔离窗口 W（秒）。
	// 回填在墙钟 t 执行的写，其目标分区数据时间 RangeAt 必须满足
	//
	//	RangeAt <= t - W
	//
	// 否则该分片属于必须避开的尾部窗口，本轮跳过、顺延到窗口成熟后的下一周期。
	WindowSec int `json:"windowSec"`
	// Queue 为 true 时，隔离期（闸门区间）到达的实时写先进入闸门队列，
	// 隔离结束再按到达顺序 FIFO 回放，保证实时新版本最后落库。
	Queue bool `json:"queue"`
	// GateHoldSec 是闸门保持时长（秒）；0 表示取 WindowSec。
	GateHoldSec int `json:"gateHoldSec,omitempty"`
	// DrainRatePerSec 是队列回放速率（条/秒）；0 表示不限速、闸门结束即回放。
	DrainRatePerSec int `json:"drainRatePerSec,omitempty"`
}

// GateHold 返回闸门保持秒数。
func (p Policy) GateHold() int {
	if p.GateHoldSec > 0 {
		return p.GateHoldSec
	}
	return p.WindowSec
}

// Validate 校验策略。
func (p Policy) Validate() error {
	if p.Table == "" {
		return fmt.Errorf("%w: 表名为空", model.ErrBadOption)
	}
	switch p.Tier {
	case TierFlow, TierSummary:
	default:
		return fmt.Errorf("%w: 未知表级 %q（只支持 flow/summary）", model.ErrBadOption, p.Tier)
	}
	if p.WindowSec < 0 || p.GateHoldSec < 0 || p.DrainRatePerSec < 0 {
		return fmt.Errorf("%w: 窗口、闸门时长与回放速率不能为负", model.ErrBadOption)
	}
	return nil
}

// Config 是按表名索引的隔离配置；未显式配置的表走 Fallback。
type Config struct {
	// Policies 按表名配置的策略。
	Policies map[string]Policy `json:"policies"`
	// Fallback 未在 Policies 中显式列出的表使用的兜底策略。
	Fallback Policy `json:"fallback"`
}

// NewConfig 建配置并校验；policies 中表名不可重复。
func NewConfig(policies []Policy, fallback Policy) (*Config, error) {
	c := &Config{Policies: map[string]Policy{}, Fallback: fallback}
	if c.Fallback.Table == "" {
		c.Fallback.Table = "*"
	}
	if err := c.Fallback.Validate(); err != nil {
		return nil, err
	}
	for _, p := range policies {
		if err := p.Validate(); err != nil {
			return nil, err
		}
		if _, dup := c.Policies[p.Table]; dup {
			return nil, fmt.Errorf("%w: 表 %s 的隔离策略重复配置", model.ErrBadOption, p.Table)
		}
		c.Policies[p.Table] = p
	}
	return c, nil
}

// DefaultConfig 返回事故场景的演示配置（可被 NewConfig 自定义覆盖）：
//
//	flow_event / flow_order      流水表 W=900s（15min）：
//	                             覆盖 600s 回填滞后 + 120s 抖动峰值（720s）并留余量；
//	sum_order_minute             汇总表 W=2400s（40min）：
//	                             覆盖 1200s 重算滞后 + 300s 抖动峰值（1500s）+ 迟到余量；
//	sum_daily                    日汇总 W=3600s（60min）：最严格，守住日桶闭合与补算。
//
// 闸门队列与回放速率按表流量分级设置。
func DefaultConfig() *Config {
	cfg, err := NewConfig([]Policy{
		{Table: "flow_event", Tier: TierFlow, WindowSec: 900, Queue: true, GateHoldSec: 900, DrainRatePerSec: 200},
		{Table: "flow_order", Tier: TierFlow, WindowSec: 900, Queue: true, GateHoldSec: 900, DrainRatePerSec: 100},
		{Table: "sum_order_minute", Tier: TierSummary, WindowSec: 2400, Queue: true, GateHoldSec: 2400, DrainRatePerSec: 50},
		{Table: "sum_daily", Tier: TierSummary, WindowSec: 3600, Queue: true, GateHoldSec: 3600, DrainRatePerSec: 10},
	}, Policy{Table: "*", Tier: TierFlow, WindowSec: 600, Queue: true, GateHoldSec: 600, DrainRatePerSec: 100})
	if err != nil {
		panic(err) // 常量配置不应失败
	}
	return cfg
}

// PolicyFor 返回表的策略；exact=false 表示命中 Fallback。
func (c *Config) PolicyFor(table string) (Policy, bool) {
	if p, ok := c.Policies[table]; ok {
		return p, true
	}
	fb := c.Fallback
	fb.Table = table
	return fb, false
}

// WindowFor 返回表的隔离窗口秒数（未配置走 fallback）。
func (c *Config) WindowFor(table string) int {
	p, _ := c.PolicyFor(table)
	return p.WindowSec
}

// AvoidWindow 是一条必须避开的时间段。所有时间为相对回填启动锚点 T0 的秒偏移；
// 报告层负责加上绝对锚点渲染成钟面时间。
type AvoidWindow struct {
	Table     string `json:"table"`
	Tier      Tier   `json:"tier"`
	WindowSec int    `json:"windowSec"`
	// DataFrom/DataTo 是必须避开的数据时间（事件时间/分区水位）区间 [T0-W, T0]。
	DataFrom int `json:"dataFrom"`
	DataTo   int `json:"dataTo"`
	// WallFrom/WallTo 是实时写闸门的墙钟区间 [T0, T0+GateHold]。
	WallFrom int `json:"wallFrom"`
	WallTo   int `json:"wallTo"`
	// Exact 表示是否按表名显式配置。
	Exact bool `json:"exact"`
	// Reason 是分级理由。
	Reason string `json:"reason"`
}

// AvoidWindows 列出给定表在回填启动锚点 runStart 处必须避开的窗口，按表名排序。
//
// 滚动规则：回填运行期间在墙钟 t 执行的分片，还要满足 RangeAt <= t-W，
// 所以实际避让区间随执行时刻向前滚动，本清单给出启动时刻的基准窗口。
func (c *Config) AvoidWindows(runStart int, tables []string) []AvoidWindow {
	names := append([]string(nil), tables...)
	sort.Strings(names)
	out := make([]AvoidWindow, 0, len(names))
	for _, name := range names {
		p, exact := c.PolicyFor(name)
		reason := "流水表：竞争滞后约 600s，窗口覆盖滞后+抖动峰值即可放宽"
		if p.Tier == TierSummary {
			reason = "汇总表：按桶重算整桶覆盖且有迟到数据，窗口必须严格守住"
		}
		if !exact {
			reason += "；未按表名显式配置，使用 fallback"
		}
		out = append(out, AvoidWindow{
			Table:     name,
			Tier:      p.Tier,
			WindowSec: p.WindowSec,
			DataFrom:  runStart - p.WindowSec,
			DataTo:    runStart,
			WallFrom:  runStart,
			WallTo:    runStart + p.GateHold(),
			Exact:     exact,
			Reason:    reason,
		})
	}
	return out
}
