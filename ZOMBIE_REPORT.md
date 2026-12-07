# 僵尸判定：双信号 vs 单心跳 核对报告

- 观测时刻 now=1000（整数秒时钟），语料固定种子 20261208，可重复生成
- 队列快照任务 **100** 条，其中注入真值僵尸 **13** 条，僵尸占比 **13.0%**（一成三）
- 阈值：心跳超时 30s，进度停滞 90s，连续确认 2 轮，单任务最多重派 3 次，扫描间隔 10s

## 1. 僵尸判定的信号集合

| 信号 | 持久化字段 | 新鲜判据（now 时刻） | 能识别的故障 |
| --- | --- | --- | --- |
| 心跳 `heartbeat` | `Task.LastHeartbeatAt` | `now-LastHeartbeatAt <= 30s` | 进程通道不可达：崩溃、断网、心跳协程死亡（`heartbeat_stale`） |
| 进度 `progress` | `Task.LastProgressAt`（配合单调 `ProgressSeq`） | `now-LastProgressAt <= 90s` | 任务不推进：主线程/执行体假死，心跳却照常发送（`progress_stalled`） |
| 租约代次 `lease` | `Task.State` / `Task.Attempt` | 仅 `State=running` 且属于当前 Attempt 代次 | 排除已完成/排队任务；重派 Attempt+1 并重置信号，旧代次信号不作数 |
| 连续确认 `streak` | `Task.BadStreak` | 同一硬条件连续命中 `>= 2` 轮 | 过滤心跳抖动/单次检查点延迟，防止误杀 |

**判定式**（双信号版）：

```
可证明存活  := State==running 且 HB_age <= 30 且 PG_age <= 90
僵尸候选    := HB_age > 30  OR  PG_age > 90   // 任一硬信号失效
判定僵尸    := 僵尸候选 且 BadStreak >= 2    // 连续轮次确认
处置        := 同轮自动重派（Attempt+1、重置两信号、分配新 worker）；
              Reassigns >= MaxReassign(3) 时转 dead 终态并审计
```

单心跳版把判定式退化为 `僵尸候选 := HB_age > 30`，**完全不接入进度信号**：
对“心跳照发、进度停滞”的假死任务永远输出 alive——这正是任务永不重派的根因。

## 2. 语料画像（真值标签）

| 画像 | 条数 | 真值僵尸 | 心跳年龄 | 进度年龄 | 连续命中轮数 | 说明 |
| --- | ---: | :---: | --- | --- | ---: | --- |
| `healthy-fast` | 60 | false | [0,10]s | [0,30]s | 0 | 健康：心跳与进度都新鲜 |
| `healthy-long-step` | 12 | false | [0,10]s | [40,80]s | 0 | 健康：长步骤但有检查点推进 |
| `healthy-hb-jitter` | 10 | false | [15,29]s | [5,25]s | 0 | 健康：心跳抖动未超硬超时 |
| `healthy-hb-blip` | 5 | false | [35,70]s | [5,20]s | 1 | 健康：心跳短暂中断但进度新鲜（单轮抖动） |
| `zombie-frozen-beat` | 9 | true | [0,10]s | [120,300]s | 3 | 僵尸：假死，心跳照发、进度停滞 |
| `zombie-dead-no-beat` | 4 | true | [60,300]s | [120,300]s | 3 | 僵尸：失联，心跳与进度均陈旧 |

## 3. 误杀与漏判条数核对（同一语料、同一观测时刻）

| 版本配置 | TP 正确判定 | **FP 误杀** | **FN 漏判** | TN 正确放行 | 精确率 | 召回率 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 单心跳版·原始一判（现状规则：心跳超时即杀） | 4 | **5** | **9** | 82 | 44.4% | 30.8% |
| 双信号版·原始一判（心跳∨进度任一超时） | 13 | **5** | **0** | 82 | 72.2% | 100.0% |
| 单心跳版·连续确认 2 轮（公平对照） | 4 | **0** | **9** | 87 | 100.0% | 30.8% |
| 双信号版·连续确认 2 轮（落地方案） | 13 | **0** | **0** | 87 | 100.0% | 100.0% |

**核对结论（条数均可由 `go test ./internal/zombie/ -run TestAuditCounts -v` 复算）：**

