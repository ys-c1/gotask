// Command rollback-report 把「按批次落回滚点」与「只在迁移结束整体落点」两版
// 摊开核对：逐批列出行数、回滚点覆盖、丢失条数与回滚耗时，并导出回滚点清单。
//
//	go run ./cmd/rollback-report
//	go run ./cmd/rollback-report -out artifacts/rollback-report.txt
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"gotask/internal/rollback"
)

func main() {
	out := flag.String("out", "", "输出文件路径（默认打印到标准输出）")
	flag.Parse()

	var w io.Writer = os.Stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "创建输出文件失败: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()
		w = f
	}

	design := rollback.DefaultDesign()
	withReport, withoutReport := design.Compare()
	fmt.Fprint(w, render(design, withReport, withoutReport))

	// 硬约束：有回滚点版必须覆盖全部迁移行；两版总行数一致。
	if withReport.Covered != withReport.Total {
		fmt.Fprintf(os.Stderr, "有回滚点版未覆盖全部迁移行: %d/%d\n",
			withReport.Covered, withReport.Total)
		os.Exit(1)
	}
	if want := design.RowsPerBatch * (design.Batches - design.PointAfterBatch); withoutReport.Lost != want {
		fmt.Fprintf(os.Stderr, "无回滚点版丢失条数与预计尾段不符: %d\n", withoutReport.Lost)
		os.Exit(1)
	}
}

func render(design rollback.DesignConfig, w, wo rollback.CompareReport) string {
	s := "迁移回滚点：按批次落点 vs 只在结束落点\n"
	s += "==================================================\n\n"
	s += fmt.Sprintf("标定：%d 批 × %d 行 = %d 行；事故版在第 %d 批结束整体落点。\n\n",
		design.Batches, design.RowsPerBatch, design.TotalRows(), design.PointAfterBatch)
	s += rollback.RenderCompare(w, wo)
	s += "\n逐批核对（批次数、事务划分两版相同；差异仅在「有点行」）\n"
	s += "------------\n"
	s += fmt.Sprintf("%-12s %5s %10s %10s %8s %6s %6s %6s %6s\n",
		"batch", "rows", "cov(batch)", "cov(final)", "lost", "loss%", "crossTx", "rb_s(b)", "rb_s(f)")
	for i := 0; i < len(w.Batches); i++ {
		bw, bo := w.Batches[i], wo.Batches[i]
		s += fmt.Sprintf("%-12s %5d %10d %10d %8d %5.1f%% %6v %8d %8d\n",
			bw.BatchID, bw.Rows, bw.Covered, bo.Covered, bo.Lost,
			bo.LossRatio()*100, bw.CrossTx, bw.RollbackSec, bo.RollbackSec)
	}
	s += "\n逐批合计核对：有回滚点版每批 有点行=行数、丢失=0；\n"
	s += "无回滚点版尾段各批 有点行=0、丢失=行数。\n"
	s += "跨事务批次（batch-05 / batch-13）只能按事务分段退回，不参与整体回滚。\n"
	return s
}
