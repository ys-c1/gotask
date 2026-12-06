package chain

import (
	"context"
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestCheckDepthCap(t *testing.T) {
	if err := CheckDepthCap(RecommendedDepthCap, RecommendedDepthCap); err != nil {
		t.Fatalf("等于硬上限应合法：%v", err)
	}
	if err := CheckDepthCap(MaxRecommendedDepth, MaxRecommendedDepth); err != nil {
		t.Fatalf("等于放宽上限应合法：%v", err)
	}
	if err := CheckDepthCap(20, 0); err != nil {
		t.Fatalf("cap<=0 表示不限制：%v", err)
	}
	err := CheckDepthCap(21, RecommendedDepthCap)
	if !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("超上限应包装 ErrBadOption，实为 %v", err)
	}
}

func TestOrchestratorRejectsDepthOverCap(t *testing.T) {
	exec := func(context.Context, Segment, map[string]bool) ([]string, error) { return nil, nil }
	store := NewMemoryStore()
	if _, err := NewOrchestrator(
		OrchestratorConfig{ChainID: "ok", MaxDepth: RecommendedDepthCap},
		chainOrder(RecommendedDepthCap), store, exec,
	); err != nil {
		t.Fatalf("20 层且 MaxDepth=20 应通过构造：%v", err)
	}
	_, err := NewOrchestrator(
		OrchestratorConfig{ChainID: "too-deep", MaxDepth: RecommendedDepthCap},
		chainOrder(21), NewMemoryStore(), exec,
	)
	if !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("21 层超过建议硬上限应报 ErrBadOption，实为 %v", err)
	}
}

// TestDepthConstantsMatchStudy 锁定代码常量与研究核算结论一致：
// 选定 L*=20 在推荐架构核对行上 C1/C2 全过；24 为可放宽上限。
func TestDepthConstantsMatchStudy(t *testing.T) {
	s := RunStudy(DefaultParams())
	if RecommendedDepthCap != s.Selected {
		t.Fatalf("常量 RecommendedDepthCap=%d 应与研究选定 L*=%d 一致", RecommendedDepthCap, s.Selected)
	}
	byN := map[int]VerifyRow{}
	for _, v := range s.Verify {
		byN[v.N] = v
	}
	for _, n := range []int{RecommendedDepthCap, MaxRecommendedDepth} {
		v, ok := byN[n]
		if !ok {
			t.Fatalf("缺少 N=%d 核对行", n)
		}
		if !v.RelPass || !v.TimePassHead {
			t.Fatalf("N=%d 推荐架构应通过 C1/C2：%+v", n, v)
		}
	}
	if TightBudgetDepthCap != s.Scenarios[1].CapRec {
		t.Fatalf("紧预算常量 %d 应与场景核算上限 %d 一致", TightBudgetDepthCap, s.Scenarios[1].CapRec)
	}
}
