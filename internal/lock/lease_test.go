package lock

import (
	"sync"
	"testing"
)

// 批次租约：同批次串行、不同批次并行。用计数信号量模拟分布式租约。
type batchLease struct {
	mu     sync.Mutex
	active map[string]int
	max    int // 每批最多允许 1 个执行者
}

func newBatchLease() *batchLease { return &batchLease{active: map[string]int{}, max: 1} }

func (l *batchLease) lease(batch string) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[batch] >= l.max {
		return nil, ErrHeld // 同批已有执行者
	}
	l.active[batch]++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.active[batch]--
	}, nil
}

func TestLeaseSerializesSameBatch(t *testing.T) {
	tbl := NewWithLease(newBatchLease().lease)
	k := Key{Task: "同步", Batch: "B1", Unit: "U1"}
	block := make(chan struct{})
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := tbl.Run("B1", "A", k, func() (bool, error) {
			close(entered)
			<-block
			return true, nil
		})
		done <- err
	}()
	<-entered
	// 同批第二个入口应被租约拦住。
	_, err := tbl.Run("B1", "B", k, func() (bool, error) { return true, nil })
	if err == nil {
		t.Fatal("同批次应串行，第二个入口应失败")
	}
	close(block)
	if err := <-done; err != nil {
		t.Fatalf("首个执行者应成功：%v", err)
	}
	// 首个释放租约后，同批下一个入口可以继续。
	if _, err := tbl.Run("B1", "C", k, func() (bool, error) { return true, nil }); err != nil {
		t.Fatalf("租约释放后应可继续：%v", err)
	}
}

func TestLeaseAllowsCrossBatchParallel(t *testing.T) {
	tbl := NewWithLease(newBatchLease().lease)
	var mu sync.Mutex
	running, peak := 0, 0
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for _, b := range []string{"B1", "B2", "B3"} {
		wg.Add(1)
		go func(b string) {
			defer wg.Done()
			k := Key{Task: "同步", Batch: b, Unit: "U1"}
			if _, err := tbl.Run(b, "h-"+b, k, func() (bool, error) {
				mu.Lock()
				running++
				if running > peak {
					peak = running
				}
				mu.Unlock()
				<-gate
				mu.Lock()
				running--
				mu.Unlock()
				return true, nil
			}); err != nil {
				t.Errorf("批次 %s 应可并行：%v", b, err)
			}
		}(b)
	}
	waitRunning(t, &mu, &running, 3)
	close(gate)
	wg.Wait()
	if peak < 3 {
		t.Fatalf("不同批次应并行，峰值 %d", peak)
	}
}
