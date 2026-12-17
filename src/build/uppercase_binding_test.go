package build

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/parser"
)

// TestUppercaseBindingNeedsTopLevel 釘住語言規範：大寫（全局風格）名字只能是全局變量，
// 而全局變量必須在模組頂層定義。函式體內出現大寫綁定目標但同一模組頂層沒有宣告時，
// 必須報硬錯誤——否則它要麼是「其他函式用不到的偽全局」，要麼與 std 同名全局碰撞
// （noleetcode r26：函式內 `E, _ = div-i(...)` 污染 std/math.E）。
func TestUppercaseBindingNeedsTopLevel(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantBad []string // 期望被診斷的名字
		clean   bool
	}{
		{
			"multi-assign target without top-level decl",
			`div-i = (a i64, b i64) (out i64) {
    out = a / b
}
p = () {
    E, _ = div-i(4, 2)
}
p()
`,
			[]string{"E"}, false,
		},
		{
			"let target without top-level decl",
			`f = () {
    E = 2
}
f()
`,
			[]string{"E"}, false,
		},
		{
			"private global without top-level decl",
			`f = () {
    _BUF = 2
}
f()
`,
			[]string{"_BUF"}, false,
		},
		{
			"top-level decl makes function-body write legal",
			`E = 0
f = () {
    E = 2
}
f()
`,
			nil, true,
		},
		{
			"top-level private global makes function-body write legal",
			`_BUF = 0
f = () {
    _BUF = 2
}
f()
`,
			nil, true,
		},
		{
			"lowercase local is unrestricted",
			`f = () {
    x = 2
    y, z = pair()
}
f()
`,
			nil, true,
		},
		{
			"discard wildcard is unrestricted",
			`f = () {
    _, _ = pair()
}
f()
`,
			nil, true,
		},
		{
			"mixed-case name is left to the naming lint",
			`f = () {
    Buf = 2
}
f()
`,
			nil, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog := parseGlobalCase(t, tc.src)
			errs := checkUppercaseBindingsNeedTopLevel(prog)
			msg := strings.Join(errs, "\n")
			if tc.clean {
				if len(errs) != 0 {
					t.Fatalf("expected no violation, got: %s", msg)
				}
				return
			}
			if len(errs) == 0 {
				t.Fatal("expected a violation, got none")
			}
			for _, want := range tc.wantBad {
				if !strings.Contains(msg, want) {
					t.Errorf("diagnostic missing name %q: %s", want, msg)
				}
			}
			for _, phrase := range []string{"top level", "global"} {
				if !strings.Contains(msg, phrase) {
					t.Errorf("diagnostic missing %q guidance: %s", phrase, msg)
				}
			}
		})
	}
}

// TestUppercaseBindingOwnerIsolation 釘住「同一模組頂層」的口徑：模組 A 定義了全局 E，
// 不算模組 B 函式內裸 E 的頂層宣告（跨模組須用限定名 mod.E）。
func TestUppercaseBindingOwnerIsolation(t *testing.T) {
	main := parseGlobalCase(t, `print(b.get())
`)
	b := parseGlobalCase(t, `get = () (v i64) {
    E = 7
    v = E
}
`)
	// 模組 A 宣告全局 E；模組 B（含寫 E 的函式）沒有。
	a := parseGlobalCase(t, `E = 42
`)
	for _, stmt := range a.Statements {
		main.Sem.SetModuleOwnerOf(stmt, "moda")
		main.Statements = append(main.Statements, stmt)
	}
	for _, stmt := range b.Statements {
		main.Sem.SetModuleOwnerOf(stmt, "modb")
		main.Statements = append(main.Statements, stmt)
	}
	errs := checkUppercaseBindingsNeedTopLevel(main)
	msg := strings.Join(errs, "\n")
	if !strings.Contains(msg, "E") {
		t.Fatalf("expected cross-module bare E to be diagnosed, got: %s", msg)
	}
}

// TestUppercaseBindingSkipsSynthetic 釘住合成綁定豁免：編譯器注入的合成綁定
// （IsSynthetic）不得被誤診（降糖/單態化會產生大量此類名字）。`__` 前綴在
// lexer 就是 ILLEGAL，源碼寫不出來，故以 IsSynthetic 旗標覆蓋同一豁免路徑。
func TestUppercaseBindingSkipsSynthetic(t *testing.T) {
	prog := parseGlobalCase(t, `f = () {
    E = 2
}
f()
`)
	marked := false
	parser.WalkProgramNodes(prog, func(n parser.Node) {
		if ls, ok := n.(*parser.LetStatement); ok && ls.Name != nil && ls.Name.Value == "E" {
			ls.IsSynthetic = true
			marked = true
		}
	})
	if !marked {
		t.Fatal("could not locate the E binding to mark synthetic")
	}
	if errs := checkUppercaseBindingsNeedTopLevel(prog); len(errs) != 0 {
		t.Fatalf("synthetic binding was diagnosed: %v", errs)
	}
}
