# 回填分片边界重叠事故：行号版 vs 业务键版对照、分片键字段消融、批次回查与暂停

> 题面事故：两次回填的分片边界一重叠，同一段被算两遍，汇总虚高（两轮完全重叠时直接翻倍）；
> 分片键没有唯一约束。要求：把**按行号**与**按业务键**两版摊开（重复计算占比两成五）；
> 证明分片键必须**唯一且可复算**；点明分片键包含哪些字段，并核对**少一个字段时重复计算的条数**；
> 键要能随业务增长扩展（只按行号切在增量场景必然重叠）；队列分片要**按批次号回查**；
> 分批回填要能**暂停**，热更期间不继续压库。
>
> 本文所有数字均由本仓库新增 Go 代码确定性实算、测试逐格锁定，可逐位复现：
>
> ```bash
> make test                                                     # go vet + 全量测试（全绿）
> go test -race -count=1 -v ./internal/backfill/              # 20/20 PASS，含并发 race
> go run ./cmd/backfillstat                                    # 文本对照表
> go run ./cmd/backfillstat -out docs/backfill_stats.json      # 机器可读全量结果
> ```
>
> 产物：`internal/backfill/`（key/shard/ledger/sink/runner/fixture/ablation/drift/analysis）、
> `cmd/backfillstat/`（统计命令）、`docs/backfill_stats.json`、`docs/backfill_report.txt`、
> `docs/backfill_test.log`、`docs/full_make_test.log`。

---

## 0. 结论先行（逐条对题）

1. **两版摊开的锚点是 25%**。同一份确定性台账（首轮 400 条、二轮窗口 200 条）上，
   行号版两轮边界在业务空间重合 **100 条**，`100 / 首轮 400 = 25.00%`——即题面「重复计算占比两成五」。
   行号版朴素汇总把 600 次处理全加起来得 **600**，而轨迹并集真值是 **500**，汇总相对真值虚高 **+20.00%**；
   题述极端形态（同一条记录两轮全重叠）朴素汇总 **1→2，恰好翻倍**（测试 `TestHeadlineRowVersionAnchorTwentyFivePercent` 锁定）。
   业务键版（业务键切分 + `(batch_id,shard_key)` 台账回查 + 业务唯一键幂等汇总 + 重投去重）收敛为
   **500 行 / SUM=500 / 重复 0**；16 个分片消息各重投一次，台账按批次回查跳过 **16** 片。
2. **分片键的权威字段集合是三个业务坐标的有序元组**：
   `BK = (tenant_id, biz_date, biz_id)`，规范编码 `gotask-bf:<tenant>|<biz_date>|<biz_id>`。
   三者联合在业务表上唯一确定一条回填事实；编码是纯函数，任意进程/批次/重算结果一致（可复算）。
   **批次号 `batch_id` 不进数据分片键**，它是队列分片台账的批次维度，唯一约束是二元组
   `(batch_id, shard_key)`——这正是「队列里的分片按批次号回查」的落点。
3. **少一个字段的代价是确定性的撞键**（400 条台账实算，见 §5）：
   缺 `tenant_id` → 候选键只剩 `(biz_date,biz_id)`，键值 400→**200**，审计冗余/撞键 **200 条**，
   Upsert 误并覆盖 200 次、丢失 200 个身份、SUM 400→**200**；
   缺 `biz_date` → 键值→**100**，冗余 **300 条**，误并 300、丢 300 身份、SUM→**100**；
   缺 `biz_id` → 键值→**8**，冗余 **392 条**，误并 392、丢 392 身份、SUM→**8**。
   完整三字段键是唯一同时做到「0 撞键、0 误并、SUM 正确」的规格。
4. **行号在增量场景必然重叠/错位**：行号是快照内位置量，追加/迟到插入/重排都会让同一位置指向不同业务记录。
   漂移实验（80 条快照在位置 40 插入 20 条）中，同一位置窗口 `[30,59]` 在两快照下的业务键交集只有 **10/30**，
   20 条旧记录被挤出、20 条新记录混入。业务键桶映射则在输入打乱、快照增长、独立重算三种核对下**逐键不变**。
   业务键基数随 `(租户, 业务日, 主键)` 无限增长，天然支持业务扩张；桶数 `K` 只是均摊参数。
