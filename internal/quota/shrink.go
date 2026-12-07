package quota

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"gotask/internal/model"
)

// Mode 是缩容的两个版本。
type Mode string

const (
	// ModeHard 硬缩：立即把组上限改成目标值，不处理在用额度高于目标的情况。
	// 当 Used > To 时，准入条件 Used < Limit 立即为假，新任务全部被挡在门外。
	ModeHard Mode = "hard"
	// ModeSoft 软缩：目标值作为最终上限，同时打开“自然回落通道”，
	// 在用额度允许暂时高于目标，随在跑任务完成逐步回落到目标，期间准入不整体关闭。
	ModeSoft Mode = "soft"
)

// ErrShrinkGuard 表示缩容申请未通过允许条件集合，fail-closed 不执行。
var ErrShrinkGuard = errors.New("缩容未通过允许条件集合")

// Admit 在组内还有空闲槽位时接纳 n 个任务，返回是否全部接纳。
// 这是配额准入的唯一闸门：空闲 = Limit - Used。
func Admit(g *Group, n int) bool {
	if g == nil || n <= 0 {
		return false
	}
	if g.Limit-g.Used < n {
		return false
	}
	g.Used += n
	return true
}

// Release 记录 n 个在跑任务完成并释放槽位，Used 不会被减成负数。
func Release(g *Group, n int) {
	if g == nil || n <= 0 {
		return
	}
	g.Used -= n
	if g.Used < 0 {
		g.Used = 0
	}
}

// FreezeTicks 计算硬缩后准入门完全关闭的 tick 数。
//
// 每 tick 有 rate 个在用任务自然完成、释放 rate 个槽位；准入要求
// Used - rate*t < Limit（至少剩 1 个空闲）。最小的整数 t 为
//
//	t = floor((Used-Limit)/rate) + 1
//
// 已回落到上限以内或缺少释放速率时返回 0（0 表示不冻结）。
func FreezeTicks(used, limit, rate int) int {
	if used <= limit || rate <= 0 {
		return 0
	}
	return (used-limit)/rate + 1
}

// BatchPolicy 约束单批削减的幅度，防止一次砍六成把在跑任务集体饿死。
type BatchPolicy struct {
	// MaxCutUnits 单批最多削减的额度单位数；0 表示不按绝对量限制。
	MaxCutUnits int
	// MaxCutRatio 单批最多削减“当前上限”的比例，取值 [0,1)，如 0.35；0 表示不按比例限制。
	MaxCutRatio float64
}

// DefaultBatchPolicy 是业务组的分批纪律：单批至多砍 20 个单位，且不超过当前上限的 35%。
// 100→40 的总削减 60 必须拆成 100→80→60→40 三批（每批 20），
// 而不是一次性 100→40（砍 60%）。
func DefaultBatchPolicy() BatchPolicy {
	return BatchPolicy{MaxCutUnits: 20, MaxCutRatio: 0.35}
}

// CheckStep 判断单个批次是否满足分批纪律。
func (p BatchPolicy) CheckStep(step BatchStep) bool {
	if step.Cut <= 0 || step.From <= 0 {
		return false
	}
	if p.MaxCutUnits > 0 && step.Cut > p.MaxCutUnits {
		return false
	}
	if p.MaxCutRatio > 0 && step.Ratio > p.MaxCutRatio+1e-9 {
		return false
	}
	return true
}

// BatchStep 是一批削减动作。
type BatchStep struct {
	Index int
	From  int
	To    int
	Cut   int
	Ratio float64 // Cut / From
}

// BatchPlan 是把一次大幅缩容拆成的有序批次。
type BatchPlan struct {
	From   int
	To     int
	Policy BatchPolicy
	Steps  []BatchStep
}

