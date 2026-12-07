// Package approval 做审批超时后的默认动作分档。
//
// 全局单一默认动作两头失守：默认通过让高风险变更误放行，默认拒绝让低风险
// 变更阻塞数倍。本包按「金额 × 影响面」二维分档，每档各自配默认动作；
// 分档边界全部可配置，监管口径调整时只替换策略即可热更新。
// 子流程必须挂独立策略，不允许回退到主流程分档，避免留下后门。
package approval

import (
	"sort"

	"gotask/internal/model"
)

// 超时后系统可落下的默认动作。
const (
	// AutoApprove 自动放行：仅低风险档使用，误放行代价可承受。
	AutoApprove = "auto_approve"
	// AutoReject 自动拒绝：高风险档使用，宁可阻塞也不放行。
	AutoReject = "auto_reject"
	// Escalate 升级处置：转高级审批人，残余漏判由升级链路兜住。
	Escalate = "escalate"
)

// Unbounded 是金额或影响面维度的无上限哨兵。
const Unbounded = -1

// Tier 是一个风险档：金额与影响面同时不超过上限即命中，附默认动作。
type Tier struct {
	Name       string
	AmountMax  int64 // 金额上界（含），Unbounded 表示不限
	BlastMax   int   // 影响面上界（含），Unbounded 表示不限
	TimeoutAct string
}

// Policy 是一套有序分档策略，Tier 顺序即匹配优先级，首条命中即采用。
type Policy struct {
	Name  string
	Tiers []Tier
}

// PolicyConfig 是策略的可装载配置形态（JSON/YAML 均可反序列化到此结构）。
// 调整监管口径时改配置再 Load，不需要改代码、不需要重启进程。
type PolicyConfig struct {
	Name  string       `json:"name"`
	Tiers []TierConfig `json:"tiers"`
}

// TierConfig 是单档配置。
type TierConfig struct {
	Name       string `json:"name"`
	AmountMax  int64  `json:"amountMax"`
	BlastMax   int    `json:"blastMax"`
	TimeoutAct string `json:"timeoutAct"`
}

// FromConfig 把外部配置编译成可执行策略，并做完整合法性校验。
func FromConfig(cfg PolicyConfig) (Policy, error) {
	if len(cfg.Tiers) == 0 {
		return Policy{}, model.ErrBadPolicy
	}
	p := Policy{Name: cfg.Name}
	seenNames := map[string]bool{}
	for i, tc := range cfg.Tiers {
		if tc.Name == "" || seenNames[tc.Name] {
			return Policy{}, model.ErrBadPolicy
		}
		seenNames[tc.Name] = true
		if !validAction(tc.TimeoutAct) {
			return Policy{}, model.ErrBadPolicy
		}
		if tc.AmountMax != Unbounded && tc.AmountMax < 0 {
			return Policy{}, model.ErrBadPolicy
		}
		if tc.BlastMax != Unbounded && tc.BlastMax < 0 {
			return Policy{}, model.ErrBadPolicy
		}
		// 同序档的边界必须单调不降，否则低边界档永远先命中、高边界档成死档。
		if i > 0 {
			prev := cfg.Tiers[i-1]
			if !monotone(prev.AmountMax, tc.AmountMax) || !monotoneBlast(prev.BlastMax, tc.BlastMax) {
				return Policy{}, model.ErrBadPolicy
			}
		}
		p.Tiers = append(p.Tiers, Tier{
			Name:       tc.Name,
			AmountMax:  tc.AmountMax,
			BlastMax:   tc.BlastMax,
			TimeoutAct: tc.TimeoutAct,
		})
	}
	last := p.Tiers[len(p.Tiers)-1]
	// 最后一档必须两个维度都无上限，保证任何变更都能命中某一档。
	if last.AmountMax != Unbounded || last.BlastMax != Unbounded {
		return Policy{}, model.ErrBadPolicy
	}
	return p, nil
}

func monotone(prev, cur int64) bool {
	if prev == Unbounded {
		return cur == Unbounded
	}
	return cur == Unbounded || cur >= prev
}

func monotoneBlast(prev, cur int) bool {
	if prev == Unbounded {
		return cur == Unbounded
	}
	return cur == Unbounded || cur >= prev
}

func validAction(a string) bool {
	return a == AutoApprove || a == AutoReject || a == Escalate
}

// Classify 按金额与影响面定位风险档。
//
// 分档语义是「就高不就低」：分别求金额维度与影响面维度各自落入的档序，
// 取两者的更高档。任何一个维度越线都升档，避免「小额 + 大影响面」这类
// 单维高风险变更因另一维很低而从低档漏过去。
func (p Policy) Classify(amount int64, blast int) (Tier, error) {
	idx := -1
	for i, t := range p.Tiers {
		if within(amount, t.AmountMax) {
			idx = i
			break
		}
	}
	jdx := -1
	for j, t := range p.Tiers {
		if withinBlast(blast, t.BlastMax) {
			jdx = j
			break
		}
	}
	if idx < 0 || jdx < 0 {
		return Tier{}, model.ErrNoPolicy
	}
	if jdx > idx {
		idx = jdx
	}
	return p.Tiers[idx], nil
}

func within(v int64, max int64) bool { return max == Unbounded || v <= max }

func withinBlast(v int, max int) bool { return max == Unbounded || v <= max }

// Decide 返回一笔变更超时后应落下的默认动作。
func (p Policy) Decide(c model.Change) (string, Tier, error) {
	t, err := p.Classify(c.Amount, c.BlastRadius)
	if err != nil {
		return "", Tier{}, err
	}
	return t.TimeoutAct, t, nil
}

// Tiers 按边界排序返回分档副本，便于稳定展示。
func (p Policy) SortedTiers() []Tier {
	out := append([]Tier(nil), p.Tiers...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AmountMax != out[j].AmountMax {
			return out[i].AmountMax < out[j].AmountMax
		}
		return out[i].BlastMax < out[j].BlastMax
	})
	return out
}
