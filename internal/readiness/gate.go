// 就绪闸门：每个批次一个，信号/查表驱动放行，等待有超时，数据一直不到就告警。
package readiness

import (
	"fmt"

	"gotask/internal/model"
)

// 闸门状态。
const (
	Waiting = "waiting" // 到点但数据未齐，等待就绪信号
	Ready   = "ready"   // 全部上游就绪，可以开跑
	Fired   = "fired"   // 数据一直不到，超时告警
)

// Alert 是一次超时告警。
type Alert struct {
	Batch   string
	Missing []string // 超时时刻仍未就绪的上游
	At      int
}

// AlertSink 接收告警，nil 表示只记录不转发。
type AlertSink interface {
	Notify(Alert)
}

// Gate 管一个批次的就绪等待，状态只能由数据信号推进，不被时钟直接放行。
type Gate struct {
	batch    string
	sources  map[string]bool
	openedAt int
	timeout  int
	state    string
	readyAt  int
	alerts   []Alert
	sink     AlertSink
}

// NewGate 建闸门。sources 为必须全部就绪的上游，timeout 为等待上限（秒）。
func NewGate(batch string, sources []string, openedAt, timeout int, sink AlertSink) (*Gate, error) {
	if batch == "" || len(sources) == 0 || timeout <= 0 {
		return nil, fmt.Errorf("%w: 批次、上游或超时参数非法", model.ErrBadOption)
	}
	set := make(map[string]bool, len(sources))
	for _, s := range sources {
		if s == "" {
			return nil, fmt.Errorf("%w: 上游名为空", model.ErrBadOption)
		}
		set[s] = true
	}
	return &Gate{
		batch:    batch,
		sources:  set,
		openedAt: openedAt,
		timeout:  timeout,
		state:    Waiting,
		sink:     sink,
	}, nil
}

// MarkReady 由数据信号（或就绪表查询确认）推进；重复标记幂等，不产生额外动作。
func (g *Gate) MarkReady(source string, now int) {
	if g.state != Waiting {
		return
	}
	if !g.sources[source] {
		return
	}
	delete(g.sources, source)
	if len(g.sources) == 0 {
		g.state = Ready
		g.readyAt = now
	}
}

// Poll 用就绪表一次性核对全部上游，等价于逐源 MarkReady。
func (g *Gate) Poll(t *Table, now int) {
	if g.state != Waiting {
		return
	}
	for s := range g.sources {
		if t.Ready(s, g.batch) {
			g.MarkReady(s, now)
		}
	}
}

// Tick 只推进超时检查：时钟本身永远不能把状态变成 Ready。
// 到超时仍未就绪则告警一次并定格 Fired；已终态（Ready/Fired）保持不变。
func (g *Gate) Tick(now int) string {
	if g.state != Waiting {
		return g.state
	}
	if now-g.openedAt < g.timeout {
		return g.state
	}
	missing := make([]string, 0, len(g.sources))
	for s := range g.sources {
		missing = append(missing, s)
	}
	a := Alert{Batch: g.batch, Missing: missing, At: now}
	g.alerts = append(g.alerts, a)
	if g.sink != nil {
		g.sink.Notify(a)
	}
	g.state = Fired
	return g.state
}

// Delay 是放行相对名义到点的额外等待时长；未就绪返回 false。
func (g *Gate) Delay() (int, bool) {
	if g.state != Ready {
		return 0, false
	}
	return g.readyAt - g.openedAt, true
}

// State 返回当前状态。
func (g *Gate) State() string { return g.state }

// Alerts 返回已发出的告警。
func (g *Gate) Alerts() []Alert { return append([]Alert(nil), g.alerts...) }
