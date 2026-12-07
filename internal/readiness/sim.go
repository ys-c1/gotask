// 两版调度对比：同一份轮次输入，分别跑「只看时间」与「数据信号 + 就绪检查」，
// 核对空读次数与等待延迟的差值。
package readiness

import (
	"fmt"
	"math/rand"
	"sort"
)

// Round 是一个调度轮次（一个业务批次）。
type Round struct {
	ID        string
	DueAt     int             // 名义到点时刻
	Arrival   map[string]int  // 每个上游的实际落库时刻；缺省表示永不落库
	Permanent map[string]bool // 永不落库的上游
}

// BuildConfig 是确定性场景构造参数。
type BuildConfig struct {
	Rounds          int     // 轮次数
	Every           int     // 调度周期（秒）
	LateFraction    float64 // 落地晚于到点的轮次占比（空读来源）
	MissingFraction float64 // 始终不落库的轮次占比
	TimeoutTicks    int     // 就绪等待超时（按轮询步长计）
	MaxLateTicks    int     // 最晚落地的滞后步数
	Seed            int64
	Sources         []string
}

// BuildRounds 按固定种子构造可复现场景，LateFraction 即时间版的期望空读占比。
func BuildRounds(c BuildConfig) ([]Round, int) {
	rng := rand.New(rand.NewSource(c.Seed))
	lateCount := int(float64(c.Rounds) * c.LateFraction)
	missCount := int(float64(c.Rounds) * c.MissingFraction)
	flags := make([]string, c.Rounds)
	for i := 0; i < lateCount; i++ {
		flags[i] = "late"
	}
	for i := lateCount; i < lateCount+missCount; i++ {
		flags[i] = "missing"
	}
	rng.Shuffle(c.Rounds, func(i, j int) { flags[i], flags[j] = flags[j], flags[i] })

	rounds := make([]Round, c.Rounds)
	late := 0
	for i := range rounds {
		r := Round{
			ID:        fmt.Sprintf("b%03d", i+1),
			DueAt:     (i + 1) * c.Every,
			Arrival:   map[string]int{},
			Permanent: map[string]bool{},
		}
		for _, s := range c.Sources {
			switch flags[i] {
			case "late":
				// 滞后 1..MaxLateTicks 个步长，保证严格晚于到点
				ticks := 1 + rng.Intn(c.MaxLateTicks)
				r.Arrival[s] = r.DueAt + ticks
			case "missing":
				r.Permanent[s] = true
			default:
				r.Arrival[s] = r.DueAt
			}
		}
		if flags[i] == "late" {
			late++
		}
		rounds[i] = r
	}
	return rounds, late
}

// RoundResult 是单个轮次的结果。
type RoundResult struct {
	ID       string
	Empty    bool // 是否空读
	TimedOut bool // 是否超时未就绪
	Wait     int  // 相对到点的额外等待（秒），只看时间版恒为 0
}

// VersionResult 是一版调度器的汇总。
type VersionResult struct {
	Tag      string
	Rounds   []RoundResult
	Empty    int
	TimedOut int
	Alerts   int
	WaitSum  int
	WaitMax  int
}

func (v VersionResult) EmptyRate() float64 {
	if len(v.Rounds) == 0 {
		return 0
	}
	return float64(v.Empty) / float64(len(v.Rounds))
}

// AvgWait 只在实际产生等待的轮次上求均值。
func (v VersionResult) AvgWait() float64 {
	waited := 0
	for _, r := range v.Rounds {
		if r.Wait > 0 {
			waited++
		}
	}
	if waited == 0 {
		return 0
	}
	return float64(v.WaitSum) / float64(waited)
}

// RunTimeOnly 跑只看时间版：到点即开跑，不等任何数据信号。
// 落库晚于到点（含永不落库）的轮次读到空表，直接算出零。
func RunTimeOnly(rounds []Round) VersionResult {
	out := VersionResult{Tag: "time-only"}
	for _, r := range rounds {
		empty := false
		for _, at := range r.Arrival {
			if at > r.DueAt {
				empty = true
			}
		}
		if len(r.Permanent) > 0 {
			empty = true
		}
		out.Rounds = append(out.Rounds, RoundResult{ID: r.ID, Empty: empty})
		if empty {
			out.Empty++
		}
	}
	return out
}

