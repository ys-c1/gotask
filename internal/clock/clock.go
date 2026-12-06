// Package clock 提供调度系统的统一时间源。
//
// 三条铁律：
//  1. 间隔一律用单调时钟计算，墙上时钟只用于展示；
//  2. 时钟源在启动时同步一次，之后只靠单调时钟推进；
//  3. 时间源切换记录一次跳变，供后续对齐。
//
// 所有判定点（见 Points）必须取同一个 Source 的 Now，
// 禁止各节点读本地墙上时钟做判定。
package clock

import "time"

// Jump 是一次时间源切换的记录。
type Jump struct {
	Seq  int    // 第几次切换，从 1 起
	At   int64  // 切换瞬间旧源的统一时间（秒）
	From string // 旧时间源名
	To   string // 新时间源名
	Skew int64  // 新源基准减旧源当前值（秒），供后续对齐
}

// Source 是统一时间源。同步一次后，Now 只随单调时钟推进，
// 墙上时钟的跳变（NTP 校时、人工改时）不影响判定。
type Source struct {
	name   string
	base   int64                // 同步时确立的统一时间（秒）
	monoAt time.Duration        // 同步点的单调读数
	mono   func() time.Duration // 单调时钟，切换源时不变
	wall   func() time.Time     // 墙上时钟，仅展示
	jumps  []Jump
}

// Sync 在启动时同步一次：以 ref 为统一时间起点。
// ref 通常来自可信时间服务；之后不再取墙上时钟做判定。
func Sync(name string, ref int64) *Source {
	start := time.Now()
	return &Source{
		name: name,
		base: ref,
		mono: func() time.Duration { return time.Since(start) },
		wall: time.Now,
	}
}

// Now 返回统一时间（秒）。只由单调时钟推进。
func (s *Source) Now() int64 {
	return s.base + int64((s.mono()-s.monoAt)/time.Second)
}

// Since 返回自 t（统一时间）以来的间隔（秒），单调。
func (s *Source) Since(t int64) int64 { return s.Now() - t }

// Wall 返回展示用墙上时钟。禁止用于判定。
func (s *Source) Wall() time.Time { return s.wall() }

// Name 返回时间源名。
func (s *Source) Name() string { return s.name }

// Switch 切换到新时间源：记录一次跳变，返回新源。
// 新源沿用同一单调时钟，只重定基准，并继承全部历史跳变。
func (s *Source) Switch(name string, ref int64) (*Source, Jump) {
	now := s.Now()
	j := Jump{Seq: len(s.jumps) + 1, At: now, From: s.name, To: name, Skew: ref - now}
	ns := &Source{
		name:   name,
		base:   ref,
		monoAt: s.mono(),
		mono:   s.mono,
		wall:   s.wall,
		jumps:  append(append([]Jump{}, s.jumps...), j),
	}
	return ns, j
}

// Jumps 返回全部跳变记录。
func (s *Source) Jumps() []Jump { return append([]Jump{}, s.jumps...) }
