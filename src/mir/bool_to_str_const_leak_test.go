package mir

import (
	"strings"
	"testing"
)

// boolRenderSrc is the minimal non-literal bool render. `ok.to-str()` dispatches
// to emitBuiltinBoolToStr (the "bool-to-str" ForwardFunc is rewritten back to
// the MethodName so lookupBuiltin finds it — see codegen.go's rewrite comment);
// this is also the exact path std bool.pretty takes for print(ok). The old
// emission selected between TWO @str_from_const materializations, and
// @str_from_const heap-allocates every call — so the unselected operand's copy
// became unreachable the moment the select executed and nothing could free it
// (freeing the loser needs a branch, which defeats the branchless select).
// Measured with the ASan/LSan pipeline: 20 bytes leaked per render when the
// receiver is false (the discarded "true", 16B header + 4B), 21 when true (the
// discarded "false") — every non-literal bool print in every program leaked one
// allocation.
const boolRenderSrc = `
main = () {
    ok = false
    s = ok.to-str()
    print(s)
}
`

// boolToStrEmission returns the IR of the function that CALLS @str_from_const
// for the bool render (the emission lands in main under the test harness).
func boolToStrEmission(ir string) string {
	for _, part := range strings.Split(ir, "\ndefine ") {
		if strings.Contains(part, "call %str-long @str_from_const") {
			return part
		}
	}
	return ""
}

// TestBoolToStrDoesNotMaterializeTheUnselectedLiteral pins the leak fix: the
// bool-to-str emission must select the STATIC literal (ptr, len) FIRST and
// materialize exactly one owned copy afterwards — the normal drop path then
// frees that one copy. Exactly one @str_from_const call, and no select over
// %str-long (the old losing-operand shape).
func TestBoolToStrDoesNotMaterializeTheUnselectedLiteral(t *testing.T) {
	ir := mustEmit(t, boolRenderSrc)
	fn := boolToStrEmission(ir)
	if fn == "" {
		t.Fatalf("no @str_from_const call for the bool render:\n%s", ir)
	}
	if got := strings.Count(fn, "@str_from_const"); got != 1 {
		t.Fatalf("bool.to-str materialized %d literal copies; exactly one (the selected literal) "+
			"must be allocated — the old two-materialize-select shape leaks the loser:\n%s", got, fn)
	}
	for _, line := range strings.Split(fn, "\n") {
		if strings.Contains(line, "= select") && strings.Contains(line, "%str-long") {
			t.Fatalf("bool.to-str still selects between two materialized %%str-long values "+
				"(the unselected copy leaks):\n%s", line)
		}
	}
	// The new shape selects the static byte address and the length before
	// the single materialization.
	for _, want := range []string{"= select i1", "i8*", "@str_from_const"} {
		if !strings.Contains(fn, want) {
			t.Fatalf("bool.to-str emission is missing %q:\n%s", want, fn)
		}
	}
}

// TestBoolToStrKillSwitchRestoresOldShape proves the two shapes are actually
// different code paths — if the switch only renamed registers, a future edit
// could silently make both halves of this file pass. NOLANG_FIX_STR_CONST_SELECT=0
// restores the leaking two-materialization shape for A/B benchmarking.
func TestBoolToStrKillSwitchRestoresOldShape(t *testing.T) {
	old := strConstLeakFix
	strConstLeakFix = false
	defer func() { strConstLeakFix = old }()
	ir := mustEmit(t, boolRenderSrc)
	fn := boolToStrEmission(ir)
	if fn == "" {
		t.Fatal("no @str_from_const call anywhere under the kill switch")
	}
	if got := strings.Count(fn, "@str_from_const"); got != 2 {
		t.Fatalf("kill switch: expected the old two-materialization shape (2 @str_from_const), got %d:\n%s", got, fn)
	}
	found := false
	for _, line := range strings.Split(fn, "\n") {
		if strings.Contains(line, "= select") && strings.Contains(line, "%str-long") {
			found = true
		}
	}
	if !found {
		t.Fatalf("kill switch: expected a %%str-long select (the leaking shape):\n%s", fn)
	}
}