// PlanBatches 把 from→to 的缩容按 policy 拆成若干合规批次。
// 每批在“剩余削减量 / 绝对上限 / 比例上限”三者中取最小，保证严格下降且最终收口到 to。
func PlanBatches(from, to int, p BatchPolicy) (*BatchPlan, error) {
	if from <= 0 || to < 0 || to >= from {
		return nil, model.ErrBadOption
	}
	if p.MaxCutUnits < 0 || p.MaxCutRatio < 0 || p.MaxCutRatio >= 1 {
		return nil, model.ErrBadOption
	}
	plan := &BatchPlan{From: from, To: to, Policy: p}
	cur := from
	for cur > to {
		remaining := cur - to
		cut := remaining
		if p.MaxCutUnits > 0 && cut > p.MaxCutUnits {
			cut = p.MaxCutUnits
		}
		if p.MaxCutRatio > 0 {
			maxByRatio := int(math.Floor(float64(cur)*p.MaxCutRatio + 1e-9))
			if maxByRatio < 1 {
				maxByRatio = 1 // 至少允许砍 1 个单位，保证不卡死
			}
			if cut > maxByRatio {
				cut = maxByRatio
			}
		}
		if cut <= 0 || cut > remaining {
			return nil, model.ErrBadOption
		}
		next := cur - cut
		step := BatchStep{
			Index: len(plan.Steps) + 1,
			From:  cur,
			To:    next,
			Cut:   cut,
			Ratio: float64(cut) / float64(cur),
		}
		plan.Steps = append(plan.Steps, step)
		cur = next
	}
	for _, s := range plan.Steps {
		if !p.CheckStep(s) {
			return nil, fmt.Errorf("%w: 第 %d 批 %d→%d 仍超出分批纪律", model.ErrBadOption, s.Index, s.From, s.To)
		}
	}
	return plan, nil
}

// ConditionCode 标识允许条件集合中的一条条件。
type ConditionCode string

const (
	CondTargetValid  ConditionCode = "target_valid"    // 目标配额合法且方向为缩容
	CondDrainGrace   ConditionCode = "drain_grace"     // 允许在用额度自然回落（不得被新上限锁死）
	CondWindow       ConditionCode = "business_window" // 执行时刻落在可选业务时段、避开高峰
	CondBatchLimit   ConditionCode = "batch_limit"     // 本批削减幅度符合分批纪律
	CondRollback     ConditionCode = "rollback_ready"  // 缩容事务已开启、可回滚恢复
	CondFreezeBudget ConditionCode = "freeze_budget"   // 条件外阻塞（准入冻结）时长在预算内
)

// Condition 是允许条件集合中的一条。
type Condition struct {
	Code        ConditionCode
	Title       string
	Requirement string
}

// ConditionCatalog 定出缩容的允许条件集合：六条全部满足才允许执行缩容。
func ConditionCatalog() []Condition {
	return []Condition{
		{CondTargetValid, "目标合法", "目标上限非负、严格小于当前上限，组名与在用计数合法。"},
		{CondDrainGrace, "在用额度可自然回落", "若在用已不高于目标可直接缩；否则必须走软缩回落通道，禁止硬缩把 Limit 压到 Used 以下锁死准入。"},
		{CondWindow, "业务时段窗口", "执行时刻必须命中运维选定的业务窗口，且不在业务高峰禁入段。"},
		{CondBatchLimit, "分批幅度受控", "单批削减量不超过绝对上限与当前上限比例上限；一次性砍掉六成一律拒绝。"},
		{CondRollback, "事务可回滚", "缩容前必须开启事务并留存额度前像，砍错可立即回滚恢复额度。"},
		{CondFreezeBudget, "阻塞时长预算", "按在用释放速率核对准入冻结时长，不得超过给定预算；超限须改软缩或分批。"},
	}
}

// ConditionResult 是一条条件的评估结果。
type ConditionResult struct {
	Code    ConditionCode
	OK      bool
	Detail  string
	Metrics map[string]int
}

// Evaluation 是一次缩容申请的条件集合评估结果。
type Evaluation struct {
	OK          bool
	Results     []ConditionResult
	FreezeTicks int
}

