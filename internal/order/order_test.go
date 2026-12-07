package order

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

// 支付（seq=2）先于创建（seq=1）到达：窗口内必须先缓存、按事件时间戳重排后再放行。
func TestBufferReordersByEventTimestamp(t *testing.T) {
	b, err := NewBuffer(10)
	if err != nil {
		t.Fatal(err)
	}
	// 支付事件先到，此时还没有水位线，只能排队，不能按到达时间直接放行。
	if got, _ := b.Push(Event{Key: "order-1", Seq: 2, Arrive: 100}, 100); len(got) != 0 {
		t.Fatalf("支付先到时不应放行任何事件：%v", got)
	}
	if b.Pending() != 1 {
		t.Fatalf("事件应留在队列里等待，Pending=%d", b.Pending())
	}
	// 创建事件后到：跨度小于窗口，继续等待，二者都不允许落库/放行。
	if got, _ := b.Push(Event{Key: "order-1", Seq: 1, Arrive: 101}, 101); len(got) != 0 {
		t.Fatalf("窗口未满前不应放行：%v", got)
	}
	// 队首等满一个窗口，按事件时间戳排序放行：创建在前、支付在后。
	got := b.Drain(111)
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("应按事件时间戳排序放行：%v", got)
	}
	if b.Pending() != 0 {
		t.Fatalf("放行后队列应清空，Pending=%d", b.Pending())
	}
}

// 迟到超过窗口上限：直接失败，由上游补发，不能无限等待。
func TestBufferRejectsBeyondWindow(t *testing.T) {
	b, _ := NewBuffer(5)
	// seq=10 先进队等待，尚未放行。
	if _, err := b.Push(Event{Key: "k", Seq: 10, Arrive: 0}, 0); err != nil {
		t.Fatal(err)
	}
	// seq=4 与已见最大值跨度为 6 > 5，等再久也追不上，入队即拒。
	_, err := b.Push(Event{Key: "k", Seq: 4, Arrive: 1}, 1)
	if !errors.Is(err, model.ErrLate) {
		t.Fatalf("超窗事件应返回 ErrLate，got=%v", err)
	}
	if b.Pending() != 1 {
		t.Fatalf("被拒事件不得进入队列，Pending=%d", b.Pending())
	}
}

// 已放行水位线之前的事件一律拒绝（补发重投也不重复处理）。
func TestBufferRejectsBelowWatermark(t *testing.T) {
	b, _ := NewBuffer(10)
	_, _ = b.Push(Event{Key: "k", Seq: 1, Arrive: 0}, 10)
	_, _ = b.Push(Event{Key: "k", Seq: 2, Arrive: 1}, 11)
	if _, err := b.Push(Event{Key: "k", Seq: 1, Arrive: 12}, 12); !errors.Is(err, model.ErrLate) {
		t.Fatalf("水位线之前的事件应拒绝，got=%v", err)
	}
}

// 等够一个完整窗口后，即使后续事件仍未到，队首也必须放行（等待有上限）。
func TestBufferFlushByWaitTime(t *testing.T) {
	b, _ := NewBuffer(10)
	_, _ = b.Push(Event{Key: "k", Seq: 1, Arrive: 0}, 0)
	if b.Pending() != 1 {
		t.Fatal("首事件应排队等待对端或超时")
	}
	got := b.Drain(10)
	if len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("等满窗口应放行：%v", got)
	}
}

// 窗口内的乱序跨度（恰好等于窗口）必须被吸收，并严格按时间戳顺序放行。
func TestBufferAbsorbsInWindowGap(t *testing.T) {
	b, _ := NewBuffer(5)
	_, _ = b.Push(Event{Key: "k", Seq: 6, Arrive: 0}, 0)
	got, err := b.Push(Event{Key: "k", Seq: 1, Arrive: 1}, 1)
	if err != nil {
		t.Fatalf("跨度等于窗口应吸收：%v", err)
	}
	// max-head = 5 >= W，事件时间条件先放行队首 seq=1。
	if len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("应先放行队首创建事件：%v", got)
	}
	// seq=6 等满自己的窗口后再放行，顺序绝不会颠倒。
	got = b.Drain(5)
	if len(got) != 1 || got[0].Seq != 6 {
		t.Fatalf("队首之后的事件应在自身等待期满后放行：%v", got)
	}
}

// 不同实体的事件互不阻塞、水位线各自独立。
func TestBufferPerKeyWatermark(t *testing.T) {
	b, _ := NewBuffer(10)
	_, _ = b.Push(Event{Key: "a", Seq: 2, Arrive: 5}, 5)
	got, _ := b.Push(Event{Key: "b", Seq: 1, Arrive: 0}, 10)
	// b 的首事件等满窗口放行，a 只等了 5 个单位，继续排队。
	if len(got) != 1 || got[0].Key != "b" {
		t.Fatalf("各 Key 应独立推进：%v", got)
	}
	if b.Pending() != 1 {
		t.Fatalf("a 应继续排队，Pending=%d", b.Pending())
	}
}

func TestNewBufferRejectsBadWindow(t *testing.T) {
	if _, err := NewBuffer(0); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("窗口必须为正，got=%v", err)
	}
}
