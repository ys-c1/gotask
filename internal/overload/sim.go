package overload

import (
	"fmt"
	"sort"
)

// PolicyVersion 是裁决逻辑版本，写进每条记录便于回放时核对。
const PolicyVersion = "overload-v1"

// SourceBlockStat 是单个上游源的反压阻塞统计。
type SourceBlockStat struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Events         int    `json:"events"`          // 经历过反压持有的事件数
	Admitted       int    `json:"admitted"`        // 最终准入
	TimeoutDropped int    `json:"timeout_dropped"` // 阻塞超上沿被丢
	BlockSumTicks  int64  `json:"block_sum_ticks"`
	BlockMaxTicks  int    `json:"block_max_ticks"`
}

// Report 是一次策略运行的完整结果。
type Report struct {
	Mode          Mode                        `json:"mode"`
	Config        Config                      `json:"config"`
	ScenarioName  string                      `json:"scenario_name"`
	BacklogN      int                         `json:"backlog_n"`
	IncomingN     int                         `json:"incoming_n"`
	TicksRan      int                         `json:"ticks_ran"`
	Processed     int                         `json:"processed"`   // 被消费排空的事件数（含初始积压）
	QueuedEnd     int                         `json:"queued_end"`  // 仿真结束仍在队列
	AdmittedIn    int                         `json:"admitted_in"` // 窗口新到事件中最终入队的条数
	Drops         int                         `json:"drops"`
	MisDrops      int                         `json:"mis_drops"`       // 事后确认真高价值却被丢
	ValueHighDrop int                         `json:"value_high_drop"` // 控制器可见高价值被丢
	CorrectDrops  int                         `json:"correct_drops"`
	MisShare      float64                     `json:"mis_share"` // MisDrops / Drops
	DropByReason  map[DropReason]int          `json:"drop_by_reason"`
	BlockedEvents int                         `json:"blocked_events"` // 经历反压阻塞的事件数
	BlockSum      int64                       `json:"block_sum_ticks"`
	BlockMax      int                         `json:"block_max_ticks"`
	BlockAvg      float64                     `json:"block_avg_ticks"`
	SourceBlocks  map[string]*SourceBlockStat `json:"source_blocks"`
	Records       []*DropRecord               `json:"-"`
	Replay        *ReplayReport               `json:"replay,omitempty"`
}

type held struct {
	ev    Event
	since int // 进入反压持有的 tick（= 到达 tick；限速等待也计入）
	seq   int
}

type Simulator struct {
	sc   *Scenario
	cfg  Config
	mode Mode
	sink Sink

	heldSeq int // 反压持有项的全局顺序号（用于 FIFO）
	recSeq  int // 丢弃记录的连续序号
	recs    []*DropRecord

	q       []Event
	pending []*held

	rep *Report
	src map[string]*SourceBlockStat
}

// Run 用场景自带配置运行指定策略（sink 为 nil 时只保留内存记录）。
func Run(sc *Scenario, mode Mode, sink Sink) (*Report, error) {
	return RunWithConfig(sc, sc.Cfg, mode, sink)
}

// RunWithConfig 用给定配置运行；扫参时复用同一场景、更换阈值。
func RunWithConfig(sc *Scenario, cfg Config, mode Mode, sink Sink) (*Report, error) {
	if sc == nil || len(sc.Incoming) == 0 {
		return nil, ErrEmptyCorpus
	}
	cfg, err := cfg.Validate()
	if err != nil {
		return nil, err
	}
	s := &Simulator{
		sc:   sc,
		cfg:  cfg,
		mode: mode,
		sink: sink,
		src:  map[string]*SourceBlockStat{},
		rep: &Report{
			Mode:         mode,
			Config:       cfg,
			ScenarioName: sc.Name,
			BacklogN:     len(sc.Backlog),
			IncomingN:    len(sc.Incoming),
			DropByReason: map[DropReason]int{},
			SourceBlocks: map[string]*SourceBlockStat{},
		},
	}
	for _, src := range sc.Sources {
		s.src[src.Name] = &SourceBlockStat{Name: src.Name, Kind: src.Kind.String()}
		s.rep.SourceBlocks[src.Name] = s.src[src.Name]
	}
	// 初始积压就是触顶时队列里的 20000 条；每次运行复制，避免两版互相污染。
	s.q = append([]Event(nil), sc.Backlog...)

	byTick := map[int][]Event{}
	lastAt := 0
	for _, e := range sc.Incoming {
		byTick[e.EnqueueAt] = append(byTick[e.EnqueueAt], e)
		if e.EnqueueAt > lastAt {
			lastAt = e.EnqueueAt
		}
	}
	// 跑到所有到达、阈值超时与队列排空都结束。
	horizon := lastAt + cfg.HardTicks + cfg.Cap/cfg.Drain + 64
	for t := 0; t <= horizon; t++ {
		if err := s.tick(t, byTick[t]); err != nil {
			return nil, err
		}
	}
	s.rep.TicksRan = horizon + 1
	s.rep.QueuedEnd = len(s.q)

	s.rep.Records = s.recs
	s.rep.Replay = Replay(s.recs)
	s.rep.MisDrops = s.rep.Replay.MisDrop
	s.rep.CorrectDrops = s.rep.Replay.Correct
	if s.rep.Drops > 0 {
		s.rep.MisShare = float64(s.rep.MisDrops) / float64(s.rep.Drops)
	}
	if s.rep.BlockedEvents > 0 {
		s.rep.BlockAvg = float64(s.rep.BlockSum) / float64(s.rep.BlockedEvents)
	}
	return s.rep, nil
}

