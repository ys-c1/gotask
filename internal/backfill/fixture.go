package backfill

import "fmt"

// 标准事故台账（无随机数，全部确定性生成，数字可逐位复现）。
//
// 维度网格复用回填域词汇：租户 × 业务日期 × 业务主键，每条 Metric=1，
// 于是「条数」与「汇总值」同值，重叠条数就是汇总虚高量。
//
//	T1 首轮全量：2 租户 × 4 个业务日(12-01..12-04) × 50 个业务主键 = 400 条；
//	行号切法 chunk=100 -> 4 个分片，最后一片恰为行号 [300,399]
//	（t-b 的 12-03、12-04 两天，共 100 条）。
//
//	T2 次日增量：新增业务日 12-05 的 2×50=100 条，追加在快照尾部，共 500 条；
//	第二轮按行号取「尾部两 chunk」窗口 [300,500) -> 分片 [300,399] 与 [400,499]。
//	其中 [300,399] 与首轮最后一片在业务键空间完全重合 = 100 条，
//	占首轮 400 条的 1/4 = 25% —— 题面「重复计算占比两成五」的确定性来源。

const (
	FixtureTenants   = 2
	FixtureDatesT1   = 4
	FixtureIDsPerDay = 50
	FixtureChunk     = 100

	fixtureTenantA = "t-a"
	fixtureTenantB = "t-b"
	fixtureDateD1  = "2026-12-01"
	fixtureDateD2  = "2026-12-02"
	fixtureDateD3  = "2026-12-03"
	fixtureDateD4  = "2026-12-04"
	fixtureDateD5  = "2026-12-05" // 增量新增业务日
)

// Fixture 持有两版快照与由它们构造的事故轨迹。
type Fixture struct {
	Base  []Record // T1 快照：400 条，网格顺序（tenant 外、date 中、biz_id 内）
	Grown []Record // T2 快照：500 条 = Base 前缀 + 12-05 新数据 100 条

	// B1RowTasks 首轮行号全量切分：4 片 ×100。
	B1RowTasks []ShardTask
	// B2RowTasks 二轮行号尾部窗口：[300,399]（与 B1 末片重叠）+ [400,499]（新数据）。
	B2RowTasks []ShardTask
	// B2Scope 是第二轮窗口在业务空间对应的 200 条记录（重叠 100 + 新日 100）。
	B2Scope []Record
	// Overlap 是两轮在完整业务键上的交集（100 条）。
	Overlap []Record
}

// DefaultFixture 构造标准事故台账及其行号版两批分片。
func DefaultFixture() (*Fixture, error) {
	base := buildGrid([]string{fixtureTenantA, fixtureTenantB},
		[]string{fixtureDateD1, fixtureDateD2, fixtureDateD3, fixtureDateD4},
		FixtureIDsPerDay)

	newDay := buildGrid([]string{fixtureTenantA, fixtureTenantB},
		[]string{fixtureDateD5}, FixtureIDsPerDay)
	grown := append(append([]Record(nil), base...), newDay...)

	b1, err := RowShardTasks(BatchFull1, base, FixtureChunk)
	if err != nil {
		return nil, err
	}
	b2, err := RowWindowTasks(BatchIncr2, grown, []Range{{From: 300, To: 399}, {From: 400, To: 499}})
	if err != nil {
		return nil, err
	}

	// 重叠集合按完整业务键从任务成员中提取，保持 Grown 顺序。
	overlapKeys := make(map[string]bool)
	for _, t := range b1 {
		for _, r := range t.Members {
			overlapKeys[KeyString(r)] = true
		}
	}
	var overlap []Record
	for _, r := range b2[0].Members { // b2 第一片 [300,399] 即重叠片
		if overlapKeys[KeyString(r)] {
			overlap = append(overlap, r)
		}
	}
	b2Scope := append(append([]Record(nil), b2[0].Members...), b2[1].Members...)

	return &Fixture{
		Base:       base,
		Grown:      grown,
		B1RowTasks: b1,
		B2RowTasks: b2,
		B2Scope:    b2Scope,
		Overlap:    overlap,
	}, nil
}

// buildGrid 按 tenant → date → 序号 的固定顺序生成记录，BizID 为 ord-0001..。
func buildGrid(tenants, dates []string, idsPerDate int) []Record {
	var out []Record
	for _, t := range tenants {
		for _, d := range dates {
			for i := 1; i <= idsPerDate; i++ {
				out = append(out, Record{
					TenantID: t,
					BizDate:  d,
					BizID:    fmt.Sprintf("ord-%05d", i),
					Metric:   1,
				})
			}
		}
	}
	return out
}

// AllRowTasks 返回两轮行号任务的有序拼接（事故派发顺序）。
func (f *Fixture) AllRowTasks() []ShardTask {
	return append(append([]ShardTask{}, f.B1RowTasks...), f.B2RowTasks...)
}

// TruthSummary 返回轨迹并集（T2 快照全部 500 条）的真实汇总。
func (f *Fixture) TruthSummary() int64 {
	var sum int64
	seen := make(map[string]bool)
	for _, r := range f.Grown {
		k := KeyString(r)
		if !seen[k] {
			seen[k] = true
			sum += r.Metric
		}
	}
	return sum
}
