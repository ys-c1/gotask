// Package approval 实现批量变更审批的“逐条规则 + 逐条约事务 + 逐条独立回滚”。
//
// 安全模型（对应本次复核结论）：
//
//   - 批次入口只校验一次操作人权限（能不能发起批量审批）。权限是“进门资格”，
//     不替代任何一条变更的策略校验。
//   - 批次内每条 Change 的一组策略字段（见 FieldSet）必须独立跑完规则引擎；
//     任一条命中阻断规则，该条不得通过，与同批其他条目无关。
//   - 每条审批是独立事务边界：规则不过则不开事务、直接阻断；
//     落库/应用效果中途失败则用 undo 栈只回滚这一条；批次继续处理其余条目。
//   - 已通过条目只能按 Change.ID 独立补偿回滚（RollbackItem / RollbackItems），
//     不存在“整批撤销”——整批回滚会把已经合规通过的条目一起撤掉，被明令禁止。
//
// ApproveBatchLegacyPermissionOnly 是被否决的旧“批量版”（只查权限、整批放行），
// 仅保留为对照反例与回归基准，禁止用于真实审批。
package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gotask/internal/audit"
)

// FieldSetVersion 是“必须逐条校验字段集合 + 规则”的策略版本，审计与报告引用它。
const FieldSetVersion = "per-item-fields-v1"

// LargeAmountThreshold 是大额变更阈值（单位：元），超过则强制双人复核与回滚方案。
const LargeAmountThreshold int64 = 1_000_000

// 审批记录状态。
const (
	StatusApproved   = "approved"    // 规则通过且该条事务已提交
	StatusBlocked    = "blocked"     // 命中逐条规则，被阻断（未发生业务变更）
	StatusFailed     = "failed"      // 规则通过但事务执行失败，该条已回滚
	StatusRolledBack = "rolled_back" // 已通过条目被按条独立补偿回滚
)

// 审计 action 名，测试与报告按这些名字取证。
const (
	AuditPermissionOK     = "batch.permission_ok"
	AuditPermissionDenied = "batch.permission_denied"
	AuditBatchCompleted   = "batch.completed"
	AuditItemApproved     = "item.approved"
	AuditItemBlocked      = "item.blocked"
	AuditItemFailed       = "item.failed"
	AuditItemRolledBack   = "item.rolled_back"
	// AuditItemApprovedLegacy 是旧反例路径的放行事件，detail 中显式标记规则跳过。
	AuditItemApprovedLegacy = "item.approved_legacy"
)

// 领域错误。
var (
	ErrNoPermission  = errors.New("操作人无批量审批权限")
	ErrNotFound      = errors.New("审批记录不存在")
	ErrNotApproved   = errors.New("仅 approved 状态的记录可回滚")
	ErrAlreadyRolled = errors.New("该条已回滚，不能重复回滚")
)

// RiskLevel 是变更风险等级。
type RiskLevel string

const (
	RiskLow      RiskLevel = "low"
	RiskMedium   RiskLevel = "medium"
	RiskHigh     RiskLevel = "high"
	RiskCritical RiskLevel = "critical"
)

// DataClass 是数据分级。
type DataClass string

const (
	DataPublic       DataClass = "public"
	DataInternal     DataClass = "internal"
	DataConfidential DataClass = "confidential"
	DataSecret       DataClass = "secret"
)

// Change 是一条待审批变更。其字段即 FieldSet 中“必须逐条校验”的载体。
type Change struct {
	ID             string    `json:"id"`             // 变更单号，批次内唯一
	Title          string    `json:"title"`          // 变更标题/摘要
	Type           string    `json:"type"`           // code|config|schema|data|infra
	Risk           RiskLevel `json:"risk"`           // 风险等级
	Amount         int64     `json:"amount"`         // 影响金额（元）/变更量级
	DataClass      DataClass `json:"dataClass"`      // 数据分级
	Env            string    `json:"env"`            // 目标环境 dev|staging|prod
	Owner          string    `json:"owner"`          // 申请人（问责到人）
	SecondReviewer string    `json:"secondReviewer"` // 第二复核人（双人控制）
	RollbackPlan   string    `json:"rollbackPlan"`   // 回滚方案
	InWindow       bool      `json:"inWindow"`       // 是否在批准的变更窗口内
	Backup         bool      `json:"backup"`         // 变更前是否已备份
	Confirmed      bool      `json:"confirmed"`      // 申请人是否已确认风险
	ContentHash    string    `json:"contentHash"`    // 内容指纹（防篡改）
}

