package rollback

import (
	"strings"
	"testing"
)

func TestReportPerBatchLossAndCost(t *testing.T) {
	_, without := DefaultDesign().Compare()
	// 事故版前 17 批有点，后 3 批没点；每批 500 行。
	for _, b := range without.Batches {
		wantCovered := b.Rows
		if strings.HasPrefix(b.BatchID, "batch-18") ||
			strings.HasPrefix(b.BatchID, "batch-19") ||
			strings.HasPrefix(b.BatchID, "batch-20") {
			wantCovered = 0
			if b.Lost != 500 || b.Covered != 0 {
				t.Fatalf("尾段批次 %s 应整批丢失：%+v", b.BatchID, b)
			}
		}
		if b.Covered != wantCovered {
			t.Fatalf("批次 %s 覆盖数不符：%d != %d", b.BatchID, b.Covered, wantCovered)
		}
		// 回滚耗时只计有点的行，与丢失条数互补。
		if b.RollbackSec+b.Lost != b.Rows {
			t.Fatalf("批次 %s 耗时+丢失应等于行数：%d+%d != %d",
				b.BatchID, b.RollbackSec, b.Lost, b.Rows)
		}
	}
}

func TestTotalLossAndCostReconcile(t *testing.T) {
	w, wo := DefaultDesign().Compare()
	if w.Covered+w.Lost != w.Total || wo.Covered+wo.Lost != wo.Total {
		t.Fatal("覆盖 + 丢失必须等于总行数")
	}
	if wo.RollbackSec+wo.Lost != wo.Total || w.RollbackSec != w.Total {
		t.Fatalf("耗时口径不符：有点版=%d 无点版=%d 丢失=%d 总行=%d",
			w.RollbackSec, wo.RollbackSec, wo.Lost, wo.Total)
	}
	// 15% 丢失 = 尾段 3 批 = 1500 行。
	if wo.Lost != 1500 || int(wo.LossRatio()*100) != 15 {
		t.Fatalf("丢失应为 1500 行 / 15%%：%d / %.2f%%", wo.Lost, wo.LossRatio()*100)
	}
}

func TestExportIsStableAndComplete(t *testing.T) {
	w1, _ := DefaultDesign().Build()
	w2, _ := DefaultDesign().Build()
	e1, e2 := Export(w1), Export(w2)
	if len(e1) != len(e2) {
		t.Fatal("两次导出条数应一致")
	}
	for i := range e1 {
		if e1[i] != e2[i] {
			t.Fatalf("导出不确定：%+v != %+v", e1[i], e2[i])
		}
	}
	// 清单覆盖每个批次，可逐批核对。
	perBatch := map[string]int{}
	for _, r := range e1 {
		perBatch[r.BatchID]++
	}
	for i := 1; i <= DefaultDesign().Batches; i++ {
		id := DefaultDesign().BatchID(i)
		if perBatch[id] != 500 {
			t.Fatalf("清单中批次 %s 条数不符：%d", id, perBatch[id])
		}
	}
}

func TestRenderCompareMentionsBothVersions(t *testing.T) {
	w, wo := DefaultDesign().Compare()
	out := RenderCompare(w, wo)
	for _, want := range []string{"per-batch", "no-point", "15.0%"} {
		if !strings.Contains(out, want) {
			t.Fatalf("对照表缺少 %q：\n%s", want, out)
		}
	}
}
