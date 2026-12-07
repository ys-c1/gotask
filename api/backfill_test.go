package api

import (
	"math"
	"testing"
	"time"
)

// 核对场景（与文档一致）：
// 线上库连接池 40，单批占用连接 4 秒；回填 2400 万行、12 个等大分片、每批 1 万行。
// 窗口 100 分钟，收尾余量 20% → 可用 4800 秒。
// 基线：不限速回填固定占 16 个连接，实测线上查询超时 22%。
const (
	batchRows = 24000000
	shardCnt  = 12
	unlimited = 16 // 不限速回填常驻连接数
	poolSize  = 40
)

func shardRowsUniform() []int {
	out := make([]int, shardCnt)
	for i := range out {
		out[i] = batchRows / shardCnt
	}
	return out
}

func TestBackfillIntervalEndpoints(t *testing.T) {
	o := DefaultBackfillOptions()
	rows := shardRowsUniform()

	lo, err := BackfillWindowFloor(o, rows)
	if err != nil {
		t.Fatal(err)
	}
	// 2400 批 / 4800 秒 = 0.5 批/秒。
	if math.Abs(lo-0.5) > 1e-9 {
		t.Fatalf("窗口下限应为 0.5 批/秒：%v", lo)
	}

	// 高峰：线上已用 31，池 40，留 3 → 回填 6 连接 → 1.5 批/秒。
	bHigh, err := BackfillBounds(o, rows, 31)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(bHigh.Min-0.5) > 1e-9 || math.Abs(bHigh.Max-1.5) > 1e-9 {
		t.Fatalf("高峰区间应为 [0.5, 1.5]：%v", bHigh)
	}
	// 低谷：线上已用 8，留 3 → 29 连接，但扫描器上限 4 批/秒。
	bIdle, err := BackfillBounds(o, rows, 8)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(bIdle.Min-0.5) > 1e-9 || math.Abs(bIdle.Max-4) > 1e-9 {
		t.Fatalf("低谷区间应为 [0.5, 4.0]：%v", bIdle)
	}

	// 两端完成时间：下限 80 分钟，高峰上限 26 分 40 秒，低谷上限 10 分钟。
	for _, tc := range []struct {
		name string
		rate float64
		want time.Duration
	}{
		{"下限", 0.5, 80 * time.Minute},
		{"高峰上限", 1.5, 26*time.Minute + 40*time.Second},
		{"低谷上限", 4.0, 10 * time.Minute},
	} {
		got, err := BackfillFinish(o, tc.rate, rows)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("%s 完成时间应为 %v，实为 %v", tc.name, tc.want, got)
		}
		if got > time.Duration(o.WindowSec)*time.Second {
			t.Fatalf("%s 超出窗口：%v", tc.name, got)
		}
	}
}

func TestBackfillRateFollowsLoadAndConns(t *testing.T) {
	o := DefaultBackfillOptions()
	rows := shardRowsUniform()
	healthy := RateLoad{CPU: 0, Query: 1}

	// 连接数变化：同样健康，高峰只给 1.5，低谷放开到 4。
	high, _ := BackfillPlan(o, healthy, rows, 31)
	idle, _ := BackfillPlan(o, healthy, rows, 8)
	if high.Rate != 1.5 || high.Workers != 6 {
		t.Fatalf("高峰应按连接预算限到 1.5 批/s、6 连接：%+v", high)
	}
	if idle.Rate != 4 || idle.Workers != 16 {
		t.Fatalf("低谷应放开到 4 批/s、16 连接：%+v", idle)
	}
	if idle.Rate <= high.Rate {
		t.Fatal("低谷速率必须高于高峰，否则低峰期会白等窗口")
	}

	// 负载变化：连接相同，CPU 与查询耗时变差时自动降速，不靠写死。
	loaded, _ := BackfillPlan(o, RateLoad{CPU: 0.7, Query: 1.5}, rows, 8)
	if loaded.Rate >= idle.Rate || loaded.Rate < 0.5 {
		t.Fatalf("负载上来应落在区间内且低于空闲：%+v", loaded)
	}
	if loaded.Headroom >= 1 || loaded.Headroom <= 0 {
		t.Fatalf("负载采样应反映到余量：%v", loaded.Headroom)
	}
}

func TestBackfillShardsLargeSlower(t *testing.T) {
	o := DefaultBackfillOptions()
	got, err := BackfillShardRates(o, 1.5, []int{4000000, 2000000, 1000000})
	if err != nil {
		t.Fatal(err)
	}
	// 大分片单路速率更低，小分片更高。
	if !(got[0] < got[1] && got[1] < got[2]) {
		t.Fatalf("应大分片降速、小分片提速：%v", got)
	}
	var sum float64
	for _, r := range got {
		sum += r
	}
	if math.Abs(sum-1.5) > 1e-9 {
		t.Fatalf("分片速率合计应等于总速率：%v", sum)
	}
}

func TestUnlimitedVersusCappedTimeout(t *testing.T) {
	// 由 22% 实测反推线上连接当量：24 个连接支撑不起的需求 = 24/0.78。
	need, err := CalibrateOnlineLoad(poolSize, unlimited, 0.22)
	if err != nil {
		t.Fatal(err)
	}
	// 不限速占用 16 个连接时，超时复核回 22%。
	if got := OnlineTimeoutRate(poolSize, unlimited, need); math.Abs(got-0.22) > 1e-9 {
		t.Fatalf("不限速应复现 22%% 超时：%v", got)
	}
	// 限速后回填最多占 6（高峰）或 2（下限），线上都不再超时。
	for _, conns := range []int{6, 2} {
		if got := OnlineTimeoutRate(poolSize, conns, need); got != 0 {
			t.Fatalf("回填占 %d 连接时不应再有超时：%v", conns, got)
		}
	}
	// 不定死连接数：低谷线上需求约 8，回填即使占 16 也不超时——这正是低峰可放开的原因。
	if got := OnlineTimeoutRate(poolSize, unlimited, 8); got != 0 {
		t.Fatalf("低谷不应超时：%v", got)
	}
}