5. **队列分片按批次号回查**：台账主键 `(batch_id, shard_key)` 提供唯一约束语义；消费者每片先 `Lookup/Claim`，
   已 `done` 即跳过。实测同一 `shard_key` 在 B1/B2 各登记一行（允许），同批次重复领取已完成片返回
   `ErrShardAlreadyDone`（拒绝）；50 个 goroutine 并发领取同片恰好 1 个成功者（`-race` 通过）。
6. **分批回填可暂停、热更不压库**：`Control` 闸门在每个分片开始前 `Wait`，暂停期间不进入 `Handle`（即不触库）。
   确定性演示：首片在途时暂停，观察窗内库调用冻结为 **1**，恢复后 6 片全部恰好执行一次；
   另有「启动前暂停→0 调用」「暂停中 ctx 取消→`context.Canceled` 且 0 调用」「10 等待者 Resume 全放行」测试。

---

## 1. 事故模型与确定性台账

仓库原有 `internal/backfill` 只有行号区间模型：`Range{From,To int}` + `NewPlan(total,chunk)` 把 `[0,total)`
按位置切段，`Overlap/Merge` 只判断整数区间相交。它能检测**区间数值**重叠，却无法回答
「两个批次的 `[300,399]` 是不是同一段业务数据」——因为区间键里没有任何业务身份，也没有台账唯一约束。

本次分析用一份无随机、可逐位复现的维度网格台账（`fixture.go`）复刻事故轨迹：

| 维度 | 取值 | 基数 |
|---|---|---:|
| `tenant_id` | `t-a`、`t-b` | 2 |
| `biz_date`（T1） | `2026-12-01`…`2026-12-04` | 4 |
| `biz_id`（每租户每日期） | `ord-00001`…`ord-00050` | 50 |
| 增量业务日（T2） | `2026-12-05`（2 租户 × 50） | +100 |

每条记录 `Metric=1`，因此**条数与汇总值同值**，重叠条数直接等于加性汇总的虚高量。

```
T1 快照 Base = 2×4×50 = 400 条（网格顺序：tenant 外、date 中、biz_id 内）
B1 = BF-20261207-FULL，行号 chunk=100 -> 4 片：
     [0,99] [100,199] [200,299] [300,399]
     末片 [300,399] = t-b 的 12-03 + 12-04，恰好 100 条
T2 快照 Grown = Base 前缀 400 + 12-05 新数据 100 = 500 条（尾部追加，前缀行号不变）
B2 = BF-20261208-INCR，行号尾部窗口 [300,500)，chunk=100 -> 2 片：
     [300,399]  ── 与 B1 末片在业务键空间完全重合（同一批 100 条）
     [400,499]  ── 12-05 的 100 条新数据
```

重叠集合按**完整业务键交集**提取（不依赖行号），实算 `OverlapRows=100`。

---

## 2. 两版摊开：行号版 vs 业务键版

`cmd/backfillstat` 与 `Headline()` 对同一轨迹跑两条链路，结果（`docs/backfill_stats.json -> headline`）：

| 指标 | 按行号切分（事故现状） | 按业务键 + 批次台账 + 幂等（修复） |
|---|---:|---:|
| 首轮 B1 规模 | 400 条 / 4 行号片 | 400 条 / 8 哈希桶片（K=8，桶均非空） |
| 二轮 B2 窗口 | 200 条 / 2 行号片 | 200 条 / 8 桶片 |
| 两轮边界重叠（业务键口径） | **100 条** | 0 未收敛重复（重叠段由幂等汇总收敛） |
| **重复计算条数** | **100** | **0** |
| **重复计算占比（重叠/首轮规模）** | **25.00%（两成五）** | 0.00% |
| 累计派发处理条数 | 600（4×100+2×100） | 16 个唯一分片；消息重投一遍共 32 投递 |
| 派发口径冗余率（100/600） | 16.67% | — |
| 轨迹并集真实条数 / 真值 SUM | 500 / 500 | 500 / **500** |
| 朴素累加汇总（无唯一约束） | **600** | — |
| 汇总相对真值偏差 | **+20.00%** | 0.00% |
| 修复链路插入 / 覆盖 | — | 插入 500 / 覆盖 100（重叠段重算命中同槽） |
| 重投消息被批次回查跳过 | 无台账，重复照样算 | **16 片跳过**，实际执行 16 片 |
| 两批台账对账 | 不存在 | `ReconcileBatch` 两批均 OK |
| 最小例：1 条记录两轮全重叠 | 朴素 SUM **2（翻倍）** | 幂等 SUM 1 |

