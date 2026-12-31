package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// parseSelectSugar parses source with SkipLowering so the IterRange sugar
// (IsSelect / ChanSources / SelectBareArms) is directly observable.
func parseSelectSugar(t *testing.T, src string) (*Program, []string) {
	t.Helper()
	l := lexer.New(src)
	p := New(l)
	p.SkipLowering = true
	prog := p.ParseProgram()
	if prog == nil {
		t.Fatalf("ParseProgram returned nil")
	}
	return prog, p.Errors()
}

func firstSelectIter(t *testing.T, src string) (*IterationExpr, []string) {
	t.Helper()
	prog, errs := parseSelectSugar(t, src)
	if len(prog.Statements) != 1 {
		t.Fatalf("want 1 top-level statement, got %d", len(prog.Statements))
	}
	fs, ok := prog.Statements[0].(*ForStatement)
	if !ok {
		t.Fatalf("top-level statement is %T, want *ForStatement", prog.Statements[0])
	}
	ir := fs.IterRange
	if ir == nil || !ir.IsSelect {
		t.Fatalf("expected a select IterRange, got %+v", ir)
	}
	return ir, errs
}

func TestSelectExplicitAndBareForms(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		bare    bool
		sources int
	}{
		{
			name: "explicit subject form",
			src: `i <- U | U2: {
    i: {
        U ->
        U2 ->
        ->
    }
}
`,
			bare:    false,
			sources: 2,
		},
		{
			name: "bare arms",
			src: `i <- U | U2 | U3: {
    U ->
    U2 ->
    ->
}
`,
			bare:    true,
			sources: 3,
		},
		{
			name: "recv sugar",
			src: `<- U | U2: {
    U ->
    ->
}
`,
			bare:    false,
			sources: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ir, errs := firstSelectIter(t, tc.src)
			if len(errs) != 0 {
				t.Fatalf("unexpected parse errors: %v", errs)
			}
			if ir.SelectBareArms != tc.bare {
				t.Errorf("SelectBareArms = %v, want %v", ir.SelectBareArms, tc.bare)
			}
			if len(ir.ChanSources) != tc.sources {
				t.Errorf("len(ChanSources) = %d, want %d", len(ir.ChanSources), tc.sources)
			}
			if ir.Variable != "i" && ir.Variable != chanRecvVarName {
				t.Errorf("Variable = %q, want i or %q (sugar)", ir.Variable, chanRecvVarName)
			}
		})
	}
}

func TestSelectOptionArmsRejected(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "bare arms",
			src: `i <- U | U2: {
    ok -> print('got')
    nil -> print('closed')
    err -> print('empty')
}
`,
			want: 3,
		},
		{
			name: "explicit subject",
			src: `i <- U | U2: {
    i: {
        ok -> print('got')
        nil -> print('closed')
        err -> print('empty')
    }
}
`,
			want: 3,
		},
		{
			name: "recv sugar",
			src: `<- U | U2: {
    ok -> print('got')
    ->
}
`,
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := parseSelectSugar(t, tc.src)
			count := 0
			for _, e := range errs {
				if strings.Contains(e, "[slctarm1]") && strings.Contains(e, "first select the source channel") {
					count++
				}
			}
			if count != tc.want {
				t.Fatalf("got %d slctarm1 errors, want %d; all errors: %v", count, tc.want, errs)
			}
		})
	}
}

