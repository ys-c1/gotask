package replay

import "gotask/internal/model"

// CatalogEntry 是一条步骤的幂等登记：类别、声明与必须幂等的理由。
type CatalogEntry struct {
	Step      string
	Class     model.StepClass
	Reentrant model.Reentrancy
	Reason    string
}

// Catalog 是本仓库编排骨架里全部带副作用步骤的幂等登记。
// 判定口径：凡是“失败重试会把已写记录再写一遍、进而污染下游对账”的步骤，
// 都必须声明为可重入并携带稳定幂等键；纯读步骤天然可重入。
var Catalog = []CatalogEntry{
	// 扫表/回填类：区间键（批次+闭区间）唯一，重复执行只覆盖同一段。
	{Step: "backfill.chunk", Class: model.ClassScan, Reentrant: model.Reentrant,
		Reason: "回填分片按 [from,to] 闭区间写入，幂等键=批次+区间，重试只重扫同段，不新增行"},
	{Step: "event.dedup", Class: model.ClassScan, Reentrant: model.Reentrant,
		Reason: "事件去重表按键+时间窗写入，重放命中同一事件键即折叠，不产生重复处理"},
	// 资金/额度类：必须凭流水键证明，无键宁可死信，禁止盲放。
	{Step: "quota.borrow", Class: model.ClassFund, Reentrant: model.Reentrant,
		Reason: "配额借调会改 Used/Limit，重放凭借调流水号去重，否则同一笔借调被加两次"},
	{Step: "quota.reclaim", Class: model.ClassFund, Reentrant: model.Reentrant,
		Reason: "额度归还重复执行会把额度扣成负数，须凭归还流水号保证只扣一次"},
	{Step: "dag.compensate", Class: model.ClassFund, Reentrant: model.NonReentrant,
		Reason: "逆序补偿是反向资金/状态动作，无独立流水键时不可重入，状态不明必须转死信人工核对"},
	// 状态流转类：已成功即终态，重放按检查点跳过；不可重入。
	{Step: "gate.approve", Class: model.ClassPure, Reentrant: model.NonReentrant,
		Reason: "审批通过是状态迁移而非写入，已成功的步骤重放直接跳过，重复 Approve 本身会被状态机拒绝"},
	{Step: "schedule.catchup", Class: model.ClassPure, Reentrant: model.Reentrant,
		Reason: "补跑轮次纯计算且结果确定，重放算出同一轮次集合，无写副作用"},
}

// MustIdempotent 返回必须幂等（必须携带稳定幂等键才能重放）的步骤集合。
// 即所有声明为 Reentrant 的扫表类与资金类步骤——它们靠幂等键在重试时折叠重复写。
func MustIdempotent() []CatalogEntry {
	var out []CatalogEntry
	for _, e := range Catalog {
		if e.Reentrant == model.Reentrant {
			out = append(out, e)
		}
	}
	return out
}

// MustIdempotentSteps 在给定 DAG 步骤中筛出必须幂等的步骤名。
// 依据：声明可重入，且类别策略要求幂等证明（RequireProof，即扫表类与资金类）。
func (p *Planner) MustIdempotentSteps(steps []model.Step) []string {
	var out []string
	for _, s := range steps {
		if p.Effective(s) != model.Reentrant {
			continue
		}
		pol, ok := p.Policy(s.Class)
		if ok && pol.RequireProof {
			out = append(out, s.Name)
		}
	}
	return out
}
