// Package schedule 算错过的轮次与补跑数量，并显式处理夏令时跳变。
//
// 调度必须按固定时区（IANA 名称，如 Asia/Shanghai）存储计划，并把墙上
// 时间换算成 UTC 再落库；本地时间只用于展示。夏令时跳变必须显式处理：
//
//   - 春季向前跳：本地某个墙钟区间不存在（如 02:00–03:00 不存在），
//     落在该区间的轮次不会自然发生。默认“顺延”：同一读数加跳变幅度，
//     02:30 变成 03:30 执行；可改为“跳过”。
//   - 秋季向回拨：本地某个墙钟区间出现两次。默认两次都执行，可改为
//     “只跑第一遍”。
//
// 本地时间没有唯一映射时（不存在或重复），绝不交给 time.Date 静默修正，
// 而是显式判定并记录下来。跳变日补跑必须人工确认后才可执行，并逐轮写入
// 日志与任务队列，事后可查哪几轮被跳过、哪几轮被重跑。
//
// 间隔一律用单调时钟算（见 internal/clock），本包的墙钟只用于定位轮次与展示。
package schedule

import (
	"fmt"
	"sort"
	"time"

	_ "time/tzdata" // 内嵌时区库，容器缺少 /usr/share/zoneinfo 时仍可加载

	"gotask/internal/model"
)

// Missed 返回从上次执行到现在的轮次数（单调时钟纳秒）。
func Missed(lastRun, now, every int) int {
	if every <= 0 || now <= lastRun {
		return 0
	}
	return (now - lastRun) / every
}

// Plan 按策略决定实际补跑几轮：不补跑返回零，补跑受上限约束。
//
// lastRun 与 now 都必须是单调时钟读数（见 internal/clock），不能用墙上
// 时间做差：墙上时间会被校时与夏令时拨动，导致补跑多算或漏算。
func Plan(p model.Plan, lastRun, now int) int {
	m := Missed(lastRun, now, p.Every)
	if !p.Catch {
		if m > 0 {
			return 1
		}
		return 0
	}
	if p.MaxRun > 0 && m > p.MaxRun {
		return p.MaxRun
	}
	return m
}

// NextAt 返回下一次触发时刻，供调度器登记。
func NextAt(lastRun, every int) int {
	if every <= 0 {
		return lastRun
	}
	return lastRun + every
}

// 跳变处理策略。
const (
	SpringShift  = "顺延"    // 不存在的墙钟时间平移到跳变之后
	SpringSkip   = "跳过"    // 不存在的墙钟时间直接跳过
	FallRunOnce  = "只跑第一遍" // 重复出现的墙钟时间只在第一次出现时执行
	FallRunTwice = "两遍都跑"  // 重复出现的墙钟时间两次都执行
)

// 轮次类别。
const (
	KindNormal       = "普通"
	KindSpringShift  = "春季顺延"
	KindSpringSkip   = "春季跳过"
	KindSpringMerged = "春季并入"  // 顺延后撞上已有时刻，合并为一次
	KindMissing      = "原时不存在" // 留档用：计划读数在本地不存在
	KindFallFirst    = "秋季第一遍"
	KindFallSecond   = "秋季第二遍"
	KindFallSkipped  = "秋季跳过"
)

// 跳变方向。
const (
	JumpForward  = "春季向前跳"
	JumpBackward = "秋季向回拨"
)

// HM 是本地墙钟读数。
type HM struct{ Hour, Min int }

// Spec 是一条固定时区计划。
type Spec struct {
	Zone   string // IANA 时区名，如 Asia/Shanghai、America/New_York
	Times  []HM   // 每天执行的本地时刻；为空时用 Hour/Min
	Hour   int    // 兼容单时刻写法
	Min    int
	Spring string // SpringShift / SpringSkip
	Fall   string // FallRunOnce / FallRunTwice
}

