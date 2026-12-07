package eventqueue

import (
	"math/rand"
	"sort"
	"testing"
)

func order(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Key
	}
	return out
}

func TestOrderByBizTimeNotArrival(t *testing.T) {
	q := New()
	// 到达顺序 3→1→2，业务时间 30→10→20。
	arrivals := []Item{
		{Key: "e3", Topic: "order.paid", BizTime: 30, ArrivedAt: 100},
		{Key: "e1", Topic: "order.paid", BizTime: 10, ArrivedAt: 101},
		{Key: "e2", Topic: "order.paid", BizTime: 20, ArrivedAt: 102},
	}
	for _, it := range arrivals {
		if _, err := q.Push(it); err != nil {
			t.Fatal(err)
		}
	}
	got := order(q.Sorted())
	want := []string{"e1", "e2", "e3"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("应按业务时间出队，实为 %v", got)
	}
	if q.Late(arrivals[0]) != 20 || q.Late(arrivals[1]) != 20 {
		// e3 业务时间最新，迟到 0；这里只抽查 e1。
		if q.Late(arrivals[1]) != 20 {
			t.Fatalf("e1 迟到量应为 20，实为 %d", q.Late(arrivals[1]))
		}
	}
}

func TestSameBizTimePriorityThenFIFO(t *testing.T) {
	q := New()
	items := []Item{
		{Key: "low-first", Topic: "t", BizTime: 5, Priority: 0},
		{Key: "high", Topic: "t", BizTime: 5, Priority: 9},
		{Key: "low-second", Topic: "t", BizTime: 5, Priority: 0},
	}
	for _, it := range items {
		_, _ = q.Push(it)
	}
	got := order(q.Sorted())
	if got[0] != "high" || got[1] != "low-first" || got[2] != "low-second" {
		t.Fatalf("同业务时间应先优先级后到达顺序：%v", got)
	}
}

func TestLateEventJumpsAhead(t *testing.T) {
	q := New()
	_, _ = q.Push(Item{Key: "new", Topic: "t", BizTime: 100, ArrivedAt: 1})
	// 迟到的旧事件后到，但业务时间更早，应排到队首。
	late, _ := q.Push(Item{Key: "old", Topic: "t", BizTime: 40, ArrivedAt: 2})
	if next, _ := q.Peek(); next.Key != "old" {
		t.Fatalf("迟到旧事件应排到队首，实为 %s", next.Key)
	}
	if q.Late(late) != 60 {
		t.Fatalf("迟到量应为 60，实为 %d", q.Late(late))
	}
}

func TestPopDrainsInOrder(t *testing.T) {
	q := New()
	for i := 0; i < 5; i++ {
		_, _ = q.Push(Item{Key: string(rune('a' + i)), Topic: "t", BizTime: int64(5 - i)})
	}
	var got []string
	for {
		it, ok := q.Pop()
		if !ok {
			break
		}
		got = append(got, it.Key)
	}
	want := []string{"e", "d", "c", "b", "a"}
	if len(got) != len(want) {
		t.Fatalf("出队数量不对：%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("出队顺序不对：%v", got)
		}
	}
	if q.Len() != 0 {
		t.Fatalf("应已排空：%d", q.Len())
	}
}

func TestPushRejectsEmptyKeyOrTopic(t *testing.T) {
	q := New()
	if _, err := q.Push(Item{Topic: "t"}); err != ErrBadItem {
		t.Fatalf("缺业务键应报错：%v", err)
	}
	if _, err := q.Push(Item{Key: "k"}); err != ErrBadItem {
		t.Fatalf("缺主题应报错：%v", err)
	}
	if q.Len() != 0 {
		t.Fatalf("非法事件不应入队：%d", q.Len())
	}
}

func TestHeapPropertyUnderRandomArrival(t *testing.T) {
	q := New()
	r := rand.New(rand.NewSource(7))
	n := 200
	want := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		bt := r.Int63n(50)
		want = append(want, bt)
		_, _ = q.Push(Item{Key: string(rune('A'+i%26)) + string(rune('0'+i%10)), Topic: "t", BizTime: bt})
	}
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	sorted := q.Sorted()
	for i := 0; i < n; i++ {
		if sorted[i].BizTime != want[i] {
			t.Fatalf("第 %d 项业务时间 %d，期望 %d", i, sorted[i].BizTime, want[i])
		}
	}
}
