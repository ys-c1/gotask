package priority

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// AlertKind 是告警类型。
const (
	AlertStarvation = "starvation" // 队列中存在等待超过阈值的任务
)

// Alert 是一条饥饿告警。
type Alert struct {
	At        int    // 检测时刻（秒）
	Kind      string // AlertStarvation
	Class     string // 分组（可能为空）
	Priority  int    // 基础优先级
	ID        string // 最老/等待最久的任务 ID
	Wait      int    // 已等待秒数
	Threshold int    // 饥饿阈值（秒）
	Message   string
}

// ClassStats 是单个优先级分组的累计统计。
type ClassStats struct {
	Class        string
	Priority     int
	Submitted    int64
	Served       int64
	WaitSum      int64 // 已调度任务等待时长之和（秒）
	WaitMax      int   // 已调度任务最大等待（秒）
	Starved      int64 // 调度时等待已达阈值的任务数
	Aged         int64 // 调度时有效分高于基础分（老化确实生效）的任务数
	QueueDepth   int64 // 最近一次 Scan 时队列内该组任务数
	MaxQueueWait int   // 最近一次 Scan 时队列内该组最大等待（秒）
	Alerts       int64 // 该组触发的饥饿告警次数（含冷却）
}

// MeanWait 返回平均等待秒数；无已调度任务时为 0。
func (s *ClassStats) MeanWait() float64 {
	if s.Served == 0 {
		return 0
	}
	return float64(s.WaitSum) / float64(s.Served)
}

// Snapshot 是监控快照。
type Snapshot struct {
	At       int
	Stats    map[string]*ClassStats
	Alerts   []Alert
	AlertCnt int64
}

// Monitor 收集调度指标并做饥饿检测。
//
// 用法：
//   - 任务入队时调 ObserveSubmit；
//   - 每次 Pop 后调 ObservePop（记录等待、累计饥饿/老化计数）；
//   - 每个调度周期调 Scan(now, q)，对仍在队列里等待过久的任务发告警；
//   - 需要接 Prometheus 时用 RenderPrometheus 或 Handler。
//
// Monitor 自身带一把互斥锁，可被采集 goroutine 与调度 goroutine 并发使用。
type Monitor struct {
	mu        sync.Mutex
	threshold int
	cooldown  int // 同一分组两次告警的最小间隔（秒）

	stats  map[string]*ClassStats
	alerts []Alert
	sink   func(Alert)

	lastAlertAt map[string]int
	alertTotal  int64
	lastScanAt  int
}

// NewMonitor 建监控器。starveThreshold 为饥饿阈值（秒），
// 任务等待达到该值即记为饥饿；cooldownSec 为同组告警冷却（秒，<=0 取阈值）。
func NewMonitor(starveThreshold, cooldownSec int) *Monitor {
	if starveThreshold <= 0 {
		starveThreshold = 3600
	}
	if cooldownSec <= 0 {
		cooldownSec = starveThreshold
	}
	return &Monitor{
		threshold:   starveThreshold,
		cooldown:    cooldownSec,
		stats:       map[string]*ClassStats{},
		lastAlertAt: map[string]int{},
	}
}

// Threshold 返回饥饿阈值。
func (m *Monitor) Threshold() int { return m.threshold }

// SetSink 设置告警外发回调（如日志、webhook、告警平台）。
func (m *Monitor) SetSink(f func(Alert)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sink = f
}

// key 生成分组键：优先 Class，否则用优先级。
func keyOf(it *Item) string {
	if it.Class != "" {
		return it.Class
	}
	return fmt.Sprintf("p%d", it.Priority)
}

func (m *Monitor) statLocked(it *Item) *ClassStats {
	k := keyOf(it)
	s, ok := m.stats[k]
	if !ok {
		s = &ClassStats{Class: it.Class, Priority: it.Priority}
		if s.Class == "" {
			s.Class = k
		}
		m.stats[k] = s
	}
	// 同一分组可能出现不同 Priority（理论上 Class 与 Priority 一一对应），
	// 保留首次见到的 Priority，并用更大值兜底。
	if it.Priority != 0 && s.Priority == 0 {
		s.Priority = it.Priority
	}
	return s
}

// ObserveSubmit 记录任务入队。
func (m *Monitor) ObserveSubmit(it *Item) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statLocked(it).Submitted++
}

// ObservePop 记录一次调度。wait 为该任务从入队到被选中的等待秒数；
// score 为选中时的有效优先级（用于判断老化是否生效）。
func (m *Monitor) ObservePop(it *Item, now, wait int, score float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.statLocked(it)
	s.Served++
	s.WaitSum += int64(wait)
	if wait > s.WaitMax {
		s.WaitMax = wait
	}
	if wait >= m.threshold {
		s.Starved++
	}
	if score > float64(it.Priority)+1e-9 {
		s.Aged++
	}
}

