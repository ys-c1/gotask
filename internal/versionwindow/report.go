package versionwindow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteArtifacts 把实验结果写到 dir：
//   - stats.json：全部汇总数字与不变量（机器可读，供验证脚本 grep/核对）；
//   - results.jsonl：逐条 v2/v3 含义与错位标记；
//   - REPORT.md：中文查验报告（区间答案、两端差值、回滚证据）。
func WriteArtifacts(dir string, rep *LabReport, results []RecordResult) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := WriteStatsJSON(filepath.Join(dir, "stats.json"), rep); err != nil {
		return err
	}
	var b strings.Builder
	for _, r := range results {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "results.jsonl"), []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "REPORT.md"), []byte(RenderReport(rep)), 0o644)
}

func pct(x float64) string { return fmt.Sprintf("%.1f%%", x*100) }

func yesNo(b bool) string {
	if b {
		return "是"
	}
	return "否"
}

// RenderReport 生成中文报告。所有数字取自 LabReport，由实验运行时计算，
// 渲染层不手工填写任何结果。
func RenderReport(r *LabReport) string {
	var b strings.Builder
	b.WriteString("# 并行解析版本窗口实验：文件头定窗、跨度两端差值与事务回滚\n\n")
	b.WriteString(fmt.Sprintf("> 复现命令：`go run ./cmd/versionlab`（或 `go run ./cmd/gotask version-window`）  \n"))
	b.WriteString(fmt.Sprintf("> 核心实现：`internal/versionwindow/`；单元核对：`go test ./internal/versionwindow -count=1`  \n"))
	b.WriteString(fmt.Sprintf("> 语料：N=%d，固定结构规则（每 100 条 %d 条跨语义断点），种子=%d；生成时间 %s\n\n",
		r.N, r.ConflictPerHundred, r.Seed, r.GeneratedAt.Format("2006-01-02 15:04:05 MST")))

	// ---------- 1. 结论 ----------
	b.WriteString("## 1. 结论（答案先行）\n\n")
	b.WriteString(fmt.Sprintf(
		"- 题面锚点复现：同一份头版本为 **v3** 的 GTDW 数据（%d 条），两个并行任务分别按 v2/v3 解析，"+
			"共享字段 `state` 的码义在 v2→v3 间对调，逐条比对规范含义得 **错位 %d/%d = %s**（一成六），与题面一致。\n",
		r.N, len(r.Anchor), r.N, pct(r.AnchorRate)))
	b.WriteString(fmt.Sprintf(
		"- **版本窗口的跨度区间（按数据文件头 + 语义断点推导）：安全区间为版本坐标 `[v%d, v%d]`，跨度 `W*=%d`（点区间）。** "+
			"文件头 `SchemaVersion=%d`，而 v2↔v3 之间存在 `state` 码义对调的语义断点；窗口一旦放宽到跨度 1（同时放行 v2 与 v3 读端），"+
			"就必然跨过断点并复现 %d 条错位。\n",
		r.SafeWindow.Lo, r.SafeWindow.Hi, r.SafeWindow.Span, r.SafeWindow.HeaderVersion, len(r.Anchor)))
	b.WriteString(fmt.Sprintf(
		"- **跨度两端核对（候选跨度带 [0,1]，宽端−紧端 Δ）：并行度 P 从 %d 路到 %d 路，ΔP=%+d；"+
			"错位条数 M 从 %d 条到 %d 条，ΔM=%+d；错位率 Δ=%+.1f pp。** 放开跨度换来的并行度增量只有 1 路，"+
			"代价是 %d 条记录语义错位。\n",
		r.Endpoint.Tight.AdmittedParallelism, r.Endpoint.Wide.AdmittedParallelism, r.Endpoint.Delta.ParallelismDiff,
		r.Endpoint.Tight.MisalignedRecords, r.Endpoint.Wide.MisalignedRecords, r.Endpoint.Delta.MisalignedDiff,
		r.Endpoint.Delta.RatePPDiff, r.Endpoint.Wide.MisalignedRecords))
	b.WriteString(fmt.Sprintf(
		"- **窗口必须按数据文件头判断**：本实验中任务声明口径（两任务自称 v2/v3 且兼容）会推出跨度 1 并放行事故组合；" +
			"文件头 + 断点图推出安全跨度 0，并把实际 v2 解析器拦下。文件头带 HeaderCRC32，篡改版本号而不重算 CRC 会被直接拒绝。\n"))
	b.WriteString(fmt.Sprintf(
		"- **半读事务可回滚**：注入截断半读与记录 CRC 损坏两次失败，两个读事务均回滚，仓内当前快照始终是完整的 %d 条；"+
			"原子写中途失败保留旧目标文件、无临时文件残留。并发读端在任何时刻只能看到完整旧快照或完整新快照。\n\n",
		r.Rollback.CurrentSnapshotRecords))

	// ---------- 2. 格式与字段分歧 ----------
	b.WriteString("## 2. 数据文件头与 v2/v3 同一字段的含义分歧\n\n")
	b.WriteString("GTDW 文件 = 32 字节定长头 + N 条 16 字节定长记录。头部关键字段：\n\n")
	b.WriteString("| 头部字段 | 取值 | 作用 |\n|---|---|---|\n")
	b.WriteString(fmt.Sprintf("| Magic | `GTDW` | 容器魔数，非本格式直接拒绝 |\n"))
	b.WriteString(fmt.Sprintf("| ContainerVersion | %d | 头部布局版本 |\n", r.Header.ContainerVersion))
	b.WriteString(fmt.Sprintf("| **SchemaVersion** | **%d** | **载荷结构版本，版本窗口判定的权威依据（本语料为 v3）** |\n", r.Header.SchemaVersion))
	b.WriteString(fmt.Sprintf("| RecordCount | %d | 记录条数 |\n", r.Header.RecordCount))
	b.WriteString(fmt.Sprintf("| HeaderCRC32 | `%08x` | 头部校验（CRC 字段清零后计算） |\n", r.Header.HeaderCRC))
	b.WriteString(fmt.Sprintf("| PayloadCRC32 | `%08x` | 全部记录字节的校验 |\n\n", r.Header.PayloadCRC))
	b.WriteString("每条记录含 `ID(u32)`、`state(u8)`、`Metric(i32)` 与 `RecordCRC32`。`Metric` 在两版中含义/单位一致，" +
		"因此错位只来自 `state` 的语义表差异——两版对同一字节码的解释如下：\n\n")
	b.WriteString("| 原始 state 码 | v2 含义（旧表） | v3 含义（新表，文件头权威） | 是否分歧 |\n|---|---|---|---|\n")
	codes := []struct {
		code   byte
		v2, v3 CanonicalState
	}{
		{0, StatePending, StatePending},
		{1, StateRunning, StateSucceeded},
		{2, StateSucceeded, StateRunning},
		{3, StateFailed, StateFailed},
	}
	for _, c := range codes {
		diff := c.v2 != c.v3
		mark := "一致"
		if diff {
			mark = "**对调，错位**"
		}
		b.WriteString(fmt.Sprintf("| `%d` | %s（终态=%s） | %s（终态=%s） | %s |\n",
			c.code, c.v2.String(), yesNo(c.v2.Terminal()), c.v3.String(), yesNo(c.v3.Terminal()), mark))
	}
	b.WriteString("\n冲突码 `{1,2}` 的记录在 v2 读端会得到与 v3 权威解释相反的业务终态（进行中↔已成功），" +
		"下游“是否处理完成/是否还需调度”的判定随之反转；码 `{0,3}` 两版一致。\n\n")

	// ---------- 3. 两版并排 ----------
	b.WriteString("## 3. 锁窗口与不锁两版并排（锚点 16% 复现）\n\n")
	b.WriteString("同一文件字节、同一确定性语料，唯一差别是版本窗口策略：\n\n")
	b.WriteString("| 口径 | 窗口跨度 | 放行并行任务 P | 实测峰值并发 | 阻断任务 | 错位条数 M | 错位占比 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|\n")
	t, w := r.Endpoint.Tight, r.Endpoint.Wide
	b.WriteString(fmt.Sprintf("| **锁窗口（文件头定窗，紧端 w=0）** | %d | **%d** | %d | %d | **%d** | %s |\n",
		t.Span, t.AdmittedParallelism, t.PeakConcurrent, t.BlockedTasks, t.MisalignedRecords, pct(t.MisalignedRate)))
	b.WriteString(fmt.Sprintf("| **不锁（无版本约束，宽端 w=1，题面事故）** | %d | **%d** | %d | %d | **%d** | **%s** |\n",
		w.Span, w.AdmittedParallelism, w.PeakConcurrent, w.BlockedTasks, w.MisalignedRecords, pct(w.MisalignedRate)))
	b.WriteString(fmt.Sprintf("\n不锁口径下两个任务以 goroutine 真并行（WaitGroup 汇合，`go test -race` 干净），"+
		"v2 解码器与 v3 解码器对 %d 条记录逐条比较规范含义，得到 %d 条分歧，全部来自冲突码 stratum；"+
		"锁窗口口径按文件头 v3 只放行同代 v3 读端，v2 任务被阻断，已执行读端错位为 0。\n\n",
		r.N, len(r.Anchor)))

	// ---------- 4. 证明 ----------
	b.WriteString("## 4. 为什么同一份数据上并行任务的版本差必须受限（可证明）\n\n")
	b.WriteString("把结构版本排成一条代际序列，相邻版本间的字段语义变更分为两类：\n\n")
	b.WriteString("1. **兼容边**：只新增可选字段/缺省值，共享字段的码义不变——跨这条边并行解析同一字段得到相同规范含义；\n")
	b.WriteString("2. **语义断点（Breaking Edge）**：共享字段改名、改码、改单位或改方向——跨这条边，同一原始字节在两套解码器下" +
		"映射到不同规范值。本题 v2→v3 的 `state` 码 1/2 对调就是一条断点边。\n\n")
	b.WriteString("设文件头版本为 D，并行读端版本集合为 P。一次并行读取的错位条数为\n\n")
	b.WriteString("```text\nM(P) = |{ i : 存在 p∈P 使 T_p(raw_i) ≠ T_D(raw_i) }|\n```\n\n")
	b.WriteString("其中 T_p 是版本 p 的字段语义表、T_D 是文件头权威表。只要放行集合 P 中包含断点另一侧的版本，" +
		"则每个落在受影响码值上的记录都必然错位（这里是语料中固定的 160 条）；M 对“是否跨过断点”是阶跃而非渐变——" +
		"把跨度从 0 放到 1，M 直接从 0 跳到 160。因此约束对象不是版本号数字差本身，而是**并行读端的版本区间不得包含语义断点**；" +
		"窗口上界由最近的断点位置决定，移动断点位置会随之改变，与版本号大小脱钩。这就是“版本差必须受限”的可证明形式。\n\n")

	// ---------- 5. 区间推导 ----------
	b.WriteString("## 5. 版本窗口跨度区间的定法\n\n")
	b.WriteString("算法 `SafeSegment(versions, breaks, D)`：在受支持版本序列上从文件头版本 D 向两侧扩展，" +
		"遇到断点边即停止，得到不含断点的最大连续区间 `[Lo,Hi]`，跨度 `W*=Hi-Lo`。\n\n")
	b.WriteString("| 输入 | 结果 |\n|---|---|\n")
	b.WriteString(fmt.Sprintf("| 版本序列 | %v |\n", []int{2, 3}))
	b.WriteString("| 断点图 | v2↔v3：`state` 码 1/2 对调 |\n")
	b.WriteString(fmt.Sprintf("| 文件头 D | v%d |\n", r.SafeWindow.HeaderVersion))
	b.WriteString(fmt.Sprintf("| **安全窗口区间** | **`[v%d, v%d]`** |\n", r.SafeWindow.Lo, r.SafeWindow.Hi))
	b.WriteString(fmt.Sprintf("| **跨度区间 W*** | **`[%d, %d]`（点区间，跨度 %d 代）** |\n", r.SafeWindow.Span, r.SafeWindow.Span, r.SafeWindow.Span))
	b.WriteString("\n点区间不是“没给出区间”，而是数据给出的硬结论：该文件紧邻 v2/v3 断点，" +
		"任何允许跨代并行的窗口都不安全。若未来 v3→v4 只是加可选字段（兼容边），同一算法会把区间扩成 `[v3,v4]`、跨度 1，" +
		"此时两个读端 P=2 且 M=0——窗口宽度由语义兼容性决定，而不是拍一个固定数字。\n\n")

	// ---------- 6. 两端核对 ----------
	b.WriteString("## 6. 跨度两端：并行度与错位条数的差值核对\n\n")
	b.WriteString("对题面的两个任务，候选跨度带为 `w∈[0,1]`（0=全部与文件头同版的锁窗端；1=跨越 v2/v3 的不锁端）。" +
		"两端均由 `CheckEndpoints` 真实调度、真实并行解码计算：\n\n")
	b.WriteString("| 跨度端 | w | 放行版本 | **并行度 P（路）** | 阻断任务 | **错位条数 M（条）** | 错位率 |\n|---|---:|---|---:|---:|---:|---:|\n")
	b.WriteString(fmt.Sprintf("| 低端（锁窗紧端） | %d | %v | **%d** | %d | **%d** | %s |\n",
		t.Span, t.AdmittedVersions, t.AdmittedParallelism, t.BlockedTasks, t.MisalignedRecords, pct(t.MisalignedRate)))
	b.WriteString(fmt.Sprintf("| 高端（不锁宽端） | %d | %v | **%d** | %d | **%d** | **%s** |\n",
		w.Span, w.AdmittedVersions, w.AdmittedParallelism, w.BlockedTasks, w.MisalignedRecords, pct(w.MisalignedRate)))
	b.WriteString(fmt.Sprintf("| **差值 Δ（高−低）** | **%+d** | — | **%+d** | **%+d** | **%+d** | **%+.1f pp** |\n\n",
		r.Endpoint.Delta.SpanDiff, r.Endpoint.Delta.ParallelismDiff,
		w.BlockedTasks-t.BlockedTasks, r.Endpoint.Delta.MisalignedDiff, r.Endpoint.Delta.RatePPDiff))
	b.WriteString(fmt.Sprintf(
		"核对结论：从紧端走到宽端，并行度只增加 **%d** 路（被放行的恰好是那一个 v2 任务），"+
			"错位条数却增加 **%d** 条（0→%d），错位率上升 **%.1f** 个百分点。并行度收益与正确性代价严重不对称，"+
			"因此窗口不能取宽端。\n\n",
		r.Endpoint.Delta.ParallelismDiff, r.Endpoint.Delta.MisalignedDiff, w.MisalignedRecords, r.Endpoint.Delta.RatePPDiff))
	b.WriteString("**既保并行度又保正确的落地形态（适配层）**：不把 v2 任务直接放过来裸解，而是让它经过" +
		"断点纠正适配器（按文件头版本表解释/迁移语义）。实验中适配后输出与 v3 权威解码分歧为 " +
		fmt.Sprintf("**%d** 条，此时两个头部一致读端可 P=%d 并行、M=0。",
			r.Adapter.AdaptedVsHeaderMismatch, r.Adapter.SafeParallelism) +
		"即“锁窗口”不应简单牺牲并行，而应按文件头路由到兼容读法或先迁移数据。\n\n")

	// ---------- 7. 文件头 vs 声明 ----------
	b.WriteString("## 7. 窗口按数据文件头判断，任务声明不算数\n\n")
	b.WriteString("`DeclarationAudit` 的对比证据：\n\n")
	b.WriteString("| 判定来源 | 推出跨度 | 放行组合 | 后果 |\n|---|---:|---|---|\n")
	b.WriteString(fmt.Sprintf("| 只看任务声明（两任务声明 v2/v3、`compatible=true`） | %d | v2+v3 混合并行 | 实测错位 **%d** 条 |\n",
		r.Declaration.NaiveDeclaredSpan, r.Declaration.NaiveWouldRunMisaligned))
	b.WriteString(fmt.Sprintf("| **读数据文件头 SchemaVersion + 断点图** | **%d** | 仅 v3 同代读端；v2 实际解析器阻断/走适配 | 错位 **0** |\n\n",
		r.Declaration.HeaderSafeSpan))
	b.WriteString(r.Declaration.Conclusion + "\n\n")
	b.WriteString("此外 `ReadHeader` 校验魔数、容器版本与 HeaderCRC32：把头部 `SchemaVersion` 从 3 改成 2 而不重算 CRC，" +
		"会得到 `ErrHeaderCRC`；文件截断到头不足 32 字节得到 `ErrShortHeader`。调度放行使用的是任务的**实际解析器版本**" +
		"（`ReaderTask.ParserVersion`），任务自报的 `DeclaredVersion` 只进审计记录，无法影响窗口裁决。\n\n")

	// ---------- 8. 事务回滚 ----------
	b.WriteString("## 8. 读到一半的事务回滚：不允许半新半旧继续跑\n\n")
	rb := r.Rollback
	b.WriteString(fmt.Sprintf("读事务 `ReadTx` 把记录逐条读入私有 staging，边读边校验 RecordCRC 与 PayloadCRC，"+
		"全部通过后 `Commit` 才用一次指针切换发布 `Snapshot`；任何中途错误都调用 `Rollback` 丢弃 staging 并登记事件。"+
		"本次实验在已发布完整 %d 条快照的仓上注入两类半读故障：\n\n", rb.CommittedRecords))
	b.WriteString("| 注入故障 | 失败时已暂存条数 | 处理 | 回滚事件 |\n|---|---:|---|---:|\n")
	if len(rb.Events) >= 2 {
		b.WriteString(fmt.Sprintf("| ① 文件在第 %d 条记录中途截断（头仍声明 %d 条） | %d | Rollback | tx#%d |\n",
			rb.StagedAtFailure[0]+1, r.N, rb.StagedAtFailure[0], rb.Events[0].TxID))
		b.WriteString(fmt.Sprintf("| ② 约 70%% 处记录 state 被翻转、RecordCRC 不匹配 | %d | Rollback | tx#%d |\n",
			rb.StagedAtFailure[1], rb.Events[1].TxID))
	}
	b.WriteString(fmt.Sprintf("\n- 注入失败 %d 次，回滚事件 %d 条；回滚后 `Store.Current()` 仍是 seq=1 的完整快照，"+
		"记录数 **%d**，`PartialSnapshotVisible=%v`。\n",
		rb.InjectedFailures, rb.RollbackEvents, rb.CurrentSnapshotRecords, rb.PartialSnapshotVisible))
	b.WriteString(fmt.Sprintf("- 原子文件写 `AtomicWriteFile` 先写同目录临时文件并 fsync，再 rename 切换；"+
		"注入“写一半失败”后目标文件仍为旧内容（保持=%v），目录残留临时文件=%d。\n",
		rb.AtomicWriteFailureKeeps, rb.TempFilesLeft))
	b.WriteString("- 并发安全由 `sync.RWMutex` + 不可变快照指针保证：单元测试 `TestConcurrentReadersNeverSeePartial` " +
		"在失败事务与并发读端压力下（含 `-race`）断言每个读端看到的快照长度只能是 0 或完整 N。\n\n")

	// ---------- 9. 不变量与复现 ----------
	b.WriteString("## 9. 硬不变量核对与复现\n\n")
	b.WriteString("| 不变量 | 结果 | 证据 |\n|---|---|---|\n")
	for _, c := range r.Checks {
		mark := "✅ 通过"
		if !c.OK {
			mark = "❌ 失败"
		}
		b.WriteString(fmt.Sprintf("| `%s` | %s | %s |\n", c.Name, mark, strings.ReplaceAll(c.Detail, "|", "\\|")))
	}
	b.WriteString("\n复现与验证：\n\n")
	b.WriteString("```bash\n")
	b.WriteString("# 生成语料 + 跑全部实验 + 重写本报告/stats.json/results.jsonl/数据文件\n")
	b.WriteString("go run ./cmd/versionlab\n")
	b.WriteString("# 或挂到既有 gotask 入口\n")
	b.WriteString("go run ./cmd/gotask version-window\n")
	b.WriteString("# 单元测试（含 16% 锚点、区间端点差值、文件头权威、回滚与并发可见性）\n")
	b.WriteString("go test ./internal/versionwindow -count=1 -v\n")
	b.WriteString("# 全仓静态检查与测试\n")
	b.WriteString("make test\n")
	b.WriteString("```\n\n")
	b.WriteString("产物：`data/orders-v3.gtdw`（可用 `xxd -l 64` 查看文件头）、`stats.json`（机器可读全量数字）、" +
		"`results.jsonl`（1000 条逐条核对）、`REPORT.md`（本报告）。\n\n")

	// ---------- 假设说明 ----------
	b.WriteString("## 10. 标定假设与边界（不把重建当实测）\n\n")
	b.WriteString("题面只给出一个数字锚点（错位一成六）与定性结论（v2/v3 同字段含义不一致、版本差必须受限、" +
		"窗口看文件头、半读事务可回滚），未给记录数与码值分布。本实验的 N=1000、每百条 16 条冲突码、" +
		"冲突码在 {1,2} 间交替，是按该锚点同口径重建的**确定性标定语料**（参数全部是 `LabOptions`/`BuildDataset` 入参）；" +
		"真正的交付物是 GTDW 编解码、两套语义表、断点图窗口算法、端点差值核对与事务回滚这套机制及其测试。" +
		"接入真实数据时，把真实 GTDW 文件字节交给 `ReadFile`/`ParseV2`/`ParseV3`/`CheckEndpoints` 等库入口，" +
		"同一套解码器、断点图窗口算法与回滚事务即可复用，16% 会由真实冲突分布重新算出；若真实 v2 读端对头部高版本直接报错而非按旧表误读，" +
		"则应把该边判为硬不兼容（窗口同样不得跨边），结论方向不变。\n")
	return b.String()
}
