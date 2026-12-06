package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// ErrStopped 表示重放被安全停止，可以用断点续放。
var ErrStopped = errors.New("重放已停止")

// Options 控制真实重放。
type Options struct {
	MaxPerSec      int // 全局限速，<=0 不限
	MaxConcurrency int // 同时运行的分组数，<=0 按分组总数
	Saver          Saver
}

// Saver 在每条消息成功后落断点。
type Saver interface {
	Save(Checkpoint) error
}

// SaverFunc 把函数适配成 Saver。
type SaverFunc func(Checkpoint) error

// Save 实现 Saver。
func (f SaverFunc) Save(cp Checkpoint) error { return f(cp) }

// FileSaver 以临时文件+rename 原子写 JSON 断点。
type FileSaver struct{ Path string }

// Save 实现 Saver。
func (f FileSaver) Save(cp Checkpoint) error {
	buf, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	tmp := f.Path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, f.Path)
}

// LoadCheckpoint 读取 JSON 断点文件。
func LoadCheckpoint(path string) (Checkpoint, error) {
	var cp Checkpoint
	buf, err := os.ReadFile(path)
	if err != nil {
		return cp, err
	}
	if err := json.Unmarshal(buf, &cp); err != nil {
		return cp, err
	}
	if cp.Cursors == nil {
		cp.Cursors = map[string]int{}
	}
	return cp, nil
}

// Open 续放时先读断点；文件不存在则返回空断点。
func (p *Plan) Open(path string) (Checkpoint, error) {
	cp, err := LoadCheckpoint(path)
	if errors.Is(err, os.ErrNotExist) {
		return p.NewCheckpoint(), nil
	}
	if err != nil {
		return cp, err
	}
	return cp, p.Validate(cp)
}

// Limiter 控制消息出队节奏。
type Limiter interface{ Wait() }

// RateLimiter 按每秒上限匀速放行；时钟可注入，便于测试。
type RateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
	now      func() time.Time
	sleep    func(time.Duration)
}

// NewRateLimiter 建限速器；maxPerSec<=0 返回 nil。
func NewRateLimiter(maxPerSec int) *RateLimiter {
	if maxPerSec <= 0 {
		return nil
	}
	return &RateLimiter{
		interval: time.Second / time.Duration(maxPerSec),
		now:      time.Now,
		sleep:    time.Sleep,
	}
}

// Wait 阻塞到下一个放行时刻。
func (l *RateLimiter) Wait() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	if !l.next.IsZero() && t.Before(l.next) {
		l.sleep(l.next.Sub(t))
		t = l.next
	}
	l.next = t.Add(l.interval)
}

// Result 是一条失败记录。
type Result struct {
	Key   string
	Group string
	At    int64
	Seq   int64
	Err   error
}

// Report 是一次重放的汇总。
type Report struct {
	Total      int
	Succeeded  int
	Failed     int
	Blocked    int // 因依赖组失败而未执行的消息数
	Remaining  int // 断点之后尚未成功重放的消息数
	Stopped    bool
	Failures   []Result
	Checkpoint Checkpoint
	SaveErr    error
}

type groupState int

const (
	pending groupState = iota
	running
	complete
	failed
	blocked
)

// Run 按依赖调度重放：同组内串行且按业务时间，跨组并发；到点限速；
// 每条成功后落断点。ctx 取消后安全停下，返回的断点可续放。
//
// 失败处理：某条消息失败后，该组停在断点处，本组剩余消息与依赖它的组
// 都不再执行；其余无依赖关系的分组照常跑完。续放时从失败那条重来。
func (p *Plan) Run(ctx context.Context, fn func(Message) error, opts Options, cp Checkpoint) (*Report, error) {
	if fn == nil {
		return nil, fmt.Errorf("%w: 处理函数为空", ErrBadMessage)
	}
	if cp.Fingerprint == 0 {
		cp = p.NewCheckpoint()
	}
	if err := p.Validate(cp); err != nil {
		return nil, err
	}

	r := &runner{
		plan:    p,
		opts:    opts,
		fn:      fn,
		limiter: NewRateLimiter(opts.MaxPerSec),
		state:   map[string]groupState{},
		cursor:  map[string]int{},
	}
	names := p.GroupOrder()
	r.mu.Lock()
	pendingCount := 0
	for _, name := range names {
		cur := cp.Cursors[name]
		r.cursor[name] = cur
		r.done += cur
		if cur == len(p.messages[name]) {
			r.state[name] = complete
		} else {
			r.state[name] = pending
			pendingCount++
		}
	}
	r.mu.Unlock()

	maxConc := opts.MaxConcurrency
	if maxConc <= 0 || maxConc > len(names) {
		maxConc = len(names)
	}
	if maxConc < 1 {
		maxConc = 1
	}

	finished := make(chan string, len(names))
	active := 0

	// 依赖失败的组级联标记为 blocked；调用方必须持有 r.mu。
	markBlockedLocked := func() {
		for changed := true; changed; {
			changed = false
			for _, name := range names {
				if r.state[name] != pending {
					continue
				}
				for _, d := range p.groups[name].Deps {
					if r.state[d] == failed || r.state[d] == blocked {
						r.state[name] = blocked
						pendingCount--
						changed = true
						break
					}
				}
			}
		}
	}

Loop:
	for {
		if ctx.Err() != nil {
			r.stop()
		}
		r.mu.Lock()
		if r.stoppedF {
			r.mu.Unlock()
			break Loop
		}
		markBlockedLocked()
		launched := 0
		for _, name := range names {
			if active >= maxConc {
				break
			}
			if r.state[name] != pending {
				continue
			}
			ready := true
			for _, d := range p.groups[name].Deps {
				if r.state[d] != complete {
					ready = false
					break
				}
			}
			if ready {
				r.state[name] = running
				active++
				pendingCount--
				launched++
				go func(name string) {
					r.runGroup(ctx, name)
					finished <- name
				}(name)
			}
		}
		idle := active == 0
		left := pendingCount
		r.mu.Unlock()

		if idle && left == 0 {
			break Loop
		}
		if idle && launched == 0 {
			// 有环校验后不应到达；兜底防止死循环。
			return r.report(false), fmt.Errorf("%w: 调度无法推进", ErrBadCheckpoint)
		}
		name := <-finished
		active--
		r.mu.Lock()
		_ = r.state[name]
		r.mu.Unlock()
	}
	// 等所有在跑的分组收尾，再读状态，避免与 goroutine 竞争。
	for active > 0 {
		<-finished
		active--
	}
	return r.report(r.stopped()), nil
}

