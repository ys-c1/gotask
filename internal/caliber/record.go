package caliber

import (
	"fmt"
	"sort"
	"time"
)

// Execution 是任务队列成功率的最小计量记录：一行 = 一条链路上的一次终态执行。
//
// 主链记录 Chain=main，TaskID 为队列任务业务标识，ParentTaskID 为空；
// 补偿记录 Chain=compensation，TaskID 为补偿任务自身标识（CT-...），
// ParentTaskID 指向被救援的主链任务（T-...）。两期台账由 Ledger 确定性生成，
// 不依赖随机数与墙上时钟，任意进程/重复运行得到完全相同的明细。
type Execution struct {
	Period       string    `json:"period"`         // period_id 报表期
	Tenant       string    `json:"tenant_id"`      // 租户
	Job          string    `json:"job_id"`         // 作业/DAG
	Batch        string    `json:"batch_no"`       // 调度批次
	EventID      string    `json:"event_id"`       // 明细流水唯一键
	TaskID       string    `json:"task_id"`        // 本行任务标识（主链=队列任务；补偿=补偿任务）
	ParentTaskID string    `json:"parent_task_id"` // 补偿→主链回溯指针
	Chain        ChainKind `json:"chain_kind"`     // main / compensation
	Phase        string    `json:"phase"`          // 主链步骤 / compensate:<phase>
	Outcome      Outcome   `json:"outcome"`        // success / failed
	RunID        string    `json:"run_id"`         // 执行实例（技术字段）
	Attempt      int       `json:"attempt_no"`     // 尝试序号
	FinishedAt   int64     `json:"finished_at"`    // 终态时钟（确定性整数）
	EtlBatch     string    `json:"etl_batch"`      // 入仓批次
}

// 维度词表（确定性散布用）。
var (
	DimTenants = []string{"t-a", "t-b"}

	DimJobs = []string{
		"dag-ingest",    // 接入
		"dag-transform", // 清洗转换
		"dag-settle",    // 结算
		"dag-quota",     // 配额
		"dag-report",    // 报表
	}

	DimBatchesW48 = []string{
		"B-20261123", "B-20261124", "B-20261125", "B-20261126", "B-20261127",
	}
	DimBatchesW49 = []string{
		"B-20261130", "B-20261201", "B-20261202", "B-20261203", "B-20261204",
	}

	DimMainPhases = []string{"ingest", "transform", "write", "aggregate"}
)

// PeriodSpec 是两期台账的规模锚点。生成规则（见 Ledger）在这两个规模上
// 精确产出题面锚点：旧混合口径 99.00%、主链口径 90.00%、差额 9.00pp。
type PeriodSpec struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	DateRange   string `json:"date_range"`
	MainTotal   int    `json:"main_total"`   // 主链任务基数 N（旧口径分母）
	MainSuccess int    `json:"main_success"` // 0.90N
	CompSuccess int    `json:"comp_success"` // 0.09N：被计入旧分子的补偿成功
}

// CanonicalPeriods 是两期报表的标准样本规模：
//
//	W48：N=1000，主链成功 900 / 失败 100；补偿 100（=主失败），成功 90 / 失败 10
//	W49：N=1200，主链成功 1080 / 失败 120；补偿 120，成功 108 / 失败 12
//
// 每期都满足 v1=(主成功+补偿成功)/N=99%、v2 主链=主成功/N=90%、
// 差额=补偿成功/N=9pp，且两期合计 198/2200 同样 = 9%。
var CanonicalPeriods = []PeriodSpec{
	{ID: PeriodW48, Label: LabelW48, DateRange: "2026-11-23~2026-11-29",
		MainTotal: 1000, MainSuccess: 900, CompSuccess: 90},
	{ID: PeriodW49, Label: LabelW49, DateRange: "2026-11-30~2026-12-06",
		MainTotal: 1200, MainSuccess: 1080, CompSuccess: 108},
}

