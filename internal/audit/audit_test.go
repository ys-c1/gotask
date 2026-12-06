package audit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"gotask/internal/audit"
)

// failSink 是永远写失败的主审计槽，用于模拟本地审计存储不可写。
type failSink struct{}

func (failSink) Append(*audit.Record) error { return errors.New("模拟主审计槽磁盘不可写") }

// sinkFunc 把函数适配成 Sink。
type sinkFunc func(*audit.Record) error

func (f sinkFunc) Append(r *audit.Record) error { return f(r) }

// traceMemorySink 记录 Append 事件顺序，同时把记录存入内存槽。
type traceMemorySink struct {
	*audit.MemorySink
	mu     sync.Mutex
	events []string
}

func (s *traceMemorySink) Append(rec *audit.Record) error {
	s.mu.Lock()
	s.events = append(s.events, "audit:"+rec.RequestID+":"+string(rec.Phase))
	s.mu.Unlock()
	return s.MemorySink.Append(rec)
}

func (s *traceMemorySink) Events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

// I-1：操作者与请求号缺一不可。
func TestRequestIdentityValidation(t *testing.T) {
	cases := []struct {
		name string
		req  audit.Request
		want error
	}{
		{"缺操作者", audit.Request{RequestID: "R1", Operator: ""}, audit.ErrMissingOperator},
		{"缺请求号", audit.Request{RequestID: "", Operator: "alice"}, audit.ErrMissingRequestID},
		{"两者都缺", audit.Request{}, audit.ErrIdentityRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("应包装 %v，实为 %v", tc.want, err)
			}
		})
	}
}

// 身份缺失时 Recorder 不得写入任何记录。
func TestRecorderRejectsIncompleteIdentity(t *testing.T) {
	sink := audit.NewMemorySink()
	r := audit.New(sink)
	if _, err := r.AuditBefore(audit.Request{RequestID: "R1"}); !errors.Is(err, audit.ErrMissingOperator) {
		t.Fatalf("缺操作者应被拒：%v", err)
	}
	if n := len(sink.All()); n != 0 {
		t.Fatalf("身份不完整时不应产生审计记录，实为 %d 条", n)
	}

	out := r.Execute(audit.Request{Operator: "alice"}, func() error {
		t.Fatal("身份缺失时副作用不得执行")
		return nil
	})
	if !out.Blocked || out.OpCalled {
		t.Fatalf("身份缺失应阻断副作用：blocked=%v called=%v", out.Blocked, out.OpCalled)
	}
}

// O-1 的顺序证明：审计写入事件必须先于副作用事件；副作用失败后审计仍在。
func TestExecuteAuditBeforeSideEffect(t *testing.T) {
	mem := audit.NewMemorySink()
	ts := &traceMemorySink{MemorySink: mem}
	r := audit.New(ts)

	var opRan bool
	req := audit.Request{RequestID: "REQ-ORDER-1", Operator: "alice", Action: "quota.borrow", Resource: "batch->online"}
	out := r.Execute(req, func() error {
		opRan = true
		return errors.New("事务回滚：额度不足")
	})

	if !opRan {
		t.Fatal("正常策略下副作用应被执行")
	}
	if out.Blocked || out.AuditErr != nil {
		t.Fatalf("前置审计成功时不应阻断：blocked=%v auditErr=%v", out.Blocked, out.AuditErr)
	}
	if out.OpErr == nil || !strings.Contains(out.OpErr.Error(), "事务回滚") {
		t.Fatalf("应保留副作用错误：%v", out.OpErr)
	}

	events := ts.Events()
	auditPos := indexOf(events, "audit:REQ-ORDER-1:request")
	if auditPos < 0 {
		t.Fatalf("缺少前置审计事件：%v", events)
	}

	reqs := mem.All()
	var before, after *audit.Record
	for _, rec := range reqs {
		switch rec.Phase {
		case audit.PhaseRequest:
			before = rec
		case audit.PhaseOutcome:
			after = rec
		}
	}
	if before == nil {
		t.Fatal("必须存在 request 前置记录")
	}
	if before.Operator != "alice" || before.RequestID != "REQ-ORDER-1" {
		t.Fatalf("前置记录身份字段不对：%+v", before)
	}
	if after == nil || after.Result != "failed" || !strings.Contains(after.Error, "事务回滚") {
		t.Fatalf("应补一条 failed outcome 记录：%+v", after)
	}

	// 用共享事件切片做严格的先后断言。
	var order []string
	ordSink := sinkFunc(func(rec *audit.Record) error {
		if rec.Phase == audit.PhaseRequest {
			order = append(order, "audit-before")
		}
		return nil
	})
	r2 := audit.New(ordSink)
	_ = r2.Execute(audit.Request{RequestID: "REQ-ORDER-2", Operator: "bob", Action: "x"}, func() error {
		order = append(order, "side-effect")
		return errors.New("boom")
	})
	if !reflect.DeepEqual(order, []string{"audit-before", "side-effect"}) {
		t.Fatalf("写入点顺序必须是 audit -> side-effect，实为 %v", order)
	}
}