// Canonical 输出参与指纹计算的规范化内容（不含 ContentHash 自身）。
func (c Change) Canonical() string {
	type payload struct {
		ID             string
		Title          string
		Type           string
		Risk           string
		Amount         int64
		DataClass      string
		Env            string
		Owner          string
		SecondReviewer string
		RollbackPlan   string
		InWindow       bool
		Backup         bool
		Confirmed      bool
	}
	b, _ := json.Marshal(payload{
		ID: c.ID, Title: c.Title, Type: c.Type, Risk: string(c.Risk),
		Amount: c.Amount, DataClass: string(c.DataClass), Env: c.Env, Owner: c.Owner,
		SecondReviewer: c.SecondReviewer, RollbackPlan: c.RollbackPlan,
		InWindow: c.InWindow, Backup: c.Backup, Confirmed: c.Confirmed,
	})
	return string(b)
}

// Hash 返回变更内容的 sha256 指纹（十六进制）。
func (c Change) Hash() string {
	sum := sha256.Sum256([]byte(c.Canonical()))
	return hex.EncodeToString(sum[:])
}

// FieldSpec 描述一个必须逐条校验的字段。
type FieldSpec struct {
	Name   string   // Change 字段名
	Label  string   // 中文名
	Policy string   // 为什么该字段不能只在批次层查权限、必须逐条校验
	Rules  []string // 覆盖该字段的规则码
}

// FieldSet 是本系统定出的“批量审批必须逐条校验的字段集合”（策略版本 v1）。
//
// 注意：Operator.Role / Operator.Scopes 属于批次入口的权限字段，
// 只在发起批量时校验一次，不在此集合内——权限通过永远不能豁免下列任一字段规则。
var FieldSet = []FieldSpec{
	{Name: "ID", Label: "变更单号", Policy: "无单号或批次内重复会让审计与回滚无法定位到条，必须逐条存在且唯一。", Rules: []string{"R01_ID_PRESENT", "R02_ID_FORMAT", "R03_ID_DUPLICATE"}},
	{Name: "Title", Label: "变更标题/摘要", Policy: "标题为空说明变更内容不可辨认，审批人无法判断对象，必须逐条非空。", Rules: []string{"R04_TITLE_PRESENT"}},
	{Name: "Type", Label: "变更类型", Policy: "类型决定适用策略（schema/data 走备份与回滚强控），非法枚举必须逐条拦截。", Rules: []string{"R05_TYPE_ENUM"}},
	{Name: "Risk", Label: "风险等级", Policy: "风险等级驱动双人复核/回滚/确认等强规则；五条高风险漏审正源于此字段未被逐条评估。", Rules: []string{"R06_RISK_ENUM", "R10_HIGH_RISK_DUAL_REVIEW", "R11_HIGH_RISK_ROLLBACK", "R12_HIGH_RISK_CONFIRMED"}},
	{Name: "Amount", Label: "影响金额/量级", Policy: "大额变更影响面大，超过阈值必须逐条强制双人与回滚方案。", Rules: []string{"R16_LARGE_AMOUNT_CONTROL"}},
	{Name: "DataClass", Label: "数据分级", Policy: "secret/confidential 数据泄露后果不同，敏感级必须逐条触发额外控制。", Rules: []string{"R07_DATACLASS_ENUM", "R15_SECRET_DATA_DUAL"}},
	{Name: "Env", Label: "目标环境", Policy: "生产与测试环境策略不同；生产变更必须逐条校验窗口与备份。", Rules: []string{"R08_ENV_ENUM", "R13_PROD_IN_WINDOW", "R14_PROD_STRUCTURE_BACKUP"}},
	{Name: "Owner", Label: "申请人", Policy: "每条变更必须能问责到具体申请人，空 Owner 不得进入审批。", Rules: []string{"R09_OWNER_PRESENT"}},
	{Name: "SecondReviewer", Label: "第二复核人", Policy: "高风险/秘密数据/大额必须双人控制；批量权限校验完全看不到这个字段。", Rules: []string{"R10_HIGH_RISK_DUAL_REVIEW", "R15_SECRET_DATA_DUAL", "R16_LARGE_AMOUNT_CONTROL"}},
	{Name: "RollbackPlan", Label: "回滚方案", Policy: "高风险与生产结构变更必须事先具备回滚方案，否则出故障无法按条撤回。", Rules: []string{"R11_HIGH_RISK_ROLLBACK", "R14_PROD_STRUCTURE_BACKUP", "R16_LARGE_AMOUNT_CONTROL"}},
	{Name: "InWindow", Label: "变更窗口标记", Policy: "生产变更只能在批准窗口内执行，窗口外必须逐条拦截。", Rules: []string{"R13_PROD_IN_WINDOW"}},
	{Name: "Backup", Label: "备份完成标记", Policy: "生产 schema/data 变更前必须备份，必须逐条核验而非批次假设。", Rules: []string{"R14_PROD_STRUCTURE_BACKUP"}},
	{Name: "Confirmed", Label: "风险确认标记", Policy: "高风险变更需申请人逐条确认已知悉风险，不能由批量操作人代确认。", Rules: []string{"R12_HIGH_RISK_CONFIRMED"}},
	{Name: "ContentHash", Label: "内容指纹", Policy: "指纹重算不一致说明内容在提交后被篡改，必须逐条做完整性校验。", Rules: []string{"R17_HASH_INTEGRITY"}},
}