// periodSuffix 把期间 ID 压缩成 ID 片段：P2026W48 -> W48。
func periodSuffix(period string) string {
	if len(period) >= 6 && period[:1] == "P" {
		return period[1:]
	}
	return period
}

func periodBatches(period string) []string {
	if period == PeriodW49 {
		return DimBatchesW49
	}
	return DimBatchesW48
}

// periodClockBase 返回该期首个主链任务的确定性时钟基址（UTC 当日 00:00 的
// Unix 秒，用 time.Date 常量构造而非墙上时钟）；明细时刻按序号加固定步长。
func periodClockBase(period string) int64 {
	if period == PeriodW49 {
		return time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC).Unix()
	}
	return time.Date(2026, time.November, 23, 0, 0, 0, 0, time.UTC).Unix()
}

// hashMod 是确定性的整数混合哈希（LCG + 扰动），用于把维度坐标均匀散布到
// 各维度词表；不使用 math/rand，保证台账逐字节可复现。
func hashMod(seed, n int) int {
	if n <= 0 {
		return 0
	}
	x := uint64(seed)*6364136223846793005 + 1442695040888963407
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return int(x % uint64(n))
}

// Ledger 生成两期确定性执行明细（主链 2200 行 + 补偿 220 行 = 2420 行）。
//
// 成败规则刻意取模对齐锚点：
//   - 主链失败：任务序 i 满足 i%10==9 → 每期恰好 N/10 条失败（100/120）；
//   - 补偿失败：失败序号 j 满足 j%10==9 → 每期恰好主失败数的 1/10
//     （10/12），其余补偿成功（90/108）。
//
// 维度坐标用与 10 互不对齐的哈希散布，使差异记录落在全部租户/作业/批次/阶段上。
func Ledger() []Execution {
	var rows []Execution
	for pi, sp := range CanonicalPeriods {
		suffix := periodSuffix(sp.ID)
		batches := periodBatches(sp.ID)
		clockBase := periodClockBase(sp.ID)
		failSeq := 0 // 本期主链失败的序号（补偿成败规则用）

		for i := 0; i < sp.MainTotal; i++ {
			ord := i + 1
			mainFailed := i%10 == 9
			mainOutcome := OutcomeSuccess
			if mainFailed {
				mainOutcome = OutcomeFailed
			}

			tenant := DimTenants[hashMod(i+pi*7+1, len(DimTenants))]
			job := DimJobs[hashMod(i+101+pi*13, len(DimJobs))]
			batch := batches[hashMod(i+211+pi*17, len(batches))]
			phase := DimMainPhases[hashMod(i+307+pi*19, len(DimMainPhases))]

			taskID := fmt.Sprintf("T-%s-%04d", suffix, ord)
			rows = append(rows, Execution{
				Period:     sp.ID,
				Tenant:     tenant,
				Job:        job,
				Batch:      batch,
				EventID:    fmt.Sprintf("EV-M-%s-%04d", suffix, ord),
				TaskID:     taskID,
				Chain:      ChainMain,
				Phase:      phase,
				Outcome:    mainOutcome,
				RunID:      fmt.Sprintf("run-main-%s-%04d", suffix, ord),
				Attempt:    1 + hashMod(i+401+pi, 3),
				FinishedAt: clockBase + int64(i)*60, // 每任务间隔 60s，单调可排序
				EtlBatch:   "ETL-" + sp.ID + "-D1",
			})

			if mainFailed {
				// 每个主链失败触发恰好一条补偿执行（1:1）。
				compFailed := failSeq%10 == 9
				compOutcome := OutcomeSuccess
				if compFailed {
					compOutcome = OutcomeFailed
				}
				compTaskID := fmt.Sprintf("CT-%s-%04d", suffix, ord)
				rows = append(rows, Execution{
					Period:       sp.ID,
					Tenant:       tenant, // 补偿与主任务同租户/作业/批次/阶段坐标
					Job:          job,
					Batch:        batch,
					EventID:      fmt.Sprintf("EV-C-%s-%04d", suffix, ord),
					TaskID:       compTaskID,
					ParentTaskID: taskID,
					Chain:        ChainCompensation,
					Phase:        "compensate:" + phase,
					Outcome:      compOutcome,
					RunID:        fmt.Sprintf("run-comp-%s-%04d", suffix, ord),
					Attempt:      1 + hashMod(failSeq+501+pi, 2),
					FinishedAt:   clockBase + int64(i)*60 + 30, // 补偿在主终态后 30s
					EtlBatch:     "ETL-" + sp.ID + "-D1",
				})
				failSeq++
			}
		}
	}
	return rows
}

