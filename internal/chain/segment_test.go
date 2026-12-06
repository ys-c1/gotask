package chain

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
)

// fakeExec 记录段提交序列、每段看到的 skip 集合与步骤调用次数，
// 并可按段号注入“前 N 次失败”。
type fakeExec struct {
	mu        sync.Mutex
	calls     []int
	skipSeen  []map[string]bool
	stepCalls map[string]int
	failLeft  map[int]int
}

func newFakeExec(fail map[int]int) *fakeExec {
	return &fakeExec{stepCalls: map[string]int{}, failLeft: fail}
}

func (f *fakeExec) exec(_ context.Context, seg Segment, skip map[string]bool) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, seg.No)
	cp := make(map[string]bool, len(skip))
	for k, v := range skip {
		cp[k] = v
	}
	f.skipSeen = append(f.skipSeen, cp)
	for _, n := range seg.Names {
		f.stepCalls[n]++
	}
	if left, ok := f.failLeft[seg.No]; ok && left > 0 {
		f.failLeft[seg.No] = left - 1
		return append([]string(nil), seg.Names[:2]...), errors.New("模拟段内失败")
	}
	return append([]string(nil), seg.Names...), nil
}

func chainOrder(n int) []string {
	order := make([]string, n)
	for i := range order {
		order[i] = ChainName(i + 1)
	}
	return order
}

