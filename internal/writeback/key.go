// Package writeback 解决「步骤结果写回结果表」的幂等问题。
//
// 事故模型：同一个 DAG 步骤重跑一次，写回路径按自增主键 INSERT，结果表多出一条
// 记录，下游 SUM 汇总随之翻倍。本包给出写回键必须包含的业务字段集合、按业务键
// 的幂等 Upsert 与「按批次覆盖」语义，并用确定性回放核对字段缺失时重复率的变化，
// 以及重跑 / 迁移两条通道的覆盖情况。
//
// 核心契约：写回业务键 BK 只由五个稳定的业务身份字段派生
//
//	BK = (Tenant, Job, Batch, Step, Entity)
//
// 它们在「同批次重跑」与「跨环境迁移再导入」两条通道中都保持不变；
// 自增 id、执行实例 RunID、回写批次 WriteBatch、来源环境 SourceEnv、时间戳
// 都是观测/治理字段，只能随行记录，禁止进入业务键。
package writeback

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidKey 表示业务键组件不合法。
var ErrInvalidKey = errors.New("非法写回业务键：租户/作业/批次/步骤/结果实体均不能为空，且不能含分隔符或空白")

const (
	// KeyPrefix 是规范业务键的固定前缀，便于日志与对账识别。
	KeyPrefix = "gotask-wb"
	// KeySep 是规范键的字段分隔符；组件字符集禁止该字符，保证编码无歧义。
	KeySep = ":"
)

// FieldID 标识一个可进入（或被剔除出）候选键的字段。
type FieldID string

const (
	F_Tenant     FieldID = "tenant"      // 租户/命名空间
	F_Job        FieldID = "job"         // 工作流/DAG 作业标识
	F_Batch      FieldID = "batch"       // 业务批次号（调度轮次/数据日期），题面要求的批次号
	F_Step       FieldID = "step"        // DAG 步骤名（model.Step.Name）
	F_Entity     FieldID = "entity"      // 结果粒度业务坐标（配额组名/事件 Topic/分片坐标等）
	F_ID         FieldID = "id"          // 自增主键（现状写回键，纯代理键）
	F_RunID      FieldID = "run_id"      // 执行实例 ID（每次重跑换新）
	F_WriteBatch FieldID = "write_batch" // 回写批次号（一次写回动作的技术批次）
	F_SourceEnv  FieldID = "source_env"  // 来源环境（迁移前后不同）
	F_WrittenAt  FieldID = "written_at"  // 写入时间戳
)

// KeyFields 是写回键必须包含的字段集合——五个字段缺一不可，顺序即规范编码顺序。
var KeyFields = []FieldID{F_Tenant, F_Job, F_Batch, F_Step, F_Entity}

// FieldMeta 描述一个键字段的语义、它守护的场景与缺失后果。
type FieldMeta struct {
	ID       FieldID
	Name     string // 中文列名
	Required bool   // 是否为必含业务键字段
	// Guards 该字段主要守护的通道：rerun=重跑身份，migration=迁移身份，grain=结果粒度隔离。
	Guards []string
	// MissingEffect 字段从键中缺失（或在源数据中为空）时的后果。
	MissingEffect string
}

// FieldCatalog 是字段集合的权威说明，报告与 JSON 报告共用。
var FieldCatalog = []FieldMeta{
	{
		ID: F_Tenant, Name: "tenant_id 租户/命名空间", Required: true,
		Guards:        []string{"rerun", "migration", "isolation"},
		MissingEffect: "跨租户同坐标记录被压成同一键，Upsert 互相覆盖（审计重复率 18%→68%）。",
	},
	{
		ID: F_Job, Name: "job_id 工作流/DAG 作业标识", Required: true,
		Guards:        []string{"rerun", "migration"},
		MissingEffect: "不同 DAG 复用相同步骤名/实体坐标时串键（审计重复率→98%，五个作业互相覆盖）。",
	},
	{
		ID: F_Batch, Name: "batch_no 业务批次号（调度轮次/数据日期）", Required: true,
		Guards:        []string{"rerun", "migration", "batch-overwrite"},
		MissingEffect: "不同调度轮次（含 schedule 补跑轮次）被合并；按批次覆盖失去作用域（审计重复率→98%）。",
	},
	{
		ID: F_Step, Name: "step_name DAG 步骤名", Required: true,
		Guards:        []string{"rerun", "migration", "grain"},
		MissingEffect: "同一 DAG 内多个步骤的结果行互相覆盖（审计重复率 18%→68%）。",
	},
	{
		ID: F_Entity, Name: "entity_key 结果粒度业务坐标", Required: true,
		Guards:        []string{"rerun", "migration", "grain"},
		MissingEffect: "同一步骤下不同业务对象（配额组/Topic/分片）被压成一行（审计重复率→98%）。",
	},
}

