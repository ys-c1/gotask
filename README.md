# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/rollback/` 迁移回滚点按批次落点、事务边界、按批次查询与清单导出
- `cmd/gotask/` 命令行演示
- `cmd/rollback-report/` 两版回滚点策略的丢失占比与逐批核对报告

```
make test
go run ./cmd/gotask demo
go run ./cmd/rollback-report
```

迁移回滚点的结论见 `docs/rollback-points.md`：只在结束整体落点会丢失尾段
15.0%（1,500/10,000 行），按批次逐行落点丢失 0；回滚点字段、按批次查询、
清单导出与跨事务分段退回均有测试锁定。
