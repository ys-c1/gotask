// experiment.go 用同一套确定性语料做三组对照，量化职责分离的收益与代价：
//
//  1. 自审通过占比：有校验 vs 无校验（题述“一成六”的复现与清零）；
//  2. 审批时长：分离后需要换人重批、等待新审批人的额外时长；
//  3. 审计一致性：状态迁移与审计同事务 vs 先改状态后补审计，崩溃后的缺口。
//
// 全部参数固定、伪随机源自带种子，结果可复现。
package approval

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gotask/internal/model"
	"gotask/internal/sod"
)

// CorpusConfig 是语料生成参数。
type CorpusConfig struct {
	Requests               int    // 请求总数
	SelfReviewPct          int    // 申请人兼任审批人的占比（百分数）
	ExecutorConflictPct    int    // 申请人兼任执行人的占比
	AuditorConflictPct     int    // 审计员与审批人同人的占比
	ConfigAdminConflictPct int    // 配置管理员与审批人同人的占比
	LargePct               int    // 金额达到大额线的占比
	AdminPct               int    // 冲突参与者是管理员的占比
	Seed                   uint64 // 随机种子
}

// DefaultCorpus 是标定语料：200 单，16% 自审，少量其他冲突。
func DefaultCorpus() CorpusConfig {
	return CorpusConfig{
		Requests:               200,
		SelfReviewPct:          16,
		ExecutorConflictPct:    10,
		AuditorConflictPct:     4,
		ConfigAdminConflictPct: 6,
		LargePct:               20,
		AdminPct:               25,
		Seed:                   20261208,
	}
}

// Case 是语料里的一笔审批请求，附带生成时的标记位。
type Case struct {
	Request     Request
	Self        bool   // 申请人 == 审批人，即自审
	ConfigAdmin string // 本单生效规则的发布人
}

// rng 是确定性 LCG。
type rng struct{ state uint64 }

func newRNG(seed uint64) *rng { return &rng{state: seed} }

func (r *rng) intn(n int) int {
	if n <= 0 {
		return 0
	}
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return int((r.state >> 33) % uint64(n))
}

// corpusConfigAdmin 是语料里规则发布人的默认 ID。
const corpusConfigAdmin = "cfg-owner"

// BuildCorpus 按固定种子生成语料。
//
// 审批人、执行人、审计员分别用独立编号，只有按百分比命中的请求才让它们
// 与申请人（或彼此）同人，从而自审占比严格等于配置值。
func BuildCorpus(c CorpusConfig) []Case {
	if c.Requests <= 0 {
		return nil
	}
	r := newRNG(c.Seed)
	// 每一类冲突都按配置的百分比取精确条数（先确定性打乱索引再取前 n 条），
	// 这样自审占比严格等于 16%，而不是随机波动的近似值。
	selfSet := pickIndices(r, c.Requests, c.SelfReviewPct)
	execSet := pickIndices(r, c.Requests, c.ExecutorConflictPct)
	auditSet := pickIndices(r, c.Requests, c.AuditorConflictPct)
	cfgSet := pickIndices(r, c.Requests, c.ConfigAdminConflictPct)
	largeSet := pickIndices(r, c.Requests, c.LargePct)
	adminSet := pickIndices(r, c.Requests, c.AdminPct)

	out := make([]Case, 0, c.Requests)
	for i := 0; i < c.Requests; i++ {
		id := fmt.Sprintf("req-%04d", i)
		applicant := fmt.Sprintf("u-%04d", i)
		approver := fmt.Sprintf("a-%04d", i)
		executor := fmt.Sprintf("e-%04d", i)
		auditor := fmt.Sprintf("r-%04d", i)

		self := selfSet[i]
		if self {
			approver = applicant
		}
		if execSet[i] {
			executor = applicant
		}
		if auditSet[i] {
			auditor = approver
		}
		amount := 1000 + r.intn(9000)
		if largeSet[i] {
			amount += 100000
		}
		cfgAdmin := corpusConfigAdmin
		if cfgSet[i] {
			// 让配置管理员与审批人同人，命中 config_admin->approver。
			cfgAdmin = approver
		}

		var admins []string
		if adminSet[i] {
			admins = append(admins, applicant, approver)
		}
		out = append(out, Case{
			Request: Request{
				ID:        id,
				Title:     "变更 " + id,
				Amount:    amount,
				Applicant: applicant,
				Approver:  approver,
				Executor:  executor,
				Auditor:   auditor,
				// 语料默认不带兼任依据，管理员兼任会因缺依据被拒。
				Basis:    "",
				AdminIDs: admins,
			},
			Self:        self,
			ConfigAdmin: cfgAdmin,
		})
	}
	return out
}