// Single-channel receive is one-layer only: it has no source-selection level,
// so channel arms (`c1 -> { ... }` or the explicit-subject equivalent) are
// rejected with slctch01. The one-layer status/element forms keep working.
func TestSingleChanChannelArmsRejected(t *testing.T) {
	bad := []struct {
		name string
		src  string
	}{
		{
			name: "bare channel arm",
			src: `i <- U: {
    U ->
    ->
}
`,
		},
		{
			name: "explicit subject channel arm",
			src: `i <- U: {
    i: {
        U ->
        ->
    }
}
`,
		},
		{
			name: "recv sugar channel arm",
			src: `<- U: {
    U ->
    ->
}
`,
		},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := parseSelectSugar(t, tc.src)
			count := 0
			for _, e := range errs {
				if strings.Contains(e, "[slctch01]") &&
					strings.Contains(e, "single-channel receive does not support channel arms") {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("got %d slctch01 errors, want 1; all errors: %v", count, errs)
			}
		})
	}

	good := []string{
		`i <- U: {
    ok -> print(it)
    nil -> _
    err -> _
}
`,
		`<- U: {
    ok -> print(it)
    nil -> _
    err -> _
}
`,
	}
	for _, src := range good {
		prog, errs := parseSelectSugar(t, src)
		if len(errs) != 0 {
			t.Errorf("unexpected errors for %q: %v", src, errs)
			continue
		}
		fs, ok := prog.Statements[0].(*ForStatement)
		if !ok || fs.IterRange == nil {
			t.Errorf("want ForStatement for %q, got %T", src, prog.Statements[0])
			continue
		}
		if fs.IterRange.IsSelect {
			t.Errorf("single-channel one-layer form misclassified as select: %q", src)
		}
	}
}

// Regression: `i <- c1 | c2:` following another statement must survive
// skipToStatementEnd() (same class of bug as `awy` / `co` / `<-`).
func TestSelectAfterLetStatement(t *testing.T) {
	src := `t = () {
    c1 chan[i64] = with-cap(4)
    i <- c1 | c2: {
        i: {
            c1 -> _
            ->
        }
    }
}
`
	l := lexer.New(src)
	p := New(l)
	p.SkipLowering = true
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	fn, ok := prog.Statements[0].(*FunctionDefinition)
	if !ok || len(fn.Body.Statements) != 2 {
		t.Fatalf("want function with let + select, got %+v", prog.Statements[0])
	}
	fs, ok := fn.Body.Statements[1].(*ForStatement)
	if !ok || fs.IterRange == nil || !fs.IterRange.IsSelect {
		t.Fatalf("select loop was swallowed after the preceding let: %+v", fn.Body.Statements[1])
	}
}

// `select` is no longer a keyword: it must parse as an ordinary identifier.
func TestSelectIsPlainIdentifier(t *testing.T) {
	src := `t = () {
    select = 1
    s <- [0..1): {
        select = select + s
    }
}
`
	if _, errs := parseSelectSugar(t, src); len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
}

// Regression: `|` in existing range / slice / bitwise expressions must NOT
// divert into select parsing.
func TestSelectDoesNotHijackRangeFor(t *testing.T) {
	cases := []string{
		"i <- [0..10): {\n    print(i)\n}\n",
		"i <- arr[1..3]: {\n    print(i)\n}\n",
		"i <- 'abc': {\n    print(i)\n}\n",
		"i <- ch: {\n    ok -> print(it)\n    nil -> _\n    err -> _\n}\n",
	}
	for _, src := range cases {
		prog, errs := parseSelectSugar(t, src)
		if len(errs) != 0 {
			t.Errorf("unexpected errors for %q: %v", src, errs)
		}
		if len(prog.Statements) != 1 {
			t.Errorf("want 1 statement for %q, got %d", src, len(prog.Statements))
			continue
		}
		fs, ok := prog.Statements[0].(*ForStatement)
		if !ok {
			t.Errorf("want *ForStatement for %q, got %T", src, prog.Statements[0])
			continue
		}
		if fs.IterRange != nil && fs.IterRange.IsSelect {
			t.Errorf("range-for misclassified as select: %q", src)
		}
	}
}

// parseSelectLowered parses with lowering enabled so LowerSurface's
// rewriteSelectStatusBodies has run (the Surface AST still carries the
// two-level channel arms, now with a synthesized try-recv subject).
func parseSelectLowered(t *testing.T, src string) (*Program, []string) {
	t.Helper()
	l := lexer.New(src)
	p := New(l)
	prog := p.ParseProgram()
	if prog == nil {
		t.Fatalf("ParseProgram returned nil")
	}
	return prog, p.Errors()
}

