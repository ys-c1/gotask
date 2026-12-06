package lock

import (
	"fmt"
	"math/rand"
)

// Sim 是两版锁的崩溃仿真配置。
type Sim struct {
	Tasks      int     // 任务总数
	CrashP     float64 // 单次执行崩溃概率
	Work       int     // 任务耗时（tick）
	Lease      int     // 租期；NoLease 为无租期对比版
	RenewEvery int     // 续期间隔
	Seed       int64
}

// Row 是一条任务的执行记录（逐条统计）。
type Row struct {
	Task        int
	Crashed     bool
	Stuck       bool
	RecoverWait int // 崩溃后等待租期到期的 tick 数
}

// Result 是仿真汇总。
type Result struct {
	Rows        []Row
	Done        int
	Stuck       int
	Crashed     int
	Preempted   int // 旧实例复活后被 fencing 拦下的次数
	RecoverWait int // 崩溃恢复总耗时
}

// StuckRatio 返回卡住占比。
func (r Result) StuckRatio() float64 {
	if len(r.Rows) == 0 {
		return 0
	}
	return float64(r.Stuck) / float64(len(r.Rows))
}

// Simulate 跑一遍仿真：每个任务一个执行实例，按 CrashP 注入崩溃。
// 无租期版崩溃后锁永不释放，任务卡死在运行中；
// 有租期版等租期到期后由新实例接手，旧实例复活后靠版本号识别被抢占并自行退出。
func Simulate(s Sim) Result {
	rnd := rand.New(rand.NewSource(s.Seed))
	st := NewStore()
	res := Result{Rows: make([]Row, 0, s.Tasks)}
	now := 0
	for i := 0; i < s.Tasks; i++ {
		key := fmt.Sprintf("task-%d", i)
		row := Row{Task: i}
		st.Advance(now)
		tok, ok := st.Acquire(key, "exec-1", s.Lease)
		if !ok {
			row.Stuck = true
			res.Stuck++
			res.Rows = append(res.Rows, row)
			continue
		}
		crash := rnd.Float64() < s.CrashP
		if !crash {
			now += s.Work
			st.Advance(now)
			st.Release(key, tok)
			res.Done++
			res.Rows = append(res.Rows, row)
			continue
		}
		row.Crashed = true
		res.Crashed++
		crashTick := 1 + rnd.Intn(s.Work) // 在工作的第几 tick 崩
		crashAt := now + crashTick
		if s.Lease == NoLease {
			// 无租期：锁永不释放，任务卡死
			row.Stuck = true
			res.Stuck++
			now += s.Work
			res.Rows = append(res.Rows, row)
			continue
		}
		// 有租期：崩溃前最后一次续期决定到期时刻
		lastRenew := now + (crashTick/s.RenewEvery)*s.RenewEvery
		expireAt := lastRenew + s.Lease
		wait := expireAt - crashAt
		if wait < 0 {
			wait = 0
		}
		row.RecoverWait = wait
		res.RecoverWait += wait
		// 到期后新实例接手，版本号加一
		now = expireAt + 1
		st.Advance(now)
		tok2, ok := st.Acquire(key, "exec-2", s.Lease)
		if !ok {
			row.Stuck = true
			res.Stuck++
			res.Rows = append(res.Rows, row)
			continue
		}
		// 旧实例复活：版本已落后，续期被拒，fencing 生效，自行退出
		if st.Renew(key, tok, s.Lease) {
			row.Stuck = true // 不应发生：旧实例竟续期成功
			res.Stuck++
			res.Rows = append(res.Rows, row)
			continue
		}
		if st.Fenced(key, tok) {
			res.Preempted++
		}
		now += s.Work
		st.Advance(now)
		st.Release(key, tok2)
		res.Done++
		res.Rows = append(res.Rows, row)
	}
	return res
}
