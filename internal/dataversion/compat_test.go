package dataversion

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestRollbackWindow(t *testing.T) {
	w, err := NewRollbackWindow(Version{2, 6}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if w.Min != 4 {
		t.Fatalf("窗口下界应为 2.4，得到 %d", w.Min)
	}
	if !w.Contains(Version{2, 4}) || w.Contains(Version{2, 3}) || w.Contains(Version{3, 5}) {
		t.Fatal("窗口包含关系不对")
	}
	if _, err := NewRollbackWindow(Version{2, 6}, 0); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("窗口宽度为 0 必须报错，否则没有可回滚版本")
	}
}

func TestBidirectional(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2) // 窗口 [2.4, 2.6]
	// 旧任务 2.4 读新数据 2.6：单向失败，双向在窗口内应放行。
	if Compatible(Version{2, 4}, Version{2, 6}) {
		t.Fatal("单向下旧版不能读新版")
	}
	if !Bidirectional(Version{2, 4}, w, Version{2, 6}) {
		t.Fatal("双向下窗口内旧任务应能读新数据")
	}
	// 超出窗口下界仍拒绝。
	if Bidirectional(Version{2, 4}, w, Version{2, 3}) {
		t.Fatal("窗口外的数据必须拒绝")
	}
	// 跨主版本两个方向都拒绝。
	if Bidirectional(Version{2, 6}, w, Version{3, 0}) {
		t.Fatal("跨主版本不兼容")
	}
	if !Rollbackable(Version{2, 6}, w, Version{2, 4}) || Rollbackable(Version{2, 6}, w, Version{2, 3}) {
		t.Fatal("回滚判定不对")
	}
}

func TestSupport(t *testing.T) {
	s, err := NewSupport(Version{2, 4}, Version{2, 6})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Contains(Version{2, 5}) || s.Contains(Version{2, 3}) || s.Contains(Version{3, 5}) {
		t.Fatal("读取区间判定不对")
	}
	if _, err := NewSupport(Version{3, 0}, Version{2, 9}); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("颠倒或跨段区间应报错")
	}
}

func TestFieldLifecycle(t *testing.T) {
	f := Field{
		Name:         "legacy_tag",
		Bytes:        12,
		Introduced:   Version{2, 0},
		DeprecatedAt: Version{2, 4},
		TightenAt:    Version{2, 5},
		RemoveAt:     Version{2, 7},
	}
	cases := []struct {
		at   Version
		want string
	}{
		{Version{2, 3}, Active},
		{Version{2, 4}, Deprecated},
		{Version{2, 5}, Tightened},
		{Version{2, 7}, Removed},
	}
	for _, c := range cases {
		got, err := f.StateAt(c.at)
		if err != nil || got != c.want {
			t.Fatalf("%v 状态应为 %s，得到 %s err=%v", c.at, c.want, got, err)
		}
	}
}

func TestRegistryRejectsSkippedStages(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	good := []Field{
		{Name: "a", Bytes: 1, Introduced: Version{2, 0}},
		{Name: "b", Bytes: 2, Introduced: Version{2, 1}, DeprecatedAt: Version{2, 3}, TightenAt: Version{2, 4}, RemoveAt: Version{2, 6}},
	}
	if _, err := NewRegistry(w, good); err != nil {
		t.Fatalf("合法台账被拒：%v", err)
	}
	// 未标注废弃版本就收紧。
	bad1 := []Field{{Name: "x", Introduced: Version{2, 0}, TightenAt: Version{2, 4}}}
	if _, err := NewRegistry(w, bad1); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("未标注废弃就收紧应报错")
	}
	// 一步到位删除：没有收紧阶段。
	bad2 := []Field{{Name: "x", Introduced: Version{2, 0}, DeprecatedAt: Version{2, 3}, RemoveAt: Version{2, 5}}}
	if _, err := NewRegistry(w, bad2); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("跳过收紧直接删除应报错")
	}
	// 收紧与删除同版本，老任务一轮迁移时间都没有。
	bad3 := []Field{{Name: "x", Introduced: Version{2, 0}, DeprecatedAt: Version{2, 3}, TightenAt: Version{2, 4}, RemoveAt: Version{2, 4}}}
	if _, err := NewRegistry(w, bad3); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("收紧与删除同版本应报错")
	}
}

// 双向兼容要保留的字段清单与体积核算。
func TestRetainedAndSize(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2) // 回滚目标 2.4
	fields := []Field{
		{Name: "id", Bytes: 8, Introduced: Version{2, 0}},
		{Name: "payload", Bytes: 64, Introduced: Version{2, 0}, DeprecatedAt: Version{2, 4}, TightenAt: Version{2, 5}, RemoveAt: Version{2, 7}},
		{Name: "trace", Bytes: 16, Introduced: Version{2, 2}},
		{Name: "future", Bytes: 10, Introduced: Version{2, 5}}, // 2.4 时尚不存在
	}
	reg, err := NewRegistry(w, fields)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := reg.RetainedFor(Version{2, 4})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range retained {
		names = append(names, f.Name)
	}
	want := map[string]bool{"id": true, "payload": true, "trace": true}
	if len(names) != len(want) {
		t.Fatalf("保留字段应为 id/payload/trace，得到 %v", names)
	}
	for _, n := range names {
		if !want[n] {
			t.Fatalf("字段 %s 不应保留", n)
		}
	}
	// 2.6 时 payload 已收紧但未删除（64），future 已引入（10），体积仍计入；2.7 起 payload 才消失。
	size6, _ := reg.SizeAt(Version{2, 6})
	if size6.Total != 98 || size6.ByState[Tightened] != 64 || size6.ByState[Active] != 34 {
		t.Fatalf("2.6 体积不对：%+v", size6)
	}
	size7, _ := reg.SizeAt(Version{2, 7})
	if size7.Total != 34 || size7.ByState[Active] != 34 {
		t.Fatalf("2.7 删除后体积不对：%+v", size7)
	}
	// 超出窗口的回滚目标直接拒绝。
	if _, err := reg.RetainedFor(Version{2, 3}); !errors.Is(err, model.ErrOutsideWindow) {
		t.Fatal("窗口外目标应返回 ErrOutsideWindow")
	}
}

