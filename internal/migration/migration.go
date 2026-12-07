// Package migration 模拟数据迁移在进程重启下的两版实现：
// 无原子切换点（旧实现）与有原子切换点（新实现），并核对半迁移条数。
//
// 模型：N 行数据从 v1 表迁到 v2 表，每行先写 v2、后删 v1，均为独立短事务；
// 全部写完后执行一次“切换事务”提交切换点标记。进程在任意行之后可能崩溃，
// 重启后续跑。读者按当前可判定的状态选版本读。
package migration

import (
	"errors"
	"math/rand"
)

// 标记字段（切换点必须落地的标记集合，全部写在同一切换事务里）。
const (
	// MarkerMigID 迁移批次 ID：把标记与本批数据绑定，防止串批误判。
	MarkerMigID = "migration_id"
	// MarkerSchemaFrom 源版本（如 v1），缺失则无法判定回退读哪边。
	MarkerSchemaFrom = "schema_from"
	// MarkerSchemaTo 目标版本（如 v2），读者据此路由。
	MarkerSchemaTo = "schema_to"
	// MarkerRowTotal 本批应迁移的总行数：与已提交行数对账，缺一即未写全。
	MarkerRowTotal = "row_total"
	// MarkerChecksum 全量新数据校验和：切换前证明“新数据已写全且无撕裂”。
	MarkerChecksum = "checksum"
	// MarkerState 状态机取值：PREPARE（回填中，不可切）/ SWITCHED（已切，读 v2）。
	MarkerState = "state"
	// MarkerCommittedAt 提交时间戳，与数据同一事务写入，标记与数据的时序锚点。
	MarkerCommittedAt = "committed_at"
)

// StatePrepare / StateSwitched 是 MarkerState 的两个合法取值。
const (
	StatePrepare  = "PREPARE"
	StateSwitched = "SWITCHED"
)

// RequiredMarkers 是切换点必须落地的最小标记集合，缺一不可切换。
var RequiredMarkers = []string{
	MarkerMigID,
	MarkerSchemaFrom,
	MarkerSchemaTo,
	MarkerRowTotal,
	MarkerChecksum,
	MarkerState,
	MarkerCommittedAt,
}

// 配置常量。
const (
	SchemaV1 = "v1"
	SchemaV2 = "v2"
)

var (
	// ErrMarkerMissing 表示切换点标记集合不完整，禁止切换/禁止按 v2 读。
	ErrMarkerMissing = errors.New("切换点标记缺失，状态不可判定")
	// ErrChecksumMismatch 表示新数据未写全或被撕裂，必须回滚到切换前状态。
	ErrChecksumMismatch = errors.New("新数据校验和不符，数据未写全")
	// ErrMarkerDataMismatch 表示标记与数据对不上（标记说已切，数据行数不符）。
	ErrMarkerDataMismatch = errors.New("标记与数据不一致")
)

// Row 是一行被迁移的数据，V1/V2 两个槽位表示它在两版表里是否存在。
type Row struct {
	ID    int
	InV1  bool
	InV2  bool
	Value int // 同一逻辑行在两版中的值，用于校验撕裂
}

// Marker 是迁移状态标记行；nil 表示标记尚不存在。
type Marker struct {
	MigID       string
	SchemaFrom  string
	SchemaTo    string
	RowTotal    int
	Checksum    int64
	State       string
	CommittedAt int64
}

// Complete 判断 SWITCHED 标记集合是否齐备且与目标数据对账一致。
func (m *Marker) Complete(total int, checksum int64) bool {
	if m == nil {
		return false
	}
	return m.MigID != "" &&
		m.SchemaFrom != "" &&
		m.SchemaTo != "" &&
		m.RowTotal == total &&
		m.Checksum == checksum &&
		m.State == StateSwitched &&
		m.CommittedAt > 0
}

// ValidPrepare 判断 PREPARE 标记是否合法（回填中：允许校验和为 0、状态为 PREPARE）。
func (m *Marker) ValidPrepare(total int) bool {
	if m == nil {
		return false
	}
	return m.MigID != "" &&
		m.SchemaFrom == SchemaV1 &&
		m.SchemaTo == SchemaV2 &&
		m.RowTotal == total &&
		m.State == StatePrepare &&
		m.CommittedAt > 0
}

