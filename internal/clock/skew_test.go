package clock_test

import (
	"testing"

	"gotask/internal/clock"
	"gotask/internal/event"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/quota"
	"gotask/internal/schedule"
)

// 三个节点的本地时钟相对统一时间的偏差（秒）。
var nodeSkew = []int{0, 1, 2}

// base 是统一时间基准，避开 gate 的 opened==0 特判。
const base = 10_000

// check 是一次依赖判定：prod 节点写入时刻，cons 节点读取当前时刻做判定。
type check struct {
	point      string
	prod, cons int
	margin     int // 相对判定边界的距离（秒）
}

// boundaryMargins 是每个判定点边界附近的取值，skew 会翻转判定。
// fillerMargins 远离边界，skew 不翻转判定，用于模拟正常流量。
var boundaryMargins = map[string][]int{
	"schedule.missed": {29, 30, 31}, // every=10，边界在 10 的倍数
	"schedule.next":   {29, 30, 31}, // every=30
	"event.dedup":     {29, 30, 31}, // ttl=30
	"event.drop":      {29, 30, 31}, // ttl=30
	"gate.timeout":    {29, 30, 31}, // timeout=30
	"quota.pick":      {-1, 0, 1},   // 两快照时刻差
}

var fillerMargins = map[string][]int{
	"schedule.missed": {0, 95, 5},
	"schedule.next":   {0, 60, 10},
	"event.dedup":     {0, 60, 10},
	"event.drop":      {0, 60, 10},
	"gate.timeout":    {0, 60, 10},
	"quota.pick":      {-10, 10, -5},
}

// workload 生成全部判定用例：每个判定点 9 个节点对 × 3 个边界值
// （27 个边界用例）+ 9×2 + 5 个远离边界用例，共 50 个。
func workload(t *testing.T) []check {
	t.Helper()
	var pairs [][2]int
	for p := range nodeSkew {
		for c := range nodeSkew {
			pairs = append(pairs, [2]int{p, c})
		}
	}
	var out []check
	for _, pt := range clock.Points {
		bm, ok := boundaryMargins[pt.ID]
		if !ok {
			t.Fatalf("判定点 %s 缺少边界用例，判定点集合与核对用例不一致", pt.ID)
		}
		for _, pc := range pairs {
			for _, m := range bm {
				out = append(out, check{point: pt.ID, prod: pc[0], cons: pc[1], margin: m})
			}
		}
		fm := fillerMargins[pt.ID]
		for _, pc := range pairs {
			for _, m := range fm[:2] {
				out = append(out, check{point: pt.ID, prod: pc[0], cons: pc[1], margin: m})
			}
		}
		for _, pc := range pairs[:5] {
			out = append(out, check{point: pt.ID, prod: pc[0], cons: pc[1], margin: fm[2]})
		}
	}
	return out
}

// judge 执行一次判定。local 为 true 时，时刻由产生方节点的本地时钟写入、
// 判定方节点的本地时钟读取；否则双方都取统一时间源。
func judge(c check, local bool) any {
	sp, sc := 0, 0
	if local {
		sp, sc = nodeSkew[c.prod], nodeSkew[c.cons]
	}
	switch c.point {
	case "schedule.missed":
		return schedule.Missed(base+sp, base+c.margin+sc, 10)
	case "schedule.next":
		next := schedule.NextAt(base+sp, 30)
		return base+c.margin+sc >= next // 到期触发判定
	case "event.dedup":
		d, _ := event.NewDedup(30)
		d.Seen("k", base+sp)
		return d.Seen("k", base+c.margin+sc)
	case "event.drop":
		items := []event.Item{
			{Key: "b", Priority: 1, At: base + sp},
			{Key: "f", Priority: 0, At: base + 1000}, // 永不过期的陪衬
		}
		dropped := event.Drop(items, 1, 30, base+c.margin+sc)
		return len(dropped) == 1 && dropped[0] == 0 // 边界项是否被丢
	case "gate.timeout":
		m, _ := gate.New(model.Gate{Name: "g", Timeout: 30})
		m.Tick(base + sp)
		return m.Tick(base+c.margin+sc) == gate.Expired
	case "quota.pick":
		// 两个节点各产一个健康快照，应选时刻最新者（Size 标记身份）。
		pts := []quota.Snapshot{
			{At: base + sp, Healthy: true, Size: 1},
			{At: base + c.margin + sc, Healthy: true, Size: 2},
		}
		p, _ := quota.Pick(pts)
		return p.Size == 2
	}
	panic("未覆盖的判定点: " + c.point)
}

// countFlips 统计 omitted 中的判定点仍用本地时间时的误判次数。
func countFlips(t *testing.T, omitted map[string]bool) (flips, total int) {
	t.Helper()
	for _, c := range workload(t) {
		total++
		want := judge(c, false)
		got := judge(c, omitted[c.point])
		if got != want {
			flips++
		}
	}
	return flips, total
}

func omitAll() map[string]bool {
	m := map[string]bool{}
	for _, pt := range clock.Points {
		m[pt.ID] = true
	}
	return m
}

// 统一时间源下，跨节点判定必须零误判；并抽查若干判定的具体取值。
func TestUnifiedSourceNoMisjudgment(t *testing.T) {
	flips, _ := countFlips(t, nil)
	if flips != 0 {
		t.Fatalf("统一时间源下不应有误判，得 %d", flips)
	}
	cases := []struct {
		c    check
		want any
	}{
		{check{point: "gate.timeout", margin: 30}, true},  // 到界即过期
		{check{point: "gate.timeout", margin: 29}, false}, // 差一秒未过期
		{check{point: "event.dedup", margin: 29}, true},   // 窗口内重复
		{check{point: "event.dedup", margin: 30}, false},  // 窗口外不重复
		{check{point: "schedule.missed", margin: 30}, 3},  // 30/10
		{check{point: "schedule.missed", margin: 29}, 2},  // 29/10
		{check{point: "quota.pick", margin: 0}, false},    // 同时刻先注册者胜
		{check{point: "quota.pick", margin: 1}, true},     // 后者更新
	}
	for _, tc := range cases {
		if got := judge(tc.c, false); got != tc.want {
			t.Fatalf("统一判定 %s margin=%d 应为 %v，得 %v", tc.c.point, tc.c.margin, tc.want, got)
		}
	}
}

// 全部判定点用本地时间时，误判占比应为一成四（42/300）。
func TestLocalClockMisjudgmentRate(t *testing.T) {
	flips, total := countFlips(t, omitAll())
	if total != 300 {
		t.Fatalf("用例总数应为 300，得 %d", total)
	}
	if flips != 42 {
		t.Fatalf("本地时间误判应为 42，得 %d", flips)
	}
	if got := flips * 100 / total; got != 14 {
		t.Fatalf("误判占比应为 14%%，得 %d%%", got)
	}
}

// 核对判定点遗漏时的误判次数：集合中每遗漏一个判定点，
// 该点的边界用例全部失去保护，恰好产生 7 次误判。
func TestOmittedPointMisjudgments(t *testing.T) {
	sum := 0
	for _, pt := range clock.Points {
		flips, _ := countFlips(t, map[string]bool{pt.ID: true})
		if flips != 7 {
			t.Fatalf("遗漏判定点 %s 应误判 7 次，得 %d", pt.ID, flips)
		}
		sum += flips
	}
	// 各判定点用例互不重叠，遗漏误判数之和应等于全部用本地时间的误判总数。
	all, _ := countFlips(t, omitAll())
	if sum != all {
		t.Fatalf("遗漏误判之和 %d 应等于全本地误判 %d", sum, all)
	}
}
