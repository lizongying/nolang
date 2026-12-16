package checker

import (
	"strings"
	"testing"
)

// alloc-size-non-negative: negative literal cap/len passed to with-cap /
// with-len / with-len-cap (bare or method form) is a compile error with trace
// negcap01. This is the compile-time companion to the codegen runtime guard.

func TestAllocSizeNonNegativeReported(t *testing.T) {
	cases := map[string]string{
		"with-len-cap len arg":  "v []i64 = with-len-cap(-1, 8)",
		"with-len-cap cap arg":  "v []i64 = with-len-cap(4, -2)",
		"with-cap":              "v []i64 = with-cap(-3)",
		"with-len":              "s str = with-len(-4)",
		"method with-len-cap":   "s str = ''.with-len-cap(-5, 8)",
		"method with-cap":       "s str = ''.with-cap(-6)",
		"method with-len":       "s str = ''.with-len(-7)",
		"grouped negative":      "v []i64 = with-cap((-8))",
		"negative in fn body":   "f = () () {\n    v []i64 = with-len-cap(3, -9)\n}",
	}
	for name, src := range cases {
		prog := parseProg(t, src)
		res := ValidateAllocSizeNonNegative(prog)
		if len(res) != 1 {
			t.Fatalf("%s: expected exactly 1 report, got %d: %+v", name, len(res), res)
		}
		if res[0].TraceID != negAllocTraceID {
			t.Errorf("%s: TraceID = %q, want %q", name, res[0].TraceID, negAllocTraceID)
		}
		if !strings.Contains(res[0].Message, "negative literal") {
			t.Errorf("%s: message should name the negative literal, got:\n%s", name, res[0].Message)
		}
	}
}

func TestAllocSizeNonNegativeNotReported(t *testing.T) {
	cases := map[string]string{
		"positive":            "v []i64 = with-len-cap(3, 8)",
		"zero":                "v []i64 = with-len-cap(0, 8)",
		"with-cap positive":   "v []i64 = with-cap(8)",
		"with-len zero":       "s str = with-len(0)",
		"method positive":     "s str = ''.with-len-cap(3, 8)",
		"variable unknown":    "f = (n i64) () {\n    v []i64 = with-len-cap(n, 8)\n}",
		"non-bulk builtin":    "n = some-func(-1)",
	}
	for name, src := range cases {
		prog := parseProg(t, src)
		res := ValidateAllocSizeNonNegative(prog)
		if len(res) != 0 {
			t.Errorf("%s: expected no report, got %d: %+v", name, len(res), res)
		}
	}
}

// The swapped argument order is what distinguishes the new global builtin:
// with-len-cap(len, cap) checks BOTH positions, so a negative in either reports.
func TestAllocSizeNonNegativeBothArgs(t *testing.T) {
	prog := parseProg(t, "v []i64 = with-len-cap(-1, -2)")
	res := ValidateAllocSizeNonNegative(prog)
	if len(res) != 2 {
		t.Fatalf("expected 2 reports (len and cap), got %d: %+v", len(res), res)
	}
}
