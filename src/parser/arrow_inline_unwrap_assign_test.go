package parser

import (
	"strconv"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// A standalone arrow guard may carry a single `?=` assignment as its body:
//
//	cond -> x ?= rhs
//
// Before the fix, parseStandaloneBody only routed IDENT followed by `=` or `,`
// through parseStatement. An IDENT followed by `?=` fell into parseExpression,
// which does not handle `?=` on a bare identifier. The tokens then split into
// three statements (`x`, `nil`, `rhs`): no diagnostic, and the assignment
// silently never happened. The block spelling `cond -> { x ?= rhs }` worked.
//
// These tests pin the surface AST shape: the inline body must contain a real
// *UnwrapAssignStatement, exactly like the block form, and the function body
// must not gain stray statements from the split.

func parseArrowUnwrapSrc(t *testing.T, src string) *Program {
	t.Helper()
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v\n--- src ---\n%s", errs, src)
	}
	return prog
}

func arrowUnwrapGuard(t *testing.T, prog *Program, fn string, bodyIdx int) (*IfExpression, *FunctionDefinition) {
	t.Helper()
	fd := topFunc(t, prog, fn)
	if fd.Body == nil || bodyIdx >= len(fd.Body.Statements) {
		t.Fatalf("%s body has %d statements, need index %d", fn, len(fd.Body.Statements), bodyIdx)
	}
	ie, ok := exprStmt(t, fd.Body.Statements[bodyIdx], fn+" body["+strconv.Itoa(bodyIdx)+"]").(*IfExpression)
	if !ok {
		t.Fatalf("%s body[%d] is not a standalone if-then: %T", fn, bodyIdx, fd.Body.Statements[bodyIdx])
	}
	return ie, fd
}

func assertArrowUnwrapBody(t *testing.T, ie *IfExpression, wantTarget string) {
	t.Helper()
	if ie.Consequence == nil {
		t.Fatal("if-then has no consequence")
	}
	if got := len(ie.Consequence.Statements); got != 1 {
		t.Fatalf("consequence has %d statements, want 1 — the `?=` was split into stray statements", got)
	}
	uas, ok := ie.Consequence.Statements[0].(*UnwrapAssignStatement)
	if !ok {
		t.Fatalf("consequence[0] is %T, want *UnwrapAssignStatement", ie.Consequence.Statements[0])
	}
	if got := uas.TargetName(); got != wantTarget {
		t.Errorf("unwrap target = %q, want %q", got, wantTarget)
	}
	if _, ok := uas.Value.(*CallExpression); !ok {
		t.Errorf("unwrap RHS is %T, want *CallExpression", uas.Value)
	}
}

func TestArrowGuardInlineUnwrapAssignIsStatement(t *testing.T) {
	src := `maybe = () (result ?i64) {
  result = 7
}
get = (cond bool) (result ?i64) {
  x i64 = 0
  cond -> x ?= maybe()
  result = x
}
`
	prog := parseArrowUnwrapSrc(t, src)
	ie, fd := arrowUnwrapGuard(t, prog, "get", 1)
	assertArrowUnwrapBody(t, ie, "x")

	// The split bug used to leave two extra statements in the function body.
	if got := len(fd.Body.Statements); got != 3 {
		t.Fatalf("get body has %d statements, want 3 (let x, guard, let result)", got)
	}
}

func TestArrowGuardInlineUnwrapAssignNonFirstInBlock(t *testing.T) {
	src := `maybe = () (result ?i64) {
  result = 7
}
get = (cond bool) (result ?i64) {
  x i64 = 0
  y = 1
  cond -> x ?= maybe()
  result = x - y
}
`
	prog := parseArrowUnwrapSrc(t, src)
	ie, fd := arrowUnwrapGuard(t, prog, "get", 2)
	assertArrowUnwrapBody(t, ie, "x")
	if got := len(fd.Body.Statements); got != 4 {
		t.Fatalf("get body has %d statements, want 4", got)
	}
}

func TestArrowGuardBlockUnwrapAssignControl(t *testing.T) {
	src := `maybe = () (result ?i64) {
  result = 7
}
get = (cond bool) (result ?i64) {
  x i64 = 0
  cond -> {
    x ?= maybe()
  }
  result = x
}
`
	prog := parseArrowUnwrapSrc(t, src)
	ie, fd := arrowUnwrapGuard(t, prog, "get", 1)
	if ie.Consequence == nil || len(ie.Consequence.Statements) != 1 {
		t.Fatalf("block consequence should hold exactly one statement")
	}
	if _, ok := ie.Consequence.Statements[0].(*UnwrapAssignStatement); !ok {
		t.Fatalf("block consequence[0] is %T, want *UnwrapAssignStatement", ie.Consequence.Statements[0])
	}
	if got := len(fd.Body.Statements); got != 3 {
		t.Fatalf("get body has %d statements, want 3", got)
	}
}

func TestQuestionAssignIsStatementBoundary(t *testing.T) {
	if !isStatementBoundary(lexer.QUESTION_ASSIGN) {
		// Not strictly required for the arrow body itself (the body starts with
		// IDENT, which is already a boundary), but a `?=` statement must survive
		// skipToStatementEnd when it appears as a non-first statement.
		t.Errorf("isStatementBoundary(QUESTION_ASSIGN) = false; `?=` cannot be resumed as a statement start")
	}
}
