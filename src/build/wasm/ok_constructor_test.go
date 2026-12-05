//go:build !wasm

package wasm

import (
	"bytes"
	"testing"

	"github.com/lizongying/nolang/parser"
)

// The Direct-WASM backend has no option representation: it models only the
// success path (`x == ok` folds to true, `x == nil` / `x == err` to false — see
// optionTagLiteral). The parser's `?=` lowering writes the ok arm of a result
// parameter explicitly as `r = ok(it)`, so `ok(...)` reaches this backend as a
// plain call. Before this regression guard, `ok` fell through to the
// "unknown callee" branch and became OpUnreachable — every function using
// `r ?= …` trapped at runtime in the browser playground ("Unreachable code
// should not be executed", demos `functions` and `fib`).
func TestOkConstructorIsIdentity(t *testing.T) {
	ce := &parser.CallExpression{
		Function:  &parser.Identifier{Value: "ok"},
		Arguments: []parser.Expression{&parser.IntegerLiteral{Value: 7}},
	}
	g := &Generator{}
	var sb bytes.Buffer
	vt := g.emitCallExpr(&sb, ce)
	if vt != I64 {
		t.Fatalf("ok(7) emitted type %v, want I64", vt)
	}
	want := []byte{OpI64Const, 0x07}
	if !bytes.Equal(sb.Bytes(), want) {
		t.Fatalf("ok(7) emitted % x, want % x (identity); a call/OpUnreachable means the constructor is not handled", sb.Bytes(), want)
	}
}

// err(...) is unreachable in this backend's success-only model, but it must not
// degrade into OpUnreachable: the enclosing arm is still emitted and can run
// (e.g. `v = err('x')` inside a branch the playground still walks).
//
// The assertion compares the whole sequence rather than scanning for
// OpUnreachable: that opcode is 0x00, which is also the SLEB immediate of the
// trailing `i64.const 0`, so a byte scan cannot tell them apart.
func TestErrConstructorIsNotUnreachable(t *testing.T) {
	ce := &parser.CallExpression{
		Function:  &parser.Identifier{Value: "err"},
		Arguments: []parser.Expression{&parser.IntegerLiteral{Value: 7}},
	}
	g := &Generator{}
	var sb bytes.Buffer
	vt := g.emitCallExpr(&sb, ce)
	if vt != I64 {
		t.Fatalf("err(7) emitted type %v, want I64", vt)
	}
	want := []byte{OpI64Const, 0x07, OpDrop, OpI64Const, 0x00}
	if !bytes.Equal(sb.Bytes(), want) {
		t.Fatalf("err(7) emitted % x, want % x (evaluate then discard, push 0); a leading OpUnreachable means the arm will trap at runtime", sb.Bytes(), want)
	}
}

// End-to-end oracle for the shape that used to trap: a result parameter written
// through `?=`. wasmtime is optional locally (CI has it), so the assertion is
// skipped when the tool is missing — the structural tests above still run.
func TestResultParamUnwrapRuns(t *testing.T) {
	const src = `add = (a i64, b i64) (r ?i64) {
    r ?= a + b
}
s = add(3, 4)
print('{s}')
`
	out := parseAndGenerate(t, src)
	validateWithWasmTools(t, out)
	if stdout, ok := runWithWasmtime(t, out); ok {
		if !bytes.Contains([]byte(stdout), []byte("7")) {
			t.Fatalf("stdout %q does not contain 7; the ok arm of `r ?=` did not run", stdout)
		}
	}
}
