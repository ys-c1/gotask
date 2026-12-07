// Package report 把夏令时的漏跑与重跑摊开成可读的核对报告。
//
// 口径：同一批“按本地时间排程”的任务，分别按两种存储方式落库——
//   - 按 UTC 存储：把计划时刻直接当成 UTC 落库，不做跳变处理。
//   - 按本地存储：把本地墙钟换算成 UTC 落库，并显式处理跳变
//     （见 internal/schedule）。
//
// 两版对每个 UTC 落库实例各执行一次，跳变日的差异就是漏跑与重跑。
package report

import (
	"fmt"
	"strings"
	"time"

	"gotask/internal/schedule"
)

// Version 是同一计划的一个存储版本。
type Version struct {
	Name string // 展示用，如“按本地存储”
	Spec schedule.Spec
}

// Counts 是一版计划的跳变统计。
type Counts struct {
	Version  string
	Skipped  int // 漏跑：计划了但没有对应实例可执行
	Repeated int // 重跑：同一计划时刻被执行两次
	Planned  int // 应然轮次 = 每天轮数 × 天数
}

// Affected 是漏跑与重跑合计。
func (c Counts) Affected() int { return c.Skipped + c.Repeated }

// Ratio 是漏跑与重跑合计占计划轮次的比例（百分比）。
func (c Counts) Ratio() float64 {
	if c.Planned == 0 {
		return 0
	}
	return float64(c.Affected()) / float64(c.Planned) * 100
}

// Split 把两版计划在同一年摊开，逐版给出漏跑/重跑条数。
func Split(local, utc schedule.Spec, year int) ([]Counts, error) {
	out := make([]Counts, 0, 2)
	for _, v := range []Version{{Name: "按本地存储", Spec: local}, {Name: "按 UTC 存储", Spec: utc}} {
		c, err := Count(v.Spec, year)
		if err != nil {
			return nil, err
		}
		c.Version = v.Name
		out = append(out, c)
	}
	return out, nil
}

// Count 统计一版计划一年的跳变影响。
func Count(s schedule.Spec, year int) (Counts, error) {
	r, err := schedule.AuditYear(s, year)
	if err != nil {
		return Counts{}, err
	}
	return Counts{Skipped: r.Missed, Repeated: r.Repeated, Planned: r.Planned}, nil
}

// Lines 返回多行报告文本，含逐版与两版合计的占比。
func Lines(cs []Counts) []string {
	var b strings.Builder
	var skipped, repeated, planned int
	for _, c := range cs {
		fmt.Fprintf(&b, "%s：漏跑 %d 条，重跑 %d 条，合计 %d 条 / 计划 %d 条，占比 %.1f%%\n",
			c.Version, c.Skipped, c.Repeated, c.Affected(), c.Planned, c.Ratio())
		skipped += c.Skipped
		repeated += c.Repeated
		planned += c.Planned
	}
	all := Counts{Version: "两版合计", Skipped: skipped, Repeated: repeated, Planned: planned}
	fmt.Fprintf(&b, "%s：漏跑 %d 条，重跑 %d 条，合计 %d 条 / 计划 %d 条，占比 %.1f%%",
		all.Version, all.Skipped, all.Repeated, all.Affected(), all.Planned, all.Ratio())
	return strings.Split(b.String(), "\n")
}

// JumpLine 返回一个跳变日的单行说明，日志对账用。
func JumpLine(f schedule.JumpFinding) string {
	dir := "秋季向回拨"
	if f.Ahead {
		dir = "春季向前跳"
	}
	var skipped, repeated []string
	for _, s := range f.Skipped {
		skipped = append(skipped, s.Wall+" ["+s.Kind+"]")
	}
	for _, s := range f.Repeated {
		repeated = append(repeated, s.Wall+" ["+s.Kind+"]")
	}
	if len(skipped) == 0 {
		skipped = []string{"无"}
	}
	if len(repeated) == 0 {
		repeated = []string{"无"}
	}
	return fmt.Sprintf("%s %s（%s）：跳过 %s；重跑 %s",
		f.Date, dir, f.At.Format("15:04Z"),
		strings.Join(skipped, "、"), strings.Join(repeated, "、"))
}