// pickIndices 返回长度为 n 的布尔序列，恰好有 n*pct/100 个 true，
// 位置由确定性 LCG 打乱，保证同一配置下的语料可复现。
func pickIndices(r *rng, n, pct int) []bool {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	target := n * pct / 100
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	for i := n - 1; i > 0; i-- {
		j := r.intn(i + 1)
		idx[i], idx[j] = idx[j], idx[i]
	}
	out := make([]bool, n)
	for i := 0; i < target; i++ {
		out[idx[i]] = true
	}
	return out
}

// dutyFor 把语料条目映射成职责分配，与 Service.dutyOf 的口径一致。
func dutyFor(c Case) sod.Duty {
	req := c.Request
	actors := map[sod.Role]sod.Actor{
		sod.Applicant:   {ID: req.Applicant, IsAdmin: req.isAdmin(req.Applicant)},
		sod.Approver:    {ID: req.Approver, IsAdmin: req.isAdmin(req.Approver)},
		sod.ConfigAdmin: {ID: c.ConfigAdmin},
	}
	if req.Executor != "" {
		actors[sod.Executor] = sod.Actor{ID: req.Executor, IsAdmin: req.isAdmin(req.Executor)}
	}
	if req.Auditor != "" {
		actors[sod.Auditor] = sod.Actor{ID: req.Auditor, IsAdmin: req.isAdmin(req.Auditor)}
	}
	return sod.Duty{RequestID: req.ID, Amount: req.Amount, Actors: actors, Basis: req.Basis}
}

// SelfReviewReport 是一组自审占比对照。
type SelfReviewReport struct {
	Config              string  `json:"config"`
	Requests            int     `json:"requests"`
	SelfCandidates      int     `json:"self_candidates"`
	SelfApprovedNoCheck int     `json:"self_approved_no_check"`
	SelfApprovedCheck   int     `json:"self_approved_check"`
	SelfRatioNoCheck    float64 `json:"self_ratio_no_check"`
	SelfRatioCheck      float64 `json:"self_ratio_check"`
	Blocked             int     `json:"blocked"`
	Exempted            int     `json:"exempted"`
}

// SelfReview 对比“无校验”与“按 cfg 校验”两种实现下自审通过占比。
//
// 无校验版：只要申请人提交就允许通过，自审占比等于语料里的自审候选占比。
// 有校验版：提交时按规则评估，冲突且未豁免的请求被拒；管理员在额度内
// 且填写依据的兼任作为 Exempted 放行（默认语料不带依据，故为 0）。
func SelfReview(cfg sod.Config, cases []Case) SelfReviewReport {
	rep := SelfReviewReport{Config: cfg.Version, Requests: len(cases)}
	for _, c := range cases {
		if c.Self {
			rep.SelfCandidates++
			rep.SelfApprovedNoCheck++
		}
		dec := sod.Evaluate(cfg, dutyFor(c))
		if dec.Allowed {
			if c.Self {
				rep.SelfApprovedCheck++
			}
			if dec.Exempted {
				rep.Exempted++
			}
		} else {
			rep.Blocked++
		}
	}
	if rep.Requests > 0 {
		rep.SelfRatioNoCheck = float64(rep.SelfApprovedNoCheck) / float64(rep.Requests) * 100
		rep.SelfRatioCheck = float64(rep.SelfApprovedCheck) / float64(rep.Requests) * 100
	}
	return rep
}

// --- 审批时长 ---

