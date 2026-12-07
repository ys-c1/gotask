package zombie

import (
	"fmt"
	"strings"
)

// Confusion 是一个判定版本在语料上的混淆矩阵与误杀/漏判明细。
type Confusion struct {
	Key           string   `json:"key"`
	Title         string   `json:"title"`
	Mode          Mode     `json:"mode"`
	ConfirmRounds int      `json:"confirm_rounds"`
	Total         int      `json:"total"`
	ZombieTotal   int      `json:"zombie_total"`
	TP            int      `json:"tp"` // 判僵尸且真值僵尸：正确判定并将重派
	FP            int      `json:"fp"` // 判僵尸但真值健康：误杀（错误重派）
	FN            int      `json:"fn"` // 真值僵尸但未判僵尸：漏判（永不重派）
	TN            int      `json:"tn"` // 健康且未判僵尸
	FalseKilled   []string `json:"false_killed,omitempty"`
	Missed        []string `json:"missed,omitempty"`
	Convicted     []string `json:"convicted,omitempty"`
}

// 误杀 = FP：健康任务被判定僵尸并触发重派；
// 漏判 = FN：注入僵尸到核对时刻仍未被判定，任务继续卡死。
func (c Confusion) FalseKill() int { return c.FP }
func (c Confusion) Miss() int      { return c.FN }

// Precision/Recall 返回精确率/召回率；无判定时召回按 0 处理。
func (c Confusion) Precision() float64 {
	if c.TP+c.FP == 0 {
		return 0
	}
	return float64(c.TP) / float64(c.TP+c.FP)
}

func (c Confusion) Recall() float64 {
	if c.TP+c.FN == 0 {
		return 0
	}
	return float64(c.TP) / float64(c.TP+c.FN)
}

// EvalConfig 描述一次核对配置。
type EvalConfig struct {
	Key           string
	Title         string
	Mode          Mode
	ConfirmRounds int // 1 表示原始一判（无确认防抖）
}

// AuditConfigs 是摊开对照的四版配置：
// 前两行为“原始信号规则”（各版本按其字面规则一判），
// 后两行为“统一加连续确认”的公平对照，双信号确认版即落地方案。
func AuditConfigs() []EvalConfig {
	d := DefaultPolicy()
	raw := d
	raw.ConfirmRounds = 1
	return []EvalConfig{
		{Key: "single-raw", Title: "单心跳版·原始一判（现状规则：心跳超时即杀）", Mode: ModeSingleHeartbeat, ConfirmRounds: 1},
		{Key: "dual-raw", Title: "双信号版·原始一判（心跳∨进度任一超时）", Mode: ModeDualSignal, ConfirmRounds: 1},
		{Key: "single-confirmed", Title: "单心跳版·连续确认 2 轮（公平对照）", Mode: ModeSingleHeartbeat, ConfirmRounds: d.ConfirmRounds},
		{Key: "dual-confirmed", Title: "双信号版·连续确认 2 轮（落地方案）", Mode: ModeDualSignal, ConfirmRounds: d.ConfirmRounds},
	}
}

// Evaluate 在语料上跑一个配置，返回混淆矩阵。
func Evaluate(c Corpus, cfg EvalConfig, base Policy) Confusion {
	p := base
	p.ConfirmRounds = cfg.ConfirmRounds
	res := Confusion{
		Key:           cfg.Key,
		Title:         cfg.Title,
		Mode:          cfg.Mode,
		ConfirmRounds: cfg.ConfirmRounds,
		Total:         len(c.Rows),
	}
	for _, row := range c.Rows {
		t := row.Task // 副本：Detect 只读
		v := Detect(cfg.Mode, &t, c.Now, p)
		convicted := v.Kind == VerdictZombie
		if row.Zombie {
			res.ZombieTotal++
		}
		switch {
		case convicted && row.Zombie:
			res.TP++
			res.Convicted = append(res.Convicted, row.Task.ID)
		case convicted && !row.Zombie:
			res.FP++
			res.FalseKilled = append(res.FalseKilled, row.Task.ID)
			res.Convicted = append(res.Convicted, row.Task.ID)
		case !convicted && row.Zombie:
			res.FN++
			res.Missed = append(res.Missed, row.Task.ID)
		default:
			res.TN++
		}
	}
	return res
}

// ProfileStat 是画像级核对统计。
type ProfileStat struct {
	Profile Profile
	// DualConfirmed 是落地方案在该画像上的判定条数分布。
	ZombieVerdict  int
	AliveOrSuspect int
}

// AuditReport 是一次完整核对的结果。
type AuditReport struct {
	Now          int
	Total        int
	Zombies      int
	ZombieRatio  float64
	Policy       Policy
	Corpus       Corpus
	Runs         []Confusion
	ProfileStats []ProfileStat
	Transcript   string
}

