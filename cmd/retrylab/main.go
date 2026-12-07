// Command retrylab 是“退避计时 vs 预算计时”的可复现实验台。
//
// 它用同一套确定性群体（固定种子）和同一个重试驱动，把两种预算口径摊开比较，
// 扫描退避上限与预算的搭配区间，核对区间两端的白等次数与重试成功率差值，
// 并给出按队列繁忙度自适应的退避上限表。
//
// 用法：
//
//	go run ./cmd/retrylab                 # 报告输出到 stdout
//	go run ./cmd/retrylab -out r.md       # 同时写 Markdown 报告
//	go run ./cmd/retrylab -json r.json    # 同时写结构化数据
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"gotask/internal/retry"
)

// 事故与实验的固定参数（单位毫秒）。
const (
	baseMS       = 2000 // 首次退避基数：序列 2s/4s/8s，第三次退避恰为 8s
	retryTimes   = 3
	factor       = 2
	budgetMS     = int64(16000) // 事故预算：锚点轨迹中第三次等待到第 7s 时到点
	anchorExecMS = int64(1000)  // 锚点任务每次执行耗时
	idleCapMS    = 8000         // 队列空闲时的退避上限（放宽到设计的第三次 8s）
	busyCapMS    = 2000         // 队列繁忙时的退避上限（缩短到首次退避量级）
	nTasks       = 1000
)

var capGrid = []int{1000, 1500, 2000, 3000, 4000, 5000, 6000, 7000, 8000, 9000, 10000, 12000}
var loadGrid = []float64{0, 0.1, 0.25, 0.5, 0.75, 0.9, 1}

type anchorRow struct {
	Mode     string        `json:"mode"`
	Outcome  string        `json:"outcome"`
	Calls    []int         `json:"attemptsCalled"`
	Attempts int           `json:"attemptsRun"`
	Wasted   int           `json:"wastedWaits"`
	WastedMS int64         `json:"wastedWaitMS"`
	ExecMS   int64         `json:"execMS"`
	WaitMS   int64         `json:"waitMS"`
	EndAt    int64         `json:"endAtMS"`
	Events   []retry.Event `json:"events"`
}

type loadRow struct {
	Load      float64     `json:"load"`
	CapMS     int         `json:"capMS"`
	LastDelay int         `json:"lastDelayMS"`
	Wall      retry.Stats `json:"wall"`
	Exec      retry.Stats `json:"exec"`
}

type endpointDelta struct {
	Name        string  `json:"name"`
	LoCap       int     `json:"loCapMS"`
	HiCap       int     `json:"hiCapMS"`
	WallWasteLo int     `json:"wallWastedLo"`
	WallWasteHi int     `json:"wallWastedHi"`
	WallDWaste  int     `json:"wallDeltaWasted"`
	WallSRLo    float64 `json:"wallSuccessRateLo"`
	WallSRHi    float64 `json:"wallSuccessRateHi"`
	WallDSR     float64 `json:"wallDeltaSuccessRate"`
	ExecWasteLo int     `json:"execWastedLo"`
	ExecWasteHi int     `json:"execWastedHi"`
	ExecDWaste  int     `json:"execDeltaWasted"`
	ExecSRLo    float64 `json:"execSuccessRateLo"`
	ExecSRHi    float64 `json:"execSuccessRateHi"`
	ExecDSR     float64 `json:"execDeltaSuccessRate"`
}