// DB 是最小化的存储模型：两张表 + 一行标记，崩溃按“已提交事务”为界生效。
type DB struct {
	V1     map[int]*Row
	V2     map[int]*Row
	Marker *Marker
	// LastCommit 是最近一次提交的序号，模拟 WAL/事务日志，回滚即回到此前快照。
	LastCommit int
}

// NewDB 构造 N 行、全部位于 v1 的初始库并给出确定性校验和。
func NewDB(n int) *DB {
	db := &DB{V1: map[int]*Row{}, V2: map[int]*Row{}}
	for i := 0; i < n; i++ {
		db.V1[i] = &Row{ID: i, InV1: true, Value: 1000 + i}
	}
	return db
}

// Checksum 计算 v2 表当前全部行的校验和，全量写全时应与期望相等。
func (db *DB) Checksum() int64 {
	var sum int64
	for i := 0; i < len(db.V1)+len(db.V2); i++ {
		if r, ok := db.V2[i]; ok && r.InV2 {
			sum += int64(r.Value) + int64(r.ID)*7
		}
	}
	return sum
}

// ExpectedChecksum 是 N 行全部迁完后的目标校验和。
func ExpectedChecksum(n int) int64 {
	var sum int64
	for i := 0; i < n; i++ {
		sum += int64(1000+i) + int64(i)*7
	}
	return sum
}

// RowsInV2 返回 v2 现存行数。
func (db *DB) RowsInV2() int { return len(db.V2) }

// snapshot 是事务回滚用的深拷贝点。
type snapshot struct {
	v1     map[int]*Row
	v2     map[int]*Row
	marker *Marker
	commit int
}

func cloneRows(m map[int]*Row) map[int]*Row {
	out := make(map[int]*Row, len(m))
	for k, v := range m {
		r := *v
		out[k] = &r
	}
	return out
}

func (db *DB) snapshot() snapshot {
	var mk *Marker
	if db.Marker != nil {
		m := *db.Marker
		mk = &m
	}
	return snapshot{cloneRows(db.V1), cloneRows(db.V2), mk, db.LastCommit}
}

func (db *DB) restore(s snapshot) {
	db.V1, db.V2, db.Marker, db.LastCommit = s.v1, s.v2, s.marker, s.commit
}

// tx 在一个事务边界内执行 fn；crash=true 时事务整体回滚（模拟进程重启，
// 未提交事务的所有改动丢失），否则提交。
func (db *DB) tx(crash bool, fn func()) bool {
	s := db.snapshot()
	fn()
	if crash {
		db.restore(s)
		return false
	}
	db.LastCommit++
	return true
}

// copyRowBackfill 单行回填事务：写 v2 + 删 v1，原子可见。
func (db *DB) copyRowBackfill(id int, crash bool) bool {
	return db.tx(crash, func() {
		src := db.V1[id]
		db.V2[id] = &Row{ID: id, InV1: false, InV2: true, Value: src.Value}
		delete(db.V1, id)
	})
}

// beginMarker 在回填开始前以 PREPARE 状态落标记（同一事务，先于任何数据切换）。
func (db *DB) beginMarker(migID string, total int, now int64, crash bool) bool {
	return db.tx(crash, func() {
		db.Marker = &Marker{
			MigID:       migID,
			SchemaFrom:  SchemaV1,
			SchemaTo:    SchemaV2,
			RowTotal:    total,
			Checksum:    0, // 回填阶段尚无全量校验和
			State:       StatePrepare,
			CommittedAt: now,
		}
	})
}

// switchTx 是原子切换事务：校验新数据已写全，再把标记与数据在同一事务提交。
// 校验不过或 crash 时整体回滚，库回到“回填中、读 v1 路由”的同一状态。
func (db *DB) switchTx(migID string, total int, wantChecksum int64, now int64, crash bool) error {
	var err error
	db.tx(crash, func() {
		if len(db.V2) != total {
			err = ErrChecksumMismatch
			return
		}
		if got := db.Checksum(); got != wantChecksum {
			err = ErrChecksumMismatch
			return
		}
		db.Marker = &Marker{
			MigID:       migID,
			SchemaFrom:  SchemaV1,
			SchemaTo:    SchemaV2,
			RowTotal:    total,
			Checksum:    wantChecksum,
			State:       StateSwitched,
			CommittedAt: now,
		}
	})
	if crash {
		return ErrChecksumMismatch // 回滚后由调用方按未切换处理
	}
	return err
}

