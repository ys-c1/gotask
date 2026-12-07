package audit

import "testing"

func TestHashChainVerify(t *testing.T) {
	l := NewWithClock(func() int64 { return 1000 })
	l.Append("u1", "batch.permission_ok", "B1", "total=2")
	l.Append("u1", "item.approved", "CHG-1", "ok")
	l.Append("u2", "item.blocked", "CHG-2", "rules=R10")
	if err := l.Verify(); err != nil {
		t.Fatalf("正常哈希链应校验通过：%v", err)
	}
	if l.Len() != 3 || l.CountAction("item.approved") != 1 {
		t.Fatalf("事件计数不对：len=%d", l.Len())
	}
}

func TestHashChainDetectsTamper(t *testing.T) {
	l := NewWithClock(func() int64 { return 1 })
	l.Append("u", "item.approved", "CHG-1", "ok")
	l.Append("u", "item.approved", "CHG-2", "ok")

	// 直接篡改内部事件（模拟日志被改）。
	evs := l.Events()
	evs[0].Detail = "tampered"
	l.mu.Lock()
	l.events[0].Detail = evs[0].Detail
	l.mu.Unlock()

	if err := l.Verify(); err == nil {
		t.Fatal("篡改审计事件后哈希链校验必须失败")
	}
}
