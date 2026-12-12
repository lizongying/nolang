package checker

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// validateNoType parses one snippet and runs the `no` placement pass.
func validateNoType(t *testing.T, src string) []ValidateResult {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return ValidateNoType(prog)
}

// countNoTrace counts results carrying one trace ID.
func countNoTrace(results []ValidateResult, traceID string) int {
	n := 0
	for _, r := range results {
		if r.TraceID == traceID {
			n++
		}
	}
	return n
}

// TestNoTypeOptionPayloadIsAccepted is the shape the type exists for: an
// out-parameter whose only value is nil. `?no` must pass the placement pass
// untouched, and assigning nil / err(...) to it must not be reported.
func TestNoTypeOptionPayloadIsAccepted(t *testing.T) {
	src := `f = () (out i64, r ?no) {
    r = nil
    out ?= out + 1
}
o i64
r ?no
o, r = f()
`
	if got := validateNoType(t, src); len(got) != 0 {
		t.Fatalf("?no out-parameter must be accepted, got %v", got)
	}
}

// TestNoTypeErrIsAccepted: `?T` means ok(T) | nil | err, so `?no` accepts the
// err variant — the payload it lacks is the OK one, not the error channel.
func TestNoTypeErrIsAccepted(t *testing.T) {
	src := `f = () (out i64, r ?no) {
    r = err('boom', code.io)
    out ?= out + 1
}
`
	if got := validateNoType(t, src); len(got) != 0 {
		t.Fatalf("err(...) must be assignable to ?no, got %v", got)
	}
}

// TestNoTypeBareNoRejected covers every value position: a bare `no` has no
// values, so nothing could ever initialize it. `?no` is the meaningful
// spelling and the message says so.
func TestNoTypeBareNoRejected(t *testing.T) {
	cases := map[string]string{
		"local":        "x no\nprint('x')\n",
		"parameter":    "f = (x no) () {\n    print('x')\n}\n",
		"result":       "f = () (out no) {\n    out = nil\n}\n",
		"struct field": "s {\n    f no,\n}\nprint('x')\n",
		"slice elem":   "v []no\nprint('x')\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			got := validateNoType(t, src)
			if countNoTrace(got, "n0val001") == 0 {
				t.Fatalf("bare `no` must be rejected, got %v", got)
			}
		})
	}
}

// TestNoTypeOkRejected: `ok(...)` would have to carry a `no` payload. The
// general assignment checker cannot see this — `ok` is a syntax-level
// constructor with no signature-table entry, so its inferred type is "".
func TestNoTypeOkRejected(t *testing.T) {
	src := `f = () (out i64, r ?no) {
    r = ok(false)
    out ?= out + 1
}
`
	got := validateNoType(t, src)
	if countNoTrace(got, "n0val002") != 1 {
		t.Fatalf("ok(...) into ?no must be rejected exactly once, got %v", got)
	}
}

// TestNoTypeOkRejectedForTopLevelGlobal guards the module-level path: the
// declaration and the assignment are two separate top-level statements, so the
// pass has to carry the declared `?no` names across them.
func TestNoTypeOkRejectedForTopLevelGlobal(t *testing.T) {
	src := `r ?no
r = ok(true)
print('x')
`
	got := validateNoType(t, src)
	if countNoTrace(got, "n0val002") != 1 {
		t.Fatalf("ok(...) into a top-level ?no must be rejected, got %v", got)
	}
}

// TestNoTypeNestedOptionIsExempt: only a `no` DIRECTLY under `?` is legal, but
// that must hold at any depth — `[]?no` and `[str]?no` are containers of
// nil-only options, not bare `no` declarations.
func TestNoTypeNestedOptionIsExempt(t *testing.T) {
	src := `a []?no
m [str]?no
print('x')
`
	if got := validateNoType(t, src); countNoTrace(got, "n0val001") != 0 {
		t.Fatalf("?no nested in a container must be accepted, got %v", got)
	}
}

// TestNoTypeMessagePointsAtOption keeps the diagnostic actionable: it must name
// the spelling to use instead.
func TestNoTypeMessagePointsAtOption(t *testing.T) {
	got := validateNoType(t, "x no\nprint('x')\n")
	if len(got) == 0 || !strings.Contains(got[0].Message, "?no") {
		t.Fatalf("diagnostic must suggest '?no', got %v", got)
	}
}
