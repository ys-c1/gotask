package api

import "testing"

func TestRollbackCompareThroughAPI(t *testing.T) {
	withPoints, withoutPoints := CompareRollbackPolicies()
	if withPoints.Lost != 0 {
		t.Fatalf("按批次落点版不应丢数据：%d", withPoints.Lost)
	}
	if withoutPoints.Lost != 1500 {
		t.Fatalf("只在结束落点版应丢 1500 行：%d", withoutPoints.Lost)
	}
	if got := withoutPoints.LossRatio() * 100; got != 15 {
		t.Fatalf("丢失占比应为 15%%，实得 %.2f%%", got)
	}
	if len(RollbackFields()) != 7 {
		t.Fatalf("回滚点必须记录字段应为 7 个，实得 %d", len(RollbackFields()))
	}
}

func TestRollbackLedgerQueryAndExportThroughAPI(t *testing.T) {
	withPoints, _ := CompareRollbackPolicies()
	_ = withPoints
	l := NewRollbackLedger()
	_ = l.AddBatch(Batch{ID: "b1", CommittedAt: 10, Rows: 1})
	_ = l.Record(Point{BatchID: "b1", TxID: 1, PointSeq: 1, RecordID: "r1",
		BeforeImage: []byte("orig"), CapturedAt: 1})
	if rows := ExportRollbackPoints(l); len(rows) != 1 || rows[0].BatchID != "b1" {
		t.Fatalf("导出清单不对：%+v", rows)
	}
	if ref, ok := l.Locate("r1"); !ok || ref.BatchID != "b1" {
		t.Fatalf("应能按记录定位到批次：%+v %v", ref, ok)
	}
}
