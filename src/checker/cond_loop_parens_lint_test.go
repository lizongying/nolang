package checker

import "testing"

func condLoopParensWarnings(t *testing.T, src string) []ValidateResult {
	t.Helper()
	prog := parseProg(t, src)
	var out []ValidateResult
	for _, r := range ValidateCondLoopParens(prog, "src/app.no") {
		if r.TraceID == condLoopParensTraceID {
			out = append(out, r)
		}
	}
	return out
}

// TestCondLoopParensWarning：複合條件卻未在外層整組加括號的前置循環報一條
// WARNING（cmpndw01），提示補外層括號；正規寫法與後綴式不報。
func TestCondLoopParensWarning(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "compound-and-chain",
			src: `f = () (out i64) {
    i = 0
    (i < 3) && (i >= 0) { i = 1 }
    out = i
}
`,
			want: 1,
		},
		{
			name: "compound-or-chain",
			src: `f = (a bool, b bool) {
    (a) || (b) { a = false }
}
`,
			want: 1,
		},
		{
			name: "compound-bare-right-operand",
			src: `f = (a bool, b bool) {
    (a) && b { a = false }
}
`,
			want: 1,
		},
		{
			name: "labeled-compound-loop",
			src: `f = (a bool, b bool) {
    #1 (a) && (b) { break #1 }
}
`,
			want: 1,
		},
		{
			name: "canonical-outer-parens",
			src: `f = (a bool, b bool) {
    (a && b) { a = false }
}
`,
			want: 0,
		},
		{
			name: "double-outer-parens",
			src: `f = (a bool, b bool) {
    ((a) && (b)) { a = false }
}
`,
			want: 0,
		},
		{
			name: "simple-single-paren-condition",
			src: `f = (a bool) {
    (a) { a = false }
}
`,
			want: 0,
		},
		{
			name: "suffix-loop-with-parens-in-condition",
			src: `f = (a bool, b bool) {
    { a = false } ((a) && (b))
}
`,
			want: 0,
		},
		{
			name: "arrow-arm-not-a-loop",
			src: `f = (a bool, b bool) {
    (a) && (b) -> { a = false }
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := condLoopParensWarnings(t, tc.src)
			if len(got) != tc.want {
				t.Fatalf("expected %d cmpndw01 warning(s), got %d: %+v", tc.want, len(got), got)
			}
			for _, w := range got {
				if w.Line < 1 || w.Column < 1 {
					t.Errorf("invalid warning position: %+v", w)
				}
			}
		})
	}
}

// TestCondLoopParensLintStepSeverity：no vet 的 lintSteps 中 cond-loop-parens
// 必須是 WARNING（不是 HINT / ERROR）。
func TestCondLoopParensLintStepSeverity(t *testing.T) {
	src := `f = (a bool, b bool) {
    (a) && (b) { a = false }
}
`
	prog := parseProg(t, src)
	results := runLintCondLoopParens(prog, LintOptions{SourcePath: "src/app.no"})
	if len(results) != 1 {
		t.Fatalf("expected 1 lint result, got %d", len(results))
	}
	if results[0].Severity != LintWarning {
		t.Errorf("expected LintWarning, got %s", results[0].Severity)
	}
	if results[0].TraceID != condLoopParensTraceID {
		t.Errorf("expected trace ID %s, got %s", condLoopParensTraceID, results[0].TraceID)
	}
}
