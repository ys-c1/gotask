package sod

import (
	"encoding/json"
	"testing"
)

func TestDefaultConfigValid(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := SmallTeamConfig().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsMissingCorePair(t *testing.T) {
	c := DefaultConfig()
	var kept []Pair
	for _, p := range c.Pairs {
		if p.A == Applicant && p.B == Approver {
			continue
		}
		kept = append(kept, p)
	}
	c.Pairs = kept
	if err := c.Validate(); err == nil {
		t.Fatal("删掉申请/审批对必须被拒绝")
	}
	c = DefaultConfig()
	c.Pairs = append(c.Pairs, Pair{A: Approver, B: Applicant, Hard: true})
	if err := c.Validate(); err == nil {
		t.Fatal("重复（含反向）角色对必须被拒绝")
	}
}

func TestEvaluateSelfReview(t *testing.T) {
	cfg := DefaultConfig()
	d := Duty{
		RequestID: "r1",
		Amount:    1000,
		Actors: map[Role]Actor{
			Applicant: {ID: "alice"},
			Approver:  {ID: "alice"},
		},
	}
	dec := Evaluate(cfg, d)
	if dec.Allowed || dec.Exempted {
		t.Fatalf("默认规则下自审必须被拒绝: %+v", dec)
	}
	if dec.ExemptionPair() != "" {
		t.Fatal("拒绝时不应有豁免角色对")
	}
}

func TestAdminConcurrentWithinLimit(t *testing.T) {
	cfg := SmallTeamConfig()
	d := Duty{
		RequestID: "r1",
		Amount:    9000,
		Basis:     "小团队仅两名审批人，管理员代批",
		Actors: map[Role]Actor{
			Applicant: {ID: "alice", IsAdmin: true},
			Approver:  {ID: "alice", IsAdmin: true},
		},
	}
	dec := Evaluate(cfg, d)
	if !dec.Allowed || !dec.Exempted {
		t.Fatalf("管理员在额度内且填写依据应放行并标记豁免: %+v", dec)
	}
	if dec.ExemptionPair() != "applicant->approver" {
		t.Fatalf("豁免角色对记录不对: %q", dec.ExemptionPair())
	}

	// 缺依据 → 拒绝
	d.Basis = "  "
	if dec := Evaluate(cfg, d); dec.Allowed {
		t.Fatal("管理员兼任缺依据必须被拒绝")
	}
	// 非管理员 → 拒绝
	d.Basis = "依据"
	d.Actors[Applicant] = Actor{ID: "alice"}
	d.Actors[Approver] = Actor{ID: "alice"}
	if dec := Evaluate(cfg, d); dec.Allowed || dec.Exempted {
		t.Fatal("非管理员不得享受兼任豁免")
	}
}

func TestAmountEscalation(t *testing.T) {
	cfg := SmallTeamConfig()
	duty := func(amount int) Duty {
		return Duty{
			RequestID: "r1", Amount: amount, Basis: "依据",
			Actors: map[Role]Actor{
				Applicant: {ID: "alice", IsAdmin: true},
				Approver:  {ID: "alice", IsAdmin: true},
			},
		}
	}
	// 低于该对额度 10000：放行
	if dec := Evaluate(cfg, duty(9999)); !dec.Allowed || !dec.Exempted {
		t.Fatalf("低于额度应豁免放行: %+v", dec)
	}
	// 刚好等于额度：加严拒绝
	if dec := Evaluate(cfg, duty(10000)); dec.Allowed {
		t.Fatal("金额达到该对额度必须拒绝兼任")
	}
	// 低于大额线但高于该对额度 → 仍拒绝
	if dec := Evaluate(cfg, duty(20000)); dec.Allowed {
		t.Fatal("超过该对额度必须拒绝")
	}
	// 达到全局大额线：任何对都不许兼任
	if dec := Evaluate(cfg, duty(cfg.LargeAmountThreshold)); dec.Allowed {
		t.Fatal("大额变更不允许兼任")
	}
}

func TestHardPairNeverExempt(t *testing.T) {
	cfg := SmallTeamConfig()
	// 把申请/审批对的配额抬高，它仍不是 Hard，可豁免；但审批/执行是 Hard。
	d := Duty{
		RequestID: "r1", Amount: 1, Basis: "紧急",
		Actors: map[Role]Actor{
			Approver: {ID: "bob", IsAdmin: true},
			Executor: {ID: "bob", IsAdmin: true},
		},
	}
	if dec := Evaluate(cfg, d); dec.Allowed {
		t.Fatal("Hard 角色对不得由管理员兼任")
	}
}

func TestParseConfig(t *testing.T) {
	c := SmallTeamConfig()
	c.Version = "v2"
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v2" || !got.AllowAdminConcurrent {
		t.Fatalf("解析结果不对: %+v", got)
	}
	if _, err := ParseConfig([]byte(`{"version":"x"}`)); err == nil {
		t.Fatal("空角色对应被拒绝")
	}
}

func TestRolesValid(t *testing.T) {
	for _, r := range Roles() {
		if !r.Valid() {
			t.Fatalf("角色 %s 应合法", r)
		}
	}
	if Role("nobody").Valid() {
		t.Fatal("未知角色不应合法")
	}
}
