package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gotask/internal/model"
)

// DefaultSegmentSize 是默认每段层数：20 层链切成 4 段、每段 5 层，
// 单段失败只重跑 5 层，而不是整条链重来。
const DefaultSegmentSize = 5

// ErrSegmentFailed 表示某个段在全部尝试次数内仍未提交成功。
var ErrSegmentFailed = model.ErrSegmentFailed

// Segment 是一次分段提交的单元。
//
// No 为段号，从 1 开始、在同一条链内连续递增；Names 是该段包含的步骤名，
// 按拓扑序排列，是全局拓扑序的一段连续切片。段号必须随提交记录持久化，
// 续跑时据此定位“上一已提交段”。
type Segment struct {
	No    int      `json:"no"`
	Names []string `json:"names"`
}

// PlanSegments 把拓扑序 order 按每段 size 层切分并编号。
// size<=0 取 DefaultSegmentSize；size 大于链长时整链一段。
func PlanSegments(order []string, size int) ([]Segment, error) {
	if len(order) == 0 {
		return nil, fmt.Errorf("%w: 链为空，无法分段", model.ErrBadOption)
	}
	if size <= 0 {
		size = DefaultSegmentSize
	}
	if size > len(order) {
		size = len(order)
	}
	segs := make([]Segment, 0, (len(order)+size-1)/size)
	no := 1
	for start := 0; start < len(order); start += size {
		end := start + size
		if end > len(order) {
			end = len(order)
		}
		names := append([]string(nil), order[start:end]...)
		segs = append(segs, Segment{No: no, Names: names})
		no++
	}
	return segs, nil
}

// Checkpoint 是链的分段提交检查点。
//
// CommittedSegment 是最后一个完整提交成功的段号（0 表示一段都没提交）；
// 失败段号恒为 CommittedSegment+1。Done 是所有已提交段内完成的步骤名。
type Checkpoint struct {
	ChainID          string   `json:"chainId"`
	CommittedSegment int      `json:"committedSegment"`
	Done             []string `json:"done"`
	UpdatedAt        int64    `json:"updatedAt"`
}

// Store 持久化检查点。生产实现可以是 Redis/DB/对象存储，测试用内存或文件。
type Store interface {
	Load(chainID string) (Checkpoint, bool, error)
	Save(cp Checkpoint) error
}

// MemoryStore 是进程内检查点存储，用于测试与单进程演示。
type MemoryStore struct {
	mu sync.Mutex
	cp map[string]Checkpoint
}

// NewMemoryStore 建内存存储。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{cp: map[string]Checkpoint{}}
}

// Load 取检查点；不存在返回零值与 false。
func (s *MemoryStore) Load(chainID string) (Checkpoint, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.cp[chainID]
	return cp, ok, nil
}

// Save 写检查点（覆盖）。
func (s *MemoryStore) Save(cp Checkpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cp[cp.ChainID] = cp
	return nil
}

// FileStore 把检查点以 JSON 原子写入目录，模拟跨进程/跨重启续跑。
type FileStore struct {
	dir string
	mu  sync.Mutex
}

// NewFileStore 建文件存储，目录不存在则创建。
func NewFileStore(dir string) (*FileStore, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: 检查点目录为空", model.ErrBadOption)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &FileStore{dir: dir}, nil
}

func (s *FileStore) path(chainID string) string {
	return filepath.Join(s.dir, safeChainID(chainID)+".checkpoint.json")
}

func safeChainID(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "chain"
	}
	return b.String()
}

// Load 读检查点；文件不存在返回 false。
func (s *FileStore) Load(chainID string) (Checkpoint, bool, error) {
	raw, err := os.ReadFile(s.path(chainID))
	if errors.Is(err, os.ErrNotExist) {
		return Checkpoint{}, false, nil
	}
	if err != nil {
		return Checkpoint{}, false, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return Checkpoint{}, false, fmt.Errorf("检查点解析失败 %s: %w", chainID, err)
	}
	return cp, true, nil
}

// Save 原子写检查点：先写临时文件再 rename，避免崩溃留下半截 JSON。
func (s *FileStore) Save(cp Checkpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".checkpoint-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path(cp.ChainID))
}

// SegmentExec 执行一个段。skip 是检查点中已完成的步骤；
// 返回本段实际完成的步骤名（按执行序）。真实后端见 NewDAGExecutor。
type SegmentExec func(ctx context.Context, seg Segment, skip map[string]bool) ([]string, error)

// SegmentAttempt 记录一次段尝试。
type SegmentAttempt struct {
	No      int      `json:"no"`
	Attempt int      `json:"attempt"`
	Done    []string `json:"done"`
}

// Progress 是一次或多次段提交的结果。
type Progress struct {
	ChainID          string           `json:"chainId"`
	TotalSegments    int              `json:"totalSegments"`
	CommittedSegment int              `json:"committedSegment"`
	Completed        bool             `json:"completed"`
	Ran              []SegmentAttempt `json:"ran"`
	Done             []string         `json:"done"`
}

// SegmentFailure 描述段耗尽尝试后的失败；检查点保留在上一已提交段。
type SegmentFailure struct {
	ChainID   string
	SegmentNo int // 失败段号
	Committed int // 检查点中的已提交段号（= SegmentNo-1）
	Attempts  int
	Err       error
}

func (e *SegmentFailure) Error() string {
	return fmt.Sprintf("%s: 链 %s 第 %d 段失败（尝试 %d 次），检查点停在第 %d 段，续跑将从第 %d 段重新提交: %v",
		ErrSegmentFailed, e.ChainID, e.SegmentNo, e.Attempts, e.Committed, e.SegmentNo, e.Err)
}

