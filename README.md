# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重窗口与积压丢弃
- `internal/quota/` 分组配额借调、回收与恢复点选择
- `internal/budget/` 端到端超时总预算分配、各层「超时×重试」约束集合核对与内外差值验证
- `cmd/gotask/` 命令行演示
- `cmd/budgetcheck/` 预算核对命令（Markdown / JSON）

```
make test
go run ./cmd/gotask demo
make budgetcheck          # 约束核对报告：10 层清单中 4 层越界(40%)，约束内外上界差 21.53s
go run ./cmd/budgetcheck -json > artifacts/budget-report.json
```

超时预算治理的完整论证、约束集合 C1–C9 与核对数据见
`artifacts/timeout-budget.md`（机器生成的原始表见 `artifacts/budget-check-report.md`）。
