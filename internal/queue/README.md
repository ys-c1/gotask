# internal/queue：队列任务消息的结构版本兼容

解决的问题：新版本上线后，队列中仍有旧版本创建的任务消息。旧消息没有结构版本号（头部、正文都没有），而新结构体新增了 `priority`、`quota_group` 字段；缺少旧版回退的严格反序列化入口会让这部分消息直接失败（查验占比 14%）。

本包提供：版本双写与冗余校验、v1 旧消息隐式识别与迁移、未知字段原始保留与回写、把消息装配进 `internal/dag` 执行的注册表，以及可复现的两版查验命令。

## 线上消息形态

封装形态（查验/落盘使用）：

```json
{
  "header": { "schema_version": 2, "message_id": "msg-1", "created_at": 1796500000 },
  "body": {
    "schema_version": 2,
    "id": "task-1",
    "kind": "dag",
    "steps": [ { "name": "fetch", "deps": [] }, { "name": "write", "deps": ["fetch"] } ],
    "plan": { "every": 60, "catch": true, "max_run": 3 },
    "gate": { "name": "release", "timeout": 30, "state": "pending" },
    "options": { "retry_times": 3, "base_ms": 200, "cap_ms": 5000, "budget": 10 },
    "config": { "env": "prod" },
    "priority": 7,
    "quota_group": "settle",
    "trace_id": "tr-xyz",
    "ext": { "tenant": "t1" }
  }
}
```

broker 形态：只投递 `body`，版本放在 broker header `X-Gotask-Schema-Version: 2`（见 `BrokerHeaders` / `DecodeWithBrokerHeaders`）。

## 版本规则

| 头部 `schema_version` | 正文 `schema_version` | 判定 |
|---|---|---|
| 2 | 2 | 当前 v2，正常解码 |
| 2 | 1（或反之） | `ErrVersionConflict`，拒绝猜测 |
| 无 | 无 | 旧版 v1（`Info.Legacy=true`），迁移缺省后可读 |
| 无 | 2 | 按正文 v2 读取并告警，回写补齐头部 |
| > 2 | > 2 | `ErrUnsupportedVersion` |

## 用法

```go
import "gotask/internal/queue"

// 1) 解码（自动识别 envelope / 扁平正文）
task, info, err := queue.Decode(rawMessage)
if err != nil { /* 版本冲突/非法格式/不支持版本 */ }
// info.SourceVersion == 1 表示这是无版本旧消息，已迁移：
// task.Priority == queue.DefaultPriority(5)，task.Kind == "dag"

// 2) 未知字段在 task.Extra（map[string]json.RawMessage），回写自动原样合并
out, err := queue.EncodeEnvelope(task, queue.Header{MessageID: task.ID})
// out 的 header.schema_version 与 body.schema_version 都被盖为 2，Extra 不丢

// 3) 绑定处理器并执行（函数不进消息，按步骤名注册）
reg := queue.NewRegistry()
reg.Register("fetch", func() error { return nil })
reg.Register("write", func() error { return nil })
run, err := queue.Execute(task, reg) // 装配 dag.Graph，按拓扑序执行
```

经 `api` 包的对外别名：`api.DecodeQueueMessage`、`api.EncodeQueueEnvelope`、`api.NewQueueRegistry`、`api.ExecuteQueueTask`、`api.QueueCompatibilityFieldSet`。

## 兼容必须保留的字段集合

权威清单在 `fieldset.go` 的 `CompatibilityFieldSet()` / `HeaderFieldSet()`，报告表格由它渲染，并有测试 `TestCompatibilityFieldSetCoversWireTags` 守护与 `Task` json 标签一致。正文红线字段：

`id`、`kind`、`steps`（`name`/`deps`）、`plan`（`every`/`catch`/`max_run`）、`gate`（`name`/`timeout`/`state`）、`options`（`retry_times`/`base_ms`/`cap_ms`/`budget`）、`config`、`schema_version`（v2 冗余）、`priority`（v2 新增，旧缺省 5）、`quota_group`（v2 新增，旧缺省空），以及任意未登记顶层字段（`Task.Extra` 原样保留）。

## 查验与回归

```bash
go run ./cmd/gotask compat-audit        # 生成 artifacts/compat-audit/{REPORT.md,stats.json,corpus.jsonl,results.jsonl}
go test ./internal/queue -count=1 -v   # 12 个用例
go test ./api -run TestQueue -count=1 -v
```

默认语料 100 条、种子 20261207，旧版规则 `i%7==2` 恰为 14 条：修复前严格入口失败 14/100=14.0%，修复后兼容解码 100/100、未知字段往返 100/100、14 条旧任务执行 14/14 成功。数字由 `Audit` 计算并被测试断言，不是手工填写。

## 设计说明

- Go 的 `encoding/json` 对结构体新增字段本身宽容（旧 JSON 缺字段取零值）；事故中“反序列化直接失败”的直接原因是新入口把结构版本作为强制前置条件且无 v1 回退。`audit.go` 的 `naiveReleasedDecode` 原样复现该入口的失败口径，仅用于对比，业务入口统一走 `Decode`。
- 未知字段保留用 `json.RawMessage` 而非 `map[string]any`：前者保留原始字节与数值精度，回写逐字合并。
- 本包只依赖标准库、`internal/dag` 与 `internal/model`，无外部服务、无 goroutine、无常驻进程。
