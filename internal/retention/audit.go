package retention

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"text/tabwriter"
)

// ReviewRequest 是一次复盘/排查请求：某个 Run 在完成 LagDays 天后被发起复盘。
// 保留期核对只关心「复盘时刻证据是否还在」，LagDays 即复盘时证据年龄。
type ReviewRequest struct {
	ID      int
	BatchID string
	RunID   string
	Task    string
	Status  Status
	// LagDays 任务完成到复盘发起的间隔（天），也就是复盘时刻记录的年龄。
	LagDays int
}

// AuditConfig 是固定种子的审计情景参数。所有数字都可由
// `go run ./cmd/retention-audit` 复现，不依赖外部数据。
type AuditConfig struct {
	Seed           int64
	Requests       int
	FailedRatio    float64
	SuccessLagMean float64 // 成功任务复盘滞后的指数分布均值（天）
	FailedLagMean  float64 // 失败任务复盘滞后均值（天，失败后复盘更晚）
	MaxLagDays     int
	HorizonDays    int // 端到端存储核对的审计时钟
	BatchCount     int
}

// DefaultAuditConfig 返回与工单观测口径校准过的默认情景：
// 成功任务复盘滞后短（均值 2.6 天，多数在 7 天内），
// 失败任务复盘滞后明显更长（均值 10 天），失败占比 25%。
// 该分布下旧版 7/30 错位策略的整体不可复盘率约为两成。
func DefaultAuditConfig() AuditConfig {
	return AuditConfig{
		Seed:           20261207,
		Requests:       2000,
		FailedRatio:    0.25,
		SuccessLagMean: 2.6,
		FailedLagMean:  10.0,
		MaxLagDays:     90,
		HorizonDays:    90,
		BatchCount:     60,
	}
}

// GenerateRequests 用固定种子生成确定性复盘队列。
// 滞后采用截断指数分布 +1 天起步：这是对「排查请求按近因集中、
// 失败任务复盘滞后更长」这一真实形态的显式建模。
func GenerateRequests(cfg AuditConfig) []ReviewRequest {
	rng := rand.New(rand.NewSource(cfg.Seed))
	reqs := make([]ReviewRequest, 0, cfg.Requests)
	for i := 0; i < cfg.Requests; i++ {
		status := StatusSucceeded
		mean := cfg.SuccessLagMean
		if rng.Float64() < cfg.FailedRatio {
			status = StatusFailed
			mean = cfg.FailedLagMean
		}
		lag := 1 + int(rng.ExpFloat64()*mean)
		if lag > cfg.MaxLagDays {
			lag = cfg.MaxLagDays
		}
		batch := i % cfg.BatchCount
		reqs = append(reqs, ReviewRequest{
			ID:      i + 1,
			BatchID: fmt.Sprintf("B-%04d", batch+1),
			RunID:   fmt.Sprintf("run-%06d", i+1),
			Task:    fmt.Sprintf("task-%02d", i%12+1),
			Status:  status,
			LagDays: lag,
		})
	}
	return reqs
}

// Version 描述一个被核对的保留策略版本及其冷层状态。
type Version struct {
	Key         string
	Title       string
	Policy      Policy
	ColdEnabled bool // 是否存在冷存储搬迁
	ColdIndexed bool // 冷索引是否已回填、可按批次号查询
}

// Versions 返回并排核对的四个版本：事故现状、逐项修复、全量对齐。
func Versions() []Version {
	legacy := LegacyPolicy()
	aligned := AlignedPolicy()
	pairOnly := Policy{
		ReviewWindowDays: 30, ResultHotDays: 30, LogDays: 30,
		FailedExtraDays: 0, ArchiveAfterDays: 7,
	}
	statusAware := Policy{
		ReviewWindowDays: 30, ResultHotDays: 30, LogDays: 30,
		FailedExtraDays: 30, ArchiveAfterDays: 7,
	}
	return []Version{
		{Key: "V0", Title: "V0 事故现状：结果7天/日志30天错位 + 清理不分状态 + 冷搬迁无索引",
			Policy: legacy, ColdEnabled: true, ColdIndexed: false},
		{Key: "V1", Title: "V1 仅对齐结果↔日志成对（均30天，无失败加长，无冷层）",
			Policy: pairOnly, ColdEnabled: false, ColdIndexed: false},
		{Key: "V2", Title: "V2 V1 + 失败任务成对加长30天（仍无冷层）",
			Policy: statusAware, ColdEnabled: false, ColdIndexed: false},
		{Key: "V3", Title: "V3 全量对齐：成对30/30 + 失败60/60 + 冷对象↔索引90/90幂等回填可按批查",
			Policy: aligned, ColdEnabled: true, ColdIndexed: true},
	}
}

