// Package approval 的默认分档：边界与动作均为可调参数，监管口径变化时
// 用 FromConfig/Registry.Load 换一套配置即可，无需改代码。
package approval

// 默认金额边界，单位元。
const (
	DefaultAmountL2 int64 = 100_000
	DefaultAmountL3 int64 = 1_000_000
	DefaultAmountL4 int64 = 10_000_000
)

// 默认影响面边界，受影响对象数量。
const (
	DefaultBlastL2 = 100
	DefaultBlastL3 = 1_000
	DefaultBlastL4 = 10_000
)

// 子流程默认边界整体比主流程收一档：同样金额/影响面在子流程里风险更高，
// 且子流程常绕过主流程审批人视野，阈值必须更紧。
const (
	DefaultSubAmountL2 int64 = 50_000
	DefaultSubAmountL3 int64 = 500_000
	DefaultSubBlastL2        = 50
	DefaultSubBlastL3        = 500
)

// DefaultMainConfig 主流程四档：
//
//	L1 双低（小额、小影响面）—— 自动放行，保时效；
//	L2 任一维度越线 —— 升级处置，不静默放行也不直接阻塞；
//	L3 双维中高 —— 自动拒绝；
//	L4 巨额/广域 —— 自动拒绝（与 L3 动作相同，但边界与整改成本独立留档，
//	   监管口径调整时可单独改成升级或加挂双人复核）。
func DefaultMainConfig() PolicyConfig {
	return PolicyConfig{
		Name: "main-default",
		Tiers: []TierConfig{
			{Name: "L1", AmountMax: DefaultAmountL2, BlastMax: DefaultBlastL2, TimeoutAct: AutoApprove},
			{Name: "L2", AmountMax: DefaultAmountL3, BlastMax: DefaultBlastL3, TimeoutAct: Escalate},
			{Name: "L3", AmountMax: DefaultAmountL4, BlastMax: DefaultBlastL4, TimeoutAct: AutoReject},
			{Name: "L4", AmountMax: Unbounded, BlastMax: Unbounded, TimeoutAct: AutoReject},
		},
	}
}

// DefaultMainPolicy 编译后的主流程默认策略。
func DefaultMainPolicy() Policy {
	p, err := FromConfig(DefaultMainConfig())
	if err != nil {
		panic("approval: 默认主流程策略非法: " + err.Error())
	}
	return p
}

// DefaultSubflowConfig 子流程独立定档，边界更紧、无自动放行档，
// 保证子流程超时不会被静默放过。
func DefaultSubflowConfig() PolicyConfig {
	return PolicyConfig{
		Name: "subflow-default",
		Tiers: []TierConfig{
			{Name: "S1", AmountMax: DefaultSubAmountL2, BlastMax: DefaultSubBlastL2, TimeoutAct: Escalate},
			{Name: "S2", AmountMax: DefaultSubAmountL3, BlastMax: DefaultSubBlastL3, TimeoutAct: AutoReject},
			{Name: "S3", AmountMax: Unbounded, BlastMax: Unbounded, TimeoutAct: AutoReject},
		},
	}
}

// DefaultRegistry 装配默认注册表，subflowNames 中每个主流程名下挂一套
// 收紧的子流程策略；调用方可再用 SetSubflow 覆盖。
func DefaultRegistry(subflowNames ...string) *Registry {
	r, err := NewRegistry(DefaultMainPolicy())
	if err != nil {
		panic("approval: 默认注册表非法: " + err.Error())
	}
	subCfg := DefaultSubflowConfig()
	for _, n := range subflowNames {
		if err := r.SetSubflow(n, subCfg); err != nil {
			panic("approval: 默认子流程策略非法: " + err.Error())
		}
	}
	return r
}
