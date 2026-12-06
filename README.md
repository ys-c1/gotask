# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/clock/` 统一时间源与判定点集合
- `cmd/gotask/` 命令行演示

## 统一时间源

调度判定必须使用同一时间源（`internal/clock`）：

- 间隔一律用单调时钟计算，墙上时钟只用于展示；
- 时钟源启动时同步一次，之后只靠单调时钟推进；
- 时间源切换记录一次跳变（`Jump`），供后续对齐。

必须使用统一时间的判定点集合（`clock.Points`）：补跑轮次
`schedule.Missed/Plan`、到期触发 `schedule.NextAt`、事件去重
`event.Dedup.Seen`、积压丢弃 `event.Drop`、审批超时
`gate.Machine.Tick`、恢复点选择 `quota.Pick`。

`internal/clock/skew_test.go` 把统一时间源与本地时间两版并排核对：
三节点时钟偏差下，全部判定点用本地时间时依赖误判占比 14%（42/300）；
集合中每遗漏一个判定点，产生 7 次误判；全部走统一时间源时为零。

```
make test
go run ./cmd/gotask demo
```
