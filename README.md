# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、事件匹配与配额。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿；`RunNames` 支持段子集执行与每层独立超时
- `internal/chain/` 深链超时分配对比（整链一次 vs 每层独立 vs 分层+分段续跑）、链深上限核算、段号规划与检查点续跑
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额与借调回收
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask chainsim            # 两版超时对比 + 链深上限核算（Markdown 报告）
go run ./cmd/gotask chainsim -out docs/chain-timeout.md
go run ./cmd/gotask segdemo             # 20 层链分 4 段，第 3 段失败后从检查点续跑
```

## 深链超时与分段提交

事故口径：依赖链最长 20 层，整链一个超时预算 `B=12μ`（由第 12 层截断反推），
第 13–20 层从未执行，尾部未执行占比 `8/20 = 40%`。仿真（固定种子、可复现）证明：

- **整链超时**的预算从第 1 层累计消耗，只能覆盖约 12 层；N>12 时第 13 层起结构性饿死，
  未执行占比 `(N−12)/N`：20 层 40%、24 层 50%、30 层 60%。
- **每层独立超时**让每层都有完整切片，尾部不再被累计预算饥饿；朴素 fail-stop 仍受
  单层超时概率连乘约束，因此叠加**分段提交**：每段 5 层、段号从 1 连续编号、
  段成功即写检查点；段失败按尝试次数重跑该段，耗尽则检查点停在上一已提交段，
  `Orchestrator.Resume` 用同一 Store 从失败段续跑，已提交段经 skip 不重跑。
- 推荐参数（τ≈p99=4.6μ、s=5、每段 3 试）下 N=20 尾部执行率与成链率约 100%
  （旧版 W 末 40% 尾部 MC 执行率仅 16.4%，确定性锚点事故尾部为 0%）；
  平均总耗时 12.0u → 21.4u（+9.4u，按 μ=10s 约 +94s），换来 12 层 → 20 层全交付。
- **链深上限建议范围 20–24 层**：生产硬上限取 `chain.RecommendedDepthCap = 20`
  （=现网最长链，`OrchestratorConfig.MaxDepth` 强制校验）；可放宽至 24；
  P95 预算收紧到 300s 时取 19。逐场景核对与差值表见
  [`docs/chain-timeout.md`](docs/chain-timeout.md)。
