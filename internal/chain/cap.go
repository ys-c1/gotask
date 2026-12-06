package chain

import (
	"fmt"

	"gotask/internal/model"
)

// 链深上限核算结论。
//
// 数值由 internal/chain/study.go 的固定种子蒙特卡洛研究给出，
// 可用 `go run ./cmd/gotask chainsim` 复现，完整推导与核对见
// docs/chain-timeout.md。口径：每层服务时长指数分布（均值 μ=10s），
// 推荐参数为每层超时 τ≈p99=4.6μ（≈46s）、每段 5 层、每段最多 3 次尝试、
// 尾部=链末 40% 层、目标尾部执行率与成链率均 ≥99%。
const (
	// RecommendedDepthCap 是建议的生产链深硬上限：20 层。
	// 它等于现网已观测到的最长依赖链（必须能承载），在推荐参数下
	// N=20 的尾部执行率/整链成功率约 100%，P95 总耗时 ≈31u（≈309s）。
	RecommendedDepthCap = 20

	// MaxRecommendedDepth 是推荐参数下仍满足 C1/C2 且有裕量的可放宽上限：
	// N=24 实测尾率 100%、成链率 100%、P95 ≈35.4u（≈354s）。
	// 工程建议的链深上限取值范围即 [RecommendedDepthCap, MaxRecommendedDepth]。
	MaxRecommendedDepth = 24

	// TightBudgetDepthCap 是端到端 P95 预算收紧到 300s（D=30μ）时的上限
	// （蒙特卡洛时间上限 19 层）；此时应把硬上限设为 19。
	TightBudgetDepthCap = 19
)

// CheckDepthCap 校验链深是否落在给定硬上限内；cap<=0 表示不限制。
// 超限返回包装 model.ErrBadOption 的错误，便于上层统一判定参数非法。
func CheckDepthCap(depth, cap int) error {
	if cap <= 0 || depth <= cap {
		return nil
	}
	return fmt.Errorf("%w: 链深 %d 超过硬上限 %d（建议范围 %d–%d 层；P95≤300s 时取 %d）",
		model.ErrBadOption, depth, cap, RecommendedDepthCap, MaxRecommendedDepth, TightBudgetDepthCap)
}
