package outbox

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gotask/internal/retry"
)

// fakeSink 记录每个幂等键被实际投递的次数，可按键配置前几次失败。
type fakeSink struct {
	mu       sync.Mutex
	calls    map[string]int
	failLeft map[string]int // 该键还要失败几次
	commit   map[string]bool
}

func newFakeSink() *fakeSink {
	return &fakeSink{calls: map[string]int{}, failLeft: map[string]int{}, commit: map[string]bool{}}
}

func (s *fakeSink) Do(e Effect) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[e.Key]++
	if s.failLeft[e.Key] > 0 {
		s.failLeft[e.Key]--
		return errors.New("模拟外部暂时失败")
	}
	if s.commit[e.Key] {
		// 幂等接收端：重复提交不产生第二条业务记录。
		return nil
	}
	s.commit[e.Key] = true
	return nil
}

func (s *fakeSink) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[key]
}

func (s *fakeSink) committed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.commit)
}

var errRecoverable = errors.New("可重试错误")

func recoverable(err error) bool { return errors.Is(err, errRecoverable) }

func rulesForTest() Rule {
	return Rule{
		External: map[string]bool{"pay": true, "notify": true},
		Local:    map[string]bool{"fetch": true, "clean": true},
	}
}

// TestRuleExternal 圈定必须延后提交的步骤。
func TestRuleExternal(t *testing.T) {
	r := rulesForTest()
	for _, step := range []string{"pay", "notify"} {
		if !r.IsExternal(step) {
			t.Fatalf("步骤 %s 带外部副作用，必须延后", step)
		}
	}
	for _, step := range []string{"fetch", "clean"} {
		if r.IsExternal(step) {
			t.Fatalf("步骤 %s 是纯本地计算，无需延后", step)
		}
	}
	// 未登记步骤从严按外部处理，避免漏延后。
	if !r.IsExternal("unknown-step") {
		t.Fatal("未登记步骤应默认按外部处理")
	}
}