func TestPlanSegmentsNumbering(t *testing.T) {
	segs, err := PlanSegments(chainOrder(20), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 4 {
		t.Fatalf("20/5 应得 4 段，实为 %d", len(segs))
	}
	for i, seg := range segs {
		if seg.No != i+1 {
			t.Fatalf("段号应从 1 连续：第 %d 个段号=%d", i, seg.No)
		}
		if len(seg.Names) != 5 {
			t.Fatalf("段 %d 应有 5 层，实为 %d", seg.No, len(seg.Names))
		}
	}
	if got := segs[2].Names[0]; got != "L11" || segs[3].Names[4] != "L20" {
		t.Fatalf("段切分边界错误：段3首=%s 段4尾=%s", segs[2].Names[0], segs[3].Names[4])
	}

	// 非整除：末段变短，段号仍连续。
	segs23, err := PlanSegments(chainOrder(23), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs23) != 5 || len(segs23[4].Names) != 3 || segs23[4].No != 5 {
		t.Fatalf("23/5 切分错误：%+v", segs23)
	}

	// size<=0 用默认 5；空链报错；size 大于链长则一段。
	def, err := PlanSegments(chainOrder(20), 0)
	if err != nil || len(def) != 4 {
		t.Fatalf("默认段长切分错误：%d %v", len(def), err)
	}
	if _, err := PlanSegments(nil, 5); err == nil {
		t.Fatal("空链应报错")
	}
	one, err := PlanSegments(chainOrder(3), 10)
	if err != nil || len(one) != 1 || one[0].No != 1 || len(one[0].Names) != 3 {
		t.Fatalf("段长大于链长应整链一段：%+v %v", one, err)
	}
}

// TestResumeFromPreviousSegment 是核心需求：
// 第 3 段失败后检查点停在第 2 段；用同一 Store 新建编排器续跑，
// 从第 3 段（上一已提交段的下一段）重新提交到完成；
// 已提交段步骤只执行一次，失败段整段重跑。
func TestResumeFromPreviousSegment(t *testing.T) {
	order := chainOrder(20)
	store := NewMemoryStore()
	fx := newFakeExec(map[int]int{3: 1}) // 第 3 段首次调用失败
	cfg := OrchestratorConfig{ChainID: "chain-resume", SegmentSize: 5, MaxAttempts: 1}

	o1, err := NewOrchestrator(cfg, order, store, fx.exec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o1.Resume(context.Background()); err == nil {
		t.Fatal("第 3 段应失败")
	} else {
		var sf *SegmentFailure
		if !errors.As(err, &sf) {
			t.Fatalf("应为 *SegmentFailure，实为 %T: %v", err, err)
		}
		if sf.SegmentNo != 3 || sf.Committed != 2 {
			t.Fatalf("失败段=3、检查点段=2，实为 seg=%d committed=%d", sf.SegmentNo, sf.Committed)
		}
		if !errors.Is(err, ErrSegmentFailed) {
			t.Fatal("失败应可 errors.Is 到 ErrSegmentFailed")
		}
	}

	cp, ok, err := store.Load(cfg.ChainID)
	if err != nil || !ok {
		t.Fatalf("检查点应存在：ok=%v err=%v", ok, err)
	}
	if cp.CommittedSegment != 2 || len(cp.Done) != 10 {
		t.Fatalf("检查点应停在第 2 段/10 步：%+v", cp)
	}
	if !reflect.DeepEqual(fx.calls, []int{1, 2, 3}) {
		t.Fatalf("第一次提交段序列应为 [1 2 3]，实为 %v", fx.calls)
	}
	// 第 3 段执行时收到的 skip 必须包含前两段的 10 个已完成步骤。
	skip3 := fx.skipSeen[2]
	for i := 1; i <= 10; i++ {
		if !skip3[ChainName(i)] {
			t.Fatalf("第 3 段 skip 缺少已完成步骤 %s", ChainName(i))
		}
	}
	if skip3[ChainName(11)] {
		t.Fatal("失败段自身的步骤不应进入 skip")
	}

	// 模拟故障排除后新进程：同一 Store、新编排器、执行器不再失败。
	o2, err := NewOrchestrator(cfg, order, store, fx.exec)
	if err != nil {
		t.Fatal(err)
	}
	prog, err := o2.Resume(context.Background())
	if err != nil {
		t.Fatalf("续跑应成功：%v", err)
	}
	if !prog.Completed || prog.CommittedSegment != 4 || len(prog.Done) != 20 {
		t.Fatalf("续跑后应完成 4 段/20 步：%+v", prog)
	}
	if !reflect.DeepEqual(fx.calls[3:], []int{3, 4}) {
		t.Fatalf("续跑段序列应为 [3 4]，实为 %v", fx.calls[3:])
	}
	cp2, _, _ := store.Load(cfg.ChainID)
	if cp2.CommittedSegment != 4 || len(cp2.Done) != 20 {
		t.Fatalf("最终检查点错误：%+v", cp2)
	}

	// 调用计数核对：L01–L10 仅一次（已提交段不重跑）；
	// L11–L15 两次（失败的第 3 段整段重跑）；L16–L20 一次。
	for i := 1; i <= 10; i++ {
		if fx.stepCalls[ChainName(i)] != 1 {
			t.Fatalf("%s 应只执行 1 次，实为 %d", ChainName(i), fx.stepCalls[ChainName(i)])
		}
	}
	for i := 11; i <= 15; i++ {
		if fx.stepCalls[ChainName(i)] != 2 {
			t.Fatalf("%s 应随失败段重跑 2 次，实为 %d", ChainName(i), fx.stepCalls[ChainName(i)])
		}
	}
	for i := 16; i <= 20; i++ {
		if fx.stepCalls[ChainName(i)] != 1 {
			t.Fatalf("%s 应只执行 1 次，实为 %d", ChainName(i), fx.stepCalls[ChainName(i)])
		}
	}

	// 全部完成后再 RunNext 幂等，不再调用执行器。
	before := len(fx.calls)
	again, err := o2.RunNext(context.Background())
	if err != nil || !again.Completed {
		t.Fatalf("完成后 RunNext 应幂等返回 Completed：%+v %v", again, err)
	}
	if len(fx.calls) != before {
		t.Fatal("已完成的链不应再触发段执行")
	}
}

// TestSegmentRetryWithinSubmission 验证同一次 Resume 内的段级重试：
// 第 2 段前两次失败、第三次成功，段号与尝试次数都有记录。
func TestSegmentRetryWithinSubmission(t *testing.T) {
	order := chainOrder(20)
	store := NewMemoryStore()
	fx := newFakeExec(map[int]int{2: 2})
	cfg := OrchestratorConfig{ChainID: "chain-retry", SegmentSize: 5, MaxAttempts: 3}
	o, err := NewOrchestrator(cfg, order, store, fx.exec)
	if err != nil {
		t.Fatal(err)
	}
	prog, err := o.Resume(context.Background())
	if err != nil {
		t.Fatalf("重试后应成功：%v", err)
	}
	if !prog.Completed || prog.CommittedSegment != 4 {
		t.Fatalf("应完成全部段：%+v", prog)
	}
	// 段 1 一次；段 2 三次尝试；段 3、4 各一次。
	if !reflect.DeepEqual(fx.calls, []int{1, 2, 2, 2, 3, 4}) {
		t.Fatalf("段调用序列错误：%v", fx.calls)
	}
	var seg2Attempts []int
	for _, a := range prog.Ran {
		if a.No == 2 {
			seg2Attempts = append(seg2Attempts, a.Attempt)
		}
	}
	if !reflect.DeepEqual(seg2Attempts, []int{1, 2, 3}) {
		t.Fatalf("段 2 尝试记录应为 [1 2 3]，实为 %v", seg2Attempts)
	}
}

// TestSegmentFailureAfterAttemptsKeepsCheckpoint 验证重试耗尽后
// 返回 SegmentFailure 且检查点仍停在上一已提交段。
func TestSegmentFailureAfterAttemptsKeepsCheckpoint(t *testing.T) {
	order := chainOrder(10) // 两段
	store := NewMemoryStore()
	fx := newFakeExec(map[int]int{2: 99})
	cfg := OrchestratorConfig{ChainID: "chain-fail", SegmentSize: 5, MaxAttempts: 2}
	o, _ := NewOrchestrator(cfg, order, store, fx.exec)
	_, err := o.Resume(context.Background())
	var sf *SegmentFailure
	if !errors.As(err, &sf) || sf.SegmentNo != 2 || sf.Attempts != 2 {
		t.Fatalf("应为段 2 耗尽 2 试的失败：%v", err)
	}
	cp, _, _ := store.Load(cfg.ChainID)
	if cp.CommittedSegment != 1 || len(cp.Done) != 5 {
		t.Fatalf("检查点应停在段 1：%+v", cp)
	}
}

func TestFileStoreCheckpointRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.Load("missing"); err != nil || ok {
		t.Fatalf("缺失检查点应返回 false,nil：ok=%v err=%v", ok, err)
	}
	cp := Checkpoint{ChainID: "chain-1", CommittedSegment: 2, Done: []string{"L01", "L02"}, UpdatedAt: 42}
	if err := st.Save(cp); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.Load("chain-1")
	if err != nil || !ok || got.CommittedSegment != 2 || !reflect.DeepEqual(got.Done, []string{"L01", "L02"}) || got.UpdatedAt != 42 {
		t.Fatalf("文件检查点往返错误：%+v ok=%v err=%v", got, ok, err)
	}
	// ChainID 含路径分隔符等字符时安全转义。
	if err := st.Save(Checkpoint{ChainID: "a/b c", CommittedSegment: 1}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := st.Load("a/b c"); err != nil || !ok || got.CommittedSegment != 1 {
		t.Fatalf("特殊 ChainID 往返失败：%+v ok=%v err=%v", got, ok, err)
	}
}

func TestNewOrchestratorValidation(t *testing.T) {
	store := NewMemoryStore()
	exec := func(context.Context, Segment, map[string]bool) ([]string, error) { return nil, nil }
	if _, err := NewOrchestrator(OrchestratorConfig{ChainID: ""}, chainOrder(3), store, exec); err == nil {
		t.Fatal("空 ChainID 应报错")
	}
	if _, err := NewOrchestrator(OrchestratorConfig{ChainID: "c"}, chainOrder(3), store, nil); err == nil {
		t.Fatal("空 exec 应报错")
	}
	if _, err := NewOrchestrator(OrchestratorConfig{ChainID: "c"}, nil, store, exec); err == nil {
		t.Fatal("空链应报错")
	}
}
