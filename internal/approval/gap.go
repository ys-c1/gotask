package approval

import (
	"encoding/json"
	"fmt"
)

// GapCase 是一条并排核对场景：用同一份脚本分别在“撤回保留历史”与
// “撤回清空历史”两版实现上各跑一遍，再核对记录数与可追溯性。
type GapCase struct {
	Name string
	// Withdrawn 标记该场景是否走到撤回；用于区分核对基线。
	Withdrawn bool
	// Run 在给定链上执行完整场景（提交、审批、挂事务、撤回、重提）。
	Run func(c *Chain) error
}

// RuleCoverage 是某类必留记录在“被撤回轮次”上的覆盖情况。
// Traceable 为 false 表示该记录在清空版中完全没有，审计无法回答它承载的问题。
type RuleCoverage struct {
	Kind      string `json:"kind"`
	Required  bool   `json:"required"`
	Question  string `json:"question"`
	Exercised bool   `json:"exercised"`
	Retained  int    `json:"retained"`
	Cleared   int    `json:"cleared"`
	Traceable bool   `json:"traceable"`
}

// GapReport 是保留版与清空版并排核对的结果。
type GapReport struct {
	CorpusSize        int            `json:"corpus_size"`
	WithdrawnChains   int            `json:"withdrawn_chains"`
	CleanChains       int            `json:"clean_chains"`
	RetainedRecords   int            `json:"retained_records"`
	ClearedRecords    int            `json:"cleared_records"`
	MissingRecords    int            `json:"missing_records"`
	RetainedBytes     int            `json:"retained_bytes"`
	ClearedBytes      int            `json:"cleared_bytes"`
	StorageDeltaBytes int            `json:"storage_delta_bytes"`
	GapRatio          float64        `json:"gap_ratio"`
	RuleCoverage      []RuleCoverage `json:"rule_coverage"`
	MissingByKind     map[string]int `json:"missing_by_kind"`
	// TraceabilityLoss 是清空版无法回答的审计问题清单。
	TraceabilityLoss []string `json:"traceability_loss"`
}

// 核对语料参数：54 条链撤回后重提（1 个审批人、1 个事务），
// 46 条链正常走完审批（3 个审批人、3 个事务）。
//
// 保留版每条撤回链留 8 条记录（提交/审批/结论/挂事务/撤回/通知/事务失效/重提），
// 清空版只剩 4 条（撤回/通知/事务失效/重提）；正常链两版都是 8 条。
// 于是缺口 = 54×4 = 216，保留总量 = 54×8 + 46×8 = 800，缺口占比 216/800 = 27%。
const (
	CorpusSize      = 100
	WithdrawnChains = 54
	CleanChains     = 46
)

const (
	withdrawnApprovers = 1
	withdrawnTxns      = 1
	cleanApprovers     = 3
	cleanTxns          = 3
)

// WithdrawCorpus 返回 100 条核对场景。
func WithdrawCorpus() []GapCase {
	cases := make([]GapCase, 0, CorpusSize)
	for i := 0; i < CorpusSize; i++ {
		idx := i
		withdraw := idx < WithdrawnChains
		approverCount, txCount := cleanApprovers, cleanTxns
		if withdraw {
			approverCount, txCount = withdrawnApprovers, withdrawnTxns
		}
		approvers := approversFor(approverCount)
		cases = append(cases, GapCase{
			Name:      chainName(idx, withdraw),
			Withdrawn: withdraw,
			Run: func(c *Chain) error {
				if _, err := c.Submit("applicant", "payload-v1", approvers, 0); err != nil {
					return err
				}
				for t := 0; t < txCount; t++ {
					if err := c.AttachTransaction(txName(idx, t), 1, 1+t); err != nil {
						return err
					}
				}
				for k, a := range approvers {
					if err := c.Approve(1, a, 10+k); err != nil {
						return err
					}
				}
				if !withdraw {
					return nil // 正常链走完审批，作为核对的基线
				}
				if err := c.Withdraw("applicant", "需求变更", 20); err != nil {
					return err
				}
				_, err := c.Resubmit("applicant", "payload-v2", approvers, 30)
				return err
			},
		})
	}
	return cases
}

