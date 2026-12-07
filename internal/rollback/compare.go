package rollback

import (
	"fmt"
	"strings"
)

// 两版迁移的回滚点策略对照。
//
// 事故版（NoPointPolicy）：整场迁移只在第 PointAfterBatch 批结束时快照一次，
// 之后继续跑完的批次没有任何回滚点；迁移完成后再回滚，这批尾段数据只能原地
// 丢弃。这样一个「整体点」也让 1~PointAfterBatch 批全部绑在同一个事务上，
// 无法单独退回某一批。
//
// 修复版（PerBatchPolicy）：每批提交前逐行落点，落点带真实事务号；批次之间
// 不共用事务；跨事务的批次按事务分段退回，不假装整体可退。
const (
	// NoPointPolicy 是事故版策略名。
	NoPointPolicy = "no-point"
	// PerBatchPolicy 是修复版策略名。
	PerBatchPolicy = "per-batch"
)

// DesignConfig 是标定迁移场景。
//
// 口径：20 个迁移批次，每批 500 行，共 10,000 行（这就是「回滚点要记哪些
// 数据」圈定的范围——迁移写入或改写的全部行，占全表 15%）。事故版在
// 第 17 批结束时才快照一次，最后 3 批（1,500 行）没有回滚点，回滚时丢失，
// 丢失占比 1,500/10,000 = 15.0%。第 5、13 批各跨两个事务，用于核对
// 「跨事务批次不能整体退回」。
type DesignConfig struct {
	Batches         int     // 批次数
	RowsPerBatch    int     // 每批行数
	PointAfterBatch int     // 事故版快照发生在第几批结束（从 1 起）
	CrossTxBatches  []int   // 跨事务的批次序号（从 1 起）
	CrossTxSplit    float64 // 跨事务批次中前一事务占的行比例
}

// DefaultDesign 返回标定参数。
func DefaultDesign() DesignConfig {
	return DesignConfig{
		Batches:         20,
		RowsPerBatch:    500,
		PointAfterBatch: 17,
		CrossTxBatches:  []int{5, 13},
		CrossTxSplit:    0.5,
	}
}

// TotalRows 返回迁移总行数。
func (c DesignConfig) TotalRows() int { return c.Batches * c.RowsPerBatch }

// BatchID 返回第 i 批的批次号。
func (c DesignConfig) BatchID(i int) string { return fmt.Sprintf("batch-%02d", i) }

// crossTx 报告第 i 批是否跨事务。
func (c DesignConfig) crossTx(i int) bool {
	for _, x := range c.CrossTxBatches {
		if x == i {
			return true
		}
	}
	return false
}

// pointFor 造出第 i 批第 seq 行的回滚点，事务号按跨事务配置切分。
func (c DesignConfig) pointFor(i, seq int) Point {
	batchID := c.BatchID(i)
	tx := i
	if c.crossTx(i) && float64(seq) >= c.CrossTxSplit*float64(c.RowsPerBatch) {
		tx = 100 + i // 第二个事务，刻意与主事务分开
	}
	record := fmt.Sprintf("%s/row-%03d", batchID, seq)
	before := []byte(fmt.Sprintf("before:%s", record))
	after := []byte(fmt.Sprintf("after:%s", record))
	return Point{
		BatchID:       batchID,
		TxID:          tx,
		PointSeq:      seq + 1,
		RecordID:      record,
		BeforeImage:   before,
		AfterChecksum: Checksum(after),
		CapturedAt:    (i-1)*600 + seq,
	}
}

// Build 按配置造出两版账本，模拟同一场迁移。
//
// 两版的批次划分、事务划分与写入行数完全相同，唯一区别是回滚点落没落，
// 因此丢失占比的差别可直接归因到回滚点策略本身。
func (c DesignConfig) Build() (withPoints, withoutPoints *Ledger) {
	withPoints = NewLedger()
	withoutPoints = NewLedger()

	for i := 1; i <= c.Batches; i++ {
		b := Batch{
			ID:          c.BatchID(i),
			StartedAt:   (i - 1) * 600,
			CommittedAt: i * 600,
			Rows:        c.RowsPerBatch,
		}
		_ = withPoints.AddBatch(b)
		_ = withoutPoints.AddBatch(b)

		// 修复版：本批每一行在提交前落点，事务号按真实边界切分。
		for seq := 0; seq < c.RowsPerBatch; seq++ {
			_ = withPoints.Record(c.pointFor(i, seq))
		}

		// 事故版：只在 PointAfterBatch 批结束时整体快照一次。快照前的行
		// 都绑到同一个事务 tx=0；快照之后的批次没有任何点。
		if i <= c.PointAfterBatch {
			for seq := 0; seq < c.RowsPerBatch; seq++ {
				p := c.pointFor(i, seq)
				p.TxID = 0
				p.PointSeq = (i-1)*c.RowsPerBatch + seq + 1
				_ = withoutPoints.Record(p)
			}
		}
	}
	return withPoints, withoutPoints
}

// Compare 把两版并排算出来。
func (c DesignConfig) Compare() (withReport, withoutReport CompareReport) {
	w, wo := c.Build()
	withReport = Evaluate(w)
	withoutReport = Evaluate(wo)
	withReport.Version = PerBatchPolicy
	withoutReport.Version = NoPointPolicy
	return
}

// RenderCompare 用定宽表格渲染两版对照，供文档与评审直接粘贴。
func RenderCompare(withReport, withoutReport CompareReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-12s %8s %8s %8s %10s %12s\n",
		"版本", "总行", "有点", "缺失", "丢失占比", "回滚耗时")
	fmt.Fprintf(&b, "%s\n", strings.Repeat("-", 64))
	for _, r := range []CompareReport{withReport, withoutReport} {
		fmt.Fprintf(&b, "%-12s %8d %8d %8d %9.1f%% %11s\n",
			r.Version, r.Total, r.Covered, r.Lost, r.LossRatio()*100,
			fmt.Sprintf("%ds", r.RollbackSec))
	}
	return b.String()
}
