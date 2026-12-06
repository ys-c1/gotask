package overload

import (
	"fmt"
	"math/rand"
)

// 事故窗口的固定规模（与题面数字对齐）：
//   - BacklogN = 20000：积压触顶时队列里已有的事件数（“积压到两万条”）；
//   - IncomingN = 5000：触顶后事故窗口内新到、需要裁决的事件数。
const (
	BacklogN    = 20000
	IncomingN   = 5000
	WindowTicks = 100 // 窗口 100 tick；1 tick=100ms 即 10 秒
)

// 四个上游源：三个可分级降速，一个同步第三方不可降速。
var canonicalSources = []Source{
	{Name: "src.pay", BaseRate: 12, Kind: ThrottleRate},    // 支付回调：可按档降速/重试
	{Name: "src.order", BaseRate: 12, Kind: ThrottleRate},  // 订单事件：可降速
	{Name: "src.track", BaseRate: 14, Kind: ThrottleRate},  // 埋点日志：可大幅降速
	{Name: "src.sync3p", BaseRate: 12, Kind: ThrottleNone}, // 同步第三方回调：无流控，不能压
}

// highCyclePos 是 50 个位置周期里的 13 个高价值位置：13/50 = 26%。
// 事故复盘语料按入队序号周期复原“丢弃窗内高价值占比两成六”的现场构成；
// 周期模式让每个完整周期切片的占比都精确等于 0.26，不依赖仿真偶然结果。
// 位置 49 在周期末尾：语料最后一条 EV-4999 的序号模 50 恰为 49，
// 对应题面“最新的一条高价值事件被丢了”。
var highCyclePos = map[int]bool{
	0: true, 4: true, 8: true, 12: true, 16: true, 20: true, 24: true,
	28: true, 32: true, 36: true, 40: true, 44: true, 49: true,
}

// Scenario 是一次可复现的过载事故场景：参数 + 源画像 + 初始积压 + 窗口新到。
type Scenario struct {
	Name     string
	Cfg      Config
	Sources  []Source
	Backlog  []Event
	Incoming []Event
}

// SourceKind 返回源的降速能力；未知源按不可降速处理（保守：不允许无限反压）。
func (s *Scenario) SourceKind(name string) ThrottleKind {
	for _, src := range s.Sources {
		if src.Name == name {
			return src.Kind
		}
	}
	return ThrottleNone
}

// IncidentScenario 返回题面事故的标准确定性场景。
func IncidentScenario() *Scenario {
	cfg, _ := DefaultConfig().Validate()
	srcs := make([]Source, len(canonicalSources))
	copy(srcs, canonicalSources)

	backlog := make([]Event, BacklogN)
	for j := 0; j < BacklogN; j++ {
		v := ValueLow
		switch {
		case j%20 == 0:
			v = ValueHigh // 5% 高价值积压
		case j%4 == 0:
			v = ValueMedium // 其余 20% 中价值
		}
		ttl := 0
		// 短存活窗口只赋给低价值的可过期事件（埋点/日志类）；高价值的
		// 支付/风控事件不会在十几秒内过期，避免“过期优先”误伤高价值。
		if j%50 == 0 && v == ValueLow {
			ttl = 100
		}
		backlog[j] = Event{
			ID:        fmt.Sprintf("BL-%05d", j),
			Topic:     "backlog/" + srcs[j%len(srcs)].Name,
			Source:    srcs[j%len(srcs)].Name,
			Value:     v,
			Truth:     v, // 事故复盘语料中控制器可见分与事后真实价值一致
			EnqueueAt: -(20 + j%180),
			TTL:       ttl,
			Payload:   fmt.Sprintf("backlog-payload-%d", j),
		}
	}

	incoming := make([]Event, IncomingN)
	for i := 0; i < IncomingN; i++ {
		pos := i % 50
		v := ValueLow
		if highCyclePos[pos] {
			v = ValueHigh
		} else if i%3 == 0 {
			v = ValueMedium
		}
		// 均匀到达：每 tick 50 条，恰好一个价值周期；序号连续保证确定性。
		at := i / (IncomingN / WindowTicks)
		incoming[i] = Event{
			ID:        fmt.Sprintf("EV-%05d", i),
			Topic:     "stream/" + srcs[i%len(srcs)].Name,
			Source:    srcs[i%len(srcs)].Name,
			Value:     v,
			Truth:     v,
			EnqueueAt: at,
			TTL:       0,
			Payload:   fmt.Sprintf("incoming-payload-%d", i),
		}
	}

	return &Scenario{
		Name:     "事故回放：积压 20000，窗口 100 tick，新到 5000",
		Cfg:      cfg,
		Sources:  srcs,
		Backlog:  backlog,
		Incoming: incoming,
	}
}

// GenerateIncoming 用固定种子生成一份随机到达语料，供性质测试与扫参使用。
// n 条事件均匀散布在 window 个 tick，源/价值按加权随机抽取；
// seed 固定时结果完全可复现。
func GenerateIncoming(seed int64, n, window int, sources []Source) []Event {
	r := rand.New(rand.NewSource(seed))
	if window <= 0 {
		window = 100
	}
	if len(sources) == 0 {
		sources = canonicalSources
	}
	out := make([]Event, n)
	for i := 0; i < n; i++ {
		src := sources[r.Intn(len(sources))]
		roll := r.Intn(100)
		v := ValueLow
		switch {
		case roll < 15:
			v = ValueHigh // 随机语料约 15% 高价值
		case roll < 45:
			v = ValueMedium
		}
		out[i] = Event{
			ID:        fmt.Sprintf("RND-%d-%05d", seed, i),
			Topic:     "rand/" + src.Name,
			Source:    src.Name,
			Value:     v,
			Truth:     v,
			EnqueueAt: r.Intn(window),
			TTL:       0,
		}
	}
	return out
}