**分母说明（避免「25% / 翻倍 / +20%」三个数被误读为矛盾）**：

- 题面锚点「重复计算占比两成五」= 重叠段 100 条 ÷ **首轮全量 400 条** = 25%，
  即被重复的那一段占首轮回填规模的四分之一；
- 若以**全部派发处理量 600** 为分母，冗余派发占 16.67%；
- 汇总偏差以**并集真值 500** 为分母：朴素汇总 600 虚高 100，即 +20%；
- 「汇总直接翻倍」是重叠比例 100% 的极端形态：最小例（单条 / 单段两轮完全重叠）实测 1→2。
  本次轨迹是 25% 边界重叠，所以表现为 +20% 的汇总虚高而非整表翻倍——机理与翻倍完全相同。

**分层归因实验**（同一条行号轨迹，只换汇总侧）：把 6 个行号片的 600 次处理改走
`IdempotentSummary`（以完整业务键为唯一槽的 Upsert），SUM 立即回到 **500**，
其中插入 500、覆盖 100。这说明：边界重叠本身不致命，**没有业务唯一约束让重叠可累加**才是汇总翻倍的直接原因；
而业务键分片 + 批次台账从源头让段身份稳定、让队列重复可被回查。两层防线缺一不可，§4/§6 分别展开。

---

## 3. 形式化：为什么分片键必须唯一且可复算

设一条回填事实 `r` 的稳定业务身份为 `T(r)=(tenant_id,biz_date,biz_id)`，
分片路由函数为 `f(r) = h(canonical(S(r))) mod K`，其中 `S` 是键字段投影、`h` 是确定性 FNV-1a。

**唯一性（键与身份一一对应）。** 幂等/不重复计算要求：对同一业务事实的任意两次处理
（跨批次 B1/B2、队列重投、失败重试），系统能把它们识别为同一对象。精确键匹配的充要条件是
`K(r₁)=K(r₂) ⇔ T(r₁)=T(r₂)`——候选键必须是 `T` 的**单射**。完整三元组在 400 条台账上
实测 400 个不同键（`TestFullBizKeyUniqueAndValid`），满足单射；剔除任一字段后映射不再单射
（§5 的撞键计数即单射被破坏的规模）。数据库侧对应 `PRIMARY KEY (tenant_id,biz_date,biz_id)`，
且三列 `NOT NULL`——SQL 唯一索引中多个 `NULL` 互不相等，可空键列会让缺字段记录绕过约束继续插入。

**可复算（同一输入在任意重算下得到同一分片）。** 要求 `f` 是纯函数：无随机盐、无时间分量、
无节点本地配置，规范编码与哈希在入队方和消费方是同一份实现。于是对任意两次重算：

```
r 相同 + S=FullKeySpec + h=FNV-1a + K 固定
  ⇒ canonical(S(r)) 相同 ⇒ h(...) 相同 ⇒ f(r) 相同 ⇒ ShardKey 相同
```

代码用三组实测锁定该性质（`TestShardKeyDeterministicRecomputable` / `TestRowNumberWindowDriftInIncremental`）：

1. 同一记录连续两次 `Bucket` 结果一致；
2. 把 400 条记录用互素仿射置换 `j=(37i+11) mod 400` 打乱顺序后，**记录→桶映射逐键相同**（`BizOrderIndependent=true`）；
3. `Base` 与增长后的 `Grown` 中同一批旧记录桶号全部一致（`BizStableAcrossGrowth=true`）；
4. 用 `BizShardTasks` 独立构造两次，分片键集合完全相等（`BizRecomputeFromScratch=true`）。

