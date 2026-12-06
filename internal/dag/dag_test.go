package dag

import (
	"testing"

	"gotask/internal/model"
)

// 续跑后 Done 必须是完整集合：跳过步骤 + 新执行步骤。
func TestRunDoneIncludesSkipped(t *testing.T) {
	g := New()
	ran := []string{}
	for _, n := range []string{"a", "b", "c"} {
		name := n
		deps := []string(nil)
		if name == "b" {
			deps = []string{"a"}
		}
		if name == "c" {
			deps = []string{"b"}
		}
		_ = g.Add(model.Step{Name: name, Deps: deps, Fn: func() error {
			ran = append(ran, name)
			return nil
		}})
	}
	run, err := g.Run(map[string]bool{"a": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Done) != 3 || run.Done[0] != "a" || run.Done[2] != "c" {
		t.Fatalf("Done 应含跳过的 a：%v", run.Done)
	}
	if len(ran) != 2 || ran[0] != "b" || ran[1] != "c" {
		t.Fatalf("应只执行 b、c：%v", ran)
	}
}
