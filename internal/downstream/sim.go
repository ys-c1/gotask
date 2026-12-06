// Package downstream 用离散事件仿真对比“并发度是否与下游配额联动”两版。
//
// 模型按整数时刻（tick）推进，每个 tick 的处理顺序固定：
//  1. 到达 arrive 个新任务，全部入队（队列只放还没拿到并发槽的任务）；
//  2. 在途任务里占用时间到期的先完成、离开系统，并释放下游配额槽；
//  3. 限流器按“有效并发度”把队首任务放进在途，直到在途数到顶或队列空；
//  4. 在途中尚未被下游接受的任务申请配额，每个 tick 只放行 Quota 个：
//     拿到配额的标记为已接受并占槽；拿不到的当场被限流打回、计一次
//     Rejected，但它仍占着并发槽、留在在途里下一 tick 重试（不回队首，
//     因此不会和新到达任务抢位，也不会让在途数被低估）。
//
// 第 4 步是关键：下游每个 tick 只放行 Quota 个请求，超出的在途请求立刻
// 吃限流。联动版把在途数卡在 Quota 以内，所以永远不会在第 4 步被打回；
// 不联动版在途数可达 worker 数（100），远超配额（20），打回由此产生。
package downstream

import "gotask/internal/flow"

// Metrics 是一版仿真跑完后的逐项统计。
type Metrics struct {
	Workers     int     // 配置的 worker 数（名义并发度）
	Quota       int     // 下游每 tick 配额
	Concurrency int     // 实际有效并发度（联动版=min(worker,配额)）
	Arrivals    int     // 总到达任务数
	Accepted    int     // 被下游接受（成功）的请求数
	Rejected    int     // 被限流打回的次数（同一任务可被反复打回，每次都计）
	Attempts    int     // 打向下游的总次数 = 成功 + 打回
	Completed   int     // 完成并离开系统的任务数（去重）
	MaxQueue    int     // 观测到的最大排队长度
	MaxInflight int     // 观测到的最大在途数
}

// RejectRatio 是打回占比：打回次数 / 打向下游的总次数。
func (m Metrics) RejectRatio() float64 {
	if m.Attempts == 0 {
		return 0
	}
	return float64(m.Rejected) / float64(m.Attempts)
}

// Throughput 是每 tick 平均成功吞吐。
func (m Metrics) Throughput(ticks int) float64 {
	if ticks <= 0 {
		return 0
	}
	return float64(m.Accepted) / float64(ticks)
}

// Config 是一次仿真的输入。
type Config struct {
	Workers int  // worker 数（名义并发度上限）
	Quota   int  // 下游每 tick 放行配额
	Arrival int  // 每 tick 恒定到达数
	Ticks   int  // 仿真时长
	Service int  // 每个任务占用下游的 tick 数
	Link    bool // true=并发度与配额联动；false=并发度只看 worker 数
}

// inFlight 记录一个在途任务：是否已被下游接受、占槽还剩几 tick。
type inFlight struct {
	remaining int
	accepted  bool
}

// Run 跑一次离散事件仿真并返回逐项统计。
func Run(c Config) Metrics {
	// 有效并发度：联动版取 min(worker, 配额)，不联动版只取 worker。
	concurrency := c.Workers
	if c.Link {
		if eff, err := flow.Effective(c.Workers, c.Quota); err == nil {
			concurrency = eff
		}
	}

	m := Metrics{
		Workers:     c.Workers,
		Quota:       c.Quota,
		Concurrency: concurrency,
	}

	queue := 0
	var inflight []inFlight
	// acceptedSlots 是当前已被下游接受、仍占用配额槽的在途数。
	acceptedSlots := 0

	for tick := 0; tick < c.Ticks; tick++ {
		// 1. 到达。
		queue += c.Arrival
		m.Arrivals += c.Arrival

		// 2. 完成到期任务，释放配额槽。
		still := inflight[:0]
		for _, f := range inflight {
			f.remaining--
			if f.remaining <= 0 {
				if f.accepted {
					acceptedSlots--
				}
				m.Completed++
				continue
			}
			still = append(still, f)
		}
		inflight = still

		// 3. 限流器按有效并发度放队首任务进在途。
		for len(inflight) < concurrency && queue > 0 {
			inflight = append(inflight, inFlight{remaining: c.Service, accepted: false})
			queue--
		}

		// 4. 在途里未接受的任务申请下游配额，每 tick 只放 Quota 个。
		free := c.Quota - acceptedSlots
		for i := range inflight {
			if inflight[i].accepted {
				continue
			}
			m.Attempts++
			if free > 0 {
				inflight[i].accepted = true
				acceptedSlots++
				free--
				m.Accepted++
			} else {
				// 被限流打回：留在在途、仍占并发槽，下一 tick 重试。
				m.Rejected++
			}
		}

		if queue > m.MaxQueue {
			m.MaxQueue = queue
		}
		if len(inflight) > m.MaxInflight {
			m.MaxInflight = len(inflight)
		}
	}

	return m
}

// Compare 用同一条到达流跑联动与不联动两版，返回两份逐项统计。
func Compare(c Config) (linked, unlinked Metrics) {
	c.Link = true
	linked = Run(c)
	c.Link = false
	unlinked = Run(c)
	return linked, unlinked
}