// MandatoryFieldNames 返回必须逐条校验的字段名集合（副本）。
func MandatoryFieldNames() []string {
	names := make([]string, 0, len(FieldSet))
	for _, f := range FieldSet {
		names = append(names, f.Name)
	}
	return names
}

// Violation 是一条规则命中。
type Violation struct {
	Code     string `json:"code"`
	Field    string `json:"field"`
	Message  string `json:"message"`
	Severity string `json:"severity"` // 目前全部为 block
}

func block(code, field, msg string) *Violation {
	return &Violation{Code: code, Field: field, Message: msg, Severity: "block"}
}

// Rule 是一条逐条规则：Check 返回 nil 表示通过，否则返回违规。
type Rule struct {
	Code  string
	Field string
	Desc  string
	Check func(c Change) *Violation
}

// RuleSet 是有序规则集合。
type RuleSet struct {
	Version string
	Rules   []Rule
}

var validTypes = map[string]bool{
	"code": true, "config": true, "schema": true, "data": true, "infra": true,
}
var validRisks = map[RiskLevel]bool{
	RiskLow: true, RiskMedium: true, RiskHigh: true, RiskCritical: true,
}
var validDataClasses = map[DataClass]bool{
	DataPublic: true, DataInternal: true, DataConfidential: true, DataSecret: true,
}
var validEnvs = map[string]bool{"dev": true, "staging": true, "prod": true}

func isHighRisk(r RiskLevel) bool { return r == RiskHigh || r == RiskCritical }

