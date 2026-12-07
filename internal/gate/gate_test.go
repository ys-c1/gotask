package gate

import (
	"testing"

	"gotask/internal/approval"
	"gotask/internal/model"
)

func TestTickWithoutPolicyKeepsLegacySemantics(t *testing.T) {
	m, err := New(model.Gate{Name: "rel", Timeout: 30})
	if err != nil {
		t.Fatal(err)
	}
	if m.Tick(10) != Pending {
		t.Fatal("应仍待决")
	}
	if m.Tick(50) != Expired {
		t.Fatal("无策略时超时只置过期")
	}
	if m.LastAction() != "" {
		t.Fatal("Tick 不应落默认动作")
	}
}

func TestTickDecideLandsTieredAction(t *testing.T) {
	reg := approval.DefaultRegistry("pay")
	cases := []struct {
		name      string
		change    model.Change
		wantState string
		wantAct   string
	}{
		{"低风险自动放行", model.Change{Amount: 1000, BlastRadius: 1}, Approved, approval.AutoApprove},
		{"中风险升级挂起", model.Change{Amount: 200_000, BlastRadius: 5}, Expired, approval.Escalate},
		{"高风险自动拒绝", model.Change{Amount: 20_000_000, BlastRadius: 20_000}, Rejected, approval.AutoReject},
		{"子流程不静默放行", model.Change{Amount: 1000, BlastRadius: 1, Subflow: "pay"}, Expired, approval.Escalate},
	}
	for _, c := range cases {
		m, err := New(model.Gate{Name: "g", Timeout: 30, Change: c.change})
		if err != nil {
			t.Fatal(err)
		}
		// 首 Tick 开闸计时，第二次越过超时点才落默认动作。
		if _, err := m.TickDecide(10, reg); err != nil {
			t.Fatalf("%s: 首次推进出错 %v", c.name, err)
		}
		state, err := m.TickDecide(40, reg)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if state != c.wantState || m.LastAction() != c.wantAct {
			t.Fatalf("%s: state=%s action=%s，期望 %s/%s", c.name, state, m.LastAction(), c.wantState, c.wantAct)
		}
	}
}

func TestTickDecideIdempotentAndEscalation(t *testing.T) {
	reg := approval.DefaultRegistry()
	m, _ := New(model.Gate{Name: "g", Timeout: 30,
		Change: model.Change{Amount: 200_000, BlastRadius: 5}})
	_ = m.Tick(10)
	if _, err := m.TickDecide(40, reg); err != nil {
		t.Fatal(err)
	}
	// 再次 Tick 不重复落动作
	if _, err := m.TickDecide(100, reg); err != nil || m.State() != Expired {
		t.Fatalf("升级档应保持过期挂起：%s %v", m.State(), err)
	}
	// 升级审批人处置
	if err := m.Approve(); err != nil || m.State() != Approved {
		t.Fatalf("升级后应可人工通过：%s %v", m.State(), err)
	}
	// 已终态再操作报错
	if err := m.Reject(); err != model.ErrNotPending {
		t.Fatalf("终态应报 ErrNotPending，实为 %v", err)
	}
}

func TestTickDecideUnknownSubflowErrors(t *testing.T) {
	reg := approval.DefaultRegistry()
	m, _ := New(model.Gate{Name: "g", Timeout: 30,
		Change: model.Change{Amount: 1, Subflow: "ghost"}})
	_ = m.Tick(10)
	state, err := m.TickDecide(40, reg)
	if err != model.ErrNoPolicy || state != Expired {
		t.Fatalf("子流程缺策略应报错且保持过期：state=%s err=%v", state, err)
	}
}
