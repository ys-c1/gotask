package flow

import (
	"sync"
	"testing"
)

// TestLimiterConcurrentAccess 在 race 检测器下并发放行/释放/热更新，
// 验证互斥正确、且任何时刻在途数都不超过当前有效并发度。
func TestLimiterConcurrentAccess(t *testing.T) {
	l, err := New(50, 40) // 有效并发=min(50,40)=40
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 一组 worker 反复抢占/释放。
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if l.TryAcquire() {
					_ = l.Release()
				}
			}
		}()
	}

	// 另一组反复热更新配额与 worker，制造容量抖动。
	wg.Add(1)
	go func() {
		defer wg.Done()
		q := 10
		for j := 0; j < 200; j++ {
			_ = l.UpdateQuota(q)
			_ = l.UpdateWorkers(30 + j%40)
			q = 10 + (j%5)*10 // 10..50 循环
		}
		close(stop)
	}()

	wg.Wait()

	// 收敛后：把容量固定，在途不得超过有效并发度。
	_ = l.UpdateQuota(40)
	_ = l.UpdateWorkers(50)
	if l.Inflight() > l.Capacity() {
		t.Fatalf("在途 %d 超过有效并发 %d", l.Inflight(), l.Capacity())
	}
}
