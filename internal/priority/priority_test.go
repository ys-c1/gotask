package priority

import (
	"testing"
)

func approxFloat(a, b, tol float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= tol
}

func TestConfigScoreFormulaAndCaps(t *testing.T) {
	cfg := Config{Rate: 0.01, MaxBoost: 9, Ceiling: 10}

	// 线性段：base=1，等 100s，boost=1 → 2。
	if got := cfg.Score(1, 100); !approxFloat(got, 2.0, 1e-9) {
		t.Fatalf("线性段得分错误：%v", got)
	}
	// 增量帽生效：boost=min(100,9)=9 → base1+9=10，再被 Ceiling 压到 10。
	if got := cfg.Score(1, 10000); got != 10 {
		t.Fatalf("增量帽/天花板应把低优得分压到 10，got %v", got)
	}
	// 高优基础分 10 也被天花板约束在 10，老化不能把任何任务抬过最高档。
	if got := cfg.Score(10, 10000); got != 10 {
		t.Fatalf("天花板应约束高优得分，got %v", got)
	}
	// Rate=0 退化为固定优先级。
	if got := (Config{}).Score(7, 99999); got != 7 {
		t.Fatalf("关闭老化应返回基础分，got %v", got)
	}
	// 负等待按 0 处理。
	if got := cfg.Score(3, -5); got != 3 {
		t.Fatalf("负等待应按 0 处理，got %v", got)
	}
}

func TestConfigValidate(t *testing.T) {
	bad := []Config{
		{Rate: -1},
		{Rate: 0.01, MaxBoost: -1},
		{Rate: 0.01, Ceiling: -1},
	}
	for i, c := range bad {
		if c.Validate() == nil {
			t.Fatalf("非法配置 %d 应报错：%+v", i, c)
		}
	}
	if (Config{Rate: 0.005, Ceiling: 10}).Validate() != nil {
		t.Fatal("合法配置不应报错")
	}
}

func TestQueueStaticPriorityOrder(t *testing.T) {
	q := New(Config{}) // 无老化
	q.Push(Item{ID: "L", Class: "low", Priority: 1, EnqueuedAt: 0})
	q.Push(Item{ID: "H", Class: "high", Priority: 10, EnqueuedAt: 0})

	if got := q.Pop(0); got.ID != "H" {
		t.Fatalf("固定优先级应先选高优，got %s", got.ID)
	}
	if got := q.Pop(0); got.ID != "L" {
		t.Fatalf("高优取走后应选低优，got %s", got.ID)
	}
	if q.Pop(0) != nil {
		t.Fatal("空队列 Pop 应返回 nil")
	}
	if q.Peek(0) != nil || q.Pick(0) != -1 || q.Len() != 0 {
		t.Fatal("空队列状态不对")
	}
}

func TestQueueAgingPromotesOldLowAtCeilingTie(t *testing.T) {
	// α=0.05、天花板=高优档 10：古老低优等 7200s 后得分被压到 10；
	// 全新高优基础分也是 10；同分按入队先后裁决，老低优先跑（老化晋升）。
	q := New(CeilingConfig(0.05, 10))
	q.Push(Item{ID: "L-ancient", Class: "low", Priority: 1, EnqueuedAt: 0})
	q.Push(Item{ID: "H-fresh", Class: "high", Priority: 10, EnqueuedAt: 7200})

	peek := q.Peek(7200)
	if peek == nil || peek.ID != "L-ancient" {
		t.Fatalf("封顶同分 + FIFO 应让古老低优优先，peek=%v", peek)
	}
	if got := q.Pop(7200).ID; got != "L-ancient" {
		t.Fatalf("应先调度老化晋升的老低优，got %s", got)
	}
}

func TestCapPreventsRunawayOvertake(t *testing.T) {
	capped := CeilingConfig(0.5, 10)
	for _, w := range []int{1, 10, 100, 1000, 100000} {
		if s := capped.Score(1, w); s > 10+1e-9 {
			t.Fatalf("有天花板时低优得分不得超过高优档：w=%d score=%v", w, s)
		}
	}
	uncapped := Config{Rate: 0.5}
	if s := uncapped.Score(1, 100000); s <= 10 {
		t.Fatalf("无上限老化分应随等待无限增长，got %v", s)
	}
}

func TestQueueTieBreakEnqueueThenSeq(t *testing.T) {
	q := New(Config{})
	q.Push(Item{ID: "a", Priority: 5, EnqueuedAt: 10})
	q.Push(Item{ID: "b", Priority: 5, EnqueuedAt: 10})
	q.Push(Item{ID: "c", Priority: 5, EnqueuedAt: 5})

	if got := q.Pop(100).ID; got != "c" {
		t.Fatalf("同分应先按入队时刻，c 最早，got %s", got)
	}
	if got := q.Pop(100).ID; got != "a" {
		t.Fatalf("同入队时刻应按入队序号 FIFO，a 先于 b，got %s", got)
	}
	if got := q.Pop(100).ID; got != "b" {
		t.Fatalf("最后应取 b，got %s", got)
	}
}

func TestQueuePickDoesNotMutate(t *testing.T) {
	q := New(Config{Rate: 0.01, Ceiling: 10})
	q.Push(Item{ID: "L", Priority: 1, EnqueuedAt: 0})
	if q.Pick(3600) < 0 || q.Len() != 1 {
		t.Fatal("Pick 不应移除任务")
	}
	items := q.Items()
	if len(items) != 1 || items[0].ID != "L" || items[0].Seq != 1 {
		t.Fatalf("Items 快照不对：%+v", items)
	}
}
