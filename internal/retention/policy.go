// Package retention 负责复盘证据的保留期对齐、过期清理与冷存储归档回填。
//
// 复盘（事后排查）要同时读到「任务结果」与「执行日志」；结果一旦搬迁冷存储，
// 还必须能通过批次索引按批次号找回冷对象。因此保留期不能各写各的，必须成对设置：
//
//   - 热结果保留期 ResultHotDays 与日志保留期 LogDays 成对，统一以 FinishedAt
//     为时间锚点、统一以「天」为单位，且两侧都不得短于复盘窗口 ReviewWindowDays；
//   - 冷结果保留期 ColdResultDays 与冷索引保留期 ColdIndexDays 成对，索引不得早于
//     对象过期（ColdIndexDays >= ColdResultDays），否则迁移完也找不回；
//   - 失败任务的加长保留 FailedExtraDays 同时加在上述每一对的两侧，清理时按状态
//     取有效 TTL，不再对失败任务与成功任务一刀切。
//
// 时间约定：本包所有 now / At / FinishedAt 均为「自固定纪元起的天数序号」，
// 与策略中的 Days 字段同单位；过期判定沿用仓库既有语义（age >= ttl 即可清理）。
package retention

import (
	"fmt"

	"gotask/internal/model"
)

// Status 是任务终态，保留期按状态区分。
type Status string

const (
	// StatusSucceeded 成功任务。
	StatusSucceeded Status = "succeeded"
	// StatusFailed 失败任务：复盘/补证概率高，享受成对加长保留。
	StatusFailed Status = "failed"
	// StatusRunning 仍在运行（理论上不应进入过期清理）。
	StatusRunning Status = "running"
)

// Policy 是必须成对对齐的保留策略，也是所有保留字段的唯一配置入口。
type Policy struct {
	// ReviewWindowDays 业务要求的最短复盘窗口（对齐锚点）。
	// 事故前日志保留 30 天，故取 30：任何保留对都必须覆盖该窗口。
	ReviewWindowDays int

	// ResultHotDays 热结果表保留天数，与 LogDays 成对（清单第一项错位字段）。
	ResultHotDays int
	// LogDays 日志保留天数，与 ResultHotDays 成对。
	LogDays int

	// FailedExtraDays 失败任务在基础保留之上的成对加长天数；
	// 同时作用于结果、日志、冷结果、冷索引的每一侧（清单第三项）。
	FailedExtraDays int

	// ArchiveAfterDays 结果完成多少天后搬迁冷存储（分层阈值，不是 TTL）。
	ArchiveAfterDays int

	// ColdResultDays 冷结果对象保留天数，与 ColdIndexDays 成对（清单第二项）。
	ColdResultDays int
	// ColdIndexDays 冷存储索引保留天数，必须 >= ColdResultDays。
	ColdIndexDays int
}

// LegacyPolicy 复现事故时的「旧版」保留策略（三项缺陷齐备）：
// 结果表 7 天、日志 30 天（两者不成对）；清理不区分失败任务；
// 结果已搬迁冷存储但索引未回填（ColdIndexDays=0，批次查询无索引可用）。
func LegacyPolicy() Policy {
	return Policy{
		ReviewWindowDays: 30,
		ResultHotDays:    7,
		LogDays:          30,
		FailedExtraDays:  0,
		ArchiveAfterDays: 7,
		ColdResultDays:   90,
		ColdIndexDays:    0,
	}
}

// AlignedPolicy 是修复后的「对齐版」目标策略：
// 结果/日志同为 30 天并覆盖 30 天复盘窗口；失败任务两侧各加长 30 天（共 60 天）；
// 7 天分层搬迁冷存储且同步幂等回填批次索引；冷对象与冷索引同为 90 天成对保留。
func AlignedPolicy() Policy {
	return Policy{
		ReviewWindowDays: 30,
		ResultHotDays:    30,
		LogDays:          30,
		FailedExtraDays:  30,
		ArchiveAfterDays: 7,
		ColdResultDays:   90,
		ColdIndexDays:    90,
	}
}

// Field 描述一个必须对齐的保留字段（策略侧配置键）。
type Field struct {
	// Key 是配置/代码中的字段名。
	Key string
	// Label 是中文含义。
	Label string
	// Pair 是配对组：同一 Pair 内的字段必须同时满足对齐约束。
	Pair string
	// Anchor 是该字段计时使用的统一时间锚点。
	Anchor string
	// Unit 是时间单位。
	Unit string
	// Legacy 是事故旧版取值；Aligned 是对齐版取值。
	Legacy  int
	Aligned int
	// Note 是对齐要求说明。
	Note string
}

