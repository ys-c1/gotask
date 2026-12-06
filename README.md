# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、事件匹配/去重/丢弃、分组配额，以及队列消息的结构版本兼容。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/event/` 事件规则匹配、去重窗口、积压丢弃
- `internal/quota/` 分组配额、借调回收、恢复点选择
- `internal/queue/` 队列任务消息的结构版本兼容：头部+正文双版本、旧版 v1 回退迁移、未知字段原样保留与回写、旧任务执行核对
- `api/` 对外入口与类型别名
- `cmd/gotask/` 命令行：`demo` 演示、`compat-audit` 两版查验

```bash
make test                 # go vet ./... + go test ./... -count=1
go run ./cmd/gotask demo  # DAG/退避/补跑/闸门演示
make audit                # 两版队列消息查验，生成 artifacts/compat-audit/ 报告
```

## 队列消息版本兼容（internal/queue）

新版本给任务结构体增加了 `priority`、`quota_group` 字段并引入结构版本；队列里残留的旧版消息在**消息头部和正文都没有版本号**。新消费入口若把版本号当强制前置校验而不做旧版回退，旧消息会在反序列化入口直接失败。

契约（详见 [`internal/queue/README.md`](internal/queue/README.md) 与 `internal/queue/fieldset.go`）：

1. **版本号双写**：消息头部 `header.schema_version`（broker header 键 `X-Gotask-Schema-Version`）是权威版本；正文 `body.schema_version` 再放一份冗余副本。两处都存在时必须一致，不一致返回 `queue.ErrVersionConflict`。
2. **旧版可读**：头部与正文都无版本号时按 `VersionLegacy=1` 识别并迁移（`priority` 补默认 `5`、`kind` 缺省 `dag`）；高于当前 `VersionCurrent=2` 返回 `ErrUnsupportedVersion`。
3. **兼容必须保留的字段集合**：`id`、`kind`、`steps`（`steps[].name`/`steps[].deps`）、`plan`（`every`/`catch`/`max_run`）、`gate`（`name`/`timeout`/`state`）、`options`（`retry_times`/`base_ms`/`cap_ms`/`budget`）、`config`，以及 v2 的 `schema_version`、`priority`、`quota_group`；json 名与语义不得变更。
4. **未知字段原样保留**：未登记顶层字段以 `json.RawMessage` 存入 `Task.Extra`，回写时逐字合并；`Decode → EncodeEnvelope → Decode` 往返后逐值一致，旧任务升级不丢配置。
5. **执行核对**：`queue.Execute` 把消息里的步骤装配进 `internal/dag.Graph`，处理器由 `Registry` 按步骤名绑定。

### 两版查验结果（确定性语料，可复现）

`go run ./cmd/gotask compat-audit` 用固定种子生成 100 条混合语料（86 条带双版本 v2、14 条无版本 v1，旧版下标 `i%7==2`），实测：

| 口径 | 结果 |
|---|---|
| 修复前严格入口反序列化失败 | **14/100 = 14.0%**（全部为无版本旧消息，与线上“一成四”一致） |
| 修复后兼容入口解码成功 | **100/100 = 100.0%** |
| 未知字段回写往返保留 | **100/100** |
| 旧任务保留后执行成功率 | **14/14 = 100.0%** |

报告与逐条数据由命令写出到 `artifacts/compat-audit/`：`REPORT.md`（字段集合与数字）、`stats.json`（机器可读）、`corpus.jsonl`（语料原文）、`results.jsonl`（逐条核对）。数字全部由代码计算，测试 `internal/queue/queue_test.go` 与 `api/queue_test.go` 守护同一口径。
