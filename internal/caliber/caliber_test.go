package caliber

import (
	"encoding/csv"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func approxRate(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-12
}

// 两期台账的规模与锚点计数。
func TestCanonicalLedgerCounts(t *testing.T) {
	rows := Ledger()
	if err := ValidateLedger(rows); err != nil {
		t.Fatalf("标准台账应通过校验: %v", err)
	}
	// 主链 1000+1200=2200；补偿 100+120=220；总 2420。
	if len(rows) != 2420 {
		t.Fatalf("台账总行数应为 2420，实为 %d", len(rows))
	}

	w48 := TallyPeriod(rows, PeriodW48)
	want48 := Tally{Period: PeriodW48, MainTotal: 1000, MainSuccess: 900, MainFailed: 100,
		CompTotal: 100, CompSuccess: 90, CompFailed: 10}
	if w48 != want48 {
		t.Fatalf("W48 计数不符:\n got %+v\nwant %+v", w48, want48)
	}

	w49 := TallyPeriod(rows, PeriodW49)
	want49 := Tally{Period: PeriodW49, MainTotal: 1200, MainSuccess: 1080, MainFailed: 120,
		CompTotal: 120, CompSuccess: 108, CompFailed: 12}
	if w49 != want49 {
		t.Fatalf("W49 计数不符:\n got %+v\nwant %+v", w49, want49)
	}

	all := TallyPeriod(rows, PeriodAll)
	wantAll := Tally{Period: PeriodAll, MainTotal: 2200, MainSuccess: 1980, MainFailed: 220,
		CompTotal: 220, CompSuccess: 198, CompFailed: 22}
	if all != wantAll {
		t.Fatalf("合计计数不符:\n got %+v\nwant %+v", all, wantAll)
	}
}

// 头条锚点：旧混合口径 99.00%，主链口径 90.00%，差额恰 9.00pp，且全部来自补偿。
func TestAnchorRates99Vs90GapNinePoints(t *testing.T) {
	res, err := Reconcile(Ledger(), ArchivedReports())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bridges) != 3 {
		t.Fatalf("应有 W48/W49/ALL 三行桥接，实为 %d", len(res.Bridges))
	}
	for _, b := range res.Bridges {
		if !approxRate(b.V1Rate, 0.99) {
			t.Errorf("%s v1 旧口径应为 0.99，实为 %.6f（%d/%d）", b.Period, b.V1Rate, b.V1Numerator, b.V1Denominator)
		}
		if !approxRate(b.MainRate, 0.90) {
			t.Errorf("%s 主链口径应为 0.90，实为 %.6f（%d/%d）", b.Period, b.MainRate, b.MainNumerator, b.MainDenominator)
		}
		if !approxRate(b.CompRate, 0.90) {
			t.Errorf("%s 补偿成功率应为 0.90，实为 %.6f（%d/%d）", b.Period, b.CompRate, b.CompNumerator, b.CompDenominator)
		}
		if !approxRate(b.Gap, 0.09) || !approxRate(b.GapPP/100, 0.09) {
			t.Errorf("%s 差额应为 0.09/9.00pp，实为 %.6f / %.2fpp", b.Period, b.Gap, b.GapPP)
		}
		if b.DeltaMain != 0 {
			t.Errorf("%s 主链自身差额贡献应为 0，实为 %v", b.Period, b.DeltaMain)
		}
		if !approxRate(b.DeltaComp, 0.09) {
			t.Errorf("%s 补偿贡献应为 0.09（补偿成功/主分母），实为 %.6f", b.Period, b.DeltaComp)
		}
		if !approxRate(b.CompGapShare, 1.0) {
			t.Errorf("%s 差额的补偿占比应为 100%%，实为 %.6f", b.Period, b.CompGapShare)
		}
		// 桥接恒等式：v1 = main + 补偿贡献。
		if !approxRate(b.V1Rate, b.MainRate+b.DeltaComp) {
			t.Errorf("%s 桥接恒等式不成立: %.6f != %.6f+%.6f", b.Period, b.V1Rate, b.MainRate, b.DeltaComp)
		}
	}
}

