package shard

import (
	"sort"
	"sync"
)

// Status 是分片结果状态。
type Status string

const (
	// StatusSucceeded 分片处理成功。
	StatusSucceeded Status = "succeeded"
	// StatusFailed 分片处理失败（可重试）。
	StatusFailed Status = "failed"
)

// Result 是一个分片的一次执行结果。
//
// 批次号、版本、分片键、业务键四元组全部落盘/入索引，
// 因此即使发生过重复处理，也能按批次号反查并按业务键对齐。
type Result struct {
	Batch     string
	Version   string
	ShardKey  string
	Partition string
	BizKey    string
	Executor  string // 实际执行者（仅观测/追责/对齐，不参与键）
	Status    Status
	Attempt   int // 同一 ShardKey 的第几次执行（由 Registry 回填）
	At        int
	Output    string // 结果引用或摘要
}

// BatchReport 是按批次号反查得到的对齐报告。
type BatchReport struct {
	Batch string
	// DistinctShards 该批次出现过的不同分片键数（跨版本合计）。
	DistinctShards int
	// TotalExecutions 结果记录总条数（含同一分片的重复执行）。
	TotalExecutions int
	// RepeatedRuns 同一分片键第 2 次及以后的执行次数——重复处理的直接度量。
	RepeatedRuns int
	// Succeeded / Failed 为最新结果口径的分片数。
	Succeeded int
	Failed    int
	// Versions 每个计划版本下的不同分片键数。
	Versions map[string]int
	// CrossVersionBizKeys 被两个及以上分片键（通常是跨版本重分配）覆盖的业务键数。
	CrossVersionBizKeys int
}

type batchIndex struct {
	keys     map[string]struct{}
	bizToKey map[string]map[string]struct{}
}

// Registry 是分片结果登记表：按键幂等 upsert 最新结果，同时保留全部执行历史，
// 并维护 batch -> 分片键 / 业务键 -> 分片键 的反查索引。
type Registry struct {
	mu      sync.RWMutex
	latest  map[string]*Result
	history map[string][]*Result
	batches map[string]*batchIndex
}

// NewRegistry 建空登记表。
func NewRegistry() *Registry {
	return &Registry{
		latest:  make(map[string]*Result),
		history: make(map[string][]*Result),
		batches: make(map[string]*batchIndex),
	}
}

// Record 登记一次执行结果。同一 ShardKey 的重复执行会追加历史并刷新最新结果，
// 返回该键此前是否已有记录（即本次是否为重复执行）。
func (r *Registry) Record(res Result) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if res.ShardKey == "" {
		res.ShardKey = KeyPrefix + KeySep + res.Batch + KeySep + res.Version + KeySep + res.Partition
	}
	prev := len(r.history[res.ShardKey])
	res.Attempt = prev + 1
	cp := res
	r.history[res.ShardKey] = append(r.history[res.ShardKey], &cp)
	latest := res
	r.latest[res.ShardKey] = &latest

	bi, ok := r.batches[res.Batch]
	if !ok {
		bi = &batchIndex{keys: make(map[string]struct{}), bizToKey: make(map[string]map[string]struct{})}
		r.batches[res.Batch] = bi
	}
	bi.keys[res.ShardKey] = struct{}{}
	if res.BizKey != "" {
		ks, ok := bi.bizToKey[res.BizKey]
		if !ok {
			ks = make(map[string]struct{})
			bi.bizToKey[res.BizKey] = ks
		}
		ks[res.ShardKey] = struct{}{}
	}
	return prev > 0
}

// Get 返回分片键的最新结果。
func (r *Registry) Get(shardKey string) (*Result, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	res, ok := r.latest[shardKey]
	if !ok {
		return nil, false
	}
	cp := *res
	return &cp, true
}

// History 返回某分片键的全部执行记录（副本，按登记顺序）。
func (r *Registry) History(shardKey string) []Result {
	r.mu.RLock()
	defer r.mu.RUnlock()
	src := r.history[shardKey]
	out := make([]Result, 0, len(src))
	for _, p := range src {
		out = append(out, *p)
	}
	return out
}

// BatchKeys 返回批次下全部分片键（字典序），支持按批次号反查。
func (r *Registry) BatchKeys(batch string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	bi, ok := r.batches[batch]
	if !ok {
		return nil
	}
	out := make([]string, 0, len(bi.keys))
	for k := range bi.keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ByBatch 返回批次下所有分片键的最新结果，按分片键排序。
func (r *Registry) ByBatch(batch string) []Result {
	keys := r.BatchKeys(batch)
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Result, 0, len(keys))
	for _, k := range keys {
		if p, ok := r.latest[k]; ok {
			out = append(out, *p)
		}
	}
	return out
}

// AlignByBiz 返回某业务键在批次内被哪些分片键处理过（跨版本对齐用）。
// 同一业务键在 v1/v2 下落到不同分片键时，这里会返回多个键，
// 调度方据此核对是否已被旧版本完成、或在结果层做幂等合并。
func (r *Registry) AlignByBiz(batch, bizKey string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	bi, ok := r.batches[batch]
	if !ok {
		return nil
	}
	ks := bi.bizToKey[bizKey]
	out := make([]string, 0, len(ks))
	for k := range ks {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// BatchReport 汇总批次的对齐报告。
func (r *Registry) BatchReport(batch string) BatchReport {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rep := BatchReport{Batch: batch, Versions: make(map[string]int)}
	bi, ok := r.batches[batch]
	if !ok {
		return rep
	}
	rep.DistinctShards = len(bi.keys)
	for k := range bi.keys {
		rep.TotalExecutions += len(r.history[k])
		if len(r.history[k]) > 1 {
			rep.RepeatedRuns += len(r.history[k]) - 1
		}
		if p, ok := r.latest[k]; ok {
			switch p.Status {
			case StatusSucceeded:
				rep.Succeeded++
			case StatusFailed:
				rep.Failed++
			}
			rep.Versions[p.Version]++
		}
	}
	for _, ks := range bi.bizToKey {
		if len(ks) > 1 {
			rep.CrossVersionBizKeys++
		}
	}
	return rep
}

// Batches 返回所有已登记批次号（字典序）。
func (r *Registry) Batches() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.batches))
	for b := range r.batches {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}
