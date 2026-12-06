package chain

import (
	"context"
	"time"

	"gotask/internal/dag"
)

// NewDAGExecutor 把 *dag.Graph 适配为分段执行后端 SegmentExec。
//
// 每个段调用 Graph.RunNames：按全局拓扑序只执行该段 Names 中的步骤，
// 检查点 Done 中的步骤经 skip 跳过（已提交段不重跑）。
// layerTimeout>0 时，段内每一层拥有独立超时（分层超时策略的真实落地）；
// 传入的 ctx 可再叠加整链截止时间（旧版整链超时的兼容入口）。
func NewDAGExecutor(g *dag.Graph, layerTimeout time.Duration) SegmentExec {
	return func(ctx context.Context, seg Segment, skip map[string]bool) ([]string, error) {
		run, err := g.RunNames(ctx, seg.Names, layerTimeout, skip)
		if run == nil {
			return nil, err
		}
		return run.Done, err
	}
}
