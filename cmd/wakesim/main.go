// Command wakesim 是回调唤醒去重的对照实验台。
//
// 它用固定种子生成确定性的回调流，在完全相同的输入上跑多种唤醒判定：
//   - 不去重版（收到即唤醒，复现事故）
//   - 七种键字段子集（核对缺哪个字段会怎样）
//   - 完整三元组键 CallbackID+TaskID+Attempt（修复版）
//
// 另含两个专项：
//   - missing：报文字段缺失时，严格拒绝 vs 旧版降级“收到即唤醒”的占比
//   - ttl：去重表有无过期，对“同一标识第二代回调”的影响
//
// 用法：
//
//	go run ./cmd/wakesim [--seed 20261207] [--out artifacts/wake-sim-results.json]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"text/tabwriter"

	"gotask/internal/wake"
)

// windowTTL 是对照流使用的去重窗口（逻辑时间单位）。
// 所有普通场景的投递时间跨度都远小于它，保证窗口因素不干扰键字段消融。
const windowTTL int64 = 1_000_000

// Delivery 是一条回调投递记录。Dup 是生成器标注的地面真相：
// 它是否为某条原始回调的重投副本（与原记录三元组完全相同）。
type Delivery struct {
	CB      string `json:"cb"`
	Task    string `json:"task"`
	Attempt int    `json:"attempt"`
	At      int64  `json:"at"`
	Group   string `json:"group"`
	Dup     bool   `json:"is_redelivery_copy"`
	// Missing 非空表示报文字段缺失："cb" | "task" | "attempt" | ""（齐全）。
	Missing string `json:"missing_field,omitempty"`
}

func (d Delivery) Callback() wake.Callback {
	return wake.Callback{ID: d.CB, TaskID: d.Task, Attempt: d.Attempt, At: d.At}
}

type policyDef struct {
	Slug    string
	Label   string
	Mask    wake.KeyField
	NoDedup bool
}

// maskPolicies 覆盖全部 7 种非空字段子集 + 不去重基线。
var maskPolicies = []policyDef{
	{Slug: "none", Label: "不去重：收到即唤醒（事故版）", NoDedup: true},
	{Slug: "cb", Label: "仅 CallbackID", Mask: wake.FieldCallbackID},
	{Slug: "task", Label: "仅 TaskID", Mask: wake.FieldTaskID},
	{Slug: "attempt", Label: "仅 Attempt", Mask: wake.FieldAttempt},
	{Slug: "cb-task", Label: "CallbackID+TaskID（缺 Attempt）", Mask: wake.FieldCallbackID | wake.FieldTaskID},
	{Slug: "cb-attempt", Label: "CallbackID+Attempt（缺 TaskID）", Mask: wake.FieldCallbackID | wake.FieldAttempt},
	{Slug: "task-attempt", Label: "TaskID+Attempt（缺 CallbackID）", Mask: wake.FieldTaskID | wake.FieldAttempt},
	{Slug: "full", Label: "CallbackID+TaskID+Attempt（完整键）", Mask: wake.AllFields},
}

// PolicyResult 是一个策略在一个场景上的计数与比率。
type PolicyResult struct {
	Slug            string         `json:"slug"`
	Label           string         `json:"label"`
	TTL             int64          `json:"ttl"`
	Arrivals        int            `json:"arrivals"`
	Genuine         int            `json:"genuine_callbacks"`
	Admitted        int            `json:"admitted_wakes"`
	DupAdmitted     int            `json:"duplicate_wakes"`
	DupRatio        float64        `json:"duplicate_processing_ratio"`
	RedeliveryTotal int            `json:"redelivery_copies_total"`
	SuppressedDup   int            `json:"suppressed_redeliveries"`
	FalseSwallow    int            `json:"false_swallowed_genuine"`
	SwallowRatio    float64        `json:"false_swallow_ratio"`
	BadRejected     int            `json:"malformed_rejected"`
	SwallowGroups   map[string]int `json:"false_swallow_by_group,omitempty"`
}

// Stratum 是缺字段专项里按缺失字段分层的统计。
type Stratum struct {
	Missing     string  `json:"missing_field"`
	Arrivals    int     `json:"arrivals"`
	Admitted    int     `json:"admitted"`
	DupAdmitted int     `json:"duplicate_wakes"`
	DupRatio    float64 `json:"duplicate_ratio_within_stratum"`
}

