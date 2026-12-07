package readiness

import (
	"testing"

	"gotask/internal/model"
)

type testSink struct{ got []Alert }

func (s *testSink) Notify(a Alert) { s.got = append(s.got, a) }

func jitterSources(names ...string) []Source {
	out := make([]Source, 0, len(names))
	for _, n := range names {
		out = append(out, Source{Name: n, Jitter: true, HasReadyAPI: true})
	}
	return out
}

// 条件集合：C1/C2/C3 任一命中即强制，豁免路径可只看时间。
func TestMustCheckConditions(t *testing.T) {
	cases := []struct {
		name       string
		spec       TaskSpec
		want       string
		hitAtLeast int
	}{
		{
			name: "C1 漂移+空读算零，必须检查",
			spec: TaskSpec{
				Name: "daily-sum", ReadsInput: true,
				AllUpstream: jitterSources("orders"),
			},
			want: CheckRequired, hitAtLeast: 2, // C1 与 C2 同时命中
		},
		{
			name: "C3 双源汇合，必须检查",
			spec: TaskSpec{
				Name: "join", ReadsInput: true,
				AllUpstream: []Source{
					{Name: "a", Jitter: false, EmptyValid: true, HasReadyAPI: true},
					{Name: "b", Jitter: false, EmptyValid: true, HasReadyAPI: true},
				},
			},
			want: CheckRequired, hitAtLeast: 1,
		},
		{
			name: "有 SLA 且空读可识别，可豁免",
			spec: TaskSpec{
				Name: "clock-job", ReadsInput: true,
				AllUpstream: []Source{{Name: "tick", Jitter: false, EmptyValid: true, HasReadyAPI: true}},
			},
			want: CheckOptional, hitAtLeast: 0,
		},
		{
			name:       "无输入，可豁免",
			spec:       TaskSpec{Name: "heartbeat"},
			want:       CheckOptional,
			hitAtLeast: 0,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			verdict, reasons := MustCheck(c.spec)
			if verdict != c.want {
				t.Fatalf("结论应为 %s，实为 %s（%v）", c.want, verdict, reasons)
			}
			if verdict == CheckRequired && len(reasons) < c.hitAtLeast {
				t.Fatalf("命中条件数不足：%v", reasons)
			}
		})
	}
}

// 必须检查却没有就绪信号源时，禁止放行，不能靠重试碰运气。
func TestEnsureSignalReadyGap(t *testing.T) {
	spec := TaskSpec{
		Name: "daily-sum", ReadsInput: true,
		AllUpstream: []Source{{Name: "orders", Jitter: true, HasReadyAPI: false}},
	}
	if err := EnsureSignalReady(spec); err == nil {
		t.Fatal("无就绪信号源应报错，要求先补齐就绪表")
	}
	spec.AllUpstream[0].HasReadyAPI = true
	if err := EnsureSignalReady(spec); err != nil {
		t.Fatalf("信号源齐备应放行：%v", err)
	}
}

// 就绪信号可重复投递，调度侧按幂等处理，重投不改变状态。
func TestSignalRedeliveryIdempotent(t *testing.T) {
	log := NewLog()
	sig := Signal{ID: "b001/orders", Source: "orders", Batch: "b001", IssuedAt: 100}
	dup, err := log.Receive(sig)
	if err != nil || dup {
		t.Fatalf("首投不应重复：dup=%v err=%v", dup, err)
	}
	for i := 0; i < 3; i++ { // 重投三遍
		dup, err := log.Receive(sig)
		if err != nil || !dup {
			t.Fatalf("重投应识别为重复：第 %d 遍 dup=%v", i+1, dup)
		}
	}
	if log.Len() != 1 {
		t.Fatalf("去重后应只剩 1 条，实为 %d", log.Len())
	}
	if !log.Has("orders", "b001") {
		t.Fatal("应能查到已收信号")
	}
	if _, err := log.Receive(Signal{Source: "x", Batch: "y"}); err == nil {
		t.Fatal("缺幂等键应报错")
	}
}

// 就绪表主动查询：全部到齐才放行，未到齐返回缺失方。
func TestTableAllReadyAndWait(t *testing.T) {
	tbl := NewTable(Pair{Source: "a", Batch: "b1", Ready: true})
	if missing, ok := tbl.AllReady([]string{"a", "b"}, "b1"); ok || missing != "b" {
		t.Fatalf("b 未就绪应报缺失：missing=%s ok=%v", missing, ok)
	}
	tbl.Mark("b", "b1")
	if _, ok := tbl.AllReady([]string{"a", "b"}, "b1"); !ok {
		t.Fatal("全部标记后应就绪")
	}
	tbl.Mark("b", "b1") // 重复登记保持幂等
	if !tbl.Ready("b", "b1") {
		t.Fatal("重复登记不应翻转状态")
	}

	// Wait：到齐前显式轮询等待，超 deadline 报错而不是盲跑
	now := 0
	clock := func(step int) int { now += step; return now }
	tbl2 := NewTable()
	if err := tbl2.Wait([]string{"a"}, "b2", 0, 5, 2, clock); err != model.ErrReadyTimeout {
		t.Fatalf("一直不到应超时，实为 %v", err)
	}
	// 轮询第三跳时落库：时钟回调驱动，确定性无并发
	tbl3 := NewTable()
	now = 0
	ticks := 0
	clock3 := func(step int) int {
		now += step
		ticks++
		if ticks == 3 {
			tbl3.Mark("a", "b2")
		}
		return now
	}
	if err := tbl3.Wait([]string{"a"}, "b2", 0, 10, 2, clock3); err != nil {
		t.Fatalf("轮询期间落库应成功：%v", err)
	}
}

