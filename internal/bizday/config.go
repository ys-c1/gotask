package bizday

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Source 是业务日口径配置中心的数据源抽象。
//
// 本地快照文件（FileSource）是配置中心在本机的落盘/sidecar 缓存；
// 生产环境可实现为 HTTP 配置中心、etcd/Nacos/Apollo 客户端，
// 拉到新快照后调用 Center.Replace 即可热生效，改 cutoff 不用发版。
type Source interface {
	LoadConfig(ctx context.Context) (*Config, error)
}

// FileSource 从本地 JSON 快照文件读取配置（格式同 artifacts/config/bizday.v*.json）。
type FileSource struct {
	Path string
}

// LoadConfig 实现 Source。
func (s FileSource) LoadConfig(ctx context.Context) (*Config, error) {
	if s.Path == "" {
		return nil, errors.New("FileSource.Path 为空")
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return nil, fmt.Errorf("读取业务日配置 %s 失败: %w", s.Path, err)
	}
	return ParseConfig(data)
}

// ParseConfig 解析并校验一版配置快照；任一租户时区/cutoff 非法都返回错误，
// 由调用方决定是否拒绝该版配置（Center 会继续保留上一版可用快照）。
func ParseConfig(data []byte) (*Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("业务日配置 JSON 解析失败: %w", err)
	}
	if err := Validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ParseConfigFile 读取并解析配置文件。
func ParseConfigFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseConfig(data)
}

// Validate 校验整版配置：默认口径与每个租户口径都必须可解析。
func Validate(cfg *Config) error {
	if cfg == nil {
		return ErrNilConfig
	}
	if _, err := buildRule("default", cfg.Default); err != nil {
		return fmt.Errorf("default 口径非法: %w", err)
	}
	for id, tc := range cfg.Tenants {
		if _, err := buildRule(id, tc); err != nil {
			return err
		}
	}
	return nil
}

// ReloadResult 描述一次配置热加载的差异。
type ReloadResult struct {
	FromVersion    int      // 旧快照版本
	ToVersion      int      // 新快照版本
	Changed        bool     // 版本或任一租户口径是否变化
	ChangedTenants []string // 口径（时区/cutoff）发生变化的租户，排序去重
}

// ChangeListener 在配置快照热替换后被同步回调（监听器应快速返回、勿阻塞）。
type ChangeListener func(prev, next *Config, diff *ReloadResult)

// Center 是业务日切配置中心的进程内客户端：
// 持有一版不可变快照的原子指针，所有打标/分批都读 Current()，
// 热更新通过 Replace/Reload 原子切换，读路径无锁、写路径串行。
type Center struct {
	src Source

	cur atomic.Pointer[Config]

	subMu sync.RWMutex
	subs  map[uint64]ChangeListener
	next  uint64
}

// NewCenter 用一版已校验的配置直接建中心（测试与内嵌配置场景）。
func NewCenter(cfg *Config) (*Center, error) {
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	c := &Center{subs: map[uint64]ChangeListener{}}
	c.cur.Store(cfg)
	return c, nil
}

// NewFileCenter 从配置快照文件建中心并立即加载首版。
func NewFileCenter(path string) (*Center, error) {
	src := FileSource{Path: path}
	cfg, err := src.LoadConfig(context.Background())
	if err != nil {
		return nil, err
	}
	c := &Center{src: src, subs: map[uint64]ChangeListener{}}
	c.cur.Store(cfg)
	return c, nil
}

// Current 返回当前生效的配置快照（永不为 nil：构造时已加载首版）。
func (c *Center) Current() *Config { return c.cur.Load() }

// Rule 是 Current().Rule 的快捷方式。
func (c *Center) Rule(tenant string) (Rule, error) {
	return c.Current().Rule(tenant)
}

// Subscribe 订阅配置变更，返回订阅 ID 与取消函数。
func (c *Center) Subscribe(fn ChangeListener) (uint64, func()) {
	c.subMu.Lock()
	c.next++
	id := c.next
	c.subs[id] = fn
	c.subMu.Unlock()
	return id, func() {
		c.subMu.Lock()
		delete(c.subs, id)
		c.subMu.Unlock()
	}
}

// Replace 校验并原子切换到新快照；校验失败时保留旧快照并返回错误，
// 保证错误口径不会污染补跑打标。语义无变化时不触发订阅回调。
func (c *Center) Replace(cfg *Config) (*ReloadResult, error) {
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	prev := c.cur.Load()
	diff := Diff(prev, cfg)
	c.cur.Store(cfg)
	if diff.Changed {
		c.notify(prev, cfg, diff)
	}
	return diff, nil
}

// Reload 从 Source（配置中心/快照文件）重新拉取并热替换。
// 数据源读取或校验失败时保留当前快照，错误返回给调用方记录/告警。
func (c *Center) Reload(ctx context.Context) (*ReloadResult, error) {
	if c.src == nil {
		return nil, errors.New("Center 未配置 Source，请改用 Replace 推送新快照")
	}
	cfg, err := c.src.LoadConfig(ctx)
	if err != nil {
		return nil, err
	}
	return c.Replace(cfg)
}

// Watch 按 interval 轮询数据源并热加载，直到 ctx 取消。
// 这是文件快照/弱配置中心的兜底订阅；接长连接推送的配置中心可直接调 Replace。
// onError 可为 nil；轮询本身不会因单次加载失败而退出。
func (c *Center) Watch(ctx context.Context, interval time.Duration, onError func(error)) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := c.Reload(ctx); err != nil && onError != nil {
				onError(err)
			}
		}
	}
}

func (c *Center) notify(prev, next *Config, diff *ReloadResult) {
	c.subMu.RLock()
	listeners := make([]ChangeListener, 0, len(c.subs))
	for _, fn := range c.subs {
		listeners = append(listeners, fn)
	}
	c.subMu.RUnlock()
	for _, fn := range listeners {
		fn(prev, next, diff)
	}
}

// Diff 比较两版配置的业务日口径差异（只比语义字段，忽略 UpdatedAt 等元数据）。
func Diff(prev, next *Config) *ReloadResult {
	d := &ReloadResult{FromVersion: prev.Version, ToVersion: next.Version}
	if prev.Version != next.Version {
		d.Changed = true
	}
	changed := map[string]bool{}
	if !tenantEqual(prev.Default, next.Default) {
		d.Changed = true
		name := prev.Default.Tenant
		if name == "" {
			name = "default"
		}
		changed[name] = true
	}
	names := map[string]struct{}{}
	for k := range prev.Tenants {
		names[k] = struct{}{}
	}
	for k := range next.Tenants {
		names[k] = struct{}{}
	}
	for name := range names {
		if !tenantEqual(prev.Tenants[name], next.Tenants[name]) {
			d.Changed = true
			changed[name] = true
		}
	}
	for name := range changed {
		d.ChangedTenants = append(d.ChangedTenants, name)
	}
	sort.Strings(d.ChangedTenants)
	return d
}

// tenantEqual 比较两条租户口径的语义字段。
func tenantEqual(a, b TenantConfig) bool {
	return a.Tenant == b.Tenant && a.Timezone == b.Timezone &&
		strings.TrimSpace(a.Cutoff) == strings.TrimSpace(b.Cutoff)
}
