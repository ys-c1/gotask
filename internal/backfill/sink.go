package backfill

import "sync"

// NaiveAccumulator 复刻事故现状的汇总路径：每处理一条记录就把 Metric 加上去，
// 没有业务唯一约束、没有去重。两个回填批次的分片一旦在数据空间重叠，
// 重叠记录就被加两次，汇总随重叠量虚高（极端情况两轮全重叠即翻倍）。
type NaiveAccumulator struct {
	mu          sync.Mutex
	Total       int64 // 累加值
	Occurrences int   // 被累加的记录条数（处理次数，含重复）
}

// Add 累加一条记录的指标。
func (a *NaiveAccumulator) Add(r Record) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Total += r.Metric
	a.Occurrences++
}

// Snapshot 返回当前累加值与处理条数。
func (a *NaiveAccumulator) Snapshot() (total int64, occurrences int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Total, a.Occurrences
}

// IdempotentSummary 是以完整业务键为唯一槽的幂等汇总。
//
// 内存语义等价于结果表上的唯一约束 + 原子 Upsert：
//
//	CREATE TABLE backfill_summary (
//	  tenant_id VARCHAR(64)  NOT NULL,
//	  biz_date  VARCHAR(16)  NOT NULL,
//	  biz_id    VARCHAR(128) NOT NULL,
//	  metric    BIGINT        NOT NULL,
//	  PRIMARY KEY (tenant_id, biz_date, biz_id)   -- 业务分片键的唯一性兜底
//	);
//	-- 写回：INSERT ... ON DUPLICATE KEY UPDATE metric = VALUES(metric);
//
// 同一条业务记录被任意批次、任意分片、任意队列重试处理多次，
// 槽位只保留一份贡献（回填是对同一事实的确定性重算，Metric 相同），
// 因此即使跨批窗口有意重叠，SUM 也不会翻倍。
type IdempotentSummary struct {
	mu          sync.Mutex
	vals        map[string]int64
	inserted    int
	overwritten int
}

// NewIdempotentSummary 建空汇总。
func NewIdempotentSummary() *IdempotentSummary {
	return &IdempotentSummary{vals: make(map[string]int64)}
}

// Upsert 按完整业务键写入；新键记 inserted，命中已有槽记 overwritten。
// 键不合法返回错误且不动表（与生产侧 NOT NULL/约束校验一致）。
func (s *IdempotentSummary) Upsert(r Record) (inserted bool, err error) {
	k := KeyOf(r)
	if err := k.Valid(); err != nil {
		return false, err
	}
	ks := k.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.vals[ks]; ok {
		s.vals[ks] = r.Metric
		s.overwritten++
		return false, nil
	}
	s.vals[ks] = r.Metric
	s.inserted++
	return true, nil
}

// Total 返回所有唯一业务键的指标之和（= 正确汇总）。
func (s *IdempotentSummary) Total() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum int64
	for _, v := range s.vals {
		sum += v
	}
	return sum
}

// Len 返回收敛后的唯一键行数。
func (s *IdempotentSummary) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.vals)
}

// Counts 返回插入 / 覆盖次数。
func (s *IdempotentSummary) Counts() (inserted, overwritten int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inserted, s.overwritten
}
