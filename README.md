# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 外部事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额借调、回收与恢复点选择
- `internal/audit/` 审计写入点顺序约束（先审计后副作用）、操作者/请求号身份校验、失败阻断策略与临时文件降级回灌
- `cmd/gotask/` 命令行演示
- `cmd/auditreport/` 前置/后置两版审计缺口并排核对，产出 `artifacts/audit-gap-report.{json,md}`

```
make test
go run ./cmd/gotask demo
make audit-report   # 核对顺序颠倒时缺失的审计条数，并生成 artifacts/ 报告
```

## 审计顺序约束

- **O-1（顺序）**：任何副作用（状态变更、事务、配额借调等）执行前，必须先把含 `operator` 与 `request_id` 的审计记录持久化到主审计槽或降级临时槽并拿到回执。统一入口 `audit.Recorder.Execute(req, op)` 强制该顺序，测试 `TestExecuteAuditBeforeSideEffect` 以事件轨迹断言 `audit-before → side-effect`。
- **I-1（身份）**：`operator`、`request_id` 缺一即拒绝写入且不执行副作用。
- **P-1（失败处置，单独规则）**：`Policy.BlockOnFailure` 默认 `true`（fail-closed）——主槽与临时降级槽都失败时返回 `ErrAuditBlocked`，副作用不执行；显式置 `false` 仅用于可容忍丢失的低风险路径。
- **降级路径**：主槽写失败 → `audit.TempSpool` 落 `gotask-audit-*.jsonl`（记录带 `degraded`/`fallback_path`）→ 主槽恢复后 `audit.DrainSpool` 回灌并删除临时文件。
- **缺口核对**：标准语料 100 条 `quota.borrow`（30 条确定性失败）下，前置版留痕 100 条、后置版仅 70 条，顺序颠倒缺失 **30 条（30%）**，见 `TestOrderReversalMissingCount` 与 `artifacts/audit-ordering-report.md`。
