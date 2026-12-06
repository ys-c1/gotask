package writeback

import (
	"fmt"
	"sync"
)

// Record 是结果表 step_result 的一行写回记录。
//
// 五个 BizKey 字段是业务身份；ID/RunID/WriteBatch/SourceEnv/WrittenAt 是
// 自增主键与观测/治理字段，重跑或迁移时会变，不参与业务键。
type Record struct {
	// —— 业务键五字段（稳定）——
	Tenant string
	Job    string
	Batch  string // 业务批次号（调度轮次）；重跑同一轮次时不变，迁移时原样保留
	Step   string
	Entity string

	// —— 技术/观测字段（易变，禁入业务键）——
	ID         int64  // 自增主键：仅 AutoIncTable 分配
	RunID      string // 本次执行实例 ID；每次重跑换新
	WriteBatch string // 回写批次号：一次写回动作的技术批次
	SourceEnv  string // 来源环境，如 prod / prod-new
	WrittenAt  int64  // 写入时刻（确定性回放用整数时钟）

	// Metric 是下游 SUM 汇总的加性指标。标准场景取 1（一条结果记录=一个计量单元），
	// 于是重复记录占比与汇总虚高率严格相等。
	Metric int64
}

// BizKey 返回记录的完整业务键。
func (r Record) BizKey() BizKey {
	return BizKey{Tenant: r.Tenant, Job: r.Job, Batch: r.Batch, Step: r.Step, Entity: r.Entity}
}

// Field 按 FieldID 取记录字段值，供候选键投影与消融使用。
func (r Record) Field(f FieldID) string {
	switch f {
	case F_Tenant:
		return r.Tenant
	case F_Job:
		return r.Job
	case F_Batch:
		return r.Batch
	case F_Step:
		return r.Step
	case F_Entity:
		return r.Entity
	case F_ID:
		return formatID(r.ID)
	case F_RunID:
		return r.RunID
	case F_WriteBatch:
		return r.WriteBatch
	case F_SourceEnv:
		return r.SourceEnv
	case F_WrittenAt:
		return formatInt(r.WrittenAt)
	default:
		return ""
	}
}

// Scope 是「按批次覆盖」的作用域：一个租户下某个作业某业务批次的某个步骤，
// 其下按 Entity 粒度的全部结果行构成一次批次覆盖的集合。
type Scope struct {
	Tenant string
	Job    string
	Batch  string
	Step   string
}

// Key 作用域的规范前缀（不含 Entity）。
func (s Scope) Key() string {
	return KeyPrefix + KeySep + s.Tenant + KeySep + s.Job + KeySep + s.Batch + KeySep + s.Step
}

// Match 报告记录是否属于该作用域（业务键前四元组相等）。
func (s Scope) Match(r Record) bool {
	return r.Tenant == s.Tenant && r.Job == s.Job && r.Batch == s.Batch && r.Step == s.Step
}

// Outcome 是一次写回的收敛结果。
type Outcome string

const (
	OutcomeInserted    Outcome = "inserted"    // 业务键首次出现，插入新行
	OutcomeOverwritten Outcome = "overwritten" // 业务键已存在，按幂等覆盖（重跑/迁移命中）
	OutcomeReplaced    Outcome = "replaced"    // 批次覆盖中对既有行的替换
)

// WriteResult 描述一次写回操作的结果。
type WriteResult struct {
	Key     string
	Outcome Outcome
}

// AutoIncTable 复刻现状写回路径：只有自增主键，INSERT 永远追加，
// 没有任何业务唯一约束。重跑必然再插一条。
type AutoIncTable struct {
	mu     sync.Mutex
	nextID int64
	Rows   []Record
}

// Insert 分配下一个自增 ID 并追加一行；返回带 ID 的记录。
func (t *AutoIncTable) Insert(r Record) Record {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextID++
	r.ID = t.nextID
	t.Rows = append(t.Rows, r)
	return r
}

// Len 返回表行数。
func (t *AutoIncTable) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.Rows)
}

// SumMetric 返回全表 Metric 之和（下游汇总口径）。
func (t *AutoIncTable) SumMetric() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	var s int64
	for _, r := range t.Rows {
		s += r.Metric
	}
	return s
}

// DuplicateRecords 以完整业务键为真值审计重复记录数：
// 每个业务键分组中超出首行的行数之和。
func (t *AutoIncTable) DuplicateRecords() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := map[string]int{}
	for _, r := range t.Rows {
		count[r.BizKey().String()]++
	}
	dup := 0
	for _, n := range count {
		if n > 1 {
			dup += n - 1
		}
	}
	return dup
}

// BizTable 是修复后的结果表：以完整业务键为唯一键做原子 Upsert，
// 并维护批次/作用域索引，支持「重跑按批次覆盖」。
type BizTable struct {
	mu sync.Mutex

	// rows 以规范业务键字符串为键，每个业务身份至多一行。
	rows map[string]Record

	// scopeIndex 维护 Scope.Key -> 该作用域内的业务键集合。
	scopeIndex map[string]map[string]bool
	// batchIndex 维护业务批次号 -> 该批次下的业务键集合（按批次反查/对账）。
	batchIndex map[string]map[string]bool

	Inserted    int
	Overwritten int
}

// NewBizTable 建空表。
func NewBizTable() *BizTable {
	return &BizTable{
		rows:       map[string]Record{},
		scopeIndex: map[string]map[string]bool{},
		batchIndex: map[string]map[string]bool{},
	}
}

