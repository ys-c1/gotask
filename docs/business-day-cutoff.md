# 跨日补跑的业务日切归属：边界裁定与条数核对

> 结论先行：补跑归属必须按**租户业务日切**，不能按服务器自然日/UTC 日期。
> 对停机 8 天的 1856 个补跑轮次做两版摊开对账：按租户本地自然日归属相对
> 业务日口径 **408 条错配，占 21.98%（两成二）**；按服务器 UTC 日期分日
> 另有 328 条与业务日不一致。408 条错配已逐条导出到
> `artifacts/results/mismatch.csv`，并由 Python 独立预言机
> （`artifacts/tools/oracle_check.py`）与 Go 实现（`cmd/bizaudit` +
> `internal/bizday` 测试）双向复算一致。

## 1. 业务日在什么时点切：边界裁定

**切分点定义为租户本地墙钟的 cutoff（配置中心按租户下发，默认 `06:00`）。**

- 业务日 `D` 是租户本地墙钟的**半开区间**：

  ```
  业务日 D = [ D 日 cutoff 本地时刻, D+1 日 cutoff 本地时刻 )
  ```

- **恰好等于 cutoff 的时刻归入以该本地日期命名的新业务日**
  （比较规则：`本地墙钟分钟数 < cutoff 分钟数` 才回退一天，等号不回退）。
- 自然日 = 租户本地日历日 `[00:00, 24:00)`，边界随租户 IANA 时区；
  不以服务器时区为准，也不用 UTC 日期代替。
- 跨境业务口径各自不同：时区与 cutoff 都是租户数配置，缺省回落 `default`
  （`Asia/Shanghai 06:00`）。事故对账所用配置快照为
  `artifacts/config/bizday.v1.json`（版本 1，2026-11-19 发布）：

| 租户 | 时区 | cutoff(v1) | 业务日 2026-12-01 的切分起点(UTC) |
|---|---|---|---|
| cn-cloud | Asia/Shanghai (UTC+8) | 06:00 | 2026-11-30T22:00:00Z |
| sg-market | Asia/Singapore (UTC+8) | 06:00 | 2026-11-30T22:00:00Z |
| jp-retail | Asia/Tokyo (UTC+9) | 05:00 | 2026-11-30T20:00:00Z |
| forwarder | Asia/Kolkata (UTC+5:30) | 05:00 | 2026-11-30T23:30:00Z |
| eu-store | Europe/Berlin | 03:00 | 2026-12-01T02:00:00Z（12 月 CET +1） |
| supply-hub | UTC | 04:00 | 2026-12-01T04:00:00Z |
| us-store | America/New_York | 07:00 | 2026-12-01T12:00:00Z（12 月 EST −5） |
| latam | America/Sao_Paulo | 06:00 | 2026-12-01T09:00:00Z（11/12 月 −3） |

**事故样例（错配方向）**：cn-cloud 轮次 `2026-11-27T17:00:00Z` 对应上海本地
`2026-11-28 01:00 CST`。按自然日它被算进 **11-28 当天批次**（即跨日补跑时
“昨天的任务进了今天的批次”）；按业务日 06:00 切，01:00 早于 cutoff，
它属于 **业务日 2026-11-27**（昨天的业务批次）。全部 408 条错配都是这一方向
（`result.json.directions.blame_current = 408 / 100%`，反向 0 条）：
轮次发生在业务日 cutoff 之前、但本地自然日已经翻篇。

**DST 边界**：区间长度在夏令时切换日不是 86400 秒。Go 实现用租户时区真实换算，
并对“cutoff 墙钟落在春令时跳变缺口”做钳制。已对照 `result.json.dst_boundaries`
逐条测试通过（`TestArtifactDstBoundaries`）：

- eu-store cutoff 03:00，业务日 2026-03-28 区间长 **82800s（23h）**
  `[2026-03-28T03:00+01:00, 2026-03-29T03:00+02:00)`；
- 业务日 2026-10-24 跨秋令时回拨，长 **90000s（25h）**；
- 若 cutoff 配成 `02:30`（柏林 02:00→03:00 跳变，该墙钟不存在），
  起点钳到缺口后第一个真实墙钟 `2026-03-29T03:00+02:00`（= `01:00Z`）。

## 2. 两版摊开与错误条数核对

数据：`artifacts/results/rounds.jsonl`，1856 行逐轮标签
（8 租户 × 232 轮；周期构成 1h×1536、6h×256、24h×64），
窗口 `2026-11-27T16:00Z ~ 2026-12-05T16:00Z`（停机 192 小时全量补跑）。
每行同时带 `business_day`（v1 业务日口径）、`natural_day`（租户本地自然日）、
`utc_day`（服务器 UTC 日期）三种标签。

### 2.1 总盘

