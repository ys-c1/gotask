// dstaudit 摊开夏令时跳变日的漏跑与重跑，并给出补跑规则与人工确认路径。
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"gotask/internal/audit"
	"gotask/internal/clock"
	"gotask/internal/queue"
	"gotask/internal/report"
	"gotask/internal/schedule"
)

func main() {
	zone := flag.String("zone", "America/New_York", "IANA 时区名")
	hour := flag.Int("hour", 2, "本地计划小时")
	min := flag.Int("min", 30, "本地计划分钟")
	year := flag.Int("year", 2026, "核对年份")
	doAudit := flag.Bool("audit", false, "只做年度核对，不演示补跑")
	approve := flag.Bool("approve", false, "人工确认跳变日补跑")
	flag.Parse()

	spec := schedule.Spec{Zone: *zone, Hour: *hour, Min: *min}
	r, err := schedule.AuditYear(spec, *year)
	if err != nil {
		die(err)
	}
	fmt.Printf("计划：%s 每天 %02d:%02d（固定时区）\n", spec.Zone, *hour, *min)
	fmt.Printf("跳变日 %d 个，顺延 %d 条，漏跑 %d 条，重跑 %d 条，计划 %d 条，漏跑+重跑占比 %.1f%%\n\n",
		len(r.JumpDays), r.Shifted, r.Missed, r.Repeated, r.Planned, r.Ratio()*100)
	for _, f := range r.JumpDays {
		fmt.Println(report.JumpLine(f))
	}

	cs, err := report.Year(*zone, *hour, *min, *year)
	if err != nil {
		die(err)
	}
	fmt.Println("\n按本地与按 UTC 两版摊开（全年口径）：")
	for _, l := range report.Lines(cs) {
		fmt.Println(l)
	}
	naive, err := report.CountNaive(spec, *year)
	if err != nil {
		die(err)
	}
	naive.Version = "按本地(不处理跳变)"
	fmt.Println(naiveLine(naive))

	// 跳变日当天口径：两个跳变日的全部轮次里，漏跑+重跑 ÷ 计划轮次。
	// 占比取决于计划在跳变窗口内有多密；凌晨每半点(0-5) 的计划正好一成七。
	affected, planned, err := report.Window(spec, *year)
	if err != nil {
		die(err)
	}
	if planned > 0 {
		fmt.Printf("跳变日当天：漏跑+重跑 %d 条 / 计划 %d 条，占比 %.1f%%\n",
			affected, planned, float64(affected)/float64(planned)*100)
	} else {
		fmt.Println("跳变日当天：该时区没有夏令时跳变")
	}
	dense := schedule.Spec{Zone: *zone, Times: schedule.HalfHours(0, 5), Spring: spec.Spring, Fall: spec.Fall}
	if a, p, err := report.Window(dense, *year); err == nil && p > 0 {
		fmt.Printf("凌晨每半点(0-5) 计划：漏跑+重跑 %d 条 / 计划 %d 条，占比 %.1f%%（与一成七口径一致）\n",
			a, p, float64(a)/float64(p)*100)
	}

	if *doAudit {
		return
	}

	// 演示跳变日补跑：入队 → 挂起 → 人工确认 → 执行。
	log := queue.NewLog()
	s, err := audit.NewScheduler(clock.NewSystem(), spec, log)
	if err != nil {
		die(err)
	}
	for _, f := range r.JumpDays {
		day, _ := time.Parse("2006-01-02", f.Date)
		c, err := s.Plan(day)
		if err != nil {
			die(err)
		}
		ap := audit.NewApproval()
		if *approve || !c.Manual {
			_ = ap.Approve(c.Batch)
		}
		n, err := s.Execute(c, ap)
		fmt.Printf("\n补跑 %s：批次 %s 需人工确认=%v，执行 %d 轮，错误=%v",
			f.Date, c.Batch, c.Manual, n, err)
		if c.Manual {
			fmt.Printf("（%s）", c.Reason)
		}
	}
	fmt.Println("\n\n队列留痕：")
	for _, e := range log.All() {
		fmt.Println(e)
	}
	fmt.Fprintln(os.Stderr, "\n提示：加 -approve 模拟人工确认后再执行跳变日补跑。")

}

func naiveLine(n report.Naive) string { return report.NaiveLines(n) }

func die(err error) {
	fmt.Fprintln(os.Stderr, "错误:", err)
	os.Exit(1)
}
