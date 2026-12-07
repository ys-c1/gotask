// retrysim 是重试抖动的离散事件仿真器。
//
// 模型：有界 FIFO 队列 + 固定 worker 池 + 单一下游依赖。
// 下游在 DownAt 瞬间抖动：所有在途与排队任务在同一刻失败，按“退避+抖动”
// 重新入队，复现线上“队列里的任务同时重试、瞬时塞满队列”的场景。
// 故障窗口内新启动的尝试同样失败；UpAt 后恢复。
//
// 抖动锚点对照：
//   - none      无抖动，退避点完全确定
//   - create    创建时间抖动（反例）：任务创建时抽一次随机数，每轮重试复用
//   - enqueue   入队时间 equal jitter，固定 α：delay ∈ [d(1-α), d(1+α)]，均值 d
//   - full      入队时间 full jitter：delay ∈ [0, 2αd]，α=1 即标准 [0,d]
//   - adaptive  入队时间 equal jitter，α 按队列填充率在 [AlphaLo, AlphaHi] 自适应
package main

import (
	"container/heap"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"

	"gotask/internal/retry"
)

type jitterMode string

const (
	modeNone     jitterMode = "none"
	modeCreate   jitterMode = "create"
	modeEnqueue  jitterMode = "enqueue"
	modeFull     jitterMode = "full"
	modeAdaptive jitterMode = "adaptive"
)

// Config 是一次仿真的全部参数，时间单位毫秒。
type Config struct {
	Name     string
	Mode     jitterMode
	Capacity int     // 队列容量，峰值按它归一化
	Workers  int     // 并发 worker 数
	BaseMS   int     // 退避基数
	CapMS    int     // 退避上限
	MaxTry   int     // 最大尝试次数
	Alpha    float64 // 固定抖动占比 d
	AlphaLo  float64 // 自适应下端（短队列收紧）
	AlphaHi  float64 // 自适应上端（长队列放宽）
	SvcMS    int     // 健康时服务时长
	FailMS   int     // 故障时一次失败尝试占用的时长

	ArrivalRate float64  // 背景泊松到达率，任务/毫秒
	BurstAt     []int    // 脉冲到达时刻
	BurstN      []int    // 每个脉冲的任务数
	DownWindows [][2]int // 多个故障窗口 [start,end)；为空时用 DownAt/UpAt 单窗口

	DownAt int // 下游故障开始（单窗口）
	UpAt   int // 下游恢复（单窗口）

	EndMS int // 仿真结束时刻
	BinMS int // 峰值统计的时间桶宽度
	Seed  int64
}

// Result 是一次仿真的可对照指标。
type Result struct {
	Config
	PeakBinArrivals  int
	PeakRetry        int
	PeakRetryNorm    float64 // 重试单桶峰值 / 队列容量（归一化瞬时峰值占比）
	PeakNorm         float64
	PeakInFlight     int
	PeakInflightNorm float64
	MaxDepth         int
	MaxDepthNorm     float64
	Drops            int // 新任务在队列满时被拒绝
	BudgetOut        int // 重试预算耗尽
	Requeues         int // 重试遇满队列的背压重排
	Tries            int
	RecoveryMS       int
	TailMS           int
}

type task struct {
	id       int
	arriveAt int
	tries    int
	createU  float64 // 创建时间抖动反例：由“创建时刻”派生，同刻创建的整批相同
	affected bool
	isRetry  bool
	gen      int // 尝试代次：事件只在与当前代次匹配时有效，故障同步失败会作废旧事件
}

type evtKind int

const (
	evBg     evtKind = iota // 背景泊松节拍
	evArrive                // 脉冲新任务 或 重试请求到达入口
	evDone                  // 服务成功
	evFail                  // 服务失败
	evDown
	evUp
)

type event struct {
	at   int
	kind evtKind
	t    *task
	gen  int // 发出事件时的任务代次
	seq  int
}

type evtHeap []event

func (h evtHeap) Len() int { return len(h) }
func (h evtHeap) Less(i, j int) bool {
	if h[i].at != h[j].at {
		return h[i].at < h[j].at
	}
	return h[i].seq < h[j].seq
}
func (h evtHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *evtHeap) Push(x any)   { *h = append(*h, x.(event)) }
func (h *evtHeap) Pop() any     { old := *h; n := len(old); x := old[n-1]; *h = old[:n-1]; return x }

