// Package approval 管理审批链的轮次、历史留存、撤回与重提。
//
// 与 internal/gate 的区别：gate 只管单个闸门的终态迁移；本包把一次提交
// 视为一轮审批，轮次内记录提交、每个审批人的决定、最终结论、挂载的事务、
// 撤回动作与撤回通知。撤回不会回到“初始状态”：旧轮次冻结为 withdrawn，
// 记录原样保留且只读；下一次提交用 Resubmit 开新轮次号，旧轮次的事务
// 一律标记 withdrawn，禁止合并进新轮次。
//
// 状态流转：
//
//	pending --全部审批通过--> approved --撤回--> withdrawn --重提--> 新轮次 pending
//	pending --任一驳回-----> rejected
//	pending --撤回---------> withdrawn --重提--> 新轮次 pending
//
// 撤回的必留记录集合见 RetentionRules；两版（清空/保留）审计缺口核对见 gap.go。
package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// 轮次状态。
const (
	StateEmpty     = "empty"     // 尚未提交过
	StatePending   = "pending"   // 待审批
	StateApproved  = "approved"  // 全部审批人已通过
	StateRejected  = "rejected"  // 已驳回
	StateWithdrawn = "withdrawn" // 已撤回，等待重提
)

// 审计记录类型。撤回时必须保留的记录集合见 RetentionRules。
const (
	KindSubmit     = "submit"       // 提交本轮（含版本摘要）
	KindApprove    = "approve"      // 单个审批人通过
	KindReject     = "reject"       // 单个审批人驳回
	KindDecision   = "decision"     // 本轮最终结论（approved/rejected）
	KindWithdraw   = "withdraw"     // 撤回动作（含原因）
	KindNotify     = "notify"       // 撤回后通知已审批人
	KindResubmit   = "resubmit"     // 新轮次开启，关联被撤回的旧轮次
	KindTxAttach   = "txn_attach"   // 事务挂载到轮次
	KindTxWithdraw = "txn_withdraw" // 事务随旧轮次撤回
)

// 事务状态。
const (
	TxActive    = "active"
	TxWithdrawn = "withdrawn"
)

// 领域错误。
var (
	ErrEmptyChainID         = errors.New("审批链 ID 为空")
	ErrEmptyActor           = errors.New("操作者不能为空")
	ErrRoundNotFound        = errors.New("审批轮次不存在")
	ErrNotPending           = errors.New("轮次不是待审批状态")
	ErrRoundReadOnly        = errors.New("旧轮次只读，不可再修改")
	ErrAlreadySubmitted     = errors.New("已有进行中的轮次，请先撤回或等待结束")
	ErrUseResubmit          = errors.New("轮次已撤回，重提必须使用 Resubmit 生成新轮次号")
	ErrNoApprovers          = errors.New("审批人名单不能为空")
	ErrUnknownApprover      = errors.New("审批人不在本轮名单")
	ErrAlreadyDecided       = errors.New("该审批人已作出决定")
	ErrNotSubmitter         = errors.New("只有申请人可以撤回本轮")
	ErrTransactionNotFound  = errors.New("事务不存在")
	ErrTransactionWithdrawn = errors.New("旧轮次事务已撤回，不能再合并进新轮次")
	ErrDuplicateTransaction = errors.New("事务 ID 重复")
	ErrNotifierMissing      = errors.New("撤回必须通知已审批人，但未配置通知器")
)

// Record 是一条不可变的审计记录。Seq 在整条审批链内单调递增。
type Record struct {
	Seq       int    `json:"seq"`
	Round     int    `json:"round"`
	Kind      string `json:"kind"`
	Actor     string `json:"actor"`
	At        int    `json:"at"`
	Detail    string `json:"detail,omitempty"`
	Recipient string `json:"recipient,omitempty"`
	TxID      string `json:"tx_id,omitempty"`
	Parent    int    `json:"parent,omitempty"`
	Result    string `json:"result,omitempty"`
}

// Transaction 是挂载在某一轮上的业务事务。
type Transaction struct {
	ID          string `json:"id"`
	Round       int    `json:"round"`
	State       string `json:"state"`
	WithdrawnAt int    `json:"withdrawn_at,omitempty"`
}

