package quota

import (
	"fmt"
	"sort"

	"gotask/internal/model"
)

// Mode 是组内配额策略。
type Mode int

const (
	// FlatFIFO 单层共享配额，组内不设优先级，先到先得。
	FlatFIFO Mode = iota
	// FlatPrio 单层共享配额，组内按类优先级调度（实时 > 批量）。
	FlatPrio
	// Split 二层配额：组内再按类切固有额度，不借调。
	Split
	// SplitBorrow 二层配额 + 借调回收：空闲方可借出，恢复方按租约到期回收。
	SplitBorrow
)

func (m Mode) String() string {
	switch m {
	case FlatFIFO:
		return "单层共享·无优先级(FIFO)"
	case FlatPrio:
		return "单层共享·组内优先级"
	case Split:
		return "二层切分·不借调"
	case SplitBorrow:
		return "二层切分·借调+回收"
	default:
		return "未知"
	}
}

// Job 是一次任务提交。
type Job struct {
	ID    string
	Class string // "batch" 批量 / "rt" 实时
	At    int    // 到达时刻（tick）
	Dur   int    // 占用配额的时长（tick）
}

// Config 是仿真配置。
type Config struct {
	Total    int            // 组总量（槽位）
	Ticks    int            // 仿真时长
	Jobs     []Job          // 全部提交
	Caps     map[string]int // 二层策略的固有额度
	Borrower string         // 借调策略中允许借入的类（实时）
	Lender   string         // 借调策略中允许借出的类（批量）
}

// ClassStat 是单类等待统计。
type ClassStat struct {
	Submitted int
	Admitted  int
	WaitSum   int
	WaitMax   int
	DrainAt   int // 该类最后一个任务完成时刻；一个都没有为 -1
}

// Report 是一次仿真结果。
type Report struct {
	Mode       Mode
	PerClass   map[string]*ClassStat
	Unadmitted int    // 仿真结束仍未获得配额的任务数
	Trace      string // 借调/回收动作轨迹
}

func newReport(m Mode) *Report {
	return &Report{Mode: m, PerClass: map[string]*ClassStat{}}
}

func (r *Report) stat(c string) *ClassStat {
	s, ok := r.PerClass[c]
	if !ok {
		s = &ClassStat{DrainAt: -1}
		r.PerClass[c] = s
	}
	return s
}

type running struct {
	job  Job
	wait int
	id   int // 二层池租约 ID，flat 策略为 -1
	end  int
}

type pending struct {
	job     Job
	arrived int
}

// Run 跑一次离散时间仿真。每个 tick：先补到期释放、再收新提交、最后按策略准入。
func Run(cfg Config, mode Mode) (*Report, error) {
	if cfg.Total <= 0 || cfg.Ticks <= 0 || len(cfg.Jobs) == 0 {
		return nil, model.ErrBadOption
	}
	rep := newReport(mode)
	var pool *Pool
	if mode == Split || mode == SplitBorrow {
		p, err := NewPool(cfg.Total, cfg.Caps)
		if err != nil {
			return nil, err
		}
		pool = p
	}

	var runList []running
	var queue []pending
	// 按到达时刻分组，保证提交顺序确定
	byTick := map[int][]Job{}
	classes := map[string]bool{}
	for _, j := range cfg.Jobs {
		if j.Dur <= 0 {
			return nil, fmt.Errorf("%w: 任务 %s 时长非正", model.ErrBadOption, j.ID)
		}
		byTick[j.At] = append(byTick[j.At], j)
		classes[j.Class] = true
	}
	clsList := make([]string, 0, len(classes))
	for c := range classes {
		clsList = append(clsList, c)
	}
	sort.Strings(clsList)

	for now := 0; now < cfg.Ticks; now++ {
		// 1) 释放到期租约
		kept := runList[:0]
		for _, r := range runList {
			if r.end <= now {
				if pool != nil {
					pool.Release(r.id)
				}
				if r.end > rep.stat(r.job.Class).DrainAt {
					rep.stat(r.job.Class).DrainAt = r.end
				}
			} else {
				kept = append(kept, r)
			}
		}
		runList = kept

		// 2) 借调回收：批量恢复（有排队）后，把空闲的借出额度收回；在跑的实时租约等其到期
		if mode == SplitBorrow && pool != nil && queuedClass(queue, cfg.Lender) {
			if n := pool.Recall(cfg.Lender, cfg.Borrower, pool.Lent(cfg.Lender)); n > 0 {
				rep.Trace += fmt.Sprintf("t=%d 回收 %d 槽 %s<-%s; ", now, n, cfg.Lender, cfg.Borrower)
			}
		}

		// 3) 收新提交
		for _, j := range byTick[now] {
			queue = append(queue, pending{job: j, arrived: now})
			rep.stat(j.Class).Submitted++
		}

		// 4) 准入
		queue = admit(cfg, mode, pool, queue, now, &runList, rep)

		// 5) 每层策略都校验二层池不变量
		if pool != nil {
			if err := pool.Check(); err != nil {
				return nil, fmt.Errorf("t=%d 不变量破裂: %w", now, err)
			}
		}
	}

	// 收尾：统计仍在跑任务的完成时刻
	for _, r := range runList {
		if r.end > rep.stat(r.job.Class).DrainAt {
			rep.stat(r.job.Class).DrainAt = r.end
		}
	}
	rep.Unadmitted = len(queue)
	return rep, nil
}

