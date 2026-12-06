package api

import "gotask/internal/audit"

// 审计包类型与构造器的对外别名。审计写入点顺序约束（先审计后副作用）、
// 操作者/请求号身份校验、失败阻断策略与临时文件降级均见 internal/audit。
type (
	AuditRecord   = audit.Record
	AuditRequest  = audit.Request
	AuditPolicy   = audit.Policy
	AuditRecorder = audit.Recorder
	AuditSink     = audit.Sink
	AuditOption   = audit.Option
)

// DefaultAuditPolicy 返回默认审计失败策略：身份必填、审计不可落盘即阻断。
func DefaultAuditPolicy() AuditPolicy { return audit.DefaultPolicy() }

// NewAuditRecorder 建审计记录器。
func NewAuditRecorder(sink AuditSink, opts ...AuditOption) *AuditRecorder {
	return audit.New(sink, opts...)
}

// NewAuditFileSink 建 append-only JSONL 主审计槽。
func NewAuditFileSink(path string) (*audit.FileSink, error) {
	return audit.NewFileSink(path)
}

// NewAuditTempSpool 建临时文件降级槽。
func NewAuditTempSpool(dir string) (*audit.TempSpool, error) {
	return audit.NewTempSpool(dir)
}

// DrainAuditSpool 把降级临时文件回灌到主审计槽。
func DrainAuditSpool(dir string, dst AuditSink) (int, error) {
	return audit.DrainSpool(dir, dst)
}

// AuditGapCheck 运行标准配额语料的前置/后置并排核对。
func AuditGapCheck() audit.GapReport { return audit.RunQuotaGapCheck() }
