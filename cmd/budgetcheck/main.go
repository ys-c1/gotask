// Command budgetcheck 用 internal/budget 的约束集合核对现状配置与约束内推荐配置，
// 打印总预算/各层配置表、40% 越界审计、约束内外端到端耗时差值与连接池预留。
//
//	go run ./cmd/budgetcheck          # Markdown 报告
//	go run ./cmd/budgetcheck -json    # 机器可读 JSON
package main

import (
	"flag"
	"fmt"
	"os"

	"gotask/internal/budget"
)

func main() {
	asJSON := flag.Bool("json", false, "输出 JSON")
	flag.Parse()

	b := budget.DefaultBudget()
	out := budget.AsIs()
	in := budget.Recommended()
	ro := budget.Check(out, b)
	ri := budget.Check(in, b)
	d := budget.Compare(out, in, b)

	if *asJSON {
		raw, err := budget.RenderJSON(b, out, ro, in, ri, d)
		if err != nil {
			fmt.Fprintln(os.Stderr, "json 渲染失败:", err)
			os.Exit(2)
		}
		fmt.Println(string(raw))
	} else {
		fmt.Print(budget.RenderMarkdown(b, out, ro, in, ri, d))
	}

	// 约束内推荐配置必须是 C 的可行点，否则命令以非零退出（可作为预算闸门）。
	if !ri.Feasible {
		fmt.Fprintln(os.Stderr, "\n[budgetcheck] 约束内推荐配置仍不满足约束集合：")
		for _, v := range ri.LayerViolations {
			fmt.Fprintf(os.Stderr, "  - [%s] %s: %s\n", v.LayerKey, v.Clause, v.Detail)
		}
		for _, g := range ri.GlobalViolations {
			fmt.Fprintln(os.Stderr, "  - "+g)
		}
		os.Exit(1)
	}
}
