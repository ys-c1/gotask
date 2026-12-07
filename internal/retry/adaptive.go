package retry

// QueueLoad 由队列深度与容量算繁忙度，归一到 [0,1]。
// depth/capacity：0 表示队列空（闲），1 表示队列满（忙）。
// capacity<=0 时无法定义容量，按满负荷处理（返回 1），保守缩短退避上限。
func QueueLoad(depth, capacity int) float64 {
	if capacity <= 0 {
		return 1
	}
	l := float64(depth) / float64(capacity)
	return Clamp01(l)
}

// Clamp01 把任意浮点收敛到 [0,1]。
func Clamp01(x float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return 1
	}
	return x
}

// AdaptiveCap 按队列繁忙度调整退避上限：忙时缩短、闲时放宽。
//
// 采用两端线性搭配：
//
//	cap(load) = IdleCapMS - (IdleCapMS-BusyCapMS) * load
//
// load=0（队列空闲）取 IdleCapMS（放宽，允许更长退避等下游恢复）；
// load=1（队列繁忙）取 BusyCapMS（缩短，让重试更快回流、避免堆积）。
// 结果单调不增，端点严格等于两个配置值；load 会被截断到 [0,1]。
//
// 约定 IdleCapMS >= BusyCapMS > 0；若传入反向或非正，会先归一化：
// 非正端回退到另一端，两端相等时直接返回该值。
func AdaptiveCap(idleCapMS, busyCapMS int, load float64) int {
	idle, busy := normalizeCapEnds(idleCapMS, busyCapMS)
	l := Clamp01(load)
	if idle == busy {
		return idle
	}
	capMS := float64(idle) - float64(idle-busy)*l
	// 四舍五入到毫秒，并夹回区间，保证端点精确。
	v := int(capMS + 0.5)
	if v > idle {
		v = idle
	}
	if v < busy {
		v = busy
	}
	return v
}

// CapForQueue 是 AdaptiveCap 的队列便捷版：直接给深度与容量。
func CapForQueue(idleCapMS, busyCapMS, depth, capacity int) int {
	return AdaptiveCap(idleCapMS, busyCapMS, QueueLoad(depth, capacity))
}

// CapProvider 是按“第 attempt 次退避（attempt 从 0 起）”返回本次上限的函数。
// 自适应策略每次退避前重新读取繁忙度，因此队列在重试期间变化也能跟上。
type CapProvider func(attempt int) int

// QueueCapProvider 构造一个随队列繁忙度变化的 CapProvider。
// loadFn 返回当前繁忙度；为 nil 时视为恒定 0（最闲，取放宽端）。
func QueueCapProvider(idleCapMS, busyCapMS int, loadFn func() float64) CapProvider {
	idle, busy := normalizeCapEnds(idleCapMS, busyCapMS)
	return func(attempt int) int {
		var load float64
		if loadFn != nil {
			load = loadFn()
		}
		return AdaptiveCap(idle, busy, load)
	}
}

// QueueDepthCapProvider 用 depthFn/capacityFn 实时读队列深度与容量。
func QueueDepthCapProvider(idleCapMS, busyCapMS int, depthFn func() int, capacityFn func() int) CapProvider {
	return QueueCapProvider(idleCapMS, busyCapMS, func() float64 {
		depth, capacity := 0, 0
		if depthFn != nil {
			depth = depthFn()
		}
		if capacityFn != nil {
			capacity = capacityFn()
		}
		return QueueLoad(depth, capacity)
	})
}

func normalizeCapEnds(idle, busy int) (int, int) {
	if idle <= 0 && busy <= 0 {
		return 0, 0
	}
	if idle <= 0 {
		idle = busy
	}
	if busy <= 0 {
		busy = idle
	}
	if busy > idle {
		idle, busy = busy, idle // 调用方把两端写反时归一化为“大=闲端、小=忙端”
	}
	return idle, busy
}