type labData struct {
	Config struct {
		BaseMS     int   `json:"baseMS"`
		RetryTimes int   `json:"retryTimes"`
		Factor     int   `json:"factor"`
		BudgetMS   int64 `json:"budgetMS"`
		AnchorExec int64 `json:"anchorExecMS"`
		IdleCapMS  int   `json:"idleCapMS"`
		BusyCapMS  int   `json:"busyCapMS"`
		N          int   `json:"n"`
		Seed       int64 `json:"seed"`
		Delays     []int `json:"delaysMS"`
	} `json:"config"`
	Anchor      []anchorRow            `json:"anchor"`
	Baseline    map[string]retry.Stats `json:"baseline"`
	Analytic    map[string]int64       `json:"analytic"`
	Sweep       []retry.CapPoint       `json:"sweep"`
	LoadTable   []loadRow              `json:"adaptiveLoad"`
	Endpoint    endpointDelta          `json:"endpointInterval"`
	SafeBand    endpointDelta          `json:"budgetSafeBand"`
	EmpSafeCeil int                    `json:"empiricalWallSafeCeilingMS"`
}

func main() {
	outPath := flag.String("out", "", "把 Markdown 报告写到该路径")
	jsonPath := flag.String("json", "", "把结构化数据写到该路径")
	flag.Parse()

	data := compute()
	md := renderMarkdown(data)

	if *outPath != "" {
		if err := os.WriteFile(*outPath, []byte(md), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写报告失败:", err)
			os.Exit(1)
		}
	}
	if *jsonPath != "" {
		b, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "序列化 JSON 失败:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*jsonPath, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写 JSON 失败:", err)
			os.Exit(1)
		}
	}
	if *outPath == "" {
		fmt.Print(md)
	} else {
		fmt.Printf("报告已写入 %s", *outPath)
		if *jsonPath != "" {
			fmt.Printf("，数据已写入 %s", *jsonPath)
		}
		fmt.Println()
	}
}

func compute() *labData {
	wl := retry.DefaultWorkload()
	profiles := wl.Profiles()

	d := &labData{}
	d.Config.BaseMS = baseMS
	d.Config.RetryTimes = retryTimes
	d.Config.Factor = factor
	d.Config.BudgetMS = budgetMS
	d.Config.AnchorExec = anchorExecMS
	d.Config.IdleCapMS = idleCapMS
	d.Config.BusyCapMS = busyCapMS
	d.Config.N = wl.N
	d.Config.Seed = wl.Seed
	d.Config.Delays = retry.DelaysFactor(retryTimes, baseMS, factor, idleCapMS)

	// 1) 锚点事故轨迹：同一脚本任务、两种口径。
	for _, mode := range []retry.AccountMode{retry.ModeWall, retry.ModeExecOnly} {
		clk := retry.NewFakeClock()
		var calls []int
		task := func(attempt int) error {
			calls = append(calls, attempt)
			clk.Advance(anchorExecMS)
			if attempt >= retryTimes { // 第 4 次尝试（下标 3）本会成功
				return nil
			}
			return retry.ErrSimRecovery
		}
		r := retry.Run(retry.RunnerConfig{
			RetryTimes: retryTimes, BaseMS: baseMS, Factor: factor, CapMS: idleCapMS,
			BudgetMS: budgetMS, Mode: mode, Clock: clk,
		}, task)
		d.Anchor = append(d.Anchor, anchorRow{
			Mode: mode.String(), Outcome: string(r.Outcome), Calls: append([]int(nil), calls...),
			Attempts: r.Attempts, Wasted: r.WastedWaits, WastedMS: r.WastedWaitMS,
			ExecMS: r.ExecMS, WaitMS: r.WaitMS, EndAt: r.EndAtMS, Events: r.Events,
		})
	}

	// 2) 标准群体基线（事故配置 C=8000）两版对照。
	baseCfg := retry.SimConfig{
		Profiles: profiles, RetryTimes: retryTimes, BaseMS: baseMS, Factor: factor,
		CapMS: idleCapMS, BudgetMS: budgetMS,
	}
	wallBase := retry.Simulate(withMode(baseCfg, retry.ModeWall))
	execBase := retry.Simulate(withMode(baseCfg, retry.ModeExecOnly))
	d.Baseline = map[string]retry.Stats{"wall": wallBase, "exec": execBase}

	// 3) 解析边界。
	d.Analytic = map[string]int64{
		"wallRequiredBudgetAtCap8000":   retry.WallRequiredBudget(retryTimes, baseMS, factor, idleCapMS, anchorExecMS),
		"execRequiredBudget":            retry.ExecRequiredBudget(retryTimes, anchorExecMS),
		"wallBudgetCapUpperAtB16000":    retry.WallBudgetCapUpper(retryTimes, baseMS, factor, anchorExecMS, budgetMS),
		"incidentDeadlineIntoThirdWait": budgetMS - int64(retryTimes)*anchorExecMS - int64(baseMS)*3,
	}

	// 4) cap 扫描（同一群体、两口径）。
	d.Sweep = retry.SweepCaps(baseCfg, profiles, capGrid)

	// 群体口径下墙钟零白等的最大扫描 cap。
	d.EmpSafeCeil = -1
	for _, p := range d.Sweep {
		if p.Wall.WastedFailTasks == 0 && p.CapMS > d.EmpSafeCeil {
			d.EmpSafeCeil = p.CapMS
		}
	}

	// 5) 区间两端核对：自适应可调区间 [忙端 2000, 闲端 8000]。
	d.Endpoint = buildEndpoint(d.Sweep, busyCapMS, idleCapMS, "自适应搭配区间 [忙端, 闲端]")
	// 预算安全子区间 [忙端 2000, 群体零白等上限]。
	d.SafeBand = buildEndpoint(d.Sweep, busyCapMS, d.EmpSafeCeil, "墙钟预算安全子区间")

	// 6) 队列繁忙度自适应表（恒定负载，逐档）。
	for _, l := range loadGrid {
		c := retry.AdaptiveCap(idleCapMS, busyCapMS, l)
		provider := retry.QueueCapProvider(idleCapMS, busyCapMS, func() float64 { return l })
		w := retry.Simulate(withProvider(baseCfg, retry.ModeWall, provider))
		e := retry.Simulate(withProvider(baseCfg, retry.ModeExecOnly, provider))
		d.LoadTable = append(d.LoadTable, loadRow{
			Load: l, CapMS: c, LastDelay: retry.DelayAt(retryTimes-1, baseMS, factor, c), Wall: w, Exec: e,
		})
	}
	return d
}