func TestSelectTwoLayerRewrite(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantAlias string
	}{
		{
			name: "bare with recv variable",
			src: `i <- URLS | URLS2: {
    URLS -> {
        ok -> print('ok {it} {i}')
        nil -> print('closed')
        err -> print('err')
    }
    URLS2 -> {
        ok -> print('ok2')
        nil -> _
        err -> _
    }
}
`,
			wantAlias: "i",
		},
		{
			name: "recv sugar without variable",
			src: `<- URLS | URLS2: {
    URLS -> {
        ok -> print('ok {it}')
        nil -> print('closed')
        err -> _
    }
    URLS2 -> {
        ok -> _
        nil -> _
        err -> _
    }
}
`,
			wantAlias: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, errs := parseSelectLowered(t, tc.src)
			if len(errs) != 0 {
				t.Fatalf("unexpected parse errors: %v", errs)
			}
			if len(prog.Statements) != 1 {
				t.Fatalf("want 1 top-level statement, got %d", len(prog.Statements))
			}
			fs, ok := prog.Statements[0].(*ForStatement)
			if !ok || fs.IterRange == nil || !fs.IterRange.IsSelect {
				t.Fatalf("expected a select ForStatement, got %T", prog.Statements[0])
			}
			if len(fs.Body.Statements) != 1 {
				t.Fatalf("want 1 body statement, got %d", len(fs.Body.Statements))
			}
			es, ok := fs.Body.Statements[0].(*ExpressionStatement)
			if !ok {
				t.Fatalf("body statement is %T, want *ExpressionStatement", fs.Body.Statements[0])
			}
			outer, ok := es.Expression.(*SurfaceMatch)
			if !ok {
				t.Fatalf("body expression is %T, want *SurfaceMatch", es.Expression)
			}
			checked := 0
			for i := range outer.Arms {
				arm := &outer.Arms[i]
				if arm.IsWildcard && !arm.IsDotVal {
					continue // fallback arm
				}
				if len(arm.Body.Statements) != 1 {
					t.Fatalf("channel arm %d has %d statements, want 1", i, len(arm.Body.Statements))
				}
				es, ok := arm.Body.Statements[0].(*ExpressionStatement)
				if !ok {
					t.Fatalf("channel arm %d body is %T", i, arm.Body.Statements[0])
				}
				inner, ok := es.Expression.(*SurfaceMatch)
				if !ok {
					t.Fatalf("channel arm %d inner is %T, want *SurfaceMatch", i, es.Expression)
				}
				call, ok := inner.Matched.(*CallExpression)
				if !ok || !call.Synthetic {
					t.Fatalf("inner match subject is %T (synthetic=%v), want synthetic *CallExpression",
						inner.Matched, ok && call.Synthetic)
				}
				dot, ok := call.Function.(*DotExpression)
				if !ok || dot.Property != "try-recv" {
					t.Fatalf("synthetic call is not try-recv: %+v", call.Function)
				}
				sawOK := false
				for j := range inner.Arms {
					ia := &inner.Arms[j]
					if ia.IsDotVal && ia.Condition == nil {
						sawOK = true
						if ia.StatusAlias != tc.wantAlias {
							t.Errorf("ok arm StatusAlias = %q, want %q", ia.StatusAlias, tc.wantAlias)
						}
					}
				}
				if !sawOK {
					t.Fatalf("channel arm %d has no rewritten ok arm", i)
				}
				checked++
			}
			if checked == 0 {
				t.Fatalf("no channel arms rewritten")
			}
		})
	}
}

// A bare status match inside a channel arm must not be mistaken for a
// select-level status arm (the slctarm1 check is depth==1 only); it is the
// two-level design and parses cleanly.
func TestSelectTwoLayerStatusAllowed(t *testing.T) {
	src := `<- URLS | URLS2: {
    URLS -> {
        ok -> print('got')
        nil -> print('closed')
        err -> print('empty')
    }
    -> _
}
`
	if _, errs := parseSelectSugar(t, src); len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
}
