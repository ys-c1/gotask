# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/zombie/` 僵尸判定（心跳+进度双信号、连续确认）、`LastProgressAt` 持久化回查、扫描后自动重派
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask zombie   # 双信号 vs 单心跳误杀/漏判核对报告（100 条语料、13 个僵尸）
```

僵尸判定的信号集合、两版混淆条数与复现方式见 [`ZOMBIE_REPORT.md`](ZOMBIE_REPORT.md)。