// LatencyConfig 是审批时长的标定参数。
type LatencyConfig struct {
	BaseMin       int // 正常审批（提交到决定）的时长
	ReassignMin   int // 自审被拦后换审批人、重新等待的额外时长
	ExecutorMin   int // 执行人需从申请人换人时的额外时长
	LargeExtraMin int // 大额变更追加的复核时长（两种实现都收）
}

// DefaultLatency 是标定参数：正常 30 分钟、换人 30 分钟、换执行人 20 分钟。
func DefaultLatency() LatencyConfig {
	return LatencyConfig{BaseMin: 30, ReassignMin: 30, ExecutorMin: 20, LargeExtraMin: 10}
}

// LatencyReport 是分离前后审批时长对照。
type LatencyReport struct {
	Config          string  `json:"config"`
	Requests        int     `json:"requests"`
	NoCheckTotalMin int     `json:"no_check_total_min"`
	CheckTotalMin   int     `json:"check_total_min"`
	NoCheckMeanMin  float64 `json:"no_check_mean_min"`
	CheckMeanMin    float64 `json:"check_mean_min"`
	DeltaTotalMin   int     `json:"delta_total_min"`
	DeltaPercent    float64 `json:"delta_percent"`
	AddedWaiters    int     `json:"added_waiters"` // 被拦下、需要换人重批的单数
	SelfWaiters     int     `json:"self_waiters"`
	WorstCaseMin    int     `json:"worst_case_min"`
	P95NoCheckMin   int     `json:"p95_no_check_min"`
	P95CheckMin     int     `json:"p95_check_min"`
}

// Latency 计算分离前后的端到端审批时长。被拦下的冲突单需要重新指派审批人
// 或执行人（+ReassignMin/+ExecutorMin）；正常单两种实现时长相同。
func Latency(lc LatencyConfig, cfg sod.Config, cases []Case) LatencyReport {
	rep := LatencyReport{Config: cfg.Version, Requests: len(cases)}
	var noCheck, check []int
	for _, c := range cases {
		base := lc.BaseMin
		if cfg.LargeAmountThreshold > 0 && c.Request.Amount >= cfg.LargeAmountThreshold {
			base += lc.LargeExtraMin
		}
		noCheck = append(noCheck, base)
		add := 0
		dec := sod.Evaluate(cfg, dutyFor(c))
		if !dec.Allowed {
			rep.AddedWaiters++
			hasSelf := false
			for _, cf := range dec.Conflicts {
				if cf.Exempted {
					continue
				}
				switch cf.Pair.Key() {
				case pairKey(sod.Applicant, sod.Approver), pairKey(sod.Approver, sod.Applicant):
					add += lc.ReassignMin
					hasSelf = true
				case pairKey(sod.Applicant, sod.Executor), pairKey(sod.Executor, sod.Applicant):
					add += lc.ExecutorMin
				}
			}
			if hasSelf {
				rep.SelfWaiters++
			}
		}
		total := base + add
		check = append(check, total)
		if total > rep.WorstCaseMin {
			rep.WorstCaseMin = total
		}
	}
	for i := range cases {
		rep.NoCheckTotalMin += noCheck[i]
		rep.CheckTotalMin += check[i]
	}
	if len(cases) > 0 {
		rep.NoCheckMeanMin = float64(rep.NoCheckTotalMin) / float64(len(cases))
		rep.CheckMeanMin = float64(rep.CheckTotalMin) / float64(len(cases))
	}
	if rep.NoCheckTotalMin > 0 {
		rep.DeltaTotalMin = rep.CheckTotalMin - rep.NoCheckTotalMin
		rep.DeltaPercent = float64(rep.DeltaTotalMin) / float64(rep.NoCheckTotalMin) * 100
	}
	rep.P95NoCheckMin = percentile(noCheck, 95)
	rep.P95CheckMin = percentile(check, 95)
	return rep
}

func pairKey(a, b sod.Role) string { return string(a) + "->" + string(b) }

func percentile(xs []int, p int) int {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]int(nil), xs...)
	sort.Ints(cp)
	idx := (len(cp) - 1) * p / 100
	return cp[idx]
}

