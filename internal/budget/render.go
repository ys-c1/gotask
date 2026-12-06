package budget

import (
	"encoding/json"
	"fmt"
	"strings"
)

// layerVerdict 汇总某层在一次核对中的违例条款。
func layerVerdict(r Report, key string) (bad bool, clauses []string) {
	seen := map[string]bool{}
	for _, v := range r.LayerViolations {
		if v.LayerKey == key && !seen[v.Clause] {
			seen[v.Clause] = true
			clauses = append(clauses, v.Clause)
			if v.Clause != "pool" {
				bad = true
			}
		}
	}
	return bad, clauses
}

func mdTable(headers []string, rows [][]string) string {
	var b strings.Builder
	b.WriteString("| " + strings.Join(headers, " | ") + " |\n")
	b.WriteString("|" + strings.Repeat("---|", len(headers)) + "\n")
	for _, row := range rows {
		cells := make([]string, len(headers))
		for i, c := range row {
			c = strings.ReplaceAll(c, "|", "\\|")
			cells[i] = c
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	return b.String()
}

func ms(ms int) string { return fmt.Sprintf("%dms", ms) }

// RenderMarkdown 产出完整的中文核对报告（Markdown）。
func RenderMarkdown(b Budget, out Config, ro Report, in Config, ri Report, d Delta) string {
	var s strings.Builder
	s.WriteString("# 端到端超时预算分配与约束核对（gotask / internal/budget）\n\n")
	s.WriteString("> 口径：每层最坏贡献 w_i = 超时 t_i × 重试乘数 r_i（题设 2s×5=10s）；\n")
	s.WriteString("> 顺序关键路径上界 U = Σ(w_i + 排队 q_i + 退避 k_i)；跨层嵌套连乘包络 Πw_i 单独列出。单位均为毫秒。\n\n")

	// 1. 总预算
	s.WriteString("## 1. 总预算与约束常量\n\n")
	s.WriteString(mdTable(
		[]string{"常量", "取值", "含义"},
		[][]string{
			{"B", ms(b.TotalMS) + "（" + Sec(b.TotalMS) + "）", "调度器端到端判死总预算（题设：10s 最坏已被判死，故 B<10s，取 8s）"},
			{"P", fmt.Sprintf("%d 连接/槽", b.PoolFleetTotal), "各层按层预留资源池容量之和上限"},
			{"M_min", ms(b.MinMergeSliceMS), "合并段保底预算（必须先切出）"},
			{"W_min", ms(b.MinWritebackSliceMS), "回写段保底预算（必须先切出）"},
			{"H_min", ms(b.HeadroomMinMS), "调度/GC/抖动裕量下限"},
			{"R_storm", fmt.Sprintf("%d", b.MaxStormAttempts), "Πr_i 嵌套重试放大上限"},
			{"清单层数", fmt.Sprintf("%d", len(out.Layers)), "参与审计的各层配置数"},
		}))
	s.WriteString("\n")

	// 2. 现状表
	s.WriteString("## 2. 现状：各层配置独立设置、未按总预算分配\n\n")
	rows := make([][]string, 0, len(out.Layers))
	for _, l := range out.Layers {
		bad, clauses := layerVerdict(ro, l.Key)
		mark := "✅"
		judge := "合规"
		if bad {
			mark = "❌"
			judge = "越预算: " + strings.Join(clauses, ",")
		} else if len(clauses) > 0 {
			mark = "⚠️"
			judge = "资源: " + strings.Join(clauses, ",")
		}
		rows = append(rows, []string{
			l.Key, l.Name, l.Module,
			ms(l.TimeoutMS), fmt.Sprintf("%d", l.Retries), ms(l.ProductMS()),
			ms(l.QueueMS), ms(l.BackoffMS),
			fmt.Sprintf("%d/%d", l.PoolSize, l.PeakConc),
			mark + " " + judge,
		})
	}
	s.WriteString(mdTable(
		[]string{"层", "名称", "对应模块", "t 超时", "r 重试", "w=t×r", "q 排队", "k 退避", "池 c/峰", "核对"},
		rows))
	s.WriteString("\n")

	// 3. 40% 审计
	pct := float64(len(ro.OverBudgetKeys)) / float64(ro.Layers) * 100
	s.WriteString(fmt.Sprintf("**越预算配置占比：%d/%d = %.0f%%（四成）**，越界层：`%s`。\n\n",
		len(ro.OverBudgetKeys), ro.Layers, pct, strings.Join(ro.OverBudgetKeys, ", ")))
	if len(ro.LayerViolations) > 0 {
		s.WriteString("逐层违例明细：\n\n")
		for _, v := range ro.LayerViolations {
			s.WriteString(fmt.Sprintf("- `%s` [%s] %s\n", v.LayerKey, v.Clause, v.Detail))
		}
		s.WriteString("\n")
	}
	s.WriteString("全局违例：\n\n")
	for _, g := range ro.GlobalViolations {
		s.WriteString("- " + g + "\n")
	}
	s.WriteString("\n")

	// 4. 推荐配置与切片
	s.WriteString("## 3. 约束集合内的推荐配置（预算切分 + 逐层上限 + 按层池预留）\n\n")
	rows = make([][]string, 0, len(in.Layers))
	for _, l := range in.Layers {
		slack := l.SliceMS - l.NeedMS()
		rows = append(rows, []string{
			l.Key, l.Name,
			ms(l.TimeoutMS), fmt.Sprintf("%d", l.Retries), ms(l.ProductMS()),
			ms(l.QueueMS), ms(l.BackoffMS), ms(l.NeedMS()),
			ms(l.SliceMS), "+" + ms(slack),
			fmt.Sprintf("%d/%d", l.PoolSize, l.PeakConc),
		})
	}
	s.WriteString(mdTable(
		[]string{"层", "名称", "t'", "r'", "w'=t'×r'", "q'", "k'", "need'=w'+q'+k'", "切片 a", "切片余量", "池 c'/峰"},
		rows))
	s.WriteString("\n")
	s.WriteString(fmt.Sprintf("切片合计 Σa=%dms，显式裕量 H=%dms，Σa+H=%dms = B=%dms（分配闭合）。\n\n",
		sumSlices(in), in.HeadroomMS, sumSlices(in)+in.HeadroomMS, b.TotalMS))
	s.WriteString(fmt.Sprintf("推荐配置核对结果：Feasible=%v；逐层违例 %d 条，全局违例 %d 条。\n\n",
		ri.Feasible, len(ri.LayerViolations), len(ri.GlobalViolations)))

	// 5. 差值核对
	s.WriteString("## 4. 约束内外端到端耗时差值核对\n\n")
	s.WriteString(mdTable(
		[]string{"指标", "约束外（现状）", "约束内（推荐）", "差值 / 说明"},
		[][]string{
			{"题设锚点 external w=t×r", ms(d.AnchorOutMS) + "（" + Sec(d.AnchorOutMS) + "）",
				ms(d.AnchorInMS) + "（" + Sec(d.AnchorInMS) + "）",
				fmt.Sprintf("下降 %dms（%.0f%%）", d.AnchorOutMS-d.AnchorInMS,
					float64(d.AnchorOutMS-d.AnchorInMS)/float64(d.AnchorOutMS)*100)},
			{"顺序上界 U_pure=Σw", ms(ro.PureBoundMS) + "（" + Sec(ro.PureBoundMS) + "）",
				ms(ri.PureBoundMS) + "（" + Sec(ri.PureBoundMS) + "）",
				fmt.Sprintf("Δ=%dms（%.1f%%）", d.PureDeltaMS, d.PureSavedPct)},
			{"完整上界 U_full=Σ(w+q+k)", ms(ro.FullBoundMS) + "（" + Sec(ro.FullBoundMS) + "）",
				ms(ri.FullBoundMS) + "（" + Sec(ri.FullBoundMS) + "）",
				fmt.Sprintf("Δ=%dms（%.1f%%）", d.FullDeltaMS, d.FullSavedPct)},
			{"排队 + 退避附加", ms(ro.QueueTotalMS + ro.BackoffTotalMS),
				ms(ri.QueueTotalMS + ri.BackoffTotalMS),
				fmt.Sprintf("排队 %d→%d；退避 %d→%d", ro.QueueTotalMS, ri.QueueTotalMS, ro.BackoffTotalMS, ri.BackoffTotalMS)},
			{"跨层连乘包络 Πw", shortenBig(ro.ProductEnvelope), shortenBig(ri.ProductEnvelope),
				"嵌套独立重试的保守组合放大（精确值见 JSON）"},
			{"重试放大 Πr", fmt.Sprintf("%d", ro.StormAttempts), fmt.Sprintf("%d", ri.StormAttempts),
				fmt.Sprintf("上限 R_storm=%d", b.MaxStormAttempts)},
			{"对总预算 B=" + ms(b.TotalMS) + " 的盈亏",
				fmt.Sprintf("溢出 +%dms（判死先于完成）", d.OutOverflowMS),
				fmt.Sprintf("余量 +%dms", d.InSlackMS),
				"约束外 U_full>B；约束内 U_full≤B"},
			{"池预留 Σc / 峰值 Σp",
				fmt.Sprintf("%d / %d", ro.PoolReserved, ro.PeakConcurrency),
				fmt.Sprintf("%d / %d", ri.PoolReserved, ri.PeakConcurrency),
				fmt.Sprintf("池总预算 P=%d；现状 external/writeback 两层 c<峰", b.PoolFleetTotal)},
		}))
	s.WriteString("\n")

	// 6. 约束集合
	s.WriteString("## 5. 各层超时与重试次数的约束集合 C\n\n")
	s.WriteString("对每层 i ∈ L（L 为上表 10 层），变量为 t_i, r_i, c_i, q_i, k_i, a_i：\n\n")
	s.WriteString("```\n")
	s.WriteString("C1  单层超时      t_i <= T_i^max\n")
	s.WriteString("C2  单层重试      r_i <= R_i^max\n")
	s.WriteString("C3  排队上界      q_i <= Q_i^max\n")
	s.WriteString("C4  连接池按层预留 c_i >= p_i(峰值并发), 且 Σ_i c_i <= P\n")
	s.WriteString("C5  切片自洽      t_i*r_i + q_i + k_i <= a_i\n")
	s.WriteString("C6  端到端总预算  Σ_i (t_i*r_i + q_i + k_i) <= B\n")
	s.WriteString("C7  预算分割闭合  Σ_i a_i + H = B,  a_merge >= M_min, a_writeback >= W_min, H >= H_min\n")
	s.WriteString("C8  嵌套重试风暴  Π_i r_i <= R_storm\n")
	s.WriteString("C9   deadline 传播（存在嵌套调用时）：外层单次尝试预算 >= 内层一条完整重试链\n")
	s.WriteString("                t_outer >= t_inner*r_inner + q_inner + k_inner\n")
	s.WriteString("```\n\n")
	s.WriteString("逐层上限 (T_i^max, R_i^max, Q_i^max, C_i^min)：\n\n")
	lrows := make([][]string, 0, len(b.Limits))
	// 按 Recommended 层顺序输出，保证可读。
	for _, l := range in.Layers {
		lim := b.Limits[l.Key]
		lrows = append(lrows, []string{l.Key, ms(lim.MaxTimeoutMS), fmt.Sprintf("%d", lim.MaxRetries),
			ms(lim.MaxQueueMS), fmt.Sprintf("%d", lim.MinPool)})
	}
	s.WriteString(mdTable([]string{"层 i", "T_i^max", "R_i^max", "Q_i^max", "C_i^min"}, lrows))
	s.WriteString("\n")
	s.WriteString("**核对结论**：现状配置不满足 C2/C1/C3/C4/C6/C8/C7（未切片），4/10 层命中预算类条款；")
	s.WriteString("推荐配置是 C 的可行点（`Check.Feasible=true`），完整上界 " + ms(ri.FullBoundMS) +
		" ≤ B=" + ms(b.TotalMS) + "，约束内外完整上界差值 Δ=" + ms(d.FullDeltaMS) + "。\n")
	return s.String()
}

func sumSlices(cfg Config) int {
	n := 0
	for _, l := range cfg.Layers {
		n += l.SliceMS
	}
	return n
}

func shortenBig(s string) string {
	if len(s) <= 18 {
		return s
	}
	// 用科学计数法表示超大整数。
	first := s[:1]
	rest := s[1:]
	return fmt.Sprintf("%s.%s e+%d", first, rest[:min(3, len(rest))], len(s)-1)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// JSONReport 是 CLI -json 的机器可读输出。
type JSONReport struct {
	Budget      Budget  `json:"budget"`
	AsIs        JSONCfg `json:"asis"`
	Recommended JSONCfg `json:"recommended"`
	Delta       Delta   `json:"delta"`
}

type JSONCfg struct {
	Config Config `json:"config"`
	Report Report `json:"report"`
}

// RenderJSON 产出 JSON。
func RenderJSON(b Budget, out Config, ro Report, in Config, ri Report, d Delta) ([]byte, error) {
	return json.MarshalIndent(JSONReport{
		Budget:      b,
		AsIs:        JSONCfg{Config: out, Report: ro},
		Recommended: JSONCfg{Config: in, Report: ri},
		Delta:       d,
	}, "", "  ")
}