// RoundView 是某个轮次的只读视图。调用方拿到的是副本，不能借它改状态。
type RoundView struct {
	No             int               `json:"no"`
	Parent         int               `json:"parent,omitempty"` // 重提轮次指向被撤回的旧轮次
	State          string            `json:"state"`
	SubmittedBy    string            `json:"submitted_by"`
	SubmittedAt    int               `json:"submitted_at"`
	PayloadHash    string            `json:"payload_hash"`
	Approvers      []string          `json:"approvers"`
	Decisions      map[string]string `json:"decisions"`
	Records        []Record          `json:"records"`
	Transactions   []Transaction     `json:"transactions"`
	WithdrawnAt    int               `json:"withdrawn_at,omitempty"`
	WithdrawReason string            `json:"withdraw_reason,omitempty"`
}

// Export 是审批链的可导出快照。审计可按 Rounds[].No 逐轮核对。
type Export struct {
	ChainID       string         `json:"chain_id"`
	CurrentRound  int            `json:"current_round"`
	State         string         `json:"state"`
	Rounds        []RoundView    `json:"rounds"`
	Records       []Record       `json:"records"` // 按轮次号、Seq 排序的扁平审计流
	Transactions  []Transaction  `json:"transactions"`
	Notifications []Notification `json:"notifications"`
}

// Notification 是撤回后发给已审批人的通知留痕。
type Notification struct {
	ChainID   string `json:"chain_id"`
	Round     int    `json:"round"`
	Recipient string `json:"recipient"`
	Message   string `json:"message"`
	At        int    `json:"at"`
}

// Notifier 实际发送撤回通知（邮件/IM/站内信等）。
type Notifier interface {
	Notify(Notification) error
}

// BatchNotifier 是一次性发送整批通知的可选能力。实现它的通知器可避免
// “前几个人已收到、后几个人没收到”的中间态：撤回时优先调用 NotifyAll，
// 要么全部送达，要么整体失败且撤回不生效。未实现时退化为逐条 Notify。
type BatchNotifier interface {
	NotifyAll([]Notification) error
}

// MemoryNotifier 把通知留在内存，便于测试与审计核对。
type MemoryNotifier struct {
	events []Notification
}

// Notify 记录一条通知。
func (m *MemoryNotifier) Notify(n Notification) error {
	m.events = append(m.events, n)
	return nil
}

// NotifyAll 原子地记录一批通知：任一条不合法则整批不落。
func (m *MemoryNotifier) NotifyAll(ns []Notification) error {
	for _, n := range ns {
		if n.Recipient == "" || n.Message == "" {
			return fmt.Errorf("%w: 通知内容不完整", ErrNotifierMissing)
		}
	}
	m.events = append(m.events, ns...)
	return nil
}

// Events 返回已发送通知的副本。
func (m *MemoryNotifier) Events() []Notification {
	return append([]Notification(nil), m.events...)
}

// Policy 控制撤回行为。默认保留全部历史；ClearHistoryOnWithdraw 仅用于
// 复现“状态机把记录清空”的缺陷版本，生产路径不得开启。
type Policy struct {
	ClearHistoryOnWithdraw bool
}

// Option 是 Chain 的可选项。
type Option func(*Chain)

// WithNotifier 指定通知器；传 nil 表示使用内置 MemoryNotifier。
func WithNotifier(n Notifier) Option {
	return func(c *Chain) {
		if n != nil {
			c.notifier = n
		}
	}
}

// WithPolicy 指定撤回策略。
func WithPolicy(p Policy) Option { return func(c *Chain) { c.policy = p } }

// WithClearHistoryOnWithdraw 开启缺陷版本：撤回时清空旧轮次审批记录。
func WithClearHistoryOnWithdraw(on bool) Option {
	return func(c *Chain) { c.policy.ClearHistoryOnWithdraw = on }
}

type round struct {
	no             int
	parent         int
	state          string
	submittedBy    string
	submittedAt    int
	payloadHash    string
	approvers      []string
	decisions      map[string]string
	records        []Record
	transactions   map[string]*Transaction
	txOrder        []string
	withdrawnAt    int
	withdrawReason string
}

// Chain 是一条审批链。同一链内的轮次号递增，历史轮次不可修改。
type Chain struct {
	id       string
	current  int
	rounds   map[int]*round
	order    []int
	seq      int
	policy   Policy
	notifier Notifier
	memory   *MemoryNotifier
	notifs   []Notification
}

