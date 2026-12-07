# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门，
以及**批量变更审批的逐条规则校验与按条回滚**。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/audit/` 只追加、带哈希链的审计日志（篡改可验）
- `internal/approval/` 批量审批：
  - `FieldSet` 定出 **14 个必须逐条校验的字段**（ID/Title/Type/Risk/Amount/DataClass/Env/Owner/SecondReviewer/RollbackPlan/InWindow/Backup/Confirmed/ContentHash），策略版本 `per-item-fields-v1`；规则引擎含 16 条单条规则（R01–R02、R04–R17）外加批次内 ID 唯一性 R03，共 17 个规则码
  - `ApproveBatch`（正例）：批次入口只校验一次权限 → 每条独立跑规则 → 每条独立事务提交/回滚 → 部分失败只退失败条
  - `ApproveBatchLegacyPermissionOnly`（反例，Deprecated）：只查权限、整批放行，仅用于对照与回归
  - `RollbackItem` / `RollbackItems`：按变更单号独立补偿回滚，**不提供整批撤销**，已通过的合规项不受牵连
  - `NewScenario200`：固定 200 条场景，36 条违规（18%），其中 5 条高风险
- `cmd/gotask/` 编排演示；`cmd/batchaudit/` 批量审批两版对照与回滚演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/batchaudit          # 200 条两版对照：耗时差值 / 漏检差值 / 按条回滚
make bench                       # 批量两版与规则引擎 benchmark
```

最近一次复核的实测对照与字段集合说明见 `artifacts/batch-approval-report.md`
（结构化结果：`artifacts/batch-approval-report.json`）。
