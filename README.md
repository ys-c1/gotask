# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额与借调回收；**配额缩容治理**：硬缩/软缩对照仿真、
  缩容允许条件集合（目标合法/在用自然回落/业务窗口/分批限幅/事务可回滚/冻结预算）、
  业务时段日历与避峰、分批规划、回滚事务
- `internal/cachekey/` 缓存键按租户与语言分桶，公共键仅限公共字段白名单
- `internal/dataversion/` 任务与数据版本兼容
- `internal/backfill/` 回填分片、续跑与重叠检测
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask shrink   # 配额缩容硬/软对照、条件集合、阻塞时长、窗口/分批/回滚/缓存键核对
```

缩容核对的结论与数字见 `artifacts/shrink-analysis.md`（运行输出见
`artifacts/shrink-report.txt`）：100→40 且在用 80 的事故场景下，
条件外硬缩使 100 个新任务中 30 个超过准入 SLA（占比三成）、准入冻结 21 分钟；
软缩允许在用额度自然回落后零卡住，合规分批 t=37 全部清空。
