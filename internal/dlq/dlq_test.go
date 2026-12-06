package dlq

import (
	"testing"

	"gotask/internal/dag"
)

func sampleEntries() []dag.DLQEntry {
	return []dag.DLQEntry{
		{RunID: "r1", Step: "debit", Action: dag.ActionProbeUnknown, Reason: "无法判定"},
		{RunID: "r1", Step: "order", Action: dag.ActionCompFailed, Reason: "退款失败"},
	}
}

func TestEnqueueAndDedup(t *testing.T) {
	q := New()
	added := q.Enqueue(sampleEntries())
	if len(added) != 2 || q.OpenLen() != 2 {
		t.Fatalf("应入队 2 条，实为 %d", len(added))
	}
	// 同 run+step 的待处理条目重复入队应被去重。
	again := q.Enqueue([]dag.DLQEntry{{RunID: "r1", Step: "debit", Action: dag.ActionProbeUnknown}})
	if len(again) != 0 || q.OpenLen() != 2 {
		t.Fatal("待处理同 run+step 不应重复入队")
	}
}

// TestPurgeKeepsOpen 是核心约束：人工处理前死信不能被清理。
func TestPurgeKeepsOpen(t *testing.T) {
	q := New()
	q.Enqueue(sampleEntries())
	if n := q.Purge(); n != 0 {
		t.Fatalf("全部待处理时 Purge 必须删 0 条，实为 %d", n)
	}
	if q.Len() != 2 || q.OpenLen() != 2 {
		t.Fatal("待处理死信在 Purge 后必须原样保留")
	}

	// 处理其中一条后，Purge 只能删已处理的那一条。
	open := q.Open()
	if err := q.Resolve(open[0].ID, "人工核对账单后手工退款"); err != nil {
		t.Fatal(err)
	}
	if n := q.Purge(); n != 1 {
		t.Fatalf("Purge 应只删 1 条已处理项，实为 %d", n)
	}
	if q.Len() != 1 || q.OpenLen() != 1 {
		t.Fatalf("另一条待处理死信必须保留，len=%d open=%d", q.Len(), q.OpenLen())
	}
}

func TestResolveGuards(t *testing.T) {
	q := New()
	q.Enqueue(sampleEntries())
	id := q.Open()[0].ID
	if err := q.Resolve("不存在", "x"); err == nil {
		t.Fatal("不存在的 ID 应报错")
	}
	if err := q.Resolve(id, "结论"); err != nil {
		t.Fatal(err)
	}
	if err := q.Resolve(id, "重复处理"); err == nil {
		t.Fatal("已处理条目不能重复 Resolve")
	}
}