// ScenarioResult 是一个实验场景的完整结果。
type ScenarioResult struct {
	Slug     string         `json:"slug"`
	Name     string         `json:"name"`
	Desc     string         `json:"desc"`
	Arrivals int            `json:"arrivals"`
	Genuine  int            `json:"genuine_callbacks"`
	Redeliv  int            `json:"redelivery_copies"`
	Policies []PolicyResult `json:"policies"`
	Strata   []Stratum      `json:"missing_strata,omitempty"`
}

// Report 是整个实验的 JSON 报告。
type Report struct {
	Title     string           `json:"title"`
	Seed      int64            `json:"seed"`
	WindowTTL int64            `json:"window_ttl_units"`
	Scenarios []ScenarioResult `json:"scenarios"`
	Headline  map[string]any   `json:"headline"`
}

func pct(part, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(part) / float64(total)
}

func ratioRound(x float64) float64 { return float64(int(x*10000+0.5)) / 10000 }

// runMaskPolicy 在同一条流上运行一个键策略。
func runMaskPolicy(p policyDef, ds []Delivery, ttl int64) PolicyResult {
	pr := PolicyResult{
		Slug:          p.Slug,
		Label:         p.Label,
		TTL:           ttl,
		Arrivals:      len(ds),
		SwallowGroups: map[string]int{},
	}
	for _, d := range ds {
		if d.Dup {
			pr.RedeliveryTotal++
		} else {
			pr.Genuine++
		}
	}

	if p.NoDedup {
		for _, d := range ds {
			pr.Admitted++
			if d.Dup {
				pr.DupAdmitted++
			}
		}
	} else {
		tb, err := wake.NewTable(ttl)
		if err != nil {
			panic(err)
		}
		for _, d := range ds {
			key := wake.Key(d.Callback(), p.Mask)
			if tb.Admit(key, d.At) {
				pr.Admitted++
				if d.Dup {
					pr.DupAdmitted++
				}
			} else if d.Dup {
				pr.SuppressedDup++
			} else {
				pr.FalseSwallow++
				pr.SwallowGroups[d.Group]++
			}
		}
	}

	pr.DupRatio = ratioRound(pct(pr.DupAdmitted, pr.Admitted))
	pr.SwallowRatio = ratioRound(pct(pr.FalseSwallow, pr.Genuine))
	return pr
}

func runMaskMatrix(ds []Delivery, ttl int64) []PolicyResult {
	out := make([]PolicyResult, 0, len(maskPolicies))
	for _, p := range maskPolicies {
		out = append(out, runMaskPolicy(p, ds, ttl))
	}
	return out
}

// genIncident 复现事故现场：390 个等待槽各有一条真实回调，
// 其中 110 条被外部至少一次投递重投一次（三元组完全相同）。
//
//	重投副本 110 / 总投递 500 = 22.00%
func genIncident(seed int64) []Delivery {
	r := rand.New(rand.NewSource(seed))
	const tasks, dupTasks = 390, 110
	perm := r.Perm(tasks)
	dup := make(map[int]bool, dupTasks)
	for i := 0; i < dupTasks; i++ {
		dup[perm[i]] = true
	}

	var ds []Delivery
	clock := int64(0)
	for i := 0; i < tasks; i++ {
		clock += 100
		base := Delivery{
			CB:      fmt.Sprintf("CB-%06d", i+1),
			Task:    fmt.Sprintf("T%04d", i+1),
			Attempt: 1,
			At:      clock,
			Group:   "incident",
		}
		ds = append(ds, base)
		if dup[i] {
			clock += 5 + int64(r.Intn(15))
			ds = append(ds, Delivery{
				CB: base.CB, Task: base.Task, Attempt: base.Attempt,
				At: clock, Group: "redeliver", Dup: true,
			})
		}
	}
	return ds
}