func TestPurgedTooEarly(t *testing.T) {
	f := Field{Name: "payload", Introduced: Version{2, 0}, DeprecatedAt: Version{2, 4}, TightenAt: Version{2, 5}, RemoveAt: Version{2, 7}}
	// 回滚发生在 2.7（字段已删），目标 2.5 仍要用它：提前删除。
	if !PurgedTooEarly(f, Version{2, 7}, Version{2, 5}) {
		t.Fatal("字段已删而目标版本仍依赖，应判提前删除")
	}
	// 回滚发生在 2.6，字段还没删，不算提前。
	if PurgedTooEarly(f, Version{2, 6}, Version{2, 5}) {
		t.Fatal("删除点未到，不算提前删除")
	}
	// 目标版本本身已到删除点之后，也不算。
	if PurgedTooEarly(f, Version{2, 8}, Version{2, 7}) {
		t.Fatal("目标版本不再依赖该字段")
	}
	if got := regWith(t, f).DueForRemoval(Version{2, 7}); len(got) != 1 || got[0] != "payload" {
		t.Fatalf("到点可删字段不对：%v", got)
	}
}

func regWith(t *testing.T, f Field) *Registry {
	t.Helper()
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	reg, err := NewRegistry(w, []Field{f})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// 复现“回滚受阻占比两成八”：25 个回滚事件，单向 7 个受阻（28%），双向全部成功。
func TestSimulateRollbackBlockRate(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	reg, err := NewRegistry(w, []Field{
		{Name: "id", Bytes: 8, Introduced: Version{2, 0}},
		{Name: "payload", Bytes: 64, Introduced: Version{2, 0}, DeprecatedAt: Version{2, 4}, TightenAt: Version{2, 5}, RemoveAt: Version{2, 8}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := build25Cases()
	r := Simulate(w, reg, cases)
	if r.Total != 25 || r.OneWayBlocked != 7 {
		t.Fatalf("单向受阻数不对：%+v", r)
	}
	if r.OneWayBlockRate != 0.28 {
		t.Fatalf("单向受阻占比应为 0.28，得到 %v", r.OneWayBlockRate)
	}
	if r.TwoWayBlocked != 0 || r.TwoWayBlockRate != 0 {
		t.Fatalf("双向应全部可回滚，得到 %+v", r)
	}
}

// 字段提前物理删除时，双向也会受阻，证明保留字段清单是回滚成功率的前提。
func TestSimulateTwoWayBlockedByEarlyPurge(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	// payload 在 2.6 已物理删除，而窗口允许回滚到 2.4。
	reg, err := NewRegistry(w, []Field{
		{Name: "payload", Bytes: 64, Introduced: Version{2, 0}, DeprecatedAt: Version{2, 3}, TightenAt: Version{2, 4}, RemoveAt: Version{2, 6}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []RollbackCase{{Name: "rb-early-purge", Cur: Version{2, 6}, Target: Version{2, 5}, DataWritten: Version{2, 6}}}
	r := Simulate(w, reg, cases)
	if r.TwoWayBlocked != 1 || len(r.TwoWayFailures) != 1 {
		t.Fatalf("提前删除应使双向回滚受阻：%+v", r)
	}
}

// build25Cases 确定性构造 25 个回滚事件：
// 前 7 个数据写在 2.6、回滚目标更低（单向必受阻，7/25 = 28%）；
// 其余 18 个数据版本与目标一致。全部目标落在窗口 [2.4, 2.6] 内、字段未提前删除，
// 因此双向全部可回滚。
func build25Cases() []RollbackCase {
	targets := []Version{{2, 4}, {2, 5}, {2, 6}}
	var cases []RollbackCase
	for i := 0; i < 25; i++ {
		target := targets[i%3]
		data := target
		if i < 7 {
			// 前 7 个目标只在 2.4/2.5 间交替，数据写在 2.6：单向必受阻，7/25 = 28%。
			target = Version{2, 4 + i%2}
			data = Version{2, 6}
		}
		cases = append(cases, RollbackCase{
			Name:        rollbackName(i),
			Cur:         Version{2, 6},
			Target:      target,
			DataWritten: data,
		})
	}
	return cases
}

func rollbackName(i int) string {
	return "rb-" + string(rune('a'+i%26)) + "-" + itoa(i/26)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
