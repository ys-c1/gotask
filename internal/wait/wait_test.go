package wait

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBeginRequiresTimeout(t *testing.T) {
	m, err := Open(NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin("t1", "charge", "cb1", 0, 100); !errors.Is(err, ErrNoTimeout) {
		t.Fatalf("无超时应拒绝创建，实为 %v", err)
	}
	if _, err := m.Begin("t1", "charge", "", 30, 100); err == nil {
		t.Fatal("空回调标识应拒绝")
	}
	if _, err := m.Begin("t1", "charge", "cb1", 30, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin("t1", "charge", "cb2", 30, 101); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("同任务同步骤应拒绝重复等待，实为 %v", err)
	}
}

func TestCallbackMustMatch(t *testing.T) {
	m, _ := Open(NewMemStore())
	if _, err := m.Begin("t1", "charge", "expected", 30, 100); err != nil {
		t.Fatal(err)
	}
	if woke, err := m.Callback("t1", "charge", "other", 105); err != nil || woke {
		t.Fatalf("不匹配的回调必须忽略：woke=%v err=%v", woke, err)
	}
	if got := len(m.Pending()); got != 1 {
		t.Fatalf("等待应仍存在，实为 %d", got)
	}
	if woke, err := m.Callback("t2", "charge", "expected", 106); err != nil || woke {
		t.Fatalf("其它任务的回调必须忽略：woke=%v err=%v", woke, err)
	}
	if woke, err := m.Callback("t1", "ship", "expected", 107); err != nil || woke {
		t.Fatalf("其它步骤的回调必须忽略：woke=%v err=%v", woke, err)
	}
	if woke, err := m.Callback("t1", "charge", "expected", 110); err != nil || !woke {
		t.Fatalf("匹配的回调应唤醒：woke=%v err=%v", woke, err)
	}
	if got := len(m.Pending()); got != 0 {
		t.Fatalf("唤醒后不应再挂起，实为 %d", got)
	}
	if woke, _ := m.Callback("t1", "charge", "expected", 111); woke {
		t.Fatal("已结束的等待不应再次唤醒")
	}
}

func TestTickExpiresLostCallback(t *testing.T) {
	m, _ := Open(NewMemStore())
	if _, err := m.Begin("t1", "charge", "cb1", 30, 100); err != nil {
		t.Fatal(err)
	}
	expired, err := m.Tick(129)
	if err != nil || len(expired) != 0 {
		t.Fatalf("未到 Deadline 不应过期：%v %v", expired, err)
	}
	expired, err = m.Tick(130)
	if err != nil || len(expired) != 1 || expired[0].State != Expired {
		t.Fatalf("到达 Deadline 应过期：%v %v", expired, err)
	}
	if got := len(m.Pending()); got != 0 {
		t.Fatalf("过期后不应再挂起，实为 %d", got)
	}
	if woke, _ := m.Callback("t1", "charge", "cb1", 131); woke {
		t.Fatal("过期后迟到的回调不应唤醒任务")
	}
}

func TestRestartRecoversWaitAndCallbackIdentity(t *testing.T) {
	store := NewMemStore()
	m, _ := Open(store)
	if _, err := m.Begin("t1", "charge", "cb-1", 30, 100); err != nil {
		t.Fatal(err)
	}

	// 模拟重启：丢弃内存中的 Manager，只从存储恢复。
	m2, err := Open(store)
	if err != nil {
		t.Fatal(err)
	}
	pending := m2.Pending()
	if len(pending) != 1 || pending[0].CallbackID != "cb-1" || pending[0].Deadline != 130 {
		t.Fatalf("重启后应恢复到在等 cb-1 且 Deadline=130：%+v", pending)
	}
	if woke, _ := m2.Callback("t1", "charge", "cb-1", 110); !woke {
		t.Fatal("重启后匹配回调仍应唤醒")
	}
}

func TestRestartExpiryIsPersisted(t *testing.T) {
	store := NewMemStore()
	m, _ := Open(store)
	if _, err := m.Begin("t1", "charge", "cb-1", 30, 100); err != nil {
		t.Fatal(err)
	}
	m2, _ := Open(store)
	if _, err := m2.Tick(1000); err != nil {
		t.Fatal(err)
	}
	m3, _ := Open(store)
	if got := m3.Pending(); len(got) != 0 {
		t.Fatalf("过期状态必须落存储，重启后不应复活：%+v", got)
	}
}

func TestFileStorePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waits.json")
	m, _ := Open(NewFileStore(path))
	if _, err := m.Begin("t1", "charge", "cb-1", 30, 100); err != nil {
		t.Fatal(err)
	}

	// 换一个进程视角：新建 FileStore，只读磁盘。
	m2, err := Open(NewFileStore(path))
	if err != nil {
		t.Fatal(err)
	}
	pending := m2.Pending()
	if len(pending) != 1 || pending[0].CallbackID != "cb-1" {
		t.Fatalf("文件存储重启后未恢复等待：%+v", pending)
	}
	if woke, _ := m2.Callback("t1", "charge", "cb-1", 110); !woke {
		t.Fatal("文件存储恢复后匹配回调应唤醒")
	}

	m3, _ := Open(NewFileStore(path))
	if got := m3.Pending(); len(got) != 0 {
		t.Fatalf("唤醒状态未落盘，重启后复活：%+v", got)
	}
}