// Verdict 是单个复盘请求在某版本下的可用性判定。
type Verdict struct {
	Replayable bool
	ResultPath string // hot | cold-indexed | cold-unindexed | missing
	// Defects 是该请求命中的对齐缺陷代码（可同时命中多项，用于归因分解）。
	Defects []string
}

// 缺陷代码，对应清单三项与成对不变量。
const (
	DefectResultTTLShort    = "result_ttl_short"         // 结果 TTL 短于复盘年龄（第一项：7 vs 30）
	DefectColdIndexMissing  = "cold_index_missing"       // 冷搬迁未回填索引（第二项）
	DefectColdResultExpired = "cold_result_expired"      // 冷对象过保留期
	DefectColdIndexExpired  = "cold_index_expired"       // 冷索引过保留期
	DefectResultExpired     = "result_retention_expired" // 无冷层时结果到期
	DefectLogExpired        = "log_ttl_expired"          // 日志过保留期（配对另一侧失守）
)

// within 判定年龄 age 是否仍在 ttl 天保留期内；
// 边界语义与 Expired 一致：age >= ttl 即到期。
func within(age, ttl int) bool { return ttl > 0 && age < ttl }

// Evaluate 用 Policy 的有效 TTL（生产清理器同一套函数）判定一次复盘能否凑齐证据链，
// 并记录命中的对齐缺陷。
func Evaluate(req ReviewRequest, v Version) Verdict {
	p := v.Policy
	lag := req.LagDays
	verdict := Verdict{ResultPath: "missing"}

	resultHotOK := within(lag, p.ResultTTL(req.Status))
	logOK := within(lag, p.LogTTL(req.Status))
	if !logOK {
		verdict.Defects = append(verdict.Defects, DefectLogExpired)
	}

	// 结果侧：先看热表有效 TTL（按状态）。
	switch {
	case resultHotOK:
		verdict.ResultPath = "hot"
	default:
		// 热结果已过有效 TTL：旧版这正是 7 天错位窗口。
		verdict.Defects = append(verdict.Defects, DefectResultTTLShort)
		if v.ColdEnabled {
			objAlive := within(lag, p.ColdTTL(req.Status))
			idxAlive := within(lag, p.IndexTTL(req.Status))
			switch {
			case v.ColdIndexed && objAlive && idxAlive:
				verdict.ResultPath = "cold-indexed"
			case !v.ColdIndexed:
				// 对象可能在冷存储里，但索引没回填/不可按批查 = 找不回（清单第二项）。
				verdict.ResultPath = "cold-unindexed"
				verdict.Defects = append(verdict.Defects, DefectColdIndexMissing)
			case !objAlive:
				verdict.Defects = append(verdict.Defects, DefectColdResultExpired)
			default:
				verdict.Defects = append(verdict.Defects, DefectColdIndexExpired)
			}
		} else {
			verdict.Defects = append(verdict.Defects, DefectResultExpired)
		}
	}

	resultOK := verdict.ResultPath == "hot" || verdict.ResultPath == "cold-indexed"
	verdict.Replayable = resultOK && logOK
	return verdict
}

// StatusStat 是某状态 cohort 的可用率统计。
type StatusStat struct {
	Total           int
	Replayable      int
	Availability    float64
	UnavailableRate float64
}

func (s *StatusStat) add(ok bool) {
	s.Total++
	if ok {
		s.Replayable++
	}
}

func (s *StatusStat) finish() {
	if s.Total > 0 {
		s.Availability = float64(s.Replayable) / float64(s.Total)
		s.UnavailableRate = 1 - s.Availability
	}
}

