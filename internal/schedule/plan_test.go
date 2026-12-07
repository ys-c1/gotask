package schedule

import (
	"reflect"
	"testing"
	"time"
)

func mustNY(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func day(t *testing.T, y int, m time.Month, d int) time.Time {
	t.Helper()
	return time.Date(y, m, d, 0, 0, 0, 0, mustNY(t))
}

func keys(slots []Slot) []string {
	out := make([]string, 0, len(slots))
	for _, s := range slots {
		out = append(out, s.Kind+"@"+s.Pub.UTC().Format("2006-01-02T15:04Z"))
	}
	return out
}

// 2026-03-08：本地 02:00→03:00 不存在。02:30 应显式顺延到 03:30 EDT。
func TestSpringShift(t *testing.T) {
	dp, err := PlanDay(Spec{Zone: "America/New_York", Hour: 2, Min: 30}, day(t, 2026, 3, 8))
	if err != nil {
		t.Fatal(err)
	}
	if dp.Jump == nil || !dp.Jump.Ahead {
		t.Fatalf("应识别为春季跳变日：%+v", dp.Jump)
	}
	if !dp.Manual {
		t.Fatal("跳变档必须标记人工确认")
	}
	if len(dp.Slots) != 1 || dp.Slots[0].Kind != KindSpringShift {
		t.Fatalf("应顺延一轮：%v", keys(dp.Slots))
	}
	if got := dp.Slots[0].Wall; got != "2026-03-08 03:30 EDT" {
		t.Fatalf("顺延应落在 03:30 EDT，实为 %s", got)
	}
	if len(dp.Jump.Skipped) != 1 {
		t.Fatalf("应留档被跳过的原时键：%v", dp.Jump.Skipped)
	}
}

func TestSpringSkip(t *testing.T) {
	dp, err := PlanDay(Spec{Zone: "America/New_York", Hour: 2, Min: 30, Spring: SpringSkip}, day(t, 2026, 3, 8))
	if err != nil {
		t.Fatal(err)
	}
	if len(dp.Slots) != 1 || dp.Slots[0].Kind != KindMissing || !dp.Slots[0].Skip {
		t.Fatalf("应按策略跳过：%v", keys(dp.Slots))
	}
	if dp.Jump == nil || len(dp.Jump.Skipped) != 1 {
		t.Fatalf("跳过必须写进队列：%+v", dp.Jump)
	}
}

func TestSpringNormalMinuteBeforeJump(t *testing.T) {
	// 01:30 在跳变前，仍然唯一存在，不应被误判为不存在。
	dp, err := PlanDay(Spec{Zone: "America/New_York", Hour: 1, Min: 30}, day(t, 2026, 3, 8))
	if err != nil {
		t.Fatal(err)
	}
	if len(dp.Slots) != 1 || dp.Slots[0].Kind != KindNormal {
		t.Fatalf("01:30 应正常：%v", keys(dp.Slots))
	}
	if got := dp.Slots[0].Wall; got != "2026-03-08 01:30 EST" {
		t.Fatalf("应为 01:30 EST，实为 %s", got)
	}
}

// 2026-11-01：本地 01:00→02:00 重复出现一次。
func TestFallRepeated(t *testing.T) {
	dp, err := PlanDay(Spec{Zone: "America/New_York", Hour: 1, Min: 30}, day(t, 2026, 11, 1))
	if err != nil {
		t.Fatal(err)
	}
	if dp.Jump == nil || dp.Jump.Ahead {
		t.Fatalf("应识别为秋季跳变日：%+v", dp.Jump)
	}
	if len(dp.Slots) != 2 {
		t.Fatalf("应两遍都跑：%v", keys(dp.Slots))
	}
	first, second := dp.Slots[0], dp.Slots[1]
	if first.Kind != KindFallFirst || second.Kind != KindFallSecond {
		t.Fatalf("类别不对：%v", keys(dp.Slots))
	}
	if first.Wall != "2026-11-01 01:30 EDT" {
		t.Fatalf("第一遍应为 EDT，实为 %s", first.Wall)
	}
	if second.Wall != "2026-11-01 01:30 EST" {
		t.Fatalf("第二遍应为 EST，实为 %s", second.Wall)
	}
	if first.Pub.Equal(second.Pub) {
		t.Fatal("两遍必须是不同的 UTC 时刻")
	}
	if !first.Pub.Before(second.Pub) {
		t.Fatal("第一遍必须早于第二遍")
	}
	if len(dp.Jump.Repeated) != 2 {
		t.Fatalf("应留档两遍：%v", dp.Jump.Repeated)
	}
}

func TestFallRunOnce(t *testing.T) {
	dp, err := PlanDay(Spec{Zone: "America/New_York", Hour: 1, Min: 30, Fall: FallRunOnce}, day(t, 2026, 11, 1))
	if err != nil {
		t.Fatal(err)
	}
	// 被丢弃的第二遍仍留在轮次表里，标 Skip，便于对账。
	run := 0
	for _, sl := range dp.Slots {
		if !sl.Skip {
			run++
		}
	}
	if run != 1 || dp.Slots[0].Kind != KindFallFirst {
		t.Fatalf("只跑第一遍：%v", keys(dp.Slots))
	}
	if len(dp.Jump.Skipped) != 1 || len(dp.Jump.Repeated) != 0 {
		t.Fatalf("第二遍应记录为跳过：%+v", dp.Jump)
	}
}

// 固定时区：上海没有夏令时，任何一天都不应出现跳变。
func TestFixedZoneNoJump(t *testing.T) {
	for _, d := range [][3]int{{2026, 3, 8}, {2026, 11, 1}, {2026, 6, 21}} {
		dp, err := PlanDay(Spec{Zone: "Asia/Shanghai", Hour: 2, Min: 30}, day(t, d[0], time.Month(d[1]), d[2]))
		if err != nil {
			t.Fatal(err)
		}
		if dp.Jump != nil || dp.Manual {
			t.Fatalf("%v 不应有跳变：%+v", d, dp.Jump)
		}
		if len(dp.Slots) != 1 || dp.Slots[0].Kind != KindNormal {
			t.Fatalf("应恰好一轮：%v", keys(dp.Slots))
		}
	}
}

func TestAuditCounts(t *testing.T) {
	for _, zone := range []string{"America/New_York", "Europe/Berlin"} {
		for _, sp := range []Spec{
			{Zone: zone, Hour: 2, Min: 30}, // 春季会命中不存在区间
			{Zone: zone, Hour: 1, Min: 30}, // 秋季会命中重复区间
			{Zone: zone, Hour: 9, Min: 0},  // 与跳变无关
		} {
			r, err := AuditYear(sp, 2026)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.JumpDays) == 0 {
				t.Fatalf("%s 应至少有一个跳变日", zone)
			}
			t.Logf("%s %02d:%02d -> 跳变日 %d, 顺延 %d, 漏跑 %d, 重跑 %d, 计划 %d, 占比 %.2f%%",
				zone, sp.Hour, sp.Min, len(r.JumpDays), r.Shifted, r.Missed, r.Repeated, r.Planned,
				r.Ratio()*100)
		}
	}
}

// 幂等：同一输入重复排程结果完全一致，供补跑对账。
func TestPlanDayDeterministic(t *testing.T) {
	a, _ := PlanDay(Spec{Zone: "America/New_York", Hour: 1, Min: 30}, day(t, 2026, 11, 1))
	b, _ := PlanDay(Spec{Zone: "America/New_York", Hour: 1, Min: 30}, day(t, 2026, 11, 1))
	if !reflect.DeepEqual(a.Slots, b.Slots) {
		t.Fatalf("排程不稳定：%v vs %v", keys(a.Slots), keys(b.Slots))
	}
}
