package backfill

import (
	"sort"
	"sync"
)

// ShardStatus 是队列分片在台账中的状态。
type ShardStatus string

const (
	ShardPending ShardStatus = "pending" // 已登记未开始
	ShardRunning ShardStatus = "running" // 已被消费者领取
	ShardDone    ShardStatus = "done"    // 处理完成（回查命中即跳过）
	ShardFailed  ShardStatus = "failed"  // 处理失败（可重新领取重试）
)

// ShardState 是台账中一个 (批次号, 分片键) 的状态行。
// 生产等价物是分片台账表：
//
//	CREATE TABLE backfill_shard (
//	  batch_id  VARCHAR(64)  NOT NULL,
//	  shard_key VARCHAR(256) NOT NULL,
//	  status    VARCHAR(16)  NOT NULL,
//	  attempts  INT          NOT NULL DEFAULT 0,
//	  rows      INT          NOT NULL DEFAULT 0,
//	  PRIMARY KEY (batch_id, shard_key)   -- 分片键必须有唯一约束
//	);
//
// 唯一范围是「批次内」：同一业务分片键在 B1/B2 两个批次各有一行，
// 因为它们是两次独立回填；而同一批次内的重复投递必须命中同一行。
type ShardState struct {
	BatchID  string
	ShardKey string
	Status   ShardStatus
	Attempts int
	Rows     int
}

// Ledger 是分片台账的内存实现（mutex 保护；生产中由数据库主键/唯一索引兜底）。
type Ledger struct {
	mu     sync.Mutex
	states map[string]*ShardState
}

// NewLedger 建空台账。
func NewLedger() *Ledger {
	return &Ledger{states: make(map[string]*ShardState)}
}

// ledgerKey 把二元组编码为 map 键（\x00 不会出现在批次号/分片键中）。
func ledgerKey(batchID, shardKey string) string {
	return batchID + "\x00" + shardKey
}

func cloneState(s *ShardState) ShardState { return *s }

// Claim 领取一个分片并登记为 running。
//
//   - 不存在：登记 running，Attempts=1；
//   - failed/pending：重新领取，Attempts+1（失败重试）；
//   - done：返回 ErrShardAlreadyDone——队列重复投递时调用方必须跳过，
//     这正是「按批次号回查，重复算过也能发现」的落点；
//   - running：返回 ErrShardInFlight（并发消费者竞争）。
func (l *Ledger) Claim(batchID, shardKey string) (ShardState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	id := ledgerKey(batchID, shardKey)
	st, ok := l.states[id]
	if !ok {
		st = &ShardState{BatchID: batchID, ShardKey: shardKey, Status: ShardRunning, Attempts: 1}
		l.states[id] = st
		return cloneState(st), nil
	}
	switch st.Status {
	case ShardDone:
		return cloneState(st), ErrShardAlreadyDone
	case ShardRunning:
		return cloneState(st), ErrShardInFlight
	default: // pending / failed
		st.Status = ShardRunning
		st.Attempts++
		return cloneState(st), nil
	}
}

// Lookup 按批次号 + 分片键回查状态。
func (l *Ledger) Lookup(batchID, shardKey string) (ShardStatus, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.states[ledgerKey(batchID, shardKey)]
	if !ok {
		return "", false
	}
	return st.Status, true
}

// MarkDone 标记分片完成并记录处理行数。
func (l *Ledger) MarkDone(batchID, shardKey string, rows int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.states[ledgerKey(batchID, shardKey)]
	if !ok {
		return ErrShardNotFound
	}
	st.Status = ShardDone
	st.Rows = rows
	return nil
}

// MarkFailed 标记分片失败，保留尝试次数以便重试与告警。
func (l *Ledger) MarkFailed(batchID, shardKey string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.states[ledgerKey(batchID, shardKey)]
	if !ok {
		return ErrShardNotFound
	}
	st.Status = ShardFailed
	return nil
}

// State 返回单个分片状态的副本（加锁）。
func (l *Ledger) State(batchID, shardKey string) (ShardState, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.states[ledgerKey(batchID, shardKey)]
	if !ok {
		return ShardState{}, false
	}
	return cloneState(st), true
}

// ByBatch 返回某批次下的全部分片状态，按 ShardKey 排序（批次号回查/对账入口）。
func (l *Ledger) ByBatch(batchID string) []ShardState {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []ShardState
	for _, st := range l.states {
		if st.BatchID == batchID {
			out = append(out, cloneState(st))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ShardKey < out[j].ShardKey })
	return out
}

// BatchStatusCounts 统计某批次各状态分片数。
func (l *Ledger) BatchStatusCounts(batchID string) map[ShardStatus]int {
	out := map[ShardStatus]int{}
	for _, st := range l.ByBatch(batchID) {
		out[st.Status]++
	}
	return out
}

// BatchReconRow 是单个期望分片的对账行。
type BatchReconRow struct {
	ShardKey string
	Expected bool
	Status   ShardStatus
	Attempts int
	Rows     int
}

// BatchRecon 是按批次号对队列计划与台账的回查结果。
type BatchRecon struct {
	BatchID string
	Rows    []BatchReconRow
	Done    int
	Failed  int
	Pending int
	Missing int // 计划里有、台账里没有（丢片/未投递）
	OK      bool
}

// ReconcileBatch 用入队计划回查某批次台账：每个期望分片都应有终态记录，
// 并统计 done/failed/缺失。重复分片键在构造计划时即应被唯一约束拒绝，
// 这里再做一次防御性计数。
func (l *Ledger) ReconcileBatch(batchID string, tasks []ShardTask) BatchRecon {
	recon := BatchRecon{BatchID: batchID, OK: true}
	seen := make(map[string]int)
	for _, t := range tasks {
		seen[t.ShardKey]++
		row := BatchReconRow{ShardKey: t.ShardKey, Expected: true}
		if st, ok := l.State(batchID, t.ShardKey); ok {
			row.Status = st.Status
			row.Attempts = st.Attempts
			row.Rows = st.Rows
			switch st.Status {
			case ShardDone:
				recon.Done++
			case ShardFailed:
				recon.Failed++
				recon.OK = false
			default:
				recon.Pending++
				recon.OK = false
			}
		} else {
			row.Status = ""
			recon.Missing++
			recon.OK = false
		}
		recon.Rows = append(recon.Rows, row)
	}
	for _, n := range seen {
		if n > 1 {
			recon.OK = false // 计划自身出现重复分片键，违反唯一约束
			break
		}
	}
	return recon
}