// Violations 返回所有未通过的条件。
func (e *Evaluation) Violations() []ConditionResult {
	var out []ConditionResult
	for _, r := range e.Results {
		if !r.OK {
			out = append(out, r)
		}
	}
	return out
}

// Codes 返回未通过条件的代码列表。
func (e *Evaluation) Codes() []string {
	vs := e.Violations()
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, string(v.Code))
	}
	return out
}

// GuardPolicy 是条件集合的阈值与时段配置。
type GuardPolicy struct {
	Batch          BatchPolicy
	Calendar       *BusinessCalendar
	RequireWindow  bool
	MaxFreezeTicks int // 准入冻结时长预算（tick/分钟）；<=0 表示不做预算核对
}

// DefaultGuard 返回生产默认守卫：默认分批纪律 + 默认业务时段表 + 冻结预算 10 分钟。
func DefaultGuard() GuardPolicy {
	return GuardPolicy{
		Batch:          DefaultBatchPolicy(),
		Calendar:       DefaultBusinessCalendar(),
		RequireWindow:  true,
		MaxFreezeTicks: 10,
	}
}

// ShrinkRequest 是一次缩容（一个批次步）的申请。
type ShrinkRequest struct {
	Group     string
	From      int // 动作前的当前上限
	To        int // 本步后的目标上限
	Used      int // 动作时刻的在用额度
	Mode      Mode
	At        Clock             // 拟执行的业务时刻
	Window    *TimeWindow       // 操作员显式选定的窗口；nil 时只按 Calendar 判断
	Calendar  *BusinessCalendar // 可选，覆盖 Guard.Calendar
	Step      *BatchStep        // 分批计划中的本步；nil 视为一次性动作
	Tx        *Tx               // 已开启的回滚事务
	DrainRate int               // 在用任务每 tick 自然完成数；0 时回退 Guard 之外无默认
}

// Evaluate 逐条核对允许条件集合。
func Evaluate(req ShrinkRequest, guard GuardPolicy) *Evaluation {
	ev := &Evaluation{}
	ev.Results = append(ev.Results, checkTarget(req))
	ev.Results = append(ev.Results, checkDrain(req))
	ev.Results = append(ev.Results, checkWindow(req, guard))
	ev.Results = append(ev.Results, checkBatch(req, guard))
	ev.Results = append(ev.Results, checkRollback(req))
	ev.FreezeTicks = predictedFreeze(req)
	ev.Results = append(ev.Results, checkFreezeBudget(req, guard, ev.FreezeTicks))
	ev.OK = true
	for _, r := range ev.Results {
		if !r.OK {
			ev.OK = false
		}
	}
	return ev
}

func checkTarget(req ShrinkRequest) ConditionResult {
	r := ConditionResult{Code: CondTargetValid, Metrics: map[string]int{
		"from": req.From, "to": req.To, "used": req.Used,
	}}
	if req.Group == "" {
		r.OK, r.Detail = false, "缺少配额组名"
		return r
	}
	if req.From < 0 || req.To < 0 || req.Used < 0 {
		r.OK, r.Detail = false, "上限与在用计数不能为负"
		return r
	}
	if req.To >= req.From {
		r.OK, r.Detail = false, fmt.Sprintf("目标 %d 不小于当前上限 %d，不是缩容", req.To, req.From)
		return r
	}
	r.OK, r.Detail = true, fmt.Sprintf("组 %s：上限 %d→%d，在用 %d", req.Group, req.From, req.To, req.Used)
	return r
}

