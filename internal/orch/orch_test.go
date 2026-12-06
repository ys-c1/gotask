package orch

import (
	"errors"
	"testing"

	"gotask/internal/dag"
	"gotask/internal/model"
)

// fixture 是线性链路：fetch/clean/pack 可重入，ship 扣库存不可重入，
// 之后 pay 失败。四个成功步里只有一步不可重入，因此全量策略的重复执行
// 恰是“只补偿不可重入步”的四倍。
func fixture() (*dag.Graph, []string, string) {
	g := dag.New()
	noop := func() error { return nil }
	_ = g.Add(dagStep("fetch", nil, noop, nil, false))
	_ = g.Add(dagStep("clean", []string{"fetch"}, noop, nil, false))
	_ = g.Add(dagStep("pack", []string{"clean"}, noop, nil, false))
	_ = g.Add(dagStep("ship", []string{"pack"}, noop, noop, true))
	_ = g.Add(dagStep("pay", []string{"ship"}, noop, nil, false))
	return g, []string{"fetch", "clean", "pack", "ship"}, "pay"
}

func dagStep(name string, deps []string, fn, comp func() error, nonReentrant bool) model.Step {
	return model.Step{Name: name, Deps: deps, Fn: fn, Comp: comp, NonReentrant: nonReentrant}
}

// 重复执行 = 补偿回退 + 成功步骤重跑。
// Full：补偿 4 步 + 重跑 4 步 = 8；RetryOnly：0；
// CompensateThenRetry：补偿 1 步(ship) + 重跑 1 步 = 2。
// 重复执行占比 = 重复次数 / 首轮成功步数：8/4 = 2.0 vs 2/4 = 0.5，差四倍。
func TestThreeStrategies(t *testing.T) {
	g, done, failed := fixture()
	for _, s := range []Strategy{Full, RetryOnly, CompensateThenRetry} {
		r, err := Recover(g, done, failed, s, true)
		if err != nil {
			t.Fatalf("%v: %v", s, err)
		}
		t.Logf("%-14s 补偿=%v 重跑=%v 重复=%d 占比=%.2f", s, r.Compensated, r.Retried, r.Repeated(), r.RepeatShare())
	}

	full, _ := Recover(g, done, failed, Full, true)
	smart, _ := Recover(g, done, failed, CompensateThenRetry, true)

	if len(smart.Compensated) != 1 || smart.Compensated[0] != "ship" {
		t.Fatalf("只应补偿不可重入的 ship：%v", smart.Compensated)
	}
	if len(full.Compensated) != 4 {
		t.Fatalf("全量策略会多补偿可重入步骤：%v", full.Compensated)
	}
	if full.Repeated() != 8 || smart.Repeated() != 2 {
		t.Fatalf("重复执行应为 8 vs 2，实为 %d vs %d", full.Repeated(), smart.Repeated())
	}
	if full.RepeatShare()/smart.RepeatShare() != 4.0 {
		t.Fatalf("重复执行占比应差四倍：%.2f vs %.2f", full.RepeatShare(), smart.RepeatShare())
	}
}

func TestReversedOrderInflatesRepeat(t *testing.T) {
	g, done, failed := fixture()
	ok, _ := Recover(g, done, failed, CompensateThenRetry, true)
	bad, err := Recover(g, done, failed, CompensateThenRetry, false)
	if !errors.Is(err, ErrReversedOrder) {
		t.Fatalf("颠倒顺序应报错：%v", err)
	}
	// 颠倒后 ship 先被重试提交，又被补偿回退，必须再跑一遍。
	if want := ok.Repeated() + 1; bad.Repeated() != want {
		t.Fatalf("颠倒后重复执行应为 %d，实为 %d", want, bad.Repeated())
	}
	if ok.RepeatShare() >= bad.RepeatShare() {
		t.Fatalf("颠倒后占比应更高：ok=%.2f bad=%.2f", ok.RepeatShare(), bad.RepeatShare())
	}
	t.Logf("顺序正确 重复=%d 占比=%.2f；顺序颠倒 重复=%d 占比=%.2f",
		ok.Repeated(), ok.RepeatShare(), bad.Repeated(), bad.RepeatShare())
}
