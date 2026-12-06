# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、下游配额联动。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/quota/` 分组配额、借调与回收、恢复点选择
- `internal/event/` 外部事件匹配、去重与积压丢弃
- `internal/flow/` 并发度与下游配额联动、热更新限流器、按时段配额表
- `internal/downstream/` 离散事件仿真，对比联动/不联动两版的吞吐与限流打回
- `cmd/gotask/` 命令行演示

## 并发度必须不大于下游配额

有效并发度取 `min(worker 数, 当前配额)`。把并发度顶到 worker 数（如 100）而下游只给
20 时，多出的在途请求每个 tick 都被限流打回；联动后在途数被卡在配额内，打回归零、
吞吐不变。可用并发度区间为 `[1, 配额]`：区间内零打回、吞吐随并发度线性增长，越过配额
后吞吐封顶、只增加打回。配额支持热更新——缩额只挡新请求，在跑任务不被打断；配额可
按时段（白天/夜间）变化，到点热切换。

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask quota   # 输出联动对比、可用区间、热更新与昼夜配额演示，并写 artifacts/quota_report.json
```
