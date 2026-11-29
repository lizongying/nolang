package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// TestFuncVarTypeToleratesDoubledModulePrefix 钉住 FuncVarTypeRef 的前缀回退。
//
// 背景（src/std/uuid.no 的 `sb ?= b.bytes[i]` 曾因此静默失效）：std 模块从 AST
// blob 回放时 curFuncName 会多一层模块前缀（`uuid.eq` → `uuid.uuid.eq`），而参数
// / 局部的型别是在烤 blob 那条路径上以单层名登记的。精确键落空时若不回退，
// indexBaseVarType 拿不到参数 `b` 的型别 → `?=` 推不出元素型别 → 不挂 ?T、不发
// LHS 预宣告 → 绑定名无型别无 slot（`sa` 走 self 分支有 methodStack 兜底所以正常，
// `b.` 开头的第二个绑定直接失效，表现为「同一 block 第二个 `?=` 不可用」）。
//
// 反向守门：**精确键优先**，剥前缀不得覆盖正确结果。
func TestFuncVarTypeToleratesDoubledModulePrefix(t *testing.T) {
	s := NewSemanticContext()
	s.SetFuncVarType("uuid.eq", "b", "uuid")
	s.SetFuncVarType("uuid.cmp", "i", "i64")

	cases := []struct {
		fn, varName, want string
	}{
		{"uuid.eq", "b", "uuid"},           // 精确键
		{"uuid.uuid.eq", "b", "uuid"},      // 多一层模块前缀（blob 回放）
		{"uuid.uuid.uuid.eq", "b", "uuid"}, // 逐层剥
		{"uuid.cmp", "i", "i64"},
		{"uuid.uuid.cmp", "i", "i64"},
	}
	for _, c := range cases {
		got, ok := s.FuncVarType(c.fn, c.varName)
		if !ok || got != c.want {
			t.Fatalf("FuncVarType(%q, %q) = (%q, %v), want (%q, true)", c.fn, c.varName, got, ok, c.want)
		}
	}

	// 未知变量名不得因剥前缀而"猜中"：回退只在键存在时生效。
	if got, ok := s.FuncVarType("uuid.uuid.eq", "nope"); ok {
		t.Fatalf("unknown var must stay unknown, got (%q, true)", got)
	}

	// 精确键优先：同名变量在不同函数作用域下各自取自己的型别。
	s.SetFuncVarType("uuid.uuid.eq", "b", "str")
	if got, _ := s.FuncVarType("uuid.uuid.eq", "b"); got != "str" {
		t.Fatalf("exact key must win over the stripped fallback, got %q", got)
	}
}

func TestFuncVarTypeDeclaredLocalShadowsGlobal(t *testing.T) {
	s := NewSemanticContext()
	s.SetVarType("updated", "execution")
	// Parse-time declaration tracking also has a legacy global snapshot. It must
	// not make an unrelated, untracked function look like a local shadow.
	s.SetDeclared("updated")
	s.SetFuncDeclared("module.run", "updated")

	for _, fn := range []string{"module.run", "module.module.run"} {
		if got, ok := s.FuncVarType(fn, "updated"); ok {
			t.Fatalf("declared local in %q must block the same-named global while its type is unknown, got %q", fn, got)
		}
	}

	// Global fallback remains available to genuine module-level readers and to
	// functions that have no local declaration with this name.
	for _, fn := range []string{"", "other-function"} {
		if got, ok := s.FuncVarType(fn, "updated"); !ok || got != "execution" {
			t.Fatalf("FuncVarType(%q, updated) = (%q, %v), want (execution, true)", fn, got, ok)
		}
	}
}

func TestLocalStructAliasShadowsGlobalFieldType(t *testing.T) {
	src := `row {
    values []i64
}

execution {
    values []str
}

updated = execution{}

run = (current-row row) {
    updated = current-row
    index = 0
    updated.values[index]: {
        ok -> _

        -> _
    }
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if len(p.Errors()) != 0 {
		t.Fatalf("parse errors: %v", p.Errors())
	}
	p.prog = prog

	// The struct alias is intentionally absent from FuncVarTypes. AST recovery
	// must derive row from current-row instead of accepting global execution.
	if got := p.astFieldAccessType("run", &DotExpression{
		Receiver: &Identifier{Value: "updated"},
		Property: "values",
	}); got != "[]i64" {
		t.Fatalf("local updated.values type = %q, want []i64", got)
	}
}
