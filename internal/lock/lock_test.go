package lock

import (
	"errors"
	"sync"
	"testing"
)

// 两路入口各自判重、判重与执行之间无互斥：两条路径各自的去重表都认为首次。
func TestPerEntryDedupDoubleRuns(t *testing.T) {
	execute := func() {}
	var wg sync.WaitGroup
	var mu sync.Mutex
	count := 0
	run := func(seen map[string]bool) {
		defer wg.Done()
		if seen["task/b1/u1"] {
			return
		}
		seen["task/b1/u1"] = true // 本入口判重
		execute()
		mu.Lock()
		count++
		mu.Unlock()
	}
	wg.Add(2)
	go run(map[string]bool{}) // 定时入口
	go run(map[string]bool{}) // 手动入口
	wg.Wait()
	if count != 2 {
		t.Fatalf("各自判重应复现双跑，实际 %d 次", count)
	}
}

// 判重放在锁外、执行放在锁内：两个调用都判为"未完成"，顺序进入锁后仍执行两次。
func TestCheckOutsideLockDoubleRuns(t *testing.T) {
	var mu sync.Mutex
	shared := map[string]bool{}
	var executions int
	var wg sync.WaitGroup
	var gate sync.WaitGroup
	gate.Add(2)
	run := func() {
		defer wg.Done()
		// 锁外判重：两者都看到未完成。
		dup := shared["k"]
		gate.Done()
		gate.Wait() // 让两个判重都完成后再进入临界区
		mu.Lock()
		defer mu.Unlock()
		if dup {
			return
		}
		executions++ // 锁内没有重新判重
		shared["k"] = true
	}
	wg.Add(2)
	go run()
	go run()
	wg.Wait()
	if executions != 2 {
		t.Fatalf("判重不在临界区内仍应双跑，实际 %d 次", executions)
	}
}

// 判重与执行在同一临界区：恰好执行一次。
func TestDedupAndExecuteInOneCriticalSection(t *testing.T) {
	tbl := New()
	k := Key{Task: "sync", Batch: "b1", Unit: "u1"}
	var mu sync.Mutex
	done := map[string]bool{}
	var executions int
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := tbl.Run("b1", "holder", k, func() (bool, error) {
				mu.Lock()
				defer mu.Unlock()
				if done[k.String()] { // 临界区内判重
					return false, nil
				}
				done[k.String()] = true
				executions++ // 临界区内执行
				return true, nil
			})
			if err != nil && !errors.Is(err, ErrHeld) {
				t.Errorf("意外错误：%v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if executions != 1 {
		t.Fatalf("同临界区判重+执行应恰好 1 次，实际 %d", executions)
	}
	if _, ok := tbl.Held(k); ok {
		t.Fatal("执行结束后互斥键应已摘除")
	}
}

func TestErrHeldOnContention(t *testing.T) {
	tbl := New()
	k := Key{Task: "sync", Batch: "b1", Unit: "u1"}
	block := make(chan struct{})
	released := make(chan struct{})
	got := make(chan error, 1)
	go func() {
		_, err := tbl.Run("b1", "holder-a", k, func() (bool, error) {
			close(released)
			<-block
			return true, nil
		})
		got <- err
	}()
	<-released
	if _, err := tbl.Run("b1", "holder-b", k, func() (bool, error) { return true, nil }); !errors.Is(err, ErrHeld) {
		t.Fatalf("同一键并发应返回 ErrHeld，实际 %v", err)
	}
	close(block)
	if err := <-got; err != nil {
		t.Fatalf("持有者执行应成功：%v", err)
	}
}

func TestReleaseDistinguishesExitKind(t *testing.T) {
	k := Key{Task: "sync", Batch: "b1", Unit: "u1"}

	// Done：正常完成，主动摘除。
	tbl := New()
	if _, err := tbl.Run("b1", "holder-a", k, func() (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok := tbl.Held(k); ok {
		t.Fatal("Done 应主动摘除")
	}

	// Quit：主动退出，连接完好，同样主动摘除。
	if err := tbl.Release(k, "someone-not-holder", Quit); !errors.Is(err, ErrLost) {
		t.Fatalf("非持有者不能摘除：%v", err)
	}
	tbl2 := New()
	tbl2.held[k.String()] = "holder-a"
	if err := tbl2.Release(k, "holder-a", Quit); err != nil {
		t.Fatalf("主动退出应可摘除：%v", err)
	}
	if _, ok := tbl2.Held(k); ok {
		t.Fatal("主动退出后不应残留")
	}

	// HeartbeatLost：连接状态不明，不可本地自证，必须留给租约判定。
	tbl3 := New()
	tbl3.held[k.String()] = "holder-a"
	if err := tbl3.Release(k, "holder-a", HeartbeatLost); !errors.Is(err, ErrLost) {
		t.Fatalf("心跳丢失不应自行摘除：%v", err)
	}
	if _, ok := tbl3.Held(k); !ok {
		t.Fatal("心跳丢失时记录应保留给租约判定")
	}
}

func TestReleaseRejectsStaleHolder(t *testing.T) {
	tbl := New()
	k := Key{Task: "sync", Batch: "b1", Unit: "u1"}
	tbl.held[k.String()] = "holder-new" // 已被接管
	if err := tbl.Release(k, "holder-old", Done); !errors.Is(err, ErrLost) {
		t.Fatalf("旧持有者摘除应被拒绝：%v", err)
	}
	if err := tbl.Release(k, "holder-new", Done); err != nil {
		t.Fatalf("当前持有者应可摘除：%v", err)
	}
	if err := tbl.Release(k, "holder-new", Done); !errors.Is(err, ErrLost) {
		t.Fatalf("重复摘除应报易主：%v", err)
	}
}
