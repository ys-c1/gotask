# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门，
以及事件过载下的**分级反压、阈值切换与价值感知丢弃回放**。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/event/` 事件匹配、去重与积压丢弃原语（过期优先、低优先级先丢）
- `internal/overload/` 事件过载控制：两版对照仿真、分级反压、反压/丢弃切换
  阈值区间、价值感知受害者选择、可回放丢弃记录（JSONL）与事后判定
- `internal/quota/` 分组配额与借调回收
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示（`demo` / `overload` / `replay`）
- `cmd/overloadreport/` 过载核对报告生成器（`-out`）

```
make test
go run ./cmd/gotask demo
go run ./cmd/gotask overload
go run ./cmd/overloadreport -out artifacts/overload
go run ./cmd/gotask replay artifacts/overload/drop-records.jsonl
```

## 事件过载：只丢弃 vs 先反压

事故场景（确定性复盘语料，`internal/overload/corpus.go`）：下游消费停滞
100 tick（1 tick = 100ms），积压触顶 **20000** 条；事故窗口内新到 5000 条，
到达价值按 50 周期含 13 个高价值位置复原（**13/50 = 26%**），最后一条
`EV-04999` 正是高价值事件。四个上游源中 `src.sync3p` 为不可降速的同步
第三方，其余三个支持分级限速。

两版用同一份语料、各自独立初始状态跑离散 tick 仿真（`internal/overload/sim.go`）：

| 指标 | 只丢弃·旧尾丢基线 | 先反压·新版（推荐区间） |
|---|---:|---:|
| 丢弃总条数 | 5000（窗口内全尾丢） | 1250（全部为低价值积压被价值淘汰） |
| 误丢（事后确认高价值） | **1300（26.0%）** | **0** |
| 最新高价值 EV-04999 | 被尾丢（基线最后一条记录） | 经价值淘汰顶替入队，保住 |
| 上游阻塞 | 无反压 | 3750 条经历阻塞，总 421900 tick，最大 125 tick（12.5s） |

### 反压优先于丢弃（可核对）

裁决次序固化在代码里，且由测试逐条记录核对：

1. 队列低于高压水位 `SoftMark`（默认 Cap×4/5=16000）：直接准入；
2. 高压下可降速源进入反压持有，按阻塞时长定档限速，**不丢弃**；
3. 阻塞时长落在切换区间 `[T_lo, T_hi]`：档位 L1→L2→L3 逐级加深
   （`Config.GradeRates`：40/20/10 事件每 tick 每源），仍不丢；
4. 阻塞 `>= T_hi`：反压预算耗尽，才记 `bp_block_timeout` 丢弃；
5. 不可降速源没有反压通道，队列满时由 `SelectVictimWithIncoming` 在
   「在队事件 + 到达者」中按「过期优先 → 价值最低 → 入队最早」选受害者：
   淘汰旧低价值事件让高价值新事件顶替，或在到达者本身最弱时才尾丢。

因此 BP 模式下每条丢弃记录必属第 4/5 类——
`TestBackpressurePrecedenceInvariant`（20k 语料）与
`TestRandomCorpusInvariant`（6 组随机种子 × 多阈值）逐条断言；
`TestThrottleableHighValueNeverTailDropped` 用最小满队场景证明同一条件下
基线尾丢高价值事件、新版只阻塞并在恢复后准入。

### 切换阈值区间与两端差值

阈值是「允许上游被阻塞多久」的预算（单位 tick）。扫描固定 T_lo=40、
扫 T_hi=60..260（`TestSweepMonotoneAndEndpointDeltas` 锁定单调性与
golden 值）：误丢随 T_hi 增大单调下降，**T_hi=140 为膝点**（误丢触底 0，
实测最大阻塞 125 tick 略低于上沿）。推荐切换区间划在

> **[T_lo, T_hi] = [40, 140] tick = [4s, 14s]**

区间两端反事实核对（`EndpointDelta`，报告第 5 节）：

| 端点 | 阈值 | 丢弃 | 误丢 | 阻塞总量 | 最大阻塞 |
|---|---|---:|---:|---:|---:|
| 下沿端：到 T_lo 即切丢弃 | 40/41 | 3500 | 750 | 141010 tick | 41 tick |
| 上沿端：分级降速耐受到 T_hi | 40/140 | 1250 | 0 | 421900 tick | 125 tick |

差值：**ΔMisDrop = 750 条**（把切换点压到下沿会多丢 750 条高价值）、
**ΔDrops = 2250 条**、**ΔBlockSum = 280890 tick（28089s）**、
**ΔBlockMax = 84 tick（8.4s）**；交换比约每 374.5 tick 总阻塞换回 1 条
高价值误丢的避免。阈值不是越松越好：超过膝点后误丢不再下降，阻塞时长
却随预算线性累积，所以区间上沿取膝点附近并留少量余量。

### 丢弃记录可回放

每条丢弃写一条完整 `DropRecord`（`internal/overload/record.go`）：事件
全快照（ID/Topic/源/价值/事后真值/入队时间/TTL）、原因枚举、策略版本、
阈值快照、阻塞 tick 与档位、裁决前队列长度、价值淘汰的顶替者 ID。
`JSONLSink` 落 append-only JSONL，`ReadJSONL` 读回，`Replay` 凭内嵌
`Truth` 与上下文逐条判定 `correct/mis` 并汇总误丢率。

本次产物在 `artifacts/overload/`：

- `overload-report.md`：完整核对报告（两版对照、区间、扫描表、两端差值、回放）
- `overload-sweep.json`：全部机器可读结果
- `drop-records.jsonl`：新版 1250 条丢弃记录（全部 `value_aware_evict`，回放 0 误丢）
- `drop-records-baseline.jsonl`：基线 5000 条尾丢记录（回放 1300 误丢）
- `replay-report.json`：从磁盘读回新版日志后的回放结论

```
go run ./cmd/gotask replay artifacts/overload/drop-records-baseline.jsonl
```