// MigrateOnce 执行一轮迁移直到完成或崩溃。crashAt 为崩溃点：
// 值 k（0<=k<=N）表示第 k 行回填事务崩溃；N+1 表示切换事务崩溃；<0 不崩。
// 有切换点版（atomic=true）：先 PREPARE 标记，再回填，最后原子切换。
// 无切换点版（atomic=false）：只回填，不写任何标记，读者无从判定版本。
func MigrateOnce(db *DB, n int, atomic bool, crashAt int, migID string, now int64) (crashed bool) {
	step := 0
	if atomic {
		if crashAt == step {
			db.beginMarker(migID, n, now, true)
			return true
		}
		db.beginMarker(migID, n, now, false)
	}
	for id := 0; id < n; id++ {
		step++
		if crashAt == step {
			db.copyRowBackfill(id, true)
			return true
		}
		db.copyRowBackfill(id, false)
	}
	if atomic {
		step++
		if crashAt == step {
			_ = db.switchTx(migID, n, ExpectedChecksum(n), now, true)
			return true
		}
		if err := db.switchTx(migID, n, ExpectedChecksum(n), now, false); err != nil {
			// 数据没写全就试图切换：事务回滚，状态保持 PREPARE。
			return false
		}
	}
	return false
}

// Resume 重启后续跑：有切换点版从标记可判定进度（v2 已提交的行跳过），
// 无切换点版只能靠扫描两表猜测，猜测本身就是半迁移的来源。
func Resume(db *DB, n int, atomic bool, crashAt int, migID string, now int64) (crashed bool) {
	if !atomic {
		// 无标记：把仍在 v1 的行继续搬走，崩溃点沿用本次调度的相对位置。
		step := 0
		for id := 0; id < n; id++ {
			if _, done := db.V2[id]; done {
				continue
			}
			if crashAt == step {
				db.copyRowBackfill(id, true)
				return true
			}
			db.copyRowBackfill(id, false)
			step++
		}
		return false
	}
	// 有标记：只在 PREPARE 状态续跑，SWITCHED 直接完成。
	if db.Marker != nil && db.Marker.State == StateSwitched {
		return false
	}
	step := 0
	for id := 0; id < n; id++ {
		if _, done := db.V2[id]; done {
			continue
		}
		if crashAt == step {
			db.copyRowBackfill(id, true)
			return true
		}
		db.copyRowBackfill(id, false)
		step++
	}
	if crashAt == step {
		_ = db.switchTx(migID, n, ExpectedChecksum(n), now, true)
		return true
	}
	_ = db.switchTx(migID, n, ExpectedChecksum(n), now, false)
	return false
}

// ReadVersion 是读者的版本路由判定。
// 有切换点版：仅当 SWITCHED 标记齐备且与数据对账一致才读 v2，否则读 v1。
// 无切换点版：标记恒为 nil，只能按“行在哪张表”读，必然出现同批跨版本混读。
func ReadVersion(db *DB, n int, atomic bool) (string, error) {
	if !atomic {
		return "", nil // 由 ReadRow 逐行落表，无全局判定点
	}
	want := ExpectedChecksum(n)
	if db.Marker == nil {
		return SchemaV1, nil // 回填尚未开始：整批仍在 v1
	}
	switch db.Marker.State {
	case StatePrepare:
		if !db.Marker.ValidPrepare(n) {
			// 有 PREPARE 标记但字段残缺：状态不可判定，拒绝猜测。
			return SchemaV1, ErrMarkerMissing
		}
		return SchemaV1, nil // 回填中：全部读者仍路由 v1
	case StateSwitched:
		if !db.Marker.Complete(n, want) {
			return SchemaV1, ErrMarkerMissing
		}
		if len(db.V2) != n || db.Checksum() != want {
			return SchemaV1, ErrMarkerDataMismatch
		}
		return SchemaV2, nil
	default:
		return SchemaV1, ErrMarkerMissing
	}
}

