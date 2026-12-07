package backfill

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"gotask/internal/bizday"
	"gotask/internal/model"
)

// Round 是一个应补跑的调度轮次（周期网格上的一个触发点）。
type Round struct {
	ID     string        // 轮次标识；为空时用 租户@UTC时刻 生成
	Tenant string        // 租户，业务日切按租户口径解析
	At     time.Time     // 轮次发生时刻（UTC 或带时区均可，内部换算到租户本地墙钟）
	Period time.Duration // 调度周期（1h/6h/24h），用于批次统计与排序
}

// Task 是进入补跑队列的任务，携带业务日标签——
// 队列按 (租户, BusinessDay) 分批的唯一依据。
// 标签在入队时由 bizday.Center 当前快照打出，并记录所用 cutoff 与配置版本，
// 这样配置中心改口径后可以追溯每条标签是哪一版口径产生的。
type Task struct {
	ID            string    `json:"id"`
	Tenant        string    `json:"tenant"`
	RoundAt       time.Time `json:"round_at"`
	Period        time.Duration
	BusinessDay   string    `json:"business_day"`   // 业务日标签 YYYY-MM-DD（归属正确口径）
	NaturalDay    string    `json:"natural_day"`    // 租户本地自然日，仅用于对账/审计
	Cutoff        string    `json:"cutoff"`         // 打标时使用的租户 cutoff
	ConfigVersion int       `json:"config_version"` // 打标时的配置中心版本
	TaggedAt      time.Time `json:"tagged_at"`      // 打标时间
}

// Tag 用配置快照给单个轮次打业务日标签。
func Tag(r Round, cfg *bizday.Config) (Task, error) {
	if cfg == nil {
		return Task{}, bizday.ErrNilConfig
	}
	if r.At.IsZero() {
		return Task{}, fmt.Errorf("轮次 %s 时刻为空: %w", r.ID, model.ErrBadOption)
	}
	rule, err := cfg.Rule(r.Tenant)
	if err != nil {
		return Task{}, err
	}
	id := r.ID
	if id == "" {
		id = fmt.Sprintf("%s:%s", r.Tenant, r.At.UTC().Format(time.RFC3339))
	}
	return Task{
		ID:            id,
		Tenant:        r.Tenant,
		RoundAt:       r.At,
		Period:        r.Period,
		BusinessDay:   bizday.DayAt(r.At, rule),
		NaturalDay:    bizday.NaturalDayAt(r.At, rule.Location),
		Cutoff:        rule.Cutoff,
		ConfigVersion: cfg.Version,
		TaggedAt:      time.Now(),
	}, nil
}

