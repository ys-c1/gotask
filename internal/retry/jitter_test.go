package retry

import (
	"math/rand"
	"testing"
)

// stubRand 按预设序列返回，便于确定性断言。
type stubRand struct {
	vals []float64
	i    int
}

func (s *stubRand) Float64() float64 {
	v := s.vals[s.i%len(s.vals)]
	s.i++
	return v
}

func TestSaturation(t *testing.T) {
	cases := []struct {
		q, c int
		want float64
	}{
		{0, 100, 0}, {50, 100, 0.5}, {100, 100, 1}, {150, 100, 1}, {-1, 100, 0}, {10, 0, 1},
	}
	for _, tc := range cases {
		if got := Saturation(tc.q, tc.c); got != tc.want {
			t.Fatalf("Saturation(%d,%d)=%v want %v", tc.q, tc.c, got, tc.want)
		}
	}
}

func TestAdaptiveAlpha(t *testing.T) {
	p := Plan{AlphaMin: 0.25, AlphaMax: 1.0}
	if got := p.AdaptiveAlpha(0, 100); got != 0.25 {
		t.Fatalf("短队列应收紧到 0.25，got %v", got)
	}
	if got := p.AdaptiveAlpha(100, 100); got != 1.0 {
		t.Fatalf("长队列应放宽到 1.0，got %v", got)
	}
	if got := p.AdaptiveAlpha(50, 100); got != 0.625 {
		t.Fatalf("半满应插值 0.625，got %v", got)
	}
}

func TestNoJitterMatchesLegacyDelays(t *testing.T) {
	p := Plan{BaseMS: 10, CapMS: 80, MaxTimes: 5, Mode: NoJitter}
	legacy := Delays(5, 10, 80)
	for attempt := 1; attempt <= 5; attempt++ {
		if got := p.NextDelay(attempt, 99, 100); got != legacy[attempt-1] {
			t.Fatalf("第 %d 轮：%d != 旧退避 %d", attempt, got, legacy[attempt-1])
		}
	}
	// 无 RNG 时即使声明了模式也必须退化为确定性退避。
	p2 := Plan{BaseMS: 10, CapMS: 80, Mode: FullJitter}
	if got := p2.NextDelay(2, 0, 100); got != 20 {
		t.Fatalf("无 RNG 应确定性退避，got %d", got)
	}
}

func TestFullJitterBoundsAndMean(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	p := Plan{BaseMS: 100, CapMS: 1000, Mode: FullJitter, AlphaMin: 1, AlphaMax: 1, R: r}
	const n = 20000
	var sum float64
	for i := 0; i < n; i++ {
		// 第 1 轮 d=100，α=1 → [0,200]，均值 100
		v := p.NextDelay(1, 100, 100)
		if v < 0 || v > 200 {
			t.Fatalf("full jitter 越界：%d", v)
		}
		sum += float64(v)
	}
	mean := sum / n
	if mean < 95 || mean > 105 {
		t.Fatalf("full jitter 均值应≈100，got %.2f", mean)
	}
}

func TestEqualJitterBoundsAndMean(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	p := Plan{BaseMS: 100, CapMS: 1000, Mode: EqualJitter, AlphaMin: 0.5, AlphaMax: 0.5, R: r}
	const n = 20000
	var sum float64
	for i := 0; i < n; i++ {
		// d=100, α=0.5 → [50,150]，均值 100
		v := p.NextDelay(1, 50, 100)
		if v < 50 || v > 150 {
			t.Fatalf("equal jitter 越界：%d", v)
		}
		sum += float64(v)
	}
	mean := sum / n
	if mean < 97 || mean > 103 {
		t.Fatalf("equal jitter 均值应≈100，got %.2f", mean)
	}
}

func TestCapClamp(t *testing.T) {
	// u=1 时 equal 抖动取上界 d(1+α)，cap 必须能截断。
	r := &stubRand{vals: []float64{1}}
	p := Plan{BaseMS: 100, CapMS: 120, Mode: EqualJitter, AlphaMin: 1, AlphaMax: 1, R: r}
	if got := p.NextDelay(1, 100, 100); got != 120 {
		t.Fatalf("应被 cap 截到 120，got %d", got)
	}
}

// TestJitterAnchoredAtEnqueue 是本问题的核心回归：
// 同一任务在不同“入队时刻队列快照”下必须得到不同幅度的抖动窗口，
// 证明抖动锚定在入队时刻且随队列长度自适应。
func TestJitterAnchoredAtEnqueue(t *testing.T) {
	r := &stubRand{vals: []float64{0.5}}
	p := Plan{BaseMS: 100, CapMS: 10000, Mode: EqualJitter, AlphaMin: 0.25, AlphaMax: 1, R: r}
	// u=0.5 → equal jitter 恒等于 d，改用 u=0/1 看窗口宽度差异更直观。
	r0 := &stubRand{vals: []float64{0}}
	r1 := &stubRand{vals: []float64{1}}
	lo := p
	lo.R = r0
	hi := p
	hi.R = r1
	// 短队列 α=0.25：窗口 [75,125]，宽 50
	if got := lo.NextDelay(1, 0, 100); got != 75 {
		t.Fatalf("短队列下界 got %d want 75", got)
	}
	if got := hi.NextDelay(1, 0, 100); got != 125 {
		t.Fatalf("短队列上界 got %d want 125", got)
	}
	// 长队列 α=1：窗口 [0,200]，宽 200 —— 同一批任务在长队列里被摊得更开
	if got := lo.NextDelay(1, 100, 100); got != 0 {
		t.Fatalf("长队列下界 got %d want 0", got)
	}
	if got := hi.NextDelay(1, 100, 100); got != 200 {
		t.Fatalf("长队列上界 got %d want 200", got)
	}
}
