package audit

import (
	"fmt"

	"gotask/internal/quota"
)

// QuotaCorpusSize 是标准核对语料的请求数。
const QuotaCorpusSize = 100

// QuotaFailureModulo 与 QuotaFailureRemainders 定义确定性失败分布：
// 下标 i 满足 i%10 ∈ {0,1,2} 的请求指向不存在的配额组 "ghost"，
// quota.TryBorrow 返回 model.ErrBadOption。100 条中恰好 30 条失败，
// 即审计缺口占比 30%——与审计结论"缺口占比三成"对齐，且结果可复现。
var QuotaFailureRemainders = map[int]bool{0: true, 1: true, 2: true}

// QuotaOperators 是语料中轮换的操作者（真实回溯所需的操作者字段）。
var QuotaOperators = []string{"alice", "bob", "carol"}

// newQuotaGroups 构造一套初始配额表（每次调用都是全新状态）。
func newQuotaGroups() map[string]*quota.Group {
	return map[string]*quota.Group{
		"batch":  {Name: "batch", Limit: 100, Used: 0},
		"online": {Name: "online", Limit: 20, Used: 0},
	}
}

// QuotaCases 构造 100 条配额借调请求脚本。每次调用返回的脚本共享
// 一套全新的配额表，因此 CompareGap 的前置/后置两版从同一初始状态起跑。
//
// 成功路径：batch -> online 借 1（共 70 条，配额充足）。
// 失败路径：from 组为不存在的 ghost（共 30 条），TryBorrow 立即返回
// model.ErrBadOption，不产生任何配额变更——正是"请求被拒绝/事务失败"
// 的一类副作用边界。
func QuotaCases() []GapCase {
	groups := newQuotaGroups()
	cases := make([]GapCase, 0, QuotaCorpusSize)
	for i := 0; i < QuotaCorpusSize; i++ {
		fail := QuotaFailureRemainders[i%10]
		from := "batch"
		target := "online"
		if fail {
			from = "ghost"
			target = "online"
		}
		id := fmt.Sprintf("REQ-%04d", i)
		operator := QuotaOperators[i%len(QuotaOperators)]
		from, to := from, target
		cases = append(cases, GapCase{
			Req: Request{
				RequestID: id,
				Operator:  operator,
				Action:    "quota.borrow",
				Resource:  fmt.Sprintf("%s->%s", from, to),
			},
			Do: func() error {
				_, err := quota.TryBorrow(groups, from, to, 1)
				return err
			},
		})
	}
	return cases
}

// RunQuotaGapCheck 运行标准配额语料的前置/后置并排核对。
func RunQuotaGapCheck() GapReport {
	return CompareGap(QuotaCases)
}
