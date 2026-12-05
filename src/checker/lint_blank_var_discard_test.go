package checker

import "testing"

// `_ = <bare local>` is a no-op: the local is owned by the scope and released
// at exit, so the discard neither frees nor consumes anything. The shape is
// removed from the language (ERROR). `_ = <expr>` keeps its job.
func TestValidateBlankVarDiscard(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "non-option local",
			src: `f = () {
    z i64 = 5
    _ = z
}
`,
			want: 1,
		},
		{
			// Regression against the old shape of the rule: an option with no
			// later reassignment used to be the "legal consume point" and was
			// silent. It is still a no-op, so it is reported now.
			name: "option local never reassigned",
			src: `mk = () (v ?str) {
    v = 'a'
}
f = () {
    d ?str = mk()
    _ = d
}
`,
			want: 1,
		},
		{
			name: "option local reassigned later",
			src: `mk = () (v ?str) {
    v = 'a'
}
f = () {
    d ?str = mk()
    _ = d
    d = mk()
}
`,
			want: 1,
		},
		{
			name: "call result stays legal",
			src: `f = () {
    _ = mk()
}
`,
			want: 0,
		},
		{
			name: "index expression stays legal",
			src: `f = (a []i64) {
    _ = a[0]
}
`,
			want: 0,
		},
		{
			name: "arith expression stays legal",
			src: `f = () {
    _ = 1 + 2
}
`,
			want: 0,
		},
		{
			name: "multi-assign all blanks stays legal",
			src: `f = () {
    a, b = pair()
    _ = a
    _ = b
}
`,
			want: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateBlankVarDiscard(mustParse(t, tc.src))
			if len(got) != tc.want {
				t.Fatalf("want %d diagnostics, got %d: %+v", tc.want, len(got), got)
			}
			for _, d := range got {
				if d.TraceID != BlankVarDiscardTraceID {
					t.Fatalf("unexpected trace id %q", d.TraceID)
				}
			}
		})
	}
}
