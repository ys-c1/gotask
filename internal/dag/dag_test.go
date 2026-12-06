package dag

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

// 三步流：a 成功、b 失败、c 未执行。b 的副作用可能已发生，必须回查。
func buildProbeGraph(t *testing.T, effect string, checkErr, compErr error) *Graph {
	t.Helper()
	g := New()
	var aDone, bSideEffect, bComped bool
	_ = g.Add(model.Step{
		Name: "a",
		Fn:   func() error { aDone = true; return nil },
		Comp: func() error { aDone = false; return nil },
	})
	_ = g.Add(model.Step{
		Name: "b",
		Deps: []string{"a"},
		Fn: func() error {
			bSideEffect = effect == model.EffectPresent // 模拟调用边界：present 时钱已扣
			return errors.New("b 调用失败")
		},
		Comp: func() error {
			if compErr != nil {
				return compErr
			}
			bComped = true
			bSideEffect = false
			return nil
		},
		Check: func() (string, error) {
			if checkErr != nil {
				return "", checkErr
			}
			if bSideEffect {
				return model.EffectPresent, nil
			}
			return effect, nil
		},
	})
	_ = g.Add(model.Step{
		Name: "c",
		Deps: []string{"b"},
		Fn:   func() error { return nil },
		Comp: func() error { return nil },
	})
	t.Cleanup(func() {
		// 供断言闭包状态，通过 helper 暴露
		t.Logf("state aDone=%v bSideEffect=%v bComped=%v", aDone, bSideEffect, bComped)
	})
	return g
}

func TestCompensateRun_FailedStepPresentIsReverted(t *testing.T) {
	g := buildProbeGraph(t, model.EffectPresent, nil, nil)
	run, err := g.Run(nil)
	if err == nil || run.Failed != "b" {
		t.Fatalf("应在 b 失败：%+v err=%v", run, err)
	}
	rep := g.CompensateRun(run)

	// 失败步必须在补偿集合里——这是事故根因的回归断言。
	set := g.CompensationSet(run)
	if !containsName(set, "b") {
		t.Fatalf("补偿集合必须包含失败步 b：%v", set)
	}
	if rep.Probed != 1 {
		t.Fatalf("失败步应回查 1 次，实为 %d", rep.Probed)
	}
	if rep.Reverted != 2 { // a 逆序回滚 + b 回查后回滚
		t.Fatalf("应回滚 2 步（含失败步），实为 %d", rep.Reverted)
	}
	if len(rep.DLQ) != 0 || rep.Ambiguous != 0 {
		t.Fatalf("present 且补偿成功不应有死信：%+v", rep.DLQ)
	}
	var sawRevert bool
	for _, o := range rep.Outcomes {
		if o.Step == "b" && o.Action == ActionProbeRevert && o.OK {
			sawRevert = true
		}
	}
	if !sawRevert {
		t.Fatalf("失败步 b 缺少 probe-revert 成功记录：%+v", rep.Outcomes)
	}
}

func TestCompensateRun_FailedStepAbsentIsClean(t *testing.T) {
	g := buildProbeGraph(t, model.EffectAbsent, nil, nil)
	run, _ := g.Run(nil)
	rep := g.CompensateRun(run)
	for _, o := range rep.Outcomes {
		if o.Step == "b" && o.Action != ActionProbeClean {
			t.Fatalf("absent 应判定干净，实为 %s", o.Action)
		}
	}
	if rep.Reverted != 1 { // 只回滚 a
		t.Fatalf("absent 时失败步不回滚，应只回滚 1 步，实为 %d", rep.Reverted)
	}
	if len(rep.DLQ) != 0 {
		t.Fatalf("absent 不应进死信：%+v", rep.DLQ)
	}
}

func TestCompensateRun_UnknownGoesDLQAndKeepsCompensating(t *testing.T) {
	g := buildProbeGraph(t, model.EffectUnknown, nil, nil)
	run, _ := g.Run(nil)
	rep := g.CompensateRun(run)
	if rep.Ambiguous != 1 || len(rep.DLQ) != 1 {
		t.Fatalf("unknown 必须产生 1 条死信：%+v", rep.DLQ)
	}
	if rep.DLQ[0].Step != "b" || rep.DLQ[0].Action != ActionProbeUnknown {
		t.Fatalf("死信归因不对：%+v", rep.DLQ[0])
	}
	// 关键：失败步进死信不能阻断已完成步 a 的逆序补偿。
	if rep.Reverted != 1 {
		t.Fatalf("死信后仍应继续回滚已完成步 a，实回滚 %d", rep.Reverted)
	}
}

func TestCompensateRun_ProbeErrorGoesDLQ(t *testing.T) {
	g := buildProbeGraph(t, model.EffectPresent, errors.New("回查超时"), nil)
	run, _ := g.Run(nil)
	rep := g.CompensateRun(run)
	if len(rep.DLQ) != 1 || rep.DLQ[0].Action != ActionProbeFailed {
		t.Fatalf("回查报错应进死信：%+v", rep.DLQ)
	}
}

func TestCompensateRun_CompErrorGoesDLQ(t *testing.T) {
	g := buildProbeGraph(t, model.EffectPresent, nil, errors.New("退款通道不可用"))
	run, _ := g.Run(nil)
	rep := g.CompensateRun(run)
	if len(rep.DLQ) != 1 || rep.DLQ[0].Action != ActionCompFailed {
		t.Fatalf("补偿失败应进死信：%+v", rep.DLQ)
	}
}

func TestCompensateRun_NoProbeGoesDLQ(t *testing.T) {
	// 失败步不注册 Check：半完成状态无法认领，禁止猜测式回滚。
	g := New()
	_ = g.Add(model.Step{Name: "a", Fn: func() error { return nil }, Comp: func() error { return nil }})
	_ = g.Add(model.Step{Name: "b", Deps: []string{"a"}, Fn: func() error { return errors.New("boom") },
		Comp: func() error { return nil }})
	run, _ := g.Run(nil)
	rep := g.CompensateRun(run)
	if len(rep.DLQ) != 1 || rep.DLQ[0].Action != ActionNoProbe {
		t.Fatalf("无回查入口应进死信：%+v", rep.DLQ)
	}
}

// TestLegacyCompensateMissesFailedStep 锁定事故根因：旧 API 永远不碰失败步。
func TestLegacyCompensateMissesFailedStep(t *testing.T) {
	g := buildProbeGraph(t, model.EffectPresent, nil, nil)
	run, _ := g.Run(nil)
	n := g.Compensate(run.Done) // 旧 API
	if n != 1 {
		t.Fatalf("旧逻辑只应回滚 Done 中的 a 一步，实为 %d", n)
	}
	if containsName(run.Done, "b") {
		t.Fatal("失败步 b 不应出现在 Done 列表")
	}
}

func TestProbeSet(t *testing.T) {
	g := New()
	_ = g.Add(model.Step{Name: "readonly", Fn: func() error { return nil }})
	_ = g.Add(model.Step{Name: "debit", Fn: func() error { return nil }, Comp: func() error { return nil },
		Check: func() (string, error) { return model.EffectAbsent, nil }})
	got := g.ProbeSet()
	if len(got) != 1 || got[0] != "debit" {
		t.Fatalf("只有带副作用的 debit 必须回查：%v", got)
	}
}

func containsName(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