**反例对照——行号键不可复算为业务身份。** `RowPositionKey(pos)` 的输入是位置量，
而位置由快照顺序与长度决定。增量场景下表在两次回填之间发生追加/插入/重排，
同一业务记录的行号会变、同一行号指向的业务记录也会变（§7 漂移实验）。
因此行号键在「跨批次识别同一段」这个用途上既不唯一（一个区间键可覆盖不同业务集）也不可复算
（换快照即变），这正是两次回填边界重叠却无法被发现的根因。

---

## 4. 分片键包含哪些字段（权威答案）

### 4.1 数据分片键：三个业务坐标，缺一不可

```go
type BizKey struct {
    Tenant string // tenant_id：租户/业务线命名空间隔离
    Date   string // biz_date：业务日期分区（稳定业务坐标，不是回填执行日）
    BizID  string // biz_id：业务主键，在 (tenant_id,biz_date) 内唯一（如订单号）
}
func (k BizKey) String() string {
    return "gotask-bf:" + k.Tenant + "|" + k.Date + "|" + k.BizID
}
```

| # | 字段 | 为什么必须在分片键里 | 缺失的实算后果（§5） |
|---|---|---|---|
| 1 | `tenant_id` | 多租户命名空间；同一业务日、同一 `biz_id` 在不同租户是不同事实（台账中 `ord-00001` 在 t-a/t-b 各存在 5 天） | 键值 400→200，200 条跨租户撞键、SUM 腰斩到 200 |
| 2 | `biz_date` | 区分不同业务日/数据分区（含补跑轮次对应的日期）；同一 `biz_id` 可跨日重复 | 键值→100，300 条跨日撞键、SUM→100 |
| 3 | `biz_id` | 步骤/分片结果的行粒度业务坐标；没有它一个 `(租户,日期)` 下 50 个对象被压成一个槽 | 键值→8，392 条同日内不同主键撞键、SUM→8 |

编码约束：三字段 `NOT NULL`，取值禁止 `|`、空白与控制符（`NewBizKey.Valid` 显式报错，
有分隔符注入测试），保证键串相等 ⇔ 三元组相等。

### 4.2 批次号的位置：进台账二元组，不进数据分片键

题面「队列里的分片要按批次号回查」由两层键共同满足，**不可混为一个键**：

| 键 | 组成 | 唯一性范围 | 用途 |
|---|---|---|---|
| 数据分片键 `ShardKey`（业务键版） | `gotask-bizshard:T_D_B:k8:b<桶号>`，桶号由 `BK` 的 FNV-1a 取模派生 | 同一规格/桶数下确定性 | 把业务键空间均摊到 K 个队列分片；**同一业务段在 B1/B2 得到相同 ShardKey**，支持跨批对账 |
| 队列台账主键 | `(batch_id, shard_key)`，如 `(BF-20261207-FULL, …:b03)` | **批次内**唯一 | 队列领取/回查/状态机；重复投递命中 `done` 即跳过 |

`batch_id` 是「一次回填动作」的技术身份（对应 `BatchFull1/BatchIncr2`），它随每次回填变化；
若把它塞进数据分片键，同一业务段在两个批次里键串不同，跨批重叠就再也无法用键关联——
等于把事故里「按行号切、两批对不上」的问题在业务键版重演一遍。实测（`TestLedgerUniqueScopeIsBatchScoped`）：
同一 `shard_key` 在 B1、B2 各 `Claim` 成功（台账两行）；B1 该片 `MarkDone` 后重复 `Claim`
返回 `ErrShardAlreadyDone`。

### 4.3 禁止进入业务分片键的字段（随行记录即可）

| 字段 | 性质 | 入键后果 |
|---|---|---|
| 快照行号 / `Range{From,To}` | 位置量，随快照变化 | 增量必然漂移重叠（§7），即现状病灶 |
| 自增 `id` | 每次写入新发号的代理键 | 重跑/重算必然失配，每条副本都新增 |
| `run_id` / 执行实例号 | 每次执行换新 | 同一段的两次执行键不同，去重失效 |
| `write_batch` / 回写批次号 | 每次回填动作一个新戳 | 同上；它只用于按批反查与覆盖审计，放在台账/行戳里 |
| `written_at` 时间戳 | 墙钟，每次不同 | 时间型键在重算上全部失配 |

