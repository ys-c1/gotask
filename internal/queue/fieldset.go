package queue

// FieldSpec 描述一个兼容字段的契约。
type FieldSpec struct {
	// JSONName 是消息正文中的 json 字段名（头部字段在 HeaderJSONName）。
	JSONName string `json:"json_name"`
	// GoName 是 Task/Header 中对应的结构体字段。
	GoName string `json:"go_name"`
	// Since 该字段最早出现的结构版本。
	Since int `json:"since"`
	// Required 缺失是否导致任务无法辨认/执行（身份与 DAG 骨架）。
	Required bool `json:"required"`
	// Preserve 兼容期内是否必须原样保留（含语义与 json 名）。
	Preserve bool `json:"preserve"`
	// Strategy 旧消息缺省时的处理策略说明。
	Strategy string `json:"strategy"`
	// Meaning 字段含义。
	Meaning string `json:"meaning"`
}

// CompatibilityFieldSet 返回“兼容必须保留的字段集合”。
//
// 这是本次升级的兼容红线：v1 旧消息里出现过的字段，新代码必须继续能读；
// json 名、类型、语义不得变更；v2 新增字段对旧消息必须有缺省迁移；
// 未登记字段由 Task.Extra 原样保留。报告与 README 的字段表均以本清单为准，
// 并有测试守护它与 Task 的 json 标签一致。
func CompatibilityFieldSet() []FieldSpec {
	return []FieldSpec{
		{
			JSONName: "id", GoName: "Task.ID", Since: VersionLegacy, Required: true, Preserve: true,
			Strategy: "缺失即拒绝（身份不明，无法幂等与回写）",
			Meaning:  "任务唯一标识，队列幂等与结果回写的锚点。",
		},
		{
			JSONName: "kind", GoName: "Task.Kind", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "缺省迁移为 \"dag\"",
			Meaning:  "任务类型/执行器类别。",
		},
		{
			JSONName: "steps", GoName: "Task.Steps", Since: VersionLegacy, Required: true, Preserve: true,
			Strategy: "整体保留；steps[].name、steps[].deps 不得改名改型",
			Meaning:  "DAG 节点列表：节点名与依赖边，执行时按名绑定处理器。",
		},
		{
			JSONName: "steps[].name", GoName: "StepSpec.Name", Since: VersionLegacy, Required: true, Preserve: true,
			Strategy: "原样保留，作为 Registry 绑定键",
			Meaning:  "DAG 节点名，必须与消费侧注册的处理器同名。",
		},
		{
			JSONName: "steps[].deps", GoName: "StepSpec.Deps", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "缺省为空数组；依赖名必须仍能在 steps 中找到",
			Meaning:  "节点依赖的前置节点名列表，决定拓扑序。",
		},
		{
			JSONName: "plan", GoName: "Task.Plan", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "整体保留；plan.every/catch/max_run 语义不变",
			Meaning:  "调度策略：周期秒数、停机补跑开关、补跑上限。",
		},
		{
			JSONName: "plan.every", GoName: "PlanSpec.Every", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "零值按既有 schedule 规则视为不调度",
			Meaning:  "调度周期（秒）。",
		},
		{
			JSONName: "plan.catch", GoName: "PlanSpec.Catch", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "布尔值原样保留（false 与缺省同义）",
			Meaning:  "停机恢复后是否补跑错过轮次。",
		},
		{
			JSONName: "plan.max_run", GoName: "PlanSpec.MaxRun", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "零值表示不设上限（沿用 schedule.Plan 语义）",
			Meaning:  "单次恢复最多补跑几轮。",
		},
		{
			JSONName: "gate", GoName: "Task.Gate", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "整体保留；gate.name/timeout/state 语义不变",
			Meaning:  "人工审批闸门：名称、超时秒数、状态。",
		},
		{
			JSONName: "gate.name", GoName: "GateSpec.Name", Since: VersionLegacy, Required: true, Preserve: true,
			Strategy: "gate 存在但 name 为空时由 gate.New 判参数非法",
			Meaning:  "审批闸门名称。",
		},
		{
			JSONName: "gate.timeout", GoName: "GateSpec.Timeout", Since: VersionLegacy, Required: true, Preserve: true,
			Strategy: "必须为正整数，否则闸门构造报错（与旧行为一致）",
			Meaning:  "审批超时时间（秒）。",
		},
		{
			JSONName: "gate.state", GoName: "GateSpec.State", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "空串由 gate.New 落为 pending；approved/rejected/expired 原样保留",
			Meaning:  "闸门当前状态，续跑时不得把已审批任务重新置为待决。",
		},
		{
			JSONName: "options", GoName: "Task.Options", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "整体保留；retry_times/base_ms/cap_ms/budget 语义不变",
			Meaning:  "执行参数：重试次数、退避基数/上限毫秒、重试预算。",
		},
		{
			JSONName: "options.retry_times", GoName: "OptionsSpec.RetryTimes", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "零值由 retry.Delays 视为不重试",
			Meaning:  "最大重试次数。",
		},
		{
			JSONName: "options.base_ms", GoName: "OptionsSpec.BaseMS", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "零值由退避函数判非法/无序列",
			Meaning:  "指数退避初始间隔（毫秒）。",
		},
		{
			JSONName: "options.cap_ms", GoName: "OptionsSpec.CapMS", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "零值表示不封顶（沿用 retry.Delays）",
			Meaning:  "退避间隔上限（毫秒）。",
		},
		{
			JSONName: "options.budget", GoName: "OptionsSpec.Budget", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "零值预算为 0，默认策略由调用方给 DefaultOptions",
			Meaning:  "重试预算（总尝试上限）。",
		},
		{
			JSONName: "config", GoName: "Task.Config", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "键值整体保留，值以原始 JSON 存储，不改型不丢键",
			Meaning:  "任务业务配置（环境、区域、开关等）。",
		},
		{
			JSONName: BodyVersionField, GoName: "Task.SchemaVersion", Since: VersionCurrent, Required: false, Preserve: true,
			Strategy: "v2 消息必填且与头部一致；v1 缺失按 v1 识别，回写时盖 2",
			Meaning:  "正文内的结构版本冗余校验副本。",
		},
		{
			JSONName: "priority", GoName: "Task.Priority", Since: VersionCurrent, Required: false, Preserve: true,
			Strategy: "v2 新增；v1 缺省迁移为 DefaultPriority(5)",
			Meaning:  "任务优先级，供调度/积压丢弃排序使用。",
		},
		{
			JSONName: "quota_group", GoName: "Task.QuotaGroup", Since: VersionCurrent, Required: false, Preserve: true,
			Strategy: "v2 新增；v1 缺省为空串（不占配额组，对接 internal/quota）",
			Meaning:  "任务所属配额组，用于分组配额与借调回收。",
		},
		{
			JSONName: "*（未登记顶层字段）", GoName: "Task.Extra", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "原始 JSON 字节原样保留，回写时逐字合并；任何未知配置不得丢失",
			Meaning:  "前向兼容容器：新老版本各自携带的扩展字段（trace、回调、标签、租户等）。",
		},
	}
}

