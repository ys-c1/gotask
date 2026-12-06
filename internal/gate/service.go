// service.go 是闸门协调器：把“闸门置终态、任务出等待列表、释放持有配额”
// 三类迁移收敛到同一个事务里，并提供进程重启后的重建与兜底扫描。
package gate

import (
	"errors"
	"fmt"
	"sort"

	"gotask/internal/model"
)

// 领域错误。
var (
	ErrGateNotFound = errors.New("闸门不存在")
	ErrNotPending   = errors.New("闸门已不是待决状态")
)

// Service 在 Store 之上提供闸门超时与释放的用例。
type Service struct {
	store *Store
}

// NewService 建协调器，存储由调用方经 Open 提供（重启后重放重建）。
func NewService(st *Store) *Service { return &Service{store: st} }

// Store 暴露底层存储，供测试“关掉再开”与统计使用。
func (svc *Service) Store() *Store { return svc.store }

// AddGate 登记一个待决闸门，截止时刻在入表时算死。
func (svc *Service) AddGate(name string, timeout, now int) error {
	if name == "" || timeout <= 0 {
		return fmt.Errorf("%w: 闸门名或超时非法", model.ErrBadOption)
	}
	return svc.store.Update(func(tx *Tx) error {
		// 闭包运行在 Store 已持锁状态，只能调用 *Locked 读取，禁止重复加锁。
		if _, ok := svc.store.gateLocked(name); ok {
			return fmt.Errorf("%w: 闸门重复 %s", model.ErrBadOption, name)
		}
		tx.UpsertGate(GateRecord{
			Name:     name,
			Timeout:  timeout,
			OpenedAt: now,
			Deadline: now + timeout,
			State:    Pending,
		})
		return nil
	})
}

// Enqueue 把任务挂到闸门的等待列表；hold 为任务等待期间持有的配额/许可，可为零。
func (svc *Service) Enqueue(taskID, gateName string, holdAmount, now int) error {
	if taskID == "" || gateName == "" {
		return fmt.Errorf("%w: 任务或闸门名为空", model.ErrBadOption)
	}
	return svc.store.Update(func(tx *Tx) error {
		g, ok := svc.store.gateLocked(gateName)
		if !ok {
			return ErrGateNotFound
		}
		if g.State != Pending {
			return fmt.Errorf("%w: 闸门 %s 状态为 %s", ErrNotPending, gateName, g.State)
		}
		if _, ok := svc.store.taskLocked(taskID); ok {
			return fmt.Errorf("%w: 任务重复 %s", model.ErrBadOption, taskID)
		}
		tx.UpsertTask(WaitingTask{
			ID:        taskID,
			GateName:  gateName,
			State:     TaskWaiting,
			CreatedAt: now,
			Deadline:  g.Deadline,
		})
		if holdAmount > 0 {
			tx.UpsertHold(Hold{TaskID: taskID, Amount: holdAmount})
		}
		return nil
	})
}

// RemoveGate 删除闸门记录（其等待任务成为孤儿，靠 Sweep 兜底回收）。
func (svc *Service) RemoveGate(gateName string) error {
	return svc.store.Update(func(tx *Tx) error {
		if _, ok := svc.store.gateLocked(gateName); !ok {
			return ErrGateNotFound
		}
		tx.DeleteGate(gateName)
		return nil
	})
}

// Approve / Reject 是人工终态，同样走单事务迁移。
func (svc *Service) Approve(gateName string) error {
	return svc.terminal(gateName, Approved, TaskReleased)
}

// Reject 拒绝闸门。
func (svc *Service) Reject(gateName string) error {
	return svc.terminal(gateName, Rejected, TaskRejected)
}

// terminal 把闸门与其全部等待任务在同一事务内迁到终态。
func (svc *Service) terminal(gateName, gateState, taskState string) error {
	return svc.store.Update(func(tx *Tx) error {
		g, ok := svc.store.gateLocked(gateName)
		if !ok {
			return ErrGateNotFound
		}
		if g.State != Pending {
			return fmt.Errorf("%w: %s", ErrNotPending, g.State)
		}
		g.State = gateState
		tx.UpsertGate(g)
		svc.releaseWaitingLocked(tx, g.Name, taskState)
		return nil
	})
}

