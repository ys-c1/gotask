package main

import "testing"

// TestHeadlineNumbers 把对照实验的关键结论钉成回归断言：
// 事故基线 22%、完整键归零、缺字段降级残留约 23%、TTL 永不过期吞掉第二代回调。
func TestHeadlineNumbers(t *testing.T) {
	r := buildReport(20261207)
	h := r.Headline

	asFloat := func(v any) float64 {
		switch x := v.(type) {
		case float64:
			return x
		case int:
			return float64(x)
		default:
			t.Fatalf("头条数值类型异常：%T", v)
			return 0
		}
	}
	check := func(name string, got, want float64) {
		t.Helper()
		if got != want {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}
	check("incident 不去重重复占比", asFloat(h["incident_no_dedup_dup_ratio"]), 0.22)
	check("incident 完整键重复占比", asFloat(h["incident_full_key_dup_ratio"]), 0)
	check("missing 严格模式重复占比", asFloat(h["missing_strict_dup_ratio"]), 0)
	check("missing 混合降级重复占比", asFloat(h["missing_hybrid_dup_ratio"]), 0.2308)
	check("ttl 窗口表误吞", asFloat(h["ttl_window_false_swallow"]), 0)
	check("ttl 永不过期误吞", asFloat(h["ttl_permanent_false_swallow"]), 1)
}

// TestAblationCollisionsMatchPatterns 校验每个缺字段键的误吞数与注入的复用模式一一对应。
func TestAblationCollisionsMatchPatterns(t *testing.T) {
	r := buildReport(20261207)
	ab := findScenario(r, "field-ablation")
	want := map[string]int{
		"none":         0,
		"cb":           34, // reuse-attempt 18 + reuse-task 16
		"task":         38, // multi-callback 20 + reuse-attempt 18
		"attempt":      426,
		"cb-task":      18, // 缺 Attempt：跨尝试复用
		"cb-attempt":   16, // 缺 TaskID：跨任务复用
		"task-attempt": 20, // 缺 CallbackID：同槽多回调
		"full":         0,
	}
	for slug, wantSwallow := range want {
		p := findPolicy(ab, slug)
		if p.FalseSwallow != wantSwallow {
			t.Errorf("策略 %s 误吞=%d，want %d", slug, p.FalseSwallow, wantSwallow)
		}
		if slug != "none" && slug != "attempt" && p.DupAdmitted != 0 {
			t.Errorf("策略 %s 对完全相同重投不应放行重复，DupAdmitted=%d", slug, p.DupAdmitted)
		}
	}
	if p := findPolicy(ab, "none"); p.DupRatio != 0.219 {
		t.Fatalf("消融流不去重基线应为 21.90%%，got %v", p.DupRatio)
	}
}

func findScenario(r Report, slug string) ScenarioResult {
	for _, s := range r.Scenarios {
		if s.Slug == slug {
			return s
		}
	}
	return ScenarioResult{}
}