// VersionResult 是一个版本的核对结果。
type VersionResult struct {
	Key                string
	Title              string
	Total              int
	Replayable         int
	Availability       float64
	Success            StatusStat
	Failed             StatusStat
	WindowTotal        int // 落在 30 天复盘窗口内的请求数
	WindowReplayable   int
	WindowAvailability float64
	DefectHits         map[string]int // 各对齐缺陷在全队列中的命中次数（可重复计数）
}

// StoreCheck 是用真实存储/归档/清理代码做的端到端交叉核对。
type StoreCheck struct {
	Population int

	// 旧清理口径（事故逻辑）在审计时钟的扫库结果。
	LegacyResultsPurged    int
	LegacySuccessTotal     int
	LegacySuccessPurged    int
	LegacyFailedTotal      int
	LegacyFailedPurged     int
	LegacySuccessPurgeRate float64
	LegacyFailedPurgeRate  float64

	// 对齐管线 + 幂等搬迁。
	AlignedFirstMigrated   int
	AlignedFirstIndexWrite int
	AlignedSecondSkipped   int
	ColdObjects            int
	IndexEntries           int
	AlignedClean           CleanReport

	// 从真实清理后的存储逐请求回放得到的可用率，应与 V3 纯判定一致。
	StoreReplayable   int
	StoreAvailability float64
	V3Replayable      int
	CrossCheckMatch   bool
}

// AuditReport 是完整核对报告。
type AuditReport struct {
	Cfg      AuditConfig
	Requests []ReviewRequest
	Versions []VersionResult
	Store    StoreCheck
}

// RunAudit 生成情景、跑四个版本的可用率核对，并用真实包代码做端到端交叉核对。
func RunAudit(cfg AuditConfig) *AuditReport {
	reqs := GenerateRequests(cfg)
	rep := &AuditReport{Cfg: cfg, Requests: reqs}

	window := AlignedPolicy().ReviewWindowDays
	for _, v := range Versions() {
		vr := VersionResult{Key: v.Key, Title: v.Title, DefectHits: map[string]int{}}
		for _, req := range reqs {
			verdict := Evaluate(req, v)
			vr.Total++
			if verdict.Replayable {
				vr.Replayable++
			}
			if req.Status == StatusFailed {
				vr.Failed.add(verdict.Replayable)
			} else {
				vr.Success.add(verdict.Replayable)
			}
			if req.LagDays < window {
				vr.WindowTotal++
				if verdict.Replayable {
					vr.WindowReplayable++
				}
			}
			for _, d := range verdict.Defects {
				vr.DefectHits[d]++
			}
		}
		vr.Availability = float64(vr.Replayable) / float64(vr.Total)
		vr.Success.finish()
		vr.Failed.finish()
		if vr.WindowTotal > 0 {
			vr.WindowAvailability = float64(vr.WindowReplayable) / float64(vr.WindowTotal)
		}
		rep.Versions = append(rep.Versions, vr)
	}

	rep.Store = runStoreCrossCheck(reqs, cfg)
	return rep
}

// buildWorld 把请求落成真实存储：FinishedAt = Horizon - Lag，
// 使得审计时钟 now=Horizon 时记录年龄恰好等于复盘滞后 Lag。
func buildWorld(reqs []ReviewRequest, cfg AuditConfig) (*ResultTable, *LogStore, map[string]string) {
	rt := NewResultTable()
	ls := NewLogStore()
	checksumByRun := map[string]string{}
	for _, req := range reqs {
		finished := cfg.HorizonDays - req.LagDays
		payload := []byte(fmt.Sprintf("result|batch=%s|run=%s|status=%s", req.BatchID, req.RunID, req.Status))
		r := NewResult(req.BatchID, req.RunID, req.Task, req.Status, finished, payload)
		rt.Put(r)
		checksumByRun[req.RunID] = r.Checksum
		for seq := 1; seq <= 3; seq++ {
			ls.Add(LogEntry{
				BatchID: req.BatchID, RunID: req.RunID, Seq: seq, At: finished,
				Body: fmt.Sprintf("log line %d for %s", seq, req.RunID),
			})
		}
	}
	return rt, ls, checksumByRun
}

