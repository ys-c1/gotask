# 迁移回滚点：按批次落点、事务边界与丢失核对

> 事故：迁移完成之后回滚，发现迁移期间写入的数据没有记录回滚点，这部分数据
> 直接丢失。根因不是「没做回滚点」，而是**只在迁移结束时整体落了一个点**：
> 迁移过程按批次写入，回滚点却没有跟着批次落，尾段批次不属于任何有点的范围。
>
> 实现：`internal/rollback/`（`ledger.go` 按批次落点与事务边界、`scope.go`
> 字段圈定、`report.go` 两版核对与清单导出、`rollback.go` 逆序退回与漂移检测）。
> 复现：`go run ./cmd/rollback-report`（原始输出存档 `artifacts/rollback-report.txt`）。
> 回归：`go test ./internal/rollback/...`。

## 0. 结论

- **回滚点必须按批次落。** 只在结束整体落点的版本，回滚时丢失尾段 3 批
  （1,500/10,000 行，**15.0%**）；按批次逐行落点的版本丢失 **0**。
- **回滚点要记的字段共 7 个**（见第 2 节），缺一不可；圈定范围是「迁移写入
  或改写的每一行」，迁移前既有的、未被触碰的行不落点。
- **回滚点按批次可查**（`PointsOfBatch`）、**可按行反查批次**
  （`Locate(recordID)`）：出问题时能从任意一行定位到具体一批一段。
- **回滚点可导出清单**（`Export`）：一行一个回滚点，评审逐条核对，不做聚合。
- **回滚点按事务边界记**（`TxID`）：同一回滚点只属一个事务；批次跨事务时
  整体退回被显式拒绝（`ErrCrossTx`），只能 `RollbackTx` 分段退回。
- **落点有时序与顺序约束**：点必须早于提交（`CapturedAt <= CommittedAt`），
  批内序号严格递增（`PointSeq`），回滚按落点逆序执行。
- **落点后漂移会被拦住**（`ErrDrift`）：当前内容与回滚点记录的迁移后摘要不
  一致时拒绝退回，避免覆盖落点之后的别人写入。

## 1. 两版摊开核对

标定：20 批 × 500 行 = 10,000 行；事故版在第 17 批结束整体落点，尾段
batch-18/19/20 无点。两版批次划分、事务划分、写入行数完全相同，差异只在
回滚点落没落——丢失差别可直接归因到回滚点策略。回滚代价统一按 1 秒/行
（`RollbackCostSec`），只对有点的行计费。

| 版本 | 总行 | 有点 | 缺失 | 丢失占比 | 回滚耗时 |
|---|---:|---:|---:|---:|---:|
| per-batch（按批次落点） | 10,000 | 10,000 | 0 | **0.0%** | 10,000s |
| no-point（只在结束落点） | 10,000 | 8,500 | **1,500** | **15.0%** | 8,500s |

**丢失占比一成五**由此复现：1,500 / 10,000 = 15.0%。丢失条数与回滚耗时互补：
丢失的 1,500 行没有可执行动作，所以事故版耗时少 1,500s——省下的正是退不回去
的那部分数据，代价是数据本身。

逐批核对见 `artifacts/rollback-report.txt`：有回滚点版每批「覆盖 = 行数、丢失
= 0」；无回滚点版前 17 批覆盖 500/500，尾段 3 批覆盖 0/500、整批丢失。

## 2. 回滚点要记哪些数据（字段圈定）

`rollback.CapturedFields()` 是权威清单，测试
`TestCapturedFieldsComplete` 锁定字段集合与「必填 + 有含义说明」。

| 字段 | 作用 | 约束 |
|---|---|---|
| `BatchID` | 批次号，按批次查询与问题定位的键 | 必填，批次必须已登记 |
| `TxID` | 事务边界，一个回滚点只属一个事务 | 必填；批次跨事务时不可整体退回 |
| `PointSeq` | 批内落点序号 | 严格递增，回滚按其逆序 |
| `RecordID` | 被改写行主键 | 必填，回滚唯一定位目标行 |
| `BeforeImage` | 改写前原值；`nil` 表示插入 | 插入→删除，改写→写回 |
| `AfterChecksum` | 迁移写入值的 sha256 | 用于拦落点后漂移 |
| `CapturedAt` | 落点时刻 | 必须 ≤ 批次提交时刻 |