// RunAudit 构造固定语料并跑完四版核对，附带端到端自动重派演示记录。
func RunAudit() AuditReport {
	c := BuildCorpus()
	base := DefaultPolicy()
	runs := make([]Confusion, 0, len(AuditConfigs()))
	for _, cfg := range AuditConfigs() {
		runs = append(runs, Evaluate(c, cfg, base))
	}
	stats := make([]ProfileStat, 0, len(CorpusProfiles()))
	// 画像级统计用 dual-confirmed 的判定明细与语料真值汇总。
	convictedSet := map[string]bool{}
	for _, id := range runs[3].Convicted {
		convictedSet[id] = true
	}
	for _, pr := range CorpusProfiles() {
		st := ProfileStat{Profile: pr}
		for _, row := range c.Rows {
			if row.Profile != pr.Name {
				continue
			}
			if convictedSet[row.Task.ID] {
				st.ZombieVerdict++
			} else {
				st.AliveOrSuspect++
			}
		}
		stats = append(stats, st)
	}
	return AuditReport{
		Now:          c.Now,
		Total:        len(c.Rows),
		Zombies:      CorpusZombies,
		ZombieRatio:  float64(CorpusZombies) / float64(CorpusTotal),
		Policy:       base,
		Corpus:       c,
		Runs:         runs,
		ProfileStats: stats,
		Transcript:   RescueTranscript(),
	}
}

