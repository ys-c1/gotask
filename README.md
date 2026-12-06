# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/checkpoint/` 恢复点三重过滤（健康 + 数据完整度 + 时效）、两版选点差值核对与按任务长度的动态检查点密度
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```