// HeaderFieldSet 是消息头部必须保留/写入的字段。
func HeaderFieldSet() []FieldSpec {
	return []FieldSpec{
		{
			JSONName: "header.schema_version / " + HeaderVersionKey,
			GoName:   "Header.SchemaVersion", Since: VersionCurrent, Required: true, Preserve: true,
			Strategy: "新消息必须在头部写当前版本；旧消息无此键时按 v1 回退",
			Meaning:  "结构版本权威值，传输层路由与兼容判定的第一依据。",
		},
		{
			JSONName: "header.message_id", GoName: "Header.MessageID", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "原样保留",
			Meaning:  "消息 ID/幂等键。",
		},
		{
			JSONName: "header.created_at", GoName: "Header.CreatedAt", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "原样保留（Unix 秒）",
			Meaning:  "消息创建时间。",
		},
		{
			JSONName: "header.content_type", GoName: "Header.ContentType", Since: VersionLegacy, Required: false, Preserve: true,
			Strategy: "缺省按 application/json",
			Meaning:  "正文内容类型。",
		},
	}
}

// MustPreserveJSONNames 返回所有受保护的正文 json 名（含通配 Extra 规则）。
func MustPreserveJSONNames() []string {
	fs := CompatibilityFieldSet()
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		if f.Preserve {
			out = append(out, f.JSONName)
		}
	}
	return out
}
