// Package approval 实现带职责分离校验的持久化审批流。
//
// 每个审批请求把申请、审批、执行、审计四类职责落到具体的人；提交与审批
// 时都按 internal/sod 的规则校验“必须分离的角色对”，命中冲突即拒绝，并把
// 这次拒绝本身写进审计。规则可经配置中心热发布（ApplyConfig），每次发布
// 都记录版本作者与新旧版本。
//
// 所有状态迁移（提交、通过、拒绝、撤回、改判、规则发布）都在同一条 WAL
// 事务里完成：审批记录、决定记录与审计记录同生共死，崩溃只可能整条丢失
// 或整条生效，不会出现“状态改了、审计没写”。
package approval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"

	"gotask/internal/model"
	"gotask/internal/sod"
)

// 状态取值。
const (
	StatusPending   = "pending"
	StatusApproved  = "approved"
	StatusRejected  = "rejected"
	StatusWithdrawn = "withdrawn"
	StatusExecuted  = "executed"
)

// 审计动作。
const (
	ActionSubmit   = "submit"
	ActionApprove  = "approve"
	ActionReject   = "reject"
	ActionWithdraw = "withdraw"
	ActionOverturn = "overturn"
	ActionDeny     = "deny"     // 被职责分离规则拦下
	ActionConfig   = "config"   // 规则发布
	ActionExempted = "exempted" // 管理员兼任放行
	ActionExecute  = "execute"  // 执行人落地
)

// 领域错误。
var (
	ErrNotFound       = errors.New("审批请求不存在")
	ErrNotPending     = errors.New("审批请求不是待决状态")
	ErrWrongOperator  = errors.New("操作者无权处理该审批请求")
	ErrReasonRequired = errors.New("必须填写原因")
	ErrBadTransition  = errors.New("状态迁移非法")
	ErrConfigDenied   = errors.New("规则发布人必须是管理员")
)

