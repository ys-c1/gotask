package wake

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gotask/internal/model"
)

func TestKeyFullTupleDistinguishesAllContexts(t *testing.T) {
	// 场景 1：同一回调标识跨尝试（同任务重试，外部业务标识复用）。
	a1 := Callback{ID: "BIZ-7", TaskID: "T1", Attempt: 1}
	a2 := Callback{ID: "BIZ-7", TaskID: "T1", Attempt: 2}
	if a1.FullKey() == a2.FullKey() {
		t.Fatal("完整三元组必须区分同一任务的不同尝试")
	}
	// 缺 Attempt 的 (CallbackID,TaskID) 子集必然碰撞 → 新尝试被误吞。
	if Key(a1, FieldCallbackID|FieldTaskID) != Key(a2, FieldCallbackID|FieldTaskID) {
		t.Fatal("缺 Attempt 的子集键应当碰撞，这正是消融要核对的误吞来源")
	}

	// 场景 2：同一回调标识跨任务（标识命名空间不全局唯一）。
	b1 := Callback{ID: "BIZ-9", TaskID: "T1", Attempt: 1}
	b2 := Callback{ID: "BIZ-9", TaskID: "T2", Attempt: 1}
	if b1.FullKey() == b2.FullKey() {
		t.Fatal("完整三元组必须区分不同任务")
	}
	// 缺 TaskID 的 (CallbackID,Attempt) 子集必然碰撞 → 后到任务被误吞。
	if Key(b1, FieldCallbackID|FieldAttempt) != Key(b2, FieldCallbackID|FieldAttempt) {
		t.Fatal("缺 TaskID 的子集键应当碰撞")
	}

	// 场景 3：同一等待槽位收到两个不同回调标识（两个不同外部事件）。
	c1 := Callback{ID: "CB-A", TaskID: "T9", Attempt: 1}
	c2 := Callback{ID: "CB-B", TaskID: "T9", Attempt: 1}
	if c1.FullKey() == c2.FullKey() {
		t.Fatal("不同回调标识必须生成不同完整键")
	}
	// 缺 CallbackID 的 (TaskID,Attempt) 子集必然碰撞 → 第二个合法回调被误吞。
	if Key(c1, FieldTaskID|FieldAttempt) != Key(c2, FieldTaskID|FieldAttempt) {
		t.Fatal("缺 CallbackID 的子集键应当碰撞")
	}

	// 完整键对上述三组都必须两两不同。
	full := []string{a1.FullKey(), a2.FullKey(), b1.FullKey(), b2.FullKey(), c1.FullKey(), c2.FullKey()}
	seen := map[string]bool{}
	for _, k := range full {
		if seen[k] {
			t.Fatalf("完整键发生碰撞：%q", k)
		}
		seen[k] = true
	}

	// 分隔符/引号注入不得造成键碰撞：转义编码保证不同字段值得到不同键。
	tricky := []Callback{
		{ID: `x|task="T"`, TaskID: "T", Attempt: 1},
		{ID: "x", TaskID: `T"|attempt=1`, Attempt: 1},
		{ID: "x", TaskID: "T", Attempt: 2},
		{ID: `x"`, TaskID: "T", Attempt: 1},
	}
	seenKeys := map[string]bool{}
	for _, c := range tricky {
		k := c.FullKey()
		if seenKeys[k] {
			t.Fatalf("键编码存在歧义碰撞：%q", k)
		}
		seenKeys[k] = true
	}
}

func TestValidateRejectsMissingFields(t *testing.T) {
	cases := []Callback{
		{TaskID: "T1", Attempt: 1},            // 缺回调标识
		{ID: "C1", Attempt: 1},                // 缺任务号
		{ID: "C1", TaskID: "T1", Attempt: 0},  // 缺尝试序号
		{ID: "C1", TaskID: "T1", Attempt: -1}, // 非法尝试序号
	}
	for i, c := range cases {
		err := c.Validate()
		if err == nil || !errors.Is(err, model.ErrBadOption) {
			t.Fatalf("case %d 应拒绝且包裹 ErrBadOption，got %v", i, err)
		}
	}
	if err := (Callback{ID: "C1", TaskID: "T1", Attempt: 1}).Validate(); err != nil {
		t.Fatalf("三字段齐全不应报错：%v", err)
	}
}

