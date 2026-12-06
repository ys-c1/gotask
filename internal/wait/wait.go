// Package wait 管理等待外部回调的任务。
//
// 两条硬约束：
//   - 等待必须有超时，回调丢失时由 Tick 置为过期，不能无限悬挂；
//   - 等待标记必须整体落存储，重启后仍能凭期望的回调标识继续匹配。
//
// 回调标识不匹配时只忽略，不唤醒任务。
package wait

import (
	"errors"
	"fmt"

	"gotask/internal/model"
)

// 等待状态。
const (
	Pending = "pending"
	Resumed = "resumed"
	Expired = "expired"
)

var (
	// ErrNoTimeout 表示等待没有超时，禁止创建。
	ErrNoTimeout = errors.New("等待必须有超时")
	// ErrDuplicate 表示同一任务的同一步骤已经在等待。
	ErrDuplicate = errors.New("该等待已存在")
	// ErrInvalidRecord 表示存储中的等待标记缺少必填字段，无法安全恢复。
	ErrInvalidRecord = errors.New("等待标记缺少必填字段")
)

// Record 是等待标记。除审计字段外，下列字段必须落存储：
//
//	TaskID     任务实例，回调到达后据此定位任务
//	Step       被阻塞的步骤
//	CallbackID 期望的回调标识，重启后据此判断在等谁
//	State      pending/resumed/expired，重启后不能把已结束的等待重新挂起
//	Deadline   绝对超时时刻；缺失时可由 OpenedAt+Timeout 恢复
//	OpenedAt   等待开始时刻，用于重算 Deadline
//	Timeout    等待时长（秒），用于重算 Deadline
type Record struct {
	TaskID     string `json:"task_id"`
	Step       string `json:"step"`
	CallbackID string `json:"callback_id"`
	State      string `json:"state"`
	OpenedAt   int    `json:"opened_at"`
	Timeout    int    `json:"timeout"`
	Deadline   int    `json:"deadline"`
}

// normalize 校验必填字段并补齐可由 OpenedAt+Timeout 推导的 Deadline。
func normalize(r *Record) error {
	if r.TaskID == "" || r.Step == "" || r.CallbackID == "" || r.State == "" {
		return ErrInvalidRecord
	}
	switch r.State {
	case Pending:
	case Resumed, Expired:
		return nil
	default:
		return fmt.Errorf("%w: 未知状态 %q", ErrInvalidRecord, r.State)
	}
	if r.Deadline <= 0 {
		if r.OpenedAt <= 0 || r.Timeout <= 0 {
			return ErrNoTimeout
		}
		r.Deadline = r.OpenedAt + r.Timeout
	}
	if r.Timeout <= 0 && r.OpenedAt > 0 && r.Deadline > r.OpenedAt {
		r.Timeout = r.Deadline - r.OpenedAt
	}
	return nil
}

// Store 是等待标记的持久化接口。实现必须保证 Put 落盘后才返回。
type Store interface {
	Put(Record) error
	All() ([]Record, error)
}

// Manager 管一组等待标记。
type Manager struct {
	store  Store
	waits  map[string]*Record
	broken []Record // 重启时无法恢复的标记，保留供排查
}

// Open 从存储恢复等待。只有完整且处于 pending 的标记会被重新挂起；
// 缺少必填字段的标记进入 Broken，任务保持未恢复（不会被误唤醒或误过期）。
func Open(s Store) (*Manager, error) {
	if s == nil {
		return nil, model.ErrBadOption
	}
	m := &Manager{store: s, waits: map[string]*Record{}}
	recs, err := s.All()
	if err != nil {
		return nil, err
	}
	for _, orig := range recs {
		r := orig
		if err := normalize(&r); err != nil {
			m.broken = append(m.broken, orig)
			continue
		}
		if r.State != Pending {
			continue
		}
		m.waits[key(r.TaskID, r.Step)] = &r
	}
	return m, nil
}

// Begin 登记一次等待。timeout 必须为正，等待从 now 起算。
func (m *Manager) Begin(taskID, step, callbackID string, timeout, now int) (*Record, error) {
	if taskID == "" || step == "" || callbackID == "" {
		return nil, fmt.Errorf("%w: 任务、步骤与回调标识不能为空", model.ErrBadOption)
	}
	if timeout <= 0 {
		return nil, ErrNoTimeout
	}
	k := key(taskID, step)
	if _, ok := m.waits[k]; ok {
		return nil, ErrDuplicate
	}
	r := &Record{
		TaskID:     taskID,
		Step:       step,
		CallbackID: callbackID,
		State:      Pending,
		OpenedAt:   now,
		Timeout:    timeout,
		Deadline:   now + timeout,
	}
	if err := m.store.Put(*r); err != nil {
		return nil, err
	}
	m.waits[k] = r
	return r, nil
}

// Callback 投递一个外部回调。只有任务、步骤与回调标识都匹配时才唤醒；
// 不匹配的回调被忽略，等待保持 pending。
func (m *Manager) Callback(taskID, step, callbackID string, now int) (bool, error) {
	k := key(taskID, step)
	r, ok := m.waits[k]
	if !ok {
		return false, nil
	}
	if r.CallbackID != callbackID {
		return false, nil
	}
	next := *r
	next.State = Resumed
	if err := m.store.Put(next); err != nil {
		return false, err
	}
	r.State = Resumed
	delete(m.waits, k)
	return true, nil
}

// Tick 推进时间，把超过 Deadline 的等待置为过期。
// Deadline 为 0 的标记不会被过期处理（仅供对照实验构造，生产入口禁止）。
func (m *Manager) Tick(now int) ([]Record, error) {
	var expired []Record
	for k, r := range m.waits {
		if r.Deadline <= 0 || now < r.Deadline {
			continue
		}
		next := *r
		next.State = Expired
		if err := m.store.Put(next); err != nil {
			return expired, err
		}
		r.State = Expired
		expired = append(expired, *r)
		delete(m.waits, k)
	}
	return expired, nil
}

// Pending 返回仍在等待的标记副本。
func (m *Manager) Pending() []Record {
	out := make([]Record, 0, len(m.waits))
	for _, r := range m.waits {
		out = append(out, *r)
	}
	sortRecords(out)
	return out
}

// Broken 返回重启时因字段缺失而无法恢复的标记。
func (m *Manager) Broken() []Record {
	return append([]Record(nil), m.broken...)
}

func key(taskID, step string) string { return taskID + "\x00" + step }

func sortRecords(rs []Record) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0; j-- {
			if rs[j-1].TaskID < rs[j].TaskID ||
				(rs[j-1].TaskID == rs[j].TaskID && rs[j-1].Step < rs[j].Step) {
				break
			}
			rs[j-1], rs[j] = rs[j], rs[j-1]
		}
	}
}
