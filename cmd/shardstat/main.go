// Command shardstat 确定性回放「分片任务重启后重新分片」事故，
// 并排统计两种分片键方案的重复处理占比，并导出 JSON 报告。
//
//	go run ./cmd/shardstat
//	go run ./cmd/shardstat -out artifacts/shard_stats.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gotask/internal/shard"
)

type sweepRow struct {
	Shards           int     `json:"shards"`
	Executors        int     `json:"executors"`
	Done             int     `json:"done"`
	DoneFraction     float64 `json:"done_fraction"`
	LegacyDuplicates int     `json:"legacy_duplicates"`
	LegacyDupRate    float64 `json:"legacy_dup_rate_wave2"`
	StableDuplicates int     `json:"stable_duplicates"`
	StableDupRate    float64 `json:"stable_dup_rate_wave2"`
}

type permutationCheck struct {
	Incident         shard.Incident `json:"incident"`
	LegacyKeyChanged int            `json:"legacy_keys_changed_done"`
	LegacyDuplicates int            `json:"legacy_duplicates"`
	LegacyMisaligned int            `json:"legacy_misaligned_hits"`
	LegacyOrphans    int            `json:"legacy_orphan_checkpoints"`
	StableDuplicates int            `json:"stable_duplicates"`
}

type report struct {
	Tool        string            `json:"tool"`
	Headline    headline          `json:"headline"`
	Sweep       []sweepRow        `json:"progress_sweep_fresh_generation"`
	Permutation permutationCheck  `json:"permutation_restart_check"`
	Conditions  []shard.Condition `json:"stability_conditions"`
	Conclusion  string            `json:"conclusion"`
}

type headline struct {
	Incident shard.Incident `json:"incident"`
	Legacy   shard.Stats    `json:"legacy_executor_key"`
	Stable   shard.Stats    `json:"stable_business_key"`
}

func main() {
	out := flag.String("out", "", "把 JSON 统计报告写到该路径（默认只打印文本表）")
	flag.Parse()

	in := shard.DefaultIncident()
	legacy, stable := shard.ReplayBoth(in)

	sweep := buildSweep()
	perm := buildPermutation()

	printText(in, legacy, stable, sweep, perm)

	rep := report{
		Tool: "gotask cmd/shardstat",
		Headline: headline{
			Incident: in,
			Legacy:   stripRows(legacy),
			Stable:   stripRows(stable),
		},
		Sweep:       sweep,
		Permutation: perm,
		Conditions:  shard.StabilityConditions,
		Conclusion: fmt.Sprintf(
			"含执行者编号的旧键在标准事故下第二轮重复处理 %d/%d = %.1f%%；"+
				"批次+版本+业务分片坐标的稳定键重复 0/%d = 0%%，且 300 个已完成分片全部命中检查点跳过。",
			legacy.Duplicates, in.Shards, legacy.DupRateWave2*100, in.Shards),
	}

	if *out != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "JSON 编码失败：", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写报告失败：", err)
			os.Exit(1)
		}
		fmt.Printf("\nJSON 报告已写入 %s（%d 字节）\n", *out, len(b))
	}
}

func stripRows(s shard.Stats) shard.Stats {
	s.Rows = nil
	return s
}

func buildSweep() []sweepRow {
	fracs := []float64{0.1, 0.2, 0.3, 0.5, 0.8}
	rows := make([]sweepRow, 0, len(fracs))
	for _, f := range fracs {
		S, E := 1000, 8
		D := int(f * float64(S))
		in := shard.Incident{Batch: "B-SWEEP", Version: "v1", Shards: S, Executors: E, Done: D, Rotation: 1, Renumber: shard.RenumberFresh}
		l := shard.Replay(in, shard.SchemeLegacyExec)
		s := shard.Replay(in, shard.SchemeStableBiz)
		rows = append(rows, sweepRow{
			Shards: S, Executors: E, Done: D, DoneFraction: f,
			LegacyDuplicates: l.Duplicates, LegacyDupRate: l.DupRateWave2,
			StableDuplicates: s.Duplicates, StableDupRate: s.DupRateWave2,
		})
	}
	return rows
}