// genAblation 构造键字段消融所需的身份复用模式：
//   - G0 plain       200 个普通槽，每槽 1 条唯一回调
//   - G1 redeliver   120 个槽，每槽 1 条原始 + 1 条完全相同重投
//   - G2 reuse-attempt 18 个任务各有 A1/A2 两次尝试，两次回调复用同一 CallbackID
//   - G3 reuse-task    16 个共享 CallbackID，每个标识被两个不同任务（同 Attempt）使用
//   - G4 multi-cb      20 个槽各收到两个不同 CallbackID（两个不同外部回调）
func genAblation() []Delivery {
	var ds []Delivery
	clock := int64(0)
	add := func(d Delivery) {
		if d.At == 0 {
			clock++
			d.At = clock
		} else {
			clock = d.At
		}
		ds = append(ds, d)
	}

	// G0
	for i := 1; i <= 200; i++ {
		add(Delivery{CB: fmt.Sprintf("P-%04d", i), Task: fmt.Sprintf("G0-T%04d", i), Attempt: 1, Group: "plain"})
	}
	// G1：原始 + 重投副本
	for i := 1; i <= 120; i++ {
		cb := fmt.Sprintf("R-%04d", i)
		tk := fmt.Sprintf("G1-T%04d", i)
		add(Delivery{CB: cb, Task: tk, Attempt: 1, Group: "redeliver-primary"})
		add(Delivery{CB: cb, Task: tk, Attempt: 1, Group: "redeliver", Dup: true})
	}
	// G2：同任务两次尝试复用同一回调标识
	for k := 1; k <= 18; k++ {
		cb := fmt.Sprintf("BIZ-RA-%02d", k)
		tk := fmt.Sprintf("G2-T%02d", k)
		add(Delivery{CB: cb, Task: tk, Attempt: 1, Group: "reuse-attempt"})
		add(Delivery{CB: cb, Task: tk, Attempt: 2, Group: "reuse-attempt"})
	}
	// G3：同一回调标识被两个不同任务使用（同尝试序号）
	for k := 1; k <= 16; k++ {
		cb := fmt.Sprintf("BIZ-RT-%02d", k)
		add(Delivery{CB: cb, Task: fmt.Sprintf("G3-A-%02d", k), Attempt: 1, Group: "reuse-task"})
		add(Delivery{CB: cb, Task: fmt.Sprintf("G3-B-%02d", k), Attempt: 1, Group: "reuse-task"})
	}
	// G4：同一等待槽位两个不同回调标识
	for k := 1; k <= 20; k++ {
		tk := fmt.Sprintf("G4-T%02d", k)
		add(Delivery{CB: fmt.Sprintf("MC1-%02d", k), Task: tk, Attempt: 1, Group: "multi-callback"})
		add(Delivery{CB: fmt.Sprintf("MC2-%02d", k), Task: tk, Attempt: 1, Group: "multi-callback"})
	}
	return ds
}

// genMissing 构造缺字段专项：100 个逻辑回调各重投一次（共 200 投递），
// 其中前 10 个缺 CallbackID、次 10 个缺 TaskID、再 10 个缺 Attempt，其余 70 齐全。
func genMissing() []Delivery {
	var ds []Delivery
	clock := int64(0)
	for g := 1; g <= 100; g++ {
		cb := fmt.Sprintf("M-%04d", g)
		tk := fmt.Sprintf("MT%04d", g)
		att := 1
		missing := "complete"
		switch {
		case g <= 10:
			cb = ""
			missing = "cb"
		case g <= 20:
			tk = ""
			missing = "task"
		case g <= 30:
			att = 0
			missing = "attempt"
		}
		clock++
		ds = append(ds, Delivery{CB: cb, Task: tk, Attempt: att, At: clock, Group: "missing-" + missing, Missing: missing})
		clock++
		ds = append(ds, Delivery{CB: cb, Task: tk, Attempt: att, At: clock, Group: "missing-" + missing, Dup: true, Missing: missing})
	}
	return ds
}