// Scan 扫描当前队列，对等待达到阈值的分组产生饥饿告警（带冷却）。
// 返回本次新产生的告警。建议每个调度 tick 调用一次。
func (m *Monitor) Scan(now int, q *Queue) []Alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastScanAt = now

	type worst struct {
		it   *Item
		wait int
	}
	worstByKey := map[string]*worst{}
	depthByKey := map[string]int64{}
	for i := range q.items {
		it := q.items[i]
		k := keyOf(it)
		depthByKey[k]++
		w := now - it.EnqueuedAt
		if w < 0 {
			w = 0
		}
		cur, ok := worstByKey[k]
		if !ok || w > cur.wait || (w == cur.wait && it.EnqueuedAt < cur.it.EnqueuedAt) {
			worstByKey[k] = &worst{it: it, wait: w}
		}
	}

	var fresh []Alert
	keys := make([]string, 0, len(worstByKey))
	for k := range worstByKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		w := worstByKey[k]
		s := m.statLocked(w.it)
		s.QueueDepth = depthByKey[k]
		s.MaxQueueWait = w.wait
		if w.wait < m.threshold {
			continue
		}
		if last, ok := m.lastAlertAt[k]; ok && now-last < m.cooldown {
			continue
		}
		m.lastAlertAt[k] = now
		s.Alerts++
		m.alertTotal++
		a := Alert{
			At:        now,
			Kind:      AlertStarvation,
			Class:     s.Class,
			Priority:  w.it.Priority,
			ID:        w.it.ID,
			Wait:      w.wait,
			Threshold: m.threshold,
			Message: fmt.Sprintf("分组 %s 任务 %s 已等待 %ds 超过饥饿阈值 %ds（老化系数可能过小或高优持续饱和）",
				s.Class, w.it.ID, w.wait, m.threshold),
		}
		m.alerts = append(m.alerts, a)
		fresh = append(fresh, a)
		if m.sink != nil {
			m.sink(a)
		}
	}
	// 对没有积压的分组把深度/最大等待归零，便于 gauge 反映实时状态。
	for k, s := range m.stats {
		if _, ok := depthByKey[k]; !ok {
			s.QueueDepth = 0
			s.MaxQueueWait = 0
		}
	}
	return fresh
}

// Alerts 返回迄今全部告警的拷贝。
func (m *Monitor) Alerts() []Alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Alert, len(m.alerts))
	copy(out, m.alerts)
	return out
}

// Snapshot 返回指标快照。
func (m *Monitor) Snapshot(now int) Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := Snapshot{At: now, Stats: map[string]*ClassStats{}, Alerts: make([]Alert, len(m.alerts)), AlertCnt: m.alertTotal}
	for k, s := range m.stats {
		cp := *s
		snap.Stats[k] = &cp
	}
	copy(snap.Alerts, m.alerts)
	return snap
}

// RenderPrometheus 输出 Prometheus 文本格式指标（无第三方依赖）。
func (m *Monitor) RenderPrometheus() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	b.WriteString("# HELP gotask_priority_tasks_submitted_total 入队任务总数\n")
	b.WriteString("# TYPE gotask_priority_tasks_submitted_total counter\n")
	b.WriteString("# HELP gotask_priority_tasks_served_total 已调度任务总数\n")
	b.WriteString("# TYPE gotask_priority_tasks_served_total counter\n")
	b.WriteString("# HELP gotask_priority_wait_seconds_sum 已调度任务等待时长总和（秒）\n")
	b.WriteString("# TYPE gotask_priority_wait_seconds_sum counter\n")
	b.WriteString("# HELP gotask_priority_wait_seconds_max 已调度任务最大等待时长（秒）\n")
	b.WriteString("# TYPE gotask_priority_wait_seconds_max gauge\n")
	b.WriteString("# HELP gotask_priority_starved_total 等待达到饥饿阈值的调度任务数\n")
	b.WriteString("# TYPE gotask_priority_starved_total counter\n")
	b.WriteString("# HELP gotask_priority_aged_total 老化分实际高于基础优先级的任务数\n")
	b.WriteString("# TYPE gotask_priority_aged_total counter\n")
	b.WriteString("# HELP gotask_priority_queue_depth 当前队列任务数\n")
	b.WriteString("# TYPE gotask_priority_queue_depth gauge\n")
	b.WriteString("# HELP gotask_priority_queue_max_wait_seconds 当前队列最大等待时长（秒）\n")
	b.WriteString("# TYPE gotask_priority_queue_max_wait_seconds gauge\n")
	b.WriteString("# HELP gotask_priority_starvation_alerts_total 饥饿告警次数\n")
	b.WriteString("# TYPE gotask_priority_starvation_alerts_total counter\n")

	keys := make([]string, 0, len(m.stats))
	for k := range m.stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := m.stats[k]
		labels := fmt.Sprintf(`class=%q,priority=%d`, s.Class, s.Priority)
		fmt.Fprintf(&b, "gotask_priority_tasks_submitted_total{%s} %d\n", labels, s.Submitted)
		fmt.Fprintf(&b, "gotask_priority_tasks_served_total{%s} %d\n", labels, s.Served)
		fmt.Fprintf(&b, "gotask_priority_wait_seconds_sum{%s} %d\n", labels, s.WaitSum)
		fmt.Fprintf(&b, "gotask_priority_wait_seconds_max{%s} %d\n", labels, s.WaitMax)
		fmt.Fprintf(&b, "gotask_priority_starved_total{%s} %d\n", labels, s.Starved)
		fmt.Fprintf(&b, "gotask_priority_aged_total{%s} %d\n", labels, s.Aged)
		fmt.Fprintf(&b, "gotask_priority_queue_depth{%s} %d\n", labels, s.QueueDepth)
		fmt.Fprintf(&b, "gotask_priority_queue_max_wait_seconds{%s} %d\n", labels, s.MaxQueueWait)
	}
	fmt.Fprintf(&b, "gotask_priority_starvation_alerts_total %d\n", m.alertTotal)
	return b.String()
}

// Handler 返回 /metrics 的 HTTP handler，可直接挂到 http.ServeMux。
func (m *Monitor) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(m.RenderPrometheus()))
	})
}
