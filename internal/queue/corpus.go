package queue

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
)

const (
	// DefaultCorpusSize 是两版查验语料的默认条数（与线上查验同量级的重建样本）。
	DefaultCorpusSize = 100
	// DefaultSeed 保证语料逐字节可复现，报告里的 14% 可被任何人重算。
	DefaultSeed int64 = 20261207
	// legacyResidue 是旧版消息的确定性步长抽样余数：
	// n=100 时 i%7==2 的下标为 2,9,16,...,93，恰好 14 条，对应一成四。
	legacyResidue = 2
)

// CorpusMessage 是查验语料中的一条队列消息（封装形态 + broker 头部副本）。
type CorpusMessage struct {
	Index         int               `json:"index"`
	ID            string            `json:"id"`
	BornVersion   int               `json:"born_version"` // 1=旧版无任何版本标记；2=新版双版本
	Legacy        bool              `json:"legacy"`
	Raw           []byte            `json:"-"` // 封装消息原始字节（写入 corpus.jsonl）
	BrokerHeaders map[string]string `json:"broker_headers"`
	UnknownKeys   []string          `json:"unknown_keys"`
	StepNames     []string          `json:"step_names"`
}

// auditStepPool 是审计/演示用到的全部步骤名，NewAuditRegistry 为它们注册成功处理器。
var auditStepPool = []string{
	"fetch", "clean", "write", "validate",
	"ingest", "transform", "load", "notify", "archive",
}

// auditTemplates 是确定性的 DAG 模板（链式依赖，均为审计注册表中的步骤）。
var auditTemplates = [][]string{
	{"fetch"},
	{"fetch", "clean", "write"},
	{"ingest", "transform", "load", "notify"},
	{"fetch", "validate", "clean", "write", "archive"},
}

var auditQuotaGroups = []string{"settle", "risk", "notify"}

// NewAuditRegistry 注册语料中所有步骤的确定性成功处理器。
func NewAuditRegistry() Registry {
	r := NewRegistry()
	for _, name := range auditStepPool {
		name := name
		r.Register(name, func() error { return nil })
	}
	return r
}

// BuildCorpusWithSeed 生成 n 条确定性查验消息。
//
// 旧版判定规则固定为 i%7==legacyResidue(=2)：n=100 时下标
// 2,9,16,...,93 共 14 条，恰好复现“反序列化失败占比一成四”的查验事实；
// 其余 86 条为带双版本的 v2。每条消息都带至少 2 个未登记顶层未知字段，
// 用于核对回写保留。
func BuildCorpusWithSeed(n int, seed int64) []CorpusMessage {
	if n <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	corpus := make([]CorpusMessage, 0, n)
	for i := 0; i < n; i++ {
		legacy := i%7 == legacyResidue
		id := fmt.Sprintf("task-%04d", i)
		msgID := fmt.Sprintf("msg-%04d", i)
		createdAt := int64(1796500000 + i*60)

		tpl := auditTemplates[rng.Intn(len(auditTemplates))]
		steps := make([]map[string]any, 0, len(tpl))
		for j, name := range tpl {
			st := map[string]any{"name": name}
			if j > 0 {
				st["deps"] = []string{tpl[j-1]}
			} else {
				st["deps"] = []string{}
			}
			steps = append(steps, st)
		}

		body := map[string]any{
			"id":    id,
			"kind":  KindDAG,
			"steps": steps,
			"plan": map[string]any{
				"every": 60, "catch": true, "max_run": 3,
			},
			"gate": map[string]any{
				"name": "release", "timeout": 30, "state": "pending",
			},
			"options": map[string]any{
				"retry_times": 3, "base_ms": 200, "cap_ms": 5000, "budget": 10,
			},
			"config": map[string]any{
				"env":    "prod",
				"region": []string{"cn-east", "cn-north", "cn-south"}[rng.Intn(3)],
				"owner":  "platform",
			},
		}

		unknownKeys := addUnknownExtras(body, rng, i, id)

		var h Header
		var broker map[string]string
		if legacy {
			// v1 旧消息：头部与正文都没有版本号，也没有 v2 新增字段。
			h = Header{MessageID: msgID, CreatedAt: createdAt}
			broker = map[string]string{
				"content-type": "application/json",
				"message-id":   msgID,
			}
		} else {
			body[BodyVersionField] = VersionCurrent
			body["priority"] = 1 + rng.Intn(9)
			body["quota_group"] = auditQuotaGroups[rng.Intn(len(auditQuotaGroups))]
			h = Header{
				SchemaVersion: VersionCurrent, MessageID: msgID,
				CreatedAt: createdAt, ContentType: "application/json",
			}
			broker = BrokerHeaders(h)
		}

		bodyBytes, err := json.Marshal(body)
		if err != nil {
			panic(fmt.Sprintf("corpus body marshal: %v", err))
		}
		raw, err := json.Marshal(Envelope{Header: h, Body: bodyBytes})
		if err != nil {
			panic(fmt.Sprintf("corpus envelope marshal: %v", err))
		}

		keys := append([]string(nil), unknownKeys...)
		sort.Strings(keys)
		names := append([]string(nil), tpl...)
		corpus = append(corpus, CorpusMessage{
			Index:         i,
			ID:            id,
			BornVersion:   map[bool]int{true: VersionLegacy, false: VersionCurrent}[legacy],
			Legacy:        legacy,
			Raw:           raw,
			BrokerHeaders: broker,
			UnknownKeys:   keys,
			StepNames:     names,
		})
	}
	return corpus
}

// BuildCorpus 用默认种子生成标准 100 条查验语料。
func BuildCorpus(n int) []CorpusMessage { return BuildCorpusWithSeed(n, DefaultSeed) }

// addUnknownExtras 向 body 注入若干未登记顶层扩展字段，返回键名列表。
// 这些字段模拟旧任务升级后仍携带的业务配置（trace、回调、标签、租户、SLA、ext），
// 兼容层必须把它们原样保留并随回写带回。
func addUnknownExtras(body map[string]any, rng *rand.Rand, i int, id string) []string {
	candidates := []struct {
		key string
		val any
	}{
		{"trace_id", fmt.Sprintf("tr-%06d-%04x", i, rng.Intn(0xffff))},
		{"callback_url", fmt.Sprintf("https://hooks.example.invalid/gotask/%s", id)},
		{"tags", []string{"queue", fmt.Sprintf("batch-%d", i/10), []string{"gold", "silver"}[rng.Intn(2)]}},
		{"notify_channels", []string{
			[]string{"feishu", "sms", "email"}[rng.Intn(3)],
			[]string{"feishu", "sms", "email"}[rng.Intn(3)],
		}},
		{"tenant_id", fmt.Sprintf("tenant-%02d", rng.Intn(9)+1)},
		{"sla_seconds", 60 + rng.Intn(600)},
		{"ext", map[string]any{
			"tenant":   fmt.Sprintf("tenant-%02d", rng.Intn(9)+1),
			"features": []string{"tracing", "retry-v2"},
			"ratio":    float64(rng.Intn(50)) / 100,
		}},
	}
	// 洗牌后取 2~4 个，保证每条消息都有未知字段且组合可复现。
	rng.Shuffle(len(candidates), func(a, b int) { candidates[a], candidates[b] = candidates[b], candidates[a] })
	pick := 2 + rng.Intn(3)
	if pick > len(candidates) {
		pick = len(candidates)
	}
	keys := make([]string, 0, pick)
	for _, c := range candidates[:pick] {
		body[c.key] = c.val
		keys = append(keys, c.key)
	}
	return keys
}
