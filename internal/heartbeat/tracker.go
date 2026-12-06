package heartbeat

import (
	"fmt"

	"gotask/internal/model"
)

// Lease 是一个任务当前的心跳租约。
type Lease struct {
	TaskID      string
	Executor    string
	Epoch       int64 // 租约纪元：每次换执行者 +1
	State       string
	LastBeat    int // 最近一次有效心跳的逻辑时刻
	OpenedAt    int // 本次纪元建立（派发/重派）时刻
	SuspectAt   int // 进入续期宽限的时刻，0 表示尚未进入
	EvictedAt   int // 摘除时刻
	Renewals    int // 宽限内续期成功次数
	EvictReason string
}

// Event 是 Tracker 产出的一条事件，供上层审计、计数与仿真核对。
type Event struct {
	Type     string
	TaskID   string
	Executor string
	Epoch    int64
	At       int
	Reason   string
	Detail   string
}

// Counters 是核对用的累计计数。
type Counters struct {
	Assigns         int
	BeatsAccepted   int
	StaleRejects    int
	UnknownRejects  int
	Suspects        int
	Renewals        int
	Evictions       int
	Reassigns       int
	ConnUpReports   int
	ConnDownReports int
}

// Tracker 是调度侧的心跳租约管理器。
//
// 它只做整数逻辑时钟下的状态流转，不碰真实网络与 goroutine：执行者侧
// 周期性调用 Beat 上报，调度侧每个 tick 调用 Tick 推进。非并发安全，
// 由调度循环串行驱动（与 dag.Graph 的同步执行模型一致）。
type Tracker struct {
	cfg    Config
	leases map[string]*Lease
	conns  map[string]ConnState // key：执行者编号（连接属于执行者/节点）
	events []Event
	counts Counters
}

// NewTracker 建租约管理器。
func NewTracker(cfg Config) (*Tracker, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Tracker{
		cfg:    cfg,
		leases: map[string]*Lease{},
		conns:  map[string]ConnState{},
	}, nil
}

// Config 返回当前配置（仿真按 h 复制配置后重建 Tracker）。
func (t *Tracker) Config() Config { return t.cfg }

// Assign 首次把任务派给执行者，建立 Epoch=1 的租约；now 同时作为
// 租约起点（等价于派发即一次注册心跳）。
func (t *Tracker) Assign(taskID, executor string, now int) (*Lease, error) {
	if taskID == "" || executor == "" {
		return nil, fmt.Errorf("%w: TaskID 与 Executor 不能为空", model.ErrBadOption)
	}
	if _, ok := t.leases[taskID]; ok {
		return nil, fmt.Errorf("%w: 任务 %s 已有租约，更换执行者请调用 Reassign",
			model.ErrBadOption, taskID)
	}
	l := &Lease{
		TaskID:   taskID,
		Executor: executor,
		Epoch:    1,
		State:    StateLeased,
		LastBeat: now,
		OpenedAt: now,
	}
	t.leases[taskID] = l
	t.counts.Assigns++
	t.record(Event{Type: EvAssign, TaskID: taskID, Executor: executor, Epoch: 1, At: now})
	return l, nil
}

// Reassign 在执行者变更（摘除后重派或主动迁移）时切换持有者并把纪元 +1。
// 纪元递增后，旧执行者带着旧 Epoch/旧 Executor 的心跳全部被 Beat 拒绝，
// 从而保证“任务还在旧执行者处跑”时其心跳不能再续期、不能影响新租约。
func (t *Tracker) Reassign(taskID, newExecutor string, now int) (*Lease, error) {
	l, ok := t.leases[taskID]
	if !ok {
		return nil, fmt.Errorf("%w: task=%s", ErrUnknownTask, taskID)
	}
	if newExecutor == "" {
		return nil, fmt.Errorf("%w: 新执行者不能为空", model.ErrBadOption)
	}
	old := l.Executor
	l.Executor = newExecutor
	l.Epoch++
	l.State = StateLeased
	l.LastBeat = now
	l.OpenedAt = now
	l.SuspectAt = 0
	l.EvictedAt = 0
	l.EvictReason = ""
	t.counts.Reassigns++
	t.record(Event{
		Type: EvReassign, TaskID: taskID, Executor: newExecutor, Epoch: l.Epoch, At: now,
		Detail: old + " -> " + newExecutor,
	})
	return l, nil
}

