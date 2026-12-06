# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、事件匹配去重与配额、回调唤醒幂等。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件规则匹配、TTL 去重表、积压丢弃
- `internal/quota/` 分组配额与借调回收
- `internal/wake/` 外部回调唤醒的三元组幂等键（CallbackID+TaskID+Attempt）、TTL 去重表、等待标记认领
- `cmd/gotask/` 命令行演示
- `cmd/wakesim/` 唤醒去重对照实验：不去重 vs 去重、缺字段消融、TTL 过期核对

```
make test
go run ./cmd/gotask demo
go run ./cmd/wakesim --out artifacts/wake-sim-results.json
```

唤醒去重的完整分析与实测数字见 `artifacts/wake-dedup-report.md`。