func TestTableDedupWindow(t *testing.T) {
	tb, err := NewTable(10)
	if err != nil {
		t.Fatal(err)
	}
	if !tb.Admit("k", 0) {
		t.Fatal("首次应放行")
	}
	if tb.Admit("k", 5) {
		t.Fatal("窗口内重复应被拦截（Admit=false）")
	}
	if tb.Admit("k", 9) {
		t.Fatal("age=9 < ttl=10 仍在窗口内，应拦截")
	}
}

func TestTableTTLExpiryAllowsReuseAndSweep(t *testing.T) {
	tb, err := NewTable(100)
	if err != nil {
		t.Fatal(err)
	}
	seq := []struct {
		now  int64
		want bool
		note string
	}{
		{0, true, "首次放行"},
		{10, false, "窗口内重投拦截"},
		{100, true, "age==ttl 视为过期，同一标识可再次放行"},
		{150, false, "新窗口内重投拦截"},
		{200, true, "再次过期放行（第二代同标识回调不被永久吞掉）"},
	}
	for _, s := range seq {
		if got := tb.Admit("K", s.now); got != s.want {
			t.Fatalf("now=%d %s：Admit=%v want %v", s.now, s.note, got, s.want)
		}
	}
	if n := tb.Sweep(1000); n != 1 {
		t.Fatalf("Sweep 应清掉刷新到 200 的那条过期键，实际删除 %d", n)
	}
	if tb.Len() != 0 {
		t.Fatalf("清扫后表应为空，Len=%d", tb.Len())
	}
	if _, err := NewTable(0); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("ttl<=0 应返回 ErrBadOption，got %v", err)
	}
}

// TestTableConcurrentAdmitExactlyOne 是“按标识幂等”的可执行证明：
// 64 个 goroutine 同时对同一键做 check-and-mark，恰好一个放行。
func TestTableConcurrentAdmitExactlyOne(t *testing.T) {
	tb, _ := NewTable(1000)
	const n = 64
	var admitted int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if tb.Admit("same-callback-id", 0) {
				atomic.AddInt64(&admitted, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if admitted != 1 {
		t.Fatalf("并发同键回调应恰好 1 个放行，实际 %d", admitted)
	}
}

// TestManagerConcurrentDuplicateWakeOnce 复现事故并发形态：
// 同一回调两次（这里放大到 64 次）并发到达，处理函数可能真的并行执行，
// 但唤醒只允许发生一次。
func TestManagerConcurrentDuplicateWakeOnce(t *testing.T) {
	var wakes, inFlight, maxInFlight int64
	onWake := func(Callback) {
		atomic.AddInt64(&wakes, 1)
		cur := atomic.AddInt64(&inFlight, 1)
		for {
			old := atomic.LoadInt64(&maxInFlight)
			if cur <= old || atomic.CompareAndSwapInt64(&maxInFlight, old, cur) {
				break
			}
		}
		time.Sleep(2 * time.Millisecond) // 放大并行窗口，证明没有“检查后失效”的竞争
		atomic.AddInt64(&inFlight, -1)
	}
	m, err := NewManager(1000, AllFields, onWake)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Wait("T1", 1, 0); err != nil {
		t.Fatal(err)
	}

	const n = 64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r := m.Deliver(Callback{ID: "CB-DUP-1", TaskID: "T1", Attempt: 1}, 0)
			_ = r
		}()
	}
	close(start)
	wg.Wait()

	if got := atomic.LoadInt64(&wakes); got != 1 {
		t.Fatalf("重复回调并发下应只唤醒 1 次，处理函数实际被调用 %d 次（峰值并行 %d）", got, atomic.LoadInt64(&maxInFlight))
	}
	c := m.Counters()
	if c.Woken != 1 || c.Duplicate != n-1 {
		t.Fatalf("计数不符：%+v（期望 Woken=1 Duplicate=%d）", c, n-1)
	}
}

