// 队列任务读取前的版本窗口检查与重排。
package dataversion

import "gotask/internal/model"

// Job 是队列里的一个任务，Data 是它要读的数据版本。
type Job struct {
	ID     string
	Data   Version
	waited int
}

// Queue 是待执行任务队列。
type Queue struct {
	jobs    []*Job
	support Support
	known   map[Version]bool
	maxWait int
}

// NewQueue 建队列。maxWait 是“查不到就等下一轮”的最大轮数，
// 超过仍查不到则进死信，避免任务无限空转；必须大于 0。
func NewQueue(support Support, known []Version, maxWait int) (*Queue, error) {
	if maxWait <= 0 || support.Major < 0 {
		return nil, model.ErrBadOption
	}
	q := &Queue{support: support, known: map[Version]bool{}, maxWait: maxWait}
	for _, v := range known {
		q.known[v] = true
	}
	return q, nil
}

// Enqueue 入队。
func (q *Queue) Enqueue(j Job) error {
	if j.ID == "" {
		return model.ErrBadOption
	}
	cp := j
	q.jobs = append(q.jobs, &cp)
	return nil
}

// Learn 登记新出现的数据版本，下一轮即可被查到。
func (q *Queue) Learn(v Version) { q.known[v] = true }

// Len 返回队列长度。
func (q *Queue) Len() int { return len(q.jobs) }

// Dead 返回进入死信的任务 ID（等满 maxWait 轮仍查不到版本）。
func (q *Queue) Dead() []string {
	var out []string
	for _, j := range q.jobs {
		if j.waited >= q.maxWait {
			out = append(out, j.ID)
		}
	}
	return out
}

// Poll 处理队首一个非死信任务，返回准入结论与该任务：
//   - Admit：任务出队，交给执行；
//   - Reject：任务出队并返回 ErrOutsideWindow，不再重试；
//   - WaitNext：版本查不到，任务回到队尾等下一轮，等待轮数加一；
//     等满 maxWait 轮仍查不到，标记为死信留在队列，返回 ErrVersionUnknown，
//     后续 Poll 跳过死信；队列只剩死信时返回 ErrEmpty。
func (q *Queue) Poll() (Job, string, error) {
	var head *Job
	for len(q.jobs) > 0 {
		head = q.jobs[0]
		if head.waited < q.maxWait {
			break
		}
		// 队首是死信，转到队尾继续找可处理的任务。
		q.jobs = append(q.jobs[1:], head)
		if q.allDead() {
			return Job{}, "", model.ErrEmpty
		}
	}
	if len(q.jobs) == 0 {
		return Job{}, "", model.ErrEmpty
	}
	decision, err := Check(q.support, head.Data, q.knownVersions())
	switch decision {
	case Admit:
		q.jobs = q.jobs[1:]
		return *head, Admit, nil
	case Reject:
		q.jobs = q.jobs[1:]
		return *head, Reject, err
	default:
		head.waited++
		if head.waited >= q.maxWait {
			// 进死信：留在队列，Poll 跳过，由 Dead() 回收。
			return *head, WaitNext, err
		}
		// 回队尾，下一轮再查。
		q.jobs = append(q.jobs[1:], head)
		return *head, WaitNext, err
	}
}

func (q *Queue) allDead() bool {
	for _, j := range q.jobs {
		if j.waited < q.maxWait {
			return false
		}
	}
	return true
}

func (q *Queue) knownVersions() []Version {
	out := make([]Version, 0, len(q.known))
	for v := range q.known {
		out = append(out, v)
	}
	return out
}