// Validate 检查计划合法性并应用默认策略。
func (s Spec) Validate() (Spec, error) {
	if s.Zone == "" {
		return s, fmt.Errorf("%w: 时区不能为空", model.ErrBadOption)
	}
	if _, err := time.LoadLocation(s.Zone); err != nil {
		return s, fmt.Errorf("%w: 无法加载时区 %s: %v", model.ErrBadOption, s.Zone, err)
	}
	times := s.Times
	if len(times) == 0 {
		times = []HM{{Hour: s.Hour, Min: s.Min}}
	}
	for _, t := range times {
		if t.Hour < 0 || t.Hour > 23 || t.Min < 0 || t.Min > 59 {
			return s, fmt.Errorf("%w: 本地时间非法", model.ErrBadOption)
		}
	}
	if s.Spring == "" {
		s.Spring = SpringShift
	}
	if s.Spring != SpringShift && s.Spring != SpringSkip {
		return s, fmt.Errorf("%w: 春季策略非法", model.ErrBadOption)
	}
	if s.Fall == "" {
		s.Fall = FallRunTwice
	}
	if s.Fall != FallRunOnce && s.Fall != FallRunTwice {
		return s, fmt.Errorf("%w: 秋季策略非法", model.ErrBadOption)
	}
	s.Times = times
	s.Hour, s.Min = times[0].Hour, times[0].Min
	return s, nil
}

// Slot 是计划中的一轮。
type Slot struct {
	Index   int
	Key     string    // UTC RFC3339；落库主键，与时区无关，重复排程得到同一个键
	Wall    string    // 本地读数展示串，如 2026-03-08 03:30 EDT
	Pub     time.Time // 实际执行时刻（UTC），仅用于排序与落库
	Nominal string    // 计划时刻的本地读数，如 2026-03-08 02:30
	Kind    string
	Jump    bool // 落在跳变档
	Skip    bool // 该轮不执行（跳过或合并）
	Multi   bool // 同一计划时刻会执行两次（秋季两遍都跑）
	Note    string
	BatchID string // 落队批次；跳变档单独成批，便于人工确认
}

// DSTDay 记录当天跳变及被跳过/重跑的轮次。
type DSTDay struct {
	Day      time.Time
	Ahead    bool
	Kind     string
	At       time.Time // 跳变瞬间（UTC），事后可查
	Skipped  []Slot    // 没有按原计划执行的轮次，逐轮留档
	Repeated []Slot    // 同一次计划被执行了两遍，逐轮留档
}

// DayPlan 是一整天的排程。
type DayPlan struct {
	Spec   Spec
	Day    time.Time
	Slots  []Slot  // 当天所有轮次（含被跳过的），按执行时刻排序
	Jump   *DSTDay // 当天有跳变时非空
	Manual bool    // 含跳变档，补跑必须人工确认
}

const (
	layoutKey  = "2006-01-02T15:04:05Z07:00"
	layoutWall = "2006-01-02 15:04"
)

