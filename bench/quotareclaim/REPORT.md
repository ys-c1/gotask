# 配额借调回收时机：条件集合与实时组打回核对报告

> 结论先行：
>
> 1. **回收时机的条件集合定为 `R = {R0 台账有效, R1 时机谓词, R2 方向绑定, R3 强制收尾}`**，其中时机谓词
>    **`R1 = C_idle ∨ C_lease`**：`C_idle = 借入方在本笔借调上的在途占用归零`；
>    `C_lease = now ≥ Loan.Deadline = GrantedAt + TTL`（到期即强制回收，不等空闲）。
>    该谓词已实现为 `internal/quota/lease.go` 的 `Loan.CanReclaim` / `Manager.Sweep`，并有 10 个单测覆盖。
> 2. **条件缺失基线（题述“立即归还”现网路径）在同一确定性轨迹上把实时组打回 **14 次 / 100 次 = 14.0%（一成四）**，
>    14 次全部是 7 个突发簇每簇溢出的 2 次，打回瞬间实时组台账均为 `Used=40 / Free=0`；
>    接入条件集合后同一轨迹 **打回 0 次**。数字由 `go run ./bench/quotareclaim` 产出、
>    由 `go test ./bench/quotareclaim` 冻结断言，逐 tick 轨迹在 `artifacts/quota-reclaim/trace.jsonl`。
> 3. **租约到期强制回收成立**：借入方卡死、永不释放的场景下，条件集合版在 **t=30（TTL 到期当 tick）全额强收 20**，
>    借调外流 **0**、实时组期末台账回到长驻基线 18；无租约对照组 **20 额度永久外流**、实时打回 26 次
>    （强收组打回 10 次，且全部被限制在到期前的 30 tick 损伤窗内）。
> 4. 全部实验复用 `internal/quota` 的真实台账代码（旧 `TryBorrow/Reclaim` 与新 `Manager`），
>    `make test`（`go vet ./... && go test ./...`）全绿。

- 日期：2026-12-07
- 仓库基线：`9be3ed7 fix: 事件丢弃测试用例时间取值`
- 新增代码：`internal/quota/lease.go`、`internal/quota/lease_test.go`
- 核对实验：`bench/quotareclaim/sim.go`、`bench/quotareclaim/sim_test.go`
- 机器结果：`artifacts/quota-reclaim/result.json`、`trace.jsonl`、`sim-output.txt`

---

## 1. 事故机理与旧代码的缺陷定位

事故叙述与代码台账的对应关系（时间单位统一为 int tick）：

| 事故事实 | 代码/模型口径 |
|---|---|
| 批量任务借走实时组配额，“额度被抽走一半” | `TryBorrow(g, "rt", "batch", 20)`，`rt.Limit=40`，借调量恰为上限一半；旧分录 `rt.Used += 20`（`internal/quota/quota.go:33`），借出的 20 以“占用挂账”形式从实时组可用额度中抽走 |
| 批量结束归还时实时组仍在跑 | 批量作业回调在 `t=20` 触发回收；实时组长驻任务 18 个全程在跑，短时任务持续周转 |
| 借调没有回收时序、不判断借入方是否仍在使用 | 旧 `Reclaim` 只有调用方传入的 `stillRunning bool`（`quota.go:39`），没有 `Loan` 台账、没有截止时间、没有周期 Sweep；`stillRunning=true` 时回收量被钳为 `max(0, f.Used-f.Limit)`（`quota.go:45-53`） |
| 实时任务被限流/打回 | 实时准入 `Used+need > Limit` 即拒绝（本次新增 `quota.Admit` 承载同一判定） |

在锚定轨迹的 `t=20` 回收点，实时组台账为 `rt.Used = 18（长驻）+ 20（借调挂账）+ 2（在服短时）= 40 = rt.Limit`，
于是旧钳制 `spare = 40-40 = 0`，**整笔 20 的“归还”实际回收 0**（与既有测试 `TestReclaimWhenRunning` 的断言同构）。
更关键的是：旧模块没有借调记录，这次调用是唯一的回收动作，被钳掉的残量 **20 从此没有任何后续时序可以归还**——
这就是“回收时序缺失”的实际后果：不是归还动作本身有害，而是**一次被粗布尔钳制的、无台账无租约的回收把借调残量永久留在出借组账上**。
随后的 7 个突发簇到达时实时空闲恒为 2，每簇 4 个同刻请求只能准入 2 个，其余 14 个全部打回。

