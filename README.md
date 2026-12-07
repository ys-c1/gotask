# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、审批链轮次与撤回。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/approval/` 审批链轮次、撤回历史留存、撤回通知、重提新轮次与按轮次导出
- `cmd/gotask/` 命令行演示
- `cmd/approvalreport/` 撤回保留/清空两版并排核对，产出 `artifacts/approval-withdraw-gap.{json,md}`

```
make test
go run ./cmd/gotask demo
make approval-report   # 核对撤回两版的审计缺口、存储增量与可追溯性差值
```

## 审批链撤回：保留历史，另开新轮次

撤回**不是回到初始状态**，而是终止一个具体版本。实现（`internal/approval`）遵守：

| 规则 | 行为 | 拒绝时的错误 |
| --- | --- | --- |
| 保留历史 | 旧轮次的提交、审批、结论、事务挂载记录原样保留；轮次冻结为 `withdrawn` | — |
| 通知已审批人 | 对每一位已作出决定的审批人发送“旧版本不再生效”通知并留痕；通知失败则撤回不生效 | `ErrNotifierMissing` |
| 新轮次号 | 撤回后重提必须走 `Resubmit`，轮次号 = 旧轮次 + 1，旧轮次为 `parent` | `ErrUseResubmit` |
| 旧轮次只读 | 审批、挂事务等任何写入都被拒绝 | `ErrRoundReadOnly` |
| 旧事务失效 | 撤回时把该轮事务标记 `withdrawn`，禁止合并进新轮次 | `ErrTransactionWithdrawn` |
| 可导出核对 | `Export()` 输出按轮次号排序的轮次与扁平审计流，可按 `round` 逐条核对 | — |

### 撤回时必须保留的记录集合

`approval.RetentionRules()` 圈定 9 类必留记录（`submit`、`approve`、`reject`、
`decision`、`withdraw`、`notify`、`txn_attach`、`txn_withdraw`、`resubmit`），
每类都标注了承载的审计问题。撤回清空历史会直接丢掉“谁批了哪一版”的证据。

### 两版并排核对

标准语料 100 条链（54 条撤回后重提、46 条正常走完）：

| 版本 | 记录数 | 可追溯 |
| --- | --- | --- |
| 保留历史 | 800 | 提交/审批/结论/事务挂载齐全 |
| 清空历史 | 584 | 这四类全部丢失 |
| 缺口 | 216（**27.00%**） | 存储增量约 20 KB/100 链 |

报告与一条两轮撤回链的导出快照见 `artifacts/`。