// PlanDay 排某一天的轮次。day 只用年月日。
func PlanDay(s Spec, day time.Time) (*DayPlan, error) {
	s, err := s.Validate()
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return nil, err
	}
	y, mo, d := day.Date()
	start := time.Date(y, mo, d, 0, 0, 0, 0, loc)
	next := start.AddDate(0, 0, 1)
	dp := &DayPlan{Spec: s, Day: start}

	offStart := offsetAt(loc, start)
	offEnd := offsetAt(loc, next)
	var jump *DSTDay
	if offStart != offEnd {
		jump = &DSTDay{Day: start, Ahead: offEnd > offStart}
		jump.Kind = JumpBackward
		if jump.Ahead {
			jump.Kind = JumpForward
		}
		jump.At = transition(loc, start, next, offStart)
		dp.Jump = jump
		dp.Manual = true
	}
	gap := time.Duration(offEnd-offStart) * time.Second

	seen := map[string]int{} // Key → 已排入的下标，用来发现撞车
	for _, hm := range s.Times {
		// 计划读数一律用“跳变前的偏移”构造，避免 time.Date 对不存在/重复
		// 的墙钟静默修正；它的 UTC 值只在留档时使用。
		nominalWall := planWall(y, mo, d, hm.Hour, hm.Min, offStart)
		nominal := nominalWall.Format(layoutWall)

		// 该墙钟读数在本时区的所有 UTC 解。0 个=不存在，1 个=唯一，2 个=重复。
		sols := solutions(loc, start, next, hm.Hour, hm.Min)
		switch len(sols) {
		case 0:
			if s.Spring == SpringSkip {
				sk := Slot{
					Kind: KindMissing, Nominal: nominal, Jump: true, Skip: true,
					Key:  nominalWall.UTC().Format(layoutKey),
					Wall: nominalWall.Format("15:04") + " (不存在)", Pub: nominalWall.UTC(),
					Note: "本地墙钟不存在，按策略跳过",
				}
				dp.Slots = append(dp.Slots, sk)
				if jump != nil {
					jump.Skipped = append(jump.Skipped, sk)
				}
				continue
			}
			// 顺延：同一读数加跳变幅度。02:30 + 1h = 03:30，按跳变后的偏移解释。
			shifted := planWall(y, mo, d, hm.Hour, hm.Min, offEnd).Add(gap)
			slot := Slot{
				Kind: KindSpringShift, Nominal: nominal, Jump: true,
				Key:  shifted.UTC().Format(layoutKey),
				Wall: wallString(shifted.In(loc)), Pub: parseKey(shifted.UTC().Format(layoutKey)),
				Note: fmt.Sprintf("本地墙钟不存在，顺延 %s", gap),
			}
			if idx, dup := seen[slot.Key]; dup {
				// 顺延后撞上已有时刻：合并为一次，标人工确认。
				slot.Kind = KindSpringMerged
				slot.Skip = true
				slot.Note = fmt.Sprintf("顺延后与第 %d 轮撞车，合并为一次", idx+1)
			} else {
				seen[slot.Key] = len(dp.Slots)
			}
			dp.Slots = append(dp.Slots, slot)
			if jump != nil {
				jump.Skipped = append(jump.Skipped, Slot{
					Kind: KindMissing, Nominal: nominal, Jump: true, Skip: true,
					Key: nominalWall.UTC().Format(layoutKey), Wall: nominalWall.Format("15:04") + " (不存在)",
					Pub:  nominalWall.UTC(),
					Note: "原定时刻不存在，已顺延到 " + wallString(shifted.In(loc)),
				})
			}
		case 1:
			w := sols[0]
			slot := Slot{
				Kind: KindNormal, Nominal: nominal,
				Key: w.UTC().Format(layoutKey), Wall: wallString(w.In(loc)), Pub: w.UTC(),
			}
			if idx, dup := seen[slot.Key]; dup {
				slot.Skip = true
				slot.Note = fmt.Sprintf("与第 %d 轮同一时刻，合并", idx+1)
			} else {
				seen[slot.Key] = len(dp.Slots)
			}
			dp.Slots = append(dp.Slots, slot)
		default:
			first, second := sols[0], sols[1]
			firstSlot := Slot{
				Kind: KindFallFirst, Nominal: nominal, Jump: true,
				Key: first.UTC().Format(layoutKey), Wall: wallString(first.In(loc)), Pub: first.UTC(),
				Note: "墙钟第一次出现",
			}
			dp.Slots = append(dp.Slots, firstSlot)
			seen[firstSlot.Key] = len(dp.Slots) - 1
			secondSlot := Slot{
				Kind: KindFallSecond, Nominal: nominal, Jump: true,
				Key: second.UTC().Format(layoutKey), Wall: wallString(second.In(loc)), Pub: second.UTC(),
				Note: "墙钟第二次出现",
			}
			if s.Fall == FallRunTwice {
				firstSlot.Multi = true
				secondSlot.Multi = true
				dp.Slots[len(dp.Slots)-1] = firstSlot
				dp.Slots = append(dp.Slots, secondSlot)
				seen[secondSlot.Key] = len(dp.Slots) - 1
				if jump != nil {
					jump.Repeated = append(jump.Repeated, firstSlot, secondSlot)
				}
			} else {
				secondSlot.Kind = KindFallSkipped
				secondSlot.Skip = true
				secondSlot.Note = "墙钟第二次出现，按策略不跑"
				dp.Slots = append(dp.Slots, secondSlot)
				if jump != nil {
					jump.Skipped = append(jump.Skipped, secondSlot)
				}
			}
		}
	}

	sort.SliceStable(dp.Slots, func(i, j int) bool {
		if dp.Slots[i].Pub.Equal(dp.Slots[j].Pub) {
			return dp.Slots[i].Nominal < dp.Slots[j].Nominal
		}
		return dp.Slots[i].Pub.Before(dp.Slots[j].Pub)
	})
	// 跳变日当天所有轮次都打 DST 标记并归入 jump 批：日志里一眼可辨，
	// 补跑也整批复用同一条人工确认。
	for i := range dp.Slots {
		dp.Slots[i].Index = i
		if jump != nil {
			dp.Slots[i].Jump = true
		}
		dp.Slots[i].BatchID = batchID(s.Zone, start, dp.Slots[i].Jump)
	}
	if jump != nil {
		for i := range jump.Skipped {
			jump.Skipped[i].BatchID = batchID(s.Zone, start, true)
		}
		for i := range jump.Repeated {
			jump.Repeated[i].BatchID = batchID(s.Zone, start, true)
		}
	}
	return dp, nil
}

