package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// Bare `?= expr` (no target) evaluates expr, propagates nil/err, and discards
// the ok payload. These tests pin the surface AST shape, inline arrow form, and
// the two parse-time diagnostics that still apply.

func TestBareUnwrapAssignSurface(t *testing.T) {
	src := `f = (a []i64, i i64) (r ?i64) {
    ?= a[i]
    r = 42
}
`
	_, prog := parseSurfaceWarn(t, src)
	fd, ok := prog.Statements[0].(*FunctionDefinition)
	if !ok {
		t.Fatalf("statement 0 is %T, want *FunctionDefinition", prog.Statements[0])
	}
	uas, ok := fd.Body.Statements[0].(*UnwrapAssignStatement)
	if !ok {
		t.Fatalf("body[0] is %T, want *UnwrapAssignStatement", fd.Body.Statements[0])
	}
	if !uas.IsBare() {
		t.Fatalf("IsBare() = false; Name=%v Target=%v", uas.Name, uas.Target)
	}
	if uas.Name != nil || uas.Target != nil {
		t.Fatalf("bare ?= must have nil Name/Target, got Name=%v Target=%v", uas.Name, uas.Target)
	}
	if uas.Token.Type != lexer.QUESTION_ASSIGN {
		t.Fatalf("Token = %s, want QUESTION_ASSIGN", uas.Token.Type)
	}
	if _, ok := uas.Value.(*IndexExpression); !ok {
		t.Fatalf("Value is %T, want *IndexExpression", uas.Value)
	}
	if got := uas.String(); got != "?= a[i]" {
		t.Errorf("String() = %q, want %q", got, "?= a[i]")
	}
	if got := uas.TargetName(); got != "" {
		t.Errorf("TargetName() = %q, want empty", got)
	}
}

func TestBareUnwrapAssignInlineArrow(t *testing.T) {
	src := `get = (cond bool, a []i64, i i64) (r ?i64) {
    cond -> ?= a[i]
    r = 1
}
`
	_, prog := parseSurfaceWarn(t, src)
	fd := prog.Statements[0].(*FunctionDefinition)
	ie, ok := fd.Body.Statements[0].(*ExpressionStatement)
	if !ok {
		t.Fatalf("body[0] is %T, want *ExpressionStatement", fd.Body.Statements[0])
	}
	ifExpr, ok := ie.Expression.(*IfExpression)
	if !ok {
		t.Fatalf("body[0].Expression is %T, want *IfExpression", ie.Expression)
	}
	if ifExpr.Consequence == nil || len(ifExpr.Consequence.Statements) != 1 {
		t.Fatalf("inline consequence should hold exactly one statement")
	}
	uas, ok := ifExpr.Consequence.Statements[0].(*UnwrapAssignStatement)
	if !ok {
		t.Fatalf("consequence[0] is %T, want *UnwrapAssignStatement", ifExpr.Consequence.Statements[0])
	}
	if !uas.IsBare() {
		t.Errorf("inline `cond -> ?= expr` must stay bare")
	}
}

func TestBareUnwrapAssignH0Clean(t *testing.T) {
	src := `f = (a []i64, i i64) (r ?i64) {
    ?= a[i]
    r = 42
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	// The default walk keeps the sugar node for H0 (skipSugarExpand).
	fd, ok := prog.Statements[0].(*FunctionDefinition)
	if !ok {
		t.Fatalf("statement 0 is %T, want *FunctionDefinition", prog.Statements[0])
	}
	uas, ok := fd.Body.Statements[0].(*UnwrapAssignStatement)
	if !ok || !uas.IsBare() {
		t.Fatalf("body[0] is %T (bare=%v), want bare *UnwrapAssignStatement", fd.Body.Statements[0], ok)
	}
	pkg := ASTToHIR(prog)
	if pkg == nil {
		t.Fatal("ASTToHIR returned nil")
	}
	if dump := pkg.Dump(); strings.Contains(dump, "Unknown") {
		t.Fatalf("bare ?= lowered to KUnknown:\n%s", dump)
	}
}

func TestBareUnwrapAssignRequiresOptionResult(t *testing.T) {
	src := `g = (d i64) {
    ?= 1 / d
}
`
	p := New(lexer.New(src))
	p.ParseProgram()
	errs := p.Errors()
	if len(errs) == 0 {
		t.Fatal("expected l86f91me error for bare ?= without an option result param")
	}
	if !strings.Contains(errs[0], "`?=` can only be used inside a function with an option-typed result param") {
		t.Errorf("unexpected error: %q", errs[0])
	}
	// Anchored on the `?=` token (line 2, column 5).
	if !strings.Contains(errs[0], "line 2, column 5") {
		t.Errorf("error not anchored at the bare `?=` token: %q", errs[0])
	}
}

func TestBareUnwrapAssignRejectsNonOptionRHS(t *testing.T) {
	src := `f = () (r ?i64) {
    ?= 10
    r = 1
}
`
	p := New(lexer.New(src))
	p.ParseProgram()
	errs := p.Errors()
	if len(errs) == 0 {
		t.Fatal("expected 5l952ztl error for a non-option RHS")
	}
	if !strings.Contains(errs[0], "is not an option — remove `?=`") {
		t.Errorf("unexpected error: %q", errs[0])
	}
}

// 裸 `?= f()` 被禁止：呼叫本身不會失敗，回傳 option 是正常返回值。
// 要傳播回傳的 option 必須綁定目標（`x ?= f()`）或顯式 match。
func TestBareUnwrapAssignRejectsCallExpression(t *testing.T) {
	rejected := []struct {
		name string
		src  string
	}{
		{
			name: "direct call",
			src: `f = () (r ?i64) {
    r = ok(1)
}
g = () (r ?i64) {
    ?= f()
    r = ok(2)
}
`,
		},
		{
			name: "grouped call",
			src: `f = () (r ?i64) {
    r = ok(1)
}
g = () (r ?i64) {
    ?= (f())
    r = ok(2)
}
`,
		},
		{
			name: "method call",
			src: `box = struct {
    v i64
}
box.get = () (r ?i64) {
    r = ok(1)
}
g = (b box) (r ?i64) {
    ?= b.get()
    r = ok(2)
}
`,
		},
		{
			name: "inline arrow call",
			src: `f = () (r ?i64) {
    r = ok(1)
}
g = (c bool) (r ?i64) {
    c -> ?= f()
    r = ok(2)
}
`,
		},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			p := New(lexer.New(tc.src))
			p.ParseProgram()
			errs := p.Errors()
			if len(errs) == 0 {
				t.Fatal("expected barcal01 error for bare ?= with a call expression")
			}
			if !strings.Contains(errs[0], "cannot take a call expression") {
				t.Errorf("unexpected error: %q", errs[0])
			}
		})
	}

	allowed := []struct {
		name string
		src  string
	}{
		{
			name: "index expression",
			src: `f = (a []i64, i i64) (r ?i64) {
    ?= a[i]
    r = ok(1)
}
`,
		},
		{
			name: "arithmetic expression",
			src: `f = (x i64) (r ?i64) {
    ?= x + 1
    r = ok(1)
}
`,
		},
		{
			name: "named target call",
			src: `f = () (r ?i64) {
    r = ok(1)
}
g = () (r ?i64) {
    x ?= f()
    r = ok(x)
}
`,
		},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			p := New(lexer.New(tc.src))
			p.ParseProgram()
			if errs := p.Errors(); len(errs) > 0 {
				t.Fatalf("unexpected parse errors: %v", errs)
			}
		})
	}
}