func TestFileStoreContainsCallbackID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waits.json")
	m, _ := Open(NewFileStore(path))
	if _, err := m.Begin("t1", "charge", "cb-1", 30, 100); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"callback_id": "cb-1"`) {
		t.Fatalf("存储中必须带期望回调标识：%s", b)
	}
}

// --- 对照实验：有超时/无超时 × 有持久化/无持久化 ---

type engine interface {
	begin(task, step, cb string, now int)
	callback(task, step, cb string, now int) bool
	tick(now int) int
	restart()
}

// prodEngine 用新设计：等待必有超时，状态落存储，重启后恢复。
type prodEngine struct {
	store Store
	m     *Manager
}

func newProdEngine() *prodEngine {
	e := &prodEngine{store: NewMemStore()}
	e.m, _ = Open(e.store)
	return e
}

func (e *prodEngine) begin(task, step, cb string, now int) {
	_, _ = e.m.Begin(task, step, cb, 30, now)
}
func (e *prodEngine) callback(task, step, cb string, now int) bool {
	woke, _ := e.m.Callback(task, step, cb, now)
	return woke
}
func (e *prodEngine) tick(now int) int {
	expired, _ := e.m.Tick(now)
	return len(expired)
}
func (e *prodEngine) restart() { e.m, _ = Open(e.store) }

// legacyEngine 复刻旧设计：等待只在内存。timeout/persist 两个开关
// 用来把两版差异拆成可单独观察的轴。
type legacyEngine struct {
	waits   map[string]Record
	timeout bool
	persist bool
	store   *MemStore
}

func newLegacyEngine(timeout, persist bool) *legacyEngine {
	return &legacyEngine{waits: map[string]Record{}, timeout: timeout, persist: persist, store: NewMemStore()}
}

func (e *legacyEngine) begin(task, step, cb string, now int) {
	r := Record{TaskID: task, Step: step, CallbackID: cb, State: Pending, OpenedAt: now}
	if e.timeout {
		r.Timeout = 30
		r.Deadline = now + 30
	}
	e.waits[key(task, step)] = r
	if e.persist {
		_ = e.store.Put(r)
	}
}

func (e *legacyEngine) callback(task, step, cb string, now int) bool {
	k := key(task, step)
	r, ok := e.waits[k]
	if !ok || r.CallbackID != cb {
		return false
	}
	r.State = Resumed
	delete(e.waits, k)
	if e.persist {
		_ = e.store.Put(r)
	}
	return true
}

func (e *legacyEngine) tick(now int) int {
	if !e.timeout {
		return 0
	}
	n := 0
	for k, r := range e.waits {
		if r.Deadline > 0 && now >= r.Deadline {
			if e.persist {
				r.State = Expired
				_ = e.store.Put(r)
			}
			delete(e.waits, k)
			n++
		}
	}
	return n
}

func (e *legacyEngine) restart() {
	e.waits = map[string]Record{}
	if !e.persist {
		return
	}
	recs, _ := e.store.All()
	for _, r := range recs {
		if r.State == Pending {
			e.waits[key(r.TaskID, r.Step)] = r
		}
	}
}

func runDesign(e engine, n, lost int, restart bool) (resumed, expired, hang int) {
	const (
		earlyAt = 5
		lateAt  = 15
		tickAt  = 100
	)
	alive := n - lost
	early := alive * 60 / 100 // 其余存活回调在重启之后到达
	if !restart {
		early = alive // 不重启时所有存活回调都按到达处理
	}
	for i := 0; i < n; i++ {
		e.begin(taskID(i), "charge", cbID(i), 0)
		if i >= alive || i >= early {
			continue
		}
		if e.callback(taskID(i), "charge", cbID(i), earlyAt) {
			resumed++
		}
	}
	if restart {
		e.restart()
	}
	for i := early; i < alive; i++ {
		if e.callback(taskID(i), "charge", cbID(i), lateAt) {
			resumed++
		}
	}
	expired = e.tick(tickAt)
	hang = n - resumed - expired
	return
}

func taskID(i int) string { return fmt.Sprintf("t-%02d", i) }
func cbID(i int) string   { return fmt.Sprintf("cb-%02d", i) }

func TestDesignComparison(t *testing.T) {
	const n, lost = 100, 19 // 19% 回调丢失，对应题设的一成九
	arms := []struct {
		name    string
		timeout bool
		persist bool
		restart bool
	}{
		{"无超时+无持久化（旧设计）", false, false, true},
		{"有超时+无持久化", true, false, true},
		{"无超时+有持久化", false, true, true},
		{"有超时+有持久化（新设计）", true, true, true},
		{"对照组：有超时+有持久化但不重启", true, true, false},
	}
	for _, arm := range arms {
		var e engine
		if arm.timeout && arm.persist {
			e = newProdEngine()
		} else {
			e = newLegacyEngine(arm.timeout, arm.persist)
		}
		resumed, expired, hang := runDesign(e, n, lost, arm.restart)
		t.Logf("%-30s 唤醒=%2d 过期=%2d 悬挂=%2d 悬挂占比=%d%%",
			arm.name, resumed, expired, hang, hang*100/n)
	}
}

// --- 字段缺失时的重启恢复率 ---

// rawStore 按数组存等待标记，不做 key 归并，便于在 Open() 边界上
// 观察每个字段缺失的影响。
type rawStore struct{ recs []Record }

func (s *rawStore) Put(r Record) error {
	s.recs = append(s.recs, r)
	return nil
}
func (s *rawStore) All() ([]Record, error) { return s.recs, nil }

func TestFieldAblationRecoveryRate(t *testing.T) {
	const n = 100
	cases := []struct {
		name string
		drop func(*Record)
	}{
		{"完整", func(*Record) {}},
		{"缺 TaskID", func(r *Record) { r.TaskID = "" }},
		{"缺 Step", func(r *Record) { r.Step = "" }},
		{"缺 CallbackID", func(r *Record) { r.CallbackID = "" }},
		{"缺 State", func(r *Record) { r.State = "" }},
		{"缺 Deadline（保留 OpenedAt+Timeout）", func(r *Record) { r.Deadline = 0 }},
		{"缺 Timeout（保留 OpenedAt+Deadline）", func(r *Record) { r.Timeout = 0 }},
		{"缺 OpenedAt（保留 Timeout+Deadline）", func(r *Record) { r.OpenedAt = 0 }},
		{"缺 OpenedAt+Deadline（仅剩 Timeout）", func(r *Record) { r.OpenedAt, r.Deadline = 0, 0 }},
	}
	for _, c := range cases {
		store := &rawStore{}
		for i := 0; i < n; i++ {
			r := Record{
				TaskID: taskID(i), Step: "charge", CallbackID: cbID(i),
				State: Pending, OpenedAt: 100, Timeout: 30, Deadline: 130,
			}
			c.drop(&r)
			_ = store.Put(r)
		}
		m, _ := Open(store)
		recovered := len(m.Pending())
		broken := len(m.Broken())
		expired, _ := m.Tick(1000)
		// broken 标记不会回到 pending，也没有可过期路径，同样算悬挂。
		hangs := n - len(expired)
		t.Logf("%-38s 恢复=%2d/%-2d 无法解析=%2d 可过期=%2d 悬挂=%2d 恢复率=%d%%",
			c.name, recovered, n, broken, len(expired), hangs, recovered*100/n)
	}
}

func TestMissingCallbackIDIsUnrecoverable(t *testing.T) {
	// 缺回调标识时不能猜默认值：宽松实现会让任意回调唤醒任务。
	store := NewMemStore()
	_ = store.Put(Record{TaskID: "t1", Step: "charge", State: Pending, OpenedAt: 100, Timeout: 30, Deadline: 130})
	m, _ := Open(store)
	if len(m.Broken()) != 1 || len(m.Pending()) != 0 {
		t.Fatalf("缺回调标识应不可恢复：broken=%d pending=%d", len(m.Broken()), len(m.Pending()))
	}
}

func TestUnknownStateRejected(t *testing.T) {
	store := NewMemStore()
	_ = store.Put(Record{TaskID: "t1", Step: "s", CallbackID: "cb", State: "corrupted", OpenedAt: 100, Timeout: 30, Deadline: 130})
	m, _ := Open(store)
	if len(m.Broken()) != 1 || len(m.Pending()) != 0 {
		t.Fatal("未知状态应判为无法恢复")
	}
}

func TestFileStoreJSONShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waits.json")
	store := NewFileStore(path)
	_ = store.Put(Record{TaskID: "t1", Step: "charge", CallbackID: "cb-1", State: Pending, OpenedAt: 100, Timeout: 30, Deadline: 130})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recs []Record
	if err := json.Unmarshal(b, &recs); err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].CallbackID != "cb-1" || recs[0].Deadline != 130 {
		t.Fatalf("落盘字段不完整：%+v", recs)
	}
}
