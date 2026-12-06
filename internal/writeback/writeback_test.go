package writeback

import (
	"sync"
	"testing"
)

func approx(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-12
}

func TestBizKeyCanonicalAndValidation(t *testing.T) {
	k := MustBizKey("t-a", "dag-settle", "B-20261202", "agg", "g-online")
	want := "gotask-wb:t-a:dag-settle:B-20261202:agg:g-online"
	if got := k.String(); got != want {
		t.Fatalf("规范键编码不符：\n got %q\nwant %q", got, want)
	}
	if !k.Valid() {
		t.Fatal("合法键应通过校验")
	}
	for _, bad := range []BizKey{
		{Job: "j", Batch: "b", Step: "s", Entity: "e"},                  // 缺 Tenant
		{Tenant: "t", Job: "j:bad", Batch: "b", Step: "s", Entity: "e"}, // 含分隔符
		{Tenant: "t", Job: "j", Batch: "b ", Step: "s", Entity: "e"},    // 含空白
	} {
		if bad.Valid() {
			t.Fatalf("非法键应校验失败：%+v", bad)
		}
		if _, err := NewBizKey(bad.Tenant, bad.Job, bad.Batch, bad.Step, bad.Entity); err == nil {
			t.Fatalf("NewBizKey 对非法组件应报错：%+v", bad)
		}
	}
}

func TestRequiredFieldSetIsExactlyFive(t *testing.T) {
	want := []FieldID{F_Tenant, F_Job, F_Batch, F_Step, F_Entity}
	if len(KeyFields) != 5 {
		t.Fatalf("必含字段应为 5 个，实际 %d", len(KeyFields))
	}
	for i, f := range want {
		if KeyFields[i] != f {
			t.Fatalf("第 %d 个字段应为 %s，实为 %s", i, f, KeyFields[i])
		}
	}
	if !FullSpec().Covers() {
		t.Fatal("FullSpec 应覆盖全部必含字段")
	}
	for _, drop := range KeyFields {
		sp := DropSpec(drop)
		if sp.Covers() {
			t.Fatalf("剔除 %s 后的 Spec 不应仍覆盖完整键", drop)
		}
		if len(sp.Fields) != 4 {
			t.Fatalf("剔除 %s 后应剩 4 个字段，实为 %d", drop, len(sp.Fields))
		}
	}
}

// 头条锚点：500 条业务记录、90 条重跑 => 重复率恰好 18.00%；
// 自增版 590 行/90 重复/SUM 590，业务键版 500 行/0 重复/SUM 500，行差 90。
func TestCanonicalHeadlineEighteenPercent(t *testing.T) {
	ids := Identities()
	if len(ids) != CanonicalN {
		t.Fatalf("样本 N 应为 %d，实为 %d", CanonicalN, len(ids))
	}
	rerun := RerunSet(CanonicalN, CanonicalReruns)
	if len(rerun) != CanonicalReruns {
		t.Fatalf("重跑集合应为 %d，实为 %d", CanonicalReruns, len(rerun))
	}

	h := HeadlineBuild(ids, rerun)
	if !approx(h.DupRate, 0.18) {
		t.Fatalf("重复率应为 0.18，实为 %v", h.DupRate)
	}
	if h.AutoRows != 590 || h.AutoDupRecords != 90 {
		t.Fatalf("自增版应为 590 行/90 重复，实为 %d 行/%d 重复", h.AutoRows, h.AutoDupRecords)
	}
	if !approx(h.AutoRowShare, 90.0/590.0) {
		t.Fatalf("自增表行重复占比应为 %.6f，实为 %v", 90.0/590.0, h.AutoRowShare)
	}
	if h.AutoSum != 590 || h.TruthSum != 500 {
		t.Fatalf("SUM 应对 590/500，实为 auto=%d truth=%d", h.AutoSum, h.TruthSum)
	}
	if !approx(h.SumInflation, 0.18) {
		t.Fatalf("下游汇总虚高应恰为 18%%，实为 %v", h.SumInflation)
	}
	if h.BizRows != 500 || h.BizDupRecords != 0 || h.BizSum != 500 {
		t.Fatalf("业务键版应为 500 行/0 重复/SUM 500，实为 %d 行/重复%d/SUM%d",
			h.BizRows, h.BizDupRecords, h.BizSum)
	}
	if h.BizInserted != 500 || h.BizOverwritten != 90 {
		t.Fatalf("业务键版应为 500 插入/90 覆盖，实为 %d/%d", h.BizInserted, h.BizOverwritten)
	}
	if h.RowDiff != 90 || h.PerRerunExtra != 1 {
		t.Fatalf("自增-业务键行差应为 90 且每条重跑差一条，实为 diff=%d per=%d", h.RowDiff, h.PerRerunExtra)
	}
}

