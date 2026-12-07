package sim

import (
	"math"
	"testing"

	"gotask/internal/approval"
)

const (
	seed       = 20261208
	sampleN    = 500_000
	timeoutSec = 3600.0
	escSec     = 7200.0
	escMiss    = 0.02
)

func approx(got, want, tol float64) bool { return math.Abs(got-want) <= tol }

func TestMainAnchorsAndTierDeltas(t *testing.T) {
	res, err := Run(Config{
		N: sampleN, Seed: seed, TimeoutSec: timeoutSec,
		EscalateSec: escSec, EscalateMiss: escMiss,
		Calib:  MainCalib(),
		Policy: approval.DefaultMainPolicy(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// 锚点一：全局通过误放行 ≈ 12%
	if !approx(res.GlobalPassFalseRate, 0.12, 0.01) {
		t.Fatalf("全局通过误放行率 %.4f 偏离 12%% 锚点", res.GlobalPassFalseRate)
	}
	// 锚点二：全局拒绝阻塞 ≈ 4x
	ratio := res.GlobalRejBlock / res.GlobalPassBlock
	if !approx(ratio, 4.0, 0.1) {
		t.Fatalf("全局拒绝阻塞倍数 %.2fx 偏离 4x 锚点", ratio)
	}
	// 分档必须严格优于两个极端：误放行显著下降，阻塞显著低于全局拒绝
	if res.TieredFalseRate >= res.GlobalPassFalseRate {
		t.Fatal("分档后误放行必须下降")
	}
	if res.TieredBlock >= res.GlobalRejBlock || res.TieredBlock <= res.GlobalPassBlock {
		t.Fatal("分档阻塞必须落在两个全局极端之间")
	}
	wantAct := map[string]string{
		"L1": approval.AutoApprove, "L2": approval.Escalate,
		"L3": approval.AutoReject, "L4": approval.AutoReject,
	}
	for _, st := range res.Tiers {
		if st.Action != wantAct[st.Tier] {
			t.Fatalf("%s 动作 %s 不符合排档", st.Tier, st.Action)
		}
		// 差值字段自洽
		if !approx(st.DeltaFalsePassVsPass, st.GlobalPassFPR-st.FalsePassRate, 1e-9) {
			t.Fatalf("%s 误放行差值不自洽", st.Tier)
		}
		if !approx(st.DeltaBlockVsPass, st.BlockSec-st.GlobalPassBlock, 1e-6) {
			t.Fatalf("%s 阻塞差值(对通过)不自洽", st.Tier)
		}
		if !approx(st.DeltaBlockVsReject, st.GlobalRejBlock-st.BlockSec, 1e-6) {
			t.Fatalf("%s 阻塞差值(对拒绝)不自洽", st.Tier)
		}
		// 自动拒绝档误放行必须为零
		if st.Action == approval.AutoReject && st.FalsePass != 0 {
			t.Fatalf("%s 自动拒绝不应有误放行", st.Tier)
		}
	}
}

func TestSubflowIndependentRun(t *testing.T) {
	subPolicy, err := approval.FromConfig(approval.DefaultSubflowConfig())
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(Config{
		N: sampleN, Seed: seed, TimeoutSec: timeoutSec,
		EscalateSec: escSec, EscalateMiss: escMiss,
		Calib:  SubflowCalib(),
		Policy: subPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 子流程没有自动放行档：最低档 S1 也必须是升级
	for _, st := range res.Tiers {
		if st.Action == approval.AutoApprove {
			t.Fatalf("子流程 %s 不允许自动放行", st.Tier)
		}
	}
	if !approx(res.GlobalPassFalseRate, 0.28, 0.02) {
		t.Fatalf("子流程坏单率更高，全局通过误放行应约 28%%，实为 %.4f", res.GlobalPassFalseRate)
	}
	if res.TieredFalseRate >= res.GlobalPassFalseRate {
		t.Fatal("子流程分档后误放行也必须下降")
	}
}

func TestRejectsBadCalib(t *testing.T) {
	if _, err := Run(Config{N: 100, Calib: map[string]Calib{
		"X": {Share: 0.5, TimeoutRate: 1, ExpectAct: approval.AutoApprove},
	}, Policy: approval.DefaultMainPolicy()}); err == nil {
		t.Fatal("占比不为 1 的标定应被拒绝")
	}
}
