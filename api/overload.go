package api

import "gotask/internal/overload"

// 事件过载控制的对外门面：分级反压、切换阈值区间、价值感知丢弃与
// 可回放丢弃记录的完整实现见 internal/overload。
type (
	// OverloadConfig 是过载控制器参数（阈值区间 [SoftTicks, HardTicks]）。
	OverloadConfig = overload.Config
	// OverloadScenario 是一次可复现的事故场景。
	OverloadScenario = overload.Scenario
	// OverloadEvent 是队列事件（快照会写进丢弃记录）。
	OverloadEvent = overload.Event
	// OverloadSource 是上游源画像（声明是否可降速）。
	OverloadSource = overload.Source
	// DropRecord 是一条可回放的丢弃记录。
	DropRecord = overload.DropRecord
	// OverloadReport 是一次策略运行的结果。
	OverloadReport = overload.Report
	// OverloadAnalysis 是两版对照 + 扫描 + 两端核对的完整分析产物。
	OverloadAnalysis = overload.Analysis
	// SweepPoint 是阈值扫描的一个点。
	SweepPoint = overload.SweepPoint
	// EndpointCheck 是切换区间两端的代价差核对结果。
	EndpointCheck = overload.EndpointCheckResult
	// ReplayReport 是丢弃记录回放结论。
	ReplayReport = overload.ReplayReport
	// DropSink 是丢弃记录落盘目标。
	DropSink = overload.Sink
)

// 策略版本与枚举常量直接透出。
const (
	OverloadPolicyVersion = overload.PolicyVersion

	OverloadDropOnly     = overload.ModeDropOnly
	OverloadBackpressure = overload.ModeBackpressure
	ThrottleNone         = overload.ThrottleNone
	ThrottleRate         = overload.ThrottleRate
	OverloadValueLow     = overload.ValueLow
	OverloadValueMedium  = overload.ValueMedium
	OverloadValueHigh    = overload.ValueHigh

	DropReasonLegacyTail  = overload.ReasonLegacyTailDrop
	DropReasonValueEvict  = overload.ReasonValueEvict
	DropReasonUnthrottled = overload.ReasonUnthrottleable
	DropReasonBPTimeout   = overload.ReasonBPTimeout
	VerdictCorrect        = overload.VerdictCorrect
	VerdictMisDrop        = overload.VerdictMisDrop
)

// DefaultOverloadConfig 返回事故标准参数（Cap=20000，区间 [40,140] tick）。
func DefaultOverloadConfig() OverloadConfig { return overload.DefaultConfig() }

// IncidentScenario 返回 20000 积压 + 5000 窗口新到的确定性事故语料。
func IncidentScenario() *OverloadScenario { return overload.IncidentScenario() }

// RunOverload 用场景自带配置运行指定策略。
func RunOverload(sc *OverloadScenario, mode overload.Mode, sink DropSink) (*OverloadReport, error) {
	return overload.Run(sc, mode, sink)
}

// RunOverloadWithConfig 用给定阈值配置运行（扫参用）。
func RunOverloadWithConfig(sc *OverloadScenario, cfg OverloadConfig, mode overload.Mode, sink DropSink) (*OverloadReport, error) {
	return overload.RunWithConfig(sc, cfg, mode, sink)
}

// CompareOverload 用同一场景分别跑“只丢弃”与“先反压”两版。
func CompareOverload(sc *OverloadScenario, sinkBase, sinkBP DropSink) (base, bp *OverloadReport, err error) {
	return overload.Compare(sc, sinkBase, sinkBP)
}

// SweepOverloadHard 固定下沿扫描上沿阈值，返回单调的前沿点。
func SweepOverloadHard(sc *OverloadScenario, soft int, hardGrid []int) ([]SweepPoint, error) {
	return overload.SweepHard(sc, soft, hardGrid)
}

// CheckThresholdEndpoints 核对切换区间两端的误丢条数差与上游阻塞时长差。
func CheckThresholdEndpoints(sc *OverloadScenario, lo, hi int) (*EndpointCheck, error) {
	return overload.EndpointDelta(sc, lo, hi)
}

// RunOverloadAnalysis 跑完整核对并把报告/JSONL 写入 outDir。
func RunOverloadAnalysis(outDir string) (*OverloadAnalysis, error) {
	return overload.RunAnalysis(outDir)
}

// NewJSONLDropSink 建 append-only JSONL 丢弃日志。
func NewJSONLDropSink(path string) (*overload.JSONLSink, error) {
	return overload.NewJSONLSink(path)
}

// ReadDropRecords 从 JSONL 读回丢弃记录。
func ReadDropRecords(path string) ([]*DropRecord, error) {
	return overload.ReadJSONL(path)
}

// ReplayDropRecords 对丢弃记录做事后判定（correct/mis）。
func ReplayDropRecords(records []*DropRecord) *ReplayReport {
	return overload.Replay(records)
}

// SelectVictim 返回候选集合中最该丢弃的下标（过期优先、价值最低优先）。
func SelectVictim(candidates []OverloadEvent, now int) int {
	return overload.SelectVictim(candidates, now)
}
