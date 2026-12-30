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
		name     string
		src      string
		explicit bool
		bare     bool
		sources  int
	}{
		{
			name: "explicit",
			src: `i <- U | U2: {
    i: {
        U ->
        U2 ->
        ->
    }
}
`,
			explicit: false,
			bare:     false,
			sources:  2,
		},
		{
			name: "explicit select keyword",
			src: `select i <- U | U2 | U3: {
    i: {
        U ->
        U2 ->
        ->
    }
}
`,
			explicit: true,
			bare:     false,
			sources:  3,
		},
		{
			name: "bare arms",
			src: `i <- U | U2 | U3: {
    U ->
    U2 ->
    ->
}
`,
			explicit: false,
			bare:     true,
			sources:  3,
		},
		{
			name: "bare arms with select keyword",
			src: `select i <- U | U2: {
    U ->
    ->
}
`,
			explicit: true,
			bare:     true,
			sources:  2,
		},
		{
			name: "recv sugar",
			src: `<- U | U2: {
    U ->
    ->
}
`,
			explicit: false,
			bare:     false,
			sources:  2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ir, errs := firstSelectIter(t, tc.src)
			if len(errs) != 0 {
				t.Fatalf("unexpected parse errors: %v", errs)
			}
			if ir.SelectExplicit != tc.explicit {
				t.Errorf("SelectExplicit = %v, want %v", ir.SelectExplicit, tc.explicit)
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
			src: `select i <- U | U2: {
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
				if strings.Contains(e, "[slctarm1]") && strings.Contains(e, "current subject is a channel") {
					count++
				}
			}
			if count != tc.want {
				t.Fatalf("got %d slctarm1 errors, want %d; all errors: %v", count, tc.want, errs)
			}
		})
	}
}

// Regression: `select` following another statement must survive
// skipToStatementEnd() (same class of bug as `awy` / `co` / `<-`).
func TestSelectKeywordAfterLetStatement(t *testing.T) {
	src := `t = () {
    c1 chan[i64] = with-cap(4)
    select i <- c1 | c2: {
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
	if !ok || fs.IterRange == nil || !fs.IterRange.IsSelect || !fs.IterRange.SelectExplicit {
		t.Fatalf("select keyword was swallowed after the preceding let: %+v", fn.Body.Statements[1])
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
