package merge

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

var trioNames = [3]string{"alpha", "beta", "gamma"}

// trio 返回“两成一败”：alpha、beta 成功，gamma 失败；order 指定完成顺序。
func trio(order [3]int) []model.BranchResult {
	states := [3]model.BranchState{model.BranchSucceeded, model.BranchSucceeded, model.BranchFailed}
	var bs []model.BranchResult
	for i := range trioNames {
		bs = append(bs, model.BranchResult{Name: trioNames[i], State: states[i], Seq: order[i]})
	}
	return bs
}

func build(st [3]model.BranchState, order [3]int) []model.BranchResult {
	var bs []model.BranchResult
	for i := range trioNames {
		bs = append(bs, model.BranchResult{Name: trioNames[i], State: st[i], Seq: order[i]})
	}
	return bs
}

func TestLastWinsDependsOnOrder(t *testing.T) {
	// 同一组结果（两成一败），只改完成顺序，旧规则给出两种答案。
	o1, err := Merge(LastWins, trio([3]int{0, 1, 2})) // gamma 最后完成 → failed
	if err != nil {
		t.Fatal(err)
	}
	o2, err := Merge(LastWins, trio([3]int{0, 2, 1})) // beta 最后完成 → succeeded
	if err != nil {
		t.Fatal(err)
	}
	if o1.Status != Failed || o2.Status != Succeeded {
		t.Fatalf("旧规则应随完成顺序翻转：%s / %s", o1.Status, o2.Status)
	}
	if !o1.Undefined || !o2.Undefined {
		t.Fatal("LastWins 未定义部分成功，应标记 Undefined")
	}
}

func TestDecisionSetTable(t *testing.T) {
	// 规则 × 成功分支数 k（n=3）的判定集合。
	cases := []struct {
		rule  Rule
		k     int
		want  Status
		undef bool
	}{
		{AllPass, 3, Succeeded, false},
		{AllPass, 2, Failed, false},
		{AllPass, 1, Failed, false},
		{AllPass, 0, Failed, false},
		{AnyPass, 3, Succeeded, false},
		{AnyPass, 2, Succeeded, false},
		{AnyPass, 1, Succeeded, false},
		{AnyPass, 0, Failed, false},
		{LastWins, 3, Succeeded, false},
		{LastWins, 2, Succeeded, true}, // 仅当最后完成的是成功分支
		{LastWins, 1, Succeeded, true},
		{LastWins, 0, Failed, false},
		{ExplicitPartial, 3, Succeeded, false},
		{ExplicitPartial, 2, Partial, false},
		{ExplicitPartial, 1, Partial, false},
		{ExplicitPartial, 0, Failed, false},
	}
	for _, c := range cases {
		got, defined, err := DecisionSet(c.rule, 3, c.k)
		if err != nil {
			t.Fatalf("%s k=%d：%v", c.rule, c.k, err)
		}
		if got != c.want || defined == c.undef {
			t.Fatalf("%s k=%d 应得 %s(defined=%v)，实为 %s(defined=%v)",
				c.rule, c.k, c.want, !c.undef, got, defined)
		}
	}
}

func TestOnlyExplicitPartialDefinesMiddle(t *testing.T) {
	// 0<k<n 的格子里，只有 ExplicitPartial 给出显式且稳定的结论。
	for _, rule := range All() {
		if rule == ExplicitPartial {
			if !rule.Defined(3, 2) {
				t.Fatal("ExplicitPartial 应显式定义部分成功")
			}
			if s, _, _ := DecisionSet(rule, 3, 2); s != Partial {
				t.Fatalf("ExplicitPartial k=2 应为 partial，实为 %s", s)
			}
			continue
		}
		if rule.Defined(3, 2) {
			t.Fatalf("%s 不应声称定义了 0<k<n", rule)
		}
	}
}

func TestTotalOutcomesAgree(t *testing.T) {
	for _, st := range [][3]model.BranchState{
		{model.BranchSucceeded, model.BranchSucceeded, model.BranchSucceeded},
		{model.BranchFailed, model.BranchFailed, model.BranchFailed},
	} {
		k := 0
		for _, s := range st {
			if s == model.BranchSucceeded {
				k++
			}
		}
		for _, rule := range All() {
			o, err := Merge(rule, build(st, [3]int{0, 1, 2}))
			if err != nil {
				t.Fatalf("%s：%v", rule, err)
			}
			want, _, _ := DecisionSet(rule, 3, k)
			if o.Status != want {
				t.Fatalf("%s 对 %v 应得 %s，实为 %s", rule, st, want, o.Status)
			}
			if o.Undefined {
				t.Fatalf("%s 在全成/全败时不应标记 Undefined", rule)
			}
		}
	}
}

