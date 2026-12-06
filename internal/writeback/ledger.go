package writeback

import "fmt"

// 本文件构造确定性的事故回放台账（无随机数、无外部数据），所有统计数字都由
// 这份台账经 ablations.go 的回放实算得到，测试对头条数字逐一锁死。
//
// 标准审计样本（与题述「重复记录占比一成八」对齐）：
//
//	N = 租户2 × 作业5 × 业务批次5 × 步骤2 × 结果实体5 = 500 条业务结果记录；
//	其中 R = 90 条在事故期被同批次重跑一次（确定性仿射抽样，占比 90/500 = 18.00%）。
//
// 每条记录的 Metric=1，因此自增表多出的 90 条重复行使下游 SUM 从 500 虚高到 590（+18%）。

// 维度取值刻意复用仓库已有词汇：作业是 gotask DAG，步骤对应 model.Step.Name，
// 实体坐标取自 internal/quota 的配额组名（online/batch/...）。
var (
	DimTenants  = []string{"t-a", "t-b"}
	DimJobs     = []string{"dag-settle", "dag-billing", "dag-rank", "dag-report", "dag-quota"}
	DimBatches  = []string{"B-20261202", "B-20261203", "B-20261204", "B-20261205", "B-20261206"}
	DimSteps    = []string{"agg", "writeback"}
	DimEntities = []string{"g-online", "g-batch", "g-core", "g-edge", "g-offline"}
)

const (
	// CanonicalN 标准样本的业务记录数。
	CanonicalN = 500
	// CanonicalReruns 标准样本中被重跑的记录数 = 500*18%。
	CanonicalReruns = 90
	// CanonicalDupRate 题述头条：重复记录占比一成八。
	CanonicalDupRate = 0.18

	baseClock int64 = 1_733_376_000 // 固定基准时钟（2024-12-05 附近的整数秒，仅作确定性时间戳）
)

// Identity 是一条业务结果记录的完整坐标与其平铺序号。
type Identity struct {
	Index  int
	Tenant string
	Job    string
	Batch  string
	Step   string
	Entity string
}

// BizKey 返回身份的完整业务键。
func (id Identity) BizKey() BizKey {
	return BizKey{Tenant: id.Tenant, Job: id.Job, Batch: id.Batch, Step: id.Step, Entity: id.Entity}
}

// Identities 按固定嵌套顺序生成全部 N 个业务身份。
//
//	index = (((tenant*J + job)*B + batch)*S + step)*E + entity
func Identities() []Identity {
	out := make([]Identity, 0, CanonicalN)
	for ti, t := range DimTenants {
		for ji, j := range DimJobs {
			for bi, b := range DimBatches {
				for si, s := range DimSteps {
					for ei, e := range DimEntities {
						idx := (((ti*len(DimJobs)+ji)*len(DimBatches)+bi)*len(DimSteps)+si)*len(DimEntities) + ei
						out = append(out, Identity{Index: idx, Tenant: t, Job: j, Batch: b, Step: s, Entity: e})
					}
				}
			}
		}
	}
	return out
}

// RerunSet 返回被重跑身份的平铺序号集合。
//
// 选择规则是确定性仿射置换：对 0..N-1 的平铺序号做 (37*i+11) mod N，
// 取残差最小的 R 个。37 与 500 互素，映射是置换，故恰好选出 R 个且
// 均匀散布在所有租户/作业/批次/步骤/实体维度上（不依赖随机种子，可逐位复现）。
func RerunSet(n, r int) map[int]bool {
	selected := map[int]bool{}
	type cand struct{ idx, residue int }
	cs := make([]cand, 0, n)
	for i := 0; i < n; i++ {
		cs = append(cs, cand{idx: i, residue: (37*i + 11) % n})
	}
	// 残差小者入选；残差相同按序号稳定，保证结果唯一。
	for _, c := range cs {
		if c.residue < r { // 仿射置换后每个残差恰出现一次，residue∈[0,r) 即 r 个
			selected[c.idx] = true
		}
	}
	if len(selected) != r {
		// 理论不可达；保留显式失败以防参数改动破坏锚点。
		panic(fmt.Sprintf("RerunSet: 期望 %d 个重跑身份，实际 %d", r, len(selected)))
	}
	return selected
}

// Phase 标记写回事件所处阶段/通道。
type Phase string

