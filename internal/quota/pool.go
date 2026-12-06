package quota

import (
	"fmt"
	"sort"

	"gotask/internal/model"
)

// Pool 是组内二层配额池：组总量固定，按业务类切分固有额度，
// 额度可在类之间临时借调，借出方恢复后按租约到期逐槽回收。
//
// 账本三类数：
//   - caps：各类固有额度，恒定，借调不改固有额度
//   - lendPair[from][to]：from 借给 to 且尚未回收的额度
//   - leases：在跑租约，记录每个槽位的资金来源（固有还是借入）
type Pool struct {
	total    int
	caps     map[string]int
	lendPair map[string]map[string]int
	leases   map[int]lease
	next     int
}

type lease struct {
	cls  string // 租约所属业务类
	from string // 资金来源类；空串表示占用 cls 自己的固有额度
}

// NewPool 建池；caps 之和必须等于 total，且各类额度为正。
func NewPool(total int, caps map[string]int) (*Pool, error) {
	if total <= 0 || len(caps) == 0 {
		return nil, model.ErrBadOption
	}
	sum := 0
	for _, c := range caps {
		if c <= 0 {
			return nil, model.ErrBadOption
		}
		sum += c
	}
	if sum != total {
		return nil, fmt.Errorf("%w: 固有额度之和 %d 不等于组总量 %d", model.ErrBadOption, sum, total)
	}
	cp := make(map[string]int, len(caps))
	for k, v := range caps {
		cp[k] = v
	}
	lendPair := make(map[string]map[string]int, len(cp))
	for c := range cp {
		lendPair[c] = map[string]int{}
	}
	return &Pool{
		total:    total,
		caps:     cp,
		lendPair: lendPair,
		leases:   map[int]lease{},
	}, nil
}

// Total 返回组总量。
func (p *Pool) Total() int { return p.total }