**圈定口径**：迁移窗口内由迁移写入或改写的**每一行**都必须在写入前落点。
这对应 10,000 行（占全表 15%）。迁移前已存在的、迁移未触碰的行不落点——
回滚不会碰它们，落了只是噪声。测试
`TestCapturedScopeTouchesEveryMigratedRow` 锁定「每批覆盖 = 行数」。

## 3. 按批次查与按行定位

- `Ledger.PointsOfBatch(batchID)`：返回该批全部回滚点，按 `PointSeq` 升序。
  该批有行却缺点时**同时返回 `ErrMissingPoint` 与已落的点**——查询方既能看到
  哪些行退不了，又不会把空清单误当成「该批无事」。
- `Ledger.Locate(recordID)`：从一行数据反查到 `BatchRef{BatchID, TxID, PointSeq}`，
  「出问题时能定位到具体一批」。
- `Ledger.BatchOf/Evaluate`：每批给出 `Rows / Covered / Lost / CrossTx /
  RollbackSec`，丢失按批归集，而不是只有总数。

## 4. 清单导出

`rollback.Export(ledger)` 输出 `[]ExportRow{BatchID, TxID, PointSeq, RecordID,
Kind(insert|update), AfterChecksum, CapturedAt}`，一行对应一个回滚点，按批次与
落点序号排序。测试 `TestExportIsStableAndComplete` 锁定三件事：

1. 条数与回滚点数一一对应（10,000）；
2. 两次导出逐行相同（确定性，评审可复算）；
3. 每批 500 行都在清单里（可逐批核对）。

## 5. 事务边界

回滚点是「按事务边界记」的：`TxID` 是点的固有字段，而不是批次属性。

- 单事务批次：`RollbackBatch` 整体逆序退回，执行器按 `PlanBatch` 的动作
  （插入删除、改写写回）落实。
- 跨事务批次（标定里的 batch-05 / batch-13）：`RollbackBatch` 返回
  `ErrCrossTx`，**不假装能整体退回**；调用方用 `RollbackTx(batchID, txID)` 按
  事务分段，后提交的事务先退，再退前一个。测试
  `TestCrossTxCannotRollbackWholeBatch` 锁定两类批次的不同结果。
- 事故版的整体单点还把前 17 批全部绑到 `TxID=0`，这本身也是「跨事务无法整批
  退回」的来源：一个点覆盖多批，退回它等于同时动 17 个批次，做不到按批定位。

## 6. 落点约束与漂移

- **必须早于提交**：`Record` 拒绝 `CapturedAt > CommittedAt` 的点；落在提交
  之后等于没落点（数据已可见、无法在事务里保证一致）。
- **序号严格递增**：`Record` 拒绝 `PointSeq <=` 上一点的点；乱序会让逆序回滚
  不可复现。
- **漂移检测**：`Apply` 执行前核对当前内容摘要是否等于 `AfterChecksum`；
  不等则 `ErrDrift`，不写回。测试 `TestApplyRestoresAndDetectsDrift` 覆盖
  「写入成功退回」与「被外部改过时拒绝」两条路径。

## 7. 落地口径

1. 迁移器改成「每批开事务 → 写前逐行落点 → 校验覆盖 = 行数 → 提交」；
   覆盖校验不过就回滚该批、不提交。`Ledger.Record` 已把「晚于提交」「序号乱序」
   做成硬错误，迁移器直接透传即可。
2. 回滚入口按批次驱动：先按 `BatchID` 查 `PointsOfBatch`，缺点的批次显式报告
   为不可回滚（而不是静默跳过）；跨事务批次改走 `RollbackTx` 分段。
3. 事故复盘用的清单固定用 `Export` 输出，评审逐条核对；`artifacts/rollback-report.txt`
   由 `go run ./cmd/rollback-report -out ...` 生成，作为归档原始输出。
