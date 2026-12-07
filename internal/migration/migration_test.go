package migration

import (
	"errors"
	"math/rand"
	"testing"
)

// 无切换点版：中途崩溃后两表各有数据，读者逐行落表必然跨版本混读。
// 崩溃点语义：crashAt=k 表示第 k 个事务回滚，此前 k 个事务已提交（v2=k，v1=n-k）。
func TestNoSwitch_HalfMigrationAndMixedRead(t *testing.T) {
	const n = 100
	db := NewDB(n)
	if crashed := MigrateOnce(db, n, false, 40, "mig-001", 1); !crashed {
		t.Fatal("应在第 40 个事务崩溃")
	}
	v1, v2 := HalfMigratedRows(db)
	if v1 != 61 || v2 != 39 {
		t.Fatalf("半迁移行数不对：v1=%d v2=%d，应为 61/39", v1, v2)
	}
	if db.Marker != nil {
		t.Fatal("无切换点版不应有任何标记")
	}
	schema0, _, _ := ReadRow(db, 0, false)
	schema99, _, _ := ReadRow(db, 99, false)
	if schema0 != SchemaV2 || schema99 != SchemaV1 {
		t.Fatalf("应出现跨版本混读：row0=%s row99=%s", schema0, schema99)
	}
	// 半迁移条数 = 两表行数之和：整批 100 行全部落在“无判定点”口径内。
	if v1+v2 != n {
		t.Fatalf("半迁移条数应为全批 %d，实际 %d", n, v1+v2)
	}
}

// 有切换点版：回填阶段无论崩多少次，读者一律路由 v1，混读为 0。
func TestAtomicSwitch_NoMixedReadDuringBackfill(t *testing.T) {
	const n = 100
	db := NewDB(n)
	if crashed := MigrateOnce(db, n, true, 40, "mig-001", 1); !crashed {
		t.Fatal("应在回填中途崩溃")
	}
	v1, v2 := HalfMigratedRows(db)
	if v1 != 61 || v2 != 39 {
		t.Fatalf("物理上仍是半迁移：v1=%d v2=%d", v1, v2)
	}
	if db.Marker == nil || db.Marker.State != StatePrepare {
		t.Fatal("PREPARE 标记应与回填进度共存")
	}
	ver, err := ReadVersion(db, n, true)
	if err != nil || ver != SchemaV1 {
		t.Fatalf("回填中必须整批读 v1：ver=%s err=%v", ver, err)
	}
	for id := 0; id < n; id++ {
		schema, _, err := ReadRow(db, id, true)
		if err != nil || schema != SchemaV1 {
			t.Fatalf("第 %d 行不应混读：schema=%s err=%v", id, schema, err)
		}
	}
}

// 续跑完成后：切换事务原子提交，整批同一版本，标记与数据对账一致。
func TestAtomicSwitch_ResumeAndSwitch(t *testing.T) {
	const n = 100
	db := NewDB(n)
	MigrateOnce(db, n, true, 40, "mig-001", 1)
	if crashed := Resume(db, n, true, -1, "mig-001", 2); crashed {
		t.Fatal("本轮不应再崩")
	}
	if len(db.V1) != 0 || len(db.V2) != n {
		t.Fatalf("终态数据不对：v1=%d v2=%d", len(db.V1), len(db.V2))
	}
	ver, err := ReadVersion(db, n, true)
	if err != nil || ver != SchemaV2 {
		t.Fatalf("切换后应整批读 v2：ver=%s err=%v", ver, err)
	}
	if !db.Marker.Complete(n, ExpectedChecksum(n)) {
		t.Fatal("SWITCHED 标记集合不齐备")
	}
}

// 切换事务崩溃：整体回滚到 PREPARE 同一状态，标记与数据不会对不上。
func TestSwitchTxCrash_RollsBackToSameState(t *testing.T) {
	const n = 100
	db := NewDB(n)
	// 回填全部完成，崩溃点设在切换事务（n+1）。
	crashed := MigrateOnce(db, n, true, n+1, "mig-001", 1)
	if !crashed {
		t.Fatal("切换事务应崩溃")
	}
	if db.Marker == nil || db.Marker.State != StatePrepare {
		t.Fatal("切换事务回滚后必须仍是 PREPARE，不能留下半个 SWITCHED 标记")
	}
	if len(db.V2) != n || len(db.V1) != 0 {
		t.Fatalf("回滚只应撤回标记事务，已提交的回填数据保留：v1=%d v2=%d", len(db.V1), len(db.V2))
	}
	if ver, err := ReadVersion(db, n, true); err != nil || ver != SchemaV1 {
		t.Fatalf("回滚后路由必须仍是 v1：ver=%s err=%v", ver, err)
	}
	if crashed := Resume(db, n, true, -1, "mig-001", 2); crashed {
		t.Fatal("续跑不应崩溃")
	}
	if ver, _ := ReadVersion(db, n, true); ver != SchemaV2 {
		t.Fatalf("重放后应读到 v2：%s", ver)
	}
}

