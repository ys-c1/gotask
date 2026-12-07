# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿；`Strict()` 强制步骤声明可重入性
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/replay/` 可重入标记、按类别分流的重放路由、批次覆盖与重复写入对账
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask replay
```

## 重放与幂等

- 步骤通过 `model.Step.Reentrant` 显式声明可重入（`Reentrant` / `NonReentrant`），
  未声明步骤在严格模式下拒绝入队；`Class` 区分 `scan`（扫表）/`fund`（资金）/`pure`。
- 扫表类与资金类各有独立 `ClassPolicy`：扫表类用「批次+区间」键，资金类强制流水键，
  无键的资金重放转死信，禁止盲放。
- `Planner.MarkStep` / `MarkClass` 支持按批次覆盖标记；`Route` 按标记把重放分流为
  重放（带键折叠）、跳过（已成功的不可重入步骤）、死信（状态不明的不可重入步骤）。
- `replay` 演示复现「失败重试 3 次、前缀无脑重放」场景：无标记版本重复写入占比约
  22%，标记后重复落库清零，差值与无标记重复条数一致。