- 僵尸占比：13/100 = **13.0%**，与现场“一成三”一致。
- 单心跳版（现状）：
  - 原始一判：误杀 **5** 条（`task-0083、task-0084、task-0085、task-0086、task-0087`，即 `healthy-hb-blip`：心跳短暂中断但进度新鲜）；
    漏判 **9** 条，全部是 `zombie-frozen-beat` 假死任务（`task-0088、task-0089、task-0090、task-0091、task-0092、task-0093、task-0094、task-0095、task-0096`）——心跳一直照发，规则判它们存活，永不重派。
  - 加同样的 2 轮确认后：误杀降为 **0**（抖动只命中 1 轮被放行），但漏判仍有 **9** 条（`task-0088、task-0089、task-0090、task-0091、task-0092、task-0093、task-0094、task-0095、task-0096`）——
    确认机制只能防抖动误杀，**补不上“不看进度”的信号缺口**，9 个假死进程依旧卡死。
- 双信号版：
  - 原始一判：漏判 **0**（13 个僵尸全部抓到），但有 **5** 条误杀（同一批心跳抖动任务，一判即杀）。
  - 落地配置（双信号 + 2 轮确认 + 自动重派）：**误杀 0 条、漏判 0 条**，TP=13、TN=87；
    13 个僵尸（9 个假死 + 4 个失联）全部在确认后轮次内被判定并自动重派；5 个心跳抖动任务因仅命中 1 轮被放行。

误杀明细（各配置 FP 任务 ID）：
- single-raw：task-0083, task-0084, task-0085, task-0086, task-0087
- dual-raw：task-0083, task-0084, task-0085, task-0086, task-0087
- single-confirmed：无
- dual-confirmed：无

漏判明细（各配置 FN 任务 ID）：
- single-raw（9 条）：task-0088, task-0089, task-0090, task-0091, task-0092, task-0093, task-0094, task-0095, task-0096
- dual-raw：无
- single-confirmed（9 条）：task-0088, task-0089, task-0090, task-0091, task-0092, task-0093, task-0094, task-0095, task-0096
- dual-confirmed：无

## 4. 持久化与重启回查

- 队列任务记录落盘 `<dir>/tasks.json`（临时文件 + fsync + rename 原子替换），
  每条任务带 `last_heartbeat_at` 与 `last_progress_at`；`NewFileStore` 启动即加载。
- 进度/判定/重派事件追加到 `<dir>/events.jsonl`，可回放最近一次进度时间（`Journal.LastProgress`），
  与任务记录的 `LastProgressAt` 交叉印证。
- 连续确认计数 `bad_streak` 同样持久化：扫描中途重启，确认进度不丢。
- 测试 `TestFileStoreRestartKeepsProgressAndStreak` 验证：写入进度后重建 FileStore/Journal/Registry，
  重启后依据持久化的 LastProgressAt 仍能判出进度停滞，并在第二轮确认后自动重派。

## 5. 端到端自动重派演示（真实 Registry.Scan 驱动，固定时钟）

```
[双信号版] 任务 demo-job：t=0 派给 worker-A；心跳每 10s 一次（持续到 t=100）；最后进度 t=20 seq=1
  scan t=100: verdict=alive   hb_age=  0 pg_age= 80 streak=0 reasons=-
  scan t=110: verdict=alive   hb_age= 10 pg_age= 90 streak=0 reasons=-
  scan t=120: verdict=suspect hb_age= 20 pg_age=100 streak=1 reasons=[progress_stalled]
  scan t=130: verdict=zombie  hb_age= 30 pg_age=110 streak=2 reasons=[progress_stalled]
    -> 确认僵尸，同轮自动重派：attempt=2 worker=retry-worker-demo-job-2 reassigns=1，两信号时间重置 t=130（本轮重派计数=1，dead=0）
  t=140 新 worker 上报进度 seq=1；t=150 任务完成
  结果：state=succeeded attempt=2 reassigns=1 —— 僵尸被自动重派并救活，全程误杀 0、漏判 0
[单心跳版] 任务 demo-job：t=0 派给 worker-A；心跳每 10s 一次（持续到 t=100）；最后进度 t=20 seq=1
  scan t=100: verdict=alive   hb_age=  0 pg_age= 80 streak=0 reasons=-
  scan t=110: verdict=alive   hb_age= 10 pg_age= 90 streak=0 reasons=-
  scan t=120: verdict=alive   hb_age= 20 pg_age=100 streak=0 reasons=-
  scan t=130: verdict=alive   hb_age= 30 pg_age=110 streak=0 reasons=-
  结果：到 t=130 state=running attempt=1 reassigns=0 —— 心跳仍新鲜，调度器一直以为它活着，任务永不重派（漏判）
```

## 6. 复现方式

```bash
make test                         # vet + 全部测试（含本报告条数断言）
go run ./cmd/gotask zombie        # 打印本报告
go test ./internal/zombie/ -v     # 判定/持久化/重派/语料核对用例
```

