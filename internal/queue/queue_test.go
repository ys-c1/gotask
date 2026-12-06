package queue

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotask/internal/model"
)

// 紧凑的 v1 旧消息：envelope 头部无 schema_version，正文无 schema_version，
// 带有 v1 字段集和三个未登记未知字段（含嵌套对象）。
const legacyEnvelope = `{"header":{"message_id":"m-old-1","created_at":1796500000},"body":{"id":"task-old-1","kind":"dag","steps":[{"name":"fetch","deps":[]},{"name":"write","deps":["fetch"]}],"plan":{"every":60,"catch":true,"max_run":2},"gate":{"name":"release","timeout":30,"state":"pending"},"options":{"retry_times":2,"base_ms":100,"cap_ms":4000,"budget":5},"config":{"env":"prod"},"trace_id":"tr-abc","callback_url":"https://hooks.example.invalid/x","ext":{"tenant":"t1","tags":["a","b"],"n":3}}}`

// 紧凑的 v2 新消息：头部与正文双版本一致，带 v2 新字段。
const versionedEnvelope = `{"header":{"schema_version":2,"message_id":"m-new-1"},"body":{"schema_version":2,"id":"task-new-1","steps":[{"name":"fetch","deps":[]}],"priority":9,"quota_group":"settle"}}`

func TestLegacyMessageWithoutVersionIsInferredV1(t *testing.T) {
	task, info, err := Decode([]byte(legacyEnvelope))
	if err != nil {
		t.Fatalf("旧消息应被兼容解码：%v", err)
	}
	if !info.Legacy || info.SourceVersion != VersionLegacy || !info.Migrated {
		t.Fatalf("应识别为无版本 v1 并迁移，实为 %+v", info)
	}
	if task.ID != "task-old-1" || task.Kind != KindDAG {
		t.Fatalf("身份/类型字段丢失：%+v", task)
	}
	if len(task.Steps) != 2 || task.Steps[1].Name != "write" || len(task.Steps[1].Deps) != 1 || task.Steps[1].Deps[0] != "fetch" {
		t.Fatalf("steps 字段未保留：%+v", task.Steps)
	}
	if task.Plan.Every != 60 || !task.Plan.Catch || task.Plan.MaxRun != 2 {
		t.Fatalf("plan 字段未保留：%+v", task.Plan)
	}
	if task.Gate.Name != "release" || task.Gate.Timeout != 30 || task.Gate.State != "pending" {
		t.Fatalf("gate 字段未保留：%+v", task.Gate)
	}
	if task.Options.RetryTimes != 2 || task.Options.BaseMS != 100 || task.Options.CapMS != 4000 || task.Options.Budget != 5 {
		t.Fatalf("options 字段未保留：%+v", task.Options)
	}
	if got := task.ConfigString("env"); got != "prod" {
		t.Fatalf("config.env 未保留：%q", got)
	}
	// v2 新字段对旧消息补默认值。
	if task.Priority != DefaultPriority {
		t.Fatalf("旧消息 priority 应迁移为默认 %d，实为 %d", DefaultPriority, task.Priority)
	}
	if task.QuotaGroup != "" {
		t.Fatalf("旧消息不应凭空产生 quota_group：%q", task.QuotaGroup)
	}
	// 未知字段全部收进 Extra。
	for _, key := range []string{"trace_id", "callback_url", "ext"} {
		if _, ok := task.Extra[key]; !ok {
			t.Fatalf("未知字段 %s 未保留", key)
		}
	}
	if got := task.ExtraString("trace_id"); got != "tr-abc" {
		t.Fatalf("未知标量值错：%q", got)
	}
}

func TestVersionedMessageBothCopies(t *testing.T) {
	task, info, err := Decode([]byte(versionedEnvelope))
	if err != nil {
		t.Fatalf("v2 消息解码失败：%v", err)
	}
	if info.Legacy || info.SourceVersion != VersionCurrent || info.Migrated {
		t.Fatalf("v2 消息不应走旧版迁移：%+v", info)
	}
	if task.SchemaVersion != VersionCurrent || task.Priority != 9 || task.QuotaGroup != "settle" {
		t.Fatalf("v2 字段解码错：schema=%d priority=%d group=%q", task.SchemaVersion, task.Priority, task.QuotaGroup)
	}
}