// 拆分后两期报表的差异条数：补偿明细 220（100+120），
// 其中构成 9pp 差额的补偿成功 198（90+108），补偿失败 22（10+12）。
func TestSplitDiffRecordCountsAcrossTwoPeriods(t *testing.T) {
	res, err := Reconcile(Ledger(), ArchivedReports())
	if err != nil {
		t.Fatal(err)
	}
	d := res.DiffSummary
	if d.CompensationRowsTotal != 220 {
		t.Fatalf("补偿明细总数应为 220，实为 %d", d.CompensationRowsTotal)
	}
	if d.GapDriverRowsTotal != 198 || len(res.GapDriverRecords()) != 198 {
		t.Fatalf("差额驱动（补偿成功）应为 198，汇总=%d 明细=%d", d.GapDriverRowsTotal, len(res.GapDriverRecords()))
	}
	if d.CompFailedRowsTotal != 22 {
		t.Fatalf("补偿失败应为 22，实为 %d", d.CompFailedRowsTotal)
	}
	wantPerPeriod := []PeriodDiff{
		{Period: PeriodW48, CompRows: 100, GapDriverRows: 90, CompFailedRows: 10},
		{Period: PeriodW49, CompRows: 120, GapDriverRows: 108, CompFailedRows: 12},
	}
	if len(d.PerPeriod) != 2 {
		t.Fatalf("应有两期差异计数，实为 %d", len(d.PerPeriod))
	}
	for i, want := range wantPerPeriod {
		got := d.PerPeriod[i]
		if got.Period != want.Period || got.CompRows != want.CompRows ||
			got.GapDriverRows != want.GapDriverRows || got.CompFailedRows != want.CompFailedRows {
			t.Fatalf("第 %d 期差异计数不符:\n got %+v\nwant %+v", i, got, want)
		}
	}
	// 每条差额记录都必须是补偿成功且带主链回溯指针。
	for _, r := range res.GapDriverRecords() {
		if r.Chain != ChainCompensation || r.Outcome != OutcomeSuccess || r.ParentTaskID == "" {
			t.Fatalf("差额驱动记录身份异常: %+v", r)
		}
	}
}

// 拆分后必须能回溯旧口径：归档两期 v1 报表与新字段集上的 v1 投影逐格一致，差异 0 条。
func TestTraceabilityToLegacyV1(t *testing.T) {
	archived := ArchivedReports()
	res, err := Reconcile(Ledger(), archived)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.TraceMismatches) != 0 || res.DiffSummary.TraceMismatchRows != 0 {
		t.Fatalf("v1 回溯应与两期归档报表完全一致，发现 %d 处不一致: %+v",
			len(res.TraceMismatches), res.TraceMismatches)
	}

	reg := NewRegistry()
	v1rep, err := Fetch(reg, VersionV1, Ledger(), []string{PeriodW48, PeriodW49})
	if err != nil {
		t.Fatal(err)
	}
	if v1rep.CaliberVersion != VersionV1 || len(v1rep.Rows) != 3 {
		t.Fatalf("v1 报表应有 3 行(W48/W49/ALL)，实为 %d 行", len(v1rep.Rows))
	}
	byPeriod := map[string]ReportRow{}
	for _, row := range v1rep.Rows {
		if row.ChainScope != ScopeMixed {
			t.Fatalf("v1 行作用域应为 mixed，实为 %s", row.ChainScope)
		}
		byPeriod[row.Period] = row
	}
	for _, a := range archived {
		row := byPeriod[a.Period]
		if row.Denominator != a.Denominator || row.Numerator != a.Numerator || !approxRate(row.Rate, a.Rate) {
			t.Fatalf("Fetch(v1) 与归档 %s 不符: row=%+v archived=%+v", a.Period, row, a)
		}
	}
}

