# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/replay/` 死信重放：业务时间+依赖拓扑排序、分组并发、限速、断点续放
- `cmd/gotask/` 命令行演示
- `cmd/replay/` 重放规则核对与演练

```
make test
go run ./cmd/gotask demo
go run ./cmd/replay compare
go run ./cmd/replay run -rate 100 -checkpoint /tmp/replay.json
```

## 死信重放顺序

两千条积压的死信不能按入队顺序重放。三种规则的对照（`cmd/replay compare`）：

| 规则 | 失败占比 | 失败原因 |
|---|---|---|
| 按入队序 | 三成 | 组内业务时间倒序 |
| 仅按业务时间 | 三成 | 跨组依赖未就绪 |
| 业务时间+依赖拓扑 | 0 | 无 |

规则：先按分组依赖 DAG 分层，依赖组整组完成才放行依赖方；同组内按
业务时间升序（同时间按入队序、Key 兜底），跨组同层并发。任何违反该偏序
的线性化都会倒置一条组内或依赖边，因此该规则是必要且充分的。

- 分组：`Group.Name` 标识一条业务流，`Deps` 声明它依赖哪些分组。
- 限速：`Options.MaxPerSec` 是全局限速，按消息条数放行，跨组共享。
- 断点：每条成功后把 `{分组游标}` 原子落盘；续放只执行各分组游标之后
  的部分。断点带数据指纹，数据变了或游标越过依赖屏障都会被拒绝。

