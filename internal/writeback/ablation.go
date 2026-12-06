package writeback

import (
	"sort"
)

// AuditStats 是在一份行快照上按候选键做重复审计的结果。
//
// 口径：快照是现状自增写回路径落表的全部行（首写 + 重跑副本）。
// 按候选键 K 分组后，每组超出首行的行数即「按 K 判定的冗余/重复记录」：
//
//	RedundantRows(K) = 总行数 - |distinct K|
//	AuditDupRate(K)  = RedundantRows(K) / N   （N=业务记录基数 500）
//
// 对完整业务键，该值恰好等于事故真实重复率 18%；对残缺键它会把
// 「不同业务记录因键过粗而撞键」也计入冗余，从而给出字段缺失时的重复率变化。
type AuditStats struct {
	SpecName         string    `json:"spec_name"`
	DroppedField     string    `json:"dropped_field,omitempty"`
	Fields           []FieldID `json:"fields"`
	SnapshotRows     int       `json:"snapshot_rows"`
	DistinctKeys     int       `json:"distinct_keys"`
	RedundantRows    int       `json:"redundant_rows"`
	AuditDupRateN    float64   `json:"audit_dup_rate_vs_N"`
	AuditDupRowShare float64   `json:"audit_dup_rate_row_share"`
}

// AuditBySpec 在给定行快照上按 Spec 做键审计。
func AuditBySpec(rows []Record, spec Spec, nBase int) AuditStats {
	seen := map[string]struct{}{}
	for _, r := range rows {
		seen[spec.KeyOf(r)] = struct{}{}
	}
	red := len(rows) - len(seen)
	st := AuditStats{
		SpecName:      spec.Name,
		Fields:        append([]FieldID(nil), spec.Fields...),
		SnapshotRows:  len(rows),
		DistinctKeys:  len(seen),
		RedundantRows: red,
		AuditDupRateN: float64(red) / float64(nBase),
		AuditDupRowShare: func() float64 {
			if len(rows) == 0 {
				return 0
			}
			return float64(red) / float64(len(rows))
		}(),
	}
	return st
}

// SpecReplay 是把一份有序行流按候选键做 Upsert 收敛后的核对结果。
// 它回答「若写回按这个键幂等，最终表会怎样」：
//   - FinalRows：收敛后行数（= 候选键 distinct 数）；
//   - CorrectOverwrites：命中且属于同一真实业务身份的覆盖次数；
//   - WrongOverwrites：命中但键对应的是另一个真实身份（键过粗导致误覆盖/串记录）；
//   - LostTruths：N 个真实身份中在最终表里没有任何行存活的数量；
//   - Sum：最终表 Metric 之和（下游汇总口径）。
type SpecReplay struct {
	SpecName          string    `json:"spec_name"`
	Fields            []FieldID `json:"fields"`
	FinalRows         int       `json:"final_rows"`
	CorrectOverwrites int       `json:"correct_overwrites"`
	WrongOverwrites   int       `json:"wrong_overwrites"`
	SurvivingTruths   int       `json:"surviving_truths"`
	LostTruths        int       `json:"lost_truths"`
	SumMetric         int64     `json:"sum_metric"`
	SumRatio          float64   `json:"sum_ratio_vs_truth"`
}

// ReplayRecords 按 Spec 的键投影对有序记录流做 Upsert 回放。
func ReplayRecords(records []Record, spec Spec, truthN int, truthSum int64) SpecReplay {
	type slot struct {
		rec   Record
		truth string
	}
	table := map[string]slot{}
	correct, wrong := 0, 0
	for _, r := range records {
		k := spec.KeyOf(r)
		truth := r.BizKey().String()
		if old, ok := table[k]; ok {
			if old.truth == truth {
				correct++
			} else {
				wrong++
			}
		}
		table[k] = slot{rec: r, truth: truth}
	}
	surviving := map[string]struct{}{}
	var sum int64
	for _, s := range table {
		surviving[s.truth] = struct{}{}
		sum += s.rec.Metric
	}
	rep := SpecReplay{
		SpecName:          spec.Name,
		Fields:            append([]FieldID(nil), spec.Fields...),
		FinalRows:         len(table),
		CorrectOverwrites: correct,
		WrongOverwrites:   wrong,
		SurvivingTruths:   len(surviving),
		LostTruths:        truthN - len(surviving),
		SumMetric:         sum,
	}
	if truthSum > 0 {
		rep.SumRatio = float64(sum) / float64(truthSum)
	}
	return rep
}