// 时钟只推进超时，绝不直接放行；数据一直不到要告警且只告一次。
func TestGateTimeoutAlerts(t *testing.T) {
	sink := &testSink{}
	g, err := NewGate("b1", []string{"a", "b"}, 100, 20, sink)
	if err != nil {
		t.Fatal(err)
	}
	if g.Tick(110) != Waiting {
		t.Fatal("未到超时应继续等待")
	}
	g.MarkReady("a", 115)
	g.MarkReady("a", 115) // 重复标记幂等
	if g.State() != Waiting {
		t.Fatal("只到一源不应放行")
	}
	if g.Tick(119) != Waiting {
		t.Fatal("19 秒未到 20 秒超时线")
	}
	if g.Tick(120) != Fired {
		t.Fatal("到超时应告警定格")
	}
	g.Tick(130) // 数据事后到达也不能翻转
	g.MarkReady("b", 130)
	if g.State() != Fired {
		t.Fatal("告警后状态不可翻转")
	}
	if len(sink.got) != 1 || len(sink.got[0].Missing) != 1 || sink.got[0].Missing[0] != "b" {
		t.Fatalf("应只告一次且指明缺失方：%+v", sink.got)
	}
}

// 就绪只能由数据信号触发：到点后无信号时 Tick 多少次都不放行。
func TestGateOnlySignalOpens(t *testing.T) {
	g, _ := NewGate("b1", []string{"a"}, 0, 100, nil)
	for now := 0; now < 100; now++ {
		if g.Tick(now) != Waiting {
			t.Fatalf("无数据信号，时刻 %d 不应放行", now)
		}
	}
	if _, ok := g.Delay(); ok {
		t.Fatal("未就绪不应有延迟值")
	}
	g.MarkReady("a", 37)
	if g.State() != Ready {
		t.Fatal("信号到达才应放行")
	}
	d, ok := g.Delay()
	if !ok || d != 37 {
		t.Fatalf("额外等待应为 37，实为 %d/%v", d, ok)
	}
}

// 两版摊开：时间版空读 23 次（23%），就绪版零空读；21 轮等待后拯救、2 轮超时告警。
func TestCompareReconcilesEmptyAndLatency(t *testing.T) {
	cfg := BuildConfig{
		Rounds: 100, Every: 3600, LateFraction: 0.21, MissingFraction: 0.02,
		TimeoutTicks: 20, MaxLateTicks: 19, Seed: 42, Sources: []string{"orders"},
	}
	rounds, late := BuildRounds(cfg)
	if late != 21 {
		t.Fatalf("构造出的滞后轮次应为 21，实为 %d", late)
	}
	to := RunTimeOnly(rounds)
	if to.Empty != 23 { // 21 滞后 + 2 永不落库
		t.Fatalf("时间版空读应为 23，实为 %d", to.Empty)
	}
	if got := to.EmptyRate(); got != 0.23 {
		t.Fatalf("空读占比应为 23%%，实为 %.3f", got)
	}
	c := Compare(rounds, cfg.Sources, cfg.Every, cfg.TimeoutTicks)
	if c.Gated.Empty != 0 {
		t.Fatalf("就绪版不应有空读，实为 %d", c.Gated.Empty)
	}
	if c.EmptyAvoided != to.Empty {
		t.Fatalf("应消除全部 %d 次空读，实为 %d", to.Empty, c.EmptyAvoided)
	}
	if c.Gated.Alerts != 2 || c.Gated.TimedOut != 2 {
		t.Fatalf("2 个永不落库轮次应各告警一次：alerts=%d timeout=%d", c.Gated.Alerts, c.Gated.TimedOut)
	}
	// 被拯救的 21 轮：每轮等待 = 实际落库滞后秒数，全部为正且不超过超时
	saved, waited, waitedRounds := 0, 0, 0
	for _, r := range c.Gated.Rounds {
		if !r.TimedOut {
			saved++
			if r.Wait > 0 {
				waitedRounds++
				waited += r.Wait
				if r.Wait > cfg.TimeoutTicks {
					t.Fatalf("等待不应超过超时：%+v", r)
				}
			}
		}
	}
	if saved != 98 || waitedRounds != 21 {
		t.Fatalf("应拯救 98 轮、其中 21 轮产生等待，实为 saved=%d waited=%d", saved, waitedRounds)
	}
	if c.AvgWaitDelta != float64(waited)/21 {
		t.Fatalf("平均等待核对不上：%.3f vs %.3f", c.AvgWaitDelta, float64(waited)/21)
	}
	if c.MaxWait <= 0 || c.MaxWait > cfg.TimeoutTicks {
		t.Fatalf("最大等待越界：%d", c.MaxWait)
	}
}

// 多源场景：必须全部到齐，部分到齐同样不放行。
func TestGatedMultiSource(t *testing.T) {
	rounds := []Round{{
		ID: "b1", DueAt: 100,
		Arrival: map[string]int{"a": 105, "b": 108},
	}}
	res := RunGated(rounds, []string{"a", "b"}, 10, 50)
	if res.TimedOut != 0 || len(res.Rounds) != 1 || res.Rounds[0].Wait != 8 {
		t.Fatalf("应在 108 放行、等待 8：%+v", res.Rounds)
	}
}
