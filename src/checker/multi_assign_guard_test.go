package checker

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 迴歸釘：guard 臂體（`cond -> { ... }`，語句級 IfExpression）裡的多返回值解構
// `p, q = f()` 的目標名必須被 multiAssignTargetNames 收錄，否則 mergeMultiAssignTargetTypes
// 拿不到 p/q 的型別，後續 `v = p + q` 把 float 載荷當成保守有號整數 → 誤報 ovf-int-default。
//
// collectLetsInStmts 早在 ExpressionStatement 分支下鑽了 guard 兩臂（見 checker.go），
// 但 multiAssignTargetNames 的同一分支只認巢狀呼叫 `f(...)(p, q)`，漏了 IfExpression。
func TestMultiAssignTargetNamesDescendsGuardArm(t *testing.T) {
	const src = `p = 0.0
q = 0.0
ready = true
ready -> {
    p, q = pair()
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	names := map[string]bool{}
	multiAssignTargetNames(prog.Statements, names)
	for _, want := range []string{"p", "q"} {
		if !names[want] {
			t.Fatalf("multiAssignTargetNames missed guard-arm target %q; got %v", want, names)
		}
	}
}

// 對照組：else 臂（`cond -> {...} ... -> {...}` 的 Alternative）同樣要下鑽，
// 避免只修 Consequence 的半成品通過上一條測試。
func TestMultiAssignTargetNamesDescendsGuardAlternative(t *testing.T) {
	const src = `p = 0.0
q = 0.0
ready = true
ready -> {
    p, q = pair()
} -> {
    p, q = other()
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	names := map[string]bool{}
	multiAssignTargetNames(prog.Statements, names)
	for _, want := range []string{"p", "q"} {
		if !names[want] {
			t.Fatalf("multiAssignTargetNames missed guard alternative target %q; got %v", want, names)
		}
	}
}