// Upsert 按完整业务键幂等写回：键不存在则插入，存在则整行覆盖
// （重跑的新结果、新 RunID/WriteBatch 戳记落到同一行）。
// 生产实现中对应
//
//	INSERT INTO step_result (...) VALUES (...)
//	ON DUPLICATE KEY UPDATE metric=VALUES(metric), run_id=VALUES(run_id),
//	                        write_batch=VALUES(write_batch), written_at=VALUES(written_at);
//
// 唯一约束为 UNIQUE KEY uk_biz (tenant_id, job_id, batch_no, step_name, entity_key)，
// 且五列均 NOT NULL（SQL 唯一索引中多个 NULL 互不相等，可绕过幂等）。
func (t *BizTable) Upsert(r Record) (WriteResult, error) {
	k := r.BizKey()
	if !k.Valid() {
		return WriteResult{}, ErrInvalidKey
	}
	key := k.String()

	t.mu.Lock()
	defer t.mu.Unlock()

	if _, ok := t.rows[key]; ok {
		t.rows[key] = r
		t.Overwritten++
		return WriteResult{Key: key, Outcome: OutcomeOverwritten}, nil
	}
	t.rows[key] = r
	t.Inserted++

	sk := Scope{Tenant: r.Tenant, Job: r.Job, Batch: r.Batch, Step: r.Step}.Key()
	if t.scopeIndex[sk] == nil {
		t.scopeIndex[sk] = map[string]bool{}
	}
	t.scopeIndex[sk][key] = true

	if t.batchIndex[r.Batch] == nil {
		t.batchIndex[r.Batch] = map[string]bool{}
	}
	t.batchIndex[r.Batch][key] = true

	return WriteResult{Key: key, Outcome: OutcomeInserted}, nil
}

// ReplaceScope 实现「重跑时按批次覆盖而不是插入」：
// 以 Scope（租户+作业+业务批次+步骤）为覆盖边界，用本次重跑产出的完整结果集
// 收敛该作用域——新集合中的业务键 Upsert，旧集合中本次不再产出的键删除。
// 同一批 rows 重复调用结果稳定（第二次全部命中 Overwritten，不增行）。
//
// 生产实现对应一个事务内的「按批次分区覆盖」：
//
//	DELETE FROM step_result WHERE tenant_id=? AND job_id=? AND batch_no=? AND step_name=?;
//	INSERT INTO step_result (...) VALUES (...);   -- 或 INSERT ... ON DUPLICATE KEY UPDATE
//
// 这里用合并式替换表达同样的最终状态，并能处理重跑结果集缩小（某实体不再产出）。
func (t *BizTable) ReplaceScope(sc Scope, writeBatch string, rows []Record) (ReplaceReport, error) {
	for i := range rows {
		if !sc.Match(rows[i]) {
			return ReplaceReport{}, fmt.Errorf("ReplaceScope: 第 %d 行不属于作用域 %s", i, sc.Key())
		}
		if !rows[i].BizKey().Valid() {
			return ReplaceReport{}, fmt.Errorf("%w: 第 %d 行业务键不完整", ErrInvalidKey, i)
		}
		rows[i].WriteBatch = writeBatch
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	sk := sc.Key()
	oldKeys := t.scopeIndex[sk]
	if oldKeys == nil {
		oldKeys = map[string]bool{}
	}

	newKeys := make(map[string]bool, len(rows))
	rep := ReplaceReport{Scope: sc, WriteBatch: writeBatch}
	for _, r := range rows {
		key := r.BizKey().String()
		newKeys[key] = true
		if _, ok := t.rows[key]; ok {
			t.rows[key] = r
			rep.Overwritten++
			t.Overwritten++
		} else {
			t.rows[key] = r
			rep.Inserted++
			t.Inserted++
			if t.scopeIndex[sk] == nil {
				t.scopeIndex[sk] = map[string]bool{}
			}
			t.scopeIndex[sk][key] = true
			if t.batchIndex[r.Batch] == nil {
				t.batchIndex[r.Batch] = map[string]bool{}
			}
			t.batchIndex[r.Batch][key] = true
		}
	}

	// 旧作用域里本次重跑不再产出的行：删除（结果集收缩）。
	for key := range oldKeys {
		if !newKeys[key] {
			delete(t.rows, key)
			delete(t.scopeIndex[sk], key)
			rep.Removed++
			// 批次索引同步清理（若该批次下已无此键）。
			if bm := t.batchIndex[sc.Batch]; bm != nil {
				delete(bm, key)
			}
		}
	}
	return rep, nil
}

// ReplaceReport 是一次批次覆盖的计数。
type ReplaceReport struct {
	Scope       Scope
	WriteBatch  string
	Inserted    int
	Overwritten int
	Removed     int
}

// Get 按业务键取行。
func (t *BizTable) Get(k BizKey) (Record, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.rows[k.String()]
	return r, ok
}

// Len 返回收敛后的行数（每个业务键至多一行）。
func (t *BizTable) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.rows)
}

// SumMetric 返回当前表 Metric 之和。
func (t *BizTable) SumMetric() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	var s int64
	for _, r := range t.rows {
		s += r.Metric
	}
	return s
}

// ByBatch 返回某业务批次下的全部记录（按业务键排序由调用方需要时处理）。
func (t *BizTable) ByBatch(batch string) []Record {
	t.mu.Lock()
	defer t.mu.Unlock()
	keys := t.batchIndex[batch]
	out := make([]Record, 0, len(keys))
	for k := range keys {
		if r, ok := t.rows[k]; ok {
			out = append(out, r)
		}
	}
	return out
}

// All 返回全部行的副本。
func (t *BizTable) All() []Record {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Record, 0, len(t.rows))
	for _, r := range t.rows {
		out = append(out, r)
	}
	return out
}

func formatID(v int64) string {
	if v == 0 {
		return ""
	}
	return formatInt(v)
}

func formatInt(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
