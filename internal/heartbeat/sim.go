package heartbeat

import (
	"fmt"
)

// EpisodeKind 标记情景的地面真相类型，计数时据此区分“误摘”与“真故障”。
type EpisodeKind string

const (
	// EpLong 健康长任务：含一个耗时 MaxStep 的最长单步，叠加轻微网络抖动。
	EpLong EpisodeKind = "long"
	// EpJitter 健康任务但经历网络损伤（丢包/延迟/连接短暂抖动）。
	EpJitter EpisodeKind = "jitter"
	// EpCrash 执行者进程崩溃：真死，心跳与连接先后停止。
	EpCrash EpisodeKind = "crash"
	// EpPartition 网络分区：进程仍在跑，但调度侧联系中断。
	EpPartition EpisodeKind = "partition"
)

// StepSpan 是执行者本地一段步骤的执行跨度 [Start, Start+Dur)（整数 tick）。
type StepSpan struct {
	Start int
	Dur   int
}

// Episode 是一个脚本化任务情景（地面真相）。同一批情景对每个 h、每种
// 策略原样重放，保证不同 h 的计数可比较。
type Episode struct {
	ID         int
	Kind       EpisodeKind
	TaskID     string
	Executor   string
	Steps      []StepSpan
	DeathAt    int // 进程崩溃时刻；大于 SimEnd 表示全程存活
	PartAt     int // 网络分区开始时刻；0 表示无分区
	ConnDownAt int // 连接分路上报断开的时刻；0 表示不断
	ConnUpAt   int // 连接分路恢复时刻；0 表示不恢复
}

// SimEnd 是仿真推进的逻辑时钟上限。
const SimEnd = 160

// CanonicalCorpus 构造 Canonical 核对语料：
//   - 20 个健康长任务：各含一个 Dur=Smax 的最长单步，起始相位遍历
//     0..29 的不同对齐，覆盖“心跳边界恰好落在最长步内/起点”的最坏相位；
//   - 12 个网络抖动任务：短步骤 + 确定性丢包/延迟剖面，其中 4 个连接
//     分路短暂断开再恢复；
//   - 8 个进程崩溃、8 个网络分区：用于核对延迟发现。
//
// 全部脚本固定、无随机数，任何机器运行结果一致。
func CanonicalCorpus() []Episode {
	eps := make([]Episode, 0, 48)
	id := 0
	nextID := func() int { id++; return id }

	// 20 个健康长任务。
	for i := 0; i < 20; i++ {
		eid := nextID()
		longStart := 1 + (i*3)%30 // 相位铺开，覆盖各 h 下的边界对齐
		eps = append(eps, Episode{
			ID:       eid,
			Kind:     EpLong,
			TaskID:   fmt.Sprintf("task-%02d", eid),
			Executor: fmt.Sprintf("exec-%02d", eid),
			Steps: []StepSpan{
				{Start: 0, Dur: 1 + i%3},
				{Start: longStart, Dur: DefaultMaxStep},
				{Start: longStart + DefaultMaxStep, Dur: 1 + i%2},
			},
			DeathAt: SimEnd + 1,
		})
	}

	// 12 个网络抖动任务。
	for i := 0; i < 12; i++ {
		eid := nextID()
		ep := Episode{
			ID:       eid,
			Kind:     EpJitter,
			TaskID:   fmt.Sprintf("task-%02d", eid),
			Executor: fmt.Sprintf("exec-%02d", eid),
			Steps: []StepSpan{
				{Start: 0, Dur: 2 + i%3},
				{Start: 6 + i%5, Dur: 2 + i%3},
				{Start: 14 + i%4, Dur: 1 + i%2},
			},
			DeathAt: SimEnd + 1,
		}
		if i < 4 { // 连接分路抖动：断 4 个 tick 后恢复
			ep.ConnDownAt = 40 + i*3
			ep.ConnUpAt = ep.ConnDownAt + 4
		}
		eps = append(eps, ep)
	}

	// 8 个进程崩溃。
	for i := 0; i < 8; i++ {
		eid := nextID()
		death := 12 + (i*7)%30
		eps = append(eps, Episode{
			ID:         eid,
			Kind:       EpCrash,
			TaskID:     fmt.Sprintf("task-%02d", eid),
			Executor:   fmt.Sprintf("exec-%02d", eid),
			Steps:      []StepSpan{{Start: 0, Dur: 3}},
			DeathAt:    death,
			ConnDownAt: death + 2, // 传输层保活稍后才发现连接断
		})
	}

	// 8 个网络分区。
	for i := 0; i < 8; i++ {
		eid := nextID()
		part := 10 + (i*11)%30
		eps = append(eps, Episode{
			ID:         eid,
			Kind:       EpPartition,
			TaskID:     fmt.Sprintf("task-%02d", eid),
			Executor:   fmt.Sprintf("exec-%02d", eid),
			Steps:      []StepSpan{{Start: 0, Dur: 3}, {Start: part, Dur: DefaultMaxStep}},
			DeathAt:    SimEnd + 1, // 进程没死，只是联系不上
			PartAt:     part,
			ConnDownAt: part + 1, // 连接分路很快报告断开
		})
	}
	return eps
}

