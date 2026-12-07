# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、次数预算；另有**毫秒级时间预算双口径**
  （`ModeWall` 退避等待计入预算 / `ModeExecOnly` 只计执行时间）、确定性虚拟时钟执行器、
  按队列繁忙度调整的退避上限（`AdaptiveCap`/`QueueCapProvider`）、
  可复现群体仿真与 cap×budget 搭配区间扫描
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示
- `cmd/retrylab/` 退避计时 vs 预算计时实验台，输出区间两端白等次数/成功率差值与自适应表

```bash
make test
go run ./cmd/gotask demo

# 重跑“8s 退避第 7s 预算到点 / 白等后失败 24% / 搭配区间两端差值 / 队列自适应”实验，
# 并重新生成报告与结构化数据（数字由固定种子 85 的同一群体实时计算）：
go run ./cmd/retrylab -out artifacts/retry-budget-report.md -json artifacts/retry-budget-data.json
```

实验结论与全部表格见 `artifacts/retry-budget-report.md`。
