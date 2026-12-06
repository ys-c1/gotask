# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、
停机补跑上限与业务日切分。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额与借调回收
- `internal/backfill/` 补跑按业务日切分、每业务日上限、补跑账本与对账、上限区间推导与两端核对
- `cmd/gotask/` 命令行演示
- `cmd/backfillsim/` 补跑上限区间与两端核对报告（`go run ./cmd/backfillsim`）

```
make test
go run ./cmd/gotask demo
go run ./cmd/backfillsim
```

补跑上限的结论与两端核对见 `docs/backfill-limit.md`：上限 `MaxRun ∈ [5, 8]`
轮/业务日（默认 6），按业务日生效；两端核对显示放宽上限以 13m20s 峰值与
1 次打满换取 14 轮缺口、13.2 个百分点完整度。
