# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、
审批职责分离（SoD）与可配置审批规则。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/sod/` 审批角色对、金额加严、管理员兼任规则
- `internal/approval/` WAL 单事务审批流、配置中心热发布、撤回/改判留痕与审计
- `cmd/approvalsim/` 职责分离对照报告（`go run ./cmd/approvalsim`）
- `docs/approval-sod.md` 角色对、自审占比与审批时长结论
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/approvalsim
```
