package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// REGRESSION GUARD (2026-12-17, defect "f64 ?= bit-reinterpretation"):
// `r ?= a * b` with float operands must synthesise `__unwrap_N` as `?f64`,
// NOT `?i64`. The hardcoded-i64 lowering used to fptosi the f64 operands,
// run smul.with.overflow, and store the integer product into the option's
// i64 payload — propagating to a ?f64 result reinterpreted that integer as
// a double bit pattern (3.0*4.0 → 12 → 0xC → 6e-323, instead of 12).
//
// The typed path `q ?f64 = a * b` was already correct (fmul + NaN check);
// ?= must use the same float element type inference (infixOptionElemType).
func TestUnwrapAssignFloatInfixPayloadIsFloat(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string // inner payload type of the synthesised __unwrap_N
	}{
		{
			name: "f64 mul",
			src: `f-mul = (a f64, b f64) (r ?f64) {
    r ?= a * b
}`,
			want: "f64",
		},
		{
			name: "f64 add",
			src: `f-add = (a f64, b f64) (r ?f64) {
    r ?= a + b
}`,
			want: "f64",
		},
		{
			name: "f64 mixed int literal",
			src: `f-mix = (a f64) (r ?f64) {
    r ?= a * 2
}`,
			want: "f64",
		},
		{
			name: "integer stays i64",
			src: `i-mul = (a i64, b i64) (r ?i64) {
    r ?= a * b
}`,
			want: "i64",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lets, errs := lowerUnwrapAssignForTest(t, tc.src)
			if len(errs) > 0 {
				t.Fatalf("?= rejected: %v", errs)
			}
			unwrapLet := findUnwrapLet(lets)
			if unwrapLet == nil {
				t.Fatalf("no __unwrap_* binding emitted — `?=` did not desugar")
			}
			nt, ok := unwrapLet.Type.(*NullableType)
			if !ok {
				t.Fatalf("__unwrap_* type is %T, want *NullableType (payload must be option, not plain)", unwrapLet.Type)
			}
			if got := typeString(nt.Type); got != tc.want {
				t.Fatalf("__unwrap_* inner type is %q, want %q — wrong payload makes f64 arithmetic a bit-reinterpreted integer", got, tc.want)
			}
		})
	}
}

// REGRESSION GUARD (2026-12-17, cross-module same-name pollution):
// math.pow=(x f64,y f64)(res f64) and number.pow=(base i64,n i64)(res i64)
// both name their result `res`. Once the f64 monomorph of math.pow is
// registered, FuncVarType("number.pow","res") used to strip the `number.`
// prefix and borrow `FuncVarTypes["pow"]["res"]=f64`. floatOperandType then
// reported f64 for number.pow's i64 `res`, so `res ?= res * b` was lowered to
// a float checked-op (fmul + NaN check + %option_double) and number.pow
// returned garbage after any math.max/min call (4922438790762463232 instead
// of 1024). The fix: when the current function HAS its own FuncVarTypes table
// but lacks the name, do not borrow via prefix-stripping.
func TestFloatOperandTypeIgnoresStrippedCrossModuleResult(t *testing.T) {
	s := NewSemanticContext()
	// Simulate the f64 monomorph of the other module's `pow`.
	s.SetFuncVarType("pow", "res", "f64")
	// number.pow has its own local table (rn/b/...), but no `res` entry
	// (result params are not registered as function locals).
	s.SetFuncVarType("number.pow", "b", "i64")
	s.SetFuncVarType("number.pow", "rn", "i64")

	l := &lowerer{p: &Parser{sem: s}, curFuncName: "number.pow"}
	id := &Identifier{Token: lexer.Token{}, Value: "res"}
	if got, ok := l.floatOperandType(id); ok {
		t.Fatalf("floatOperandType(res) in number.pow = (%q, true), want (_, false) — borrowed f64 from another module's pow.res", got)
	}
	// A name genuinely present via prefix-stripping (blob-replay doubled
	// prefix) must still resolve — the guard only applies when the current
	// function already has its own table.
	l2 := &lowerer{p: &Parser{sem: s}, curFuncName: "uuid.pow"}
	idB := &Identifier{Token: lexer.Token{}, Value: "res"}
	if got, ok := l2.floatOperandType(idB); !ok || got != "f64" {
		t.Fatalf("floatOperandType(res) with no local table = (%q, %v), want (f64, true) — prefix fallback must survive for blob replay", got, ok)
	}
}
