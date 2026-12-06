# 保留策略成对对齐与冷存储回填核对

> 对应清单第一项：结果表保留 7 天、日志保留 30 天导致「日志在、结果没了」；
> 结果搬迁冷存储未回填索引；过期清理不区分失败任务。
>
> 所有数字由 `go run ./cmd/retention-audit`（固定种子 `20261207`）生成，
> 原始输出存档于 `artifacts/retention-audit.txt`，机制由 `internal/retention/retention_test.go` 锁定。

## 1. 结论

1. **保留期必须成对设置**。一次复盘需要完整证据链 `结果 + 日志`，归档后还需要 `冷对象 + 批次索引`；
   链路上任一对的两侧 TTL 不共同覆盖复盘窗口，复盘就会失败。旧版 `结果 7 天 / 日志 30 天`
   是典型的不成对配置：30 天排查窗口里第 7~30 天的请求全部找不到结果。
2. **必须对齐的保留字段集合**共 7 个策略字段，分 4 个配对组（见第 3 节）；
   记录侧还必须有统一时间锚点 `FinishedAt` 与关联键 `BatchID/RunID/Status/Checksum`（见第 4 节）。
3. **对齐后复盘可用率**：在同一批 2000 个确定性复盘请求上，
   - 旧版 V0 总可用率 **78.40%**（不可复盘 **21.6%**，即工单观测的「两成」），
     30 天窗口内可用率 **79.55%**；
   - 对齐版 V3 总可用率 **100.00%（2000/2000）**，**30 天复盘窗口内 100.00%（1971/1971）**；
   - 真实清理器扫库口径：旧逻辑下失败任务被清 **54.89%**（275/501），成功任务 **10.47%**（157/1499），
     失败被清比例约为成功的 5.2 倍，与「失败任务被清的比例更高」一致；
   - 对齐清理在同一时钟下因失败加长保护了 29 条本会被基础 TTL 误清的失败结果。
4. **冷存储回填幂等**：确定性对象键 `cold/results/<batch>/<run>` + 索引 DedupKey
   `batch\x00run\x00checksum` + 搬迁台账三层去重。2000 条结果首次搬迁写入 2000 对象/2000 索引，
   **第二次重复搬迁 2000 条全部幂等跳过，对象与索引数不变**，不会产生两份结果。
5. **冷索引可按批次号查**：`ColdIndex.ByBatch(batchID)` / `Archiver.LookupByBatch(batchID)`
   返回该批全部条目与对象；事故状态（对象在、索引空）可用 `Archiver.BackfillIndex` 修复，
   回填本身幂等，重复执行不产生重复索引。

## 2. 两版保留策略摆开

时间单位统一为「天」，计时锚点统一为任务完成时间 `FinishedAt`（日志用 `Log.At`，同基准），
过期边界沿用仓库既有语义 `age >= ttl` 即到期（与 `event.Drop`、`gate.Machine.Tick` 一致）。

| 配置字段 | 含义 | 配对组 | 旧版 V0（事故） | 对齐版 V3（修复） | 对齐约束 |
|---|---|---|---:|---:|---|
| `ReviewWindowDays` | 业务要求最短复盘窗口（锚点） | anchor | 30 | 30 | 所有证据对有效 TTL 必须覆盖它 |
| `ResultHotDays` | 热结果表保留期 | `hot-result-log` | **7** | **30** | 与 `LogDays` 同锚点同单位，且 ≥ 窗口 |
| `LogDays` | 日志保留期 | `hot-result-log` | 30 | **30** | 与 `ResultHotDays` 成对 |
| `FailedExtraDays` | 失败任务成对加长 | `status-floor` | **0（不分状态）** | **30** | 同一增量同时加到四组 TTL 两侧 |
| `ArchiveAfterDays` | 冷存储搬迁分层阈值 | tiering | 7 | 7 | 到龄搬迁必须与索引回填同流程完成 |
| `ColdResultDays` | 冷结果对象保留期 | `cold-object-index` | 90（对象已搬） | **90** | 与 `ColdIndexDays` 成对 |
| `ColdIndexDays` | 冷批次索引保留期 | `cold-object-index` | **0（未回填）** | **90** | `Index >= Object`，索引不得先于对象过期 |

