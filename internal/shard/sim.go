package shard

import "fmt"

// Scheme 标识两种分片键方案。
type Scheme string

const (
	// SchemeLegacyExec 是旧方案：分片键含执行者编号与执行者内槽位。
	SchemeLegacyExec Scheme = "legacy-executor-key"
	// SchemeStableBiz 是新方案：键 = 批次 + 计划版本 + 业务分片坐标，与执行者无关。
	SchemeStableBiz Scheme = "stable-batch-version-partition"
)

// RenumberMode 描述重启后执行者编号的变化方式。
type RenumberMode string

const (
	// RenumberFresh 重启后编号属于全新代际（新进程实例号/注册序号递增/随机执行者 ID），
	// 与首轮编号空间不相交。这与事故中「重启后编号变化、旧检查点全部查不到」的口径一致。
	RenumberFresh RenumberMode = "fresh-generation"
	// RenumberPermute 编号池仍是同一组数字，但注册/编排顺序重排（一个置换）。
	// 这是编号变化的最小形式，用于证明仅重排也足以使含执行者的键漂移，
	// 并暴露键元组跨分片别名导致的错对齐。
	RenumberPermute RenumberMode = "permutation"
)

// Incident 是一次「首轮处理到 Done 个分片时重启 → 重新分片全量重投」的确定性事故参数。
type Incident struct {
	Batch     string
	Version   string
	Shards    int          // S：分片总数
	Executors int          // E：执行者数
	Done      int          // D：重启前已完成并写入检查点的分片数（业务顺序前 D 个）
	Rotation  int          // 重启后执行者编号轮换量 R
	Renumber  RenumberMode // 编号变化方式
}

// DefaultIncident 返回与题述统计对齐的标准场景：
// 1000 个分片、8 个执行者、重启前完成 300 个（30%），重启后编号全部换新代际。
func DefaultIncident() Incident {
	return Incident{
		Batch:     "B-20261207-SHARD",
		Version:   "v1",
		Shards:    1000,
		Executors: 8,
		Done:      300,
		Rotation:  1,
		Renumber:  RenumberFresh,
	}
}

// Row 是单个分片在两轮之间的对照明细。
type Row struct {
	Shard         int    `json:"shard"`
	DoneWave1     bool   `json:"done_wave1"`
	KeyWave1      string `json:"key_wave1"`
	KeyWave2      string `json:"key_wave2"`
	KeyChanged    bool   `json:"key_changed"`
	CheckpointHit bool   `json:"checkpoint_hit"`
	Misaligned    bool   `json:"misaligned"` // 命中的却是别的分片的旧检查点
	Duplicate     bool   `json:"duplicate"`  // 已完成分片在第二轮被重复执行
}

// Stats 是一个方案在一次重启回放中的统计结果。
type Stats struct {
	Scheme   Scheme   `json:"scheme"`
	Incident Incident `json:"incident"`

	Shards          int `json:"shards"`
	Wave1Completed  int `json:"wave1_completed"`
	Wave2Dispatched int `json:"wave2_dispatched"`

	// KeysChangedDone：首轮已完成分片中，两轮键字符串不同的数量。
	KeysChangedDone int `json:"keys_changed_done"`
	// CheckpointHits：第二轮用新键查到旧检查点的分片数（应为跳过数）。
	CheckpointHits int `json:"checkpoint_hits"`
	// MisalignedHits：检查点命中但记录属于另一个分片（键别名）的数量。
	MisalignedHits int `json:"misaligned_hits"`
	// Duplicates：已完成但第二轮未命中自己的检查点、从而被重复执行的分片数。
	Duplicates int `json:"duplicates"`
	// Skipped：第二轮因命中检查点而跳过的分片数。
	Skipped int `json:"skipped"`
	// Wave2ActualRuns：第二轮实际发起执行的分片数 = S - Skipped。
	Wave2ActualRuns int `json:"wave2_actual_runs"`
	// OrphanCheckpoints：首轮检查点中，第二轮没有被同一业务分片重新关联的条数。
	OrphanCheckpoints int `json:"orphan_checkpoints"`

	// DupRateWave2：第二轮重投中重复处理占比 = Duplicates / S（题述「三成」口径）。
	DupRateWave2 float64 `json:"dup_rate_wave2"`
	// DupRateAttempts：两轮全部实际执行尝试中重复占比 = Duplicates / (D + Wave2ActualRuns)。
	DupRateAttempts float64 `json:"dup_rate_attempts"`
	// KeyChangeRateDone：已完成分片的键漂移比例 = KeysChangedDone / D。
	KeyChangeRateDone float64 `json:"key_change_rate_done"`

	Rows []Row `json:"rows,omitempty"`
}

