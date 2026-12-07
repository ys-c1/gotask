package dataversion

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestCheck(t *testing.T) {
	s, _ := NewSupport(Version{2, 4}, Version{2, 6})
	known := []Version{{2, 3}, {2, 4}, {2, 5}, {2, 6}}

	// 窗口内放行。
	if d, err := Check(s, Version{2, 5}, known); d != Admit || err != nil {
		t.Fatalf("窗口内应放行：%s %v", d, err)
	}
	// 已登记但超窗口，拒绝执行。
	d, err := Check(s, Version{2, 3}, known)
	if d != Reject || !errors.Is(err, model.ErrOutsideWindow) {
		t.Fatalf("超窗口应拒绝：%s %v", d, err)
	}
	// 查不到版本，等下一轮。
	d, err = Check(s, Version{2, 7}, known)
	if d != WaitNext || !errors.Is(err, model.ErrVersionUnknown) {
		t.Fatalf("未知版本应等待：%s %v", d, err)
	}
}

func TestQueuePoll(t *testing.T) {
	s, _ := NewSupport(Version{2, 4}, Version{2, 6})
	// 2.2 已登记但在读取区间外（拒绝），2.7 未登记（等待）。
	q, err := NewQueue(s, []Version{{2, 5}, {2, 2}}, 2)
	if err != nil {
		t.Fatal(err)
	}
	_ = q.Enqueue(Job{ID: "j-wait", Data: Version{2, 7}})   // 未知版本
	_ = q.Enqueue(Job{ID: "j-ok", Data: Version{2, 5}})     // 可执行
	_ = q.Enqueue(Job{ID: "j-reject", Data: Version{2, 2}}) // 超窗口

	// 第一轮：j-wait 查不到，回队尾等下一轮。
	j, d, err := q.Poll()
	if d != WaitNext || j.ID != "j-wait" || !errors.Is(err, model.ErrVersionUnknown) {
		t.Fatalf("首轮应等待：%s %v", d, err)
	}
	// j-ok 放行出队。
	if j, d, _ := q.Poll(); d != Admit || j.ID != "j-ok" {
		t.Fatalf("应放行 j-ok：%s %v", d, j.ID)
	}
	// j-reject 超窗口，拒绝出队。
	if j, d, err := q.Poll(); d != Reject || j.ID != "j-reject" || !errors.Is(err, model.ErrOutsideWindow) {
		t.Fatalf("应拒绝 j-reject：%s %v", d, err)
	}
	// 第二轮 j-wait 仍查不到，达到 maxWait，进死信（留在队列等待回收，不再参与 Poll）。
	if _, d, _ := q.Poll(); d != WaitNext {
		t.Fatalf("等待任务应继续等待判定，得到 %s", d)
	}
	if q.Len() != 1 || len(q.Dead()) != 1 || q.Dead()[0] != "j-wait" {
		t.Fatalf("等满轮数应进死信：len=%d dead=%v", q.Len(), q.Dead())
	}
	// 队列只剩死信，Poll 返回 ErrEmpty，不会空转。
	if _, _, err := q.Poll(); !errors.Is(err, model.ErrEmpty) {
		t.Fatalf("只剩死信时应返回 ErrEmpty，得到 %v", err)
	}
}

func TestQueueLearnThenAdmit(t *testing.T) {
	s, _ := NewSupport(Version{2, 4}, Version{2, 6})
	q, _ := NewQueue(s, nil, 3)
	_ = q.Enqueue(Job{ID: "j1", Data: Version{2, 6}})

	if _, d, _ := q.Poll(); d != WaitNext {
		t.Fatal("版本未登记应等待")
	}
	q.Learn(Version{2, 6}) // 版本登记到达，下一轮可查
	if j, d, _ := q.Poll(); d != Admit || j.ID != "j1" {
		t.Fatalf("登记后应放行：%s %v", d, j.ID)
	}
}
