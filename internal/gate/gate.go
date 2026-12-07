// Package gate 做人工审批闸门的状态流转。
package gate

import (
	"gotask/internal/approval"
	"gotask/internal/model"
)

// 状态取值。
const (
	Pending  = "pending"
	Approved = "approved"
	Rejected = "rejected"
	Expired  = "expired"
)

// Decider 是超时默认动作的判定接口，由 approval.Registry 实现。
type Decider interface {
	Decide(c model.Change) (string, approval.Tier, error)
}

// Machine 管一个闸门的流转。
type Machine struct {
	g      model.Gate
	opened int
}

// New 建闸门。
func New(g model.Gate) (*Machine, error) {
	if g.Name == "" || g.Timeout <= 0 {
		return nil, model.ErrBadOption
	}
	if g.State == "" {
		g.State = Pending
	}
	return &Machine{g: g}, nil
}

// Tick 推进时间，超时未决则置为过期；不落任何默认动作，动作交给策略判定。
func (m *Machine) Tick(now int) string {
	if m.g.State != Pending {
		return m.g.State
	}
	if m.opened == 0 {
		m.opened = now
	}
	if now-m.opened >= m.g.Timeout {
		m.g.State = Expired
	}
	return m.g.State
}

// TickDecide 推进时间；一旦超时，按分档策略把过期闸门落成具体动作：
// auto_approve→approved，auto_reject→rejected，escalate→保持 expired 并记录动作。
// 已决闸门直接返回当前状态，不重复落动作。
func (m *Machine) TickDecide(now int, d Decider) (string, error) {
	state := m.Tick(now)
	if state != Expired || m.g.LastAction != "" {
		return state, nil
	}
	act, _, err := d.Decide(m.g.Change)
	if err != nil {
		return state, err
	}
	m.g.LastAction = act
	switch act {
	case approval.AutoApprove:
		m.g.State = Approved
	case approval.AutoReject:
		m.g.State = Rejected
	case approval.Escalate:
		// 升级期间维持 expired，等待升级审批人 Approve/Reject。
	}
	return m.g.State, nil
}

// Approve 审批通过（含升级审批人对过期闸门的处置），已终态返回错误。
func (m *Machine) Approve() error {
	if m.g.State != Pending && m.g.State != Expired {
		return model.ErrNotPending
	}
	m.g.State = Approved
	return nil
}

// Reject 审批拒绝。
func (m *Machine) Reject() error {
	if m.g.State != Pending && m.g.State != Expired {
		return model.ErrNotPending
	}
	m.g.State = Rejected
	return nil
}

// State 返回当前状态。
func (m *Machine) State() string { return m.g.State }

// LastAction 返回超时后落下的默认动作，空表示尚未落动作。
func (m *Machine) LastAction() string { return m.g.LastAction }

// Change 返回闸门绑定的变更风险事实。
func (m *Machine) Change() model.Change { return m.g.Change }
