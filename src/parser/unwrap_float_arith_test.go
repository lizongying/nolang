package parser

import (
	"testing"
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