// 最小事故例：同一步骤（同一业务键）首写 + 重跑各一次。
// 自增表必然两条记录、汇总翻倍；业务键表收敛为一条。
func TestSingleStepRerunInsertsExactlyOneExtraRow(t *testing.T) {
	first := Record{Tenant: "t", Job: "j", Batch: "B1", Step: "write", Entity: "e1",
		RunID: "run-1", WriteBatch: "WB-INIT", SourceEnv: "prod", Metric: 1}
	rerun := first
	rerun.RunID = "run-2-rerun"
	rerun.WriteBatch = "WB-RERUN"
	rerun.WrittenAt = 2

	auto := NewAutoIncTable()
	auto.Insert(first)
	auto.Insert(rerun)
	if auto.Len() != 2 || auto.DuplicateRecords() != 1 || auto.SumMetric() != 2 {
		t.Fatalf("自增版应 2 行/1 重复/SUM=2，实为 %d 行/重复%d/SUM%d",
			auto.Len(), auto.DuplicateRecords(), auto.SumMetric())
	}

	biz := NewBizTable()
	if r1, err := biz.Upsert(first); err != nil || r1.Outcome != OutcomeInserted {
		t.Fatalf("首写应 inserted：%+v err=%v", r1, err)
	}
	if r2, err := biz.Upsert(rerun); err != nil || r2.Outcome != OutcomeOverwritten {
		t.Fatalf("重跑应 overwritten：%+v err=%v", r2, err)
	}
	if biz.Len() != 1 || biz.SumMetric() != 1 {
		t.Fatalf("业务键版应收敛为 1 行/SUM=1，实为 %d 行/SUM%d", biz.Len(), biz.SumMetric())
	}
	got, ok := biz.Get(first.BizKey())
	if !ok || got.RunID != "run-2-rerun" || got.WriteBatch != "WB-RERUN" {
		t.Fatalf("覆盖后应留下重跑戳记，实为 %+v ok=%v", got, ok)
	}
	if auto.Len()-biz.Len() != 1 {
		t.Fatal("单次重跑两版行数应恰好差 1")
	}
}

// 字段缺失消融：完整键审计重复率 18%；剔除任一字段后审计重复率跳升，
// 且按残缺键 Upsert 必然误并、丢身份。数字由代码实算并逐格锁定。
func TestAblationLeaveOneOutLadder(t *testing.T) {
	ids := Identities()
	rerun := RerunSet(CanonicalN, CanonicalReruns)
	rows := Ablation(ids, rerun)
	if len(rows) != 6 {
		t.Fatalf("消融表应为 完整+5 剔除 = 6 行，实为 %d", len(rows))
	}

	wantRate := map[FieldID]float64{
		"":       0.18,
		F_Tenant: 0.68,
		F_Job:    0.98,
		F_Batch:  0.98,
		F_Step:   0.68,
		F_Entity: 0.98,
	}
	wantDistinct := map[FieldID]int{
		"": 500, F_Tenant: 250, F_Job: 100, F_Batch: 100, F_Step: 250, F_Entity: 100,
	}
	wantLost := map[FieldID]int{
		"": 0, F_Tenant: 250, F_Job: 400, F_Batch: 400, F_Step: 250, F_Entity: 400,
	}

	for _, a := range rows {
		key := FieldID(a.Drop)
		if !approx(a.Audit.AuditDupRateN, wantRate[key]) {
			t.Errorf("剔除 %v：审计重复率应为 %.2f，实为 %.4f", key, wantRate[key], a.Audit.AuditDupRateN)
		}
		if a.Audit.DistinctKeys != wantDistinct[key] {
			t.Errorf("剔除 %v：键值数应为 %d，实为 %d", key, wantDistinct[key], a.Audit.DistinctKeys)
		}
		if a.Replay.LostTruths != wantLost[key] {
			t.Errorf("剔除 %v：丢失身份应为 %d，实为 %d", key, wantLost[key], a.Replay.LostTruths)
		}
		if key == "" {
			if a.Replay.WrongOverwrites != 0 || a.Replay.CorrectOverwrites != 90 {
				t.Errorf("完整键回放应 0 误覆盖/90 正确覆盖，实为 wrong=%d correct=%d",
					a.Replay.WrongOverwrites, a.Replay.CorrectOverwrites)
			}
			if a.Replay.SumMetric != 500 {
				t.Errorf("完整键回放 SUM 应为 500，实为 %d", a.Replay.SumMetric)
			}
		} else if a.Replay.WrongOverwrites == 0 {
			t.Errorf("剔除 %s 后回放应出现跨身份误覆盖", key)
		}
	}
}

