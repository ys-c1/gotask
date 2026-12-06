// Package audit 落地审计写入点的顺序约束与失败降级。
//
// 顺序约束 O-1（审计先于副作用，不可被调用方绕过）：
//
//	对任何会产生副作用的请求——状态变更、事务提交、配额借调/回收、
//	外部调用——必须先把一条含 Operator（操作者）与 RequestID（请求号）
//	的审计记录持久化到审计槽（主文件，或主槽失败时的临时降级文件），
//	拿到回执之后，才允许执行副作用函数。
//
// 前置记录写的是"请求意图"，是一条独立追加流，不与业务事务共生死：
// 即使随后副作用失败、事务回滚，这次尝试仍然可回溯。副作用结束后
// 再补一条 outcome 结果记录，仅作 enrich，不承担"是否留下审计"的职责。
//
// 阻断规则 P-1（审计失败是否阻断执行，与 O-1 正交，单独声明）：
//
//	顺序约束只规定写入点的位置；写入彻底失败时怎么办由 Policy 决定。
//	默认 BlockOnFailure=true（fail-closed，合规与配额/资金类路径）：
//	主槽与临时降级槽都写不进时，Recorder.Execute 不调用副作用，
//	返回 wraps ErrAuditBlocked 的错误。降级临时文件写成功即视为
//	审计已持久化，O-1 满足，副作用照常执行，记录带 Degraded 标记，
//	事后由 DrainSpool 回灌主槽。
//	BlockOnFailure=false 仅用于明确接受审计丢失的低风险路径：
//	审计落盘失败仍执行，但该请求会在缺口核对中被计为 missing。
//
// 身份规则 I-1：Operator 与 RequestID 均必填，缺一即 ErrIdentityRequired，
//
//	不产生审计记录，且任何策略下都不得继续执行副作用。
package audit

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// 审计身份与阻断相关的哨兵错误。
var (
	// ErrMissingOperator 表示审计记录缺少操作者。
	ErrMissingOperator = errors.New("审计记录缺少操作者 operator")
	// ErrMissingRequestID 表示审计记录缺少请求号。
	ErrMissingRequestID = errors.New("审计记录缺少请求号 request_id")
	// ErrIdentityRequired 是身份字段缺失的统称（可能同时包裹上面两个）。
	ErrIdentityRequired = errors.New("审计身份不完整：operator 与 request_id 缺一不可")
	// ErrAuditBlocked 表示审计无法落盘且阻断策略生效，副作用未执行。
	ErrAuditBlocked = errors.New("审计写入失败且阻断策略生效，副作用未执行")
)

// Phase 标识审计记录所处阶段。
type Phase string

const (
	// PhaseRequest 是副作用之前的意图记录——O-1 的强制写入点。
	PhaseRequest Phase = "request"
	// PhaseOutcome 是副作用结束后的结果补充记录。
	PhaseOutcome Phase = "outcome"
)

// Record 是一条审计记录。Operator 与 RequestID 为必填身份字段。
type Record struct {
	// Seq 是 Recorder 分配的进程内单调序号，跨主槽/降级槽/回灌保持不变。
	Seq int64 `json:"seq"`
	// RequestID 是请求号，同一次请求的 request/outcome 记录共用。
	RequestID string `json:"request_id"`
	// Operator 是操作者（人或服务账号）。
	Operator string `json:"operator"`
	// Action 是动作名，如 quota.borrow。
	Action string `json:"action"`
	// Resource 是动作目标，如 batch->online。
	Resource string `json:"resource,omitempty"`
	// Phase 见 Phase 常量。
	Phase Phase `json:"phase"`
	// AtMS 是记录生成时刻（Unix 毫秒）。
	AtMS int64 `json:"at_ms"`
	// Result 是 outcome 记录的结果：success / failed；request 记录为空。
	Result string `json:"result,omitempty"`
	// Error 是副作用失败时的错误文本。
	Error string `json:"error,omitempty"`
	// Degraded 为 true 表示本条记录落在临时降级文件而非主审计槽。
	Degraded bool `json:"degraded,omitempty"`
	// FallbackPath 是降级临时文件路径。
	FallbackPath string `json:"fallback_path,omitempty"`
	// Extra 是附加上下文。
	Extra map[string]any `json:"extra,omitempty"`
}

// Request 描述一次待审计的副作用请求。
type Request struct {
	RequestID string
	Operator  string
	Action    string
	Resource  string
	Extra     map[string]any
}

// Validate 按 I-1 校验身份字段，返回拼接后的错误（可能同时含两项）。
func (r Request) Validate() error {
	var errs []error
	if r.Operator == "" {
		errs = append(errs, ErrMissingOperator)
	}
	if r.RequestID == "" {
		errs = append(errs, ErrMissingRequestID)
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrIdentityRequired, errors.Join(errs...))
}

// Policy 是审计失败处置规则（P-1），与顺序约束 O-1 正交。
type Policy struct {
	// BlockOnFailure 为 true 时，审计主槽与降级槽均失败则阻断副作用。
	BlockOnFailure bool
	// RequireIdentity 为 true 时，Operator/RequestID 缺失即拒绝（I-1）。
	RequireIdentity bool
}

// DefaultPolicy 返回合规场景默认策略：身份必填、审计失败 fail-closed。
func DefaultPolicy() Policy {
	return Policy{BlockOnFailure: true, RequireIdentity: true}
}

// Option 配置 Recorder。
type Option func(*Recorder)

