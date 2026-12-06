# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```

## 指标口径：主链 / 补偿拆分（`internal/caliber`）

任务队列成功率旧看板（口径版本 `success-rate-v1.0`）把补偿成功也计入成功分子，
混合口径报 **99.00%**，而主链真实成功率只有 **90.00%**，**9.00 个百分点**的差额
经桥接分解 **100% 落在补偿**。`internal/caliber` 把主链与补偿拆成两条独立统计线，
并保证新口径可无损回溯旧口径：

- **字段集合**：`period_id`、`task_id`（分母计数单元）、`chain_kind`（main/compensation
  拆分开关）、`parent_task_id`（补偿→主链回溯）、`outcome`（success/failed）、
  `caliber_version`（版本治理），加 `tenant_id/job_id/batch_no/phase` 四个维度字段，
  共 10 个 v2 必含字段；`event_id/run_id/attempt_no/finished_at/etl_batch` 为随行技术字段。
- **版本化取数**：`Registry` 注册冻结的 `success-rate-v1.0` 与当前
  `success-rate-v2.0`；`Fetch(version, ...)` 按版本取数，未知版本返回 `ErrUnknownVersion`，
  重复注册已发布版本被拒绝；报表行一律携带 `caliber_version`。
- **回溯核对**：在 v2 字段集上用 v1 等价投影重算两期归档旧报表
  （W48 990/1000、W49 1188/1200），逐格一致，回溯差异 0 条。
- **两期差异条数**：补偿明细 220 条（W48 100 / W49 120），其中构成 9pp 差额的
  补偿成功记录 198 条（W48 90 / W49 108），补偿失败 22 条；明细见 CSV。

```
make test          # vet + 全部单测（含 caliber 锚点/回溯/差异条数）
make report        # 重新生成 artifacts/caliber_report.txt、caliber_stats.json、caliber_diff_records.csv
go run ./cmd/caliberstat -version success-rate-v2.0   # 只看某版本的取数报表
```

核对锚点（确定性台账，`internal/caliber.Ledger`）：

| 期间 | v1 混合口径 | v2 主链口径 | 差额 | v2 补偿口径 | 差额中补偿占比 |
|---|---|---|---|---|---|
| W48 上期 | 99.00% (990/1000) | 90.00% (900/1000) | +9.00pp | 90.00% (90/100) | 100% |
| W49 当期 | 99.00% (1188/1200) | 90.00% (1080/1200) | +9.00pp | 90.00% (108/120) | 100% |
| 两期合计 | 99.00% (2178/2200) | 90.00% (1980/2200) | +9.00pp | 90.00% (198/220) | 100% |

