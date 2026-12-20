package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// A standalone arrow guard may carry a discard assignment as its body:
//
//	cond -> _ = fn()
//
// `_` lexes as UNDERSCORE, not IDENT. parseStandaloneBody only routed IDENT
// followed by `=`/`,`/`?=` through parseStatement, so UNDERSCORE fell into
// parseExpression, which has no UNDERSCORE case and silently skipped it. The
// guard became an empty if-then and the RHS leaked out as an unconditional
// statement — `false -> _ = inc()` still called inc(). The block spelling
// `false -> { _ = inc() }` worked.
//
// These tests pin the surface AST shape: the inline body must hold the
// assignment statement, and the function body must not gain stray statements.

func TestStandaloneDiscardAssignInlineBody(t *testing.T) {
	src := `inc = () (out ?i64) {
  out = 1
}
f = (cond bool) {
  cond -> _ = inc()
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v\n--- src ---\n%s", errs, src)
	}
	fd := topFunc(t, prog, "f")
	if fd.Body == nil || len(fd.Body.Statements) != 1 {
		t.Fatalf("f body has %d statements, want 1", len(fd.Body.Statements))
	}
	ie, ok := exprStmt(t, fd.Body.Statements[0], "f body[0]").(*IfExpression)
	if !ok {
		t.Fatalf("f body[0] is not a standalone if-then: %T", fd.Body.Statements[0])
	}
	if bl, ok := ie.Condition.(*BooleanLiteral); ok && bl.Value {
		t.Fatal("if-then condition was replaced by a wildcard marker")
	}
	if ie.Consequence == nil || len(ie.Consequence.Statements) != 1 {
		t.Fatalf("consequence has %d statements, want 1", len(ie.Consequence.Statements))
	}
	if _, ok := ie.Consequence.Statements[0].(*LetStatement); !ok {
		t.Fatalf("consequence[0] is %T, want *LetStatement", ie.Consequence.Statements[0])
	}
}

func TestStandaloneDiscardAssignLiteralFalse(t *testing.T) {
	src := `inc = () (out ?i64) {
  out = 1
}
f = () {
  false -> _ = inc()
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v\n--- src ---\n%s", errs, src)
	}
	fd := topFunc(t, prog, "f")
	if fd.Body == nil || len(fd.Body.Statements) != 1 {
		t.Fatalf("f body has %d statements, want 1 — the RHS leaked out of the guard", len(fd.Body.Statements))
	}
	ie, ok := exprStmt(t, fd.Body.Statements[0], "f body[0]").(*IfExpression)
	if !ok {
		t.Fatalf("f body[0] is not a standalone if-then: %T", fd.Body.Statements[0])
	}
	if bl, ok := ie.Condition.(*BooleanLiteral); !ok || bl.Value {
		t.Fatalf("condition = %#v, want BooleanLiteral false", ie.Condition)
	}
	if ie.Consequence == nil || len(ie.Consequence.Statements) != 1 {
		t.Fatalf("consequence has %d statements, want 1", len(ie.Consequence.Statements))
	}
}