// Totals 是一个 h、一种策略下整批语料的核对计数。
type Totals struct {
	FalseEvict       int `json:"falseEvict"`       // 误摘：long/jitter 健康任务被摘除
	LateDiscover     int `json:"lateDiscover"`     // 延迟发现：crash/partition 发现时延超过 SLA
	StaleReject      int `json:"staleReject"`      // 旧任务/旧纪元心跳被拒次数
	DuplicateRisk    int `json:"duplicateRisk"`    // 摘除后旧执行者仍在跑（换执行者症状落地次数）
	EvictedEpisodes  int `json:"evictedEpisodes"`  // 发生首次摘除的情景数
	BlockedDeadlines int `json:"blockedDeadlines"` // 心跳边界被步骤阻塞而推迟的次数
	Renewals         int `json:"renewals"`         // 宽限内心跳续期成功次数
	MaxDetectLatency int `json:"maxDetectLatency"` // 最大“末次心跳→摘除”时延
}

// Point 是扫描中一个 h 上两种策略的计数。
type Point struct {
	H       int    `json:"h"`
	Range   string `json:"rangeTag"` // low / inside / high / outside，便于图表标注
	Guarded Totals `json:"guarded"`
	Legacy  Totals `json:"legacy"`
}

type policyKind int

const (
	polGuarded policyKind = iota // 新策略：租约 2h + 一次续期宽限 h + fencing + 连接分路
	polLegacy                    // 旧策略（故障基线）：超时阈值=h、无宽限
)

// EpisodeResult 是单个情景的仿真结果。
type EpisodeResult struct {
	ID                    int
	Kind                  EpisodeKind
	Evicted               bool
	EvictAt               int
	LastBeatAt            int
	DetectLatency         int
	Reason                string
	FalseEvict            bool
	Late                  bool
	StaleBeats            int
	Renewals              int
	BlockedDeadlines      int
	OldActivityAfterEvict bool
}

func busyAt(ep Episode, t int) bool {
	for _, s := range ep.Steps {
		if t >= s.Start && t < s.Start+s.Dur {
			return true
		}
	}
	return false
}

// netDelay 确定性网络延迟剖面：1..3 tick，含按情景编号的相位项，
// 避免所有情景的到达相位在同一模数上对齐。
func netDelay(ep Episode, sendAt int) int { return 1 + (sendAt*5+ep.ID*7)%3 }

// netLost 按“心跳序号”（而非发送时刻）做确定性丢包剖面：抖动情景约 1/13，
// 其余约 1/29。按序号取模可避免发送节拍 h 与模数对齐时出现某个情景
// 所有心跳全丢的退化（那等价于永久断网，不属于网络抖动）。
func netLost(ep Episode, seq int) bool {
	if ep.Kind == EpJitter {
		return (seq*5+ep.ID*3)%13 == 0
	}
	return (seq*7+ep.ID*11)%29 == 0
}

// oldStillActive 判断摘除时刻旧执行者是否仍有未完成的步骤（任务还在跑）。
func oldStillActive(ep Episode, evictAt int) bool {
	for _, s := range ep.Steps {
		if s.Start+s.Dur > evictAt {
			return true
		}
	}
	return false
}

