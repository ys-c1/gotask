# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 外部事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额与借调回收
- `internal/writeback/` 结果表写回幂等：五字段业务键、按批次覆盖、字段缺失消融与重跑/迁移双场景回放
- `cmd/gotask/` 命令行演示
- `cmd/writebackstat/` 写回键对照统计（自增键 vs 业务键、缺失消融、双场景覆盖）

```
make test
go run ./cmd/gotask demo
go run ./cmd/writebackstat -out artifacts/writeback_stats.json
```

写回键结论与实算核对见 `artifacts/写回业务键字段集合与缺失消融报告.md`：
业务键 `(tenant_id, job_id, batch_no, step_name, entity_key)` 在确定性台账上把
18.00%（90/500）的重跑重复收敛为 0，逐字段缺失使审计重复率升至 68%/98%，
并同时覆盖重跑与迁移两条通道。
