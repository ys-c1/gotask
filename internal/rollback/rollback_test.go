package rollback

import (
	"errors"
	"testing"
)

func TestDesignLossIsFifteenPercent(t *testing.T) {
	withReport, withoutReport := DefaultDesign().Compare()
	if withReport.Total != 10000 || withoutReport.Total != 10000 {
		t.Fatalf("两版总行数应同为 10000：%d/%d", withReport.Total, withoutReport.Total)
	}
	if withReport.Lost != 0 {
		t.Fatalf("有回滚点版不应丢数据：%d", withReport.Lost)
	}
	if withoutReport.Lost != 1500 {
		t.Fatalf("无回滚点版应丢 1500 行：%d", withoutReport.Lost)
	}
	if got := withoutReport.LossRatio(); got != 0.15 {
		t.Fatalf("无回滚点版丢失占比应为 15.0%%，实得 %.4f", got*100)
	}
	// 回滚耗时与丢失条数同口径：每行 1 秒，只对有点的行计费。
	if withoutReport.RollbackSec != 8500 || withReport.RollbackSec != 10000 {
		t.Fatalf("回滚耗时不符：%d/%d", withReport.RollbackSec, withoutReport.RollbackSec)
	}
}

func TestPerBatchPolicyCoversEveryBatch(t *testing.T) {
	w, _ := DefaultDesign().Build()
	for _, id := range w.BatchIDs() {
		b, _ := w.BatchOf(id)
		if b.WithoutPoint() != 0 {
			t.Fatalf("批次 %s 缺 %d 行回滚点", id, b.WithoutPoint())
		}
	}
}

func TestMissingPointRejectsRollback(t *testing.T) {
	_, wo := DefaultDesign().Build()
	// 尾段批次在事故版里没有任何点。
	if _, err := wo.RollbackBatch("batch-18"); !errors.Is(err, ErrMissingPoint) {
		t.Fatalf("无点批次应拒绝回滚：%v", err)
	}
	if _, err := wo.PointsOfBatch("batch-18"); !errors.Is(err, ErrMissingPoint) {
		t.Fatalf("无点批次应查不到回滚点：%v", err)
	}
}

func TestCrossTxCannotRollbackWholeBatch(t *testing.T) {
	w, _ := DefaultDesign().Build()
	// batch-05 / batch-13 跨两个事务，整体退回必须拒绝。
	if _, err := w.RollbackBatch("batch-05"); !errors.Is(err, ErrCrossTx) {
		t.Fatalf("跨事务批次应拒绝整体回滚：%v", err)
	}
	// 单事务批次可以整体回滚。
	n, err := w.RollbackBatch("batch-01")
	if err != nil || n != 500 {
		t.Fatalf("单事务批次应可整体回滚：n=%d err=%v", n, err)
	}
	// 跨事务批次按事务分段退回。
	if n, err := w.RollbackTx("batch-05", 5); err != nil || n != 250 {
		t.Fatalf("应退回首个事务 250 行：n=%d err=%v", n, err)
	}
	if n, err := w.RollbackTx("batch-05", 105); err != nil || n != 250 {
		t.Fatalf("应退回第二个事务 250 行：n=%d err=%v", n, err)
	}
}

func TestRecordMustPrecedeCommit(t *testing.T) {
	l := NewLedger()
	_ = l.AddBatch(Batch{ID: "b1", StartedAt: 0, CommittedAt: 10, Rows: 1})
	if err := l.Record(Point{BatchID: "b1", RecordID: "r", PointSeq: 1, CapturedAt: 11}); !errors.Is(err, ErrMissingPoint) {
		t.Fatalf("提交后才落点应拒绝：%v", err)
	}
	if err := l.Record(Point{BatchID: "b1", RecordID: "r", PointSeq: 1, CapturedAt: 5}); err != nil {
		t.Fatalf("提交前落点应接受：%v", err)
	}
	// 序号必须严格递增。
	if err := l.Record(Point{BatchID: "b1", RecordID: "r2", PointSeq: 1, CapturedAt: 6}); !errors.Is(err, ErrUnsequenced) {
		t.Fatalf("序号不递增应拒绝：%v", err)
	}
	if err := l.Record(Point{BatchID: "b1", RecordID: "r2", PointSeq: 2, CapturedAt: 6}); err != nil {
		t.Fatalf("序号递增应接受：%v", err)
	}
}

func TestDuplicateBatchRejected(t *testing.T) {
	l := NewLedger()
	_ = l.AddBatch(Batch{ID: "b1", CommittedAt: 10, Rows: 1})
	if err := l.AddBatch(Batch{ID: "b1", CommittedAt: 10, Rows: 1}); !errors.Is(err, ErrBadPoint) {
		t.Fatalf("重复批次号应拒绝：%v", err)
	}
}
