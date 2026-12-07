package retry

// AccountMode 决定时间预算把哪些时间计入。
type AccountMode int

const (
	// ModeExecOnly 是正确口径：预算只扣减任务“执行”耗时，
	// 指数退避的等待时间不占用预算。预算约束的是实际干活的时间，
	// 等待是为了等下游恢复，不应消耗执行预算。
	ModeExecOnly AccountMode = iota

	// ModeWall 是现状口径（有缺陷）：预算是一条墙钟截止线，
	// 执行耗时与退避等待都计入。退避一长，等待本身就会把预算吃光，
	// 导致“白等一段后退避、下一次重试被取消”。
	ModeWall
)

// String 返回机器可读的口径名。
func (m AccountMode) String() string {
	switch m {
	case ModeExecOnly:
		return "exec-only"
	case ModeWall:
		return "wall-includes-wait"
	default:
		return "unknown"
	}
}

// Label 返回中文口径名，用于报告与日志。
func (m AccountMode) Label() string {
	switch m {
	case ModeExecOnly:
		return "执行计时（等待不计预算）"
	case ModeWall:
		return "墙钟计时（退避等待计入预算）"
	default:
		return "未知口径"
	}
}

// TimeBudget 是毫秒级时间预算计数器。
//
// 两版计时共用同一套累计字段，差别只在 ChargedMS 是否把 WaitMS 算进去：
//   - ModeExecOnly：ChargedMS = ExecMS；
//   - ModeWall：    ChargedMS = ExecMS + WaitMS。
//
// 这样“两版摊开”时，除口径外的一切（退避序列、任务脚本、时钟）完全相同，
// 差异可以干净地归因于计时口径。
type TimeBudget struct {
	// LimitMS 预算上限（毫秒）。
	LimitMS int64
	// Mode 记账口径。
	Mode AccountMode

	// ExecMS 累计执行耗时（所有实际尝试）。
	ExecMS int64
	// WaitMS 累计退避等待（按实际等待记；被预算截断时记截断值）。
	WaitMS int64
}

// NewTimeBudget 建时间预算。
func NewTimeBudget(limitMS int64, mode AccountMode) *TimeBudget {
	if limitMS < 0 {
		limitMS = 0
	}
	return &TimeBudget{LimitMS: limitMS, Mode: mode}
}

// ChargeExec 记一次执行耗时。
func (b *TimeBudget) ChargeExec(ms int64) {
	if ms > 0 {
		b.ExecMS += ms
	}
}

// ChargeWait 记一段退避等待的实际时长。
func (b *TimeBudget) ChargeWait(ms int64) {
	if ms > 0 {
		b.WaitMS += ms
	}
}

// ChargedMS 返回按当前口径计入预算的时间。
func (b *TimeBudget) ChargedMS() int64 {
	if b.Mode == ModeWall {
		return b.ExecMS + b.WaitMS
	}
	return b.ExecMS
}

// RemainingMS 返回预算剩余（不为负）。
func (b *TimeBudget) RemainingMS() int64 {
	r := b.LimitMS - b.ChargedMS()
	if r < 0 {
		return 0
	}
	return r
}

// Exhausted 表示预算是否已到点。
func (b *TimeBudget) Exhausted() bool { return b.ChargedMS() >= b.LimitMS }

// OverflowMS 返回超出预算的量（未超为 0）。
func (b *TimeBudget) OverflowMS() int64 {
	o := b.ChargedMS() - b.LimitMS
	if o < 0 {
		return 0
	}
	return o
}