// Unwrap 同时暴露段失败哨兵与底层执行错误，支持 errors.Is/As。
func (e *SegmentFailure) Unwrap() []error { return []error{ErrSegmentFailed, e.Err} }

// OrchestratorConfig 是分段编排配置。
type OrchestratorConfig struct {
	ChainID     string
	SegmentSize int          // 每段层数；<=0 用 DefaultSegmentSize
	MaxAttempts int          // 每段总尝试次数（含首次）；<=0 视为 1
	MaxDepth    int          // 链深硬上限（层数）；>0 时构造校验，建议 RecommendedDepthCap=20
	Now         func() int64 // 检查点时间戳；nil 用当前毫秒
}

// Orchestrator 按段号顺序提交并维护检查点。
//
// 典型用法：
//
//	o, _ := chain.NewOrchestrator(cfg, topoOrder, store, exec)
//	prog, err := o.Resume(ctx) // 首次或失败后续跑都走这里
//
// 某段失败时返回 *SegmentFailure 且 Store 中检查点不变；
// 修复后用同一 Store 新建 Orchestrator 再调 Resume，即从失败段
// （上一已提交段的下一段）继续，已提交段不会重跑。
type Orchestrator struct {
	cfg   OrchestratorConfig
	plan  []Segment
	store Store
	exec  SegmentExec
}

// NewOrchestrator 建编排器并完成切段。
func NewOrchestrator(cfg OrchestratorConfig, order []string, store Store, exec SegmentExec) (*Orchestrator, error) {
	if cfg.ChainID == "" {
		return nil, fmt.Errorf("%w: ChainID 为空", model.ErrBadOption)
	}
	if exec == nil {
		return nil, fmt.Errorf("%w: SegmentExec 为空", model.ErrBadOption)
	}
	if err := CheckDepthCap(len(order), cfg.MaxDepth); err != nil {
		return nil, err
	}
	plan, err := PlanSegments(order, cfg.SegmentSize)
	if err != nil {
		return nil, err
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 1
	}
	if store == nil {
		store = NewMemoryStore()
	}
	if cfg.Now == nil {
		cfg.Now = func() int64 { return time.Now().UnixMilli() }
	}
	return &Orchestrator{cfg: cfg, plan: plan, store: store, exec: exec}, nil
}

// Plan 返回段计划（副本）。
func (o *Orchestrator) Plan() []Segment {
	out := make([]Segment, len(o.plan))
	copy(out, o.plan)
	return out
}

// LoadCheckpoint 读当前检查点。
func (o *Orchestrator) LoadCheckpoint() (Checkpoint, bool, error) {
	return o.store.Load(o.cfg.ChainID)
}

// RunNext 只提交下一个待执行段（对应队列里的一次分段提交消息）。
// 若所有段都已提交，幂等返回 Completed。
func (o *Orchestrator) RunNext(ctx context.Context) (*Progress, error) {
	cp, _, err := o.store.Load(o.cfg.ChainID)
	if err != nil {
		return nil, err
	}
	nextNo := cp.CommittedSegment + 1
	prog := &Progress{
		ChainID:          o.cfg.ChainID,
		TotalSegments:    len(o.plan),
		CommittedSegment: cp.CommittedSegment,
		Done:             append([]string(nil), cp.Done...),
	}
	if nextNo > len(o.plan) {
		prog.Completed = true
		return prog, nil
	}
	seg := o.plan[nextNo-1]
	skip := make(map[string]bool, len(cp.Done))
	for _, n := range cp.Done {
		skip[n] = true
	}

	var lastErr error
	for attempt := 1; attempt <= o.cfg.MaxAttempts; attempt++ {
		done, err := o.exec(ctx, seg, skip)
		if err == nil {
			prog.Ran = append(prog.Ran, SegmentAttempt{No: seg.No, Attempt: attempt, Done: append([]string(nil), done...)})
			newDone := append(append([]string(nil), cp.Done...), done...)
			newCP := Checkpoint{
				ChainID:          o.cfg.ChainID,
				CommittedSegment: seg.No,
				Done:             newDone,
				UpdatedAt:        o.cfg.Now(),
			}
			if err := o.store.Save(newCP); err != nil {
				return nil, err
			}
			prog.CommittedSegment = seg.No
			prog.Done = newDone
			return prog, nil
		}
		lastErr = err
		prog.Ran = append(prog.Ran, SegmentAttempt{No: seg.No, Attempt: attempt})
	}
	return prog, &SegmentFailure{
		ChainID:   o.cfg.ChainID,
		SegmentNo: seg.No,
		Committed: cp.CommittedSegment,
		Attempts:  o.cfg.MaxAttempts,
		Err:       lastErr,
	}
}

// Resume 从检查点一路推进到链完成；失败时返回 *SegmentFailure，
// 检查点停在上一已提交段，再次调用（可在新进程/新实例中）即续跑。
func (o *Orchestrator) Resume(ctx context.Context) (*Progress, error) {
	agg := &Progress{ChainID: o.cfg.ChainID, TotalSegments: len(o.plan)}
	for {
		prog, err := o.RunNext(ctx)
		if err != nil {
			agg.Ran = append(agg.Ran, prog.Ran...)
			return agg, err
		}
		agg.Ran = append(agg.Ran, prog.Ran...)
		agg.CommittedSegment = prog.CommittedSegment
		agg.Done = prog.Done
		if prog.Completed || prog.CommittedSegment >= len(o.plan) {
			agg.Completed = true
			return agg, nil
		}
	}
}