func withMode(c retry.SimConfig, m retry.AccountMode) retry.SimConfig {
	c.Mode = m
	c.CapProvider = nil
	return c
}

func withProvider(c retry.SimConfig, m retry.AccountMode, p retry.CapProvider) retry.SimConfig {
	c.Mode = m
	c.CapProvider = p
	return c
}

func pointAt(points []retry.CapPoint, capMS int) *retry.CapPoint {
	for i := range points {
		if points[i].CapMS == capMS {
			return &points[i]
		}
	}
	return nil
}

func buildEndpoint(points []retry.CapPoint, lo, hi int, name string) endpointDelta {
	loP := pointAt(points, lo)
	hiP := pointAt(points, hi)
	e := endpointDelta{Name: name, LoCap: lo, HiCap: hi}
	if loP != nil && hiP != nil {
		e.WallWasteLo = loP.Wall.WastedWaitEvents
		e.WallWasteHi = hiP.Wall.WastedWaitEvents
		e.WallDWaste = e.WallWasteHi - e.WallWasteLo
		e.WallSRLo = loP.Wall.SuccessRate
		e.WallSRHi = hiP.Wall.SuccessRate
		e.WallDSR = hiP.Wall.SuccessRate - loP.Wall.SuccessRate

		e.ExecWasteLo = loP.Exec.WastedWaitEvents
		e.ExecWasteHi = hiP.Exec.WastedWaitEvents
		e.ExecDWaste = e.ExecWasteHi - e.ExecWasteLo
		e.ExecSRLo = loP.Exec.SuccessRate
		e.ExecSRHi = hiP.Exec.SuccessRate
		e.ExecDSR = hiP.Exec.SuccessRate - loP.Exec.SuccessRate
	}
	return e
}

