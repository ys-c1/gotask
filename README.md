# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/cancel/` 取消信号、写前检查点、可中断等待
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示

## 取消语义

取消必须传到每个可能产生副作用的步骤，分三层落地：

1. **信号**：`cancel.Controller.Cancel()` 置位并关闭 `ctx.Done()`，打断在途
   网络/IO 调用（`http.NewRequestWithContext`、`cancel.Wait`、`select <-ctx.Done()`）。
2. **步骤入口检查点**：`Graph.Run` 进入每个步骤前检查一次，取消后不再进入下一步。
3. **写前检查点**：步骤内每次落笔都经 `Graph.Write` / `cancel.BeforeWrite`，
   先查后写。放在写之后等于没有拦住本次写。

必须带写前检查点的步骤集合由 `Step.Effects` 声明，`Graph.NeedsWriteCheckpoint()`
列出该集合；`Graph.MissingWriteCheckpoint()` 审计本次执行里绕过检查点的写。

检查点密度与取消延迟（以步骤区间计）的关系：入口检查点把延迟从“剩余整图”压到
≤1 个区间，密度 ≈ 1；写前检查点不改变延迟，只把该区间内的写移出取消窗口，
密度 ≈ 2。详见 `internal/dag/density_test.go` 的输出。

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask cancel
```