// --- 必须分离的角色对 ---

// PairReport 是按角色对统计的冲突数量，用来回答“必须分离的角色对”是哪几对。
type PairReport struct {
	Pair      string `json:"pair"`
	Hard      bool   `json:"hard"`
	Note      string `json:"note"`
	Conflicts int    `json:"conflicts"`
}

// PairConflicts 统计语料里每一对角色发生同人兼任的次数（按规则顺序输出）。
// 数量为 0 的对同样列出，便于说明“必需”但仍需保留在配置里。
func PairConflicts(cfg sod.Config, cases []Case) []PairReport {
	counts := map[string]int{}
	for _, c := range cases {
		duty := dutyFor(c)
		for _, p := range cfg.Pairs {
			a, okA := duty.Actors[p.A]
			b, okB := duty.Actors[p.B]
			if okA && okB && !a.Empty() && !b.Empty() && a.ID == b.ID {
				counts[p.Key()]++
			}
		}
	}
	out := make([]PairReport, 0, len(cfg.Pairs))
	for _, p := range cfg.Pairs {
		out = append(out, PairReport{Pair: p.Key(), Hard: p.Hard, Note: p.Note, Conflicts: counts[p.Key()]})
	}
	return out
}

// --- 审计一致性 ---

// AuditConsistencyReport 是同事务与分离事务两种写法在崩溃后的审计缺口。
type AuditConsistencyReport struct {
	CrashPct          int     `json:"crash_pct"`
	Decisions         int     `json:"decisions"`
	UnifiedMissing    int     `json:"unified_missing"`
	SplitMissing      int     `json:"split_missing"`
	UnifiedGapRatio   float64 `json:"unified_gap_ratio"`
	SplitGapRatio     float64 `json:"split_gap_ratio"`
	UnifiedWALEntries int     `json:"unified_wal_entries"`
	SplitWALEntries   int     `json:"split_wal_entries"`
}