// P-1 默认 fail-closed：主槽与降级槽都失败时阻断，副作用不执行。
func TestDefaultPolicyBlocksWhenAuditUnwritable(t *testing.T) {
	r := audit.New(failSink{}) // 默认 Policy：BlockOnFailure=true，无降级槽
	opCalled := false
	out := r.Execute(audit.Request{RequestID: "REQ-BLOCK-1", Operator: "alice", Action: "x"}, func() error {
		opCalled = true
		return nil
	})
	if !out.Blocked || out.OpCalled || opCalled {
		t.Fatalf("审计彻底失败且默认阻断时副作用不得执行：%+v", out)
	}
	if !errors.Is(out.AuditErr, audit.ErrAuditBlocked) {
		t.Fatalf("应包装 ErrAuditBlocked：%v", out.AuditErr)
	}

	_, err := r.AuditBefore(audit.Request{RequestID: "REQ-BLOCK-2", Operator: "alice"})
	if !errors.Is(err, audit.ErrAuditBlocked) {
		t.Fatalf("AuditBefore 应返回 ErrAuditBlocked：%v", err)
	}
}

// P-1 是独立规则：显式选择非阻断策略时，审计失败仍放行，但错误可见。
func TestPermissivePolicyContinuesOnAuditFailure(t *testing.T) {
	p := audit.Policy{BlockOnFailure: false, RequireIdentity: true}
	r := audit.New(failSink{}, audit.WithPolicy(p))
	opCalled := false
	out := r.Execute(audit.Request{RequestID: "REQ-PERM-1", Operator: "alice", Action: "x"}, func() error {
		opCalled = true
		return nil
	})
	if out.Blocked || !out.OpCalled || !opCalled {
		t.Fatalf("非阻断策略下副作用应继续：%+v", out)
	}
	if out.AuditErr == nil {
		t.Fatal("审计失败错误应返回给调用方")
	}
}

