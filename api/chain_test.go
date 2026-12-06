package api

import (
	"strings"
	"testing"
)

func TestChainStudyFacade(t *testing.T) {
	s := RunChainStudy(DefaultChainParams())
	md := RenderChainReport(s)
	for _, want := range []string{"40.0%", "20–24 层", "链深上限", "分段"} {
		if !strings.Contains(md, want) {
			t.Fatalf("门面报告缺少 %q", want)
		}
	}
	segs, err := PlanChainSegments([]string{"L01", "L02", "L03", "L04", "L05", "L06", "L07"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 3 || segs[0].No != 1 || segs[1].No != 2 || segs[2].No != 3 {
		t.Fatalf("段号规划门面错误：%+v", segs)
	}
	if len(segs[2].Names) != 1 || segs[2].Names[0] != "L07" {
		t.Fatalf("末段应为 [L07]：%+v", segs[2])
	}

	store := NewChainMemoryStore()
	if err := store.Save(ChainCheckpoint{ChainID: "c1", CommittedSegment: 2, Done: []string{"L01"}}); err != nil {
		t.Fatal(err)
	}
	cp, ok, err := store.Load("c1")
	if err != nil || !ok || cp.CommittedSegment != 2 {
		t.Fatalf("检查点门面错误：%+v ok=%v err=%v", cp, ok, err)
	}
	if ErrLayerTimeout == nil {
		t.Fatal("ErrLayerTimeout 别名不应为空")
	}
}
