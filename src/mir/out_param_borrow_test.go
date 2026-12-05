package mir

import (
	"strings"
	"testing"
)

// A named output parameter is a writable borrow of the caller's storage. When
// the call is bound by assignment to an existing variable (`z = f()`), the
// callee must receive z's slot itself: it reads z's current value and writes
// z directly. Before the fix the call used a fresh %cres temporary and the
// callee saw nil/zero, so `bump` failed instead of reading z=5.
func TestOutParamAssignmentBorrowsCallerSlot(t *testing.T) {
	src := `bump = () (v ?i64) {
    x ?= v
    #{overflow=wrap}
    y ?= x + 1
    v = y
}

z ?i64 = 5
z = bump()
`
	mod, _, diags := LowerHIR(parseHIR(t, src), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.String())
	}
	// The caller passes its own slot, not a %cres temporary.
	if !strings.Contains(ir, "call void @bump(%option_i64* @z)") {
		t.Fatalf("bump call did not borrow caller slot @z:\n%s", ir)
	}
	// The callee seeds its result-param local from that pointer, so `x ?= v`
	// observes the caller's current option value.
	body := definedBody(t, ir, "bump")
	if !strings.Contains(body, "load %option_i64, %option_i64* %p0") {
		t.Fatalf("bump did not read the borrowed out-param pointer:\n%s", body)
	}
}

// A callee returning a bare payload must NOT be handed an option aggregate as
// its out-param, even though `o = f()` for `o ?T` is a legal assignment. The
// payload is constructed in a shadow slot and wrapped into the option; lending
// the `{tag, payload}` slot would make the callee write T-layout bytes into it.
func TestOutParamBorrowRequiresMatchingType(t *testing.T) {
	// Seed is a module-level variable so the callee cannot be constant-folded
	// away; a folded call would leave no call instruction to inspect.
	src := `Seed i64 = 7
big = () (v i64) {
    v = Seed
}

o ?i64 = nil
o = big()
`
	mod, _, diags := LowerHIR(parseHIR(t, src), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.String())
	}
	if strings.Contains(ir, "@big(i64* @o)") {
		t.Fatalf("payload call borrowed the option aggregate slot @o:\n%s", ir)
	}
	if !strings.Contains(ir, "@big(i64* %cres") {
		t.Fatalf("payload call did not use a typed temporary:\n%s", ir)
	}
}

// `v = f(v)` must not lend v while f still reads it: f may overwrite the slot
// mid-call, and the read argument would then observe the new value. The call
// falls back to the zeroed-temp + copy-back path.
func TestOutParamBorrowRejectsReadArgAlias(t *testing.T) {
	src := `f = (src i64) (v i64) {
    v = src
}

z i64 = 5
z = f(z)
`
	mod, _, diags := LowerHIR(parseHIR(t, src), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.String())
	}
	if strings.Contains(ir, "@f(i64* @z)") {
		t.Fatalf("aliased call still borrowed @z:\n%s", ir)
	}
	if !strings.Contains(ir, "%cres") {
		t.Fatalf("aliased call did not fall back to a temporary:\n%s", ir)
	}
}