// runEpisode 用指定 h 与策略重放单个情景，返回核对结果。
func runEpisode(h int, pol policyKind, base Config, ep Episode, end int) EpisodeResult {
	cfg := base
	cfg.Interval = h
	if pol == polLegacy {
		// 旧策略：一个间隔不到心跳就摘，没有续期宽限。
		cfg.LeaseIntervals = 1
		cfg.GraceIntervals = 0
	}
	tr, err := NewTracker(cfg)
	if err != nil {
		panic(fmt.Sprintf("heartbeat sim: bad config h=%d: %v", h, err))
	}
	taskID := ep.TaskID
	if _, err := tr.Assign(taskID, ep.Executor, 0); err != nil {
		panic(err)
	}
	tr.ReportConn(ep.Executor, true, 0)

	arrivals := map[int][]Beat{}
	type stream struct {
		exec           string
		epoch          int64
		nextDue        int
		blockedPending bool
		seq            int // 已发送心跳序号（丢包剖面按序号取模）
	}
	old := &stream{exec: ep.Executor, epoch: 1, nextDue: h}

	// transmit 按地面真相与网络剖面把一次心跳排入到达队列；
	// 返回 false 表示该次发送被丢弃（进程死亡/分区/丢包）。
	transmit := func(s *stream, sendAt int) bool {
		seq := s.seq
		s.seq++
		if ep.Kind == EpCrash && sendAt >= ep.DeathAt {
			return false
		}
		if ep.PartAt > 0 && sendAt >= ep.PartAt {
			return false
		}
		if netLost(ep, seq) {
			return false
		}
		at := sendAt + netDelay(ep, sendAt)
		arrivals[at] = append(arrivals[at], Beat{
			TaskID: taskID, Executor: s.exec, Epoch: s.epoch, At: at,
		})
		return true
	}
	// 派发即有一次初始心跳（t=0 发出）。
	transmit(old, 0)

	res := EpisodeResult{ID: ep.ID, Kind: ep.Kind}
	handled := false

	for t := 0; t <= end; t++ {
		// 1) 到达的心跳先于本拍超时判定处理（续期优先于摘除）。
		for _, b := range arrivals[t] {
			_ = tr.Beat(b)
		}
		delete(arrivals, t)

		// 2) 连接分路脚本（只影响归因与事件，不参与摘除判定）。
		if ep.ConnDownAt > 0 && t == ep.ConnDownAt {
			tr.ReportConn(ep.Executor, false, t)
		}
		if ep.ConnUpAt > 0 && t == ep.ConnUpAt {
			tr.ReportConn(ep.Executor, true, t)
		}

		// 3) 旧执行者的固定间隔心跳推进；被步骤阻塞时推迟到步后补发。
		if t >= old.nextDue {
			if busyAt(ep, t) {
				if !old.blockedPending {
					res.BlockedDeadlines++
					old.blockedPending = true
				}
			} else {
				transmit(old, t)
				old.nextDue = t + h
				old.blockedPending = false
			}
		}

		// 4) 调度侧推进状态机；首个摘除事件即核对点，并立即换执行者
		//    （纪元 +1），此后旧执行者的迟到心跳全部进入 fencing 拒绝计数。
		for _, ev := range tr.Tick(t) {
			if ev.Type != EvEvict || handled {
				continue
			}
			handled = true
			l, _ := tr.Lease(taskID)
			res.Evicted = true
			res.EvictAt = t
			res.LastBeatAt = l.LastBeat
			res.DetectLatency = t - l.LastBeat
			res.Reason = ev.Reason

			switch ep.Kind {
			case EpLong, EpJitter:
				res.FalseEvict = true
				res.OldActivityAfterEvict = oldStillActive(ep, t)
			case EpCrash, EpPartition:
				if res.DetectLatency > base.DetectSLA {
					res.Late = true
				}
			}

			newExec := ep.Executor + "-2"
			if _, err := tr.Reassign(taskID, newExec, t); err != nil {
				panic(err)
			}
			tr.ReportConn(newExec, true, t)
		}
	}

	for _, ev := range tr.Events() {
		if ev.Type == EvStaleBeat {
			res.StaleBeats++
		}
	}
	res.Renewals = tr.Counts().Renewals
	return res
}

// aggregate 跑整批语料并汇总。
func aggregate(h int, pol policyKind, base Config, corpus []Episode, end int) Totals {
	var tot Totals
	maxLat := 0
	for _, ep := range corpus {
		r := runEpisode(h, pol, base, ep, end)
		tot.BlockedDeadlines += r.BlockedDeadlines
		tot.Renewals += r.Renewals
		tot.StaleReject += r.StaleBeats
		if r.Evicted {
			tot.EvictedEpisodes++
			if r.DetectLatency > maxLat {
				maxLat = r.DetectLatency
			}
		}
		if r.FalseEvict {
			tot.FalseEvict++
		}
		if r.Late {
			tot.LateDiscover++
		}
		if r.OldActivityAfterEvict {
			tot.DuplicateRisk++
		}
	}
	tot.MaxDetectLatency = maxLat
	return tot
}

// Sweep 对 h ∈ [hMin,hMax] 逐点重放两种策略，返回可直接画图/制表的数据。
func Sweep(hMin, hMax int, base Config, corpus []Episode) []Point {
	min, max, berr := base.Bounds()
	tag := func(h int) string {
		if berr != nil {
			return ""
		}
		switch {
		case h == min:
			return "low-end"
		case h == max:
			return "high-end"
		case h > min && h < max:
			return "inside"
		case h < min:
			return "below"
		default:
			return "above"
		}
	}
	pts := make([]Point, 0, hMax-hMin+1)
	for h := hMin; h <= hMax; h++ {
		pts = append(pts, Point{
			H:       h,
			Range:   tag(h),
			Guarded: aggregate(h, polGuarded, base, corpus, SimEnd),
			Legacy:  aggregate(h, polLegacy, base, corpus, SimEnd),
		})
	}
	return pts
}

// DefaultSweep 用 Canonical 配置与语料扫描 h=1..24（覆盖区间两端及外侧）。
func DefaultSweep() []Point {
	return Sweep(1, 24, DefaultConfig(), CanonicalCorpus())
}

// EndpointCheck 取可行区间下端 min、上端 max 以及紧邻外侧 min-1、max+1
// 四个点的核对结果，供报告与测试直接引用。
func EndpointCheck(base Config, corpus []Episode) (minH, maxH int, pts map[int]Point, err error) {
	minH, maxH, err = base.Bounds()
	if err != nil {
		return 0, 0, nil, err
	}
	all := Sweep(minH-1, maxH+1, base, corpus)
	pts = make(map[int]Point, len(all))
	for _, p := range all {
		pts[p.H] = p
	}
	return minH, maxH, pts, nil
}
