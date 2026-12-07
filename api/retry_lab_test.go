package api

import "testing"

// 对外入口层必须能拿到事故口径的全部关键结论。
func TestRetryLabAPISurface(t *testing.T) {
	o := DefaultRetryLabOptions()
	if o.BaseMS != 2000 || o.RetryTimes != 3 || o.BudgetMS != 16000 || o.Seed != 85 || o.N != 1000 {
		t.Fatalf("默认实验参数不对：%+v", o)
	}
	if got := Delays(Options{RetryTimes: o.RetryTimes, BaseMS: o.BaseMS, CapMS: o.CapMS}); len(got) != 3 || got[2] != 8000 {
		t.Fatalf("api.Delays 应给出第三次 8000：%v", got)
	}
	if AdaptiveCap(o.IdleCapMS, o.BusyCapMS, 0) != 8000 || AdaptiveCap(o.IdleCapMS, o.BusyCapMS, 1) != 2000 {
		t.Fatal("自适应 cap 端点错误")
	}
	if got := CapForQueue(o.IdleCapMS, o.BusyCapMS, 90, 100); got != 2600 { // 8000-6000*0.9
		t.Fatalf("队列 cap 应为 2600，实为 %d", got)
	}
	if WallBudgetCapUpper(o.RetryTimes, o.BaseMS, o.Factor, 1000, o.BudgetMS) != 6000 {
		t.Fatal("解析 cap 上界应为 6000")
	}

	wl := DefaultRetryWorkload()
	ps := wl.Profiles()
	wall := Simulate(SimConfig{Profiles: ps, RetryTimes: o.RetryTimes, BaseMS: o.BaseMS,
		Factor: o.Factor, CapMS: o.CapMS, BudgetMS: o.BudgetMS, Mode: ModeWall})
	exec := Simulate(SimConfig{Profiles: ps, RetryTimes: o.RetryTimes, BaseMS: o.BaseMS,
		Factor: o.Factor, CapMS: o.CapMS, BudgetMS: o.BudgetMS, Mode: ModeExecOnly})
	if wall.WastedFailTasks != 240 {
		t.Fatalf("api 层墙钟口径白等后失败应为 240，实为 %d", wall.WastedFailTasks)
	}
	if exec.WastedFailTasks != 0 || exec.SuccessTasks != 990 {
		t.Fatalf("api 层执行口径应零白等/990 成功：%+v", exec)
	}
}