### 4.4 落地 DDL（与内存实现一一对应）

```sql
-- 队列分片台账：按批次号回查的唯一约束
CREATE TABLE backfill_shard (
  batch_id  VARCHAR(64)  NOT NULL,   -- 回填批次号 BF-YYYYMMDD-xxx
  shard_key VARCHAR(256) NOT NULL,   -- 业务键派生的稳定分片键（行号版为 rowrange:a-b）
  status    VARCHAR(16)  NOT NULL,   -- pending/running/done/failed
  attempts  INT          NOT NULL DEFAULT 0,
  rows      INT          NOT NULL DEFAULT 0,
  updated_at DATETIME    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (batch_id, shard_key),
  INDEX idx_batch_status (batch_id, status)
);

-- 回填结果汇总：业务身份唯一约束兜底，幂等 Upsert
CREATE TABLE backfill_summary (
  tenant_id VARCHAR(64)  NOT NULL,
  biz_date  VARCHAR(16)  NOT NULL,
  biz_id    VARCHAR(128) NOT NULL,
  metric    BIGINT       NOT NULL,
  updated_batch VARCHAR(64) NOT NULL DEFAULT '',
  PRIMARY KEY (tenant_id, biz_date, biz_id)
);
-- 写回：INSERT INTO backfill_summary(...) VALUES(...)
--       ON DUPLICATE KEY UPDATE metric=VALUES(metric), updated_batch=VALUES(updated_batch);
```

幂等必须由**数据库唯一约束 + 原子 Upsert** 兜底，不能用「先 SELECT 查键再 INSERT」两步走
（并发窗口会穿透；内存版用 mutex 验证 50 goroutine 同键并发收敛为 1 行，生产等价物是唯一索引）。

---

## 5. 字段缺失消融：少一个字段时重复/撞键多少条（实算锁定）

实验在**同一份 400 条标准台账**上，对每个候选键做两种核对（`ablation.go`）：

- **审计口径** `AuditSpec`：候选键投影后 `冗余条数 = 输入行数 − distinct 候选键`，
  并统计挂了多个不同完整身份的撞键组；
- **回放口径** `ReplayBySpec`：把同一有序记录流按候选键做 Upsert 收敛，
  统计收敛行数、命中同一真值的正确覆盖、命中**另一真值**的跨身份误并、丢失身份数与最终 SUM。

| 候选键规格 | 键值数 | **冗余/撞键条数** | 冗余率 | 撞键组 | Upsert 收敛行 | 跨身份误并覆盖 | 丢失身份 | 收敛 SUM |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **完整 `(tenant,biz_date,biz_id)`** | 400 | **0** | 0.00% | 0 | 400 | **0** | **0** | **400** |
| 缺 `tenant_id` → `(biz_date,biz_id)` | 200 | **200** | 50.00% | 200 | 200 | 200 | 200 | 200（−50%） |
| 缺 `biz_date` → `(tenant,biz_id)` | 100 | **300** | 75.00% | 100 | 100 | 300 | 300 | 100（−75%） |
| 缺 `biz_id` → `(tenant,biz_date)` | 8 | **392** | 98.00% | 8 | 8 | 392 | 392 | 8（−98%） |

**代数核对**（`TestKeySpecProjectionCardinality`）：投影键基数等于入选字段维度基数乘积——

```
完整:        2 × 4 × 50 = 400
缺 tenant:   4 × 50     = 200   （每个 (date,biz_id) 下 2 个租户撞组，每组多余 1 行 -> 200 条冗余）
缺 date:     2 × 50     = 100   （每个 (tenant,biz_id) 下 4 个日期撞组，每组多余 3 行 -> 100×3 = 300）
缺 biz_id:   2 × 4      = 8     （每个 (tenant,date) 下 50 个主键撞组，每组多余 49 行 -> 8×49 = 392）
```