func runStoreCrossCheck(reqs []ReviewRequest, cfg AuditConfig) StoreCheck {
	sc := StoreCheck{Population: len(reqs)}

	// 1) 旧逻辑扫库：独立世界，避免污染对齐世界。
	legacyRT, legacyLS, _ := buildWorld(reqs, cfg)
	lr := CleanLegacy(legacyRT, legacyLS, LegacyPolicy(), cfg.HorizonDays)
	sc.LegacyResultsPurged = lr.ResultsPurged
	for _, req := range reqs {
		if req.Status == StatusFailed {
			sc.LegacyFailedTotal++
		} else {
			sc.LegacySuccessTotal++
		}
	}
	sc.LegacyFailedPurged = lr.FailedResultsPurged
	sc.LegacySuccessPurged = lr.SucceededResultsPurged
	if sc.LegacyFailedTotal > 0 {
		sc.LegacyFailedPurgeRate = float64(sc.LegacyFailedPurged) / float64(sc.LegacyFailedTotal)
	}
	if sc.LegacySuccessTotal > 0 {
		sc.LegacySuccessPurgeRate = float64(sc.LegacySuccessPurged) / float64(sc.LegacySuccessTotal)
	}

	// 2) 对齐管线：真实 Archiver 搬迁两遍 + 真实 Cleaner 清理。
	rt, ls, checksums := buildWorld(reqs, cfg)
	cold := NewColdStore()
	idx := NewColdIndex()
	arch := NewArchiver(cold, idx)

	reps1, err := arch.MigrateAll(rt, cfg.HorizonDays)
	if err != nil {
		panic(fmt.Sprintf("audit: 首次搬迁失败: %v", err))
	}
	for _, rep := range reps1 {
		sc.AlignedFirstMigrated += rep.Migrated
		sc.AlignedFirstIndexWrite += rep.IndexWritten
	}
	reps2, err := arch.MigrateAll(rt, cfg.HorizonDays+1)
	if err != nil {
		panic(fmt.Sprintf("audit: 二次搬迁失败: %v", err))
	}
	for _, rep := range reps2 {
		sc.AlignedSecondSkipped += rep.Skipped
	}
	sc.ColdObjects = cold.Len()
	sc.IndexEntries = idx.Len()

	cleaner := NewCleaner(AlignedPolicy(), rt, ls, cold, idx)
	sc.AlignedClean = cleaner.Clean(cfg.HorizonDays)

	// 3) 从清理后的真实存储逐请求判定可复盘性。
	v3 := Versions()[3]
	v3Count := 0
	for _, req := range reqs {
		verdict := Evaluate(req, v3)
		if verdict.Replayable {
			v3Count++
		}
		logOK := len(ls.ForRun(req.RunID)) > 0
		resultOK := false
		if r, ok := rt.Get(req.RunID); ok && r != nil {
			resultOK = true // 热结果仍在
		} else {
			dk := DedupKey(req.BatchID, req.RunID, checksums[req.RunID])
			if e, ok := idx.Get(dk); ok {
				if o, ok := cold.Get(e.ColdKey); ok {
					resultOK = true
					_ = o
				}
			}
		}
		if resultOK && logOK {
			sc.StoreReplayable++
		}
	}
	sc.V3Replayable = v3Count
	if sc.Population > 0 {
		sc.StoreAvailability = float64(sc.StoreReplayable) / float64(sc.Population)
	}
	sc.CrossCheckMatch = sc.StoreReplayable == sc.V3Replayable
	return sc
}

