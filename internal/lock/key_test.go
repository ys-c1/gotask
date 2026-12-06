package lock

import (
	"strings"
	"sync"
	"testing"
)

// 互斥键字段集合 = {Task, Batch, Unit}，见 Fields()。
// 下面逐字段证明：只要有一路入口（定时/手动）构造键时省略该字段，
// 该类任务的键就与另一路不同，互斥表无法把它们认成同一操作，于是重新双跑。
//
// 前提：两路入口面对的是同一批单据，且判重记录的身份是 (Task,Batch,Unit)。
// 若两路都按同一个遗漏后的字段集合构造，后果不是双跑，而是把不同操作
// 塌成同一个键（漏跑/错误串行）——这一并证明，避免把方向搞反。

func TestKeyFieldsCoverage(t *testing.T) {
	if got := Fields(); len(got) != 3 {
		t.Fatalf("互斥键字段集合应为 {Task,Batch,Unit}，实为 %v", got)
	}
	base := Key{Task: "结算", Batch: "B-2026-12-07", Unit: "U-001"}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyEncodingUnambiguous(t *testing.T) {
	pairs := [][2]Key{
		{{Task: "a:b", Batch: "c"}, {Task: "a", Batch: "b:c"}}, // 长度前缀不能有歧义
		{{Task: "a", Batch: "b", Unit: "c"}, {Task: "a", Batch: "b", Unit: ""}},
	}
	keys := map[string]bool{}
	for _, p := range pairs {
		if p[0].String() == p[1].String() {
			t.Fatalf("键编码有歧义：%q", p[0].String())
		}
	}
	for _, p := range pairs {
		for _, k := range p {
			if keys[k.String()] {
				t.Fatalf("不同键编码相同：%q", k.String())
			}
			keys[k.String()] = true
		}
	}
}

// doubleRun 用一个共享互斥表跑两路入口；returns 是否两边都执行了。
func doubleRun(t *testing.T, kScheduled, kManual Key) (ran1, ran2 bool) {
	t.Helper()
	// 直接用互斥表的存储原语（不含批次号校验）：漏 Batch 的键根本没有批次作用域，
	// 走 Run 会先被 ErrNoBatch 拦住，测不到"键不同就双跑"。现实中漏字段往往正是
	// 因为有一路入口绕过了校验；这里要证明的就是键不同 → 互相认不出 → 双跑。
	tbl := New()
	ran1 = tbl.acquire(kScheduled.String(), "定时") == nil
	if ran1 {
		defer tbl.release(kScheduled.String(), "定时", Done)
	}
	ran2 = tbl.acquire(kManual.String(), "手动") == nil
	if ran2 {
		defer tbl.release(kManual.String(), "手动", Done)
	}
	return ran1, ran2
}

func TestOmitTaskCausesDoubleRun(t *testing.T) {
	// 同类任务：手动补跑入口构造键时漏了 Task。
	// 定时：{同步, B1, U1}；手动：{B1, U1}（Task 为空）→ 键不同 → 双跑。
	_, ran2 := doubleRun(t,
		Key{Task: "同步", Batch: "B1", Unit: "U1"},
		Key{Batch: "B1", Unit: "U1"},
	)
	if !ran2 {
		t.Fatal("漏 Task 的两个键应都能拿到锁")
	}
	// 手动键本身也应该被 Validate 拒绝，避免"空 Task"静默成一种身份。
	if err := (Key{Batch: "B1", Unit: "U1"}).Validate(); err == nil {
		t.Fatal("缺 Task 的键应校验失败")
	}
}

func TestOmitBatchCausesDoubleRun(t *testing.T) {
	// 单据号跨批次复用：上一批 B1 仍在执行，手动入口不知道批次，键退化为 {同步, U1}。
	// 两个键不同 → 本批 U1 与上一批 U1 同时执行 → 同一单据双跑。
	if _, ran2 := doubleRun(t,
		Key{Task: "同步", Batch: "B1", Unit: "U1"},
		Key{Task: "同步", Unit: "U1"},
	); !ran2 {
		t.Fatal("漏 Batch 的两个键应都能拿到锁")
	}
}

func TestOmitUnitCausesDoubleRun(t *testing.T) {
	// 定时按单据分片加锁 {同步,B1,U1}；手动整批触发漏了 Unit，键为 {同步,B1}。
	// 两个键不同 → U1 在手动整批里又被执行一次。
	if _, ran2 := doubleRun(t,
		Key{Task: "同步", Batch: "B1", Unit: "U1"},
		Key{Task: "同步", Batch: "B1"},
	); !ran2 {
		t.Fatal("漏 Unit 的两个键应都能拿到锁")
	}
}

// 反向对照：两路都省略同一字段时不是"双跑"，而是把不同操作塌成一个键。
func TestGlobalOmissionCollapsesKeys(t *testing.T) {
	tbl := New()
	// 漏 Unit：同批两张单据落到同一键。
	k1 := Key{Task: "同步", Batch: "B1"}
	k2 := Key{Task: "同步", Batch: "B1"}
	if k1.String() != k2.String() {
		t.Fatal("漏 Unit 后应同键")
	}
	if err := tbl.Acquire("B1", k1.String(), "h"); err != nil {
		t.Fatalf("首张单据应拿到锁：%v", err)
	}
	if err := tbl.Acquire("B1", k2.String(), "h2"); err == nil {
		t.Fatal("同键第二次应被拒（漏跑），而不是双跑")
	}

	// 漏 Task：同批同单上两个任务类型落到同一键，第二类被跳过。
	ktx := Key{Batch: "B1", Unit: "U1"}
	inv := Key{Batch: "B1", Unit: "U1"}
	if ktx.String() != inv.String() {
		t.Fatal("漏 Task 后应同键")
	}
}

func TestBatchParallel(t *testing.T) {
	tbl := New()
	var mu sync.Mutex
	running, maxRunning := 0, 0
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for _, b := range []string{"B1", "B2"} {
		wg.Add(1)
		go func(b string) {
			defer wg.Done()
			k := Key{Task: "同步", Batch: b, Unit: "U1"}
			if _, err := tbl.Run(b, "h-"+b, k, func() (bool, error) {
				mu.Lock()
				running++
				if running > maxRunning {
					maxRunning = running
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
	waitRunning(t, &mu, &running, 2)
	close(gate)
	wg.Wait()
	if maxRunning < 2 {
		t.Fatalf("不同批次应并行，最大并行度 %d", maxRunning)
	}
}

func waitRunning(t *testing.T, mu *sync.Mutex, running *int, want int) {
	t.Helper()
	for i := 0; i < 100000; i++ {
		mu.Lock()
		got := *running
		mu.Unlock()
		if got >= want {
			return
		}
	}
	t.Fatalf("等待批次并行超时")
}

func TestBatchNumberNotTimestamp(t *testing.T) {
	g, err := NewGenerator("结算")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := 0; i < 3; i++ { // 同一时刻开三个批次
		b := g.Next()
		if strings.ContainsAny(b, ":-T") {
			t.Fatalf("批次号不应像时间戳：%s", b)
		}
		if seen[b] {
			t.Fatalf("批次号重复：%s", b)
		}
		seen[b] = true
	}
}

func TestBatchMustMatchKey(t *testing.T) {
	k := Key{Task: "同步", Batch: "B1", Unit: "U1"}
	if _, err := New().Run("B9", "h", k, func() (bool, error) { return true, nil }); err == nil {
		t.Fatal("批次号与键不一致应报错")
	}
	if _, err := New().Run("", "h", k, func() (bool, error) { return true, nil }); err == nil {
		t.Fatal("空批次号应报错")
	}
}

// 摘除侧的字段/身份校验：心跳丢失后若朴素地按"我记得我持有"去删，
// 会把接管者的锁删掉，随后第三方再拿到锁 → 双跑。必须按持有者身份校验。
func TestNaiveReleaseAfterHeartbeatLossDoubleRuns(t *testing.T) {
	k := Key{Task: "同步", Batch: "B1", Unit: "U1"}

	// 朴素实现：心跳丢失直接 delete，不看当前持有者。
	naive := New()
	naive.held[k.String()] = "A"
	naive.held[k.String()] = "B"   // 租约过期后 B 接管
	delete(naive.held, k.String()) // A 心跳恢复后误删 B 的锁
	ran, err := naive.Run("B1", "C", k, func() (bool, error) { return true, nil })
	if err != nil || !ran {
		t.Fatalf("朴素摘除后第三方应能拿到锁（证明双跑风险）：ran=%v err=%v", ran, err)
	}

	// 正确实现：心跳丢失不由本地摘除，且摘除必须核对持有者。
	right := New()
	right.held[k.String()] = "B"
	if err := right.Release(k, "A", HeartbeatLost); err == nil {
		t.Fatal("A 心跳丢失后不得摘除 B 的锁")
	}
	if err := right.Release(k, "B", Quit); err != nil {
		t.Fatalf("B 主动退出应可摘除：%v", err)
	}
}