// P-1 降级路径：主槽写不进 → 先落临时文件；恢复后 DrainSpool 回灌主槽。
func TestTempFallbackAndReplay(t *testing.T) {
	dir := t.TempDir()
	spool, err := audit.NewTempSpool(dir)
	if err != nil {
		t.Fatal(err)
	}

	r := audit.New(failSink{}, audit.WithFallback(spool))
	req := audit.Request{RequestID: "REQ-FB-1", Operator: "alice", Action: "quota.borrow", Resource: "batch->online"}
	rec, err := r.AuditBefore(req)
	if err != nil {
		t.Fatalf("降级成功时 AuditBefore 不应报错：%v", err)
	}
	if !rec.Degraded {
		t.Fatal("记录应标记 Degraded")
	}
	if rec.FallbackPath != spool.Path() {
		t.Fatalf("FallbackPath=%q，期望 %q", rec.FallbackPath, spool.Path())
	}

	// 临时文件里应能读到带身份的 JSON 行。
	data, err := os.ReadFile(spool.Path())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("降级临时文件应有 1 行，实为 %d", len(lines))
	}
	var spilled audit.Record
	if err := json.Unmarshal([]byte(lines[0]), &spilled); err != nil {
		t.Fatal(err)
	}
	if spilled.RequestID != "REQ-FB-1" || spilled.Operator != "alice" || spilled.Action != "quota.borrow" {
		t.Fatalf("降级记录身份/动作字段缺失：%+v", spilled)
	}
	if !spilled.Degraded || spilled.FallbackPath == "" {
		t.Fatalf("降级溯源字段不全：%+v", spilled)
	}
	if err := spool.Close(); err != nil {
		t.Fatal(err)
	}

	// 主槽恢复：回灌临时文件到内存主槽。
	primary := audit.NewMemorySink()
	n, err := audit.DrainSpool(dir, primary)
	if err != nil {
		t.Fatalf("回灌失败：%v", err)
	}
	if n != 1 {
		t.Fatalf("应回灌 1 条，实为 %d", n)
	}
	recs := primary.All()
	if len(recs) != 1 || recs[0].RequestID != "REQ-FB-1" || recs[0].Operator != "alice" {
		t.Fatalf("回灌记录身份丢失：%+v", recs)
	}
	if _, err := os.Stat(spool.Path()); !os.IsNotExist(err) {
		t.Fatalf("回灌成功后临时文件应删除，stat err=%v", err)
	}

	// 没有待回灌文件时返回 0 且不报错。
	if n, err := audit.DrainSpool(dir, primary); n != 0 || err != nil {
		t.Fatalf("空 spool 应返回 0,nil：n=%d err=%v", n, err)
	}
}

