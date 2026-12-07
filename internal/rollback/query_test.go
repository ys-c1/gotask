package rollback

import (
	"errors"
	"testing"
)

func TestQueryPointsByBatch(t *testing.T) {
	w, _ := DefaultDesign().Build()
	pts, err := w.PointsOfBatch("batch-03")
	if err != nil {
		t.Fatalf("按批次查回滚点失败：%v", err)
	}
	if len(pts) != 500 {
		t.Fatalf("batch-03 应有 500 个回滚点，实得 %d", len(pts))
	}
	for i, p := range pts {
		if p.BatchID != "batch-03" || p.PointSeq != i+1 {
			t.Fatalf("回滚点归属/顺序不对：%+v", p)
		}
	}
}

func TestLocateRecordToBatch(t *testing.T) {
	w, _ := DefaultDesign().Build()
	ref, ok := w.Locate("batch-13/row-250")
	if !ok || ref.BatchID != "batch-13" || ref.TxID != 113 || ref.PointSeq != 251 {
		t.Fatalf("应定位到 batch-13 第二个事务：%+v %v", ref, ok)
	}
	if _, ok := w.Locate("missing/row"); ok {
		t.Fatal("不存在的记录不应定位成功")
	}
}

func TestExportRowsMatchPoints(t *testing.T) {
	w, _ := DefaultDesign().Build()
	rows := Export(w)
	if len(rows) != 10000 {
		t.Fatalf("导出清单应逐条对应 10000 个回滚点，实得 %d", len(rows))
	}
	// 导出按批次与落点序号排序。
	prevBatch, prevSeq := "", 0
	for _, r := range rows {
		if r.BatchID == prevBatch && r.PointSeq <= prevSeq {
			t.Fatalf("导出顺序不递增：%+v", r)
		}
		prevBatch, prevSeq = r.BatchID, r.PointSeq
	}
	if rows[0].Kind != "update" || rows[0].AfterChecksum == "" {
		t.Fatalf("清单首行缺字段：%+v", rows[0])
	}
}

func TestPluginInsertsAreDeletesOnRollback(t *testing.T) {
	w, _ := DefaultDesign().Build()
	pts, _ := w.PointsOfBatch("batch-02")
	found := false
	for _, p := range pts {
		if p.RecordID == "batch-02/row-010" {
			found = true
			if p.BeforeImage == nil {
				t.Fatal("标定数据是改写行，BeforeImage 不应为空")
			}
		}
	}
	if !found {
		t.Fatal("未找到标定记录")
	}
}

func TestApplyRestoresAndDetectsDrift(t *testing.T) {
	l := NewLedger()
	_ = l.AddBatch(Batch{ID: "b1", CommittedAt: 10, Rows: 2})
	before := []byte("orig")
	after := []byte("migrated")
	_ = l.Record(Point{BatchID: "b1", TxID: 1, PointSeq: 1, RecordID: "r1", BeforeImage: before, AfterChecksum: Checksum(after), CapturedAt: 1})
	_ = l.Record(Point{BatchID: "b1", TxID: 1, PointSeq: 2, RecordID: "r2", BeforeImage: nil, AfterChecksum: Checksum(after), CapturedAt: 2})

	store := map[string][]byte{"r1": after, "r2": after}
	actions, err := l.PlanBatch("b1")
	if err != nil {
		t.Fatal(err)
	}
	pts, _ := l.PointsOfBatch("b1")
	n, err := Apply(store, actions, pts)
	if err != nil || n != 2 {
		t.Fatalf("应退回 2 行：n=%d err=%v", n, err)
	}
	if string(store["r1"]) != "orig" {
		t.Fatalf("改写行应写回原值：%q", store["r1"])
	}
	if _, ok := store["r2"]; ok {
		t.Fatal("插入行应被删除")
	}

	// 落点后数据被改过：漂移检测必须拦住，不得覆盖别人的写。
	l2 := NewLedger()
	_ = l2.AddBatch(Batch{ID: "b1", CommittedAt: 10, Rows: 1})
	_ = l2.Record(Point{BatchID: "b1", TxID: 1, PointSeq: 1, RecordID: "r1", BeforeImage: before, AfterChecksum: Checksum(after), CapturedAt: 1})
	actions2, _ := l2.PlanBatch("b1")
	pts2, _ := l2.PointsOfBatch("b1")
	store2 := map[string][]byte{"r1": []byte("someone-else")}
	if _, err := Apply(store2, actions2, pts2); !errors.Is(err, ErrDrift) {
		t.Fatalf("漂移应拒绝回滚：%v", err)
	}
}

func TestCapturedFieldsComplete(t *testing.T) {
	want := map[string]bool{
		"BatchID": false, "TxID": false, "PointSeq": false, "RecordID": false,
		"BeforeImage": false, "AfterChecksum": false, "CapturedAt": false,
	}
	fields := CapturedFields()
	if len(fields) != len(want) {
		t.Fatalf("回滚点字段集合应为 7 个，实得 %d", len(fields))
	}
	for _, f := range fields {
		if _, ok := want[f.Key]; !ok {
			t.Fatalf("出现未知回滚点字段 %s", f.Key)
		}
		if !f.Required || f.Meaning == "" {
			t.Fatalf("字段 %s 必须标记必填并有含义说明", f.Key)
		}
		want[f.Key] = true
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("回滚点必须记录的字段集合缺少 %s", k)
		}
	}
}

func TestCapturedScopeTouchesEveryMigratedRow(t *testing.T) {
	// 圈定范围：迁移写入或改写的每一行都必须有回滚点。
	withReport, _ := DefaultDesign().Compare()
	if withReport.Covered != withReport.Total {
		t.Fatalf("有回滚点版必须覆盖全部迁移行：covered=%d total=%d",
			withReport.Covered, withReport.Total)
	}
	for _, b := range withReport.Batches {
		if b.Covered != b.Rows {
			t.Fatalf("批次 %s 未覆盖全部行：%d/%d", b.BatchID, b.Covered, b.Rows)
		}
	}
}
