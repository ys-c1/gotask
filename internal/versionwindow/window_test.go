package versionwindow

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestSafeSegmentStopsAtBreakEdge(t *testing.T) {
	defaultBreaks := DefaultBreakMap // 只有 2↔3 断点
	midBreak := []BreakEdge{{From: 3, To: 4, Field: "x"}}
	cases := []struct {
		name     string
		versions []int
		breaks   []BreakEdge
		d        int
		wantLo   int
		wantHi   int
	}{
		{"header-v3 被左侧断点封住", []int{2, 3}, defaultBreaks, 3, 3, 3},
		{"header-v2 被右侧断点封住", []int{2, 3}, defaultBreaks, 2, 2, 2},
		{"兼容边 3→4 可向右扩", []int{2, 3, 4}, defaultBreaks, 3, 3, 4},
		{"无断点全段", []int{2, 3, 4}, nil, 2, 2, 4},
		{"断点在 3↔4 时 v3 向左扩", []int{2, 3, 4}, midBreak, 3, 2, 3},
	}
	for _, c := range cases {
		lo, hi, err := SafeSegment(c.versions, c.breaks, c.d)
		if err != nil {
			t.Fatalf("%s: unexpected err %v", c.name, err)
		}
		if lo != c.wantLo || hi != c.wantHi {
			t.Fatalf("%s: 区间=[%d,%d]， want [%d,%d]", c.name, lo, hi, c.wantLo, c.wantHi)
		}
	}
	if _, _, err := SafeSegment([]int{2, 3}, DefaultBreakMap, 9); err == nil {
		t.Fatal("头部版本不在序列中应报错")
	}
}

func TestDeriveSafeWindowAnswer(t *testing.T) {
	sw, err := DeriveSafeWindow(3, []int{2, 3}, DefaultBreakMap)
	if err != nil {
		t.Fatal(err)
	}
	if sw.Lo != 3 || sw.Hi != 3 || sw.Span != 0 {
		t.Fatalf("安全窗口应为 [3,3] span0，实为 [%d,%d] span%d", sw.Lo, sw.Hi, sw.Span)
	}
	if !sw.CrossesBreak || sw.Break == nil || sw.Break.Field != "state" {
		t.Fatalf("应识别 v2↔v3 state 断点：%+v", sw)
	}
}

// TestAdmitUsesActualParserNotDeclaration 证明放行按实际解析器版本 + 文件头，
// 任务声明（哪怕谎称 v3 且兼容）不参与裁决。
func TestAdmitUsesActualParserNotDeclaration(t *testing.T) {
	tasks := []ReaderTask{
		{Name: "liar", ParserVersion: 2, DeclaredVersion: 3, DeclaresCompat: true},
		{Name: "honest-v3", ParserVersion: 3, DeclaredVersion: 3},
	}
	admitted, blocked := AdmitBySpan(tasks, 3, 0)
	if len(admitted) != 1 || admitted[0].Name != "honest-v3" {
		t.Fatalf("w=0 只应放行实际 v3 任务， admitted=%+v", admitted)
	}
	if len(blocked) != 1 || blocked[0].Name != "liar" {
		t.Fatalf("谎称 v3 的实际 v2 任务必须被阻断， blocked=%+v", blocked)
	}
	admitted, blocked = AdmitBySpan(tasks, 3, 1)
	if len(admitted) != 2 || len(blocked) != 0 {
		t.Fatalf("w=1 两个都应放行， admitted=%d blocked=%d", len(admitted), len(blocked))
	}
}

func standardGroup() []ReaderTask {
	return []ReaderTask{
		{
			Name: "task-v2", ParserVersion: 2, DeclaredVersion: 2, DeclaresCompat: true,
			Parse: func(b []byte) ([]InterpretedRecord, error) {
				r, _, e := ParseV2(b)
				return r, e
			},
		},
		{
			Name: "task-v3", ParserVersion: 3, DeclaredVersion: 3,
			Parse: func(b []byte) ([]InterpretedRecord, error) {
				r, _, e := ParseV3(b)
				return r, e
			},
		},
	}
}

// TestEndpointCheckNumbers 锁定题目要求的跨度两端差值：
// 紧端 w=0：P=1,M=0；宽端 w=1：P=2,M=160；ΔP=+1, ΔM=+160, Δ率=+16pp。
func TestEndpointCheckNumbers(t *testing.T) {
	ds, err := BuildDataset(DefaultCorpusSize, DefaultConflictPerHundred)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := CheckEndpoints(ds.Raw, standardGroup(), DefaultCorpusSize)
	if err != nil {
		t.Fatal(err)
	}
	if ec.Tight.AdmittedParallelism != 1 || ec.Tight.MisalignedRecords != 0 || ec.Tight.BlockedTasks != 1 {
		t.Fatalf("紧端数字不对：%+v", ec.Tight)
	}
	if ec.Wide.AdmittedParallelism != 2 || ec.Wide.MisalignedRecords != 160 {
		t.Fatalf("宽端数字不对：%+v", ec.Wide)
	}
	if ec.Wide.MisalignedRate != 0.16 {
		t.Fatalf("宽端错位率应为 0.16，实为 %v", ec.Wide.MisalignedRate)
	}
	d := ec.Delta
	if d.ParallelismDiff != 1 || d.MisalignedDiff != 160 || d.RatePPDiff != 16.0 || d.SpanDiff != 1 {
		t.Fatalf("差值不对：%+v", d)
	}
}

// TestRunParallelActuallyOverlaps 用屏障证明两个任务确实在不同 goroutine
// 中并行（峰值并发=2），而不是串行执行。
func TestRunParallelActuallyOverlaps(t *testing.T) {
	var entered sync.WaitGroup
	entered.Add(2)
	release := make(chan struct{})
	mk := func(name string, ver int) ReaderTask {
		return ReaderTask{
			Name:          name,
			ParserVersion: ver,
			Parse: func(_ []byte) ([]InterpretedRecord, error) {
				entered.Done()
				<-release
				return []InterpretedRecord{{Index: 0, Canonical: StateRunning}}, nil
			},
		}
	}
	done := make(chan struct{})
	var peak int32
	var runs []TaskRun
	go func() {
		runs, peak = RunParallel([]ReaderTask{mk("a", 2), mk("b", 3)}, []byte("ignored"))
		close(done)
	}()
	entered.Wait()
	close(release)
	<-done
	if atomic.LoadInt32(&peak) < 2 {
		t.Fatalf("两个任务应重叠执行，实测峰值并发=%d", peak)
	}
	if len(runs) != 2 || runs[0].Err != nil || runs[1].Err != nil {
		t.Fatalf("并行运行结果异常：%+v", runs)
	}
}
