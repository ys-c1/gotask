package approval

import (
	"os"
	"testing"

	"gotask/internal/model"
)

func TestClassifyTakeHigher(t *testing.T) {
	p := DefaultMainPolicy()
	cases := []struct {
		name     string
		amount   int64
		blast    int
		wantTier string
		wantAct  string
	}{
		{"双低", 50_000, 50, "L1", AutoApprove},
		{"金额越线", 200_000, 10, "L2", Escalate},
		{"影响面越线", 1_000, 500, "L2", Escalate},
		{"小额大影响面就高", 100, 5_000, "L3", AutoReject},
		{"大额小影响面就高", 5_000_000, 1, "L3", AutoReject},
		{"双维顶格", 20_000_000, 20_000, "L4", AutoReject},
		{"零值也有档", 0, 0, "L1", AutoApprove},
	}
	for _, c := range cases {
		tier, err := p.Classify(c.amount, c.blast)
		if err != nil {
			t.Fatalf("%s: 意外错误 %v", c.name, err)
		}
		if tier.Name != c.wantTier || tier.TimeoutAct != c.wantAct {
			t.Fatalf("%s: 命中 %s/%s，期望 %s/%s", c.name, tier.Name, tier.TimeoutAct, c.wantTier, c.wantAct)
		}
	}
}

func TestFromConfigRejectsBadPolicy(t *testing.T) {
	bad := []PolicyConfig{
		{Name: "empty"}, // 无档
		{Name: "bad-action", Tiers: []TierConfig{
			{Name: "x", AmountMax: Unbounded, BlastMax: Unbounded, TimeoutAct: "sleep"},
		}},
		{Name: "not-covered", Tiers: []TierConfig{
			{Name: "x", AmountMax: 100, BlastMax: 100, TimeoutAct: AutoApprove},
		}},
		{Name: "non-monotone", Tiers: []TierConfig{
			{Name: "a", AmountMax: 1000, BlastMax: 10, TimeoutAct: AutoApprove},
			{Name: "b", AmountMax: 100, BlastMax: Unbounded, TimeoutAct: AutoReject},
		}},
		{Name: "dup-name", Tiers: []TierConfig{
			{Name: "a", AmountMax: 100, BlastMax: 100, TimeoutAct: AutoApprove},
			{Name: "a", AmountMax: Unbounded, BlastMax: Unbounded, TimeoutAct: AutoReject},
		}},
	}
	for _, cfg := range bad {
		if _, err := FromConfig(cfg); err == nil {
			t.Fatalf("非法策略应被拒绝：%s", cfg.Name)
		}
	}
}

func TestRegistrySubflowIsolation(t *testing.T) {
	r := DefaultRegistry("pay")
	// 主流程小额：自动放行
	act, tier, err := r.Decide(model.Change{Amount: 1000, BlastRadius: 1})
	if err != nil || tier.Name != "L1" || act != AutoApprove {
		t.Fatalf("主流程 L1 应自动放行：%s/%s %v", tier.Name, act, err)
	}
	// 同金额的子流程：最松也只到升级，不能静默放行
	act, tier, err = r.Decide(model.Change{Amount: 1000, BlastRadius: 1, Subflow: "pay"})
	if err != nil || tier.Name != "S1" || act != Escalate {
		t.Fatalf("子流程 S1 应升级：%s/%s %v", tier.Name, act, err)
	}
	// 未登记的子流程：严格模式直接报错，不允许回退主流程留后门
	if _, _, err := r.Decide(model.Change{Amount: 1, Subflow: "unknown"}); err != model.ErrNoPolicy {
		t.Fatalf("未登记子流程应报 ErrNoPolicy，实为 %v", err)
	}
	// 关闭严格模式才允许回退（仅限灰度/测试）
	r.StrictSubflow = false
	if _, _, err := r.Decide(model.Change{Amount: 1, Subflow: "unknown"}); err != nil {
		t.Fatalf("非严格模式应回退主流程：%v", err)
	}
}

func TestRegistryHotReload(t *testing.T) {
	r := DefaultRegistry()
	c := model.Change{Amount: 200_000, BlastRadius: 5}
	if act, _, _ := r.Decide(c); act != Escalate {
		t.Fatalf("默认口径下 20 万应升级：%s", act)
	}
	// 监管口径收紧：金额门槛降到 5 万，L2 改自动拒绝
	newMain := PolicyConfig{Name: "tight", Tiers: []TierConfig{
		{Name: "L1", AmountMax: 50_000, BlastMax: 50, TimeoutAct: AutoApprove},
		{Name: "L2", AmountMax: Unbounded, BlastMax: Unbounded, TimeoutAct: AutoReject},
	}}
	if err := r.Load(newMain, nil); err != nil {
		t.Fatal(err)
	}
	if act, tier, _ := r.Decide(c); act != AutoReject || tier.Name != "L2" {
		t.Fatalf("热更新后应按新口径自动拒绝：%s/%s", tier.Name, act)
	}
	// 原子替换：装载失败时旧策略仍在
	bad := PolicyConfig{Name: "bad", Tiers: []TierConfig{
		{Name: "x", AmountMax: 1, BlastMax: 1, TimeoutAct: "sleep"},
	}}
	if err := r.Load(bad, nil); err == nil {
		t.Fatal("非法配置应装载失败")
	}
	if act, _, _ := r.Decide(c); act != AutoReject {
		t.Fatalf("装载失败不应影响在用策略：%s", act)
	}
}

func TestLoadJSONExample(t *testing.T) {
	raw, err := os.ReadFile("../../configs/approval-policy.example.json")
	if err != nil {
		t.Skipf("示例配置不存在：%v", err)
	}
	r, err := NewRegistry(DefaultMainPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.LoadJSON(raw); err != nil {
		t.Fatalf("示例配置应可装载：%v", err)
	}
	// 装载后 pay 子流程按独立策略判定
	if act, tier, err := r.Decide(model.Change{Amount: 1000, BlastRadius: 1, Subflow: "pay"}); err != nil ||
		tier.Name != "S1" || act != Escalate {
		t.Fatalf("JSON 装载后子流程判定异常：%s/%s %v", tier.Name, act, err)
	}
	// 坏 JSON 不影响在用策略
	if err := r.LoadJSON([]byte("{not-json")); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
	if _, _, err := r.Decide(model.Change{Amount: 1, Subflow: "pay"}); err != nil {
		t.Fatalf("坏 JSON 不得污染在用策略：%v", err)
	}
}
