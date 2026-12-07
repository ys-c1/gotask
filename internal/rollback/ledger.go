package rollback

import (
	"fmt"
	"sort"
)

// Point 是一个回滚点：迁移写入一行数据之前留下的原值。
//
// BatchID 是问题定位键；TxID 是事务边界；PointSeq 是批内落点序号（严格递增）。
// BeforeImage 为 nil 表示插入行（回滚时删除），否则回滚时写回原值。
// AfterChecksum 是迁移写入值的摘要，用于发现落点后的数据漂移。
type Point struct {
	BatchID       string
	TxID          int
	PointSeq      int
	RecordID      string
	BeforeImage   []byte
	AfterChecksum string
	CapturedAt    int
}

// Insert 报告该回滚点对应的是否为插入。
func (p Point) Insert() bool { return p.BeforeImage == nil }

// BatchRef 指出一个回滚点属于哪个批次、哪个事务、落点序号。
type BatchRef struct {
	BatchID  string
	TxID     int
	PointSeq int
}

// Ref 返回回滚点的归属。
func (p Point) Ref() BatchRef {
	return BatchRef{BatchID: p.BatchID, TxID: p.TxID, PointSeq: p.PointSeq}
}

// Batch 是一个迁移批次。
//
// Rows 是本批迁移写入的行数，Points 是这些行落下的回滚点。一个批次必须
// 完整落点后才允许提交；批次之间不得共用一个事务，同一事务内的落点序号
// 必须严格递增。一个批次若跨多个事务，则只能按事务分段退回，不能整体退回。
type Batch struct {
	ID          string
	StartedAt   int
	CommittedAt int
	Rows        int
	Points      []Point
}

// Covered 返回本批已落点的行数。
func (b Batch) Covered() int { return len(b.Points) }

// WithoutPoint 返回本批中没有回滚点的行数。
func (b Batch) WithoutPoint() int {
	n := b.Rows - b.Covered()
	if n < 0 {
		return 0
	}
	return n
}

// TxIDs 返回本批涉及的事务号，按升序去重。
func (b Batch) TxIDs() []int {
	seen := map[int]bool{}
	var out []int
	for _, p := range b.Points {
		if !seen[p.TxID] {
			seen[p.TxID] = true
			out = append(out, p.TxID)
		}
	}
	sort.Ints(out)
	return out
}

// CrossTx 报告本批是否跨事务。
func (b Batch) CrossTx() bool { return len(b.TxIDs()) > 1 }

// Ledger 是回滚点账本，按批次持有回滚点。
type Ledger struct {
	batches map[string]*Batch
	order   []string
}

// NewLedger 建空账本。
func NewLedger() *Ledger { return &Ledger{batches: map[string]*Batch{}} }

// AddBatch 登记一个批次；批次号为空或重复返回错误。
func (l *Ledger) AddBatch(b Batch) error {
	if b.ID == "" {
		return fmt.Errorf("%w: 批次号为空", ErrBadPoint)
	}
	if _, ok := l.batches[b.ID]; ok {
		return fmt.Errorf("%w: 批次重复 %s", ErrBadPoint, b.ID)
	}
	b.Points = append([]Point(nil), b.Points...)
	l.batches[b.ID] = &b
	l.order = append(l.order, b.ID)
	return nil
}

// Record 为一行数据落回滚点。只接受已登记的批次；落点必须发生在提交之前；
// 批内序号必须严格递增。允许序号推进时切换事务，但这样的批次会被标记跨事务。
func (l *Ledger) Record(p Point) error {
	b, ok := l.batches[p.BatchID]
	if !ok {
		return fmt.Errorf("%w: 批次 %s 未登记", ErrMissingPoint, p.BatchID)
	}
	if p.RecordID == "" {
		return fmt.Errorf("%w: 记录主键为空", ErrBadPoint)
	}
	if p.CapturedAt > b.CommittedAt {
		return fmt.Errorf("%w: 回滚点落在提交之后 %s", ErrMissingPoint, p.BatchID)
	}
	if n := len(b.Points); n > 0 {
		if p.PointSeq <= b.Points[n-1].PointSeq {
			return fmt.Errorf("%w: %s 序号 %d 不大于 %d",
				ErrUnsequenced, p.BatchID, p.PointSeq, b.Points[n-1].PointSeq)
		}
	}
	b.Points = append(b.Points, p)
	return nil
}

// BatchOf 返回一个批次的副本。
func (l *Ledger) BatchOf(id string) (Batch, bool) {
	b, ok := l.batches[id]
	if !ok {
		return Batch{}, false
	}
	cp := *b
	cp.Points = append([]Point(nil), b.Points...)
	return cp, true
}

// BatchIDs 返回登记顺序的批次号。
func (l *Ledger) BatchIDs() []string { return append([]string(nil), l.order...) }

// PointsOfBatch 按批次查回滚点，返回按落点序号升序排列的副本。
//
// 批次有行却没有回滚点时，仍然返回已落的点，同时返回 ErrMissingPoint——
// 查询方既能看出哪些行进不了回滚，又不会把空清单误当成「该批无事」。
func (l *Ledger) PointsOfBatch(id string) ([]Point, error) {
	b, ok := l.batches[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrMissingPoint, id)
	}
	out := append([]Point(nil), b.Points...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].PointSeq < out[j].PointSeq })
	if n := b.WithoutPoint(); n > 0 {
		return out, fmt.Errorf("%w: %s 缺 %d 行", ErrMissingPoint, id, n)
	}
	return out, nil
}

// Locate 按记录主键定位它所属的批次与落点，供事故时从一行数据追到具体一批。
func (l *Ledger) Locate(recordID string) (BatchRef, bool) {
	for _, id := range l.order {
		for _, p := range l.batches[id].Points {
			if p.RecordID == recordID {
				return p.Ref(), true
			}
		}
	}
	return BatchRef{}, false
}

// RollbackBatch 按落点逆序退回一个批次的全部行，返回退回的行数。
//
// 批次缺回滚点时拒绝（无点部分无法退回）；跨事务时拒绝整体退回，调用方
// 必须改用 RollbackTx 分段处理。执行器负责按 BeforeImage / Insert 落实数据。
func (l *Ledger) RollbackBatch(id string) (int, error) {
	b, ok := l.batches[id]
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrMissingPoint, id)
	}
	if n := b.WithoutPoint(); n > 0 {
		return 0, fmt.Errorf("%w: %s 缺 %d 行", ErrMissingPoint, id, n)
	}
	if b.CrossTx() {
		return 0, fmt.Errorf("%w: %s 涉及事务 %v", ErrCrossTx, id, b.TxIDs())
	}
	return len(b.Points), nil
}

// RollbackTx 退回一个批次中属于指定事务的部分，返回退回的行数。
// 这是跨事务批次的唯一可行退法：分段退回后批次处于部分退回状态。
func (l *Ledger) RollbackTx(batchID string, txID int) (int, error) {
	b, ok := l.batches[batchID]
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrMissingPoint, batchID)
	}
	n := 0
	for _, p := range b.Points {
		if p.TxID == txID {
			n++
		}
	}
	return n, nil
}
