package backfill

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

// 设计停机：04:00 UTC 起停 6 小时，周期 50 分钟，错过 7 轮。
const (
	testLastRun = 4 * 3600
	testNow     = testLastRun + DesignOutageSec
)

func designPlan(maxRun int) model.Plan {
	return model.Plan{Every: CycleSec, Catch: true, MaxRun: maxRun}
}

func TestSplitDesignOutageOneDay(t *testing.T) {
	bs, err := Split(designPlan(0), testLastRun, testNow, 0, DaySec)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 {
		t.Fatalf("6 小时停机应只落在一个业务日，实为 %d 个批次", len(bs))
	}
	b := bs[0]
	if b.Missed != 7 || b.Backfill != 7 || b.Skipped != 0 || len(b.Rounds) != 7 {
		t.Fatalf("上限不生效时应全量补 7 轮：%+v", b)
	}
	if b.DayKey != "1970-01-01" {
		t.Fatalf("业务日键不对：%s", b.DayKey)
	}
	if !b.Complete() {
		t.Fatal("未截断的批次应完整")
	}
}

func TestSplitCrossDayNotMerged(t *testing.T) {
	// 从 04:00 停 24 小时，跨 00:00 业务日边界。
	bs, err := Split(designPlan(0), testLastRun, testLastRun+24*3600, 0, DaySec)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 2 {
		t.Fatalf("跨业务日应拆成 2 个批次，实为 %d 个", len(bs))
	}
	if bs[0].DayKey == bs[1].DayKey {
		t.Fatalf("两个批次业务日键不应相同：%s %s", bs[0].DayKey, bs[1].DayKey)
	}
	if bs[0].DayIndex == bs[1].DayIndex {
		t.Fatalf("跨日批次 DayIndex 应不同：%d %d", bs[0].DayIndex, bs[1].DayIndex)
	}
	// 第一段的轮次必须全部落在第一个业务日之内，第二段同理，不能有轮次跨日。
	for _, b := range bs {
		dayEnd := dayStartOf(b.DayIndex, 0, DaySec) + DaySec
		dayStart := dayStartOf(b.DayIndex, 0, DaySec)
		for _, at := range b.Rounds {
			if at < dayStart || at >= dayEnd {
				t.Fatalf("业务日 %s 的轮次 %d 落在 [%d,%d) 之外", b.DayKey, at, dayStart, dayEnd)
			}
		}
	}
	if bs[0].Missed != 23 || bs[1].Missed != 5 {
		t.Fatalf("24 小时停机应按业务日分为 23+5 轮，实为 %d+%d", bs[0].Missed, bs[1].Missed)
	}
}

func TestSplitCapPerDay(t *testing.T) {
	bs, err := Split(designPlan(5), testLastRun, testLastRun+24*3600, 0, DaySec)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ missed, backfill, skipped int }{
		{23, 5, 18},
		{5, 5, 0},
	}
	if len(bs) != len(want) {
		t.Fatalf("批次数不对：%d", len(bs))
	}
	for i, w := range want {
		b := bs[i]
		if b.Missed != w.missed || b.Backfill != w.backfill || b.Skipped != w.skipped {
			t.Fatalf("第%d个业务日应为 missed=%d backfill=%d skipped=%d，实为 %+v",
				i+1, w.missed, w.backfill, w.skipped, b)
		}
		if b.Cap != 5 {
			t.Fatalf("生效上限应记 5，实为 %d", b.Cap)
		}
	}
	// 上限保留的是该业务日最近的轮次，被放弃的应是最早的轮次。
	first := bs[0]
	if len(first.Rounds) != 5 {
		t.Fatalf("保留轮次数不对：%d", len(first.Rounds))
	}
	if first.Rounds[0] != testLastRun+19*CycleSec {
		t.Fatalf("上限=5 时应保留该业务日最近 5 轮，最早一轮为 i=19，实为 %d", first.Rounds[0])
	}
	if got := first.Rounds[len(first.Rounds)-1]; got != testLastRun+23*CycleSec {
		t.Fatalf("保留的最后一轮不对：%d", got)
	}
}

func TestSplitRejectsBadOptions(t *testing.T) {
	if _, err := Split(model.Plan{Every: 0, Catch: true}, 0, 100, 0, DaySec); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("周期为 0 应报 ErrBadOption，实为 %v", err)
	}
	if _, err := Split(model.Plan{Every: 60, Catch: true, MaxRun: -1}, 0, 6000, 0, DaySec); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("负上限应报 ErrBadOption，实为 %v", err)
	}
	if _, err := Split(model.Plan{Every: 60, Catch: true}, 0, 6000, 0, 0); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("业务日长度为 0 应报 ErrBadOption，实为 %v", err)
	}
	if bs, err := Split(model.Plan{Every: 60, Catch: true}, 60, 60, 0, DaySec); err != nil || len(bs) != 0 {
		t.Fatalf("没有错过轮次时应返回空且无错：%v %d", err, len(bs))
	}
}

func TestSplitNoCatch(t *testing.T) {
	bs, err := Split(model.Plan{Every: CycleSec, Catch: false}, testLastRun, testNow, 0, DaySec)
	if err != nil || len(bs) != 0 {
		t.Fatalf("Catch=false 不应产生补跑批次：%v %d", err, len(bs))
	}
}

func TestDayKeyWithBusinessDayOffset(t *testing.T) {
	// 业务日在 06:00 UTC 切换：00:00 仍属于前一个业务日。
	offset := 6 * 3600
	if got := DayKey(0, offset, DaySec); got != "1969-12-31" {
		t.Fatalf("00:00 应属于前一天业务日，实为 %s", got)
	}
	if got := DayKey(offset, offset, DaySec); got != "1970-01-01" {
		t.Fatalf("06:00 应属于新业务日，实为 %s", got)
	}
	if got := DayKey(offset-1, offset, DaySec); got != "1969-12-31" {
		t.Fatalf("05:59:59 仍应属于前一天，实为 %s", got)
	}
}

func TestLastOnlyKeepsOneRoundButRecordsAllMissed(t *testing.T) {
	bs, err := LastOnly(model.Plan{Every: CycleSec}, testLastRun, testNow, 0, DaySec)
	if err != nil || len(bs) != 1 {
		t.Fatalf("应返回 1 个批次：%v %d", err, len(bs))
	}
	b := bs[0]
	if b.Backfill != 1 || len(b.Rounds) != 1 {
		t.Fatalf("只补最后一轮应只保留 1 轮：%+v", b)
	}
	if b.Missed != 7 || b.Skipped != 6 {
		t.Fatalf("错过与放弃必须如实记账：%+v", b)
	}
}
