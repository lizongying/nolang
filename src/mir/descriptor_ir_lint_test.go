package mir

import (
	"strings"
	"testing"
)

// TestValidateDescriptorIRCatchesRawI64Access is the positive half: both a
// load and a store of i64 through a GEP to %vec field 0 / %str-long field 1
// must be reported. LLVM's verifier accepts these under opaque pointers, so
// this lint is the only thing standing between a typo and silent corruption
// of the len/cap header pair (R6).
func TestValidateDescriptorIRCatchesRawI64Access(t *testing.T) {
	ir := `define void @bad() {
entry:
  %v = load %vec, %vec* %slot
  %vp = extractvalue %vec %v, 2
  %ptr = inttoptr i64 %vp to i8*
  %f0 = getelementptr inbounds %vec, %vec* %slot, i32 0, i32 0
  %bad = load i64, i64* %f0
  store i64 %bad, i64* %f0
  %s = load %str-long, %str-long* %sslot
  %sf1 = getelementptr inbounds %str-long, %str-long* %sslot, i32 0, i32 1
  store i64 7, i64* %sf1
  ret void
}`
	errs := ValidateDescriptorIR(ir)
	if len(errs) != 3 {
		t.Fatalf("want 3 descriptor violations, got %d: %v", len(errs), errs)
	}
}

// TestValidateDescriptorIRAllowsWidenedAccess is the non-vacuity control:
// the canonical helper form (i32 load + zext, trunc + i32 store) is correct
// and must NOT be flagged, nor may an i64 access to field 2 (the data word).
func TestValidateDescriptorIRAllowsWidenedAccess(t *testing.T) {
	ir := `define void @good() {
entry:
  %f0 = getelementptr inbounds %vec, %vec* %slot, i32 0, i32 0
  %raw = load i32, i32* %f0
  %len = zext i32 %raw to i64
  %n = trunc i64 %len to i32
  store i32 %n, i32* %f0
  %f2 = getelementptr inbounds %vec, %vec* %slot, i32 0, i32 2
  %data = load i64, i64* %f2
  ret void
}`
	if errs := ValidateDescriptorIR(ir); len(errs) != 0 {
		t.Fatalf("canonical header access was flagged: %v", errs)
	}
}

// TestEmittedIRHasNoRawDescriptorAccess runs the lint over real emitted IR.
// A hit here means a codegen path regressed to a raw i64 header access.
func TestEmittedIRHasNoRawDescriptorAccess(t *testing.T) {
	for _, src := range []string{
		vecDeepFreeSrc,
		chanDeepFreeStrSrc,
		`main = () {
    s = 'hello'
    v []str
    v.push(s)
    print(v.len())
    print(s.len-bytes())
}
`,
	} {
		ir := mustEmit(t, src)
		if errs := ValidateDescriptorIR(ir); len(errs) != 0 {
			t.Errorf("emitted IR has raw descriptor access: %v", errs)
		}
	}
}

// TestValidateDescriptorIRIsNotVacuousOnRealIR is the non-vacuity guard for the
// R6 hard gate: take a REAL emitted header GEP (not a hand-written fixture),
// append the poisoned `store i64 ... i64* %gep` using that exact name, and
// require the lint to catch it. Without this, a regex drift could make the
// gate silently pass everything while the corpus still reports 0 findings —
// exactly the "lint is blind" failure mode.
func TestValidateDescriptorIRIsNotVacuousOnRealIR(t *testing.T) {
	ir := mustEmit(t, `main = () {
    v []str
    v.push('x')
    print(v.len())
}
`)
	lines := strings.Split(ir, "\n")
	injected := false
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "%") &&
			strings.Contains(ln, "getelementptr inbounds %vec, %vec*") &&
			strings.Contains(ln, "i32 0, i32 0") {
			gep := strings.SplitN(ln, " ", 2)[0]
			// Insert INSIDE the same define, right after the GEP: SSA names are
			// scoped per define and the lint resets its GEP map at each one.
			rest := append([]string{}, lines[i+1:]...)
			lines = append(lines[:i+1], "  store i64 7, i64* "+gep)
			lines = append(lines, rest...)
			injected = true
			break
		}
	}
	if !injected {
		t.Fatal("no real descriptor header GEP found in emitted IR (regex drift?)")
	}
	if errs := ValidateDescriptorIR(strings.Join(lines, "\n")); len(errs) == 0 {
		t.Fatal("raw i64 store through a REAL emitted header GEP was NOT caught — descriptor lint is blind")
	}
}

// TestIRHardGateDiagnostics pins the wiring contract of BOTH IR-level hard
// gates at once: a raw i64 descriptor store must surface as an r6 diagnostic
// and a double free as r1; each escape hatch suppresses only its own gate.
// This is the pure-function core that emitLLVM calls, so it tests the real
// production decision rather than re-deriving it in the test.
func TestIRHardGateDiagnostics(t *testing.T) {
	dfIR := `define void @twice() {
entry:
  %s = bitcast i8* @p to %str-long
  call void @str_free(%str-long %s)
  call void @str_free(%str-long %s)
  ret void
}`
	descIR := `define void @bad() {
entry:
  %f0 = getelementptr inbounds %vec, %vec* %slot, i32 0, i32 0
  store i64 7, i64* %f0
  ret void
}`
	cases := []struct {
		name         string
		ir           string
		noDF, noDesc bool
		wantIDs      []string
	}{
		{"both-on/descendant", descIR, false, false, []string{"r6-descriptor-header"}},
		{"both-on/double-free", dfIR, false, false, []string{"r1-double-free"}},
		{"escape-desc", descIR, false, true, nil},
		{"escape-df", dfIR, true, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := irHardGateDiagnostics(tc.ir, tc.noDF, tc.noDesc)
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("want %d diagnostics, got %d: %v", len(tc.wantIDs), len(got), got)
			}
			for i, id := range tc.wantIDs {
				if got[i].ID != id {
					t.Errorf("diag %d: want ID %q, got %q", i, id, got[i].ID)
				}
			}
		})
	}
}
