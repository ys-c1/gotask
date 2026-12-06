package replay

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mustBuild(t *testing.T, rule Rule, groups []Group, msgs []Message) *Plan {
	t.Helper()
	p, err := Build(rule, groups, msgs)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return p
}

func TestBuildRejectsBadInput(t *testing.T) {
	cases := []struct {
		name   string
		rule   Rule
		groups []Group
		msgs   []Message
	}{
		{"规则越界", Rule(9), nil, nil},
		{"分组为空名", ByEnqueue, []Group{{Name: ""}}, nil},
		{"分组重复", ByEnqueue, []Group{{Name: "a"}, {Name: "a"}}, nil},
		{"依赖自身", ByEnqueue, []Group{{Name: "a", Deps: []string{"a"}}}, nil},
		{"依赖缺失", ByEnqueue, []Group{{Name: "a", Deps: []string{"x"}}}, nil},
		{"分组成环", ByEnqueue, []Group{{Name: "a", Deps: []string{"b"}}, {Name: "b", Deps: []string{"a"}}}, nil},
		{"未知分组", ByEnqueue, []Group{{Name: "a"}}, []Message{{Key: "k", Group: "z", At: 1, Seq: 1}}},
		{"空 Key", ByEnqueue, []Group{{Name: "a"}}, []Message{{Key: "", Group: "a", At: 1, Seq: 1}}},
		{"Key 重复", ByEnqueue, []Group{{Name: "a"}}, []Message{{Key: "k", Group: "a", At: 1, Seq: 1}, {Key: "k", Group: "a", At: 2, Seq: 2}}},
	}
	for _, c := range cases {
		if _, err := Build(c.rule, c.groups, c.msgs); err == nil {
			t.Fatalf("%s：应报错", c.name)
		}
	}
}

// TestOrderIsLinearization 核对三个规则在“各自维度”上的性质。
func TestOrderIsLinearization(t *testing.T) {
	groups := []Group{
		{Name: "a"},
		{Name: "b", Deps: []string{"a"}},
		{Name: "c"},
	}
	msgs := []Message{
		{Key: "a2", Group: "a", At: 2, Seq: 0}, // 入队早、业务时间晚
		{Key: "a1", Group: "a", At: 1, Seq: 1}, // 补录：入队晚、业务时间早
		{Key: "b1", Group: "b", At: 0, Seq: 2},
		{Key: "c1", Group: "c", At: 0, Seq: 3},
	}

	// 按入队序：组内业务时间倒置。
	p := mustBuild(t, ByEnqueue, groups, msgs)
	o := p.Order()
	if !(indexOf(o, "a2") < indexOf(o, "a1")) {
		t.Fatalf("按入队序应把晚到的 a1 排到 a2 之后：%v", keys(o))
	}

	// 仅按业务时间：b 在 a 完成前出现，依赖倒置。
	p = mustBuild(t, ByBusinessTime, groups, msgs)
	o = p.Order()
	if indexOf(o, "b1") >= indexOf(o, "a1") {
		t.Fatalf("仅按业务时间应把 b1 与 a1 交错：%v", keys(o))
	}
	if indexOf(o, "a1") >= indexOf(o, "a2") {
		t.Fatalf("同组内应按业务时间：%v", keys(o))
	}

	// 业务时间+拓扑：组内保序、依赖组整组先完成。
	p = mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	o = p.Order()
	if indexOf(o, "a1") >= indexOf(o, "a2") {
		t.Fatalf("组内应按业务时间：%v", keys(o))
	}
	if indexOf(o, "a2") >= indexOf(o, "b1") {
		t.Fatalf("b 必须在 a 整组之后：%v", keys(o))
	}
	if indexOf(o, "c1") >= indexOf(o, "b1") {
		t.Fatalf("c 与 a/b 互不依赖，应按注册序出现：%v", keys(o))
	}
	if got := p.Levels(); len(got) != 2 || len(got[0]) != 2 || len(got[1]) != 1 {
		t.Fatalf("依赖分层不对：%v", got)
	}
}

func keys(ms []Message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Key
	}
	return out
}

func indexOf(ms []Message, key string) int {
	for i, m := range ms {
		if m.Key == key {
			return i
		}
	}
	return -1
}

