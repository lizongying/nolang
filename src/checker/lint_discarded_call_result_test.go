package checker

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 裸呼叫 `f()`（陳述位置、左側沒有接收目標）若被呼叫端宣告了結果參數，應報
// HINT `dscdcall`；有綁定目標、顯式 `_ =`、`?=` 與無結果函式都不報。
func TestValidateDiscardedCallResult(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "bare call with result",
			src: `f = () (a i64) {
    a = 1
}
g = () {
    f()
}
`,
			want: 1,
		},
		{
			name: "bare call with no result",
			src: `f = () {
}
g = () {
    f()
}
`,
			want: 0,
		},
		{
			name: "assigned result",
			src: `f = () (a i64) {
    a = 1
}
g = () {
    x = f()
    print(x)
}
`,
			want: 0,
		},
		{
			name: "explicit discard",
			src: `f = () (a i64) {
    a = 1
}
g = () {
    _ = f()
}
`,
			want: 0,
		},
		{
			name: "multi assign",
			src: `f = () (a i64, b i64) {
    a = 1
    b = 2
}
g = () {
    x, y = f()
    print(x)
    print(y)
}
`,
			want: 0,
		},
		{
			name: "bare call with multiple results",
			src: `f = () (a i64, b i64) {
    a = 1
    b = 2
}
g = () {
    f()
}
`,
			want: 1,
		},
		{
			name: "propagate with ?=",
			src: `g = (a []i64, i i64) (r ?i64) {
    ?= a[i]
    r = ok(2)
}
`,
			want: 0,
		},
		{
			name: "nested in if",
			src: `f = () (a i64) {
    a = 1
}
g = (c bool) {
    c -> {
        f()
    }
}
`,
			want: 1,
		},
		{
			name: "method with result",
			src: `box = struct {
    v i64
}
box.get = () (r i64) {
    r = 1
}
f = (b box) {
    b.get()
}
`,
			want: 1,
		},
		{
			name: "method without result",
			src: `box = struct {
    v i64
}
box.clear = () {
}
f = (b box) {
    b.clear()
}
`,
			want: 0,
		},
		{
			name: "method with result assigned",
			src: `box = struct {
    v i64
}
box.get = () (r i64) {
    r = 1
}
f = (b box) {
    x = b.get()
    print(x)
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog := mustParse(t, tc.src)
			got := ValidateDiscardedCallResult(prog)
			if len(got) != tc.want {
				t.Fatalf("got %d diagnostic(s), want %d: %+v", len(got), tc.want, got)
			}
			for _, r := range got {
				if r.TraceID != DiscardedCallResultTraceID {
					t.Errorf("TraceID = %q, want %q", r.TraceID, DiscardedCallResultTraceID)
				}
				if !strings.Contains(r.Message, "`_ = ") || !strings.Contains(r.Message, "`?=`") {
					t.Errorf("message should mention both `_ =` and `?=`: %q", r.Message)
				}
			}
		})
	}
}

// 糖形態（SkipLowering）保留 `pr { ... }` / `co { ... }` / 函數字面量，走訪器
// 必須走進它們的體；降糖形態則要忽略 `pr` 展開合成的組尾義務呼叫
// （`ipc.child-reset` / `ipc.parent-drop`），兩軌都只報使用者寫的那一條 `f()`。
func TestDiscardedCallResultWalksSugarBodies(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "pr body",
			src: `f = () (a i64) {
    a = 1
}
g = () {
    awy {
        pr {
            f()
        }
    }
}
`,
			want: 1,
		},
		{
			name: "co block",
			src: `f = () (a i64) {
    a = 1
}
g = () {
    awy {
        co {
            f()
        }
    }
}
`,
			want: 1,
		},
		{
			name: "function literal body",
			src: `f = () (a i64) {
    a = 1
}
run = (cb any) {
    print(cb)
}
g = () {
    run(() {
        f()
    })
}
`,
			want: 1,
		},
	}
	for _, tc := range cases {
		for _, skip := range []bool{false, true} {
			shape := "lowered"
			if skip {
				shape = "sugar"
			}
			t.Run(tc.name+"/"+shape, func(t *testing.T) {
				l := lexer.New(tc.src)
				p := parser.New(l)
				p.SkipLowering = skip
				prog := p.ParseProgram()
				if errs := p.Errors(); len(errs) > 0 {
					t.Fatalf("parse errors: %v", errs)
				}
				got := ValidateDiscardedCallResult(prog)
				if len(got) != tc.want {
					t.Fatalf("got %d diagnostic(s), want %d: %+v", len(got), tc.want, got)
				}
				for _, r := range got {
					if strings.Contains(r.Message, "ipc.") {
						t.Errorf("synthetic group-tail call reported: %q", r.Message)
					}
				}
			})
		}
	}
}

func TestDiscardedCallResultIsHint(t *testing.T) {
	prog := mustParse(t, `f = () (a i64) {
    a = 1
}
g = () {
    f()
}
`)
	lints := runLintDiscardedCallResult(prog, LintOptions{})
	if len(lints) != 1 {
		t.Fatalf("got %d lint(s), want 1: %+v", len(lints), lints)
	}
	if lints[0].Severity != LintHint {
		t.Errorf("severity = %s, want %s", lints[0].Severity, LintHint)
	}
	if lints[0].TraceID != DiscardedCallResultTraceID {
		t.Errorf("TraceID = %q, want %q", lints[0].TraceID, DiscardedCallResultTraceID)
	}
}

func TestDiscardedCallResultCarriesSourceFile(t *testing.T) {
	const file = "/abs/path/std/example.no"
	prog := mustParse(t, `f = () (a i64) {
    a = 1
}
g = () {
    f()
}
`)
	for _, stmt := range prog.Statements {
		prog.Sem.SetSourceFileOf(stmt, file)
	}
	got := ValidateDiscardedCallResult(prog)
	if len(got) != 1 {
		t.Fatalf("got %d diagnostic(s), want 1: %+v", len(got), got)
	}
	if got[0].File != file {
		t.Errorf("File = %q, want %q", got[0].File, file)
	}
}
