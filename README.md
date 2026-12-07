# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、数据就绪检查。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/readiness/` 就绪条件判定、上游就绪表、幂等就绪信号、超时告警与两版调度对比
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask readiness   # 时间版 vs 就绪版：空读 23% -> 0
```

就绪检查的条件集合、信号触发的可证明论证与差值核对见 [`docs/readiness.md`](docs/readiness.md)。
