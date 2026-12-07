package quota

import "fmt"

// Clock 是业务时钟：Day 取 1..7 表示周一到周日，Minute 是当天的分钟数 0..1439。
// 用整数而不是 time.Time，是为了让窗口判定与阻塞时长仿真都可确定性复现。
type Clock struct {
	Day    int
	Minute int
}

// Valid 报告时钟取值是否合法。
func (c Clock) Valid() bool {
	return c.Day >= 1 && c.Day <= 7 && c.Minute >= 0 && c.Minute < 1440
}

// AddMinute 返回前进 n 分钟后的时钟（自动跨天、跨周）。
func (c Clock) AddMinute(n int) Clock {
	m := c.Minute + n
	d := c.Day
	for m >= 1440 {
		m -= 1440
		d = d%7 + 1 // 周一(1)..周日(7) 循环
	}
	for m < 0 {
		m += 1440
		d--
		if d < 1 {
			d = 7
		}
	}
	return Clock{Day: d, Minute: m}
}

var dayNames = []string{"", "周一", "周二", "周三", "周四", "周五", "周六", "周日"}

// String 渲染成“周二 02:30”。
func (c Clock) String() string {
	if !c.Valid() {
		return fmt.Sprintf("Day=%d Minute=%d", c.Day, c.Minute)
	}
	return fmt.Sprintf("%s %02d:%02d", dayNames[c.Day], c.Minute/60, c.Minute%60)
}

// Span 是一天内的半开区间 [Start, End)，单位分钟，不跨天。
type Span struct {
	Name  string
	Start int
	End   int
}

// Valid 报告区间是否合法。
func (s Span) Valid() bool {
	return s.Start >= 0 && s.End <= 1440 && s.Start < s.End
}

// Contains 判断分钟 m 是否落在区间内。
func (s Span) Contains(m int) bool { return m >= s.Start && m < s.End }

// TimeWindow 是一个可选的缩容业务时段；Days 为空表示每天生效。
type TimeWindow struct {
	Name  string
	Days  map[int]bool
	Spans []Span
}

// Applies 判断时钟是否落在该时段内。
func (w TimeWindow) Applies(c Clock) bool {
	if !c.Valid() {
		return false
	}
	if len(w.Days) > 0 && !w.Days[c.Day] {
		return false
	}
	for _, s := range w.Spans {
		if s.Contains(c.Minute) {
			return true
		}
	}
	return false
}

// BusinessCalendar 描述可选择的缩容业务窗口与必须回避的高峰时段。
type BusinessCalendar struct {
	Windows []TimeWindow // 允许缩容的候选业务时段
	Peaks   []TimeWindow // 高峰禁入时段
}

// DefaultBusinessCalendar 是业务组的默认时段表：
// 工作日夜间低峰、午间平缓窗、周末维护窗；工作日早/晚高峰一律禁动。
func DefaultBusinessCalendar() *BusinessCalendar {
	weekdays := map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true}
	return &BusinessCalendar{
		Windows: []TimeWindow{
			{
				Name:  "工作日夜间低峰窗 02:00-05:00",
				Days:  weekdays,
				Spans: []Span{{Name: "night", Start: 2 * 60, End: 5 * 60}},
			},
			{
				Name:  "工作日午间平缓窗 12:00-13:00",
				Days:  weekdays,
				Spans: []Span{{Name: "noon", Start: 12 * 60, End: 13 * 60}},
			},
			{
				Name:  "周末维护窗 10:00-18:00",
				Days:  map[int]bool{6: true, 7: true},
				Spans: []Span{{Name: "weekend", Start: 10 * 60, End: 18 * 60}},
			},
		},
		Peaks: []TimeWindow{
			{
				Name:  "工作日早高峰 09:00-12:00",
				Days:  weekdays,
				Spans: []Span{{Name: "morning-peak", Start: 9 * 60, End: 12 * 60}},
			},
			{
				Name:  "工作日晚高峰 14:00-18:00",
				Days:  weekdays,
				Spans: []Span{{Name: "evening-peak", Start: 14 * 60, End: 18 * 60}},
			},
		},
	}
}

// InWindow 返回时钟命中的第一个候选业务时段。
func (c *BusinessCalendar) InWindow(at Clock) (TimeWindow, bool) {
	if c == nil {
		return TimeWindow{}, false
	}
	for _, w := range c.Windows {
		if w.Applies(at) {
			return w, true
		}
	}
	return TimeWindow{}, false
}

// IsPeak 判断时钟是否落在高峰禁入段。
func (c *BusinessCalendar) IsPeak(at Clock) bool {
	if c == nil {
		return false
	}
	for _, p := range c.Peaks {
		if p.Applies(at) {
			return true
		}
	}
	return false
}

// Allows 判断该时刻是否允许执行缩容：落在某个业务窗口内且不在高峰。
func (c *BusinessCalendar) Allows(at Clock) bool {
	if c == nil || !at.Valid() {
		return false
	}
	if _, ok := c.InWindow(at); !ok {
		return false
	}
	return !c.IsPeak(at)
}

// DenyReason 给出不允许的人类可读原因；允许时返回空串。
func (c *BusinessCalendar) DenyReason(at Clock) string {
	if c == nil {
		return "未配置业务时段表"
	}
	if !at.Valid() {
		return "业务时钟非法"
	}
	if c.IsPeak(at) {
		for _, p := range c.Peaks {
			if p.Applies(at) {
				return "处于高峰时段：" + p.Name
			}
		}
	}
	if _, ok := c.InWindow(at); !ok {
		return "不在任何可选缩容业务时段内"
	}
	return ""
}

// NextAllowed 返回严格晚于 at 的下一个允许时刻（分钟粒度，最多向前搜 14 天）。
func (c *BusinessCalendar) NextAllowed(at Clock) (Clock, bool) {
	if c == nil || !at.Valid() {
		return Clock{}, false
	}
	cur := at
	for i := 0; i < 14*1440; i++ {
		cur = cur.AddMinute(1)
		if c.Allows(cur) {
			return cur, true
		}
	}
	return Clock{}, false
}
