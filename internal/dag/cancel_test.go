package dag_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"gotask/internal/cancel"
	"gotask/internal/dag"
	"gotask/internal/model"
)

func cancelledGraph(t *testing.T) (*dag.Graph, *cancel.Controller, *[]string) {
	t.Helper()
	var effects []string
	g := dag.New()
	c := cancel.New(context.Background())
	_ = g.Add(model.Step{Name: "cancel", Fn: func(context.Context) error {
		c.Cancel()
		return nil
	}})
	_ = g.Add(model.Step{Name: "clean", Deps: []string{"cancel"}, Fn: func(context.Context) error {
		return nil
	}})
	_ = g.Add(model.Step{Name: "write", Deps: []string{"clean"}, Effects: []string{"db.put"},
		Fn: func(ctx context.Context) error {
			return g.Write(ctx, func() error {
				effects = append(effects, "db.put")
				return nil
			})
		}})
	return g, c, &effects
}

func TestCancelPropagatesBeforeFirstWrite(t *testing.T) {
	g, c, effects := cancelledGraph(t)
	run, err := g.Run(c.Context(), nil)
	if !errors.Is(err, model.ErrCancelled) {
		t.Fatalf("应返回取消错误，实为 %v", err)
	}
	if !run.Cancelled || run.Stopped != "clean" {
		// 取消在 cancel 步骤内置位，下一个步骤 clean 的入口检查点就拦下了，
		// 比 write 更早；这正说明入口检查点是每一步都生效的。
		t.Fatalf("应在 clean 入口处拦下：cancelled=%v stopped=%q", run.Cancelled, run.Stopped)
	}
	if len(run.Done) != 1 { // 只有 cancel 已执行
		t.Fatalf("已完成步骤不对：%v", run.Done)
	}
	if len(*effects) != 0 || g.Stats().Writes != 0 {
		t.Fatalf("取消后不得写入：effects=%v writes=%d", *effects, g.Stats().Writes)
	}
}

func TestCancelMidStepBeforeWriteIsInterrupted(t *testing.T) {
	var effects []string
	g := dag.New()
	c := cancel.New(context.Background())
	g.Add(model.Step{Name: "write", Effects: []string{"db.put"}, Fn: func(ctx context.Context) error {
		// 模拟在途：外部取消在步骤内部落笔之前到达。
		c.Cancel()
		return g.Write(ctx, func() error {
			effects = append(effects, "db.put")
			return nil
		})
	}})
	run, err := g.Run(c.Context(), nil)
	if !errors.Is(err, model.ErrCancelled) || !run.Cancelled {
		t.Fatalf("应因取消中断：err=%v cancelled=%v", err, run.Cancelled)
	}
	if len(run.Interrupted) != 1 || run.Interrupted[0] != "write" {
		t.Fatalf("应记录被打断的步骤：%v", run.Interrupted)
	}
	if len(effects) != 0 {
		t.Fatalf("写前检查点未拦住落笔：%v", effects)
	}
}

// 反例：检查点放在写之后就拦不住紧挨着的那次写。此测试固化“检查点在写前”
// 的语义，防止有人把 g.Write 改成先写后查。
func TestCheckpointAfterWriteWouldNotStopIt(t *testing.T) {
	g := dag.New()
	c := cancel.New(context.Background())
	wrote := 0
	seen := []string{}
	g.Add(model.Step{Name: "write", Effects: []string{"db.put"}, Fn: func(ctx context.Context) error {
		c.Cancel()
		// 错误顺序：先写后查。
		wrote++
		seen = append(seen, "db.put")
		return cancel.Checkpoint(ctx)
	}})
	_, err := g.Run(c.Context(), nil)
	if !errors.Is(err, model.ErrCancelled) {
		t.Fatalf("应返回取消，实为 %v", err)
	}
	if wrote != 1 {
		t.Fatalf("反例应发生写入以证明后置检查点无效，实为 %d", wrote)
	}
	// 正例：同一场景走 g.Write（写前检查），写入数为 0。
	g2 := dag.New()
	c2 := cancel.New(context.Background())
	wrote2 := 0
	g2.Add(model.Step{Name: "write", Effects: []string{"db.put"}, Fn: func(ctx context.Context) error {
		c2.Cancel()
		return g2.Write(ctx, func() error { wrote2++; return nil })
	}})
	_, _ = g2.Run(c2.Context(), nil)
	if wrote2 != 0 {
		t.Fatalf("写前检查点应拦下写入，实为 %d", wrote2)
	}
}