// releaseWaitingLocked 把某闸门等待列表上的任务整体迁到 taskState 并释放配额
// （M2+M3）。调用方必须已持有 store 锁（即处在事务闭包内）。
func (svc *Service) releaseWaitingLocked(tx *Tx, gateName, taskState string) []string {
	var ids []string
	for _, t := range svc.store.waitingByGateLocked(gateName) {
		t.State = taskState
		tx.UpsertTask(t) // M2：任务出等待列表
		if _, held := svc.store.holdLocked(t.ID); held {
			tx.DeleteHold(t.ID) // M3：释放等待期间占住的配额/许可
		}
		ids = append(ids, t.ID)
	}
	return ids
}

// Timeout 是正确实现：超时后必须完成的迁移集合在同一个事务里一步到位。
//
// 迁移集合（任一缺失都会留下不可回收物）：
//
//	M1 闸门 pending -> expired（终态化）
//	M2 该闸门等待列表上的每个任务 waiting -> expired 并出列
//	M3 释放这些任务等待期间持有的配额/许可
//
// 三者打成一条 WAL：崩溃只可能发生在写日志之前（整体没发生）或之后
// （整体已生效），不存在“闸门过期了、任务还挂着”的中间态。
func (svc *Service) Timeout(gateName string, now int) (bool, error) {
	return svc.timeout(gateName, now, nil)
}

// TimeoutWithCrash 仅供验证：在提交前注入一次崩溃。
func (svc *Service) TimeoutWithCrash(gateName string, now int) (bool, error) {
	injected := false
	return svc.timeout(gateName, now, func() bool {
		if !injected {
			injected = true
			return true
		}
		return false
	})
}

func (svc *Service) timeout(gateName string, now int, beforeCommit func() bool) (bool, error) {
	committed := false
	err := svc.store.update(func(tx *Tx) error {
		g, ok := svc.store.gateLocked(gateName)
		if !ok {
			return ErrGateNotFound
		}
		if g.State != Pending {
			return nil // 已决闸门幂等：不再产生迁移
		}
		if now < g.Deadline {
			return nil // 未到点，空事务
		}
		// M1
		g.State = Expired
		tx.UpsertGate(g)
		// M2 + M3
		svc.releaseWaitingLocked(tx, gateName, TaskExpired)
		// 只有真正登记了操作，本次才算一次提交（空事务不落 WAL）。
		committed = len(tx.ops) > 0
		return nil
	}, beforeCommit)
	return committed, err
}

// TimeoutTwoPhase 是评审指出的缺陷实现：先过期闸门（事务一），再释放任务
// （事务二），两步之间崩溃即留下悬挂任务。between 在事务一提交后、事务二
// 提交前触发，用于对照实验。
func (svc *Service) TimeoutTwoPhase(gateName string, now int, between func() bool) error {
	// 事务一：只做 M1（闸门置过期），M2/M3 尚未发生。
	err := svc.store.Update(func(tx *Tx) error {
		g, ok := svc.store.gateLocked(gateName)
		if !ok {
			return ErrGateNotFound
		}
		if g.State != Pending || now < g.Deadline {
			return nil
		}
		g.State = Expired
		tx.UpsertGate(g)
		return nil
	})
	if err != nil {
		return err
	}
	if between != nil && between() {
		return ErrCrashed
	}
	// 事务二：补做 M2/M3。崩溃后重启不会有人再执行它——任务永久悬挂。
	return svc.store.Update(func(tx *Tx) error {
		g, ok := svc.store.gateLocked(gateName)
		if !ok || g.State != Expired {
			return nil
		}
		svc.releaseWaitingLocked(tx, gateName, TaskExpired)
		return nil
	})
}

