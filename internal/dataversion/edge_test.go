package dataversion

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestRollbackableRejectsWrongDirection(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	// 目标比当前还高，不是回滚。
	if Rollbackable(Version{2, 5}, w, Version{2, 6}) {
		t.Fatal("目标版本高于当前不应算可回滚")
	}
	// 跨主版本。
	if Rollbackable(Version{2, 6}, w, Version{3, 5}) {
		t.Fatal("跨主版本不可回滚")
	}
}

func TestRegistryValidationBranches(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	bad := [][]Field{
		{{Name: "", Introduced: Version{2, 0}}},                                                         // 无名
		{{Name: "n", Bytes: -1, Introduced: Version{2, 0}}},                                             // 负体积
		{{Name: "n", Introduced: Version{3, 0}}},                                                        // 主版本与窗口不符
		{{Name: "n", Introduced: Version{2, 0}}, {Name: "n", Introduced: Version{2, 1}}},                // 重名
		{{Name: "n", Introduced: Version{2, 0}, DeprecatedAt: Version{2, 0}}},                           // 废弃不晚于引入
		{{Name: "n", Introduced: Version{2, 0}, DeprecatedAt: Version{2, 3}, TightenAt: Version{2, 3}}}, // 收紧不晚于废弃
	}
	for i, fs := range bad {
		if _, err := NewRegistry(w, fs); !errors.Is(err, model.ErrBadOption) {
			t.Fatalf("第 %d 组非法台账应报错，得到 %v", i, err)
		}
	}
}

func TestStateAtBadVersion(t *testing.T) {
	f := Field{Name: "n", Introduced: Version{2, 0}}
	if _, err := f.StateAt(Version{3, 0}); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("跨主版本查询应报错")
	}
	if _, err := f.StateAt(Version{1, 9}); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("早于引入版本查询应报错")
	}
}

func TestSizeAtRejectsWrongMajor(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	reg, _ := NewRegistry(w, []Field{{Name: "n", Bytes: 1, Introduced: Version{2, 0}}})
	if _, err := reg.SizeAt(Version{3, 0}); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("跨主版本核算体积应报错")
	}
}

func TestNewQueueAndEnqueueValidation(t *testing.T) {
	s, _ := NewSupport(Version{2, 4}, Version{2, 6})
	if _, err := NewQueue(s, nil, 0); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("maxWait 为 0 应报错")
	}
	q, err := NewQueue(s, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(Job{}); !errors.Is(err, model.ErrBadOption) {
		t.Fatal("空 ID 入队应报错")
	}
	if _, _, err := q.Poll(); !errors.Is(err, model.ErrEmpty) {
		t.Fatalf("空队列 Poll 应返回 ErrEmpty，得到 %v", err)
	}
}

func TestRegistryAccessors(t *testing.T) {
	w, _ := NewRollbackWindow(Version{2, 6}, 2)
	reg, _ := NewRegistry(w, []Field{{Name: "n", Bytes: 1, Introduced: Version{2, 0}}})
	if reg.Window() != w {
		t.Fatal("Window 访问器不对")
	}
	if f, ok := reg.Field("n"); !ok || f.Name != "n" {
		t.Fatal("Field 访问器不对")
	}
	if _, ok := reg.Field("missing"); ok {
		t.Fatal("不存在的字段应返回 false")
	}
	if got := reg.DueForRemoval(Version{2, 1}); len(got) != 0 {
		t.Fatal("无删除点字段不应出现在可删列表")
	}
}