// WaveKey 返回某分片在指定轮次（1=首轮，2=重启后重分片）下、
// 给定方案的分片键字符串。它是两种键方案的唯一权威实现，统计与证明共用。
func WaveKey(in Incident, scheme Scheme, wave, shard int) string {
	switch scheme {
	case SchemeStableBiz:
		// 稳定键：批次 + 版本 + 业务分片坐标。与 wave/执行者完全无关。
		return MustKey(in.Batch, in.Version, PartitionID(shard)).String()
	case SchemeLegacyExec:
		g := shard % in.Executors // 业务分片组（按模 E 分组）
		slot := shard / in.Executors
		execToken := legacyExecToken(in, wave, g)
		return fmt.Sprintf("%s%s%s%s%sexec-%s%sslot-%d",
			KeyPrefix, KeySep, in.Batch, KeySep, in.Version, execToken, KeySep, slot)
	default:
		return ""
	}
}

// legacyExecToken 计算旧键中的执行者编号组件。
func legacyExecToken(in Incident, wave, group int) string {
	if wave == 1 {
		return fmt.Sprintf("%d", group)
	}
	switch in.Renumber {
	case RenumberPermute:
		return fmt.Sprintf("%d", (group+in.Rotation)%in.Executors)
	case RenumberFresh:
		fallthrough
	default:
		// 重启后新代际编号：取值空间与首轮不相交（E+group），
		// 对应新进程/新注册序号/随机实例号导致的编号变化。
		return fmt.Sprintf("g2-%d", in.Executors+group)
	}
}

// Replay 在同一事故轨迹上回放指定键方案，返回对照统计。
//
// 回放模型（确定性、无随机）：
//  1. 首轮按业务顺序执行前 D 个分片，每完成一个就以「当轮键」写检查点 cp1；
//  2. 重启后重新分片，全量 S 个分片重新入队，消费者用「第二轮键」查 cp1；
//  3. 命中自己的检查点 -> 跳过；命中别人的键（别名）-> 错对齐；
//     已完成却未命中 -> 重复执行；未完成分片 -> 正常首次执行。
func Replay(in Incident, scheme Scheme) Stats {
	if in.Shards <= 0 {
		in.Shards = DefaultIncident().Shards
	}
	if in.Executors <= 0 {
		in.Executors = DefaultIncident().Executors
	}
	if in.Done < 0 {
		in.Done = 0
	}
	if in.Done > in.Shards {
		in.Done = in.Shards
	}

	cp1 := make(map[string]int, in.Done) // 首轮键 -> 分片号
	for s := 0; s < in.Done; s++ {
		cp1[WaveKey(in, scheme, 1, s)] = s
	}

	st := Stats{
		Scheme:          scheme,
		Incident:        in,
		Shards:          in.Shards,
		Wave1Completed:  in.Done,
		Wave2Dispatched: in.Shards,
		Rows:            make([]Row, 0, in.Shards),
	}

	resolvedByOwnKey := make(map[string]bool) // cp1 键是否被同一分片的二轮查询正确关联
	for s := 0; s < in.Shards; s++ {
		k1 := WaveKey(in, scheme, 1, s)
		k2 := WaveKey(in, scheme, 2, s)
		row := Row{Shard: s, DoneWave1: s < in.Done, KeyWave1: k1, KeyWave2: k2, KeyChanged: k1 != k2}

		if s < in.Done && row.KeyChanged {
			st.KeysChangedDone++
		}

		if s < in.Done {
			if owner, ok := cp1[k2]; ok {
				row.CheckpointHit = true
				st.CheckpointHits++
				if owner != s {
					row.Misaligned = true
					st.MisalignedHits++
				} else {
					resolvedByOwnKey[k2] = true
					st.Skipped++
				}
			} else {
				row.Duplicate = true
				st.Duplicates++
			}
		}
		st.Rows = append(st.Rows, row)
	}

	// 孤儿检查点：首轮 D 条记录中，没有被「同一业务分片」的二轮键命中的。
	for k := range cp1 {
		if !resolvedByOwnKey[k] {
			st.OrphanCheckpoints++
		}
	}

	st.Wave2ActualRuns = in.Shards - st.Skipped
	if in.Shards > 0 {
		st.DupRateWave2 = float64(st.Duplicates) / float64(in.Shards)
	}
	attempts := in.Done + st.Wave2ActualRuns
	if attempts > 0 {
		st.DupRateAttempts = float64(st.Duplicates) / float64(attempts)
	}
	if in.Done > 0 {
		st.KeyChangeRateDone = float64(st.KeysChangedDone) / float64(in.Done)
	}
	return st
}

// ReplayBoth 在同一事故上并排回放两种方案，返回 (旧键统计, 新键统计)。
func ReplayBoth(in Incident) (legacy, stable Stats) {
	return Replay(in, SchemeLegacyExec), Replay(in, SchemeStableBiz)
}
