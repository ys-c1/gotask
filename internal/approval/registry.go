// Package approval 的注册表部分：主流程策略与子流程策略分开存放、热更新。
package approval

import (
	"encoding/json"
	"sync"

	"gotask/internal/model"
)

// FileConfig 是策略配置文件的顶层结构，对应 configs 下的 JSON。
type FileConfig struct {
	Main     PolicyConfig            `json:"main"`
	Subflows map[string]PolicyConfig `json:"subflows"`
}

// LoadJSON 从 JSON 字节整体替换策略，配置非法时旧策略保持不变。
func (r *Registry) LoadJSON(raw []byte) error {
	var fc FileConfig
	if err := json.Unmarshal(raw, &fc); err != nil {
		return err
	}
	return r.Load(fc.Main, fc.Subflows)
}

// Registry 持有当前生效的审批策略，支持原子替换（监管口径调整时即时生效）。
//
// 主流程只有一套默认策略；每个子流程按所属主流程名单独定档。子流程不配置
// 策略时直接报错，而不是回退主流程——只定主流程等于给子流程留后门。
type Registry struct {
	mu       sync.RWMutex
	main     Policy
	subflows map[string]Policy
	// StrictSubflow 为 true（默认）时，子流程缺策略即拒绝判定；
	// 仅测试或灰度期可显式关闭，生产不得关闭。
	StrictSubflow bool
}

// NewRegistry 建注册表并校验主流程策略。
func NewRegistry(main Policy) (*Registry, error) {
	if len(main.Tiers) == 0 {
		return nil, model.ErrBadPolicy
	}
	return &Registry{main: main, subflows: map[string]Policy{}, StrictSubflow: true}, nil
}

// Load 从配置整体替换主流程策略与全部子流程策略，全部编译通过才生效。
func (r *Registry) Load(main PolicyConfig, subs map[string]PolicyConfig) error {
	mainP, err := FromConfig(main)
	if err != nil {
		return err
	}
	subP := make(map[string]Policy, len(subs))
	for name, cfg := range subs {
		if name == "" {
			return model.ErrBadPolicy
		}
		p, err := FromConfig(cfg)
		if err != nil {
			return err
		}
		subP[name] = p
	}
	r.mu.Lock()
	r.main = mainP
	r.subflows = subP
	r.mu.Unlock()
	return nil
}

// SetSubflow 单独装载或更新一个子流程策略。
func (r *Registry) SetSubflow(name string, cfg PolicyConfig) error {
	p, err := FromConfig(cfg)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.subflows[name] = p
	r.mu.Unlock()
	return nil
}

// Resolve 为一笔变更选出适用策略：子流程取其专属策略，主流程取默认策略。
func (r *Registry) Resolve(c model.Change) (Policy, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if c.Subflow != "" {
		p, ok := r.subflows[c.Subflow]
		if !ok {
			if r.StrictSubflow {
				return Policy{}, model.ErrNoPolicy
			}
			return r.main, nil
		}
		return p, nil
	}
	return r.main, nil
}

// Decide 一步完成选策略与定动作，返回动作与命中的档。
func (r *Registry) Decide(c model.Change) (string, Tier, error) {
	p, err := r.Resolve(c)
	if err != nil {
		return "", Tier{}, err
	}
	return p.Decide(c)
}

// MainPolicy 返回主流程策略副本。
func (r *Registry) MainPolicy() Policy {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.main
}

// SubflowPolicy 返回指定子流程策略副本，不存在时 ok=false。
func (r *Registry) SubflowPolicy(name string) (Policy, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.subflows[name]
	return p, ok
}
