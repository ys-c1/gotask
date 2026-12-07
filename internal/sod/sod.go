// Package sod 做审批中的职责分离（Segregation of Duties）校验。
//
// 审批请求把同一笔变更上的若干职责分给不同的人：申请人、审批人、执行人、
// 配置管理员、审计员。只要同一个人同时占住一对“必须分离”的角色，就会
// 出现自审、自查、自执行或改规则的人自己批自己。本包把这类角色对做成
// 可配置规则，并在金额维度上逐级加严：
//
//   - Hard 对：任何金额、任何人都不得兼任；
//   - 普通对：默认也不得兼任，但配置允许时，管理员可在“小额”区间内兼任；
//   - 全局 LargeAmountThreshold：金额达到该线后，任何对都不再允许兼任。
//
// 兼任不是静默放行：Evaluate 会返回 Exempted/Conflicts，审批服务必须把
// 操作者、依据、规则版本与冲突角色对一起写进审计。
package sod

import (
	"encoding/json"
	"fmt"
	"strings"

	"gotask/internal/model"
)

// Role 是审批链上的职责。
type Role string

// 职责取值。
const (
	Applicant   Role = "applicant"    // 申请人：提交变更
	Approver    Role = "approver"     // 审批人：通过/拒绝变更
	Executor    Role = "executor"     // 执行人：审批通过后落地变更
	Auditor     Role = "auditor"      // 审计员：复核审批与豁免留痕
	ConfigAdmin Role = "config_admin" // 配置管理员：维护审批规则
)

// Roles 返回全部职责，供配置校验与展示使用。
func Roles() []Role {
	return []Role{Applicant, Approver, Executor, Auditor, ConfigAdmin}
}

// Valid 报告角色是否合法。
func (r Role) Valid() bool {
	switch r {
	case Applicant, Approver, Executor, Auditor, ConfigAdmin:
		return true
	}
	return false
}

// Actor 是承担某职责的人；IsAdmin 允许其在配置范围内兼任。
type Actor struct {
	ID      string `json:"id"`
	IsAdmin bool   `json:"is_admin,omitempty"`
}

// Empty 报告该角色是否未分配。
func (a Actor) Empty() bool { return a.ID == "" }

// Pair 是一对必须分离的角色。
//
//   - Hard 为 true：任何金额、任何人都不能兼任，AdminExemptBelow 被忽略；
//   - Hard 为 false：默认不得兼任；仅当 Config.AllowAdminConcurrent 为 true、
//     兼任人是管理员、金额严格小于 AdminExemptBelow、且填写依据时，才允许
//     以“已留痕的兼任”方式放行；
//   - AdminExemptBelow 为 0 表示不设管理员兼任额度；
//   - 金额达到 Config.LargeAmountThreshold 时，所有非 Hard 对也按 Hard 处理。
type Pair struct {
	A                Role   `json:"a"`
	B                Role   `json:"b"`
	Hard             bool   `json:"hard"`
	AdminExemptBelow int    `json:"admin_exempt_below"`
	Note             string `json:"note,omitempty"`
}

// Key 返回稳定的角色对标识，写审计与做去重都用它。
func (p Pair) Key() string { return string(p.A) + "->" + string(p.B) }

// Config 是审批角色分离规则，可由配置中心热发布。
type Config struct {
	Version              string `json:"version"`
	AllowAdminConcurrent bool   `json:"allow_admin_concurrent"`
	LargeAmountThreshold int    `json:"large_amount_threshold"`
	RequireBasis         bool   `json:"require_basis"`
	Pairs                []Pair `json:"pairs"`
}

// MandatoryCorePairs 是不能从配置中删除的核心控制：允许调整金额阈值，
// 但不允许把“申请 vs 审批”“审批 vs 执行”“改规则 vs 审批”整对删掉。
var MandatoryCorePairs = [][2]Role{
	{Applicant, Approver},
	{Approver, Executor},
	{ConfigAdmin, Approver},
}

// DefaultConfig 返回生产默认（严格）规则：不开启管理员兼任。
func DefaultConfig() Config {
	return Config{
		Version:              "strict-v1",
		AllowAdminConcurrent: false,
		LargeAmountThreshold: 50000,
		RequireBasis:         true,
		Pairs: []Pair{
			{A: Applicant, B: Approver, Hard: false, AdminExemptBelow: 10000,
				Note: "自审红线：默认必分离；仅允许管理员在小额区间留有依据地兼任"},
			{A: Approver, B: Executor, Hard: true,
				Note: "审批人不得执行自己批过的变更"},
			{A: ConfigAdmin, B: Approver, Hard: true,
				Note: "改规则的人不得在本人规则下审批"},
			{A: Applicant, B: Executor, Hard: false, AdminExemptBelow: 50000,
				Note: "小额变更管理员可同时提交与执行；大额必须分离"},
			{A: Auditor, B: Applicant, Hard: true,
				Note: "审计员不得审计自己提交的变更"},
			{A: Auditor, B: Approver, Hard: true,
				Note: "审计员不得审计自己批过的变更"},
			{A: Auditor, B: Executor, Hard: true,
				Note: "审计员不得审计自己执行的变更"},
			{A: Auditor, B: ConfigAdmin, Hard: true,
				Note: "审计员不得审计自己改过的规则"},
		},
	}
}

// SmallTeamConfig 返回小团队配置：允许管理员在配置额度内兼任，
// 但兼任必须有依据，且大额阈值依旧生效。
func SmallTeamConfig() Config {
	c := DefaultConfig()
	c.Version = "small-team-v1"
	c.AllowAdminConcurrent = true
	return c
}

