package build

import (
	"errors"
	"strings"
	"testing"

	"github.com/lizongying/nolang/mir"
)

// TestFirstFatalLowerDiagAcceptsDeprecated pins the backstop gate for removed
// print-family builtins.
//
// printf / eprintf are rejected by the checker (ValidateDeprecatedPrintf) before
// lowering, so the MIR-level guard in lowerNamedFormat is a backstop. A backstop
// that is silently ignored is worse than none: the build would emit a call whose
// target does not exist. `firstFatalLowerDiag` is what turns a lower diagnostic
// into a refused build, so "deprecated" must be one of its fatal kinds.
//
// The same argument covers "map-index" (D9 map subscript lowering): every such
// diagnostic means the get/put was NOT emitted — the read yields nothing and the
// write silently does not happen. A map write that quietly does nothing is a
// wrong-but-exit-0 program, which is worse than a build error.
func TestFirstFatalLowerDiagAcceptsDeprecated(t *testing.T) {
	cases := []struct {
		name string
		kind string
		want bool
	}{
		{"interp (pre-existing fatal kind)", "interp", true},
		{"interp-field (unresolved interpolation field)", "interp-field", true},
		{"deprecated (removed builtin backstop)", "deprecated", true},
		{"map-index (dropped map subscript)", "map-index", true},
		{"outparam (unborrowable out-parameter read)", "outparam", true},
		{"an unrelated non-fatal kind", "for-range", false},
		{"another unrelated non-fatal kind", "unsupported", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diags := []mir.LowerDiag{
				// A non-fatal diag first, so the test also pins that the scan
				// does not simply look at diags[0].
				{Func: "f", Kind: "for-range", Msg: "noise"},
				{Func: "f", Kind: tc.kind, Msg: "payload"},
			}
			got, ok := firstFatalLowerDiag(diags)
			if ok != tc.want {
				t.Fatalf("firstFatalLowerDiag ok=%v, want %v (kind=%q)", ok, tc.want, tc.kind)
			}
			if ok && got.Kind != tc.kind {
				t.Errorf("returned kind %q, want %q", got.Kind, tc.kind)
			}
		})
	}
}

// TestFirstFatalLowerDiagEmpty pins the trivial case: no diagnostics, no verdict.
func TestFirstFatalLowerDiagEmpty(t *testing.T) {
	if d, ok := firstFatalLowerDiag(nil); ok {
		t.Fatalf("firstFatalLowerDiag(nil) = (%+v, true), want (zero, false)", d)
	}
}

// TestLowerDiagToInterpLint pins the dedicated interpolation diagnostics:
// source-located, no MIR-backend/internal wording, distinct trace IDs, and
// concrete correct forms for expressions/calls.
func TestLowerDiagToInterpLint(t *testing.T) {
	cases := []struct {
		name     string
		diag     mir.LowerDiag
		wantID   string
		wantText []string
		noText   []string
	}{
		{
			name:   "expression",
			diag:   mir.LowerDiag{Kind: "interp-field", ID: "intpexpr", Msg: "a + 1", File: "x.no", Line: 2, Col: 11},
			wantID: "intpexpr",
			wantText: []string{
				"only accepts simple variables",
				"a + 1",
				"v = a + 1",
				"{v}",
				"concatenate",
			},
			noText: []string{"MIR backend", "unresolved format field"},
		},
		{
			name:   "undefined variable",
			diag:   mir.LowerDiag{Kind: "interp-field", ID: "intpvar1", Msg: "missing"},
			wantID: "intpvar1",
			wantText: []string{
				"only accepts simple variables or paths in scope",
				"missing",
			},
			noText: []string{"MIR backend", "unresolved format field"},
		},
		{
			name:     "other interpolation gap",
			diag:     mir.LowerDiag{Kind: "interp", Msg: "empty format field"},
			wantID:   "intpfail",
			wantText: []string{"format interpolation could not be compiled", "empty format field"},
			noText:   []string{"MIR backend", "s8gh6opt"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := lowerDiagToInterpLint(tc.diag)
			if got.TraceID != tc.wantID {
				t.Errorf("TraceID = %q, want %q", got.TraceID, tc.wantID)
			}
			if got.File != tc.diag.File || got.Line != int(tc.diag.Line) || got.Column != int(tc.diag.Col) {
				t.Errorf("source span = (%q, %d, %d), want (%q, %d, %d)",
					got.File, got.Line, got.Column, tc.diag.File, tc.diag.Line, tc.diag.Col)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(got.Message, want) {
					t.Errorf("Message %q missing %q", got.Message, want)
				}
			}
			for _, bad := range tc.noText {
				if strings.Contains(got.Message, bad) {
					t.Errorf("Message %q must not contain %q", got.Message, bad)
				}
			}
		})
	}
}

// TestCompileInterpExprDiagnostic pins the end-to-end diagnostic for the user's
// repro: `{a + 1}` must report a source-located [intpexpr] with both correct
// forms instead of the generic "unsupported construct in MIR backend" [s8gh6opt].
func TestCompileInterpExprDiagnostic(t *testing.T) {
	src := "a = 1\nprint('{a + 1}')\n"
	tr := NewTranspiler(nil)
	tr.sourcePath = "main.no"
	_, err := tr.Compile(src)
	if err == nil {
		t.Fatal("expected interpolation error, got nil")
	}
	var de *DiagnosticError
	if !errors.As(err, &de) || len(de.Lints) != 1 {
		t.Fatalf("expected *DiagnosticError with 1 lint, got %T: %v", err, err)
	}
	lint := de.Lints[0]
	if lint.TraceID != "intpexpr" {
		t.Errorf("TraceID = %q, want intpexpr", lint.TraceID)
	}
	if lint.Line != 2 || lint.Column != 6 {
		t.Errorf("source span = (%d, %d), want (2, 6)", lint.Line, lint.Column)
	}
	for _, want := range []string{"a + 1", "v = a + 1", "{v}", "concatenate"} {
		if !strings.Contains(lint.Message, want) {
			t.Errorf("Message %q missing %q", lint.Message, want)
		}
	}
	for _, bad := range []string{"MIR backend", "unresolved format field", "s8gh6opt"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("rendered error %q must not contain %q", err.Error(), bad)
		}
	}
}
