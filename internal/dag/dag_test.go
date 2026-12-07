package dag

import (
	"testing"

	"gotask/internal/model"
)

func TestStrictRequiresDeclaration(t *testing.T) {
	g := New().Strict()
	err := g.Add(model.Step{Name: "undeclared", Fn: func() error { return nil }})
	if err == nil {
		t.Fatal("严格模式下未声明可重入性的步骤应被拒绝")
	}
	err = g.Add(model.Step{
		Name: "fund", Class: model.ClassFund, Reentrant: model.Reentrant,
		Fn: func() error { return nil },
	})
	if err != nil {
		t.Fatalf("已声明步骤应可入图：%v", err)
	}
	if len(g.Steps()) != 1 {
		t.Fatalf("应登记 1 个步骤，实为 %d", len(g.Steps()))
	}
}

func TestLaxModeKeepsLegacyBehavior(t *testing.T) {
	// 非严格模式保持旧行为：未声明步骤仍可入图，避免破坏既有调用方。
	g := New()
	if err := g.Add(model.Step{Name: "legacy", Fn: func() error { return nil }}); err != nil {
		t.Fatalf("非严格模式应兼容旧步骤：%v", err)
	}
}
