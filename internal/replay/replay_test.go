package replay

import (
	"math"
	"testing"

	"gotask/internal/dataversion"
	"gotask/internal/progress"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.005 }

func TestCompareShowsPersistencePaysOff(t *testing.T) {
	s := DefaultScenario()
	rs := s.Compare()
	if len(rs) != 3 {
		t.Fatalf("应有 3 个对照：%d", len(rs))
	}
	none, shard, full := rs[0], rs[1], rs[2]

	// 无落地：重复回填约占两轮名义工作量的三成（六成处崩溃 → 0.6/2）。
	if !near(none.TwoPassShare, 0.30) {
		t.Fatalf("无落地重复占比应约 30%%，实为 %.4f", none.TwoPassShare)
	}
	if none.SecondWork != s.Total {
		t.Fatalf("无落地第二轮应从头跑：%d", none.SecondWork)
	}
	// 有落地：只剩崩溃分片内的一小段。
	if shard.TwoPassShare >= none.TwoPassShare {
		t.Fatalf("按分片落地应显著降低重复：%.4f", shard.TwoPassShare)
	}
	if shard.SecondWork >= none.SecondWork {
		t.Fatalf("按分片落地第二轮工作量应更小：%d", shard.SecondWork)
	}
	if full.SecondWork != s.IdealSecondWork() {
		t.Fatalf("分片+游标应达到理想续跑 %d，实为 %d", s.IdealSecondWork(), full.SecondWork)
	}
	if full.Duplicate != 0 {
		t.Fatalf("分片+游标不应重复：%d", full.Duplicate)
	}
}

func TestAblationCostsEachField(t *testing.T) {
	s := DefaultScenario()
	base := s.Ablation()[0]
	if base.SecondWork != s.IdealSecondWork() {
		t.Fatalf("基线应达到理想续跑：%d", base.SecondWork)
	}

	byName := map[string]Result{}
	for _, r := range s.Ablation() {
		byName[r.Name] = r
	}
	cases := []struct {
		name     string
		minExtra int
		maxExtra int
	}{
		{"缺 Cursor", 1, s.Chunk},             // 最多重做崩溃分片剩下的部分
		{"缺 Attempts", s.Chunk, 4 * s.Chunk}, // 重试预算被重置，至少多跑一个分片
		{"缺 Data 版本", s.Total - s.IdealSecondWork(), s.Total - s.IdealSecondWork()}, // 无法确认旧结果有效，整批重跑
		{"缺 State", s.Total - s.IdealSecondWork(), s.Total - s.IdealSecondWork()},
		{"缺 Shard 区间", s.Total - s.IdealSecondWork(), s.Total - s.IdealSecondWork()},
		{"缺 Batch", s.Total - s.IdealSecondWork(), s.Total - s.IdealSecondWork()},
		{"缺 Schema", s.Total - s.IdealSecondWork(), s.Total - s.IdealSecondWork()},
	}
	for _, c := range cases {
		r, ok := byName[c.name]
		if !ok {
			t.Fatalf("缺少变体 %s", c.name)
		}
		if r.ExtraWork < c.minExtra || r.ExtraWork > c.maxExtra {
			t.Errorf("%s 多跑 %d，期望在 [%d,%d]", c.name, r.ExtraWork, c.minExtra, c.maxExtra)
		}
	}
	// 少存时间戳不影响重跑工作量，但会影响清理。
	noTime := byName["缺 UpdatedAt"]
	if noTime.ExtraWork != 0 {
		t.Errorf("缺时间戳不应增加重跑工作量：%d", noTime.ExtraWork)
	}
	if noTime.Note == "" {
		t.Errorf("缺时间戳应给出清理风险提示")
	}
	// 多跑的必然多耗时。
	if byName["缺 Attempts"].DurationMS <= base.DurationMS {
		t.Errorf("多跑 300 单元应反映在耗时上")
	}
}

func TestCleanupKeepsTableBounded(t *testing.T) {
	c := CleanupDemo(12, 20)
	if c.RowsBefore != 12*20 {
		t.Fatalf("清理前应有 240 行：%d", c.RowsBefore)
	}
	if c.RowsOne != 220 {
		t.Fatalf("删一个批次后应剩 220 行：%d", c.RowsOne)
	}
	if c.RowsOld != 40 {
		t.Fatalf("只留两个批次应剩 40 行：%d", c.RowsOld)
	}
}

func TestVersionMatrixRecognizesOldProgress(t *testing.T) {
	vs := VersionMatrix()
	if len(vs) != 5 {
		t.Fatalf("应有 5 个版本场景：%d", len(vs))
	}
	if vs[0].State != progress.StateCurrent.String() || !vs[0].Usable {
		t.Fatalf("当前版本应可用：%+v", vs[0])
	}
	for _, v := range vs[1:] {
		if v.Usable || v.Skipped == 0 {
			t.Errorf("不可识别版本应整批重跑且标记跳过：%+v", v)
		}
	}
}

func TestVersionCheckLegacy(t *testing.T) {
	current := dataversion.Version{Major: progress.CurrentSchema.Major, Minor: progress.CurrentSchema.Minor + 1}
	tc := VersionCheck(dataversion.Version{Major: progress.CurrentSchema.Major}, current)
	if tc.State != progress.StateLegacy.String() || !tc.Usable {
		t.Fatalf("旧次版本应识别为 legacy 并可用：%+v", tc)
	}
}

func TestSensitivityMonotonic(t *testing.T) {
	s := DefaultScenario()
	out := s.Sensitivity([]float64{0.3, 0.6, 0.75})
	for i := 1; i < len(out); i++ {
		if out[i].TwoPassShare <= out[i-1].TwoPassShare {
			t.Fatalf("崩溃越晚，无落地的重复占比应越高：%v", out)
		}
	}
	if !near(s.Sensitivity([]float64{0.6})[0].TwoPassShare, 0.30) {
		t.Fatalf("六成处崩溃应约 30%%")
	}
}

func TestChronicShowsPersistenceMakesProgress(t *testing.T) {
	s := DefaultScenario()
	noneW, noneD, noneDone, noneFin := s.Chronic(2950, 4, Fields{})
	_, shardD, shardDone, shardFin := s.Chronic(2950, 4, Fields{Schema: true, Batch: true, Shard: true, State: true, Data: true, Attempts: true, UpdatedAt: true})
	_, fullD, fullDone, fullFin := s.Chronic(2950, 4, FullFields())

	if noneFin || noneDone != 0 {
		t.Fatalf("无落地反复重启应原地踏步：done=%d finished=%v", noneDone, noneFin)
	}
	if noneD != noneW {
		t.Fatalf("无落地所有工作量都是重复：%d != %d", noneD, noneW)
	}
	if !shardFin || shardDone != s.Total {
		t.Fatalf("按分片落地应跑完：done=%d finished=%v", shardDone, shardFin)
	}
	if !fullFin || fullDone != s.Total || fullD != 0 {
		t.Fatalf("分片+游标应无重复跑完：done=%d dup=%d", fullDone, fullD)
	}
	if noneW <= 10000 {
		t.Fatalf("无落地四次尝试的总工作量应超过一批的量：%d", noneW)
	}
	if shardD == 0 {
		t.Fatalf("按分片落地在分片边界崩溃时仍可能有少量重复：%d", shardD)
	}
}