> 建模口径说明：本报告的 14% 是**冻结的确定性典型轨迹**上的核对值（轨迹结构见 §3），不是生产日志的统计回放；
> 但每一笔计数都由仓库内真实配额代码逐 tick 计算，且该轨迹的参数全部取自题述锚点（借调=实时上限一半、
> 归还时实时仍在跑、100 次尝试中 14 次打回）。敏感性网格（§5）表明结论不依赖单一参数。

---

## 2. 回收时机的条件集合（形式化定义）

### 2.1 借调状态与记号

一笔借调 `l = (ID, From=lender, To=borrower, Amount, GrantedAt, TTL, Deadline=GrantedAt+TTL, InFlight, State)`：

- `InFlight`：借入方在**本笔借调**上仍持有的额度，由 worker 的 `Acquire/Release` 记账；
  它刻画“借入方是否仍在使用”，以额度占用为准，**不以批量作业完成回调为准**
  （事故中作业回调 `t=20`，worker 直到 `t=24` 才排空，相差 4 个 tick）。
- `State ∈ {Active, Reclaimed, ExpiredForce}`。

### 2.2 条件集合 R

一次回收动作 `Reclaim(l, now)` 合法且必须执行，当且仅当下列条件全部成立：

| 条件 | 谓词 | 含义与缺失后果 |
|---|---|---|
| **R0 台账有效** | `l ≠ nil ∧ l.State = Active ∧ 0 < n ≤ l.Outstanding()` | 借调有唯一记录且未结清；重复回调/重复 Sweep 必须幂等，否则会二次冲正把台账减穿 |
| **R1 时机谓词** | `C_idle ∨ C_lease`（见下） | 回答“什么时候可以回收”的核心 |
| **R2 方向绑定** | 按 `Borrow` 钉死的 `(From, To, n)` 冲正：`From.Used -= n; To.Limit -= n` | 与 `TryBorrow` 分录严格相反；方向/金额不允许回收时由调用方临时传——旧 API 把方向交给无记录的调用方，是台账错配的根源 |
| **R3 强制收尾** | 若由 `C_lease` 触发：即使 `InFlight>0` 也全额冲正，`State=ExpiredForce`、记 `ForceAt`，终态拒绝新 `Acquire` | 保证卡死借入方不能继续占用已收回额度，额度立即回到出借组 |

R1 的两个析取支：

```
C_idle   := (l.InFlight == 0)
            // 借入方在本笔借调上的额度占用全部释放 -> 正常归还（ReasonIdle）

C_lease  := (l.TTL > 0) ∧ (now ≥ l.Deadline)
            // 租约到期（边界取 ≥，到期当 tick 即可强收）-> 强制归还（ReasonLeaseExpired）
```

实现位置：`internal/quota/lease.go:82` `Loan.CanReclaim`；
驱动入口 `Manager.ReclaimIfDue`（`lease.go:206`，单笔+幂等）、`Manager.Sweep`（`lease.go:224`，周期全量）、
`Manager.ReclaimExpired`（`lease.go:241`，只强收到期笔）。

### 2.3 为什么这个集合是必要且充分的（可证明）

**必要性——两支各堵一个失效类：**

1. 缺 `C_idle`（只按作业回调立即回收）：回收执行 R2 时 `To.Limit -= n`，而借入方仍有 `InFlight>0` 的任务
   按扩容后的上限在跑；上限被收回而占用未释放，借入方立即落入超上限/新请求被拒，台账出现
   `To.Used > To.Limit`。这正是题述“没有判断借入方是否仍在使用”。单测
   `TestReclaimDeferredWhileBorrowerBusyAndLeaseAlive` 机器验证：`t=20`、`InFlight=20`、TTL 未到时
   `ReclaimIfDue` 返回 `Deferred` 且两组台账一字节不变。