// DefaultRuleSet 返回策略 v1 的逐条规则集。
func DefaultRuleSet() *RuleSet {
	return &RuleSet{Version: FieldSetVersion, Rules: []Rule{
		{Code: "R01_ID_PRESENT", Field: "ID", Desc: "变更单号非空", Check: func(c Change) *Violation {
			if strings.TrimSpace(c.ID) == "" {
				return block("R01_ID_PRESENT", "ID", "变更单号为空")
			}
			return nil
		}},
		{Code: "R02_ID_FORMAT", Field: "ID", Desc: "单号格式合法（无空白、长度≤64）", Check: func(c Change) *Violation {
			if c.ID == "" {
				return nil // 空值由 R01 负责
			}
			if len(c.ID) > 64 || strings.ContainsAny(c.ID, " \t\r\n") {
				return block("R02_ID_FORMAT", "ID", "变更单号格式非法："+c.ID)
			}
			return nil
		}},
		{Code: "R04_TITLE_PRESENT", Field: "Title", Desc: "标题非空", Check: func(c Change) *Violation {
			if strings.TrimSpace(c.Title) == "" {
				return block("R04_TITLE_PRESENT", "Title", "变更标题为空，无法辨认变更内容")
			}
			return nil
		}},
		{Code: "R05_TYPE_ENUM", Field: "Type", Desc: "变更类型在枚举内", Check: func(c Change) *Violation {
			if !validTypes[c.Type] {
				return block("R05_TYPE_ENUM", "Type", "非法变更类型："+c.Type)
			}
			return nil
		}},
		{Code: "R06_RISK_ENUM", Field: "Risk", Desc: "风险等级在枚举内", Check: func(c Change) *Violation {
			if !validRisks[c.Risk] {
				return block("R06_RISK_ENUM", "Risk", "非法风险等级："+string(c.Risk))
			}
			return nil
		}},
		{Code: "R07_DATACLASS_ENUM", Field: "DataClass", Desc: "数据分级在枚举内", Check: func(c Change) *Violation {
			if !validDataClasses[c.DataClass] {
				return block("R07_DATACLASS_ENUM", "DataClass", "非法数据分级："+string(c.DataClass))
			}
			return nil
		}},
		{Code: "R08_ENV_ENUM", Field: "Env", Desc: "目标环境在枚举内", Check: func(c Change) *Violation {
			if !validEnvs[c.Env] {
				return block("R08_ENV_ENUM", "Env", "非法目标环境："+c.Env)
			}
			return nil
		}},
		{Code: "R09_OWNER_PRESENT", Field: "Owner", Desc: "申请人非空", Check: func(c Change) *Violation {
			if strings.TrimSpace(c.Owner) == "" {
				return block("R09_OWNER_PRESENT", "Owner", "申请人为空，责任无法追溯")
			}
			return nil
		}},
		{Code: "R17_HASH_INTEGRITY", Field: "ContentHash", Desc: "内容指纹存在且与重算值一致", Check: func(c Change) *Violation {
			if c.ContentHash == "" {
				return block("R17_HASH_INTEGRITY", "ContentHash", "缺少内容指纹")
			}
			sum, err := hex.DecodeString(c.ContentHash)
			if err != nil || len(sum) != sha256.Size {
				return block("R17_HASH_INTEGRITY", "ContentHash", "内容指纹不是合法 sha256 hex")
			}
			if c.ContentHash != c.Hash() {
				return block("R17_HASH_INTEGRITY", "ContentHash", "内容指纹重算不一致，变更内容可能被篡改")
			}
			return nil
		}},
		{Code: "R10_HIGH_RISK_DUAL_REVIEW", Field: "SecondReviewer", Desc: "高风险必须有第二复核人", Check: func(c Change) *Violation {
			if isHighRisk(c.Risk) && strings.TrimSpace(c.SecondReviewer) == "" {
				return block("R10_HIGH_RISK_DUAL_REVIEW", "SecondReviewer",
					fmt.Sprintf("%s 风险变更必须双人复核，但 SecondReviewer 为空", c.Risk))
			}
			return nil
		}},
		{Code: "R11_HIGH_RISK_ROLLBACK", Field: "RollbackPlan", Desc: "高风险必须有回滚方案", Check: func(c Change) *Violation {
			if isHighRisk(c.Risk) && strings.TrimSpace(c.RollbackPlan) == "" {
				return block("R11_HIGH_RISK_ROLLBACK", "RollbackPlan",
					fmt.Sprintf("%s 风险变更必须附回滚方案，但 RollbackPlan 为空", c.Risk))
			}
			return nil
		}},
		{Code: "R12_HIGH_RISK_CONFIRMED", Field: "Confirmed", Desc: "高风险必须经申请人风险确认", Check: func(c Change) *Violation {
			if isHighRisk(c.Risk) && !c.Confirmed {
				return block("R12_HIGH_RISK_CONFIRMED", "Confirmed", "高风险变更缺少申请人风险确认")
			}
			return nil
		}},
		{Code: "R13_PROD_IN_WINDOW", Field: "InWindow", Desc: "生产变更必须在变更窗口内", Check: func(c Change) *Violation {
			if c.Env == "prod" && !c.InWindow {
				return block("R13_PROD_IN_WINDOW", "InWindow", "生产变更不在批准的变更窗口内")
			}
			return nil
		}},
		{Code: "R14_PROD_STRUCTURE_BACKUP", Field: "Backup", Desc: "生产 schema/data 变更必须备份且有回滚方案", Check: func(c Change) *Violation {
			if c.Env == "prod" && (c.Type == "schema" || c.Type == "data") &&
				(!c.Backup || strings.TrimSpace(c.RollbackPlan) == "") {
				return block("R14_PROD_STRUCTURE_BACKUP", "Backup",
					"生产 "+c.Type+" 变更必须已备份且具备回滚方案（Backup/RollbackPlan 缺失）")
			}
			return nil
		}},
		{Code: "R15_SECRET_DATA_DUAL", Field: "DataClass", Desc: "secret 数据变更必须双人复核", Check: func(c Change) *Violation {
			if c.DataClass == DataSecret && strings.TrimSpace(c.SecondReviewer) == "" {
				return block("R15_SECRET_DATA_DUAL", "SecondReviewer", "secret 级数据变更必须有第二复核人")
			}
			return nil
		}},
		{Code: "R16_LARGE_AMOUNT_CONTROL", Field: "Amount", Desc: "大额变更必须双人复核且有回滚方案", Check: func(c Change) *Violation {
			if c.Amount > LargeAmountThreshold &&
				(strings.TrimSpace(c.SecondReviewer) == "" || strings.TrimSpace(c.RollbackPlan) == "") {
				return block("R16_LARGE_AMOUNT_CONTROL", "Amount",
					fmt.Sprintf("影响金额 %d 超过阈值 %d，必须具备第二复核人与回滚方案", c.Amount, LargeAmountThreshold))
			}
			return nil
		}},
	},
	}
}