// ReadRow 模拟任务读一行：无切换点版逐行落表（混读），有切换点版整批同版。
func ReadRow(db *DB, rowID int, atomic bool) (schema string, value int, err error) {
	if atomic {
		ver, err := ReadVersion(db, len(db.V1)+len(db.V2), true)
		if err != nil {
			return "", 0, err
		}
		if ver == SchemaV2 {
			r, ok := db.V2[rowID]
			if !ok {
				return "", 0, ErrMarkerDataMismatch
			}
			return SchemaV2, r.Value, nil
		}
		// 路由 v1：已回填的行物理上只在 v2，但切换未发生，读者读到的仍是“v1 语义值”，
		// 由 v2 影子表提供同值数据，保证切换前所有行读到同一版本语义。
		if r, ok := db.V1[rowID]; ok {
			return SchemaV1, r.Value, nil
		}
		if r, ok := db.V2[rowID]; ok {
			return SchemaV1, r.Value, nil
		}
		return "", 0, ErrMarkerDataMismatch
	}
	if r, ok := db.V2[rowID]; ok {
		return SchemaV2, r.Value, nil
	}
	r, ok := db.V1[rowID]
	if !ok {
		return "", 0, ErrMarkerDataMismatch
	}
	return SchemaV1, r.Value, nil
}

// HalfMigratedRows 统计“读者视角下版本不一致”的行数口径：
// 无切换点版：同时存在 v1 残留与 v2 新行，混读行数 = 两表各自行数（全批皆受影响），
// 其中真正撕裂到“读到旧值/新值各一半”的行数取 min(v1, v2) 的两倍口径由调用方定；
// 这里返回 (v1 残留行数, v2 新行数)，半迁移条数 = 两者之和（整批无判定点）。
func HalfMigratedRows(db *DB) (leftInV1, inV2 int) {
	return len(db.V1), len(db.V2)
}

// MarkerMissing 模拟标记丢失/未写：把标记行抹掉，核对读者是否还能安全路由。
func MarkerMissing(db *DB) { db.Marker = nil }

// Trial 是一次带随机崩溃的完整迁移实验：迁移与读者并发，
// 进程每次在重启点上都有任务来读全量 N 行（题设“任务从迁移后的版本读”）。
type Trial struct {
	Atomic        bool
	N             int
	Rounds        int // 调度轮次（含首轮）
	Crashes       int
	HalfRounds    int  // 出现物理半迁移（两表都非空）的重启点个数
	HalfRows      int  // 各重启点半迁移行数合计
	MixedReads    int  // 无切换点版：重启点上读者跨版本混读的行数合计
	UnsafeReadsV2 int  // 无切换点版：重启点上读到“尚未迁完的 v2”的行数
	MarkerFaults  int  // 有切换点版：标记缺失/与数据对不上的次数
	AllReadV1     int  // 有切换点版：重启点上安全回退 v1 的行数
	HalfObserved  bool // 本次实验是否出现过半迁移状态
}

// RunTrial 驱动一次实验。q 为每个调度轮次发生一次崩溃的概率；
// 崩溃时崩点在“本轮剩余步数 + 1”内均匀取值（含本轮最后一步之后的切换事务）。
func RunTrial(rng *rand.Rand, n int, atomic bool, q float64, migID string) Trial {
	db := NewDB(n)
	tr := Trial{Atomic: atomic, N: n}
	clock := int64(1)

	// scheduleRound 跑一轮：决定是否崩溃及崩点，返回本轮是否崩了。
	scheduleRound := func(resume bool) bool {
		remaining := remainingSteps(db, n, atomic)
		crash := rng.Float64() < q
		crashAt := -1
		if crash {
			if remaining <= 0 {
				crash = false
			} else {
				crashAt = rng.Intn(remaining) // 0..remaining-1
			}
		}
		tr.Rounds++
		if resume {
			Resume(db, n, atomic, crashAt, migID, clock)
		} else {
			MigrateOnce(db, n, atomic, crashAt, migID, clock)
		}
		clock++
		if crash {
			tr.Crashes++
			observeRestart(db, atomic, n, &tr)
			return true
		}
		return false
	}

	// 首轮。
	scheduleRound(false)
	// 续跑直到终态。
	for guard := 0; guard < n+4; guard++ {
		if finished(db, n, atomic) {
			break
		}
		scheduleRound(true)
	}

	// 终态核对：有切换点版必须整批 v2 且标记齐备。
	if atomic {
		if _, err := ReadVersion(db, n, true); err != nil {
			tr.MarkerFaults++
		}
	}
	return tr
}

