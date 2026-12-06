package dag

import (
	"context"
	"errors"
	"testing"
	"time"

	"gotask/internal/model"
)

func linearGraph(t *testing.T, names []string, fn func(name string) error) *Graph {
	t.Helper()
	g := New()
	for i, name := range names {
		var deps []string
		if i > 0 {
			deps = []string{names[i-1]}
		}
		n := name
		if err := g.Add(model.Step{Name: n, Deps: deps, Fn: func() error { return fn(n) }}); err != nil {
			t.Fatalf("加步骤 %s 失败：%v", name, err)
		}
	}
	return g
}

// TestRunNamesSegmentSubsetAndSkip 验证段子集执行与 skip 语义。
func TestRunNamesSegmentSubsetAndSkip(t *testing.T) {
	calls := map[string]int{}
	g := linearGraph(t, []string{"a", "b", "c", "d"}, func(name string) error {
		calls[name]++
		return nil
	})
	// 段只含 b、c；b 在检查点 skip 中 → 实际只执行 c；a、d 不在段集合。
	run, err := g.RunNames(context.Background(), []string{"b", "c"}, 0, map[string]bool{"b": true})
	if err != nil {
		t.Fatal(err)
	}
	if calls["c"] != 1 || calls["b"] != 0 || calls["a"] != 0 || calls["d"] != 0 {
		t.Fatalf("子集/skip 执行计数错误：%+v", calls)
	}
	if len(run.Done) != 1 || run.Done[0] != "c" || run.Failed != "" {
		t.Fatalf("Run 记录错误：%+v", run)
	}
}

// TestRunNamesPerLayerTimeout 验证每层独立超时与哨兵错误链。
func TestRunNamesPerLayerTimeout(t *testing.T) {
	g := linearGraph(t, []string{"fast", "slow"}, func(name string) error {
		if name == "slow" {
			time.Sleep(80 * time.Millisecond)
		}
		return nil
	})
	run, err := g.RunNames(context.Background(), []string{"fast", "slow"}, 8*time.Millisecond, nil)
	if err == nil {
		t.Fatal("slow 层应触发超时")
	}
	var te *StepTimeoutError
	if !errors.As(err, &te) {
		t.Fatalf("应为 *StepTimeoutError，实为 %T: %v", err, err)
	}
	if !errors.Is(err, model.ErrLayerTimeout) {
		t.Fatal("错误应能 errors.Is 到 model.ErrLayerTimeout")
	}
	if te.Step != "slow" || te.Timeout != 8*time.Millisecond {
		t.Fatalf("超时信息错误：%+v", te)
	}
	if run == nil || run.Failed != "slow" || len(run.Done) != 1 || run.Done[0] != "fast" {
		t.Fatalf("失败 Run 记录错误：%+v", run)
	}
}

// TestRunNamesParentContextCancel 验证父 ctx 取消优先上报 context.Canceled。
func TestRunNamesParentContextCancel(t *testing.T) {
	g := linearGraph(t, []string{"slow"}, func(string) error {
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(5 * time.Millisecond)
		cancel()
	}()
	_, err := g.RunNames(ctx, []string{"slow"}, 0, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回 context.Canceled，实为 %v", err)
	}
}

// TestRunNamesWholeChainDeadline 验证父 ctx 带整链截止时也能在边界返回 DeadlineExceeded
// （旧版整链超时与新版分层超时可叠加）。
func TestRunNamesWholeChainDeadline(t *testing.T) {
	g := linearGraph(t, []string{"a", "b"}, func(name string) error {
		time.Sleep(120 * time.Millisecond)
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := g.RunNames(ctx, []string{"a", "b"}, 0, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("整链截止应返回 DeadlineExceeded，实为 %v", err)
	}
}

func TestRunNamesUnknownStep(t *testing.T) {
	g := linearGraph(t, []string{"a"}, func(string) error { return nil })
	_, err := g.RunNames(context.Background(), []string{"missing"}, 0, nil)
	if !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("未知步骤应返回 ErrBadOption，实为 %v", err)
	}
}