type sim struct {
	cfg         Config
	rngArr      *rand.Rand
	rngJit      *rand.Rand
	events      *evtHeap
	seq         int
	queue       []*task
	busy        map[int]*task
	binHits     []int
	binRetry    []int
	binLoad     []int
	depthMax    int
	drops       int
	budgetOut   int
	requeues    int
	tries       int
	nextID      int
	recovAt     int
	lastTouched int
	upSeen      bool
}

func newSim(cfg Config) *sim {
	nb := cfg.EndMS/cfg.BinMS + 2
	return &sim{
		cfg:      cfg,
		rngArr:   rand.New(rand.NewSource(cfg.Seed)),
		rngJit:   rand.New(rand.NewSource(cfg.Seed + 9973)),
		events:   &evtHeap{},
		busy:     map[int]*task{},
		binHits:  make([]int, nb),
		binRetry: make([]int, nb),
		binLoad:  make([]int, nb),
		recovAt:  -1,
	}
}

func (s *sim) push(at int, kind evtKind, t *task) {
	g := 0
	if t != nil {
		g = t.gen
	}
	heap.Push(s.events, event{at: at, kind: kind, t: t, gen: g, seq: s.seq})
	s.seq++
}

// stale 判断事件携带的代次是否已被故障同步失败作废。
func stale(e event) bool {
	return e.t != nil && e.gen != e.t.gen
}

func (s *sim) binOf(at int) int {
	b := at / s.cfg.BinMS
	if b >= len(s.binHits) {
		extra := b - len(s.binHits) + 4
		s.binHits = append(s.binHits, make([]int, extra)...)
		s.binRetry = append(s.binRetry, make([]int, extra)...)
		s.binLoad = append(s.binLoad, make([]int, extra)...)
	}
	return b
}

func (s *sim) scheduleBg(now int) {
	gap := int(s.rngArr.ExpFloat64()/s.cfg.ArrivalRate + 0.5)
	if gap < 1 {
		gap = 1
	}
	s.push(now+gap, evBg, nil)
}

// enqueue 是请求进入系统的唯一入口。新任务满队列即拒绝；
// 重试满队列不丢、不耗预算，带抖动重排（背压）。
func (s *sim) enqueue(now int, t *task) {
	b := s.binOf(now)
	s.binHits[b]++
	if t.isRetry {
		s.binRetry[b]++
	}
	if len(s.queue) >= s.cfg.Capacity {
		if !t.isRetry {
			s.drops++
			return
		}
		s.requeues++
		d := equalJitter(s.cfg.BaseMS, 0.5, s.rngJit.Float64(), s.cfg.CapMS)
		s.push(now+d, evArrive, t)
		return
	}
	s.queue = append(s.queue, t)
}

// backoff 在重新入队时刻计算，读取当前队列快照作为抖动锚点。
func (s *sim) backoff(t *task) int {
	c := s.cfg
	d := c.BaseMS
	for i := 0; i < t.tries-1; i++ {
		d *= 2
	}
	if c.CapMS > 0 && d > c.CapMS {
		d = c.CapMS
	}
	switch c.Mode {
	case modeNone:
		return d
	case modeCreate:
		// 反例：抖动由任务创建时刻派生（同刻创建的整批 createU 相同），
		// 且每轮重试复用 → 同一批任务在每一轮退避都保持同一相位，仍然撞点。
		return equalJitter(d, c.Alpha, t.createU, c.CapMS)
	case modeEnqueue:
		return equalJitter(d, c.Alpha, s.rngJit.Float64(), c.CapMS)
	case modeFull:
		return fullJitter(d, c.Alpha, s.rngJit.Float64(), c.CapMS)
	case modeAdaptive:
		alpha := retry.Plan{AlphaMin: c.AlphaLo, AlphaMax: c.AlphaHi}.
			AdaptiveAlpha(len(s.queue), c.Capacity)
		return equalJitter(d, alpha, s.rngJit.Float64(), c.CapMS)
	}
	return d
}

func equalJitter(d int, alpha, u float64, capMS int) int {
	v := float64(d) * (1 + alpha*(2*u-1))
	if v < 0 {
		v = 0
	}
	if capMS > 0 && v > float64(capMS) {
		v = float64(capMS)
	}
	return int(v + 0.5)
}

func fullJitter(d int, alpha, u float64, capMS int) int {
	v := 2 * alpha * float64(d) * u
	if capMS > 0 && v > float64(capMS) {
		v = float64(capMS)
	}
	return int(v + 0.5)
}

