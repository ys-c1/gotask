// Package heartbeat 解决长任务的心跳摘除问题：
//
//   - 心跳按固定间隔 h 上报，间隔必须大于单步最长耗时 Smax，否则最长
//     一步会阻塞同一执行循环里的心跳上报，任务还在跑就被摘除；
//   - 摘除时限由“租约 + 一次续期宽限”组成，网络抖动只触发宽限而不是
//     立即误杀；
//   - 每条心跳携带任务编号与租约纪元（Epoch），执行者变更（重派）时
//     纪元 +1，旧执行者的迟到心跳一律按陈旧心跳拒绝（fencing）；
//   - 应用心跳与传输层连接状态分路上报：连接断 = 网络问题，连接在而
//     心跳停 = 进程/单步卡住，摘除归因由此可分。
//
// 包内全部为纯逻辑、整数逻辑时钟、单 goroutine 串行驱动，与仓库其它
// 小包（event/quota/gate）风格一致，便于用确定性情景核对次数。
package heartbeat

import (
	"fmt"

	"gotask/internal/model"
)

// 协议/状态取值。
const (
	// StateLeased 租约有效，心跳新鲜。
	StateLeased = "leased"
	// StateSuspect 租约到期，已进入摘除前的一次续期宽限。
	StateSuspect = "suspect"
	// StateEvicted 宽限内仍无有效续期，已摘除。
	StateEvicted = "evicted"
)

// 事件类型。
const (
	EvAssign      = "assign"       // 首次派发建立租约
	EvSuspect     = "suspect"      // 租约到期，给出续期机会
	EvRenewed     = "renewed"      // 宽限内心跳续期成功
	EvEvict       = "evict"        // 宽限耗尽，摘除
	EvReassign    = "reassign"     // 执行者变更，纪元递增
	EvStaleBeat   = "stale_beat"   // 旧任务/旧纪元/已摘除租约的心跳被拒
	EvUnknownTask = "unknown_task" // 心跳带了不存在的任务编号
	EvConnUp      = "conn_up"      // 连接分路：连通
	EvConnDown    = "conn_down"    // 连接分路：断开
)

// 摘除归因（用两条分路信号合成，绝不只凭连接状态摘除）。
const (
	ReasonNetwork = "network" // 连接分路已断：网络断开/分区
	ReasonStalled = "stalled" // 连接分路仍通但心跳停：进程卡住/单步超长
)

// Canonical 核对场景的默认参数：时间单位为抽象 tick（可按 1 tick = 1 秒 理解）。
const (
	DefaultMaxStep        = 10 // Smax：单步最长耗时
	DefaultDetectSLA      = 45 // D：末次有效心跳到摘除的发现上限
	DefaultLeaseIntervals = 2  // 租约覆盖 2 个间隔（容忍一次心跳丢失）
	DefaultGraceIntervals = 1  // 摘除前再给 1 个间隔的续期机会
	DefaultInterval       = 12 // 推荐上报间隔：贴下界留 2 tick 余量
)

// 哨兵错误。
var (
	// ErrStaleEpoch 心跳纪元/执行者与当前租约不一致：执行者已变更，旧心跳失效。
	ErrStaleEpoch = fmt.Errorf("陈旧心跳：执行者已变更，旧心跳必须失效")
	// ErrUnknownTask 心跳携带的任务编号在调度侧没有租约。
	ErrUnknownTask = fmt.Errorf("未知任务编号")
	// ErrLeaseEvicted 租约已摘除，迟到心跳不能复活租约。
	ErrLeaseEvicted = fmt.Errorf("租约已摘除")
	// ErrEmptyRange 由自洽性参数推出的可行间隔区间为空。
	ErrEmptyRange = fmt.Errorf("心跳间隔可行区间为空：请放宽发现上限或缩短租约倍数")
)

// Beat 是执行者上报的一次应用层心跳。
//
// TaskID 是任务编号（必填）：调度侧按任务而非按连接路由心跳；
// Epoch 是租约纪元，首次派发为 1，每次执行者变更 +1，旧纪元心跳被拒；
// At 与 Tracker.Tick 使用同一整数逻辑时钟（仿真中取调度侧到达时刻）。
type Beat struct {
	TaskID   string
	Executor string
	Epoch    int64
	At       int
}

// ConnState 是传输层连接分路的状态快照，与应用心跳相互独立。
type ConnState struct {
	Executor string
	Up       bool
	At       int
}