// NewChain 建一条审批链。默认保留历史并使用内存通知器。
func NewChain(id string, opts ...Option) (*Chain, error) {
	if strings.TrimSpace(id) == "" {
		return nil, ErrEmptyChainID
	}
	mem := &MemoryNotifier{}
	c := &Chain{
		id:       id,
		rounds:   map[int]*round{},
		notifier: mem,
		memory:   mem,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.notifier == nil {
		return nil, ErrNotifierMissing
	}
	return c, nil
}

// ID 返回审批链 ID。
func (c *Chain) ID() string { return c.id }

// State 返回当前（最新）轮次状态；从未提交时为 empty。
func (c *Chain) State() string {
	if len(c.order) == 0 {
		return StateEmpty
	}
	return c.rounds[c.current].state
}

// CurrentRoundNo 返回当前轮次号；从未提交时为 0。
func (c *Chain) CurrentRoundNo() int { return c.current }

// Submit 首次提交，创建第 1 轮。已撤回的链必须改用 Resubmit。
func (c *Chain) Submit(actor, payload string, approvers []string, at int) (int, error) {
	if actor == "" {
		return 0, ErrEmptyActor
	}
	if len(c.order) > 0 {
		switch c.State() {
		case StateWithdrawn:
			return 0, ErrUseResubmit
		case StatePending, StateApproved:
			return 0, ErrAlreadySubmitted
		default:
			return 0, fmt.Errorf("%w: 当前状态 %s", ErrNotPending, c.State())
		}
	}
	return c.openRound(actor, payload, approvers, at, 0, KindSubmit)
}

// Resubmit 在撤回后重提，必定分配新的轮次号，并把旧轮次作为 parent 关联。
// 旧轮次保持 withdrawn 且只读，旧轮次的事务不会带入新轮次。
func (c *Chain) Resubmit(actor, payload string, approvers []string, at int) (int, error) {
	if actor == "" {
		return 0, ErrEmptyActor
	}
	if len(c.order) == 0 {
		return 0, fmt.Errorf("%w: 尚未提交过，不能重提", ErrNotPending)
	}
	if c.State() != StateWithdrawn {
		return 0, fmt.Errorf("%w: 只有已撤回的轮次才能重提，当前为 %s", ErrNotPending, c.State())
	}
	return c.openRound(actor, payload, approvers, at, c.current, KindResubmit)
}

func (c *Chain) openRound(actor, payload string, approvers []string, at, parent int, kind string) (int, error) {
	unique, err := normalizeApprovers(approvers)
	if err != nil {
		return 0, err
	}
	no := parent + 1
	if parent == 0 {
		no = 1
	}
	r := &round{
		no:           no,
		parent:       parent,
		state:        StatePending,
		submittedBy:  actor,
		submittedAt:  at,
		payloadHash:  payloadHash(payload),
		approvers:    unique,
		decisions:    map[string]string{},
		transactions: map[string]*Transaction{},
	}
	c.rounds[no] = r
	c.order = append(c.order, no)
	c.current = no
	c.append(r, Record{Kind: kind, Actor: actor, At: at, Detail: r.payloadHash, Parent: parent})
	return no, nil
}

func normalizeApprovers(approvers []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(approvers))
	for _, a := range approvers {
		a = strings.TrimSpace(a)
		if a == "" {
			return nil, fmt.Errorf("%w: 审批人为空", ErrNoApprovers)
		}
		if seen[a] {
			return nil, fmt.Errorf("%w: 审批人重复 %s", ErrNoApprovers, a)
		}
		seen[a] = true
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, ErrNoApprovers
	}
	return out, nil
}

// Approve 记录指定轮次中某个审批人的通过决定。只有当前轮次、待审批状态可写。
func (c *Chain) Approve(roundNo int, actor string, at int) error {
	return c.decide(roundNo, actor, at, KindApprove, StateApproved)
}

// Reject 记录指定轮次中某个审批人的驳回决定。
func (c *Chain) Reject(roundNo int, actor string, at int) error {
	return c.decide(roundNo, actor, at, KindReject, StateRejected)
}