读数：删掉一个必含字段并不会让「同一条重算副本」漏收敛（三个字段对同一记录都是稳定的），
而是让键**过粗**，把不同业务身份撞成同一槽位——审计口径把这些撞键计为冗余，
条数从完整键的 0 跳升到 200/300/392；写回口径则表现为跨身份覆盖、身份丢失与汇总少计
（最后写入者胜出，标准样本 `Metric=1`，SUM 正好塌缩到键值数）。
因此「核对少一个字段时重复计算的条数」的答案是：**缺 `tenant_id` 200 条、缺 `biz_date` 300 条、
缺 `biz_id` 392 条；完整三字段键为 0**。这与 §2 行号版跨批重叠的 100 条是两类不同故障
（前者是键不唯一导致的撞键/误并，后者是位置切分跨批重叠导致的重复累加），修复手段同构：
**键必须是业务身份的单射，且有唯一约束兜底**。

---

## 6. 队列分片按批次号回查（重复算过也能发现）

`ledger.go` + `runner.go` 实现队列消费的标准幂等路径：

```
投递 ShardTask{BatchID, ShardKey, Members/边界}
  → Control.Wait(ctx)            // 暂停闸门（§8）
  → Ledger.Lookup(batch,key)     // 按批次号回查：done ⇒ 直接跳过（队列至少一次重投）
  → Ledger.Claim(batch,key)      // 唯一约束语义：不存在→running；done→ErrAlreadyDone；running→ErrInFlight
  → Handle(task)                 // 查库 + 业务键 Upsert 汇总（真正压库的动作）
  → Ledger.MarkDone(batch,key,rows) / MarkFailed
```

实测证据：

- **重投去重**（`TestRunnerRedeliveryRechecksByBatch` / 头条业务版）：B1 的 8 个业务分片各投递两遍，
  第一遍执行 8 片、第二遍全部 `SkippedDone`；汇总仍为 400 行/400；`ReconcileBatch` 全 done。
  两批合计 16 个唯一片、32 次投递，执行 16、跳过 16（`biz_redelivery_skipped=16`）。
- **批次维度正确**：同一 `shard_key` 跨 B1/B2 允许各一行；同批次重复领取被拒（`LedgerDemo` 两项均 true）。
- **并发安全**：50 个 goroutine 同时 `Claim(BatchFull1,"same-shard-key")`，恰好 1 个 winner、49 个
  `ErrShardInFlight`、0 异常（`TestConcurrentClaimSingleWinner`，`go test -race` 通过）。
- **对账**：`ReconcileBatch(batchID, tasks)` 把入队计划与台账逐片核对，输出 done/failed/pending/missing
  与 `OK`；计划内重复分片键也会使 `OK=false`。这就是「重复算过也发现不了」的反面：
  按批次号回查 + 批次对账后，重复投递在领取前被跳过，跨批重叠由 §2 的业务键交集审计与
  `backfill_summary` 唯一约束双重暴露。

> 生产提示：队列消息本身可能重复、消费者可能崩溃在 `MarkDone` 前；`Claim` 把失败/pending 片
> 重置为 running 并累加 `attempts`，配合 `(batch_id,shard_key)` 主键与结果表 Upsert，
> 实现「至少一次投递 + 恰好一次汇总效果」。

---

## 7. 随业务增长扩展：为什么只按行号切在增量场景必然重叠

业务键方案的扩展轴是业务坐标基数：新租户、新业务日、新 `biz_id` 只是产生新的三元组，
键空间无需迁移即可容纳；哈希桶数 `K`（默认 8）只负责把键均摊到队列分片/库表，
可用 `BizShardTasks(..., K)` 调大；桶号不进入结果唯一键，扩 K 后按同一纯函数重算并迁移桶归属即可，
汇总正确性由 `(tenant,biz_date,biz_id)` 唯一约束保证，与桶号无关。

行号方案没有这个性质。`drift.go` 的确定性漂移实验：

```
S1 = 2 租户 × 2 业务日 × 20 主键 = 80 条，按网格顺序排列
在位置 40 插入 20 条迟到的 12-03 记录 -> S2 = 100 条（旧记录位置整体后移）
两次都取同一位置窗口 Range{From:30, To:59}（30 个行号）：
  S1 窗口 = S1[30:60]，30 条旧记录
  S2 窗口 = S1[30:40]（10 条旧）+ 迟到 20 条
  业务键交集仅 10；S1 窗口中 20 条旧记录被挤出窗口（位移到 [60,79]），
  S2 窗口混入 20 条新插入记录
  ⇒ RowWindowMeaningStable = false
```

