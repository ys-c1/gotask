package zombie

// RawReasons 返回该模式下本轮命中的硬条件原因码（不做连续确认）。
//
// 单心跳版只承认心跳信号：心跳超时即候选，进度信号根本不接入——
// 因此“心跳照发、进度停滞”的假死任务返回空原因，被判定存活。
//
// 双信号版承认两个独立信号：心跳陈旧（进程不可达）或进度停滞
// （任务不推进）任一成立即为僵尸候选；其逆命题即
// “心跳新鲜 且 进度新鲜 ⇒ 可证明存活”。
func RawReasons(mode Mode, t *Task, now int, p Policy) []string {
	if t == nil || t.State != StateRunning {
		return nil
	}
	var reasons []string
	if now-t.LastHeartbeatAt > p.HeartbeatTimeout {
		reasons = append(reasons, ReasonHBStale)
	}
	if mode == ModeDualSignal && now-t.LastProgressAt > p.ProgressTimeout {
		reasons = append(reasons, ReasonProgressStall)
	}
	return reasons
}

// Detect 对单个任务做一轮判定。t.BadStreak 应由扫描方在调用前完成
// “命中则 +1、未命中则清零”的状态推进（见 Registry.Scan）；
// 批量核对时语料行可直接携带已汇总的连续轮数。
//
// 结论流转：
//   - 非 running                         -> idle
//   - 无硬条件命中                        -> alive（双信号版下即两信号皆新鲜）
//   - 命中且 BadStreak < ConfirmRounds   -> suspect（观察，不处置）
//   - 命中且 BadStreak >= ConfirmRounds  -> zombie（调用方必须自动重派）
func Detect(mode Mode, t *Task, now int, p Policy) Verdict {
	v := Verdict{TaskID: t.ID, Mode: mode, Signals: SignalsOf(t, now, p)}
	if t.State != StateRunning {
		v.Kind = VerdictIdle
		return v
	}
	reasons := RawReasons(mode, t, now, p)
	v.Reasons = reasons
	if len(reasons) == 0 {
		v.Kind = VerdictAlive
		return v
	}
	if t.BadStreak >= p.ConfirmRounds {
		v.Kind = VerdictZombie
		v.Confirmed = true
		return v
	}
	v.Kind = VerdictSuspect
	return v
}

// ProvablyAlive 是双信号版的存活充要判据（同一执行代次内）：
// 心跳与进度都在各自窗口内新鲜。供需要显式表达“可证明存活”的调用方使用。
func ProvablyAlive(t *Task, now int, p Policy) bool {
	if t == nil || t.State != StateRunning {
		return false
	}
	s := SignalsOf(t, now, p)
	return s.HeartbeatFresh && s.ProgressFresh
}