func (c *Chain) decide(roundNo int, actor string, at int, kind, terminal string) error {
	r, err := c.writableRound(roundNo)
	if err != nil {
		return err
	}
	if actor == "" {
		return fmt.Errorf("%w: 审批人为空", ErrUnknownApprover)
	}
	if !contains(r.approvers, actor) {
		return fmt.Errorf("%w: %s", ErrUnknownApprover, actor)
	}
	if _, ok := r.decisions[actor]; ok {
		return fmt.Errorf("%w: %s", ErrAlreadyDecided, actor)
	}
	r.decisions[actor] = kind
	c.append(r, Record{Kind: kind, Actor: actor, At: at})

	if kind == KindReject {
		r.state = StateRejected
		c.append(r, Record{Kind: KindDecision, Actor: "system", At: at, Detail: StateRejected})
		return nil
	}
	if allDecided(r) {
		r.state = StateApproved
		c.append(r, Record{Kind: KindDecision, Actor: "system", At: at, Detail: StateApproved})
	}
	return nil
}

func allDecided(r *round) bool {
	if len(r.decisions) < len(r.approvers) {
		return false
	}
	for _, a := range r.approvers {
		if r.decisions[a] != KindApprove {
			return false
		}
	}
	return true
}

// AttachTransaction 把事务挂到当前轮次。只能在待审批阶段登记；
// 旧轮次（非当前轮次）只读，不能追加事务。
func (c *Chain) AttachTransaction(txID string, roundNo, at int) error {
	if strings.TrimSpace(txID) == "" {
		return fmt.Errorf("%w: 事务 ID 为空", ErrTransactionNotFound)
	}
	r, err := c.writableRound(roundNo)
	if err != nil {
		return err
	}
	for _, no := range c.order {
		if _, ok := c.rounds[no].transactions[txID]; ok {
			return fmt.Errorf("%w: %s", ErrDuplicateTransaction, txID)
		}
	}
	tx := &Transaction{ID: txID, Round: roundNo, State: TxActive}
	r.transactions[txID] = tx
	r.txOrder = append(r.txOrder, txID)
	c.append(r, Record{Kind: KindTxAttach, Actor: "system", At: at, TxID: txID, Detail: TxActive})
	return nil
}

// MergeTransaction 尝试把事务合并进当前轮次。旧轮次事务在撤回时已标记
// withdrawn，这里会明确拒绝；即便状态未变，跨轮次合并也会因只读被拒绝。
func (c *Chain) MergeTransaction(txID string) error {
	tx, ok := c.Transaction(txID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrTransactionNotFound, txID)
	}
	if tx.State == TxWithdrawn {
		return fmt.Errorf("%w: %s（原轮次 %d）", ErrTransactionWithdrawn, txID, tx.Round)
	}
	if tx.Round != c.current {
		return fmt.Errorf("%w: 事务属于轮次 %d，当前轮次 %d", ErrRoundReadOnly, tx.Round, c.current)
	}
	return nil
}

// Transaction 读取事务副本。
func (c *Chain) Transaction(id string) (Transaction, bool) {
	for _, no := range c.order {
		if tx, ok := c.rounds[no].transactions[id]; ok {
			return *tx, true
		}
	}
	return Transaction{}, false
}

