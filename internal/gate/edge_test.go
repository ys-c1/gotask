package gate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInvalidInputs 验证参数与状态前置条件。
func TestInvalidInputs(t *testing.T) {
	svc := NewService(openTempStore(t))

	if err := svc.AddGate("", 30, 0); err == nil {
		t.Fatal("空闸门名应报错")
	}
	if err := svc.AddGate("g1", 0, 0); err == nil {
		t.Fatal("非正超时应报错")
	}
	if err := svc.AddGate("g1", 30, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddGate("g1", 30, 0); err == nil {
		t.Fatal("重复闸门应报错")
	}
	if err := svc.Enqueue("", "g1", 1, 0); err == nil {
		t.Fatal("空任务 ID 应报错")
	}
	if err := svc.Enqueue("t1", "missing", 1, 0); err != ErrGateNotFound {
		t.Fatalf("不存在的闸门应返回 ErrGateNotFound，实为 %v", err)
	}
	if err := svc.Enqueue("t1", "g1", 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Enqueue("t1", "g1", 1, 0); err == nil {
		t.Fatal("重复任务应报错")
	}
	// 闸门终态后拒绝新任务入队。
	if _, err := svc.Timeout("g1", 30); err != nil {
		t.Fatal(err)
	}
	if err := svc.Enqueue("t2", "g1", 1, 30); err == nil {
		t.Fatal("终态闸门不应再接受任务")
	}
	if err := svc.RemoveGate("missing"); err != ErrGateNotFound {
		t.Fatalf("删除不存在的闸门应报错，实为 %v", err)
	}
	if err := svc.Reject("missing"); err != ErrGateNotFound {
		t.Fatalf("拒绝不存在的闸门应报错，实为 %v", err)
	}
	if _, err := svc.Timeout("missing", 30); err != ErrGateNotFound {
		t.Fatalf("超时不存在的闸门应报错，实为 %v", err)
	}
}

// TestTimeoutBeforeDeadline 未到截止时刻不产生任何迁移。
func TestTimeoutBeforeDeadline(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	before := st.LogEntries()
	committed, err := svc.Timeout("g1", 29)
	if err != nil || committed {
		t.Fatalf("未到点不应提交: committed=%v err=%v", committed, err)
	}
	if st.LogEntries() != before {
		t.Fatal("未到点不应写 WAL")
	}
	if g, _ := st.Gate("g1"); g.State != Pending {
		t.Fatalf("闸门应仍 pending，实为 %s", g.State)
	}
}

// TestStats 统计口径：等待/终态/配额/WAL 条数。
func TestStats(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1", "t2"}, 0)
	got := svc.Stats()
	if got.Gates != 1 || got.WaitingTasks != 2 || got.Holds != 2 || got.TerminalTasks != 0 {
		t.Fatalf("初始统计不对: %+v", got)
	}
	if _, err := svc.Timeout("g1", 30); err != nil {
		t.Fatal(err)
	}
	got = svc.Stats()
	if got.WaitingTasks != 0 || got.TerminalTasks != 2 || got.Holds != 0 {
		t.Fatalf("超时后统计不对: %+v", got)
	}
}

// TestReplayCorruption WAL 出现无法解析的行时 Open 必须报错而不是静默截断。
func TestReplayCorruption(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wal")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// 追加一行损坏日志。
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not-json\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "WAL 损坏") {
		t.Fatalf("损坏的 WAL 应在重放时报错，实为 %v", err)
	}
}

// TestPanicRollsBack 事务闭包 panic 时不得写 WAL、不得改状态。
func TestPanicRollsBack(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	before := st.LogEntries()

	err := st.Update(func(tx *Tx) error {
		tx.UpsertGate(GateRecord{Name: "g1", State: Expired, Deadline: 30})
		panic("boom")
	})
	if !errors.Is(err, ErrCrashed) {
		t.Fatalf("panic 应转为 ErrCrashed，实为 %v", err)
	}
	if st.LogEntries() != before {
		t.Fatal("panic 的事务不得落 WAL")
	}
	if g, _ := st.Gate("g1"); g.State != Pending {
		t.Fatalf("panic 后状态应不变，实为 %s", g.State)
	}
}

// TestReopenWithoutChange 关闭后原样重开，数据与索引一致。
func TestReopenWithoutChange(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	path := st.Path()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.AllWaiting(); len(got) != 1 || got[0].ID != "t1" {
		t.Fatalf("重开后等待列表不对: %v", got)
	}
	if h, ok := st2.Hold("t1"); !ok || h.Amount != 10 {
		t.Fatalf("重开后配额持有应保留: %+v ok=%v", h, ok)
	}
}
