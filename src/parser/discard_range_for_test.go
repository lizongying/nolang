package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// `_ <- [lo..hi): { }` 是丟棄式遍歷：迴圈照跑，元素值不入作用域。
// UNDERSCORE 是獨立 token（不是 IDENT），從前 parseForStatement 只認 IDENT，
// 於是 `_ <- xs:` 先被誤當成普通表示式，最後報 `expected 'for', got UNDERSCORE`
// 與 `expected the channel name after '<-'`——明明是合法寫法卻編不過。
func TestDiscardRangeForParses(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "top-level interval",
			src: `acc = 0
_ <- [0..3): {
    acc = acc + 1
}
`,
		},
		{
			name: "inside function",
			src: `f = () () {
    acc = 0
    _ <- [0..3): {
        acc = acc + 1
    }
}
`,
		},
		{
			name: "labeled interval",
			src: `f = () () {
    acc = 0
    #1 _ <- [0..3): {
        acc = acc + 1
    }
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New(lexer.New(tc.src))
			prog := p.ParseProgram()
			if errs := p.Errors(); len(errs) > 0 {
				t.Fatalf("unexpected parse errors: %v", errs)
			}
			if prog == nil {
				t.Fatal("ParseProgram returned nil")
			}
			if found := collectDiscardForStmts(prog.Statements); found == 0 {
				t.Fatal("expected a ForStatement with IterRange.Variable == \"_\"")
			}
		})
	}
}

func collectDiscardForStmts(stmts []Statement) int {
	n := 0
	for _, s := range stmts {
		switch st := s.(type) {
		case *ForStatement:
			if st.IterRange != nil && st.IterRange.Variable == "_" {
				n++
			}
			if st.Body != nil {
				n += collectDiscardForStmts(st.Body.Statements)
			}
		case *FunctionDefinition:
			if st.Body != nil {
				n += collectDiscardForStmts(st.Body.Statements)
			}
		}
	}
	return n
}