func TestPartialStableAcrossOrder(t *testing.T) {
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {2, 1, 0}, {2, 0, 1}} {
		o, err := Merge(ExplicitPartial, trio(order))
		if err != nil {
			t.Fatal(err)
		}
		if o.Status != Partial || o.Undefined {
			t.Fatalf("顺序 %v 应判 partial 且不标记 Undefined，实为 %s undef=%v", order, o.Status, o.Undefined)
		}
	}
}

func TestRetryAndRecalcCounts(t *testing.T) {
	// 两成一败的正例：每种规则的重跑/补算次数，以及分支级记录是否完整。
	// ExplicitPartial → partial：重跑 1（gamma），补算 0。
	// AllPass         → failed： 重跑 1，补算 0。
	// AnyPass         → succeeded：重跑 0，补算 0（规则已判无需修复）。
	// LastWins 随顺序：gamma 最后→failed 重跑 1 补算 0；beta 最后→succeeded 重跑 0 补算 0。
	want := map[Rule]map[int][2]int{ // order[2] 是 alpha 的 Seq；用 orderKey 判断
		AllPass:         {0: {1, 0}},
		AnyPass:         {0: {0, 0}},
		ExplicitPartial: {0: {1, 0}},
	}
	for rule, byOrder := range want {
		o, err := Merge(rule, trio([3]int{0, 1, 2}))
		if err != nil {
			t.Fatal(err)
		}
		w := byOrder[0]
		if len(o.Retry) != w[0] || len(o.Recalculate) != w[1] {
			t.Fatalf("%s：重跑/补算应为 %d/%d，实为 %v/%v", rule, w[0], w[1], o.Retry, o.Recalculate)
		}
		if len(o.Succeeded) != 2 || len(o.Failed) != 1 || o.Failed[0] != "gamma" {
			t.Fatalf("%s 分支级记录丢失：成功 %v 失败 %v", rule, o.Succeeded, o.Failed)
		}
	}
	// LastWins 两种顺序
	for order, w := range map[[3]int][2]int{
		{0, 1, 2}: {1, 0}, // gamma 最后 → failed
		{0, 2, 1}: {0, 0}, // beta 最后 → succeeded
	} {
		o, err := Merge(LastWins, trio(order))
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Retry) != w[0] {
			t.Fatalf("LastWins 顺序 %v 重跑应为 %d，实为 %v", order, w[0], o.Retry)
		}
	}
}

func TestRecalculateDownstream(t *testing.T) {
	// gamma 失败；delta 依赖 gamma 却“成功”了，其产物已失效；eps 又依赖 delta。
	bs := []model.BranchResult{
		{Name: "alpha", State: model.BranchSucceeded, Seq: 0},
		{Name: "beta", State: model.BranchSucceeded, Seq: 1},
		{Name: "gamma", State: model.BranchFailed, Seq: 2},
		{Name: "delta", State: model.BranchSucceeded, Seq: 3, Deps: []string{"gamma"}},
		{Name: "eps", State: model.BranchSucceeded, Seq: 4, Deps: []string{"delta"}},
	}
	o, err := Merge(ExplicitPartial, bs)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Retry) != 1 || o.Retry[0] != "gamma" {
		t.Fatalf("重跑应为 [gamma]，实为 %v", o.Retry)
	}
	if len(o.Recalculate) != 2 || o.Recalculate[0] != "delta" || o.Recalculate[1] != "eps" {
		t.Fatalf("补算应为 [delta eps]，实为 %v", o.Recalculate)
	}

	// 全通过：不重跑也不补算。
	ok := []model.BranchResult{
		{Name: "alpha", State: model.BranchSucceeded, Seq: 0},
		{Name: "beta", State: model.BranchSucceeded, Seq: 1},
	}
	o2, err := Merge(AllPass, ok)
	if err != nil {
		t.Fatal(err)
	}
	if len(o2.Retry) != 0 || len(o2.Recalculate) != 0 {
		t.Fatalf("全通过时不应重跑或补算：%v %v", o2.Retry, o2.Recalculate)
	}
}

func TestExhaustiveDisagreement(t *testing.T) {
	// 穷举 n=3 的 8 种分支终态 × 3 种完成顺序 = 24 个样例，
	// 比较 LastWins 与 ExplicitPartial，统计结论不一致的占比。
	// 全成、全败的 6 个样例两种规则一致；0<k<3 的 18 个样例必不一致
	// （ExplicitPartial 恒为 partial，LastWins 按顺序摆动）→ 18/24 = 75%。
	orders := [][3]int{{0, 1, 2}, {0, 2, 1}, {2, 1, 0}}
	var total, disagree int
	for mask := 0; mask < 8; mask++ {
		var st [3]model.BranchState
		for i := range st {
			if mask&(1<<i) != 0 {
				st[i] = model.BranchSucceeded
			} else {
				st[i] = model.BranchFailed
			}
		}
		for _, order := range orders {
			bs := build(st, order)
			old, err := Merge(LastWins, bs)
			if err != nil {
				t.Fatal(err)
			}
			neu, err := Merge(ExplicitPartial, bs)
			if err != nil {
				t.Fatal(err)
			}
			total++
			if old.Status != neu.Status {
				disagree++
			}
		}
	}
	if total != 24 || disagree != 18 {
		t.Fatalf("应为 18/24 分歧，实为 %d/%d", disagree, total)
	}
}

