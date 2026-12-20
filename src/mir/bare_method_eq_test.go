package mir

import (
	"strings"
	"testing"
)

// TestBareMethodNameIsNotACallTarget pins that a bare call `eq(s, 0)` must not
// be rewritten to a same-suffix METHOD definition (`txt.eq`).
//
// Before the fix, resolveCallee's suffix scan picked the unique qualified
// `txt.eq` method for the bare name `eq` and lowered the call as
// `call void @txt_eq(%txt* %str-slot, %txt* %i64-slot, …)` — %str-long and i64
// stack slots passed where %txt* is expected. The IR verified as garbage and
// crashed at runtime with `signal: trace/BPT trap` (repro 03b/03c/03d).
// A method is reachable only through its dot form, so the bare name must stay
// unresolved and codegen must reject it.
func TestBareMethodNameIsNotACallTarget(t *testing.T) {
	src := `txt.eq = (b txt) (eq bool) {
    eq = true
}
s = ''
print(eq(s, 0))
0
`
	mod, diags := lowerSrcWithDiags(t, src)
	if len(diags) != 0 {
		t.Fatalf("unexpected lowering diagnostics: %v", diags)
	}
	for i := range mod.Insts {
		if mod.Insts[i].Op == OpCall && strings.HasSuffix(mod.Insts[i].Sym, ".eq") {
			t.Fatalf("bare call `eq(...)` resolved to method %q; want unresolved", mod.Insts[i].Sym)
		}
	}
	if _, err := mod.EmitLLVM(); err == nil {
		t.Fatal("EmitLLVM succeeded for a bare call to a method name; want unknown-callee error")
	} else if !strings.Contains(err.Error(), "unknown callee eq") {
		t.Fatalf("unexpected EmitLLVM error: %v", err)
	}
}

// TestEqRawGuardsNullData pins the NULL-data guard in emitBuiltinEqRaw: an
// empty str literal is the zero value (len=0, data=NULL), so memcmp(NULL, …,
// n) with n > 0 crashed with trace/BPT trap. Zero length is equal; a NULL
// pointer with n > 0 is unequal; only non-NULL pointers with n > 0 reach
// memcmp.
func TestEqRawGuardsNullData(t *testing.T) {
	src := `e = ''
a = e.eq('de', 0)
b = e.eq('de', 1)
`
	mod, diags := lowerSrcWithDiags(t, src)
	if len(diags) != 0 {
		t.Fatalf("unexpected lowering diagnostics: %v", diags)
	}
	ll, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	body := extractDefineBlock(t, ll, "@_nolang_main")
	if body == "" {
		t.Fatal("@_nolang_main not found")
	}
	for _, want := range []string{"icmp eq i8*", "or i1", "phi i1", "@memcmp"} {
		if !strings.Contains(body, want) {
			t.Errorf("eq-raw lowering missing %q (NULL/n==0 guard not emitted)", want)
		}
	}
}