// Check 对单条变更跑全部规则，返回全部命中违规（可能多条）。
func (rs *RuleSet) Check(c Change) []Violation {
	var vs []Violation
	for _, r := range rs.Rules {
		if v := r.Check(c); v != nil {
			vs = append(vs, *v)
		}
	}
	return vs
}

// ItemCheck 是一条变更的逐条校验结果。
type ItemCheck struct {
	Change     Change      `json:"change"`
	Violations []Violation `json:"violations"`
}

// ValidateAll 逐条跑规则，并在批次内做 ID 唯一性检查（R03）。
func (rs *RuleSet) ValidateAll(changes []Change) []ItemCheck {
	out := make([]ItemCheck, len(changes))
	seen := make(map[string]int, len(changes))
	for i, c := range changes {
		vs := rs.Check(c)
		if c.ID != "" {
			if first, ok := seen[c.ID]; ok {
				vs = append(vs, Violation{
					Code: "R03_ID_DUPLICATE", Field: "ID", Severity: "block",
					Message: fmt.Sprintf("变更单号 %s 在批次内重复（首次出现在第 %d 条）", c.ID, first+1),
				})
			} else {
				seen[c.ID] = i
			}
		}
		out[i] = ItemCheck{Change: c, Violations: vs}
	}
	return out
}

// Leak 是“规则本应拦截、却已被放行”的漏检条目（对照测量用独立 oracle）。
type Leak struct {
	ID         string      `json:"id"`
	Risk       RiskLevel   `json:"risk"`
	HighRisk   bool        `json:"highRisk"`
	Violations []Violation `json:"violations"`
}

// ScanLeaks 对所有 approved 记录重跑规则，找出漏检。
func (rs *RuleSet) ScanLeaks(records []*Record) []Leak {
	var leaks []Leak
	for _, rec := range records {
		if rec == nil || rec.Status != StatusApproved {
			continue
		}
		vs := rs.Check(rec.Change)
		if len(vs) > 0 {
			leaks = append(leaks, Leak{
				ID: rec.Change.ID, Risk: rec.Change.Risk,
				HighRisk: isHighRisk(rec.Change.Risk), Violations: vs,
			})
		}
	}
	return leaks
}

// Operator 是批量操作人；其权限只在批次入口校验一次。
type Operator struct {
	ID     string   `json:"id"`
	Role   string   `json:"role"`
	Scopes []string `json:"scopes"`
}

// PermissionChecker 是批次入口权限校验器。
type PermissionChecker interface {
	CheckBatchOperator(op Operator) error
}

// RolePermission 按角色放行批量审批（默认 approver/admin）。
type RolePermission struct {
	Roles map[string]bool
}

// NewRolePermission 建角色权限器；不传角色时默认 approver、admin。
func NewRolePermission(roles ...string) *RolePermission {
	if len(roles) == 0 {
		roles = []string{"approver", "admin"}
	}
	m := make(map[string]bool, len(roles))
	for _, r := range roles {
		m[r] = true
	}
	return &RolePermission{Roles: m}
}

// CheckBatchOperator 实现 PermissionChecker。
func (p *RolePermission) CheckBatchOperator(op Operator) error {
	if p.Roles[op.Role] {
		return nil
	}
	return fmt.Errorf("%w: operator=%s role=%q", ErrNoPermission, op.ID, op.Role)
}

// Record 是一条变更的审批记录（含状态与留痕）。
type Record struct {
	BatchID        string      `json:"batchId"`
	Change         Change      `json:"change"`
	Status         string      `json:"status"`
	Operator       Operator    `json:"operator"`
	DecidedAt      int64       `json:"decidedAt"`
	RolledBackAt   int64       `json:"rolledBackAt,omitempty"`
	RollbackReason string      `json:"rollbackReason,omitempty"`
	Violations     []Violation `json:"violations,omitempty"`
}

// Store 是内存记录与已应用效果存储；生产中对应审批表 + 下游效果表。
type Store struct {
	mu      sync.Mutex
	records map[string]*Record
	effects map[string]string
}

// NewStore 建空存储。
func NewStore() *Store {
	return &Store{records: map[string]*Record{}, effects: map[string]string{}}
}

// Save  upsert 一条记录（保存指针，调用方持有同一指针可读到状态变更）。
func (s *Store) Save(r *Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[r.Change.ID] = r
}