func TestHeaderBodyVersionConflict(t *testing.T) {
	raw := []byte(`{"header":{"schema_version":2},"body":{"schema_version":1,"id":"x","steps":[]}}`)
	if _, _, err := Decode(raw); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("头部 2 正文 1 应报 ErrVersionConflict，实为 %v", err)
	}
	raw = []byte(`{"header":{"schema_version":1},"body":{"schema_version":2,"id":"x","steps":[]}}`)
	if _, _, err := Decode(raw); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("头部 1 正文 2 应报 ErrVersionConflict，实为 %v", err)
	}
}

func TestUnsupportedVersionRejected(t *testing.T) {
	raw := []byte(`{"header":{"schema_version":9},"body":{"schema_version":9,"id":"x","steps":[]}}`)
	if _, _, err := Decode(raw); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("v9 应报 ErrUnsupportedVersion，实为 %v", err)
	}
}

func TestUnknownFieldsPreservedOnRewrite(t *testing.T) {
	task, _, err := Decode([]byte(legacyEnvelope))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := EncodeEnvelope(task, Header{MessageID: "m-old-1"})
	if err != nil {
		t.Fatal(err)
	}
	// 回写消息必须双版本=2 且一致。
	if !strings.Contains(string(encoded), `"header":{"schema_version":2`) {
		t.Fatalf("回写头部未盖 v2：%s", encoded)
	}
	if !strings.Contains(string(encoded), `"schema_version":2`) {
		t.Fatalf("回写正文未盖冗余版本 v2：%s", encoded)
	}
	// 未知标量原始字节逐字保留。
	if !strings.Contains(string(encoded), `"trace_id":"tr-abc"`) {
		t.Fatalf("未知字段 trace_id 回写丢失或改值：%s", encoded)
	}
	// 再解码后未知字段语义一致。
	again, info, err := Decode(encoded)
	if err != nil {
		t.Fatalf("回写消息再解码失败：%v", err)
	}
	if info.SourceVersion != VersionCurrent {
		t.Fatalf("回写后应为 v2，实为 %d", info.SourceVersion)
	}
	for key, want := range task.Extra {
		got, ok := again.Extra[key]
		if !ok {
			t.Fatalf("回写后未知字段 %s 丢失", key)
		}
		if !JSONEqual(want, got) {
			t.Fatalf("未知字段 %s 值被改变：want=%s got=%s", key, want, got)
		}
	}
}

