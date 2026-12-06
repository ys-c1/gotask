package event

import "testing"

func TestMatchPriority(t *testing.T) {
	rules := []Rule{
		{Topic: "order.*", Priority: 1, Handler: "a"},
		{Topic: "order.paid", Priority: 9, Handler: "b"},
		{Topic: "user.*", Priority: 5, Handler: "c"},
	}
	got := Match(rules, "order.paid")
	if len(got) != 2 || got[0].Handler != "b" {
		t.Fatalf("匹配不对：%v", got)
	}
}

// 多条命中时 Dispatch 必须只执行优先级最高的一条。
func TestDispatchOnlyTop(t *testing.T) {
	rules := []Rule{
		{Topic: "order.*", Priority: 1, Handler: "deduct-stock"},
		{Topic: "order.paid", Priority: 9, Handler: "settle-order"},
		{Topic: "user.*", Priority: 5, Handler: "noop"},
	}
	var ran []string
	if !Dispatch(rules, "order.paid", func(h string) { ran = append(ran, h) }) {
		t.Fatal("应命中")
	}
	if len(ran) != 1 || ran[0] != "settle-order" {
		t.Fatalf("多命中时只能执行最高优先级一条，实际：%v", ran)
	}
	if Dispatch(rules, "cart.added", func(h string) { ran = append(ran, h) }) {
		t.Fatal("不应命中")
	}
}

// 同优先级必须取先注册的那条，重复执行结果稳定。
func TestDispatchTieBreakByRegistration(t *testing.T) {
	rules := []Rule{
		{Topic: "order.*", Priority: 5, Handler: "first"},
		{Topic: "order.paid", Priority: 5, Handler: "second"},
	}
	for i := 0; i < 100; i++ {
		top, ok := MatchTop(rules, "order.paid")
		if !ok || top.Handler != "first" {
			t.Fatalf("同优先级应稳定取先注册者，实际：%v", top)
		}
	}
}

// 互斥组：order.* 与 order.paid 可同命中一条事件，必须互斥；user.* 独立。
func TestMutexGroups(t *testing.T) {
	rules := []Rule{
		{Topic: "order.*", Priority: 1, Handler: "a"},
		{Topic: "order.paid", Priority: 9, Handler: "b"},
		{Topic: "user.*", Priority: 5, Handler: "c"},
	}
	groups := MutexGroups(rules)
	if len(groups) != 1 || len(groups[0]) != 2 {
		t.Fatalf("互斥组不对：%v", groups)
	}
	if groups[0][0].Topic != "order.*" || groups[0][1].Topic != "order.paid" {
		t.Fatalf("组内应保持注册顺序：%v", groups[0])
	}
}

var benchSink int

// 模拟一次有副作用的处理器调用（如扣库存的写库开销）。
func runHandler(h string) {
	n := 0
	for i := 0; i < 1000; i++ {
		n += i
	}
	benchSink += n + len(h)
}

// 全执行版：命中几条跑几条。
func BenchmarkDispatchAll(b *testing.B) {
	rules := []Rule{
		{Topic: "order.*", Priority: 1, Handler: "deduct-stock"},
		{Topic: "order.paid", Priority: 9, Handler: "settle-order"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, r := range Match(rules, "order.paid") {
			runHandler(r.Handler)
		}
	}
}

// 互斥版：只跑优先级最高的一条。
func BenchmarkDispatchTop(b *testing.B) {
	rules := []Rule{
		{Topic: "order.*", Priority: 1, Handler: "deduct-stock"},
		{Topic: "order.paid", Priority: 9, Handler: "settle-order"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Dispatch(rules, "order.paid", runHandler)
	}
}

func TestDedupWindow(t *testing.T) {
	d, err := NewDedup(10)
	if err != nil {
		t.Fatal(err)
	}
	if d.Seen("k", 0) {
		t.Fatal("首次不应重复")
	}
	if !d.Seen("k", 5) {
		t.Fatal("窗口内应重复")
	}
	if d.Seen("k", 12) {
		t.Fatal("窗口外不应重复")
	}
}

func TestDropExpiredFirst(t *testing.T) {
	items := []Item{{Key: "a", Priority: 5, At: 3}, {Key: "b", Priority: 1, At: 0}}
	got := Drop(items, 1, 10, 10)
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("应丢过期项：%v", got)
	}
}
