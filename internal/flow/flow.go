// Package flow 管并发度与下游配额的联动，以及不重启的热更新。
//
// 核心结论：并发度（同时打向下游的在途请求数）必须不大于下游配额。
// 有效并发度取 worker 数与当前配额的较小值，配额缩小时只挡住新进入的
// 请求，已在跑的请求不会被取消——这正是热更新与重启的区别。
package flow

import "gotask/internal/model"

// Effective 是联动规则的纯函数：有效并发度 = min(worker 数, 当前配额)。
//
// worker 或配额非正均属非法参数。把规则单独拆出来，是为了让
// “并发度必须 <= 下游配额”这条不变量在任何调用路径下都可直接验证。
func Effective(workers, quota int) (int, error) {
	if workers <= 0 || quota <= 0 {
		return 0, model.ErrBadOption
	}
	if workers < quota {
		return workers, nil
	}
	return quota, nil
}

// Limiter 是带状态的并发限流器，并发安全，支持运行中热更新。
//
// inflight 是已经放行、尚未 Release 的在途请求数。配额或 worker 缩小时
// 不会动 inflight：在跑的任务继续跑完，只让 TryAcquire 在容量收紧后
// 返回 false。因此调额全程不需要重启，也不会打断任何在跑任务。
type Limiter struct {
	mu      chan struct{} // 用容量 1 的 channel 当互斥锁，零值外仍需 New 初始化
	workers int
	quota   int
	inflight int
}

// New 建限流器，初始并发度按 Effective(workers, quota) 联动。
func New(workers, quota int) (*Limiter, error) {
	if _, err := Effective(workers, quota); err != nil {
		return nil, err
	}
	return &Limiter{
		mu:      make(chan struct{}, 1),
		workers: workers,
		quota:   quota,
	}, nil
}

func (l *Limiter) lock()   { l.mu <- struct{}{} }
func (l *Limiter) unlock() { <-l.mu }

// capacity 返回此刻的有效并发度。
func (l *Limiter) capacity() int {
	c, _ := Effective(l.workers, l.quota)
	return c
}

// TryAcquire 尝试占用一个并发槽，容量已满（被配额挡住）时返回 false。
func (l *Limiter) TryAcquire() bool {
	l.lock()
	defer l.unlock()
	if l.inflight >= l.capacity() {
		return false
	}
	l.inflight++
	return true
}

// Release 归还一个并发槽，多还（超过在途数）会被拒绝。
func (l *Limiter) Release() error {
	l.lock()
	defer l.unlock()
	if l.inflight <= 0 {
		return model.ErrBadOption
	}
	l.inflight--
	return nil
}

// UpdateQuota 热更新下游配额，不重启、不取消在跑任务。
// 立即生效：后续 TryAcquire 按新配额判断；若新配额低于当前在途数，
// 在跑任务继续跑完，新请求暂时被挡，等 Release 把在途数压回新容量内。
func (l *Limiter) UpdateQuota(quota int) error {
	if quota <= 0 {
		return model.ErrBadOption
	}
	l.lock()
	l.quota = quota
	l.unlock()
	return nil
}

// UpdateWorkers 热更新 worker 数，语义与 UpdateQuota 对称。
func (l *Limiter) UpdateWorkers(workers int) error {
	if workers <= 0 {
		return model.ErrBadOption
	}
	l.lock()
	l.workers = workers
	l.unlock()
	return nil
}

// Inflight 返回当前在途请求数。
func (l *Limiter) Inflight() int {
	l.lock()
	defer l.unlock()
	return l.inflight
}

// Capacity 返回此刻的有效并发度。
func (l *Limiter) Capacity() int {
	l.lock()
	defer l.unlock()
	return l.capacity()
}

// Quota 返回当前下游配额。
func (l *Limiter) Quota() int {
	l.lock()
	defer l.unlock()
	return l.quota
}
