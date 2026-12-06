package chain

import (
	"context"
	"errors"
	"testing"
	"time"

	"gotask/internal/dag"
	"gotask/internal/model"
)

// TestDAGAdapterResumeEndToEnd 用真实 dag.Graph 作为段执行后端，
// 走一遍“第 3 段 L14 失败 → 检查点停在第 2 段 → 新编排器续跑第 3、4 段”。
func TestDAGAdapterResumeEndToEnd(t *testing.T) {
	g := dag.New()
	calls := map[string]int{}
	failL14 := true
	for i := 1; i <= 20; i++ {
		name := ChainName(i)
		var deps []string
		if i > 1 {
			deps = []string{ChainName(i - 1)}
		}
		n := name
		if err := g.Add(model.Step{
			Name: n, Deps: deps,
			Fn: func() error {
				calls[n]++
				if n == "L14" && failL14 {
					return errors.New("L14 模拟故障")
				}
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	order, err := g.Topo()
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	cfg := OrchestratorConfig{ChainID: "dag-resume", SegmentSize: 5, MaxAttempts: 1}
	exec := NewDAGExecutor(g, 0)

	o1, err := NewOrchestrator(cfg, order, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = o1.Resume(context.Background())
	var sf *SegmentFailure
	if !errors.As(err, &sf) || sf.SegmentNo != 3 {
		t.Fatalf("预期第 3 段失败，实为 %v", err)
	}
	cp, _, _ := store.Load(cfg.ChainID)
	if cp.CommittedSegment != 2 || len(cp.Done) != 10 {
		t.Fatalf("检查点应停在段 2/10 步：%+v", cp)
	}

	// 故障恢复，新编排器 + 同一 Store（模拟重启续跑）。
	failL14 = false
	o2, err := NewOrchestrator(cfg, order, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	prog, err := o2.Resume(context.Background())
	if err != nil {
		t.Fatalf("续跑失败：%v", err)
	}
	if !prog.Completed || len(prog.Done) != 20 {
		t.Fatalf("续跑应完成 20 步：%+v", prog)
	}
	if calls["L01"] != 1 || calls["L10"] != 1 {
		t.Fatalf("已提交段不应重跑：L01=%d L10=%d", calls["L01"], calls["L10"])
	}
	// 首次尝试在 L14 失败即停：L11–L14 已执行（L14 失败），L15 未启动；
	// 续跑整段重提：L11–L14 第二次执行（计数 2），L15 首次执行（计数 1）。
	for _, n := range []string{"L11", "L12", "L13", "L14"} {
		if calls[n] != 2 {
			t.Fatalf("失败点及其前缀 %s 应随失败段重跑 2 次，实为 %d", n, calls[n])
		}
	}
	if calls["L15"] != 1 {
		t.Fatalf("失败点之后的 L15 首次尝试未执行，续跑才首次执行，应为 1，实为 %d", calls["L15"])
	}
	if calls["L16"] != 1 || calls["L20"] != 1 {
		t.Fatalf("第 4 段应只执行一次：L16=%d L20=%d", calls["L16"], calls["L20"])
	}
}

// TestDAGAdapterLayerTimeout 验证适配器把 dag 的每层超时透传到段执行。
func TestDAGAdapterLayerTimeout(t *testing.T) {
	g := dag.New()
	if err := g.Add(model.Step{Name: "fast", Fn: func() error { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := g.Add(model.Step{
		Name: "slow", Deps: []string{"fast"},
		Fn: func() error { time.Sleep(80 * time.Millisecond); return nil },
	}); err != nil {
		t.Fatal(err)
	}
	exec := NewDAGExecutor(g, 8*time.Millisecond)
	done, err := exec(context.Background(), Segment{No: 1, Names: []string{"fast", "slow"}}, nil)
	if err == nil {
		t.Fatal("slow 层应超时")
	}
	if !errors.Is(err, model.ErrLayerTimeout) {
		t.Fatalf("应为层超时错误，实为 %v", err)
	}
	if len(done) != 1 || done[0] != "fast" {
		t.Fatalf("超时前 fast 应计入完成：done=%v", done)
	}
}
