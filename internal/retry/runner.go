package retry

// Outcome 是一次重试编排的终态。
type Outcome string

const (
	// OutcomeSuccess 某次尝试成功。
	OutcomeSuccess Outcome = "success"
	// OutcomeExhausted 退避次数用完，任务仍失败（正常重试耗尽）。
	OutcomeExhausted Outcome = "exhausted"
	// OutcomeNonRetryable 遇到不可重试错误，立即终止。
	OutcomeNonRetryable Outcome = "non_retryable"
	// OutcomeBudgetCancelled 时间预算到点，下一次重试被取消；
	// 若取消前刚完成一段退避，则记一次“白等”。
	OutcomeBudgetCancelled Outcome = "budget_cancelled"
)

// EventKind 标识轨迹事件类型。
type EventKind string

const (
	EventAttemptStart     EventKind = "attempt_start"
	EventAttemptDone      EventKind = "attempt_done"
	EventBackoff          EventKind = "backoff"
	EventBackoffTruncated EventKind = "backoff_truncated" // 等待途中预算到点，只等了一部分
	EventBackoffWasted    EventKind = "backoff_wasted"    // 等满后预算耗尽，下一次重试取消
	EventSuccess          EventKind = "success"
	EventExhausted        EventKind = "exhausted"
	EventBudgetCancel     EventKind = "budget_cancel"
)

// Event 是一次重试过程中的一个可观测事件（时间均为所用时钟的毫秒读数）。
type Event struct {
	Kind            EventKind `json:"kind"`
	Attempt         int       `json:"attempt"`
	AtMS            int64     `json:"atMS"`
	DelayMS         int       `json:"delayMS"`
	WaitedMS        int64     `json:"waitedMS"`
	ExecMS          int64     `json:"execMS"`
	BudgetRemaining int64     `json:"budgetRemainingMS"`
	Err             string    `json:"err,omitempty"`
}

// TaskFunc 是被重试的任务：attempt 从 0 起，返回 nil 表示成功。
// 执行耗时由 Runner 用 Clock 围绕调用测量；仿真任务可在闭包内推进 FakeClock。
type TaskFunc func(attempt int) error

// RunnerConfig 是重试执行器参数。
type RunnerConfig struct {
	// RetryTimes 退避次数（即最多重试次数）；总尝试数 = RetryTimes+1。
	RetryTimes int
	// BaseMS 首次退避基数（毫秒）。
	BaseMS int
	// Factor 指数倍率，<=0 按 2。
	Factor int
	// CapMS 固定退避上限（毫秒）；CapProvider 非空时按次覆盖。
	CapMS int
	// BudgetMS 时间预算（毫秒）；<=0 表示不启用时间预算。
	BudgetMS int64
	// Mode 计时口径。
	Mode AccountMode
	// Recoverable 判定错误是否可重试；nil 表示所有错误都可重试。
	Recoverable Recoverable
	// Clock 时间源；nil 用 RealClock。
	Clock Clock
	// CapProvider 自适应退避上限；nil 用固定 CapMS。
	CapProvider CapProvider
	// OnEvent 可选事件回调（每条事件都会调用）。
	OnEvent func(Event)
}

// Result 是一次重试编排的结果与计量。
type Result struct {
	Outcome          Outcome
	SucceededAttempt int // 成功的尝试下标，未成功为 -1
	CancelledAttempt int // 被预算取消的尝试下标，无则 -1
	Attempts         int // 实际执行的尝试次数
	WastedWaits      int // 白等事件数（退避已付出、对应的重试却被预算取消）
	WastedWaitMS     int64
	ExecMS           int64
	WaitMS           int64
	EndAtMS          int64
	LastErr          error
	Budget           *TimeBudget
	Events           []Event
}

