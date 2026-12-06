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
	// 链跨到 5 后窗口延长为 5+10=15；12 仍在同一条重投链内。
	if !d.Seen("k", 12) {
		t.Fatal("链内应重复")
	}
	// 12 投递后窗口为 12+10=22；16 仍在链内。
	if !d.Seen("k", 16) {
		t.Fatal("链内应重复")
	}
	// 下一次距链首 33，超出 22 的窗口，视为新事件；链重启后窗口回到 33+10。
	if d.Seen("k", 33) {
		t.Fatal("窗口外不应重复")
	}
}

// 同一事件 3 秒内投递 5 次：窗口必须覆盖整条链，只唤醒一次。
func TestDedupCoversRedeliveryChain(t *testing.T) {
	d, _ := NewDedup(10)
	var wake int
	for _, at := range []int{0, 1, 2, 3, 4} {
		if !d.Seen("k", at) {
			wake++ // 未判重 → 唤醒一次
		}
	}
	if wake != 1 {
		t.Fatalf("5 次投递应只唤醒 1 次，实为 %d", wake)
	}
}

// 窗口起点按事件时间戳对齐，跨过 epoch 的整秒边界也不会拆链。
func TestDedupNoEpochEdge(t *testing.T) {
	d, _ := NewDedup(4)
	var wake int
	for _, at := range []int{3, 4, 5, 6, 7} { // 跨过 epoch 的 4s 边界
		if !d.Seen("k", at) {
			wake++
		}
	}
	if wake != 1 {
		t.Fatalf("跨边界的一条链应只唤醒 1 次，实为 %d", wake)
	}
	if n := d.Len(); n != 1 {
		t.Fatalf("应只有一个键，实为 %d", n)
	}
	if d.Seen("k", 14) { // 距链首 14，已出窗
		t.Fatal("窗口外不应判重")
	}
}

// 上游重投次数越多，链越长，窗口长度随之自适应拉长；有上限时封顶。
func TestDedupAdaptiveWindow(t *testing.T) {
	d, _ := NewDedup(10)
	for i := 0; i < 10; i++ { // 高峰期：10 次投递，间隔 3
		d.Seen("k", i*3)
	}
	if got := d.Span("k"); got != 27 {
		t.Fatalf("链跨度应为 27，实为 %d", got)
	}
	if got := d.Window("k"); got != 37 { // 跨度 27 + 基准 10
		t.Fatalf("窗口应自适应为 37，实为 %d", got)
	}
	// 设上限（合法重发周期）后不得越过上限。
	b, err := NewDedupBounded(10, 30)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		b.Seen("k", i*3)
	}
	if got := b.Window("k"); got != 30 {
		t.Fatalf("窗口应封顶 30，实为 %d", got)
	}
}

func TestDropExpiredFirst(t *testing.T) {
	items := []Item{{Key: "a", Priority: 5, At: 3}, {Key: "b", Priority: 1, At: 0}}
	got := Drop(items, 1, 10, 10)
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("应丢过期项：%v", got)
	}
}

// 端点核对：窗口下界取 T=D 时会漏掉末投，取 T>D 时两端都不漏；
// 窗口上界取 T=P 时合法重发不漏，越过 P 开始丢事件。
func TestDedupWindowEndpoints(t *testing.T) {
	// 下界一端：ttl=3（=D，链跨度 3s）
	d, _ := NewDedup(3)
	for i := 0; i < 5; i++ { // 3 秒内 5 次投递，间隔 0.75s 取整
		d.Seen("k", i*3/4)
	}
	if d.Seen("k", 6) { // 距链首 6 >= 窗口 3+3=6，应判新事件
		t.Fatal("应判为新事件")
	}
	// 对齐到同一链：末投 3 距链首 3，仍在自适应窗口（5）内，应判重
	d2, _ := NewDedup(3)
	d2.Seen("k", 0)       // 首投，窗口 3
	d2.Seen("k", 1)       // 链内，窗口 1+3
	d2.Seen("k", 2)       // 链内，窗口 2+3
	if !d2.Seen("k", 3) { // 3-0=3 < 5，仍判重
		t.Fatal("自适应窗口应覆盖末投")
	}

	// 上界一端：T=P=30 时不丢合法重发
	d3, err := NewDedupBounded(10, 30)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if d3.Seen("g", i*30) { // 每 30s 一次合法事件，T 恰为 30 仍应放行
			t.Fatalf("T=P 时合法重发不应判重，%d 被丢", i)
		}
	}
}
