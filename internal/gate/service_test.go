package gate

import (
	"errors"
	"path/filepath"
	"sort"
	"testing"
)

// openTempStore 每个用例独立 WAL 文件。
func openTempStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "gate.wal"))
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seedGateWithTasks(t *testing.T, svc *Service, gateName string, taskIDs []string, now int) {
	t.Helper()
	if err := svc.AddGate(gateName, 30, now); err != nil {
		t.Fatalf("建闸门失败: %v", err)
	}
	for i, id := range taskIDs {
		if err := svc.Enqueue(id, gateName, (i+1)*10, now+i); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}
}

// TestTimeoutAtomicMigration 验证超时后迁移集合 M1+M2+M3 在一个事务内全部完成，
// 且只产生一条 WAL。
func TestTimeoutAtomicMigration(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1", "t2"}, 0)

	entriesBefore := st.LogEntries()
	committed, err := svc.Timeout("g1", 30)
	if err != nil || !committed {
		t.Fatalf("超时迁移应提交: committed=%v err=%v", committed, err)
	}
	if got := st.LogEntries() - entriesBefore; got != 1 {
		t.Fatalf("M1+M2+M3 必须是单事务单 WAL，实为 %d 条", got)
	}

	g, _ := st.Gate("g1")
	if g.State != Expired {
		t.Fatalf("M1 缺失：闸门状态 %s", g.State)
	}
	if waiting := st.WaitingByGate("g1"); len(waiting) != 0 {
		t.Fatalf("M2 缺失：等待列表仍有 %d 个任务", len(waiting))
	}
	for _, id := range []string{"t1", "t2"} {
		task, ok := st.Task(id)
		if !ok || task.State != TaskExpired {
			t.Fatalf("M2 缺失：任务 %s 状态 %+v", id, task)
		}
		if _, held := st.Hold(id); held {
			t.Fatalf("M3 缺失：任务 %s 的配额仍未释放", id)
		}
	}
	if len(svc.Dangling(30)) != 0 {
		t.Fatal("迁移完成后不应有悬挂任务")
	}
}

// TestCrashBeforeCommitLeavesNothing 证明崩溃发生在提交前时，迁移集合整体未发生，
// 状态可完整重试，不会出现半成品。
func TestCrashBeforeCommitLeavesNothing(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	entriesBefore := st.LogEntries()

	if _, err := svc.TimeoutWithCrash("g1", 30); !errors.Is(err, ErrCrashed) {
		t.Fatalf("应注入崩溃，实为 %v", err)
	}
	if st.LogEntries() != entriesBefore {
		t.Fatal("崩溃的事务不得留下 WAL")
	}
	g, _ := st.Gate("g1")
	if g.State != Pending {
		t.Fatalf("崩溃后闸门应仍 pending，实为 %s", g.State)
	}
	if waiting := st.WaitingByGate("g1"); len(waiting) != 1 {
		t.Fatalf("崩溃后任务应仍在等待列表，实为 %d", len(waiting))
	}
	if _, held := st.Hold("t1"); !held {
		t.Fatal("崩溃后配额持有应原样保留")
	}

	// 重启重放：磁盘上没有半成品事务。
	path := st.Path()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	svc2 := NewService(st2)
	if g2, _ := st2.Gate("g1"); g2.State != Pending {
		t.Fatalf("重启后闸门应仍 pending，实为 %s", g2.State)
	}
	if len(st2.WaitingByGate("g1")) != 1 {
		t.Fatal("重启后等待索引应重建出该任务")
	}
	// 重试：一步到位。
	if _, err := svc2.Timeout("g1", 30); err != nil {
		t.Fatal(err)
	}
	if g2, _ := st2.Gate("g1"); g2.State != Expired || len(st2.WaitingByGate("g1")) != 0 {
		t.Fatalf("重试后迁移不完整: gate=%s waiting=%d", g2.State, len(st2.WaitingByGate("g1")))
	}
}