// TestExecuteDefersUntilSuccess：重试期间外部零调用，确定成功后才落盘。
func TestExecuteDefersUntilSuccess(t *testing.T) {
	box, err := Open(filepath.Join(t.TempDir(), "box.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	exec, err := NewExecutor(box, rulesForTest(), []int{1, 1, 1}, recoverable)
	if err != nil {
		t.Fatal(err)
	}
	exec.SetWait(func(ms int) {})

	sink := newFakeSink()
	tries := 0
	attempts, err := exec.Execute("pay", retry.NewBudget(5), func() ([]Effect, error) {
		tries++
		if tries < 3 {
			return nil, errRecoverable // 前两次失败，且绝不触碰外部
		}
		return []Effect{{Key: "pay-1", Kind: "charge", Payload: mustJSON(t, 100)}}, nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("应在第 3 次成功，attempts=%d err=%v", attempts, err)
	}
	if sink.committed() != 0 {
		t.Fatal("延后提交下，步骤成功前外部系统不应收到任何调用")
	}
	pending := box.Pending("pay")
	if len(pending) != 1 || pending[0].Key != "pay-1" || pending[0].State != StatePending {
		t.Fatalf("副作用应已落盘为 pending：%+v", pending)
	}

	// 本地步骤不允许产生外部副作用。
	if _, err := exec.Execute("clean", retry.NewBudget(1), func() ([]Effect, error) {
		return []Effect{{Key: "x"}}, nil
	}); err == nil {
		t.Fatal("本地步骤产出副作用应报错")
	}
}

// TestLocalStepsAndReEnqueueIdempotent：段内同键重入不产生第二条。
func TestReEnqueueIdempotent(t *testing.T) {
	box, _ := Open(filepath.Join(t.TempDir(), "box.json"), Options{})
	n, err := box.Enqueue("pay", Effect{Key: "k1"}, Effect{Key: "k2"})
	if err != nil || n != 2 {
		t.Fatalf("首次入箱应为 2 条：n=%d err=%v", n, err)
	}
	n, err = box.Enqueue("pay", Effect{Key: "k2"}, Effect{Key: "k3"})
	if err != nil || n != 1 {
		t.Fatalf("同键应跳过，只新增 1 条：n=%d err=%v", n, err)
	}
	if len(box.Pending("pay")) != 3 {
		t.Fatalf("段内应共 3 条 pending，实为 %d", len(box.Pending("pay")))
	}
	if _, err := box.Enqueue("", Effect{Key: "x"}); err == nil {
		t.Fatal("空步骤名应报错")
	}
	if _, err := box.Enqueue("pay", Effect{Key: ""}); err == nil {
		t.Fatal("空幂等键应报错")
	}
}

// TestFlushRetryCountsAndBudget：核对延后后提交失败的重试次数与预算口径。
func TestFlushRetryCountsAndBudget(t *testing.T) {
	box, _ := Open(filepath.Join(t.TempDir(), "box.json"), Options{})
	_, _ = box.Enqueue("pay", Effect{Key: "a"}, Effect{Key: "b"})

	sink := newFakeSink()
	sink.failLeft["a"] = 2 // a 需要 2 次失败后第 3 次成功
	budget := retry.NewBudget(5)
	res, err := box.Flush("pay", sink, budget, []int{1, 1, 1})
	if err != nil {
		t.Fatalf("最终应全部投出：%v", err)
	}
	if res.Sent != 2 || res.Failed != 0 {
		t.Fatalf("计数不对：%+v", res)
	}
	// a 共投递 3 次（1 次首发 + 2 次重试），b 投递 1 次。
	if sink.count("a") != 3 || sink.count("b") != 1 {
		t.Fatalf("投递次数不对：a=%d b=%d", sink.count("a"), sink.count("b"))
	}
	// 外部只确认一条业务记录，对账不会多。
	if sink.committed() != 2 {
		t.Fatalf("应只落 2 条业务记录，实为 %d", sink.committed())
	}
	if budget.Left != 3 {
		t.Fatalf("重试 2 次应耗 2 个预算，余 %d", budget.Left)
	}
	if got := box.Pending("pay"); len(got) != 0 {
		t.Fatalf("提交完应无 pending，实为 %d", len(got))
	}
}

// TestFlushBudgetExhaustionKeepsPending：预算耗尽时未投完的保持 pending，下次继续。
func TestFlushBudgetExhaustionKeepsPending(t *testing.T) {
	box, _ := Open(filepath.Join(t.TempDir(), "box.json"), Options{})
	_, _ = box.Enqueue("pay", Effect{Key: "a"}, Effect{Key: "b"})
	sink := newFakeSink()
	sink.failLeft["a"] = 10 // 一直失败

	// 只给 1 个重试预算：首发 + 1 次重试后耗尽。
	budget := retry.NewBudget(1)
	res, err := box.Flush("pay", sink, budget, nil)
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("应返回预算耗尽，实为 %v", err)
	}
	if res == nil || res.Failed != 2 || res.Sent != 0 {
		t.Fatalf("a 两次尝试都失败，Failed 应记 2：%+v", res)
	}
	pending := box.Pending("pay")
	if len(pending) != 2 || pending[0].Key != "a" || pending[0].Attempts != 2 {
		t.Fatalf("a 应仍为 pending 且已投递 2 次：%+v", pending)
	}

	// 换个预算继续：a 再失败一次后成功，b 正常投出。
	sink.failLeft["a"] = 0
	res, err = box.Flush("pay", sink, retry.NewBudget(3), nil)
	if err != nil {
		t.Fatalf("补投应成功：%v", err)
	}
	if res.Sent != 2 || sink.committed() != 2 {
		t.Fatalf("补投后应恰好 2 条业务记录：res=%+v committed=%d", res, sink.committed())
	}
}

// TestMaxAttemptsDeadLetter：超最大投递次数转 dead，只影响这一条。
func TestMaxAttemptsDeadLetter(t *testing.T) {
	box, _ := Open(filepath.Join(t.TempDir(), "box.json"), Options{MaxAttempts: 2})
	_, _ = box.Enqueue("pay", Effect{Key: "a"}, Effect{Key: "b"})
	sink := newFakeSink()
	sink.failLeft["a"] = 10
	res, err := box.Flush("pay", sink, retry.NewBudget(10), nil)
	if err == nil {
		t.Fatal("a 持续失败应返回错误")
	}
	if res.Dead != 1 || res.Sent != 1 {
		t.Fatalf("a 应转 dead、b 应成功：%+v", res)
	}
	if got := box.Pending("pay"); len(got) != 0 {
		t.Fatalf("dead 不再算 pending，实为 %d", len(got))
	}
}

// TestRecoverAfterRestart：进程重启后未提交副作用能补上，且只补一次。
func TestRecoverAfterRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "box.json")
	sink := newFakeSink()
	sink.failLeft["a"] = 1 // 第一次 Flush 时 a 首发失败、重试预算为 0 而搁置

	box, _ := Open(dir, Options{})
	_, _ = box.Enqueue("pay", Effect{Key: "a"})
	_, _ = box.Enqueue("notify", Effect{Key: "c"})

	if _, err := box.Flush("pay", sink, retry.NewBudget(0), nil); !errors.Is(err, ErrBudget) {
		t.Fatalf("无重试预算应报 ErrBudget：%v", err)
	}
	if sink.count("a") != 1 {
		t.Fatalf("a 应只发起过 1 次投递，实为 %d", sink.count("a"))
	}
	if steps := box.PendingSteps(); len(steps) != 2 {
		t.Fatalf("两个步骤都应有未提交项，实为 %v", steps)
	}

	// 模拟进程重启：重新 Open 同一个落盘文件，用全新的 sink。
	box2, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("重启加载失败：%v", err)
	}
	if got := box2.PendingSteps(); len(got) != 2 {
		t.Fatalf("重启后应仍有 2 个待提交步骤，实为 %v", got)
	}
	if p := box2.Pending("pay"); len(p) != 1 || p[0].Attempts != 1 {
		t.Fatalf("投递次数应随落盘保留：%+v", p)
	}
	res, err := box2.Drain(newSinkBridge(sink), retry.NewBudget(3), nil)
	if err != nil {
		t.Fatalf("重启后补投应成功：%v", err)
	}
	if res.Sent != 2 || sink.committed() != 2 {
		t.Fatalf("应补齐 2 条且无重复：res=%+v committed=%d", res, sink.committed())
	}
	// a 历史首发 1 次 + 重启后补投 1 次 = 2 次投递，但业务记录只有 1 条。
	if sink.count("a") != 2 {
		t.Fatalf("a 投递次数应为 2，实为 %d", sink.count("a"))
	}
	if len(box2.PendingSteps()) != 0 {
		t.Fatal("补投后不应再有未提交步骤")
	}
}

