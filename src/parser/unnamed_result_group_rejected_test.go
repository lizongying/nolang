package parser

import (
	"strings"
	"testing"
)

// A result group must be NAMED (`() (r i64)`). A bare result type (`() i64`)
// used to parse into a result parameter with an empty name, and that shape is a
// silent wrong-code trap rather than a feature:
//
//   - Nolang publishes results by assigning a NAMED out-param. `return` takes no
//     value (see rejectUnnamedResultGroup's sibling, parseReturnStatement), and
//     `->` is a branch arrow (`{ cond -> body }`), not a return.
//   - So the body has no writable slot, and every call reads the result slot's
//     zero initialiser. Measured with NOLANG_COMPTIME=0: `f = () i64 { -> 5 }`,
//     `f = () i64 { x = 6; -> x }` and `f = () i64 { -> GN }` all return 0.
//   - With comptime ON the whole call folds away, so the shape LOOKS correct
//     until the fold stops applying (an argument, a global read, a loop).
//
// Nothing in this repository used the shape (0 occurrences over src/std,
// test-std/, tests/, example/, compiler/, glossary/), so rejecting it removes a
// trap without changing working code.
const unnamedResultRef = "[rgrslt01]"

func TestUnnamedResultGroupIsRejected(t *testing.T) {
	cases := []struct {
		name string
		src  string
		line string
	}{
		{
			name: "empty-inputs",
			src:  "f = () i64 {\n}\n",
			line: "line 1,",
		},
		{
			name: "with-inputs",
			src:  "f = (a i64) str {\n}\n",
			line: "line 1,",
		},
		{
			// parseArrayTypeMethodDefinition is a SECOND result parser
			// (decl.go); it needs the same rejection.
			name: "slice-method",
			src:  "[]i64.sum = () i64 {\n}\n",
			line: "line 1,",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseErrors(t, tc.src)
			if !strings.Contains(got, unnamedResultRef) {
				t.Fatalf("want %s, got: %q", unnamedResultRef, got)
			}
			if n := strings.Count(got, unnamedResultRef); n != 1 {
				t.Fatalf("want exactly 1 diagnostic (no cascade), got %d: %q", n, got)
			}
			if !strings.Contains(got, tc.line) {
				t.Fatalf("diagnostic should point at %q, got: %q", tc.line, got)
			}
		})
	}
}

// Controls: the sanctioned forms must keep parsing untouched.
func TestNamedResultGroupsStayAccepted(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"named-single", "f = () (r i64) {\n    r = 1\n}\n"},
		{"named-multi", "f = (a i64) (r i64, s str) {\n    r = a\n    s = 'x'\n}\n"},
		{"void", "f = (a i64) {\n}\n"},
		{"method", "pt {\n    x i64\n}\npt.m = () (r i64) {\n    r = 1\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseErrors(t, tc.src); got != "" {
				t.Fatalf("must keep parsing, got: %q", got)
			}
		})
	}
}
