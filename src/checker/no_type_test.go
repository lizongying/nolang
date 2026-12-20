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

// TestNoTypeOkArmRejected pins the `?no` + `ok` arm rule: `?no` has no payload,
// so an `ok` arm can never match. The compiler must reject it with a clear
// diagnostic naming the valid variants (nil / err) instead of falling through
// to the confusing "no vs bool" arm-type unification error (kv3rm9ws).
//
// Covers both the reported repro shape (identifier bound to a `?no` std call)
// and the other subject forms that resolve to `?no`. Contrast cases ensure a
// real `?T` option and a plain `nil`/`err` match on `?no` stay accepted.
func TestNoTypeOkArmRejected(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{
			"repro-call-bound-identifier",
			"f = () {\n    result = fs.write-str('/tmp/x', 'x')\n    written = result: {\n        ok -> it\n        -> false\n    }\n    print(written)\n}\n",
			true,
		},
		{
			"declared-?no-identifier",
			"f = () {\n    result ?no = nil\n    result: {\n        ok -> print('x')\n        -> print('y')\n    }\n}\n",
			true,
		},
		{
			"direct-?no-call-subject",
			"f = () {\n    fs.write-str('/tmp/x', 'x'): {\n        ok -> print('x')\n        -> print('y')\n    }\n}\n",
			true,
		},
		{
			"ok-destructure-arm",
			"f = () {\n    result ?no = nil\n    result: {\n        ok(v) -> print(v)\n        -> print('y')\n    }\n}\n",
			true,
		},
		{
			"user-fn-?no-bound-identifier",
			"fail = () (r ?no) {\n    r = nil\n}\nf = () {\n    result = fail()\n    result: {\n        ok -> print('x')\n        -> print('y')\n    }\n}\n",
			true,
		},
		{
			"real-?i64-ok-arm-allowed",
			"f = () {\n    x ?i64 = 5\n    x: {\n        ok -> print('x')\n        -> print('y')\n    }\n}\n",
			false,
		},
		{
			"?no-nil-err-arms-allowed",
			"f = () {\n    result ?no = nil\n    result: {\n        nil -> print('n')\n        err -> print('e')\n    }\n}\n",
			false,
		},
		{
			"?no-wildcard-allowed",
			"f = () {\n    result ?no = nil\n    written = result: {\n        nil -> false\n        -> true\n    }\n    print(written)\n}\n",
			false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := validateNoType(t, c.src)
			n := countNoTrace(got, "n0val003")
			want := 0
			if c.wantErr {
				want = 1
			}
			if n != want {
				t.Fatalf("n0val003 count=%d, want %d; results=%v", n, want, got)
			}
		})
	}
}

// TestNoTypeOkArmMessageNamesVariants keeps the diagnostic actionable: it must
// tell the author which variants a `?no` actually has.
func TestNoTypeOkArmMessageNamesVariants(t *testing.T) {
	src := "f = () {\n    result ?no = nil\n    result: {\n        ok -> print('x')\n        -> print('y')\n    }\n}\n"
	got := validateNoType(t, src)
	found := false
	for _, r := range got {
		if r.TraceID == "n0val003" && strings.Contains(r.Message, "nil") && strings.Contains(r.Message, "err") {
			found = true
		}
	}
	if !found {
		t.Fatalf("n0val003 message must name nil and err, got %v", got)
	}
}

// TestNoTypeOkArmSuppressesArmTypeConflict pins the de-duplication: when an
// `ok` arm on a `?no` subject is reported by n0val003, the misleading
// kv3rm9ws "no vs bool" arm-type conflict for the same match must be suppressed.
// A genuine arm-type conflict on a different (non-?no) match must still fire.
func TestNoTypeOkArmSuppressesArmTypeConflict(t *testing.T) {
	repro := "f = () {\n    result = fs.write-str('/tmp/x', 'x')\n    written = result: {\n        ok -> it\n        -> false\n    }\n    print(written)\n}\n"
	got := ValidateTypes(parseProg(t, repro))
	if n := countNoTrace(got, "n0val003"); n != 1 {
		t.Fatalf("want 1 n0val003, got %d; results=%v", n, got)
	}
	if n := countNoTrace(got, "kv3rm9ws"); n != 0 {
		t.Fatalf("kv3rm9ws must be suppressed when n0val003 fires, got %d; results=%v", n, got)
	}

	// 收斂只在 n0val003 命中時、且按主語位置精確匹配，不影響其他 kv3rm9ws：
	// 把一個乾淨的 ?no 復現同時放進同檔，n0val003 命中不該移除不存在的衝突。
	clean := "f = () {\n    result ?no = nil\n    written = result: {\n        nil -> false\n        -> true\n    }\n    print(written)\n}\n"
	got2 := ValidateTypes(parseProg(t, clean))
	if n := countNoTrace(got2, "n0val003"); n != 0 {
		t.Fatalf("clean ?no match must not report n0val003, got %d; results=%v", n, got2)
	}
	if n := countNoTrace(got2, "kv3rm9ws"); n != 0 {
		t.Fatalf("clean ?no match must not report kv3rm9ws, got %d; results=%v", n, got2)
	}
}