// Withdraw 撤回当前轮次：
//   - 旧轮次的提交、审批、结论记录全部保留（除非显式开启缺陷策略）；
//   - 给每一位已作出决定的审批人发送“旧轮次已撤回、不再生效”的通知并留痕；
//   - 轮次内全部事务标记 withdrawn；
//   - 轮次冻结为 withdrawn，等待 Resubmit 新建轮次。
//
// 通知在状态变更前发送；任一通知失败则撤回不生效（不改变任何状态）。
func (c *Chain) Withdraw(actor, reason string, at int) error {
	if len(c.order) == 0 {
		return fmt.Errorf("%w: 尚未提交", ErrNotPending)
	}
	r := c.rounds[c.current]
	if r.state != StatePending && r.state != StateApproved {
		return fmt.Errorf("%w: 当前状态 %s", ErrNotPending, r.state)
	}
	if actor != r.submittedBy {
		return fmt.Errorf("%w: 申请人 %s，操作者 %s", ErrNotSubmitter, r.submittedBy, actor)
	}
	if c.notifier == nil {
		return ErrNotifierMissing
	}

	// 已审批的人 = 已经作出通过/驳回决定的审批人，按名单顺序保证确定性。
	var recipients []string
	for _, a := range r.approvers {
		if _, ok := r.decisions[a]; ok {
			recipients = append(recipients, a)
		}
	}
	msg := fmt.Sprintf("审批链 %s 第 %d 轮已由申请人 %s 撤回（原因：%s），该轮审批不再生效，请勿按旧版本执行。",
		c.id, r.no, actor, reason)
	notifs := make([]Notification, 0, len(recipients))
	for _, to := range recipients {
		notifs = append(notifs, Notification{ChainID: c.id, Round: r.no, Recipient: to, Message: msg, At: at})
	}
	// 优先整批发送，避免“部分审批人已收到、状态却还没变”的中间态；
	// 通知器不支持整批时退化为逐条发送，任一失败同样整体不生效。
	if len(notifs) > 0 {
		if batch, ok := c.notifier.(BatchNotifier); ok {
			if err := batch.NotifyAll(notifs); err != nil {
				return fmt.Errorf("撤回通知批量发送失败: %w", err)
			}
		} else {
			for _, n := range notifs {
				if err := c.notifier.Notify(n); err != nil {
					return fmt.Errorf("撤回通知发送失败（%s）: %w", n.Recipient, err)
				}
			}
		}
	}

	// 缺陷版本：清空撤回前的全部审批记录；新产生的撤回/通知/事务记录仍会写入。
	if c.policy.ClearHistoryOnWithdraw {
		r.records = nil
	}

	r.state = StateWithdrawn
	r.withdrawnAt = at
	r.withdrawReason = reason
	c.append(r, Record{Kind: KindWithdraw, Actor: actor, At: at, Detail: reason})
	for _, n := range notifs {
		c.append(r, Record{Kind: KindNotify, Actor: actor, At: at, Recipient: n.Recipient, Result: "sent"})
		c.notifs = append(c.notifs, n)
	}
	for _, id := range r.txOrder {
		tx := r.transactions[id]
		tx.State = TxWithdrawn
		tx.WithdrawnAt = at
		c.append(r, Record{Kind: KindTxWithdraw, Actor: "system", At: at, TxID: id, Detail: TxWithdrawn})
	}
	return nil
}

// writableRound 返回可写审批决定与事务的轮次：必须是当前轮次且处于待审批状态。
// 事务不允许在审批通过后再挂载，否则会扩大“已批准”的版本边界。
func (c *Chain) writableRound(no int) (*round, error) {
	r, ok := c.rounds[no]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrRoundNotFound, no)
	}
	if no != c.current {
		return nil, fmt.Errorf("%w: 轮次 %d 已冻结，当前轮次 %d", ErrRoundReadOnly, no, c.current)
	}
	if r.state != StatePending {
		return nil, fmt.Errorf("%w: 轮次 %d 状态 %s", ErrNotPending, no, r.state)
	}
	return r, nil
}

func (c *Chain) append(r *round, rec Record) {
	c.seq++
	rec.Seq = c.seq
	rec.Round = r.no
	r.records = append(r.records, rec)
}

// Round 返回指定轮次的副本。
func (c *Chain) Round(no int) (RoundView, bool) {
	r, ok := c.rounds[no]
	if !ok {
		return RoundView{}, false
	}
	return viewOf(r), true
}

// Rounds 按轮次号升序返回全部轮次副本。
func (c *Chain) Rounds() []RoundView {
	out := make([]RoundView, 0, len(c.order))
	for _, no := range c.order {
		out = append(out, viewOf(c.rounds[no]))
	}
	return out
}

func viewOf(r *round) RoundView {
	decisions := make(map[string]string, len(r.decisions))
	for k, v := range r.decisions {
		decisions[k] = v
	}
	recs := append([]Record(nil), r.records...)
	sort.Slice(recs, func(i, j int) bool { return recs[i].Seq < recs[j].Seq })
	txns := make([]Transaction, 0, len(r.txOrder))
	for _, id := range r.txOrder {
		txns = append(txns, *r.transactions[id])
	}
	return RoundView{
		No:             r.no,
		Parent:         r.parent,
		State:          r.state,
		SubmittedBy:    r.submittedBy,
		SubmittedAt:    r.submittedAt,
		PayloadHash:    r.payloadHash,
		Approvers:      append([]string(nil), r.approvers...),
		Decisions:      decisions,
		Records:        recs,
		Transactions:   txns,
		WithdrawnAt:    r.withdrawnAt,
		WithdrawReason: r.withdrawReason,
	}
}

// Records 返回按轮次号、Seq 排序的扁平审计流。
func (c *Chain) Records() []Record {
	out := make([]Record, 0, c.seq)
	for _, no := range c.order {
		r := c.rounds[no]
		recs := append([]Record(nil), r.records...)
		sort.Slice(recs, func(i, j int) bool { return recs[i].Seq < recs[j].Seq })
		out = append(out, recs...)
	}
	return out
}