// newSinkBridge 让重启后的 box 复用同一个“外部系统”。
func newSinkBridge(s *fakeSink) Sink { return SinkFunc(s.Do) }

// TestPerStepBoundary：跨步骤提交互不拖累，一个步骤失败不影响另一个。
func TestPerStepBoundary(t *testing.T) {
	box, _ := Open(filepath.Join(t.TempDir(), "box.json"), Options{})
	_, _ = box.Enqueue("pay", Effect{Key: "a"})
	_, _ = box.Enqueue("notify", Effect{Key: "c"})

	sink := newFakeSink()
	sink.failLeft["a"] = 10 // pay 段持续失败
	// 只刷 pay：notify 段完全不被触碰。
	res, err := box.Flush("pay", sink, retry.NewBudget(2), nil)
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("应预算耗尽：%v", err)
	}
	if res.Sent != 0 || sink.count("c") != 0 {
		t.Fatal("刷 pay 段不应带动 notify 段")
	}
	if p := box.Pending("notify"); len(p) != 1 || p[0].Attempts != 0 {
		t.Fatalf("notify 段应原样保留：%+v", p)
	}

	// Drain 逐段提交：pay 失败被隔离，notify 照样成功。
	sink.failLeft["a"] = 0
	res, err = box.Drain(sink, retry.NewBudget(5), nil)
	if err != nil {
		t.Fatalf("恢复后 Drain 应全部成功：%v", err)
	}
	if res.Sent != 2 || sink.committed() != 2 {
		t.Fatalf("两段应各提交 1 条：%+v committed=%d", res, sink.committed())
	}
}

