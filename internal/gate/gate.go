// Package gate 做人工审批闸门的状态流转。
package gate

import "gotask/internal/model"

// 状态取值。
const (
	Pending  = "pending"
	Approved = "approved"
	Rejected = "rejected"
	Expired  = "expired"
)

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

// Tick 推进时间，超时未决则置为过期。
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

// Approve 审批通过，非待决状态返回错误。
func (m *Machine) Approve() error {
	if m.g.State != Pending {
		return model.ErrRejected
	}
	m.g.State = Approved
	return nil
}

// Reject 审批拒绝。
func (m *Machine) Reject() error {
	if m.g.State != Pending {
		return model.ErrRejected
	}
	m.g.State = Rejected
	return nil
}

// State 返回当前状态。
func (m *Machine) State() string { return m.g.State }