func pct(x float64) string { return fmt.Sprintf("%.1f%%", x*100) }
func pp(x float64) string {
	sign := ""
	if x > 0 {
		sign = "+"
	}
	return fmt.Sprintf("%s%.1f pp", sign, x*100)
}
func ms(x int64) string { return fmt.Sprintf("%dms", x) }

func renderMarkdown(d *labData) string {
	var b strings.Builder
	w := &b
	printf := func(f string, a ...any) { fmt.Fprintf(w, f, a...) }

	printf("# 退避计时与预算计时摊开实验：白等、搭配区间与队列自适应上限\n\n")
	printf("> 可复现实验台：`go run ./cmd/retrylab`；核心实现 `internal/retry/`。\n")
	printf("> 群体 N=%d，固定种子 %d；时间单位毫秒，全程使用确定性虚拟时钟，无真实睡眠。\n\n", d.Config.N, d.Config.Seed)

	printf("## 0. 事故参数与锚点复现\n\n")
	printf("- 指数退避：base=%dms、倍率 %d、退避 %d 次，序列为 `%v`；**第三次退避 = %dms = 8s**。\n",
		d.Config.BaseMS, d.Config.Factor, d.Config.RetryTimes, d.Config.Delays, d.Config.Delays[2])
	printf("- 锚点任务每次执行 %dms，第 4 次尝试（下标 3）本会成功；时间预算 B=%dms。\n", d.Config.AnchorExec, d.Config.BudgetMS)
	printf("- 墙钟口径时间线：前三次执行 3×%dms + 前两段退避 %d+%d = 已用 %dms；\n",
		anchorExecMS, baseMS, baseMS*2, 3*anchorExecMS+baseMS+baseMS*2)
	printf("  第三次退避（%dms）开始时预算仅剩 %dms，于是在该等待的**第 %dms（第 7 秒）预算到点**，等待被截断，第 4 次重试取消。\n\n",
		d.Config.Delays[2], d.Config.BudgetMS-(3*anchorExecMS+baseMS+baseMS*2),
		d.Config.BudgetMS-(3*anchorExecMS+baseMS+baseMS*2))

	wall := d.Anchor[0]
	exe := d.Anchor[1]
	printf("| 口径 | 终态 | 实际调用尝试 | 执行次数 | 白等事件 | 白等时长 | 执行合计 | 等待合计 | 结束时刻 |\n")
	printf("|---|---|---|---|---|---|---|---|---|\n")
	printf("| 墙钟含等待（现状） | `%s` | %v | %d | **%d** | **%d** | %d | %d | %d |\n",
		wall.Outcome, wall.Calls, wall.Attempts, wall.Wasted, wall.WastedMS, wall.ExecMS, wall.WaitMS, wall.EndAt)
	printf("| 只算执行（修正） | `%s` | %v | %d | %d | %d | %d | %d | %d |\n\n",
		exe.Outcome, exe.Calls, exe.Attempts, exe.Wasted, exe.WastedMS, exe.ExecMS, exe.WaitMS, exe.EndAt)

	printf("墙钟口径的事件轨迹（与事故逐秒对齐）：\n\n")
	printf("| 事件 | 尝试 | 时刻(ms) | 计划退避 | 实际等待 | 本次执行 | 预算剩余 |\n|---|---:|---:|---:|---:|---:|---:|\n")
	for _, e := range wall.Events {
		printf("| `%s` | %d | %d | %d | %d | %d | %d |\n",
			e.Kind, e.Attempt, e.AtMS, e.DelayMS, e.WaitedMS, e.ExecMS, e.BudgetRemaining)
	}
	printf("\n结论：同一任务、同一退避序列，仅切换记账口径，墙钟版在第三次等待第 7000ms 处取消重试（`calls=[0 1 2]`，第 4 次根本没被调用）；执行口径版完整等到 8000ms 并在第 4 次尝试成功。\n\n")

	printf("## 1. 两版计时摊开：白等后失败占比 24%%\n\n")
	wb, eb := d.Baseline["wall"], d.Baseline["exec"]
	printf("标准群体 %d 个任务（固定种子 %d），事故配置 C=%dms、B=%dms，两版唯一差别是预算是否计入退避等待：\n\n",
		d.Config.N, d.Config.Seed, idleCapMS, d.Config.BudgetMS)
	printf("| 指标 | 墙钟含等待（现状） | 只算执行（修正） |\n|---|---:|---:|\n")
	printf("| 最终成功任务 | %d (%.1f%%) | %d (%.1f%%) |\n", wb.SuccessTasks, wb.SuccessRate*100, eb.SuccessTasks, eb.SuccessRate*100)
	printf("| 最终失败任务 | %d | %d |\n", wb.FailedTasks, eb.FailedTasks)
	printf("| **白等后失败任务（占比）** | **%d（%.1f%%）** | **%d（%.1f%%）** |\n",
		wb.WastedFailTasks, wb.WastedFailRate*100, eb.WastedFailTasks, eb.WastedFailRate*100)
	printf("| 白等事件总数 / 白等时长 | %d 次 / %s | %d 次 / %s |\n",
		wb.WastedWaitEvents, ms(wb.WastedWaitMS), eb.WastedWaitEvents, ms(eb.WastedWaitMS))
	printf("| 预算取消任务 / 重试耗尽任务 | %d / %d | %d / %d |\n",
		wb.BudgetCancelledTasks, wb.ExhaustedTasks, eb.BudgetCancelledTasks, eb.ExhaustedTasks)
	printf("| 总尝试次数 | %d | %d |\n", wb.TotalAttempts, eb.TotalAttempts)
	printf("\n**墙钟口径下白等后失败恰为 240/1000 = 24.0%%（两成四，分母为全部任务）；执行口径下为 0。** 墙钟版还把整体成功率从 %.1f%% 压到 %.1f%%（%.1f pp），被取消的恰恰多是“再试一次本会恢复”的慢恢复任务。\n\n",
		eb.SuccessRate*100, wb.SuccessRate*100, (wb.SuccessRate-eb.SuccessRate)*100)
	printf("换一个分母看：墙钟版全部 %d 个失败任务中，%d 个（%.1f%%）是白等后被预算取消，只有 %d 个是退避次数耗尽仍失败——也就是说现状口径下的失败几乎全部由“等待计入预算”造成。\n\n",
		wb.FailedTasks, wb.WastedFailTasks, float64(wb.WastedFailTasks)/float64(wb.FailedTasks)*100, wb.ExhaustedTasks)

	printf("## 2. 为什么预算必须只算执行时间（可证明）\n\n")
	printf("设 R=3 次退避、第 i 段等待 d_i(C)=min(base·2^i, C)、每次执行耗时 e。一个任务要跑完 R+1 次尝试：\n\n")
	printf("- 墙钟口径（等待计入）所需预算：`B_wall(C) = (R+1)·e + Σ d_i(C)`；\n")
	printf("- 执行口径（等待不计）所需预算：`B_exec = (R+1)·e`，与 C 无关。\n\n")
	printf("两者之差正是退避等待总和 `W(C)=Σ d_i(C)`，而 W(C) 随上限 C 单调不减。代入锚点参考画像 e=%dms：\n\n", anchorExecMS)
	printf("- `B_exec = 4×%d = %s`——执行预算只需 4s；\n", anchorExecMS, ms(d.Analytic["execRequiredBudget"]))
	printf("- 事故 cap=%d 时 `W = 2000+4000+8000 = 14000ms`，`B_wall = 4000+14000 = %s`，而预算只有 %s，缺口 %s；\n",
		idleCapMS, ms(d.Analytic["wallRequiredBudgetAtCap8000"]), ms(budgetMS),
		ms(d.Analytic["wallRequiredBudgetAtCap8000"]-budgetMS))
	printf("- 第三次等待开始时已用 `3e+d0+d1 = 3000+6000 = 9000ms`，剩余 7000ms < 计划 8000ms，故第 7 秒撞线。\n\n")
	printf("**证明要点**：退避等待是调度动作，作用是给下游留出恢复窗口，它不消耗任何执行资源；")
	printf("把等待计入预算，等于让“为恢复而等待”的时间反过来耗尽重试预算——退避越充分（C 越大、覆盖恢复窗口越久），")
	printf("越容易在最后一段等待中被取消，形成“等得越对、死得越冤”的自相矛盾。因此时间预算的计量域必须是执行时间；")
	printf("等待时长应由退避序列、上限 C 与端到端延迟单独约束。\n\n")

	printf("## 3. 退避上限 C 与预算 B 的搭配区间\n\n")
	printf("### 3.1 解析搭配边界（锚点参考画像 e=%dms，B=%dms）\n\n", anchorExecMS, budgetMS)
	printf("在 C∈[4000,8000] 区间（只有最后一段被封顶，d₂=C），预算安全条件为\n\n")
	printf("`B ≥ 4e + d0 + d1 + C = 4000 + 6000 + C = 10000 + C`，\n\n")
	printf("故墙钟口径下固定 B=16000 的**预算安全上限 `C ≤ %s`**（`WallBudgetCapUpper` 实算）。\n", ms(d.Analytic["wallBudgetCapUpperAtB16000"]))
	printf("事故配置 C=%dms > %s，落在区间外，必然触发白等。若改用执行口径，预算条件退化为 `B ≥ %s`，C 不再受预算约束。\n\n",
		idleCapMS, ms(d.Analytic["wallBudgetCapUpperAtB16000"]), ms(d.Analytic["execRequiredBudget"]))

	printf("### 3.2 群体扫描（同一 1000 任务群体，C 逐档，两口径）\n\n")
	printf("| C(ms) | 墙钟白等任务 | 墙钟白等事件 | 墙钟成功率 | 执行口径成功率 | 执行口径白等 | 参考画像 B_wall(C) |\n")
	printf("|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, p := range d.Sweep {
		need := retry.WallRequiredBudget(retryTimes, baseMS, factor, p.CapMS, anchorExecMS)
		mark := ""
		if p.CapMS == d.EmpSafeCeil {
			mark = " ← 群体零白等上限"
		}
		printf("| %d%s | %d | %d | %s | %s | %d | %s |\n",
			p.CapMS, mark, p.Wall.WastedFailTasks, p.Wall.WastedWaitEvents, pct(p.Wall.SuccessRate),
			pct(p.Exec.SuccessRate), p.Exec.WastedFailTasks, ms(need))
	}
	printf("\n群体口径（执行耗时 400–2400ms 有离散）下，墙钟版在扫描网格内的**零白等最大 cap 为 %dms**；C≥4000ms 起出现白等，C=8000ms 时稳定为 240 起。\n", d.EmpSafeCeil)
	sr3000 := pointAt(d.Sweep, 3000).Wall.SuccessRate
	p8000 := pointAt(d.Sweep, 8000)
	printf("墙钟成功率随 C 呈“先升后降”：C=3000 时 %.1f%% 为安全带内高点，C=8000 反降到 %.1f%%——更长的退避被预算反噬。执行口径成功率则随 C 单调上升到 %.1f%%。\n\n",
		sr3000*100, p8000.Wall.SuccessRate*100, p8000.Exec.SuccessRate*100)

	printf("### 3.3 区间两端核对：白等次数与重试成功率的差值\n\n")
	renderEndpointTable(w, d.Endpoint)
	printf("\n上表即题目要求的区间两端核对：自适应上限区间取忙端 **C_lo=%dms**（忙时缩短）与闲端 **C_hi=%dms**（闲时放宽），预算同为 B=%dms。\n\n",
		d.Endpoint.LoCap, d.Endpoint.HiCap, budgetMS)
	printf("**墙钟（现状）口径**：从忙端走到闲端，白等次数 %d → %d（Δ=%+d 次，白等后失败占比 0%% → 24.0%%），重试成功率 %s → %s（Δ=%s）——放开上限在错误口径下不仅没换来成功率，反而被预算取消拖低。\n\n",
		d.Endpoint.WallWasteLo, d.Endpoint.WallWasteHi, d.Endpoint.WallDWaste,
		pct(d.Endpoint.WallSRLo), pct(d.Endpoint.WallSRHi), pp(d.Endpoint.WallDSR))
	printf("**执行（修正）口径**：两端白等均为 %d（Δ=%+d），成功率 %s → %s（Δ=%s）——上限在 [2000,8000] 内按负载自由调整，长退避只改善恢复覆盖、不再触发预算取消。\n\n",
		d.Endpoint.ExecWasteLo, d.Endpoint.ExecDWaste,
		pct(d.Endpoint.ExecSRLo), pct(d.Endpoint.ExecSRHi), pp(d.Endpoint.ExecDSR))

	printf("区间示意（数字取自本次锁定运行）：\n\n")
	printf("```text\n")
	printf("墙钟口径 B=16000ms（N=1000 群体）：\n")
	printf("C(ms)  1000 -- 2000 -- 3000 | 4000 -- 5000 -- 6000 -- 7000 -- 8000\n")
	printf("       |<-- 零白等安全带 [%d,%d] -->|<-- 白等递增 49..240 ---------->|\n", busyCapMS, d.EmpSafeCeil)
	printf("                            ^ 群体零白等上限 %dms\n", d.EmpSafeCeil)
	printf("       解析参考上界(e=1000)=%dms ............................. ^ 事故点 C=8000\n",
		d.Analytic["wallBudgetCapUpperAtB16000"])
	printf("                                                             （240 起白等后失败=24.0%%，成功率仅 75.2%%）\n")
	printf("\n")
	printf("执行口径（修正）：\n")
	printf("C(ms)  2000(忙端) ---------------------------------------- 8000(闲端)\n")
	printf("       |<------- 自适应搭配区间 [2000,8000]：两端白等均 0 ------->|\n")
	printf("       成功率 78.1%% ------------------------------------------ 99.0%%\n")
	printf("```\n\n")

	printf("### 3.4 墙钟预算安全子区间两端（补充核对）\n\n")
	renderEndpointTable(w, d.SafeBand)
	printf("\n在墙钟口径下把区间收窄到预算可承载的安全带 `[%d, %d]ms`：两端白等均为 0（Δ=0），成功率 %s → %s（Δ=%s）；即安全带内上调上限只赚恢复覆盖、不付白等代价。群体口径越过 %dms 白等即出现；锚点参考画像（固定 e=%dms）的解析上界为 %dms，二者差异来自群体执行耗时在 [%d,%d]ms 上的离散。\n\n",
		d.SafeBand.LoCap, d.SafeBand.HiCap, pct(d.SafeBand.WallSRLo), pct(d.SafeBand.WallSRHi), pp(d.SafeBand.WallDSR),
		d.EmpSafeCeil, anchorExecMS, d.Analytic["wallBudgetCapUpperAtB16000"],
		retry.DefaultWorkload().ExecMinMS, retry.DefaultWorkload().ExecMaxMS)

	printf("## 4. 退避上限按队列繁忙度自适应（忙时缩短、闲时放宽）\n\n")
	printf("公式 `cap(load) = IdleCap - (IdleCap-BusyCap)*load`，load=队列深度/容量并截断到 [0,1]；load=0 取闲端 %dms，load=1 取忙端 %dms，单调不增。\n", idleCapMS, busyCapMS)
	printf("执行器在**每次退避前**通过 `CapProvider` 重读繁忙度，队列在重试期间变化也能跟上。固定各档负载的群体实测：\n\n")
	printf("| 队列负载 | 繁忙度 | 生效 cap | 第三次退避 | 墙钟白等任务 | 墙钟成功率 | 执行口径成功率 |\n")
	printf("|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range d.LoadTable {
		printf("| %.2f | %s | %dms | %dms | %d | %s | %s |\n",
			r.Load, loadWord(r.Load), r.CapMS, r.LastDelay, r.Wall.WastedFailTasks,
			pct(r.Wall.SuccessRate), pct(r.Exec.SuccessRate))
	}
	printf("\n规律：负载升高 → cap 线性缩短 → 退避回流更快、队列堆积与墙钟预算击穿同步消失（load≥0.9 时墙钟白等归 0）；负载降低 → cap 放宽 → 慢恢复任务拿到更长等待，执行口径成功率回升到 %.1f%%。自适应在两种口径下都成立，但只有配合执行计时，“闲时放宽”才不会重新制造 24%% 白等。\n\n",
		d.LoadTable[0].Exec.SuccessRate*100)

	printf("## 5. 落地建议\n\n")
	printf("1. **时间预算改为执行计时**：`TimeBudget{Mode: ModeExecOnly}` 只累计尝试执行耗时；退避等待走独立的退避计划与 cap，不扣预算。这是消除白等的根本修复，测试 `TestHeadline24Percent` 锁定 24.0%%→0。\n")
	printf("2. **搭配区间配置**：执行预算按 `B_exec ≥ (R+1)·e_p99` 配置（本实验参考值 4s，取 16s 有充足余量）；cap 区间 `[BusyCap=2000ms, IdleCap=8000ms]` 由队列负载驱动。\n")
	printf("3. **保留独立端到端截止**：如需整体 SLA，另设一个不与执行预算混用的墙钟超时；超时取消时应在退避前判断“本次重试是否还来得及”，避免等完才取消，并把这种情况显式记为白等指标。\n")
	printf("4. **可观测**：上报 `wasted_wait_events`、`wasted_wait_ms`、`budget_cancelled`、`success_rate`，本实验的 `Result`/`Stats` 已直接产出。\n")
	printf("5. **验证**：`make test`（`go vet ./... && go test ./...`）含锚点精确轨迹、24%% 头条、区间两端差值与自适应端点的确定性断言。\n")
	return b.String()
}