// TechnicalFields 是「必须随行记录但禁止进入业务键」的技术/观测字段。
// 它们在重跑或迁移时必然变化，进入键就会让同一条业务记录得到不同键。
var TechnicalFields = []FieldMeta{
	{ID: F_ID, Name: "id 自增主键", Required: false, Guards: []string{"surrogate"},
		MissingEffect: "自增键在每次 INSERT 时都不同，重跑必然再插一条（现状缺陷，重复率 18%）。"},
	{ID: F_RunID, Name: "run_id 执行实例 ID", Required: false, Guards: []string{"attempt"},
		MissingEffect: "重跑产生新执行实例 ID，含 run_id 的键在重跑通道全部失配（90/90 重复）。"},
	{ID: F_WriteBatch, Name: "write_batch 回写批次号", Required: false, Guards: []string{"write-attempt"},
		MissingEffect: "每次写回动作生成新批次号，进入键后重跑与迁移重试均失配。"},
	{ID: F_SourceEnv, Name: "source_env 来源环境", Required: false, Guards: []string{"environment"},
		MissingEffect: "迁移跨环境（prod→prod-new）时该值变化，含环境的键只覆盖重跑、不覆盖迁移。"},
	{ID: F_WrittenAt, Name: "written_at 写入时间戳", Required: false, Guards: []string{"clock"},
		MissingEffect: "时间戳每次写入都不同，是时间型幂等键必然失效的根源。"},
}

// BizKey 是一条步骤结果的完整业务身份。五个组件全部必填且在两条通道中稳定。
type BizKey struct {
	Tenant string
	Job    string
	Batch  string
	Step   string
	Entity string
}

// String 返回规范编码 gotask-wb:<tenant>:<job>:<batch>:<step>:<entity>。
// 编码是纯函数：相同五元组在任意进程、任意重跑、任意迁移下得到同一字符串。
func (k BizKey) String() string {
	return KeyPrefix + KeySep +
		k.Tenant + KeySep + k.Job + KeySep + k.Batch + KeySep + k.Step + KeySep + k.Entity
}

// Valid 报告五个组件是否满足非空与字符集约束。
func (k BizKey) Valid() bool {
	return validComponent(k.Tenant) && validComponent(k.Job) &&
		validComponent(k.Batch) && validComponent(k.Step) && validComponent(k.Entity)
}

func validComponent(s string) bool {
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, KeySep+"/ \t\r\n") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// NewBizKey 构造业务键并校验。
func NewBizKey(tenant, job, batch, step, entity string) (BizKey, error) {
	k := BizKey{Tenant: tenant, Job: job, Batch: batch, Step: step, Entity: entity}
	if !k.Valid() {
		return BizKey{}, fmt.Errorf("%w: %q", ErrInvalidKey, k.String())
	}
	return k, nil
}

// MustBizKey 构造业务键，非法时 panic；仅用于已知合法的常量/测试场景。
func MustBizKey(tenant, job, batch, step, entity string) BizKey {
	k, err := NewBizKey(tenant, job, batch, step, entity)
	if err != nil {
		panic(err)
	}
	return k
}

// Spec 是一个候选键的字段投影（消融实验用）：按给定字段集合从记录中取值编码。
// 固定字段顺序取自 KeyFields/技术字段目录，保证同一 Spec 下编码无歧义。
type Spec struct {
	Name   string    // 方案名
	Fields []FieldID // 参与键的字段；空表示非法
}

// FullSpec 是题面要求的完整业务键。
func FullSpec() Spec {
	return Spec{Name: "full-biz-key(5)", Fields: append([]FieldID(nil), KeyFields...)}
}

// DropSpec 返回从完整业务键中去掉某个字段后的消融键。
func DropSpec(drop FieldID) Spec {
	fs := make([]FieldID, 0, len(KeyFields)-1)
	for _, f := range KeyFields {
		if f != drop {
			fs = append(fs, f)
		}
	}
	return Spec{Name: "drop-" + string(drop), Fields: fs}
}

// KeyOf 按 Spec 从记录取值并编码为候选键字符串。
// 注意：Spec 可以包含技术字段（对照实验需要）；真实写回只允许使用 FullSpec。
func (s Spec) KeyOf(r Record) string {
	parts := make([]string, 0, len(s.Fields))
	for _, f := range s.Fields {
		parts = append(parts, r.Field(f))
	}
	return KeyPrefix + KeySep + s.Name + KeySep + strings.Join(parts, KeySep)
}

// Covers 报告该 Spec 是否包含全部五个必含业务字段。
func (s Spec) Covers() bool {
	have := map[FieldID]bool{}
	for _, f := range s.Fields {
		have[f] = true
	}
	for _, f := range KeyFields {
		if !have[f] {
			return false
		}
	}
	return true
}