// TestRestartRebuildsWaitingIndex 验证进程重启后从等待列表重建索引，
// 已终态的任务不会被重新挂回。
func TestRestartRebuildsWaitingIndex(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1", "t2", "t3"}, 0)
	if _, err := svc.Timeout("g1", 30); err != nil {
		t.Fatal(err)
	}
	// 再来一个仍在等待的闸门。
	seedGateWithTasks(t, svc, "g2", []string{"t4"}, 100)

	path := st.Path()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.WaitingByGate("g1"); len(got) != 0 {
		t.Fatalf("终态闸门下不应重建出等待任务: %v", got)
	}
	got := st2.WaitingByGate("g2")
	if len(got) != 1 || got[0].ID != "t4" {
		t.Fatalf("等待索引重建错误: %v", got)
	}
	if all := st2.AllWaiting(); len(all) != 1 {
		t.Fatalf("全量等待列表应只剩 1 个，实为 %d", len(all))
	}
	// 重建后协调器仍能正常推进。
	svc2 := NewService(st2)
	if _, err := svc2.Timeout("g2", 130); err != nil {
		t.Fatal(err)
	}
	if len(st2.WaitingByGate("g2")) != 0 {
		t.Fatal("重启后的超时迁移未生效")
	}
}

// TestTwoPhaseLeavesDanglingThenSweep 复现评审缺陷：两步迁移在中间崩溃，
// 留下“闸门已过期、任务仍等待、配额未释放”的悬挂；重启不会自愈，
// 只有兜底扫描能按创建时间回收。
func TestTwoPhaseLeavesDanglingThenSweep(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1", "t2"}, 0)

	crash := true
	err := svc.TimeoutTwoPhase("g1", 30, func() bool {
		if crash {
			crash = false
			return true
		}
		return false
	})
	if !errors.Is(err, ErrCrashed) {
		t.Fatalf("应在两步之间崩溃，实为 %v", err)
	}

	// 模拟进程重启：重放 WAL。
	path := st.Path()
	_ = st.Close()
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	svc2 := NewService(st2)

	g, _ := st2.Gate("g1")
	if g.State != Expired {
		t.Fatalf("事务一已落盘：闸门应为 expired，实为 %s", g.State)
	}
	waiting := st2.WaitingByGate("g1")
	if len(waiting) != 2 {
		t.Fatalf("事务二丢失：应悬挂 2 个任务，实为 %d", len(waiting))
	}
	for _, id := range []string{"t1", "t2"} {
		if _, held := st2.Hold(id); !held {
			t.Fatalf("悬挂任务 %s 的配额应仍被占住", id)
		}
	}
	dangling := svc2.Dangling(30)
	if len(dangling) != 2 {
		t.Fatalf("应识别出 2 个悬挂任务，实为 %d", len(dangling))
	}

	// 无兜底时再次“重启”也不会自愈：悬挂是不可回收的。
	path2 := st2.Path()
	_ = st2.Close()
	st3, err := Open(path2)
	if err != nil {
		t.Fatal(err)
	}
	if len(NewService(st3).Dangling(30)) != 2 {
		t.Fatal("悬挂任务不会被重放自动清理，证明必须有兜底扫描")
	}

	// 兜底扫描：单事务回收 M2+M3（M1 已在事务一完成）。
	swept, err := NewService(st3).Sweep(30)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(swept)
	if len(swept) != 2 || swept[0] != "t1" || swept[1] != "t2" {
		t.Fatalf("回收集合不对: %v", swept)
	}
	if len(st3.WaitingByGate("g1")) != 0 || len(NewService(st3).Dangling(30)) != 0 {
		t.Fatal("兜底后悬挂应清零")
	}
	for _, id := range []string{"t1", "t2"} {
		task, _ := st3.Task(id)
		if task.State != TaskExpired {
			t.Fatalf("任务 %s 应为 expired，实为 %s", id, task.State)
		}
		if _, held := st3.Hold(id); held {
			t.Fatalf("任务 %s 配额未随兜底释放", id)
		}
	}
}

