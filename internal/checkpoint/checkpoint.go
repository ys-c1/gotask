// Package checkpoint 做中断恢复点的选择：健康状态、数据完整度与时效三重过滤，
// 两版选点策略的残缺/回退差值核对，以及按任务长度动态规划检查点密度。
package checkpoint

import "gotask/internal/model"

// Checkpoint 是一个恢复点快照。
type Checkpoint struct {
	ID           string
	At           int     // 落盘时刻
	Healthy      bool    // 健康状态：完成态且写入完整；中断留下的半成品为 false
	Completeness float64 // 数据完整度，取值 [0,1]，1 表示无缺段
	Steps        int     // 已覆盖的步骤数，用于估算回退耗时
}

// Valid 校验字段取值是否自洽。
func (c Checkpoint) Valid() bool {
	return c.At >= 0 && c.Steps >= 0 && c.Completeness >= 0 && c.Completeness <= 1
}

// Constraints 是恢复点的选择条件集合，三项必须同时满足。
type Constraints struct {
	MinCompleteness float64 // 数据完整度下限，低于此值视为缺段不可用
	MaxStaleness    int     // 时效窗口：now-At 的上限，<=0 表示不限制时效
}

// Eligible 判断恢复点是否可用：健康、完整度达标且足够新，缺一不可。
func Eligible(c Checkpoint, con Constraints, now int) bool {
	if !c.Valid() || con.MinCompleteness < 0 || con.MinCompleteness > 1 {
		return false
	}
	// 条件一：健康。未完成的半成品直接排除，不能只凭时间最近就选。
	if !c.Healthy {
		return false
	}
	// 条件二：数据完整度达标。健康但缺段的检查点同样不能用。
	if c.Completeness < con.MinCompleteness {
		return false
	}
	// 条件三：足够新。落在时效窗口内；未来时间戳按脏数据处理。
	if now < c.At {
		return false
	}
	if con.MaxStaleness > 0 && now-c.At > con.MaxStaleness {
		return false
	}
	return true
}

// Pick 在可用点中选时间最近的一个（越近回退越短）；无可用点返回 false。
func Pick(points []Checkpoint, con Constraints, now int) (Checkpoint, bool) {
	best := Checkpoint{}
	found := false
	for _, c := range points {
		if !Eligible(c, con, now) {
			continue
		}
		if !found || c.At > best.At {
			best, found = c, true
		}
	}
	return best, found
}

// PickNewest 只按时间取最近点，不做健康与完整度过滤，仅用于对照实验，生产恢复不要用。
func PickNewest(points []Checkpoint, now int) (Checkpoint, bool) {
	best := Checkpoint{}
	found := false
	for _, c := range points {
		if !c.Valid() || now < c.At {
			continue
		}
		if !found || c.At > best.At {
			best, found = c, true
		}
	}
	return best, found
}

// GapRatio 返回恢复点的数据残缺占比，取值 [0,1]。
func GapRatio(c Checkpoint) float64 { return 1 - c.Completeness }

// RollbackCost 估算从该点恢复的回退耗时：需要重放的步骤数 × 单步成本。
func RollbackCost(c Checkpoint, totalSteps, costPerStep int) int {
	redo := totalSteps - c.Steps
	if redo < 0 {
		redo = 0
	}
	if costPerStep < 0 {
		costPerStep = 0
	}
	return redo * costPerStep
}

// Result 是一种选点策略的核对结果。
type Result struct {
	Point    Checkpoint
	Found    bool
	Gap      float64 // 数据残缺占比
	Rollback int     // 回退耗时
}

// Comparison 摊开两种选点方式的差值，用来核对数据残缺与回退耗时的交换。
type Comparison struct {
	TimeOnly      Result  // 只看时间
	Safe          Result  // 健康 + 完整度 + 时效过滤
	GapReduction  float64 // 安全选点相对只看时间降低的残缺占比
	ExtraRollback int     // 安全选点相对只看时间多花的回退耗时
}

// Compare 对比「只看时间」与「按健康度筛」两版选点，给出残缺与回退的差值。
// 任一策略找不到点时差值保持零值，由对应 Result 的 Found 判定。
func Compare(points []Checkpoint, con Constraints, now, totalSteps, costPerStep int) Comparison {
	var cmp Comparison
	if p, ok := PickNewest(points, now); ok {
		cmp.TimeOnly = Result{
			Point:    p,
			Found:    true,
			Gap:      GapRatio(p),
			Rollback: RollbackCost(p, totalSteps, costPerStep),
		}
	}
	if p, ok := Pick(points, con, now); ok {
		cmp.Safe = Result{
			Point:    p,
			Found:    true,
			Gap:      GapRatio(p),
			Rollback: RollbackCost(p, totalSteps, costPerStep),
		}
	}
	if cmp.TimeOnly.Found && cmp.Safe.Found {
		cmp.GapReduction = cmp.TimeOnly.Gap - cmp.Safe.Gap
		cmp.ExtraRollback = cmp.Safe.Rollback - cmp.TimeOnly.Rollback
	}
	return cmp
}

// 任务长度分档阈值，单位为步骤数。
const (
	ShortTask = 20
	LongTask  = 100
)

// DensityPlan 是检查点密度规划。
type DensityPlan struct {
	Count    int // 检查点数量
	Interval int // 相邻检查点之间的步骤间隔
}

// Density 按任务长度动态定密度：任务越长间隔越短、检查点越密，回退才够短。
func Density(taskSteps, baseEvery int) (DensityPlan, error) {
	if taskSteps <= 0 || baseEvery <= 0 {
		return DensityPlan{}, model.ErrBadOption
	}
	every := baseEvery
	switch {
	case taskSteps >= LongTask:
		every = baseEvery / 2 // 长任务加密一倍
	case taskSteps >= ShortTask:
		every = baseEvery * 2 / 3 // 中等任务适度加密
	}
	if every < 1 {
		every = 1
	}
	count := (taskSteps + every - 1) / every
	return DensityPlan{Count: count, Interval: every}, nil
}

// Due 判断执行到 step（1 起算）时是否该落检查点；末步必落，保证收尾点可用。
func Due(step, total, interval int) bool {
	if step <= 0 || total <= 0 || interval <= 0 || step > total {
		return false
	}
	return step == total || step%interval == 0
}