2. 缺 `C_lease`（只等空闲）：若借入方卡死/死锁/worker 泄漏，`InFlight` 永远不为 0，`C_idle` 永不成立，
   借调挂账与出借组的额度抽走无限持续——题述“借入方卡死时额度永久外流”。stuck 实验给出对照数字：
   无到期机制时外流恒为 20、80 次密集实时尝试被打回 26 次。

**充分性/完备性——一笔 Active 借调在任意时刻只有两种未来：**

- 借入方正常收尾 → `InFlight` 归零 → `C_idle` 成立，安全全额归还；
- 借入方不收尾（慢/卡）→ 时钟到达 `Deadline` → `C_lease` 成立，系统以确定性上界
  （出借方受损窗口 ≤ TTL）强制收回。

不存在“既不空闲又永不到期”的第三态（TTL 为正）。R0 保证动作可重复且不双扣，R2 保证台账守恒，
R3 保证强收后额度确实回到出借组且借入方不能再用。仿真中的台账守恒断言
（`TestLedgerConservation`：任意借调/回收序列下两组 `Free` 之和不变）与 stuck 期末台账
（强收后 `rt.Used` 精确回到 `RTBase=18`）共同验证了 R2/R3 的正确性。

### 2.4 回收时序状态机

```
                 Borrow(ttl>0)
   [不存在] ───────────────────► [Active]
                                   │
              Release 使 InFlight=0 │ 每 tick Sweep/ReclaimIfDue
                                   ▼
                            C_idle 成立 ──► [Reclaimed]（全额冲正, reason=borrower_idle）
                                   │
              now ≥ Deadline（即使 InFlight>0）
                                   ▼
                            C_lease 成立 ──► [ExpiredForce]（全额冲正, reason=lease_expired,
                                                 记录 InFlightAt/ForceAt；拒绝新 Acquire）
   [Reclaimed]/[ExpiredForce]：再回收 = no-op（返回 nil），不重复冲正
```

---

## 3. 核对实验：模型、轨迹与记账纪律

### 3.1 确定性离散事件模型（1 tick = 1 个时间单位，无随机数）

| 项 | 取值 | 依据 |
|---|---|---|
| 实时组 `rt` | `Limit=40`，初始 `Used=18`（长驻实时任务，全程不释放） | “实时组仍在跑”的可持续占用 |
| 批量组 `batch` | `Limit=100`，初始 `Used=0` | 批量自有配额 |
| 借调 | `Borrow("rt"→"batch", 20, TTL=60, now=0)` | 20 = 40 的一半，对应“抽走一半” |
| 批量占用 | `t=1` 借入 20 个 slot；作业回调 `t=20`；worker 分 4 tick 各释放 5（`t=21..24`） | 回调早于真实空闲 4 tick |
| 实时尝试轨迹 | 100 次：20 次早期匀速（`t=1..20`，svc=2）+ 7 突发簇×4（`t∈{30,45,60,75,90,105,118}`，svc=10）+ 52 次背景短尝试（26 个间隙 tick 各 2 次，svc=1） | 结构固定、排序后编号，可逐 tick 复算 |
| 准入判定 | 真实 `quota.Admit(g,1)`：`Used+1>Limit` 即打回；**仅准入成功才登记释放时刻**（被打回不产生幽灵释放） | 台账严格 |
| 基线策略 | `t=20` 调一次旧 `quota.Reclaim(g,"rt","batch",20,true)`，此后无台账/租约/ Sweep | 条件集合缺失的现网路径 |
| 条件策略 | `quota.Manager` 逐 tick `Sweep`；`Acquire/Release` 跟踪在途；`C_idle` 在 `t=24` 成立 | 本次实现 |

复现：

```bash
go run ./bench/quotareclaim        # 打印并排对比 + 网格 + stuck，并写 artifacts/quota-reclaim/
go test -count=1 ./bench/quotareclaim   # 冻结 14/0 与强收断言
make test                          # vet + 全仓库测试
```

### 3.2 并排结果（同一轨迹、同一台账初态、同一事件序，仅回收策略不同）

