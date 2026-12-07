package backfill

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// HeadlineStats 是「按行号 vs 按业务键」两版摊开的头条数字。
type HeadlineStats struct {
	FirstBatchRows               int     `json:"first_batch_rows"`                 // 首轮全量条数 N0=400
	SecondBatchWindowRows        int     `json:"second_batch_window_rows"`         // 二轮窗口条数 200
	ChunkRows                    int     `json:"chunk_rows"`                       // 行号切分块大小 100
	OverlapRows                  int     `json:"overlap_rows"`                     // 两轮业务键交集 100
	DuplicateComputeRows         int     `json:"duplicate_compute_rows"`           // 被算两遍的条数 100
	DuplicateRatioFirst          float64 `json:"duplicate_ratio_first"`            // 100/400 = 0.25（两成五）
	TotalDispatchedOccurrences   int     `json:"total_dispatched_occurrences"`     // 6 片累计处理条数 600
	RedundancyRatioDispatch      float64 `json:"redundancy_ratio_dispatch"`        // 100/600
	UniqueBusinessRows           int     `json:"unique_business_rows"`             // 轨迹并集 500
	TruthSummary                 int64   `json:"truth_summary"`                    // 真实汇总 500
	NaiveSummary                 int64   `json:"naive_summary"`                    // 行号版朴素累加 600
	NaiveOccurrences             int     `json:"naive_occurrences"`                // 600
	NaiveInflationVsTruth        float64 `json:"naive_inflation_vs_truth"`         // (600-500)/500 = 0.20
	RowWithBizIdempotencySummary int64   `json:"row_with_biz_idempotency_summary"` // 行号轨迹 + 业务键幂等汇总 = 500
	RowIdemInserted              int     `json:"row_idem_inserted"`                // 500
	RowIdemOverwritten           int     `json:"row_idem_overwritten"`             // 100（重叠片重算被收敛）
	MinimalDoublingNaive         int64   `json:"minimal_doubling_naive"`           // 单条两轮全重叠朴素汇总 2
	MinimalDoublingTruth         int64   `json:"minimal_doubling_truth"`           // 1
	BizBatch1Tasks               int     `json:"biz_batch1_tasks"`                 // 业务键版 B1 桶片数
	BizBatch2Tasks               int     `json:"biz_batch2_tasks"`                 // 业务键版 B2 桶片数
	BizTotalTasks                int     `json:"biz_total_tasks"`                  // 10
	BizExecuted                  int     `json:"biz_executed"`                     // 首轮投递实际执行片数
	BizRedeliverySkipped         int     `json:"biz_redelivery_skipped"`           // 重投后按批次回查跳过片数
	BizSummary                   int64   `json:"biz_summary"`                      // 500
	BizDistinctKeys              int     `json:"biz_distinct_keys"`                // 500
	BizInserted                  int     `json:"biz_inserted"`                     // 500
	BizOverwritten               int     `json:"biz_overwritten"`                  // 100
	BizReconcileOK               bool    `json:"biz_reconcile_ok"`                 // 两批台账对账均 OK
}

// BizPipelineResult 是业务键版完整修复链路（键切分 + 批次台账 + 幂等汇总 + 重投）的回放结果。
type BizPipelineResult struct {
	Batch1Tasks       int
	Batch2Tasks       int
	TotalTasks        int
	Executed          int
	RedeliverySkipped int
	Summary           int64
	DistinctKeys      int
	Inserted          int
	Overwritten       int
	LedgerStates      int
	ReconcileOK       bool
}

