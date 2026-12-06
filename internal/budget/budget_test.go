package budget

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"
)

func layerByKey(cfg Config, key string) Layer {
	for _, l := range cfg.Layers {
		if l.Key == key {
			return l
		}
	}
	return Layer{}
}

func TestAnchorExternalTwoSecondsFiveRetries(t *testing.T) {
	// 题设锚点：外部依赖超时 2s × 内部重试乘数 5 = 最坏 10s。
	ext := layerByKey(AsIs(), "external")
	if ext.TimeoutMS != 2000 || ext.Retries != 5 {
		t.Fatalf("题设外部配置应为 t=2000,r=5，实为 t=%d,r=%d", ext.TimeoutMS, ext.Retries)
	}
	if got := ext.ProductMS(); got != 10000 {
		t.Fatalf("外部层 w=t×r 应为 10000ms(10s)，实为 %d", got)
	}
}

func TestBackoffSumMatchesRetryPackageRule(t *testing.T) {
	cases := []struct {
		attempts, base, cap, want int
	}{
		{1, 200, 5000, 0},
		{2, 200, 5000, 200},  // Delays(1)=[200]
		{3, 200, 5000, 600},  // [200,400]
		{5, 200, 5000, 3000}, // [200,400,800,1600]
		{2, 100, 1000, 100},  // 收紧后的策略
		{4, 100, 1000, 700},  // Delays(3)=[100,200,400]
	}
	for _, c := range cases {
		if got := BackoffSum(c.attempts, c.base, c.cap); got != c.want {
			t.Fatalf("BackoffSum(%d,%d,%d)=%d，want %d", c.attempts, c.base, c.cap, got, c.want)
		}
	}
}

func TestAsIsAuditIsFortyPercentOverBudget(t *testing.T) {
	b := DefaultBudget()
	ro := Check(AsIs(), b)

	if ro.Layers != 10 {
		t.Fatalf("清单应为 10 层，实为 %d", ro.Layers)
	}
	wantKeys := map[string]bool{"dag": true, "mq": true, "external": true, "writeback": true}
	if len(ro.OverBudgetKeys) != 4 {
		t.Fatalf("越预算层应为 4 个，实为 %v（违例 %d 条）", ro.OverBudgetKeys, len(ro.LayerViolations))
	}
	got := map[string]bool{}
	for _, k := range ro.OverBudgetKeys {
		got[k] = true
	}
	for k := range wantKeys {
		if !got[k] {
			t.Fatalf("越预算层缺少 %s；实际 %v", k, ro.OverBudgetKeys)
		}
	}
	if len(got) != len(wantKeys) {
		t.Fatalf("越预算层集合应为 %v，实为 %v", wantKeys, ro.OverBudgetKeys)
	}
	ratio := float64(len(ro.OverBudgetKeys)) / float64(ro.Layers)
	if ratio != 0.4 {
		t.Fatalf("越预算占比应为 0.4（四成），实为 %.2f", ratio)
	}
	if ro.Feasible {
		t.Fatal("现状配置不应满足约束集合")
	}
	// 全局必须报出总预算溢出、重试连乘风暴、未切片三类问题。
	joined := strings.Join(ro.GlobalViolations, "\n")
	for _, want := range []string{"U_full=27570ms", "Πr=60", "未按总预算切片"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("全局违例应包含 %q，实际：\n%s", want, joined)
		}
	}
}

func TestPoolReservationAudit(t *testing.T) {
	b := DefaultBudget()
	ro := Check(AsIs(), b)
	poolBad := map[string]bool{}
	for _, v := range ro.LayerViolations {
		if v.Clause == "pool" {
			poolBad[v.LayerKey] = true
		}
	}
	if !poolBad["external"] || !poolBad["writeback"] {
		t.Fatalf("现状 external/writeback 池应未按峰值预留，pool 违例层=%v", poolBad)
	}
	if ro.PoolReserved != 94 || ro.PeakConcurrency != 94 {
		t.Fatalf("现状池预留合计=%d 峰值合计=%d，want 94/94", ro.PoolReserved, ro.PeakConcurrency)
	}

	ri := Check(Recommended(), b)
	for _, v := range ri.LayerViolations {
		if v.Clause == "pool" {
			t.Fatalf("推荐配置不应有池违例：%+v", v)
		}
	}
	if ri.PoolReserved != 120 {
		t.Fatalf("推荐池预留合计应为 120，实为 %d", ri.PoolReserved)
	}
	if ri.PoolReserved > b.PoolFleetTotal {
		t.Fatalf("池预留总和 %d 超过 P=%d", ri.PoolReserved, b.PoolFleetTotal)
	}
}

