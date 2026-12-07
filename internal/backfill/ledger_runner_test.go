package backfill

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestLedgerUniqueScopeIsBatchScoped 验证唯一约束范围是 (batch_id, shard_key)：
// 同一业务分片键在两个批次各登记一行；同批次重复领取已完成片被拒绝。
func TestLedgerUniqueScopeIsBatchScoped(t *testing.T) {
	l := NewLedger()
	const key = "biz-shard-b03"

	st, err := l.Claim(BatchFull1, key)
	if err != nil || st.Status != ShardRunning || st.Attempts != 1 {
		t.Fatalf("首次领取异常：%+v %v", st, err)
	}
	if err := l.MarkDone(BatchFull1, key, 100); err != nil {
		t.Fatal(err)
	}
	// 同一 ShardKey 在 B2 是另一次回填的分片，必须允许登记。
	if _, err := l.Claim(BatchIncr2, key); err != nil {
		t.Fatalf("跨批次同片键应允许：%v", err)
	}
	// B1 重复投递已完成片 -> ErrShardAlreadyDone。
	if _, err := l.Claim(BatchFull1, key); !errors.Is(err, ErrShardAlreadyDone) {
		t.Fatalf("同批次重复领取应返回 ErrShardAlreadyDone，实际 %v", err)
	}
	if st, ok := l.Lookup(BatchFull1, key); !ok || st != ShardDone {
		t.Fatalf("回查状态应为 done，实际 %q ok=%v", st, ok)
	}
	counts := l.BatchStatusCounts(BatchFull1)
	if counts[ShardDone] != 1 {
		t.Fatalf("B1 done 计数应为 1，实际 %v", counts)
	}

	// 对账：一个已完成片 + 一个计划中存在但台账缺失的片 -> OK=false, Missing=1。
	tasks := []ShardTask{
		{BatchID: BatchFull1, ShardKey: key},
		{BatchID: BatchFull1, ShardKey: "biz-shard-missing"},
	}
	recon := l.ReconcileBatch(BatchFull1, tasks)
	if recon.Done != 1 || recon.Missing != 1 || recon.OK {
		t.Fatalf("对账结果不对：%+v", recon)
	}
}

// TestRunnerRedeliveryRechecksByBatch 模拟队列至少一次投递：
// 同一批分片消息投递两遍，第二遍全部按批次回查跳过，汇总仍为 400 条真值。
func TestRunnerRedeliveryRechecksByBatch(t *testing.T) {
	fx := mustFixture(t)
	tasks, err := BizShardTasks(BatchFull1, fx.Base, FullKeySpec, BizBuckets)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLedger()
	sink := NewIdempotentSummary()
	r := &Runner{
		Control: NewControl(),
		Ledger:  l,
		Handle: func(t ShardTask) error {
			for _, rec := range t.Members {
				if _, err := sink.Upsert(rec); err != nil {
					return err
				}
			}
			return nil
		},
	}
	doubled := append(append([]ShardTask{}, tasks...), tasks...)
	rep, err := r.Run(context.Background(), doubled)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Executed) != len(tasks) {
		t.Fatalf("应执行 %d 片，实际 %d", len(tasks), len(rep.Executed))
	}
	if len(rep.SkippedDone) != len(tasks) {
		t.Fatalf("重投应跳过 %d 片，实际 %d", len(tasks), len(rep.SkippedDone))
	}
	if sink.Len() != 400 || sink.Total() != 400 {
		t.Fatalf("幂等汇总应收敛 400/400，实际 rows=%d sum=%d", sink.Len(), sink.Total())
	}
	if recon := l.ReconcileBatch(BatchFull1, tasks); !recon.OK || recon.Done != len(tasks) {
		t.Fatalf("批次对账应全部 done：%+v", recon)
	}
}