// runBizPipeline 跑业务键版两批回放，并把每条队列消息再投递一次（at-least-once）。
func runBizPipeline(fx *Fixture) (BizPipelineResult, error) {
	led := NewLedger()
	sink := NewIdempotentSummary()
	runner := &Runner{
		Control: NewControl(),
		Ledger:  led,
		Handle: func(t ShardTask) error {
			for _, r := range t.Members {
				if _, err := sink.Upsert(r); err != nil {
					return err
				}
			}
			return nil
		},
	}
	b1, err := BizShardTasks(BatchFull1, fx.Base, FullKeySpec, BizBuckets)
	if err != nil {
		return BizPipelineResult{}, err
	}
	b2, err := BizShardTasks(BatchIncr2, fx.B2Scope, FullKeySpec, BizBuckets)
	if err != nil {
		return BizPipelineResult{}, err
	}
	all := append(append([]ShardTask{}, b1...), b2...)
	// 队列至少一次投递：所有分片消息重复入队/投递一遍。
	doubled := append(append([]ShardTask{}, all...), all...)
	rep, err := runner.Run(context.Background(), doubled)
	if err != nil {
		return BizPipelineResult{}, err
	}
	ins, ow := sink.Counts()
	rec1 := led.ReconcileBatch(BatchFull1, b1)
	rec2 := led.ReconcileBatch(BatchIncr2, b2)
	return BizPipelineResult{
		Batch1Tasks:       len(b1),
		Batch2Tasks:       len(b2),
		TotalTasks:        len(all),
		Executed:          len(rep.Executed),
		RedeliverySkipped: len(rep.SkippedDone),
		Summary:           sink.Total(),
		DistinctKeys:      sink.Len(),
		Inserted:          ins,
		Overwritten:       ow,
		LedgerStates:      len(led.ByBatch(BatchFull1)) + len(led.ByBatch(BatchIncr2)),
		ReconcileOK:       rec1.OK && rec2.OK,
	}, nil
}

// Headline 计算两版对照的全部头条数字。
func Headline(fx *Fixture) (HeadlineStats, error) {
	h := HeadlineStats{
		FirstBatchRows:        len(fx.Base),
		SecondBatchWindowRows: len(fx.B2Scope),
		ChunkRows:             FixtureChunk,
		OverlapRows:           len(fx.Overlap),
		UniqueBusinessRows:    len(UnionKeys(fx.B1RowTasks, fx.B2RowTasks)),
		TruthSummary:          fx.TruthSummary(),
	}
	h.DuplicateComputeRows = h.OverlapRows
	if h.FirstBatchRows > 0 {
		h.DuplicateRatioFirst = float64(h.DuplicateComputeRows) / float64(h.FirstBatchRows)
	}
	for _, t := range fx.AllRowTasks() {
		h.TotalDispatchedOccurrences += len(t.Members)
	}
	if h.TotalDispatchedOccurrences > 0 {
		h.RedundancyRatioDispatch = float64(h.DuplicateComputeRows) / float64(h.TotalDispatchedOccurrences)
	}

	// 现状行号版：朴素累加，无任何唯一约束。
	naive := &NaiveAccumulator{}
	for _, t := range fx.AllRowTasks() {
		for _, r := range t.Members {
			naive.Add(r)
		}
	}
	h.NaiveSummary, h.NaiveOccurrences = naive.Snapshot()
	if h.TruthSummary > 0 {
		h.NaiveInflationVsTruth = float64(h.NaiveSummary-h.TruthSummary) / float64(h.TruthSummary)
	}

	// 对照：同样的行号轨迹，但汇总侧有完整业务键唯一约束（隔离 L3 的作用）。
	rowIdem := NewIdempotentSummary()
	for _, t := range fx.AllRowTasks() {
		for _, r := range t.Members {
			if _, err := rowIdem.Upsert(r); err != nil {
				return h, err
			}
		}
	}
	h.RowWithBizIdempotencySummary = rowIdem.Total()
	h.RowIdemInserted, h.RowIdemOverwritten = rowIdem.Counts()

	// 题述极端最小例：同一条记录被两轮全量回填各算一次 -> 汇总 1 变 2（翻倍）。
	one := Record{TenantID: fixtureTenantA, BizDate: fixtureDateD1, BizID: "ord-00001", Metric: 1}
	minNaive := &NaiveAccumulator{}
	minNaive.Add(one)
	minNaive.Add(one)
	h.MinimalDoublingNaive, _ = minNaive.Snapshot()
	h.MinimalDoublingTruth = one.Metric

	// 修复版：业务键分片 + 批次台账回查 + 幂等汇总 + 重投去重。
	biz, err := runBizPipeline(fx)
	if err != nil {
		return h, err
	}
	h.BizBatch1Tasks = biz.Batch1Tasks
	h.BizBatch2Tasks = biz.Batch2Tasks
	h.BizTotalTasks = biz.TotalTasks
	h.BizExecuted = biz.Executed
	h.BizRedeliverySkipped = biz.RedeliverySkipped
	h.BizSummary = biz.Summary
	h.BizDistinctKeys = biz.DistinctKeys
	h.BizInserted = biz.Inserted
	h.BizOverwritten = biz.Overwritten
	h.BizReconcileOK = biz.ReconcileOK
	return h, nil
}