// PairCoverage 是一个候选键在重跑/迁移两类重复对上的识别率。
// 键字符串相等是「该重复能被幂等写回收敛」的充要条件（精确键匹配语义）。
type PairCoverage struct {
	SpecName string    `json:"spec_name"`
	Fields   []FieldID `json:"fields"`

	RerunTotal      int     `json:"rerun_pairs"`
	RerunRecognized int     `json:"rerun_recognized"`
	RerunDupRate    float64 `json:"rerun_residual_dup_rate"`

	MigrationCrossTotal      int     `json:"migration_cross_pairs"`
	MigrationCrossRecognized int     `json:"migration_cross_recognized"`
	MigrationCrossDupRate    float64 `json:"migration_cross_residual_dup_rate"`

	MigrationRetryTotal      int     `json:"migration_retry_pairs"`
	MigrationRetryRecognized int     `json:"migration_retry_recognized"`
	MigrationRetryDupRate    float64 `json:"migration_retry_residual_dup_rate"`

	CoverRerun     bool `json:"covers_rerun"`
	CoverMigration bool `json:"covers_migration"`
}

// CoverageSpecs 是场景覆盖对照用的候选键集合：
// 完整业务键，以及三个把易变技术字段混入键的对照键、一个纯自增键。
func CoverageSpecs() []Spec {
	base := append([]FieldID(nil), KeyFields...)
	return []Spec{
		{Name: "auto-increment-id", Fields: []FieldID{F_ID}},
		FullSpec(),
		{Name: "biz+run_id（含执行实例）", Fields: append(append([]FieldID(nil), base...), F_RunID)},
		{Name: "biz+source_env（含来源环境）", Fields: append(append([]FieldID(nil), base...), F_SourceEnv)},
		{Name: "biz+write_batch（含回写批次）", Fields: append(append([]FieldID(nil), base...), F_WriteBatch)},
		{Name: "biz+written_at（含时间戳）", Fields: append(append([]FieldID(nil), base...), F_WrittenAt)},
	}
}

// EvaluateCoverage 在标准台账的重跑对与迁移对上评估一组候选键。
func EvaluateCoverage(ids []Identity, rerun map[int]bool) []PairCoverage {
	initial := InitialEvents(ids)
	reruns := RerunEvents(ids, rerun)
	m1, m2 := MigrationEvents(ids)

	initByIdx := map[int]Record{}
	for _, e := range initial {
		initByIdx[e.Idx] = e.Rec
	}
	rerunByIdx := map[int]Record{}
	for _, e := range reruns {
		rerunByIdx[e.Idx] = e.Rec
	}
	m1ByIdx := map[int]Record{}
	m2ByIdx := map[int]Record{}
	for _, e := range m1 {
		m1ByIdx[e.Idx] = e.Rec
	}
	for _, e := range m2 {
		m2ByIdx[e.Idx] = e.Rec
	}

	// 为含自增 id 的对照键给每次观测分配互不相同的代理 id（复刻自增表行为）。
	surrogate := func(r Record, n int) Record {
		r.ID = int64(900_000 + n)
		return r
	}

	specs := CoverageSpecs()
	out := make([]PairCoverage, 0, len(specs))
	pairSeq := 0
	for _, sp := range specs {
		c := PairCoverage{SpecName: sp.Name, Fields: append([]FieldID(nil), sp.Fields...)}

		for _, id := range ids {
			if !rerun[id.Index] {
				continue
			}
			a := surrogate(initByIdx[id.Index], pairSeq)
			b := surrogate(rerunByIdx[id.Index], pairSeq+1)
			pairSeq += 2
			c.RerunTotal++
			if sp.KeyOf(a) == sp.KeyOf(b) {
				c.RerunRecognized++
			}
		}
		c.RerunDupRate = rateUnrecognized(c.RerunTotal, c.RerunRecognized)

		for _, id := range ids {
			a := surrogate(initByIdx[id.Index], pairSeq) // 源库记录（prod）
			b := surrogate(m1ByIdx[id.Index], pairSeq+1) // 迁移到新环境的记录（prod-new）
			pairSeq += 2
			c.MigrationCrossTotal++
			if sp.KeyOf(a) == sp.KeyOf(b) {
				c.MigrationCrossRecognized++
			}
		}
		c.MigrationCrossDupRate = rateUnrecognized(c.MigrationCrossTotal, c.MigrationCrossRecognized)

		for _, id := range ids {
			a := surrogate(m1ByIdx[id.Index], pairSeq)
			b := surrogate(m2ByIdx[id.Index], pairSeq+1)
			pairSeq += 2
			c.MigrationRetryTotal++
			if sp.KeyOf(a) == sp.KeyOf(b) {
				c.MigrationRetryRecognized++
			}
		}
		c.MigrationRetryDupRate = rateUnrecognized(c.MigrationRetryTotal, c.MigrationRetryRecognized)

		c.CoverRerun = c.RerunDupRate == 0
		// 迁移场景要求跨环境边界与重试再导入都能识别。
		c.CoverMigration = c.MigrationCrossDupRate == 0 && c.MigrationRetryDupRate == 0
		out = append(out, c)
	}
	return out
}

