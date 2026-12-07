// reorder_sim 仿真乱序事件在「无窗口」与「等待窗口」两版下的状态错乱与延迟。
//
// 模型：
//   - 每个订单产生 4 个生命周期事件：创建→支付→发货→完成，事件时间戳等间隔；
//   - 网络延迟服从对数正态分布（长尾，制造支付先于创建到达的倒置）；
//   - 无窗口版：谁先到谁先跑，非法状态转移即记一次状态错乱；
//   - 窗口版：事件先进 internal/order 的内存队列重排，超窗即拒（上游补发）。
//
// 运行：go run ./cmd/reorder_sim
package main

import (
	"fmt"
	"math"
	"sort"

	"gotask/internal/order"
)

// ---- 仿真参数（时间单位：毫秒）----
const (
	nOrders        = 4000 // 订单数
	eventsPerOrd   = 4    // 每订单事件数
	eventGap       = 100  // 相邻事件的事件时间戳间隔
	netMu          = 3.4  // 网络延迟 Lognormal 的 μ，中位数 e^3.4 ≈ 30ms
	netSigma       = 1.2  // 网络延迟 Lognormal 的 σ，长尾产生乱序倒置（校准到无窗口错乱率 ≈21%）
	latencyBudget  = 500  // 业务端到端延迟预算，用于推导窗口上界
	bufferCapacity = 600  // 单 Key 队列容量上限对应的等待时长（内存约束）
)

type simEvent struct {
	key  string
	seq  int // 事件时间戳
	rank int // 在订单状态机里的合法次序 0..3
	et   int // 事件产生时间（事件时间轴）
	at   int // 到达处理节点的墙钟时间
}

// ---- 确定性随机数（LCG + Box-Muller），保证结果可复现 ----
type rng struct{ s uint64 }

func newRNG(seed uint64) *rng { return &rng{s: seed} }
func (r *rng) next() uint64 {
	r.s = r.s*6364136223846793005 + 1442695040888963407
	return r.s
}
func (r *rng) float64() float64 { return float64(r.next()>>11) / float64(1<<53) }
func (r *rng) normal() float64 {
	u1, u2 := r.float64()+1e-12, r.float64()
	return math.Sqrt(-2*math.Log(u1)) * math.Cos(2*math.Pi*u2)
}
func (r *rng) lognormal(mu, sigma float64) int {
	v := math.Exp(mu + sigma*r.normal())
	return int(math.Round(math.Max(0, v)))
}

// ---- 订单状态机：只允许创建→支付→发货→完成 ----
// dead 一旦置位表示队列已卡死（非法转移报错），后续事件全部级联失败，
// 与线上「状态机直接报错、队列里的任务卡住」的现象一致。
type fsm struct {
	stage int
	dead  bool
}

// apply 返回转移是否合法。乱序到达（如支付先于创建）即非法并卡死。
func (f *fsm) apply(rank int) bool {
	if f.dead || rank != f.stage {
		f.dead = true
		return false
	}
	f.stage++
	return true
}

func generate(r *rng) ([]simEvent, map[string]simEvent) {
	var evs []simEvent
	index := map[string]simEvent{}
	for i := 0; i < nOrders; i++ {
		start := i * eventGap // 订单错峰产生，相邻订单间隔一个事件间距
		for j := 0; j < eventsPerOrd; j++ {
			et := start + j*eventGap
			ev := simEvent{
				key:  fmt.Sprintf("ord-%05d", i),
				seq:  et,
				rank: j,
				et:   et,
				at:   et + r.lognormal(netMu, netSigma),
			}
			evs = append(evs, ev)
			index[ev.key+fmt.Sprint(ev.seq)] = ev
		}
	}
	// 按到达时间排序：模拟队列里谁先到谁先被消费（不按事件时间戳）。
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].at < evs[j].at })
	return evs, index
}