// AlignedFields 返回必须对齐的保留字段集合（两版取值并排）。
// 这是「必须对齐的保留字段集合」的权威清单，文档与核对工具共用。
func AlignedFields() []Field {
	l, a := LegacyPolicy(), AlignedPolicy()
	return []Field{
		{
			Key: "ReviewWindowDays", Label: "复盘窗口（对齐锚点）", Pair: "anchor",
			Anchor: "FinishedAt", Unit: "天", Legacy: l.ReviewWindowDays, Aligned: a.ReviewWindowDays,
			Note: "业务要求的最短可复盘时长；所有证据对的有效 TTL 都必须覆盖它。",
		},
		{
			Key: "ResultHotDays", Label: "热结果表保留期", Pair: "hot-result-log",
			Anchor: "FinishedAt", Unit: "天", Legacy: l.ResultHotDays, Aligned: a.ResultHotDays,
			Note: "旧版 7 天 < 复盘窗口 30 天，排查时结果已清；对齐后与日志同为 30 天。",
		},
		{
			Key: "LogDays", Label: "日志保留期", Pair: "hot-result-log",
			Anchor: "Log.At（≈FinishedAt）", Unit: "天", Legacy: l.LogDays, Aligned: a.LogDays,
			Note: "与 ResultHotDays 同锚点、同单位、同窗口下限，成对设置。",
		},
		{
			Key: "FailedExtraDays", Label: "失败任务加长保留", Pair: "status-floor",
			Anchor: "FinishedAt", Unit: "天", Legacy: l.FailedExtraDays, Aligned: a.FailedExtraDays,
			Note: "旧版不区分状态；对齐后失败任务在四组 TTL 两侧统一加长，避免失败证据被先清。",
		},
		{
			Key: "ArchiveAfterDays", Label: "冷存储搬迁分层阈值", Pair: "tiering",
			Anchor: "FinishedAt", Unit: "天", Legacy: l.ArchiveAfterDays, Aligned: a.ArchiveAfterDays,
			Note: "到龄搬迁；搬迁必须与索引回填在同一次幂等流程内完成。",
		},
		{
			Key: "ColdResultDays", Label: "冷结果对象保留期", Pair: "cold-object-index",
			Anchor: "FinishedAt", Unit: "天", Legacy: l.ColdResultDays, Aligned: a.ColdResultDays,
			Note: "旧版对象已搬迁但索引缺失；对齐后冷对象按 90 天成对保留。",
		},
		{
			Key: "ColdIndexDays", Label: "冷批次索引保留期", Pair: "cold-object-index",
			Anchor: "IndexedAt/FinishedAt", Unit: "天", Legacy: l.ColdIndexDays, Aligned: a.ColdIndexDays,
			Note: "旧版为 0（未回填）；对齐后 90 天且 >= ColdResultDays，保证按批次号始终查得到。",
		},
	}
}

// PairCheck 是一对保留字段的对齐核对结果。
type PairCheck struct {
	Pair     string
	Left     string
	Right    string
	LeftTTL  int
	RightTTL int
	Floor    int // 该对必须覆盖的下限（复盘窗口）；冷索引对使用对象 TTL 作为下限
	OK       bool
	Reason   string
}

