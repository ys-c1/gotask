package retention

import (
	"errors"
	"fmt"

	"gotask/internal/model"
)

// Outcome 是单条结果搬迁的结果分类。
type Outcome int

const (
	// OutcomeMigrated 本次新写入冷对象并新登记索引。
	OutcomeMigrated Outcome = iota
	// OutcomeSkipped 重复搬迁：对象与索引均已存在，幂等跳过。
	OutcomeSkipped
)

// String 返回中文分类，便于报告与日志。
func (o Outcome) String() string {
	switch o {
	case OutcomeMigrated:
		return "migrated"
	case OutcomeSkipped:
		return "skipped-duplicate"
	default:
		return "unknown"
	}
}

// ItemReport 是单条结果的搬迁明细。
type ItemReport struct {
	RunID   string
	BatchID string
	Outcome Outcome
	ColdKey string
}

// MigrationReport 是一个批次（或一次回填）的搬迁汇总。
type MigrationReport struct {
	BatchID      string
	Candidates   int
	Migrated     int // 新搬入冷存储的对象数
	Skipped      int // 重复搬迁幂等跳过数
	IndexWritten int // 新写入索引条目数
	IndexSkipped int // 索引已存在跳过数
	Conflicts    []string
	Items        []ItemReport
}

// Archiver 把热结果搬迁到冷存储并回填批次索引。
//
// 幂等由三层共同保证，重复执行任意次都不会产生两份结果：
//  1. 冷对象键由 (BatchID, RunID) 确定性生成，同键同内容 Put 命中；
//  2. 索引以 (BatchID, RunID, Checksum)  DedupKey 去重，批次集合是 set 语义；
//  3. Archiver 台账记录已完成的 DedupKey，搬迁前短路。
type Archiver struct {
	cold  *ColdStore
	index *ColdIndex
	// ledger 记录已成功完成「对象+索引」的去重键。
	ledger map[string]struct{}
}

// NewArchiver 建归档器。
func NewArchiver(cold *ColdStore, index *ColdIndex) *Archiver {
	if cold == nil {
		cold = NewColdStore()
	}
	if index == nil {
		index = NewColdIndex()
	}
	return &Archiver{cold: cold, index: index, ledger: map[string]struct{}{}}
}

// Cold 暴露底层冷存储（核对/清理用）。
func (a *Archiver) Cold() *ColdStore { return a.cold }

// Index 暴露底层索引（批次查询用）。
func (a *Archiver) Index() *ColdIndex { return a.index }

// MigrateRun 搬迁单条结果并回填索引。重复调用安全。
// 成功时会把记录的 Location/ColdKey/ArchivedAt 同步为冷归档状态。
func (a *Archiver) MigrateRun(r *ResultRecord, now int) (ItemReport, error) {
	if r == nil {
		return ItemReport{}, fmt.Errorf("%w: 结果记录为空", model.ErrBadOption)
	}
	if r.Checksum == "" {
		r.Checksum = Checksum(r.Payload)
	}
	key := ColdKey(r.BatchID, r.RunID)
	dedup := DedupKey(r.BatchID, r.RunID, r.Checksum)
	item := ItemReport{RunID: r.RunID, BatchID: r.BatchID, ColdKey: key}

	// 台账短路：本进程内已完整搬迁过同一身份同一内容。
	if _, done := a.ledger[dedup]; done {
		item.Outcome = OutcomeSkipped
		// 即使台账命中，也校正记录上的层级指针（可能来自其他路径）。
		r.Location = LocCold
		r.ColdKey = key
		return item, nil
	}

	objectExisted, err := a.cold.Put(ColdObject{
		Key:        key,
		BatchID:    r.BatchID,
		RunID:      r.RunID,
		Status:     r.Status,
		FinishedAt: r.FinishedAt,
		Checksum:   r.Checksum,
		Data:       r.Payload,
		StoredAt:   now,
	})
	if err != nil {
		return item, err
	}

	indexExisted, err := a.index.Upsert(IndexEntry{
		DedupKey:   dedup,
		BatchID:    r.BatchID,
		RunID:      r.RunID,
		Status:     r.Status,
		FinishedAt: r.FinishedAt,
		ColdKey:    key,
		Checksum:   r.Checksum,
		IndexedAt:  now,
	})
	if err != nil {
		// 索引失败不回滚对象（对象键确定性，重试幂等）；返回错误让调用方重试。
		return item, err
	}

	a.ledger[dedup] = struct{}{}
	r.Location = LocCold
	r.ColdKey = key
	if !objectExisted && r.ArchivedAt == 0 {
		r.ArchivedAt = now
	}

	switch {
	case objectExisted && indexExisted:
		item.Outcome = OutcomeSkipped
	default:
		item.Outcome = OutcomeMigrated
	}
	return item, nil
}

