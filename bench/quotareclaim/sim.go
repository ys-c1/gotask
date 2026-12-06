// Command quotareclaim 是“批量借调实时组配额 / 回收时机”的确定性核对实验。
//
// 它用同一个确定性事件轨迹驱动两版回收策略，所有额度记账都走
// internal/quota 的真实代码：
//
//   - immediate（立即归还版 = 条件缺失的现网行为）：
//     批量作业回调完成当 tick，直接调用种子实现 quota.Reclaim，
//     stillRunning 取当时唯一可得的运行信号（实时组仍在跑=true）；
//     旧实现按 f.Used-f.Limit 钳制回收量，且没有借调台账/租约，
//     被钳掉的残量此后再无回收时序 -> 实时组额度被长期抽走。
//
//   - conditional（条件集合版）：
//     quota.Manager 登记带 TTL 的借调，逐 tick Sweep；
//     仅当 C_idle（借入方在途占用归零）或 C_lease（now>=Deadline）才冲正。
//
// 另有 stuck 场景：借入方卡死、永不释放，核对租约到期强制回收是否堵住永久外流。
//
// 记账纪律：只有准入成功的实时尝试才占用 slot，并在 Tick+Svc 当 tick 初释放；
// 被打回的尝试不产生释放。全部数字可逐 tick 复算（无随机数）。
//
// 运行：go run ./bench/quotareclaim
// 断言：go test ./bench/quotareclaim   （sim_test.go 冻结并核对头条数字）
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gotask/internal/quota"
)

// RTAttempt 是一次实时组准入尝试：在 Tick 发起，若准入成功则占用 1 个 slot 持续 Svc tick。
type RTAttempt struct {
	Idx  int `json:"idx"`
	Tick int `json:"tick"`
	Svc  int `json:"svc"`
}

// 锚定轨迹的结构常量（与事故叙述同构，冻结后由 sim_test 断言）。
const (
	tracePhaseAEnd  = 20                                                             // 前 20 次匀速尝试：tick 1..20，svc=2（借调窗口内）
	traceBurstSvc   = 10                                                             // 突发簇内尝试的服务时长
	traceBgSvc      = 1                                                              // 背景尝试服务时长
	traceBurstSize  = 4                                                              // 每个突发簇 4 次同 tick 尝试
	traceBurstCount = 7                                                              // 7 个突发簇 -> 条件缺失基线下每簇溢出 2 次 = 14
	traceBgCount    = 52                                                             // 背景尝试 52 次
	traceTotal      = tracePhaseAEnd + traceBurstCount*traceBurstSize + traceBgCount // 100
)

var burstTicks = []int{30, 45, 60, 75, 90, 105, 118}

// backgroundTicks 是突发占用窗口之外的安全间隙 tick（每 tick 至多 2 次、svc=1）。
var backgroundTicks = []int{
	25, 26, 27, 28, 29, // 5
	40, 41, 42, 43, 44, // 10
	55, 56, 57, 58, 59, // 15
	70, 71, 72, 73, 74, // 20
	85, 86, 87, 88, 89, // 25
	100, // 26（每个 tick 放 2 次 -> 前 26 个间隙 tick 共 52 次）
}

// traceSpec 描述一条确定性实时尝试轨迹的结构。
type traceSpec struct {
	PhaseAN    int   // 早期匀速尝试数：tick 1..PhaseAN，svc=2
	BurstTicks []int // 突发簇所在 tick（簇间需大于 burstSvc 以免残留）
	BurstSize  int   // 每簇同 tick 尝试数
	BurstSvc   int   // 突发尝试服务时长
	BGTicks    []int // 背景短尝试所在 tick（每 tick 2 次、svc=1，须落在突发窗口外）
}

// canonicalSpec 是锚定事故的冻结轨迹：100 次尝试。
func canonicalSpec() traceSpec {
	return traceSpec{
		PhaseAN:    tracePhaseAEnd,
		BurstTicks: append([]int(nil), burstTicks...),
		BurstSize:  traceBurstSize,
		BurstSvc:   traceBurstSvc,
		BGTicks:    append([]int(nil), backgroundTicks...),
	}
}

