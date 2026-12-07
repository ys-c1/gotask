// Package clock 区分单调时钟与墙上时钟。
//
// 单调时钟只用于计算间隔、超时与轮次推进：它不受校时、时区或
// 夏令时跳变影响，间隔永远是真实流逝的时长。
// 墙上时钟只用于展示、对账与生成人类可读的日志时间戳。
package clock

import "time"

// Clock 是调度器唯一的时间来源。生产实现用 System，测试注入 Fake。
type Clock interface {
	// MonotonicNS 返回单调递增的纳秒数（真实流逝时长），用于算间隔。
	MonotonicNS() int64
	// Wall 返回当前墙上时间，仅用于展示与对账。
	Wall() time.Time
}

// System 是基于真实时钟的实现。
// 单调侧用进程启动以来的真实流逝时长（time.Since 走单调源），
// 显式避免用墙上时间做差；墙上侧保留完整时区信息供展示。
type System struct {
	start time.Time
}

// NewSystem 记录启动时刻。
func NewSystem() *System { return &System{start: time.Now()} }

// MonotonicNS 返回自启动以来的真实流逝纳秒数。
func (s *System) MonotonicNS() int64 { return time.Since(s.start).Nanoseconds() }

// Wall 返回当前墙上时间。
func (s *System) Wall() time.Time { return time.Now() }

// Fake 是可手动推进的时钟，供测试与回放使用。
type Fake struct {
	mono int64
	wall time.Time
}

// NewFake 以给定墙上时间起步，单调值从 0 开始。
func NewFake(wall time.Time) *Fake { return &Fake{wall: wall} }

// Advance 让两个时钟同时真实地前进 d。
func (f *Fake) Advance(d time.Duration) {
	f.mono += d.Nanoseconds()
	f.wall = f.wall.Add(d)
}

// JumpWall 只拨墙上时钟（模拟校时或时区切换），单调时钟不动。
func (f *Fake) JumpWall(d time.Duration) { f.wall = f.wall.Add(d) }

// MonotonicNS 见 Clock。
func (f *Fake) MonotonicNS() int64 { return f.mono }

// Wall 见 Clock。
func (f *Fake) Wall() time.Time { return f.wall }