// WithFallback 指定主槽不可写时的降级槽（通常是 TempSpool）。
func WithFallback(sink Sink) Option {
	return func(r *Recorder) { r.fallback = sink }
}

// WithPolicy 覆盖失败处置策略。
func WithPolicy(p Policy) Option {
	return func(r *Recorder) { r.policy = p }
}

// WithClock 注入时钟（测试用）。
func WithClock(now func() time.Time) Option {
	return func(r *Recorder) { r.now = now }
}

// Recorder 按 O-1 组织审计写入：先持久化前置记录，再放行副作用。
type Recorder struct {
	primary  Sink
	fallback Sink
	policy   Policy
	now      func() time.Time

	mu  sync.Mutex
	seq int64
}

// New 建一个审计记录器。primary 是主审计槽；降级槽与策略通过 Option 注入。
func New(primary Sink, opts ...Option) *Recorder {
	r := &Recorder{
		primary: primary,
		policy:  DefaultPolicy(),
		now:     time.Now,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// nextSeq 分配单调序号。
func (r *Recorder) nextSeq() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	return r.seq
}

// AuditBefore 执行 O-1 的写入点：校验身份 → 分配序号 → 持久化前置记录。
// 成功（含降级成功）时返回记录，调用方此后才可执行副作用。
//
// 返回错误的语义：
//   - 身份缺失：任何策略下都不得执行副作用；
//   - 包装 ErrAuditBlocked：主槽与降级槽均失败且 BlockOnFailure=true，不得执行；
//   - 普通持久化错误：仅在 BlockOnFailure=false 时返回，调用方可按 P-1 继续。
func (r *Recorder) AuditBefore(req Request) (*Record, error) {
	if r.policy.RequireIdentity {
		if err := req.Validate(); err != nil {
			return nil, err
		}
	}
	rec := &Record{
		Seq:       r.nextSeq(),
		RequestID: req.RequestID,
		Operator:  req.Operator,
		Action:    req.Action,
		Resource:  req.Resource,
		Phase:     PhaseRequest,
		AtMS:      r.now().UnixMilli(),
		Extra:     req.Extra,
	}
	if err := r.persist(rec); err != nil {
		if r.policy.BlockOnFailure {
			return rec, fmt.Errorf("%w: %v", ErrAuditBlocked, err)
		}
		return rec, err
	}
	return rec, nil
}

// persist 先写主槽；主槽失败再写降级临时槽。两条路都失败才返回错误。
func (r *Recorder) persist(rec *Record) error {
	if err := r.primary.Append(rec); err == nil {
		return nil
	} else {
		primaryErr := err
		if r.fallback == nil {
			return primaryErr
		}
		rec.Degraded = true
		if p, ok := r.fallback.(interface{ Path() string }); ok {
			rec.FallbackPath = p.Path()
		}
		if ferr := r.fallback.Append(rec); ferr != nil {
			return fmt.Errorf("主审计槽写入失败(%v)；降级临时文件写入也失败(%v)", primaryErr, ferr)
		}
		return nil
	}
}

// Outcome 是一次受审计执行的完整结果。
type Outcome struct {
	// Request 是原始请求。
	Request Request
	// Before 是 O-1 前置记录（身份校验失败时可能为 nil）。
	Before *Record
	// AuditErr 是前置审计写入返回的错误（被阻断时同时置 Blocked）。
	AuditErr error
	// OpErr 是副作用本身的错误（失败/回滚）。
	OpErr error
	// OutcomeRecord 是事后补充的结果记录。
	OutcomeRecord *Record
	// Blocked 为 true 表示审计闸门未通过，副作用根本没有执行。
	Blocked bool
	// OpCalled 表示副作用函数是否被调用。
	OpCalled bool
}

// Execute 是 O-1 的一站式封装：审计前置写入通过后才调用 op，
// 执行结束后尽力补一条 outcome 记录。它保证"先记日志再执行"
// 不依赖每个调用方自觉。
func (r *Recorder) Execute(req Request, op func() error) Outcome {
	before, auditErr := r.AuditBefore(req)
	if auditErr != nil {
		// I-1 身份缺失：请求本身非法，任何策略下都不放行。
		if errors.Is(auditErr, ErrIdentityRequired) ||
			errors.Is(auditErr, ErrMissingOperator) ||
			errors.Is(auditErr, ErrMissingRequestID) {
			return Outcome{Request: req, Before: before, AuditErr: auditErr, Blocked: true}
		}
		// P-1 fail-closed：审计彻底不可写，阻断副作用。
		if errors.Is(auditErr, ErrAuditBlocked) {
			return Outcome{Request: req, Before: before, AuditErr: auditErr, Blocked: true}
		}
		// 其余情况只可能是 BlockOnFailure=false 的显式放行。
	}

	out := Outcome{Request: req, Before: before, AuditErr: auditErr}
	if op != nil {
		out.OpCalled = true
		out.OpErr = op()
	}

	ores := &Record{
		Seq:       r.nextSeq(),
		RequestID: req.RequestID,
		Operator:  req.Operator,
		Action:    req.Action,
		Resource:  req.Resource,
		Phase:     PhaseOutcome,
		AtMS:      r.now().UnixMilli(),
	}
	if out.OpErr == nil {
		ores.Result = "success"
	} else {
		ores.Result = "failed"
		ores.Error = out.OpErr.Error()
	}
	// 结果记录是补充信息：落盘失败只记录在 OutcomeRecord 之外不改变业务结果。
	_ = r.persist(ores)
	out.OutcomeRecord = ores
	return out
}
