package versionwindow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// LabOptions 是版本窗口实验台参数。
type LabOptions struct {
	N                  int
	ConflictPerHundred int
	Seed               int64
	OutDir             string // 非空时写出数据文件与报告产物
	Now                time.Time
}

// Check 是一条硬不变量核对结果（报告与退出码都以此为准）。
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// RecordResult 是 results.jsonl 的逐条核对行。
type RecordResult struct {
	Index      int    `json:"index"`
	ID         uint32 `json:"id"`
	RawState   byte   `json:"raw_state"`
	V2Meaning  string `json:"v2_meaning"`
	V3Meaning  string `json:"v3_meaning"`
	Misaligned bool   `json:"misaligned"`
}

// DeclarationAudit 记录“只看任务声明”与“按文件头判断”的对比证据。
type DeclarationAudit struct {
	TaskDeclarations         []TaskDecl `json:"task_declarations"`
	NaiveDeclaredSpan        int        `json:"naive_declared_span"`
	NaiveTrustsCompatibility bool       `json:"naive_trusts_declared_compatibility"`
	NaiveWouldRunMisaligned  int        `json:"naive_would_run_misaligned_records"`
	HeaderSafeSpan           int        `json:"header_safe_span"`
	HeaderBlocksParser       int        `json:"header_blocks_parser_version"`
	Conclusion               string     `json:"conclusion"`
}

// TaskDecl 是任务自报的版本声明（不可作为窗口依据）。
type TaskDecl struct {
	Name                string `json:"name"`
	DeclaredVersion     int    `json:"declared_version"`
	DeclaresCompatible  bool   `json:"declares_compatible"`
	ActualParserVersion int    `json:"actual_parser_version"`
}

// RollbackReport 是事务回滚实验结果。
type RollbackReport struct {
	PublishedSnapshots      int             `json:"published_snapshots"`
	CommittedRecords        int             `json:"committed_records"`
	InjectedFailures        int             `json:"injected_failures"`
	RollbackEvents          int             `json:"rollback_events"`
	StagedAtFailure         []int           `json:"staged_records_at_failure"`
	CurrentSnapshotRecords  int             `json:"current_snapshot_records"`
	PartialSnapshotVisible  bool            `json:"partial_snapshot_visible"`
	AtomicWriteFailureKeeps bool            `json:"atomic_write_failure_keeps_target"`
	TempFilesLeft           int             `json:"temp_files_left"`
	Events                  []RollbackEvent `json:"events"`
}

// AdapterReport 是语义适配层的核对结果。
type AdapterReport struct {
	AdaptedVsHeaderMismatch int `json:"adapted_vs_header_mismatch"`
	SafeParallelism         int `json:"safe_parallelism_with_adapter"`
}

// LabReport 是一次完整实验的全部数字（stats.json 的内容）。
type LabReport struct {
	GeneratedAt        time.Time        `json:"generated_at"`
	Seed               int64            `json:"seed"`
	N                  int              `json:"n"`
	ConflictPerHundred int              `json:"conflict_per_hundred"`
	ConflictCount      int              `json:"conflict_records"`
	AnchorRate         float64          `json:"anchor_misalignment_rate"`
	DataFile           string           `json:"data_file"`
	Header             Header           `json:"header"`
	BreakMap           []BreakEdge      `json:"break_map"`
	Anchor             []Mismatch       `json:"anchor_mismatches,omitempty"`
	Endpoint           *EndpointCheck   `json:"endpoint_check"`
	SafeWindow         SafeWindow       `json:"safe_window"`
	Declaration        DeclarationAudit `json:"declaration_audit"`
	Adapter            AdapterReport    `json:"adapter"`
	Rollback           RollbackReport   `json:"rollback"`
	Checks             []Check          `json:"checks"`
	ArtifactsDir       string           `json:"artifacts_dir,omitempty"`
}