// ---- 跳变检测 ----

func offsetAt(loc *time.Location, t time.Time) int {
	_, off := t.In(loc).Zone()
	return off
}

// transition 在 [start,next) 内二分出偏移改变的第一分钟（UTC）。
func transition(loc *time.Location, start, next time.Time, off int) time.Time {
	lo, hi := start.UTC(), next.UTC()
	for hi.Sub(lo) > time.Minute {
		mid := lo.Add(hi.Sub(lo) / 2).Truncate(time.Minute)
		if offsetAt(loc, mid) == off {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

// planWall 用固定偏移构造“计划读数”，避免 time.Date 对不存在/重复的
// 墙钟读数静默修正。返回的 time 只用于格式化与换算，不代表真实时刻。
func planWall(y int, mo time.Month, d, h, m, off int) time.Time {
	return time.Date(y, mo, d, h, m, 0, 0, time.FixedZone("plan", off))
}

func parseKey(key string) time.Time {
	t, _ := time.Parse(layoutKey, key)
	return t
}

// solutions 返回本地 (h,m) 在本时区所有 UTC 解，按 UTC 升序。
//
// 判定依据是“把 UTC 反解回本地后读数与请求完全一致”，而不是 time.Date
// 的结果——time.Date 对不存在/重复的墙钟会静默修正，不能用来判断。
// 只有当天有偏移变化时才需要扫描；普通日只做一次往返校验。
func solutions(loc *time.Location, start, next time.Time, h, m int) []time.Time {
	w := time.Date(start.Year(), start.Month(), start.Day(), h, m, 0, 0, loc)
	same := func(t time.Time) bool {
		b := t.In(loc)
		return b.Hour() == h && b.Minute() == m &&
			b.Day() == start.Day() && b.Month() == start.Month() && b.Year() == start.Year()
	}
	if same(w) && offsetAt(loc, start) == offsetAt(loc, next) {
		return []time.Time{w.UTC()}
	}
	var out []time.Time
	for t := start.UTC().Add(-2 * time.Hour); !t.After(next.UTC().Add(2 * time.Hour)); t = t.Add(time.Minute) {
		if !same(t) {
			continue
		}
		u := t.UTC().Truncate(time.Minute)
		if len(out) == 0 || u.After(out[len(out)-1]) {
			out = append(out, u)
		}
	}
	if len(out) > 2 {
		out = out[:2]
	}
	return out
}

func wallString(t time.Time) string { return t.Format("2006-01-02 15:04 MST") }

func batchID(zone string, day time.Time, jump bool) string {
	suffix := "normal"
	if jump {
		suffix = "jump"
	}
	return zone + "/" + day.Format("2006-01-02") + "/" + suffix
}

// ---- 朴素本地版的暴露量 ----

// Exposure 是“按本地时间、不处理跳变”时某天的实际得失。
//
// 朴素调度按墙上时钟触发：春季不存在的读数永远不会到来，落在其中的
// 轮次漏跑；秋季重复的读数会来两遍，落在其中的轮次重跑。这正是
// “按本地”版与“按 UTC”版摊开时的那部分差异。
type Exposure struct {
	Day        time.Time
	Missing    []HM // 不存在，漏跑
	Duplicated []HM // 出现两次，重跑
	Planned    int  // 当天计划轮数
}

// Expose 返回某天朴素本地调度会漏跑/重跑的轮次，不做任何跳变处置。
func Expose(s Spec, day time.Time) (Exposure, error) {
	s, err := s.Validate()
	if err != nil {
		return Exposure{}, err
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return Exposure{}, err
	}
	y, mo, d := day.Date()
	start := time.Date(y, mo, d, 0, 0, 0, 0, loc)
	next := start.AddDate(0, 0, 1)
	e := Exposure{Day: start, Planned: len(s.Times)}
	for _, hm := range s.Times {
		switch len(solutions(loc, start, next, hm.Hour, hm.Min)) {
		case 0:
			e.Missing = append(e.Missing, hm)
		case 2:
			e.Duplicated = append(e.Duplicated, hm)
		}
	}
	return e, nil
}

// NaiveReport 是“按本地、不处理跳变”这一版的全年统计。
type NaiveReport struct {
	Zone     string
	Year     int
	Planned  int
	Missed   int
	Repeated int
	JumpDays []Exposure
}

// Affected 是漏跑与重跑合计。
func (n *NaiveReport) Affected() int { return n.Missed + n.Repeated }

// AuditNaiveYear 逐日统计朴素本地版一年的漏跑与重跑。
func AuditNaiveYear(s Spec, year int) (*NaiveReport, error) {
	s, err := s.Validate()
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return nil, err
	}
	n := &NaiveReport{Zone: s.Zone, Year: year}
	for d := time.Date(year, 1, 1, 0, 0, 0, 0, loc); d.Year() == year; d = d.AddDate(0, 0, 1) {
		e, err := Expose(s, d)
		if err != nil {
			return nil, err
		}
		n.Planned += e.Planned
		n.Missed += len(e.Missing)
		n.Repeated += len(e.Duplicated)
		if len(e.Missing) > 0 || len(e.Duplicated) > 0 {
			n.JumpDays = append(n.JumpDays, e)
		}
	}
	return n, nil
}

// ---- 核对 ----

// JumpFinding 是单个跳变日的核对结论。
type JumpFinding struct {
	Date     string
	Ahead    bool
	At       time.Time
	Slots    []Slot // 含跳过档
	Skipped  []Slot
	Repeated []Slot
}

// DSTReport 是逐日核对一年的结果。
//
// 口径（每天 N 轮计划）：
//   - Planned：按“每个计划时刻恰好执行一次”的应然轮次数。
//   - Missed：应执行却没有执行（春季不存在且 skip、秋季第二遍被丢弃、
//     合并档）。顺延档算执行了，只记 Shifted。
//   - Repeated：秋季第二遍多出来的那一遍（两遍都跑时计划 1 次执行 2 次）。
//   - Affected：Missed+Repeated。
//
// Affected/Planned 即“漏跑与重跑占比”。计划窗口越窄，占比越高。
type DSTReport struct {
	Zone     string
	Year     int
	JumpDays []JumpFinding
	Planned  int
	Shifted  int
	Missed   int
	Repeated int
	Affected int
}

// Ratio 返回漏跑与重跑合计占计划轮次的比例。
func (r *DSTReport) Ratio() float64 {
	if r.Planned == 0 {
		return 0
	}
	return float64(r.Affected) / float64(r.Planned)
}

// AuditYear 逐日核对一年，统计跳变日的漏跑与重跑条数。
func AuditYear(s Spec, year int) (*DSTReport, error) {
	s, err := s.Validate()
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return nil, err
	}
	r := &DSTReport{Zone: s.Zone, Year: year}
	for d := time.Date(year, 1, 1, 0, 0, 0, 0, loc); d.Year() == year; d = d.AddDate(0, 0, 1) {
		dp, err := PlanDay(s, d)
		if err != nil {
			return nil, err
		}
		r.Planned += len(s.Times)
		for _, sl := range dp.Slots {
			switch {
			case sl.Skip:
				r.Missed++ // 计划了一次但没执行
			case sl.Kind == KindFallSecond:
				r.Repeated++ // 同一计划时刻多执行了一次
			}
		}
		if dp.Jump != nil {
			r.JumpDays = append(r.JumpDays, JumpFinding{
				Date: d.Format("2006-01-02"), Ahead: dp.Jump.Ahead, At: dp.Jump.At,
				Slots: dp.Slots, Skipped: dp.Jump.Skipped, Repeated: dp.Jump.Repeated,
			})
			for _, sl := range dp.Slots {
				if sl.Kind == KindSpringShift {
					r.Shifted++
				}
			}
		}
	}
	r.Affected = r.Missed + r.Repeated
	return r, nil
}

// MonthStat 是单月对账结果。
type MonthStat struct {
	Zone     string
	Skipped  int
	Repeated int
	JumpDays []string
	Valid    int
}

// MonthStats 统计一个月的跳变与轮次，按本地月。
func MonthStats(s Spec, month time.Time) (MonthStat, error) {
	s, err := s.Validate()
	if err != nil {
		return MonthStat{}, err
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return MonthStat{}, err
	}
	start := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, loc)
	st := MonthStat{Zone: s.Zone}
	for d := start; d.Month() == start.Month(); d = d.AddDate(0, 0, 1) {
		dp, err := PlanDay(s, d)
		if err != nil {
			return st, err
		}
		for _, sl := range dp.Slots {
			switch {
			case sl.Skip:
				st.Skipped++
			case !sl.Multi: // 两遍都跑的第一遍不算重跑
				st.Valid++
			}
			if sl.Kind == KindFallSecond {
				st.Repeated++
			}
		}
		if dp.Jump == nil {
			continue
		}
		st.JumpDays = append(st.JumpDays, d.Format("2006-01-02"))
	}
	return st, nil
}

// OrderedSlots 返回按实际执行时刻排序的轮次副本。
func (d *DayPlan) OrderedSlots() []Slot {
	out := append([]Slot(nil), d.Slots...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Pub.Before(out[j].Pub) })
	return out
}

// Hours 返回 [from,to] 内每个整点，便于构造窗口较窄的计划。
func Hours(from, to int) []HM {
	var out []HM
	for h := from; h <= to; h++ {
		if h >= 0 && h <= 23 {
			out = append(out, HM{Hour: h})
		}
	}
	return out
}

// HalfHours 返回 [from,to] 内每个整点与半点。
func HalfHours(from, to int) []HM {
	var out []HM
	for h := from; h <= to; h++ {
		if h < 0 || h > 23 {
			continue
		}
		out = append(out, HM{Hour: h}, HM{Hour: h, Min: 30})
	}
	return out
}