// 写一半就切：行数/校验和不符，切换事务拒绝并回滚，不制造半迁移可见性。
func TestSwitchBeforeFullyWritten_Rejected(t *testing.T) {
	const n = 100
	db := NewDB(n)
	db.beginMarker("mig-001", n, 1, false)
	for id := 0; id < 30; id++ {
		db.copyRowBackfill(id, false)
	}
	err := db.switchTx("mig-001", n, ExpectedChecksum(n), 2, false)
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("数据未写全必须拒绝切换：%v", err)
	}
	if db.Marker.State != StatePrepare {
		t.Fatal("拒绝后标记必须回滚为 PREPARE")
	}
	if ver, _ := ReadVersion(db, n, true); ver != SchemaV1 {
		t.Fatalf("拒绝切换后必须仍读 v1：%s", ver)
	}
}

// 标记集合圈定：七个字段缺一即视为标记缺失，禁止按 v2 路由。
func TestRequiredMarkerSet_MissingAnyField(t *testing.T) {
	const n = 10
	want := ExpectedChecksum(n)
	full := func() *Marker {
		return &Marker{
			MigID: "mig-001", SchemaFrom: SchemaV1, SchemaTo: SchemaV2,
			RowTotal: n, Checksum: want, State: StateSwitched, CommittedAt: 9,
		}
	}
	blank := func(mut func(*Marker)) *Marker {
		m := full()
		mut(m)
		return m
	}
	cases := map[string]*Marker{
		"缺 migration_id": blank(func(m *Marker) { m.MigID = "" }),
		"缺 schema_from":  blank(func(m *Marker) { m.SchemaFrom = "" }),
		"缺 schema_to":    blank(func(m *Marker) { m.SchemaTo = "" }),
		"缺 row_total":    blank(func(m *Marker) { m.RowTotal = 0 }),
		"缺 checksum":     blank(func(m *Marker) { m.Checksum = 0 }),
		"缺 state":        blank(func(m *Marker) { m.State = "" }),
		"缺 committed_at": blank(func(m *Marker) { m.CommittedAt = 0 }),
		"row_total 对不上":  blank(func(m *Marker) { m.RowTotal = n - 1 }),
		"checksum 对不上":   blank(func(m *Marker) { m.Checksum = want - 1 }),
	}
	for name, m := range cases {
		if m.Complete(n, want) {
			t.Fatalf("%s 时 Complete 必须为 false", name)
		}
	}
	if len(RequiredMarkers) != 7 {
		t.Fatalf("切换点标记集合应为 7 个字段，实际 %d", len(RequiredMarkers))
	}
	if !full().Complete(n, want) {
		t.Fatal("齐备标记应通过")
	}
}

// 标记缺失时的半迁移条数核对：抹掉标记后，物理半迁移一行不少；
// 读者拒绝猜测、安全回退 v1，混读为 0；残缺的 SWITCHED 标记必须显式报错。
func TestMarkerMissing_HalfMigrationAccounting(t *testing.T) {
	const n = 100
	db := NewDB(n)
	MigrateOnce(db, n, true, 40, "mig-001", 1) // v2=39, v1=61，PREPARE
	MarkerMissing(db)
	v1, v2 := HalfMigratedRows(db)
	if v1 != 61 || v2 != 39 {
		t.Fatalf("物理半迁移条数不受标记丢失影响：v1=%d v2=%d", v1, v2)
	}
	// 标记为 nil 按“回填尚未开始”安全处理：回退 v1，不产生混读。
	if ver, err := ReadVersion(db, n, true); err != nil || ver != SchemaV1 {
		t.Fatalf("标记缺失应安全回退 v1：ver=%s err=%v", ver, err)
	}
	// 危险态 1：标记自称已切但字段残缺。
	db.Marker = &Marker{MigID: "mig-001", State: StateSwitched}
	if _, err := ReadVersion(db, n, true); !errors.Is(err, ErrMarkerMissing) {
		t.Fatalf("残缺 SWITCHED 标记必须报 ErrMarkerMissing：%v", err)
	}
	// 危险态 2：标记齐备、自称已切，但数据只有 39 行在 v2——标记与数据对不上。
	db.Marker = &Marker{
		MigID: "mig-001", SchemaFrom: SchemaV1, SchemaTo: SchemaV2,
		RowTotal: n, Checksum: ExpectedChecksum(n), State: StateSwitched, CommittedAt: 9,
	}
	if _, err := ReadVersion(db, n, true); !errors.Is(err, ErrMarkerDataMismatch) {
		t.Fatalf("标记与数据行数对不上必须报 ErrMarkerDataMismatch：%v", err)
	}
}