// buildTrace 按规格构造轨迹并按 (tick, 到达序) 编号。
func buildTrace(s traceSpec) []RTAttempt {
	var tr []RTAttempt
	for t := 1; t <= s.PhaseAN; t++ {
		tr = append(tr, RTAttempt{Tick: t, Svc: 2})
	}
	for _, b := range s.BurstTicks {
		for k := 0; k < s.BurstSize; k++ {
			tr = append(tr, RTAttempt{Tick: b, Svc: s.BurstSvc})
		}
	}
	for _, t := range s.BGTicks {
		tr = append(tr, RTAttempt{Tick: t, Svc: traceBgSvc}, RTAttempt{Tick: t, Svc: traceBgSvc})
	}
	sort.SliceStable(tr, func(i, j int) bool {
		if tr[i].Tick != tr[j].Tick {
			return tr[i].Tick < tr[j].Tick
		}
		// 同 tick 保持追加顺序（突发内按构造序）。
		return false
	})
	for i := range tr {
		tr[i].Idx = i
	}
	return tr
}

// buildIncidentTrace 构造锚定事故的 100 次实时尝试轨迹（canonicalSpec 的便捷入口）。
func buildIncidentTrace() []RTAttempt {
	tr := buildTrace(canonicalSpec())
	if len(tr) != traceTotal {
		panic(fmt.Sprintf("轨迹长度应为 %d，实为 %d", traceTotal, len(tr)))
	}
	return tr
}

// ---------- 场景配置 ----------

type Config struct {
	Horizon    int
	RTLimit    int // 实时组上限
	RTBase     int // 实时组长驻任务占用（全区间不释放 = “实时组仍在跑”）
	BatchLimit int // 批量组自有上限
	Borrow     int // 借调量（事故中 = RTLimit/2）
	TTL        int // 租约长度
	JobEnd     int // 批量作业回调完成 tick（早于 worker 真正空闲）
	DrainStep  int // 每个 drain tick 释放的借入 slot 数
	DrainTicks int // drain 持续 tick 数（JobEnd+1 .. JobEnd+DrainTicks）
}

func canonicalConfig() Config {
	return Config{
		Horizon:    120,
		RTLimit:    40,
		RTBase:     18, // 长驻 18；借调 20 = 上限一半；借后 rt.Used=38，短时准入余量 2
		BatchLimit: 100,
		Borrow:     20,
		TTL:        60, // 健康 episode 在 t=24 空闲回收，租约不触发
		JobEnd:     20, // 批量作业回调“完成”
		DrainStep:  5,  // 20 个借入 slot 分 4 个 tick 排空
		DrainTicks: 4,  // t=21..24 释放，t=24 末借入在途归零
	}
}

