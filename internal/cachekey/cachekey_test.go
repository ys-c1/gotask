package cachekey

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestTenantKeyBucketsByTenantAndLang(t *testing.T) {
	b := New("gotask")
	k1, err := b.TenantKey("acme", "zh-CN", "ui_copy")
	// lang 含 '-' 合法；zh-CN 字符集允许 -。
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := b.TenantKey("acme", "en-US", "ui_copy")
	k3, _ := b.TenantKey("globex", "zh-CN", "ui_copy")
	k4, _ := b.TenantKey("acme", "zh-CN", "quota_policy")
	want1 := "gotask:tenant:acme:lang:zh-CN:ui_copy"
	if k1 != want1 {
		t.Fatalf("租户键格式错误：%s want %s", k1, want1)
	}
	if k1 == k2 || k1 == k3 || k1 == k4 {
		t.Fatal("租户/语言/字段任一不同都必须产生不同键")
	}
	// 解析回结构化键。
	parsed, err := Parse(k2)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scope != Tenant || parsed.Tenant != "acme" || parsed.Lang != "en-US" || parsed.Field != "ui_copy" {
		t.Fatalf("解析结果错误：%+v", parsed)
	}
	// 不带前缀的形式也能解析。
	if _, err := Parse("tenant:acme:lang:zh:ui_copy"); err != nil {
		t.Fatal(err)
	}
}

func TestCommonKeyOnlyAllowsCommonFields(t *testing.T) {
	b := New("gotask")
	k, err := b.CommonKey("workflow_schema")
	if err != nil {
		t.Fatal(err)
	}
	if k != "gotask:common:workflow_schema" {
		t.Fatalf("公共键格式错误：%s", k)
	}
	p, err := Parse(k)
	if err != nil || p.Scope != Common || p.Tenant != "" || p.Lang != "" || p.Field != "workflow_schema" {
		t.Fatalf("公共键解析错误：%+v err=%v", p, err)
	}
	// 租户/语言相关字段禁止进公共键。
	_, err = b.CommonKey("ui_copy")
	if !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("非公共字段应返回 model.ErrBadOption，got %v", err)
	}
	_, err = b.CommonKey("quota_policy")
	if !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("配额策略是租户级字段，不应进公共键，got %v", err)
	}
	// 自定义白名单。
	b2 := NewWithCommon("svc", "public_dict")
	if _, err := b2.CommonKey("public_dict"); err != nil {
		t.Fatalf("白名单字段应允许：%v", err)
	}
	if _, err := b2.CommonKey("system_config"); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("未注册的默认公共字段在自定义构造器中应被拒，got %v", err)
	}
}

func TestKeyValidation(t *testing.T) {
	b := New("gotask")
	if _, err := b.TenantKey("", "zh", "f"); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("空租户应报错，got %v", err)
	}
	if _, err := b.TenantKey("acme", "", "f"); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("空语言应报错，got %v", err)
	}
	if _, err := b.TenantKey("acme", "zh", "bad:field"); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("含分隔符字段应报错，got %v", err)
	}
	if _, err := b.CommonKey(""); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("空公共字段应报错，got %v", err)
	}
	if _, err := Parse("weird:key"); err == nil {
		t.Fatal("缺少作用域段的键应解析失败")
	}
	if _, err := Parse("tenant:a:lang:zh"); err == nil {
		t.Fatal("租户键缺字段应解析失败")
	}
}

func TestStoreBucketIsolationAndCommonSharing(t *testing.T) {
	b := New("gotask")
	s := NewStore()
	zhA, _ := b.TenantKey("acme", "zh", "ui_copy")
	enA, _ := b.TenantKey("acme", "en", "ui_copy")
	zhB, _ := b.TenantKey("globex", "zh", "ui_copy")
	common, _ := b.CommonKey("workflow_schema")
	s.Set(zhA, "ACME 中文文案")
	s.Set(enA, "ACME English copy")
	s.Set(zhB, "GLOBEX 中文文案")
	s.Set(common, "DAG 结构 v3")

	if v, ok := s.Get(zhA); !ok || v != "ACME 中文文案" {
		t.Fatalf("租户A中文桶读取错误：%v %v", v, ok)
	}
	if v, _ := s.Get(enA); v != "ACME English copy" {
		t.Fatal("租户A英文桶应与中文桶隔离")
	}
	if v, _ := s.Get(zhB); v != "GLOBEX 中文文案" {
		t.Fatal("租户B中文桶应与租户A隔离")
	}
	// 公共键被所有租户/语言共享同一份。
	if v, ok := s.Get(common); !ok || v != "DAG 结构 v3" {
		t.Fatalf("公共键读取错误：%v %v", v, ok)
	}
	if s.Len() != 4 {
		t.Fatalf("应有 4 个独立键，实际 %d", s.Len())
	}
	s.Delete(zhA)
	if _, ok := s.Get(zhA); ok {
		t.Fatal("删除后不应可读")
	}
}
