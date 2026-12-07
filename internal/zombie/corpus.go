package zombie

import "fmt"

// AuditNow 是语料核对的固定观测时刻（整数秒时钟，与仓库其余包一致）。
const AuditNow = 1000

// Corpus 中的任务总数与注入僵尸数。13/100 = 13.0%，对应现场观测到的
// “僵尸占比一成三”。
const (
	CorpusTotal   = 100
	CorpusZombies = 13
)

// Profile 是一类语料任务的确定性画像：年龄区间相对于 AuditNow，
// Streak 是由该画像的扫描轨迹汇总出的“连续命中硬条件轮数”。
type Profile struct {
	Name     string
	Desc     string
	Count    int
	Zombie   bool
	HBAgeMin int
	HBAgeMax int
	PGAgeMin int
	PGAgeMax int
	Streak   int
}

// CorpusProfiles 固定的六类画像。
//
//	健康 87 条：
//	  healthy-fast        60 双信号新鲜
//	  healthy-long-step   12 长步骤但检查点在窗口内（进度年龄 40–80 < 90）
//	  healthy-hb-jitter    10 心跳抖动但未超 30s 硬超时（年龄 15–29）
//	  healthy-hb-blip      5  心跳通道短暂中断（年龄 35–70）但进度新鲜，
//	                          仅 1 轮命中（Streak=1），确认轮数=2 时不误杀
//	僵尸 13 条（13%）：
//	  zombie-frozen-beat   9  进程假死：心跳照常（年龄 0–10），进度停滞（≥120）
//	                          —— 单心跳版必然漏判的核心故障
//	  zombie-dead-no-beat  4  进程失联：心跳与进度都陈旧
func CorpusProfiles() []Profile {
	return []Profile{
		{Name: "healthy-fast", Desc: "健康：心跳与进度都新鲜", Count: 60,
			HBAgeMin: 0, HBAgeMax: 10, PGAgeMin: 0, PGAgeMax: 30, Streak: 0},
		{Name: "healthy-long-step", Desc: "健康：长步骤但有检查点推进", Count: 12,
			HBAgeMin: 0, HBAgeMax: 10, PGAgeMin: 40, PGAgeMax: 80, Streak: 0},
		{Name: "healthy-hb-jitter", Desc: "健康：心跳抖动未超硬超时", Count: 10,
			HBAgeMin: 15, HBAgeMax: 29, PGAgeMin: 5, PGAgeMax: 25, Streak: 0},
		{Name: "healthy-hb-blip", Desc: "健康：心跳短暂中断但进度新鲜（单轮抖动）", Count: 5,
			HBAgeMin: 35, HBAgeMax: 70, PGAgeMin: 5, PGAgeMax: 20, Streak: 1},
		{Name: "zombie-frozen-beat", Desc: "僵尸：假死，心跳照发、进度停滞", Count: 9, Zombie: true,
			HBAgeMin: 0, HBAgeMax: 10, PGAgeMin: 120, PGAgeMax: 300, Streak: 3},
		{Name: "zombie-dead-no-beat", Desc: "僵尸：失联，心跳与进度均陈旧", Count: 4, Zombie: true,
			HBAgeMin: 60, HBAgeMax: 300, PGAgeMin: 120, PGAgeMax: 300, Streak: 3},
	}
}

// CorpusRow 是一条带真值标签的语料行。
type CorpusRow struct {
	Task    Task
	Zombie  bool
	Profile string
}

// Corpus 是一次固定的语料快照。
type Corpus struct {
	Now  int
	Rows []CorpusRow
}

// lcg 是确定性线性同余发生器，保证语料时间戳在任何机器/重复运行下一致。
type lcg struct{ state uint64 }

func newLCG(seed uint64) *lcg { return &lcg{state: seed} }

func (g *lcg) next() uint64 {
	// Numerical Recipes LCG 参数。
	g.state = g.state*6364136223846793005 + 1442695040888963407
	return g.state
}

func (g *lcg) between(lo, hi int) int {
	if hi <= lo {
		return lo
	}
	return lo + int(g.next()%uint64(hi-lo+1))
}

// BuildCorpus 按固定画像与种子构造 100 条任务快照。
func BuildCorpus() Corpus {
	profiles := CorpusProfiles()
	g := newLCG(20261208)
	rows := make([]CorpusRow, 0, CorpusTotal)
	seq := 0
	zombies := 0
	for _, pr := range profiles {
		for i := 0; i < pr.Count; i++ {
			seq++
			hbAge := g.between(pr.HBAgeMin, pr.HBAgeMax)
			pgAge := g.between(pr.PGAgeMin, pr.PGAgeMax)
			if pr.Zombie {
				zombies++
			}
			id := fmt.Sprintf("task-%04d", seq)
			t := Task{
				ID:              id,
				State:           StateRunning,
				Attempt:         1,
				Worker:          "worker-" + id,
				CreatedAt:       AuditNow - 400,
				DispatchedAt:    AuditNow - 400,
				LastHeartbeatAt: AuditNow - hbAge,
				LastProgressAt:  AuditNow - pgAge,
				ProgressSeq:     1 + pgAge/10,
				Reassigns:       0,
				BadStreak:       pr.Streak,
				UpdatedAt:       AuditNow,
			}
			rows = append(rows, CorpusRow{Task: t, Zombie: pr.Zombie, Profile: pr.Name})
		}
	}
	if len(rows) != CorpusTotal || zombies != CorpusZombies {
		panic(fmt.Sprintf("语料规模异常: rows=%d zombies=%d", len(rows), zombies))
	}
	return Corpus{Now: AuditNow, Rows: rows}
}
