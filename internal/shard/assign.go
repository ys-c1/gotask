package shard

import (
	"errors"
	"hash/fnv"
	"sort"
)

// ErrNoExecutor 表示没有可用执行者。
var ErrNoExecutor = errors.New("没有可用执行者：队列可以积压，但分配时至少需要一个消费者")

// Executor 是队列消费者（执行者）。
//
// ID 是消费者实例标识（如 Pod 名/消费者组内编号），只用于租约、
// 负载统计与结果观测；它永远不会进入 Shard.Key。重启后 ID/编号变化
// 只影响「谁来领」，不影响「分片是谁」。
type Executor struct {
	ID  string
	Cap int // 可选并发容量，0 视为 1（仅统计用）
}

// Placement 是一条「分片 -> 执行者」的计划映射。
type Placement struct {
	Key        Key
	ShardKey   string
	ExecutorID string
	Ordinal    int // 该执行者名下按分片键排序的序号
}

// AssignByBusinessKey 按分片稳定键（业务派生）的 FNV 哈希把分片
// 确定性放置到执行者集合上。
//
// 这是「队列里的分片按业务键分配，执行者只是消费者」的计划层表达：
//   - 放置是 Key 的纯函数：同一分片在同一执行者集合下永远映射到同一执行者；
//   - 执行者编号/实例变化时只需重算放置，Key 不变，检查点与结果对齐不受影响；
//   - 实际运行时消费者仍通过 Queue.Claim 竞争领取（队列按 key 路由），
//     Placement 用于预分配、负载均衡与可观测的期望归属。
func AssignByBusinessKey(shards []*Shard, execs []Executor) ([]Placement, error) {
	if len(execs) == 0 {
		return nil, ErrNoExecutor
	}
	// 先按规范键排序，使每个执行者名下的 Ordinal 与输入顺序无关、可复现。
	ordered := make([]*Shard, len(shards))
	copy(ordered, shards)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Key.String() < ordered[j].Key.String()
	})

	ordinals := make(map[string]int, len(execs))
	out := make([]Placement, 0, len(ordered))
	for _, s := range ordered {
		h := fnv.New32a()
		_, _ = h.Write([]byte(s.Key.String()))
		e := int(h.Sum32() % uint32(len(execs)))
		id := execs[e].ID
		out = append(out, Placement{
			Key:        s.Key,
			ShardKey:   s.Key.String(),
			ExecutorID: id,
			Ordinal:    ordinals[id],
		})
		ordinals[id]++
	}
	return out, nil
}

// Distribution 统计每个执行者被放置的分片数。
func Distribution(placements []Placement) map[string]int {
	d := make(map[string]int)
	for _, p := range placements {
		d[p.ExecutorID]++
	}
	return d
}

// PlacementChanged 比较两次放置，返回归属发生变化的分片键集合。
// 重启后执行者集合变化时用它量化「被换给另一个执行者」的分片范围——
// 注意：归属变化本身无害，因为键不变；有害的是把执行者编号写进键。
func PlacementChanged(prev, next []Placement) []string {
	old := make(map[string]string, len(prev))
	for _, p := range prev {
		old[p.ShardKey] = p.ExecutorID
	}
	var changed []string
	for _, p := range next {
		if old[p.ShardKey] != p.ExecutorID {
			changed = append(changed, p.ShardKey)
		}
	}
	sort.Strings(changed)
	return changed
}