// runMissingScenario 跑缺字段专项的三种处置策略，并按缺失字段分层。
func runMissingScenario(ds []Delivery) ScenarioResult {
	sc := ScenarioResult{
		Slug:     "missing-fields",
		Name:     "报文字段缺失核对",
		Desc:     "100 个逻辑回调各重投一次；30 个回调缺必填字段。比较严格拒绝 / 缺字段降级收到即唤醒 / 不去重。",
		Arrivals: len(ds),
	}
	for _, d := range ds {
		if d.Dup {
			sc.Redeliv++
		} else {
			sc.Genuine++
		}
	}

	// 策略 1：完全不去重。
	sc.Policies = append(sc.Policies, runMaskPolicy(maskPolicies[0], ds, windowTTL))

	// 策略 2：严格模式——字段不全的回调在入表前拒绝（隔离+告警），齐全的走完整键。
	strict := PolicyResult{Slug: "strict-full", Label: "严格校验：缺字段拒绝隔离，齐全走完整键", TTL: windowTTL, Arrivals: len(ds)}
	strict.SwallowGroups = map[string]int{}
	tb, _ := wake.NewTable(windowTTL)
	for _, d := range ds {
		if err := d.Callback().Validate(); err != nil {
			strict.BadRejected++
			continue
		}
		if tb.Admit(d.Callback().FullKey(), d.At) {
			strict.Admitted++
			if d.Dup {
				strict.DupAdmitted++
			}
		} else if d.Dup {
			strict.SuppressedDup++
		} else {
			strict.FalseSwallow++
		}
	}
	strict.DupRatio = ratioRound(pct(strict.DupAdmitted, strict.Admitted))
	strict.SwallowRatio = ratioRound(pct(strict.FalseSwallow, sc.Genuine))
	sc.Policies = append(sc.Policies, strict)

	// 策略 3：旧版兼容降级——能校验通过的走完整键；缺字段的退回“收到即唤醒”。
	hybrid := PolicyResult{Slug: "hybrid-fallback", Label: "混合：齐全才去重，缺字段降级收到即唤醒（事故残留）", TTL: windowTTL, Arrivals: len(ds)}
	hybrid.SwallowGroups = map[string]int{}
	tb2, _ := wake.NewTable(windowTTL)
	strata := map[string]*Stratum{}
	for _, d := range ds {
		st := strata[d.Missing]
		if st == nil {
			st = &Stratum{Missing: d.Missing}
			strata[d.Missing] = st
		}
		st.Arrivals++

		if err := d.Callback().Validate(); err != nil {
			// 降级路径：不做任何去重，每条投递都唤醒。
			hybrid.Admitted++
			st.Admitted++
			if d.Dup {
				hybrid.DupAdmitted++
				st.DupAdmitted++
			}
			continue
		}
		if tb2.Admit(d.Callback().FullKey(), d.At) {
			hybrid.Admitted++
			st.Admitted++
			if d.Dup {
				hybrid.DupAdmitted++
				st.DupAdmitted++
			}
		} else if d.Dup {
			hybrid.SuppressedDup++
		} else {
			hybrid.FalseSwallow++
		}
	}
	hybrid.DupRatio = ratioRound(pct(hybrid.DupAdmitted, hybrid.Admitted))
	hybrid.SwallowRatio = ratioRound(pct(hybrid.FalseSwallow, sc.Genuine))
	sc.Policies = append(sc.Policies, hybrid)

	// 分层结果按固定顺序输出。
	for _, key := range []string{"complete", "cb", "task", "attempt"} {
		if st, ok := strata[key]; ok {
			st.DupRatio = ratioRound(pct(st.DupAdmitted, st.Admitted))
			sc.Strata = append(sc.Strata, *st)
		}
	}
	return sc
}

// genTTL 构造过期专项序列：同一标识 K 在 t=0 首达、t=10 重投、
// t=200 出现第二代同标识回调（真实的新唤醒）、t=210 是它的重投。
func genTTL() []Delivery {
	mk := func(at int64, dup bool, group string) Delivery {
		return Delivery{CB: "K-REUSE", Task: "T1", Attempt: 1, At: at, Group: group, Dup: dup}
	}
	return []Delivery{
		mk(0, false, "first-generation"),
		mk(10, true, "redeliver-within-window"),
		mk(200, false, "second-generation-same-id"),
		mk(210, true, "redeliver-of-second"),
	}
}

