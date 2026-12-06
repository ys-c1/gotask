package retention

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestAlignedPolicyPassesPairInvariants(t *testing.T) {
	p := AlignedPolicy()
	if err := p.Validate(); err != nil {
		t.Fatalf("对齐策略必须通过校验: %v", err)
	}
	if !p.Aligned() {
		t.Fatal("Aligned() 应为 true")
	}
	for _, c := range p.PairChecks() {
		if !c.OK {
			t.Fatalf("配对不变量 %s 不成立: %s", c.Pair, c.Reason)
		}
	}
	// 失败加长必须同时作用于每一对的两侧且相等。
	if p.ResultTTL(StatusFailed) != 60 || p.LogTTL(StatusFailed) != 60 {
		t.Fatalf("失败结果/日志 TTL 应为 60/60，实得 %d/%d",
			p.ResultTTL(StatusFailed), p.LogTTL(StatusFailed))
	}
	if p.ColdTTL(StatusFailed) != 120 || p.IndexTTL(StatusFailed) != 120 {
		t.Fatalf("失败冷对象/索引 TTL 应为 120/120，实得 %d/%d",
			p.ColdTTL(StatusFailed), p.IndexTTL(StatusFailed))
	}
	// 成功任务不加长。
	if p.ResultTTL(StatusSucceeded) != 30 || p.LogTTL(StatusSucceeded) != 30 {
		t.Fatal("成功任务有效 TTL 应为基础 30 天")
	}
}

func TestLegacyPolicyFailsAlignment(t *testing.T) {
	l := LegacyPolicy()
	err := l.Validate()
	if err == nil {
		t.Fatal("事故旧策略（7/30 错位、冷索引为 0）不应通过对齐校验")
	}
	if !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("应包装 model.ErrBadOption，实得 %v", err)
	}
	checks := l.PairChecks()
	failed := map[string]PairCheck{}
	for _, c := range checks {
		failed[c.Pair] = c
	}
	if failed["hot-result-log"].OK {
		t.Fatal("旧版结果 7 < 日志/窗口 30，hot-result-log 应对齐失败")
	}
	if failed["cold-object-index"].OK {
		t.Fatal("旧版冷索引 TTL=0，cold-object-index 应对齐失败")
	}
}

func TestAlignedFieldsSetMatchesPolicies(t *testing.T) {
	fields := AlignedFields()
	wantKeys := map[string]bool{
		"ReviewWindowDays": false, "ResultHotDays": false, "LogDays": false,
		"FailedExtraDays": false, "ArchiveAfterDays": false,
		"ColdResultDays": false, "ColdIndexDays": false,
	}
	legacy, aligned := LegacyPolicy(), AlignedPolicy()
	for _, f := range fields {
		if _, ok := wantKeys[f.Key]; !ok {
			t.Fatalf("字段集合出现未知字段 %s", f.Key)
		}
		wantKeys[f.Key] = true
		if f.Legacy != fieldValue(legacy, f.Key) || f.Aligned != fieldValue(aligned, f.Key) {
			t.Fatalf("字段 %s 并排取值与策略不一致", f.Key)
		}
		if f.Pair == "" || f.Anchor == "" {
			t.Fatalf("字段 %s 缺少配对组/时间锚点", f.Key)
		}
	}
	for k, seen := range wantKeys {
		if !seen {
			t.Fatalf("必须对齐的保留字段集合缺少 %s", k)
		}
	}
}

func fieldValue(p Policy, key string) int {
	switch key {
	case "ReviewWindowDays":
		return p.ReviewWindowDays
	case "ResultHotDays":
		return p.ResultHotDays
	case "LogDays":
		return p.LogDays
	case "FailedExtraDays":
		return p.FailedExtraDays
	case "ArchiveAfterDays":
		return p.ArchiveAfterDays
	case "ColdResultDays":
		return p.ColdResultDays
	case "ColdIndexDays":
		return p.ColdIndexDays
	}
	return -1
}

func newBatchTable(t *testing.T) *ResultTable {
	t.Helper()
	rt := NewResultTable()
	rows := []*ResultRecord{
		NewResult("B-0001", "run-001", "fetch", StatusSucceeded, 0, []byte("result-1")),
		NewResult("B-0001", "run-002", "clean", StatusFailed, 0, []byte("result-2-failed")),
		NewResult("B-0001", "run-003", "write", StatusSucceeded, 1, []byte("result-3")),
		NewResult("B-0002", "run-004", "other", StatusSucceeded, 0, []byte("result-4")),
	}
	for _, r := range rows {
		rt.Put(r)
	}
	return rt
}