// Get 按变更单号取记录。
func (s *Store) Get(id string) (*Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[id]
	return r, ok
}

// Delete 删除记录（事务回滚用）。
func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, id)
}

// All 返回全部记录副本（按 ID 排序由调用方需要时处理）。
func (s *Store) All() []*Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Record, 0, len(s.records))
	for _, r := range s.records {
		out = append(out, r)
	}
	return out
}

// ApprovedRecords 返回所有 approved 记录。
func (s *Store) ApprovedRecords() []*Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*Record
	for _, r := range s.records {
		if r.Status == StatusApproved {
			out = append(out, r)
		}
	}
	return out
}

// CountByStatus 返回各状态记录数。
func (s *Store) CountByStatus() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]int{}
	for _, r := range s.records {
		m[r.Status]++
	}
	return m
}

// ApplyEffect 记录一条已应用的下游效果。
func (s *Store) ApplyEffect(id, effect string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effects[id] = effect
	return nil
}

// Effect 取某条的已应用效果。
func (s *Store) Effect(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.effects[id]
	return e, ok
}

// RemoveEffect 撤销一条下游效果（按条回滚的补偿动作）。
func (s *Store) RemoveEffect(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.effects, id)
}

// MarkRolledBack 把一条 approved 记录流转为 rolled_back。
func (s *Store) MarkRolledBack(id string, at int64, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[id]
	if !ok {
		return ErrNotFound
	}
	if r.Status != StatusApproved {
		return fmt.Errorf("%w: item=%s status=%s", ErrNotApproved, id, r.Status)
	}
	r.Status = StatusRolledBack
	r.RolledBackAt = at
	r.RollbackReason = reason
	return nil
}

// Tx 是单条变更的事务边界：业务变更按登记顺序挂补偿，失败逆序撤销。
// 批次中每条变更各开一个 Tx，绝不为整批开一个共享事务。
type Tx struct {
	undos []func()
}

// AddUndo 登记一个补偿动作（与已发生的业务变更一一对应）。
func (t *Tx) AddUndo(fn func()) { t.undos = append(t.undos, fn) }

// Rollback 逆序执行全部补偿；只影响本 Tx 覆盖的那一条。
func (t *Tx) Rollback() {
	for i := len(t.undos) - 1; i >= 0; i-- {
		if t.undos[i] != nil {
			t.undos[i]()
		}
	}
	t.undos = nil
}

// Commit 提交并丢弃补偿栈。
func (t *Tx) Commit() { t.undos = nil }

// BatchRequest 是一次批量审批请求。
type BatchRequest struct {
	BatchID  string
	Operator Operator
	Changes  []Change
}

// ItemResult 是批次中一条的结果。
type ItemResult struct {
	ID         string      `json:"id"`
	Status     string      `json:"status"` // approved|blocked|failed|rolled_back|rollback_failed
	Violations []Violation `json:"violations,omitempty"`
	Error      string      `json:"error,omitempty"`
	ElapsedUS  int64       `json:"elapsedUS"`
}

// BatchResult 是一次批量审批的汇总。
type BatchResult struct {
	BatchID   string       `json:"batchId"`
	Operator  string       `json:"operator"`
	Total     int          `json:"total"`
	Approved  int          `json:"approved"`
	Blocked   int          `json:"blocked"`
	Failed    int          `json:"failed"`
	ElapsedMS float64      `json:"elapsedMS"`
	Results   []ItemResult `json:"results"`
	AuditSeq  uint64       `json:"auditSeq"`
}

// Options 构造 Service 的依赖；零值可用（全部给安全默认）。
type Options struct {
	Permission PermissionChecker
	Rules      *RuleSet
	Audit      *audit.Log
	Store      *Store
	// Apply 把规则通过的变更落到目标系统；nil 时写入内存效果存储。
	Apply func(c Change) error
	Clock func() int64
}

// Service 是批量审批服务。
type Service struct {
	perm  PermissionChecker
	rules *RuleSet
	audit *audit.Log
	store *Store
	apply func(Change) error
	clock func() int64
	mu    sync.Mutex // 串行化批次与按条回滚，保证单条事务边界清晰
}

// New 建服务。
func New(opts Options) *Service {
	st := opts.Store
	if st == nil {
		st = NewStore()
	}
	al := opts.Audit
	if al == nil {
		al = audit.New()
	}
	rs := opts.Rules
	if rs == nil {
		rs = DefaultRuleSet()
	}
	perm := opts.Permission
	if perm == nil {
		perm = NewRolePermission()
	}
	clock := opts.Clock
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	apply := opts.Apply
	if apply == nil {
		apply = func(c Change) error {
			return st.ApplyEffect(c.ID, "applied:"+c.Type)
		}
	}
	return &Service{perm: perm, rules: rs, audit: al, store: st, apply: apply, clock: clock}
}