// Beat 处理一条心跳。
//
// 校验顺序：任务编号非空 → 任务存在 → 租约未摘除 → 纪元与执行者都与
// 当前持有者一致。任一不符都计为陈旧/未知心跳并产生事件，返回错误；
// 有效心跳刷新 LastBeat，若租约正处于续期宽限，则本次心跳就是那一次
// 续期机会，租约回到 Leased 并累计 Renewals。
func (t *Tracker) Beat(b Beat) error {
	if b.TaskID == "" {
		return fmt.Errorf("%w: 心跳必须携带任务编号", model.ErrBadOption)
	}
	l, ok := t.leases[b.TaskID]
	if !ok {
		t.counts.UnknownRejects++
		t.record(Event{Type: EvUnknownTask, TaskID: b.TaskID, Executor: b.Executor, Epoch: b.Epoch, At: b.At})
		return fmt.Errorf("%w: task=%s", ErrUnknownTask, b.TaskID)
	}
	if l.State == StateEvicted {
		t.rejectStale(l, b, "租约已摘除，迟到心跳不能复活")
		return fmt.Errorf("%w: task=%s epoch=%d", ErrLeaseEvicted, b.TaskID, b.Epoch)
	}
	if b.Epoch != l.Epoch || b.Executor != l.Executor {
		t.rejectStale(l, b, fmt.Sprintf("当前持有者=%s epoch=%d", l.Executor, l.Epoch))
		return fmt.Errorf("%w: task=%s 收到 epoch=%d executor=%s，当前 epoch=%d executor=%s",
			ErrStaleEpoch, b.TaskID, b.Epoch, b.Executor, l.Epoch, l.Executor)
	}
	wasSuspect := l.State == StateSuspect
	// 乱序/延迟到达的同纪元心跳不把时钟往回拨。
	if b.At > l.LastBeat {
		l.LastBeat = b.At
	}
	l.State = StateLeased
	l.SuspectAt = 0
	t.counts.BeatsAccepted++
	if wasSuspect {
		l.Renewals++
		t.counts.Renewals++
		t.record(Event{
			Type: EvRenewed, TaskID: l.TaskID, Executor: l.Executor, Epoch: l.Epoch, At: b.At,
		})
	}
	return nil
}

func (t *Tracker) rejectStale(l *Lease, b Beat, detail string) {
	t.counts.StaleRejects++
	t.record(Event{
		Type: EvStaleBeat, TaskID: l.TaskID, Executor: b.Executor, Epoch: b.Epoch, At: b.At,
		Reason: detail,
		Detail: fmt.Sprintf("当前 epoch=%d executor=%s", l.Epoch, l.Executor),
	})
}

// ReportConn 上报传输层连接分路状态（TCP/gRPC stream 等的连通性）。
// 连接信号与应用心跳是两条独立上报路径：它只记录与发事件、参与摘除
// 归因，绝不单独触发摘除——连接抖动不应误杀任务。
func (t *Tracker) ReportConn(executor string, up bool, now int) Event {
	cur := ConnState{Executor: executor, Up: up, At: now}
	t.conns[executor] = cur
	typ := EvConnUp
	if up {
		t.counts.ConnUpReports++
	} else {
		typ = EvConnDown
		t.counts.ConnDownReports++
	}
	ev := Event{Type: typ, Executor: executor, At: now}
	t.record(ev)
	return ev
}

// ConnUp 返回某执行者最近一次连接分路状态；从未上报时返回 false。
func (t *Tracker) ConnUp(executor string) bool {
	return t.conns[executor].Up
}

// Tick 推进一个逻辑时钟拍，返回本拍产生的状态事件（同时进入 Events 全量）。
//
// 状态机（设末次有效心跳时刻为 L）：
//   - now >= L + LeaseDur：Leased → Suspect，打开“一次续期机会”窗口；
//   - Suspect 下 now >= L + EvictAfter（= LeaseDur + GraceDur）：
//     → Evicted，按连接分路归因 network/stalled；
//   - 宽限内心跳由 Beat 拉回 Leased。
//
// 两个截止时刻在同一拍同时到达时（GraceIntervals=0 的无宽限对照），
// 同一拍内完成 Suspect→Evict，使对照策略的摘除时刻严格等于 h。
func (t *Tracker) Tick(now int) []Event {
	var out []Event
	for _, l := range t.leases {
		if l.State == StateEvicted {
			continue
		}
		leaseDeadline := l.LastBeat + t.cfg.LeaseDur()
		evictDeadline := l.LastBeat + t.cfg.EvictAfter()

		if l.State == StateLeased && now >= leaseDeadline {
			l.State = StateSuspect
			l.SuspectAt = now
			t.counts.Suspects++
			ev := Event{
				Type: EvSuspect, TaskID: l.TaskID, Executor: l.Executor,
				Epoch: l.Epoch, At: now,
			}
			t.record(ev)
			out = append(out, ev)
		}
		if l.State == StateSuspect && now >= evictDeadline {
			l.State = StateEvicted
			l.EvictedAt = now
			l.EvictReason = t.classify(l)
			t.counts.Evictions++
			ev := Event{
				Type: EvEvict, TaskID: l.TaskID, Executor: l.Executor,
				Epoch: l.Epoch, At: now, Reason: l.EvictReason,
			}
			t.record(ev)
			out = append(out, ev)
		}
	}
	return out
}

// classify 用两条分路信号给摘除归因：连接分路断开 → 网络问题；
// 连接仍通（或从未上报连接状态，保守按“未见断连”处理）而心跳枯竭
// → 进程卡住/单步超长。
func (t *Tracker) classify(l *Lease) string {
	if c, ok := t.conns[l.Executor]; ok && !c.Up {
		return ReasonNetwork
	}
	return ReasonStalled
}

// Lease 取任务租约快照指针（调用方不应修改；仿真在 Reassign 前读关键字段）。
func (t *Tracker) Lease(taskID string) (*Lease, bool) {
	l, ok := t.leases[taskID]
	return l, ok
}

// Counts 返回累计计数副本。
func (t *Tracker) Counts() Counters { return t.counts }

// Events 返回截至目前的全部事件副本。
func (t *Tracker) Events() []Event {
	out := make([]Event, len(t.events))
	copy(out, t.events)
	return out
}

func (t *Tracker) record(ev Event) { t.events = append(t.events, ev) }