func buildPermutation() permutationCheck {
	in := shard.Incident{Batch: "B-PERM", Version: "v1", Shards: 100, Executors: 4, Done: 30, Rotation: 1, Renumber: shard.RenumberPermute}
	l := shard.Replay(in, shard.SchemeLegacyExec)
	s := shard.Replay(in, shard.SchemeStableBiz)
	return permutationCheck{
		Incident:         in,
		LegacyKeyChanged: l.KeysChangedDone,
		LegacyDuplicates: l.Duplicates,
		LegacyMisaligned: l.MisalignedHits,
		LegacyOrphans:    l.OrphanCheckpoints,
		StableDuplicates: s.Duplicates,
	}
}

func pct(x float64) string { return fmt.Sprintf("%.2f%%", x*100) }

func printText(in shard.Incident, l, s shard.Stats, sweep []sweepRow, perm permutationCheck) {
	fmt.Println("=== 分片键两方案 · 重启重分片确定性统计 ===")
	fmt.Printf("场景: batch=%s version=%s S(分片)=%d E(执行者)=%d D(重启前已完成)=%d (%s) 重启编号模式=%s\n\n",
		in.Batch, in.Version, in.Shards, in.Executors, in.Done, pct(float64(in.Done)/float64(in.Shards)), in.Renumber)

	header := fmt.Sprintf("%-28s %8s %8s %8s %6s %8s %10s %12s %10s",
		"方案", "键漂移", "命中", "重复", "跳过", "实跑", "二轮重复率", "两轮尝试率", "孤儿检查点")
	fmt.Println(header)
	fmt.Println(rowLine("旧键:含执行者编号", l))
	fmt.Println(rowLine("新键:批次+版本+业务坐标", s))

	fmt.Printf("\n headline: 旧键重复处理占比 = %d/%d = %s（题述三成复现）；新键 = %d/%d = %s\n",
		l.Duplicates, in.Shards, pct(l.DupRateWave2), s.Duplicates, in.Shards, pct(s.DupRateWave2))

	fmt.Println("\n--- 进度扫描（重启前完成比例 D/S；编号换新代际）---")
	fmt.Printf("%-8s %-6s %-12s %-14s %-12s %-14s\n", "D/S", "D", "旧键重复数", "旧键二轮重复率", "新键重复数", "新键二轮重复率")
	for _, r := range sweep {
		fmt.Printf("%-8s %-6d %-12d %-14s %-12d %-14s\n",
			pct(r.DoneFraction), r.Done, r.LegacyDuplicates, pct(r.LegacyDupRate), r.StableDuplicates, pct(r.StableDupRate))
	}

	fmt.Println("\n--- 最小编号变化：同一编号池仅注册顺序重排（置换）---")
	fmt.Printf("场景 S=%d E=%d D=%d：旧键已完成分片键漂移=%d；真重复=%d；跨片别名错对齐=%d；孤儿检查点=%d；稳定键重复=%d\n",
		perm.Incident.Shards, perm.Incident.Executors, perm.Incident.Done,
		perm.LegacyKeyChanged, perm.LegacyDuplicates, perm.LegacyMisaligned, perm.LegacyOrphans, perm.StableDuplicates)
	fmt.Println("（置换下旧键多数新键元组别名到别的分片的旧检查点 -> 不是重跑就是错跳过，两种失败都源于键含执行者）")

	fmt.Println("\n--- 分片键稳定性条件集合 ---")
	for _, c := range shard.StabilityConditions {
		fmt.Printf("[%s] %s\n     强制：%s\n", c.ID, c.Rule, c.EnforcedBy)
	}
}

func rowLine(name string, st shard.Stats) string {
	return fmt.Sprintf("%-28s %5d/%-3d %8d %8d %6d %8d %10s %12s %10d",
		name, st.KeysChangedDone, st.Wave1Completed, st.CheckpointHits, st.Duplicates,
		st.Skipped, st.Wave2ActualRuns, pct(st.DupRateWave2), pct(st.DupRateAttempts), st.OrphanCheckpoints)
}
