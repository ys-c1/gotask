package queue

import (
	"encoding/json"
	"fmt"
	"time"
)

// MessageResult 是单条消息的查验记录（同时落 results.jsonl）。
type MessageResult struct {
	Index int    `json:"index"`
	ID    string `json:"id"`
	// BornVersion 消息出生版本：1=旧版无标记，2=新版双版本。
	BornVersion int `json:"born_version"`
	// NaiveOK 事故时上线的严格入口（只认双版本=2）是否解码成功。
	NaiveOK bool `json:"naive_ok"`
	// NaiveError 严格入口失败原因。
	NaiveError string `json:"naive_error,omitempty"`
	// CompatibleOK 兼容入口 Decode 是否成功。
	CompatibleOK bool `json:"compatible_ok"`
	// SourceVersion 兼容入口识别出的结构版本。
	SourceVersion int `json:"source_version"`
	// Migrated 是否按 v1 迁移补默认值。
	Migrated bool `json:"migrated"`
	// RoundTripPreserved 未知字段经“解码 -> 回写 -> 再解码”后是否逐值保留。
	RoundTripPreserved bool `json:"roundtrip_preserved"`
	// UnknownKeys 该消息携带的未登记字段。
	UnknownKeys []string `json:"unknown_keys"`
	// Executed 是否进入执行核对。
	Executed bool `json:"executed"`
	// ExecOK 装配 DAG 并执行是否成功。
	ExecOK bool `json:"exec_ok"`
	// ExecDone 实际执行完成的步骤（拓扑序）。
	ExecDone []string `json:"exec_done,omitempty"`
	// ExecFailedStep 执行失败的步骤名。
	ExecFailedStep string `json:"exec_failed_step,omitempty"`
	// ExecError 执行错误文本。
	ExecError string `json:"exec_error,omitempty"`
}

// AuditReport 是两版查验的汇总数字，序列化为 artifacts/compat-audit/stats.json。
type AuditReport struct {
	GeneratedAt     time.Time       `json:"generated_at"`
	Seed            int64           `json:"seed"`
	Total           int             `json:"total"`
	Versioned       int             `json:"versioned_count"`
	Legacy          int             `json:"legacy_count"`
	NaiveFail       int             `json:"naive_decode_failures"`
	NaiveRate       float64         `json:"naive_failure_rate"`
	CompatFail      int             `json:"compatible_decode_failures"`
	CompatRate      float64         `json:"compatible_success_rate"`
	LegacyDecodeOK  int             `json:"legacy_decode_success"`
	UnknownTotal    int             `json:"unknown_field_messages"`
	UnknownKept     int             `json:"unknown_preserved_count"`
	LegacyExecTotal int             `json:"legacy_exec_total"`
	LegacyExecOK    int             `json:"legacy_exec_success"`
	LegacyExecRate  float64         `json:"legacy_exec_success_rate"`
	AllExecTotal    int             `json:"all_exec_total"`
	AllExecOK       int             `json:"all_exec_success"`
	AllExecRate     float64         `json:"all_exec_success_rate"`
	FieldSet        []FieldSpec     `json:"field_set"`
	HeaderFieldSet  []FieldSpec     `json:"header_field_set"`
	Results         []MessageResult `json:"results"`

	// Corpus 不进 stats.json，供 WriteArtifacts 写 corpus.jsonl。
	Corpus []CorpusMessage `json:"-"`
}

// AuditOptions 控制查验语料与产物。
type AuditOptions struct {
	N    int    // 语料条数，0 用 DefaultCorpusSize
	Seed int64  // 随机种子，0 用 DefaultSeed
	Dir  string // 产物目录，空表示不落盘
}

// RunAuditWith 生成语料、执行全部核对并（可选）写产物，返回汇总报告。
func RunAuditWith(opts AuditOptions) (*AuditReport, error) {
	n := opts.N
	if n <= 0 {
		n = DefaultCorpusSize
	}
	seed := opts.Seed
	if seed == 0 {
		seed = DefaultSeed
	}
	corpus := BuildCorpusWithSeed(n, seed)
	rep, err := Audit(corpus, NewAuditRegistry())
	if err != nil {
		return nil, err
	}
	rep.Seed = seed
	if opts.Dir != "" {
		if err := WriteArtifacts(opts.Dir, rep); err != nil {
			return rep, fmt.Errorf("写查验产物失败: %w", err)
		}
	}
	return rep, nil
}

