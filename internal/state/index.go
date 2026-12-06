package state

import "errors"

// Replay 在换执行者后按任务号重建进度：返回已命中步骤、需重算步骤。
// 只有 ErrNotFound 记为未命中（该重算）；损坏、截断的记录返回错误，
// 由调用方决定重传还是人工处理——不能把数据损坏静默当成缓存未命中。
func Replay(s Store, taskID string, steps []string, kind Kind) (hits map[string]bool, missing []string, err error) {
	hits = map[string]bool{}
	if taskID == "" {
		return hits, append([]string(nil), steps...), nil
	}
	for _, step := range steps {
		_, gerr := Get(s, Key{TaskID: taskID, StepID: step}, kind)
		switch {
		case gerr == nil:
			hits[step] = true
		case errors.Is(gerr, ErrNotFound):
			missing = append(missing, step)
		default:
			return hits, missing, gerr
		}
	}
	return hits, missing, nil
}

// Replayed 是重跑计数：迁移前后能命中的步骤数与需要从头算的步骤数。
type Replayed struct {
	TaskID     string
	Steps      int
	Hit        int
	Recomputed int
}

// Count 给出外置后可避免的重算量。本地缓存版按 Steps 计，外置版按 Recomputed 计。
func Count(s Store, taskID string, steps []string, kind Kind) (Replayed, error) {
	_, missing, err := Replay(s, taskID, steps, kind)
	if err != nil {
		return Replayed{}, err
	}
	return Replayed{TaskID: taskID, Steps: len(steps), Hit: len(steps) - len(missing), Recomputed: len(missing)}, nil
}