// Request 是一笔待审批变更。
type Request struct {
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`
	Amount    int    `json:"amount"`
	Applicant string `json:"applicant"`
	Approver  string `json:"approver"`
	Executor  string `json:"executor,omitempty"`
	Auditor   string `json:"auditor,omitempty"`
	// Basis 是申请人填写的兼任依据；只有管理员兼任放行时才需要。
	Basis string `json:"basis,omitempty"`
	// AdminIDs 标记哪些参与者是管理员，兼任豁免只对管理员生效。
	AdminIDs []string `json:"admin_ids,omitempty"`
}

// isAdmin 报告某人是否在管理员名单内。
func (r Request) isAdmin(id string) bool {
	for _, a := range r.AdminIDs {
		if a == id {
			return true
		}
	}
	return false
}

// Record 是审批请求的落盘记录。
type Record struct {
	Request
	Status         string `json:"status"`
	SubmittedAt    int    `json:"submitted_at"`
	DecidedAt      int    `json:"decided_at,omitempty"` // 首次决定时刻
	FinalizedAt    int    `json:"finalized_at,omitempty"`
	DecisionCount  int    `json:"decision_count"`
	LastDecisionBy string `json:"last_decision_by,omitempty"`
	RuleVersion    string `json:"rule_version"`
	RuleVersionBy  string `json:"rule_version_by,omitempty"`
	ExecutedBy     string `json:"executed_by,omitempty"`
	ExecutedAt     int    `json:"executed_at,omitempty"`
}

// DecisionRecord 是一次通过/拒绝/撤回/改判的留痕。
type DecisionRecord struct {
	RequestID   string `json:"request_id"`
	Seq         int    `json:"seq"`
	Operator    string `json:"operator"`
	Action      string `json:"action"`
	From        string `json:"from"`
	To          string `json:"to"`
	Reason      string `json:"reason,omitempty"`
	At          int    `json:"at"`
	RuleVersion string `json:"rule_version"`
}

// AuditEntry 是审批审计记录。与状态迁移同事务落库，事后按 RequestID
// 即可回答“是谁批的、依据是什么、当时用的哪版规则”。
type AuditEntry struct {
	Seq         int      `json:"seq"`
	RequestID   string   `json:"request_id,omitempty"`
	Operator    string   `json:"operator"`
	Role        sod.Role `json:"role,omitempty"`
	Action      string   `json:"action"`
	Amount      int      `json:"amount,omitempty"`
	At          int      `json:"at"`
	RuleVersion string   `json:"rule_version,omitempty"`
	Basis       string   `json:"basis,omitempty"`
	Pair        string   `json:"pair,omitempty"`
	Result      string   `json:"result"`
	Detail      string   `json:"detail,omitempty"`
	Exempted    bool     `json:"exempted,omitempty"`
}

// ---- 持久化存储（WAL，一条日志对应一个已提交事务）----

const (
	opConfig   = "config"
	opRequest  = "request"
	opDecision = "decision"
	opAudit    = "audit"
)

type logOp struct {
	Kind   string          `json:"kind"`
	Config *configOp       `json:"config,omitempty"`
	Req    *Record         `json:"request,omitempty"`
	Dec    *DecisionRecord `json:"decision,omitempty"`
	Audit  *AuditEntry     `json:"audit,omitempty"`
}

type configOp struct {
	Config sod.Config `json:"config"`
	Author string     `json:"author"`
	Admin  bool       `json:"admin"`
}

type logEntry struct {
	Tx  int     `json:"tx"`
	Ops []logOp `json:"ops"`
}

// ErrCrashed 表示提交前崩溃（测试注入），事务整体未落盘。
var ErrCrashed = errors.New("提交前崩溃，事务整体丢失")

// Store 是审批数据的 WAL 存储。零值不可用，必须经 Open 构造。
type Store struct {
	mu sync.Mutex

	path    string
	f       *os.File
	w       *bufio.Writer
	txSeq   int
	entries int

	cfg       sod.Config
	cfgAuthor string
	requests  map[string]*Record
	decisions map[string][]DecisionRecord
	audits    []*AuditEntry
}

// Open 打开（或新建）存储并完整重放日志。
func Open(path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开审批存储失败: %w", err)
	}
	s := &Store{
		path:      path,
		f:         f,
		w:         bufio.NewWriter(f),
		cfg:       sod.DefaultConfig(),
		requests:  map[string]*Record{},
		decisions: map[string][]DecisionRecord{},
	}
	if err := s.replay(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return s, nil
}

// Path 返回存储路径。
func (s *Store) Path() string { return s.path }

// Close 落盘并关闭。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.w.Flush(); err != nil {
		return err
	}
	return s.f.Close()
}

// Tx 是事务句柄：变更先暂存，提交时一次性写 WAL。
type Tx struct{ ops []logOp }

// SetConfig 在事务内发布新规则。
func (tx *Tx) SetConfig(c sod.Config, author string, admin bool) {
	c = c.Clone()
	tx.ops = append(tx.ops, logOp{Kind: opConfig, Config: &configOp{Config: c, Author: author, Admin: admin}})
}

// UpsertRequest 写入/覆盖审批记录。
func (tx *Tx) UpsertRequest(r Record) {
	cp := r
	cp.AdminIDs = append([]string(nil), r.AdminIDs...)
	tx.ops = append(tx.ops, logOp{Kind: opRequest, Req: &cp})
}

// AppendDecision 追加一条决定记录。
func (tx *Tx) AppendDecision(d DecisionRecord) {
	cp := d
	tx.ops = append(tx.ops, logOp{Kind: opDecision, Dec: &cp})
}

// AppendAudit 追加审计记录；Seq 在提交前由 Store 统一分配。
func (tx *Tx) AppendAudit(a AuditEntry) {
	cp := a
	tx.ops = append(tx.ops, logOp{Kind: opAudit, Audit: &cp})
}

// Update 在一个事务内执行 fn；fn 返回错误或 beforeCommit 返回 true 时
// 不写 WAL，内存状态也不变。
func (s *Store) Update(fn func(tx *Tx) error) error {
	return s.update(fn, nil)
}

func (s *Store) update(fn func(tx *Tx) error, beforeCommit func() bool) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx := &Tx{}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrCrashed, r)
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if len(tx.ops) == 0 {
		return nil
	}
	if beforeCommit != nil && beforeCommit() {
		return ErrCrashed
	}
	// 审计序号在提交点统一分配，保证同一事务内按顺序单调、重启重放后连续。
	base, off := len(s.audits)+1, 0
	for i := range tx.ops {
		if tx.ops[i].Kind == opAudit {
			tx.ops[i].Audit.Seq = base + off
			off++
		}
	}

	s.txSeq++
	entry := logEntry{Tx: s.txSeq, Ops: tx.ops}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := s.w.Write(line); err != nil {
		return err
	}
	if err := s.w.Flush(); err != nil {
		return err
	}
	if err := s.f.Sync(); err != nil {
		return err
	}
	for _, op := range tx.ops {
		s.apply(op)
	}
	s.entries++
	return nil
}

// replay 从头重放 WAL。
func (s *Store) replay() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		lineNo++
		var entry logEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("审批 WAL 损坏于第 %d 条: %w", lineNo, err)
		}
		for _, op := range entry.Ops {
			s.apply(op)
		}
		s.txSeq = entry.Tx
		s.entries++
	}
	return sc.Err()
}

func (s *Store) apply(op logOp) {
	switch op.Kind {
	case opConfig:
		cfg := op.Config.Config.Clone()
		s.cfg, s.cfgAuthor = cfg, op.Config.Author
	case opRequest:
		r := *op.Req
		r.AdminIDs = append([]string(nil), op.Req.AdminIDs...)
		s.requests[r.ID] = &r
	case opDecision:
		d := *op.Dec
		s.decisions[d.RequestID] = append(s.decisions[d.RequestID], d)
	case opAudit:
		a := *op.Audit
		s.audits = append(s.audits, &a)
	}
}

// ---- 查询接口 ----

// Config 返回当前生效规则与其发布人。
func (s *Store) Config() (sod.Config, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Clone(), s.cfgAuthor
}

// Request 读审批记录。
func (s *Store) Request(id string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok {
		return Record{}, false
	}
	cp := *r
	cp.AdminIDs = append([]string(nil), r.AdminIDs...)
	return cp, true
}

// Requests 返回全部审批记录，按提交时刻、ID 排序。
func (s *Store) Requests() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, 0, len(s.requests))
	for _, r := range s.requests {
		cp := *r
		cp.AdminIDs = append([]string(nil), r.AdminIDs...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SubmittedAt != out[j].SubmittedAt {
			return out[i].SubmittedAt < out[j].SubmittedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Decisions 返回某请求的全部决定记录。
func (s *Store) Decisions(id string) []DecisionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]DecisionRecord(nil), s.decisions[id]...)
}

// AuditTrail 返回全量审计记录（按序号）。
func (s *Store) AuditTrail() []AuditEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AuditEntry, 0, len(s.audits))
	for _, a := range s.audits {
		out = append(out, *a)
	}
	return out
}

// AuditByRequest 返回某请求的审计记录，用于事后回答“谁批的、依据是什么”。
func (s *Store) AuditByRequest(id string) []AuditEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AuditEntry
	for _, a := range s.audits {
		if a.RequestID == id {
			out = append(out, *a)
		}
	}
	return out
}

// LogEntries 返回已提交事务数。
func (s *Store) LogEntries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries
}

// ---- 审批服务 ----

// Service 在 Store 上执行提交、通过、拒绝、撤回与改判。
type Service struct{ store *Store }

// NewService 建审批服务。
func NewService(st *Store) *Service { return &Service{store: st} }

// Store 暴露底层存储。
func (svc *Service) Store() *Store { return svc.store }

// dutyOf 把审批请求映射成职责分配。includeConfigAdmin 只在审批决定时为真：
// 规则发布人此时占据 config_admin 角色，因而“改规则的人不能在自己发布的
// 规则下审批”会在 Decide 时被硬性拦截；提交阶段不预判这一对，避免
// 规则作者恰好是流程发起人时整单提不进来。
func dutyOf(r Request, cfgAuthor string, includeConfigAdmin bool) sod.Duty {
	actors := map[sod.Role]sod.Actor{
		sod.Applicant: {ID: r.Applicant, IsAdmin: r.isAdmin(r.Applicant)},
		sod.Approver:  {ID: r.Approver, IsAdmin: r.isAdmin(r.Approver)},
	}
	if includeConfigAdmin && cfgAuthor != "" {
		actors[sod.ConfigAdmin] = sod.Actor{ID: cfgAuthor}
	}
	if r.Executor != "" {
		actors[sod.Executor] = sod.Actor{ID: r.Executor, IsAdmin: r.isAdmin(r.Executor)}
	}
	if r.Auditor != "" {
		actors[sod.Auditor] = sod.Actor{ID: r.Auditor, IsAdmin: r.isAdmin(r.Auditor)}
	}
	return sod.Duty{RequestID: r.ID, Amount: r.Amount, Actors: actors, Basis: r.Basis}
}

func auditFor(r Request, operator string, role sod.Role, action, result, ruleVersion string, now int) AuditEntry {
	return AuditEntry{
		RequestID:   r.ID,
		Operator:    operator,
		Role:        role,
		Action:      action,
		Amount:      r.Amount,
		At:          now,
		RuleVersion: ruleVersion,
		Basis:       r.Basis,
		Result:      result,
	}
}

// Submit 提交审批请求。提交时先做一次职责分离校验：同一人兼任必分离角色
// 直接拒绝；被拒的尝试会写进审计。规则版本与发布人一并固化到记录上。
func (svc *Service) Submit(r Request, now int) error {
	if r.ID == "" || r.Applicant == "" || r.Approver == "" || r.Amount < 0 {
		return fmt.Errorf("%w: 审批请求字段不完整", model.ErrBadOption)
	}
	var outErr error
	err := svc.store.Update(func(tx *Tx) error {
		cfg, author := svc.store.cfg, svc.store.cfgAuthor
		if _, ok := svc.store.requests[r.ID]; ok {
			return fmt.Errorf("%w: 审批请求重复 %s", model.ErrBadOption, r.ID)
		}
		dec := sod.Evaluate(cfg, dutyOf(r, author, false))
		if !dec.Allowed {
			a := auditFor(r, r.Applicant, sod.Applicant, ActionDeny, "denied", cfg.Version, now)
			a.Detail = strings.Join(dec.Reasons, "；")
			tx.AppendAudit(a)
			outErr = dec.Err()
			return nil // 仅提交审计，不建请求
		}
		rec := Record{
			Request:       r,
			Status:        StatusPending,
			SubmittedAt:   now,
			RuleVersion:   cfg.Version,
			RuleVersionBy: author,
		}
		tx.UpsertRequest(rec)
		a := auditFor(r, r.Applicant, sod.Applicant, ActionSubmit, "allowed", cfg.Version, now)
		if dec.Exempted {
			a.Exempted = true
			a.Action = ActionExempted
			a.Pair = dec.ExemptionPair()
			a.Detail = "管理员在额度内兼任，审批请求放行"
		}
		tx.AppendAudit(a)
		return nil
	})
	if err != nil {
		return err
	}
	return outErr
}

// Decide 审批通过或拒绝。只能由记录上的审批人操作；决定前再校验一次
// 职责分离（防止规则热更新后旧请求绕过），规则、决定与审计同事务落库。
func (svc *Service) Decide(id, operator string, approve bool, reason string, now int) error {
	var outErr error
	err := svc.store.Update(func(tx *Tx) error {
		r, ok := svc.store.requests[id]
		if !ok {
			return ErrNotFound
		}
		cfg, author := svc.store.cfg, svc.store.cfgAuthor
		role := sod.Approver
		action := ActionReject
		to := StatusRejected
		if approve {
			action, to = ActionApprove, StatusApproved
		}
		if r.Status != StatusPending {
			a := auditFor(r.Request, operator, role, ActionDeny, "denied", cfg.Version, now)
			a.Detail = "请求已不是待决状态：" + r.Status
			tx.AppendAudit(a)
			outErr = fmt.Errorf("%w: 当前状态 %s", ErrNotPending, r.Status)
			return nil
		}
		if operator != r.Approver {
			a := auditFor(r.Request, operator, role, ActionDeny, "denied", cfg.Version, now)
			a.Detail = "操作者不是本单审批人（应为 " + r.Approver + "）"
			tx.AppendAudit(a)
			outErr = ErrWrongOperator
			return nil
		}
		if !approve && strings.TrimSpace(reason) == "" {
			outErr = ErrReasonRequired
			return nil
		}
		dec := sod.Evaluate(cfg, dutyOf(r.Request, author, true))
		if !dec.Allowed {
			a := auditFor(r.Request, operator, role, ActionDeny, "denied", cfg.Version, now)
			a.Detail = strings.Join(dec.Reasons, "；")
			tx.AppendAudit(a)
			outErr = dec.Err()
			return nil
		}
		from := r.Status
		upd := *r
		upd.Status = to
		upd.RuleVersion = cfg.Version
		if upd.DecidedAt == 0 {
			upd.DecidedAt = now
		}
		upd.FinalizedAt = now
		upd.DecisionCount++
		upd.LastDecisionBy = operator
		tx.UpsertRequest(upd)
		tx.AppendDecision(DecisionRecord{
			RequestID: id, Seq: upd.DecisionCount, Operator: operator, Action: action,
			From: from, To: to, Reason: strings.TrimSpace(reason), At: now, RuleVersion: cfg.Version,
		})
		a := auditFor(upd.Request, operator, role, action, "allowed", cfg.Version, now)
		if dec.Exempted {
			a.Exempted = true
			a.Pair = dec.ExemptionPair()
		}
		// 默认不落 Detail，避免把审批意见（可能含敏感信息）混进审计；
		// 只有被拒/改判/撤回等原因必填的场景才写入。
		// 需要时可在策略层扩展。
		tx.AppendAudit(a)
		return nil
	})
	if err != nil {
		return err
	}
	return outErr
}

// Withdraw 申请人撤回待决请求。撤回后审批人再操作会被拒绝且留痕。
func (svc *Service) Withdraw(id, operator, reason string, now int) error {
	if strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	var outErr error
	err := svc.store.Update(func(tx *Tx) error {
		r, ok := svc.store.requests[id]
		if !ok {
			return ErrNotFound
		}
		cfg, _ := svc.store.cfg, svc.store.cfgAuthor
		if r.Status != StatusPending {
			outErr = fmt.Errorf("%w: 当前状态 %s", ErrNotPending, r.Status)
			return nil
		}
		if operator != r.Applicant {
			a := auditFor(r.Request, operator, sod.Applicant, ActionDeny, "denied", cfg.Version, now)
			a.Detail = "撤回人不是本单申请人"
			tx.AppendAudit(a)
			outErr = ErrWrongOperator
			return nil
		}
		upd := *r
		upd.Status = StatusWithdrawn
		upd.FinalizedAt = now
		upd.DecisionCount++
		tx.UpsertRequest(upd)
		tx.AppendDecision(DecisionRecord{
			RequestID: id, Seq: upd.DecisionCount, Operator: operator, Action: ActionWithdraw,
			From: StatusPending, To: StatusWithdrawn, Reason: strings.TrimSpace(reason), At: now, RuleVersion: cfg.Version,
		})
		a := auditFor(upd.Request, operator, sod.Applicant, ActionWithdraw, "allowed", cfg.Version, now)
		a.Detail = strings.TrimSpace(reason)
		tx.AppendAudit(a)
		return nil
	})
	if err != nil {
		return err
	}
	return outErr
}

// Overturn 改判：已通过/已拒绝的请求可由审批人改判到相反终态，必须填原因。
// 原决定保留在决定序列里，新决定与审计同事务追加，撤回/改判都可追溯。
func (svc *Service) Overturn(id, operator string, approve bool, reason string, now int) error {
	if strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	var outErr error
	err := svc.store.Update(func(tx *Tx) error {
		r, ok := svc.store.requests[id]
		if !ok {
			return ErrNotFound
		}
		cfg, _ := svc.store.cfg, svc.store.cfgAuthor
		if r.Status != StatusApproved && r.Status != StatusRejected {
			outErr = fmt.Errorf("%w: 当前状态 %s 不可改判", ErrBadTransition, r.Status)
			return nil
		}
		if operator != r.Approver {
			a := auditFor(r.Request, operator, sod.Approver, ActionDeny, "denied", cfg.Version, now)
			a.Detail = "改判人不是本单审批人"
			tx.AppendAudit(a)
			outErr = ErrWrongOperator
			return nil
		}
		from := r.Status
		to := StatusRejected
		if approve {
			to = StatusApproved
		}
		if from == to {
			outErr = fmt.Errorf("%w: 改判目标与当前状态相同", ErrBadTransition)
			return nil
		}
		upd := *r
		upd.Status = to
		upd.FinalizedAt = now
		upd.DecisionCount++
		tx.UpsertRequest(upd)
		tx.AppendDecision(DecisionRecord{
			RequestID: id, Seq: upd.DecisionCount, Operator: operator, Action: ActionOverturn,
			From: from, To: to, Reason: strings.TrimSpace(reason), At: now, RuleVersion: cfg.Version,
		})
		a := auditFor(upd.Request, operator, sod.Approver, ActionOverturn, "allowed", cfg.Version, now)
		a.Detail = strings.TrimSpace(reason)
		tx.AppendAudit(a)
		return nil
	})
	if err != nil {
		return err
	}
	return outErr
}

// ApplyConfig 从配置中心热发布审批规则，无需重启。发布人必须是管理员，
// 新旧版本与操作者写进审计；新规则立即对后续提交与审批生效。
func (svc *Service) ApplyConfig(cfg sod.Config, operator string, admin bool, now int) error {
	if strings.TrimSpace(operator) == "" {
		return fmt.Errorf("%w: 规则发布人不能为空", model.ErrBadOption)
	}
	if !admin {
		return ErrConfigDenied
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	var outErr error
	err := svc.store.Update(func(tx *Tx) error {
		old, oldAuthor := svc.store.cfg, svc.store.cfgAuthor
		if cfg.Version == "" {
			outErr = fmt.Errorf("%w: 规则版本不能为空", model.ErrBadOption)
			return nil
		}
		if cfg.Version == old.Version {
			outErr = fmt.Errorf("%w: 规则版本未变化 %s", model.ErrBadOption, cfg.Version)
			return nil
		}
		tx.SetConfig(cfg, operator, admin)
		tx.AppendAudit(AuditEntry{
			Operator:    operator,
			Role:        sod.ConfigAdmin,
			Action:      ActionConfig,
			At:          now,
			RuleVersion: cfg.Version,
			Result:      "allowed",
			Detail:      fmt.Sprintf("规则发布 %s -> %s（原名：%s），角色对 %d", old.Version, cfg.Version, oldAuthor, len(cfg.Pairs)),
		})
		return nil
	})
	if err != nil {
		return err
	}
	return outErr
}

// ReloadConfig 解析配置中心的 JSON 文本并发布。
func (svc *Service) ReloadConfig(data []byte, operator string, admin bool, now int) error {
	cfg, err := sod.ParseConfig(data)
	if err != nil {
		return err
	}
	return svc.ApplyConfig(cfg, operator, admin, now)
}

// Execute 由执行人落地已通过的变更。执行人与审批人、申请人必须分离，
// 并在此再做一次职责分离校验；通过则记 ActionExecute 审计，拒绝同样留痕。
func (svc *Service) Execute(id, operator string, now int) error {
	var outErr error
	err := svc.store.Update(func(tx *Tx) error {
		r, ok := svc.store.requests[id]
		if !ok {
			return ErrNotFound
		}
		cfg, author := svc.store.cfg, svc.store.cfgAuthor
		if r.Status != StatusApproved {
			a := auditFor(r.Request, operator, sod.Executor, ActionDeny, "denied", cfg.Version, now)
			a.Detail = "只有已通过的请求才能执行，当前状态：" + r.Status
			tx.AppendAudit(a)
			outErr = fmt.Errorf("%w: 当前状态 %s", ErrNotPending, r.Status)
			return nil
		}
		if r.Executor == "" {
			outErr = fmt.Errorf("%w: 未指定执行人", model.ErrBadOption)
			return nil
		}
		if operator != r.Executor {
			a := auditFor(r.Request, operator, sod.Executor, ActionDeny, "denied", cfg.Version, now)
			a.Detail = "操作者不是本单执行人（应为 " + r.Executor + "）"
			tx.AppendAudit(a)
			outErr = ErrWrongOperator
			return nil
		}
		dec := sod.Evaluate(cfg, dutyOf(r.Request, author, true))
		if !dec.Allowed {
			a := auditFor(r.Request, operator, sod.Executor, ActionDeny, "denied", cfg.Version, now)
			a.Detail = strings.Join(dec.Reasons, "；")
			tx.AppendAudit(a)
			outErr = dec.Err()
			return nil
		}
		upd := *r
		upd.Status = StatusExecuted
		upd.ExecutedBy = operator
		upd.ExecutedAt = now
		tx.UpsertRequest(upd)
		tx.AppendDecision(DecisionRecord{
			RequestID: id, Seq: upd.DecisionCount + 1, Operator: operator, Action: ActionExecute,
			From: StatusApproved, To: StatusExecuted, At: now, RuleVersion: cfg.Version,
		})
		a := auditFor(upd.Request, operator, sod.Executor, ActionExecute, "allowed", cfg.Version, now)
		if dec.Exempted {
			a.Exempted = true
			a.Pair = dec.ExemptionPair()
		}
		tx.AppendAudit(a)
		return nil
	})
	if err != nil {
		return err
	}
	return outErr
}