func (s *Simulator) tick(t int, arrivals []Event) error {
	// 1) 消费者每 tick 排空最老的 Drain 条（FIFO）；事故停滞窗口内不消费。
	drainN := s.cfg.Drain
	if t < s.cfg.StallTicks {
		drainN = 0
	}
	if drainN > 0 && len(s.q) > 0 {
		if drainN > len(s.q) {
			drainN = len(s.q)
		}
		s.rep.Processed += drainN
		s.q = s.q[drainN:]
	}

	if s.mode == ModeDropOnly {
		return s.tickBaseline(t, arrivals)
	}
	return s.tickBackpressure(t, arrivals)
}

// tickBaseline 是事故旧行为：有界 FIFO 队列，满了就把当前到达者尾丢，
// 全程不看价值、不做反压。
func (s *Simulator) tickBaseline(t int, arrivals []Event) error {
	for _, e := range arrivals {
		if len(s.q) < s.cfg.Cap {
			s.q = append(s.q, e)
			s.rep.AdmittedIn++
			continue
		}
		if err := s.record(e, ReasonLegacyTailDrop, t, 0, 0, len(s.q), ""); err != nil {
			return err
		}
	}
	return nil
}

// tickBackpressure 是新版控制面，顺序即优先级：
// 不可降速源立即裁决（有空位准入，满则价值感知淘汰）；
// 可降速源先进入反压持有，按阈值区间升档限速，阻塞超上沿才丢弃，
// 其余在每 tick 的发送预算与队列空位内逐步准入。
func (s *Simulator) tickBackpressure(t int, arrivals []Event) error {
	// 2) 到达事件按全局序号处理：不可降速的立刻裁决；可降速的在高压水位
	//    之上进入反压持有，水位之下直接准入（优先级第 1 条）。
	for _, e := range arrivals {
		if s.sc.SourceKind(e.Source) == ThrottleNone {
			if len(s.q) < s.cfg.Cap {
				s.q = append(s.q, e)
				s.rep.AdmittedIn++
				continue
			}
			if err := s.dropUnthrottleable(e, t); err != nil {
				return err
			}
			continue
		}
		if len(s.q) < s.cfg.SoftMark {
			s.q = append(s.q, e)
			s.rep.AdmittedIn++
			continue
		}
		s.heldSeq++
		s.pending = append(s.pending, &held{ev: e, since: t, seq: s.heldSeq})
	}

	// 3) 阈值上沿：阻塞达到 HardTicks 的持有事件，反压预算耗尽，回到丢弃。
	var timedOut []*held
	alive := s.pending[:0]
	for _, it := range s.pending {
		if t-it.since >= s.cfg.HardTicks {
			timedOut = append(timedOut, it)
		} else {
			alive = append(alive, it)
		}
	}
	s.pending = alive
	// 同一批超时者按价值感知序落记录（低价值先记），计数与顺序都确定。
	sort.SliceStable(timedOut, func(i, j int) bool {
		return victimLess(timedOut[i].ev, timedOut[j].ev, i, j, t)
	})
	for _, it := range timedOut {
		age := t - it.since
		g := s.cfg.GradeFor(age)
		st := s.src[it.ev.Source]
		if st != nil {
			st.Events++
			st.TimeoutDropped++
			st.BlockSumTicks += int64(age)
			if age > st.BlockMaxTicks {
				st.BlockMaxTicks = age
			}
		}
		s.rep.BlockedEvents++
		s.rep.BlockSum += int64(age)
		if age > s.rep.BlockMax {
			s.rep.BlockMax = age
		}
		if err := s.record(it.ev, ReasonBPTimeout, t, age, g, len(s.q), ""); err != nil {
			return err
		}
	}

	// 4) 分级发送：按各源最老持有事件的阻塞时长定档，每源每 tick 有
	//    GradeRates[g] 的注入预算；预算外的事件继续被反压挡住。
	oldest := map[string]int{}
	for _, it := range s.pending {
		if o, ok := oldest[it.ev.Source]; !ok || it.since < o {
			oldest[it.ev.Source] = it.since
		}
	}
	capBySrc := map[string]int{}
	for src, since := range oldest {
		age := t - since
		g := s.cfg.GradeFor(age)
		if g >= len(s.cfg.GradeRates) {
			g = len(s.cfg.GradeRates) - 1
		}
		capBySrc[src] = s.cfg.GradeRates[g]
	}
	sent := map[string]int{}
	next := make([]*held, 0, len(s.pending))
	for _, it := range s.pending {
		src := it.ev.Source
		budget := capBySrc[src]
		if sent[src] >= budget {
			next = append(next, it) // 降速档预算用尽：本 tick 继续阻塞
			continue
		}
		sent[src]++

		if len(s.q) >= s.cfg.Cap {
			next = append(next, it) // 队列仍满：发送被队列反压挡住，下 tick 重试
			continue
		}
		// 准入成功：反压结束，记录实际阻塞时长（同 tick 准入 age=0 不计阻塞）。
		age := t - it.since
		s.q = append(s.q, it.ev)
		s.rep.AdmittedIn++
		if st := s.src[src]; st != nil {
			st.Events++
			st.Admitted++
		}
		if age > 0 {
			s.rep.BlockedEvents++
			s.rep.BlockSum += int64(age)
			if age > s.rep.BlockMax {
				s.rep.BlockMax = age
			}
			if st := s.src[src]; st != nil {
				st.BlockSumTicks += int64(age)
				if age > st.BlockMaxTicks {
					st.BlockMaxTicks = age
				}
			}
		}
	}
	s.pending = next
	return nil
}