| 指标 | 立即归还版（条件缺失，旧 `Reclaim`） | 条件集合版（`C_idle∨C_lease`） |
|---|---:|---:|
| 实时尝试总数 | 100 | 100 |
| **实时被打回次数** | **14** | **0** |
| **打回占比** | **14.0%（一成四）** | **0.0%** |
| 回收触发时刻 | `t=20`（作业回调即触发） | `t=24`（drain 完毕、`InFlight=0`） |
| 本次实际回收量 | **0**（`spare=Used-Limit=0` 被钳制） | **20**（全额） |
| 触发原因 | `legacy-stillRunning-clamp` | `borrower_idle`（C_idle） |
| 实验末 `rt.Used` | 40（18 长驻 + 20 残量 + 2 在服突发） | 22（18 长驻 + 末次突发在服 4） |
| 借调残量/额度外流 | **20（永久挂账）** | **0** |

### 3.3 条件缺失时 14 次打回逐条核对

全部为 `burst` 类，打回瞬间 `rt.Used=40, rt.Free=0`（摘自 `sim-output.txt` / `result.json`）：

| # | tick | 尝试 idx | 簇 | 当时 Used/Free |
|---:|---:|---:|---|---|
| 1–2 | 30 | 32, 33 | 第 1 簇（4 请求准入 2） | 40 / 0 |
| 3–4 | 45 | 46, 47 | 第 2 簇 | 40 / 0 |
| 5–6 | 60 | 60, 61 | 第 3 簇 | 40 / 0 |
| 7–8 | 75 | 74, 75 | 第 4 簇 | 40 / 0 |
| 9–10 | 90 | 88, 89 | 第 5 簇 | 40 / 0 |
| 11–12 | 105 | 94, 95 | 第 6 簇 | 40 / 0 |
| 13–14 | 118 | 98, 99 | 第 7 簇 | 40 / 0 |

计数机制：基线在 `t=20` 回收 0 后实时固定负担为 `18+20=38`、空闲恒为 2；
每个突发簇 4 个同刻请求按序准入，前 2 个成功（各占 10 tick，簇间间隔 15 tick 且大于服务时长，簇前无残留），
后 2 个打回 → `7 × 2 = 14`。测试 `TestRejectAttribution` 把这 14 个 tick 序列与 `Free=0` 逐次冻结。

条件集合版在 `t=24` 全额收回 20 后实时固定负担回到 18、空闲 22；每簇 4 个与全部 52 个背景请求均准入，
早期 `t=1..20` 的匀速段在“借调抽走一半、余量 2、svc=2、每秒 1 次”的周转下也全部准入，故总打回为 0。

### 3.4 卡死借入方与租约强制回收（题目硬性要求）

轨迹：80 次密集实时尝试（`t=1..80`，svc=3）；批量 `t=1` 占用全部 20 借入 slot 后**永不 Release**（卡死）；
TTL=30；仿真延到 `t=110` 让短时 RT slot 全部释放，使期末 `rt.Used` 差值即为借调残量。

| 版本 | 回收行为 | 强收时刻 | 实时打回 | 期末 `rt.Used` | 借调外流 |
|---|---|---:|---:|---:|---:|
| 条件集合版 | `t=30` 到期，`C_lease` 全额强收（`InFlightAt=20`） | **t=30** | 10（均在 t≤30 损伤窗内） | **18 = 长驻基线** | **0** |
| 无租约对照 | 借调后无任何回收时序 | — | 26 | 38 = 18 + 20 | **20（永久）** |

单测 `TestLeaseExpiryForcesReclaimWhenBorrowerStuck` 还验证了：到期前一 tick 仍顺延；
到期当 tick（`now == Deadline`，边界 `>=`）即强收；强收后 `Acquire` 被拒、再次 `Sweep` 为 no-op。

### 3.5 敏感性网格（结论不依赖单一轨迹参数）

`go run ./bench/quotareclaim` 同一份真实台账代码产出（`TestSweepDominance` 断言每行条件版 ≤ 基线）：

| 变体 | 尝试数 | 立即归还打回 | 条件集合打回 |
|---|---:|---:|---:|
| **V0 锚定：7 簇×4 + 52 背景，RTBase=18** | 100 | **14** | **0** |
| V1 4 簇×4 稀疏突发 | 52 | 8 | 0 |
| V2 5 簇×6 大突发 | 70 | 20 | 0 |
| V3 锚定轨迹但 RTBase=19（借后余量 1，压力更大） | 100 | 57 | 10 |
| V4 锚定轨迹但 RTBase=16（借后余量 4，压力更小） | 100 | 0 | 0 |