// 两版并排：标定到半迁移占比 21%，有切换点版混读与标记故障恒为 0。
func TestSimulate_TwoVersionsSideBySide(t *testing.T) {
	const (
		seed   = 20261208
		trials = 800
		n      = 200
	)
	q := CalibrateQ(seed, trials, n, 0.21)
	bad := Simulate(seed, trials, n, q, false)
	good := Simulate(seed, trials, n, q, true)

	t.Logf("标定每轮崩溃概率 q=%.4f", q)
	t.Logf("无切换点：半迁移实验占比 %.4f（目标 0.21），半迁移条数合计 %d，混读行数 %d（其中读到半成品 v2 %d 行）",
		bad.HalfRate, bad.TotalHalfRows, bad.TotalMixedRead, bad.UnsafeReadsV2)
	t.Logf("有切换点：半迁移实验占比 %.4f（物理中间态同量级），半迁移条数合计 %d，混读行数 %d，安全回退 v1 %d 行，标记故障 %d",
		good.HalfRate, good.TotalHalfRows, good.TotalMixedRead, good.AllReadV1, good.MarkerFaults)

	if d := bad.HalfRate - 0.21; d > 0.02 || d < -0.02 {
		t.Fatalf("无切换点半迁移占比应复现 21%%，实际 %.4f", bad.HalfRate)
	}
	if bad.TotalMixedRead == 0 || bad.UnsafeReadsV2 == 0 {
		t.Fatal("无切换点版必须产生实际混读，且有人读到半成品 v2")
	}
	if good.TotalMixedRead != 0 {
		t.Fatalf("有切换点版混读必须为 0，实际 %d", good.TotalMixedRead)
	}
	if good.MarkerFaults != 0 {
		t.Fatalf("有切换点版标记与数据对不上的故障必须为 0，实际 %d", good.MarkerFaults)
	}
	// 物理半迁移两版同量级（崩在同样的位置），原子切换点消灭的是“可判定性缺失”而非物理中间态。
	if good.TotalHalfRows == 0 || bad.TotalHalfRows == 0 {
		t.Fatal("两版都应观测到物理半迁移中间态")
	}
}

// 固定崩溃点的单案对照：同库同崩点，两版读者行为直接可比。
func TestSameCrashPoint_DirectComparison(t *testing.T) {
	const n = 50
	dbBad := NewDB(n)
	dbGood := NewDB(n)
	MigrateOnce(dbBad, n, false, 20, "mig-001", 1)
	MigrateOnce(dbGood, n, true, 20, "mig-001", 1)

	badV1, badV2 := HalfMigratedRows(dbBad)
	goodV1, goodV2 := HalfMigratedRows(dbGood)
	if badV1 != goodV1 || badV2 != goodV2 {
		t.Fatalf("同崩点物理状态应一致：bad(%d/%d) good(%d/%d)", badV1, badV2, goodV1, goodV2)
	}
	// 无切换点：重启点上 50 行任务跨版本混读，20 行读到半成品 v2。
	mixed := 0
	unsafeV2 := 0
	for id := 0; id < n; id++ {
		schema, _, _ := ReadRow(dbBad, id, false)
		mixed++
		if schema == SchemaV2 {
			unsafeV2++
		}
	}
	// 有切换点：同样 50 行全部安全读 v1，零混读。
	for id := 0; id < n; id++ {
		schema, _, err := ReadRow(dbGood, id, true)
		if err != nil || schema != SchemaV1 {
			t.Fatalf("有切换点版第 %d 行必须安全读 v1：schema=%s err=%v", id, schema, err)
		}
	}
	t.Logf("同崩点（v1=%d/v2=%d）：无切换点混读 %d 行、半成品 v2 读取 %d 行；有切换点混读 0 行",
		badV1, badV2, mixed, unsafeV2)
}

// 随机性自检：不同种子下结论稳定，有切换点版始终零混读零标记故障。
func TestAcrossSeeds_ConclusionStable(t *testing.T) {
	const n, trials = 100, 200
	for _, seed := range []int64{1, 7, 42, 100, 2026} {
		rng := rand.New(rand.NewSource(seed))
		_ = rng
		bad := Simulate(seed, trials, n, 0.25, false)
		good := Simulate(seed, trials, n, 0.25, true)
		if good.TotalMixedRead != 0 || good.MarkerFaults != 0 {
			t.Fatalf("种子 %d：有切换点版出现混读 %d / 标记故障 %d", seed, good.TotalMixedRead, good.MarkerFaults)
		}
		if bad.HalfRate <= 0 {
			t.Fatalf("种子 %d：无切换点版应观测到半迁移", seed)
		}
	}
}