// dropUnthrottleable 处理不可降速源在队列满时的裁决：把“已排队事件 +
// 当前到达者”放在一起做价值感知选择，淘汰最该丢的一个。选中队首项则
// 淘汰旧事件、让新事件顶替；选中到达者自身则直接尾丢。
func (s *Simulator) dropUnthrottleable(e Event, t int) error {
	qlen := len(s.q)
	victimIdx, dropIncoming := SelectVictimWithIncoming(s.q, e, t)
	if dropIncoming {
		// 到达者就是最弱候选：丢它，队列不动。
		return s.record(e, ReasonUnthrottleable, t, 0, 0, qlen, "")
	}
	v := s.q[victimIdx]
	// 从队列中移除受害者（保持 FIFO 相对顺序），再让到达者顶替入队。
	s.q = append(s.q[:victimIdx], s.q[victimIdx+1:]...)
	s.q = append(s.q, e)
	s.rep.AdmittedIn++
	return s.record(v, ReasonValueEvict, t, 0, 0, qlen, e.ID)
}

// record 追加一条丢弃记录并更新统计。
func (s *Simulator) record(e Event, reason DropReason, at, block, grade, qlen int, replacement string) error {
	s.recSeq++
	rec := &DropRecord{
		Seq:            s.recSeq,
		At:             at,
		Mode:           s.mode,
		PolicyVersion:  PolicyVersion,
		Reason:         reason,
		Event:          e,
		ReplacementID:  replacement,
		QueueLenBefore: qlen,
		BlockTicks:     block,
		Grade:          grade,
		SoftTicks:      s.cfg.SoftTicks,
		HardTicks:      s.cfg.HardTicks,
	}
	s.recs = append(s.recs, rec)
	s.rep.Drops++
	s.rep.DropByReason[reason]++
	if e.Value >= HighValueThreshold {
		s.rep.ValueHighDrop++
	}
	if s.sink != nil {
		if err := s.sink.Append(rec); err != nil {
			return fmt.Errorf("overload: 写丢弃记录失败: %w", err)
		}
	}
	return nil
}

// Compare 用同一场景分别跑两版（各自独立初始状态），返回基线与新版报告。
// sinkBase/sinkBP 可为 nil；传入 JSONLSink 时记录会流式落盘。
func Compare(sc *Scenario, sinkBase, sinkBP Sink) (base, bp *Report, err error) {
	base, err = Run(sc, ModeDropOnly, sinkBase)
	if err != nil {
		return nil, nil, err
	}
	bp, err = Run(sc, ModeBackpressure, sinkBP)
	if err != nil {
		return base, nil, err
	}
	return base, bp, nil
}
