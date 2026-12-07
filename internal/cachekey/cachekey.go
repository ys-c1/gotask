// Package cachekey 构造按租户与语言分桶的缓存键。
//
// 规则：
//   - 租户/语言相关的数据走租户桶键：tenant:<tenant>:lang:<lang>:<field>，
//     不同租户、不同语言天然隔离；
//   - 所有租户与语言共享的公共字段走公共键：common:<field>，
//     且 field 必须在公共字段白名单内——公共键只放公共字段，
//     租户个性化、语言文案等字段禁止进入公共键。
package cachekey

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gotask/internal/model"
)

// Scope 是键的作用域。
type Scope string

const (
	// Tenant 租户+语言分桶作用域。
	Tenant Scope = "tenant"
	// Common 跨租户、跨语言的公共作用域。
	Common Scope = "common"
)

// ErrInvalidKey 表示键的组成部分非法。
var ErrInvalidKey = errors.New("缓存键非法")

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)

// Key 是解析后的缓存键结构化表示。
type Key struct {
	Scope  Scope
	Tenant string
	Lang   string
	Field  string
}

// String 渲染为不带前缀的规范键串。
func (k Key) String() string {
	if k.Scope == Common {
		return "common:" + k.Field
	}
	return fmt.Sprintf("tenant:%s:lang:%s:%s", k.Tenant, k.Lang, k.Field)
}

// DefaultCommonFields 返回默认的公共字段白名单：
// 这些字段与具体租户、语言无关，才允许放进公共键。
func DefaultCommonFields() map[string]bool {
	return map[string]bool{
		"system_config":   true, // 系统级配置
		"feature_flags":   true, // 全局特性开关
		"workflow_schema": true, // 任务编排结构定义
		"version_matrix":  true, // 版本兼容矩阵
	}
}

// Builder 按统一前缀与公共字段白名单构造缓存键。
type Builder struct {
	Prefix       string
	CommonFields map[string]bool
}

// New 建一个带默认公共字段白名单的键构造器。
func New(prefix string) *Builder {
	return &Builder{Prefix: prefix, CommonFields: DefaultCommonFields()}
}

// NewWithCommon 用自定义公共字段白名单建构造器。
func NewWithCommon(prefix string, commonFields ...string) *Builder {
	m := make(map[string]bool, len(commonFields))
	for _, f := range commonFields {
		m[f] = true
	}
	return &Builder{Prefix: prefix, CommonFields: m}
}

func (b *Builder) render(k Key) string {
	if b != nil && b.Prefix != "" {
		return b.Prefix + ":" + k.String()
	}
	return k.String()
}

func validToken(v, what string) error {
	if v == "" {
		return fmt.Errorf("%w: %s不能为空", ErrInvalidKey, what)
	}
	if !tokenRe.MatchString(v) {
		return fmt.Errorf("%w: %s %q 只能包含字母、数字与 _ . -", ErrInvalidKey, what, v)
	}
	return nil
}

// TenantKey 生成租户+语言分桶键。tenant/lang/field 均不能为空或含冒号等分隔符。
func (b *Builder) TenantKey(tenant, lang, field string) (string, error) {
	if err := validToken(tenant, "租户"); err != nil {
		return "", errors.Join(err, model.ErrBadOption)
	}
	if err := validToken(lang, "语言"); err != nil {
		return "", errors.Join(err, model.ErrBadOption)
	}
	if err := validToken(field, "字段"); err != nil {
		return "", errors.Join(err, model.ErrBadOption)
	}
	return b.render(Key{Scope: Tenant, Tenant: tenant, Lang: lang, Field: field}), nil
}

// CommonKey 生成公共键；field 必须在公共字段白名单中，
// 否则说明该字段带租户/语言差异，应改用 TenantKey。
func (b *Builder) CommonKey(field string) (string, error) {
	if err := validToken(field, "公共字段"); err != nil {
		return "", errors.Join(err, model.ErrBadOption)
	}
	if b == nil || !b.CommonFields[field] {
		return "", fmt.Errorf("%w: 公共键字段 %q 不在公共字段白名单；租户/语言相关字段必须使用 TenantKey 分桶",
			model.ErrBadOption, field)
	}
	return b.render(Key{Scope: Common, Field: field}), nil
}

// Parse 解析 Builder 产出的键（允许带前缀），返回结构化 Key。
func Parse(raw string) (Key, error) {
	parts := strings.Split(raw, ":")
	// 找到作用域段，兼容 "<prefix>:tenant:..." 与 "tenant:..." 两种形式。
	scopeIdx := -1
	for i, p := range parts {
		if p == string(Tenant) || p == string(Common) {
			scopeIdx = i
			break
		}
	}
	if scopeIdx < 0 {
		return Key{}, fmt.Errorf("%w: 缺少作用域段 tenant/common", ErrInvalidKey)
	}
	scope := Scope(parts[scopeIdx])
	rest := parts[scopeIdx+1:]
	switch scope {
	case Common:
		if len(rest) != 1 {
			return Key{}, fmt.Errorf("%w: 公共键应为 common:<field>", ErrInvalidKey)
		}
		if err := validToken(rest[0], "字段"); err != nil {
			return Key{}, err
		}
		return Key{Scope: Common, Field: rest[0]}, nil
	case Tenant:
		// tenant:<tenant>:lang:<lang>:<field>
		if len(rest) != 4 || rest[1] != "lang" {
			return Key{}, fmt.Errorf("%w: 租户键应为 tenant:<tenant>:lang:<lang>:<field>", ErrInvalidKey)
		}
		k := Key{Scope: Tenant, Tenant: rest[0], Lang: rest[2], Field: rest[3]}
		if err := validToken(k.Tenant, "租户"); err != nil {
			return Key{}, err
		}
		if err := validToken(k.Lang, "语言"); err != nil {
			return Key{}, err
		}
		if err := validToken(k.Field, "字段"); err != nil {
			return Key{}, err
		}
		return k, nil
	default:
		return Key{}, fmt.Errorf("%w: 未知作用域 %q", ErrInvalidKey, scope)
	}
}