// ArchivedReport 是旧口径 v1 时期已经发布的两期历史报表（看板导出快照）。
// 它是「拆分后回溯旧口径」的核对基准：新口径 v2 明细上的 v1 等价投影必须
// 与这两条归档逐格一致，否则历史报表与当期报表无法对比。
type ArchivedReport struct {
	Period         string  `json:"period"`
	ReportID       string  `json:"report_id"`
	CaliberVersion string  `json:"caliber_version"`
	BoardTitle     string  `json:"board_title"`
	Denominator    int     `json:"denominator"` // 旧看板分母：主链任务基数 N
	Numerator      int     `json:"numerator"`   // 旧看板分子：主成功 + 补偿成功
	Rate           float64 `json:"rate"`
	PublishedAt    string  `json:"published_at"`
	Note           string  `json:"note"`
}

// ArchivedReports 返回两期旧报表归档（W48 990/1000、W49 1188/1200，均 99%）。
func ArchivedReports() []ArchivedReport {
	return []ArchivedReport{
		{
			Period: PeriodW48, ReportID: "RPT-SUCC-2026W48-V1",
			CaliberVersion: VersionV1, BoardTitle: "任务队列成功率看板(旧混合口径)",
			Denominator: 1000, Numerator: 990, Rate: 0.99,
			PublishedAt: "2026-11-30",
			Note:        "旧看板导出快照：明细无 chain_kind 维度，补偿成功计入成功分子。",
		},
		{
			Period: PeriodW49, ReportID: "RPT-SUCC-2026W49-V1",
			CaliberVersion: VersionV1, BoardTitle: "任务队列成功率看板(旧混合口径)",
			Denominator: 1200, Numerator: 1188, Rate: 0.99,
			PublishedAt: ReportDate,
			Note:        "旧看板导出快照：明细无 chain_kind 维度，补偿成功计入成功分子。",
		},
	}
}

// ValidateLedger 校验台账满足口径字段契约：必填字段非空、枚举合法、
// event_id 唯一、补偿记录必须指向存在的主链任务（不得断链）。
func ValidateLedger(rows []Execution) error {
	events := map[string]bool{}
	mainTasks := map[string]bool{}
	for i, r := range rows {
		if r.Period == "" {
			return fmt.Errorf("第 %d 行 period 为空", i)
		}
		if r.EventID == "" {
			return fmt.Errorf("第 %d 行 event_id 为空", i)
		}
		if events[r.EventID] {
			return fmt.Errorf("event_id 重复: %s", r.EventID)
		}
		events[r.EventID] = true

		if r.TaskID == "" {
			return fmt.Errorf("第 %d 行(%s) task_id 为空", i, r.EventID)
		}
		switch r.Chain {
		case ChainMain:
			if r.ParentTaskID != "" {
				return fmt.Errorf("主链记录 %s 不应携带 parent_task_id", r.EventID)
			}
			if mainTasks[r.TaskID] {
				return fmt.Errorf("主链任务 %s 出现多行 main 记录", r.TaskID)
			}
			mainTasks[r.TaskID] = true
		case ChainCompensation:
			if r.ParentTaskID == "" {
				return fmt.Errorf("补偿记录 %s 缺少 parent_task_id（主链回溯断链）", r.EventID)
			}
		default:
			return fmt.Errorf("记录 %s 的 chain_kind 非法: %q", r.EventID, r.Chain)
		}
		switch r.Outcome {
		case OutcomeSuccess, OutcomeFailed:
		default:
			return fmt.Errorf("记录 %s 的 outcome 非法: %q", r.EventID, r.Outcome)
		}
	}
	for _, r := range rows {
		if r.Chain == ChainCompensation && !mainTasks[r.ParentTaskID] {
			return fmt.Errorf("补偿记录 %s 的 parent_task_id=%s 在主链中不存在", r.EventID, r.ParentTaskID)
		}
	}
	return nil
}

