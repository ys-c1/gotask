package zombie

import (
	"fmt"
	"sort"
	"sync"

	"gotask/internal/model"
)

// ReassignHook 是重派时的 worker 分配钩子：调度器可注入“重新入队并分配
// 新 worker”的真实动作（投递消息队列/选 worker）。返回新 worker 标识。
// 为 nil 时 Registry 使用内置的确定性兜底分配，保证判定后一定自动重派，
// 而不是只打标记。
type ReassignHook func(t *Task, now int) (worker string, err error)

// ScanStats 记录一次 Scan 的处置计数。
type ScanStats struct {
	Scanned    int
	Alive      int
	Suspect    int
	Zombie     int
	Reassigned int
	Dead       int
}

// Registry 是带持久化信号的任务队列与僵尸扫描器。
//
// 所有信号更新都立即落盘（Store）并写审计日志（Journal，可选）；
// Scan 是调度器的周期 tick：判定僵尸后在同一轮内自动重派，
// 不允许出现“只标记不处理”。
type Registry struct {
	store   Store
	journal *Journal
	policy  Policy
	mode    Mode

	// OnReassign 可由外层调度器注入真实重派动作；nil 用内置兜底。
	OnReassign ReassignHook

	mu sync.Mutex
}

// NewRegistry 建队列扫描器。store 决定持久化方式；journal 可为 nil。
func NewRegistry(store Store, p Policy, mode Mode, journal *Journal) (*Registry, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: store 不能为空", model.ErrBadOption)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &Registry{store: store, journal: journal, policy: p, mode: mode}, nil
}

// Policy 返回当前阈值。
func (r *Registry) Policy() Policy { return r.policy }

// Mode 返回当前判定版本。
func (r *Registry) Mode() Mode { return r.mode }

// LastProgressAt 回查指定任务最近一次进度时间（来自持久化任务记录）。
func (r *Registry) LastProgressAt(id string) (int, bool) {
	t, ok := r.store.Get(id)
	if !ok {
		return 0, false
	}
	return t.LastProgressAt, true
}

// Get 取任务副本。
func (r *Registry) Get(id string) (Task, bool) { return r.store.Get(id) }

// List 按 ID 排序列出全部任务。
func (r *Registry) List() []Task { return r.store.List() }

