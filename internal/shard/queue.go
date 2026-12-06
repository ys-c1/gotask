package shard

import (
	"fmt"
	"sync"
)

// DefaultLeaseTTL 是租约默认有效期（秒，时间单位由调用方的 now 决定）。
const DefaultLeaseTTL = 30

// Lease 是一次「分片被某消费者领取」的租约。
// 执行者身份只存在于租约上，分片身份始终是 Key。
type Lease struct {
	Token     string
	Key       Key
	Executor  string
	Attempts  int // 该分片被领取的次数（含本次）
	IssuedAt  int
	ExpiresAt int
}

// Queue 是按分片键组织的工作队列（内存实现；生产替换为 MQ，
// 队列消息的 routing key 即 Shard.Key.String()，按业务键分区）。
//
// 语义：
//   - Enqueue 入队分片；Claim 由任意执行者领取队首未在租约中的分片；
//   - Ack 确认完成并释放租约（调用方应同时写 Checkpoint/Registry）；
//   - Nack 释放租约并把分片放回队列尾部重试；
//   - ReclaimExpired 回收超时租约，分片重新可领（至少一次投递）。
//
// 队列不关心执行者编号如何变化：重启后新消费者照常 Claim，
// 拿到的 Key 与首轮一致，幂等闸门据此去重。
type Queue struct {
	mu       sync.Mutex
	ttl      int
	pending  []*Shard
	leases   map[string]*leaseState // token -> 租约状态
	active   map[string]string      // shardKey -> token，保证同一分片同时只有一个有效租约
	attempts map[string]int         // shardKey -> 累计领取次数
	seq      uint64
}

type leaseState struct {
	lease *Lease
	shard *Shard
}

// NewQueue 建队列；ttl<=0 时用 DefaultLeaseTTL。
func NewQueue(leaseTTL int) *Queue {
	if leaseTTL <= 0 {
		leaseTTL = DefaultLeaseTTL
	}
	return &Queue{
		ttl:      leaseTTL,
		leases:   make(map[string]*leaseState),
		active:   make(map[string]string),
		attempts: make(map[string]int),
	}
}

// Enqueue 把分片放到队尾。
func (q *Queue) Enqueue(s *Shard) {
	if s == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, s)
}

// EnqueueAll 批量入队。
func (q *Queue) EnqueueAll(shards []*Shard) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, shards...)
}

// EnqueueResumable 重启恢复：只入队检查点中未完成的分片。
// 稳定键方案下，已完成分片的键在 Checkpoint 中命中，因此不会重新入队；
// 旧的执行者键方案因键变化而全部不命中——对照实验见 sim.Replay。
func (q *Queue) EnqueueResumable(shards []*Shard, cp *Checkpoint) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, s := range shards {
		if cp != nil && cp.Done(s.Key) {
			continue
		}
		q.pending = append(q.pending, s)
		n++
	}
	return n
}

// Depth 返回待领取分片数。
func (q *Queue) Depth() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending)
}

// Inflight 返回有效租约数。
func (q *Queue) Inflight() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.leases)
}

// Claim 让执行者 executor 领取一个分片。队列为空或全部在租约中时返回 false。
func (q *Queue) Claim(executor string, now int) (*Lease, *Shard, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, s := range q.pending {
		key := s.Key.String()
		if _, busy := q.active[key]; busy {
			continue
		}
		q.pending = append(q.pending[:i], q.pending[i+1:]...)
		q.seq++
		token := fmt.Sprintf("lease-%d", q.seq)
		q.attempts[key]++
		l := &Lease{
			Token:     token,
			Key:       s.Key,
			Executor:  executor,
			Attempts:  q.attempts[key],
			IssuedAt:  now,
			ExpiresAt: now + q.ttl,
		}
		q.leases[token] = &leaseState{lease: l, shard: s}
		q.active[key] = token
		out := *l
		return &out, s, true
	}
	return nil, nil, false
}

// Ack 确认租约完成，释放租约。返回租约与分片；token 不存在返回 false。
func (q *Queue) Ack(token string) (*Lease, *Shard, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	st, ok := q.leases[token]
	if !ok {
		return nil, nil, false
	}
	delete(q.leases, token)
	delete(q.active, st.lease.Key.String())
	l := *st.lease
	return &l, st.shard, true
}

// Nack 释放租约；requeue=true 时把分片放回队尾等待重试。
func (q *Queue) Nack(token string, requeue bool) (*Lease, *Shard, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	st, ok := q.leases[token]
	if !ok {
		return nil, nil, false
	}
	delete(q.leases, token)
	delete(q.active, st.lease.Key.String())
	if requeue {
		q.pending = append(q.pending, st.shard)
	}
	l := *st.lease
	return &l, st.shard, true
}

// ReclaimExpired 回收所有已过期租约，把对应分片重新放回队尾，
// 返回被回收的分片键字符串（按 token 顺序不保证，调用方仅需计数/观测）。
func (q *Queue) ReclaimExpired(now int) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var reclaimed []string
	for token, st := range q.leases {
		if now < st.lease.ExpiresAt {
			continue
		}
		delete(q.leases, token)
		delete(q.active, st.lease.Key.String())
		q.pending = append(q.pending, st.shard)
		reclaimed = append(reclaimed, st.lease.Key.String())
	}
	return reclaimed
}

// LeaseOf 返回 token 对应的租约副本（观测用）。
func (q *Queue) LeaseOf(token string) (Lease, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	st, ok := q.leases[token]
	if !ok {
		return Lease{}, false
	}
	return *st.lease, true
}
