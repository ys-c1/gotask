package cachekey

import "sync"

// Store 是按规范键存取的最小缓存，用来验证分桶键的隔离效果。
// 生产环境可把同一套键规则接到 Redis/本地缓存，键格式保持不变。
type Store struct {
	mu   sync.RWMutex
	data map[string]any
}

// NewStore 建空缓存。
func NewStore() *Store {
	return &Store{data: map[string]any{}}
}

// Set 写入一个键。
func (s *Store) Set(key string, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
}

// Get 读取一个键。
func (s *Store) Get(key string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok
}

// Delete 删除一个键。
func (s *Store) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
}

// Len 返回键数量。
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.data)
}
