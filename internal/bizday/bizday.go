// Package bizday 定义租户业务日切口径、边界计算与配置中心快照。
//
// 口径（与 artifacts/tools/oracle_check.py 的独立复算完全同构）：
//
//   - 自然日 = 租户本地日历日 [00:00, 24:00)，边界随租户 IANA 时区，
//     不以服务器时区或 UTC 日期为准；
//   - 业务日 D = 租户本地墙钟区间 [D 日 cutoff, D+1 日 cutoff)，半开区间；
//     恰好等于 cutoff 的时刻归入以该本地日期命名的新业务日
//     （即 wallMin < cutoffMin 才回退一天，等号归新日）。
//
// 跨境租户各自配置时区与 cutoff（如 cn-cloud Asia/Shanghai 06:00、
// us-store America/New_York 07:00、forwarder Asia/Kolkata 05:00），
// 口径由配置中心下发，改 cutoff 只换快照、不发版。
package bizday

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	// 内嵌 IANA 时区库：即使运行镜像没有 /usr/share/zoneinfo，
	// time.LoadLocation 也能解析全部跨境租户时区。
	_ "time/tzdata"
)

// DateLayout 是业务日/自然日标签的固定格式。
const DateLayout = "2006-01-02"

// ErrNilConfig 表示拿到空配置快照。
var ErrNilConfig = fmt.Errorf("业务日配置为空")

// TenantConfig 是配置中心中单个租户的业务日切口径。
type TenantConfig struct {
	Tenant   string `json:"tenant"`   // 租户标识
	Timezone string `json:"timezone"` // IANA 时区名，如 Asia/Shanghai
	Cutoff   string `json:"cutoff"`   // 本地墙钟切分点，24 小时制 HH:MM
}

// Config 是配置中心下发的一版不可变快照（对应 bizday.v1.json / bizday.v2.json）。
type Config struct {
	Version   int                     `json:"version"`    // 配置中心版本号
	UpdatedAt time.Time               `json:"updated_at"` // 该版口径发布时间
	Default   TenantConfig            `json:"default"`    // 未显式配置租户的兜底口径
	Tenants   map[string]TenantConfig `json:"tenants"`    // 按租户覆盖的口径
}

// Rule 是某个租户解析后的业务日口径：配置数据 + 可直接用于计算的时区与分钟数。
type Rule struct {
	Tenant    string
	Timezone  string
	Cutoff    string
	CutoffMin int            // 本地零点起的切分分钟数，范围 [0,1440)
	Location  *time.Location // 租户时区
}

// ParseCutoff 解析 "HH:MM" 形式的本地墙钟切分点，返回距本地零点的分钟数。
func ParseCutoff(s string) (int, error) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("cutoff %q 应为 HH:MM（24 小时制）", s)
	}
	hh, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, fmt.Errorf("cutoff %q 小时非法: %w", s, err)
	}
	mm, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, fmt.Errorf("cutoff %q 分钟非法: %w", s, err)
	}
	if hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("cutoff %q 超出合法范围 00:00..23:59", s)
	}
	return hh*60 + mm, nil
}

// buildRule 把一条租户配置解析成可计算的 Rule，并在配置错误时给出带租户上下文的错误。
func buildRule(id string, tc TenantConfig) (Rule, error) {
	if strings.TrimSpace(tc.Timezone) == "" {
		return Rule{}, fmt.Errorf("租户 %s 缺少 timezone", id)
	}
	loc, err := time.LoadLocation(tc.Timezone)
	if err != nil {
		return Rule{}, fmt.Errorf("租户 %s 时区 %q 无法加载: %w", id, tc.Timezone, err)
	}
	cut, err := ParseCutoff(tc.Cutoff)
	if err != nil {
		return Rule{}, fmt.Errorf("租户 %s: %w", id, err)
	}
	tenant := tc.Tenant
	if tenant == "" {
		tenant = id
	}
	return Rule{
		Tenant:    tenant,
		Timezone:  tc.Timezone,
		Cutoff:    strings.TrimSpace(tc.Cutoff),
		CutoffMin: cut,
		Location:  loc,
	}, nil
}

// Rule 返回租户的业务日口径：优先 tenants 覆盖，缺省回落 default。
func (c *Config) Rule(tenant string) (Rule, error) {
	if c == nil {
		return Rule{}, ErrNilConfig
	}
	if tc, ok := c.Tenants[tenant]; ok {
		return buildRule(tenant, tc)
	}
	return buildRule("default", c.Default)
}

// DayAt 返回时刻 t 按 r 的业务日切归属的业务日标签（YYYY-MM-DD）。
//
// 比较在租户本地墙钟上进行：本地墙钟分钟数（含小数秒）小于 cutoff 分钟数时，
// 回退一个日历日；恰好等于 cutoff 归当前本地日期对应的新业务日。
// 该函数只换算真实存在的事件时刻，不构造 cutoff 瞬间，因此天然不受 DST 缺口影响。
func DayAt(t time.Time, r Rule) string {
	local := t.In(r.Location)
	wallMin := float64(local.Hour())*60 +
		float64(local.Minute()) +
		float64(local.Second())/60 +
		float64(local.Nanosecond())/60e9

	// 用 UTC 纯日历时间做日期加减，避免在带时区 Location 上构造零点
	// （个别时区 DST 切换发生在午夜）带来的归一化歧义。
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	if wallMin < float64(r.CutoffMin) {
		day = day.AddDate(0, 0, -1)
	}
	return day.Format(DateLayout)
}

