package backfill

import (
	"context"
	"sync"
)

// Control 是分批回填的暂停闸门。热更 / 发布 / 库压过高期间调用 Pause，
// Runner 在每个分片开始前经过 Wait：暂停时不会发起任何新的库访问，
// 正在执行的分片允许跑完（分片本身是小批量、可中断边界在片间）。
//
// 设计为协程安全；Wait 可被 context 取消（停机流程用 ctx 连带取消）。
type Control struct {
	mu     sync.Mutex
	paused bool
	wake   chan struct{} // 暂停期间等待该 channel；Resume 时关闭并换新
}

// NewControl 返回初始为运行态的闸门。
func NewControl() *Control {
	return &Control{wake: make(chan struct{})}
}

// Pause 请求暂停；重复调用幂等。
func (c *Control) Pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paused = true
}

// Resume 解除暂停并唤醒所有等待者；重复调用幂等。
func (c *Control) Resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.paused {
		return
	}
	c.paused = false
	close(c.wake)
	c.wake = make(chan struct{})
}

// Paused 返回当前是否处于暂停态。
func (c *Control) Paused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

// Wait 在运行态立即返回 nil；暂停态阻塞到 Resume 或 ctx 取消。
// ctx 取消时返回包装了 ErrControlStopped 的错误。
func (c *Control) Wait(ctx context.Context) error {
	for {
		c.mu.Lock()
		if !c.paused {
			c.mu.Unlock()
			return nil
		}
		ch := c.wake
		c.mu.Unlock()

		select {
		case <-ch:
			// 被 Resume 唤醒；回到循环确认状态（防止与新的 Pause 竞争）。
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// RunReport 记录一次 Runner 执行的对账结果。
type RunReport struct {
	Executed    []string // 实际执行（Handle 成功）的分片键，按顺序
	SkippedDone []string // 台账回查为 done 而跳过的分片键（重复投递）
	SkippedBusy []string // 被其他消费者领取（in-flight）而跳过
	FailedBatch string   // 失败分片的 (batch,key) 定位
	FailedShard string
}

// Runner 按队列顺序消费分片：每个分片先过暂停闸门，再按批次号回查台账，
// 未完成才 Claim 并执行 Handle，成功 MarkDone、失败 MarkFailed。
//
// Handle 是真正的「查库 + 回填/汇总」动作；测试用计数假实现验证
// 暂停期间 Handle 不被调用（即不压库）。
type Runner struct {
	Control *Control
	Ledger  *Ledger
	Handle  func(t ShardTask) error
}

// Run 执行整组分片。ctx 取消或 Handle 失败时立即返回已完成报告与错误。
func (r *Runner) Run(ctx context.Context, tasks []ShardTask) (*RunReport, error) {
	rep := &RunReport{}
	if r.Control == nil {
		r.Control = NewControl()
	}
	if r.Ledger == nil {
		r.Ledger = NewLedger()
	}
	for _, t := range tasks {
		// 1) 暂停闸门：热更期间在这里停住，不触碰数据库。
		if err := r.Control.Wait(ctx); err != nil {
			return rep, err
		}

		// 2) 按批次号回查台账：已完成的片（队列至少一次投递 / 重复入队）直接跳过。
		if st, ok := r.Ledger.Lookup(t.BatchID, t.ShardKey); ok && st == ShardDone {
			rep.SkippedDone = append(rep.SkippedDone, t.BatchID+"/"+t.ShardKey)
			continue
		}

		// 3) 领取（唯一约束语义：同批次同片并发领取只有一个成功者）。
		if _, err := r.Ledger.Claim(t.BatchID, t.ShardKey); err != nil {
			switch {
			case err == ErrShardAlreadyDone:
				rep.SkippedDone = append(rep.SkippedDone, t.BatchID+"/"+t.ShardKey)
				continue
			case err == ErrShardInFlight:
				rep.SkippedBusy = append(rep.SkippedBusy, t.BatchID+"/"+t.ShardKey)
				continue
			default:
				return rep, err
			}
		}

		// 4) 执行实际回填。
		if err := r.Handle(t); err != nil {
			_ = r.Ledger.MarkFailed(t.BatchID, t.ShardKey)
			rep.FailedBatch = t.BatchID
			rep.FailedShard = t.ShardKey
			return rep, err
		}
		if err := r.Ledger.MarkDone(t.BatchID, t.ShardKey, len(t.Members)); err != nil {
			return rep, err
		}
		rep.Executed = append(rep.Executed, t.BatchID+"/"+t.ShardKey)
	}
	return rep, nil
}
