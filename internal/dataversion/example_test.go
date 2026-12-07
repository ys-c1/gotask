package dataversion

import "fmt"

// ExampleBidirectional 摊开单向与双向两版在同一组回滚事件上的表现。
func ExampleBidirectional() {
	w, _ := NewRollbackWindow(Version{2, 6}, 2) // 至少保留一个可回滚版本：窗口 [2.4, 2.6]
	reg, _ := NewRegistry(w, []Field{
		{Name: "id", Bytes: 8, Introduced: Version{2, 0}},
		{Name: "payload", Bytes: 64, Introduced: Version{2, 0}, DeprecatedAt: Version{2, 4}, TightenAt: Version{2, 5}, RemoveAt: Version{2, 8}},
		{Name: "trace", Bytes: 16, Introduced: Version{2, 2}},
	})

	// 回滚到 2.4 必须保留的字段。
	retained, _ := reg.RetainedFor(Version{2, 4})
	fmt.Println("retained:", retained[0].Name, retained[1].Name, retained[2].Name)

	size, _ := reg.SizeAt(Version{2, 6})
	fmt.Println("size@2.6:", size.Total, "tightened:", size.ByState[Tightened])

	r := Simulate(w, reg, build25Cases())
	fmt.Printf("one-way blocked: %d/%d = %.0f%%\n", r.OneWayBlocked, r.Total, r.OneWayBlockRate*100)
	fmt.Printf("two-way blocked: %d/%d = %.0f%%\n", r.TwoWayBlocked, r.Total, r.TwoWayBlockRate*100)

	// Output:
	// retained: id payload trace
	// size@2.6: 88 tightened: 64
	// one-way blocked: 7/25 = 28%
	// two-way blocked: 0/25 = 0%
}
