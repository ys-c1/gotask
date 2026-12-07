// Package queue 是跳变留痕的任务队列，事后能查哪几轮被跳过、哪几轮被重跑。
//
// 每轮以 UTC 键为幂等主键：同一计划时刻最多执行一次。自动补齐与人工重放
// 都先查队列，已完成的键不会再入队，避免重复扣款。
package queue

import (
	"fmt"
	"sort"
	"time"

	"gotask/internal/model"
	"gotask/internal/schedule"
)

// 条目状态。Skip 是终态：该轮按策略本就不该执行。
const (
	Queued = "queued" // 已排入，待执行
	Done   = "done"   // 已执行
	Skip   = "skip"   // 按策略不执行（春季不存在 / 秋季第二遍）
)

// Multi 标在秋季两遍都跑的两轮上：同一计划时刻会执行两次。
const Multi = "multi"

// Entry 是队列里的一轮。
type Entry struct {
	Seq     int64  // 入队序号，单调递增
	Key     string // UTC RFC3339，幂等主键
	BatchID string // 批次：普通档与跳变档分开
	Zone    string
	Day     string // 本地日
	Wall    string // 本地读数，仅展示
	Kind    string
	Status  string
	Multi   bool // 同一计划时刻执行两次，对账时算重跑
	DST     bool // 跳变档标记，日志对账用
	Reason  string
	At      time.Time // 入队/完成时刻的墙上时间，仅展示
}

// String 返回一条可对账的单行文本。
func (e Entry) String() string {
	tag := "-"
	if e.DST {
		tag = "DST"
	}
	return fmt.Sprintf("seq=%d %s %-8s %-6s %s %s %q",
		e.Seq, tag, e.Status, e.Kind, e.Wall, e.Key, e.Reason)
}

// Log 是只追加的队列留痕。
type Log struct {
	entries []Entry
	seq     int64
	byKey   map[string]int // Key → 下标
}

// NewLog 建空日志。
func NewLog() *Log { return &Log{byKey: map[string]int{}} }

// Admit 把一天排程的每一轮写进队列。dp.Slots 含被跳过的档。
// 已入队的键保持原状态，不会因重放被改写（幂等，防重复扣款）。
func (l *Log) Admit(dp *schedule.DayPlan, now time.Time) []Entry {
	var added []Entry
	for _, s := range dp.Slots {
		if _, ok := l.byKey[s.Key]; ok {
			continue
		}
		status := Queued
		if s.Skip {
			status = Skip
		}
		l.seq++
		e := Entry{
			Seq: l.seq, Key: s.Key, BatchID: s.BatchID,
			Zone: dp.Spec.Zone, Day: dp.Day.Format("2006-01-02"),
			Wall: s.Wall,
			Kind: s.Kind, Status: status, DST: s.Jump,
			Reason: s.Note, At: now,
		}
		if s.Multi {
			e.Multi = true
		}
		l.byKey[s.Key] = len(l.entries)
		l.entries = append(l.entries, e)
		added = append(added, e)
	}
	return added
}

// Finish 把待执行的轮次标为已完成，返回实际完成的条数。
// 已完成的键再次调用不会重复计数。
func (l *Log) Finish(keys []string, now time.Time) int {
	n := 0
	for _, k := range keys {
		idx, ok := l.byKey[k]
		if !ok {
			continue
		}
		e := &l.entries[idx]
		if e.Status != Queued {
			continue
		}
		e.Status = Done
		e.At = now
		n++
	}
	return n
}

// Guard 把待执行轮次分成“可执行”和“已完成”，任何已完成的轮次都会
// 被挡下，避免自动补齐重复扣款。
func (l *Log) Guard(slots []schedule.Slot) (fresh []schedule.Slot, done []string) {
	for _, s := range slots {
		if idx, ok := l.byKey[s.Key]; ok && l.entries[idx].Status == Done {
			done = append(done, s.Key)
			continue
		}
		fresh = append(fresh, s)
	}
	return fresh, done
}

// Rounds 返回某批次的全部条目，按入队序号。
func (l *Log) Rounds(batch string) []Entry {
	return l.filter(func(e Entry) bool { return e.BatchID == batch })
}

// Skipped 返回某本地日被跳过的轮次，事后可查。
func (l *Log) Skipped(zone, day string) []Entry {
	return l.filter(func(e Entry) bool {
		return e.Zone == zone && e.Day == day && e.Status == Skip
	})
}

// Repeated 返回某本地日重跑的轮次（两遍都跑时的第二遍）。
func (l *Log) Repeated(zone, day string) []Entry {
	return l.filter(func(e Entry) bool {
		return e.Zone == zone && e.Day == day && e.Multi
	})
}

// All 返回全部条目副本。
func (l *Log) All() []Entry { return append([]Entry(nil), l.entries...) }

func (l *Log) filter(keep func(Entry) bool) []Entry {
	var out []Entry
	for _, e := range l.entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// ErrAlreadyExecuted 表示该轮已执行，重复补跑会重复扣款。
var ErrAlreadyExecuted = fmt.Errorf("%w: 该轮已执行", model.ErrBadOption)
