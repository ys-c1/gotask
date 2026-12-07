// Package outbox 做外部副作用的延后提交。
//
// 背景：步骤函数内立即打外部系统时，一旦调用在对端已生效但本端拿到失败
// （超时、连接重置、响应丢失），重试会把同一副作用再打一遍，对账多出一条。
// 本包把“执行步骤”和“提交副作用”拆成两个阶段：
//
//  1. 步骤函数只做本地计算，重试到确定成功后，把副作用作为 Effect 落盘；
//  2. 提交器按幂等键把 Effect 发给外部 Sink，发送失败只重试投递，步骤本身不重跑。
//
// 落盘文件在进程重启后由 Open 重新加载，未提交的 Effect 可继续补投。
// 事务边界按步骤分段：每个步骤的 Enqueue/Flush 互不影响，一个步骤提交失败
// 不会拖累其他步骤。
package outbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gotask/internal/retry"
)

// 状态取值。
const (
	StatePending = "pending" // 已落盘，等待提交
	StateDone    = "done"    // 外部已确认
	StateDead    = "dead"    // 超过最大投递次数，转人工
)

// ErrBudget 在投递预算耗尽时返回，未投完的 Effect 仍是 pending。
var ErrBudget = retry.ErrBudgeted

// ErrDead 在有副作用超过最大投递次数转 dead 时返回。
var ErrDead = errors.New("副作用超过最大投递次数，转人工处理")