// NaturalDayAt 返回时刻 t 在租户时区下的自然日标签（本地日历日）。
func NaturalDayAt(t time.Time, loc *time.Location) string {
	return t.In(loc).Format(DateLayout)
}

// Label 是一个轮次在两种口径下的日标签，便于并排对账。
type Label struct {
	BusinessDay string
	NaturalDay  string
}

// LabelAt 同时计算业务日与自然日标签。
func LabelAt(t time.Time, r Rule) Label {
	return Label{
		BusinessDay: DayAt(t, r),
		NaturalDay:  NaturalDayAt(t, r.Location),
	}
}

// ParseDay 解析 YYYY-MM-DD 业务日标签。
func ParseDay(s string) (time.Time, error) {
	d, err := time.Parse(DateLayout, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("日标签 %q 应为 YYYY-MM-DD: %w", s, err)
	}
	return d, nil
}

// NextDay 返回日标签 s 的下一个日历日标签。
func NextDay(s string) (string, error) {
	d, err := ParseDay(s)
	if err != nil {
		return "", err
	}
	return d.AddDate(0, 0, 1).Format(DateLayout), nil
}

// CutoffInstant 返回业务日 day（YYYY-MM-DD）切分起点对应的真实 UTC 瞬间：
// 即租户本地该日 cutoff 墙钟。业务日区间为 [start, end)，end 是下一业务日起点。
//
// DST 处理：若 cutoff 墙钟落在春令时跳变缺口（该墙钟不存在，例如
// Europe/Berlin 2026-03-29 02:30 因 02:00→03:00 跳变而不存在），
// 按业务约定把起点钳到缺口之后第一个真实存在的墙钟（03:00+02:00）。
// 普通 cutoff（如柏林 03:00，恰为缺口末端）直接换算，结果与
// artifacts/result.json 的 dst_boundaries 逐条一致。
func CutoffInstant(day string, r Rule) (time.Time, error) {
	d, err := ParseDay(day)
	if err != nil {
		return time.Time{}, err
	}
	y, m, dom := d.Date()
	hh, mm := r.CutoffMin/60, r.CutoffMin%60

	nominal := time.Date(y, m, dom, hh, mm, 0, 0, r.Location)
	if wallClockMatches(nominal, y, m, dom, hh, mm) {
		return nominal, nil
	}

	// 缺口钳制：逐分钟向后寻找第一个“往返墙钟与名义墙钟（分量归一化后）一致”
	// 的真实时刻。最多搜 24 小时，覆盖任何时区的跳变缺口。
	for k := 1; k <= 24*60; k++ {
		cand := time.Date(y, m, dom, hh, mm+k, 0, 0, r.Location)
		want := time.Date(y, m, dom, hh, mm+k, 0, 0, time.UTC) // 纯墙钟分量归一化
		w := cand.In(r.Location)
		if w.Year() == want.Year() && w.Month() == want.Month() && w.Day() == want.Day() &&
			w.Hour() == want.Hour() && w.Minute() == want.Minute() {
			return cand, nil
		}
	}
	return time.Time{}, fmt.Errorf("业务日 %s cutoff %s 在时区 %s 下无法解析为真实瞬间", day, r.Cutoff, r.Timezone)
}

// wallClockMatches 判断 t 在其 Location 下显示的本地墙钟是否恰好等于给定分量。
func wallClockMatches(t time.Time, y int, m time.Month, dom, hh, mm int) bool {
	w := t.In(t.Location())
	return w.Year() == y && w.Month() == m && w.Day() == dom && w.Hour() == hh && w.Minute() == mm
}

// DayRange 返回业务日 day 的半开区间 [start, end) 的两端 UTC 瞬间。
// 跨 DST 切换的业务日长度可能是 23h 或 25h（甚至其他），不要写死 86400 秒。
func DayRange(day string, r Rule) (start, end time.Time, err error) {
	start, err = CutoffInstant(day, r)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	next, err := NextDay(day)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err = CutoffInstant(next, r)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return start, end, nil
}

// DayWindow 是某个业务日的完整窗口信息，供队列批次写元数据。
type DayWindow struct {
	BusinessDay string
	Rule        Rule
	StartUTC    time.Time
	EndUTC      time.Time
	Length      time.Duration
}

// WindowOf 返回时刻 t 所属业务日及其 [start,end) 窗口。
func WindowOf(t time.Time, r Rule) (DayWindow, error) {
	day := DayAt(t, r)
	start, end, err := DayRange(day, r)
	if err != nil {
		return DayWindow{}, err
	}
	return DayWindow{
		BusinessDay: day,
		Rule:        r,
		StartUTC:    start.UTC(),
		EndUTC:      end.UTC(),
		Length:      end.Sub(start),
	}, nil
}