// PauseDemoStats 是暂停/恢复确定性演示的计数。
type PauseDemoStats struct {
	Tasks            int   `json:"tasks"`
	CallsWhilePaused int64 `json:"calls_while_paused"` // 暂停观察窗口内 Handle 调用数（必须为 1：首片已在途）
	TotalCalls       int64 `json:"total_calls"`        // 恢复后全部片执行完的调用数（= Tasks）
	Executed         int   `json:"executed"`
	SkippedDone      int   `json:"skipped_done"`
	Completed        bool  `json:"completed"`
}

// PauseDemo 用通道同步做无随机的暂停演示：第一片进入 Handle 后阻塞，
// 主线程确认首片已触库 → Pause → 放行首片；Runner 在第二片前的闸门停住，
// 观察 30ms 库调用数不增长；Resume 后跑完所有片。
func PauseDemo(taskCount int) PauseDemoStats {
	led := NewLedger()
	ctl := NewControl()
	var calls atomic.Int64
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	tasks := make([]ShardTask, taskCount)
	for i := range tasks {
		tasks[i] = ShardTask{
			BatchID:  "BF-PAUSE-DEMO",
			ShardKey: fmt.Sprintf("pause-demo:%02d", i),
			Kind:     "row",
			Members:  []Record{{TenantID: fixtureTenantA, BizDate: fixtureDateD1, BizID: fmt.Sprintf("ord-%05d", i+1), Metric: 1}},
		}
	}
	runner := &Runner{
		Control: ctl,
		Ledger:  led,
		Handle: func(t ShardTask) error {
			n := calls.Add(1)
			if n == 1 {
				close(firstEntered)
				<-releaseFirst
			}
			return nil
		},
	}
	var rep *RunReport
	errCh := make(chan error, 1)
	go func() {
		r, err := runner.Run(context.Background(), tasks)
		rep = r
		errCh <- err
	}()

	<-firstEntered
	ctl.Pause()
	close(releaseFirst)
	time.Sleep(30 * time.Millisecond) // 留出调度窗口，证明暂停期间没有新的库调用
	callsWhilePaused := calls.Load()
	ctl.Resume()
	err := <-errCh

	out := PauseDemoStats{
		Tasks:            taskCount,
		CallsWhilePaused: callsWhilePaused,
		TotalCalls:       calls.Load(),
		Completed:        err == nil && rep != nil,
	}
	if rep != nil {
		out.Executed = len(rep.Executed)
		out.SkippedDone = len(rep.SkippedDone)
	}
	return out
}

// LedgerDemoStats 是批次号回查的最小脚本演示。
type LedgerDemoStats struct {
	SameKeyDifferentBatchAllowed bool `json:"same_key_different_batch_allowed"`
	SameBatchDuplicateRejected   bool `json:"same_batch_duplicate_rejected"`
	CrossBatchLedgerRows         int  `json:"cross_batch_ledger_rows"`
	BizRedeliverySkipped         int  `json:"biz_redelivery_skipped"`
}

