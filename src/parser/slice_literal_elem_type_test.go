package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// TestSliceLiteralIdentifierElemType 钉住未标注切片字面量从非字面量元素推断元素型别。
//
// `a, b = mk()` 的 b 具有具名结构型别，但 parseLetStatement 解析 `eps = [b, b]`
// 时该多值绑定的目标型别尚未登记（要到 lowerProgram 的
// registerMultiAssignTargetTypes 才齐备），于是默认推成 []i64，codegen 随后把
// `%box` 存进 i64 元素槽报 `[m1rcg000] index-store ...`。
func TestSliceLiteralIdentifierElemType(t *testing.T) {
	tests := []struct {
		name   string
		target string
		src    string
		want   string
	}{
		{
			name:   "multi-return-identifier",
			target: "eps",
			src: `box {
    n i64
}
mk = () (a box, b box) {
    a.n = 1
    b.n = 2
}
a1, b1 = mk()
a2, b2 = mk()
eps = [b1, b2]
`,
			want: "[]box",
		},
		{
			name:   "str-identifier",
			target: "ss",
			src: `s1 = 'hello'
s2 = 'world'
ss = [s1, s2]
`,
			want: "[]str",
		},
		{
			name:   "call-returning-struct",
			target: "xs",
			src: `box {
    n i64
}
mk = () (b box) {
    b.n = 1
}
xs = [mk()]
`,
			want: "[]box",
		},
		{
			name:   "dot-field-struct",
			target: "xs",
			src: `inner {
    n i64
}
outer {
    v inner
}
mk = () (o outer) {
    o.v.n = 1
}
o = mk()
xs = [o.v]
`,
			want: "[]inner",
		},
		{
			name:   "nested-literal-unchanged",
			target: "m",
			src: `m = [[1, 2], [3, 4]]
`,
			want: "[][]i64",
		},
		{
			name:   "hex-byte-literal-unchanged",
			target: "bs",
			src: `bs = [0x50, 0x4b]
`,
			want: "[]byte",
		},
		{
			name:   "explicit-annotation-unchanged",
			target: "xs",
			src: `box {
    n i64
}
mk = () (b box) {
    b.n = 1
}
b = mk()
xs []box = [b]
`,
			want: "[]box",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := lexer.New(tt.src)
			p := New(l)
			prog := p.ParseProgram()
			if len(p.Errors()) != 0 {
				t.Fatalf("parse errors: %v", p.Errors())
			}
			for _, st := range prog.Statements {
				ls, ok := st.(*LetStatement)
				if !ok || ls.Name == nil || ls.Name.Value != tt.target {
					continue
				}
				if got := typeString(ls.Type); got != tt.want {
					t.Errorf("%s type = %q, want %q", tt.target, got, tt.want)
				}
				if got, ok := prog.Sem.FuncVarType("", tt.target); !ok || got != tt.want {
					t.Errorf("sem %s type = %q (ok=%v), want %q", tt.target, got, ok, tt.want)
				}
				return
			}
			t.Fatalf("target declaration %q not found", tt.target)
		})
	}
}