// createJitter 模拟“抖动按任务创建时间打散”的反例实现：
// 随机数确定性地由创建时刻派生。同一时刻（同一批）创建的任务得到完全相同的 u，
// 于是每轮重试都叠加相同偏移，整批在每个退避点仍然撞在一起；
// 只有创建时刻不同的批次之间才会散开。
func createJitter(_ *rand.Rand, createdAt int) float64 {
	return float64((createdAt*1103515245+12345)&0x7fffffff) / float64(0x7fffffff)
}

// fail 结算一次失败：释放 worker，预算判定后退避重排。
func (s *sim) fail(now int, t *task) {
	delete(s.busy, t.id)
	t.gen++ // 作废该任务在途尝试的残留事件
	if t.tries >= s.cfg.MaxTry {
		s.budgetOut++
		return
	}
	t.isRetry = true
	s.push(now+s.backoff(t), evArrive, t)
}

// down 判断时刻 now 是否处于任一故障窗口内。
func (s *sim) down(now int) bool {
	c := s.cfg
	windows := c.DownWindows
	if len(windows) == 0 {
		windows = [][2]int{{c.DownAt, c.UpAt}}
	}
	for _, w := range windows {
		if now >= w[0] && now < w[1] {
			return true
		}
	}
	return false
}

// pump 用空闲 worker 消耗队列。
func (s *sim) pump(now int) {
	for len(s.busy) < s.cfg.Workers && len(s.queue) > 0 {
		t := s.queue[0]
		s.queue = s.queue[1:]
		s.busy[t.id] = t
		s.tries++
		t.tries++
		if s.down(now) {
			t.affected = true
			s.push(now+s.cfg.FailMS, evFail, t)
		} else {
			s.push(now+s.cfg.SvcMS, evDone, t)
		}
	}
	load := len(s.queue) + len(s.busy)
	b := s.binOf(now)
	if load > s.binLoad[b] {
		s.binLoad[b] = load
	}
	if len(s.queue) > s.depthMax {
		s.depthMax = len(s.queue)
	}
}