// 清单第二项 + 幂等硬要求：重复搬迁不能产生两份结果，且索引按批次号可查。
func TestMigrateBatchIdempotentAndBatchQueryable(t *testing.T) {
	rt := newBatchTable(t)
	cold := NewColdStore()
	idx := NewColdIndex()
	arch := NewArchiver(cold, idx)

	rep1, err := arch.MigrateBatch(rt, "B-0001", 7)
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Candidates != 3 || rep1.Migrated != 3 || rep1.IndexWritten != 3 {
		t.Fatalf("首次搬迁应 3 条全部新写，实得 %+v", rep1)
	}
	if cold.Len() != 3 || idx.Len() != 3 || idx.BatchCount() != 1 {
		t.Fatalf("B-0001 的 3 条应入冷存储/索引（B-0002 未搬），实得 cold=%d idx=%d batches=%d",
			cold.Len(), idx.Len(), idx.BatchCount())
	}

	// 同一批次再搬两遍：任何一层都不得新增。
	for pass := 0; pass < 2; pass++ {
		rep, err := arch.MigrateBatch(rt, "B-0001", 8+pass)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Migrated != 0 || rep.Skipped != 3 {
			t.Fatalf("第 %d 次重复搬迁应全部幂等跳过，实得 %+v", pass+1, rep)
		}
		if rep.IndexWritten != 0 || rep.IndexSkipped != 3 {
			t.Fatalf("重复搬迁不应新写索引，实得 written=%d skipped=%d", rep.IndexWritten, rep.IndexSkipped)
		}
	}
	if cold.Len() != 3 {
		t.Fatalf("重复搬迁后冷对象仍应为 3（不得产生两份），实得 %d", cold.Len())
	}
	if idx.Len() != 3 || idx.BatchCount() != 1 {
		t.Fatalf("重复搬迁后索引应仍为 3 条/1 批，实得 %d 条/%d 批", idx.Len(), idx.BatchCount())
	}

	// 按批次号查回 B-0001 的三条，且内容与校验和一致。
	entries, objs, err := arch.LookupByBatch("B-0001")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || len(objs) != 3 {
		t.Fatalf("按批次 B-0001 应查回 3 条索引+对象，实得 %d/%d", len(entries), len(objs))
	}
	gotRuns := map[string]string{}
	for _, e := range entries {
		gotRuns[e.RunID] = e.ColdKey
	}
	for _, want := range []string{"run-001", "run-002", "run-003"} {
		key, ok := gotRuns[want]
		if !ok {
			t.Fatalf("批次索引缺少 %s", want)
		}
		o, ok := cold.Get(key)
		if !ok {
			t.Fatalf("索引键 %s 指向的冷对象不存在", key)
		}
		r, _ := rt.Get(want)
		if string(o.Data) != string(r.Payload) || o.Checksum != r.Checksum {
			t.Fatalf("查回内容/校验和与结果表不一致: %s", want)
		}
	}

	// 单条重复搬迁同样幂等。
	r, _ := rt.Get("run-002")
	item, err := arch.MigrateRun(r, 20)
	if err != nil {
		t.Fatal(err)
	}
	if item.Outcome != OutcomeSkipped {
		t.Fatalf("单条重复搬迁应为 skipped，实得 %s", item.Outcome)
	}
	if cold.Len() != 3 || idx.Len() != 3 {
		t.Fatal("单条重复搬迁后数量不应变化")
	}
}

