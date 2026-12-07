# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/backfill/` 回填分片、续跑与重叠检测
- `internal/isolation/` 回填–实时写入时间窗口隔离对照（两版摊开、按表名分级窗口、
  抖动峰值占比扫描、隔离期队列闸门与回放、规避窗口清单、覆盖条数/总耗时核对）
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```

## 回填与实时写入隔离对照

事故现象：实时记录刚写入，约十分钟后被回填用旧快照按主键覆盖（现场实测覆盖占比 28%）。
`internal/isolation` 用固定种子的确定性离散事件 + 主键 LWW 回放，在同一 workload 上对照：

- `unisolated` 不隔离：回填直接覆盖（标定复现 ≈28%，流水覆盖延迟量级 ~600s）；
- `isolated` 完整隔离：按表名配置的时间窗口裁剪（`RangeAt <= t-W`）+ 隔离期实时写进
  闸门 FIFO 队列、隔离结束回放；隔离后覆盖 **0 条**；
- `window_only` / `queue_only` 两个消融：证明窗口裁剪是根除手段，队列只做边界排序保险。

窗口按表名配置、按表级分级（`DefaultConfig`）：

| 表 | 分级 | 隔离窗口 W | 避开的数据时间（T0=02:00 示例） |
|---|---|---:|---|
| `flow_event` / `flow_order` | 流水 flow（可放宽） | 900s（15min） | 01:45 ~ 02:00 |
| `sum_order_minute` | 汇总 summary（严格） | 2400s（40min） | 01:20 ~ 02:00 |
| `sum_daily` | 汇总 summary（最严格） | 3600s（60min） | 01:00 ~ 02:00 |

参数没有唯一值：`Sweep` 扫描窗口 × 额外抖动 × 种子，峰值一律用
`max(覆盖条数/实时条数)` 占比衡量。全抖动 envelope（额外 ±600s）下归零的最小分级
窗口为流水 1500s、汇总 2400s。

重新生成核对报告（JSON + 中文 Markdown 到 `artifacts/`）：

```
go run ./cmd/gotask isolation -seed 20261208 -out artifacts
go run ./cmd/gotask isolation -quick   # 小网格快速核对
```

产物：`artifacts/isolation-report.md`（窗口清单、两版对照表、抖动矩阵、耗时核对）、
`artifacts/isolation-report.json`（结构化结果）。测试见
`internal/isolation/isolation_test.go`（含 28% 标定、隔离归零、窗口边界、队列 FIFO、
扫描峰值占比、报告落盘）。
