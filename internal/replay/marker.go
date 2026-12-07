// Package replay 做可重入标记、按标记分流的重放路由与重复写入对账。
//
// 设计约束：
//   - 可证明步骤必须显式声明自己是否可重入，未声明的步骤严格模式下拒绝重放；
//   - 扫表类（scan）与资金类（fund）各有独立策略，不能共用一套；
//   - 可重入标记支持按批次覆盖（同一批次内按步骤或按类别批量打标）。
package replay

import (
	"fmt"

	"gotask/internal/model"
)

// ClassPolicy 是一个类别的重放策略。扫表类与资金类分别配置、互不复用。
type ClassPolicy struct {
	Class           model.StepClass
	DefaultReentrant model.Reentrancy // 该类别步骤的默认声明，仍要求步骤显式确认
	// RequireProof 为 true 时，重放必须携带稳定幂等键；无键则转死信。
	// 资金类必须为 true：同一笔流水重复执行不能重复记账。
	RequireProof bool
}

// 两套独立策略：扫表类靠区间键天然可重入；资金类必须凭流水键证明。
var (
	scanPolicy = ClassPolicy{
		Class:            model.ClassScan,
		DefaultReentrant: model.Reentrant,
		RequireProof:     true, // 幂等键 = 批次号 + 分片闭区间
	}
	fundPolicy = ClassPolicy{
		Class:            model.ClassFund,
		DefaultReentrant: model.NonReentrant, // 无流水键时宁可转死信，不可盲放
		RequireProof:     true,               // 幂等键 = 流水号，键存在才允许重入
	}
	purePolicy = ClassPolicy{
		Class:            model.ClassPure,
		DefaultReentrant: model.Reentrant,
		RequireProof:     false,
	}
)

// Planner 持有类别策略与批次级覆盖，决定队列里每个步骤的重放走向。
type Planner struct {
	policies map[model.StepClass]ClassPolicy
	// stepMark 是按批次给具体步骤打的覆盖标记，键为步骤名。
	stepMark map[string]model.Reentrancy
	// classMark 是按批次给整类步骤打的覆盖标记。
	classMark map[model.StepClass]model.Reentrancy
}

// NewPlanner 建规划器，内置扫表/资金/纯读三套互不相同的策略。
func NewPlanner() *Planner {
	return &Planner{
		policies: map[model.StepClass]ClassPolicy{
			model.ClassScan: scanPolicy,
			model.ClassFund: fundPolicy,
			model.ClassPure: purePolicy,
		},
		stepMark:  map[string]model.Reentrancy{},
		classMark: map[model.StepClass]model.Reentrancy{},
	}
}

// MarkStep 按批次覆盖单个步骤的可重入标记（特例收口，不影响同类其它步骤）。
func (p *Planner) MarkStep(name string, r model.Reentrancy) error {
	if r == model.ReentrantUnknown {
		return fmt.Errorf("%w: 覆盖标记不能是未声明", model.ErrBadOption)
	}
	p.stepMark[name] = r
	return nil
}

// MarkClass 按批次覆盖整类步骤的可重入标记。
func (p *Planner) MarkClass(c model.StepClass, r model.Reentrancy) error {
	if r == model.ReentrantUnknown {
		return fmt.Errorf("%w: 覆盖标记不能是未声明", model.ErrBadOption)
	}
	if _, ok := p.policies[c]; !ok {
		return fmt.Errorf("%w: 未知步骤类别 %s", model.ErrBadOption, c)
	}
	p.classMark[c] = r
	return nil
}

// Policy 返回某类别的策略副本，类别未知时返回 false。
func (p *Planner) Policy(c model.StepClass) (ClassPolicy, bool) {
	v, ok := p.policies[c]
	return v, ok
}

// Effective 解析步骤在当前批次下生效的可重入标记。
// 优先级：步骤级批次覆盖 > 类别级批次覆盖 > 步骤自身声明。
// 步骤自身未声明且无批次覆盖时返回 ReentrantUnknown。
func (p *Planner) Effective(s model.Step) model.Reentrancy {
	if r, ok := p.stepMark[s.Name]; ok {
		return r
	}
	if r, ok := p.classMark[s.Class]; ok {
		return r
	}
	return s.Reentrant
}

// AssertDeclared 核对一批步骤是否全部显式声明可重入性（含批次覆盖）。
// 返回第一个未声明步骤的错误；全部已声明返回 nil。
func (p *Planner) AssertDeclared(steps []model.Step) error {
	for _, s := range steps {
		if p.Effective(s) == model.ReentrantUnknown {
			return fmt.Errorf("%w: 步骤 %s", model.ErrUndeclared, s.Name)
		}
		if _, ok := p.policies[s.Class]; !ok {
			return fmt.Errorf("%w: 步骤 %s 类别 %s 无重放策略", model.ErrBadOption, s.Name, s.Class)
		}
	}
	return nil
}