// Store 暴露存储（对照测量与演示用）。
func (s *Service) Store() *Store { return s.store }

// Audit 暴露审计日志（链校验与取证用）。
func (s *Service) Audit() *audit.Log { return s.audit }

// Rules 返回规则集。
func (s *Service) Rules() *RuleSet { return s.rules }

// ApproveBatch 是正确的“逐条版”批量审批：
// 入口一次权限校验 → 每条独立跑 FieldSet 规则 → 每条独立事务提交/回滚 → 部分失败不影响其他条。
func (s *Service) ApproveBatch(req BatchRequest) (*BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.perm.CheckBatchOperator(req.Operator); err != nil {
		s.audit.Append(req.Operator.ID, AuditPermissionDenied, req.BatchID, err.Error())
		return nil, err
	}
	batchID := req.BatchID
	if batchID == "" {
		batchID = fmt.Sprintf("BATCH-%d", s.clock())
	}
	s.audit.Append(req.Operator.ID, AuditPermissionOK, batchID,
		fmt.Sprintf("total=%d role=%s rules=%s", len(req.Changes), req.Operator.Role, s.rules.Version))

	start := time.Now()
	res := &BatchResult{BatchID: batchID, Operator: req.Operator.ID, Total: len(req.Changes)}

	// 逐条规则（含批次内 ID 唯一性）。
	checks := s.rules.ValidateAll(req.Changes)
	for _, chk := range checks {
		ir := s.approveOne(batchID, req.Operator, chk.Change, chk.Violations)
		res.Results = append(res.Results, ir)
		switch ir.Status {
		case StatusApproved:
			res.Approved++
		case StatusBlocked:
			res.Blocked++
		case StatusFailed:
			res.Failed++
		}
	}

	res.ElapsedMS = float64(time.Since(start).Microseconds()) / 1000.0
	res.AuditSeq = uint64(s.audit.Len())
	s.audit.Append(req.Operator.ID, AuditBatchCompleted, batchID,
		fmt.Sprintf("approved=%d blocked=%d failed=%d rules=%s", res.Approved, res.Blocked, res.Failed, s.rules.Version))
	return res, nil
}

// approveOne 处理单条：规则已在外部跑完；本函数保证该条的事务边界与留痕。
func (s *Service) approveOne(batchID string, op Operator, c Change, vs []Violation) ItemResult {
	t0 := time.Now()
	ir := ItemResult{ID: c.ID}
	defer func() { ir.ElapsedUS = time.Since(t0).Microseconds() }()

	if len(vs) > 0 {
		// 规则不过：不开启业务事务，只落 blocked 记录与审计。
		ir.Status = StatusBlocked
		ir.Violations = vs
		s.store.Save(&Record{
			BatchID: batchID, Change: c, Status: StatusBlocked, Operator: op,
			DecidedAt: s.clock(), Violations: vs,
		})
		s.audit.Append(op.ID, AuditItemBlocked, c.ID, violationsDetail(vs))
		return ir
	}

	// 规则通过 → 该条独立事务。
	tx := &Tx{}
	rec := &Record{
		BatchID: batchID, Change: c, Status: StatusApproved, Operator: op, DecidedAt: s.clock(),
	}
	prev, existed := s.store.Get(c.ID)
	// 变更 1：登记 approved 记录；补偿是恢复旧记录或删除。
	tx.AddUndo(func() {
		if existed {
			s.store.Save(prev)
		} else {
			s.store.Delete(c.ID)
		}
	})
	s.store.Save(rec)

	// 变更 2：应用到目标系统；补偿是撤销该条效果。
	tx.AddUndo(func() { s.store.RemoveEffect(c.ID) })
	if err := s.apply(c); err != nil {
		tx.Rollback() // 只回滚这一条；批次循环继续处理后续条目
		ir.Status = StatusFailed
		ir.Error = err.Error()
		s.audit.Append(op.ID, AuditItemFailed, c.ID, "apply_error="+err.Error())
		return ir
	}
	tx.Commit()

	s.audit.Append(op.ID, AuditItemApproved, c.ID,
		fmt.Sprintf("rules=%s violations=0 risk=%s env=%s", s.rules.Version, c.Risk, c.Env))
	ir.Status = StatusApproved
	return ir
}

