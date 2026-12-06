// Package lock 做带租期的执行锁：获取、续期、版本 fencing 与租期区间。
package lock

import "gotask/internal/model"

// NoLease 表示无租期：锁永不自动过期，持有者崩溃即卡死（对比版）。
const NoLease = -1

// Token 是持锁凭证，Version 即 fencing token，每次易主加一。
type Token struct {
	Owner   string
	Version int
}

// Record 是一把锁的当前状态。
type Record struct {
	Owner    string
	Version  int  // fencing token
	ExpireAt int  // 到期时刻（含）；NoLease 表示无租期
}

// held 判断记录在 now 时刻是否仍被持有。
func (r *Record) held(now int) bool {
	return r.ExpireAt == NoLease || now <= r.ExpireAt
}

// Store 是锁存储，时间由调用方推进。
type Store struct {
	now   int
	locks map[string]*Record
}

// NewStore 建锁存储。
func NewStore() *Store { return &Store{locks: map[string]*Record{}} }

// Advance 把时钟推进到 now。
func (s *Store) Advance(now int) { s.now = now }

// Now 返回当前时刻。
func (s *Store) Now() int { return s.now }

// Acquire 尝试获取锁；lease 必须为正或 NoLease。
// 锁空闲或已过期时获取成功，版本号加一。
func (s *Store) Acquire(key, owner string, lease int) (Token, bool) {
	if owner == "" || (lease != NoLease && lease <= 0) {
		return Token{}, false
	}
	ver := 1
	if r, ok := s.locks[key]; ok {
		if r.held(s.now) {
			return Token{}, false
		}
		ver = r.Version + 1
	}
	exp := NoLease
	if lease != NoLease {
		exp = s.now + lease
	}
	s.locks[key] = &Record{Owner: owner, Version: ver, ExpireAt: exp}
	return Token{Owner: owner, Version: ver}, true
}

// Renew 由持有者续期；只有持锁人、版本一致且锁未过期才成功。
// 续期失败即视为丢锁，调用方必须自行退出。
func (s *Store) Renew(key string, t Token, lease int) bool {
	r, ok := s.locks[key]
	if !ok || r.Owner != t.Owner || r.Version != t.Version || !r.held(s.now) {
		return false
	}
	if lease != NoLease && lease > 0 {
		r.ExpireAt = s.now + lease
	}
	return true
}

// Release 释放锁；版本不符的迟到释放不会影响新持锁人。
func (s *Store) Release(key string, t Token) bool {
	r, ok := s.locks[key]
	if !ok || r.Owner != t.Owner || r.Version != t.Version {
		return false
	}
	delete(s.locks, key)
	return true
}

// Fenced 判断 token 是否已失效：锁已易主（版本号落后）即被抢占，
// 旧实例复活后靠它识别并自行退出。
func (s *Store) Fenced(key string, t Token) bool {
	r, ok := s.locks[key]
	if !ok {
		return true
	}
	return r.Owner != t.Owner || r.Version != t.Version
}

// Guard 是一次持锁会话：续期、fencing 自查、释放。
type Guard struct {
	store *Store
	key   string
	token Token
	lease int
}

// Guard 获取锁并返回会话；失败返回 false。
func (s *Store) Guard(key, owner string, lease int) (*Guard, bool) {
	tok, ok := s.Acquire(key, owner, lease)
	if !ok {
		return nil, false
	}
	return &Guard{store: s, key: key, token: tok, lease: lease}, true
}

// Renew 续期一次；失败说明锁已丢，调用方必须自行退出。
func (g *Guard) Renew() bool { return g.store.Renew(g.key, g.token, g.lease) }

// Check 自查 fencing：被抢占返回 ErrFenced，旧实例据此自行退出。
func (g *Guard) Check() error {
	if g.store.Fenced(g.key, g.token) {
		return model.ErrFenced
	}
	return nil
}

// Release 释放锁；版本不符不影响新持锁人。
func (g *Guard) Release() bool { return g.store.Release(g.key, g.token) }

// LeasePolicy 决定任务租期；执行器只依赖接口，子类覆盖即生效。
type LeasePolicy interface {
	Lease(task string) int
}

// BasePolicy 是默认策略：所有任务同一租期。
type BasePolicy struct{ Sec int }

// Lease 返回统一租期。
func (p BasePolicy) Lease(string) int { return p.Sec }

// LongPolicy 嵌入 BasePolicy，对长任务单独放宽（子类覆盖基类）。
type LongPolicy struct {
	BasePolicy
	LongSec int
	IsLong  func(task string) bool
}

// Lease 长任务返回放宽后的租期，其余走基类。
func (p LongPolicy) Lease(task string) int {
	if p.IsLong != nil && p.IsLong(task) {
		return p.LongSec
	}
	return p.BasePolicy.Lease(task)
}
