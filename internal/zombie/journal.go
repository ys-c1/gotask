package zombie

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// 审计事件类型。
const (
	EvtEnqueue  = "enqueue"
	EvtDispatch = "dispatch"
	EvtProgress = "progress"
	EvtComplete = "complete"
	EvtFail     = "fail"
	EvtVerdict  = "verdict"
	EvtReassign = "reassign"
	EvtDead     = "dead"
)

// JournalEvent 是追加到 events.jsonl 的一条审计记录。
// 进度与处置事件只追加、不修改，用于事后回查“最近一次进度时间”和
// 每一次僵尸判定/重派的完整链条。
type JournalEvent struct {
	At      int      `json:"at"`
	Kind    string   `json:"kind"`
	TaskID  string   `json:"task_id"`
	Attempt int      `json:"attempt,omitempty"`
	Worker  string   `json:"worker,omitempty"`
	HBAt    int      `json:"hb_at,omitempty"`
	PGAt    int      `json:"pg_at,omitempty"`
	Seq     int      `json:"seq,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
	Detail  string   `json:"detail,omitempty"`
}

// Journal 是 append-only JSONL 审计日志。
type Journal struct {
	path string
	mu   sync.Mutex
}

// NewJournal 在 dir 下打开（或创建）events.jsonl。
func NewJournal(dir string) (*Journal, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Journal{path: filepath.Join(dir, "events.jsonl")}, nil
}

// Path 返回日志路径。
func (j *Journal) Path() string { return j.path }

// Append 追加一条事件（单行 JSON）。
func (j *Journal) Append(ev JournalEvent) error {
	if j == nil {
		return nil
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return err
	}
	return nil
}

// Read 回放全部事件（按写入顺序）。
func (j *Journal) Read() ([]JournalEvent, error) {
	if j == nil {
		return nil, nil
	}
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []JournalEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev JournalEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, sc.Err()
}

// LastProgress 从审计日志回放指定任务最近一次进度上报时间与序号；
// 没有进度事件时返回 false。这是“回查最近一次进度时间”的独立证据链，
// 与 tasks.json 中任务记录的 LastProgressAt 互为交叉校验。
func (j *Journal) LastProgress(taskID string) (at, seq int, ok bool) {
	evs, err := j.Read()
	if err != nil {
		return 0, 0, false
	}
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		if e.TaskID == taskID && e.Kind == EvtProgress {
			return e.PGAt, e.Seq, true
		}
	}
	return 0, 0, false
}

// ReassignCount 回放指定任务的重派事件数。
func (j *Journal) ReassignCount(taskID string) int {
	evs, err := j.Read()
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range evs {
		if e.TaskID == taskID && e.Kind == EvtReassign {
			n++
		}
	}
	return n
}
