// Package merge 把并行分支的分支级结果汇总成一个总状态。
//
// 三条“隐式”规则（AllPass、AnyPass、LastWins）都把“部分成功”硬塞进成功或失败，
// 其中 LastWins 还按最后完成的分支取值：同一组分支结果，完成顺序一变结论就翻转。
// ExplicitPartial 显式定义第三种终态 partial，是推荐采用的规则。
//
// 分支结果必须按分支记录并带分支名；只留一个总状态会让重跑判断失去依据。
package merge

import (
	"fmt"

	"gotask/internal/model"
)

// Rule 是合并规则。
type Rule string

const (
	// AllPass 全通过：所有分支都成功才算成功，其余一律失败。
	AllPass Rule = "all-pass"
	// AnyPass 任一通过：只要有一支成功就算成功，全败才失败。
	AnyPass Rule = "any-pass"
	// LastWins 取最后完成分支（Seq 最大）的终态；未定义部分成功的语义。
	LastWins Rule = "last-wins"
	// ExplicitPartial 显式部分成功：全成为 succeeded，全败为 failed，
	// 有成功也有失败为 partial。
	ExplicitPartial Rule = "partial"
)

// All 返回全部规则，供并排对照与穷举核对。
func All() []Rule { return []Rule{AllPass, AnyPass, LastWins, ExplicitPartial} }

// Implicit 返回三条未显式定义部分成功的规则。
func Implicit() []Rule { return []Rule{AllPass, AnyPass, LastWins} }

// Status 是合并后的总状态。
type Status string

const (
	Succeeded Status = "succeeded" // 全部通过
	Failed    Status = "failed"    // 全部失败，或规则判定失败
	Partial   Status = "partial"   // 部分成功：有通过也有失败
)

// Defined 返回该规则是否在 k（0<k<n）时显式定义了结论。
// LastWins 的结论取决于完成顺序，故 false。
func (r Rule) Defined(n, k int) bool { return r == ExplicitPartial || k == 0 || k == n }

// DecisionSet 返回规则在 n 个分支、k 个成功时的判定集合。
// defined=false 表示该规则没有定义这一格的语义（LastWins 在 0<k<n 时）。
//
//	k == n → Succeeded          k == 0 → Failed
//	0 < k < n:
//	  AllPass          → Failed
//	  AnyPass          → Succeeded
//	  LastWins         → 随完成顺序在 Succeeded/Failed 间摆动
//	  ExplicitPartial  → Partial
func DecisionSet(rule Rule, n, k int) (Status, bool, error) {
	switch rule {
	case AllPass, AnyPass, LastWins, ExplicitPartial:
	default:
		return "", false, fmt.Errorf("%w: 未知合并规则 %q", model.ErrBadOption, rule)
	}
	if n <= 0 || k < 0 || k > n {
		return "", false, fmt.Errorf("%w: 分支计数非法 n=%d k=%d", model.ErrBadOption, n, k)
	}
	switch {
	case k == n:
		return Succeeded, true, nil
	case k == 0:
		return Failed, true, nil
	}
	switch rule {
	case AllPass:
		return Failed, true, nil
	case AnyPass:
		return Succeeded, true, nil
	case LastWins:
		return Succeeded, false, nil // 仅表示“可能成功”，具体看完成顺序
	default:
		return Partial, true, nil
	}
}

// Outcome 是一次合并的结论。
// Failed/Succeeded 始终按分支名保留分支级结果；只看 Status 无法知道哪支失败。
type Outcome struct {
	Status      Status
	Rule        Rule
	Undefined   bool     // 规则未定义部分成功（LastWins 遇到 0<k<n）
	Failed      []string // 失败分支名，按输入顺序
	Succeeded   []string // 成功分支名，按输入顺序
	Retry       []string // 需要重跑的分支名
	Recalculate []string // 需要补算的分支名（重跑分支下游中仍为成功者）
}