// AllOK 返回所有硬不变量是否通过。
func (r *LabReport) AllOK() bool {
	for _, c := range r.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func defaultOptions(opts LabOptions) LabOptions {
	if opts.N <= 0 {
		opts.N = DefaultCorpusSize
	}
	if opts.ConflictPerHundred == 0 && opts.N == DefaultCorpusSize {
		opts.ConflictPerHundred = DefaultConflictPerHundred
	}
	if opts.ConflictPerHundred < 0 || opts.ConflictPerHundred > 100 {
		opts.ConflictPerHundred = DefaultConflictPerHundred
	}
	if opts.Seed == 0 {
		opts.Seed = DefaultSeed
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	return opts
}

// IncorrectStateCorruption 在副本的指定记录上翻转 state 字节但不修 CRC，
// 用于注入“记录读到一半校验失败”。
func corruptRecordState(raw []byte, recordIndex int) []byte {
	out := append([]byte(nil), raw...)
	off := HeaderSize + recordIndex*RecordSize + recOffState
	out[off] ^= 0xFF
	return out
}

// RunLab 执行完整的版本窗口实验台：建语料→落盘→从磁盘回读→双版并行解析→
// 锚点 16%→窗口区间推导→两端差值→声明 vs 文件头→适配层→事务回滚→写产物。
func RunLab(opts LabOptions) (*LabReport, []RecordResult, error) {
	opts = defaultOptions(opts)
	rep := &LabReport{
		GeneratedAt:        opts.Now,
		Seed:               opts.Seed,
		N:                  opts.N,
		ConflictPerHundred: opts.ConflictPerHundred,
		BreakMap:           DefaultBreakMap,
		ArtifactsDir:       opts.OutDir,
	}
	check := func(name string, ok bool, detail string) {
		rep.Checks = append(rep.Checks, Check{Name: name, OK: ok, Detail: detail})
	}

	// 1) 确定性语料（头=v3）。
	ds, err := BuildDataset(opts.N, opts.ConflictPerHundred)
	if err != nil {
		return nil, nil, err
	}
	rep.ConflictCount = ds.ConflictCount

	// 2) 原子落盘，随后从磁盘读回，保证后续数字来自真实文件 I/O 与校验。
	dataPath := ""
	if opts.OutDir != "" {
		dataDir := filepath.Join(opts.OutDir, "data")
		dataPath, err = WriteDatasetFile(dataDir, ds)
		if err != nil {
			return nil, nil, err
		}
		rep.DataFile = dataPath
	}
	onDisk := ds.Raw
	if opts.OutDir != "" {
		onDisk, err = os.ReadFile(dataPath)
		if err != nil {
			return nil, nil, fmt.Errorf("回读语料文件失败: %w", err)
		}
	}
	diskFile, err := ReadFile(onDisk)
	if err != nil {
		return nil, nil, fmt.Errorf("语料文件回读校验失败: %w", err)
	}
	rep.Header = diskFile.Header
	check("header-is-v3", diskFile.Header.SchemaVersion == SchemaVersionV3,
		fmt.Sprintf("文件头 SchemaVersion=%d，CRC 校验通过", diskFile.Header.SchemaVersion))

	// 3) 题面两个并行任务：v2 旧解析器 + v3 头部权威解析器，真并发执行。
	group := []ReaderTask{
		{
			Name: "task-parse-v2-legacy", ParserVersion: int(SchemaVersionV2),
			DeclaredVersion: int(SchemaVersionV2), DeclaresCompat: true,
			Parse: func(b []byte) ([]InterpretedRecord, error) {
				recs, _, e := ParseV2(b)
				return recs, e
			},
		},
		{
			Name: "task-parse-v3-current", ParserVersion: int(SchemaVersionV3),
			DeclaredVersion: int(SchemaVersionV3), DeclaresCompat: true,
			Parse: func(b []byte) ([]InterpretedRecord, error) {
				recs, _, e := ParseV3(b)
				return recs, e
			},
		},
	}
	runs, peak := RunParallel(group, onDisk)
	for _, r := range runs {
		if r.Err != nil {
			return nil, nil, fmt.Errorf("并行任务 %s 失败: %w", r.Task.Name, r.Err)
		}
	}
	v2recs, v3recs := runs[0].Records, runs[1].Records
	mismatches := CompareInterpretations(v2recs, v3recs)
	rep.Anchor = mismatches
	rep.AnchorRate = rate(len(mismatches), opts.N)
	wantConflict := ds.ConflictCount
	wantRate := rate(wantConflict, opts.N)
	check("anchor-matches-corpus-stratum",
		len(mismatches) == wantConflict && rep.AnchorRate == wantRate,
		fmt.Sprintf("v2/v3 并行解析错位 %d/%d = %.1f%%（语料冲突层 %d 条；实测峰值并发=%d）",
			len(mismatches), opts.N, rep.AnchorRate*100, wantConflict, peak))
	// 默认标定（N=1000、每百 16 条）必须逐位复现题面“一成六”锚点。
	if opts.N == DefaultCorpusSize && opts.ConflictPerHundred == DefaultConflictPerHundred {
		check("headline-anchor-16-percent",
			wantConflict == 160 && rep.AnchorRate == 0.16,
			fmt.Sprintf("默认标定复现题面锚点：%d/1000 = %.1f%%", wantConflict, rep.AnchorRate*100))
	}

	// 逐条结果行。
	results := make([]RecordResult, 0, opts.N)
	mmSet := make(map[int]Mismatch, len(mismatches))
	for _, m := range mismatches {
		mmSet[m.Index] = m
	}
	for i := 0; i < opts.N; i++ {
		row := RecordResult{
			Index: i, ID: v3recs[i].ID, RawState: v3recs[i].RawState,
			V2Meaning: v2recs[i].Meaning, V3Meaning: v3recs[i].Meaning,
		}
		if m, ok := mmSet[i]; ok {
			row.Misaligned = true
			row.V2Meaning = m.V2Meaning
			row.V3Meaning = m.V3Meaning
		}
		results = append(results, row)
	}

	// 4) 按文件头 + 语义断点图推导安全窗口跨度区间。
	sw, err := DeriveSafeWindow(int(diskFile.Header.SchemaVersion),
		[]int{int(SchemaVersionV2), int(SchemaVersionV3)}, DefaultBreakMap)
	if err != nil {
		return nil, nil, err
	}
	rep.SafeWindow = sw
	check("safe-window-point-span-zero",
		sw.Lo == 3 && sw.Hi == 3 && sw.Span == 0 && sw.CrossesBreak,
		fmt.Sprintf("文件头 v%d 与断点图推出安全区间 [v%d,v%d]，跨度=%d；事故组合 v2↔v3 跨断点=%v",
			sw.HeaderVersion, sw.Lo, sw.Hi, sw.Span, sw.CrossesBreak))

	// 5) 跨度两端核对（w=0 锁窗紧端 vs w=1 不锁宽端）。
	ep, err := CheckEndpoints(onDisk, group, opts.N)
	if err != nil {
		return nil, nil, err
	}
	rep.Endpoint = ep
	check("endpoint-tight-zero",
		ep.Tight.AdmittedParallelism == 1 && ep.Tight.MisalignedRecords == 0 && ep.Tight.BlockedTasks == 1,
		fmt.Sprintf("紧端 w=0：放行并行度 P=%d，阻断任务=%d，错位 M=%d",
			ep.Tight.AdmittedParallelism, ep.Tight.BlockedTasks, ep.Tight.MisalignedRecords))
	check("endpoint-wide-matches-anchor",
		ep.Wide.AdmittedParallelism == 2 && ep.Wide.MisalignedRecords == wantConflict &&
			ep.Wide.MisalignedRate == wantRate,
		fmt.Sprintf("宽端 w=1：放行并行度 P=%d，错位 M=%d（%.1f%%）",
			ep.Wide.AdmittedParallelism, ep.Wide.MisalignedRecords, ep.Wide.MisalignedRate*100))
	check("endpoint-delta",
		ep.Delta.ParallelismDiff == 1 && ep.Delta.MisalignedDiff == wantConflict &&
			ep.Delta.RatePPDiff == wantRate*100,
		fmt.Sprintf("两端差值 ΔP=%+d 路，ΔM=%+d 条，Δ错位率=%+.1f pp",
			ep.Delta.ParallelismDiff, ep.Delta.MisalignedDiff, ep.Delta.RatePPDiff))

	// 6) 任务声明 vs 文件头权威的对比审计（声明不可作为窗口依据）。
	decl := DeclarationAudit{
		TaskDeclarations: []TaskDecl{
			{Name: group[0].Name, DeclaredVersion: 2, DeclaresCompatible: true, ActualParserVersion: 2},
			{Name: group[1].Name, DeclaredVersion: 3, DeclaresCompatible: true, ActualParserVersion: 3},
		},
		NaiveDeclaredSpan:        1,
		NaiveTrustsCompatibility: true,
		NaiveWouldRunMisaligned:  len(mismatches),
		HeaderSafeSpan:           sw.Span,
		HeaderBlocksParser:       int(SchemaVersionV2),
		Conclusion: fmt.Sprintf("按任务声明（两任务分别声明 v2/v3 且自称兼容）会得到跨度 1 并放行混合并行，"+
			"实测 %d 条错位；按数据文件头 SchemaVersion=3 与语义断点图，安全跨度为 0，"+
			"v2 实际解析器必须被窗口拦下或改走适配层。窗口只能由文件头判定。", len(mismatches)),
	}
	rep.Declaration = decl
	check("header-beats-declaration",
		decl.NaiveDeclaredSpan == 1 && decl.HeaderSafeSpan == 0 && decl.NaiveWouldRunMisaligned == wantConflict,
		fmt.Sprintf("声明口径放行跨度 1（%d 错位）；文件头口径安全跨度 0", wantConflict))

	// 7) 适配层：旧读端经断点纠正后与头部权威一致，可在不丢并行度的前提下安全并行。
	adapted, err := CorrectLegacyToHeader(onDisk)
	if err != nil {
		return nil, nil, err
	}
	adaptMismatch := len(CompareInterpretations(adapted, v3recs))
	rep.Adapter = AdapterReport{AdaptedVsHeaderMismatch: adaptMismatch, SafeParallelism: 2}
	check("adapter-restores-consensus", adaptMismatch == 0,
		fmt.Sprintf("v2 任务经语义适配层后与 v3 权威解析分歧=%d；两个头部一致读端可 P=2 并行且 M=0",
			adaptMismatch))

	// 8) 事务回滚实验：先发布完整快照，再注入两次读到一半的失败。
	rb, err := runRollbackExperiment(onDisk)
	if err != nil {
		return nil, nil, err
	}
	rep.Rollback = rb
	check("rollback-on-half-read",
		rb.InjectedFailures == 2 && rb.RollbackEvents == 2 &&
			rb.CurrentSnapshotRecords == opts.N && !rb.PartialSnapshotVisible,
		fmt.Sprintf("注入 %d 次半读失败→回滚 %d 次；当前快照仍为完整 %d 条；半新半旧可见=%v",
			rb.InjectedFailures, rb.RollbackEvents, rb.CurrentSnapshotRecords, rb.PartialSnapshotVisible))
	check("atomic-write-rollback",
		rb.AtomicWriteFailureKeeps && rb.TempFilesLeft == 0,
		fmt.Sprintf("原子写中途失败后目标文件保持旧内容=%v，残留临时文件=%d",
			rb.AtomicWriteFailureKeeps, rb.TempFilesLeft))

	// 9) 写报告产物。
	if opts.OutDir != "" {
		if err := WriteArtifacts(opts.OutDir, rep, results); err != nil {
			return nil, nil, fmt.Errorf("写产物失败: %w", err)
		}
	}
	return rep, results, nil
}

// runRollbackExperiment 在一个独立 Store 上演练：完整发布→截断半读→CRC 损坏→
// 原子写失败。所有失败事务都显式回滚，旧完整快照始终可读。
func runRollbackExperiment(raw []byte) (RollbackReport, error) {
	store := NewStore()
	snap, err := PublishBytes(store, raw)
	if err != nil {
		return RollbackReport{}, fmt.Errorf("发布初始完整快照失败: %w", err)
	}
	rb := RollbackReport{
		PublishedSnapshots: 1,
		CommittedRecords:   len(snap.Records),
		InjectedFailures:   2,
		StagedAtFailure:    make([]int, 0, 2),
	}
	wantRecords := int(snap.Header.RecordCount)

	// 故障一：文件在中途一条记录处被截断（头仍声明完整记录数）。
	cutRecords := wantRecords / 2
	truncLen := HeaderSize + RecordSize*cutRecords + 7 // 多出 7 字节 = 半条记录
	if truncLen > len(raw) {
		truncLen = len(raw)
	}
	truncated := raw[:truncLen]
	tx1 := store.BeginTx()
	err1 := tx1.ReadStream(bytes.NewReader(truncated))
	if err1 == nil {
		return rb, errors.New("截断文件应当读失败")
	}
	rb.StagedAtFailure = append(rb.StagedAtFailure, tx1.StagedCount())
	ev1 := tx1.Rollback("半读截断：" + err1.Error())
	rb.Events = append(rb.Events, ev1)

	// 故障二：约 70% 处一条记录的 state 被翻转且 CRC 未更新。
	corruptIdx := wantRecords * 7 / 10
	if corruptIdx >= wantRecords {
		corruptIdx = wantRecords - 1
	}
	corrupt := corruptRecordState(raw, corruptIdx)
	tx2 := store.BeginTx()
	err2 := tx2.ReadStream(bytes.NewReader(corrupt))
	if err2 == nil {
		return rb, errors.New("CRC 损坏记录应当读失败")
	}
	rb.StagedAtFailure = append(rb.StagedAtFailure, tx2.StagedCount())
	ev2 := tx2.Rollback("记录 CRC 失败：" + err2.Error())
	rb.Events = append(rb.Events, ev2)

	rb.RollbackEvents = store.RollbackCount()
	cur := store.Current()
	rb.CurrentSnapshotRecords = len(cur.Records)
	// 回滚后 Current 必须仍是最初那份完整快照（seq=1、条数齐全），
	// 两次失败事务的 staging 从未发布。
	rb.PartialSnapshotVisible = cur.Seq != 1 || len(cur.Records) != wantRecords

	// 原子文件写回滚演练（独立临时目录，演练后清理）。
	demoDir, err := os.MkdirTemp("", "versionwindow-rollback-*")
	if err != nil {
		return rb, err
	}
	defer os.RemoveAll(demoDir)
	target := filepath.Join(demoDir, "snapshot.gtdw")
	old := []byte("complete-old-snapshot\n")
	if err := os.WriteFile(target, old, 0o644); err != nil {
		return rb, err
	}
	writeErr := AtomicWriteFile(target, func(w *os.File) error {
		_, _ = w.Write([]byte("half-new-content"))
		return errors.New("注入：写入事务中途失败")
	})
	if writeErr == nil {
		return rb, errors.New("中途失败的原子写应当返回错误")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		return rb, err
	}
	rb.AtomicWriteFailureKeeps = bytes.Equal(got, old)
	entries, _ := os.ReadDir(demoDir)
	for _, e := range entries {
		if len(e.Name()) > 0 && e.Name()[0] == '.' && containsTmp(e.Name()) {
			rb.TempFilesLeft++
		}
	}
	return rb, nil
}

func containsTmp(name string) bool {
	return bytes.Contains([]byte(name), []byte(".tmp-"))
}

// WriteStatsJSON 把报告写成缩进 JSON（供脚本 grep/程序核对）。
func WriteStatsJSON(path string, rep *LabReport) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