// 事故恢复路径：对象已在冷存储但索引缺失，BackfillIndex 可修复且自身幂等。
func TestBackfillIndexRepairsMissingIndex(t *testing.T) {
	cold := NewColdStore()
	idx := NewColdIndex()
	arch := NewArchiver(cold, idx)

	// 模拟第二项事故状态：直接写入两个冷对象（旧搬迁流程没回填索引）。
	for _, r := range []*ResultRecord{
		NewResult("B-0009", "run-101", "a", StatusSucceeded, 0, []byte("a")),
		NewResult("B-0009", "run-102", "b", StatusFailed, 0, []byte("b-fail")),
	} {
		if _, err := cold.Put(ColdObject{
			Key: ColdKey(r.BatchID, r.RunID), BatchID: r.BatchID, RunID: r.RunID,
			Status: r.Status, FinishedAt: r.FinishedAt, Checksum: r.Checksum,
			Data: r.Payload, StoredAt: 7,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if idx.Len() != 0 {
		t.Fatal("事故初始状态索引应为空")
	}
	if entries, objs, err := arch.LookupByBatch("B-0009"); err != nil || len(entries) != 0 || len(objs) != 0 {
		t.Fatalf("无索引时按批次查询应返回空结果，err=%v entries=%d objs=%d", err, len(entries), len(objs))
	}

	backfilled, skipped, err := arch.BackfillIndex(8)
	if err != nil {
		t.Fatal(err)
	}
	if backfilled != 2 || skipped != 0 {
		t.Fatalf("首次回填应补 2 条，实得 %d/%d", backfilled, skipped)
	}
	entries, objs, err := arch.LookupByBatch("B-0009")
	if err != nil || len(entries) != 2 || len(objs) != 2 {
		t.Fatalf("回填后按批次应查回 2 条，err=%v entries=%d objs=%d", err, len(entries), len(objs))
	}

	// 再回填一次：全部跳过，不产生重复索引。
	backfilled, skipped, err = arch.BackfillIndex(9)
	if err != nil {
		t.Fatal(err)
	}
	if backfilled != 0 || skipped != 2 || idx.Len() != 2 {
		t.Fatalf("重复回填应幂等：new=%d skip=%d len=%d", backfilled, skipped, idx.Len())
	}
}

func TestColdIndexConflictOnSameRunDifferentContent(t *testing.T) {
	idx := NewColdIndex()
	e1 := IndexEntry{DedupKey: DedupKey("B1", "run1", "c1"), BatchID: "B1", RunID: "run1", ColdKey: "k1", Checksum: "c1"}
	if existed, err := idx.Upsert(e1); existed || err != nil {
		t.Fatalf("首次写入应新增: existed=%v err=%v", existed, err)
	}
	// 同 DedupKey 重复 = 幂等。
	if existed, err := idx.Upsert(e1); !existed || err != nil {
		t.Fatalf("同键重复应幂等命中: existed=%v err=%v", existed, err)
	}
	// 同批次同 Run 不同内容 = 冲突，拒绝第二条。
	e2 := IndexEntry{DedupKey: DedupKey("B1", "run1", "c2"), BatchID: "B1", RunID: "run1", ColdKey: "k2", Checksum: "c2"}
	_, err := idx.Upsert(e2)
	if !errors.Is(err, model.ErrConflict) {
		t.Fatalf("同 Run 不同内容应报 ErrConflict，实得 %v", err)
	}
	if idx.Len() != 1 {
		t.Fatalf("冲突后索引仍应只有 1 条，实得 %d", idx.Len())
	}

	// 批次查询按 RunID 排序。
	if _, err := idx.Upsert(IndexEntry{DedupKey: DedupKey("B1", "run0", "c0"), BatchID: "B1", RunID: "run0", ColdKey: "k0", Checksum: "c0"}); err != nil {
		t.Fatal(err)
	}
	got := idx.ByBatch("B1")
	if len(got) != 2 || got[0].RunID != "run0" || got[1].RunID != "run1" {
		t.Fatalf("批次查询排序/条数不对: %+v", got)
	}
}

func TestColdStoreSameKeyDifferentContentConflict(t *testing.T) {
	cs := NewColdStore()
	o := ColdObject{Key: "k", BatchID: "B", RunID: "r", Checksum: "c1", Data: []byte("x")}
	if existed, err := cs.Put(o); existed || err != nil {
		t.Fatalf("首次 Put 应新增: %v %v", existed, err)
	}
	o2 := o
	o2.Data = []byte("x")
	if existed, err := cs.Put(o2); !existed || err != nil {
		t.Fatalf("同键同内容应幂等: %v %v", existed, err)
	}
	o3 := o
	o3.Checksum = "c2"
	o3.Data = []byte("different")
	if _, err := cs.Put(o3); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("同键异内容应冲突: %v", err)
	}
	if cs.Len() != 1 {
		t.Fatal("冲突不得新增对象")
	}
}

// 清单第三项：对齐清理必须区分失败任务，且结果/日志成对保护。
func TestAlignedCleanerProtectsFailedPair(t *testing.T) {
	p := AlignedPolicy()
	rt := NewResultTable()
	ls := NewLogStore()
	// now=40：成功任务 age=40 已过基础 TTL 30；失败任务 age=40 仍在加长 TTL 60 内。
	rt.Put(NewResult("B1", "ok", "t", StatusSucceeded, 0, []byte("ok")))
	rt.Put(NewResult("B1", "bad", "t", StatusFailed, 0, []byte("bad")))
	ls.Add(LogEntry{BatchID: "B1", RunID: "ok", Seq: 1, At: 0, Body: "ok-log"})
	ls.Add(LogEntry{BatchID: "B1", RunID: "bad", Seq: 1, At: 0, Body: "bad-log"})

	c := NewCleaner(p, rt, ls, nil, nil)
	rep := c.Clean(40)

	if rt.Len() != 1 {
		t.Fatalf("成功结果应被清、失败结果应保留，剩余 %d 行", rt.Len())
	}
	if r, ok := rt.Get("bad"); !ok || r.Status != StatusFailed {
		t.Fatal("失败结果必须保留")
	}
	if rep.ResultsPurged != 1 || rep.FailedProtected != 1 {
		t.Fatalf("清理计数不对: %+v", rep)
	}
	if len(ls.ForRun("ok")) != 0 {
		t.Fatal("成功任务日志应随成对 TTL 清理")
	}
	if len(ls.ForRun("bad")) != 1 {
		t.Fatal("失败任务日志应与结果成对保留")
	}

	// 边界：失败记录到第 60 天（age==TTL，>= 语义）也应清理，证明加长不是永久保留。
	rt2 := NewResultTable()
	ls2 := NewLogStore()
	rt2.Put(NewResult("B1", "bad2", "t", StatusFailed, 0, []byte("bad2")))
	ls2.Add(LogEntry{BatchID: "B1", RunID: "bad2", Seq: 1, At: 0, Body: "x"})
	rep2 := NewCleaner(p, rt2, ls2, nil, nil).Clean(60)
	if rt2.Len() != 0 || rep2.ResultsPurged != 1 {
		t.Fatalf("失败任务满 60 天应到期清理: len=%d rep=%+v", rt2.Len(), rep2)
	}
	if len(ls2.ForRun("bad2")) != 0 || rep2.LogsPurged != 1 {
		t.Fatalf("失败日志满 60 天应成对清理: logs=%d purged=%d", len(ls2.ForRun("bad2")), rep2.LogsPurged)
	}
}

// 旧清理逻辑不区分状态：age=10 时成功与失败的结果都被 7 天 TTL 清掉。
func TestLegacyCleanPurgesFailedWithoutDistinction(t *testing.T) {
	rt := NewResultTable()
	ls := NewLogStore()
	rt.Put(NewResult("B1", "ok", "t", StatusSucceeded, 0, []byte("ok")))
	rt.Put(NewResult("B1", "bad", "t", StatusFailed, 0, []byte("bad")))
	ls.Add(LogEntry{BatchID: "B1", RunID: "ok", Seq: 1, At: 0, Body: "l"})
	ls.Add(LogEntry{BatchID: "B1", RunID: "bad", Seq: 1, At: 0, Body: "l"})

	rep := CleanLegacy(rt, ls, LegacyPolicy(), 10)
	if rep.ResultsPurged != 2 || rep.FailedResultsPurged != 1 || rep.SucceededResultsPurged != 1 {
		t.Fatalf("旧逻辑应无差别清掉两条结果: %+v", rep)
	}
	if rt.Len() != 0 {
		t.Fatal("旧逻辑下两条结果都应被清")
	}
	// 日志 TTL 30，age=10 仍在。
	if rep.LogsPurged != 0 || ls.Len() != 2 {
		t.Fatalf("日志 10 天不应过 30 天 TTL: %+v", rep)
	}
}

func TestEvaluateBoundarySemantics(t *testing.T) {
	v3 := Versions()[3]
	// 成功请求 lag=29：窗口内，热/日志都在 → 可复盘。
	ok := ReviewRequest{BatchID: "B", RunID: "r-ok", Status: StatusSucceeded, LagDays: 29}
	if !Evaluate(ok, v3).Replayable {
		t.Fatal("lag=29 应可复盘")
	}
	// lag=30 边界：结果/日志 TTL 均为 30（>= 即到期）；结果可走冷层，但日志已过期 → 不可复盘。
	boundary := ReviewRequest{BatchID: "B", RunID: "r-b", Status: StatusSucceeded, LagDays: 30}
	verd := Evaluate(boundary, v3)
	if verd.Replayable {
		t.Fatalf("lag=30 到达成对 TTL 边界，日志到期应不可复盘: %+v", verd)
	}
	// 失败请求 lag=59：加长 TTL 60，两侧都在 → 可复盘。
	failed := ReviewRequest{BatchID: "B", RunID: "r-f", Status: StatusFailed, LagDays: 59}
	if !Evaluate(failed, v3).Replayable {
		t.Fatal("失败任务 lag=59 在 60 天加长窗口内应可复盘")
	}
	// V0 下 lag=10（7~30 错位窗口）：结果侧命中 TTL 短 + 索引缺失，不可复盘。
	v0 := Versions()[0]
	incident := ReviewRequest{BatchID: "B", RunID: "r-i", Status: StatusSucceeded, LagDays: 10}
	iv := Evaluate(incident, v0)
	if iv.Replayable {
		t.Fatal("V0 下 lag=10 应不可复盘")
	}
	hit := map[string]bool{}
	for _, d := range iv.Defects {
		hit[d] = true
	}
	if !hit[DefectResultTTLShort] || !hit[DefectColdIndexMissing] {
		t.Fatalf("应同时命中结果 TTL 错位与冷索引缺失，实得 %v", iv.Defects)
	}
}

// 核对对齐后复盘可用率：固定种子审计必须复现旧版约两成损失，
// 且对齐版在 30 天复盘窗口内 100% 可用、存储交叉核对一致、重搬幂等。
func TestAuditReplayAvailabilityBeforeAndAfterAlignment(t *testing.T) {
	r := RunAudit(DefaultAuditConfig())
	if len(r.Versions) != 4 {
		t.Fatalf("应有 4 个对比版本，实得 %d", len(r.Versions))
	}
	byKey := map[string]VersionResult{}
	for _, vr := range r.Versions {
		byKey[vr.Key] = vr
	}
	v0, v3 := byKey["V0"], byKey["V3"]

	v0Loss := 1 - v0.Availability
	if v0Loss < 0.15 || v0Loss > 0.30 {
		t.Fatalf("旧版不可复盘率应约两成(0.20)，实得 %.2f%%", v0Loss*100)
	}
	if v0.Failed.UnavailableRate <= v0.Success.UnavailableRate {
		t.Fatalf("旧版失败任务不可复盘比例应高于成功：失败 %.2f%% 成功 %.2f%%",
			v0.Failed.UnavailableRate*100, v0.Success.UnavailableRate*100)
	}
	// 工单口径：30 天窗口内旧版可用率约八成。
	if v0.WindowAvailability < 0.70 || v0.WindowAvailability > 0.90 {
		t.Fatalf("V0 三十天窗口可用率应约 80%%，实得 %.2f%%", v0.WindowAvailability*100)
	}
	// 对齐后：30 天窗口内必须 100%（不变量保证，与种子无关的口径在此被数据再次核对）。
	if v3.WindowAvailability != 1 {
		t.Fatalf("对齐后 30 天窗口复盘可用率应为 100%%，实得 %.2f%% (%d/%d)",
			v3.WindowAvailability*100, v3.WindowReplayable, v3.WindowTotal)
	}
	if v3.Availability < 0.999 {
		t.Fatalf("对齐后全队列可用率应接近/达到 100%%，实得 %.2f%%", v3.Availability*100)
	}
	if !r.Store.CrossCheckMatch {
		t.Fatalf("真实存储回放与策略判定不一致: store=%d verdict=%d",
			r.Store.StoreReplayable, r.Store.V3Replayable)
	}
	s := r.Store
	if s.ColdObjects != s.Population || s.IndexEntries != s.Population {
		t.Fatalf("端到端搬迁后对象/索引应各为 %d，实得 %d/%d",
			s.Population, s.ColdObjects, s.IndexEntries)
	}
	if s.AlignedSecondSkipped != s.Population {
		t.Fatalf("第二次搬迁应全部 %d 条幂等跳过，实得 %d", s.Population, s.AlignedSecondSkipped)
	}
	if s.LegacyFailedPurgeRate <= s.LegacySuccessPurgeRate {
		t.Fatalf("真实清理扫库应显示失败被清比例更高：失败 %.2f%% 成功 %.2f%%",
			s.LegacyFailedPurgeRate*100, s.LegacySuccessPurgeRate*100)
	}
	if s.AlignedClean.FailedProtected == 0 {
		t.Fatal("对齐清理应记录到因失败加长而保护的任务")
	}
	t.Logf("审计核对摘要：V0 总可用率 %.2f%%（窗口 %.2f%%；失败被清 %.2f%% vs 成功 %.2f%%）；V3 总可用率 %.2f%%（窗口 100%%）；重搬跳过 %d/%d",
		v0.Availability*100, v0.WindowAvailability*100,
		s.LegacyFailedPurgeRate*100, s.LegacySuccessPurgeRate*100,
		v3.Availability*100, s.AlignedSecondSkipped, s.Population)
}

func TestAuditDeterministic(t *testing.T) {
	a := RunAudit(DefaultAuditConfig())
	b := RunAudit(DefaultAuditConfig())
	if a.Versions[0].Availability != b.Versions[0].Availability ||
		a.Store.LegacyFailedPurged != b.Store.LegacyFailedPurged {
		t.Fatal("相同种子的审计结果必须确定可复现")
	}
}