// TestRunnerPauseStopsDBPressure 确定性验证：首片在途时暂停，
// 放行首片后 Runner 停在片间闸门，观察 100ms 内 Handle 调用数冻结为 1；
// Resume 后全部片恰好执行一次。
func TestRunnerPauseStopsDBPressure(t *testing.T) {
	var calls atomic.Int64
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	const n = 5
	tasks := make([]ShardTask, n)
	for i := range tasks {
		tasks[i] = ShardTask{
			BatchID:  "BF-PAUSE-TEST",
			ShardKey: fmt.Sprintf("pause-%02d", i),
			Members:  []Record{{TenantID: "t-a", BizDate: fixtureDateD1, BizID: fmt.Sprintf("ord-%05d", i+1), Metric: 1}},
		}
	}
	ctl := NewControl()
	r := &Runner{
		Control: ctl,
		Ledger:  NewLedger(),
		Handle: func(t ShardTask) error {
			got := calls.Add(1)
			if got == 1 {
				close(firstEntered)
				<-releaseFirst // 模拟首片查库/写回在途
			}
			return nil
		},
	}
	errCh := make(chan error, 1)
	repCh := make(chan *RunReport, 1)
	go func() {
		rep, err := r.Run(context.Background(), tasks)
		repCh <- rep
		errCh <- err
	}()

	<-firstEntered
	ctl.Pause() // 热更开始：请求暂停
	close(releaseFirst)

	// 暂停窗口内轮询：Handle 是唯一的库访问点，调用数必须保持 1。
	deadline := time.Now().Add(100 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := calls.Load(); got != 1 {
			t.Fatalf("暂停期间仍在压库：Handle 调用 %d 次", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !ctl.Paused() {
		t.Fatal("闸门应处于暂停态")
	}

	ctl.Resume() // 热更结束：恢复回填
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run 返回错误：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Resume 后 Runner 未在超时内完成")
	}
	rep := <-repCh
	if calls.Load() != n {
		t.Fatalf("恢复后总调用应为 %d，实际 %d", n, calls.Load())
	}
	if len(rep.Executed) != n || len(rep.SkippedDone) != 0 {
		t.Fatalf("应执行 %d 片且无跳过：executed=%d skipped=%d", n, len(rep.Executed), len(rep.SkippedDone))
	}
}

// TestRunnerPauseBeforeStart 验证启动前已暂停时不发起任何库调用。
func TestRunnerPauseBeforeStart(t *testing.T) {
	var calls atomic.Int64
	tasks := []ShardTask{
		{BatchID: "B", ShardKey: "k1", Members: []Record{{Metric: 1}}},
		{BatchID: "B", ShardKey: "k2", Members: []Record{{Metric: 1}}},
		{BatchID: "B", ShardKey: "k3", Members: []Record{{Metric: 1}}},
	}
	ctl := NewControl()
	ctl.Pause()
	r := &Runner{Control: ctl, Ledger: NewLedger(), Handle: func(ShardTask) error {
		calls.Add(1)
		return nil
	}}
	done := make(chan struct{})
	go func() {
		_, _ = r.Run(context.Background(), tasks)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("暂停态启动不应触库，实际调用 %d", got)
	}
	ctl.Resume()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Resume 后未完成")
	}
	if calls.Load() != 3 {
		t.Fatalf("恢复后应调用 3 次，实际 %d", calls.Load())
	}
}

// TestRunnerCancelWhilePaused 验证暂停等待可被上下文取消（停机/热更流程）。
func TestRunnerCancelWhilePaused(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ctl := NewControl()
	ctl.Pause()
	handleCalled := atomic.Int64{}
	r := &Runner{
		Control: ctl,
		Ledger:  NewLedger(),
		Handle: func(ShardTask) error {
			handleCalled.Add(1)
			return nil
		},
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, []ShardTask{{BatchID: "B", ShardKey: "k", Members: []Record{{Metric: 1}}}})
		errCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("应返回 context.Canceled，实际 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后 Runner 未退出")
	}
	if handleCalled.Load() != 0 {
		t.Fatal("取消前不应执行 Handle")
	}
}

// TestConcurrentClaimSingleWinner 验证台账唯一约束语义在并发领取下
// 恰好一个成功者，其余收到 InFlight（配合 -race 验证锁）。
func TestConcurrentClaimSingleWinner(t *testing.T) {
	l := NewLedger()
	const n = 50
	var wg sync.WaitGroup
	var winners, busy, otherErr atomic.Int64
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := l.Claim(BatchFull1, "same-shard-key")
			switch {
			case err == nil:
				winners.Add(1)
			case errors.Is(err, ErrShardInFlight):
				busy.Add(1)
			default:
				otherErr.Add(1)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 || busy.Load() != n-1 || otherErr.Load() != 0 {
		t.Fatalf("并发领取结果异常：winners=%d busy=%d other=%d", winners.Load(), busy.Load(), otherErr.Load())
	}
	st, ok := l.Lookup(BatchFull1, "same-shard-key")
	if !ok || st != ShardRunning {
		t.Fatalf("台账状态应为 running：%q %v", st, ok)
	}
}

// TestControlResumeWakesWaiters 验证多个等待者在 Resume 后全部放行。
func TestControlResumeWakesWaiters(t *testing.T) {
	ctl := NewControl()
	ctl.Pause()
	const n = 10
	var wg sync.WaitGroup
	released := make(chan struct{}, n)
	ctx := context.Background()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ctl.Wait(ctx); err != nil {
				t.Errorf("Wait 意外错误：%v", err)
				return
			}
			released <- struct{}{}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	if len(released) != 0 {
		t.Fatal("暂停期间不应有等待者放行")
	}
	ctl.Resume()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Resume 后等待者未全部放行")
	}
	if len(released) != n {
		t.Fatalf("应有 %d 个等待者放行，实际 %d", n, len(released))
	}
}
