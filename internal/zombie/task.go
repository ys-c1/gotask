package zombie

// Task 是队列中的一个任务记录，也是僵尸判定所需信号的持久化载体。
//
// 队列里的每条任务都必须自带最后心跳时间与最后进度时间：调度器重启后
// 从持久化存储加载这些字段即可判定，不需要依赖任何进程内内存状态。
type Task struct {
	ID string `json:"id"`
	// State 见 State* 常量；只有 StateRunning 参与僵尸判定。
	State string `json:"state"`
	// Attempt 是当前执行代次，首次派发为 1；每次自动重派 +1。
	// 重派会重置全部信号时间，旧代次的心跳/进度不得再用于新代次判定。
	Attempt int `json:"attempt"`
	// Worker 是当前持有租约的 worker 标识。
	Worker string `json:"worker"`
	// CreatedAt 入队时间（秒）。
	CreatedAt int `json:"created_at"`
	// DispatchedAt 当前代次派发时间（秒），派发时同时初始化两个信号时间。
	DispatchedAt int `json:"dispatched_at"`
	// LastHeartbeatAt 最近一次心跳到达时间（秒），信号一，持久化。
	LastHeartbeatAt int `json:"last_heartbeat_at"`
	// LastProgressAt 最近一次任务进度时间（秒），信号二，持久化；
	// 重启后僵尸判定直接回查该字段。
	LastProgressAt int `json:"last_progress_at"`
	// ProgressSeq 单调递增的进度/检查点序号，用于佐证进度信号真实推进。
	ProgressSeq int `json:"progress_seq"`
	// Reassigns 已经自动重派的次数。
	Reassigns int `json:"reassigns"`
	// BadStreak 同一硬条件连续命中的扫描轮数；每轮扫描更新并持久化，
	// 重启后确认进度不丢失。
	BadStreak int `json:"bad_streak"`
	// LastReasons 最近一轮命中的原因码。
	LastReasons []string `json:"last_reasons,omitempty"`
	// UpdatedAt 记录最近一次落盘更新时间（秒）。
	UpdatedAt int `json:"updated_at"`
}

// HBAge 返回心跳年龄（秒）；时间倒拨或未上报时按 0 兜底由调用方解释。
func (t *Task) HBAge(now int) int {
	if now < t.LastHeartbeatAt {
		return 0
	}
	return now - t.LastHeartbeatAt
}

// PGAge 返回进度年龄（秒）。
func (t *Task) PGAge(now int) int {
	if now < t.LastProgressAt {
		return 0
	}
	return now - t.LastProgressAt
}

// SignalSnapshot 是一次判定时刻的信号取值与新鲜度，可直接回查/展示。
type SignalSnapshot struct {
	Now            int  `json:"now"`
	Running        bool `json:"running"`
	HeartbeatAt    int  `json:"heartbeat_at"`
	ProgressAt     int  `json:"progress_at"`
	HeartbeatAge   int  `json:"heartbeat_age"`
	ProgressAge    int  `json:"progress_age"`
	HeartbeatFresh bool `json:"heartbeat_fresh"`
	ProgressFresh  bool `json:"progress_fresh"`
	ProgressSeq    int  `json:"progress_seq"`
	BadStreak      int  `json:"bad_streak"`
}

// SignalsOf 提取任务在 now 时刻的信号快照。
func SignalsOf(t *Task, now int, p Policy) SignalSnapshot {
	hbAge := t.HBAge(now)
	pgAge := t.PGAge(now)
	return SignalSnapshot{
		Now:            now,
		Running:        t.State == StateRunning,
		HeartbeatAt:    t.LastHeartbeatAt,
		ProgressAt:     t.LastProgressAt,
		HeartbeatAge:   hbAge,
		ProgressAge:    pgAge,
		HeartbeatFresh: hbAge <= p.HeartbeatTimeout,
		ProgressFresh:  pgAge <= p.ProgressTimeout,
		ProgressSeq:    t.ProgressSeq,
		BadStreak:      t.BadStreak,
	}
}

// Verdict 是一轮判定的结论。
type Verdict struct {
	TaskID  string         `json:"task_id"`
	Mode    Mode           `json:"mode"`
	Kind    string         `json:"kind"`
	Reasons []string       `json:"reasons,omitempty"`
	Signals SignalSnapshot `json:"signals"`
	// Confirmed 表示是否已达到连续确认轮数（Kind==VerdictZombie 时为 true）。
	Confirmed bool `json:"confirmed"`
}

// IsZombie 便捷判断。
func (v Verdict) IsZombie() bool { return v.Kind == VerdictZombie }