const (
	PhaseInitial       Phase = "initial"        // 首次生产写回
	PhaseRerun         Phase = "rerun"          // 同批次步骤重跑写回
	PhaseMigrateImport Phase = "migrate-import" // 迁移到新环境的首次导入
	PhaseMigrateRetry  Phase = "migrate-retry"  // 迁移任务至少一次重试的再导入
)

// WriteEvent 是台账中的一次写回尝试。
type WriteEvent struct {
	Seq     int
	Phase   Phase
	Channel string // "production" | "migration"
	Idx     int    // 对应的业务身份平铺序号
	Rec     Record // 写回记录（技术字段按该次尝试的真实取值填充）
}

// InitialEvents 生成 N 条首次生产写回事件。
func InitialEvents(ids []Identity) []WriteEvent {
	ev := make([]WriteEvent, 0, len(ids))
	for _, id := range ids {
		ev = append(ev, WriteEvent{
			Seq: len(ev), Phase: PhaseInitial, Channel: "production", Idx: id.Index,
			Rec: Record{
				Tenant: id.Tenant, Job: id.Job, Batch: id.Batch, Step: id.Step, Entity: id.Entity,
				RunID:      runIDOf(id.Index, false),
				WriteBatch: "WB-INIT",
				SourceEnv:  "prod",
				WrittenAt:  baseClock + int64(id.Index),
				Metric:     1,
			},
		})
	}
	return ev
}

// RerunEvents 为重跑集合中的身份各生成一条重跑写回事件。
// 业务键五字段与首次完全一致；变化的只有执行实例、回写批次、时钟与（自增表的）id。
func RerunEvents(ids []Identity, rerun map[int]bool) []WriteEvent {
	ev := make([]WriteEvent, 0, len(rerun))
	seq := 0
	for _, id := range ids {
		if !rerun[id.Index] {
			continue
		}
		ev = append(ev, WriteEvent{
			Seq: seq, Phase: PhaseRerun, Channel: "production", Idx: id.Index,
			Rec: Record{
				Tenant: id.Tenant, Job: id.Job, Batch: id.Batch, Step: id.Step, Entity: id.Entity,
				RunID:      runIDOf(id.Index, true), // 重跑是新的执行实例
				WriteBatch: "WB-RERUN-20261206",     // 重跑波次的回写批次（所有重跑同批）
				SourceEnv:  "prod",
				WrittenAt:  baseClock + 86400 + int64(id.Index),
				Metric:     1, // 同一计算的重跑结果，加性指标不变
			},
		})
		seq++
	}
	return ev
}

// MigrationEvents 生成迁移通道事件：M1 首次跨环境导入 + M2 迁移重试再导入。
// 迁移原样保留业务键五字段与源执行实例 RunID（行数据搬迁），
// 变化的是来源环境、回写批次、时钟与目标库自增 id。
func MigrationEvents(ids []Identity) (m1, m2 []WriteEvent) {
	m1 = make([]WriteEvent, 0, len(ids))
	m2 = make([]WriteEvent, 0, len(ids))
	for _, id := range ids {
		base := Record{
			Tenant: id.Tenant, Job: id.Job, Batch: id.Batch, Step: id.Step, Entity: id.Entity,
			RunID:  runIDOf(id.Index, false), // 迁移复制的是源行的执行实例号
			Metric: 1,
		}
		r1 := base
		r1.WriteBatch = "WB-MIG-1"
		r1.SourceEnv = "prod-new"
		r1.WrittenAt = baseClock + 2*86400 + int64(id.Index)
		m1 = append(m1, WriteEvent{Seq: len(m1), Phase: PhaseMigrateImport, Channel: "migration", Idx: id.Index, Rec: r1})

		r2 := base
		r2.WriteBatch = "WB-MIG-2" // 迁移任务重试：新的回写批次
		r2.SourceEnv = "prod-new"
		r2.WrittenAt = baseClock + 3*86400 + int64(id.Index)
		m2 = append(m2, WriteEvent{Seq: len(m2), Phase: PhaseMigrateRetry, Channel: "migration", Idx: id.Index, Rec: r2})
	}
	return m1, m2
}

func runIDOf(idx int, rerun bool) string {
	if rerun {
		return "run-" + pad4(idx) + "-rerun"
	}
	return "run-" + pad4(idx)
}

func pad4(i int) string {
	// 0..499 -> 定宽 4 位，保证日志/键排序稳定。
	digits := []byte("0000")
	v := i
	for p := 3; p >= 0; p-- {
		digits[p] = byte('0' + v%10)
		v /= 10
	}
	return string(digits)
}
