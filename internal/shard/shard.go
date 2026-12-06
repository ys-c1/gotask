package shard

import "sync"

// Shard 是队列中的一个分片工作单元。
//
// 分片身份由 Key 唯一决定；BizKey 是该分片覆盖的业务键锚点
// （哈希分片下为落入该坐标的任一业务键，区间分片下为区间代表），
// 仅用于结果对齐与跨版本核对，不参与键的易变部分。
type Shard struct {
	Key     Key
	BizKey  string
	Items   int    // 分片内业务条目数，用于负载与统计
	Payload []byte // 可选任务载荷，不参与身份与键
}

// KeyString 返回分片的规范键字符串。
func (s *Shard) KeyString() string { return s.Key.String() }

// Checkpoint 是分片完成标记表（生产环境替换为持久化存储，接口不变）。
//
// 检查点以稳定键为键：重启后重新分片算出的键与首轮完全相同，
// 因此已完成分片会被命中并跳过；若键含执行者编号，重启后键变化，
// 检查点全部不可见——这正是重复处理的根因。
type Checkpoint struct {
	mu   sync.RWMutex
	done map[string]struct{}
}

// NewCheckpoint 建空检查点表。
func NewCheckpoint() *Checkpoint {
	return &Checkpoint{done: make(map[string]struct{})}
}

// Mark 标记分片键已完成。
func (c *Checkpoint) Mark(k Key) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done[k.String()] = struct{}{}
}

// Done 报告分片键是否已完成。
func (c *Checkpoint) Done(k Key) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.done[k.String()]
	return ok
}

// Len 返回已完成键数。
func (c *Checkpoint) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.done)
}

// Snapshot 返回已完成键的副本，供持久化/重启装载。
func (c *Checkpoint) Snapshot() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.done))
	for k := range c.done {
		out = append(out, k)
	}
	return out
}

// Load 从快照装载检查点（重启恢复）。
func (c *Checkpoint) Load(keys []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		c.done[k] = struct{}{}
	}
}

// Execute 是消费者执行分片的幂等闸门。
//
// 语义：
//   - 分片键已在检查点中（首轮已完成 / 重启后同键重放）：不调用 work，
//     返回 executed=false，由调用方登记一条跳过观测即可；
//   - 否则执行 work；成功后写检查点并向 Registry 登记结果；
//   - work 返回错误时登记失败结果并透传错误，不写检查点，允许重试。
//
// 这保证「同一稳定键」在单检查点视角下 work 至多真正执行一次；
// 队列租约过期导致的并发重领由 Queue 的 active-key 互斥与存储层
// (batch,bizKey) 唯一约束兜底（见 Registry 的幂等登记）。
func Execute(cp *Checkpoint, reg *Registry, s *Shard, executor string, now int, work func() error) (executed bool, err error) {
	if cp.Done(s.Key) {
		return false, nil
	}
	if work == nil {
		return false, ErrInvalidKey
	}
	if err := work(); err != nil {
		if reg != nil {
			reg.Record(Result{
				Batch: s.Key.Batch, Version: s.Key.Version,
				ShardKey: s.Key.String(), Partition: s.Key.Partition,
				BizKey: s.BizKey, Executor: executor,
				Status: StatusFailed, At: now,
			})
		}
		return true, err
	}
	cp.Mark(s.Key)
	if reg != nil {
		reg.Record(Result{
			Batch: s.Key.Batch, Version: s.Key.Version,
			ShardKey: s.Key.String(), Partition: s.Key.Partition,
			BizKey: s.BizKey, Executor: executor,
			Status: StatusSucceeded, At: now,
		})
	}
	return true, nil
}
