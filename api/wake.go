package api

import "gotask/internal/wake"

// 回调唤醒去重的对外类型别名与构造入口。
type (
	WakeCallback = wake.Callback
	WakeTable    = wake.Table
	WakeManager  = wake.Manager
	WakeResult   = wake.Result
	WakeCounters = wake.Counters
	WakeKeyField = wake.KeyField
	WakeFunc     = wake.WakeFunc
)

// WakeAllFields 是完整唤醒键字段集：CallbackID | TaskID | Attempt。
const WakeAllFields = wake.AllFields

// WakeKey 按字段集生成唤醒键（传 WakeAllFields 即三元组完整键）。
func WakeKey(cb WakeCallback, fields WakeKeyField) string { return wake.Key(cb, fields) }

// NewWakeTable 建带 TTL 的并发安全去重表。
func NewWakeTable(ttl int64) (*WakeTable, error) { return wake.NewTable(ttl) }

// NewWakeManager 建唤醒管理器，默认使用完整三元组键。
func NewWakeManager(ttl int64, onWake WakeFunc) (*WakeManager, error) {
	return wake.NewManager(ttl, wake.AllFields, onWake)
}

// NewWakeManagerWithKey 建唤醒管理器并显式指定键字段（缺字段消融用）。
func NewWakeManagerWithKey(ttl int64, fields WakeKeyField, onWake WakeFunc) (*WakeManager, error) {
	return wake.NewManager(ttl, fields, onWake)
}