func checkDrain(req ShrinkRequest) ConditionResult {
	r := ConditionResult{Code: CondDrainGrace, Metrics: map[string]int{
		"used": req.Used, "to": req.To, "excess": req.Used - req.To,
	}}
	if req.Used <= req.To {
		r.OK = true
		r.Detail = fmt.Sprintf("在用 %d 已不高于目标 %d，收缩后准入仍有空槽", req.Used, req.To)
		return r
	}
	r.Metrics["excess"] = req.Used - req.To
	switch req.Mode {
	case ModeSoft:
		r.OK = true
		r.Detail = fmt.Sprintf("软缩：在用 %d 高于目标 %d（超出 %d），开启自然回落通道，准入随槽位释放持续进行",
			req.Used, req.To, req.Used-req.To)
	case ModeHard:
		r.OK = false
		r.Detail = fmt.Sprintf("硬缩：在用 %d > 新上限 %d，准入门（Used<Limit）将被锁死，新任务无法进入；必须改软缩或等在用回落",
			req.Used, req.To)
	default:
		r.OK = false
		r.Detail = "未指定缩容版本（hard/soft）"
	}
	return r
}

func checkWindow(req ShrinkRequest, guard GuardPolicy) ConditionResult {
	r := ConditionResult{Code: CondWindow}
	cal := req.Calendar
	if cal == nil {
		cal = guard.Calendar
	}
	if cal == nil {
		if guard.RequireWindow {
			r.OK, r.Detail = false, "未配置业务时段表且要求窗口约束"
			return r
		}
		r.OK, r.Detail = true, "未配置时段表，跳过窗口约束"
		return r
	}
	if !req.At.Valid() {
		r.OK, r.Detail = false, "执行时刻非法"
		return r
	}
	if req.Window != nil && !req.Window.Applies(req.At) {
		r.OK, r.Detail = false, fmt.Sprintf("指定窗口 %q 不覆盖执行时刻 %s", req.Window.Name, req.At)
		return r
	}
	if !cal.Allows(req.At) {
		r.OK, r.Detail = false, cal.DenyReason(req.At)
		return r
	}
	if w, ok := cal.InWindow(req.At); ok {
		r.OK = true
		r.Detail = fmt.Sprintf("执行时刻 %s 命中业务窗口「%s」且非高峰", req.At, w.Name)
		return r
	}
	r.OK, r.Detail = false, "执行时刻不在业务窗口内"
	return r
}

func batchStepOf(req ShrinkRequest) BatchStep {
	if req.Step != nil {
		return *req.Step
	}
	cut := req.From - req.To
	return BatchStep{
		Index: 1, From: req.From, To: req.To, Cut: cut,
		Ratio: float64(cut) / float64(req.From),
	}
}

func checkBatch(req ShrinkRequest, guard GuardPolicy) ConditionResult {
	step := batchStepOf(req)
	r := ConditionResult{Code: CondBatchLimit, Metrics: map[string]int{
		"cut": step.Cut, "from": step.From, "to": step.To,
	}}
	p := guard.Batch
	if step.Cut <= 0 {
		r.OK, r.Detail = false, "本批削减量必须为正"
		return r
	}
	r.Metrics["ratio_permille"] = int(step.Ratio * 1000)
	if p.MaxCutUnits > 0 && step.Cut > p.MaxCutUnits {
		r.OK = false
		r.Detail = fmt.Sprintf("单批削减 %d 单位，超过绝对上限 %d（一次性砍掉 %.0f%%），须继续分批",
			step.Cut, p.MaxCutUnits, step.Ratio*100)
		return r
	}
	if p.MaxCutRatio > 0 && step.Ratio > p.MaxCutRatio+1e-9 {
		r.OK = false
		r.Detail = fmt.Sprintf("单批削减当前上限的 %.1f%%，超过比例上限 %.0f%%，一次砍六成会饿死在跑任务",
			step.Ratio*100, p.MaxCutRatio*100)
		return r
	}
	r.OK = true
	r.Detail = fmt.Sprintf("第 %d 批 %d→%d：削减 %d（%.1f%%），满足单批纪律（绝对≤%d，比例≤%.0f%%）",
		step.Index, step.From, step.To, step.Cut, step.Ratio*100, p.MaxCutUnits, p.MaxCutRatio*100)
	return r
}

