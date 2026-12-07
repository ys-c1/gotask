# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/order/` 基于事件时间戳的乱序重排等待窗口，超窗即拒、上游补发
- `cmd/reorder_sim/` 乱序仿真：无窗口错乱率校准与窗口两端取值统计，见 `docs/reorder-window.md`

```
make test
go run ./cmd/gotask demo
go run ./cmd/reorder_sim
```