// 同一把完整业务键在重跑/迁移四条观测上的键字符串必须完全一致。
func TestFullKeyStableAcrossRerunAndMigration(t *testing.T) {
	ids := Identities()
	rerun := RerunSet(CanonicalN, CanonicalReruns)
	initial := InitialEvents(ids)
	reruns := RerunEvents(ids, rerun)
	m1, m2 := MigrationEvents(ids)
	full := FullSpec()

	init := map[int]Record{}
	for _, e := range initial {
		init[e.Idx] = e.Rec
	}
	rr := map[int]Record{}
	for _, e := range reruns {
		rr[e.Idx] = e.Rec
	}
	for _, e := range m1 {
		if full.KeyOf(init[e.Idx]) != full.KeyOf(e.Rec) {
			t.Fatalf("身份 %d：首写与迁移 M1 的完整键不一致", e.Idx)
		}
		if full.KeyOf(e.Rec) != full.KeyOf(m2ByIdx(m2, e.Idx)) {
			t.Fatalf("身份 %d：迁移 M1 与 M2 重试的完整键不一致", e.Idx)
		}
	}
	for _, e := range reruns {
		if full.KeyOf(init[e.Idx]) != full.KeyOf(e.Rec) {
			t.Fatalf("身份 %d：首写与重跑的完整键不一致", e.Idx)
		}
	}
}

func m2ByIdx(events []WriteEvent, idx int) Record {
	for _, e := range events {
		if e.Idx == idx {
			return e.Rec
		}
	}
	return Record{}
}

// 场景覆盖：完整键两通道全绿；含 run_id 的键只覆盖迁移；含 source_env 的键只覆盖重跑；
// 自增键两通道全失效。这直接验证「只覆盖一种仍会重复」。
func TestCoverageRerunAndMigration(t *testing.T) {
	ids := Identities()
	rerun := RerunSet(CanonicalN, CanonicalReruns)
	cov := EvaluateCoverage(ids, rerun)

	find := func(extra FieldID, onlyID bool) *PairCoverage {
		for i := range cov {
			c := &cov[i]
			if onlyID {
				if len(c.Fields) == 1 && c.Fields[0] == F_ID {
					return c
				}
				continue
			}
			if extra == "" && len(c.Fields) == 5 {
				return c
			}
			if extra != "" && len(c.Fields) == 6 && c.Fields[5] == extra {
				return c
			}
		}
		return nil
	}

	full := find("", false)
	if full == nil || !full.CoverRerun || !full.CoverMigration {
		t.Fatalf("完整键应覆盖两通道：%+v", full)
	}
	if full.RerunRecognized != 90 || full.MigrationCrossRecognized != 500 || full.MigrationRetryRecognized != 500 {
		t.Fatalf("完整键识别数应为 90/500/500，实为 %d/%d/%d",
			full.RerunRecognized, full.MigrationCrossRecognized, full.MigrationRetryRecognized)
	}

	withRun := find(F_RunID, false)
	if withRun == nil {
		t.Fatal("缺少 biz+run_id 对照键")
	}
	if withRun.CoverRerun || !withRun.CoverMigration {
		t.Fatalf("biz+run_id 应只覆盖迁移：coverR=%v coverM=%v rerunDup=%.2f migDup=%.2f",
			withRun.CoverRerun, withRun.CoverMigration, withRun.RerunDupRate, withRun.MigrationCrossDupRate)
	}
	if withRun.RerunRecognized != 0 || withRun.MigrationCrossRecognized != 500 {
		t.Fatalf("biz+run_id 重跑应 0 识别、迁移应 500 识别，实为 %d/%d",
			withRun.RerunRecognized, withRun.MigrationCrossRecognized)
	}

	withEnv := find(F_SourceEnv, false)
	if withEnv == nil {
		t.Fatal("缺少 biz+source_env 对照键")
	}
	if !withEnv.CoverRerun || withEnv.CoverMigration {
		t.Fatalf("biz+source_env 应只覆盖重跑：coverR=%v coverM=%v rerunDup=%.2f migDup=%.2f",
			withEnv.CoverRerun, withEnv.CoverMigration, withEnv.RerunDupRate, withEnv.MigrationCrossDupRate)
	}
	if withEnv.RerunRecognized != 90 || withEnv.MigrationCrossRecognized != 0 {
		t.Fatalf("biz+source_env 重跑应 90 识别、迁移跨环境应 0 识别，实为 %d/%d",
			withEnv.RerunRecognized, withEnv.MigrationCrossRecognized)
	}

	auto := find("", true)
	if auto == nil || auto.CoverRerun || auto.CoverMigration {
		t.Fatalf("自增键两通道都不应覆盖：%+v", auto)
	}
	if auto.RerunRecognized != 0 || auto.MigrationCrossRecognized != 0 {
		t.Fatal("自增键在两类重复对上都应失配")
	}
}