// Audit 对给定语料跑三套核对：
//  1. 事故严格入口（复现旧消息反序列化失败占比）；
//  2. 兼容入口解码 + 未知字段回写往返；
//  3. 旧任务（及全部任务）经 Registry 装配 DAG 的执行成功率。
func Audit(corpus []CorpusMessage, reg Registry) (*AuditReport, error) {
	rep := &AuditReport{
		GeneratedAt:    time.Now().UTC(),
		Total:          len(corpus),
		FieldSet:       CompatibilityFieldSet(),
		HeaderFieldSet: HeaderFieldSet(),
		Results:        make([]MessageResult, 0, len(corpus)),
		Corpus:         corpus,
	}
	for _, cm := range corpus {
		mr := MessageResult{
			Index: cm.Index, ID: cm.ID, BornVersion: cm.BornVersion,
			UnknownKeys: append([]string(nil), cm.UnknownKeys...),
		}
		if cm.Legacy {
			rep.Legacy++
		} else {
			rep.Versioned++
		}
		if len(cm.UnknownKeys) > 0 {
			rep.UnknownTotal++
		}

		// 1) 事故时上线的严格入口。
		if err := naiveReleasedDecode(cm.Raw); err != nil {
			mr.NaiveOK = false
			mr.NaiveError = err.Error()
			rep.NaiveFail++
		} else {
			mr.NaiveOK = true
		}

		// 2) 兼容入口。
		task, info, err := Decode(cm.Raw)
		if err != nil {
			mr.CompatibleOK = false
			rep.CompatFail++
			rep.Results = append(rep.Results, mr)
			continue
		}
		mr.CompatibleOK = true
		mr.SourceVersion = info.SourceVersion
		mr.Migrated = info.Migrated

		// 未知字段回写往返：编码为当前 envelope 再解码，逐值比对。
		if len(task.Extra) > 0 {
			mr.RoundTripPreserved = roundTripPreserved(task, cm)
			if mr.RoundTripPreserved {
				rep.UnknownKept++
			}
		} else {
			mr.RoundTripPreserved = true // 没有未知字段，无保留问题
			rep.UnknownKept++
		}

		// 3) 执行核对。
		er := ExecuteRecord(task, reg)
		mr.Executed = true
		mr.ExecOK = er.Success
		mr.ExecDone = er.Done
		mr.ExecFailedStep = er.FailedStep
		mr.ExecError = er.Err
		rep.AllExecTotal++
		if er.Success {
			rep.AllExecOK++
		}
		if cm.Legacy {
			rep.LegacyExecTotal++
			if er.Success {
				rep.LegacyExecOK++
				rep.LegacyDecodeOK++
			}
		}
		rep.Results = append(rep.Results, mr)
	}

	rep.NaiveRate = rate(rep.NaiveFail, rep.Total)
	rep.CompatRate = rate(rep.Total-rep.CompatFail, rep.Total)
	rep.LegacyExecRate = rate(rep.LegacyExecOK, rep.LegacyExecTotal)
	rep.AllExecRate = rate(rep.AllExecOK, rep.AllExecTotal)
	return rep, nil
}

// roundTripPreserved 验证未知字段经 EncodeEnvelope 回写后再解码，
// 键集合与 JSON 值语义完全一致，且回写消息双版本一致。
func roundTripPreserved(task *Task, cm CorpusMessage) bool {
	encoded, err := EncodeEnvelope(task, Header{MessageID: cm.ID})
	if err != nil {
		return false
	}
	again, info, err := Decode(encoded)
	if err != nil || info.SourceVersion != VersionCurrent {
		return false
	}
	if len(again.Extra) != len(task.Extra) {
		return false
	}
	for key, want := range task.Extra {
		got, ok := again.Extra[key]
		if !ok || !JSONEqual(want, got) {
			return false
		}
	}
	// 回写后的封装必须头部=正文=当前版本（冗余校验自洽）。
	var env Envelope
	if err := json.Unmarshal(encoded, &env); err != nil ||
		env.Header.SchemaVersion != VersionCurrent {
		return false
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(env.Body, &probe); err != nil {
		return false
	}
	var bv int
	if err := json.Unmarshal(probe[BodyVersionField], &bv); err != nil || bv != VersionCurrent {
		return false
	}
	return true
}

// InvariantViolations 返回兼容修复必须成立的硬不变量；为空表示核对全部通过。
func (r *AuditReport) InvariantViolations() []string {
	var v []string
	if r.CompatFail != 0 {
		v = append(v, fmt.Sprintf("兼容解码仍有 %d 条失败", r.CompatFail))
	}
	if r.UnknownKept != r.UnknownTotal {
		v = append(v, fmt.Sprintf("未知字段回写保留 %d/%d", r.UnknownKept, r.UnknownTotal))
	}
	if r.LegacyExecOK != r.LegacyExecTotal {
		v = append(v, fmt.Sprintf("旧任务执行成功 %d/%d", r.LegacyExecOK, r.LegacyExecTotal))
	}
	if r.AllExecOK != r.AllExecTotal {
		v = append(v, fmt.Sprintf("全部任务执行成功 %d/%d", r.AllExecOK, r.AllExecTotal))
	}
	// 事故复现口径：严格入口的失败数必须恰好等于无版本旧消息数。
	if r.NaiveFail != r.Legacy {
		v = append(v, fmt.Sprintf("严格入口失败 %d 与旧消息数 %d 不一致", r.NaiveFail, r.Legacy))
	}
	return v
}

// naiveReleasedDecode 复现本次上线事故中的消费入口（修复前行为）：
// 它要求消息头部与正文都显式携带当前版本(2)且一致，再做普通反序列化；
// 没有 v1 隐式回退，因此无版本号的旧消息在这里直接失败。
//
// 注意：Go 的 encoding/json 对“结构体新增字段”本身是宽容的（旧 JSON 缺字段
// 只取零值）；线上“反序列化直接失败”的直接原因是新入口把结构版本当成强制
// 前置条件且未兼容无版本旧消息。此函数按该入口的可观测行为复现 14% 失败率，
// 仅用于查验对比；业务代码的解码入口是 Decode。
func naiveReleasedDecode(raw []byte) error {
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedMessage, err)
	}
	if env.Header.SchemaVersion != VersionCurrent {
		return fmt.Errorf("%w: header.%s=%d，要求 %d",
			ErrMissingVersion, BodyVersionField, env.Header.SchemaVersion, VersionCurrent)
	}
	probe, err := unmarshalObject(env.Body)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedMessage, err)
	}
	var bodyVersion int
	if rawVersion, ok := probe[BodyVersionField]; ok {
		_ = json.Unmarshal(rawVersion, &bodyVersion)
	}
	if bodyVersion != VersionCurrent {
		return fmt.Errorf("%w: body.%s=%d，要求 %d",
			ErrMissingVersion, BodyVersionField, bodyVersion, VersionCurrent)
	}
	var task Task
	if err := json.Unmarshal(env.Body, &task); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedMessage, err)
	}
	return nil
}

func rate(ok, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(ok) / float64(total)
}