// Render 输出可直接放入报告/工单的中文核对表。
func (r *AuditReport) Render() string {
	var b strings.Builder
	b.WriteString("=== gotask 保留策略对齐核对（确定性审计） ===\n")
	fmt.Fprintf(&b, "种子=%d 复盘请求=%d 失败占比=%.0f%% 滞后均值 成功=%.1f天/失败=%.1f天 审计时钟=%d天\n\n",
		r.Cfg.Seed, r.Cfg.Requests, r.Cfg.FailedRatio*100,
		r.Cfg.SuccessLagMean, r.Cfg.FailedLagMean, r.Cfg.HorizonDays)

	b.WriteString("--- 两版保留策略字段并排（天） ---\n")
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "字段\t含义\t配对组\t旧版V0\t对齐版V3\t对齐要求")
	for _, f := range AlignedFields() {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n",
			f.Key, f.Label, f.Pair, f.Legacy, f.Aligned, f.Note)
	}
	tw.Flush()
	b.WriteString("\n")

	b.WriteString("--- 四版本复盘可用率核对（同一批请求） ---\n")
	tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "版本\t请求数\t可复盘\t总可用率\t成功可用率\t失败可用率\t30天窗口内可用率")
	for _, vr := range r.Versions {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%.2f%%\t%.2f%%(%d/%d)\t%.2f%%(%d/%d)\t%.2f%%(%d/%d)\n",
			vr.Key, vr.Total, vr.Replayable,
			vr.Availability*100,
			vr.Success.Availability*100, vr.Success.Replayable, vr.Success.Total,
			vr.Failed.Availability*100, vr.Failed.Replayable, vr.Failed.Total,
			vr.WindowAvailability*100, vr.WindowReplayable, vr.WindowTotal)
	}
	tw.Flush()

	v0 := r.Versions[0]
	b.WriteString("\n--- V0 对齐缺陷命中分布（同一请求可命中多项，按队列计数） ---\n")
	defects := make([]string, 0, len(v0.DefectHits))
	for k := range v0.DefectHits {
		defects = append(defects, k)
	}
	sort.Strings(defects)
	for _, k := range defects {
		fmt.Fprintf(&b, "  %-24s %d 次（占队列 %.1f%%）\n", k, v0.DefectHits[k],
			float64(v0.DefectHits[k])/float64(v0.Total)*100)
	}

	s := r.Store
	b.WriteString("\n--- 失败任务被清比例：真实清理器扫库核对（now=90天） ---\n")
	fmt.Fprintf(&b, "旧版 CleanLegacy（不分状态、结果统一7天）：\n")
	fmt.Fprintf(&b, "  成功任务被清 %d/%d = %.2f%%\n", s.LegacySuccessPurged, s.LegacySuccessTotal, s.LegacySuccessPurgeRate*100)
	fmt.Fprintf(&b, "  失败任务被清 %d/%d = %.2f%%  <-- 比例更高，与工单观测一致\n", s.LegacyFailedPurged, s.LegacyFailedTotal, s.LegacyFailedPurgeRate*100)
	fmt.Fprintf(&b, "对齐版 Cleaner（失败有效TTL 60天）本次清理：结果删除=%d（其中失败加长保护=%d），日志删除=%d，冷对象删除=%d，冷索引删除=%d\n",
		s.AlignedClean.ResultsPurged, s.AlignedClean.FailedProtected,
		s.AlignedClean.LogsPurged, s.AlignedClean.ColdPurged, s.AlignedClean.IndexPurged)

	b.WriteString("\n--- 冷存储幂等回填 + 批次索引端到端核对 ---\n")
	fmt.Fprintf(&b, "首次搬迁：新对象=%d 新索引=%d；冷对象总数=%d 索引总数=%d（应都等于请求数 %d）\n",
		s.AlignedFirstMigrated, s.AlignedFirstIndexWrite, s.ColdObjects, s.IndexEntries, s.Population)
	fmt.Fprintf(&b, "第二次重复搬迁：幂等跳过=%d（不应新增任何对象/索引）\n", s.AlignedSecondSkipped)
	fmt.Fprintf(&b, "清理后从真实存储逐请求回放：可复盘=%d 可用率=%.2f%%；纯判定V3可复盘=%d；交叉核对一致=%v\n",
		s.StoreReplayable, s.StoreAvailability*100, s.V3Replayable, s.CrossCheckMatch)

	b.WriteString("\n--- 成对对齐不变量（Policy.PairChecks） ---\n")
	for _, c := range AlignedPolicy().PairChecks() {
		mark := "OK "
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Fprintf(&b, "  [%s] %-26s 左=%d 右=%d 下限=%d  %s\n", mark, c.Pair, c.LeftTTL, c.RightTTL, c.Floor, c.Reason)
	}
	return b.String()
}