// batchDrain 返回每个 drain tick 释放的批量借入 slot 数。
func batchDrain(cfg Config) map[int]int {
	m := map[int]int{}
	remaining := cfg.Borrow
	for k := 1; k <= cfg.DrainTicks && remaining > 0; k++ {
		t := cfg.JobEnd + k
		n := minInt(cfg.DrainStep, remaining)
		m[t] = n
		remaining -= n
	}
	return m
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---------- 事件与报告 ----------

type RejectEvent struct {
	Idx    int    `json:"idx"`
	Tick   int    `json:"tick"`
	Svc    int    `json:"svc"`
	RTUsed int    `json:"rt_used"`
	RTFree int    `json:"rt_free"`
	Kind   string `json:"kind"` // phase-a / burst / background
}

type TickRow struct {
	Tick       int    `json:"tick"`
	RTUsed     int    `json:"rt_used"`
	RTLimit    int    `json:"rt_limit"`
	BatchLimit int    `json:"batch_limit"`
	LoanFlight int    `json:"loan_inflight,omitempty"`
	Event      string `json:"event,omitempty"`
}

type PolicyReport struct {
	Policy        string        `json:"policy"`
	Rejects       []RejectEvent `json:"rejects"`
	RejectCount   int           `json:"reject_count"`
	Attempts      int           `json:"attempts"`
	RejectRatePct float64       `json:"reject_rate_pct"`
	ReclaimTick   int           `json:"reclaim_tick"`
	ReclaimAmount int           `json:"reclaim_amount"`
	ReclaimReason string        `json:"reclaim_reason"`
	Forced        bool          `json:"forced"`
	RTUsedEnd     int           `json:"rt_used_end"`
	RTFreeEnd     int           `json:"rt_free_end"`
	LoanLeak      int           `json:"loan_leak"` // 实验结束仍压在实时组台账上的借调残量
	Ticks         []TickRow     `json:"ticks,omitempty"`
}

type StuckReport struct {
	ConditionalRejects   int `json:"conditional_rejects"`
	NaiveRejects         int `json:"naive_rejects"`
	ForceTick            int `json:"force_tick"`
	ConditionalRTUsedEnd int `json:"conditional_rt_used_end"`
	NaiveRTUsedEnd       int `json:"naive_rt_used_end"`
	ConditionalLeak      int `json:"conditional_loan_leak"`
	NaiveLeak            int `json:"naive_loan_leak"`
}

type ScenarioReport struct {
	Name        string        `json:"name"`
	Config      Config        `json:"config"`
	Trace       []RTAttempt   `json:"trace"`
	Immediate   *PolicyReport `json:"immediate"`
	Conditional *PolicyReport `json:"conditional"`
	Stuck       *StuckReport  `json:"stuck"`
}

func runIncident(cfg Config) *ScenarioReport {
	trace := buildIncidentTrace()
	rep := &ScenarioReport{Name: "incident-immediate-vs-conditional", Config: cfg, Trace: trace}
	rep.Immediate, rep.Conditional = runPair(cfg, trace)
	rep.Stuck = runStuck(cfg)
	return rep
}

// runPair 在同一配置与轨迹上跑两版回收策略。
func runPair(cfg Config, trace []RTAttempt) (*PolicyReport, *PolicyReport) {
	return runImmediate(cfg, trace), runConditional(cfg, trace)
}

// sweepRow 是敏感性网格的一行。
type sweepRow struct {
	Name        string
	Attempts    int
	Immediate   int
	Conditional int
}

// runSweep 用若干确定性轨迹/负载变体核对结论的稳健性：
// 条件集合版的打回数始终不高于条件缺失基线（头条锚定行为 canonical 行）。
func runSweep() []sweepRow {
	cfg := canonicalConfig()
	rows := []sweepRow{}

	add := func(name string, spec traceSpec, cfgOver func(*Config)) {
		c := cfg
		if cfgOver != nil {
			cfgOver(&c)
		}
		tr := buildTrace(spec)
		im, co := runPair(c, tr)
		rows = append(rows, sweepRow{Name: name, Attempts: len(tr), Immediate: im.RejectCount, Conditional: co.RejectCount})
	}

	// V0 锚定轨迹。
	add("V0 锚定: 7簇×4 + 52背景 (RTBase=18)", canonicalSpec(), nil)
	// V1 突发更少更稀：4 簇×4。
	add("V1 4簇×4 稀疏突发", traceSpec{
		PhaseAN: 20, BurstTicks: []int{30, 50, 70, 90}, BurstSize: 4, BurstSvc: 10,
		BGTicks: []int{25, 26, 40, 41, 60, 61, 80, 81},
	}, nil)
	// V2 突发更大：5 簇×6（基线每簇溢出 4）。
	add("V2 5簇×6 大突发", traceSpec{
		PhaseAN: 20, BurstTicks: []int{30, 48, 66, 84, 102}, BurstSize: 6, BurstSvc: 10,
		BGTicks: []int{25, 26, 40, 41, 58, 59, 76, 77, 94, 95},
	}, nil)
	// V3 实时长驻更高（RTBase=19，借后余量 1）：压力更大。
	spec3 := canonicalSpec()
	add("V3 锚定轨迹但 RTBase=19", spec3, func(c *Config) { c.RTBase = 19 })
	// V4 实时长驻更低（RTBase=16，借后余量 4）：突发恰好被吸收。
	add("V4 锚定轨迹但 RTBase=16", canonicalSpec(), func(c *Config) { c.RTBase = 16 })
	return rows
}

func printSweep(rows []sweepRow) {
	line := func(s string) { fmt.Println(s) }
	line("------------------------------------------------------------------------")
	line("敏感性网格（同一套真实台账代码；计数为各轨迹上的实时打回次数）：")
	fmt.Printf("%-34s | %8s | %10s | %10s\n", "变体", "尝试数", "立即归还", "条件集合")
	line("------------------------------------+----------+------------+----------")
	for _, r := range rows {
		fmt.Printf("%-34s | %8d | %10d | %10d\n", r.Name, r.Attempts, r.Immediate, r.Conditional)
	}
}

func attemptKind(a RTAttempt) string {
	switch {
	case a.Tick <= tracePhaseAEnd:
		return "phase-a"
	case isBurstTick(a.Tick):
		return "burst"
	default:
		return "background"
	}
}

func isBurstTick(t int) bool {
	for _, b := range burstTicks {
		if b == t {
			return true
		}
	}
	return false
}

func indexAttempts(trace []RTAttempt) map[int][]RTAttempt {
	byTick := map[int][]RTAttempt{}
	for _, a := range trace {
		byTick[a.Tick] = append(byTick[a.Tick], a)
	}
	return byTick
}

// runImmediate 是条件缺失基线：t=JobEnd 调一次旧 Reclaim（stillRunning=true），
// 之后无台账、无租约、无任何回收时序。
func runImmediate(cfg Config, trace []RTAttempt) *PolicyReport {
	g := map[string]*quota.Group{
		"rt":    {Name: "rt", Limit: cfg.RTLimit, Used: cfg.RTBase},
		"batch": {Name: "batch", Limit: cfg.BatchLimit, Used: 0},
	}
	if n, err := quota.TryBorrow(g, "rt", "batch", cfg.Borrow); err != nil || n != cfg.Borrow {
		panic(fmt.Sprintf("基线借调失败 n=%d err=%v", n, err))
	}
	drain := batchDrain(cfg)
	byTick := indexAttempts(trace)

	pr := &PolicyReport{Policy: "immediate-legacy-reclaim", Attempts: len(trace), ReclaimTick: -1}
	releasesAt := map[int]int{} // 仅登记准入成功的 RT slot 释放
	reclaimed := 0
	for t := 1; t <= cfg.Horizon; t++ {
		row := TickRow{Tick: t, RTUsed: g["rt"].Used, RTLimit: g["rt"].Limit, BatchLimit: g["batch"].Limit}

		if n := releasesAt[t]; n > 0 {
			quota.ReleaseUsed(g["rt"], n)
		}
		if n := drain[t]; n > 0 {
			quota.ReleaseUsed(g["batch"], n)
			row.Event = fmt.Sprintf("batch-drain-release-%d", n)
		}

		for _, a := range byTick[t] {
			if quota.Admit(g["rt"], 1) {
				releasesAt[a.Tick+a.Svc]++
				continue
			}
			pr.Rejects = append(pr.Rejects, RejectEvent{
				Idx: a.Idx, Tick: a.Tick, Svc: a.Svc,
				RTUsed: g["rt"].Used, RTFree: quota.Free(g["rt"]), Kind: attemptKind(a),
			})
		}

		if t == cfg.JobEnd {
			n := quota.Reclaim(g, "rt", "batch", cfg.Borrow, true)
			reclaimed = n
			pr.ReclaimTick = t
			pr.ReclaimAmount = n
			pr.ReclaimReason = "legacy-stillRunning-clamp"
			row.Event = fmt.Sprintf("immediate-reclaim n=%d (clamped; spare=rt.Used-rt.Limit)", n)
		}

		row.RTUsed = g["rt"].Used
		row.BatchLimit = g["batch"].Limit
		pr.Ticks = append(pr.Ticks, row)
	}
	pr.RejectCount = len(pr.Rejects)
	pr.RejectRatePct = float64(pr.RejectCount) / float64(pr.Attempts) * 100
	pr.RTUsedEnd = g["rt"].Used
	pr.RTFreeEnd = quota.Free(g["rt"])
	pr.LoanLeak = cfg.Borrow - reclaimed
	return pr
}

// runConditional 是条件集合版：Manager 租约 + 在途占用 + 逐 tick Sweep。
func runConditional(cfg Config, trace []RTAttempt) *PolicyReport {
	g := map[string]*quota.Group{
		"rt":    {Name: "rt", Limit: cfg.RTLimit, Used: cfg.RTBase},
		"batch": {Name: "batch", Limit: cfg.BatchLimit, Used: 0},
	}
	mgr := quota.NewManager(g)
	loan, err := mgr.Borrow("loan-incident", "rt", "batch", cfg.Borrow, cfg.TTL, 0)
	if err != nil {
		panic(err)
	}
	if !quota.Admit(g["batch"], cfg.Borrow) {
		panic("批量组借调后扩容，应能容纳借入占用")
	}
	if err := mgr.Acquire(loan.ID, cfg.Borrow); err != nil {
		panic(err)
	}

	drain := batchDrain(cfg)
	byTick := indexAttempts(trace)

	pr := &PolicyReport{Policy: "conditional-idle-or-lease", Attempts: len(trace), ReclaimTick: -1}
	releasesAt := map[int]int{}
	for t := 1; t <= cfg.Horizon; t++ {
		row := TickRow{Tick: t, RTUsed: g["rt"].Used, RTLimit: g["rt"].Limit, BatchLimit: g["batch"].Limit}

		if n := releasesAt[t]; n > 0 {
			quota.ReleaseUsed(g["rt"], n)
		}
		if n := drain[t]; n > 0 {
			quota.ReleaseUsed(g["batch"], n)
			if err := mgr.Release(loan.ID, n); err != nil {
				panic(err)
			}
			row.Event = fmt.Sprintf("batch-drain-release-%d", n)
		}

		for _, a := range byTick[t] {
			if quota.Admit(g["rt"], 1) {
				releasesAt[a.Tick+a.Svc]++
				continue
			}
			pr.Rejects = append(pr.Rejects, RejectEvent{
				Idx: a.Idx, Tick: a.Tick, Svc: a.Svc,
				RTUsed: g["rt"].Used, RTFree: quota.Free(g["rt"]), Kind: attemptKind(a),
			})
		}

		for _, r := range mgr.Sweep(t) {
			pr.ReclaimTick = t
			pr.ReclaimAmount = r.Amount
			pr.ReclaimReason = string(r.Reason)
			pr.Forced = r.Forced
			row.Event = fmt.Sprintf("conditional-reclaim n=%d reason=%s forced=%v inflight=%d",
				r.Amount, r.Reason, r.Forced, r.InFlightAt)
		}

		row.RTUsed = g["rt"].Used
		row.BatchLimit = g["batch"].Limit
		row.LoanFlight = loan.InFlight
		pr.Ticks = append(pr.Ticks, row)
	}
	pr.RejectCount = len(pr.Rejects)
	pr.RejectRatePct = float64(pr.RejectCount) / float64(pr.Attempts) * 100
	pr.RTUsedEnd = g["rt"].Used
	pr.RTFreeEnd = quota.Free(g["rt"])
	if loan.State == quota.LoanActive {
		pr.LoanLeak = loan.Outstanding()
	}
	return pr
}

// runStuck 核对“借入方卡死”：80 次密集实时尝试（tick 1..80，svc=3），
// 批量 t=1 占用 20 后永不释放；区间延到 110 让所有短时 RT slot 释放，
// 从而期末 rt.Used 的差值就是借调残量。
func runStuck(cfg Config) *StuckReport {
	trace := make([]RTAttempt, 0, 80)
	for i := 0; i < 80; i++ {
		trace = append(trace, RTAttempt{Idx: i, Tick: i + 1, Svc: 3})
	}
	const stuckTTL = 30
	const endTick = 110

	// 版一：条件集合 + 租约到期强收。
	g1 := map[string]*quota.Group{
		"rt":    {Name: "rt", Limit: cfg.RTLimit, Used: cfg.RTBase},
		"batch": {Name: "batch", Limit: cfg.BatchLimit, Used: 0},
	}
	m1 := quota.NewManager(g1)
	l1, err := m1.Borrow("stuck", "rt", "batch", cfg.Borrow, stuckTTL, 0)
	if err != nil {
		panic(err)
	}
	if !quota.Admit(g1["batch"], cfg.Borrow) {
		panic("batch admit")
	}
	_ = m1.Acquire(l1.ID, cfg.Borrow)
	rel1 := map[int]int{}
	condRej, forceTick := 0, -1
	for t := 1; t <= endTick; t++ {
		if n := rel1[t]; n > 0 {
			quota.ReleaseUsed(g1["rt"], n)
		}
		for _, a := range trace {
			if a.Tick != t {
				continue
			}
			if quota.Admit(g1["rt"], 1) {
				rel1[a.Tick+a.Svc]++
			} else {
				condRej++
			}
		}
		if rs := m1.Sweep(t); len(rs) > 0 && forceTick < 0 {
			forceTick = t
		}
	}

	// 版二：无租约、无回收时序（旧系统 + 卡死借入方）：借调后永不归还。
	g2 := map[string]*quota.Group{
		"rt":    {Name: "rt", Limit: cfg.RTLimit, Used: cfg.RTBase},
		"batch": {Name: "batch", Limit: cfg.BatchLimit, Used: 0},
	}
	if _, err := quota.TryBorrow(g2, "rt", "batch", cfg.Borrow); err != nil {
		panic(err)
	}
	rel2 := map[int]int{}
	naiveRej := 0
	for t := 1; t <= endTick; t++ {
		if n := rel2[t]; n > 0 {
			quota.ReleaseUsed(g2["rt"], n)
		}
		for _, a := range trace {
			if a.Tick != t {
				continue
			}
			if quota.Admit(g2["rt"], 1) {
				rel2[a.Tick+a.Svc]++
			} else {
				naiveRej++
			}
		}
	}

	return &StuckReport{
		ConditionalRejects:   condRej,
		NaiveRejects:         naiveRej,
		ForceTick:            forceTick,
		ConditionalRTUsedEnd: g1["rt"].Used,
		NaiveRTUsedEnd:       g2["rt"].Used,
		ConditionalLeak:      l1.Outstanding(), // 强收后未结=0
		NaiveLeak:            cfg.Borrow,       // 从未冲正
	}
}

// ---------- 输出 ----------

func printComparison(rep *ScenarioReport) {
	im, co := rep.Immediate, rep.Conditional
	line := func(s string) { fmt.Println(s) }
	line("========================================================================")
	line("借调回收时机：立即归还（条件缺失） vs 条件集合（空闲 ∨ 租约到期）")
	line(fmt.Sprintf("场景: rt.Limit=%d rtBase=%d borrow=%d(=rt.Limit/2) TTL=%d jobEnd=%d drain=%d..%d 尝试=%d",
		rep.Config.RTLimit, rep.Config.RTBase, rep.Config.Borrow, rep.Config.TTL,
		rep.Config.JobEnd, rep.Config.JobEnd+1, rep.Config.JobEnd+rep.Config.DrainTicks, im.Attempts))
	line(fmt.Sprintf("轨迹: 20 早期匀速 + 7 突发簇×4(tick %v, svc=10) + 52 背景短尝试", burstTicks))
	line("------------------------------------------------------------------------")
	fmt.Printf("%-28s | %16s | %16s\n", "指标", "立即归还版(条件缺失)", "条件集合版")
	line("------------------------------+------------------+------------------")
	fmt.Printf("%-28s | %16d | %16d\n", "实时尝试总数", im.Attempts, co.Attempts)
	fmt.Printf("%-28s | %16d | %16d\n", "实时被打回次数", im.RejectCount, co.RejectCount)
	fmt.Printf("%-28s | %15.1f%% | %15.1f%%\n", "打回占比", im.RejectRatePct, co.RejectRatePct)
	fmt.Printf("%-28s | t=%-14d | t=%-14d\n", "回收发生时刻", im.ReclaimTick, co.ReclaimTick)
	fmt.Printf("%-28s | %16d | %16d\n", "本次回收量", im.ReclaimAmount, co.ReclaimAmount)
	fmt.Printf("%-28s | %16s | %16s\n", "回收触发原因", im.ReclaimReason, co.ReclaimReason)
	fmt.Printf("%-28s | %16s | %16s\n", "是否强制回收", "-", fmt.Sprintf("%v", co.Forced))
	fmt.Printf("%-28s | %16d | %16d\n", "实验末 rt.Used", im.RTUsedEnd, co.RTUsedEnd)
	fmt.Printf("%-28s | %16d | %16d\n", "借调残量(外流)", im.LoanLeak, co.LoanLeak)
	line("------------------------------------------------------------------------")
	line("立即归还版被打回明细：")
	for _, e := range im.Rejects {
		fmt.Printf("  tick=%3d idx=%3d kind=%-10s svc=%d rtUsed=%2d rtFree=%2d\n",
			e.Tick, e.Idx, e.Kind, e.Svc, e.RTUsed, e.RTFree)
	}
	if len(co.Rejects) > 0 {
		line("条件集合版被打回明细：")
		for _, e := range co.Rejects {
			fmt.Printf("  tick=%3d idx=%3d kind=%-10s svc=%d rtUsed=%2d rtFree=%2d\n",
				e.Tick, e.Idx, e.Kind, e.Svc, e.RTUsed, e.RTFree)
		}
	} else {
		line("条件集合版：100 次实时尝试全部准入，打回 0 次。")
	}
	if rep.Stuck != nil {
		s := rep.Stuck
		line("------------------------------------------------------------------------")
		line("卡死借入方（永不释放）+ 租约到期强制回收核对（80 次密集实时尝试）：")
		fmt.Printf("  条件集合版：t=%d 强制回收；实时打回 %d 次；期末 rt.Used=%d（应=基线 %d）；借调外流=%d\n",
			s.ForceTick, s.ConditionalRejects, s.ConditionalRTUsedEnd, rep.Config.RTBase, s.ConditionalLeak)
		fmt.Printf("  无租约版  ：无回收；实时打回 %d 次；期末 rt.Used=%d（应=基线+借调=%d）；借调外流=%d\n",
			s.NaiveRejects, s.NaiveRTUsedEnd, rep.Config.RTBase+rep.Config.Borrow, s.NaiveLeak)
	}
	line("========================================================================")
}

// writeArtifacts 把机器可读结果写到 artifacts/quota-reclaim/。
// 约定从仓库根运行 `go run ./bench/quotareclaim`（cwd 即仓库根）。
func writeArtifacts(rep *ScenarioReport) (string, error) {
	dir := filepath.Join("artifacts", "quota-reclaim")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "result.json"), b, 0o644); err != nil {
		return "", err
	}
	tp := filepath.Join(dir, "trace.jsonl")
	f, err := os.Create(tp)
	if err != nil {
		return "", err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range rep.Immediate.Ticks {
		if err := enc.Encode(map[string]any{"policy": "immediate", "row": row}); err != nil {
			return "", err
		}
	}
	for _, row := range rep.Conditional.Ticks {
		if err := enc.Encode(map[string]any{"policy": "conditional", "row": row}); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func main() {
	rep := runIncident(canonicalConfig())
	printComparison(rep)
	printSweep(runSweep())
	if dir, err := writeArtifacts(rep); err == nil {
		fmt.Printf("机器可读结果已写入: %s/result.json, %s/trace.jsonl\n", dir, dir)
	} else {
		fmt.Fprintf(os.Stderr, "写 artifacts 失败（不影响核对）: %v\n", err)
	}
	if rep.Immediate.RejectCount != 14 {
		fmt.Fprintf(os.Stderr, "头条核对失败：立即归还版打回 %d != 14\n", rep.Immediate.RejectCount)
		os.Exit(1)
	}
	if rep.Conditional.RejectCount != 0 {
		fmt.Fprintf(os.Stderr, "条件集合版应打回 0，实为 %d\n", rep.Conditional.RejectCount)
		os.Exit(1)
	}
	s := rep.Stuck
	if s.ForceTick != 30 || s.ConditionalLeak != 0 || s.ConditionalRTUsedEnd != rep.Config.RTBase {
		fmt.Fprintf(os.Stderr, "租约强收核对失败: %+v\n", s)
		os.Exit(1)
	}
	if s.NaiveLeak != rep.Config.Borrow || s.NaiveRTUsedEnd != rep.Config.RTBase+rep.Config.Borrow {
		fmt.Fprintf(os.Stderr, "无租约基线应保留全额外流: %+v\n", s)
		os.Exit(1)
	}
	fmt.Println("核对断言全部通过：立即归还=14/100 (14.0%)；条件集合=0/100；卡死场景 t=30 强收、外流=0，无租约版外流=20。")
}