func queuedClass(queue []pending, cls string) bool {
	for _, q := range queue {
		if q.job.Class == cls {
			return true
		}
	}
	return false
}

func admit(cfg Config, mode Mode, pool *Pool, queue []pending, now int, runList *[]running, rep *Report) []pending {
	tryAdmit := func(p pending) bool {
		wait := now - p.arrived
		switch mode {
		case FlatFIFO, FlatPrio:
			if len(*runList) >= cfg.Total {
				return false
			}
			*runList = append(*runList, running{job: p.job, wait: wait, id: -1, end: now + p.job.Dur})
		case Split, SplitBorrow:
			id, ok := pool.Admit(p.job.Class)
			if !ok {
				return false
			}
			*runList = append(*runList, running{job: p.job, wait: wait, id: id, end: now + p.job.Dur})
		}
		s := rep.stat(p.job.Class)
		s.Admitted++
		s.WaitSum += wait
		if wait > s.WaitMax {
			s.WaitMax = wait
		}
		return true
	}

	switch mode {
	case FlatFIFO, Split:
		// 严格按到达顺序，到达顺序即队列顺序；二层切分时类间不互相让位
		kept := queue[:0]
		for _, p := range queue {
			if !tryAdmit(p) {
				kept = append(kept, p)
			}
		}
		return kept
	case FlatPrio:
		// 实时类优先，同类内部 FIFO；批量类吃剩余槽位
		return admitByPriority(queue, tryAdmit, "rt")
	case SplitBorrow:
		// 实时优先：先按 FIFO 过一轮（能直接准入的都准入），
		// 阻塞的实时任务再尝试借调批量空闲槽
		var blocked []pending
		for _, p := range queue {
			if !tryAdmit(p) {
				blocked = append(blocked, p)
			}
		}
		var stillBlocked []pending
		for _, p := range blocked {
			if p.job.Class == cfg.Borrower && pool.Free(cfg.Lender) > 0 {
				if n := pool.Lend(cfg.Lender, cfg.Borrower, 1); n == 1 && tryAdmit(p) {
					rep.Trace += fmt.Sprintf("t=%d 借调 1 槽 %s->%s; ", now, cfg.Lender, cfg.Borrower)
					continue
				}
			}
			stillBlocked = append(stillBlocked, p)
		}
		return stillBlocked
	default:
		return queue
	}
}

func admitByPriority(queue []pending, tryAdmit func(pending) bool, hi string) []pending {
	var hiQ, loQ []pending
	for _, p := range queue {
		if p.job.Class == hi {
			hiQ = append(hiQ, p)
		} else {
			loQ = append(loQ, p)
		}
	}
	var out []pending
	for _, p := range hiQ {
		if !tryAdmit(p) {
			out = append(out, p)
		}
	}
	for _, p := range loQ {
		if !tryAdmit(p) {
			out = append(out, p)
		}
	}
	return out
}
