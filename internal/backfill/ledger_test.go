package backfill

import (
	"errors"
	"testing"
)

func planBatches(t *testing.T, cap int) []Batch {
	t.Helper()
	bs, err := Split(designPlan(cap), testLastRun, testNow, 0, DaySec)
	if err != nil {
		t.Fatal(err)
	}
	return bs
}

func TestLedgerRecordsBackfilledRounds(t *testing.T) {
	l := NewLedger()
	bs := planBatches(t, 5) // 设计 7 轮、上限 5 -> 补 5、放弃 2
	for _, b := range bs {
		if err := l.Record(NewEntryFromBatch(b)); err != nil {
			t.Fatal(err)
		}
	}
	got := l.Totals()
	if got.Missed != 7 || got.Backfilled != 5 || got.Skipped != 2 {
		t.Fatalf("账目汇总应为 7/5/2，实为 %+v", got)
	}
}

func TestReconcileExposesMissingRecords(t *testing.T) {
	bs := planBatches(t, 0) // 需要补 7 轮
	l := NewLedger()
	// 只记了一部分：实际只补完 6 轮，放弃 0 轮，账本无法解释第 7 轮。
	if err := l.Record(Entry{DayKey: bs[0].DayKey, Missed: 7, Backfilled: 6, Skipped: 0}); err != nil {
		t.Fatal(err)
	}
	r := Reconcile(bs, l)
	if r.OK {
		t.Fatal("存在账目解释不了的缺口时不应自洽")
	}
	if r.Short != 1 {
		t.Fatalf("应有 1 轮缺口，实为 %d", r.Short)
	}
	row := r.Rows[0]
	if row.Shortfall != 1 || row.Unexplained != 1 {
		t.Fatalf("缺口与不可解释缺口都应为 1：%+v", row)
	}
	if row.Complete() || row.Consistent() {
		t.Fatalf("未补全且账目解释不了的业务日不应标为完整/自洽：%+v", row)
	}
}

func TestReconcileExplainedShortfallIsNotOKViolation(t *testing.T) {
	bs := planBatches(t, 0)
	l := NewLedger()
	// 上限放弃的缺口是可解释的：记 5 补、2 放弃。
	if err := l.Record(Entry{DayKey: bs[0].DayKey, Missed: 7, Backfilled: 5, Skipped: 2}); err != nil {
		t.Fatal(err)
	}
	r := Reconcile(bs, l)
	if !r.OK {
		t.Fatalf("上限放弃是可解释缺口，账目应自洽：%+v", r)
	}
	row := r.Rows[0]
	if row.Shortfall != 2 || row.Unexplained != 0 {
		t.Fatalf("应有 2 轮缺口且全部可解释：%+v", row)
	}
	if row.Complete() {
		t.Fatal("有缺口时不应标为完整")
	}
}

func TestReconcileMissingDayIsNotOK(t *testing.T) {
	bs, err := Split(designPlan(5), testLastRun, testLastRun+24*3600, 0, DaySec)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLedger()
	// 只记了第一个业务日。
	if err := l.Record(NewEntryFromBatch(bs[0])); err != nil {
		t.Fatal(err)
	}
	r := Reconcile(bs, l)
	if r.OK {
		t.Fatal("缺少第二个业务日记录时账目不应自洽")
	}
	if r.Short != bs[0].Skipped+bs[1].Missed {
		t.Fatalf("总缺口应为第一日上限放弃%d+第二日整日未记%d，实为 %d",
			bs[0].Skipped, bs[1].Missed, r.Short)
	}
	if r.Rows[1].Shortfall != bs[1].Missed {
		t.Fatalf("第二日整日未记的缺口应为 %d，实为 %d", bs[1].Missed, r.Rows[1].Shortfall)
	}
}

func TestLedgerRejectsBadRecords(t *testing.T) {
	l := NewLedger()
	cases := []Entry{
		{DayKey: "", Missed: 3, Backfilled: 3},
		{DayKey: "d1", Missed: 3, Backfilled: 2, Skipped: 2},
		{DayKey: "d2", Missed: -1},
	}
	for i, c := range cases {
		if err := l.Record(c); !errors.Is(err, ErrBadRecord) {
			t.Fatalf("第%d条非法账目应被拒：%v", i+1, err)
		}
	}
	if err := l.Record(Entry{DayKey: "d1", Missed: 3, Backfilled: 3}); err != nil {
		t.Fatal(err)
	}
	if err := l.Record(Entry{DayKey: "d1", Missed: 1, Backfilled: 1}); !errors.Is(err, ErrBadRecord) {
		t.Fatalf("重复业务日应被拒：%v", err)
	}
}
