// Package zombie 做执行进程的僵尸判定与自动重派。
//
// 问题背景：执行进程假死（goroutine/主线程卡住）时，心跳协程仍可能照常
// 发送心跳。若调度器只看“有没有心跳”，就会把假死任务一直当作存活，
// 任务永远不会被重派。
//
// 本包的核心结论：可证明存活必须同时满足两个信号——
//
//	心跳新鲜（进程通道可达） 且 进度新鲜（任务确实在推进）
//
// 判定所需的最近心跳时间与最近进度时间都保存在队列任务记录上并持久化，
// 进程/调度器重启后仍可回查，不依赖内存态。
package zombie

import (
	"errors"
	"fmt"

	"gotask/internal/model"
)

// 任务状态。僵尸是一次判定结论，处置动作是把任务自动重派（回到新代次的
// running）；重派次数耗尽才转为 dead 终态。
const (
	StateQueued    = "queued"    // 已入队，等待派发
	StateRunning   = "running"   // 已被 worker 租约持有
	StateSucceeded = "succeeded" // 执行成功
	StateFailed    = "failed"    // 业务执行失败
	StateDead      = "dead"      // 自动重派次数耗尽，终止并等待人工介入
)

// 判定结论。
const (
	VerdictAlive   = "alive"   // 双信号均新鲜，可证明存活
	VerdictSuspect = "suspect" // 命中硬条件但连续确认轮数不足，暂不处置
	VerdictZombie  = "zombie"  // 连续多轮命中，判定僵尸并触发自动重派
	VerdictIdle    = "idle"    // 非 running 状态，不参与僵尸判定
)

// 僵尸判定的信号集合。
//
//	heartbeat  —— 信号一：最近心跳到达时间 Task.LastHeartbeatAt，证明“进程还能回话”。
//	progress   —— 信号二：最近进度时间 Task.LastProgressAt（配合单调递增的
//	              Task.ProgressSeq 检查点），证明“任务还在往前走”。
//	lease      —— 上下文信号：Task.State == running 且处于当前 Attempt 代次；
//	              重派会使 Attempt+1 并重置信号，旧代次的陈旧信号不得用于新代次。
//	streak     —— 上下文信号：Task.BadStreak 记录同一硬条件连续命中的扫描轮数，
//	              用于跨轮防抖确认，避免一次抖动误杀。
const (
	SigHeartbeat = "heartbeat"
	SigProgress  = "progress"
	SigLease     = "lease"
	SigStreak    = "streak"
)

// 命中原因码，写入判定结论与审计日志，便于回查。
const (
	// ReasonHBStale 心跳超过 HeartbeatTimeout 未到达：进程通道不可达（崩溃/断网）。
	ReasonHBStale = "heartbeat_stale"
	// ReasonProgressStall 进度超过 ProgressTimeout 未推进：心跳可能照常，
	// 但任务已假死——这是单心跳版漏掉的典型故障。
	ReasonProgressStall = "progress_stalled"
)

// 判定模式（两版摊开对照）。
type Mode int

const (
	// ModeSingleHeartbeat 单心跳版（现状基线）：只看心跳是否新鲜，
	// 完全不使用进度信号。心跳照发的假死任务会被误判为存活（漏判）。
	ModeSingleHeartbeat Mode = iota
	// ModeDualSignal 双信号版：心跳与进度任一硬超时即构成僵尸候选，
	// 二者同时新鲜才可证明存活；再经连续轮次确认后判定并自动重派。
	ModeDualSignal
)

// String 返回模式中文名。
func (m Mode) String() string {
	switch m {
	case ModeSingleHeartbeat:
		return "single-heartbeat"
	case ModeDualSignal:
		return "dual-signal"
	default:
		return fmt.Sprintf("mode(%d)", int(m))
	}
}

// 本包的哨兵错误。
var (
	ErrTaskNotFound  = errors.New("zombie: 任务不存在")
	ErrNotRunning    = errors.New("zombie: 任务不在 running 状态")
	ErrStaleProgress = errors.New("zombie: 进度序号回退")
)

// Policy 是僵尸判定阈值。时间单位与仓库其余包一致，均为整数秒。
type Policy struct {
	// HeartbeatTimeout 心跳硬超时：now-LastHeartbeatAt > 该值判心跳陈旧。
	// 默认 30 秒（worker 每 10 秒一跳，容忍连续 3 跳丢失）。
	HeartbeatTimeout int
	// ProgressTimeout 进度硬停滞：now-LastProgressAt > 该值判进度停滞。
	// 默认 90 秒（检查点间隔预期 ≤60 秒，留出余量，避免误杀长步骤）。
	ProgressTimeout int
	// ConfirmRounds 同一硬条件连续命中多少轮扫描才正式判定僵尸。
	// 默认 2：第一轮 suspect，第二轮仍命中才处置，过滤一次性抖动。
	ConfirmRounds int
	// MaxReassign 单个任务最多自动重派次数；达到后再判僵尸转 StateDead。
	// 默认 3，防止僵尸任务无限重派形成风暴（与 retry 预算理念一致）。
	MaxReassign int
	// ScanEvery 扫描间隔（秒），用于仿真节拍与调度器登记。
	ScanEvery int
}

// DefaultPolicy 返回经过语料核对的默认阈值。
func DefaultPolicy() Policy {
	return Policy{
		HeartbeatTimeout: 30,
		ProgressTimeout:  90,
		ConfirmRounds:    2,
		MaxReassign:      3,
		ScanEvery:        10,
	}
}

// Validate 校验阈值合法。
func (p Policy) Validate() error {
	if p.HeartbeatTimeout <= 0 || p.ProgressTimeout <= 0 || p.ConfirmRounds <= 0 || p.ScanEvery <= 0 {
		return fmt.Errorf("%w: 超时/确认轮数/扫描间隔必须为正", model.ErrBadOption)
	}
	if p.MaxReassign < 0 {
		return fmt.Errorf("%w: 最大重派次数不能为负", model.ErrBadOption)
	}
	return nil
}