// AuditConsistency 对比两种写入顺序：
//
//   - unified：状态迁移与审计在同一条 WAL 事务里（Service.Decide 一次写完）；
//   - split：先提交状态与决定，再单独提交审计，两次提交之间按 crashPct 注入崩溃。
//
// 崩溃后重开存储，统计“已有通过决定但缺审计”的条数——unified 恒为 0，
// split 的缺口比例约等于注入的崩溃概率。
func AuditConsistency(cfg sod.Config, crashPct int, cases []Case, seed uint64) (AuditConsistencyReport, error) {
	if crashPct < 0 || crashPct > 100 {
		return AuditConsistencyReport{}, ErrSimPermission
	}
	dir, err := os.MkdirTemp("", "approval-audit-*")
	if err != nil {
		return AuditConsistencyReport{}, err
	}
	defer os.RemoveAll(dir)

	rep := AuditConsistencyReport{CrashPct: crashPct}

	// ---- unified：状态与审计同一条 WAL ----
	stU, err := Open(filepath.Join(dir, "unified.wal"))
	if err != nil {
		return rep, err
	}
	svcU := NewService(stU)
	// 初始规则直接写入存储，避免与内置默认版本号相同而被拒；后续热更新走
	// Service.ApplyConfig（见测试与文档）。
	if err := stU.Update(func(tx *Tx) error {
		tx.SetConfig(cfg, corpusConfigAdmin, true)
		tx.AppendAudit(AuditEntry{Operator: corpusConfigAdmin, Role: sod.ConfigAdmin, Action: ActionConfig, RuleVersion: cfg.Version, Result: "allowed", Detail: "初始规则"})
		return nil
	}); err != nil {
		_ = stU.Close()
		return rep, err
	}
	for _, c := range cases {
		if err := svcU.Submit(c.Request, 0); err != nil {
			continue
		}
		if err := svcU.Decide(c.Request.ID, c.Request.Approver, true, "", 10); err != nil {
			continue
		}
	}
	for _, c := range cases {
		r, ok := stU.Request(c.Request.ID)
		if !ok || r.Status != StatusApproved {
			continue
		}
		rep.Decisions++
		if len(stU.AuditByRequest(c.Request.ID)) == 0 {
			rep.UnifiedMissing++
		}
	}
	rep.UnifiedWALEntries = stU.LogEntries()
	if err := stU.Close(); err != nil {
		return rep, err
	}

	// ---- split：状态一次事务、审计另一次事务 ----
	stS, err := Open(filepath.Join(dir, "split.wal"))
	if err != nil {
		return rep, err
	}
	if err := stS.Update(func(tx *Tx) error {
		tx.SetConfig(cfg, corpusConfigAdmin, true)
		tx.AppendAudit(AuditEntry{Operator: corpusConfigAdmin, Role: sod.ConfigAdmin, Action: ActionConfig, RuleVersion: cfg.Version, Result: "allowed"})
		return nil
	}); err != nil {
		_ = stS.Close()
		return rep, err
	}
	r := newRNG(seed)
	for _, c := range cases {
		if !sod.Evaluate(cfg, dutyFor(c)).Allowed {
			continue
		}
		// 事务一：建请求。
		_ = stS.Update(func(tx *Tx) error {
			tx.UpsertRequest(Record{Request: c.Request, Status: StatusPending, SubmittedAt: 0, RuleVersion: cfg.Version})
			return nil
		})
		// 事务二：改状态 + 决定（审计故意拆到下一事务）。
		_ = stS.Update(func(tx *Tx) error {
			tx.UpsertRequest(Record{Request: c.Request, Status: StatusApproved, SubmittedAt: 0, DecidedAt: 10, FinalizedAt: 10, DecisionCount: 1, LastDecisionBy: c.Request.Approver, RuleVersion: cfg.Version})
			tx.AppendDecision(DecisionRecord{RequestID: c.Request.ID, Seq: 1, Operator: c.Request.Approver, Action: ActionApprove, From: StatusPending, To: StatusApproved, At: 10, RuleVersion: cfg.Version})
			return nil
		})
		// 事务三：补审计；在此提交前按概率崩溃。
		_ = stS.update(func(tx *Tx) error {
			tx.AppendAudit(AuditEntry{RequestID: c.Request.ID, Operator: c.Request.Approver, Role: sod.Approver, Action: ActionApprove, Amount: c.Request.Amount, At: 10, RuleVersion: cfg.Version, Result: "allowed"})
			return nil
		}, func() bool { return r.intn(100) < crashPct })
	}
	rep.SplitWALEntries = stS.LogEntries()
	if err := stS.Close(); err != nil {
		return rep, err
	}
	// 重开：只信任磁盘上的 WAL。
	stS2, err := Open(filepath.Join(dir, "split.wal"))
	if err != nil {
		return rep, err
	}
	defer stS2.Close()
	for _, c := range cases {
		r, ok := stS2.Request(c.Request.ID)
		if !ok || r.Status != StatusApproved {
			continue
		}
		if len(stS2.AuditByRequest(c.Request.ID)) == 0 {
			rep.SplitMissing++
		}
	}
	if rep.Decisions > 0 {
		rep.UnifiedGapRatio = float64(rep.UnifiedMissing) / float64(rep.Decisions) * 100
		rep.SplitGapRatio = float64(rep.SplitMissing) / float64(rep.Decisions) * 100
	}
	return rep, nil
}

// ErrSimPermission 防止仿真误用于生产路径。
var ErrSimPermission = fmt.Errorf("%w: 仿真接口仅供标定使用", model.ErrBadOption)

// WithBasisForAdmins 返回语料副本：只给“冲突参与者是管理员”的条目补上
// 兼任依据。它用于展示小团队版的正路——管理员兼任被放行，但每一笔都
// 进入审计；非管理员仍被拒绝。
func WithBasisForAdmins(cases []Case) []Case {
	out := make([]Case, len(cases))
	copy(out, cases)
	for i := range out {
		if !out[i].Request.isAdmin(out[i].Request.Applicant) {
			continue
		}
		if out[i].Self || out[i].Request.Executor == out[i].Request.Applicant {
			out[i].Request.Basis = "小团队仅两名审批人，管理员代批并已报备"
		}
	}
	return out
}