// RecordsByRound 返回指定轮次的记录，供审计按轮次号逐条核对。
func (c *Chain) RecordsByRound(no int) ([]Record, error) {
	r, ok := c.rounds[no]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrRoundNotFound, no)
	}
	recs := append([]Record(nil), r.records...)
	sort.Slice(recs, func(i, j int) bool { return recs[i].Seq < recs[j].Seq })
	for _, rec := range recs {
		if rec.Round != no {
			return nil, fmt.Errorf("审计记录错位：记录 seq=%d 声称轮次 %d，实际在轮次 %d", rec.Seq, rec.Round, no)
		}
	}
	return recs, nil
}

// Notifications 返回撤回通知留痕副本。
func (c *Chain) Notifications() []Notification {
	return append([]Notification(nil), c.notifs...)
}

// Export 返回审批链的可导出快照，轮次与记录均按轮次号排序。
func (c *Chain) Export() Export {
	ex := Export{
		ChainID:       c.id,
		CurrentRound:  c.current,
		State:         c.State(),
		Rounds:        c.Rounds(),
		Records:       c.Records(),
		Notifications: c.Notifications(),
	}
	for _, no := range c.order {
		for _, id := range c.rounds[no].txOrder {
			ex.Transactions = append(ex.Transactions, *c.rounds[no].transactions[id])
		}
	}
	return ex
}

// ExportJSON 返回缩进对齐的 JSON 快照，审计工具可直接按轮次号读取。
func (c *Chain) ExportJSON() ([]byte, error) {
	b, err := json.MarshalIndent(c.Export(), "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// RetentionRule 描述一类撤回时必须保留的记录。
type RetentionRule struct {
	Kind     string   `json:"kind"`
	Required bool     `json:"required"`
	Fields   []string `json:"fields"`
	Reason   string   `json:"reason"`
}

// RetentionRules 圈定撤回时必须保留的记录集合。
//
// 撤回不是“回到初始状态”：申请人撤回的是某一个具体版本，必须能证明
// 谁在何时批了哪一版、谁因何撤回、通知了谁、哪些事务随旧轮次失效、
// 新轮次号与被撤回轮次的关联。缺任一类都会留下审计断点。
func RetentionRules() []RetentionRule {
	return []RetentionRule{
		{Kind: KindSubmit, Required: true, Fields: []string{"round", "actor", "at", "payload_hash"}, Reason: "证明被撤回的是哪一版（版本摘要不可省略）"},
		{Kind: KindApprove, Required: true, Fields: []string{"round", "actor", "at"}, Reason: "证明谁批过哪一版，撤回后这些人必须收到失效通知"},
		{Kind: KindReject, Required: true, Fields: []string{"round", "actor", "at"}, Reason: "驳回同样是对该版本的决定，不能因撤回而抹掉"},
		{Kind: KindDecision, Required: true, Fields: []string{"round", "at", "detail"}, Reason: "轮次最终结论（approved/rejected），确定旧版本的生效边界"},
		{Kind: KindWithdraw, Required: true, Fields: []string{"round", "actor", "at", "detail"}, Reason: "撤回主体、时刻与原因，是审计追溯的起点"},
		{Kind: KindNotify, Required: true, Fields: []string{"round", "recipient", "at", "result"}, Reason: "证明已审批人已被通知旧版本失效，避免继续按旧版本执行"},
		{Kind: KindTxAttach, Required: true, Fields: []string{"round", "tx_id", "at"}, Reason: "证明哪些事务曾挂在该轮，撤回时需逐一失效"},
		{Kind: KindTxWithdraw, Required: true, Fields: []string{"round", "tx_id", "at"}, Reason: "证明旧轮次事务已标记 withdrawn，不能合并进新轮次"},
		{Kind: KindResubmit, Required: true, Fields: []string{"round", "parent", "actor", "at", "payload_hash"}, Reason: "新轮次号与旧轮次的关联，旧轮次只读、新轮次另起审批"},
	}
}

// RetainedKinds 返回必须保留的记录类型清单。
func RetainedKinds() []string {
	rules := RetentionRules()
	out := make([]string, 0, len(rules))
	for _, r := range rules {
		if r.Required {
			out = append(out, r.Kind)
		}
	}
	return out
}

func payloadHash(payload string) string {
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
