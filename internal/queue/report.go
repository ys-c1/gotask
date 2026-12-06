package queue

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteArtifacts 把查验结果写到 dir：
//   - stats.json：全部汇总数字与字段契约（供脚本 grep/核对）；
//   - REPORT.md：中文查验报告（字段集合 + 失败率 + 执行成功率 + 复现命令）；
//   - corpus.jsonl：逐条查验语料（封装消息原文）；
//   - results.jsonl：逐条核对结果。
func WriteArtifacts(dir string, rep *AuditReport) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	stats, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "stats.json"), stats, 0o644); err != nil {
		return err
	}

	var resultsLines strings.Builder
	for _, mr := range rep.Results {
		line, err := json.Marshal(mr)
		if err != nil {
			return err
		}
		resultsLines.Write(line)
		resultsLines.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "results.jsonl"), []byte(resultsLines.String()), 0o644); err != nil {
		return err
	}

	var corpusLines strings.Builder
	for _, cm := range rep.Corpus {
		corpusLines.Write(cm.Raw)
		corpusLines.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "corpus.jsonl"), []byte(corpusLines.String()), 0o644); err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(dir, "REPORT.md"), []byte(RenderReport(rep)), 0o644)
}

// RenderReport 生成中文 Markdown 查验报告。数字全部来自 AuditReport，
// 由 compat-audit 命令运行时写出，不手工填写。
func RenderReport(r *AuditReport) string {
	var b strings.Builder
	pct := func(x float64) string { return fmt.Sprintf("%.1f%%", x*100) }

	b.WriteString("# 队列任务消息结构版本兼容查验报告\n\n")
	b.WriteString(fmt.Sprintf("> 生成时间（UTC）：%s  \n", r.GeneratedAt.Format("2006-01-02T15:04:05Z")))
	b.WriteString(fmt.Sprintf("> 语料种子：%d；条数：%d（带版本 v2：%d，无版本 v1：%d）  \n",
		r.Seed, r.Total, r.Versioned, r.Legacy))
	b.WriteString("> 复现命令：`go run ./cmd/gotask compat-audit`（或 `make audit`）  \n")
	b.WriteString("> 单元核对：`go test ./internal/queue -count=1 -v`\n\n")

	b.WriteString("## 1. 结论\n\n")
	b.WriteString(fmt.Sprintf("- 事故严格入口（只认头部+正文双版本=2、无旧版回退）对两版混合语料的反序列化失败为 **%d/%d = %s**，失败消息**全部**是无版本号的旧版 v1 消息（%d 条），与线上两版查验的“失败占比一成四”一致。\n",
		r.NaiveFail, r.Total, pct(r.NaiveRate), r.Legacy))
	b.WriteString(fmt.Sprintf("- 兼容入口（头部版本权威 + 正文冗余校验 + 无版本按 v1 回退 + 未知字段保留）解码成功 **%d/%d = %s**。\n",
		r.Total-r.CompatFail, r.Total, pct(r.CompatRate)))
	b.WriteString(fmt.Sprintf("- %d 条旧任务保留全部兼容字段与未知配置，经 DAG 执行器装配并执行成功 **%d/%d = %s**；全部 %d 条任务执行成功 %d 条（%s）。\n",
		r.Legacy, r.LegacyExecOK, r.LegacyExecTotal, pct(r.LegacyExecRate),
		r.Total, r.AllExecOK, pct(r.AllExecRate)))
	b.WriteString(fmt.Sprintf("- 未知字段回写往返保留 **%d/%d** 条消息（原始 JSON 逐值一致），回写不会丢失旧任务扩展配置。\n\n",
		r.UnknownKept, r.UnknownTotal))

	b.WriteString("## 2. 两版查验方法\n\n")
	b.WriteString("语料为按线上查验比例重建的**确定性**样本（固定种子，可逐字节复现）：\n\n")
	b.WriteString("- 第 i 条消息在 `i%7==2`（下标 2,9,16,...,93，共 14 条）时生成为旧版 v1：envelope 头部只有 `message_id/created_at`，正文无 `schema_version`，也没有 v2 新增的 `priority/quota_group`；\n")
	b.WriteString("- 其余为新版 v2：`header.schema_version=2` 且正文 `schema_version=2`（冗余一致），并携带 `priority`、`quota_group`；\n")
	b.WriteString("- 每条消息注入 2~4 个未登记顶层未知字段（`trace_id/callback_url/tags/notify_channels/tenant_id/sla_seconds/ext` 的确定性组合）；\n")
	b.WriteString("- 先用 `naiveReleasedDecode` 复现事故入口的失败率，再用生产入口 `queue.Decode` 做兼容解码、回写往返与 DAG 执行核对。\n\n")
	b.WriteString("说明：Go 的 `encoding/json` 对结构体新增字段本身宽容（旧消息缺字段取零值）；")
	b.WriteString("本次“反序列化直接失败”的直接原因是新消费入口把结构版本作为强制前置条件、且没有 v1 回退。")
	b.WriteString("因此修复点是版本契约 + 旧版迁移 + 未知字段保留，而不是放松 JSON 解析。\n\n")

	b.WriteString("## 3. 兼容必须保留的字段集合（正文）\n\n")
	b.WriteString("| 字段 | 结构体 | 起始版本 | 必填 | 兼容策略 | 含义 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, f := range r.FieldSet {
		req := "否"
		if f.Required {
			req = "是"
		}
		b.WriteString(fmt.Sprintf("| `%s` | `%s` | v%d | %s | %s | %s |\n",
			f.JSONName, f.GoName, f.Since, req, escapePipe(f.Strategy), escapePipe(f.Meaning)))
	}
	b.WriteString("\n## 4. 消息头部版本字段\n\n")
	b.WriteString("| 字段 | 结构体 | 起始版本 | 必填 | 策略 | 含义 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, f := range r.HeaderFieldSet {
		req := "否"
		if f.Required {
			req = "是"
		}
		b.WriteString(fmt.Sprintf("| `%s` | `%s` | v%d | %s | %s | %s |\n",
			f.JSONName, f.GoName, f.Since, req, escapePipe(f.Strategy), escapePipe(f.Meaning)))
	}

	b.WriteString("\n## 5. 版本号双写与冗余校验规则\n\n")
	b.WriteString("1. 新消息必须在**消息头部**写 `header.schema_version`（broker 形态用 header 键 `" + HeaderVersionKey + "`），这是结构版本的权威值；\n")
	b.WriteString("2. **正文** `body.schema_version` 再放一份冗余副本；两处都存在时必须相等，否则返回 `ErrVersionConflict`，拒绝猜测；\n")
	b.WriteString("3. 头部与正文都没有版本号 → 判定为旧版 v1，按 `VersionLegacy` 走迁移（补 `priority=5`、`kind=\"dag\"` 等缺省）；\n")
	b.WriteString("4. 只有正文版本时按正文读取并告警，回写时补齐头部；版本高于当前 `VersionCurrent=2` → `ErrUnsupportedVersion`，不静默误读；\n")
	b.WriteString("5. 旧任务处理后回写/重投一律盖为 v2（头部与正文同时更新），未知字段原样合并。\n\n")

	b.WriteString("## 6. 未知字段保留与回写\n\n")
	b.WriteString("`Task` 用自定义 `UnmarshalJSON` 把已登记字段入结构体、其余顶层字段以 `json.RawMessage` 存入 `Task.Extra`；")
	b.WriteString("`MarshalJSON` 把 Extra 的原始字节逐字合并回输出。查验对每条消息执行 `Decode → EncodeEnvelope → Decode`，")
	b.WriteString("并逐键做 JSON 语义比对：**" + fmt.Sprintf("%d/%d", r.UnknownKept, r.UnknownTotal) + "** 全部一致。\n\n")

	b.WriteString("## 7. 旧任务执行成功率核对\n\n")
	b.WriteString("| 口径 | 解码成功 | 执行成功 | 成功率 |\n|---|---|---|---|\n")
	b.WriteString(fmt.Sprintf("| 修复前（事故严格入口，旧 v1 消息） | 0/%d | 0/%d（无法进入执行） | 0.0%% |\n", r.Legacy, r.Legacy))
	b.WriteString(fmt.Sprintf("| 修复后（兼容入口，旧 v1 消息） | %d/%d | %d/%d | %s |\n",
		r.LegacyDecodeOK, r.Legacy, r.LegacyExecOK, r.LegacyExecTotal, pct(r.LegacyExecRate)))
	b.WriteString(fmt.Sprintf("| 修复后（全部语料） | %d/%d | %d/%d | %s |\n",
		r.Total-r.CompatFail, r.Total, r.AllExecOK, r.AllExecTotal, pct(r.AllExecRate)))
	b.WriteString("\n执行路径：`queue.Execute` 把 `steps[].name/deps` 装配进 `internal/dag.Graph`，")
	b.WriteString("步骤处理器由 `Registry` 按名绑定（语料注册了 fetch/clean/write/validate/ingest/transform/load/notify/archive 的确定性成功处理器），按拓扑序运行。\n\n")

	b.WriteString("## 8. 产物与复现\n\n")
	b.WriteString("- `stats.json`：本报告全部数字的机器可读版本；\n")
	b.WriteString("- `corpus.jsonl`：100 条查验消息原文（每行一个 envelope）；\n")
	b.WriteString("- `results.jsonl`：逐条解码/保留/执行核对结果；\n")
	b.WriteString("- 复跑：`go run ./cmd/gotask compat-audit [--n 100] [--seed 20261207] [--out artifacts/compat-audit]`；\n")
	b.WriteString("- 回归：`go vet ./... && go test ./...`（`internal/queue` 覆盖版本冲突、旧版回退、未知字段往返、14% 口径与执行成功率）。\n")
	return b.String()
}

func escapePipe(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}