// Year 返回一年的两版核对结果。
func Year(zone string, hour, min, year int) ([]Counts, error) {
	local := schedule.Spec{Zone: zone, Hour: hour, Min: min}
	// UTC 版：计划时刻直接当 UTC 落库，不做跳变处理。
	utc := schedule.Spec{Zone: "UTC", Hour: hour, Min: min}
	return Split(local, utc, year)
}

// Month 返回一个月的两版核对结果。
func Month(zone string, hour, min int, month time.Time) ([]Counts, error) {
	local := schedule.Spec{Zone: zone, Hour: hour, Min: min}
	utc := schedule.Spec{Zone: "UTC", Hour: hour, Min: min}
	var out []Counts
	for _, v := range []Version{{Name: "按本地存储", Spec: local}, {Name: "按 UTC 存储", Spec: utc}} {
		c, err := MonthCount(v.Spec, month)
		if err != nil {
			return nil, err
		}
		c.Version = v.Name
		out = append(out, c)
	}
	return out, nil
}

// Naive 是“按本地、不处理跳变”这一版的口径：春季漏跑、秋季重跑。
type Naive struct {
	Version  string
	Missed   int
	Repeated int
	Planned  int
}

// Affected 是漏跑与重跑合计。
func (n Naive) Affected() int { return n.Missed + n.Repeated }

// Ratio 是漏跑与重跑合计占计划轮次的比例（百分比）。
func (n Naive) Ratio() float64 {
	if n.Planned == 0 {
		return 0
	}
	return float64(n.Affected()) / float64(n.Planned) * 100
}

// CountNaive 统计“不处理跳变”的朴素本地版一年的漏跑与重跑。
func CountNaive(s schedule.Spec, year int) (Naive, error) {
	r, err := schedule.AuditNaiveYear(s, year)
	if err != nil {
		return Naive{}, err
	}
	return Naive{Missed: r.Missed, Repeated: r.Repeated, Planned: r.Planned}, nil
}

// NaiveLines 返回朴素本地版的报告行。
func NaiveLines(n Naive) string {
	return fmt.Sprintf("%s：漏跑 %d 条，重跑 %d 条，合计 %d 条 / 计划 %d 条，占比 %.1f%%",
		n.Version, n.Missed, n.Repeated, n.Affected(), n.Planned, n.Ratio())
}

// MonthCount 统计一版计划一个月的跳变影响。
func MonthCount(s schedule.Spec, month time.Time) (Counts, error) {
	st, err := schedule.MonthStats(s, month)
	if err != nil {
		return Counts{}, err
	}
	return Counts{Skipped: st.Skipped, Repeated: st.Repeated, Planned: st.Valid}, nil
}

// Day 返回某天的排程细节，便于人工核对。
func Day(s schedule.Spec, y int, m time.Month, d int) (*schedule.DayPlan, error) {
	return schedule.PlanDay(s, time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}

// Window 计算跳变日窗口口径：受影响条数 ÷ 计划轮次。
// 受影响 = 被跳过（春季不存在 / 秋季第二遍被丢弃）+ 秋季第二遍多跑的那遍。
// planned 用“计划时刻数 × 跳变天数”，而不是排程里膨胀后的轮次数，
// 否则秋季第二遍会被算进分母，把占比压低。
func Window(s schedule.Spec, year int) (affected, planned int, err error) {
	r, err := schedule.AuditYear(s, year)
	if err != nil {
		return 0, 0, err
	}
	perDay := len(s.Times)
	if perDay == 0 {
		perDay = 1
	}
	for _, f := range r.JumpDays {
		planned += perDay
		for _, sl := range f.Slots {
			if sl.Skip || sl.Kind == schedule.KindFallSecond {
				affected++
			}
		}
	}
	return affected, planned, nil
}
