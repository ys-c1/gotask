package orch

import (
	"testing"

	"gotask/internal/comp"
)

// 把恢复计划落到真实库存上：ship 每跑一次扣 1 件，补偿恢复原始值。
// 证明两件事：补偿只覆盖不可重入步；重复补偿不会把库存减成负数。
func TestRecoverOnStock(t *testing.T) {
	g, done, failed := fixture()
	stock := comp.NewStock(map[string]int{"book": 100})

	plan, err := Recover(g, done, failed, CompensateThenRetry, true)
	if err != nil {
		t.Fatal(err)
	}
	// 首轮：只有 ship 是不可重入的，扣一件。
	if err := stock.Apply("ship#1", "book", -1); err != nil {
		t.Fatal(err)
	}
	if stock.Value("book") != 99 {
		t.Fatalf("首轮后应为 99，实为 %d", stock.Value("book"))
	}
	// 按计划补偿，再重复补偿多遍，库存必须稳定在 100。
	for round := 1; round <= 3; round++ {
		for _, n := range plan.Compensated {
			if _, err := stock.Compensate(n + "#1"); err != nil {
				t.Fatalf("第 %d 轮补偿 %s：%v", round, n, err)
			}
		}
		if v := stock.Value("book"); v != 100 {
			t.Fatalf("第 %d 轮补偿后应回到 100，实为 %d", round, v)
		}
	}
	// 重跑 ship 再扣一次，库存仍不得为负。
	if err := stock.Apply("ship#2", "book", -1); err != nil {
		t.Fatal(err)
	}
	if v := stock.Value("book"); v != 99 {
		t.Fatalf("重跑后应为 99，实为 %d", v)
	}
}
