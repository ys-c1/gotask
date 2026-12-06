package queue

import (
	"encoding/json"
	"strconv"
)

// EncodeTask 把任务编码为当前版本（v2）正文：
//   - 正文 schema_version 盖为 VersionCurrent（冗余副本）；
//   - v1 迁移补的默认值随结构一起写出；
//   - Extra 中的未知字段原样合并，回写不丢配置。
func EncodeTask(t *Task) ([]byte, error) {
	out := *t // 浅拷贝：只改版本标量，不动 Extra map
	out.SchemaVersion = VersionCurrent
	return json.Marshal(&out)
}

// EncodeEnvelope 把任务包成带头部的当前版本消息：
// header.schema_version 为权威版本，body.schema_version 为冗余副本，两处一致。
// h 中的 MessageID/CreatedAt 等元数据保留；h.SchemaVersion 会被强制为当前版本。
func EncodeEnvelope(t *Task, h Header) ([]byte, error) {
	body, err := EncodeTask(t)
	if err != nil {
		return nil, err
	}
	h.SchemaVersion = VersionCurrent
	if h.ContentType == "" {
		h.ContentType = "application/json"
	}
	return json.Marshal(Envelope{Header: h, Body: body})
}

// BrokerHeaders 返回可直接放进 broker 消息头的 map：规范版本键 + 元数据。
// 值全部为字符串，符合 Kafka/RabbitMQ 等 broker header 的常见形态。
func BrokerHeaders(h Header) map[string]string {
	m := map[string]string{
		HeaderVersionKey: strconv.Itoa(h.SchemaVersion),
		"content-type":   h.ContentType,
	}
	if h.MessageID != "" {
		m["message-id"] = h.MessageID
	}
	if h.CreatedAt != 0 {
		m["created-at"] = strconv.FormatInt(h.CreatedAt, 10)
	}
	return m
}
