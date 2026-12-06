package api

import "gotask/internal/queue"

// 队列消息版本兼容的对外类型与常量，详见 internal/queue 包文档。
type (
	// QueueTask 是队列任务正文（含未知字段保留容器 Extra）。
	QueueTask = queue.Task
	// QueueHeader 是消息头部（权威结构版本）。
	QueueHeader = queue.Header
	// QueueInfo 是解码识别出的版本/迁移信息。
	QueueInfo = queue.Info
	// QueueRegistry 是步骤名 -> 处理器注册表。
	QueueRegistry = queue.Registry
	// QueueAuditReport 是两版查验汇总报告。
	QueueAuditReport = queue.AuditReport
	// QueueAuditOptions 控制查验语料与产物目录。
	QueueAuditOptions = queue.AuditOptions
	// QueueFieldSpec 是兼容字段契约。
	QueueFieldSpec = queue.FieldSpec
)

// 队列版本常量与头部键。
const (
	QueueVersionLegacy    = queue.VersionLegacy
	QueueVersionCurrent   = queue.VersionCurrent
	QueueDefaultPriority  = queue.DefaultPriority
	QueueHeaderVersionKey = queue.HeaderVersionKey
	QueueBodyVersionField = queue.BodyVersionField
)

// 队列兼容入口。
var (
	// DecodeQueueMessage 自动识别 envelope/扁平形态并做版本兼容解码。
	DecodeQueueMessage = queue.Decode
	// DecodeQueueWithBrokerHeaders 从 broker headers 取头部版本解码。
	DecodeQueueWithBrokerHeaders = queue.DecodeWithBrokerHeaders
	// EncodeQueueMessage 把任务编码为当前版本正文（未知字段原样合并）。
	EncodeQueueMessage = queue.EncodeTask
	// EncodeQueueEnvelope 编码带头部的当前版本消息（头部+正文双版本一致）。
	EncodeQueueEnvelope = queue.EncodeEnvelope
	// NewQueueRegistry 建步骤处理器注册表。
	NewQueueRegistry = queue.NewRegistry
	// NewQueueAuditRegistry 建查验语料全部步骤的成功处理器注册表。
	NewQueueAuditRegistry = queue.NewAuditRegistry
	// ExecuteQueueTask 把任务装配进 DAG 并执行。
	ExecuteQueueTask = queue.Execute
	// QueueCompatibilityFieldSet 返回兼容必须保留的字段集合。
	QueueCompatibilityFieldSet = queue.CompatibilityFieldSet
	// RunQueueAudit 生成确定性两版语料、核对并写报告目录。
	RunQueueAudit = queue.RunAuditWith
	// BuildQueueCorpus 生成标准查验语料。
	BuildQueueCorpus = queue.BuildCorpus
)
