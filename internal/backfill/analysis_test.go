package backfill

import (
	"encoding/json"
	"math"
	"testing"
)

func mustFixture(t *testing.T) *Fixture {
	t.Helper()
	fx, err := DefaultFixture()
	if err != nil {
		t.Fatalf("DefaultFixture: %v", err)
	}
	return fx
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

// TestFixtureDeterministicGrid 锁定标准台账的规模与重叠段身份。
func TestFixtureDeterministicGrid(t *testing.T) {
	fx1 := mustFixture(t)
	fx2 := mustFixture(t)
	if len(fx1.Base) != 400 || len(fx1.Grown) != 500 {
		t.Fatalf("台账规模不对：base=%d grown=%d", len(fx1.Base), len(fx1.Grown))
	}
	if KeyString(fx1.Base[0]) != KeyString(fx2.Base[0]) ||
		KeyString(fx1.Base[399]) != KeyString(fx2.Base[399]) {
		t.Fatal("台账生成不确定")
	}
	if len(fx1.B1RowTasks) != 4 || len(fx1.B2RowTasks) != 2 {
		t.Fatalf("分片数不对：B1=%d B2=%d", len(fx1.B1RowTasks), len(fx1.B2RowTasks))
	}
	if len(fx1.Overlap) != 100 {
		t.Fatalf("重叠条数应为 100，实际 %d", len(fx1.Overlap))
	}
	// 重叠片是首轮最后一片 [300,399]：t-b 的 12-03 与 12-04。
	for _, r := range fx1.Overlap {
		if r.TenantID != fixtureTenantB || (r.BizDate != fixtureDateD3 && r.BizDate != fixtureDateD4) {
			t.Fatalf("重叠段身份异常：%s/%s/%s", r.TenantID, r.BizDate, r.BizID)
		}
	}
	if len(OverlapKeys(fx1.B1RowTasks, fx1.B2RowTasks)) != 100 {
		t.Fatal("业务键交集应为 100")
	}
}

// TestFullBizKeyUniqueAndValid 证明完整业务键在 400 条台账上唯一，
// 且空字段 / 分隔符字段被拒绝（NOT NULL 与规范编码的应用侧守卫）。
func TestFullBizKeyUniqueAndValid(t *testing.T) {
	fx := mustFixture(t)
	seen := make(map[string]struct{}, len(fx.Base))
	for _, r := range fx.Base {
		k := KeyOf(r)
		if err := k.Valid(); err != nil {
			t.Fatalf("合法键被拒：%v", err)
		}
		ks := k.String()
		if _, dup := seen[ks]; dup {
			t.Fatalf("业务键不唯一：%s", ks)
		}
		seen[ks] = struct{}{}
	}
	if len(seen) != 400 {
		t.Fatalf("不同业务键数应为 400，实际 %d", len(seen))
	}
	if _, err := NewBizKey("", fixtureDateD1, "ord-00001"); err == nil {
		t.Fatal("空 tenant 应报错")
	}
	if _, err := NewBizKey("t-a", fixtureDateD1, "ord|1"); err == nil {
		t.Fatal("含分隔符的 biz_id 应报错")
	}
}

// TestHeadlineRowVersionAnchorTwentyFivePercent 锁定题面锚点：
// 行号版两轮边界重叠 100 条 = 首轮 400 条的 25%；朴素汇总 600 vs 真值 500。
func TestHeadlineRowVersionAnchorTwentyFivePercent(t *testing.T) {
	fx := mustFixture(t)
	h, err := Headline(fx)
	if err != nil {
		t.Fatal(err)
	}
	if h.OverlapRows != 100 || h.DuplicateComputeRows != 100 {
		t.Fatalf("重叠/重复条数应为 100/100，实际 %d/%d", h.OverlapRows, h.DuplicateComputeRows)
	}
	if !approx(h.DuplicateRatioFirst, 0.25) {
		t.Fatalf("重复计算占比应为 0.25（两成五），实际 %.4f", h.DuplicateRatioFirst)
	}
	if h.TotalDispatchedOccurrences != 600 {
		t.Fatalf("累计处理条数应为 600，实际 %d", h.TotalDispatchedOccurrences)
	}
	if !approx(h.RedundancyRatioDispatch, 100.0/600.0) {
		t.Fatalf("派发口径冗余率不对：%.4f", h.RedundancyRatioDispatch)
	}
	if h.UniqueBusinessRows != 500 || h.TruthSummary != 500 {
		t.Fatalf("并集/真值应为 500/500，实际 %d/%d", h.UniqueBusinessRows, h.TruthSummary)
	}
	if h.NaiveSummary != 600 || h.NaiveOccurrences != 600 {
		t.Fatalf("朴素汇总应为 600（重复计算未收敛），实际 %d（%d 次）", h.NaiveSummary, h.NaiveOccurrences)
	}
	if !approx(h.NaiveInflationVsTruth, 0.20) {
		t.Fatalf("汇总相对真值虚高应为 +20%%，实际 %.4f", h.NaiveInflationVsTruth)
	}
	// 题述极端形态：同一记录两轮全重叠 -> 汇总 1 变 2（翻倍）。
	if h.MinimalDoublingNaive != 2 || h.MinimalDoublingTruth != 1 {
		t.Fatalf("最小翻倍例应为 2 vs 1，实际 %d vs %d", h.MinimalDoublingNaive, h.MinimalDoublingTruth)
	}
	// 即使仍走行号轨迹，只要汇总侧有完整业务键唯一约束，SUM 立即回到真值。
	if h.RowWithBizIdempotencySummary != 500 || h.RowIdemInserted != 500 || h.RowIdemOverwritten != 100 {
		t.Fatalf("行号轨迹+幂等汇总应 500（插500/覆盖100），实际 sum=%d ins=%d ow=%d",
			h.RowWithBizIdempotencySummary, h.RowIdemInserted, h.RowIdemOverwritten)
	}
}

// TestHeadlineBizVersionConverges 锁定修复链路：业务键切分 + 批次台账回查 +
// 幂等汇总 + 消息重投，结果 0 重复、汇总 500，重投的 16 片全部按批次跳过。
func TestHeadlineBizVersionConverges(t *testing.T) {
	fx := mustFixture(t)
	h, err := Headline(fx)
	if err != nil {
		t.Fatal(err)
	}
	if h.BizBatch1Tasks != 8 || h.BizBatch2Tasks != 8 || h.BizTotalTasks != 16 {
		t.Fatalf("业务片数应为 8/8/16，实际 %d/%d/%d", h.BizBatch1Tasks, h.BizBatch2Tasks, h.BizTotalTasks)
	}
	if h.BizExecuted != 16 {
		t.Fatalf("首轮投递应执行 16 片，实际 %d", h.BizExecuted)
	}
	if h.BizRedeliverySkipped != 16 {
		t.Fatalf("重投应被台账回查跳过 16 片，实际 %d", h.BizRedeliverySkipped)
	}
	if h.BizSummary != 500 || h.BizDistinctKeys != 500 {
		t.Fatalf("业务键版汇总/键数应为 500/500，实际 %d/%d", h.BizSummary, h.BizDistinctKeys)
	}
	if h.BizInserted != 500 || h.BizOverwritten != 100 {
		t.Fatalf("应插入 500、覆盖 100（重叠段），实际 ins=%d ow=%d", h.BizInserted, h.BizOverwritten)
	}
	if !h.BizReconcileOK {
		t.Fatal("两批台账对账应全部 OK")
	}
}

// TestAblationLeaveOneOutLocked 逐格锁定「少一个字段时重复/撞键条数」。
func TestAblationLeaveOneOutLocked(t *testing.T) {
	fx := mustFixture(t)
	rows := Ablation(fx)
	if len(rows) != 4 {
		t.Fatalf("消融应有 4 行，实际 %d", len(rows))
	}
	want := []struct {
		distinct, redundant, groups, convRows, cross, lost int
		sum                                                int64
		ratio                                              float64
	}{
		{400, 0, 0, 400, 0, 0, 400, 0.0},          // 完整三字段
		{200, 200, 200, 200, 200, 200, 200, 0.5},  // 缺 tenant_id（2 租户撞组）
		{100, 300, 100, 100, 300, 300, 100, 0.75}, // 缺 biz_date（4 天撞组）
		{8, 392, 8, 8, 392, 392, 8, 0.98},         // 缺 biz_id（每天 50 个主键撞组）
	}
	for i, w := range want {
		r := rows[i]
		if r.DistinctKeys != w.distinct || r.RedundantRows != w.redundant ||
			r.CollisionKeyGroups != w.groups || r.RowsAfterUpsert != w.convRows ||
			r.CrossIdentityOverwrite != w.cross || r.LostIdentities != w.lost ||
			r.SumAfterUpsert != w.sum || !approx(r.RedundantRatio, w.ratio) {
			t.Errorf("消融第 %d 行(%s) 不符：\n got distinct=%d redundant=%d groups=%d rows=%d cross=%d lost=%d sum=%d ratio=%.4f\nwant distinct=%d redundant=%d groups=%d rows=%d cross=%d lost=%d sum=%d ratio=%.2f",
				i, r.Spec, r.DistinctKeys, r.RedundantRows, r.CollisionKeyGroups,
				r.RowsAfterUpsert, r.CrossIdentityOverwrite, r.LostIdentities,
				r.SumAfterUpsert, r.RedundantRatio,
				w.distinct, w.redundant, w.groups, w.convRows, w.cross, w.lost, w.sum, w.ratio)
		}
	}
}

// TestKeySpecProjectionCardinality 直接核对维度基数乘积：
// 入选字段的取值数乘积必须等于投影键数（消融计数的代数来源）。
func TestKeySpecProjectionCardinality(t *testing.T) {
	fx := mustFixture(t)
	cases := []struct {
		spec KeySpec
		want int
	}{
		{FullKeySpec, 400},
		{mustLeaveOut(FieldTenant), 4 * 50}, // date × biz_id
		{mustLeaveOut(FieldDate), 2 * 50},   // tenant × biz_id
		{mustLeaveOut(FieldBizID), 2 * 4},   // tenant × date
	}
	for _, c := range cases {
		aud := AuditSpec(fx.Base, c.spec)
		if aud.DistinctKeys != c.want {
			t.Errorf("规格 %s 投影键数应为 %d，实际 %d", c.spec.Name(), c.want, aud.DistinctKeys)
		}
	}
}

// TestShardKeyDeterministicRecomputable 证明分片键/桶映射唯一且可复算：
// 同记录两次计算一致；输入顺序打乱后映射不变；快照增长后旧记录桶号不变。
func TestShardKeyDeterministicRecomputable(t *testing.T) {
	fx := mustFixture(t)
	d := DriftDemo(fx)
	if !d.BizOrderIndependent || !d.BizStableAcrossGrowth || !d.BizRecomputeFromScratch {
		t.Fatalf("可复算性核对失败：order=%v growth=%v recompute=%v",
			d.BizOrderIndependent, d.BizStableAcrossGrowth, d.BizRecomputeFromScratch)
	}
	r := fx.Base[123]
	b1, err := FullKeySpec.Bucket(r, BizBuckets)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := FullKeySpec.Bucket(r, BizBuckets)
	if b1 != b2 {
		t.Fatal("同一记录重算桶号不一致")
	}
	if RowPositionKey(7) == RowPositionKey(8) {
		t.Fatal("行号键应随位置变化")
	}
}

// TestRowNumberWindowDriftInIncremental 锁定插入漂移实验的精确计数。
func TestRowNumberWindowDriftInIncremental(t *testing.T) {
	d := DriftDemo(mustFixture(t))
	if d.WindowIntersection != 10 || d.S1WindowDisplaced != 20 || d.S2WindowInserted != 20 {
		t.Fatalf("漂移计数不对：inter=%d displaced=%d inserted=%d",
			d.WindowIntersection, d.S1WindowDisplaced, d.S2WindowInserted)
	}
	if d.RowWindowMeaningStable {
		t.Fatal("插入后同行号窗口不应仍指向同一段业务数据")
	}
}

// TestPauseDemoDeterministicCounts 锁定暂停演示的无睡眠结论口径。
func TestPauseDemoDeterministicCounts(t *testing.T) {
	p := PauseDemo(6)
	if !p.Completed {
		t.Fatal("暂停演示未正常完成")
	}
	if p.CallsWhilePaused != 1 {
		t.Fatalf("暂停观察窗内应有 1 次在途首片调用，实际 %d", p.CallsWhilePaused)
	}
	if p.TotalCalls != 6 || p.Executed != 6 {
		t.Fatalf("恢复后应执行 6 片：calls=%d executed=%d", p.TotalCalls, p.Executed)
	}
}

// TestBuildStatsJSONRoundTrip 保证统计结构可序列化且锚点进入机器可读产物。
func TestBuildStatsJSONRoundTrip(t *testing.T) {
	st, err := BuildStats()
	if err != nil {
		t.Fatal(err)
	}
	if !approx(st.Headline.DuplicateRatioFirst, 0.25) || len(st.Ablation) != 4 {
		t.Fatal("BuildStats 锚点丢失")
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got Stats
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Headline.OverlapRows != 100 || got.Ablation[2].RedundantRows != 300 {
		t.Fatal("JSON 往返后数字不一致")
	}
}