// 回灌目标持续失败时保留临时文件，下次可重试。
func TestDrainSpoolKeepsFileWhenSinkFails(t *testing.T) {
	dir := t.TempDir()
	spool, err := audit.NewTempSpool(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := spool.Append(&audit.Record{RequestID: "R", Operator: "o", Phase: audit.PhaseRequest}); err != nil {
		t.Fatal(err)
	}
	_ = spool.Close()
	if _, err := audit.DrainSpool(dir, failSink{}); err == nil {
		t.Fatal("主槽失败时回灌应报错")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "gotask-audit-*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("回灌失败应保留临时文件，剩余 %v", matches)
	}
}

// FileSink 端到端 JSONL 往返。
func TestFileSinkJSONLRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	fs, err := audit.NewFileSink(path)
	if err != nil {
		t.Fatal(err)
	}
	r := audit.New(fs)
	for i, op := range []string{"alice", "bob"} {
		if _, err := r.AuditBefore(audit.Request{
			RequestID: fmt.Sprintf("REQ-FILE-%d", i), Operator: op, Action: "event.drop",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("审计文件应有 2 行，实为 %d", len(lines))
	}
	var got []audit.Record
	for _, line := range lines {
		var rec audit.Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		got = append(got, rec)
	}
	if got[0].Seq != 1 || got[0].Operator != "alice" || got[0].RequestID != "REQ-FILE-0" {
		t.Fatalf("第一条记录不对：%+v", got[0])
	}
	if got[1].Seq != 2 || got[1].Operator != "bob" || got[1].RequestID != "REQ-FILE-1" {
		t.Fatalf("第二条记录不对：%+v", got[1])
	}
}

// 核心核对：标准配额语料下，顺序颠倒恰好缺失 30 条（缺口 30%）。
func TestOrderReversalMissingCount(t *testing.T) {
	rep := audit.RunQuotaGapCheck()

	if rep.CorpusSize != 100 {
		t.Fatalf("语料应为 100 条，实为 %d", rep.CorpusSize)
	}
	if rep.FailureCount != 30 {
		t.Fatalf("确定性失败应为 30 条，实为 %d", rep.FailureCount)
	}
	if rep.PreLogged != 100 {
		t.Fatalf("前置版应留下 100 条前置审计，实为 %d", rep.PreLogged)
	}
	if rep.PostLogged != 70 {
		t.Fatalf("后置版只应在成功路径写 70 条，实为 %d", rep.PostLogged)
	}
	if rep.MissingInPost != 30 {
		t.Fatalf("顺序颠倒缺失日志应为 30 条，实为 %d", rep.MissingInPost)
	}
	if math.Abs(rep.GapRatio-0.30) > 1e-12 {
		t.Fatalf("缺口率应为 0.30，实为 %v", rep.GapRatio)
	}

	wantMissing := make([]string, 0, 30)
	for i := 0; i < 100; i++ {
		if i%10 < 3 {
			wantMissing = append(wantMissing, fmt.Sprintf("REQ-%04d", i))
		}
	}
	if !reflect.DeepEqual(rep.MissingRequestIDs, wantMissing) {
		t.Fatalf("缺失请求号清单不对：\n got=%v\nwant=%v", rep.MissingRequestIDs, wantMissing)
	}
	if !reflect.DeepEqual(rep.FailedRequestIDs, wantMissing) {
		t.Fatalf("失败请求号清单应与缺失清单一致：%v", rep.FailedRequestIDs)
	}

	// 顺序痕迹：每条请求的 audit 事件都在 op 事件之前。
	trace := rep.PreOrderTrace
	if len(trace) != 200 {
		t.Fatalf("顺序痕迹应有 200 个事件，实为 %d", len(trace))
	}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("REQ-%04d", i)
		ai := indexOf(trace, "audit:"+id)
		oi := indexOf(trace, "op:"+id)
		if ai < 0 || oi < 0 || ai >= oi {
			t.Fatalf("%s 顺序错误：audit@%d op@%d", id, ai, oi)
		}
	}
}

// 前置版语料中的每一条审计都必须带操作者与请求号（I-1 在全量语料上成立）。
func TestPreOrderCorpusAllRecordsHaveIdentity(t *testing.T) {
	sink := audit.NewMemorySink()
	r := audit.New(sink)
	for _, c := range audit.QuotaCases() {
		rec, err := r.AuditBefore(c.Req)
		if err != nil {
			t.Fatalf("请求 %s 审计写入失败：%v", c.Req.RequestID, err)
		}
		if rec.Operator == "" || rec.RequestID == "" {
			t.Fatalf("记录身份不全：%+v", rec)
		}
	}
	if n := sink.CountPhase(audit.PhaseRequest); n != 100 {
		t.Fatalf("应有 100 条 request 记录，实为 %d", n)
	}
}

// 机制级核对：纯注入故障的小语料同样给出精确缺口。
func TestCompareGapInjectedFailures(t *testing.T) {
	failSet := map[int]bool{2: true, 5: true, 8: true}
	rep := audit.CompareGap(func() []audit.GapCase {
		cases := make([]audit.GapCase, 10)
		for i := 0; i < 10; i++ {
			i := i
			cases[i] = audit.GapCase{
				Req: audit.Request{RequestID: fmt.Sprintf("INJ-%d", i), Operator: "tester", Action: "test.op"},
				Do: func() error {
					if failSet[i] {
						return errors.New("注入故障")
					}
					return nil
				},
			}
		}
		return cases
	})
	if rep.CorpusSize != 10 || rep.FailureCount != 3 || rep.PostLogged != 7 ||
		rep.MissingInPost != 3 || math.Abs(rep.GapRatio-0.3) > 1e-12 {
		t.Fatalf("注入语料核对结果不对：%+v", rep)
	}
}

func indexOf(xs []string, want string) int {
	for i, x := range xs {
		if x == want {
			return i
		}
	}
	return -1
}
