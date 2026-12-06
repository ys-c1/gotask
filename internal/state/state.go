// Package state 定义跨执行者迁移时要求外置的持久状态，并提供
// 按任务号+步骤号索引的存储抽象与完整性校验。
//
// 索引约定：
//   - 用户侧索引 = (taskID, stepID)。任务号固定，步骤号按依赖深度或稳定
//     名称分配，两者都必须出现在键里；只用任务号会互相覆盖，只用步骤号
//     会串任务。
//   - 物理键 = <kind>/<taskID>/<stepID>。kind 只是命名空间，因为同一任务
//     的多种任务级状态（已完成集合、预算、闸门……）都挂在保留步骤号
//     "_run" 上，不加 kind 会互相覆盖。
//   - 值一律装箱为 Envelope，写入时固化长度与 SHA-256，读回时校验。
//   - 截断、篡改、跨任务/跨步骤串读都表现为 ErrCorrupt 或 ErrNotFound，
//     不会被当成命中缓存。
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// 错误分类。调用方据此决定回退重算还是重试传输。
var (
	ErrBadKey   = errors.New("状态键非法")
	ErrNotFound = errors.New("状态不存在")
	ErrCorrupt  = errors.New("状态校验失败")
)

// Kind 是必须外置的状态类别。
type Kind string

const (
	KindDAGDone Kind = "dag.done" // 已完成的步骤集合（绑定任务号）
	KindStepOut Kind = "step.out" // 单步中间结果
	KindRunFail Kind = "run.fail" // 失败步骤与错误快照
	KindBudget  Kind = "retry.budget"
	KindGate    Kind = "gate.state"
	KindDedup   Kind = "event.dedup"
	KindQuota   Kind = "quota.pool"
	KindPlan    Kind = "schedule.plan"
)

// Required 返回必须外置的完整集合，按类别稳定排序。
// 这些都是执行者本地内存里的进度，换执行者即丢失；与业务数据无关。
func Required() []Kind {
	ks := []Kind{KindDAGDone, KindStepOut, KindRunFail, KindBudget, KindGate, KindDedup, KindQuota, KindPlan}
	sort.Slice(ks, func(i, j int) bool { return ks[i] < ks[j] })
	return ks
}

// Key 是任务号 + 步骤号的索引键。StepID 对任务级状态用保留值 "_run"。
type Key struct {
	TaskID string
	StepID string
}

// RunStepID 是任务级状态的保留步骤号。
const RunStepID = "_run"

func (k Key) valid() bool {
	// 分区符 "/" 不得出现在任务号或步骤号里，否则物理键无法按任务号解析。
	return k.TaskID != "" && k.StepID != "" &&
		!strings.Contains(k.TaskID, "/") && !strings.Contains(k.StepID, "/")
}

func (k Key) String() string { return k.TaskID + "/" + k.StepID }

// Slot 是带类别命名空间的完整定位。
type Slot struct {
	Kind Kind
	Key  Key
}

func (s Slot) valid() bool { return s.Kind != "" && s.Key.valid() }

// String 是物理键：<kind>/<taskID>/<stepID>。
func (s Slot) String() string { return string(s.Kind) + "/" + s.Key.String() }

// Envelope 是外置值的外壳，自带完整性元数据。
type Envelope struct {
	Kind    Kind   `json:"kind"`
	TaskID  string `json:"task_id"`
	StepID  string `json:"step_id"`
	Version int    `json:"version"`
	Length  int    `json:"length"`
	Digest  string `json:"digest"` // sha256 hex of Payload
	Payload []byte `json:"payload"`
}

func (e *Envelope) check() error {
	if len(e.Payload) != e.Length {
		return fmt.Errorf("%w: 长度 %d 期望 %d", ErrCorrupt, len(e.Payload), e.Length)
	}
	if got := hex.EncodeToString(sum(e.Payload)); got != e.Digest {
		return fmt.Errorf("%w: 摘要不符", ErrCorrupt)
	}
	return nil
}

func sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

// Store 是外置存储的抽象。实现可以是共享对象存储、Redis、数据库。
type Store interface {
	Put(Slot, []byte) error
	Get(Slot) ([]byte, error)
	Delete(Slot) error
}

// Writer 把某一类状态写成带校验的外置记录。
type Writer struct {
	Store Store
	Kind  Kind
	mu    sync.Mutex
}

// NewWriter 建写入器。
func NewWriter(s Store, k Kind) (*Writer, error) {
	if s == nil || k == "" {
		return nil, ErrBadKey
	}
	return &Writer{Store: s, Kind: k}, nil
}

// Put 装箱后写外置存储；payload 为空也允许，但键必须合法。
func (w *Writer) Put(k Key, payload []byte) error {
	if !k.valid() {
		return ErrBadKey
	}
	env := Envelope{
		Kind:    w.Kind,
		TaskID:  k.TaskID,
		StepID:  k.StepID,
		Version: 1,
		Length:  len(payload),
		Digest:  hex.EncodeToString(sum(payload)),
		Payload: append([]byte(nil), payload...),
	}
	raw, err := encodeEnvelope(env)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Store.Put(Slot{Kind: w.Kind, Key: k}, raw)
}

// Get 读回并校验；找不到返回 ErrNotFound，损坏返回 ErrCorrupt。
func Get(s Store, k Key, kind Kind) ([]byte, error) {
	if !k.valid() || kind == "" {
		return nil, ErrBadKey
	}
	raw, err := s.Get(Slot{Kind: kind, Key: k})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	env, err := decodeEnvelope(raw)
	if err != nil {
		return nil, err
	}
	if env.Kind != kind || env.TaskID != k.TaskID || env.StepID != k.StepID {
		return nil, fmt.Errorf("%w: 索引不匹配", ErrCorrupt)
	}
	if err := env.check(); err != nil {
		return nil, err
	}
	return append([]byte(nil), env.Payload...), nil
}

// MemStore 是进程内实现，测试用；跨 worker 时换共享实现。
type MemStore struct {
	mu   sync.RWMutex
	data map[string][]byte
}

// NewMemStore 建内存存储。
func NewMemStore() *MemStore { return &MemStore{data: map[string][]byte{}} }

func (m *MemStore) Put(s Slot, b []byte) error {
	if !s.valid() {
		return ErrBadKey
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[s.String()] = append([]byte(nil), b...)
	return nil
}

func (m *MemStore) Get(s Slot) ([]byte, error) {
	if !s.valid() {
		return nil, ErrBadKey
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.data[s.String()]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), b...), nil
}

func (m *MemStore) Delete(s Slot) error {
	if !s.valid() {
		return ErrBadKey
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, s.String())
	return nil
}

// Truncate 模拟传输截断，仅测试使用。
func (m *MemStore) Truncate(s Slot, keep int) error {
	if !s.valid() {
		return ErrBadKey
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.data[s.String()]
	if !ok {
		return ErrNotFound
	}
	if keep < 0 {
		keep = 0
	}
	if keep > len(b) {
		keep = len(b)
	}
	m.data[s.String()] = append([]byte(nil), b[:keep]...)
	return nil
}

// Prefix 取某任务的全部槽位（跨类别），用于换执行者时按任务号回查。
func (m *MemStore) Prefix(taskID string) []Slot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Slot
	for s := range m.data {
		// 物理键为 kind/taskID/stepID；任务号在第二个位置。
		kind, rest, ok := strings.Cut(s, "/")
		if !ok {
			continue
		}
		tid, sid, ok := strings.Cut(rest, "/")
		if !ok || tid != taskID {
			continue
		}
		out = append(out, Slot{Kind: Kind(kind), Key: Key{TaskID: tid, StepID: sid}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}