// Classes 返回全部业务类，字典序稳定。
func (p *Pool) Classes() []string {
	out := make([]string, 0, len(p.caps))
	for c := range p.caps {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// Cap 返回某类的固有额度。
func (p *Pool) Cap(c string) int { return p.caps[c] }

// Lent 返回某类已借出且尚未回收的额度。
func (p *Pool) Lent(c string) int {
	n := 0
	for _, v := range p.lendPair[c] {
		n += v
	}
	return n
}

// Borrowed 返回某类当前借入的额度。
func (p *Pool) Borrowed(c string) int {
	n := 0
	for _, m := range p.lendPair {
		n += m[c]
	}
	return n
}

// Used 返回某类在跑租约数（不论槽位资金来源）。
func (p *Pool) Used(c string) int {
	n := 0
	for _, l := range p.leases {
		if l.cls == c {
			n++
		}
	}
	return n
}

// Active 返回全组在跑租约数。
func (p *Pool) Active() int { return len(p.leases) }

// Free 返回某类当前可新开租约的槽位：固有 + 借入 - 在跑。
func (p *Pool) Free(c string) int {
	return p.caps[c] + p.Borrowed(c) - p.Used(c)
}

// Lend 从 from 向 to 临时借调，按 from 当前空闲槽位截断，返回实际借出量。
// 固有额度不变，只动借调账本。
func (p *Pool) Lend(from, to string, n int) int {
	if n <= 0 || from == to || p.caps[from] == 0 || p.caps[to] == 0 {
		return 0
	}
	if free := p.Free(from); free < n {
		n = free
	}
	if n <= 0 {
		return 0
	}
	if p.lendPair[from] == nil {
		p.lendPair[from] = map[string]int{}
	}
	p.lendPair[from][to] += n
	return n
}

// Admit 给 cls 开一个租约：优先占用固有槽位，不足时占用借入槽位。
// 返回租约 ID；无可用槽位时返回 false。
func (p *Pool) Admit(cls string) (int, bool) {
	if p.caps[cls] == 0 {
		return 0, false
	}
	ownUsed := 0
	for _, l := range p.leases {
		if l.cls == cls && l.from == "" {
			ownUsed++
		}
	}
	from := ""
	if ownUsed >= p.caps[cls] {
		// 固有额度占满，找一个尚有借入余量的来源类
		for lender, m := range p.lendPair {
			funded := 0
			for _, l := range p.leases {
				if l.cls == cls && l.from == lender {
					funded++
				}
			}
			if funded < m[cls] {
				from = lender
				break
			}
		}
		if from == "" {
			return 0, false
		}
	}
	id := p.next
	p.next++
	p.leases[id] = lease{cls: cls, from: from}
	return id, true
}

// Release 释放一个租约。
func (p *Pool) Release(id int) {
	if _, ok := p.leases[id]; !ok {
		return
	}
	delete(p.leases, id)
}

// LeaseFrom 返回租约的资金来源类；空串表示占用自身固有额度，第二个返回值表示租约是否存在。
func (p *Pool) LeaseFrom(id int) (string, bool) {
	l, ok := p.leases[id]
	if !ok {
		return "", false
	}
	return l.from, true
}

// Recallable 返回 from 当前可立即回收的额度：借出总量中未被在跑租约占用的部分。
// 被实时任务占着的槽位等其租约到期后才可回收，不强抢在跑任务。
func (p *Pool) Recallable(from string) int {
	out := p.Lent(from)
	for _, l := range p.leases {
		if l.from == from {
			out--
		}
	}
	if out < 0 {
		out = 0
	}
	return out
}

// Recall 从 to 收回 from 的借调额度，按可回收量截断，返回实际回收量。
// 在跑租约占用的部分留到到期后下一轮回收（借调回收的排空语义）。
func (p *Pool) Recall(from, to string, n int) int {
	if n <= 0 || p.lendPair[from] == nil {
		return 0
	}
	outstanding := p.lendPair[from][to]
	active := 0
	for _, l := range p.leases {
		if l.cls == to && l.from == from {
			active++
		}
	}
	if avail := outstanding - active; n > avail {
		n = avail
	}
	if n <= 0 {
		return 0
	}
	p.lendPair[from][to] -= n
	if p.lendPair[from][to] == 0 {
		delete(p.lendPair[from], to)
	}
	if len(p.lendPair[from]) == 0 {
		delete(p.lendPair, from)
	}
	return n
}

// Check 校验池不变量，仿真每轮调用，任何超卖或账本失衡立即暴露。
func (p *Pool) Check() error {
	sum := 0
	for _, c := range p.caps {
		sum += c
	}
	if sum != p.total {
		return fmt.Errorf("固有额度之和 %d 偏离总量 %d", sum, p.total)
	}
	if p.Active() > p.total {
		return fmt.Errorf("超卖：在跑 %d 超过总量 %d", p.Active(), p.total)
	}
	lentTotal, borrowedTotal := 0, 0
	for from, m := range p.lendPair {
		for to, n := range m {
			if n <= 0 {
				return fmt.Errorf("借调账本存在非正条目 %s->%s=%d", from, to, n)
			}
			lentTotal += n
			borrowedTotal += n
		}
	}
	if lentTotal != borrowedTotal {
		return fmt.Errorf("借出 %d 与借入 %d 不平", lentTotal, borrowedTotal)
	}
	for _, c := range p.Classes() {
		if p.Used(c) > p.caps[c]+p.Borrowed(c) {
			return fmt.Errorf("类 %s 超卖：在跑 %d 超过 固有%d+借入%d", c, p.Used(c), p.caps[c], p.Borrowed(c))
		}
		if p.Free(c) < 0 {
			return fmt.Errorf("类 %s 空闲槽位为负 %d", c, p.Free(c))
		}
	}
	// 每个资金来源的在跑租约不得超过其借出账本
	funded := map[string]int{}
	for _, l := range p.leases {
		if l.from != "" {
			funded[l.from]++
		}
	}
	for from, n := range funded {
		if n > p.Lent(from) {
			return fmt.Errorf("来源 %s 的在跑租约 %d 超过借出账本 %d", from, n, p.Lent(from))
		}
	}
	return nil
}
