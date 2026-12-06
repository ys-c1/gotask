# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、事件匹配/去重/积压丢弃、分组配额借调，以及**带老化与上限的优先级调度和饥饿监控**。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重与积压丢弃（按过期/低优先级）
- `internal/quota/` 分组配额与借调回收
- `internal/priority/` 老化优先级队列（线性老化 + 增量帽/天花板 + FIFO 同分）、饥饿检测与 Prometheus 指标、系数对照仿真
- `cmd/gotask/` 命令行演示
- `cmd/agingsim/` 老化系数扫描与区间两端核对（`go run ./cmd/agingsim`）
- `docs/priority-aging.md` 老化系数范围推导（α∈[0.0025,0.015] 点/秒）、两端占比核对、上限与监控方案
- `docs/aging-sweep.md` / `docs/aging-sweep.json` 仿真原始报告与机器可读结果

```
make test
go run ./cmd/gotask demo
go run ./cmd/agingsim
```
