// Command backfillstat 把回填分片「按行号 vs 按业务键」两版对照、
// 字段缺失消融、增量漂移、批次回查与暂停演示的确定性结果打印成对照表，
// 并用 -out 导出机器可读 JSON（artifacts/backfill_stats.json）。
//
//	go run ./cmd/backfillstat
//	go run ./cmd/backfillstat -out artifacts/backfill_stats.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"gotask/internal/backfill"
)

func main() {
	outPath := flag.String("out", "", "把全量统计结果写入该 JSON 文件")
	flag.Parse()

	stats, err := backfill.BuildStats()
	if err != nil {
		fmt.Fprintln(os.Stderr, "backfillstat 构造失败:", err)
		os.Exit(1)
	}

	fmt.Print(FormatText(stats))

	if *outPath != "" {
		b, err := json.MarshalIndent(stats, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "JSON 编码失败:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*outPath, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写 JSON 失败:", err)
			os.Exit(1)
		}
		fmt.Printf("\n[ok] 机器可读结果已写入 %s\n", *outPath)
	}
}

// FormatText 渲染全部对照表。
func FormatText(s *backfill.Stats) string {
	var b []byte
	w := tabwriter.NewWriter(&byteBuffer{&b}, 0, 2, 2, ' ', 0)

	h := s.Headline
	fmt.Fprintln(w, "== 回填分片边界重叠：按行号 vs 按业务键（确定性台账） ==")
	fmt.Fprintf(w, "台账: 租户%d × T1业务日%d × 每业务日%d条 = 首轮%d条；T2 新增业务日 %d 条 -> %d 条\n",
		s.Scenario.Tenants, s.Scenario.DatesT1, s.Scenario.IDsPerDate,
		s.Scenario.BaseRows, s.Scenario.GrownRows-s.Scenario.BaseRows, s.Scenario.GrownRows)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "指标\t按行号切分(事故现状)\t按业务键+台账+幂等(修复)")
	fmt.Fprintf(w, "首轮批 B1 条数\t%d\t%d 桶片\n", h.FirstBatchRows, h.BizBatch1Tasks)
	fmt.Fprintf(w, "二轮窗口 B2 条数\t%d\t%d 桶片\n", h.SecondBatchWindowRows, h.BizBatch2Tasks)
	fmt.Fprintf(w, "两轮边界重叠条数\t%d\t0(业务键稳定; 重叠由幂等汇总收敛)\n", h.OverlapRows)
	fmt.Fprintf(w, "重复计算条数\t%d\t0\n", h.DuplicateComputeRows)
	fmt.Fprintf(w, "重复计算占比(重叠/首轮)\t%.2f%%\t0.00%%\n", 100*h.DuplicateRatioFirst)
	fmt.Fprintf(w, "累计派发处理条数\t%d\t%d 任务(重投后执行%d/跳过%d)\n",
		h.TotalDispatchedOccurrences, h.BizTotalTasks, h.BizExecuted, h.BizRedeliverySkipped)
	fmt.Fprintf(w, "轨迹并集真实条数/汇总\t%d / %d\t%d / %d\n",
		h.UniqueBusinessRows, h.TruthSummary, h.BizDistinctKeys, h.BizSummary)
	fmt.Fprintf(w, "朴素汇总(无唯一约束)\t%d\t—\n", h.NaiveSummary)
	fmt.Fprintf(w, "汇总相对真值偏差\t%+.2f%%\t0.00%%\n", 100*h.NaiveInflationVsTruth)
	fmt.Fprintf(w, "对照:行号轨迹+业务键幂等汇总\t—\t%d(插入%d/覆盖%d)\n",
		h.RowWithBizIdempotencySummary, h.RowIdemInserted, h.RowIdemOverwritten)
	fmt.Fprintf(w, "最小例(1条两轮全重叠)汇总\t%d(翻倍)\t%d\n",
		h.MinimalDoublingNaive, h.MinimalDoublingTruth)
	fmt.Fprintf(w, "两批台账对账 OK\t—\t%v\n", h.BizReconcileOK)
	fmt.Fprintln(w)

	fmt.Fprintln(w, "== 分片键字段缺失消融（400 条台账，同一份有序流） ==")
	fmt.Fprintln(w, "候选键\t键值数\t冗余/撞键条数\t冗余率\t撞键组\tUpsert收敛行\t误并覆盖\t丢失身份\t收敛SUM")
	for _, r := range s.Ablation {
		fmt.Fprintf(w, "%s\t%d\t%d\t%.2f%%\t%d\t%d\t%d\t%d\t%d\n",
			r.Spec, r.DistinctKeys, r.RedundantRows, 100*r.RedundantRatio,
			r.CollisionKeyGroups, r.RowsAfterUpsert, r.CrossIdentityOverwrite,
			r.LostIdentities, r.SumAfterUpsert)
	}
	fmt.Fprintln(w)

	d := s.Drift
	fmt.Fprintln(w, "== 增量增长漂移核对（行号窗口 [30,59]，位置40插入20条迟到记录） ==")
	fmt.Fprintf(w, "S1窗口 %d 条 / S2同位置窗口 %d 条 / 业务键交集 %d / 被挤出 %d / 新插入 %d\n",
		d.S1WindowRecords, d.S2WindowRecords, d.WindowIntersection,
		d.S1WindowDisplaced, d.S2WindowInserted)
	fmt.Fprintf(w, "行号窗口含义稳定(交集==窗口大小): %v  -> 只按行号切在增量场景必然重叠/错位\n",
		d.RowWindowMeaningStable)
	fmt.Fprintf(w, "业务键桶映射顺序无关: %v；跨增长稳定: %v；独立重算一致: %v\n",
		d.BizOrderIndependent, d.BizStableAcrossGrowth, d.BizRecomputeFromScratch)
	fmt.Fprintln(w)

	l := s.LedgerDemo
	fmt.Fprintln(w, "== 队列分片按批次号回查 ==")
	fmt.Fprintf(w, "同一 ShardKey 跨 B1/B2 两批次允许各登记一行: %v\n", l.SameKeyDifferentBatchAllowed)
	fmt.Fprintf(w, "同批次同 ShardKey 重复领取被唯一约束拒绝: %v\n", l.SameBatchDuplicateRejected)
	fmt.Fprintf(w, "台账跨批状态行数: %d；业务版回放重投消息被回查跳过: %d 片\n",
		l.CrossBatchLedgerRows, l.BizRedeliverySkipped)
	fmt.Fprintln(w)

	p := s.PauseDemo
	fmt.Fprintln(w, "== 分批回填暂停（热更期间不压库） ==")
	fmt.Fprintf(w, "任务数 %d；暂停观察窗内 Handle 调用 %d（首片在途）；恢复后总调用 %d；执行 %d 片；完成=%v\n",
		p.Tasks, p.CallsWhilePaused, p.TotalCalls, p.Executed, p.Completed)
	fmt.Fprintln(w)

	fmt.Fprintln(w, "== 结论 ==")
	for i, c := range s.Conclusions {
		fmt.Fprintf(w, "%d. %s\n", i+1, c)
	}
	w.Flush()
	return string(b)
}

// byteBuffer 让 tabwriter 直接写入一个 []byte 缓冲。
type byteBuffer struct{ b *[]byte }

func (w *byteBuffer) Write(p []byte) (int, error) {
	*w.b = append(*w.b, p...)
	return len(p), nil
}