func TestSweepRateLinearAndRowDiff(t *testing.T) {
	ids := Identities()
	rows := Sweep(ids, []int{25, 50, 90, 150, 250})
	if len(rows) != 5 {
		t.Fatalf("扫描应有 5 行，实为 %d", len(rows))
	}
	for _, r := range rows {
		if !approx(r.AutoDupRateN, r.RerunFraction) {
			t.Errorf("R=%d：重复率 %.4f 应等于重跑比例 %.4f", r.Reruns, r.AutoDupRateN, r.RerunFraction)
		}
		if r.AutoTableRows != 500+r.Reruns || r.BizTableRows != 500 {
			t.Errorf("R=%d：自增行应 %d、业务键行应 500，实为 %d/%d",
				r.Reruns, 500+r.Reruns, r.AutoTableRows, r.BizTableRows)
		}
		if r.RowCountDifference != r.Reruns {
			t.Errorf("R=%d：行差应等于重跑数，实为 %d", r.Reruns, r.RowCountDifference)
		}
		if !approx(r.SumInflation, r.RerunFraction) {
			t.Errorf("R=%d：汇总虚高应等于重跑比例，实为 %.4f", r.Reruns, r.SumInflation)
		}
	}
}

// 按批次覆盖：同一作用域重复覆盖幂等；重跑结果集收缩时删除不再产出的实体；
// 越作用域的行必须被拒绝。
func TestReplaceScopeBatchOverwrite(t *testing.T) {
	tbl := NewBizTable()
	sc := Scope{Tenant: "t-a", Job: "dag-settle", Batch: "B-20261202", Step: "agg"}
	mk := func(entity string) Record {
		return Record{Tenant: sc.Tenant, Job: sc.Job, Batch: sc.Batch, Step: sc.Step, Entity: entity, Metric: 1}
	}
	batch1 := []Record{mk("g-online"), mk("g-batch"), mk("g-core")}

	rep1, err := tbl.ReplaceScope(sc, "WB-R1", batch1)
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Inserted != 3 || rep1.Overwritten != 0 || rep1.Removed != 0 || tbl.Len() != 3 {
		t.Fatalf("首次批次覆盖应插入 3：%+v len=%d", rep1, tbl.Len())
	}
	if got := tbl.ByBatch("B-20261202"); len(got) != 3 {
		t.Fatalf("按批次反查应有 3 行，实为 %d", len(got))
	}

	// 同一批结果重放（重跑幂等）：全部命中覆盖，不增行、不删除。
	rep2, err := tbl.ReplaceScope(sc, "WB-R1", batch1)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Inserted != 0 || rep2.Overwritten != 3 || rep2.Removed != 0 || tbl.Len() != 3 {
		t.Fatalf("重复批次覆盖应收敛为 3 覆盖：%+v len=%d", rep2, tbl.Len())
	}

	// 重跑批次 WB-R2 只产出 2 个实体（g-core 不再产出）：覆盖 2、删除 1。
	batch2 := []Record{mk("g-online"), mk("g-batch")}
	rep3, err := tbl.ReplaceScope(sc, "WB-R2", batch2)
	if err != nil {
		t.Fatal(err)
	}
	if rep3.Overwritten != 2 || rep3.Removed != 1 || tbl.Len() != 2 {
		t.Fatalf("收缩重跑应覆盖 2 删除 1：%+v len=%d", rep3, tbl.Len())
	}
	if _, ok := tbl.Get(MustBizKey(sc.Tenant, sc.Job, sc.Batch, sc.Step, "g-core")); ok {
		t.Fatal("不再产出的 g-core 行应被批次覆盖删除")
	}
	got, ok := tbl.Get(MustBizKey(sc.Tenant, sc.Job, sc.Batch, sc.Step, "g-online"))
	if !ok || got.WriteBatch != "WB-R2" {
		t.Fatalf("保留行应盖新批次戳记，got=%+v ok=%v", got, ok)
	}

	// 越作用域行必须报错且不动表。
	bad := []Record{mk("g-online"), {Tenant: "t-b", Job: sc.Job, Batch: sc.Batch, Step: sc.Step, Entity: "g-x"}}
	if _, err := tbl.ReplaceScope(sc, "WB-BAD", bad); err == nil {
		t.Fatal("混入其他租户的行应被拒绝")
	}
	if tbl.Len() != 2 {
		t.Fatalf("失败的批次覆盖不应改表，len=%d", tbl.Len())
	}
}