机理：行号是 `ORDER BY <某顺序>` 物化结果的位置，增量期的追加、迟到数据插入、删除、
排序键不唯一或重排都会改变「位置 → 业务记录」的映射。于是两个批次各自按行号切出的窗口
（无论用尾部 watermark、OFFSET/LIMIT 还是固定 chunk）之间没有稳定的业务对应关系，
**边界重叠不是配置失误，而是行号键在增长场景下的结构性必然**。标准事故台账的 25% 重叠
（尾部追加且二轮取 `[300,500)`）只是其中最温和的一种；插入漂移实验展示了更典型的错位。
业务键分片在同一实验里对公共记录给出完全相同的桶映射（§3 三项核对全 true），
从根上消除了「同一分析段在两批里边界对不上」。

---

## 8. 分批回填可暂停：热更期间不压库

`runner.go` 的 `Control` 是片间暂停闸门（mutex + 可关闭唤醒 channel，协程安全）：

- `Pause()` 幂等置位；`Resume()` 关闭唤醒 channel 并换新，唤醒所有等待者；
- `Wait(ctx)` 在运行态立即返回，暂停态阻塞到 `Resume` 或 ctx 取消
  （返回 `context.Canceled` 等 cause）；
- `Runner.Run` 在**每个分片开始前**调用 `Wait`，闸门之后才 `Lookup/Claim/Handle`。
  因此暂停期间不会发起任何新的查库/写回；正在执行的那一片允许跑完（小批量、边界在片间，
  避免半片）。

测试与演示证据（`docs/backfill_stats.json -> pause_demo` 及 `ledger_runner_test.go`）：

| 用例 | 断言 | 结果 |
|---|---|---|
| `TestPauseDemoDeterministicCounts` | 6 片，首片在途时暂停，观察窗内 Handle 调用=1，恢复后总调用=6、执行=6、completed | PASS |
| `TestRunnerPauseStopsDBPressure` | 通道同步 + 100ms 轮询：暂停窗口内 `calls` 恒为 1；Resume 后 5 片全执行 | PASS（`-race`） |
| `TestRunnerPauseBeforeStart` | 先 Pause 再 Run，50ms 内 Handle 调用=0；Resume 后 3 次调用 | PASS |
| `TestRunnerCancelWhilePaused` | 暂停中 cancel ctx，Run 返回 `context.Canceled`，Handle 0 次 | PASS |
| `TestControlResumeWakesWaiters` | 10 个等待者暂停期 0 放行，Resume 后全部放行 | PASS |

接入热更流程的方式：发布/热更钩子在排空在途分片后调用 `control.Pause()`（或通过配置中心下发
暂停开关，与 `internal/dataversion` 的版本兼容闸门配合：主版本不一致时本就不应跑新回填），
发布完成、库压回落到预算内再 `Resume()`；停机流程则用可取消 ctx 连带终止。
`Handle` 内应把数据库访问收敛为小批量 + 限速，使「暂停点」之间的在途压力可控。

---

## 9. 落地顺序建议（最小改动、可回滚）

1. **加键列与约束**：`backfill_summary` 增加 `tenant_id/biz_date/biz_id` 三列（先可空），
   从回填台账/源数据回填业务坐标；用 `cmd/backfillstat` 的 `AuditSpec(FullKeySpec)` 口径
   跑真实快照，确认三字段非空且键唯一（若建唯一索引失败，正是存在重复/空值的对账信号）。
2. **清重 + 建唯一约束**：按三元组保留最新一行清理历史重复，三列改 `NOT NULL` 后建
   `PRIMARY KEY (tenant_id,biz_date,biz_id)`；写回全部改原子 Upsert。
3. **分片键业务化**：新回填计划用 `BizShardTasks(spec=FullKeySpec, K)` 生成桶片，
   键串由规范编码 + FNV 派生；保留旧 `Range/Plan` 仅用于行号版对照与历史台账解析。
4. **台账与批次回查**：建 `backfill_shard(batch_id,shard_key,status,attempts,rows)`，
   主键 `(batch_id,shard_key)`；消费者走 `Lookup→Claim→Handle→MarkDone`，
   定时 `ReconcileBatch` 出缺失/失败/重复片报表；队列消息带 `batch_id`。