func (s *sim) Run() Result {
	c := s.cfg
	if c.ArrivalRate > 0 {
		s.scheduleBg(0)
	}
	for i, at := range c.BurstAt {
		for k := 0; k < c.BurstN[i]; k++ {
			s.push(at, evArrive, nil)
		}
	}
	windows := c.DownWindows
	if len(windows) == 0 {
		windows = [][2]int{{c.DownAt, c.UpAt}}
	}
	for _, w := range windows {
		s.push(w[0], evDown, nil)
		s.push(w[1], evUp, nil)
	}

	const maxEvents = 2_000_000
	processed := 0
	for s.events.Len() > 0 {
		e := heap.Pop(s.events).(event)
		now := e.at
		if now > c.EndMS {
			break
		}
		if processed++; processed > maxEvents {
			panic(fmt.Sprintf("事件数超过安全阀 %d", maxEvents))
		}
		if e.kind == evDone || e.kind == evFail {
			if stale(e) {
				continue // 故障同步失败已结算，丢弃旧尝试的残留事件
			}
		}
		switch e.kind {
		case evBg:
			s.scheduleBg(now)
			// 背景任务创建时刻各不相同，createU 按各自创建时刻派生。
			t := &task{id: s.nextID, arriveAt: now, createU: createJitter(s.rngJit, now)}
			s.nextID++
			s.enqueue(now, t)
		case evArrive:
			t := e.t
			if t == nil { // 脉冲新任务：同一脉冲内创建时刻相同 → createU 相同
				t = &task{id: s.nextID, arriveAt: now, createU: createJitter(s.rngJit, now)}
				s.nextID++
			}
			s.enqueue(now, t)
		case evFail:
			s.fail(now, e.t)
		case evDone:
			t := e.t
			delete(s.busy, t.id)
			if t.affected {
				s.lastTouched = now
			}
		case evDown:
			// 同步失败：所有在途任务此刻结算（它们的 evDone 作废，统一改走失败），
			// 所有排队任务补记一次尝试后失败。整批在同一刻进入同一轮退避。
			ids := make([]int, 0, len(s.busy))
			for id := range s.busy {
				ids = append(ids, id)
			}
			sort.Ints(ids)
			for _, id := range ids {
				t := s.busy[id]
				t.affected = true
				s.fail(now, t)
			}
			queued := s.queue
			s.queue = nil
			for _, t := range queued {
				t.affected = true
				t.gen++
				s.tries++
				t.tries++
				if t.tries >= c.MaxTry {
					s.budgetOut++
					continue
				}
				t.isRetry = true
				s.push(now+s.backoff(t), evArrive, t)
			}
		case evUp:
			s.upSeen = true
		}
		s.pump(now)

		// 恢复时长：最后一个故障窗口结束后，负载回落到 10% 容量。
		lastUp := c.UpAt
		if len(c.DownWindows) > 0 {
			lastUp = c.DownWindows[len(c.DownWindows)-1][1]
		}
		if s.upSeen && s.recovAt < 0 && now >= lastUp &&
			len(s.queue)+len(s.busy) <= c.Capacity/10 {
			s.recovAt = now
		}
	}

	r := Result{Config: c, Drops: s.drops, BudgetOut: s.budgetOut, Requeues: s.requeues,
		Tries: s.tries, MaxDepth: s.depthMax}
	for b, h := range s.binHits {
		if h > r.PeakBinArrivals {
			r.PeakBinArrivals = h
		}
		if x := s.binRetry[b]; x > r.PeakRetry {
			r.PeakRetry = x
		}
		if l := s.binLoad[b]; l > r.PeakInFlight {
			r.PeakInFlight = l
		}
	}
	r.PeakNorm = float64(r.PeakBinArrivals) / float64(c.Capacity)
	r.PeakRetryNorm = float64(r.PeakRetry) / float64(c.Capacity)
	r.PeakInflightNorm = float64(r.PeakInFlight) / float64(c.Capacity)
	r.MaxDepthNorm = float64(r.MaxDepth) / float64(c.Capacity)
	if s.recovAt < 0 {
		lastUp := c.UpAt
		if len(c.DownWindows) > 0 {
			lastUp = c.DownWindows[len(c.DownWindows)-1][1]
		}
		r.RecoveryMS = c.EndMS - lastUp
	} else {
		lastUp := c.UpAt
		if len(c.DownWindows) > 0 {
			lastUp = c.DownWindows[len(c.DownWindows)-1][1]
		}
		r.RecoveryMS = s.recovAt - lastUp
	}
	r.TailMS = s.lastTouched - c.UpAt
	if len(c.DownWindows) > 0 {
		r.TailMS = s.lastTouched - c.DownWindows[len(c.DownWindows)-1][1]
	}
	if r.TailMS < 0 {
		r.TailMS = 0
	}
	return r
}

// ---- 实验编排与 CLI ----

func baseConfig(name string, mode jitterMode, seed int64) Config {
	return Config{
		Name:        name,
		Mode:        mode,
		Capacity:    200,
		Workers:     40,
		BaseMS:      100,
		CapMS:       6400,
		MaxTry:      12,
		Alpha:       1.0,
		AlphaLo:     0.25,
		AlphaHi:     1.0,
		SvcMS:       25,
		FailMS:      25,
		ArrivalRate: 0.03,
		BurstAt:     []int{1460, 1480, 1500},
		BurstN:      []int{60, 60, 60},
		DownAt:      1500,
		UpAt:        2300,
		EndMS:       12000,
		BinMS:       20,
		Seed:        seed,
	}
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "one":
		runOne(os.Args[2:])
	case "sweep":
		runSweep(os.Args[2:])
	case "timeseries":
		runTimeseries(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "用法: retrysim <one|sweep|timeseries> [flags]")
	os.Exit(2)
}

func runOne(args []string) {
	fs := flag.NewFlagSet("one", flag.ExitOnError)
	mode := fs.String("mode", "enqueue", "none|create|enqueue|full|adaptive")
	capacity := fs.Int("cap", 200, "队列容量")
	alpha := fs.Float64("alpha", 1.0, "固定抖动占比")
	seed := fs.Int64("seed", 1, "随机种子")
	_ = fs.Parse(args)
	cfg := baseConfig(fmt.Sprintf("one-%s", *mode), jitterMode(*mode), *seed)
	cfg.Capacity = *capacity
	cfg.Alpha = *alpha
	r := newSim(cfg).Run()
	fmt.Printf("模式=%-8s 容量=%d α=%.2f\n", r.Mode, r.Capacity, *alpha)
	fmt.Printf("  重试单桶峰值=%d  归一化重试峰值占比=%.3f  (含初始脉冲总峰值=%d, %.3f)\n",
		r.PeakRetry, r.PeakRetryNorm, r.PeakBinArrivals, r.PeakNorm)
	fmt.Printf("  峰值负载=%d 归一化=%.3f  最大排队深度=%d (%.1f%%容量)\n",
		r.PeakInFlight, r.PeakInflightNorm, r.MaxDepth, 100*r.MaxDepthNorm)
	fmt.Printf("  拒绝新任务=%d  预算耗尽=%d  背压重排=%d  总尝试=%d  恢复=%dms  尾延=%dms\n",
		r.Drops, r.BudgetOut, r.Requeues, r.Tries, r.RecoveryMS, r.TailMS)
}

