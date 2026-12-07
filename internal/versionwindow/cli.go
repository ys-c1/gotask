package versionwindow

import (
	"flag"
	"fmt"
	"os"
)

// CLI 是版本窗口实验台的命令行入口，供 cmd/versionlab 与
// `go run ./cmd/gotask version-window` 共用。返回进程退出码。
func CLI(args []string) int {
	fs := flag.NewFlagSet("versionlab", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	outDir := fs.String("outdir", "artifacts/version-window", "报告与数据产物输出目录")
	n := fs.Int("n", DefaultCorpusSize, "确定性语料条数（默认 1000）")
	conflict := fs.Int("conflict-per-hundred", DefaultConflictPerHundred,
		"每百条中跨 v2/v3 语义断点的记录数（默认 16 => 16% 锚点）")
	seed := fs.Int64("seed", DefaultSeed, "语料种子（结构由下标规则决定，保留给扩展随机字段）")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	rep, _, err := RunLab(LabOptions{
		N:                  *n,
		ConflictPerHundred: *conflict,
		Seed:               *seed,
		OutDir:             *outDir,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "versionlab 运行失败：", err)
		return 1
	}

	fmt.Println("=== 并行解析版本窗口实验 ===")
	fmt.Printf("语料：N=%d，跨语义断点记录=%d，v2/v3 错位=%d (%.1f%%)\n",
		rep.N, rep.ConflictCount, len(rep.Anchor), rep.AnchorRate*100)
	fmt.Printf("文件头：SchemaVersion=v%d，HeaderCRC=%08x，PayloadCRC=%08x\n",
		rep.Header.SchemaVersion, rep.Header.HeaderCRC, rep.Header.PayloadCRC)
	fmt.Printf("安全版本窗口：[v%d, v%d]，跨度 W*=%d（跨 v2↔v3 断点=%v）\n",
		rep.SafeWindow.Lo, rep.SafeWindow.Hi, rep.SafeWindow.Span, rep.SafeWindow.CrossesBreak)
	t, w := rep.Endpoint.Tight, rep.Endpoint.Wide
	fmt.Printf("跨度两端：紧端 w=%d P=%d M=%d(%.1f%%) | 宽端 w=%d P=%d M=%d(%.1f%%)\n",
		t.Span, t.AdmittedParallelism, t.MisalignedRecords, t.MisalignedRate*100,
		w.Span, w.AdmittedParallelism, w.MisalignedRecords, w.MisalignedRate*100)
	d := rep.Endpoint.Delta
	fmt.Printf("差值 Δ(宽-紧)：并行度 %+d 路，错位条数 %+d 条，错位率 %+.1f pp\n",
		d.ParallelismDiff, d.MisalignedDiff, d.RatePPDiff)
	fmt.Printf("声明口径：声明跨度=%d 会放行事故组合（%d 错位）；文件头口径安全跨度=%d\n",
		rep.Declaration.NaiveDeclaredSpan, rep.Declaration.NaiveWouldRunMisaligned, rep.Declaration.HeaderSafeSpan)
	fmt.Printf("适配层：适配后与 v3 权威分歧=%d 条，安全并行度 P=%d\n",
		rep.Adapter.AdaptedVsHeaderMismatch, rep.Adapter.SafeParallelism)
	rb := rep.Rollback
	fmt.Printf("事务回滚：注入失败=%d，回滚事件=%d，当前快照完整记录=%d，半新半旧可见=%v；原子写失败保旧=%v，残留临时文件=%d\n",
		rb.InjectedFailures, rb.RollbackEvents, rb.CurrentSnapshotRecords, rb.PartialSnapshotVisible,
		rb.AtomicWriteFailureKeeps, rb.TempFilesLeft)

	failed := 0
	for _, c := range rep.Checks {
		tag := "PASS"
		if !c.OK {
			tag = "FAIL"
			failed++
		}
		fmt.Printf("  [%s] %-32s %s\n", tag, c.Name, c.Detail)
	}
	fmt.Printf("产物目录：%s（REPORT.md / stats.json / results.jsonl / data/%s）\n",
		*outDir, CorpusFileName)
	if !rep.AllOK() || failed > 0 {
		fmt.Fprintln(os.Stderr, "存在未通过的硬不变量")
		return 1
	}
	fmt.Println("全部硬不变量通过。")
	return 0
}
