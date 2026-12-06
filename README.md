# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```

## 互斥与去重

- `internal/lock/` 把"判重 + 执行"收进同一临界区，见 `Table.Run`。
- 互斥键 `Key` = `{Task, Batch, Unit}`；少任一字段都会重新双跑，
  `key_test.go` 逐字段给出了反例与证明。
- `Batch` 是业务批次号，由 `Generator` 开批时分配；不要用时间戳。
- 摘除区分 `Done` / `Quit`（主动摘除）与 `HeartbeatLost`（交给租约判定）。