// Clone 深拷贝配置，避免配置中心与调用方共享切片。
func (c Config) Clone() Config {
	out := c
	out.Pairs = append([]Pair(nil), c.Pairs...)
	return out
}

// Validate 校验规则。
func (c Config) Validate() error {
	if c.LargeAmountThreshold < 0 || len(c.Pairs) == 0 {
		return fmt.Errorf("%w: 金额阈值或角色对非法", model.ErrBadOption)
	}
	seen := map[string]bool{}
	for i, p := range c.Pairs {
		if !p.A.Valid() || !p.B.Valid() || p.A == p.B {
			return fmt.Errorf("%w: 第 %d 对角色非法", model.ErrBadOption, i)
		}
		if p.AdminExemptBelow < 0 {
			return fmt.Errorf("%w: %s 兼任额度为负", model.ErrBadOption, p.Key())
		}
		key := p.Key()
		rev := string(p.B) + "->" + string(p.A)
		if seen[key] || seen[rev] {
			return fmt.Errorf("%w: 角色对重复 %s", model.ErrBadOption, key)
		}
		seen[key], seen[rev] = true, true
	}
	for _, core := range MandatoryCorePairs {
		if !hasPair(c.Pairs, core[0], core[1]) {
			return fmt.Errorf("%w: 缺少核心角色对 %s->%s", model.ErrBadOption, core[0], core[1])
		}
	}
	return nil
}

func hasPair(ps []Pair, a, b Role) bool {
	for _, p := range ps {
		if (p.A == a && p.B == b) || (p.A == b && p.B == a) {
			return true
		}
	}
	return false
}

// Duty 是一次校验所需的职责分配。
type Duty struct {
	RequestID string
	Amount    int
	Actors    map[Role]Actor
	Basis     string // 兼任依据；同一人兼任时必须非空
}

// Actor 返回某职责上的人。
func (d Duty) Actor(r Role) (Actor, bool) {
	a, ok := d.Actors[r]
	return a, ok
}

// Conflict 记录一对冲突角色。
type Conflict struct {
	Pair     Pair   `json:"pair"`
	Person   string `json:"person"`
	Exempted bool   `json:"exempted"`
	Basis    string `json:"basis,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Decision 是校验结论。Allowed 为 false 时不可审批；Exempted 为 true
// 表示放行依赖一次已留痕的管理员兼任。
type Decision struct {
	Allowed     bool       `json:"allowed"`
	Exempted    bool       `json:"exempted"`
	Conflicts   []Conflict `json:"conflicts,omitempty"`
	RuleVersion string     `json:"rule_version"`
	Reasons     []string   `json:"reasons,omitempty"`
}

// ExemptionPair 返回首个被豁免角色对的 Key；没有则返回空串。
func (d Decision) ExemptionPair() string {
	for _, c := range d.Conflicts {
		if c.Exempted {
			return c.Pair.Key()
		}
	}
	return ""
}

// Err 把校验结论转成错误，供审批服务直接返回。
func (d Decision) Err() error {
	if d.Allowed {
		return nil
	}
	if len(d.Reasons) == 0 {
		return fmt.Errorf("%w", model.ErrRejected)
	}
	return fmt.Errorf("%w: %s", model.ErrRejected, strings.Join(d.Reasons, "；"))
}

// Evaluate 按配置校验一笔职责分配。
//
// 核心规则：同一 ID 同时出现在一对角色上即产生冲突。冲突是否放行只看
// 三个条件——规则允许管理员兼任、金额低于该对的兼任额度且低于全局大额线、
// 填写了依据；Hard 对永远不放行。
func Evaluate(cfg Config, d Duty) Decision {
	out := Decision{Allowed: true, RuleVersion: cfg.Version}
	for _, p := range cfg.Pairs {
		a, okA := d.Actor(p.A)
		b, okB := d.Actor(p.B)
		if !okA || !okB || a.Empty() || b.Empty() || a.ID != b.ID {
			continue
		}
		c := Conflict{Pair: p, Person: a.ID}
		switch {
		case p.Hard:
			out.Allowed = false
			c.Reason = "硬性分离角色对不得兼任"
		case cfg.LargeAmountThreshold > 0 && d.Amount >= cfg.LargeAmountThreshold:
			out.Allowed = false
			c.Reason = fmt.Sprintf("金额 %d 达到大额线 %d，不允许兼任", d.Amount, cfg.LargeAmountThreshold)
		case !cfg.AllowAdminConcurrent:
			out.Allowed = false
			c.Reason = "当前规则未开启管理员兼任"
		case p.AdminExemptBelow <= 0 || d.Amount >= p.AdminExemptBelow:
			out.Allowed = false
			c.Reason = fmt.Sprintf("金额 %d 超出该角色对的兼任额度 %d", d.Amount, p.AdminExemptBelow)
		case !a.IsAdmin:
			out.Allowed = false
			c.Reason = "兼任豁免仅限管理员"
		case cfg.RequireBasis && strings.TrimSpace(d.Basis) == "":
			out.Allowed = false
			c.Reason = "管理员兼任必须填写依据"
		default:
			c.Exempted = true
			c.Basis = strings.TrimSpace(d.Basis)
			c.Reason = "管理员在额度内兼任，已留痕"
			out.Exempted = true
		}
		out.Conflicts = append(out.Conflicts, c)
		if !c.Exempted {
			out.Reasons = append(out.Reasons, fmt.Sprintf("%s: %s", p.Key(), c.Reason))
		}
	}
	return out
}

// ParseConfig 从 JSON 解析并校验规则。配置中心重启时用它加载文件。
func ParseConfig(data []byte) (Config, error) {
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("%w: %v", model.ErrBadOption, err)
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}
