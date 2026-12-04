package mir

import (
	"strings"
	"testing"
)

// A named result parameter re-declared in the body with an explicit payload
// annotation is the idiomatic "construct the result in place" form:
//
//	gen = (n i64) (v ?[]i64) {
//	    v []i64 = with-cap(n)
//	    v.push(x)
//	}
//
// Before the fix, the annotated KLet was treated as a re-assignment into the
// option-typed out-param slot: with-cap built the option (str-long) layout and
// each `v.push` peeled+CLONED the payload into a temporary, discarding the
// mutation — the returned vector stayed empty (len 0). The declaration must
// instead get its own mutable %vec slot (so push mutates it in place), and the
// final value must be written back to the out-param at function exit.
func TestNamedResultInPlaceConstruction(t *testing.T) {
	src := `gen = (n i64) (v ?[]i64) {
    v []i64 = with-cap(n)
    i <- [0..n): {
        v.push(i)
    }
}

_ = gen(3)
`
	mod, _, diags := LowerHIR(parseHIR(t, src), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.String())
	}
	body := definedBody(t, ir, "gen")
	// with-cap must build a %vec, not the option/str-long layout.
	if !strings.Contains(body, "insertvalue %vec") {
		t.Fatalf("with-cap did not build a %%vec payload (option layout leak):\n%s", body)
	}
	// The result must be written back: an ok-tagged option stored into the
	// out-param slot before return.
	if !strings.Contains(body, "store %option__x25vec { i8 0") {
		t.Fatalf("no ok-tagged write-back to the named result slot:\n%s", body)
	}
}

// The unannotated spelling is the same construct: `v = with-cap(n)` is a
// direct assignment to the named result, not a rebind into the `?[]i64`
// out-param slot. It must get the same independent %vec slot and writeback as
// `v []i64 = with-cap(n)`, otherwise the vector is built with the option
// layout and every `v.push` mutates a clone that is never returned.
//
// The loop variable is `_` on purpose: a counting loop with an unused index
// must parse (discard form) and still lower to a normal range loop.
func TestNamedResultInPlaceConstructionWithoutAnnotation(t *testing.T) {
	src := `gen = (n i64) (v ?[]i64) {
    v = with-cap(n)
    _ <- [0..n): {
        v.push(7)
    }
}

_ = gen(3)
`
	mod, _, diags := LowerHIR(parseHIR(t, src), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.String())
	}
	body := definedBody(t, ir, "gen")
	if !strings.Contains(body, "insertvalue %vec") {
		t.Fatalf("with-cap did not build a %%vec payload (option layout leak):\n%s", body)
	}
	if !strings.Contains(body, "store %option__x25vec { i8 0") {
		t.Fatalf("no ok-tagged write-back to the named result slot:\n%s", body)
	}
}
