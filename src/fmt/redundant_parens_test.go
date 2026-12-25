package fmt

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// TestFormatDropsRedundantParens：`no fmt` 移除不影響分組的括號
// （GroupedExpression 是純語法），但必須保留優先序 / 詞法 / 語法上必要的括號。
func TestFormatDropsRedundantParens(t *testing.T) {
	src := `f = (s0 str, t1 str, a i64, b i64, c i64) {
    t1 = ((s0) - ("."))
    x = (a + b) * c
    y = a + (b * c)
    r = (a - b) - c
    s = a - (b - c)
    w = -(a + b)
    q = (a == b) && c
    v = (f()).x
    u = (5).to-str()
    z = a + (b)
}
`
	out, ok, errs := formatProgram(src)
	if !ok {
		t.Fatalf("format failed: %v", errs)
	}
	want := []string{
		"t1 = s0 - \".\"",
		"x = (a + b) * c",
		"y = a + b * c",
		"r = a - b - c",
		"s = a - (b - c)",
		"w = -(a + b)",
		"q = a == b && c",
		"v = f().x",
		"u = (5).to-str()",
		"z = a + b",
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("formatted output missing %q:\n%s", w, out)
		}
	}
	// 冪等且可重新解析。
	out2, ok, errs := formatProgram(out)
	if !ok || out2 != out {
		t.Fatalf("format not idempotent (ok=%v):\n--- 1 ---\n%s\n--- 2 ---\n%s", ok, out, out2)
	}
	p := parser.New(lexer.New(out))
	p.SkipLowering = true
	p.ParseProgram()
	if len(p.Errors()) > 0 {
		t.Fatalf("formatted output no longer parses: %v\n%s", p.Errors(), out)
	}
}

// TestFormatLoopConditionDropsInnerParens：循環條件外層括號由 formatter 自己
// 輸出，內層多餘括號仍要被剝掉（`((i < 10))` → `(i < 10)`）。
func TestFormatLoopConditionDropsInnerParens(t *testing.T) {
	src := `f = (i i64) {
    ((i < 10)) {
        i = i + 1
    }
}
`
	out, ok, errs := formatProgram(src)
	if !ok {
		t.Fatalf("format failed: %v", errs)
	}
	if !strings.Contains(out, "(i < 10) {") {
		t.Fatalf("loop condition parens not normalised:\n%s", out)
	}
}
