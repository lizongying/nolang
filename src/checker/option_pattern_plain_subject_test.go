package checker

import (
	"testing"
)

// Option patterns (ok/nil/err) require an option-typed subject. A plain value
// (e.g. `x i64 = 5`) has no ok tag, so `x: { ok -> ... }` silently never enters
// the ok arm — a real-world pitfall (nossh B1) that must be a type error.
// Contrast cases guard against false positives on real options, ordinary value
// matches, and enums whose variants happen to be named ok/nil/err.
func TestOptionPatternOnPlainSubject(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{
			"plain-i64-ok-arm",
			"f = () {\n    x i64 = 5\n    x: {\n        ok -> print('OK')\n        -> print('FALL')\n    }\n}\n",
			true,
		},
		{
			"plain-i64-nil-arm",
			"f = () {\n    x i64 = 5\n    x: {\n        nil -> print('NIL')\n        -> print('FALL')\n    }\n}\n",
			true,
		},
		{
			"plain-i64-err-arm",
			"f = () {\n    x i64 = 5\n    x: {\n        err -> print('ERR')\n        -> print('FALL')\n    }\n}\n",
			true,
		},
		{
			"typed-option-ok-arm",
			"f = () {\n    x ?i64 = 5\n    x: {\n        ok -> print('OK')\n        -> print('FALL')\n    }\n}\n",
			false,
		},
		{
			// `?=` 重绑定后的变量虽在 sem 表里仍是 plain 型别，但承载的是 option
			// 载荷，写 ok 臂合法（std/yaml.no unescape-double 的真实形状）。
			"unwrap-rebound-plain-typed-ok-arm",
			"f = (a i64) (out ?i64) {\n    j = a + 2\n    #{overflow=wrap}\n    j ?= a + 4\n    out = j: {\n        ok -> it\n\n        -> 0\n    }\n}\n",
			false,
		},
		{
			"plain-value-match-no-option-arms",
			"f = () {\n    x i64 = 5\n    x: {\n        1 -> print('ONE')\n        -> print('FALL')\n    }\n}\n",
			false,
		},
		{
			"enum-variant-named-ok",
			"eres {\n    err(m str),\n    ok,\n}\nshow = (q eres) {\n    q: {\n        ok -> 1\n        err -> 2\n        -> 3\n    }\n}\n",
			false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prog := parseProg(t, c.src)
			got := countTrace(ValidateOptionPatternOnPlainSubject(prog), optionPatternPlainSubjectTraceID)
			want := 0
			if c.wantErr {
				want = 1
			}
			if got != want {
				t.Errorf("%s: optmism1 count=%d, want %d", c.name, got, want)
			}
		})
	}
}