// 口径变更留版本号、报表按版本取数：v2 取数输出主链/补偿两行；未知版本报错。
func TestRegistryVersionedFetch(t *testing.T) {
	reg := NewRegistry()
	if reg.Current().Version != VersionV2 {
		t.Fatalf("当前版本应为 %s", VersionV2)
	}
	vs := reg.Versions()
	if len(vs) != 2 || vs[0] != VersionV1 || vs[1] != VersionV2 {
		t.Fatalf("注册表版本顺序不符: %v", vs)
	}
	v1, err := reg.Get(VersionV1)
	if err != nil || v1.Status != "frozen-legacy" || v1.SplitChains {
		t.Fatalf("v1 定义异常: %+v err=%v", v1, err)
	}
	v2, err := reg.Get(VersionV2)
	if err != nil || v2.Status != "current" || !v2.SplitChains || v2.LegacyMirror != VersionV1 {
		t.Fatalf("v2 定义异常: %+v err=%v", v2, err)
	}
	if _, err := reg.Get("success-rate-v0.9"); !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("未知版本应返回 ErrUnknownVersion，实为 %v", err)
	}
	if _, err := Fetch(reg, "success-rate-v0.9", Ledger(), nil); !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("按未知版本取数应失败，实为 %v", err)
	}
	// 重复注册同一版本必须被拒绝（版本不可变）。
	if err := reg.Register(V1Caliber()); err == nil {
		t.Fatal("重复注册已发布版本应报错")
	}

	v2rep, err := Fetch(reg, VersionV2, Ledger(), []string{PeriodW48})
	if err != nil {
		t.Fatal(err)
	}
	if len(v2rep.Rows) != 4 { // W48 main+comp，ALL main+comp
		t.Fatalf("v2 单期取数应为 4 行，实为 %d", len(v2rep.Rows))
	}
	scopes := map[string]ReportRow{}
	for _, row := range v2rep.Rows {
		if row.CaliberVersion != VersionV2 {
			t.Fatalf("报表行必须携带口径版本号")
		}
		scopes[row.Period+"/"+row.ChainScope] = row
	}
	main48 := scopes[PeriodW48+"/"+ScopeMain]
	if main48.Denominator != 1000 || main48.Numerator != 900 || !approxRate(main48.Rate, 0.90) {
		t.Fatalf("v2 W48 主链行异常: %+v", main48)
	}
	comp48 := scopes[PeriodW48+"/"+ScopeCompensation]
	if comp48.Denominator != 100 || comp48.Numerator != 90 || !approxRate(comp48.Rate, 0.90) {
		t.Fatalf("v2 W48 补偿行异常: %+v", comp48)
	}
}

// 台账确定性：两次生成逐字段相等。
func TestLedgerDeterministic(t *testing.T) {
	a := Ledger()
	b := Ledger()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("Ledger 两次生成结果不一致（非确定性）")
	}
}

// 字段契约校验：断链/重复事件/非法枚举都必须被拒绝。
func TestValidateLedgerRejectsBadRows(t *testing.T) {
	good := Ledger()
	if err := ValidateLedger(good); err != nil {
		t.Fatalf("标准台账不应报错: %v", err)
	}

	orphan := []Execution{{
		Period: PeriodW48, EventID: "E1", TaskID: "CT-X", Chain: ChainCompensation,
		ParentTaskID: "T-MISSING", Outcome: OutcomeSuccess,
	}}
	if err := ValidateLedger(orphan); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("补偿断链应报错，实为 %v", err)
	}

	dup := []Execution{
		{Period: PeriodW48, EventID: "E1", TaskID: "T1", Chain: ChainMain, Outcome: OutcomeSuccess},
		{Period: PeriodW48, EventID: "E1", TaskID: "T2", Chain: ChainMain, Outcome: OutcomeFailed},
	}
	if err := ValidateLedger(dup); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("重复 event_id 应报错，实为 %v", err)
	}

	badOutcome := []Execution{
		{Period: PeriodW48, EventID: "E1", TaskID: "T1", Chain: ChainMain, Outcome: "unknown"},
	}
	if err := ValidateLedger(badOutcome); err == nil {
		t.Fatal("非法 outcome 应报错")
	}
}