// TestTopoRuleBeatsBaselines 用两千条积压做对照，核对成功率。
func TestTopoRuleBeatsBaselines(t *testing.T) {
	w := SampleWorkload(2000, 60)
	got := map[Rule]SimResult{}
	for _, rule := range []Rule{ByEnqueue, ByBusinessTime, ByBusinessTimeTopo} {
		p := mustBuild(t, rule, w.Groups, w.Messages)
		s := Simulate(p, p.Order())
		if s.Total != 2000 {
			t.Fatalf("消息总数不对：%d", s.Total)
		}
		got[rule] = s
	}
	// 两版基线都在三成上下，且失败维度不同。
	for _, rule := range []Rule{ByEnqueue, ByBusinessTime} {
		s := got[rule]
		if s.Failed != 600 || s.Succeeded != 1400 {
			t.Fatalf("%s 应失败 600 条（三成）：%+v", rule, s)
		}
		if s.SuccessRate() >= 0.75 {
			t.Fatalf("%s 成功率应约为 70%%：%.1f%%", rule, s.SuccessRate()*100)
		}
	}
	if got[ByEnqueue].WithinGroup != 600 || got[ByEnqueue].Dependency != 0 {
		t.Fatalf("按入队序的失败应全部归为组内乱序：%+v", got[ByEnqueue])
	}
	if got[ByBusinessTime].Dependency != 600 || got[ByBusinessTime].WithinGroup != 0 {
		t.Fatalf("仅按业务时间的失败应全部归为依赖未就绪：%+v", got[ByBusinessTime])
	}
	if s := got[ByBusinessTimeTopo]; s.Failed != 0 || s.Succeeded != 2000 {
		t.Fatalf("业务时间+依赖拓扑应 100%% 成功：%+v", s)
	}
}

// TestSimulateClassifiesCauses 核对失败原因的归类。
func TestSimulateClassifiesCauses(t *testing.T) {
	groups := []Group{{Name: "a"}, {Name: "b", Deps: []string{"a"}}}
	msgs := []Message{
		{Key: "a2", Group: "a", At: 2, Seq: 0},
		{Key: "a1", Group: "a", At: 1, Seq: 1},
		{Key: "b1", Group: "b", At: 1, Seq: 2},
	}
	p := mustBuild(t, ByEnqueue, groups, msgs)
	s := Simulate(p, p.Order())
	// a2 成功；a1 业务时间倒置失败；a 未完成，b1 依赖未就绪失败。
	if s.WithinGroup != 1 || s.Dependency != 1 || s.Succeeded != 1 {
		t.Fatalf("失败归类不对：%+v", s)
	}
}

