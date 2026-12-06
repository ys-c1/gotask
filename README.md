# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/state/` 跨执行者迁移的进度外置、索引与完整性校验（见 docs/externalized-state.md）
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```