// 迁移技术字段漂移（新环境、新回写批次、新时钟、复制 RunID）不得产生新行。
func TestMigrationDriftConvergesOnBizKey(t *testing.T) {
	tbl := NewBizTable()
	orig := Record{Tenant: "t-a", Job: "dag-quota", Batch: "B-20261206", Step: "writeback", Entity: "g-edge",
		RunID: "run-0499", WriteBatch: "WB-INIT", SourceEnv: "prod", WrittenAt: 100, Metric: 7}
	if _, err := tbl.Upsert(orig); err != nil {
		t.Fatal(err)
	}
	migrated := orig
	migrated.WriteBatch = "WB-MIG-1"
	migrated.SourceEnv = "prod-new"
	migrated.WrittenAt = 999
	if r, err := tbl.Upsert(migrated); err != nil || r.Outcome != OutcomeOverwritten {
		t.Fatalf("迁移导入应覆盖：%+v err=%v", r, err)
	}
	retry := migrated
	retry.WriteBatch = "WB-MIG-2"
	if _, err := tbl.Upsert(retry); err != nil {
		t.Fatal(err)
	}
	if tbl.Len() != 1 || tbl.SumMetric() != 7 {
		t.Fatalf("迁移+重试后应仍为 1 行且指标不变：len=%d sum=%d", tbl.Len(), tbl.SumMetric())
	}
	got, _ := tbl.Get(orig.BizKey())
	if got.SourceEnv != "prod-new" || got.WriteBatch != "WB-MIG-2" {
		t.Fatalf("应保留最新迁移戳记：%+v", got)
	}
}

// 并发同键写回：mutex 保护下业务表只允许一行（真实部署还需数据库唯一约束兜底）。
func TestConcurrentUpsertSameKey(t *testing.T) {
	tbl := NewBizTable()
	key := MustBizKey("t", "j", "B1", "s", "e")
	var wg sync.WaitGroup
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			r := Record{Tenant: key.Tenant, Job: key.Job, Batch: key.Batch, Step: key.Step, Entity: key.Entity,
				RunID: "run-" + itoa(n), WriteBatch: "WB", Metric: 1}
			_, _ = tbl.Upsert(r)
		}(g)
	}
	wg.Wait()
	if tbl.Len() != 1 {
		t.Fatalf("50 个并发同键写回应收敛为 1 行，实为 %d", tbl.Len())
	}
	if tbl.Inserted != 1 || tbl.Overwritten != 49 {
		t.Fatalf("应为 1 插入/49 覆盖，实为 %d/%d", tbl.Inserted, tbl.Overwritten)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// 重跑抽样确定性、可复现且散布全部维度。
func TestRerunSetDeterministicAndSpread(t *testing.T) {
	ids := Identities()
	a := RerunSet(500, 90)
	b := RerunSet(500, 90)
	if len(a) != 90 || len(b) != 90 {
		t.Fatalf("重跑集合大小应为 90：%d/%d", len(a), len(b))
	}
	for i := range a {
		if !b[i] {
			t.Fatal("两次确定性抽样结果不一致")
		}
	}
	cov := RerunCoverage(ids, a)
	for name, m := range map[string]map[string]int{
		"tenants": cov.Tenants, "jobs": cov.Jobs, "batches": cov.Batches,
		"steps": cov.Steps, "entities": cov.Entities,
	} {
		if len(m) != expectedDimCount(name) {
			t.Fatalf("重跑抽样应覆盖 %s 的全部取值，实际 %d 个：%v", name, len(m), m)
		}
	}
}

func expectedDimCount(name string) int {
	switch name {
	case "tenants":
		return len(DimTenants)
	case "jobs":
		return len(DimJobs)
	case "batches":
		return len(DimBatches)
	case "steps":
		return len(DimSteps)
	case "entities":
		return len(DimEntities)
	}
	return 0
}

// 业务键收敛后的表按完整键审计应无冗余行。
func TestConvergedBizTableAuditClean(t *testing.T) {
	ids := Identities()
	rerun := RerunSet(CanonicalN, CanonicalReruns)
	biz := BizReplay(ids, rerun)
	st := AuditBySpec(biz.All(), FullSpec(), CanonicalN)
	if st.DistinctKeys != 500 || st.RedundantRows != 0 || st.AuditDupRateN != 0 {
		t.Fatalf("业务键收敛表审计应零冗余：%+v", st)
	}
}
