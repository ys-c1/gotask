package main

import (
	"fmt"
	"os"
	"time"

	"gotask/api"
	"gotask/internal/backfill"
	"gotask/internal/bizday"
)

func main() {
	args := os.Args[1:]
	cmd := "demo"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "demo":
		runDemo()
	case "bizday":
		runBizDayDemo(args)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: gotask [demo|bizday [config.json]]")
	fmt.Fprintln(os.Stderr, "  demo    原有 DAG/补跑/退避/闸门演示（默认）")
	fmt.Fprintln(os.Stderr, "  bizday  业务日切口径、按日分批队列与配置中心热加载演示")
}

func runDemo() {
	g := api.NewGraph()
	_ = g.Add(api.Step{Name: "fetch", Fn: func() error { fmt.Println("  fetch"); return nil }})
	_ = g.Add(api.Step{Name: "clean", Deps: []string{"fetch"}, Fn: func() error { fmt.Println("  clean"); return nil },
		Comp: func() error { fmt.Println("  undo clean"); return nil }})
	_ = g.Add(api.Step{Name: "write", Deps: []string{"clean"}, Fn: func() error { fmt.Println("  write"); return nil }})
	order, err := g.Topo()
	fmt.Println("topo:", order, "err:", err)
	run, err := g.Run(nil)
	fmt.Println("run done:", run.Done, "err:", err, "compensated:", g.Compensate(run.Done))

	o := api.DefaultOptions()
	fmt.Println("delays:", api.Delays(o))
	fmt.Println("catchup:", api.PlanCatchUp(api.Plan{Every: 60, Catch: true, MaxRun: 3}, 0, 600))

	m, _ := api.NewGate(api.Gate{Name: "release", Timeout: 30})
	fmt.Println("gate:", m.Tick(10), "->", m.Tick(50))
}