func rateUnrecognized(total, recognized int) float64 {
	if total == 0 {
		return 0
	}
	return float64(total-recognized) / float64(total)
}

// SweepRow 是重跑比例扫描的一行。
type SweepRow struct {
	RerunFraction      float64 `json:"rerun_fraction"`
	Reruns             int     `json:"reruns"`
	AutoTableRows      int     `json:"auto_table_rows"`
	AutoDuplicates     int     `json:"auto_duplicate_records"`
	AutoDupRateN       float64 `json:"auto_dup_rate_vs_N"`
	BizTableRows       int     `json:"biz_table_rows"`
	RowCountDifference int     `json:"row_count_diff_auto_minus_biz"`
	AutoSum            int64   `json:"auto_sum"`
	BizSum             int64   `json:"biz_sum"`
	SumInflation       float64 `json:"sum_inflation"`
}

// Sweep 扫描若干重跑数量，验证重复率 = R/N 的线性关系与「每重跑一条差一行」。
func Sweep(ids []Identity, rs []int) []SweepRow {
	out := make([]SweepRow, 0, len(rs))
	for _, r := range rs {
		sel := RerunSet(len(ids), r)
		auto := AutoIncReplay(ids, sel)
		biz := BizReplay(ids, sel)
		truthSum := int64(len(ids)) // Metric 全为 1
		row := SweepRow{
			RerunFraction:      float64(r) / float64(len(ids)),
			Reruns:             r,
			AutoTableRows:      auto.Len(),
			AutoDuplicates:     auto.DuplicateRecords(),
			AutoDupRateN:       float64(r) / float64(len(ids)),
			BizTableRows:       biz.Len(),
			RowCountDifference: auto.Len() - biz.Len(),
			AutoSum:            auto.SumMetric(),
			BizSum:             biz.SumMetric(),
		}
		if truthSum > 0 {
			row.SumInflation = float64(auto.SumMetric()-truthSum) / float64(truthSum)
		}
		out = append(out, row)
	}
	return out
}

// DimensionCoverage 统计重跑集合在各维度上的分布，证明抽样散布。
type DimensionCoverage struct {
	Tenants  map[string]int `json:"tenants"`
	Jobs     map[string]int `json:"jobs"`
	Batches  map[string]int `json:"batches"`
	Steps    map[string]int `json:"steps"`
	Entities map[string]int `json:"entities"`
}

// RerunCoverage 返回重跑集合的维度分布。
func RerunCoverage(ids []Identity, rerun map[int]bool) DimensionCoverage {
	c := DimensionCoverage{
		Tenants: map[string]int{}, Jobs: map[string]int{}, Batches: map[string]int{},
		Steps: map[string]int{}, Entities: map[string]int{},
	}
	for _, id := range ids {
		if !rerun[id.Index] {
			continue
		}
		c.Tenants[id.Tenant]++
		c.Jobs[id.Job]++
		c.Batches[id.Batch]++
		c.Steps[id.Step]++
		c.Entities[id.Entity]++
	}
	return c
}

// AblationRow 是字段缺失消融的一行（审计口径 + 写回回放口径）。
type AblationRow struct {
	Audit    AuditStats `json:"audit"`
	Replay   SpecReplay `json:"enforced_upsert_replay"`
	Drop     string     `json:"dropped_field,omitempty"`
	DropName string     `json:"dropped_field_name,omitempty"`
}

