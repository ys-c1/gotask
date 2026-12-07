package rollback

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
)

// Checksum 返回数据的 sha256 十六进制摘要，用于落点后的漂移检测与清单核对。
func Checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Drifted 报告数据当前内容是否已偏离回滚点记录的迁移写入值。
// 漂移的回滚点不能直接按原值退回，否则会覆盖落点之后的写入。
func Drifted(p Point, currentAfter []byte) bool {
	return Checksum(currentAfter) != p.AfterChecksum
}

// BatchReport 是单个批次的回滚点覆盖情况。
type BatchReport struct {
	BatchID     string // 批次号
	TxIDs       []int  // 涉及事务
	Rows        int    // 迁移写入行数
	Covered     int    // 有回滚点的行数
	Lost        int    // 没有回滚点的行数（回滚时直接丢失）
	CrossTx     bool   // 是否跨事务（跨事务不能整体退回）
	RollbackSec int    // 按落点逆序退回该批所需秒数
}

// LossRatio 返回该批的数据丢失占比。
func (r BatchReport) LossRatio() float64 {
	if r.Rows == 0 {
		return 0
	}
	return float64(r.Lost) / float64(r.Rows)
}

// CompareReport 是两个版本的并排核对结果。
type CompareReport struct {
	Version     string // 版本名（有回滚点 / 无回滚点）
	Batches     []BatchReport
	Total       int // 迁移总行数
	Covered     int // 有回滚点的行数
	Lost        int // 丢失行数
	RollbackSec int
}

// LossRatio 返回总体数据丢失占比。
func (r CompareReport) LossRatio() float64 {
	if r.Total == 0 {
		return 0
	}
	return float64(r.Lost) / float64(r.Total)
}

// RollbackCost 是单行退回的标定耗时（秒）：按主键写回/删除一行。
const RollbackCostSec = 1

// Evaluate 计算一个账本的覆盖与回滚耗时。执行器提交前允许每批批量写回，
// 这里用确定性的单行代价汇总，便于两版对照与回归。
func Evaluate(l *Ledger) CompareReport {
	r := CompareReport{}
	for _, id := range l.BatchIDs() {
		b := l.batches[id]
		br := BatchReport{
			BatchID:     id,
			TxIDs:       b.TxIDs(),
			Rows:        b.Rows,
			Covered:     b.Covered(),
			Lost:        b.WithoutPoint(),
			CrossTx:     b.CrossTx(),
			RollbackSec: b.Covered() * RollbackCostSec,
		}
		r.Batches = append(r.Batches, br)
		r.Total += br.Rows
		r.Covered += br.Covered
		r.Lost += br.Lost
		r.RollbackSec += br.RollbackSec
	}
	return r
}

// ExportRow 是清单里的一行，评审时逐条核对。
type ExportRow struct {
	BatchID       string
	TxID          int
	PointSeq      int
	RecordID      string
	Kind          string // insert 或 update
	AfterChecksum string
	CapturedAt    int
}

// Export 导出回滚点清单，按批次、落点序号排序。
// 返回的行与账本中的回滚点一一对应，不额外聚合，保证「逐条核对」。
func Export(l *Ledger) []ExportRow {
	var out []ExportRow
	for _, id := range l.BatchIDs() {
		pts := append([]Point(nil), l.batches[id].Points...)
		sort.SliceStable(pts, func(i, j int) bool { return pts[i].PointSeq < pts[j].PointSeq })
		for _, p := range pts {
			kind := "update"
			if p.Insert() {
				kind = "insert"
			}
			out = append(out, ExportRow{
				BatchID:       p.BatchID,
				TxID:          p.TxID,
				PointSeq:      p.PointSeq,
				RecordID:      p.RecordID,
				Kind:          kind,
				AfterChecksum: p.AfterChecksum,
				CapturedAt:    p.CapturedAt,
			})
		}
	}
	return out
}
