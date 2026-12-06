# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额与借调回收
- `internal/retention/` 保留期成对对齐、失败任务区分清理、冷存储幂等回填与批次索引
- `cmd/gotask/` 命令行演示
- `cmd/retention-audit/` 两版保留策略复盘可用率核对（固定种子，输出见 `docs/retention-alignment.md`）

```
make test
go run ./cmd/gotask demo
go run ./cmd/retention-audit
```

保留策略对齐的字段集合、两版对比与可用率核对结论见
[`docs/retention-alignment.md`](docs/retention-alignment.md)；
审计原始输出存档于 `artifacts/retention-audit.txt`。
