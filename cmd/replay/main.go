// Command replay 是死信重放的排序规则核对与演练工具。
//
//	go run ./cmd/replay compare   三种规则的失败占比与原因
//	go run ./cmd/replay run       按拓扑规则实际重放，支持限速与断点续放
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gotask/internal/replay"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: replay compare|run [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "compare":
		compare(os.Args[2:])
	case "run":
		run(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func compare(args []string) {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	total := fs.Int("n", 2000, "死信总数")
	late := fs.Int("late", 60, "补录消息占比，%%")
	_ = fs.Parse(args)

	w := replay.SampleWorkload(*total, *late)
	fmt.Printf("场景：%d 条死信，补录 %d%%，分组 A->B\n\n", *total, *late)
	fmt.Printf("%-24s %8s %8s %8s %8s\n", "规则", "成功", "失败", "占比", "失败原因")
	topoOK := 0
	for _, rule := range []replay.Rule{replay.ByEnqueue, replay.ByBusinessTime, replay.ByBusinessTimeTopo} {
		p, err := replay.Build(rule, w.Groups, w.Messages)
		if err != nil {
			fmt.Fprintf(os.Stderr, "build: %v\n", err)
			os.Exit(1)
		}
		s := replay.Simulate(p, p.Order())
		reason := fmt.Sprintf("组内%d/依赖%d", s.WithinGroup, s.Dependency)
		if s.Failed == 0 {
			reason = "无"
		}
		fmt.Printf("%-24s %8d %8d %7.1f%% %8s\n", rule.String(), s.Succeeded, s.Failed, s.SuccessRate()*100, reason)
		if rule == replay.ByBusinessTimeTopo {
			topoOK = s.Failed
		}
	}
	fmt.Printf("\n分组依赖层：")
	for _, lv := range mustBuild(w).Levels() {
		fmt.Printf(" %v", lv)
	}
	fmt.Printf("\n结论：业务时间+依赖拓扑 失败 %d 条\n", topoOK)
}

func mustBuild(w replay.Workload) *replay.Plan {
	p, err := replay.Build(replay.ByBusinessTimeTopo, w.Groups, w.Messages)
	if err != nil {
		panic(err)
	}
	return p
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	total := fs.Int("n", 2000, "死信总数")
	late := fs.Int("late", 60, "补录消息占比，%%")
	rate := fs.Int("rate", 100, "全局限速，条/秒，0 不限")
	conc := fs.Int("conc", 4, "跨组并发上限")
	ckpt := fs.String("checkpoint", "", "断点文件；空则不落盘、不续放")
	stopAt := fs.Int("stop-at", 0, "处理到第 N 条后模拟停机，0 不停")
	_ = fs.Parse(args)

	w := replay.SampleWorkload(*total, *late)
	p, err := replay.Build(replay.ByBusinessTimeTopo, w.Groups, w.Messages)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build: %v\n", err)
		os.Exit(1)
	}

	var opts replay.Options
	opts.MaxPerSec = *rate
	opts.MaxConcurrency = *conc
	if *ckpt != "" {
		opts.Saver = replay.FileSaver{Path: *ckpt}
	}

	cp := p.NewCheckpoint()
	if *ckpt != "" {
		cp, err = p.Open(*ckpt)
		if err != nil {
			fmt.Fprintf(os.Stderr, "断点不可用：%v\n", err)
			os.Exit(1)
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	var handled int
	start := time.Now()
	rep, err := p.Run(ctx, func(m replay.Message) error {
		handled++
		if *stopAt > 0 && handled == *stopAt {
			cancel()
		}
		return nil
	}, opts, cp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "重放失败：%v\n", err)
		os.Exit(1)
	}
	if rep.SaveErr != nil {
		fmt.Fprintf(os.Stderr, "断点保存失败：%v\n", rep.SaveErr)
		os.Exit(1)
	}

	elapsed := time.Since(start)
	fmt.Printf("规则：%s\n", p.Rule())
	fmt.Printf("总数 %d，累计成功 %d，本次执行 %d，失败 %d，阻塞 %d，剩余 %d\n",
		rep.Total, rep.Succeeded, handled, rep.Failed, rep.Blocked, rep.Remaining)
	fmt.Printf("耗时 %s（平均 %.0f 条/秒）\n", elapsed.Round(time.Millisecond), float64(handled)/elapsed.Seconds())
	if rep.Stopped {
		fmt.Printf("已停机；断点累计 %d，续放从断点继续\n", rep.Checkpoint.Completed)
		if *ckpt == "" {
			fmt.Println("提示：未指定 -checkpoint，进程结束后断点不会保留")
		}
	}
	if *ckpt != "" {
		fmt.Printf("断点文件：%s（累计 %d）\n", *ckpt, rep.Checkpoint.Completed)
	}
	for _, f := range rep.Failures {
		fmt.Printf("  失败 %s（组 %s，业务时间 %d）：%v\n", f.Key, f.Group, f.At, f.Err)
	}
	if errors.Is(ctx.Err(), context.Canceled) && !rep.Stopped {
		fmt.Println("上下文已取消")
	}
}