读法：压力越大，条件缺失基线的打回越严重（V3 旧钳制在 `t=20` 只归还 1、残量 19 长期挂账）；
条件集合版在 V3 的 10 次打回全部发生在 `t≤24` 借调未回收的固有窗口（借调本身就抽走了一半额度），
回收后为 0——租约与空闲条件把“回收时机错误”造成的**追加**损伤消除，并把任何卡死损伤上界限制在 TTL 内。

---

## 4. 代码与测试清单

**新增生产代码 `internal/quota/lease.go`（312 行，纯增量，未改动旧 API）**

- `Loan` / `LoanState` / `ReclaimReason`：借调台账与状态；
- `Loan.Idle()`（C_idle）、`Loan.Expired(now)`（C_lease）、`Loan.CanReclaim(now)`（R1 谓词，`lease.go:82`）；
- `Manager.Borrow`（强制 `ttl>0`、登记方向/截止点、复用 `TryBorrow` 记账）、`Acquire/Release`（在途占用）；
- `Manager.ReclaimIfDue`（R0 幂等 + R1 门控 + R2 冲正）、`Manager.Sweep`（周期时序驱动）、
  `Manager.ReclaimExpired`（到期强收）；
- `Admit/ReleaseUsed/Free`：准入打回判定与组额度工具。

**新增测试 `internal/quota/lease_test.go`（10 个，全部通过）**：借调分录、TTL 合法性、
忙且未到期顺延、空闲全额回收与幂等、卡死到期强收与零外流、空闲恰在到期优先记 idle、
多笔混合 Sweep 顺序、跨组借调总空闲守恒、Admit 满额打回/释放恢复、非法参数。
原有 `quota_test.go` 3 个测试（含 `TestReclaimWhenRunning`）原样通过——旧 `Reclaim` 语义保留，
新协议在其之上提供台账与条件门控。

**核对实验 `bench/quotareclaim/`**：`sim.go`（确定性引擎 + 三场景 + 网格 + 产物落盘）、
`sim_test.go`（5 个断言：14% 头条、14 次归属、回收时序事实、卡死强收、网格支配性）。

```
$ make test
ok  gotask/api
ok  gotask/bench/quotareclaim
ok  gotask/internal/event
ok  gotask/internal/quota
...
```

## 5. 落地集成约定（给调度/配额调用方）

1. 一切借调走 `Manager.Borrow(id, from, to, amount, ttl, now)`；**TTL 必传且 >0**，
   建议取“借入任务最长运行时长 + 排空宽限”，使 `C_lease` 成为正常空闲路径之外的确定性兜底。
2. 借入方 worker 在拿到借入 token 时 `Acquire(loanID, n)`、释放时 `Release(loanID, n)`；
   空闲判定只认这份在途账，不认作业完成回调。
3. 配额调度循环每个 tick（或每个调度周期）调用 `Manager.Sweep(now)`；
   对每个回收结果记录 `reason/forced/inflight` 事件，便于事后区分正常归还与卡死强收。
4. 强收后 `Loan` 终态、`Acquire` 报错；任务编排层应对 `ExpiredForce` 借调上的在跑任务做取消/排空/隔离，
   配额台账侧已保证额度立即回到出借组，不依赖借入方配合。
5. 回收以 `Loan.ID` 幂等；作业完成事件、worker 释放事件、周期 Sweep 三者可重复触发而不双扣。

## 6. 产物索引

- `bench/quotareclaim/REPORT.md`：本报告（受版本管理）
- `bench/quotareclaim/sim.go` / `sim_test.go`：可复现实验与冻结断言
- `artifacts/quota-reclaim/sim-output.txt`：本次运行的完整并排输出（含网格）
- `artifacts/quota-reclaim/result.json`：结构化结果（配置、100 条轨迹、两版逐 tick 行、stuck）
- `artifacts/quota-reclaim/trace.jsonl`：两版各 120 tick 的逐 tick 台账行