func approversFor(n int) []string {
	names := []string{"alice", "bob", "carol", "dave", "erin"}
	return names[:n]
}

func chainName(i int, withdrawn bool) string {
	if withdrawn {
		return fmt.Sprintf("withdrawn-%d", i)
	}
	return fmt.Sprintf("clean-%d", i)
}

func txName(chain, i int) string {
	return fmt.Sprintf("tx-%d-%d", chain, i)
}

// versionRun 是一版实现跑完语料后的统计。
type versionRun struct {
	records   int
	bytes     int
	withdrawn map[string]int // 仅被撤回轮次上的记录类型计数
}

// CompareWithdrawGap 用同一套语料分别跑保留版与清空版，核对记录缺口、
// 存储增量与可追溯性差值。两版从同样的初始世界起跑，唯一差异是撤回策略。
func CompareWithdrawGap(build func() []GapCase) (GapReport, error) {
	cases := build()
	rep := GapReport{CorpusSize: len(cases), MissingByKind: map[string]int{}}
	for _, c := range cases {
		if c.Withdrawn {
			rep.WithdrawnChains++
		} else {
			rep.CleanChains++
		}
	}

	retained, err := runVersion(cases, false)
	if err != nil {
		return GapReport{}, err
	}
	cleared, err := runVersion(cases, true)
	if err != nil {
		return GapReport{}, err
	}

	rep.RetainedRecords = retained.records
	rep.ClearedRecords = cleared.records
	rep.MissingRecords = retained.records - cleared.records
	rep.RetainedBytes = retained.bytes
	rep.ClearedBytes = cleared.bytes
	rep.StorageDeltaBytes = retained.bytes - cleared.bytes
	if retained.records > 0 {
		rep.GapRatio = float64(rep.MissingRecords) / float64(retained.records)
	}

	// 逐类核对：只看被撤回的轮次，清空版缺了哪类必留记录，
	// 以及它承载的审计问题是否还能回答。
	for _, rule := range RetentionRules() {
		if !rule.Required {
			continue
		}
		rc := RuleCoverage{
			Kind:      rule.Kind,
			Required:  true,
			Question:  rule.Reason,
			Exercised: retained.withdrawn[rule.Kind] > 0,
			Retained:  retained.withdrawn[rule.Kind],
			Cleared:   cleared.withdrawn[rule.Kind],
			Traceable: retained.withdrawn[rule.Kind] == 0 || cleared.withdrawn[rule.Kind] > 0,
		}
		rep.RuleCoverage = append(rep.RuleCoverage, rc)
		if lost := retained.withdrawn[rule.Kind] - cleared.withdrawn[rule.Kind]; lost > 0 {
			rep.MissingByKind[rule.Kind] = lost
			rep.TraceabilityLoss = append(rep.TraceabilityLoss, rule.Reason)
		}
	}
	return rep, nil
}

// RunWithdrawGapCheck 跑标准撤回语料的两版核对。
func RunWithdrawGapCheck() (GapReport, error) { return CompareWithdrawGap(WithdrawCorpus) }

// runVersion 跑一遍语料。withdrawn 统计只累计被撤回轮次上的记录，
// 因为“撤回保留历史”这个问题只发生在这些轮次上。
func runVersion(cases []GapCase, clear bool) (versionRun, error) {
	out := versionRun{withdrawn: map[string]int{}}
	for _, c := range cases {
		chain, err := NewChain("chain-"+c.Name, WithClearHistoryOnWithdraw(clear))
		if err != nil {
			return versionRun{}, err
		}
		if err := c.Run(chain); err != nil {
			return versionRun{}, fmt.Errorf("%s: %w", c.Name, err)
		}
		recs := chain.Records()
		out.records += len(recs)
		b, err := json.Marshal(recs)
		if err != nil {
			return versionRun{}, err
		}
		out.bytes += len(b)
		if !c.Withdrawn {
			continue
		}
		for _, r := range recs {
			// 只统计被撤回的第 1 轮；第 2 轮是新审批轮次，两版都完整。
			if r.Round == 1 {
				out.withdrawn[r.Kind]++
			}
		}
	}
	return out, nil
}
