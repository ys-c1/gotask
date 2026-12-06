// Command hbcheck 用确定性语料核对心跳间隔区间两端的误摘与延迟发现次数，
// 并把扫描数据写成 artifacts/heartbeat-counts.json 供图表使用。
//
//	go run ./cmd/hbcheck [--out artifacts/heartbeat-counts.json]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gotask/internal/heartbeat"
)

func main() {
	out := flag.String("out", filepath.Join("artifacts", "heartbeat-counts.json"), "扫描结果 JSON 输出路径")
	flag.Parse()

	cfg := heartbeat.DefaultConfig()
	minH, maxH, err := cfg.Bounds()
	if err != nil {
		fmt.Fprintln(os.Stderr, "区间推导失败:", err)
		os.Exit(1)
	}
	corpus := heartbeat.CanonicalCorpus()
	pts := heartbeat.DefaultSweep()

	fmt.Println("=== 心跳间隔取值区间（Canonical: Smax=10, SLA=45, 租约=2h, 续期宽限=1h, K=3）===")
	fmt.Printf("下界 h_min = Smax+1 = %d（h 必须严格大于最长单步 %d）\n", minH, cfg.MaxStep)
	fmt.Printf("上界 h_max = floor(SLA/K) = floor(%d/%d) = %d（K=租约倍数+宽限倍数）\n",
		cfg.DetectSLA, cfg.EvictIntervals(), maxH)
	rec, _ := cfg.Recommend()
	fmt.Printf("可行整数区间: h ∈ [%d, %d]；工程推荐 h=%d（不贴下界）\n\n", minH, maxH, rec)

	fmt.Println("=== 全扫描（每点重放 48 个确定性情景：20 长任务 + 12 抖动 + 8 崩溃 + 8 分区）===")
	fmt.Printf("%-4s %-7s | %-26s | %-26s\n", "h", "区段", "新策略(租约+续期+fencing+分路)", "旧策略(超时=h,无宽限)")
	fmt.Printf("%-4s %-7s | %5s %5s %5s %5s %5s | %5s %5s %5s %5s %5s\n",
		"", "", "误摘", "迟发", "旧跳拒", "双跑险", "续期", "误摘", "迟发", "旧跳拒", "双跑险", "续期")
	for _, p := range pts {
		fmt.Printf("%-4d %-7s | %5d %5d %5d %5d %5d | %5d %5d %5d %5d %5d\n",
			p.H, p.Range,
			p.Guarded.FalseEvict, p.Guarded.LateDiscover, p.Guarded.StaleReject,
			p.Guarded.DuplicateRisk, p.Guarded.Renewals,
			p.Legacy.FalseEvict, p.Legacy.LateDiscover, p.Legacy.StaleReject,
			p.Legacy.DuplicateRisk, p.Legacy.Renewals)
	}

	_, _, emap, err := heartbeat.EndpointCheck(cfg, corpus)
	if err != nil {
		fmt.Fprintln(os.Stderr, "端点核对失败:", err)
		os.Exit(1)
	}
	fmt.Println("\n=== 区间两端与紧邻外侧核对（新策略）===")
	for _, h := range []int{minH - 1, minH, maxH, maxH + 1} {
		p := emap[h]
		g := p.Guarded
		fmt.Printf("h=%-2d [%s] 误摘=%d 延迟发现=%d 陈旧心跳拒绝=%d 双跑风险=%d 续期=%d 最大发现时延=%d\n",
			h, p.Range, g.FalseEvict, g.LateDiscover, g.StaleReject, g.DuplicateRisk, g.Renewals, g.MaxDetectLatency)
	}
	fmt.Println("\n=== 区间两端对照（旧策略）===")
	for _, h := range []int{minH, maxH} {
		p := emap[h]
		l := p.Legacy
		fmt.Printf("h=%-2d [%s] 误摘=%d 延迟发现=%d 陈旧心跳拒绝=%d 双跑风险=%d 最大发现时延=%d\n",
			h, p.Range, l.FalseEvict, l.LateDiscover, l.StaleReject, l.DuplicateRisk, l.MaxDetectLatency)
	}

	if dir := filepath.Dir(*out); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "创建输出目录失败:", err)
			os.Exit(1)
		}
	}
	data := struct {
		Config    heartbeat.Config  `json:"config"`
		MinH      int               `json:"minH"`
		MaxH      int               `json:"maxH"`
		Recommend int               `json:"recommend"`
		Corpus    int               `json:"corpusEpisodes"`
		Points    []heartbeat.Point `json:"points"`
	}{
		Config:    cfg,
		MinH:      minH,
		MaxH:      maxH,
		Recommend: rec,
		Corpus:    len(corpus),
		Points:    pts,
	}
	buf, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "JSON 编码失败:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, buf, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "写 JSON 失败:", err)
		os.Exit(1)
	}
	fmt.Printf("\n扫描数据已写入 %s\n", *out)
}
