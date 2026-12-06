package api

import (
	"errors"
	"testing"
)

// 端到端：原执行者跑完前两步后“换人”，新执行者用外置状态恢复 skip 集合。
// 这直接验证 dag.Run 的 skip 来自外置存储，而不是本地内存。
func TestDAGRerunAcrossWorker(t *testing.T) {
	g := NewGraph()
	ranOnWorker2 := []string{}
	add := func(name string, deps ...string) {
		_ = g.Add(Step{Name: name, Deps: deps, Fn: func() error {
			ranOnWorker2 = append(ranOnWorker2, name)
			return nil
		}})
	}
	add("fetch")
	add("clean", "fetch")
	add("write", "clean")

	// worker1 的本地完成记录（模拟已外置）。
	st := NewMemStore()
	w, err := NewWriter(st, KindDAGDone)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"fetch", "clean"} {
		if err := PutState(w, "T-1", s, []byte("done")); err != nil {
			t.Fatal(err)
		}
	}

	// worker2：本地状态为空，只能从外置恢复。
	hits, missing, err := ReplayState(st, "T-1", []string{"fetch", "clean", "write"}, KindDAGDone)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || len(missing) != 1 || missing[0] != "write" {
		t.Fatalf("恢复结果不对：hits=%v missing=%v", hits, missing)
	}
	run, err := g.Run(hits)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranOnWorker2) != 1 || ranOnWorker2[0] != "write" {
		t.Fatalf("迁移后应只跑 write，实跑 %v", ranOnWorker2)
	}
	if len(run.Done) != 3 {
		t.Fatalf("Done 集合未包含跳过的步骤：%v", run.Done)
	}

	// 对照组：本地版 skip 为空，三步全部重跑。
	ranOnWorker2 = nil
	local := NewMemStore()
	hits2, _, _ := ReplayState(local, "T-1", []string{"fetch", "clean", "write"}, KindDAGDone)
	if _, err := g.Run(hits2); err != nil {
		t.Fatal(err)
	}
	if len(ranOnWorker2) != 3 {
		t.Fatalf("本地版应全量重跑 3 步，实跑 %v", ranOnWorker2)
	}
}

// 迁移时外置记录被截断，必须报错而非静默重算。
func TestMigrationRejectsTruncatedState(t *testing.T) {
	st := NewMemStore()
	w, _ := NewWriter(st, KindStepOut)
	_ = PutState(w, "T-1", "clean", []byte("intermediate"))
	slot := Slot{Kind: KindStepOut, Key: Key{TaskID: "T-1", StepID: "clean"}}
	_ = st.Truncate(slot, 6)

	if _, _, err := ReplayState(st, "T-1", []string{"clean"}, KindStepOut); err == nil || !errors.Is(err, ErrStateCorrupt) {
		t.Fatalf("截断记录应被拒绝，实为 %v", err)
	}
}