// remainingSteps 估算当前状态到终态还要多少个事务步（用于均匀抽崩点）。
func remainingSteps(db *DB, n int, atomic bool) int {
	left := 0
	for id := 0; id < n; id++ {
		if _, done := db.V2[id]; !done {
			left++
		}
	}
	if atomic && (db.Marker == nil || db.Marker.State != StateSwitched) {
		// 标记未 PREPARE 时多一步 beginMarker，再加一步切换事务。
		extra := 1
		if db.Marker == nil {
			extra = 2
		}
		return left + extra
	}
	return left
}

// finished 判断迁移是否到达终态。
func finished(db *DB, n int, atomic bool) bool {
	if atomic {
		return db.Marker != nil && db.Marker.State == StateSwitched
	}
	return len(db.V1) == 0 && len(db.V2) == n
}

// observeRestart 在每个重启点上：核对物理半迁移条数，并模拟任务读全量 N 行。
func observeRestart(db *DB, atomic bool, n int, tr *Trial) {
	v1, v2 := HalfMigratedRows(db)
	if v1 > 0 && v2 > 0 {
		tr.HalfRounds++
		tr.HalfRows += v1 + v2
		tr.HalfObserved = true
	}
	for id := 0; id < n; id++ {
		schema, _, err := ReadRow(db, id, atomic)
		if atomic {
			if err != nil {
				tr.MarkerFaults++
				continue
			}
			if schema == SchemaV1 {
				tr.AllReadV1++
			}
			continue
		}
		// 无切换点：读者逐行落表，两表都非空时同一批任务跨版本混读。
		if v1 > 0 && v2 > 0 {
			tr.MixedReads++
			if schema == SchemaV2 {
				tr.UnsafeReadsV2++
			}
		}
	}
}

// Summary 是多次实验的汇总。
type Summary struct {
	Trials         int
	CrashedTrials  int     // 发生过至少一次崩溃的实验数
	HalfTrials     int     // 出现过半迁移状态的实验数
	HalfRate       float64 // 半迁移实验占比 = HalfTrials / Trials
	TotalHalfRows  int     // 各重启点半迁移条数合计
	TotalMixedRead int     // 无切换点版混读行数合计
	UnsafeReadsV2  int     // 无切换点版读到半成品 v2 的行数合计
	MarkerFaults   int     // 有切换点版标记故障次数
	AllReadV1      int     // 有切换点版安全回退 v1 的行数合计
}

// Simulate 跑 trials 次独立实验并汇总。
func Simulate(seed int64, trials, n int, q float64, atomic bool) Summary {
	rng := rand.New(rand.NewSource(seed))
	s := Summary{Trials: trials}
	for i := 0; i < trials; i++ {
		tr := RunTrial(rng, n, atomic, q, "mig-001")
		if tr.Crashes > 0 {
			s.CrashedTrials++
		}
		if tr.HalfObserved {
			s.HalfTrials++
		}
		s.TotalHalfRows += tr.HalfRows
		s.TotalMixedRead += tr.MixedReads
		s.UnsafeReadsV2 += tr.UnsafeReadsV2
		s.MarkerFaults += tr.MarkerFaults
		s.AllReadV1 += tr.AllReadV1
	}
	s.HalfRate = float64(s.HalfTrials) / float64(trials)
	return s
}

// CalibrateQ 反解每轮崩溃概率 q，使无切换点版半迁移实验占比逼近 target（如 0.21）。
// 粗网格定位 + 少量二分细化。
func CalibrateQ(seed int64, trials, n int, target float64) float64 {
	lo, hi := 0.0, 1.0
	for g := 1; g <= 40; g++ {
		q := float64(g) / 40.0
		if Simulate(seed, trials, n, q, false).HalfRate >= target {
			hi = q
			lo = q - 1.0/40.0
			break
		}
	}
	for i := 0; i < 12; i++ {
		mid := (lo + hi) / 2
		if Simulate(seed, trials, n, mid, false).HalfRate < target {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2
}