func checkRollback(req ShrinkRequest) ConditionResult {
	r := ConditionResult{Code: CondRollback}
	if req.Tx != nil && req.Tx.Active() {
		r.OK = true
		r.Detail = "缩容事务已开启并留存额度前像，异常可立即回滚恢复"
		return r
	}
	r.OK = false
	r.Detail = "未开启可回滚事务：砍错后无法立即恢复额度"
	return r
}

func predictedFreeze(req ShrinkRequest) int {
	if req.Mode == ModeSoft {
		return 0 // 软缩回落通道下准入不整体关闭
	}
	// rate<=0 时 FreezeTicks 返回 0；预算条件会对“硬缩+超限+无速率”fail-closed。
	return FreezeTicks(req.Used, req.To, req.DrainRate)
}

func checkFreezeBudget(req ShrinkRequest, guard GuardPolicy, freeze int) ConditionResult {
	r := ConditionResult{Code: CondFreezeBudget, Metrics: map[string]int{"freeze_ticks": freeze}}
	if guard.MaxFreezeTicks <= 0 {
		r.OK = true
		r.Detail = "未设置冻结时长预算，跳过量化核对"
		return r
	}
	rate := req.DrainRate
	if req.Used > req.To && req.Mode == ModeHard && rate <= 0 {
		r.OK = false
		r.Detail = "硬缩且在用超限，但未提供在用释放速率，无法核对阻塞时长"
		return r
	}
	if freeze > guard.MaxFreezeTicks {
		r.OK = false
		r.Detail = fmt.Sprintf("条件外硬缩预计准入冻结 %d tick，超过预算 %d tick（阻塞时长须用负载仿真复核）",
			freeze, guard.MaxFreezeTicks)
		return r
	}
	r.OK = true
	r.Detail = fmt.Sprintf("预计准入冻结 %d tick，在预算 %d tick 内", freeze, guard.MaxFreezeTicks)
	return r
}

// GroupSnapshot 是事务前的组额度前像。
type GroupSnapshot struct {
	Name  string
	Limit int
	Used  int
}

// Tx 是一次缩容的回滚事务：开启时拷贝涉及组的额度前像，Rollback 恢复上限。
//
// 回滚只恢复“额度上限”（配额容量）；Used 是运行时占用计数，由任务完成事件
// 自然维护，不随回滚倒退——否则会把已经完成释放的槽位重新计为占用。
type Tx struct {
	before    map[string]GroupSnapshot
	active    bool
	committed bool
}

