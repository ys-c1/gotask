// Package queue 负责队列任务消息的结构版本兼容。
//
// 背景：新版本（结构版本 v2）给任务结构体增加了 priority、quota_group 字段，
// 并要求消息携带结构版本；队列里仍残留旧版本（v1）创建的消息——它们在消息
// 头部和正文里都没有版本号。新消费入口若把版本号当作强制前置校验而不做旧版
// 回退，旧消息会在反序列化入口直接失败。
//
// 兼容契约：
//
//   - 版本号双写：消息头部 Header.SchemaVersion 为权威版本（队列 broker 头部
//     使用规范键 HeaderVersionKey），正文 body.schema_version 再放一份冗余副本；
//     两处都存在时必须一致，否则返回 ErrVersionConflict。
//   - 无版本标记的消息按 VersionLegacy(v1) 隐式识别，迁移到当前结构后可读可执行。
//   - 高于 CurrentVersion 的消息返回 ErrUnsupportedVersion，不静默误读。
//   - 未登记的未知字段以原始 JSON 保留在 Task.Extra，回写时原样合并，不丢配置。
package queue

import (
	"encoding/json"
	"errors"
)

// 结构版本。版本号只增不减；每次 wire 结构变更必须 +1 并在 migrate 中补默认值。
const (
	// VersionLegacy 是旧版本消息：头部与正文均无版本号，等价于 v1。
	VersionLegacy = 1
	// VersionCurrent 是当前新版本：头部与正文双写版本号；
	// 任务结构新增 priority、quota_group 两个可选字段。
	VersionCurrent = 2

	// BodyVersionField 是正文里的冗余版本字段名。
	BodyVersionField = "schema_version"
	// HeaderVersionKey 是消息头部（broker headers / envelope header）里的
	// 版本规范键，值为十进制版本号字符串。
	HeaderVersionKey = "X-Gotask-Schema-Version"

	// DefaultPriority 是 v1 旧消息迁移到 v2 时补的默认优先级。
	DefaultPriority = 5
	// KindDAG 是未声明 kind 的旧任务按 DAG 编排处理的默认类型。
	KindDAG = "dag"
)

// 兼容层的哨兵错误，调用方用 errors.Is 判定。
var (
	// ErrMalformedMessage 消息不是合法 JSON 或关键字段类型不对。
	ErrMalformedMessage = errors.New("queue: 消息格式非法")
	// ErrVersionConflict 头部版本与正文冗余版本不一致。
	ErrVersionConflict = errors.New("queue: 头部与正文结构版本不一致")
	// ErrUnsupportedVersion 消息版本高于当前代码支持的版本。
	ErrUnsupportedVersion = errors.New("queue: 不支持的结构版本")
	// ErrMissingVersion 严格入口要求显式版本号但消息缺失（仅用于事故复现的
	// ReleasedDecoder；兼容入口 Decode 对无版本旧消息走 v1 回退，不返回此错）。
	ErrMissingVersion = errors.New("queue: 消息缺少结构版本号")
	// ErrUnknownFieldConflict 未知字段与已登记字段同名（理论上不会发生）。
	ErrUnknownFieldConflict = errors.New("queue: 未知字段与已知字段冲突")
)

// Header 是消息头部元数据。它属于传输层，不进入任务正文；
// SchemaVersion 是结构版本的权威来源，便于 broker/观测侧不解析正文即可路由。
type Header struct {
	// SchemaVersion 结构版本号；0 表示旧消息头部未携带版本。
	SchemaVersion int `json:"schema_version,omitempty"`
	// MessageID 消息唯一 ID（broker 消息 ID / 幂等键）。
	MessageID string `json:"message_id,omitempty"`
	// CreatedAt 消息创建时间（Unix 秒）。
	CreatedAt int64 `json:"created_at,omitempty"`
	// ContentType 正文内容类型，固定 application/json。
	ContentType string `json:"content_type,omitempty"`
}

// Envelope 是队列消息的外层封装：头部 + 任务正文原始 JSON。
// 落盘/查验语料使用该形态；真实 broker 场景也可把 Header 放进 broker headers、
// 只投递 body（见 DecodeWithBrokerHeaders）。
type Envelope struct {
	Header Header          `json:"header"`
	Body   json.RawMessage `json:"body"`
}