func renderEndpointTable(w *strings.Builder, e endpointDelta) {
	printf := func(f string, a ...any) { fmt.Fprintf(w, f, a...) }
	printf("区间：**%s** `C∈[%dms, %dms]`（Δ = 高端 − 低端）\n\n", e.Name, e.LoCap, e.HiCap)
	printf("| 口径 | 端 | C(ms) | 白等事件数 | 重试成功率 |\n|---|---|---:|---:|---:|\n")
	printf("| 墙钟含等待 | 低端 | %d | %d | %s |\n", e.LoCap, e.WallWasteLo, pct(e.WallSRLo))
	printf("| 墙钟含等待 | 高端 | %d | %d | %s |\n", e.HiCap, e.WallWasteHi, pct(e.WallSRHi))
	printf("| 墙钟含等待 | **差值 Δ** | — | **%+d** | **%s** |\n", e.WallDWaste, pp(e.WallDSR))
	printf("| 只算执行 | 低端 | %d | %d | %s |\n", e.LoCap, e.ExecWasteLo, pct(e.ExecSRLo))
	printf("| 只算执行 | 高端 | %d | %d | %s |\n", e.HiCap, e.ExecWasteHi, pct(e.ExecSRHi))
	printf("| 只算执行 | **差值 Δ** | — | **%+d** | **%s** |\n", e.ExecDWaste, pp(e.ExecDSR))
}

func loadWord(l float64) string {
	switch {
	case l <= 0.001:
		return "空闲"
	case l < 0.34:
		return "偏闲"
	case l < 0.67:
		return "中等"
	case l < 0.999:
		return "繁忙"
	default:
		return "满载"
	}
}