// LedgerDemo 验证台账唯一范围是 (批次号, 分片键) 而非分片键单列。
func LedgerDemo(fx *Fixture) (LedgerDemoStats, error) {
	led := NewLedger()
	const key = "gotask-bizshard:T_D_B:k8:b03"
	if _, err := led.Claim(BatchFull1, key); err != nil {
		return LedgerDemoStats{}, err
	}
	if err := led.MarkDone(BatchFull1, key, 50); err != nil {
		return LedgerDemoStats{}, err
	}
	_, errB2 := led.Claim(BatchIncr2, key) // 同一片键、不同批次：允许（台账唯一范围是二元组）
	sameBatchDup := false
	_, errDup := led.Claim(BatchFull1, key) // 同批次同片键重复领取：拒绝
	if errDup != nil && (errDup == ErrShardAlreadyDone || errDup == ErrShardInFlight) {
		sameBatchDup = true
	}
	biz, err := runBizPipeline(fx)
	if err != nil {
		return LedgerDemoStats{}, err
	}
	return LedgerDemoStats{
		SameKeyDifferentBatchAllowed: errB2 == nil,
		SameBatchDuplicateRejected:   sameBatchDup,
		CrossBatchLedgerRows:         len(led.ByBatch(BatchFull1)) + len(led.ByBatch(BatchIncr2)),
		BizRedeliverySkipped:         biz.RedeliverySkipped,
	}, nil
}

// Stats 是一次完整分析的机器可读结果（cmd/backfillstat -out 导出）。
type Stats struct {
	Scenario    ScenarioInfo    `json:"scenario"`
	Headline    HeadlineStats   `json:"headline"`
	Ablation    []AblationRow   `json:"ablation"`
	Drift       DriftStats      `json:"drift"`
	PauseDemo   PauseDemoStats  `json:"pause_demo"`
	LedgerDemo  LedgerDemoStats `json:"ledger_demo"`
	Conclusions []string        `json:"conclusions"`
}

// ScenarioInfo 记录标定口径。
type ScenarioInfo struct {
	Name        string `json:"name"`
	Tenants     int    `json:"tenants"`
	DatesT1     int    `json:"dates_t1"`
	IDsPerDate  int    `json:"ids_per_date"`
	BaseRows    int    `json:"base_rows"`
	GrownRows   int    `json:"grown_rows"`
	ChunkRows   int    `json:"chunk_rows"`
	BizBuckets  int    `json:"biz_buckets"`
	AnchorRatio string `json:"anchor_ratio"`
}

// BuildStats 构造全部分析结果（确定性；PauseDemo 含 30ms 观察窗）。
func BuildStats() (*Stats, error) {
	fx, err := DefaultFixture()
	if err != nil {
		return nil, err
	}
	h, err := Headline(fx)
	if err != nil {
		return nil, err
	}
	ld, err := LedgerDemo(fx)
	if err != nil {
		return nil, err
	}
	return &Stats{
		Scenario: ScenarioInfo{
			Name:        "两次回填分片边界重叠：行号版 vs 业务键版（确定性台账）",
			Tenants:     FixtureTenants,
			DatesT1:     FixtureDatesT1,
			IDsPerDate:  FixtureIDsPerDay,
			BaseRows:    len(fx.Base),
			GrownRows:   len(fx.Grown),
			ChunkRows:   FixtureChunk,
			BizBuckets:  BizBuckets,
			AnchorRatio: "overlap 100 / first batch 400 = 25%",
		},
		Headline:   h,
		Ablation:   Ablation(fx),
		Drift:      DriftDemo(fx),
		PauseDemo:  PauseDemo(6),
		LedgerDemo: ld,
		Conclusions: []string{
			"分片键必须是 (tenant_id, biz_date, biz_id) 的规范确定性投影：唯一且可复算。",
			"行号是位置量，增量追加/插入/重排后边界必然漂移；标准轨迹中重叠 100 条 = 首轮 400 条的 25%。",
			"完整业务键下两版对照：朴素汇总 600 vs 真值 500（虚高 20%）；业务键链路收敛为 500、0 重复。",
			"少一个字段即撞键：缺 tenant_id 冗余 200 条、缺 biz_date 冗余 300 条、缺 biz_id 冗余 392 条。",
			"队列分片以 (batch_id, shard_key) 为唯一约束并按批次号回查，重投每片跳过一次。",
			"回填经 Control 闸门在片间暂停，暂停期间 Handle 零调用，热更不压库。",
		},
	}, nil
}