// Tally 是一个期间（或两期合计）内按链路类型的计数汇总。
type Tally struct {
	Period      string `json:"period"`
	MainTotal   int    `json:"main_total"`
	MainSuccess int    `json:"main_success"`
	MainFailed  int    `json:"main_failed"`
	CompTotal   int    `json:"compensation_total"`
	CompSuccess int    `json:"compensation_success"`
	CompFailed  int    `json:"compensation_failed"`
}

// TallyPeriod 汇总指定期间；period 为空或 PeriodAll 时汇总全部两期。
func TallyPeriod(rows []Execution, period string) Tally {
	t := Tally{Period: period}
	for _, r := range rows {
		if period != "" && period != PeriodAll && r.Period != period {
			continue
		}
		switch r.Chain {
		case ChainMain:
			t.MainTotal++
			if r.Outcome == OutcomeSuccess {
				t.MainSuccess++
			} else {
				t.MainFailed++
			}
		case ChainCompensation:
			t.CompTotal++
			if r.Outcome == OutcomeSuccess {
				t.CompSuccess++
			} else {
				t.CompFailed++
			}
		}
	}
	return t
}

// Rate 是安全除法。
func Rate(numer, denom int) float64 {
	if denom <= 0 {
		return 0
	}
	return float64(numer) / float64(denom)
}

// LegacyDenom 旧 v1 分母：主链任务基数。
func (t Tally) LegacyDenom() int { return t.MainTotal }

// LegacyNumer 旧 v1 分子：主链成功 + 补偿成功。
func (t Tally) LegacyNumer() int { return t.MainSuccess + t.CompSuccess }

// LegacyRate 旧混合口径成功率（v1 等价投影）。
func (t Tally) LegacyRate() float64 { return Rate(t.LegacyNumer(), t.LegacyDenom()) }

// MainRate 新 v2 主链成功率。
func (t Tally) MainRate() float64 { return Rate(t.MainSuccess, t.MainTotal) }

// CompRate 新 v2 补偿链自身成功率。
func (t Tally) CompRate() float64 { return Rate(t.CompSuccess, t.CompTotal) }

// RescueRate 主链失败被补偿成功救援的比例 = 补偿成功 / 主链失败数。
func (t Tally) RescueRate() float64 { return Rate(t.CompSuccess, t.MainFailed) }

// DimCoverage 是一组明细记录在四个维度上的条数分布（map 由 JSON 编码器按 key 排序）。
type DimCoverage struct {
	Total   int            `json:"total"`
	Tenants map[string]int `json:"tenants"`
	Jobs    map[string]int `json:"jobs"`
	Batches map[string]int `json:"batches"`
	Phases  map[string]int `json:"phases"`
}

// Coverage 统计给定记录集合的维度分布。
func Coverage(rows []Execution) DimCoverage {
	c := DimCoverage{
		Total:   len(rows),
		Tenants: map[string]int{},
		Jobs:    map[string]int{},
		Batches: map[string]int{},
		Phases:  map[string]int{},
	}
	for _, r := range rows {
		c.Tenants[r.Tenant]++
		c.Jobs[r.Job]++
		c.Batches[r.Batch]++
		c.Phases[r.Phase]++
	}
	return c
}

// SortedMapKeys 返回 map 的有序键（文本报告确定性输出用）。
func SortedMapKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