func TestRunWithinGroupKeepsBusinessOrder(t *testing.T) {
	groups := []Group{{Name: "a"}}
	msgs := []Message{
		{Key: "a2", Group: "a", At: 2, Seq: 0},
		{Key: "a1", Group: "a", At: 1, Seq: 1},
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	var mu sync.Mutex
	var seen []string
	rep, err := p.Run(context.Background(), func(m Message) error {
		mu.Lock()
		seen = append(seen, m.Key)
		mu.Unlock()
		return nil
	}, Options{}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Succeeded != 2 || len(seen) != 2 || seen[0] != "a1" || seen[1] != "a2" {
		t.Fatalf("组内顺序或计数不对：%v %+v", seen, rep)
	}
}

// TestRunConcurrentDisabledGroups 同层互不依赖的分组应能并发。
func TestRunConcurrentDisabledGroups(t *testing.T) {
	// 每个分组等对方先到齐，只有并发才能不超时。
	var wg sync.WaitGroup
	wg.Add(2)
	groups := []Group{{Name: "a"}, {Name: "b"}}
	msgs := []Message{{Key: "a1", Group: "a", At: 1, Seq: 0}, {Key: "b1", Group: "b", At: 1, Seq: 1}}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	rep, err := p.Run(context.Background(), func(m Message) error {
		wg.Done()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
			return nil
		case <-time.After(3 * time.Second):
			return errors.New("未被并发调度")
		}
	}, Options{MaxConcurrency: 2}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 0 || rep.Succeeded != 2 {
		t.Fatalf("并发执行失败：%+v", rep)
	}
}

// TestRunRespectsDependencyBarrier 依赖组未完成前，依赖方不得开始。
func TestRunRespectsDependencyBarrier(t *testing.T) {
	groups := []Group{{Name: "a"}, {Name: "b", Deps: []string{"a"}}}
	msgs := []Message{
		{Key: "a1", Group: "a", At: 1, Seq: 0},
		{Key: "a2", Group: "a", At: 2, Seq: 1},
		{Key: "b1", Group: "b", At: 1, Seq: 2},
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	var mu sync.Mutex
	doneA := 0
	var sawBEarly bool
	rep, err := p.Run(context.Background(), func(m Message) error {
		mu.Lock()
		defer mu.Unlock()
		if m.Group == "b" && doneA < 2 {
			sawBEarly = true
		}
		if m.Group == "a" {
			doneA++
		}
		return nil
	}, Options{MaxConcurrency: 2}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if sawBEarly || rep.Succeeded != 3 {
		t.Fatalf("依赖屏障被打破：early=%v rep=%+v", sawBEarly, rep)
	}
}

// TestRunFailureStopsGroupAndBlocksDependents 失败组停在其断点，依赖组阻塞。
func TestRunFailureStopsGroupAndBlocksDependents(t *testing.T) {
	groups := []Group{{Name: "a"}, {Name: "b", Deps: []string{"a"}}, {Name: "c"}}
	msgs := []Message{
		{Key: "a1", Group: "a", At: 1, Seq: 0},
		{Key: "a2", Group: "a", At: 2, Seq: 1},
		{Key: "a3", Group: "a", At: 3, Seq: 2},
		{Key: "b1", Group: "b", At: 1, Seq: 3},
		{Key: "c1", Group: "c", At: 1, Seq: 4},
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	ran := map[string]int{}
	var mu sync.Mutex
	rep, err := p.Run(context.Background(), func(m Message) error {
		mu.Lock()
		ran[m.Key]++
		mu.Unlock()
		if m.Key == "a2" {
			return errors.New("boom")
		}
		return nil
	}, Options{}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 || rep.Blocked != 1 || rep.Succeeded != 2 {
		t.Fatalf("失败处理不对：%+v", rep)
	}
	if rep.Checkpoint.Cursors["a"] != 1 {
		t.Fatalf("a 组断点应停在失败条目之前：%+v", rep.Checkpoint)
	}
	// 失败条目本身下次要重放，不能计入游标；也不能重复执行 a3/b1。
	if ran["a3"] != 0 || ran["b1"] != 0 || ran["c1"] != 1 || ran["a2"] != 1 {
		t.Fatalf("执行集合不对：%v", ran)
	}
}

// TestCheckpointResumeExactlyOnce 中途停机后续放：已成功条目不重放，
// 两次运行累计成功数等于总数。
func TestCheckpointResumeExactlyOnce(t *testing.T) {
	w := SampleWorkload(30, 60)
	p := mustBuild(t, ByBusinessTimeTopo, w.Groups, w.Messages)
	var executed int32
	ctx, cancel := context.WithCancel(context.Background())
	rep1, err := p.Run(ctx, func(m Message) error {
		if atomic.AddInt32(&executed, 1) == 5 {
			cancel()
		}
		return nil
	}, Options{}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Succeeded != 5 {
		t.Fatalf("停机前应成功 5 条：%+v", rep1)
	}
	if !rep1.Stopped {
		t.Fatalf("应标记为停机：%+v", rep1)
	}
	if err := p.Validate(rep1.Checkpoint); err != nil {
		t.Fatalf("停机断点应有效：%v", err)
	}

	var again int32
	rep2, err := p.Run(context.Background(), func(m Message) error {
		atomic.AddInt32(&again, 1)
		return nil
	}, Options{}, rep1.Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if int(again) != len(w.Messages)-rep1.Succeeded {
		t.Fatalf("续放应只执行未完成部分：again=%d want=%d", again, len(w.Messages)-rep1.Succeeded)
	}
	// Report.Succeeded 是断点累计值：续放完成时即总数。
	if rep2.Succeeded != len(w.Messages) {
		t.Fatalf("续放完成后累计成功数应等于总数：%d != %d", rep2.Succeeded, len(w.Messages))
	}
	if rep2.Remaining != 0 {
		t.Fatalf("续放完成后不应有剩余：%+v", rep2)
	}
	if rep2.Checkpoint.Completed != len(w.Messages) {
		t.Fatalf("续放完成后的断点应覆盖全部：%+v", rep2.Checkpoint)
	}
}

// TestValidateRejectsBarrierCrossing 断点跨越依赖屏障必须拒绝续放。
func TestValidateRejectsBarrierCrossing(t *testing.T) {
	groups := []Group{{Name: "a"}, {Name: "b", Deps: []string{"a"}}}
	msgs := []Message{
		{Key: "a1", Group: "a", At: 1, Seq: 0},
		{Key: "b1", Group: "b", At: 1, Seq: 1},
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	cp := p.NewCheckpoint()
	cp.Cursors["b"] = 1
	cp.Completed = 1
	if err := p.Validate(cp); err == nil {
		t.Fatal("a 未完成时 b 已有进度，断点应被拒绝")
	}
	// 指纹不匹配也应拒绝。
	other := mustBuild(t, ByBusinessTimeTopo, groups, append(msgs, Message{Key: "x", Group: "a", At: 2, Seq: 2}))
	if err := other.Validate(cp); err == nil {
		t.Fatal("数据变化后旧断点应被拒绝")
	}
	// 一致的空断点应通过。
	if err := p.Validate(p.NewCheckpoint()); err != nil {
		t.Fatalf("空断点应有效：%v", err)
	}
}

// TestStopMidLoopAccountsInFlight 停机信号在当前条回调中发出时，该条
// 应计入断点，续放不得重放它。
func TestStopMidLoopAccountsInFlight(t *testing.T) {
	groups := []Group{{Name: "a"}}
	msgs := []Message{
		{Key: "a1", Group: "a", At: 1, Seq: 0},
		{Key: "a2", Group: "a", At: 2, Seq: 1},
		{Key: "a3", Group: "a", At: 3, Seq: 2},
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	ctx, cancel := context.WithCancel(context.Background())
	rep, err := p.Run(ctx, func(m Message) error {
		if m.Key == "a2" {
			cancel()
		}
		return nil
	}, Options{}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Succeeded != 2 || rep.Checkpoint.Cursors["a"] != 2 {
		t.Fatalf("停机条目应计入断点：%+v", rep)
	}
	var again int32
	if _, err := p.Run(context.Background(), func(m Message) error {
		if m.Key == "a1" || m.Key == "a2" {
			t.Fatalf("已成功条目不应重放：%s", m.Key)
		}
		atomic.AddInt32(&again, 1)
		return nil
	}, Options{}, rep.Checkpoint); err != nil {
		t.Fatal(err)
	}
	if again != 1 {
		t.Fatalf("续放应只执行 1 条：%d", again)
	}
}

// TestSaveFailureStopsReplay 断点落盘失败时必须停下，不能继续放。
func TestSaveFailureStopsReplay(t *testing.T) {
	groups := []Group{{Name: "a"}}
	msgs := make([]Message, 10)
	for i := range msgs {
		msgs[i] = Message{Key: fmt.Sprintf("k%d", i), Group: "a", At: int64(i), Seq: int64(i)}
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	var fails int32
	rep, err := p.Run(context.Background(), func(Message) error { return nil }, Options{
		Saver: replaySaverFunc(func(Checkpoint) error {
			if atomic.AddInt32(&fails, 1) == 3 {
				return errors.New("disk full")
			}
			return nil
		}),
	}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep.SaveErr == nil || !rep.Stopped {
		t.Fatalf("落盘失败应停机并记录错误：%+v", rep)
	}
	if rep.Succeeded != 3 {
		t.Fatalf("落盘失败后不应继续：%+v", rep)
	}
}

// replaySaverFunc 避免测试里再手写一个类型。
type replaySaverFunc func(Checkpoint) error

func (f replaySaverFunc) Save(cp Checkpoint) error { return f(cp) }

// TestRateLimiterSpacing 限速器按间隔放行，注入时钟后可在毫秒内验证。
func TestRateLimiterSpacing(t *testing.T) {
	now := time.Unix(0, 0)
	var sleeps []time.Duration
	l := &RateLimiter{
		interval: 10 * time.Millisecond,
		now:      func() time.Time { return now },
		sleep: func(d time.Duration) {
			sleeps = append(sleeps, d)
			now = now.Add(d)
		},
	}
	for i := 0; i < 4; i++ {
		l.Wait()
	}
	// 第一条立即放行，之后三条各等 10ms。
	if len(sleeps) != 3 {
		t.Fatalf("应有 3 次等待：%v", sleeps)
	}
	for _, d := range sleeps {
		if d != 10*time.Millisecond {
			t.Fatalf("等待间隔不对：%v", sleeps)
		}
	}
	// 空闲一段时间后不应继续按旧节奏追赶。
	now = now.Add(100 * time.Millisecond)
	sleeps = nil
	l.Wait()
	if len(sleeps) != 0 {
		t.Fatalf("空闲后应立即放行：%v", sleeps)
	}
}

// TestRunRateLimitCountsTicks 限速应作用于实际出队的每条消息。
func TestRunRateLimitCountsTicks(t *testing.T) {
	groups := []Group{{Name: "a"}}
	msgs := make([]Message, 50)
	for i := range msgs {
		msgs[i] = Message{Key: fmt.Sprintf("k%d", i), Group: "a", At: int64(i), Seq: int64(i)}
	}
	p := mustBuild(t, ByBusinessTimeTopo, groups, msgs)
	start := time.Now()
	rep, err := p.Run(context.Background(), func(Message) error { return nil },
		Options{MaxPerSec: 20}, p.NewCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Succeeded != 50 {
		t.Fatalf("应全部成功：%+v", rep)
	}
	// 50 条 @20/s ≈ 2.5s；放宽到 2s 只验证“确实被限速”。
	if time.Since(start) < 2*time.Second {
		t.Fatalf("未生效限速，耗时 %v", time.Since(start))
	}
}

// TestFileSaverRoundTrip 断点落盘后可原样读回。
func TestFileSaverRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/cp.json"
	cp := Checkpoint{Fingerprint: 42, Cursors: map[string]int{"a": 3}, Completed: 3}
	if err := (FileSaver{Path: path}).Save(cp); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCheckpoint(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Fingerprint != 42 || got.Cursors["a"] != 3 || got.Completed != 3 {
		t.Fatalf("round trip 不对：%+v", got)
	}
}
