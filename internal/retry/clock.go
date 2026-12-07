package retry

import "time"

// Clock 是可注入的时间源。生产用 RealClock（真实墙钟），
// 实验与测试用 FakeClock（虚拟时间，推进完全由脚本决定），
// 这样退避与预算的交互可以毫秒级、确定性地复现。
type Clock interface {
	// Now 返回当前时间（毫秒）。
	Now() int64
	// Sleep 推进 ms 毫秒。
	Sleep(ms int64)
}

// RealClock 用真实墙钟实现 Clock。
type RealClock struct{}

// Now 返回 Unix 毫秒。
func (RealClock) Now() int64 { return time.Now().UnixMilli() }

// Sleep 真实睡眠。
func (RealClock) Sleep(ms int64) {
	if ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
}

// FakeClock 是确定性虚拟时钟：时间只随 Advance/Sleep 前进。
type FakeClock struct{ now int64 }

// NewFakeClock 从 0 时刻建虚拟时钟。
func NewFakeClock() *FakeClock { return &FakeClock{} }

// NewFakeClockAt 从指定时刻建虚拟时钟。
func NewFakeClockAt(at int64) *FakeClock { return &FakeClock{now: at} }

// Now 返回虚拟当前时刻。
func (c *FakeClock) Now() int64 { return c.now }

// Advance 直接推进虚拟时间。
func (c *FakeClock) Advance(ms int64) {
	if ms > 0 {
		c.now += ms
	}
}

// Sleep 推进虚拟时间（退避等待在仿真里就是时间前移）。
func (c *FakeClock) Sleep(ms int64) { c.Advance(ms) }
