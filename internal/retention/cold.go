package retention

import (
	"fmt"
	"sort"

	"gotask/internal/model"
)

// ColdObject 是冷存储中的一个结果对象（结果表行的归档副本）。
type ColdObject struct {
	Key        string // 确定性对象键 cold/results/<batch>/<run>，同一 Run 永远只有一个键
	BatchID    string // 批次号
	RunID      string // 执行实例
	Status     Status // 终态，清理时按状态取有效 TTL
	FinishedAt int    // 保留锚点（天），与热结果一致
	Checksum   string // 内容校验和
	Data       []byte
	StoredAt   int // 首次搬迁天
}

// ColdKey 生成确定性冷对象键：身份只由 (BatchID, RunID) 决定，
// 因此重复搬迁命中同一对象，不会产生第二份结果。
func ColdKey(batchID, runID string) string {
	return fmt.Sprintf("cold/results/%s/%s", batchID, runID)
}

// DedupKey 是索引/台账的幂等去重键，含校验和：同一身份同一内容只登记一次；
// 内容变化会得到不同键，由调用方按冲突处理而非静默产生两份。
func DedupKey(batchID, runID, checksum string) string {
	return batchID + "\x00" + runID + "\x00" + checksum
}

// ColdStore 是冷对象存储的内存实现；生产环境可把 Put/Get/Delete 换成
// S3/OSS/对象存储 SDK，幂等语义（同键同内容不新增、同键异内容报冲突）保持不变。
type ColdStore struct {
	objects map[string]*ColdObject
}

// NewColdStore 建冷存储。
func NewColdStore() *ColdStore {
	return &ColdStore{objects: map[string]*ColdObject{}}
}

// Put 写入对象。
//   - 键不存在：写入，existed=false；
//   - 键已存在且校验和相同：幂等命中，existed=true，不新增对象、不覆盖数据；
//   - 键已存在但校验和不同：返回 ErrConflict，防止同一 Run 出现两份不一致结果。
func (c *ColdStore) Put(o ColdObject) (existed bool, err error) {
	if o.Key == "" || o.BatchID == "" || o.RunID == "" {
		return false, fmt.Errorf("%w: 冷对象键/批次/运行标识不能为空", model.ErrBadOption)
	}
	if o.Checksum == "" {
		o.Checksum = Checksum(o.Data)
	}
	if old, ok := c.objects[o.Key]; ok {
		if old.Checksum != o.Checksum {
			return true, fmt.Errorf("%w: 冷对象键 %s 已存在不同内容（old=%s new=%s）",
				model.ErrConflict, o.Key, old.Checksum, o.Checksum)
		}
		return true, nil
	}
	cp := o
	cp.Data = append([]byte(nil), o.Data...)
	c.objects[o.Key] = &cp
	return false, nil
}

// Get 按对象键取对象。
func (c *ColdStore) Get(key string) (*ColdObject, bool) {
	o, ok := c.objects[key]
	return o, ok
}

// Delete 删除对象，返回是否存在。
func (c *ColdStore) Delete(key string) bool {
	if _, ok := c.objects[key]; !ok {
		return false
	}
	delete(c.objects, key)
	return true
}

// Len 返回对象数。
func (c *ColdStore) Len() int { return len(c.objects) }

// All 返回全部冷对象（按键排序，确定性输出）。
func (c *ColdStore) All() []*ColdObject {
	out := make([]*ColdObject, 0, len(c.objects))
	for _, o := range c.objects {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// IndexEntry 是冷存储索引的一条：把「批次号 / RunID」映射到冷对象键。
// 没有这张索引，冷对象即使存在也无法按批次找回（清单第二项）。
type IndexEntry struct {
	DedupKey   string
	BatchID    string
	RunID      string
	Status     Status
	FinishedAt int
	ColdKey    string
	Checksum   string
	IndexedAt  int
}

// ColdIndex 是支持按批次号查询的冷存储索引，回填天然幂等。
type ColdIndex struct {
	byDedup map[string]*IndexEntry
	byBatch map[string]map[string]*IndexEntry // batch -> dedupKey -> entry（集合语义）
}

// NewColdIndex 建空索引。
func NewColdIndex() *ColdIndex {
	return &ColdIndex{
		byDedup: map[string]*IndexEntry{},
		byBatch: map[string]map[string]*IndexEntry{},
	}
}

// Upsert 幂等回填一条索引。
//   - 同一 DedupKey 重复写入：返回 existing=true，索引条数不变；
//   - 同一 (BatchID, RunID) 已有不同校验和的条目：返回 ErrConflict；
//   - 新条目：登记到 dedup 表与批次集合。
func (i *ColdIndex) Upsert(e IndexEntry) (existing bool, err error) {
	if e.BatchID == "" || e.RunID == "" || e.ColdKey == "" {
		return false, fmt.Errorf("%w: 索引条目批次/运行/对象键不能为空", model.ErrBadOption)
	}
	if e.DedupKey == "" {
		e.DedupKey = DedupKey(e.BatchID, e.RunID, e.Checksum)
	}
	if _, ok := i.byDedup[e.DedupKey]; ok {
		return true, nil
	}
	// 同一批次+运行已有别的内容版本：拒绝，避免批次查询返回两条互相矛盾的结果。
	for _, old := range i.byBatch[e.BatchID] {
		if old.RunID == e.RunID && old.Checksum != e.Checksum {
			return false, fmt.Errorf("%w: 批次 %s 的 Run %s 已索引不同内容",
				model.ErrConflict, e.BatchID, e.RunID)
		}
	}
	cp := e
	i.byDedup[e.DedupKey] = &cp
	if i.byBatch[e.BatchID] == nil {
		i.byBatch[e.BatchID] = map[string]*IndexEntry{}
	}
	i.byBatch[e.BatchID][e.DedupKey] = &cp
	return false, nil
}

// ByBatch 按批次号返回该批的全部索引条目（按 RunID 排序）。
// 这是「迁移完按批次号找得回」的主查询入口。
func (i *ColdIndex) ByBatch(batchID string) []*IndexEntry {
	set := i.byBatch[batchID]
	out := make([]*IndexEntry, 0, len(set))
	for _, e := range set {
		out = append(out, e)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].RunID < out[b].RunID })
	return out
}

// Get 按幂等去重键取索引条目。
func (i *ColdIndex) Get(dedupKey string) (*IndexEntry, bool) {
	e, ok := i.byDedup[dedupKey]
	return e, ok
}

// Delete 删除一条索引（过期清理用），返回是否存在。
func (i *ColdIndex) Delete(dedupKey string) bool {
	e, ok := i.byDedup[dedupKey]
	if !ok {
		return false
	}
	delete(i.byDedup, dedupKey)
	if set := i.byBatch[e.BatchID]; set != nil {
		delete(set, dedupKey)
		if len(set) == 0 {
			delete(i.byBatch, e.BatchID)
		}
	}
	return true
}

// Len 返回索引条目总数。
func (i *ColdIndex) Len() int { return len(i.byDedup) }

// BatchCount 返回有索引的批次数。
func (i *ColdIndex) BatchCount() int { return len(i.byBatch) }