// Run 按配置执行“失败 → 指数退避 → 重试”循环。
//
// 两种预算口径走同一条循环，差异只在退避与预算的交互：
//   - ModeWall：退避等待扣减墙钟预算；预算会在等待途中或等满时到点，
//     到点后下一次重试取消，刚付出的退避记为白等；
//   - ModeExecOnly：只有执行耗时扣预算，退避完整等待、不被预算截断。
func Run(cfg RunnerConfig, task TaskFunc) *Result {
	if cfg.Factor <= 0 {
		cfg.Factor = 2
	}
	clk := cfg.Clock
	if clk == nil {
		clk = RealClock{}
	}
	res := &Result{SucceededAttempt: -1, CancelledAttempt: -1}
	var budget *TimeBudget
	if cfg.BudgetMS > 0 {
		budget = NewTimeBudget(cfg.BudgetMS, cfg.Mode)
	}
	res.Budget = budget
	emit := func(e Event) {
		res.Events = append(res.Events, e)
		if cfg.OnEvent != nil {
			cfg.OnEvent(e)
		}
	}

	for attempt := 0; attempt <= cfg.RetryTimes; attempt++ {
		// 尝试前闸门：预算已到点（例如上一次执行超支），本次重试取消。
		if budget != nil && budget.Exhausted() && attempt > 0 {
			res.Outcome = OutcomeBudgetCancelled
			res.CancelledAttempt = attempt
			res.EndAtMS = clk.Now()
			emit(Event{Kind: EventBudgetCancel, Attempt: attempt, AtMS: clk.Now(),
				BudgetRemaining: budget.RemainingMS()})
			return res
		}

		emit(Event{Kind: EventAttemptStart, Attempt: attempt, AtMS: clk.Now()})
		start := clk.Now()
		err := task(attempt)
		execMS := clk.Now() - start
		if execMS < 0 {
			execMS = 0
		}
		if budget != nil {
			budget.ChargeExec(execMS)
		}
		res.ExecMS += execMS
		res.Attempts++
		res.LastErr = err
		errText := ""
		if err != nil {
			errText = err.Error()
		}
		emit(Event{Kind: EventAttemptDone, Attempt: attempt, AtMS: clk.Now(),
			ExecMS: execMS, BudgetRemaining: remaining(budget), Err: errText})

		if err == nil {
			res.Outcome = OutcomeSuccess
			res.SucceededAttempt = attempt
			res.EndAtMS = clk.Now()
			emit(Event{Kind: EventSuccess, Attempt: attempt, AtMS: clk.Now()})
			return res
		}
		if cfg.Recoverable != nil && !cfg.Recoverable(err) {
			res.Outcome = OutcomeNonRetryable
			res.EndAtMS = clk.Now()
			return res
		}
		if attempt == cfg.RetryTimes {
			res.Outcome = OutcomeExhausted
			res.EndAtMS = clk.Now()
			emit(Event{Kind: EventExhausted, Attempt: attempt, AtMS: clk.Now()})
			return res
		}

		// 本次退避上限：自适应提供者可按当前队列繁忙度逐次调整。
		capMS := cfg.CapMS
		if cfg.CapProvider != nil {
			capMS = cfg.CapProvider(attempt)
		}
		planned := int64(DelayAt(attempt, cfg.BaseMS, cfg.Factor, capMS))
		if planned < 0 {
			planned = 0
		}

		if budget != nil && cfg.Mode == ModeWall {
			rem := budget.RemainingMS()
			switch {
			case rem <= 0:
				// 还没开始等，预算已空：下一次重试取消，本段没有新的等待付出。
				res.Outcome = OutcomeBudgetCancelled
				res.CancelledAttempt = attempt + 1
				res.EndAtMS = clk.Now()
				emit(Event{Kind: EventBudgetCancel, Attempt: attempt + 1, AtMS: clk.Now(),
					BudgetRemaining: 0})
				return res
			case rem < planned:
				// 预算在这段等待的途中到点：只等到预算边界，随后重试取消。
				// 这正是“第三次退避要等八秒，等到第七秒预算到点”的轨迹。
				w := rem
				clk.Sleep(w)
				budget.ChargeWait(w)
				res.WaitMS += w
				res.WastedWaits++
				res.WastedWaitMS += w
				res.Outcome = OutcomeBudgetCancelled
				res.CancelledAttempt = attempt + 1
				res.EndAtMS = clk.Now()
				emit(Event{Kind: EventBackoffTruncated, Attempt: attempt, AtMS: clk.Now(),
					DelayMS: int(planned), WaitedMS: w, BudgetRemaining: 0})
				return res
			default:
				// rem >= planned：等满整段。
				clk.Sleep(planned)
				budget.ChargeWait(planned)
				res.WaitMS += planned
				emit(Event{Kind: EventBackoff, Attempt: attempt, AtMS: clk.Now(),
					DelayMS: int(planned), WaitedMS: planned, BudgetRemaining: budget.RemainingMS()})
				if budget.Exhausted() {
					// 等满恰好耗尽墙钟预算：下一次重试必被取消，这段等待白付。
					res.WastedWaits++
					res.WastedWaitMS += planned
					res.Outcome = OutcomeBudgetCancelled
					res.CancelledAttempt = attempt + 1
					res.EndAtMS = clk.Now()
					emit(Event{Kind: EventBackoffWasted, Attempt: attempt, AtMS: clk.Now(),
						DelayMS: int(planned), WaitedMS: planned})
					return res
				}
			}
			continue
		}

		// ModeExecOnly（或未启用预算）：退避完整等待；等待只累计观测，不扣执行预算。
		clk.Sleep(planned)
		if budget != nil {
			budget.ChargeWait(planned)
		}
		res.WaitMS += planned
		emit(Event{Kind: EventBackoff, Attempt: attempt, AtMS: clk.Now(),
			DelayMS: int(planned), WaitedMS: planned, BudgetRemaining: remaining(budget)})

		// 执行口径下，若本次失败执行已把执行预算用尽，下一次尝试不再允许；
		// 刚完成的退避换不来重试，记白等（配对不当时才会发生，由搭配区间排除）。
		if budget != nil && cfg.Mode == ModeExecOnly && budget.Exhausted() {
			res.WastedWaits++
			res.WastedWaitMS += planned
			res.Outcome = OutcomeBudgetCancelled
			res.CancelledAttempt = attempt + 1
			res.EndAtMS = clk.Now()
			emit(Event{Kind: EventBackoffWasted, Attempt: attempt, AtMS: clk.Now(),
				DelayMS: int(planned), WaitedMS: planned})
			return res
		}
	}

	res.Outcome = OutcomeExhausted
	res.EndAtMS = clk.Now()
	return res
}

func remaining(b *TimeBudget) int64 {
	if b == nil {
		return -1
	}
	return b.RemainingMS()
}
