// Command overloadreport 跑事件过载两版对照、阈值区间扫描与丢弃记录回放，
// 把 Markdown 报告、扫描 JSON 与 JSONL 丢弃日志写到 -out 目录。
//
//	go run ./cmd/overloadreport -out artifacts/overload
package main

import (
	"flag"
	"fmt"
	"os"

	"gotask/internal/overload"
)

func main() {
	out := flag.String("out", "artifacts/overload", "报告与丢弃日志输出目录")
	flag.Parse()

	a, err := overload.RunAnalysis(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "overloadreport 失败:", err)
		os.Exit(1)
	}
	a.PrintSummary()
	fmt.Println("\n报告已生成：")
	for _, p := range a.Paths {
		fmt.Println("  -", p)
	}
}