状态维度的**有效 TTL**（`Policy.ResultTTL/LogTTL/ColdTTL/IndexTTL`）：

| 状态 | 热结果 | 日志 | 冷对象 | 冷索引 |
|---|---:|---:|---:|---:|
| 成功 succeeded（V3） | 30 | 30 | 90 | 90 |
| 失败 failed（V3） | 30+30=**60** | 30+30=**60** | 90+30=**120** | 90+30=**120** |
| 失败 failed（V0 旧逻辑） | 7（无加长） | 30（无加长） | 90 | 0（无索引） |

## 3. 必须对齐的保留字段集合

### 3.1 策略侧字段（`retention.AlignedFields()` 为权威清单，测试 `TestAlignedFieldsSetMatchesPolicies` 锁定）

```
ReviewWindowDays      复盘窗口锚点（30）
├── 对 hot-result-log
│   ├── ResultHotDays   热结果 TTL   = 30 ≥ ReviewWindowDays
│   └── LogDays         日志 TTL     = 30 ≥ ReviewWindowDays（两侧相等）
├── 对 cold-object-index
│   ├── ColdResultDays  冷对象 TTL   = 90
│   └── ColdIndexDays   冷索引 TTL    = 90 ≥ ColdResultDays
└── 状态加长 FailedExtraDays = 30
    └── 对每个配对组的两侧同时生效（失败时两侧 TTL 仍相等）
```

对齐校验 `Policy.Validate()` / `Policy.PairChecks()` 是可执行的证明，对齐版输出：

```
[OK] hot-result-log              左=30  右=30  下限=30   两侧 TTL=30/30 均覆盖下限 30
[OK] cold-object-index          左=90  右=90  下限=90   两侧 TTL=90/90 均覆盖下限 90
[OK] failed-result-log         左=60  右=60  下限=60   失败任务结果/日志有效 TTL 均为 60 天（成对相等）
[OK] failed-cold-object-index   左=120 右=120 下限=120   失败任务冷对象/索引有效 TTL 均为 120 天（成对相等）
```

旧版 `LegacyPolicy().Validate()` 必然失败并被测试锁定：`hot-result-log` 因 7 < 30 失败、
`cold-object-index` 因索引 TTL=0 失败。**任何新保留字段加入时必须声明配对组与下限，
否则 `Validate` 不通过**——这就是「保留期必须成对设置」的工程化约束。

### 3.2 记录侧必须齐备的关联/时间字段

策略对齐只解决「TTL 成对」，复盘还要求同一证据链可关联、可计时、可去重：

| 字段 | 所在结构 | 作用 |
|---|---|---|
| `BatchID` | `ResultRecord` / `LogEntry` / `ColdObject` / `IndexEntry` | 批次号，冷索引主查询键，串联同批结果与日志 |
| `RunID` | 同上 | 执行实例主键，结果表主键、日志归属、冷对象身份的一部分 |
| `Status` | `ResultRecord` / `ColdObject` / `IndexEntry` | 清理时选择状态有效 TTL（失败加长） |
| `FinishedAt` | `ResultRecord` / `ColdObject` / `IndexEntry` | **唯一保留锚点（天）**，所有 TTL 从它起算 |
| `LogEntry.At` | `LogEntry` | 日志保留锚点，与 `FinishedAt` 同基准 |
| `Checksum` | `ResultRecord` / `ColdObject` / `IndexEntry` | 载荷 sha256，幂等去重与同键异内容冲突判定 |
| `Location` / `ColdKey` / `ArchivedAt` | `ResultRecord` | 层级与冷对象确定性键，搬迁状态 |
| `IndexedAt` | `IndexEntry` | 索引回填时间（排查用） |

不允许在各存储里各自维护 `expires_at` 再各自配置天数；到期时间一律由
`Policy.*TTL(status)` + 统一锚点推导，保证两版策略切换时判定口径一致。

### 3.3 可用率的可证明口径

设一次复盘请求的证据年龄为 `a`、状态为 `s`。复盘可成立当且仅当：

- 结果可读：`a < ResultTTL(s)`（热表）**或**
  `ColdIndexed 且 a < ColdTTL(s) 且 a < IndexTTL(s)`（冷路径）；
- 日志可读：`a < LogTTL(s)`。

