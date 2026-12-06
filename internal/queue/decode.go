package queue

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Info 描述一次解码识别出的版本与迁移情况，供调用方观测与审计。
type Info struct {
	// HeaderVersion 消息头部携带的版本（0 表示没有）。
	HeaderVersion int
	// BodyVersion 正文冗余字段携带的版本（0 表示没有）。
	BodyVersion int
	// SourceVersion 最终采用的结构版本：双缺时为 VersionLegacy(1)。
	SourceVersion int
	// Legacy 是否为无版本号的旧消息。
	Legacy bool
	// Migrated 是否经历了 v1 -> 当前版本的缺省迁移。
	Migrated bool
	// Warnings 非致命提示（如头部缺版本但正文有版本）。
	Warnings []string
}

// Decode 解码一条队列消息，自动识别两种传输形态：
//
//   - 封装形态：{"header": {...}, "body": {...任务正文...}}（查验语料/落盘）；
//   - 扁平形态：整个 raw 就是任务正文（此时版本只能取自正文 schema_version，
//     broker 头部版本请用 DecodeWithBrokerHeaders）。
//
// 兼容入口对“头部与正文都没有版本号”的旧消息按 v1 处理，不报错。
func Decode(raw []byte) (*Task, *Info, error) {
	top, err := unmarshalObject(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrMalformedMessage, err)
	}
	if isEnvelope(top) {
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, nil, fmt.Errorf("%w: envelope 解析失败: %v", ErrMalformedMessage, err)
		}
		if len(env.Body) == 0 || string(env.Body) == "null" {
			return nil, nil, fmt.Errorf("%w: envelope.body 为空", ErrMalformedMessage)
		}
		return DecodeBody(env.Body, env.Header.SchemaVersion)
	}
	return DecodeBody(raw, 0)
}

// DecodeWithBrokerHeaders 解码扁平任务正文，并从 broker headers 取头部版本。
// headers 的键大小写不敏感地匹配 HeaderVersionKey；键存在但值不是整数时报错。
func DecodeWithBrokerHeaders(body []byte, headers map[string]string) (*Task, *Info, error) {
	hv, err := HeaderVersionFromBrokerStrict(headers)
	if err != nil {
		return nil, nil, err
	}
	return DecodeBody(body, hv)
}

// DecodeBody 按已知的头部版本号解码任务正文，执行双版本冗余校验与旧版迁移。
func DecodeBody(body []byte, headerVersion int) (*Task, *Info, error) {
	probe, err := unmarshalObject(body)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 任务正文不是 JSON 对象: %v", ErrMalformedMessage, err)
	}

	bodyVersion := 0
	if raw, ok := probe[BodyVersionField]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &bodyVersion); err != nil {
			return nil, nil, fmt.Errorf("%w: 正文 %s 必须是整数版本号", ErrMalformedMessage, BodyVersionField)
		}
	}

	info := &Info{HeaderVersion: headerVersion, BodyVersion: bodyVersion}
	switch {
	case headerVersion != 0 && bodyVersion != 0 && headerVersion != bodyVersion:
		return nil, info, fmt.Errorf("%w: header=%d body=%d", ErrVersionConflict, headerVersion, bodyVersion)
	case headerVersion != 0:
		info.SourceVersion = headerVersion
	case bodyVersion != 0:
		info.SourceVersion = bodyVersion
		info.Warnings = append(info.Warnings,
			"消息头部缺少结构版本号，已按正文冗余版本读取；回写时会补齐头部")
	default:
		// 旧版本消息：头部、正文均无版本标记。
		info.SourceVersion = VersionLegacy
		info.Legacy = true
	}

	if info.SourceVersion > VersionCurrent {
		return nil, info, fmt.Errorf("%w: 消息为 v%d，当前代码只支持到 v%d",
			ErrUnsupportedVersion, info.SourceVersion, VersionCurrent)
	}

	var task Task
	if err := json.Unmarshal(body, &task); err != nil {
		return nil, info, fmt.Errorf("%w: 任务反序列化失败: %v", ErrMalformedMessage, err)
	}
	migrate(&task, info, probe)
	return &task, info, nil
}

// migrate 把旧版本消息的缺失字段补成当前语义默认值。所有迁移只补“缺省”，
// 不覆盖消息里显式给出的值，也不改动 Extra 中的未知字段。
func migrate(t *Task, info *Info, probe map[string]json.RawMessage) {
	if info.SourceVersion != VersionLegacy {
		return
	}
	info.Migrated = true
	if _, ok := probe["priority"]; !ok {
		// v1 结构体没有优先级字段；补默认优先级，保证调度排序行为确定。
		t.Priority = DefaultPriority
	}
	if t.Kind == "" {
		t.Kind = KindDAG
	}
	// Gate.State 留空时由 gate.New 落为 pending，不在消息层伪造状态。
}

// HeaderVersionFromBroker 从 broker headers 中解析规范版本键；
// 键缺失或值非法时返回 0（交给旧版回退逻辑），不报错。
func HeaderVersionFromBroker(headers map[string]string) int {
	v, _ := HeaderVersionFromBrokerStrict(headers)
	return v
}

// HeaderVersionFromBrokerStrict 同 HeaderVersionFromBroker，但版本键存在而
// 值无法解析为十进制整数时返回 ErrMalformedMessage。
func HeaderVersionFromBrokerStrict(headers map[string]string) (int, error) {
	for key, val := range headers {
		if !strings.EqualFold(key, HeaderVersionKey) {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%w: 头部 %s=%q 不是合法版本号", ErrMalformedMessage, HeaderVersionKey, val)
		}
		return n, nil
	}
	return 0, nil
}

func unmarshalObject(raw []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("JSON 顶层不是对象")
	}
	return m, nil
}

// isEnvelope 依据顶层同时存在 header 与 body 且 body 为 JSON 对象判定封装形态。
func isEnvelope(top map[string]json.RawMessage) bool {
	body, ok := top["body"]
	if !ok {
		return false
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	_, hasHeader := top["header"]
	return hasHeader && probe != nil
}
