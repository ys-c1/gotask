# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/backfill/` 回填分片：行号区间版与业务键版对照、`(tenant_id,biz_date,biz_id)`
  确定性分片键、`(batch_id,shard_key)` 批次台账回查、业务键幂等汇总、片间暂停闸门、
  字段缺失消融与增量漂移核对
- `cmd/gotask/` 命令行演示；`cmd/backfillstat/` 回填分片对照统计

```
make test
go run ./cmd/gotask demo
go run ./cmd/backfillstat                       # 行号 vs 业务键对照 / 消融 / 漂移 / 回查 / 暂停
go run ./cmd/backfillstat -out docs/backfill_stats.json
```

回填分片事故的完整证明与实算数字见 `docs/backfill-shard-key-report.md`
（锚点：行号版两轮边界重叠 100/400 = 25%；缺字段撞键 200/300/392 条；业务键版汇总收敛 500、0 重复）。
