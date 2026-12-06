package comp

import "testing"

func TestCompensateRestoresBeforeNotDelta(t *testing.T) {
	s := NewStock(map[string]int{"book": 100})
	if err := s.Apply("c1", "book", -30); err != nil {
		t.Fatal(err)
	}
	if s.Value("book") != 70 {
		t.Fatalf("落地后应为 70，实为 %d", s.Value("book"))
	}
	ok, err := s.Compensate("c1")
	if err != nil || !ok {
		t.Fatalf("首次补偿应执行：ok=%v err=%v", ok, err)
	}
	if s.Value("book") != 100 {
		t.Fatalf("应恢复到原始值 100，实为 %d", s.Value("book"))
	}
}

func TestCompensateIdempotentNeverNegative(t *testing.T) {
	s := NewStock(map[string]int{"book": 10})
	_ = s.Apply("c1", "book", -10)
	for i := 0; i < 3; i++ {
		ok, err := s.Compensate("c1")
		if err != nil {
			t.Fatalf("第 %d 次补偿报错：%v", i+1, err)
		}
		if i > 0 && ok {
			t.Fatalf("第 %d 次补偿应无操作", i+1)
		}
		if s.Value("book") != 10 {
			t.Fatalf("重复补偿把库存改成了 %d", s.Value("book"))
		}
	}
	if _, err := s.Compensate("missing"); err != ErrUnknown {
		t.Fatalf("未登记的效果应报错：%v", err)
	}
}

func TestCompensateMustBeReverseOrder(t *testing.T) {
	s := NewStock(map[string]int{"book": 100})
	_ = s.Apply("c1", "book", -20) // 100 -> 80
	_ = s.Apply("c2", "book", -30) // 80  -> 50
	if _, err := s.Compensate("c1"); err != ErrOrder {
		t.Fatalf("后落库的效果还在时应拒绝先回退 c1：%v", err)
	}
	if _, err := s.Compensate("c2"); err != nil {
		t.Fatal(err)
	}
	if s.Value("book") != 80 {
		t.Fatalf("回退 c2 后应为 80，实为 %d", s.Value("book"))
	}
	if _, err := s.Compensate("c1"); err != nil {
		t.Fatal(err)
	}
	if s.Value("book") != 100 {
		t.Fatalf("全部回退后应为 100，实为 %d", s.Value("book"))
	}
}

func TestApplyRejectsDuplicateAndNegative(t *testing.T) {
	s := NewStock(map[string]int{"book": 5})
	_ = s.Apply("c1", "book", -5)
	if err := s.Apply("c1", "book", -1); err != ErrDuplicate {
		t.Fatalf("同一效果重复应用应拒绝：%v", err)
	}
	if err := s.Apply("c2", "book", -1); err != ErrNegative {
		t.Fatalf("库存变负应拒绝：%v", err)
	}
}