// PairChecks 给出可证明的成对对齐核对：每一对的两侧有效 TTL 都必须满足下限。
// status 维度通过 EffectiveTTL 体现（失败加长同时作用两侧）。
func (p Policy) PairChecks() []PairCheck {
	var checks []PairCheck
	win := p.ReviewWindowDays

	hot := p.ResultHotDays
	log := p.LogDays
	checks = append(checks, PairCheck{
		Pair: "hot-result-log", Left: "ResultHotDays", Right: "LogDays",
		LeftTTL: hot, RightTTL: log, Floor: win,
		OK:     hot >= win && log >= win,
		Reason: pairReason(hot, log, win),
	})

	cold, idx := p.ColdResultDays, p.ColdIndexDays
	checks = append(checks, PairCheck{
		Pair: "cold-object-index", Left: "ColdResultDays", Right: "ColdIndexDays",
		LeftTTL: cold, RightTTL: idx, Floor: cold, // 索引至少活到对象过期
		OK:     cold > 0 && idx >= cold,
		Reason: pairReason(idx, cold, cold),
	})

	// 失败状态对：加长后两侧仍须成对覆盖窗口（extra>=0 时基础对已满足，这里显式证明）。
	fh, fl := p.ResultTTL(StatusFailed), p.LogTTL(StatusFailed)
	checks = append(checks, PairCheck{
		Pair: "failed-result-log", Left: "ResultHotDays+FailedExtra", Right: "LogDays+FailedExtra",
		LeftTTL: fh, RightTTL: fl, Floor: win + p.FailedExtraDays,
		OK:     fh >= win+p.FailedExtraDays && fl >= win+p.FailedExtraDays && fh == fl,
		Reason: fmt.Sprintf("失败任务结果/日志有效 TTL 均为 %d 天（成对相等）", fh),
	})

	fc, fi := p.ColdTTL(StatusFailed), p.IndexTTL(StatusFailed)
	checks = append(checks, PairCheck{
		Pair: "failed-cold-object-index", Left: "ColdResultDays+FailedExtra", Right: "ColdIndexDays+FailedExtra",
		LeftTTL: fc, RightTTL: fi, Floor: fc,
		OK:     fc > 0 && fi >= fc && fc == fi,
		Reason: fmt.Sprintf("失败任务冷对象/索引有效 TTL 均为 %d 天（成对相等）", fc),
	})
	return checks
}

func pairReason(a, b, floor int) string {
	if a < floor || b < floor {
		return fmt.Sprintf("两侧 TTL=%d/%d 未共同覆盖下限 %d", a, b, floor)
	}
	return fmt.Sprintf("两侧 TTL=%d/%d 均覆盖下限 %d", a, b, floor)
}

// Aligned 报告策略是否通过全部成对对齐不变量。
func (p Policy) Aligned() bool {
	for _, c := range p.PairChecks() {
		if !c.OK {
			return false
		}
	}
	return true
}

// Validate 校验目标策略可投入使用：字段为正且全部配对不变量成立。
// 事故旧策略（ColdIndexDays=0）不应通过 Validate，它只用于审计对比。
func (p Policy) Validate() error {
	if p.ReviewWindowDays <= 0 {
		return fmt.Errorf("%w: ReviewWindowDays 必须为正", model.ErrBadOption)
	}
	if p.ResultHotDays <= 0 || p.LogDays <= 0 {
		return fmt.Errorf("%w: 结果与日志保留期必须为正", model.ErrBadOption)
	}
	if p.FailedExtraDays < 0 {
		return fmt.Errorf("%w: FailedExtraDays 不能为负", model.ErrBadOption)
	}
	if p.ArchiveAfterDays <= 0 {
		return fmt.Errorf("%w: ArchiveAfterDays 必须为正", model.ErrBadOption)
	}
	if p.ColdResultDays <= 0 || p.ColdIndexDays <= 0 {
		return fmt.Errorf("%w: 冷结果与冷索引保留期必须为正（索引不得缺失）", model.ErrBadOption)
	}
	for _, c := range p.PairChecks() {
		if !c.OK {
			return fmt.Errorf("%w: 保留字段未对齐[%s]：%s", model.ErrBadOption, c.Pair, c.Reason)
		}
	}
	return nil
}

// extra 是状态维度的成对加长量：只有失败任务加长，且所有字段共用同一增量。
func (p Policy) extra(s Status) int {
	if s == StatusFailed {
		return p.FailedExtraDays
	}
	return 0
}

// ResultTTL 返回热结果在指定状态下的有效保留天数。
func (p Policy) ResultTTL(s Status) int { return p.ResultHotDays + p.extra(s) }

// LogTTL 返回日志在指定状态下的有效保留天数。
func (p Policy) LogTTL(s Status) int { return p.LogDays + p.extra(s) }

// ColdTTL 返回冷结果对象在指定状态下的有效保留天数。
func (p Policy) ColdTTL(s Status) int { return p.ColdResultDays + p.extra(s) }

// IndexTTL 返回冷批次索引在指定状态下的有效保留天数。
func (p Policy) IndexTTL(s Status) int { return p.ColdIndexDays + p.extra(s) }

// Expired 判定 anchor 时刻产生的记录在 now 时刻是否已过 ttl 天。
// 与 event.Drop / gate.Machine 的 >= 过期语义保持一致。
func Expired(anchor, now, ttl int) bool {
	return ttl > 0 && now-anchor >= ttl
}
