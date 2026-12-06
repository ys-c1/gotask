package checkpoint

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestEligibleAllThreeConditions(t *testing.T) {
	// 窗口 50：At=1 的点陈旧度 99 超限，At>=50 的点仍在窗内。
	con := Constraints{MinCompleteness: 0.9, MaxStaleness: 50}
	cases := []struct {
		name string
		c    Checkpoint
		want bool
	}{
		{"三项全满足", Checkpoint{ID: "ok", At: 50, Healthy: true, Completeness: 1, Steps: 5}, true},
		{"未完成的半成品不选", Checkpoint{ID: "half", At: 90, Healthy: false, Completeness: 1, Steps: 6}, false},
		{"健康但缺段不选", Checkpoint{ID: "gappy", At: 60, Healthy: true, Completeness: 0.77, Steps: 5}, false},
		{"完整度恰好达边界", Checkpoint{ID: "edge", At: 60, Healthy: true, Completeness: 0.9, Steps: 5}, true},
		{"太旧不选", Checkpoint{ID: "stale", At: 1, Healthy: true, Completeness: 1, Steps: 5}, false},
		{"未来时间戳不选", Checkpoint{ID: "future", At: 200, Healthy: true, Completeness: 1, Steps: 5}, false},
		{"完整度越界不选", Checkpoint{ID: "bad", At: 50, Healthy: true, Completeness: 1.2, Steps: 5}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Eligible(tc.c, con, 100); got != tc.want {
				t.Fatalf("%s: Eligible=%v want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestPickNewestHealthyFresh(t *testing.T) {
	con := Constraints{MinCompleteness: 0.9, MaxStaleness: 100}
	points := []Checkpoint{
		{ID: "latest-half", At: 95, Healthy: false, Completeness: 1, Steps: 8},
		{ID: "healthy-gap", At: 90, Healthy: true, Completeness: 0.77, Steps: 7},
		{ID: "good", At: 80, Healthy: true, Completeness: 1, Steps: 6},
		{ID: "older-good", At: 70, Healthy: true, Completeness: 0.95, Steps: 4},
	}
	got, ok := Pick(points, con, 100)
	if !ok || got.ID != "good" {
		t.Fatalf("应跳过半成品和缺段点，选最近的可用点：%+v", got)
	}
}

func TestPickNoneWhenAllUnusable(t *testing.T) {
	con := Constraints{MinCompleteness: 0.9, MaxStaleness: 100}
	points := []Checkpoint{
		{ID: "half", At: 95, Healthy: false, Completeness: 1, Steps: 8},
		{ID: "gappy", At: 90, Healthy: true, Completeness: 0.5, Steps: 7},
	}
	if _, ok := Pick(points, con, 100); ok {
		t.Fatal("没有同时满足健康与完整度的点时应返回 false")
	}
}

func TestCompareGapAndRollback(t *testing.T) {
	// 最近点是缺 23% 的健康点：只看时间会恢复出残缺数据。
	points := []Checkpoint{
		{ID: "latest", At: 90, Healthy: true, Completeness: 0.77, Steps: 9},
		{ID: "safe", At: 80, Healthy: true, Completeness: 1, Steps: 6},
	}
	con := Constraints{MinCompleteness: 0.9, MaxStaleness: 100}
	cmp := Compare(points, con, 100, 10, 2)

	if !cmp.TimeOnly.Found || cmp.TimeOnly.Point.ID != "latest" {
		t.Fatalf("只看时间应选最近点：%+v", cmp.TimeOnly)
	}
	if !cmp.Safe.Found || cmp.Safe.Point.ID != "safe" {
		t.Fatalf("按健康度筛应选完整点：%+v", cmp.Safe)
	}
	if !near(cmp.TimeOnly.Gap, 0.23) {
		t.Fatalf("只看时间的残缺占比应为 0.23，实为 %f", cmp.TimeOnly.Gap)
	}
	if cmp.Safe.Gap != 0 {
		t.Fatalf("安全选点应无残缺，实为 %f", cmp.Safe.Gap)
	}
	if !near(cmp.GapReduction, 0.23) {
		t.Fatalf("残缺差值应为 0.23，实为 %f", cmp.GapReduction)
	}
	// 回退耗时：latest 重放 1 步=2，safe 重放 4 步=8，安全选点多花 6。
	if cmp.TimeOnly.Rollback != 2 || cmp.Safe.Rollback != 8 || cmp.ExtraRollback != 6 {
		t.Fatalf("回退差值核对失败：time=%d safe=%d extra=%d",
			cmp.TimeOnly.Rollback, cmp.Safe.Rollback, cmp.ExtraRollback)
	}
}

func TestCompareMissingSafePoint(t *testing.T) {
	points := []Checkpoint{{ID: "only", At: 90, Healthy: false, Completeness: 0.5, Steps: 9}}
	cmp := Compare(points, Constraints{MinCompleteness: 0.9}, 100, 10, 2)
	if !cmp.TimeOnly.Found || cmp.Safe.Found {
		t.Fatal("只看时间有点、安全选点无点时状态不对")
	}
	if cmp.GapReduction != 0 || cmp.ExtraRollback != 0 {
		t.Fatal("无法成对比较时差值应保持零值")
	}
}

func TestDensityGrowsWithTaskLength(t *testing.T) {
	short, err := Density(10, 10)
	if err != nil {
		t.Fatal(err)
	}
	medium, err := Density(50, 10)
	if err != nil {
		t.Fatal(err)
	}
	long, err := Density(200, 10)
	if err != nil {
		t.Fatal(err)
	}
	// 基础间隔 10：短任务不加密，中等任务 6 步一点，长任务 5 步一点。
	if short.Interval != 10 || short.Count != 1 {
		t.Fatalf("短任务密度不对：%+v", short)
	}
	if medium.Interval != 6 || medium.Count != 9 {
		t.Fatalf("中等任务密度不对：%+v", medium)
	}
	if long.Interval != 5 || long.Count != 40 {
		t.Fatalf("长任务应更密：%+v", long)
	}
	if long.Interval >= short.Interval {
		t.Fatal("长任务间隔必须短于短任务")
	}
}

func TestDensityBadInput(t *testing.T) {
	if _, err := Density(0, 10); err == nil {
		t.Fatal("任务长度为 0 应报错")
	}
	if _, err := Density(10, 0); err == nil {
		t.Fatal("基础间隔为 0 应报错")
	}
}

func TestDueIntervalAndTail(t *testing.T) {
	// 间隔 5、总长 12：第 5、10 步落点，末步 12 也必落。
	due := map[int]bool{5: true, 10: true, 12: true}
	for step := 1; step <= 12; step++ {
		got := Due(step, 12, 5)
		if got != due[step] {
			t.Fatalf("step %d Due=%v want %v", step, got, due[step])
		}
	}
	if Due(13, 12, 5) {
		t.Fatal("超出总长不应落点")
	}
}
