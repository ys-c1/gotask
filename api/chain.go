package api

import (
	"time"

	"gotask/internal/chain"
	"gotask/internal/model"
)

// 深链超时分配对比与分段提交的对外入口。
type (
	ChainParams             = chain.Params
	ChainStudy              = chain.Study
	ChainSegment            = chain.Segment
	ChainCheckpoint         = chain.Checkpoint
	ChainStore              = chain.Store
	ChainProgress           = chain.Progress
	ChainOrchestrator       = chain.Orchestrator
	ChainOrchestratorConfig = chain.OrchestratorConfig
	ChainSegmentExec        = chain.SegmentExec
	ChainMemoryStore        = chain.MemoryStore
	ChainFileStore          = chain.FileStore
	ChainSegmentFailure     = chain.SegmentFailure
)

// ErrLayerTimeout 是层超时哨兵错误（与 model.ErrLayerTimeout 同一值）。
var ErrLayerTimeout = model.ErrLayerTimeout

// 链深上限核算结论（与 internal/chain/cap.go 同源）。
const (
	RecommendedChainDepthCap = chain.RecommendedDepthCap // 生产硬上限建议 20 层
	MaxRecommendedChainDepth = chain.MaxRecommendedDepth // 可放宽上限 24 层
	TightBudgetChainDepthCap = chain.TightBudgetDepthCap // P95≤300s 时取 19 层
)

// DefaultChainParams 返回对比研究默认参数。
func DefaultChainParams() ChainParams { return chain.DefaultParams() }

// RunChainStudy 执行整链/分层超时对比与链深上限核算。
func RunChainStudy(p ChainParams) *ChainStudy { return chain.RunStudy(p) }

// RenderChainReport 渲染 Markdown 报告。
func RenderChainReport(s *ChainStudy) string { return chain.RenderMarkdown(s) }

// PlanChainSegments 按段号切分拓扑序。
func PlanChainSegments(order []string, size int) ([]ChainSegment, error) {
	return chain.PlanSegments(order, size)
}

// NewChainMemoryStore 建内存检查点存储。
func NewChainMemoryStore() *ChainMemoryStore { return chain.NewMemoryStore() }

// NewChainFileStore 建文件检查点存储。
func NewChainFileStore(dir string) (*ChainFileStore, error) { return chain.NewFileStore(dir) }

// NewChainOrchestrator 建分段编排器。
func NewChainOrchestrator(cfg ChainOrchestratorConfig, order []string, store ChainStore, exec ChainSegmentExec) (*ChainOrchestrator, error) {
	return chain.NewOrchestrator(cfg, order, store, exec)
}

// NewDAGSegmentExec 把 DAG 图适配为段执行后端；layerTimeout>0 启用每层独立超时。
func NewDAGSegmentExec(g *Graph, layerTimeout time.Duration) ChainSegmentExec {
	return chain.NewDAGExecutor(g, layerTimeout)
}