func buildReport(seed int64) Report {
	incident := ScenarioResult{
		Slug:     "incident",
		Name:     "事故复现：去重 vs 不去重",
		Desc:     "390 个等待槽各一条真实回调，110 条被重投一次；同一条流跑全部判定策略。",
		Arrivals: 500, Genuine: 390, Redeliv: 110,
		Policies: runMaskMatrix(genIncident(seed), windowTTL),
	}
	ablDS := genAblation()
	ablation := ScenarioResult{
		Slug:     "field-ablation",
		Name:     "唤醒键字段消融（身份复用模式）",
		Desc:     "注入跨尝试/跨任务/同槽多回调的标识复用，核对每种缺字段键的误吞。",
		Arrivals: len(ablDS),
		Genuine:  countGenuine(ablDS),
		Redeliv:  countDup(ablDS),
		Policies: runMaskMatrix(ablDS, windowTTL),
	}
	missing := runMissingScenario(genMissing())

	ttlDS := genTTL()
	ttl := ScenarioResult{
		Slug:     "ttl-expiry",
		Name:     "去重表过期核对",
		Desc:     "同一标识在窗口内重投、窗口外出现第二代回调；对比 TTL=100 与永不过期。",
		Arrivals: len(ttlDS), Genuine: countGenuine(ttlDS), Redeliv: countDup(ttlDS),
		Policies: []PolicyResult{
			runMaskPolicy(policyDef{Slug: "ttl-100", Label: "TTL=100（窗口外可复用）", Mask: wake.AllFields}, ttlDS, 100),
			runMaskPolicy(policyDef{Slug: "permanent", Label: "永不过期（等价无 TTL 去重表）", Mask: wake.AllFields}, ttlDS, 1_000_000_000),
		},
	}

	rep := Report{
		Title:     "回调唤醒幂等去重对照实验",
		Seed:      seed,
		WindowTTL: windowTTL,
		Scenarios: []ScenarioResult{incident, ablation, missing, ttl},
	}
	rep.Headline = map[string]any{
		"incident_no_dedup_dup_ratio": findPolicy(incident, "none").DupRatio,
		"incident_full_key_dup_ratio": findPolicy(incident, "full").DupRatio,
		"missing_hybrid_dup_ratio":    findPolicy(missing, "hybrid-fallback").DupRatio,
		"missing_strict_dup_ratio":    findPolicy(missing, "strict-full").DupRatio,
		"ttl_permanent_false_swallow": findPolicy(ttl, "permanent").FalseSwallow,
		"ttl_window_false_swallow":    findPolicy(ttl, "ttl-100").FalseSwallow,
	}
	return rep
}

func countGenuine(ds []Delivery) int {
	n := 0
	for _, d := range ds {
		if !d.Dup {
			n++
		}
	}
	return n
}

func countDup(ds []Delivery) int {
	n := 0
	for _, d := range ds {
		if d.Dup {
			n++
		}
	}
	return n
}

func findPolicy(sc ScenarioResult, slug string) PolicyResult {
	for _, p := range sc.Policies {
		if p.Slug == slug {
			return p
		}
	}
	return PolicyResult{}
}

func printConsole(rep Report) {
	for _, sc := range rep.Scenarios {
		fmt.Printf("\n=== [%s] %s ===\n", sc.Slug, sc.Name)
		fmt.Printf("说明：%s\n", sc.Desc)
		fmt.Printf("投递 %d，真实回调 %d，重投副本 %d\n", sc.Arrivals, sc.Genuine, sc.Redeliv)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "策略\t放行唤醒\t重复唤醒\t重复占比\t压制重投\t误吞真实\t误吞占比")
		for _, p := range sc.Policies {
			fmt.Fprintf(w, "%s\t%d\t%d\t%.2f%%\t%d\t%d\t%.2f%%\n",
				p.Label, p.Admitted, p.DupAdmitted, p.DupRatio*100,
				p.SuppressedDup, p.FalseSwallow, p.SwallowRatio*100)
		}
		w.Flush()
		for _, st := range sc.Strata {
			fmt.Printf("  分层 missing=%-8s 投递=%-3d 放行=%-3d 重复唤醒=%-3d 层内重复占比=%.2f%%\n",
				st.Missing, st.Arrivals, st.Admitted, st.DupAdmitted, st.DupRatio*100)
		}
	}
	fmt.Println("\n=== 头条数字 ===")
	for k, v := range rep.Headline {
		fmt.Printf("  %s = %v\n", k, v)
	}
}

func writeJSON(path string, rep Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func main() {
	seed := flag.Int64("seed", 20261207, "随机种子（事故场景选哪些任务被重投）")
	out := flag.String("out", "", "把 JSON 结果写入该路径（如 artifacts/wake-sim-results.json）")
	flag.Parse()

	rep := buildReport(*seed)
	printConsole(rep)
	if *out != "" {
		if err := writeJSON(*out, rep); err != nil {
			fmt.Fprintln(os.Stderr, "写结果失败：", err)
			os.Exit(1)
		}
		fmt.Printf("\nJSON 已写入 %s\n", *out)
	}
}
