package versionwindow

import "fmt"

// CanonicalState 是跨版本归一后的字段含义（业务语义）。
// 两个版本的解码器都把原始 state 码翻译成这套规范含义，
// 因此“同一字段含义不一致”可以被逐条、可计数地核对。
type CanonicalState int

const (
	// StatePending 待处理/初始。
	StatePending CanonicalState = 0
	// StateRunning 进行中。
	StateRunning CanonicalState = 1
	// StateSucceeded 已成功（终态）。
	StateSucceeded CanonicalState = 2
	// StateFailed 已失败（终态）。
	StateFailed CanonicalState = 3
)

// String 返回中文含义，供报告与结果文件使用。
func (c CanonicalState) String() string {
	switch c {
	case StatePending:
		return "待处理"
	case StateRunning:
		return "进行中"
	case StateSucceeded:
		return "已成功"
	case StateFailed:
		return "已失败"
	default:
		return fmt.Sprintf("未知(%d)", int(c))
	}
}

// Terminal 表示该含义是否为终态（成功/失败）。v2/v3 的对调恰好改变
// 1/2 两个码的终态归属，下游“是否还需要处理”的判定会因此相反。
func (c CanonicalState) Terminal() bool {
	return c == StateSucceeded || c == StateFailed
}

// stateTableV2 是版本二对共享字段 state 的编码约定：
//
//	0=待处理 1=进行中 2=已成功 3=已失败
var stateTableV2 = map[byte]CanonicalState{
	0: StatePending,
	1: StateRunning,
	2: StateSucceeded,
	3: StateFailed,
}

// stateTableV3 是版本三的编码约定。v3 在结构升级时重排了状态码，
// 把 1 与 2 的含义对调（同一字段名、同一字节位置、不同含义）：
//
//	0=待处理 1=已成功 2=进行中 3=已失败
var stateTableV3 = map[byte]CanonicalState{
	0: StatePending,
	1: StateSucceeded,
	2: StateRunning,
	3: StateFailed,
}

// StateTable 返回指定结构版本的 state 语义表；只支持 v2/v3。
func StateTable(schemaVersion uint16) (map[byte]CanonicalState, error) {
	switch schemaVersion {
	case SchemaVersionV2:
		return stateTableV2, nil
	case SchemaVersionV3:
		return stateTableV3, nil
	default:
		return nil, fmt.Errorf("%w: v%d", ErrBadVersion, schemaVersion)
	}
}

// InterpretedRecord 是一条记录经某个版本解码器解释后的结果。
type InterpretedRecord struct {
	Index         int            `json:"index"`
	ID            uint32         `json:"id"`
	RawState      byte           `json:"raw_state"`
	Canonical     CanonicalState `json:"canonical"`
	Meaning       string         `json:"meaning"`
	Terminal      bool           `json:"terminal"`
	Metric        int32          `json:"metric"`
	ParserVersion uint16         `json:"parser_version"`
}

// DecodeWithTable 用指定语义表解释一个**已通过容器校验**的文件。
// 容器层（魔数/头/CRC/定长记录）与版本无关；版本差异只在 state 含义表。
func DecodeWithTable(f File, table map[byte]CanonicalState, parserVersion uint16) ([]InterpretedRecord, error) {
	out := make([]InterpretedRecord, 0, len(f.Records))
	for i, r := range f.Records {
		canon, ok := table[r.State]
		if !ok {
			return nil, fmt.Errorf("第 %d 条 id=%d: %w state=%d（parser=v%d）",
				i, r.ID, ErrUnknownState, r.State, parserVersion)
		}
		out = append(out, InterpretedRecord{
			Index:         i,
			ID:            r.ID,
			RawState:      r.State,
			Canonical:     canon,
			Meaning:       canon.String(),
			Terminal:      canon.Terminal(),
			Metric:        r.Metric,
			ParserVersion: parserVersion,
		})
	}
	return out, nil
}

// ParseV2 是题面中的“按版本二解析”任务：用 v2 语义表解释同一份文件字节。
// 注意它不看文件头里的 SchemaVersion 来选择语义表——这正是旧解析器任务的
// 行为；是否允许它与 v3 任务并行，由版本窗口锁按文件头裁决。
func ParseV2(data []byte) ([]InterpretedRecord, File, error) {
	f, err := ReadFile(data)
	if err != nil {
		return nil, File{}, err
	}
	recs, err := DecodeWithTable(f, stateTableV2, SchemaVersionV2)
	if err != nil {
		return nil, f, err
	}
	return recs, f, nil
}

// ParseV3 是题面中的“按版本三解析”任务，也是文件头声明版本的权威解析。
func ParseV3(data []byte) ([]InterpretedRecord, File, error) {
	f, err := ReadFile(data)
	if err != nil {
		return nil, File{}, err
	}
	recs, err := DecodeWithTable(f, stateTableV3, SchemaVersionV3)
	if err != nil {
		return nil, f, err
	}
	return recs, f, nil
}

// DecodeWithHeader 按**文件头** SchemaVersion 选择语义表（头部权威分派）。
// 对本语料（头=v3）它等价于 ParseV3；窗口策略与正确读端都应走这里。
func DecodeWithHeader(data []byte) ([]InterpretedRecord, File, error) {
	f, err := ReadFile(data)
	if err != nil {
		return nil, File{}, err
	}
	table, err := StateTable(f.Header.SchemaVersion)
	if err != nil {
		return nil, f, err
	}
	recs, err := DecodeWithTable(f, table, f.Header.SchemaVersion)
	if err != nil {
		return nil, f, err
	}
	return recs, f, nil
}

// Mismatch 是同一条物理记录在两个版本解析下的语义分歧。
type Mismatch struct {
	Index      int    `json:"index"`
	ID         uint32 `json:"id"`
	RawState   byte   `json:"raw_state"`
	V2Meaning  string `json:"v2_meaning"`
	V3Meaning  string `json:"v3_meaning"`
	V2Terminal bool   `json:"v2_terminal"`
	V3Terminal bool   `json:"v3_terminal"`
}

// CompareInterpretations 逐条比较 v2/v3 两次解析的规范含义，返回错位清单。
// 两条输入必须来自同一文件、顺序一致；以 Index/ID 对齐。
func CompareInterpretations(v2, v3 []InterpretedRecord) []Mismatch {
	n := len(v2)
	if len(v3) < n {
		n = len(v3)
	}
	var out []Mismatch
	for i := 0; i < n; i++ {
		a, b := v2[i], v3[i]
		if a.Canonical != b.Canonical {
			out = append(out, Mismatch{
				Index:      i,
				ID:         a.ID,
				RawState:   a.RawState,
				V2Meaning:  a.Meaning,
				V3Meaning:  b.Meaning,
				V2Terminal: a.Terminal,
				V3Terminal: b.Terminal,
			})
		}
	}
	return out
}

// CorrectLegacyToHeader 是语义适配层：旧 v2 读端若经过“断点纠正”适配器，
// 其输出必须与文件头权威（v3）含义一致。实现上适配器直接以文件头版本表
// 解释同一字节（等价于把 v2 表中 1/2 的对调按断点映射纠正回来）。
func CorrectLegacyToHeader(data []byte) ([]InterpretedRecord, error) {
	recs, _, err := DecodeWithHeader(data)
	return recs, err
}