| 口径对比 | 不一致条数 | 占比 |
|---|---:|---:|
| 业务日 vs 租户本地自然日（本次要修的归属错误） | **408** | **21.98%** |
| 业务日 vs 服务器 UTC 日期（另一种错误分日） | 328 | 17.67% |

`408 / 1856 = 21.978…%`，四舍五入 **21.98% ≈ 两成二**，与工单口径一致。

### 2.2 逐租户（v1 配置）

| 租户 | 时区 | cutoff | 轮次 | 归属错误条数 | 错误占比 |
|---|---|---|---:|---:|---:|
| cn-cloud | Asia/Shanghai | 06:00 | 232 | **64** | 27.59% |
| sg-market | Asia/Singapore | 06:00 | 232 | **64** | 27.59% |
| us-store | America/New_York | 07:00 | 232 | **64** | 27.59% |
| jp-retail | Asia/Tokyo | 05:00 | 232 | **56** | 24.14% |
| latam | America/Sao_Paulo | 06:00 | 232 | **56** | 24.14% |
| forwarder | Asia/Kolkata | 05:00 | 232 | **48** | 20.69% |
| eu-store | Europe/Berlin | 03:00 | 232 | **24** | 10.34% |
| supply-hub | UTC | 04:00 | 232 | **32** | 13.79% |
| **合计** | | | **1856** | **408** | **21.98%** |

错误条数与 cutoff 距本地零点的时长、周期网格相位相关：cutoff 越晚，
落在 `[00:00, cutoff)` 错配带里的轮次越多；24h 周期轮次是否错配取决于其
触发相位（如 cn-cloud 每日 16:00Z = 本地次日 00:00，恰好落在错配带）。

### 2.3 逐业务日（跨租户合计，v1 标签）

| 业务日 | 轮次 | 错配 |
|---|---:|---:|
| 2026-11-27（窗口首日，不完整） | 83 | 41 |
| 2026-11-28 ~ 2026-12-04（7 个完整日） | 各 232 | 各 51 |
| 2026-12-05（窗口末日，不完整） | 149 | 10 |
| 合计 | 1856 | 408 |

### 2.4 核对方式（三重一致）

1. **独立 Python 预言机**：`python3 artifacts/tools/oracle_check.py`
   只用标准库 `zoneinfo` 按同一口径复算，不读 Go 中间结果 —— 5 项检查全 PASS
   （轮次 1856、错误 408、占比 21.98、UTC 错误 328、逐条标签一致、逐租户一致）。
2. **Go 同构对账命令**：`make audit`（`go run ./cmd/bizaudit`）用生产代码
   `internal/bizday` 复算，输出同样的 PASS 行与逐租户表，并把 408 条错配
   明细写入 `artifacts/results/mismatch.csv`（表头 + 408 行：租户、UTC 时刻、
   本地时刻、时区、cutoff、业务日、自然日）。
3. **Go 测试硬断言**：`internal/bizday/fixtures_test.go` 在 `make test` 中
   逐条复算 1856 行并断言全部标签、408/21.98、逐租户计数、v2 差异 16 条、
   DST 边界行；`go test -race ./...` 全绿。

## 3. 配置中心：改口径不发版

业务日切时点是配置中心的一版快照（schema 与 `artifacts/config/bizday.v*.json`
一致）：`version / updated_at / default{tenant,timezone,cutoff} / tenants{...}`。

- 生产实现：`internal/bizday.Center` 持有 `atomic.Pointer[Config]` 不可变快照，
  打标/分批读路径无锁；`Source` 接口可接本地快照文件（`FileSource`，配置中心
  在本机的落盘/sidecar 缓存）或 HTTP/etcd/Nacos/Apollo 客户端。
- 热生效：`Center.Replace(cfg)` 校验通过后原子切换并通知订阅者；
  `Center.Reload(ctx)` 从 Source 重拉；`Center.Watch(ctx, interval, onError)`
  轮询兜底；`Subscribe` 支持变更回调（可接审计/指标/队列重分片）。
- **坏配置拒绝上线**：时区无法加载或 cutoff 非法时 `Replace/Reload` 返回错误，
  继续服务上一版可用快照（有测试 `TestCenterRejectBadConfigKeepsOld`）。
- 随仓当前快照：`configs/bizday.json`（版本 2）。

**v1→v2 实证**：`artifacts/config/bizday.v2.json`（2026-12-04 发布）把
cn-cloud cutoff 从 `06:00` 改为 `04:00`，其余 7 租户不变。用 Go/Python 双侧
复算 1856 轮：**仅 16 条标签变化**（cn-cloud 每天 `20:00Z/21:00Z` 两轮，
即上海本地 04:00/05:00，共 8 天 × 2），1840 条不变；与
`result.json.reload` 完全一致。热切换后这 16 轮的业务日从 `…-27` 等回退日
改为本地日历当日，cn-cloud 口径下自然日/业务日错配由 64 条降至 48 条
（总量 408→392，剩余差异是 cutoff 前凌晨带的固有业务口径）。
演示：`make bizday-demo` 可看到 v1 打标 → 队列分批 → `Replace(v2)` 后
`20:00Z/21:00Z` 标签即时翻转，全程无重启。

