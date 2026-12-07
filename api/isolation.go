package api

import "gotask/internal/isolation"

// 隔离/回填时间窗口对照的类型别名，对外统一从 api 包访问。
type (
	IsolationTier        = isolation.Tier
	IsolationPolicy      = isolation.Policy
	IsolationConfig      = isolation.Config
	IsolationParams      = isolation.Params
	IsolationTableSpec   = isolation.TableSpec
	IsolationWrite       = isolation.Write
	IsolationResult      = isolation.Result
	IsolationReport      = isolation.Report
	IsolationGrid        = isolation.Grid
	IsolationSweepResult = isolation.SweepResult
	IsolationAvoidWindow = isolation.AvoidWindow
	IsolationMode        = isolation.Mode
	IsolationWindowRow   = isolation.WindowRow
	IsolationGridRow     = isolation.GridRow
	IsolationJitterPoint = isolation.JitterPoint
)

// 隔离模式常量。
const (
	IsolationUnisolated  = isolation.ModeUnisolated
	IsolationIsolated    = isolation.ModeIsolated
	IsolationWindowOnly  = isolation.ModeWindowOnly
	IsolationQueueOnly   = isolation.ModeQueueOnly
	IsolationFlow        = isolation.TierFlow
	IsolationSummaryTier = isolation.TierSummary
)

// IsolationDefaultConfig 返回按表名分级的默认隔离配置。
func IsolationDefaultConfig() *IsolationConfig { return isolation.DefaultConfig() }

// IsolationNewConfig 按策略列表与兜底策略构造配置。
func IsolationNewConfig(policies []IsolationPolicy, fallback IsolationPolicy) (*IsolationConfig, error) {
	return isolation.NewConfig(policies, fallback)
}

// IsolationCanonicalParams 返回事故标定的基准 workload 参数。
func IsolationCanonicalParams(seed int64) IsolationParams { return isolation.CanonicalParams(seed) }

// IsolationRun 跑一次两版对照仿真。
func IsolationRun(p IsolationParams, cfg *IsolationConfig) (*IsolationResult, error) {
	return isolation.Run(p, cfg)
}

// IsolationDefaultGrid 返回默认扫描网格。
func IsolationDefaultGrid() IsolationGrid { return isolation.DefaultGrid() }

// IsolationQuickGrid 返回快速扫描网格。
func IsolationQuickGrid() IsolationGrid { return isolation.QuickGrid() }

// IsolationBuildReport 构建完整对照报告（标定复现 + 四模式 + 扫描 + 推荐复核）。
func IsolationBuildReport(seed int64, grid IsolationGrid) *IsolationReport {
	return isolation.BuildReport(seed, grid)
}

// IsolationWriteReports 写出 JSON 与 Markdown 报告。
func IsolationWriteReports(dir string, r *IsolationReport) (mdPath, jsonPath string, err error) {
	return isolation.WriteReports(dir, r)
}

// IsolationClock 把相对锚点 T0 的秒偏移渲染为 HH:MM:SS（UTC+8 示例锚点）。
func IsolationClock(relSec int) string { return isolation.Clock(relSec) }