// Sweep 是兜底扫描：回收所有“闸门已不可达、任务却仍 waiting”的悬挂任务。
// 按任务创建时间升序回收（同刻按 ID），保证最早被挂住的任务最先被释放；
// 每个闸门的回收仍然是 M1+M2+M3 单事务，扫描本身不制造新的中间态。
//
// 返回被回收的任务 ID（已按回收顺序排序）。
func (svc *Service) Sweep(now int) ([]string, error) {
	var swept []string
	// 先按创建时间取全量等待任务，确定回收顺序与归属闸门。
	waiting := svc.store.AllWaiting()
	gateOrder := map[string]int{} // gate -> 该闸门最早等待任务的创建时刻
	for _, t := range waiting {
		if at, ok := gateOrder[t.GateName]; !ok || t.CreatedAt < at {
			gateOrder[t.GateName] = t.CreatedAt
		}
	}
	names := make([]string, 0, len(gateOrder))
	for name := range gateOrder {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if gateOrder[names[i]] != gateOrder[names[j]] {
			return gateOrder[names[i]] < gateOrder[names[j]]
		}
		return names[i] < names[j]
	})

	for _, name := range names {
		g, ok := svc.store.Gate(name)
		if !ok {
			// 孤儿任务：闸门记录缺失，按任务自带的截止时刻判定。
			ids, err := svc.sweepOrphan(name, now)
			if err != nil {
				return swept, err
			}
			swept = append(swept, ids...)
			continue
		}
		if g.State == Pending && now < g.Deadline {
			continue // 闸门仍在正常等待窗口内，不算悬挂
		}
		// 闸门已终态（或虽 pending 但截止时刻已过：崩溃发生在超时推进期间），
		// 仍挂在等待列表上的任务一律回收。
		ids, err := svc.sweepGate(g)
		if err != nil {
			return swept, err
		}
		swept = append(swept, ids...)
	}
	return swept, nil
}

// sweepGate 回收一个不可达闸门下的悬挂任务；pending 但已超时的闸门顺带补做 M1。
func (svc *Service) sweepGate(g GateRecord) ([]string, error) {
	target := g.State
	var ids []string
	err := svc.store.Update(func(tx *Tx) error {
		if target == Pending {
			g.State = Expired // 补 M1：截止时刻已过却仍 pending
			tx.UpsertGate(g)
		}
		taskState := TaskExpired
		if target == Approved {
			taskState = TaskReleased
		} else if target == Rejected {
			taskState = TaskRejected
		}
		ids = svc.releaseWaitingLocked(tx, g.Name, taskState) // M2+M3
		return nil
	})
	return ids, err
}

// sweepOrphan 回收闸门记录缺失的孤儿任务，终态按任务自带截止时刻判定。
func (svc *Service) sweepOrphan(gateName string, now int) ([]string, error) {
	var ids []string
	err := svc.store.Update(func(tx *Tx) error {
		for _, t := range svc.store.waitingByGateLocked(gateName) {
			if now < t.Deadline {
				continue
			}
			t.State = TaskExpired
			tx.UpsertTask(t)
			if _, held := svc.store.holdLocked(t.ID); held {
				tx.DeleteHold(t.ID)
			}
			ids = append(ids, t.ID)
		}
		return nil
	})
	return ids, err
}

// Stats 是存储统计，供验证与监控。
type Stats struct {
	Gates         int
	WaitingTasks  int
	TerminalTasks int
	Holds         int
	WALEntries    int
}

// Stats 返回当前计数。
func (svc *Service) Stats() Stats {
	st := svc.store
	st.mu.Lock()
	defer st.mu.Unlock()
	waiting, terminal := 0, 0
	for _, t := range st.tasks {
		if t.State == TaskWaiting {
			waiting++
		} else {
			terminal++
		}
	}
	return Stats{
		Gates:         len(st.gates),
		WaitingTasks:  waiting,
		TerminalTasks: terminal,
		Holds:         len(st.holds),
		WALEntries:    st.entries,
	}
}

// Dangling 按定义枚举悬挂任务：任务仍 waiting，但所属闸门已终态或已超时。
// 注意：pending 且未超时的闸门下的任务是“正常等待”，不算悬挂。
func (svc *Service) Dangling(now int) []WaitingTask {
	var out []WaitingTask
	for _, t := range svc.store.AllWaiting() {
		g, ok := svc.store.Gate(t.GateName)
		switch {
		case !ok:
			if now >= t.Deadline {
				out = append(out, t)
			}
		case g.State != Pending:
			out = append(out, t)
		case now >= g.Deadline:
			out = append(out, t)
		}
	}
	return out
}
