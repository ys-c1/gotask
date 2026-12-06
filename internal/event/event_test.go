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
	if d.Seen("k", 12) {
		t.Fatal("窗口外不应重复")
	}
}

func TestDropExpiredFirst(t *testing.T) {
	items := []Item{{Key: "a", Priority: 5, At: 0}, {Key: "b", Priority: 1, At: 9}}
	got := Drop(items, 1, 10, 10)
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("应丢过期项：%v", got)
	}
}
