package fmt

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// `?` / `??` 糖节点必须原样往返，不得被三元分支吞掉或被改写成 match。
func TestFormatCoalesceRoundTrip(t *testing.T) {
	src := `f = (d i64) (r ?i64) {
    r = ok(d)
}
g = (d i64) (r ?i64) {
    a ?= f(d) ? 0
    r = ok(a)
}
h = (d i64) (r i64) {
    a = f(d) ?? 0
    r = a
}
pick = (a i64, b i64, x i64, y i64, z i64) (r i64) {
    r = a ? (b ? x : y) : z
}
`
	first := FormatFile(src)
	for _, want := range []string{
		"    a ?= f(d) ? 0",
		"    a = f(d) ?? 0",
		"    r = a ? (b ? x : y) : z",
	} {
		if !strings.Contains(first, want) {
			t.Fatalf("formatted output missing %q:\n%s", want, first)
		}
	}
	if second := FormatFile(first); second != first {
		t.Fatalf("formatter not idempotent:\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
	p := parser.New(lexer.New(first))
	p.SkipLowering = true
	p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("formatted output no longer parses: %v\n--- output ---\n%s", errs, first)
	}
}