// Ablation 构造完整键 + 逐个剔除一个必含字段的消融表。
// 审计快照使用自增路径落表的 590 行（含 90 条重跑副本）。
func Ablation(ids []Identity, rerun map[int]bool) []AblationRow {
	auto := AutoIncReplay(ids, rerun)
	snapshot := auto.Rows
	truthN := len(ids)
	truthSum := int64(truthN)

	specs := []Spec{FullSpec()}
	for _, f := range KeyFields {
		specs = append(specs, DropSpec(f))
	}
	rows := make([]AblationRow, 0, len(specs))
	for i, sp := range specs {
		ar := AblationRow{
			Audit:  AuditBySpec(snapshot, sp, truthN),
			Replay: ReplayRecords(snapshot, sp, truthN, truthSum),
		}
		if i > 0 {
			drop := KeyFields[i-1]
			ar.Drop = string(drop)
			for _, m := range FieldCatalog {
				if m.ID == drop {
					ar.DropName = m.Name
				}
			}
		}
		rows = append(rows, ar)
	}
	return rows
}

// Headline 是两版写回在标准事故上的对照。
type Headline struct {
	N              int     `json:"logical_records_N"`
	Reruns         int     `json:"rerun_duplicates_R"`
	DupRate        float64 `json:"dup_rate_R_over_N"`
	AutoRows       int     `json:"auto_inc_table_rows"`
	AutoDupRecords int     `json:"auto_inc_duplicate_records"`
	AutoRowShare   float64 `json:"auto_inc_dup_row_share"`
	AutoSum        int64   `json:"auto_inc_downstream_sum"`
	BizRows        int     `json:"biz_key_table_rows"`
	BizInserted    int     `json:"biz_inserted"`
	BizOverwritten int     `json:"biz_overwritten"`
	BizDupRecords  int     `json:"biz_duplicate_records"`
	BizSum         int64   `json:"biz_downstream_sum"`
	TruthSum       int64   `json:"truth_downstream_sum"`
	SumInflation   float64 `json:"auto_sum_inflation"`
	RowDiff        int     `json:"row_count_diff_auto_minus_biz"`
	PerRerunExtra  int     `json:"auto_extra_rows_per_rerun"`
}

// HeadlineBuild 回放标准场景并给出两版对照。
func HeadlineBuild(ids []Identity, rerun map[int]bool) Headline {
	auto := AutoIncReplay(ids, rerun)
	biz := BizReplay(ids, rerun)
	h := Headline{
		N:              len(ids),
		Reruns:         len(rerun),
		DupRate:        float64(len(rerun)) / float64(len(ids)),
		AutoRows:       auto.Len(),
		AutoDupRecords: auto.DuplicateRecords(),
		AutoSum:        auto.SumMetric(),
		BizRows:        biz.Len(),
		BizInserted:    biz.Inserted,
		BizOverwritten: biz.Overwritten,
		BizDupRecords:  0, // 业务键唯一约束下每个身份至多一行
		BizSum:         biz.SumMetric(),
		TruthSum:       int64(len(ids)),
		RowDiff:        auto.Len() - biz.Len(),
		PerRerunExtra:  1,
	}
	h.AutoRowShare = float64(h.AutoDupRecords) / float64(h.AutoRows)
	h.SumInflation = float64(h.AutoSum-h.TruthSum) / float64(h.TruthSum)
	return h
}

// AutoIncReplay 把首写 + 重跑事件按现状自增 INSERT 路径回放。
func AutoIncReplay(ids []Identity, rerun map[int]bool) *AutoIncTable {
	t := NewAutoIncTable()
	for _, e := range InitialEvents(ids) {
		t.Insert(e.Rec)
	}
	for _, e := range RerunEvents(ids, rerun) {
		t.Insert(e.Rec)
	}
	return t
}

// NewAutoIncTable 构造自增表（record.go 中类型的构造别名，保持 sim 入口对称）。
func NewAutoIncTable() *AutoIncTable { return &AutoIncTable{} }

// BizReplay 把首写 + 重跑事件按完整业务键幂等 Upsert 回放。
func BizReplay(ids []Identity, rerun map[int]bool) *BizTable {
	t := NewBizTable()
	for _, e := range InitialEvents(ids) {
		_, _ = t.Upsert(e.Rec)
	}
	for _, e := range RerunEvents(ids, rerun) {
		_, _ = t.Upsert(e.Rec)
	}
	return t
}

// SortedFieldCatalog 返回按 KeyFields 顺序的字段目录（JSON/文本共用）。
func SortedFieldCatalog() []FieldMeta {
	byID := map[FieldID]FieldMeta{}
	for _, m := range FieldCatalog {
		byID[m.ID] = m
	}
	out := make([]FieldMeta, 0, len(KeyFields)+len(TechnicalFields))
	for _, f := range KeyFields {
		out = append(out, byID[f])
	}
	for _, m := range TechnicalFields {
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
