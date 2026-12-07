package rollback

import "sort"

// ActionKind 是回滚动作类型。
type ActionKind string

const (
	// ActionDelete 删除迁移插入的行（BeforeImage 为 nil）。
	ActionDelete ActionKind = "delete"
	// ActionRestore 把迁移改写过的行写回 BeforeImage。
	ActionRestore ActionKind = "restore"
)

// Action 是一条可执行的回滚动作，执行器按它逐条退回。
type Action struct {
	Kind     ActionKind
	RecordID string
	Image    []byte // ActionRestore 的目标值
	BatchID  string
	TxID     int
	PointSeq int
}

// PlanBatch 生成一个批次的回滚动作：按落点序号逆序，插入先删、改写后写回。
// 批次缺回滚点或跨事务时返回错误（跨事务请用 PlanTx 分段处理）。
func (l *Ledger) PlanBatch(id string) ([]Action, error) {
	b, ok := l.batches[id]
	if !ok {
		return nil, ErrMissingPoint
	}
	if n := b.WithoutPoint(); n > 0 {
		return nil, ErrMissingPoint
	}
	if b.CrossTx() {
		return nil, ErrCrossTx
	}
	return actionsFor(b, func(p Point) bool { return true }), nil
}

// PlanTx 生成一个批次中属于指定事务的回滚动作，顺序同 PlanBatch。
// 跨事务批次只能这样分段退回：先退回后提交的事务，再退回前一个。
func (l *Ledger) PlanTx(batchID string, txID int) ([]Action, error) {
	b, ok := l.batches[batchID]
	if !ok {
		return nil, ErrMissingPoint
	}
	return actionsFor(b, func(p Point) bool { return p.TxID == txID }), nil
}

// actionsFor 按落点序号逆序构造动作，filter 选行。
func actionsFor(b *Batch, filter func(Point) bool) []Action {
	pts := append([]Point(nil), b.Points...)
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].PointSeq < pts[j].PointSeq })
	var out []Action
	for i := len(pts) - 1; i >= 0; i-- {
		p := pts[i]
		if !filter(p) {
			continue
		}
		a := Action{RecordID: p.RecordID, BatchID: p.BatchID, TxID: p.TxID, PointSeq: p.PointSeq}
		if p.Insert() {
			a.Kind = ActionDelete
		} else {
			a.Kind = ActionRestore
			a.Image = append([]byte(nil), p.BeforeImage...)
		}
		out = append(out, a)
	}
	return out
}

// Apply 在内存行存储上执行回滚动作，返回实际退回的行数。
//
// 执行前核对漂移：改写行当前内容必须等于落点记录的 AfterChecksum，插入行
// 必须仍在；否则说明落点后数据被别的写入改过，此时按原值退回会覆盖别人的
// 写，返回 ErrDrift 并由调用方决定（通常是转人工，而不是硬写）。
// store 的键是 RecordID，值是当前行内容。
func Apply(store map[string][]byte, actions []Action, points []Point) (int, error) {
	afterOf := map[string]string{}
	for _, p := range points {
		afterOf[p.RecordID] = p.AfterChecksum
	}
	n := 0
	for _, a := range actions {
		cur, ok := store[a.RecordID]
		if a.Kind == ActionDelete {
			if !ok {
				return n, ErrDrift
			}
			delete(store, a.RecordID)
			n++
			continue
		}
		if !ok {
			return n, ErrDrift
		}
		if want, has := afterOf[a.RecordID]; has && Checksum(cur) != want {
			return n, ErrDrift
		}
		store[a.RecordID] = append([]byte(nil), a.Image...)
		n++
	}
	return n, nil
}