// Config 是心跳机制的全部可调参数。
type Config struct {
	// Interval 心跳固定上报间隔 h（tick）。
	Interval int
	// MaxStep 单步最长耗时 Smax（tick）。
	MaxStep int
	// DetectSLA 发现上限 D：末次有效心跳到完成摘除不得超过它。
	DetectSLA int
	// LeaseIntervals 租约时长 = LeaseIntervals * h。
	LeaseIntervals int
	// GraceIntervals 摘除前的续期宽限 = GraceIntervals * h；
	// 规范设计取 1，即“给一次续期机会”；对照基线可设 0（无宽限）。
	GraceIntervals int
}

// DefaultConfig 返回 Canonical 场景配置，Interval 取推荐值 12。
func DefaultConfig() Config {
	return Config{
		Interval:       DefaultInterval,
		MaxStep:        DefaultMaxStep,
		DetectSLA:      DefaultDetectSLA,
		LeaseIntervals: DefaultLeaseIntervals,
		GraceIntervals: DefaultGraceIntervals,
	}
}

// sizingOK 只校验区间推导依赖的尺寸参数（与尚未选定的 h 无关）。
func (c Config) sizingOK() error {
	if c.MaxStep <= 0 || c.DetectSLA <= 0 {
		return fmt.Errorf("%w: MaxStep 与 DetectSLA 必须为正", model.ErrBadOption)
	}
	if c.LeaseIntervals <= 0 || c.GraceIntervals < 0 {
		return fmt.Errorf("%w: LeaseIntervals 必须为正、GraceIntervals 不得为负", model.ErrBadOption)
	}
	return nil
}

// Validate 校验完整配置（含已选定的间隔 h）。
func (c Config) Validate() error {
	if err := c.sizingOK(); err != nil {
		return err
	}
	if c.Interval <= 0 {
		return fmt.Errorf("%w: Interval 必须为正", model.ErrBadOption)
	}
	return nil
}

// EvictIntervals 返回从末次有效心跳到摘除总共跨越的间隔数 K
// （租约倍数 + 续期宽限倍数）。
func (c Config) EvictIntervals() int { return c.LeaseIntervals + c.GraceIntervals }

// LeaseDur 返回租约时长。
func (c Config) LeaseDur() int { return c.LeaseIntervals * c.Interval }

// GraceDur 返回续期宽限时长。
func (c Config) GraceDur() int { return c.GraceIntervals * c.Interval }

// EvictAfter 返回摘除时限 T = K*h：末次有效心跳后最迟此时刻摘除。
func (c Config) EvictAfter() int { return c.EvictIntervals() * c.Interval }

// Bounds 给出心跳间隔 h 的可行整数区间 [Min, Max]。
//
// 下界（防误摘，画在同一条时间轴上证明）：心跳上报与单步执行共用
// 执行者的推进循环，一个最长单步会阻塞心跳通道 Smax 个 tick；要让
// 任意单步都短于一个心跳间隔窗口、使心跳边界永不落在最长步内部，
// 必须有 h > Smax。整数 tick 下 Min = Smax + 1。
//
// 上界（防延迟发现）：真正死亡/断连后，调度侧最迟在 T = K*h 时摘除
// 并换执行者；发现时限要求 T <= DetectSLA，故 Max = floor(DetectSLA/K)。
//
// 区间为空说明 Smax 太大或 SLA 太紧，应先改尺寸参数而不是硬凑 h。
func (c Config) Bounds() (min, max int, err error) {
	if err := c.sizingOK(); err != nil {
		return 0, 0, err
	}
	min = c.MaxStep + 1
	max = c.DetectSLA / c.EvictIntervals()
	if min > max {
		return min, max, fmt.Errorf("%w: h > %d 与 K*h <= %d 无交集（K=%d）",
			ErrEmptyRange, c.MaxStep, c.DetectSLA, c.EvictIntervals())
	}
	return min, max, nil
}

// InRange 报告 h 是否落在可行闭区间内。
func (c Config) InRange(h int) bool {
	min, max, err := c.Bounds()
	if err != nil {
		return false
	}
	return h >= min && h <= max
}

// Recommend 返回区间内的工程推荐值：在严格下界之上留约半个区间的余量，
// 不贴数学边界（边界处叠加相位最坏对齐与丢包会失去裕度）。
func (c Config) Recommend() (int, error) {
	min, max, err := c.Bounds()
	if err != nil {
		return 0, err
	}
	return min + (max-min+1)/2, nil
}
