package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// Option matches must cover err, nil, and ok (or use a catch-all `->`),
// including built-in options like ?i64. err is a real variant of any ?T
// (e.g. std's read-stdin-str returns ?str and matches err ->).
func TestOptionMatchRequiresErr(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{"ok-nil-no-err", "f = () (v ?i64) {\n    v = 1\n    v: {\n        ok -> x = 1\n        nil -> x = 2\n    }\n}\n", true},
		{"ok-nil-err-complete", "f = () (v ?i64) {\n    v = 1\n    v: {\n        ok -> x = 1\n        nil -> x = 2\n        err -> x = 3\n    }\n}\n", false},
		{"catch-all-ok", "f = () (v ?i64) {\n    v = 1\n    v: {\n        ok -> x = 1\n        -> x = 2\n    }\n}\n", false},
		{"ok-nil-multi-pattern", "f = () (v ?i64) {\n    v = 1\n    v: {\n        ok -> x = 1\n        nil || err -> x = 2\n    }\n}\n", false},
	}
	for _, c := range cases {
		p := New(lexer.New(c.src))
		p.ParseProgram()
		errs := p.Errors()
		if c.wantErr && len(errs) == 0 {
			t.Errorf("%s: expected exhaustiveness error, got none", c.name)
		}
		if !c.wantErr && len(errs) > 0 {
			t.Errorf("%s: unexpected errors: %v", c.name, errs)
		}
	}
}

// An option has only ok/nil/err (or just nil/err for ?no). Once every state is
// handled by an explicit arm, a bare `->` catch-all is an impossible branch and
// must be an error, not a hint/warning.
func TestOptionMatchRejectsCatchAllAfterExhaustive(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{
			"identifier-ok-nil-err",
			"f = (v ?i64) {\n    x = v: {\n        ok -> it\n        nil -> 0\n        err -> -1\n        -> 99\n    }\n    print(x)\n}\n",
			true,
		},
		{
			"identifier-combined-nil-err",
			"f = (v ?i64) {\n    x = v: {\n        ok -> it\n        nil || err -> 0\n        -> 99\n    }\n    print(x)\n}\n",
			true,
		},
		{
			"no-option-nil-err",
			"f = (v ?no) {\n    x = v: {\n        nil -> 1\n        err -> 2\n        -> 3\n    }\n    print(x)\n}\n",
			true,
		},
		{
			"index-subject",
			"f = () {\n    a = [1, 2, 3]\n    x = a[7]: {\n        ok -> it\n        nil -> 0\n        err -> -1\n        -> 99\n    }\n    print(x)\n}\n",
			true,
		},
		{
			"call-subject",
			"foo = () (v ?i64) {\n    v = 1\n}\nbar = () {\n    x = foo(): {\n        ok -> it\n        nil -> 0\n        err -> -1\n        -> 99\n    }\n    print(x)\n}\n",
			true,
		},
		{
			"block-match",
			"f = () {\n    {\n        print('body')\n    }: {\n        ok -> print(1)\n        nil -> print(2)\n        err -> print(3)\n        -> print(4)\n    }\n}\n",
			true,
		},
		{
			"ok-plus-catch-all-is-valid",
			"f = (v ?i64) {\n    x = v: {\n        ok -> it\n        -> 0\n    }\n    print(x)\n}\n",
			false,
		},
		{
			"enum-catch-all-stays-warning",
			"e-res {\n    ok,\n    nil,\n    err,\n}\nshow = (q e-res) {\n    q: {\n        ok -> 1\n        nil -> 2\n        err -> 3\n        -> 4\n    }\n}\n",
			false,
		},
	}
	for _, c := range cases {
		p := New(lexer.New(c.src))
		p.ParseProgram()
		errs := p.Errors()
		got := false
		for _, e := range errs {
			if strings.Contains(e, "optxarm1") {
				got = true
			}
		}
		if got != c.wantErr {
			t.Errorf("%s: optxarm1 error=%v, want %v (errs=%v)", c.name, got, c.wantErr, errs)
		}
	}
}