// TagAll 批量打标，任一轮次口径解析失败即返回错误。
func TagAll(rounds []Round, cfg *bizday.Config) ([]Task, error) {
	tasks := make([]Task, 0, len(rounds))
	for _, r := range rounds {
		t, err := Tag(r, cfg)
		if err != nil {
			return nil, fmt.Errorf("轮次 %s(%s): %w", r.ID, r.Tenant, err)
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// EnumerateMissed 枚举停机窗口内错过的周期轮次：
// lastRun 是最后一次已完成轮次时刻，补跑轮次为 lastRun+period、
// lastRun+2*period、… 中不晚于 to 的那些（与 schedule.Missed 的计数口径一致，
// 但返回带时刻的轮次，供业务日打标）。
func EnumerateMissed(tenant string, lastRun, to time.Time, period time.Duration) []Round {
	if period <= 0 || !to.After(lastRun) {
		return nil
	}
	var out []Round
	for at := lastRun.Add(period); !at.After(to); at = at.Add(period) {
		out = append(out, Round{Tenant: tenant, At: at, Period: period})
	}
	return out
}

// Batch 是同一租户、同一业务日的一批补跑任务，也是队列派发的单位。
type Batch struct {
	Tenant        string
	BusinessDay   string
	Cutoff        string
	ConfigVersion int
	StartUTC      time.Time // 该业务日切起点（半开区间左端点，DST 安全）
	EndUTC        time.Time // 下一业务日切起点（右端点）
	Tasks         []Task
}

// Key 返回批次键。
func (b Batch) Key() string { return b.Tenant + "|" + b.BusinessDay }

// Len 返回批内任务数。
func (b Batch) Len() int { return len(b.Tasks) }

// BatchByDay 把已打标任务按 (租户, 业务日) 分批：
// 批次按租户名、业务日起点排序；批内任务按轮次时刻稳定排序。
// 若任务缺少 BusinessDay 标签（例如外部直接构造），用 cfg 现场补打。
func BatchByDay(tasks []Task, cfg *bizday.Config) ([]Batch, error) {
	if cfg == nil {
		return nil, bizday.ErrNilConfig
	}
	groups := map[string]*Batch{}
	var keys []string
	for _, t := range tasks {
		if t.BusinessDay == "" {
			tagged, err := Tag(Round{ID: t.ID, Tenant: t.Tenant, At: t.RoundAt, Period: t.Period}, cfg)
			if err != nil {
				return nil, err
			}
			t = tagged
		}
		key := t.Tenant + "|" + t.BusinessDay
		b, ok := groups[key]
		if !ok {
			rule, err := cfg.Rule(t.Tenant)
			if err != nil {
				return nil, err
			}
			start, end, err := bizday.DayRange(t.BusinessDay, rule)
			if err != nil {
				return nil, err
			}
			b = &Batch{
				Tenant:        t.Tenant,
				BusinessDay:   t.BusinessDay,
				Cutoff:        rule.Cutoff,
				ConfigVersion: t.ConfigVersion,
				StartUTC:      start.UTC(),
				EndUTC:        end.UTC(),
			}
			groups[key] = b
			keys = append(keys, key)
		}
		b.Tasks = append(b.Tasks, t)
	}
	batches := make([]Batch, 0, len(keys))
	for _, key := range keys {
		b := groups[key]
		sortTasks(b.Tasks)
		batches = append(batches, *b)
	}
	sort.Slice(batches, func(i, j int) bool {
		if batches[i].Tenant != batches[j].Tenant {
			return batches[i].Tenant < batches[j].Tenant
		}
		return batches[i].StartUTC.Before(batches[j].StartUTC)
	})
	return batches, nil
}

func sortTasks(tasks []Task) {
	sort.SliceStable(tasks, func(i, j int) bool {
		return tasks[i].RoundAt.Before(tasks[j].RoundAt)
	})
}

// DayQueue 是按业务日分批的补跑队列：入队即打业务日标签并归入对应日批次，
// 派发时以整个业务日批次为单位 Drain，保证“昨天的补跑”不会混进今天的批次。
type DayQueue struct {
	center  *bizday.Center
	mu      sync.Mutex
	batches map[string]*Batch
	count   int
}

// NewDayQueue 建队列；center 提供当前生效的业务日口径。
func NewDayQueue(center *bizday.Center) *DayQueue {
	return &DayQueue{center: center, batches: map[string]*Batch{}}
}

// Enqueue 给轮次打标并加入 (租户, 业务日) 批次，返回打标后的任务。
func (q *DayQueue) Enqueue(r Round) (Task, error) {
	cfg := q.center.Current()
	t, err := Tag(r, cfg)
	if err != nil {
		return Task{}, err
	}
	rule, err := cfg.Rule(t.Tenant)
	if err != nil {
		return Task{}, err
	}
	start, end, err := bizday.DayRange(t.BusinessDay, rule)
	if err != nil {
		return Task{}, err
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	key := t.Tenant + "|" + t.BusinessDay
	b, ok := q.batches[key]
	if !ok {
		b = &Batch{
			Tenant:        t.Tenant,
			BusinessDay:   t.BusinessDay,
			Cutoff:        t.Cutoff,
			ConfigVersion: t.ConfigVersion,
			StartUTC:      start.UTC(),
			EndUTC:        end.UTC(),
		}
		q.batches[key] = b
	}
	b.Tasks = append(b.Tasks, t)
	q.count++
	return t, nil
}

// Len 返回队列内任务总数。
func (q *DayQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.count
}

// Pending 返回所有待派发批次的副本（批次按租户、业务日起点排序）。
func (q *DayQueue) Pending() []Batch {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Batch, 0, len(q.batches))
	for _, b := range q.batches {
		cp := *b
		cp.Tasks = append([]Task(nil), b.Tasks...)
		sortTasks(cp.Tasks)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tenant != out[j].Tenant {
			return out[i].Tenant < out[j].Tenant
		}
		return out[i].StartUTC.Before(out[j].StartUTC)
	})
	return out
}

// Batch 返回指定租户+业务日批次的副本。
func (q *DayQueue) Batch(tenant, day string) (Batch, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	b, ok := q.batches[tenant+"|"+day]
	if !ok {
		return Batch{}, false
	}
	cp := *b
	cp.Tasks = append([]Task(nil), b.Tasks...)
	sortTasks(cp.Tasks)
	return cp, true
}

// Drain 取出并移除指定业务日批次（队列按日派发的单位），批内按轮次时刻排序。
// 批次不存在返回 nil。
func (q *DayQueue) Drain(tenant, day string) []Task {
	q.mu.Lock()
	defer q.mu.Unlock()
	key := tenant + "|" + day
	b, ok := q.batches[key]
	if !ok {
		return nil
	}
	tasks := append([]Task(nil), b.Tasks...)
	sortTasks(tasks)
	delete(q.batches, key)
	q.count -= len(tasks)
	return tasks
}

// DrainAll 取出并清空全部批次，返回排序后的批次列表（供 worker 按日逐个派发）。
func (q *DayQueue) DrainAll() []Batch {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Batch, 0, len(q.batches))
	for _, b := range q.batches {
		cp := *b
		cp.Tasks = append([]Task(nil), b.Tasks...)
		sortTasks(cp.Tasks)
		out = append(out, cp)
	}
	q.batches = map[string]*Batch{}
	q.count = 0
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tenant != out[j].Tenant {
			return out[i].Tenant < out[j].Tenant
		}
		return out[i].StartUTC.Before(out[j].StartUTC)
	})
	return out
}
