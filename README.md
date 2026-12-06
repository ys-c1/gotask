# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、长任务心跳租约与换执行者防护。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件匹配、去重与积压丢弃
- `internal/quota/` 分组配额与借调回收
- `internal/heartbeat/` 心跳间隔区间（h>Smax 且 K·h≤发现 SLA）、带任务编号与纪元的 fencing、摘除前一次续期宽限、心跳与连接分路、误摘/延迟发现确定性核对
- `cmd/gotask/` 命令行演示
- `cmd/hbcheck/` 心跳区间两端计数核对，输出 `artifacts/heartbeat-counts.json`

```
make test
go run ./cmd/gotask demo
go run ./cmd/hbcheck
```

心跳核对的结论与图表见 `artifacts/heartbeat-analysis.md` 与 `artifacts/heartbeat-chart.html`。
