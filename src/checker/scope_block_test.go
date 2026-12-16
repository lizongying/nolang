package checker

import (
	"strings"
	"testing"
)

// A variable first assigned inside a nested block is scoped to that block.
// Using it outside must be a compile error (defect 174 / r24: the slot would
// otherwise stay uninitialized at runtime and be read as garbage).
func TestUndefinedVarDeclaredOnlyInNestedBlock(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"if-branch", "f = () {\n    (1 > 100) -> {\n        u = 1\n    }\n    print(u)\n}\n"},
		{"loop-body", "f = () {\n    i <- [0..1): {\n        x = i\n    }\n    print(x)\n}\n"},
		{"cross-function", "f = () {\n    x = 5\n    print(x)\n}\ng = () {\n    print(x)\n}\n"},
		{"use-before-decl", "f = () {\n    print(x)\n    x = 5\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog := mustParse(t, tc.src)
			results := ValidateUndefinedVars(prog, "")
			if len(results) == 0 {
				t.Fatalf("expected undefined error, got none")
			}
			hint := false
			for _, r := range results {
				if strings.Contains(r.Message, "is not defined") &&
					strings.Contains(r.Message, "declare it in the enclosing scope first") {
					hint = true
				}
			}
			if !hint {
				t.Fatalf("expected declaration hint in diagnostics, got %+v", results)
			}
		})
	}
}

// Declaring the variable in the enclosing scope resolves the error, and the
// documented `?=` block-match target remains visible after the block.
func TestScopeValidCases(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"outer-declared", "f = () {\n    u i64 = 0\n    (1 > 100) -> {\n        u = 1\n    }\n    print(u)\n}\n"},
		{"unwrap-target-after-block-match", "f = () {\n    {\n        x ?= ok(1)\n    }: {\n        err -> _\n        -> _\n    }\n    print(x)\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog := mustParse(t, tc.src)
			if results := ValidateUndefinedVars(prog, ""); len(results) != 0 {
				t.Fatalf("unexpected diagnostics: %+v", results)
			}
		})
	}
}