对齐策略下，对任意 `a < ReviewWindowDays`（普通任务）或 `a < ReviewWindowDays+FailedExtraDays`
（失败任务），上述每个 TTL 都 ≥ 对应窗口，故**窗口内复盘可用率恒为 100%**——这是不变量证明，
不依赖数据分布；下面的固定种子审计是对该结论的 population 核对与旧版损失复现。

## 4. 对齐前后复盘可用率核对

方法：`internal/retention/audit.go` 用固定种子生成 2000 个复盘请求
（失败占比 25%；复盘滞后为截断指数分布：成功均值 2.6 天、失败均值 10 天，
显式建模「失败后复盘更晚」；年龄范围 1~90 天）。同一批请求分别用四个版本的
**生产 TTL 函数** `Evaluate` 判定；另外把请求落成真实的 `ResultTable/LogStore/ColdStore/ColdIndex`，
跑真实 `CleanLegacy` / `Cleaner` / `Archiver` 做端到端交叉核对。

| 版本 | 可复盘 | 总可用率 | 成功可用率 | 失败可用率 | 30 天窗口内可用率 |
|---|---:|---:|---:|---:|---:|
| **V0 事故现状**（7/30 错位 + 不分状态 + 冷搬迁无索引） | 1568/2000 | **78.40%** | 89.53%（1342/1499） | **45.11%**（226/501） | **79.55%**（1568/1971） |
| V1 仅对齐结果↔日志（均 30，无失败加长，无冷层） | 1971/2000 | 98.55% | 100.00% | 94.21% | 100.00%（1971/1971） |
| V2 V1 + 失败成对加长 30 天 | 2000/2000 | 100.00% | 100.00% | 100.00% | 100.00% |
| **V3 全量对齐**（30/30 + 失败 60/60 + 冷对象↔索引 90/90 幂等回填） | 2000/2000 | **100.00%** | 100.00% | 100.00% | **100.00%（1971/1971）** |

V0 缺陷命中（同一请求可多项）：`result_ttl_short` 432 次（21.6%）、
`cold_index_missing` 432 次（21.6%）、`log_ttl_expired` 29 次（1.5%，30 天以上长尾）。

真实清理器扫库（把记录年龄设为复盘滞后，审计时钟 90 天）：

| 口径 | 成功任务被清 | 失败任务被清 |
|---|---:|---:|
| 旧 `CleanLegacy`（结果统一 7 天、不看状态） | 157/1499 = **10.47%** | 275/501 = **54.89%** |
| 对齐 `Cleaner`（失败有效 TTL 60 天） | 0（本队列成功 lag 均 <30） | 0 删除，其中 **29 条**在 30~60 天区间被 `FailedProtected` 保住 |

端到端交叉核对：对齐管线首次搬迁 2000 对象 + 2000 索引；二次重复搬迁 2000 条全部幂等跳过；
清理后从真实存储逐请求回放得 2000/2000，与纯策略判定 V3 的 2000/2000 **完全一致**
（`StoreCheck.CrossCheckMatch=true`，CLI 若不一致会以退出码 1 失败）。

> 分布假设说明：21.6% 是在上述显式、固定、可复现的滞后分布下复现的工单数级；
> 它与工单观测的「两成」一致。分布参数集中在 `DefaultAuditConfig()`，
> 接入真实复盘工单时间戳后可直接替换生成器，用同一套 `RunAudit` 逻辑重算。

## 5. 冷存储幂等回填与批次索引（实现要点）

代码：`internal/retention/cold.go`、`internal/retention/archive.go`。

**幂等三层保障**（测试 `TestMigrateBatchIdempotentAndBatchQueryable`、
`TestBackfillIndexRepairsMissingIndex`、`TestColdStoreSameKeyDifferentContentConflict`）：

1. **确定性对象键**：`ColdKey(batchID, runID) = cold/results/<batch>/<run>`。
   同一 Run 的重复搬迁永远写同一个键；`ColdStore.Put` 同键同校验和返回 `existed=true` 不新增，
   同键不同校验和返回 `model.ErrConflict`（防止同一结果出现两份不一致内容）。
2. **索引去重键 + 批次集合**：`DedupKey = batchID \x00 runID \x00 checksum`；
   `ColdIndex.Upsert` 对同 DedupKey 幂等；`byBatch[batch]` 是 `map[dedupKey]*Entry` 集合，
   重复回填不会在批次下产生第二条；同批次同 Run 不同内容同样报 `ErrConflict`。
