package api

import (
	"errors"
	"testing"

	"gotask/internal/heartbeat"
)

func TestHeartbeatAPIRangeAndFencing(t *testing.T) {
	cfg := DefaultHeartbeatConfig()
	min, max, err := HeartbeatBounds(cfg)
	if err != nil || min != 11 || max != 15 {
		t.Fatalf("api 区间推导应为 [11,15]: %d %d %v", min, max, err)
	}
	tr, err := NewHeartbeatTracker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Assign("t1", "a", 0); err != nil {
		t.Fatal(err)
	}
	if err := tr.Beat(HeartbeatBeat{TaskID: "t1", Executor: "a", Epoch: 1, At: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Reassign("t1", "b", 10); err != nil {
		t.Fatal(err)
	}
	if err := tr.Beat(HeartbeatBeat{TaskID: "t1", Executor: "a", Epoch: 1, At: 11}); !errors.Is(err, heartbeat.ErrStaleEpoch) {
		t.Fatalf("经 api 入口的旧心跳应失效，实为 %v", err)
	}
	pts := HeartbeatSweep()
	if len(pts) != 24 {
		t.Fatalf("扫描点数应为 24，实为 %d", len(pts))
	}
	ep := HeartbeatCorpus()
	if len(ep) != 48 {
		t.Fatalf("语料应为 48，实为 %d", len(ep))
	}
}
