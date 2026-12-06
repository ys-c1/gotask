package quota

import "fmt"

// 类名常量：batch 批量任务，rt 实时任务。
const (
	ClassBatch = "batch"
	ClassRT    = "rt"
)

// FlatProof 构造“批量吃光配额”的对照负载：
// 一个批量任务在 t=0 提交 30 个长任务（每个占 3 个 tick），实时探针 t=1 到达。
// 组总量 10，仿真 200 tick。
func FlatProof() Config {
	var jobs []Job
	for i := 0; i < 30; i++ {
		jobs = append(jobs, Job{ID: fmt.Sprintf("b%02d", i), Class: ClassBatch, At: 0, Dur: 3})
	}
	jobs = append(jobs, Job{ID: "rt-probe", Class: ClassRT, At: 1, Dur: 1})
	return Config{Total: 10, Ticks: 200, Jobs: jobs, Caps: nil}
}

// SweepLoad 构造切分区间扫描负载：
// 40 个批量长任务（3 tick）+ 每 2 tick 一个实时任务（1 tick），
// t=25 再插入 3 个实时突发，用于压出实时类的最小额度。
func SweepLoad() Config {
	var jobs []Job
	for i := 0; i < 40; i++ {
		jobs = append(jobs, Job{ID: fmt.Sprintf("b%02d", i), Class: ClassBatch, At: 0, Dur: 3})
	}
	for t := 2; t < 160; t += 2 {
		jobs = append(jobs, Job{ID: fmt.Sprintf("rt%03d", t), Class: ClassRT, At: t, Dur: 1})
	}
	// 实时突发：R=1 时必然排队，R=2 才能吸收
	for i := 0; i < 3; i++ {
		jobs = append(jobs, Job{ID: fmt.Sprintf("rtburst%02d", i), Class: ClassRT, At: 25, Dur: 1})
	}
	return Config{Total: 10, Ticks: 300, Jobs: jobs}
}

// BorrowLoad 构造借调回收演示负载：
// 20 个批量任务在 t=0 提交（各 2 tick，B=5 时 t=8 排空，此后批量空闲）；
// t=21 实时突发 10 个任务；t=40 批量恢复再提交 20 个，实时流保持每 4 tick 一个。
func BorrowLoad() Config {
	var jobs []Job
	for i := 0; i < 20; i++ {
		jobs = append(jobs, Job{ID: fmt.Sprintf("b1-%02d", i), Class: ClassBatch, At: 0, Dur: 2})
	}
	for i := 0; i < 10; i++ {
		jobs = append(jobs, Job{ID: fmt.Sprintf("burst%02d", i), Class: ClassRT, At: 21, Dur: 1})
	}
	for t := 24; t < 80; t += 4 {
		jobs = append(jobs, Job{ID: fmt.Sprintf("rt%03d", t), Class: ClassRT, At: t, Dur: 1})
	}
	for i := 0; i < 20; i++ {
		jobs = append(jobs, Job{ID: fmt.Sprintf("b2-%02d", i), Class: ClassBatch, At: 40, Dur: 1})
	}
	return Config{Total: 10, Ticks: 200, Jobs: jobs}
}

// SLO 是切分区间的达标条件。
type SLO struct {
	BatchDrainMax int // 批量全部完成时刻上限
	RTWaitMax     int // 实时单任务最大等待上限
}

// DefaultSLO 与 SweepLoad 配套：批量 30 tick 内排空，实时等待不超过 1 tick。
func DefaultSLO() SLO { return SLO{BatchDrainMax: 30, RTWaitMax: 1} }

// SweepPoint 是一个切分点的仿真结果。
type SweepPoint struct {
	BatchCap   int
	RTCap      int
	OK         bool
	Reason     string
	BatchDrain int
	RTWaitMax  int
}

// FeasibleRange 是切分可行区间。
type FeasibleRange struct {
	BatchMin int // 满足批量 SLO 的最小批量固有额度
	BatchMax int // 满足实时 SLO 的最大批量固有额度（= Total - 实时最小额度）
	Points   []SweepPoint
}

// Sweep 扫描全部切分点 B=0..total，返回可行区间；B 为批量固有额度，其余给实时。
func Sweep(cfg Config, slo SLO) FeasibleRange {
	fr := FeasibleRange{BatchMin: -1, BatchMax: -1}
	for b := 0; b <= cfg.Total; b++ {
		r := cfg.Total - b
		point := SweepPoint{BatchCap: b, RTCap: r, BatchDrain: -1}
		rep, err := Run(Config{
			Total: cfg.Total,
			Ticks: cfg.Ticks,
			Jobs:  cfg.Jobs,
			Caps: map[string]int{
				ClassBatch: b,
				ClassRT:    r,
			},
		}, Split)
		if err != nil {
			// B=0 或 R=0 时 NewPool 拒绝零额度，记为不可行点
			point.Reason = err.Error()
			fr.Points = append(fr.Points, point)
			continue
		}
		bs := rep.PerClass[ClassBatch]
		rs := rep.PerClass[ClassRT]
		point.BatchDrain = bs.DrainAt
		point.RTWaitMax = rs.WaitMax
		ok := true
		if bs.DrainAt > slo.BatchDrainMax {
			ok = false
			point.Reason = fmt.Sprintf("批量排空 %d > %d", bs.DrainAt, slo.BatchDrainMax)
		}
		if rs.WaitMax > slo.RTWaitMax {
			ok = false
			if point.Reason != "" {
				point.Reason += "; "
			}
			point.Reason += fmt.Sprintf("实时等待 %d > %d", rs.WaitMax, slo.RTWaitMax)
		}
		point.OK = ok
		if ok {
			if fr.BatchMin < 0 || b < fr.BatchMin {
				fr.BatchMin = b
			}
			if b > fr.BatchMax {
				fr.BatchMax = b
			}
		}
		fr.Points = append(fr.Points, point)
	}
	return fr
}

// SplitConfig 给固定批量额度生成二层配置。
func SplitConfig(cfg Config, batchCap int, mode Mode) Config {
	out := cfg
	out.Caps = map[string]int{
		ClassBatch: batchCap,
		ClassRT:    cfg.Total - batchCap,
	}
	out.Lender = ClassBatch
	out.Borrower = ClassRT
	return out
}
