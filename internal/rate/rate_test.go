package rate

import (
	"math"
	"testing"
	"time"
)

// 线上库：池 40，单批占用连接 4 秒。
// 回填表 2400 万行，12 个均匀分片，每批 10000 行 → 共 2400 批。
// 窗口 6000 秒（100 分钟），收尾余量 20% → 可用 4800 秒。
const (
	pool     = 40
	batchSec = 4.0
	batch    = 10000
	rows     = 24000000
	shards   = 12
	windowS  = 6000
	slack    = 0.2
	soft     = 0.25
)

var shardRows = func() []int {
	out := make([]int, shards)
	for i := range out {
		out[i] = rows / shards
	}
	return out
}()

func TestBoundsTarget(t *testing.T) {
	b := Bounds{Min: 0.5, Max: 4}
	if got := b.Target(0); got != 0.5 {
		t.Fatalf("满载应取下限：%v", got)
	}
	if got := b.Target(1); got != 4 {
		t.Fatalf("空闲应取上限：%v", got)
	}
	if got := b.Target(0.5); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("中间应线性：%v", got)
	}
}

func TestBudgetFollowsOnlineConns(t *testing.T) {
	busy := Budget{Pool: pool, Online: 31, Spare: 3, BatchSec: batchSec}
	if busy.Conns() != 6 {
		t.Fatalf("高峰可用连接应为 6：%d", busy.Conns())
	}
	idle := Budget{Pool: pool, Online: 8, Spare: 3, BatchSec: batchSec}
	if idle.Conns() != 29 {
		t.Fatalf("低谷可用连接应为 29：%d", idle.Conns())
	}
	full := Budget{Pool: pool, Online: 40, Spare: 3, BatchSec: batchSec}
	if full.Conns() != 0 {
		t.Fatalf("线上吃满时应为 0：%d", full.Conns())
	}
}

func TestDecideCapsByBudgetAndLoad(t *testing.T) {
	b := Bounds{Min: 0.5, Max: 4}
	busy := Budget{Pool: pool, Online: 31, Spare: 3, BatchSec: batchSec}
	plan, err := Decide(b, Load{CPU: 0, Query: 1}, batch, busy)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(plan.Rate-1.5) > 1e-9 || plan.Workers != 6 {
		t.Fatalf("高峰应被预算截到 1.5 批/s、6 连接：%+v", plan)
	}
	idle := Budget{Pool: pool, Online: 8, Spare: 3, BatchSec: batchSec}
	plan, _ = Decide(b, Load{CPU: 0, Query: 1}, batch, idle)
	if plan.Rate != 4 || plan.Workers != 16 {
		t.Fatalf("低谷应跑到上限 4 批/s、16 连接：%+v", plan)
	}
	// 高负载但预算充足时，按余量降到区间内，而不是写死。
	plan, _ = Decide(b, Load{CPU: 0.7, Query: 1.5}, batch, idle)
	if plan.Rate >= 4 || plan.Rate <= 0.5 {
		t.Fatalf("负载上来应落在区间内：%+v", plan)
	}
	if plan.Headroom <= 0 || plan.Headroom >= 1 {
		t.Fatalf("余量应在 (0,1)：%v", plan.Headroom)
	}
}

func TestDecideSuspendsWhenOnlineSaturated(t *testing.T) {
	b := Bounds{Min: 0.5, Max: 4}
	bud := Budget{Pool: pool, Online: 38, Spare: 3, BatchSec: batchSec}
	plan, err := Decide(b, Load{CPU: 0, Query: 1}, batch, bud)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Rate != 0 || plan.Workers != 0 {
		t.Fatalf("没有连接预算时应暂停：%+v", plan)
	}
}

func TestDecideFlagsShortWindow(t *testing.T) {
	b := Bounds{Min: 0.5, Max: 4}
	// 线上已用 36、留 3，只剩 1 个连接 → 0.25 批/秒，低于窗口下限。
	tight := Budget{Pool: pool, Online: 36, Spare: 3, BatchSec: batchSec}
	plan, err := Decide(b, Load{CPU: 0, Query: 1}, batch, tight)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Short || plan.Rate != 0.25 {
		t.Fatalf("预算低于下限应标记 Short 并按预算降速：%+v", plan)
	}
	// 预算够用时不应误报。
	idle := Budget{Pool: pool, Online: 8, Spare: 3, BatchSec: batchSec}
	plan, _ = Decide(b, Load{CPU: 0, Query: 1}, batch, idle)
	if plan.Short {
		t.Fatalf("预算充足不应标记 Short：%+v", plan)
	}
}

func TestShardRatesSmallFasterLargeSlower(t *testing.T) {
	got, err := ShardRates(1.5, []int{4000000, 2000000, 1000000}, soft)
	if err != nil {
		t.Fatal(err)
	}
	if !(got[0] < got[1] && got[1] < got[2]) {
		t.Fatalf("大分片应更慢、小分片应更快：%v", got)
	}
	var sum float64
	for _, r := range got {
		sum += r
	}
	if math.Abs(sum-1.5) > 1e-9 {
		t.Fatalf("分片速率合计应等于总速率：%v", sum)
	}
	// 每行速率：大分片更低。
	perRowLarge := got[0] / 4000000
	perRowSmall := got[2] / 1000000
	if perRowLarge >= perRowSmall {
		t.Fatalf("大分片的每行速率应更低：%v vs %v", perRowLarge, perRowSmall)
	}
}