func TestBrokerHeadersCarryVersion(t *testing.T) {
	body := []byte(`{"schema_version":2,"id":"broker-1","steps":[{"name":"fetch"}]}`)
	task, info, err := DecodeWithBrokerHeaders(body, map[string]string{
		HeaderVersionKey: "2", "content-type": "application/json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.HeaderVersion != 2 || info.SourceVersion != 2 || task.ID != "broker-1" {
		t.Fatalf("broker 头部版本未生效：%+v", info)
	}
	// 大小写不敏感匹配。
	if _, _, err := DecodeWithBrokerHeaders(body, map[string]string{"x-gotask-schema-version": "2"}); err != nil {
		t.Fatalf("小写头部键应可匹配：%v", err)
	}
	// 版本键值非法要报错，不能静默当旧消息。
	if _, _, err := DecodeWithBrokerHeaders(body, map[string]string{HeaderVersionKey: "v2"}); !errors.Is(err, ErrMalformedMessage) {
		t.Fatalf("非法头部版本应报 ErrMalformedMessage，实为 %v", err)
	}
	// 扁平旧正文 + 无头部版本 -> v1 回退。
	oldFlat := []byte(`{"id":"flat-old","steps":[]}`)
	_, info, err = DecodeWithBrokerHeaders(oldFlat, map[string]string{"message-id": "m"})
	if err != nil || !info.Legacy || info.SourceVersion != VersionLegacy {
		t.Fatalf("扁平旧消息应回退 v1：%+v err=%v", info, err)
	}
}

func TestDecodeAutoDetectsFlatBody(t *testing.T) {
	task, info, err := Decode([]byte(`{"id":"flat","steps":[{"name":"a"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Legacy || task.ID != "flat" || len(task.Steps) != 1 {
		t.Fatalf("扁平形态自动识别错：%+v task=%+v", info, task)
	}
}

func TestAuditDefaultCorpusReproducesFourteenPercent(t *testing.T) {
	rep, err := Audit(BuildCorpus(DefaultCorpusSize), NewAuditRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 100 || rep.Legacy != 14 || rep.Versioned != 86 {
		t.Fatalf("语料构成错：total=%d legacy=%d versioned=%d", rep.Total, rep.Legacy, rep.Versioned)
	}
	if rep.NaiveFail != 14 || rep.NaiveRate != 0.14 {
		t.Fatalf("严格入口失败应为 14/100=14%%，实为 %d (%.4f)", rep.NaiveFail, rep.NaiveRate)
	}
	if rep.CompatFail != 0 || rep.CompatRate != 1 {
		t.Fatalf("兼容入口应全部解码成功：fail=%d rate=%.2f", rep.CompatFail, rep.CompatRate)
	}
	if rep.UnknownTotal != 100 || rep.UnknownKept != 100 {
		t.Fatalf("未知字段保留应为 100/100：total=%d kept=%d", rep.UnknownTotal, rep.UnknownKept)
	}
	if rep.LegacyExecTotal != 14 || rep.LegacyExecOK != 14 || rep.LegacyExecRate != 1 {
		t.Fatalf("旧任务执行成功率应为 14/14：%d/%d rate=%.2f",
			rep.LegacyExecOK, rep.LegacyExecTotal, rep.LegacyExecRate)
	}
	if rep.AllExecOK != 100 || rep.AllExecTotal != 100 {
		t.Fatalf("全部任务应执行成功：%d/%d", rep.AllExecOK, rep.AllExecTotal)
	}
	if v := rep.InvariantViolations(); len(v) != 0 {
		t.Fatalf("硬不变量违规：%v", v)
	}
	// 逐条口径一致：严格入口只在旧消息上失败；兼容解码/往返/执行全绿。
	for _, mr := range rep.Results {
		if mr.BornVersion == VersionLegacy {
			if mr.NaiveOK {
				t.Fatalf("下标 %d 旧消息不应通过严格入口", mr.Index)
			}
		} else if !mr.NaiveOK {
			t.Fatalf("下标 %d v2 消息不应被严格入口拒绝：%s", mr.Index, mr.NaiveError)
		}
		if !mr.CompatibleOK || !mr.RoundTripPreserved || !mr.ExecOK {
			t.Fatalf("下标 %d 兼容核对未全绿：%+v", mr.Index, mr)
		}
	}
}

func TestExecuteTaskBuildsDAGAndReportsFailure(t *testing.T) {
	reg := NewRegistry()
	var order []string
	reg.Register("a", func() error { order = append(order, "a"); return nil })
	reg.Register("b", func() error { order = append(order, "b"); return nil })
	task := &Task{ID: "exec-1", Steps: []StepSpec{
		{Name: "a"},
		{Name: "b", Deps: []string{"a"}},
	}}
	run, err := Execute(task, reg)
	if err != nil {
		t.Fatalf("执行失败：%v", err)
	}
	if strings.Join(order, ",") != "a,b" || strings.Join(run.Done, ",") != "a,b" {
		t.Fatalf("拓扑执行顺序错：order=%v done=%v", order, run.Done)
	}

	// 未注册处理器是接线问题，错误应可判定为参数非法。
	missing := &Task{Steps: []StepSpec{{Name: "ghost"}}}
	if _, err := Execute(missing, reg); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("缺处理器应包装 model.ErrBadOption，实为 %v", err)
	}

	// 步骤自身失败要定位到失败节点。
	bad := NewRegistry()
	bad.Register("boom", func() error { return errors.New("boom 炸了") })
	failTask := &Task{Steps: []StepSpec{{Name: "boom"}}}
	run, err = Execute(failTask, bad)
	if err == nil || run == nil || run.Failed != "boom" {
		t.Fatalf("应返回 boom 失败记录：run=%+v err=%v", run, err)
	}
	er := ExecuteRecord(failTask, bad)
	if er.Success || er.FailedStep != "boom" || !strings.Contains(er.Err, "boom") {
		t.Fatalf("ExecuteRecord 收敛错：%+v", er)
	}
}

func TestCompatibilityFieldSetCoversWireTags(t *testing.T) {
	names := map[string]bool{}
	for _, f := range CompatibilityFieldSet() {
		names[f.JSONName] = true
		if f.Preserve && f.Since < VersionLegacy {
			t.Fatalf("字段 %s 起始版本非法", f.JSONName)
		}
	}
	for tag := range knownTopLevelFields {
		if !names[tag] {
			t.Fatalf("Task 已知 json 字段 %q 未进入兼容字段集合", tag)
		}
	}
	headerNames := map[string]bool{}
	for _, f := range HeaderFieldSet() {
		headerNames[f.JSONName] = true
	}
	if !headerNames["header.schema_version / "+HeaderVersionKey] {
		t.Fatal("头部版本字段契约缺失")
	}
}

func TestRunAuditWritesArtifacts(t *testing.T) {
	dir := t.TempDir()
	rep, err := RunAuditWith(AuditOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Seed != DefaultSeed {
		t.Fatalf("报告应回填种子 %d，实为 %d", DefaultSeed, rep.Seed)
	}
	for _, name := range []string{"stats.json", "REPORT.md", "corpus.jsonl", "results.jsonl"} {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err != nil || info.Size() == 0 {
			t.Fatalf("产物 %s 应存在且非空：%v", name, err)
		}
	}
	statsBytes, err := os.ReadFile(filepath.Join(dir, "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stats AuditReport
	if err := json.Unmarshal(statsBytes, &stats); err != nil {
		t.Fatalf("stats.json 不是合法报告：%v", err)
	}
	if stats.NaiveFail != 14 || stats.LegacyExecOK != 14 {
		t.Fatalf("stats.json 数字错：naive=%d legacyExec=%d", stats.NaiveFail, stats.LegacyExecOK)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "REPORT.md"))
	text := string(md)
	for _, want := range []string{"14.0%", "100.0%", "兼容必须保留的字段集合", HeaderVersionKey} {
		if !strings.Contains(text, want) {
			t.Fatalf("REPORT.md 缺少 %q", want)
		}
	}
	if strings.Contains(text, "%%") {
		t.Fatal("REPORT.md 出现未格式化的 %%")
	}
	corpusLines := countLines(t, filepath.Join(dir, "corpus.jsonl"))
	resultLines := countLines(t, filepath.Join(dir, "results.jsonl"))
	if corpusLines != 100 || resultLines != 100 {
		t.Fatalf("jsonl 行数错：corpus=%d results=%d", corpusLines, resultLines)
	}
}

func TestCustomCorpusSizeKeepsInvariants(t *testing.T) {
	rep, err := RunAuditWith(AuditOptions{N: 30, Seed: 7, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if v := rep.InvariantViolations(); len(v) != 0 {
		t.Fatalf("n=30 语料不变量违规：%v", v)
	}
	// i%7==2 在 0..29 中为 2,9,16,23 → 4 条旧消息。
	if rep.Legacy != 4 || rep.NaiveFail != 4 {
		t.Fatalf("n=30 旧消息数应为 4：legacy=%d naive=%d", rep.Legacy, rep.NaiveFail)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}