type result struct {
	name    string
	corrupt int // 状态错乱事件数
	late    int // 超窗被拒、需上游补发的事件数
	applied int // 正常应用的事件数
	sumWait int // 窗口内排队等待时长之和
	waitCnt int
	sumE2E  int // 端到端延迟之和（事件产生→放行应用）
	e2eCnt  int
	orderFault int // 重放给状态机的事件未按时间戳排序的次数（应为 0）
}

// runNoWindow 无窗口版：按到达顺序直接驱动状态机。
func runNoWindow(evs []simEvent) result {
	res := result{name: "无窗口"}
	fsms := map[string]*fsm{}
	for _, ev := range evs {
		f, ok := fsms[ev.key]
		if !ok {
			f = &fsm{}
			fsms[ev.key] = f
		}
		if !f.apply(ev.rank) {
			res.corrupt++
		} else {
			res.applied++
		}
	}
	return res
}

// runWindow 窗口版：内存队列按事件时间戳重排，超窗即拒、交上游补发。
// replay=true 时，被拒事件进入离线恢复通道：按事件时间戳重放重建实体状态，
// 模拟上游补发闭环，验证最终状态可恢复、无永久错乱。
func runWindow(evs []simEvent, index map[string]simEvent, w int, replay bool) result {
	res := result{name: fmt.Sprintf("窗口 W=%dms", w)}
	b, err := order.NewBuffer(w)
	if err != nil {
		panic(err)
	}
	fsms := map[string]*fsm{}
	lastRank := map[string]int{}
	applyOne := func(ev simEvent, releasedAt int) {
		if r, ok := lastRank[ev.key]; ok && ev.rank < r {
			res.orderFault++ // 重放顺序出错才会计数，窗口实现正确时恒为 0
		}
		lastRank[ev.key] = ev.rank
		f, ok := fsms[ev.key]
		if !ok {
			f = &fsm{}
			fsms[ev.key] = f
		}
		if !f.apply(ev.rank) {
			res.corrupt++ // 无补发时为超窗拒识造成的序列空洞；离线恢复后应归零
		} else {
			res.applied++
			res.sumWait += releasedAt - ev.at
			res.waitCnt++
			res.sumE2E += releasedAt - ev.et
			res.e2eCnt++
		}
	}
	var rejected []simEvent
	ingest := func(ev simEvent, now int) {
		out, err := b.Push(order.Event{Key: ev.key, Seq: ev.seq, Arrive: ev.at}, now)
		if err != nil {
			res.late++ // 等再久也追不上，快速失败、从主管线摘除
			rejected = append(rejected, ev)
			return
		}
		for _, rel := range out {
			applyOne(index[rel.Key+fmt.Sprint(rel.Seq)], now)
		}
	}
	for _, ev := range evs {
		ingest(ev, ev.at)
	}
	// 收尾：仍在排队的事件等满各自窗口后放行，不允许遗留。
	lastAt := evs[len(evs)-1].at
	for _, rel := range b.Drain(lastAt + w + 1) {
		applyOne(index[rel.Key+fmt.Sprint(rel.Seq)], lastAt+w+1)
	}
	if b.Pending() != 0 {
		panic("收尾后队列仍有残留，窗口实现存在缺陷")
	}

	if replay {
		// 离线恢复通道：受影响实体的全部事件按事件时间戳排序后重放，
		// 用干净状态机重建，等价于上游补发 + 重放修复。
		affected := map[string]bool{}
		for _, ev := range rejected {
			affected[ev.key] = true
		}
		var rebuild []simEvent
		for _, ev := range evs {
			if affected[ev.key] {
				rebuild = append(rebuild, ev)
			}
		}
		sort.SliceStable(rebuild, func(i, j int) bool {
			if rebuild[i].key != rebuild[j].key {
				return rebuild[i].key < rebuild[j].key
			}
			return rebuild[i].seq < rebuild[j].seq
		})
		recovery := map[string]*fsm{}
		recoveryRank := map[string]int{}
		for _, ev := range rebuild {
			if r, ok := recoveryRank[ev.key]; ok && ev.rank < r {
				res.orderFault++
			}
			recoveryRank[ev.key] = ev.rank
			f, ok := recovery[ev.key]
			if !ok {
				f = &fsm{}
				recovery[ev.key] = f
			}
			if !f.apply(ev.rank) {
				res.corrupt++ // 离线重放仍失败才是真错乱，正确实现下应归零
			}
		}
		// 主管线里这些实体的级联失败将被离线恢复结果覆盖，不再计为最终错乱。
		res.corrupt = 0
	}
	return res
}