// MigrateBatch 搬迁结果表中某批次的全部结果。可对同一批次反复执行。
func (a *Archiver) MigrateBatch(table *ResultTable, batchID string, now int) (MigrationReport, error) {
	rep := MigrationReport{BatchID: batchID}
	rows := table.ByBatch(batchID)
	rep.Candidates = len(rows)
	for _, r := range rows {
		beforeIdx := a.index.Len()
		item, err := a.MigrateRun(r, now)
		if err != nil {
			rep.Conflicts = append(rep.Conflicts, r.RunID+": "+err.Error())
			continue
		}
		rep.Items = append(rep.Items, item)
		if item.Outcome == OutcomeSkipped {
			rep.Skipped++
		} else {
			rep.Migrated++
		}
		// 用索引条数变化区分「新写索引」与「索引已存在」。
		if a.index.Len() > beforeIdx {
			rep.IndexWritten++
		} else {
			rep.IndexSkipped++
		}
	}
	return rep, nil
}

// MigrateAll 搬迁结果表中所有批次。
func (a *Archiver) MigrateAll(table *ResultTable, now int) ([]MigrationReport, error) {
	batches := map[string]struct{}{}
	for _, r := range table.All() {
		batches[r.BatchID] = struct{}{}
	}
	var reps []MigrationReport
	for b := range batches {
		rep, err := a.MigrateBatch(table, b, now)
		if err != nil {
			return reps, err
		}
		reps = append(reps, rep)
	}
	return reps, nil
}

// BackfillIndex 修复性回填：扫描冷存储中的全部对象，把缺失的索引补齐。
// 用于事故第二项「结果已搬冷存储但索引没回填」的恢复；重复执行幂等。
// 返回新回填条数与已存在跳过条数。
func (a *Archiver) BackfillIndex(now int) (backfilled, skipped int, err error) {
	for _, o := range a.cold.All() {
		dedup := DedupKey(o.BatchID, o.RunID, o.Checksum)
		existed, err := a.index.Upsert(IndexEntry{
			DedupKey:   dedup,
			BatchID:    o.BatchID,
			RunID:      o.RunID,
			Status:     o.Status,
			FinishedAt: o.FinishedAt,
			ColdKey:    o.Key,
			Checksum:   o.Checksum,
			IndexedAt:  now,
		})
		if err != nil {
			return backfilled, skipped, err
		}
		a.ledger[dedup] = struct{}{}
		if existed {
			skipped++
		} else {
			backfilled++
		}
	}
	return backfilled, skipped, nil
}

// LookupByBatch 是批次号查询的便捷入口：返回该批次在冷索引中的条目，
// 并按条目取出冷对象；任一对象缺失时返回带 ErrConflict 语义的错误。
func (a *Archiver) LookupByBatch(batchID string) ([]*IndexEntry, []*ColdObject, error) {
	entries := a.index.ByBatch(batchID)
	objs := make([]*ColdObject, 0, len(entries))
	for _, e := range entries {
		o, ok := a.cold.Get(e.ColdKey)
		if !ok {
			return entries, nil, fmt.Errorf("%w: 批次 %s 索引指向的对象 %s 不存在",
				ErrIndexBroken, batchID, e.ColdKey)
		}
		objs = append(objs, o)
	}
	return entries, objs, nil
}

// ErrIndexBroken 表示索引与对象不一致（索引指向缺失对象）。
var ErrIndexBroken = errors.New("冷索引与冷对象不一致")