func TestMinTotalRateUniformIsHalf(t *testing.T) {
	got, err := MinTotalRate(shardRows, batch, windowS, slack, soft)
	if err != nil {
		t.Fatal(err)
	}
	// 12 个均匀分片共 2400 批；可用 4800 秒，每批需 0.5 秒 → 0.5 批/s。
	if math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("均匀分片的下限应为 0.5 批/s：%v", got)
	}
}

func TestMinTotalRateSkewRaisesFloor(t *testing.T) {
	skewed := []int{4000000, 4000000, 3000000, 3000000, 2000000, 2000000,
		1000000, 1000000, 1000000, 1000000, 1000000, 1000000}
	got, err := MinTotalRate(skewed, batch, windowS, slack, soft)
	if err != nil {
		t.Fatal(err)
	}
	// 偏斜后 4M 行的大分片分到约 34.4% 的总速率，要 1.251 批/s 才在 4800 秒内扫完。
	if math.Abs(got-1.251) > 0.02 {
		t.Fatalf("偏斜分片的下限约为 1.251 批/s：%v", got)
	}
	if got <= 0.5 {
		t.Fatal("偏斜应抬高下限")
	}
}

func TestFinishTimesBothEnds(t *testing.T) {
	slow, err := Slowest(shardRows, batch, 0.5, soft)
	if err != nil {
		t.Fatal(err)
	}
	// 均匀分片时每片速率 0.5/12、各 200 万行 → 4000 秒，12 片并发一起跑完。
	// 窗口 6000 秒、留 20% 收尾 → 4800 秒，0.5 批/s 留了 800 秒缓冲。
	if slow != 80*time.Minute {
		t.Fatalf("下限 0.5 批/s 应 80 分钟扫完：%v", slow)
	}
	fast, _ := Slowest(shardRows, batch, 4, soft)
	if fast != 10*time.Minute {
		t.Fatalf("上限 4 批/s 应 10 分钟扫完：%v", fast)
	}
	busyCap, _ := Slowest(shardRows, batch, 1.5, soft)
	if busyCap.Round(time.Second) != 26*time.Minute+40*time.Second {
		t.Fatalf("高峰上限 1.5 批/s 应约 26m40s 扫完：%v", busyCap)
	}
	if slow > windowS*time.Second || busyCap > windowS*time.Second {
		t.Fatal("两端都应在窗口内完成")
	}
}

func TestTimeoutRateCalibration(t *testing.T) {
	need, err := CalibrateLoad(pool, 16, 0.22)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(need-30.769) > 0.01 {
		t.Fatalf("线上需求应约 30.77 连接当量：%v", need)
	}
	if got := TimeoutRate(pool, 16, need); math.Abs(got-0.22) > 1e-9 {
		t.Fatalf("不限速应复现 22%% 超时：%v", got)
	}
	if got := TimeoutRate(pool, 6, need); got != 0 {
		t.Fatalf("高峰上限 6 连接应无超时：%v", got)
	}
	if got := TimeoutRate(pool, 2, need); got != 0 {
		t.Fatalf("下限 2 连接应无超时：%v", got)
	}
	// 低谷线上需求约 8：上限 16 连接也不超时。
	if got := TimeoutRate(pool, 16, 8); got != 0 {
		t.Fatalf("低谷上限不应超时：%v", got)
	}
}

func TestControllerRisesSlowDropsFast(t *testing.T) {
	b := Bounds{Min: 0.5, Max: 4}
	idle := Budget{Pool: pool, Online: 8, Spare: 3, BatchSec: batchSec}
	busy := Budget{Pool: pool, Online: 31, Spare: 3, BatchSec: batchSec}
	var c Controller
	if _, err := c.Update(b, Load{CPU: 0, Query: 1}, batch, busy, 0.25); err != nil {
		t.Fatal(err)
	}
	// 冷启动落到下限 0.5，而不是直接顶到预算上限 1.5。
	if c.Rate() != 0.5 {
		t.Fatalf("冷启动应落到下限 0.5：%v", c.Rate())
	}
	if _, err := c.Update(b, Load{CPU: 0, Query: 1}, batch, idle, 0.25); err != nil {
		t.Fatal(err)
	}
	if c.Rate() <= 0.5 || c.Rate() >= 4 {
		t.Fatalf("上调应逐步放开：%v", c.Rate())
	}
	if c.Rate() != 0.5+4*0.25 {
		t.Fatalf("首轮上调步长应为 25%%：%v", c.Rate())
	}
	if _, err := c.Update(b, Load{CPU: 0.9, Query: 1.8}, batch, idle, 0.25); err != nil {
		t.Fatal(err)
	}
	// 下调不爬坡：负载恶化后必须立刻贴近目标值（0.5~0.6），不能还停在 2 以上。
	if c.Rate() > 0.6 {
		t.Fatalf("下调应立即生效：%v", c.Rate())
	}
}