// ApproveBatchLegacyPermissionOnly 是被否决的旧“批量版”反例：
// 只做一次批次权限校验，随后对全部变更直接置 approved 并应用效果，
// 不跑 RuleSet、不做字段逐条校验、不登记逐条事务补偿。
//
// Deprecated: 这是本次安全复核认定的绕过模式（200 条中 36 条违规被放行、
// 含 5 条高风险）。仅用于 RunComparison 对照、漏检回归与 benchmark，
// 任何真实审批路径必须使用 ApproveBatch。
func (s *Service) ApproveBatchLegacyPermissionOnly(req BatchRequest) (*BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.perm.CheckBatchOperator(req.Operator); err != nil {
		s.audit.Append(req.Operator.ID, AuditPermissionDenied, req.BatchID, err.Error())
		return nil, err
	}
	batchID := req.BatchID
	if batchID == "" {
		batchID = fmt.Sprintf("LEGACY-BATCH-%d", s.clock())
	}
	s.audit.Append(req.Operator.ID, AuditPermissionOK, batchID,
		fmt.Sprintf("total=%d role=%s mode=permission-only", len(req.Changes), req.Operator.Role))

	start := time.Now()
	res := &BatchResult{BatchID: batchID, Operator: req.Operator.ID, Total: len(req.Changes)}
	for _, c := range req.Changes {
		// 旧逻辑：权限过了就整批放行，规则引擎根本不被调用。
		rec := &Record{
			BatchID: batchID, Change: c, Status: StatusApproved, Operator: req.Operator, DecidedAt: s.clock(),
		}
		s.store.Save(rec)
		_ = s.store.ApplyEffect(c.ID, "applied:legacy:"+c.Type)
		s.audit.Append(req.Operator.ID, AuditItemApprovedLegacy, c.ID, "rule_check=skipped mode=permission-only")
		res.Results = append(res.Results, ItemResult{ID: c.ID, Status: StatusApproved})
		res.Approved++
	}
	res.ElapsedMS = float64(time.Since(start).Microseconds()) / 1000.0
	res.AuditSeq = uint64(s.audit.Len())
	s.audit.Append(req.Operator.ID, AuditBatchCompleted, batchID,
		fmt.Sprintf("approved=%d blocked=0 failed=0 mode=permission-only", res.Approved))
	return res, nil
}

// RollbackItem 按变更单号独立回滚一条已通过审批：
// 撤销该条下游效果 + 状态流转 approved→rolled_back + 审计留痕。
// 不触碰同批次任何其他条目；重复回滚、回滚阻断/失败/不存在的条目分别返回明确错误。
func (s *Service) RollbackItem(id, reason string) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.store.Get(id)
	if !ok {
		s.audit.Append("system", AuditItemRolledBack, id, "error="+ErrNotFound.Error())
		return nil, ErrNotFound
	}
	switch rec.Status {
	case StatusRolledBack:
		return rec, fmt.Errorf("%w: item=%s", ErrAlreadyRolled, id)
	case StatusApproved:
		// 该条自己的补偿边界：先撤效果，再改状态；任一步失败都不留半成品状态。
		s.store.RemoveEffect(id)
		if err := s.store.MarkRolledBack(id, s.clock(), reason); err != nil {
			return rec, err
		}
		s.audit.Append(rec.Operator.ID, AuditItemRolledBack, id, "reason="+reason)
		rec, _ = s.store.Get(id)
		return rec, nil
	default:
		return rec, fmt.Errorf("%w: item=%s status=%s", ErrNotApproved, id, rec.Status)
	}
}

// RollbackItems 对一批 ID 逐条独立回滚：每条各走各的事务边界，
// 一条失败（不存在/状态不对/已回滚）只记录该条结果，不影响其他条。
// 这与“整批一起撤”有本质区别：本方法没有、也不允许有整批共享回滚事务。
func (s *Service) RollbackItems(ids []string, reason string) []ItemResult {
	out := make([]ItemResult, 0, len(ids))
	for _, id := range ids {
		t0 := time.Now()
		ir := ItemResult{ID: id}
		_, err := s.RollbackItem(id, reason)
		ir.ElapsedUS = time.Since(t0).Microseconds()
		if err != nil {
			ir.Status = "rollback_failed"
			ir.Error = err.Error()
		} else {
			ir.Status = StatusRolledBack
		}
		out = append(out, ir)
	}
	return out
}

func violationsDetail(vs []Violation) string {
	parts := make([]string, 0, len(vs))
	for _, v := range vs {
		parts = append(parts, v.Code+"@"+v.Field+":"+v.Message)
	}
	return strings.Join(parts, "; ")
}