func runSweep(args []string) {
	fs := flag.NewFlagSet("sweep", flag.ExitOnError)
	seeds := fs.Int("seeds", 30, "每组配置的随机种子数")
	out := fs.String("out", "", "CSV 输出路径（空则 stdout）")
	_ = fs.Parse(args)

	var rows []Result
	for _, cap := range []int{100, 200, 400} {
		for _, mode := range []jitterMode{modeNone, modeCreate, modeEnqueue, modeFull, modeAdaptive} {
			for seed := int64(1); seed <= int64(*seeds); seed++ {
				cfg := baseConfig(fmt.Sprintf("%s-cap%d", mode, cap), mode, seed)
				cfg.Capacity = cap
				rows = append(rows, newSim(cfg).Run())
			}
		}
		for _, alpha := range []float64{0, 0.1, 0.25, 0.5, 0.75, 1.0} {
			for _, mode := range []jitterMode{modeEnqueue, modeFull} {
				for seed := int64(1); seed <= int64(*seeds); seed++ {
					cfg := baseConfig(fmt.Sprintf("%s-alpha%.2f-cap%d", mode, alpha, cap), mode, seed)
					cfg.Capacity = cap
					cfg.Alpha = alpha
					rows = append(rows, newSim(cfg).Run())
				}
			}
		}
	}
	w := os.Stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			panic(err)
		}
		defer f.Close()
		w = f
	}
	writeCSV(w, rows)
}

func writeCSV(w *os.File, rows []Result) {
	fmt.Fprintln(w, strings.Join([]string{
		"name", "mode", "capacity", "alpha", "alpha_lo", "alpha_hi", "seed",
		"peak_bin_arrivals", "peak_norm", "peak_retry", "peak_retry_norm",
		"peak_inflight", "peak_inflight_norm",
		"max_depth", "max_depth_norm", "drops", "budget_out", "requeues",
		"tries", "recovery_ms", "tail_ms",
	}, ","))
	for _, r := range rows {
		fmt.Fprintf(w, "%s,%s,%d,%.3f,%.3f,%.3f,%d,%d,%.4f,%d,%.4f,%d,%.4f,%d,%.4f,%d,%d,%d,%d,%d,%d\n",
			r.Name, r.Mode, r.Capacity, r.Alpha, r.AlphaLo, r.AlphaHi, r.Seed,
			r.PeakBinArrivals, r.PeakNorm, r.PeakRetry, r.PeakRetryNorm,
			r.PeakInFlight, r.PeakInflightNorm,
			r.MaxDepth, r.MaxDepthNorm, r.Drops, r.BudgetOut, r.Requeues,
			r.Tries, r.RecoveryMS, r.TailMS)
	}
}

func runTimeseries(args []string) {
	fs := flag.NewFlagSet("timeseries", flag.ExitOnError)
	out := fs.String("out", "", "CSV 输出路径（空则 stdout）")
	seed := fs.Int64("seed", 7, "随机种子")
	bin := fs.Int("bin", 20, "时间桶宽度 ms")
	_ = fs.Parse(args)

	w := os.Stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			panic(err)
		}
		defer f.Close()
		w = f
	}
	fmt.Fprintln(w, "t_ms,mode,requests,retries,load")
	for _, mode := range []jitterMode{modeNone, modeCreate, modeEnqueue, modeFull, modeAdaptive} {
		cfg := baseConfig(string(mode), mode, *seed)
		cfg.BinMS = *bin
		s := newSim(cfg)
		s.Run()
		for b, hits := range s.binHits {
			t := b * cfg.BinMS
			if t > cfg.EndMS {
				break
			}
			fmt.Fprintf(w, "%d,%s,%d,%d,%d\n", t, mode, hits, s.binRetry[b], s.binLoad[b])
		}
	}
}