func TestLastWinsFlipRateOnPartial(t *testing.T) {
	// 真实场景：两个成功一个失败，只把 6 种完成顺序轮换一遍。
	// LastWins 在 6 种顺序里给 4 次 succeeded、2 次 failed；
	// 少数结论占 2/6 ≈ 33%，即“结论不一致占比三成”。
	// ExplicitPartial 在 6 种顺序里恒为 partial，不受顺序影响。
	perms := [][3]int{
		{0, 1, 2}, {0, 2, 1}, {1, 0, 2},
		{1, 2, 0}, {2, 0, 1}, {2, 1, 0},
	}
	tally := map[Status]int{}
	for _, order := range perms {
		o, err := Merge(LastWins, trio(order))
		if err != nil {
			t.Fatal(err)
		}
		tally[o.Status]++
		if p, err := Merge(ExplicitPartial, trio(order)); err != nil || p.Status != Partial {
			t.Fatalf("顺序 %v ExplicitPartial 应恒为 partial：%v %v", order, p, err)
		}
	}
	if len(tally) != 2 || tally[Failed] != 2 || tally[Succeeded] != 4 {
		t.Fatalf("旧规则在 6 种完成顺序上应 4 成 2 败，实为 %v", tally)
	}
}

func TestThreeRulesDisagreement(t *testing.T) {
	// 三条隐式规则（AllPass、AnyPass、LastWins）在两成一败上给出 2 种结论：
	// AllPass → failed，AnyPass → succeeded，LastWins 随顺序摆动。
	// 同一组分支结果、同一套规则，结论并不唯一，这就是必须显式定义部分成功的理由。
	seen := map[Status][]Rule{}
	for _, rule := range Implicit() {
		o, err := Merge(rule, trio([3]int{0, 1, 2}))
		if err != nil {
			t.Fatal(err)
		}
		seen[o.Status] = append(seen[o.Status], rule)
	}
	if len(seen) != 2 || len(seen[Succeeded]) != 1 || len(seen[Failed]) != 2 {
		t.Fatalf("两成一败下应出现两种结论，实为 %v", seen)
	}
}

func TestValidation(t *testing.T) {
	good := []model.BranchResult{
		{Name: "a", State: model.BranchSucceeded, Seq: 0},
		{Name: "b", State: model.BranchFailed, Seq: 1},
	}
	cases := map[string][]model.BranchResult{
		"缺名":     {{State: model.BranchSucceeded, Seq: 0}, {Name: "b", State: model.BranchFailed, Seq: 1}},
		"重名":     {{Name: "a", State: model.BranchSucceeded, Seq: 0}, {Name: "a", State: model.BranchFailed, Seq: 1}},
		"非法终态":   {{Name: "a", State: "unknown", Seq: 0}, good[1]},
		"数量不足":   {good[0]},
		"Seq 重复": {{Name: "a", State: model.BranchSucceeded, Seq: 0}, {Name: "b", State: model.BranchFailed, Seq: 0}},
	}
	for name, bs := range cases {
		rule := ExplicitPartial
		if name == "Seq 重复" {
			rule = LastWins // 只有 LastWins 需要完成顺序
		}
		if _, err := Merge(rule, bs); err == nil {
			t.Fatalf("%s 应报错", name)
		} else if !errors.Is(err, model.ErrIncomplete) {
			t.Fatalf("%s 应报 ErrIncomplete，实为 %v", name, err)
		}
	}
	// ExplicitPartial 不依赖 Seq，重复 Seq 不影响判定。
	dupSeq := []model.BranchResult{good[0], {Name: "b", State: model.BranchFailed, Seq: 0}}
	if o, err := Merge(ExplicitPartial, dupSeq); err != nil || o.Status != Partial {
		t.Fatalf("ExplicitPartial 不应要求 Seq 唯一：%v %v", o, err)
	}
	if _, err := Merge("bogus", good); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("未知规则应报 ErrBadOption，实为 %v", err)
	}
	if _, _, err := DecisionSet("bogus", 3, 2); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("DecisionSet 未知规则应报 ErrBadOption，实为 %v", err)
	}
}

func TestEmptyBranches(t *testing.T) {
	o, err := Merge(ExplicitPartial, nil)
	if err != nil {
		t.Fatalf("空集合不应报错：%v", err)
	}
	if o.Status != "" || len(o.Retry) != 0 {
		t.Fatalf("空集合应返回空结论：%+v", o)
	}
}