// Markdown 生成可直接归档的中文核对报告。
func (r AuditReport) Markdown() string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	w("# 僵尸判定：双信号 vs 单心跳 核对报告")
	w("")
	w("- 观测时刻 now=%d（整数秒时钟），语料固定种子 20261208，可重复生成", r.Now)
	w("- 队列快照任务 **%d** 条，其中注入真值僵尸 **%d** 条，僵尸占比 **%.1f%%**（一成三）", r.Total, r.Zombies, r.ZombieRatio*100)
	w("- 阈值：心跳超时 %ds，进度停滞 %ds，连续确认 %d 轮，单任务最多重派 %d 次，扫描间隔 %ds",
		r.Policy.HeartbeatTimeout, r.Policy.ProgressTimeout, r.Policy.ConfirmRounds, r.Policy.MaxReassign, r.Policy.ScanEvery)
	w("")

	w("## 1. 僵尸判定的信号集合")
	w("")
	w("| 信号 | 持久化字段 | 新鲜判据（now 时刻） | 能识别的故障 |")
	w("| --- | --- | --- | --- |")
	w("| 心跳 `heartbeat` | `Task.LastHeartbeatAt` | `now-LastHeartbeatAt <= %ds` | 进程通道不可达：崩溃、断网、心跳协程死亡（`heartbeat_stale`） |", r.Policy.HeartbeatTimeout)
	w("| 进度 `progress` | `Task.LastProgressAt`（配合单调 `ProgressSeq`） | `now-LastProgressAt <= %ds` | 任务不推进：主线程/执行体假死，心跳却照常发送（`progress_stalled`） |", r.Policy.ProgressTimeout)
	w("| 租约代次 `lease` | `Task.State` / `Task.Attempt` | 仅 `State=running` 且属于当前 Attempt 代次 | 排除已完成/排队任务；重派 Attempt+1 并重置信号，旧代次信号不作数 |")
	w("| 连续确认 `streak` | `Task.BadStreak` | 同一硬条件连续命中 `>= %d` 轮 | 过滤心跳抖动/单次检查点延迟，防止误杀 |", r.Policy.ConfirmRounds)
	w("")
	w("**判定式**（双信号版）：")
	w("")
	w("```")
	w("可证明存活  := State==running 且 HB_age <= %d 且 PG_age <= %d", r.Policy.HeartbeatTimeout, r.Policy.ProgressTimeout)
	w("僵尸候选    := HB_age > %d  OR  PG_age > %d   // 任一硬信号失效", r.Policy.HeartbeatTimeout, r.Policy.ProgressTimeout)
	w("判定僵尸    := 僵尸候选 且 BadStreak >= %d    // 连续轮次确认", r.Policy.ConfirmRounds)
	w("处置        := 同轮自动重派（Attempt+1、重置两信号、分配新 worker）；")
	w("              Reassigns >= MaxReassign(%d) 时转 dead 终态并审计", r.Policy.MaxReassign)
	w("```")
	w("")
	w("单心跳版把判定式退化为 `僵尸候选 := HB_age > %d`，**完全不接入进度信号**：", r.Policy.HeartbeatTimeout)
	w("对“心跳照发、进度停滞”的假死任务永远输出 alive——这正是任务永不重派的根因。")
	w("")

	w("## 2. 语料画像（真值标签）")
	w("")
	w("| 画像 | 条数 | 真值僵尸 | 心跳年龄 | 进度年龄 | 连续命中轮数 | 说明 |")
	w("| --- | ---: | :---: | --- | --- | ---: | --- |")
	for _, st := range r.ProfileStats {
		p := st.Profile
		w("| `%s` | %d | %v | [%d,%d]s | [%d,%d]s | %d | %s |",
			p.Name, p.Count, p.Zombie, p.HBAgeMin, p.HBAgeMax, p.PGAgeMin, p.PGAgeMax, p.Streak, p.Desc)
	}
	w("")

	w("## 3. 误杀与漏判条数核对（同一语料、同一观测时刻）")
	w("")
	w("| 版本配置 | TP 正确判定 | **FP 误杀** | **FN 漏判** | TN 正确放行 | 精确率 | 召回率 |")
	w("| --- | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, c := range r.Runs {
		w("| %s | %d | **%d** | **%d** | %d | %.1f%% | %.1f%% |",
			c.Title, c.TP, c.FP, c.FN, c.TN, c.Precision()*100, c.Recall()*100)
	}
	w("")
	dual := r.Runs[3]
	singleConf := r.Runs[2]
	singleRaw := r.Runs[0]
	dualRaw := r.Runs[1]
	w("**核对结论（条数均可由 `go test ./internal/zombie/ -run TestAuditCounts -v` 复算）：**")
	w("")
	w("- 僵尸占比：%d/%d = **%.1f%%**，与现场“一成三”一致。", r.Zombies, r.Total, r.ZombieRatio*100)
	w("- 单心跳版（现状）：")
	w("  - 原始一判：误杀 **%d** 条（`%s`，即 `healthy-hb-blip`：心跳短暂中断但进度新鲜）；",
		singleRaw.FP, strings.Join(singleRaw.FalseKilled, "、"))
	w("    漏判 **%d** 条，全部是 `zombie-frozen-beat` 假死任务（`%s`）——心跳一直照发，规则判它们存活，永不重派。",
		singleRaw.FN, strings.Join(singleRaw.Missed, "、"))
	w("  - 加同样的 2 轮确认后：误杀降为 **%d**（抖动只命中 1 轮被放行），但漏判仍有 **%d** 条（`%s`）——",
		singleConf.FP, singleConf.FN, strings.Join(singleConf.Missed, "、"))
	w("    确认机制只能防抖动误杀，**补不上“不看进度”的信号缺口**，9 个假死进程依旧卡死。")
	w("- 双信号版：")
	w("  - 原始一判：漏判 **%d**（13 个僵尸全部抓到），但有 **%d** 条误杀（同一批心跳抖动任务，一判即杀）。", dualRaw.FN, dualRaw.FP)
	w("  - 落地配置（双信号 + 2 轮确认 + 自动重派）：**误杀 %d 条、漏判 %d 条**，TP=%d、TN=%d；",
		dual.FP, dual.FN, dual.TP, dual.TN)
	w("    13 个僵尸（9 个假死 + 4 个失联）全部在确认后轮次内被判定并自动重派；5 个心跳抖动任务因仅命中 1 轮被放行。")
	w("")
	w("误杀明细（各配置 FP 任务 ID）：")
	for _, c := range r.Runs {
		if len(c.FalseKilled) > 0 {
			w("- %s：%s", c.Key, strings.Join(c.FalseKilled, ", "))
		} else {
			w("- %s：无", c.Key)
		}
	}
	w("")
	w("漏判明细（各配置 FN 任务 ID）：")
	for _, c := range r.Runs {
		if len(c.Missed) > 0 {
			w("- %s（%d 条）：%s", c.Key, c.FN, strings.Join(c.Missed, ", "))
		} else {
			w("- %s：无", c.Key)
		}
	}
	w("")

	w("## 4. 持久化与重启回查")
	w("")
	w("- 队列任务记录落盘 `<dir>/tasks.json`（临时文件 + fsync + rename 原子替换），")
	w("  每条任务带 `last_heartbeat_at` 与 `last_progress_at`；`NewFileStore` 启动即加载。")
	w("- 进度/判定/重派事件追加到 `<dir>/events.jsonl`，可回放最近一次进度时间（`Journal.LastProgress`），")
	w("  与任务记录的 `LastProgressAt` 交叉印证。")
	w("- 连续确认计数 `bad_streak` 同样持久化：扫描中途重启，确认进度不丢。")
	w("- 测试 `TestFileStoreRestartKeepsProgressAndStreak` 验证：写入进度后重建 FileStore/Journal/Registry，")
	w("  重启后依据持久化的 LastProgressAt 仍能判出进度停滞，并在第二轮确认后自动重派。")
	w("")

	w("## 5. 端到端自动重派演示（真实 Registry.Scan 驱动，固定时钟）")
	w("")
	w("```")
	w("%s", r.Transcript)
	w("```")
	w("")
	w("## 6. 复现方式")
	w("")
	w("```bash")
	w("make test                         # vet + 全部测试（含本报告条数断言）")
	w("go run ./cmd/gotask zombie        # 打印本报告")
	w("go test ./internal/zombie/ -v     # 判定/持久化/重派/语料核对用例")
	w("```")
	w("")
	return b.String()
}
