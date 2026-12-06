// Package reconcile 做半完成状态对账。
//
// 对账任务的目标：把"系统账面"与"外部副作用真实状态"逐 run、逐 step 比对，
// 输出结构化 Finding，使半完成状态可被定时任务认领，而不是人工翻单。
package reconcile

import (
	"fmt"

	"gotask/internal/dlq"
	"gotask/internal/model"
)

// 发现类型。
const (
	// FindingHalfDone 已确认副作用存在但未回滚：账面说没有，外部系统里还有。
	FindingHalfDone = "half-done"
	// FindingAmbiguous 副作用状态无法判定，需要人工裁决。
	FindingAmbiguous = "ambiguous"
	// FindingDLQOpen 死信队列中尚未人工处理的补偿失败。
	FindingDLQOpen = "dlq-open"
)

// EffectRecord 是一个步骤的账面记录。
type EffectRecord struct {
	// Committed 账面是否记录了该副作用（步骤执行到了哪一步）。
	Committed bool
	// Reverted 账面是否记录了补偿完成。
	Reverted bool
	// Effect 外部系统回查状态，取 model.Effect* 常量；无法回查时为 unknown。
	Effect string
}

// Finding 是一条对账发现。
type Finding struct {
	RunID  string
	Step   string
	Kind   string
	Detail string
}

// Ledger 是一次 run 的账面：步骤名 -> 账面记录。
type Ledger map[string]EffectRecord

// Reconcile 比对一批 run 的账面与外部状态，返回全部不一致发现。
//
// 识别规则（任一成立即出 Finding，绝不静默）：
//   - half-done：外部确认副作用存在（present），但账面说它不该在——
//     账面未提交（调用边界半完成）或账面声称已回滚（假回滚）；
//     账面正常提交且未回滚的 present 是账实一致，不报；
//   - ambiguous：外部状态无法判定（unknown 或回查失败），账面也未确认回滚。
func Reconcile(runID string, ledger Ledger) []Finding {
	var out []Finding
	// 固定遍历顺序，输出可复现。
	names := make([]string, 0, len(ledger))
	for name := range ledger {
		names = append(names, name)
	}
	// 简单排序，避免引入 sort 之外的依赖顺序不确定性。
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j-1] > names[j]; j-- {
			names[j-1], names[j] = names[j], names[j-1]
		}
	}
	for _, name := range names {
		r := ledger[name]
		switch r.Effect {
		case model.EffectPresent:
			// 外部有东西：账面未提交（半完成）或声称已回滚（假回滚）才算不一致。
			if !r.Committed || r.Reverted {
				out = append(out, Finding{
					RunID:  runID,
					Step:   name,
					Kind:   FindingHalfDone,
					Detail: detail(r),
				})
			}
		case model.EffectUnknown:
			if !r.Reverted {
				out = append(out, Finding{
					RunID: runID, Step: name, Kind: FindingAmbiguous,
					Detail: "外部状态无法判定且未确认回滚，需人工裁决",
				})
			}
		case model.EffectAbsent:
			// 外部无副作用，账实一致。
		default:
			out = append(out, Finding{
				RunID: runID, Step: name, Kind: FindingAmbiguous,
				Detail: "回查返回非法状态: " + r.Effect,
			})
		}
	}
	return out
}

func detail(r EffectRecord) string {
	if r.Reverted {
		return "账面声称已回滚但外部副作用仍存在（假回滚）"
	}
	return "外部副作用存在但账面未提交（调用边界半完成）"
}

// WithDLQ 把死信队列中所有待处理条目并为对账发现。
// 去重规则：同一 run+step 已出 finding 时不重复报 dlq-open，
// 因为 half-done/ambiguous 已覆盖该半完成状态。
func WithDLQ(findings []Finding, q *dlq.Queue) []Finding {
	seen := map[string]bool{}
	for _, f := range findings {
		seen[f.RunID+"/"+f.Step] = true
	}
	out := append([]Finding(nil), findings...)
	for _, e := range q.Open() {
		key := e.RunID + "/" + e.Step
		if seen[key] {
			continue
		}
		out = append(out, Finding{
			RunID:  e.RunID,
			Step:   e.Step,
			Kind:   FindingDLQOpen,
			Detail: fmt.Sprintf("补偿失败待人工处理：%s（%s）", e.Action, e.Reason),
		})
		seen[key] = true
	}
	return out
}