// runBizDayDemo 演示：按租户配置的业务日切打标 -> DayQueue 按日分批 ->
// 配置中心 v1→v2 热切换（cn-cloud cutoff 06:00→04:00）后标签即时变化，全程不重启。
func runBizDayDemo(args []string) {
	configPath := "artifacts/config/bizday.v1.json"
	if len(args) > 0 {
		configPath = args[0]
	}
	center, err := bizday.NewFileCenter(configPath)
	if err != nil {
		// 允许从仓库外运行时回退到随仓配置。
		if configPath != "configs/bizday.json" {
			fmt.Printf("加载 %s 失败（%v），回退 configs/bizday.json\n", configPath, err)
			center, err = bizday.NewFileCenter("configs/bizday.json")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "加载业务日配置失败:", err)
			os.Exit(1)
		}
	}
	cfg := center.Current()
	fmt.Printf("== 业务日切配置中心：%s version=%d updated_at=%s ==\n",
		configPath, cfg.Version, cfg.UpdatedAt.Format(time.RFC3339))
	fmt.Printf("%-14s %-18s %-8s %s\n", "tenant", "timezone", "cutoff", "业务日 2026-12-01 的切分起点(UTC)")
	for _, name := range []string{"cn-cloud", "us-store", "eu-store", "jp-retail", "sg-market", "forwarder", "supply-hub", "latam"} {
		rule, err := center.Rule(name)
		if err != nil {
			fmt.Println("  ", name, "配置错误:", err)
			continue
		}
		start, _, err := bizday.DayRange("2026-12-01", rule)
		if err != nil {
			fmt.Println("  ", name, "边界错误:", err)
			continue
		}
		fmt.Printf("%-14s %-18s %-8s %s\n", name, rule.Timezone, rule.Cutoff, start.UTC().Format("2006-01-02T15:04:05Z"))
	}

	// 事故样例：cn-cloud 停机补跑，2026-11-27T17:00Z（上海已是 11-28 01:00）。
	fmt.Println("\n== 补跑轮次打标（v1 口径 cn cutoff=06:00）==")
	q := backfill.NewDayQueue(center)
	demoRounds := []backfill.Round{
		{Tenant: "cn-cloud", At: mustParseDemo("2026-11-27T17:00:00Z"), Period: time.Hour}, // 本地 11-28 01:00
		{Tenant: "cn-cloud", At: mustParseDemo("2026-11-27T20:00:00Z"), Period: time.Hour}, // 本地 11-28 04:00
		{Tenant: "cn-cloud", At: mustParseDemo("2026-11-27T22:00:00Z"), Period: time.Hour}, // 本地 11-28 06:00 恰好 cutoff
		{Tenant: "us-store", At: mustParseDemo("2026-12-03T11:00:00Z"), Period: time.Hour}, // NY 12-03 06:00 < 07:00
		{Tenant: "us-store", At: mustParseDemo("2026-12-03T12:00:00Z"), Period: time.Hour}, // NY 12-03 07:00 恰好 cutoff
	}
	for _, r := range demoRounds {
		task, err := q.Enqueue(r)
		if err != nil {
			fmt.Fprintln(os.Stderr, "入队失败:", err)
			os.Exit(1)
		}
		rule, _ := center.Rule(r.Tenant)
		fmt.Printf("  %-10s %s 本地=%s cutoff=%s -> business_day=%s natural_day=%s\n",
			r.Tenant, r.At.UTC().Format(time.RFC3339),
			r.At.In(rule.Location).Format("2006-01-02 15:04"), rule.Cutoff,
			task.BusinessDay, task.NaturalDay)
	}

	fmt.Println("\n== 队列按业务日分批（派发单位）==")
	for _, b := range q.Pending() {
		fmt.Printf("  batch %s/%s cutoff=%s 窗口UTC [%s, %s) jobs=%d\n",
			b.Tenant, b.BusinessDay, b.Cutoff,
			b.StartUTC.Format("2006-01-02T15:04Z"), b.EndUTC.Format("2006-01-02T15:04Z"), b.Len())
	}
	if tasks := q.Drain("cn-cloud", "2026-11-27"); len(tasks) > 0 {
		fmt.Printf("  派发 cn-cloud/2026-11-27 批次 %d 条（昨天的任务归昨天批次）\n", len(tasks))
	}

	// 配置中心热改口径：先订阅变更回调，再加载 v2 快照原子切换。
	fmt.Println("\n== 配置中心热更新：切换 bizday.v2.json（cn-cloud cutoff 06:00 -> 04:00）==")
	center.Subscribe(func(prev, next *bizday.Config, d *bizday.ReloadResult) {
		fmt.Printf("  [config-center] 变更回调：快照 v%d -> v%d，变更租户 %v\n",
			prev.Version, next.Version, d.ChangedTenants)
	})
	v2, err := bizday.ParseConfig(mustReadDemo("artifacts/config/bizday.v2.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "加载 v2 失败:", err)
		os.Exit(1)
	}
	diff, err := center.Replace(v2)
	if err != nil {
		fmt.Fprintln(os.Stderr, "热替换失败:", err)
		os.Exit(1)
	}
	fmt.Printf("  版本 %d -> %d，变更租户 %v（无需重启/发版，新打标立即用新口径）\n",
		diff.FromVersion, diff.ToVersion, diff.ChangedTenants)
	rule, _ := center.Rule("cn-cloud")
	for _, ts := range []string{"2026-11-27T20:00:00Z", "2026-11-27T21:00:00Z", "2026-11-27T22:00:00Z"} {
		t := mustParseDemo(ts)
		fmt.Printf("  cn-cloud %s 本地=%s cutoff=%s -> business_day=%s\n",
			ts, t.In(rule.Location).Format("2006-01-02 15:04"), rule.Cutoff, bizday.DayAt(t, rule))
	}

	fmt.Println("\n演示完成：make test 含 1856 轮 artifacts 对账；make audit 可复算并导出 408 条错配明细。")
}

func mustParseDemo(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func mustReadDemo(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取", path, "失败:", err)
		os.Exit(1)
	}
	return data
}