// TestLegacyReceiveWakesEveryTime 把“不去重版”钉死为对照：
// 同样 64 次并发回执，旧逻辑收到即唤醒，处理函数被调用 64 次。
func TestLegacyReceiveWakesEveryTime(t *testing.T) {
	var wakes int64
	const n = 64
	var wg sync.WaitGroup
	start := make(chan struct{})
	// 旧版等待标记没有去重：Deliver 等价于“收到就执行”。
	legacyDeliver := func() {
		atomic.AddInt64(&wakes, 1)
	}
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			legacyDeliver()
		}()
	}
	close(start)
	wg.Wait()
	if got := atomic.LoadInt64(&wakes); got != n {
		t.Fatalf("不去重版应每次回执都唤醒，实际 %d", got)
	}
}

// TestManagerSameCallbackIDDifferentAttemptBothWake 覆盖“任务号+尝试序号”
// 才能唯一确定一次唤醒：同一外部回调标识在重试的新尝试上是一次新唤醒。
func TestManagerSameCallbackIDDifferentAttemptBothWake(t *testing.T) {
	var woke []string
	var mu sync.Mutex
	m, err := NewManager(1000, AllFields, func(cb Callback) {
		mu.Lock()
		woke = append(woke, cb.TaskID+"/"+strconv.Itoa(cb.Attempt))
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Wait("T1", 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Wait("T1", 2, 100); err != nil {
		t.Fatal(err)
	}
	r1 := m.Deliver(Callback{ID: "BIZ-7", TaskID: "T1", Attempt: 1, At: 0}, 0)
	if r1.Kind != KindWoken {
		t.Fatalf("首次应唤醒，got %v", r1.Kind)
	}
	// 尝试 1 的重投：压制。
	if r := m.Deliver(Callback{ID: "BIZ-7", TaskID: "T1", Attempt: 1, At: 5}, 5); r.Kind != KindDuplicate {
		t.Fatalf("尝试 1 重投应判重复，got %v", r.Kind)
	}
	// 尝试 2 复用同一回调标识：三元组不同，必须放行唤醒。
	r2 := m.Deliver(Callback{ID: "BIZ-7", TaskID: "T1", Attempt: 2, At: 100}, 100)
	if r2.Kind != KindWoken {
		t.Fatalf("新尝试复用同一回调标识应唤醒，got %v", r2.Kind)
	}
	if len(woke) != 2 {
		t.Fatalf("应恰好唤醒 T1/1 与 T1/2 两次，got %v", woke)
	}
}

func TestManagerMissingFieldsRejectedBeforeTable(t *testing.T) {
	m, err := NewManager(1000, AllFields, func(Callback) { t.Fatal("缺字段回调不应触发唤醒") })
	if err != nil {
		t.Fatal(err)
	}
	r := m.Deliver(Callback{ID: "C", TaskID: "", Attempt: 1}, 0)
	if r.Kind != KindBadCallback {
		t.Fatalf("缺任务号应拒绝，got %v", r.Kind)
	}
	if m.Table().Len() != 0 {
		t.Fatal("校验失败的回调不应写入去重表")
	}
	if c := m.Counters(); c.Bad != 1 || c.Woken != 0 {
		t.Fatalf("计数不符：%+v", c)
	}
}

func TestManagerUnknownWaiter(t *testing.T) {
	var called int64
	m, _ := NewManager(1000, AllFields, func(Callback) { atomic.AddInt64(&called, 1) })
	r := m.Deliver(Callback{ID: "C1", TaskID: "GHOST", Attempt: 1}, 0)
	if r.Kind != KindNoWaiter {
		t.Fatalf("没有等待标记应 KindNoWaiter，got %v", r.Kind)
	}
	if atomic.LoadInt64(&called) != 0 {
		t.Fatal("无等待者不应触发处理")
	}
	// 同一回调重投仍被去重表压制（键已登记），不会反复报 NoWaiter。
	r2 := m.Deliver(Callback{ID: "C1", TaskID: "GHOST", Attempt: 1}, 1)
	if r2.Kind != KindDuplicate {
		t.Fatalf("重投应判重复，got %v", r2.Kind)
	}
}
