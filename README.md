# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重窗口与积压丢弃
- `internal/quota/` 分组配额与借调回收
- `internal/shard/` 与执行者无关的稳定分片键（批次+版本+业务坐标）、租约队列、幂等闸门、批次结果反查，以及两种分片键重启重复的确定性回放
- `cmd/gotask/` 命令行演示
- `cmd/shardstat/` 两种分片键的重复处理统计（旧执行者键复现 30%，稳定键 0%）

```
make test
go run ./cmd/gotask demo
go run ./cmd/shardstat
go run ./cmd/shardstat -out artifacts/shard_stats.json
```

分片键稳定性条件集合、「键含执行者必然重复」的证明与批次反查对齐方案见
[`artifacts/分片键稳定性条件与重启重复证明.md`](artifacts/分片键稳定性条件与重启重复证明.md)。
