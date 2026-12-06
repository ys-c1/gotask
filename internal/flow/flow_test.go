package flow

import "testing"

func TestEffective(t *testing.T) {
	cases := []struct {
		name        string
		workers     int
		quota       int
		want        int
		wantErr     bool
	}{
		{"worker 多于配额，取配额", 100, 20, 20, false},
		{"worker 少于配额，取 worker", 8, 20, 8, false},
		{"相等", 20, 20, 20, false},
		{"worker 非法", 0, 20, 0, true},
		{"配额非法", 10, -1, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Effective(c.workers, c.quota)
			if c.wantErr {
				if err == nil {
					t.Fatalf("期望报错，实得 %d", got)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("Effective(%d,%d)=%d err=%v，期望 %d", c.workers, c.quota, got, err, c.want)
			}
			// 不变量：有效并发度永远不超过下游配额。
			if got > c.quota {
				t.Fatalf("并发度 %d 超过配额 %d", got, c.quota)
			}
		})
	}
}

func TestLimiterHotShrinkKeepsInflight(t *testing.T) {
	// 初始：100 worker、配额 100，可以放满 100 个在途。
	l, err := New(100, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if !l.TryAcquire() {
			t.Fatalf("第 %d 个槽应放行", i)
		}
	}
	if l.Inflight() != 100 {
		t.Fatalf("在途应=100，实得 %d", l.Inflight())
	}

	// 热更新：下游配额从 100 收缩到 20，不重启。
	if err := l.UpdateQuota(20); err != nil {
		t.Fatal(err)
	}
	if l.Capacity() != 20 {
		t.Fatalf("热更新后有效并发度应=20，实得 %d", l.Capacity())
	}
	// 关键：在跑的 100 个任务一个都没被打断。
	if l.Inflight() != 100 {
		t.Fatalf("缩额不应打断在跑任务，在途应仍=100，实得 %d", l.Inflight())
	}
	// 容量已收紧，新请求被挡。
	if l.TryAcquire() {
		t.Fatal("在途高于新容量时新请求必须被挡")
	}

	// 在跑任务陆续完成、释放槽位；在途压回 20 之前都不能进新的。
	for i := 0; i < 80; i++ {
		if err := l.Release(); err != nil {
			t.Fatal(err)
		}
		if l.TryAcquire() {
			t.Fatalf("在途仍高于容量，第 %d 次释放后不应放进新请求", i+1)
		}
	}
	if l.Inflight() != 20 {
		t.Fatalf("释放 80 个后在途应=20，实得 %d", l.Inflight())
	}
	// 在途仍等于容量（满），再放一个之前还得先释放。
	if l.TryAcquire() {
		t.Fatal("在途等于容量时仍应挡住")
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	// 在途回到容量内（19 < 20），恢复放行。
	if !l.TryAcquire() {
		t.Fatal("在途低于容量内应恢复放行")
	}
	if l.Inflight() != 20 {
		t.Fatalf("补进后在途应回到 20，实得 %d", l.Inflight())
	}
}

func TestLimiterGrowThenShrinkWorkers(t *testing.T) {
	l, _ := New(8, 20) // 有效并发=min(8,20)=8
	if l.Capacity() != 8 {
		t.Fatalf("初始有效并发应=8，实得 %d", l.Capacity())
	}
	for i := 0; i < 8; i++ {
		l.TryAcquire()
	}
	if l.TryAcquire() {
		t.Fatal("第 9 个应被 worker 数挡住")
	}
	// 扩 worker 到 50，但配额仍 20，有效并发只到 20。
	_ = l.UpdateWorkers(50)
	if l.Capacity() != 20 {
		t.Fatalf("扩 worker 后受配额约束，有效并发应=20，实得 %d", l.Capacity())
	}
	for i := 0; i < 12; i++ {
		if !l.TryAcquire() {
			t.Fatalf("扩 worker 后应能补到 20，第 %d 个失败", i)
		}
	}
	if l.TryAcquire() {
		t.Fatal("到 20 后应被配额挡住")
	}
}

func TestLimiterReleaseGuard(t *testing.T) {
	l, _ := New(4, 4)
	if err := l.Release(); err == nil {
		t.Fatal("空限流器多还应报错")
	}
}

func TestNewRejectsBadInput(t *testing.T) {
	if _, err := New(0, 10); err == nil {
		t.Fatal("worker 非正应报错")
	}
	l, _ := New(2, 2)
	if err := l.UpdateQuota(0); err == nil {
		t.Fatal("配额调成非正应报错")
	}
	if err := l.UpdateWorkers(-3); err == nil {
		t.Fatal("worker 调成非正应报错")
	}
}