// 最小事故例：主链失败 1 条、补偿成功 1 条 → 旧口径 100%、主链 0%、99→0 的
// 全部差额（100pp）都落在补偿；补偿也失败时旧口径与主链同为 0，无虚高。
func TestMinimalRescueAndFailedCompensation(t *testing.T) {
	res, err := Reconcile([]Execution{
		{Period: PeriodW48, EventID: "E-M1", TaskID: "T1", Chain: ChainMain, Outcome: OutcomeFailed},
		{Period: PeriodW48, EventID: "E-C1", TaskID: "CT1", ParentTaskID: "T1", Chain: ChainCompensation, Outcome: OutcomeSuccess},
	}, []ArchivedReport{{Period: PeriodW48, CaliberVersion: VersionV1, Denominator: 1, Numerator: 1, Rate: 1}})
	if err != nil {
		t.Fatal(err)
	}
	b := res.Bridges[0] // W48 行
	if !approxRate(b.V1Rate, 1.0) || !approxRate(b.MainRate, 0.0) || !approxRate(b.Gap, 1.0) {
		t.Fatalf("最小救援例桥接错误: %+v", b)
	}
	if !approxRate(b.CompGapShare, 1.0) || b.GapPP != 100 {
		t.Fatalf("最小救援例差额应 100pp 全归补偿: share=%v pp=%v", b.CompGapShare, b.GapPP)
	}

	failedComp, err := Reconcile([]Execution{
		{Period: PeriodW48, EventID: "E-M2", TaskID: "T2", Chain: ChainMain, Outcome: OutcomeFailed},
		{Period: PeriodW48, EventID: "E-C2", TaskID: "CT2", ParentTaskID: "T2", Chain: ChainCompensation, Outcome: OutcomeFailed},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b2 := failedComp.Bridges[0]
	if !approxRate(b2.V1Rate, 0) || !approxRate(b2.MainRate, 0) || b2.Gap != 0 || b2.CompGapShare != 0 {
		t.Fatalf("补偿失败时不应产生口径虚高: %+v", b2)
	}
}

// CSV 差异明细导出：220 行补偿记录（含表头 221 行），其中 198 行 gap_driver=true。
func TestWriteDiffCSV(t *testing.T) {
	res, err := Reconcile(Ledger(), ArchivedReports())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "caliber_diff_records.csv")
	if err := WriteDiffCSV(path, res.CompRecords()); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	records, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 221 { // 表头 + 220
		t.Fatalf("CSV 应有 221 行(含表头)，实为 %d", len(records))
	}
	if len(records[0]) != 14 || records[0][0] != "period" || records[0][13] != "gap_driver" {
		t.Fatalf("CSV 表头异常: %v", records[0])
	}
	drivers := 0
	for _, row := range records[1:] {
		if row[13] == "true" {
			drivers++
		}
	}
	if drivers != 198 {
		t.Fatalf("CSV 中 gap_driver=true 应为 198 行，实为 %d", drivers)
	}
}

// 字段集合完整性：拆分与版本治理的关键字段一个都不能少，且 ID 无重复。
func TestFieldSetCompleteness(t *testing.T) {
	seen := map[FieldID]bool{}
	for _, f := range FieldCatalog {
		if seen[f.ID] {
			t.Fatalf("字段 ID 重复: %s", f.ID)
		}
		seen[f.ID] = true
		if f.Column == "" || f.Meaning == "" || f.MissingEffect == "" {
			t.Fatalf("字段 %s 的元数据不完整", f.ID)
		}
	}
	required := RequiredV2Fields()
	must := []FieldID{FPeriod, FTask, FChain, FParentTask, FOutcome, FCaliberVer, FTenant, FJob, FBatch, FPhase}
	if len(required) != len(must) {
		t.Fatalf("v2 必含字段应为 %d 个，实为 %d: %v", len(must), len(required), required)
	}
	for _, id := range must {
		ok := false
		for _, got := range required {
			if got == id {
				ok = true
				break
			}
		}
		if !ok {
			t.Fatalf("v2 字段集合缺少关键字段 %s", id)
		}
	}
}

// 维度分布覆盖全部词表（确定性散布不应把差异记录集中到单一维度值）。
func TestGapDriverCoverageSpreadsAllDimensions(t *testing.T) {
	res, err := Reconcile(Ledger(), ArchivedReports())
	if err != nil {
		t.Fatal(err)
	}
	c := res.Coverage
	if c.Total != 198 {
		t.Fatalf("覆盖统计总数应为 198，实为 %d", c.Total)
	}
	if len(c.Tenants) != len(DimTenants) || len(c.Jobs) != len(DimJobs) {
		t.Fatalf("租户/作业维度未全覆盖: tenants=%v jobs=%v", c.Tenants, c.Jobs)
	}
	if len(c.Batches) != len(DimBatchesW48)+len(DimBatchesW49) {
		t.Fatalf("批次应覆盖两期 10 个批次，实为 %d: %v", len(c.Batches), c.Batches)
	}
	if len(c.Phases) != len(DimMainPhases) { // compensate:<phase> 仍按 4 个相位归组
		t.Fatalf("补偿相位应覆盖 4 类，实为 %d: %v", len(c.Phases), c.Phases)
	}
}