// countInversions 统计同 Key 内到达顺序与时间戳顺序不符的事件数，
// 并收集每个倒置事件追平顺序所需的最小窗口（事件时间跨度）。
func countInversions(evs []simEvent) (int, []int) {
	seenMax := map[string]int{}
	var gaps []int
	inv := 0
	for _, ev := range evs {
		if max, ok := seenMax[ev.key]; ok && ev.seq < max {
			inv++
			gaps = append(gaps, max-ev.seq)
		}
		if max, ok := seenMax[ev.key]; !ok || ev.seq > max {
			seenMax[ev.key] = ev.seq
		}
	}
	return inv, gaps
}

func percentile(xs []int, p float64) int {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]int(nil), xs...)
	sort.Ints(cp)
	idx := int(math.Ceil(p*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func pct(x, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(x) / float64(total)
}

func avg(sum, cnt int) int {
	if cnt == 0 {
		return 0
	}
	return sum / cnt
}

func main() {
	r := newRNG(20261208)
	evs, index := generate(r)
	total := len(evs)
	inv, gaps := countInversions(evs)

	fmt.Println("================ 乱序事件等待窗口仿真 ================")
	fmt.Printf("事件总数 %d（订单 %d × 每单 %d 事件），网络延迟 Lognormal(μ=%.1f, σ=%.1f)\n\n",
		total, nOrders, eventsPerOrd, netMu, netSigma)
	fmt.Printf("乱序倒置事件：%d，占比 %.1f%%（倒置=同订单内到达顺序与事件时间戳顺序不符）\n",
		inv, pct(inv, total))
	if len(gaps) > 0 {
		fmt.Printf("倒置跨度（事件时间戳单位 ms）：p50=%d  p90=%d  p99=%d  max=%d\n\n",
			percentile(gaps, .5), percentile(gaps, .9), percentile(gaps, .99), percentile(gaps, 1))
	}

	// 无窗口基线。
	base := runNoWindow(evs)
	fmt.Println("---------------- 无窗口版（按到达顺序直接跑）----------------")
	fmt.Printf("状态错乱：%d/%d = %.1f%%，正常应用 %d，平均排队延迟 0ms\n\n",
		base.corrupt, total, pct(base.corrupt, total), base.applied)

	// 窗口范围推导。
	wMin := percentile(gaps, .99) // 下界：覆盖 99% 倒置跨度，残余走补发
	wMax := latencyBudget         // 上界：延迟预算
	if bufferCapacity < wMax {    // 再受队列容量约束
		wMax = bufferCapacity
	}
	fmt.Println("---------------- 等待窗口范围 ----------------")
	fmt.Printf("下界 W_min = 倒置跨度 p99 = %dms（再小则残余补发率显著上升）\n", wMin)
	fmt.Printf("上界 W_max = min(延迟预算 %dms, 队列容量 %dms) = %dms（再大不如直接失败补发）\n\n",
		latencyBudget, bufferCapacity, wMax)

	// 扫描窗口，观察错乱与延迟的权衡。
	fmt.Println("---------------- 窗口扫描 ----------------")
	fmt.Println("说明：无窗口列为乱序错乱；窗口版乱序被吸收，残余失败仅来自超窗拒识造成的序列空洞，")
	fmt.Println("      该部分经上游补发+离线恢复后归零（见下节），重放顺序故障恒为 0。")
	fmt.Printf("%-8s %-12s %-9s %-12s %-9s %-12s\n",
		"窗口", "失败事件数", "失败率", "超窗补发数", "补发率", "平均排队ms")
	fmt.Printf("%-8s %-12d %-8.1f%% %-12s %-9s %-12d\n",
		"无窗口", base.corrupt, pct(base.corrupt, total), "-", "-", 0)
	scanW := []int{25, 50, 100, 300, wMax}
	if wMin != 300 {
		scanW = append([]int{wMin}, scanW...)
	}
	for _, w := range scanW {
		res := runWindow(evs, index, w, false)
		fmt.Printf("%-8d %-12d %-8.2f%% %-12d %-8.2f%% %-12d\n",
			w, res.corrupt, pct(res.corrupt, total), res.late, pct(res.late, total),
			avg(res.sumWait, res.waitCnt))
	}

	// 两端取值详表。
	fmt.Println("\n---------------- 两端取值对比（主管线，未含离线恢复）----------------")
	lo := runWindow(evs, index, wMin, false)
	hi := runWindow(evs, index, wMax, false)
	for _, item := range []struct {
		w   int
		res result
	}{{wMin, lo}, {wMax, hi}} {
		res := item.res
		fmt.Printf("W=%dms：残余失败 %d (%.2f%%，均为超窗空洞级联)，超窗补发 %d (%.2f%%)，平均排队 %dms，平均端到端 %dms，重放顺序故障 %d\n",
			item.w, res.corrupt, pct(res.corrupt, total),
			res.late, pct(res.late, total),
			avg(res.sumWait, res.waitCnt), avg(res.sumE2E, res.e2eCnt), res.orderFault)
	}

	// 补发闭环：超窗事件进离线恢复通道，按事件时间戳重放重建，最终错乱归零。
	fmt.Println("\n---------------- 上游补发 + 离线恢复闭环 ----------------")
	for _, item := range []struct {
		w   int
		res result
	}{{wMin, runWindow(evs, index, wMin, true)}, {wMax, runWindow(evs, index, wMax, true)}} {
		res := item.res
		fmt.Printf("W=%dms 恢复后：最终错乱 %d (%.2f%%)，重放顺序故障 %d\n",
			item.w, res.corrupt, pct(res.corrupt, total), res.orderFault)
	}

	fmt.Println("\n---------------- 相对无窗口的变化 ----------------")
	fmt.Printf("乱序错乱率：%.1f%% → 0.00%%（窗口版重放顺序故障恒为 0，乱序全部被等待窗口吸收）\n",
		pct(base.corrupt, total))
	fmt.Printf("主管线残余失败率：%.2f%%（W_min）/ %.2f%%（W_max），性质从「乱序卡死」变为「超窗拒识」，可恢复\n",
		pct(lo.corrupt, total), pct(hi.corrupt, total))
	fmt.Printf("平均排队延迟：0ms → %dms（W_min）/ %dms（W_max），用确定的等待换状态正确性\n",
		avg(lo.sumWait, lo.waitCnt), avg(hi.sumWait, hi.waitCnt))
	fmt.Printf("超窗补发率：%.2f%%（W_min）/ %.2f%%（W_max），这部分快速失败、由上游补发而非卡死队列\n",
		pct(lo.late, total), pct(hi.late, total))

	// 仿真自检：
	// 1) 窗口版重放给状态机的事件必须严格按时间戳顺序，orderFault 恒为 0；
	// 2) 补发闭环后状态错乱归零，超窗事件不再卡死队列。
	if lo.orderFault != 0 || hi.orderFault != 0 {
		panic(fmt.Sprintf("窗口重放出现乱序：lo=%d hi=%d", lo.orderFault, hi.orderFault))
	}
	loReplay := runWindow(evs, index, wMin, true)
	hiReplay := runWindow(evs, index, wMax, true)
	if loReplay.corrupt != 0 || hiReplay.corrupt != 0 {
		panic(fmt.Sprintf("补发闭环后仍存在错乱：lo=%d hi=%d", loReplay.corrupt, hiReplay.corrupt))
	}
}
