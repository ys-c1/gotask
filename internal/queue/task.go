package queue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
)

// StepSpec 是 DAG 节点的可序列化形态。函数体不进消息，
// 执行时由 Registry 按 Name 绑定处理器（见 execute.go）。
type StepSpec struct {
	Name string   `json:"name"`
	Deps []string `json:"deps,omitempty"`
}

// PlanSpec 是调度策略，字段与 model.Plan 的 wire 形态一一对应。
type PlanSpec struct {
	Every  int  `json:"every"`
	Catch  bool `json:"catch,omitempty"`
	MaxRun int  `json:"max_run,omitempty"`
}

// GateSpec 是审批闸门状态。
type GateSpec struct {
	Name    string `json:"name"`
	Timeout int    `json:"timeout"`
	State   string `json:"state,omitempty"`
}

// OptionsSpec 是重试/退避参数，对应 api.Options 的持久化形态。
type OptionsSpec struct {
	RetryTimes int `json:"retry_times,omitempty"`
	BaseMS     int `json:"base_ms,omitempty"`
	CapMS      int `json:"cap_ms,omitempty"`
	Budget     int `json:"budget,omitempty"`
}

// Task 是队列中流转的任务消息正文（结构版本 v2 的规范形态）。
//
// 兼容要点：
//   - 前 7 个字段组（schema_version 除外的身份/DAG/调度/闸门/参数/配置）自 v1
//     起就存在，是兼容必须保留的字段集合，json 名与语义不得变更；
//   - Priority、QuotaGroup 是 v2 新增字段，旧消息缺省时由 migrate 补默认值；
//   - 任何未登记的顶层字段都进 Extra，保留原始 JSON 字节，MarshalJSON 时
//     原样合并回正文，回写/升级重投都不会丢配置。
type Task struct {
	// SchemaVersion 正文里的结构版本冗余副本。旧消息无此字段，解码后为 0，
	// 实际来源版本见 Info.SourceVersion；EncodeTask 回写时盖 CurrentVersion。
	SchemaVersion int `json:"schema_version"`

	// ID 任务唯一标识（v1 起必填）。
	ID string `json:"id"`
	// Kind 任务类型/执行器类别；旧消息缺省按 KindDAG 处理。
	Kind string `json:"kind,omitempty"`
	// Steps DAG 节点与依赖（v1 起必填，至少一个节点才可执行）。
	Steps []StepSpec `json:"steps"`
	// Plan 调度补跑策略（v1 起）。
	Plan PlanSpec `json:"plan"`
	// Gate 审批闸门（v1 起）。
	Gate GateSpec `json:"gate"`
	// Options 重试与退避参数（v1 起）。
	Options OptionsSpec `json:"options"`
	// Config 业务配置键值；值保留原始 JSON，按需用 ConfigString 等读取。
	Config map[string]json.RawMessage `json:"config,omitempty"`

	// Priority 优先级（v2 新增；v1 缺省迁移为 DefaultPriority）。
	Priority int `json:"priority,omitempty"`
	// QuotaGroup 配额组名（v2 新增，对接 internal/quota；空表示不占组配额）。
	QuotaGroup string `json:"quota_group,omitempty"`

	// Extra 保存所有未登记顶层字段的原始 JSON。json:"-" 使其不参与默认反射，
	// 由自定义 MarshalJSON/UnmarshalJSON 负责合并与保留。
	Extra map[string]json.RawMessage `json:"-"`
}

// knownTopLevelFields 是 Task 已登记的全部顶层 json 名。
// CompatibilityFieldSet 与这里必须保持一致（有测试守护）。
var knownTopLevelFields = map[string]struct{}{
	BodyVersionField: {}, // schema_version
	"id":             {},
	"kind":           {},
	"steps":          {},
	"plan":           {},
	"gate":           {},
	"options":        {},
	"config":         {},
	"priority":       {},
	"quota_group":    {},
}

// UnmarshalJSON 先按已知字段解码，再把未登记字段原样收进 Extra。
func (t *Task) UnmarshalJSON(data []byte) error {
	type known Task // 新类型，不带 Task 的方法，避免递归调用本 UnmarshalJSON
	var a known
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*t = Task(a)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	t.Extra = nil
	for key, val := range raw {
		if _, ok := knownTopLevelFields[key]; ok {
			continue
		}
		if t.Extra == nil {
			t.Extra = make(map[string]json.RawMessage)
		}
		// 复制一份，避免调用方复用底层数组时污染保留字节。
		t.Extra[key] = append(json.RawMessage(nil), val...)
	}
	return nil
}

// MarshalJSON 把已知字段与 Extra 中的未知字段合并输出；
// 未知字段的原始 JSON 字节原样写回，保证回写不丢配置、不改值。
func (t Task) MarshalJSON() ([]byte, error) {
	type known Task
	knownBytes, err := json.Marshal(known(t))
	if err != nil {
		return nil, err
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(knownBytes, &merged); err != nil {
		return nil, err
	}
	for key, val := range t.Extra {
		if _, exists := merged[key]; exists {
			return nil, fmt.Errorf("%w: %s", ErrUnknownFieldConflict, key)
		}
		if !json.Valid(val) {
			return nil, fmt.Errorf("%w: 未知字段 %s 的值不是合法 JSON", ErrMalformedMessage, key)
		}
		merged[key] = append(json.RawMessage(nil), val...)
	}
	return json.Marshal(merged)
}

// ExtraValue 返回未知字段的原始 JSON 与是否存在。
func (t *Task) ExtraValue(key string) (json.RawMessage, bool) {
	v, ok := t.Extra[key]
	return v, ok
}

// ExtraString 以字符串形式读取未知字段；字段缺失或不是 JSON 字符串时返回 ""。
func (t *Task) ExtraString(key string) string {
	raw, ok := t.Extra[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// ConfigString 读取 config 中的字符串配置。
func (t *Task) ConfigString(key string) string {
	raw, ok := t.Config[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// JSONEqual 判断两段 JSON 语义相等（忽略空白与键序）。
func JSONEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}