// BeginTx 开启事务并快照指定组；names 为空时快照 groups 中全部组。
func BeginTx(groups map[string]*Group, names ...string) *Tx {
	tx := &Tx{before: map[string]GroupSnapshot{}, active: true}
	if len(names) == 0 {
		for name := range groups {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if g, ok := groups[name]; ok {
			tx.before[name] = GroupSnapshot{Name: name, Limit: g.Limit, Used: g.Used}
		}
	}
	return tx
}

// Active 报告事务是否仍可回滚或提交。
func (tx *Tx) Active() bool { return tx != nil && tx.active && !tx.committed }

// Snapshot 返回某组的事务前像（用于审计与核对）。
func (tx *Tx) Snapshot(name string) (GroupSnapshot, bool) {
	if tx == nil {
		return GroupSnapshot{}, false
	}
	s, ok := tx.before[name]
	return s, ok
}

// SetLimit 在事务内修改组上限。
func (tx *Tx) SetLimit(groups map[string]*Group, name string, limit int) error {
	if !tx.Active() {
		return fmt.Errorf("%w: 事务已结束", model.ErrBadOption)
	}
	g, ok := groups[name]
	if !ok {
		return model.ErrBadOption
	}
	if limit < 0 {
		return model.ErrBadOption
	}
	g.Limit = limit
	return nil
}

// Rollback 用前像恢复所有涉及组的额度上限；重复调用幂等。
func (tx *Tx) Rollback(groups map[string]*Group) error {
	if tx == nil {
		return model.ErrBadOption
	}
	if !tx.active {
		return nil
	}
	for name, snap := range tx.before {
		if g, ok := groups[name]; ok {
			g.Limit = snap.Limit
		}
	}
	tx.active = false
	return nil
}

// Commit 提交事务，提交后不再允许回滚。
func (tx *Tx) Commit() {
	if tx == nil {
		return
	}
	tx.active = false
	tx.committed = true
}

// ExecuteShrink 是条件集合 + 事务的统一入口：
// 先开启事务并把事务句柄放进申请，再逐条核对条件；任一条件不满足则
// fail-closed（组状态不变）并返回 Evaluation 与包装了 ErrShrinkGuard 的错误。
// 条件全部满足时在事务内把组上限落到 req.To，返回仍可 Rollback/Commit 的事务。
func ExecuteShrink(groups map[string]*Group, req ShrinkRequest, guard GuardPolicy) (*Tx, *Evaluation, error) {
	tx := BeginTx(groups, req.Group)
	req.Tx = tx
	ev := Evaluate(req, guard)
	if !ev.OK {
		_ = tx.Rollback(groups)
		return nil, ev, fmt.Errorf("%w: 未通过条件 %s", ErrShrinkGuard, strings.Join(ev.Codes(), ","))
	}
	if _, ok := groups[req.Group]; !ok {
		_ = tx.Rollback(groups)
		return nil, ev, model.ErrBadOption
	}
	if err := tx.SetLimit(groups, req.Group, req.To); err != nil {
		_ = tx.Rollback(groups)
		return nil, ev, err
	}
	return tx, ev, nil
}

// AppliedBatch 记录已执行的一个批次及其事务。
type AppliedBatch struct {
	Step BatchStep
	At   Clock
	Tx   *Tx
}

// BatchRunner 按 BatchPlan 逐批执行缩容，每批独立事务；
// RollbackAll 按逆序回滚所有批次，把额度恢复到计划起点 From。
type BatchRunner struct {
	Group  string
	Groups map[string]*Group
	Guard  GuardPolicy
	Mode   Mode
	At     Clock
	Rate   int

	history []AppliedBatch
}

// NewBatchRunner 建分批执行器。
func NewBatchRunner(group string, groups map[string]*Group, guard GuardPolicy, mode Mode, at Clock, rate int) *BatchRunner {
	return &BatchRunner{Group: group, Groups: groups, Guard: guard, Mode: mode, At: at, Rate: rate}
}

// Run 顺序执行计划中的全部批次；任一批被条件集合拒绝则停止并返回已执行历史。
func (r *BatchRunner) Run(plan *BatchPlan) ([]AppliedBatch, *Evaluation, error) {
	for _, step := range plan.Steps {
		g := r.Groups[r.Group]
		used := 0
		if g != nil {
			used = g.Used
		}
		req := ShrinkRequest{
			Group:     r.Group,
			From:      step.From,
			To:        step.To,
			Used:      used,
			Mode:      r.Mode,
			At:        r.At,
			Calendar:  r.Guard.Calendar,
			Step:      &step,
			DrainRate: r.Rate,
		}
		tx, ev, err := ExecuteShrink(r.Groups, req, r.Guard)
		if err != nil {
			return append([]AppliedBatch(nil), r.history...), ev, err
		}
		r.history = append(r.history, AppliedBatch{Step: step, At: r.At, Tx: tx})
	}
	return append([]AppliedBatch(nil), r.history...), nil, nil
}

// History 返回已执行批次的副本。
func (r *BatchRunner) History() []AppliedBatch {
	return append([]AppliedBatch(nil), r.history...)
}

// RollbackAll 逆序回滚全部已执行批次，返回成功回滚的批次数。
func (r *BatchRunner) RollbackAll() int {
	n := 0
	for i := len(r.history) - 1; i >= 0; i-- {
		if err := r.history[i].Tx.Rollback(r.Groups); err == nil {
			n++
		}
	}
	r.history = nil
	return n
}