5. **暂停闸门**：Runner 接入 `Control` 与发布钩子/配置开关，热更期间片间停片；
   用计数假实现把「暂停零库调用」纳入回归测试。
6. **回归守卫**：把 `TestHeadlineRowVersionAnchorTwentyFivePercent`（25% 锚点）、
   `TestAblationLeaveOneOutLocked`（200/300/392）、`TestHeadlineBizVersionConverges`（0 重复/跳过 16）、
   `TestRowNumberWindowDriftInIncremental`、`TestLedgerUniqueScopeIsBatchScoped`、
   `TestRunnerPauseStopsDBPressure` 纳入 `make test`；任何把行号/技术字段加进业务键、
   退回裸累加/裸 INSERT、或移除暂停闸门的改动都会让测试失败。

---

## 10. 复现与产物清单

```bash
cd /home/ys/feedback/uidreczz28ibklWiJ5h
make test                                                                 # vet + 全仓测试
go test -race -count=1 -v ./internal/backfill/                            # 20/20 PASS
go run ./cmd/backfillstat                                                  # 文本对照表
go run ./cmd/backfillstat -out docs/backfill_stats.json                   # JSON 全量结果
```

| 文件 | 内容 |
|---|---|
| `internal/backfill/key.go` | `Record`/`BizKey` 三字段权威键、规范编码与校验、`KeySpec` 投影、FNV 确定性桶、行号键 |
| `internal/backfill/shard.go` | `ShardTask`、行号版 `RowShardTasks/RowWindowTasks`、业务键版 `BizShardTasks`、业务键交集/并集 |
| `internal/backfill/ledger.go` | `Ledger` 批次-scoped 唯一台账、Claim/Lookup/Mark、`ByBatch`、`ReconcileBatch` |
| `internal/backfill/sink.go` | `NaiveAccumulator`（事故现状）与 `IdempotentSummary`（业务键 Upsert） |
| `internal/backfill/runner.go` | `Control` 暂停闸门 + `Runner`（暂停→批次回查→领取→执行→记账） |
| `internal/backfill/fixture.go` | 400/500 条确定性维度网格与两批事故轨迹 |
| `internal/backfill/ablation.go` | 字段缺失审计 `AuditSpec` 与 Upsert 回放 `ReplayBySpec`、消融表 |
| `internal/backfill/drift.go` | 插入漂移实验与顺序无关/增长稳定/独立复算核对 |
| `internal/backfill/analysis.go` | `Headline` 两版对照、业务链路回放、`PauseDemo`、`LedgerDemo`、`BuildStats` |
| `internal/backfill/analysis_test.go`、`ledger_runner_test.go` | 17 个新测试：25% 锚点、消融条数、收敛、漂移、台账、重投、暂停、取消、并发 race |
| `cmd/backfillstat/main.go` | 对照表命令与 `-out` JSON 导出 |
| `docs/backfill_stats.json` | 机器可读全量结果（scenario/headline/ablation/drift/pause_demo/ledger_demo/conclusions） |
| `docs/backfill_report.txt` | 一次完整运行的文本对照表 |
| `docs/backfill_test.log` | `go test -race -count=1 -v`：20/20 PASS |
| `docs/full_make_test.log` | `make test`（vet + 全仓 `go test ./...`）全绿 |

**一句话答案**：分片键必须是 `(tenant_id, biz_date, biz_id)` 的确定性规范编码（唯一且可复算、随业务基数扩展），
队列分片以 `(batch_id, shard_key)` 建唯一台账并按批次号回查，结果表以三字段唯一约束 + Upsert 兜底汇总；
在标准事故台账上，行号版边界重叠造成 **100 条重复计算 = 首轮 25%**、朴素汇总 600 对真值 500；
逐字段缺失的重复/撞键条数分别为缺 `tenant_id` **200**、缺 `biz_date` **300**、缺 `biz_id` **392**，
完整键为 **0**；修复链路汇总收敛 500、重投跳过 16 片，暂停闸门保证热更期间片间停片、零库调用。