// TestSweepOrderingByCreatedAt 验证兜底按创建时间升序回收。
func TestSweepOrderingByCreatedAt(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	// 三个闸门，任务创建时刻依次为 5、1、9；每个都在两步之间崩溃。
	seed := []struct {
		gate, task string
		at         int
	}{
		{"gA", "a", 5},
		{"gB", "b", 1},
		{"gC", "c", 9},
	}
	for _, s := range seed {
		seedGateWithTasks(t, svc, s.gate, []string{s.task}, s.at)
	}
	for _, s := range seed {
		crashed := false
		err := svc.TimeoutTwoPhase(s.gate, s.at+30, func() bool {
			if !crashed {
				crashed = true
				return true
			}
			return false
		})
		if !errors.Is(err, ErrCrashed) {
			t.Fatalf("%s 应崩溃: %v", s.gate, err)
		}
	}
	swept, err := svc.Sweep(100)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"b", "a", "c"} // CreatedAt 1, 5, 9
	if len(swept) != 3 || swept[0] != want[0] || swept[1] != want[1] || swept[2] != want[2] {
		t.Fatalf("回收顺序应为 %v，实为 %v", want, swept)
	}
}

// TestOrphanSweep 验证闸门记录缺失时，孤儿任务按自身截止时刻被兜底回收。
func TestOrphanSweep(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"early", "late"}, 0)
	if err := svc.RemoveGate("g1"); err != nil {
		t.Fatal(err)
	}
	// 截止时刻未到：不回收。
	if swept, err := svc.Sweep(10); err != nil || len(swept) != 0 {
		t.Fatalf("未到截止时刻不应回收孤儿: swept=%v err=%v", swept, err)
	}
	// 截止时刻已过：全部回收并释放配额。
	swept, err := svc.Sweep(30)
	if err != nil || len(swept) != 2 {
		t.Fatalf("孤儿应被兜底回收: swept=%v err=%v", swept, err)
	}
	if len(svc.Dangling(30)) != 0 {
		t.Fatal("孤儿回收后悬挂应清零")
	}
	for _, id := range swept {
		if _, held := st.Hold(id); held {
			t.Fatalf("孤儿任务 %s 的配额未释放", id)
		}
	}
}

// TestApproveRejectAtomic 人工终态同样要求 M1+M2+M3 单事务。
func TestApproveRejectAtomic(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	before := st.LogEntries()
	if err := svc.Approve("g1"); err != nil {
		t.Fatal(err)
	}
	if st.LogEntries()-before != 1 {
		t.Fatal("审批通过必须单事务")
	}
	g, _ := st.Gate("g1")
	task, _ := st.Task("t1")
	if g.State != Approved || task.State != TaskReleased {
		t.Fatalf("审批迁移错误: gate=%s task=%s", g.State, task.State)
	}
	if _, held := st.Hold("t1"); held {
		t.Fatal("通过后配额应释放")
	}
	if err := svc.Approve("g1"); err == nil {
		t.Fatal("终态闸门不可再次迁移")
	}

	seedGateWithTasks(t, svc, "g2", []string{"t2"}, 0)
	if err := svc.Reject("g2"); err != nil {
		t.Fatal(err)
	}
	task2, _ := st.Task("t2")
	if g2, _ := st.Gate("g2"); g2.State != Rejected || task2.State != TaskRejected {
		t.Fatalf("拒绝迁移错误: gate=%s task=%s", g2.State, task2.State)
	}
	if _, held := st.Hold("t2"); held {
		t.Fatal("拒绝后配额应释放")
	}
}

// TestNormalWaitingIsNotDangling 正常等待窗口内的任务不是悬挂，扫描不得误伤。
func TestNormalWaitingIsNotDangling(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	if len(svc.Dangling(29)) != 0 {
		t.Fatal("未超时的等待任务不算悬挂")
	}
	swept, err := svc.Sweep(29)
	if err != nil || len(swept) != 0 {
		t.Fatalf("兜底扫描不得误伤正常等待: %v %v", swept, err)
	}
	if task, _ := st.Task("t1"); task.State != TaskWaiting {
		t.Fatalf("正常等待任务状态被改动: %s", task.State)
	}
}

// TestTimeoutIdempotent 超时推进幂等：重复调用不产生新事务、不误伤后入队任务。
func TestTimeoutIdempotent(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	seedGateWithTasks(t, svc, "g1", []string{"t1"}, 0)
	if _, err := svc.Timeout("g1", 30); err != nil {
		t.Fatal(err)
	}
	entries := st.LogEntries()
	committed, err := svc.Timeout("g1", 100)
	if err != nil || committed {
		t.Fatalf("已决闸门再次超时应为空事务: committed=%v err=%v", committed, err)
	}
	if st.LogEntries() != entries {
		t.Fatal("幂等调用不得追加 WAL")
	}
}