type memSink struct{ alerts []Alert }

func (m *memSink) Notify(a Alert) { m.alerts = append(m.alerts, a) }

// RunGated 跑信号 + 就绪检查版：到点只开门等待，数据信号到齐才放行；
// 信号按幂等接收，超时未到齐告警并跳过该轮，绝不空跑。
func RunGated(rounds []Round, sources []string, every, timeoutTicks int) VersionResult {
	out := VersionResult{Tag: "signal-gated"}
	sink := &memSink{}
	log := NewLog()
	step := 1 // 轮询步长 1 秒，arrival 均为整数秒，信号恰好在落库点被处理
	for _, r := range rounds {
		gate, _ := NewGate(r.ID, append([]string(nil), sources...), r.DueAt, timeoutTicks*step, sink)
		deadline := r.DueAt + timeoutTicks*step
		for now := r.DueAt; ; now += step {
			// 1. 投递本时刻到达的就绪信号；每个信号投两遍模拟重复投递，
			//    Log 按幂等键去重，只有首投推进闸门，重投被识别为 dup。
			for s, at := range r.Arrival {
				if at == now {
					id := r.ID + "/" + s
					sig := Signal{ID: id, Source: s, Batch: r.ID, IssuedAt: at}
					if dup, _ := log.Receive(sig); !dup {
						gate.MarkReady(s, now)
					}
					if dup, _ := log.Receive(sig); !dup { // 重投：必为 dup
						gate.MarkReady(s, now)
					}
				}
			}
			// 2. 超时检查：时钟只负责告警，不负责放行
			if gate.Tick(now) == Fired {
				out.Rounds = append(out.Rounds, RoundResult{ID: r.ID, TimedOut: true})
				out.TimedOut++
				break
			}
			// 3. 数据信号到齐才放行
			if gate.State() == Ready {
				d, _ := gate.Delay()
				out.Rounds = append(out.Rounds, RoundResult{ID: r.ID, Wait: d})
				if d > out.WaitMax {
					out.WaitMax = d
				}
				out.WaitSum += d
				break
			}
			if now >= deadline { // 兜底，正常由 Tick 触发 Fired
				out.Rounds = append(out.Rounds, RoundResult{ID: r.ID, TimedOut: true})
				out.TimedOut++
				break
			}
		}
	}
	out.Alerts = len(sink.alerts)
	return out
}

// Comparison 是两版的核对结果。
type Comparison struct {
	TimeOnly      VersionResult
	Gated         VersionResult
	EmptyAvoided  int     // 空读减少次数
	EmptyRateDiff float64 // 空读占比差值（时间版减就绪版）
	AvgWaitDelta  float64 // 就绪版在被拯救轮次上的平均额外等待
	MaxWait       int
}

// Compare 跑两版并核对空读次数与延迟的差值。
func Compare(rounds []Round, sources []string, every, timeoutTicks int) Comparison {
	to := RunTimeOnly(rounds)
	gd := RunGated(rounds, sources, every, timeoutTicks)
	return Comparison{
		TimeOnly:      to,
		Gated:         gd,
		EmptyAvoided:  to.Empty - gd.Empty,
		EmptyRateDiff: to.EmptyRate() - gd.EmptyRate(),
		AvgWaitDelta:  gd.AvgWait(),
		MaxWait:       gd.WaitMax,
	}
}

// String 输出核对表。
func (c Comparison) String() string {
	return fmt.Sprintf(
		"轮次=%d 时间版空读=%d(%.1f%%) 就绪版空读=%d 超时告警=%d\n"+
			"空读减少=%d 占比差=%.1f 个百分点 被拯救轮次平均额外等待=%.2fs 最大等待=%ds",
		len(c.TimeOnly.Rounds),
		c.TimeOnly.Empty, c.TimeOnly.EmptyRate()*100,
		c.Gated.Empty, c.Gated.Alerts,
		c.EmptyAvoided, c.EmptyRateDiff*100,
		c.AvgWaitDelta, c.MaxWait,
	)
}

// SortedSources 给报告用的稳定上游顺序。
func SortedSources(in map[string]bool) []string {
	out := make([]string, 0, len(in))
	for s := range in {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