func TestInterruptsBlockingNetworkCall(t *testing.T) {
	// 真实 http 调用，服务端永不响应；取消必须打断在途请求。
	srv := newHangingServer(t)
	defer srv.Close()

	g := dag.New()
	c := cancel.New(context.Background())
	g.Add(model.Step{Name: "post", Effects: []string{"http.post"}, Fn: func(ctx context.Context) error {
		req, _ := httpRequest(ctx, srv.URL+"/hook")
		_, err := doRequest(req)
		return err
	}})

	done := make(chan error, 1)
	go func() {
		_, err := g.Run(c.Context(), nil)
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	c.Cancel()
	select {
	case err := <-done:
		if !cancel.IsCancelled(err) {
			t.Fatalf("应因取消返回，实为 %v", err)
		}
		if g.Stats().Writes != 0 {
			t.Fatal("不应写入")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消未打断在途 http 调用")
	}
}

func TestInterruptibleWaitNotFullDuration(t *testing.T) {
	c := cancel.New(context.Background())
	start := time.Now()
	go func() { time.Sleep(5 * time.Millisecond); c.Cancel() }()
	if err := cancel.Wait(c.Context(), 300*time.Millisecond); !cancel.IsCancelled(err) {
		t.Fatalf("应因取消返回，实为 %v", err)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("取消未能打断等待，耗时 %v", d)
	}
}

func TestMissingWriteCheckpointAuditsBypass(t *testing.T) {
	g := dag.New()
	g.Add(model.Step{Name: "bypass", Effects: []string{"db.put"}, Fn: func(context.Context) error {
		// 直接写，不经 g.Write：写前没有检查点。
		return nil
	}})
	g.Add(model.Step{Name: "guarded", Effects: []string{"db.put"}, Fn: func(ctx context.Context) error {
		return g.Write(ctx, func() error { return nil })
	}})
	if _, err := g.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	miss := g.MissingWriteCheckpoint()
	if len(miss) != 1 || miss[0] != "bypass" {
		t.Fatalf("审计应只报 bypass，实为 %v", miss)
	}
}

func TestNeedsWriteCheckpointSet(t *testing.T) {
	g := dag.New()
	g.Add(model.Step{Name: "fetch", Fn: func(context.Context) error { return nil }})
	g.Add(model.Step{Name: "notify", Effects: []string{"sms.send"}, Fn: func(ctx context.Context) error {
		return g.Write(ctx, func() error { return nil })
	}})
	g.Add(model.Step{Name: "persist", Effects: []string{"db.put", "file.tmp"}, Fn: func(ctx context.Context) error {
		return g.Write(ctx, func() error { return nil })
	}})
	got := g.NeedsWriteCheckpoint()
	if len(got) != 2 || got[0] != "notify" || got[1] != "persist" {
		t.Fatalf("必须带写前检查点的集合不对：%v", got)
	}
	if _, err := g.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if miss := g.MissingWriteCheckpoint(); len(miss) != 0 {
		t.Fatalf("全部经检查点的步骤不应被审计报出：%v", miss)
	}
	if s := g.Stats(); s.WriteBy["notify"] != 1 || s.WriteBy["persist"] != 1 {
		t.Fatalf("写前检查点计数不对：%v", s.WriteBy)
	}
}

func TestCompensateSkippedAfterCancel(t *testing.T) {
	var comps []string
	g := dag.New()
	c := cancel.New(context.Background())
	g.Add(model.Step{Name: "w1", Effects: []string{"db.put"}, Fn: func(ctx context.Context) error {
		return g.Write(ctx, func() error { return nil })
	}, Comp: func(context.Context) error { comps = append(comps, "w1"); return nil }})
	g.Add(model.Step{Name: "w2", Deps: []string{"w1"}, Effects: []string{"db.put"}, Fn: func(ctx context.Context) error {
		c.Cancel()
		return g.Write(ctx, func() error { return nil })
	}, Comp: func(context.Context) error { comps = append(comps, "w2"); return nil }})
	run, err := g.Run(c.Context(), nil)
	if !errors.Is(err, model.ErrCancelled) {
		t.Fatalf("应取消：%v", err)
	}
	if n := g.Compensate(c.Context(), run.Done); n != 0 || len(comps) != 0 {
		t.Fatalf("取消后不应再发起补偿写：n=%d comps=%v", n, comps)
	}
	if n := g.Compensate(context.Background(), run.Done); n != 1 {
		t.Fatalf("未取消时应补偿 1 步，实为 %d", n)
	}
}
