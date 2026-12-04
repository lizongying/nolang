package build

import (
	"testing"

	"github.com/lizongying/nolang/parser"
)

// TestRenameBareFnRefsInUnwrapAssign pins the missing AST case that made a
// module-local `x ?= fn(...)` call keep its bare name while the colliding
// definition was renamed to `module.fn`. The mismatch only surfaced at MIR as
// "unknown callee fn in func ..." — vet was green.
func TestRenameBareFnRefsInUnwrapAssign(t *testing.T) {
	rename := map[string]string{"get": "sorting.get"}

	newCall := func() *parser.CallExpression {
		return &parser.CallExpression{Function: &parser.Identifier{Value: "get"}}
	}

	nameCall := newCall()
	nameStmt := &parser.UnwrapAssignStatement{
		Name:  &parser.Identifier{Value: "x"},
		Value: nameCall,
	}

	// `a[get(0)] ?= get(1)` — both the index target and the RHS carry calls.
	targetCall := newCall()
	valueCall := newCall()
	targetStmt := &parser.UnwrapAssignStatement{
		Target: &parser.IndexExpression{
			Left:  &parser.Identifier{Value: "a"},
			Index: targetCall,
		},
		Value: valueCall,
	}

	for _, stmt := range []parser.Statement{nameStmt, targetStmt} {
		renameBareFnRefsInStmt(stmt, rename)
	}

	for name, call := range map[string]*parser.CallExpression{
		"Name/Value":   nameCall,
		"Target/Index": targetCall,
		"Target/Value": valueCall,
	} {
		ident, ok := call.Function.(*parser.Identifier)
		if !ok {
			t.Fatalf("%s: function is %T, want *parser.Identifier", name, call.Function)
		}
		if ident.Value != "sorting.get" {
			t.Errorf("%s: callee = %q, want %q", name, ident.Value, "sorting.get")
		}
	}

	if got := nameStmt.Name.Value; got != "x" {
		t.Errorf("assignment target renamed to %q, want %q", got, "x")
	}
}