// Effect 是一条延后提交的外部副作用。
// Key 是幂等键：同一 Key 在同一步骤内只落一条，Sink 也应按 Key 去重。
type Effect struct {
	Key       string          `json:"key"`
	Step      string          `json:"step"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	State     string          `json:"state"`
	Attempts  int             `json:"attempts"`          // 已发起的投递次数（含成功那次），落盘
	LastErr   string          `json:"lastErr,omitempty"` // 最近一次投递失败原因
	UpdatedAt int64           `json:"updatedAt"`         // unix 秒
	Seq       int             `json:"-"`                 // 段内入箱顺序，重建时重排
}

// Marshal 把业务对象编码成 Payload。
func Marshal(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("副作用编码失败: %w", err)
	}
	return b, nil
}

// Sink 是外部系统的提交口，实现方必须按 Effect.Key 幂等。
type Sink interface {
	Do(e Effect) error
}

// SinkFunc 把普通函数适配成 Sink。
type SinkFunc func(e Effect) error

// Do 实现 Sink。
func (f SinkFunc) Do(e Effect) error { return f(e) }

// Rule 圈定哪些步骤的副作用必须延后提交。
// 未登记的步骤默认按外部步骤处理（审计从严，避免漏延后）。
type Rule struct {
	External map[string]bool
	Local    map[string]bool
}

// IsExternal 判断步骤是否带外部副作用。Local 显式登记优先。
func (r Rule) IsExternal(step string) bool {
	if r.Local[step] {
		return false
	}
	if r.External[step] {
		return true
	}
	return true
}

// Options 是发件箱可调参数。
type Options struct {
	Now         func() time.Time // 注入时钟，默认本机时间
	MaxAttempts int              // 单条副作用最大投递次数，0 表示不限；超限转 dead
}

// Outbox 是按步骤分段、文件落盘的事务发件箱。
type Outbox struct {
	path string
	now  func() time.Time
	max  int

	mu       sync.Mutex
	segOrder []string                      // 步骤首次入箱顺序
	segs     map[string]map[string]*Effect // step -> key -> effect
	nextSeq  int
}

// fileFormat 是落盘格式，带版本号便于以后演进。
type fileFormat struct {
	Version int       `json:"version"`
	Effects []*Effect `json:"effects"`
}

const currentVersion = 1

// Open 打开（或新建）发件箱，并把文件里未提交的副作用加载回内存，
// 因此进程重启后仍能补上未提交的副作用。
func Open(path string, o Options) (*Outbox, error) {
	if path == "" {
		return nil, errors.New("发件箱路径为空")
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	box := &Outbox{path: path, now: now, max: o.MaxAttempts, segs: map[string]map[string]*Effect{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return box, nil
	}
	if err != nil {
		return nil, fmt.Errorf("打开发件箱失败: %w", err)
	}
	var ff fileFormat
	if err := json.Unmarshal(data, &ff); err != nil {
		return nil, fmt.Errorf("发件箱文件损坏: %w", err)
	}
	if ff.Version != currentVersion {
		return nil, fmt.Errorf("发件箱版本不支持: %d", ff.Version)
	}
	for _, e := range ff.Effects {
		if e.Key == "" || e.Step == "" {
			return nil, errors.New("发件箱文件损坏: 存在缺键的副作用")
		}
		seg := box.segs[e.Step]
		if seg == nil {
			seg = map[string]*Effect{}
			box.segs[e.Step] = seg
			box.segOrder = append(box.segOrder, e.Step)
		}
		if _, dup := seg[e.Key]; dup {
			return nil, fmt.Errorf("发件箱文件损坏: 步骤 %s 内键 %s 重复", e.Step, e.Key)
		}
		e.Seq = box.nextSeq
		box.nextSeq++
		seg[e.Key] = e
	}
	return box, nil
}

// Enqueue 把一个步骤确定成功后产出的副作用整段落盘。
// 同键重复入箱会被跳过（步骤重跑时的天然幂等保护），返回实际新增条数。
// 落盘成功才返回，因此返回 nil 即保证重启不丢。
func (b *Outbox) Enqueue(step string, effects ...Effect) (int, error) {
	if step == "" || len(effects) == 0 {
		return 0, errors.New("步骤名或副作用为空")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	seg := b.segs[step]
	if seg == nil {
		seg = map[string]*Effect{}
		b.segs[step] = seg
		b.segOrder = append(b.segOrder, step)
	}
	added := 0
	now := b.now().Unix()
	for _, e := range effects {
		if e.Key == "" {
			return added, errors.New("副作用缺少幂等键")
		}
		if _, ok := seg[e.Key]; ok {
			continue
		}
		cp := e
		cp.Step = step
		cp.State = StatePending
		cp.Attempts = 0
		cp.LastErr = ""
		cp.UpdatedAt = now
		cp.Seq = b.nextSeq
		b.nextSeq++
		seg[cp.Key] = &cp
		added++
	}
	if added == 0 {
		return 0, nil
	}
	if err := b.saveLocked(); err != nil {
		return 0, err
	}
	return added, nil
}

// saveLocked 原子写盘：临时文件 fsync 后 rename，再 fsync 目录，
// 保证任何时刻落盘文件要么是旧版要么是新版，不会写坏。
func (b *Outbox) saveLocked() error {
	ff := fileFormat{Version: currentVersion}
	for _, step := range b.segOrder {
		for _, e := range b.segs[step] {
			ff.Effects = append(ff.Effects, e)
		}
	}
	data, err := json.MarshalIndent(&ff, "", "  ")
	if err != nil {
		return fmt.Errorf("发件箱编码失败: %w", err)
	}
	dir := filepath.Dir(b.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建发件箱目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".outbox-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("写发件箱失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("刷盘失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Rename(tmpName, b.path); err != nil {
		return fmt.Errorf("替换发件箱失败: %w", err)
	}
	if dh, err := os.Open(dir); err == nil {
		_ = dh.Sync()
		_ = dh.Close()
	}
	return nil
}

// FlushResult 是一次提交的计数，单条重试次数可由 Effect.Attempts 核对。
type FlushResult struct {
	Sent   int // 本次确认成功的条数
	Failed int // 本次结束时仍为 pending 的条数（预算耗尽等，下次 Flush 可继续）
	Dead   int // 超最大投递次数转 dead 的条数
}

// Flush 只提交指定步骤这一段：其他步骤的 Effect 既不被遍历也不被锁拖累。
//
// 预算口径：每条 Effect 的首次投递不耗预算，之后每次重试 Take 一次；
// 是否“重试”以落盘的 Attempts 为准，因此进程重启后计数仍然连续。
// 预算耗尽时返回 ErrBudget，未投完的条目保持 pending，下次 Flush 继续。
func (b *Outbox) Flush(step string, sink Sink, budget *retry.Budget, delays []int) (*FlushResult, error) {
	if sink == nil {
		return nil, errors.New("sink 为空")
	}
	b.mu.Lock()
	seg := b.segs[step]
	var todo []*Effect
	if seg != nil {
		for _, e := range seg {
			if e.State == StatePending {
				todo = append(todo, e)
			}
		}
	}
	b.mu.Unlock()
	sortBySeq(todo)

	res := &FlushResult{}
	dead := false
	wait := sleeper(delays)
	for _, e := range todo {
		for {
			// 超上限转 dead，只影响这一条。
			if b.max > 0 {
				b.mu.Lock()
				atts := e.Attempts
				b.mu.Unlock()
				if atts >= b.max {
					b.mu.Lock()
					e.State = StateDead
					e.UpdatedAt = b.now().Unix()
					_ = b.saveLocked()
					b.mu.Unlock()
					res.Dead++
					dead = true
					break
				}
			}
			// 首次投递不耗预算；重试才 Take，Attempts 是跨重启的事实依据。
			b.mu.Lock()
			retrying := e.Attempts > 0
			b.mu.Unlock()
			if retrying && budget != nil && !budget.Take() {
				res.Failed = b.countPending(todo)
				return res, ErrBudget
			}

			// 先把投递次数落盘再发请求：崩在请求途中，重启后 Attempts 也不虚低。
			b.mu.Lock()
			e.Attempts++
			e.LastErr = ""
			e.UpdatedAt = b.now().Unix()
			if err := b.saveLocked(); err != nil {
				b.mu.Unlock()
				return res, err
			}
			snapshot := *e
			b.mu.Unlock()

			if err := sink.Do(snapshot); err != nil {
				// 瞬时失败只记在副作用上并继续重试；最终若恢复，不计 Failed。
				b.mu.Lock()
				e.LastErr = err.Error()
				_ = b.saveLocked()
				b.mu.Unlock()
				wait(snapshot.Attempts - 1)
				continue
			}
			b.mu.Lock()
			e.State = StateDone
			e.LastErr = ""
			e.UpdatedAt = b.now().Unix()
			_ = b.saveLocked()
			b.mu.Unlock()
			res.Sent++
			break
		}
	}
	if dead {
		return res, ErrDead
	}
	return res, nil
}

// Drain 逐段提交所有步骤，任一步骤失败不影响其余步骤；
// 全部成功返回 nil，否则把各段错误聚合返回，未投完的条目仍保持 pending。
func (b *Outbox) Drain(sink Sink, budget *retry.Budget, delays []int) (*FlushResult, error) {
	b.mu.Lock()
	steps := append([]string(nil), b.segOrder...)
	b.mu.Unlock()
	total := &FlushResult{}
	var joinErrs []error
	for _, step := range steps {
		res, err := b.Flush(step, sink, budget, delays)
		if res != nil {
			total.Sent += res.Sent
			total.Failed += res.Failed
			total.Dead += res.Dead
		}
		if err != nil {
			joinErrs = append(joinErrs, fmt.Errorf("步骤 %s 提交失败: %w", step, err))
		}
	}
	return total, errors.Join(joinErrs...)
}

// Pending 返回某步骤未提交（含 dead 之外的 pending）副作用的副本。
func (b *Outbox) Pending(step string) []Effect {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Effect
	seg := b.segs[step]
	for _, e := range seg {
		if e.State == StatePending {
			out = append(out, *e)
		}
	}
	sortBySeqPtr(out)
	return out
}

// PendingSteps 返回还有未提交副作用的步骤，按首次入箱顺序。
func (b *Outbox) PendingSteps() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, step := range b.segOrder {
		for _, e := range b.segs[step] {
			if e.State == StatePending {
				out = append(out, step)
				break
			}
		}
	}
	return out
}

// countPending 统计这批副作用里仍未到终态的条数。
func (b *Outbox) countPending(todo []*Effect) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, e := range todo {
		if e.State == StatePending {
			n++
		}
	}
	return n
}

func sortBySeq(xs []*Effect) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j-1].Seq > xs[j].Seq; j-- {
			xs[j-1], xs[j] = xs[j], xs[j-1]
		}
	}
}

func sortBySeqPtr(xs []Effect) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j-1].Seq > xs[j].Seq; j-- {
			xs[j-1], xs[j] = xs[j], xs[j-1]
		}
	}
}

// sleeper 返回按退避表等待的函数，下标越界取末档；空表不等待。
func sleeper(delays []int) func(retryIndex int) {
	return func(i int) {
		if len(delays) == 0 {
			return
		}
		if i >= len(delays) {
			i = len(delays) - 1
		}
		if ms := delays[i]; ms > 0 {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
	}
}