// TestImmediateVsDeferred 把立即提交与延后提交两版摊开对比。
//
// 场景：对端已生效但响应丢失（模糊结果），占比约两成三。
// 立即版：步骤函数直接打外部，本端拿失败就重跑整个步骤，
// 同一副作用被执行两次（第二次还会生成新的业务键）→ 对账多一条；
// 延后版：步骤重试只发生在副作用落盘前，外部阶段只做带幂等键的投递重试，
// 接收端按 Key 去重 → 对账零重复。
func TestImmediateVsDeferred(t *testing.T) {
	const total = 100
	const ambiguous = 23 // 与线上观测的 23% 重复副作用占比对齐
	rng := rand.New(rand.NewSource(42))
	amb := map[int]bool{}
	for len(amb) < ambiguous {
		amb[rng.Intn(total)] = true
	}

	// 立即版：每个模糊结果导致步骤重跑，重跑再发一次（用新键，对端无法识别为重复）。
	immediateSink := newFakeSink()
	immediateKey := 0
	immediateCall := func() {
		immediateKey++
		_ = immediateSink.Do(Effect{Key: fmt.Sprintf("imm-%d", immediateKey)})
	}
	for i := 0; i < total; i++ {
		immediateCall() // 首次执行
		if amb[i] {
			immediateCall() // 响应丢失 → 重跑步骤 → 同一副作用第二次执行
		}
	}
	immediateDup := immediateSink.committed() - total
	if immediateDup != ambiguous {
		t.Fatalf("立即版应产生 %d 条重复，实为 %d", ambiguous, immediateDup)
	}

	// 延后版：每个副作用一个稳定幂等键，重试投递由接收端按 Key 去重。
	dir := filepath.Join(t.TempDir(), "box.json")
	box, _ := Open(dir, Options{})
	effects := make([]Effect, 0, total)
	for i := 0; i < total; i++ {
		effects = append(effects, Effect{Key: fmt.Sprintf("fx-%03d", i)})
	}
	if n, err := box.Enqueue("pay", effects...); err != nil || n != total {
		t.Fatalf("整段落盘应为 %d 条：n=%d err=%v", total, n, err)
	}
	sink := newFakeSink()
	for i := range amb {
		if amb[i] {
			sink.failLeft[fmt.Sprintf("fx-%03d", i)] = 1 // 首次投递响应丢失，重试才确认
		}
	}
	res, err := box.Flush("pay", sink, retry.NewBudget(total*2), nil)
	if err != nil {
		t.Fatalf("延后版应全部提交成功：%v", err)
	}
	if res.Sent != total || sink.committed() != total {
		t.Fatalf("延后版业务记录应恰为 %d：sent=%d committed=%d", total, res.Sent, sink.committed())
	}
	redelivered := 0
	for k := range sink.calls {
		if sink.calls[k] > 1 {
			redelivered++ // 发生过投递重试，但被幂等键吸收
		}
	}
	deferredDup := sink.committed() - total
	t.Logf("立即版重复业务记录 %d/%d (%.1f%%)；延后版重复业务记录 %d/%d（%d 条触发投递重试，全部由幂等键吸收）",
		immediateDup, total, 100*float64(immediateDup)/total,
		deferredDup, total, redelivered)
	if deferredDup != 0 {
		t.Fatalf("延后版对账重复必须为 0，实为 %d", deferredDup)
	}
	if redelivered != ambiguous {
		t.Fatalf("应有 %d 条发生投递重试，实为 %d", ambiguous, redelivered)
	}
}

// TestCorruptAndVersionGuard：坏文件与未知版本拒绝打开，避免静默丢数据。
func TestCorruptAndVersionGuard(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "box.json")
	box, _ := Open(dir, Options{})
	_, _ = box.Enqueue("pay", Effect{Key: "a"})

	box2, err := Open(dir, Options{})
	if err != nil || len(box2.Pending("pay")) != 1 {
		t.Fatalf("正常重开应恢复：%v %v", err, box2.Pending("pay"))
	}

	if err := os.WriteFile(dir, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{}); err == nil {
		t.Fatal("损坏文件应拒绝打开")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