3. **搬迁台账**：`Archiver.ledger` 记录已完成的 DedupKey，重复 `MigrateRun` 直接短路为 `skipped-duplicate`。

**批次号查询**：

```go
entries := idx.ByBatch("B-0001")          // 按批次号取全部索引（按 RunID 排序）
entries, objs, err := arch.LookupByBatch("B-0001") // 索引 + 冷对象一起取回
```

**事故修复回填**：旧搬迁只写了对象、没写索引时，直接 `arch.BackfillIndex(now)`
扫描 `ColdStore.All()` 补索引；该函数对已有条目全部跳过，可安全反复执行
（测试验证首次补 2 条、第二次 0 新增）。生产落地时 `ColdStore`/`ColdIndex`
可替换为 S3/OSS + 索引表（或 ES/DB），只要保持「确定性键 + 去重键 + 同键异内容冲突」语义。

## 6. 失败任务区分清理

`internal/retention/cleanup.go`：

- 新 `Cleaner.Clean(now)` 对每条记录按 `Status` 取有效 TTL：失败任务在
  热结果、日志、冷对象、冷索引四组 TTL 上统一加 `FailedExtraDays`（默认 30 天），
  保证失败证据对不会被「只加长一侧」的新错位清掉；
- 报告 `FailedProtected` / `FailedColdKept` 统计「已过基础 TTL、靠失败加长保住」的记录，
  可观测修复效果；
- 加长不是永久保留：边界测试锁定失败记录 age=60（`>=` 边界）时结果与日志成对到期清理；
- 旧逻辑保留为 `CleanLegacy` 仅用于对比与回归（测试 `TestLegacyCleanPurgesFailedWithoutDistinction`
  锁定其不分状态、age=10 时成功/失败都被 7 天 TTL 清掉的行为）。

## 7. 代码地图与验证

```
internal/retention/policy.go      成对 Policy、AlignedFields 字段集合、PairChecks/Validate、状态有效 TTL、Expired
internal/retention/record.go      ResultRecord/LogEntry、ResultTable/LogStore、sha256 校验和
internal/retention/cold.go        ColdStore（确定性键幂等）、ColdIndex（DedupKey + ByBatch）
internal/retention/archive.go     Archiver：MigrateRun/MigrateBatch/MigrateAll、BackfillIndex、LookupByBatch
internal/retention/cleanup.go     Cleaner（状态感知成对清理）、CleanLegacy（事故口径对比）
internal/retention/audit.go       固定种子情景、四版本 Evaluate、RunAudit、Render
internal/retention/retention_test.go  12 个测试覆盖全部硬要求与数字回归
cmd/retention-audit/main.go       核对命令（策略校验/交叉核对失败时退出码 1）
api/api.go                        对外入口别名与构造函数（AlignedRetentionPolicy/RunRetentionAudit 等）
```

```bash
make test                 # go vet ./... + go test ./...（全绿）
go test ./internal/retention/ -v
go run ./cmd/retention-audit   # 重新生成核对表（本文件数字的唯一来源）
```

## 8. 上线配置建议（映射到现有骨架）

1. 用 `retention.AlignedPolicy()` 作为默认配置，配置中心只允许通过 `Policy.Validate()`
   的组合上线；调整任一 TTL 时 `PairChecks` 会强制其配对组同时满足下限。
2. 搬迁任务按 `ArchiveAfterDays` 选龄，调用 `Archiver.MigrateBatch`（或分页 `MigrateAll`），
   失败可重试——幂等保证重试不产生重复；搬迁后必须同流程写索引（`MigrateRun` 已绑定）。
3. 修复存量：先对现有冷存储跑一次 `BackfillIndex`，再开放 `ByBatch` 查询。
4. 清理定时任务改用 `Cleaner.Clean`，废弃按单一 `retention_days` 全状态删除的旧作业；
   清理报告中的 `FailedProtected` 接入监控，持续核对失败证据保留量。
5. 接入真实复盘工单时间戳后，把 `GenerateRequests` 的分布替换为真实滞后统计，
   复跑 `RunAudit` 出具上线前后可用率对比。
