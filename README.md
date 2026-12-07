# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/dataversion/` 双向兼容、回滚窗口、字段废弃/收紧/删除生命周期、读取准入与队列
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```

## 数据版本兼容

单向兼容（新版能读旧数据、旧版读不了新数据）会把回滚窗口压到几小时。
`internal/dataversion` 提供双向兼容：

- `Bidirectional`：任务与数据都在回滚窗口内即放行，旧任务可读窗口内的新数据；
- `Registry`：字段必须标注废弃版本，按 废弃→收紧→删除 逐步推进，跳阶段直接报错；
- `Check`：任务读取数据前查版本窗口，超窗口拒绝（`ErrOutsideWindow`），查不到等下一轮（`ErrVersionUnknown`）；
- `Queue`：队列任务读数据前查窗口，等待任务回队尾，超时进死信；
- `Simulate`：摊开单向与双向两版，同一组回滚事件上单向受阻 28%、双向 0%（见 `ExampleBidirectional`）。

设计细节见 `artifacts/双向兼容与回滚窗口设计.md`。