type runner struct {
	plan    *Plan
	opts    Options
	fn      func(Message) error
	limiter *RateLimiter

	mu       sync.Mutex
	state    map[string]groupState
	cursor   map[string]int
	done     int
	failures []Result
	stoppedF bool
	saveErr  error
}

func (r *runner) stop() {
	r.mu.Lock()
	r.stoppedF = true
	r.mu.Unlock()
}

func (r *runner) stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stoppedF
}

func (r *runner) runGroup(ctx context.Context, name string) {
	msgs := r.plan.messages[name]
	r.mu.Lock()
	start := r.cursor[name]
	r.mu.Unlock()

	ok := true
	for i := start; i < len(msgs); i++ {
		if ctx.Err() != nil || r.stopped() {
			r.mu.Lock()
			r.state[name] = pending // 未完成，保留断点
			r.mu.Unlock()
			return
		}
		r.limiter.Wait()
		if err := r.fn(msgs[i]); err != nil {
			r.mu.Lock()
			r.failures = append(r.failures, Result{Key: msgs[i].Key, Group: name, At: msgs[i].At, Seq: msgs[i].Seq, Err: err})
			r.mu.Unlock()
			ok = false
			break
		}
		r.mu.Lock()
		r.cursor[name] = i + 1
		r.done++
		cp := r.snapshotLocked()
		// 检查是否在本条成功后已收到停机信号：该条必须计入断点后才停。
		stopAfter := r.stoppedF
		r.mu.Unlock()
		if r.opts.Saver != nil {
			if err := r.opts.Saver.Save(cp); err != nil {
				r.mu.Lock()
				if r.saveErr == nil {
					r.saveErr = err
				}
				r.stoppedF = true // 断点落盘失败必须停下，否则无法保证续放
				r.mu.Unlock()
				return
			}
		}
		if stopAfter {
			r.mu.Lock()
			r.state[name] = pending
			r.mu.Unlock()
			return
		}
	}
	r.mu.Lock()
	if ok {
		r.state[name] = complete
	} else {
		r.state[name] = failed
	}
	r.mu.Unlock()
}

func (r *runner) snapshotLocked() Checkpoint {
	cur := make(map[string]int, len(r.cursor))
	sum := 0
	for k, v := range r.cursor {
		cur[k] = v
		sum += v
	}
	return Checkpoint{Fingerprint: r.plan.fp, Cursors: cur, Completed: sum}
}

func (r *runner) report(stopped bool) *Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	blockedCount := 0
	for name, st := range r.state {
		if st == blocked {
			blockedCount += len(r.plan.messages[name])
		}
	}
	fails := append([]Result(nil), r.failures...)
	cp := r.snapshotLocked()
	// r.done 是“本进程内成功条数”；续放时断点里已有的进度不计入，
	// 否则报告与断点会重复计算。对外报告用断点累计值。
	succeeded := cp.Completed
	if r.done < cp.Completed {
		succeeded = r.done
	}
	return &Report{
		Total:      r.plan.total,
		Succeeded:  succeeded,
		Failed:     len(fails),
		Blocked:    blockedCount,
		Remaining:  r.plan.total - succeeded,
		Stopped:    stopped,
		Failures:   fails,
		Checkpoint: cp,
		SaveErr:    r.saveErr,
	}
}