## 4. 补跑任务带业务日标签，队列按日分批

落点 `internal/backfill/bizday.go`：

- `Round{Tenant, At, Period}`：一个错过的周期轮次；
  `EnumerateMissed(tenant, lastRun, to, period)` 按周期网格枚举停机窗口内
  全部补跑轮次（`lastRun+k*period <= to`，与 `schedule.Missed` 计数同口径；
  192h/1h 网格得 192 轮，首轮 `lastRun+1h`、末轮等于 `to`）。
- `Task` 在入队时由 `bizday.Center` 当前快照打标，携带
  `BusinessDay`（正确归属）、`NaturalDay`（对账用）、`Cutoff`、
  `ConfigVersion`（标签可追溯到哪一版口径）。
- `Batch{Tenant, BusinessDay, StartUTC, EndUTC, Tasks}`：按
  `(租户, 业务日)` 聚合，批次窗口由 `bizday.DayRange` 计算（DST 安全），
  批内按轮次时刻排序；`BatchByDay` 是纯函数分批入口。
- `DayQueue`：`Enqueue` 即打标入对应日批次；`Pending/Batch/Drain/DrainAll`
  以**整个业务日批次**为派发单位。昨天 cutoff 前的轮次只进
  `cn-cloud/2026-11-27` 批次，绝不会混入 `2026-11-28` 批次。
- 对外入口在 `api` 包：`api.NewBizDayFileCenter / NewBizDayCenter /
  BizDayOf / NewDayQueue` 及类型别名，附 `api/bizday_test.go` 端到端测试。

## 5. 验证命令与结果

```bash
make test                 # go vet + go test ./...（含 artifacts 1856 轮对账测试，-race 通过）
make audit                # Go 复算对账 + 导出 artifacts/results/mismatch.csv（408 行）
python3 artifacts/tools/oracle_check.py   # 独立预言机：5 项 PASS，exit 0
make bizday-demo          # 边界表、打标、按日批次、Drain、v1→v2 热切换演示
go run ./cmd/bizaudit -root . -dump artifacts/results/mismatch.csv
```

本次实现后实测：

- `go test -count=1 ./...` 全部包 ok；`go test -race ./internal/bizday/...
  ./internal/backfill/... ./api/...` 全部 ok；`go vet ./...` 干净。
- `bizaudit`：`PASS 轮次 1856 / 错误 408 / 占比 21.98 / UTC 错误 328 /
  逐条标签一致 / 逐租户一致 / v1→v2 影响 16 轮`，exit 0；
  `mismatch.csv` 409 行（含表头）。
- Python 预言机：全部 PASS，`summary rows=1856 mismatch=408 share=21.98%
  utc_mismatch=328`，exit 0。

## 6. 变更文件清单

| 文件 | 作用 |
|---|---|
| `internal/bizday/bizday.go` | 口径类型、cutoff 解析、`DayAt` 半开边界、自然日、DST 安全 `DayRange/CutoffInstant` |
| `internal/bizday/config.go` | 配置快照解析校验、`Center` 原子快照、`Replace/Reload/Watch/Subscribe`、`Source/FileSource`、版本 Diff |
| `internal/bizday/bizday_test.go` | 边界等号、8 租户代表归属、DST 23/25h 与缺口钳制、配置校验 |
| `internal/bizday/config_test.go` | 热替换/订阅/坏配置保留旧版/文件 Reload/Watch 轮询 |
| `internal/bizday/fixtures_test.go` | 读 artifacts 硬对账 1856 行、408/21.98、逐租户、v2 16 条、DST 行 |
| `internal/backfill/bizday.go` | `Round/Task/Tag/TagAll/EnumerateMissed/Batch/BatchByDay/DayQueue` |
| `internal/backfill/bizday_test.go` | 事故场景打标、按日分批/排序/Drain、网格枚举 |
| `api/api.go`、`api/bizday_test.go` | 对外暴露业务日中心与日队列 |
| `cmd/bizaudit/main.go` | Go 侧对账 CLI + 错配 CSV 导出 |
| `cmd/gotask/main.go` | 新增 `bizday` 演示子命令（原 `demo` 不变） |
| `configs/bizday.json` | 配置中心当前快照 v2（8 租户 cutoff） |
| `Makefile`、`README.md` | `audit`/`bizday-demo` 目标与说明 |
| `artifacts/results/mismatch.csv` | 新增：408 条归属错误逐条明细（生成物） |