// Merge 按规则汇总分支结果。
//
// 结构不完整（缺名、重名、终态非法、分支少于 2）一律报错，不做猜测性合并；
// branches 为空时返回空结论，表示无需汇总。
//
// 重跑与补算次数：
//   - 总状态为 failed/partial 时才安排修复：Retry 取全部失败分支，
//     数量 = 失败分支数；Recalculate 取这些失败分支的传递下游中仍为成功的分支，
//     数量随依赖而定，无依赖时为 0。
//   - 总状态为 succeeded 时规则已判无需修复：Retry 与 Recalculate 都为 0，
//     失败分支名仍保留在 Failed 中供审计。
func Merge(rule Rule, branches []model.BranchResult) (Outcome, error) {
	switch rule {
	case AllPass, AnyPass, LastWins, ExplicitPartial:
	default:
		return Outcome{}, fmt.Errorf("%w: 未知合并规则 %q", model.ErrBadOption, rule)
	}
	if len(branches) == 0 {
		return Outcome{Rule: rule}, nil
	}
	if err := validate(branches, rule == LastWins); err != nil {
		return Outcome{}, err
	}

	out := Outcome{Rule: rule}
	for _, b := range branches {
		switch b.State {
		case model.BranchSucceeded:
			out.Succeeded = append(out.Succeeded, b.Name)
		case model.BranchFailed:
			out.Failed = append(out.Failed, b.Name)
		}
	}
	n, k := len(branches), len(out.Succeeded)

	switch rule {
	case AllPass, AnyPass, ExplicitPartial:
		st, _, _ := DecisionSet(rule, n, k)
		out.Status = st
	case LastWins:
		last := branches[0]
		for _, b := range branches[1:] {
			if b.Seq > last.Seq {
				last = b
			}
		}
		out.Status = Status(last.State)
		out.Undefined = 0 < k && k < n
	}

	if out.Status != Succeeded {
		out.Retry = append([]string(nil), out.Failed...)
		out.Recalculate = downstreamSuccessful(branches, out.Retry)
	}
	return out, nil
}

// downstreamSuccessful 返回被重跑分支的传递下游中仍为成功的分支名，按输入顺序。
func downstreamSuccessful(branches []model.BranchResult, retried []string) []string {
	if len(retried) == 0 {
		return nil
	}
	stale := map[string]bool{}
	queue := append([]string(nil), retried...)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, b := range branches {
			if stale[b.Name] || !dependsOn(b, cur) {
				continue
			}
			stale[b.Name] = true
			queue = append(queue, b.Name)
		}
	}
	var out []string
	for _, b := range branches {
		if stale[b.Name] && b.State == model.BranchSucceeded {
			out = append(out, b.Name)
		}
	}
	return out
}

func dependsOn(b model.BranchResult, upstream string) bool {
	for _, d := range b.Deps {
		if d == upstream {
			return true
		}
	}
	return false
}

// validate 检查分支结果的结构完整性；needSeq 为真时再检查完成顺序。
func validate(branches []model.BranchResult, needSeq bool) error {
	if len(branches) < 2 {
		return fmt.Errorf("%w: 汇总至少需要 2 个分支，实际 %d", model.ErrIncomplete, len(branches))
	}
	seen := map[string]bool{}
	for _, b := range branches {
		if b.Name == "" {
			return fmt.Errorf("%w: 分支结果缺少分支名", model.ErrIncomplete)
		}
		if seen[b.Name] {
			return fmt.Errorf("%w: 分支名重复 %s", model.ErrIncomplete, b.Name)
		}
		seen[b.Name] = true
		switch b.State {
		case model.BranchSucceeded, model.BranchFailed:
		default:
			return fmt.Errorf("%w: 分支 %s 终态非法 %q", model.ErrIncomplete, b.Name, b.State)
		}
	}
	if !needSeq {
		return nil
	}
	seenSeq := map[int]bool{}
	for _, b := range branches {
		if b.Seq < 0 {
			return fmt.Errorf("%w: 分支 %s 的完成顺序非法 %d", model.ErrIncomplete, b.Name, b.Seq)
		}
		if seenSeq[b.Seq] {
			return fmt.Errorf("%w: 完成顺序重复 %d", model.ErrIncomplete, b.Seq)
		}
		seenSeq[b.Seq] = true
	}
	return nil
}
