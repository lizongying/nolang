package checker

import "testing"

func nestedTernaryWarnings(t *testing.T, src string) []ValidateResult {
	t.Helper()
	prog := parseProg(t, src)
	var out []ValidateResult
	for _, r := range ValidateNestedTernary(prog, "src/app.no") {
		if r.TraceID == nestedTernaryTraceID {
			out = append(out, r)
		}
	}
	return out
}

// TestNestedTernaryWarning：嵌套三元（不論在條件、真臂、假臂）各報一條
// WARNING，提示拆開以提高可讀性；單層三元不報。
func TestNestedTernaryWarning(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "single-level",
			src: `f = (a i64, x i64, y i64) (r i64) {
    r = a ? x : y
}
`,
			want: 0,
		},
		{
			name: "nested-in-consequence",
			src: `f = (a i64, b i64, x i64, y i64, z i64) (r i64) {
    r = a ? (b ? x : y) : z
}
`,
			want: 1,
		},
		{
			name: "nested-in-alternative",
			src: `f = (a i64, b i64, x i64, y i64, z i64) (r i64) {
    r = a ? x : (b ? y : z)
}
`,
			want: 1,
		},
		{
			name: "nested-in-condition",
			src: `f = (a i64, b i64, x i64, y i64, z i64) (r i64) {
    r = (a ? b : x) ? y : z
}
`,
			want: 1,
		},
		{
			name: "triple-nesting-reports-outer-once",
			src: `f = (a i64, b i64, c i64, x i64, y i64) (r i64) {
    r = a ? (b ? (c ? x : y) : x) : y
}
`,
			want: 1,
		},
		{
			name: "separate-statements",
			src: `f = (a i64, b i64, x i64, y i64, z i64) (r i64) {
    inner = b ? x : y
    r = a ? inner : z
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := nestedTernaryWarnings(t, tc.src)
			if len(got) != tc.want {
				t.Fatalf("expected %d nsttern1 warning(s), got %d: %+v", tc.want, len(got), got)
			}
			for _, w := range got {
				if w.Line < 1 || w.Column < 1 {
					t.Errorf("invalid warning position: %+v", w)
				}
			}
		})
	}
}

// TestNestedTernaryLintStepSeverity：no vet 的 lintSteps 中 nested-ternary
// 必須是 WARNING（不是 HINT / ERROR）。
func TestNestedTernaryLintStepSeverity(t *testing.T) {
	src := `f = (a i64, b i64, x i64, y i64, z i64) (r i64) {
    r = a ? (b ? x : y) : z
}
`
	prog := parseProg(t, src)
	results := runLintNestedTernary(prog, LintOptions{SourcePath: "src/app.no"})
	if len(results) != 1 {
		t.Fatalf("expected 1 lint result, got %d", len(results))
	}
	if results[0].Severity != LintWarning {
		t.Errorf("expected LintWarning, got %s", results[0].Severity)
	}
	if results[0].TraceID != nestedTernaryTraceID {
		t.Errorf("expected trace ID %s, got %s", nestedTernaryTraceID, results[0].TraceID)
	}
}