// Enqueue 入队一条新任务（状态 queued）。
func (r *Registry) Enqueue(id string, now int) (*Task, error) {
	if id == "" {
		return nil, ErrTaskNotFound
	}
	if _, exists := r.store.Get(id); exists {
		return nil, fmt.Errorf("%w: 任务 %s 已存在", ErrTaskNotFound, id)
	}
	t := &Task{
		ID:        id,
		State:     StateQueued,
		Attempt:   0,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := r.store.Upsert(t); err != nil {
		return nil, err
	}
	_ = r.journal.Append(JournalEvent{At: now, Kind: EvtEnqueue, TaskID: id})
	cp, _ := r.store.Get(id)
	return &cp, nil
}

// Dispatch 把任务派给 worker，开启第 attempt 代次；
// 派发时刻同时初始化心跳与进度时间，保证新代次不会被旧信号误判。
func (r *Registry) Dispatch(id, worker string, now int) (*Task, error) {
	t, ok := r.store.Get(id)
	if !ok {
		return nil, ErrTaskNotFound
	}
	if t.State != StateQueued {
		return nil, fmt.Errorf("%w: %s 当前状态 %s，不能派发", ErrNotRunning, id, t.State)
	}
	t.State = StateRunning
	t.Attempt++
	t.Worker = worker
	t.DispatchedAt = now
	t.LastHeartbeatAt = now
	t.LastProgressAt = now
	t.ProgressSeq = 0
	t.BadStreak = 0
	t.LastReasons = nil
	t.UpdatedAt = now
	if err := r.store.Upsert(&t); err != nil {
		return nil, err
	}
	_ = r.journal.Append(JournalEvent{
		At: now, Kind: EvtDispatch, TaskID: id, Attempt: t.Attempt, Worker: worker,
		HBAt: now, PGAt: now,
	})
	cp, _ := r.store.Get(id)
	return &cp, nil
}

// Heartbeat 记录一次心跳到达（信号一）。
func (r *Registry) Heartbeat(id string, now int) error {
	t, ok := r.store.Get(id)
	if !ok {
		return ErrTaskNotFound
	}
	if t.State != StateRunning {
		return fmt.Errorf("%w: %s 状态 %s", ErrNotRunning, id, t.State)
	}
	t.LastHeartbeatAt = now
	t.UpdatedAt = now
	return r.store.Upsert(&t)
}

// ReportProgress 记录一次任务推进（信号二）。seq 为单调检查点序号，
// 传入更小的 seq 视为过期上报并拒绝；seq 为 0 时只更新时间。
func (r *Registry) ReportProgress(id string, now, seq int) error {
	t, ok := r.store.Get(id)
	if !ok {
		return ErrTaskNotFound
	}
	if t.State != StateRunning {
		return fmt.Errorf("%w: %s 状态 %s", ErrNotRunning, id, t.State)
	}
	if seq != 0 && seq < t.ProgressSeq {
		return fmt.Errorf("%w: %s seq %d < %d", ErrStaleProgress, id, seq, t.ProgressSeq)
	}
	t.LastProgressAt = now
	if seq > t.ProgressSeq {
		t.ProgressSeq = seq
	}
	t.UpdatedAt = now
	if err := r.store.Upsert(&t); err != nil {
		return err
	}
	return r.journal.Append(JournalEvent{
		At: now, Kind: EvtProgress, TaskID: id, Attempt: t.Attempt,
		PGAt: now, Seq: t.ProgressSeq, Worker: t.Worker,
	})
}

// Complete 标记任务成功。
func (r *Registry) Complete(id string, now int) error {
	t, ok := r.store.Get(id)
	if !ok {
		return ErrTaskNotFound
	}
	t.State = StateSucceeded
	t.UpdatedAt = now
	if err := r.store.Upsert(&t); err != nil {
		return err
	}
	return r.journal.Append(JournalEvent{At: now, Kind: EvtComplete, TaskID: id, Attempt: t.Attempt})
}

// Fail 标记任务业务失败。
func (r *Registry) Fail(id string, now int, detail string) error {
	t, ok := r.store.Get(id)
	if !ok {
		return ErrTaskNotFound
	}
	t.State = StateFailed
	t.UpdatedAt = now
	if err := r.store.Upsert(&t); err != nil {
		return err
	}
	return r.journal.Append(JournalEvent{At: now, Kind: EvtFail, TaskID: id, Attempt: t.Attempt, Detail: detail})
}

// Scan 执行一轮僵尸扫描，返回每个 running 任务的判定；
// 对确认僵尸自动执行重派或在重派上限耗尽时置 dead。
func (r *Registry) Scan(now int) ([]Verdict, ScanStats, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	tasks := r.store.List()
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	sort.Strings(ids)

	var verdicts []Verdict
	var st ScanStats
	for _, id := range ids {
		t, ok := r.store.Get(id)
		if !ok {
			continue
		}
		if t.State != StateRunning {
			continue
		}
		st.Scanned++

		reasons := RawReasons(r.mode, &t, now, r.policy)
		if len(reasons) == 0 {
			// 信号恢复：清零连续命中计数。
			if t.BadStreak != 0 || len(t.LastReasons) != 0 {
				t.BadStreak = 0
				t.LastReasons = nil
				t.UpdatedAt = now
				if err := r.store.Upsert(&t); err != nil {
					return verdicts, st, err
				}
			}
			v := Detect(r.mode, &t, now, r.policy)
			verdicts = append(verdicts, v)
			st.Alive++
			continue
		}

		t.BadStreak++
		t.LastReasons = reasons
		t.UpdatedAt = now
		if err := r.store.Upsert(&t); err != nil {
			return verdicts, st, err
		}
		_ = r.journal.Append(JournalEvent{
			At: now, Kind: EvtVerdict, TaskID: id, Attempt: t.Attempt,
			HBAt: t.LastHeartbeatAt, PGAt: t.LastProgressAt,
			Reasons: append([]string(nil), reasons...), Detail: "candidate",
		})

		v := Detect(r.mode, &t, now, r.policy)
		verdicts = append(verdicts, v)
		if v.Kind == VerdictSuspect {
			st.Suspect++
			continue
		}
		if v.Kind != VerdictZombie {
			continue
		}
		st.Zombie++
		if err := r.autoReassign(&t, now, reasons); err != nil {
			return verdicts, st, err
		}
		if t.State == StateDead {
			st.Dead++
		} else {
			st.Reassigned++
		}
	}
	return verdicts, st, nil
}

// autoReassign 执行僵尸处置：未达上限则自动重派（新代次立即重新派发，
// 重置信号）；达到上限则转 dead 终态并审计。
func (r *Registry) autoReassign(t *Task, now int, reasons []string) error {
	if t.Reassigns >= r.policy.MaxReassign {
		t.State = StateDead
		t.UpdatedAt = now
		if err := r.store.Upsert(t); err != nil {
			return err
		}
		return r.journal.Append(JournalEvent{
			At: now, Kind: EvtDead, TaskID: t.ID, Attempt: t.Attempt,
			Reasons: append([]string(nil), reasons...),
			Detail:  fmt.Sprintf("重派上限 %d 耗尽", r.policy.MaxReassign),
		})
	}

	oldWorker := t.Worker
	worker := fmt.Sprintf("retry-worker-%s-%d", t.ID, t.Reassigns+2)
	if r.OnReassign != nil {
		w, err := r.OnReassign(t, now)
		if err != nil {
			return err
		}
		if w != "" {
			worker = w
		}
	}

	t.Reassigns++
	t.Attempt++
	t.State = StateRunning // 自动重派即重新派发：同一轮内进入新代次 running
	t.Worker = worker
	t.DispatchedAt = now
	t.LastHeartbeatAt = now
	t.LastProgressAt = now
	t.ProgressSeq = 0
	t.BadStreak = 0
	t.LastReasons = nil
	t.UpdatedAt = now
	if err := r.store.Upsert(t); err != nil {
		return err
	}
	return r.journal.Append(JournalEvent{
		At: now, Kind: EvtReassign, TaskID: t.ID, Attempt: t.Attempt,
		Worker: worker, Reasons: append([]string(nil), reasons...),
		Detail: fmt.Sprintf("from=%s reassigns=%d", oldWorker, t.Reassigns),
	})
}

// Reassign 是对外暴露的单次自动重派入口（通常由 Scan 内部调用，
// 也可供外部调度器在收到其他僵尸信号时显式触发）。
func (r *Registry) Reassign(id string, now int, reasons []string) (*Task, error) {
	t, ok := r.store.Get(id)
	if !ok {
		return nil, ErrTaskNotFound
	}
	if t.State != StateRunning {
		return nil, fmt.Errorf("%w: %s 状态 %s", ErrNotRunning, id, t.State)
	}
	if len(reasons) == 0 {
		reasons = []string{ReasonProgressStall}
	}
	if err := r.autoReassign(&t, now, reasons); err != nil {
		return nil, err
	}
	cp, _ := r.store.Get(id)
	return &cp, nil
}
