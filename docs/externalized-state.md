# 外置状态与跨执行者迁移

结论：**执行进度类状态必须全部外置，并按 `(任务号, 步骤号)` 建索引；不满足则换执行者后
进度清零并全量重跑。** 本仓库用 `internal/state` 落实，测试给出可核对的数字。

## 1. 为什么必须外置

`dag.Run` 的 `Run.Done` / `Run.Failed`、`retry.Budget.Left`、`gate.Machine.opened`、
`event.Dedup.seen`、`quota.Group.Used`、`schedule` 的 `lastRun` 都只存在执行者进程内存里
（`internal/model/model.go:22`、`internal/dag/dag.go:82`、`internal/retry/retry.go:10`、
`internal/gate/gate.go:17`、`internal/event/event.go:40`、`internal/quota/quota.go:10`）。
换执行者 = 新进程 = 这些状态全丢，于是：

- 已完成步骤集合丢失 → DAG 从头再跑；
- 中间结果只落本地磁盘 → 新执行者读不到，只能重算；
- 预算/闸门/去重窗口丢失 → 重试计数、审批状态、事件去重行为改变。

## 2. 必须外置的状态集合（`state.Required()`）

| 类别 `Kind` | 对应本地状态 | 步骤号 | 丢失后的后果 |
|---|---|---|---|
| `dag.done` | `Run.Done` 已完成步骤集合 | `_run` | DAG 从头执行 |
| `step.out` | 单步中间结果（本地缓存） | 步骤名 | 该步重算 |
| `run.fail` | `Run.Failed` + 错误快照 | `_run` | 续跑起点丢失，退化为全量重跑 |
| `retry.budget` | `Budget.Left` | `_run` | 重试预算重置，可能风暴或被截断 |
| `gate.state` | 闸门 `State` / `opened` | `_run` 或闸门名 | 审批状态丢失，需重新审批 |
| `event.dedup` | `Dedup.seen`（键与时间） | `_run` | 重复事件被二次处理 |
| `quota.pool` | `Group.Used` / 借调额度 | 组名 | 配额超发或错误回收 |
| `schedule.plan` | `lastRun` / 已补跑轮次 | `_run` | 补跑计划错乱 |

任务级状态的步骤号统一用保留值 `_run`；闸门、配额这类有天然子键的用子键名
（闸门名、组名）作步骤号。

## 3. 索引：任务号 + 步骤号

- 用户侧索引：`(taskID, stepID)`；任务级状态 `stepID = "_run"`。
- 物理键：`<kind>/<taskID>/<stepID>`。`kind` 是命名空间——同一任务的 7 类任务级状态
  都挂在 `_run` 上，少了 `kind` 会互相覆盖（`TestTaskLevelKindsDoNotCollide` 覆盖此点）。
- 只用任务号会让同任务的不同步骤互相覆盖；只用步骤号会串任务。
  `TestIndexIsolation` 验证四种组合：同任务同步骤命中，同任务异步骤、异任务同步骤都
  `ErrNotFound`。

## 4. 完整性校验

每次写入装箱为 `Envelope{Kind, TaskID, StepID, Version, Length, Digest, Payload}`，
`Digest` 是 payload 的 SHA-256。读回时校验四件事：

1. payload 长度 == `Length`（截断可检出）；
2. payload 摘要 == `Digest`（篡改可检出）；
3. 信封里的 `Kind/TaskID/StepID` == 查询键（串读可检出）；
4. 版本号合法。

任何一项失败都返回 `ErrCorrupt`，绝不当作缓存命中。跨 worker 传输用
`StreamCopy` 边收边算摘要，少收/多收/摘要不符都报 `ErrCorrupt`。
`TestCorruptAndTruncated`、`TestStreamCopyDetectsTruncation` 覆盖。

## 5. 重跑次数与耗时核对（6 步任务，原执行者完成 4 步后迁移）

| 方案 | 命中步骤 | 重算步骤 | 重算耗时 |
|---|---|---|---|
| 本地缓存版（迁移即清零） | 0 | 6 | 60 s |
| 外置 + 任务号/步骤号索引 | 4 | 2 | 10 s |

分步耗时：`s1=5, s2=10, s3=20, s4=15, s5=5, s6=5` 秒，合计 60 秒；外置版只需重算
`s5+s6=10` 秒，比值 60/10 = 6，与“差六倍”一致。`TestMigrationRecomputeCounts` 断言
本地版重算 6 步、外置版重算 2 步，并以耗时比值 6 复核。计数取自
`state.Count`（内部按 `Replay` 逐步骤回查），不是经验估计。

## 6. 接入方式

```go
st := state.NewMemStore()           // 生产换成共享对象存储/Redis/DB
w, _ := state.NewWriter(st, state.KindStepOut)
_ = w.Put(state.Key{TaskID: id, StepID: step}, out)

// 换执行者后：
hits, missing, err := state.Replay(st, id, steps, state.KindStepOut)
if err != nil {
    // ErrCorrupt：记录存在但校验失败（截断/篡改），不能当缓存未命中吞掉。
}
// hits 中的步骤直接跳过；dag.Run(hits) 的 Done 会包含它们，可原样回写 dag.done。
```

注意 `state.Store` 必须是跨执行者共享的；`MemStore` 仅用于测试与单机演示。
