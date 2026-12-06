// Command retention-audit 用固定种子的复盘队列核对两版保留策略的复盘可用率，
// 并端到端验证冷存储幂等回填与批次索引。输出可直接作为保留策略对齐的核对依据。
//
//	go run ./cmd/retention-audit
package main

import (
	"fmt"
	"os"

	"gotask/internal/retention"
)

func main() {
	report := retention.RunAudit(retention.DefaultAuditConfig())
	fmt.Print(report.Render())

	// 对齐策略必须通过全部成对不变量；交叉核对必须一致，否则以非零码退出。
	if err := retention.AlignedPolicy().Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "对齐策略校验失败: %v\n", err)
		os.Exit(1)
	}
	if !report.Store.CrossCheckMatch {
		fmt.Fprintf(os.Stderr, "存储交叉核对不一致: store=%d verdict=%d\n",
			report.Store.StoreReplayable, report.Store.V3Replayable)
		os.Exit(1)
	}
}