func TestRecommendedIsFeasibleAndPartitionCloses(t *testing.T) {
	b := DefaultBudget()
	in := Recommended()
	ri := Check(in, b)
	if !ri.Feasible {
		t.Fatalf("推荐配置必须在约束集合内：\n层违例 %+v\n全局 %v", ri.LayerViolations, ri.GlobalViolations)
	}
	if len(ri.LayerViolations) != 0 || len(ri.GlobalViolations) != 0 {
		t.Fatalf("推荐配置不应有任何违例：%d 层违例 %d 全局", len(ri.LayerViolations), len(ri.GlobalViolations))
	}
	sumSlice := 0
	for _, l := range in.Layers {
		sumSlice += l.SliceMS
	}
	if sumSlice != 7700 || in.HeadroomMS != 300 || sumSlice+in.HeadroomMS != b.TotalMS {
		t.Fatalf("分配表应闭合：Σa=%d H=%d B=%d", sumSlice, in.HeadroomMS, b.TotalMS)
	}
	if SliceOf(in, "merge") < b.MinMergeSliceMS {
		t.Fatal("合并段切片不得低于保底")
	}
	if SliceOf(in, "writeback") < b.MinWritebackSliceMS {
		t.Fatal("回写段切片不得低于保底")
	}
}

func TestBoundInsideOutsideDelta(t *testing.T) {
	b := DefaultBudget()
	d := Compare(AsIs(), Recommended(), b)

	// 约束外（现状）逐项核算。
	if d.Out.PureBoundMS != 22470 {
		t.Errorf("U_pure 现状=%d，want 22470", d.Out.PureBoundMS)
	}
	if d.Out.FullBoundMS != 27570 {
		t.Errorf("U_full 现状=%d，want 27570", d.Out.FullBoundMS)
	}
	if d.Out.QueueTotalMS != 1100 || d.Out.BackoffTotalMS != 4000 {
		t.Errorf("现状 q=%d k=%d，want 1100/4000", d.Out.QueueTotalMS, d.Out.BackoffTotalMS)
	}
	if d.Out.StormAttempts != 60 {
		t.Errorf("现状 Πr=%d，want 60", d.Out.StormAttempts)
	}
	// 约束内（推荐）逐项核算。
	if d.In.PureBoundMS != 5030 {
		t.Errorf("U_pure 推荐=%d，want 5030", d.In.PureBoundMS)
	}
	if d.In.FullBoundMS != 6040 {
		t.Errorf("U_full 推荐=%d，want 6040", d.In.FullBoundMS)
	}
	if d.In.QueueTotalMS != 910 || d.In.BackoffTotalMS != 100 {
		t.Errorf("推荐 q=%d k=%d，want 910/100", d.In.QueueTotalMS, d.In.BackoffTotalMS)
	}
	if d.In.StormAttempts != 2 {
		t.Errorf("推荐 Πr=%d，want 2", d.In.StormAttempts)
	}
	// 差值与盈亏。
	if d.PureDeltaMS != 17440 {
		t.Errorf("纯乘积和差值 Δ=%d，want 17440", d.PureDeltaMS)
	}
	if d.FullDeltaMS != 21530 {
		t.Errorf("完整上界差值 Δ=%d，want 21530", d.FullDeltaMS)
	}
	if d.OutOverflowMS != 19570 {
		t.Errorf("现状对 B 溢出=%d，want 19570", d.OutOverflowMS)
	}
	if d.InSlackMS != 1960 {
		t.Errorf("推荐对 B 余量=%d，want 1960", d.InSlackMS)
	}
	if d.AnchorOutMS != 10000 || d.AnchorInMS != 1800 {
		t.Errorf("锚点 external w：外=%d 内=%d，want 10000/1800", d.AnchorOutMS, d.AnchorInMS)
	}
	if d.FullSavedPct < 78.0 || d.FullSavedPct > 78.2 {
		t.Errorf("完整上界降幅 %.2f%% 不在 78.0~78.2", d.FullSavedPct)
	}
}

func TestCrossProductLiteral(t *testing.T) {
	// 小清单验证跨层连乘：(2000*5)*(200*1) = 10000*200 = 2,000,000。
	got := CrossProduct([]Layer{
		{Key: "external", TimeoutMS: 2000, Retries: 5},
		{Key: "event", TimeoutMS: 200, Retries: 1},
	})
	if got.Cmp(big.NewInt(2_000_000)) != 0 {
		t.Fatalf("CrossProduct=%s，want 2000000", got.String())
	}
	ro := Check(AsIs(), DefaultBudget())
	if ro.ProductEnvelope != CrossProduct(AsIs().Layers).String() {
		t.Fatal("Report.ProductEnvelope 应等于 CrossProduct")
	}
}

func TestSecFormat(t *testing.T) {
	cases := map[int]string{10000: "10s", 2500: "2.5s", 800: "0.8s", 6040: "6.04s", 100: "0.1s"}
	for ms, want := range cases {
		if got := Sec(ms); got != want {
			t.Errorf("Sec(%d)=%q，want %q", ms, got, want)
		}
	}
}

func TestMarkdownAndJSONRender(t *testing.T) {
	b := DefaultBudget()
	out, in := AsIs(), Recommended()
	ro, ri := Check(out, b), Check(in, b)
	d := Compare(out, in, b)
	md := RenderMarkdown(b, out, ro, in, ri, d)
	for _, want := range []string{
		"越预算配置占比：4/10 = 40%",
		"2000ms", "10000ms", "27570ms", "6040ms", "21530ms",
		"C1", "C8", "合并段保底", "连接池",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown 报告缺少 %q", want)
		}
	}
	raw, err := RenderJSON(b, out, ro, in, ri, d)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("JSON 非法: %v", err)
	}
	if parsed["delta"] == nil || parsed["recommended"] == nil {
		t.Fatal("JSON 应包含 delta 与 recommended")
	}
}
