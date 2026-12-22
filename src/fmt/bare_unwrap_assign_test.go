package fmt

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// Bare `?= expr` (no target) must round-trip through the formatter with its
// leading `?= ` intact, and any annotation attached above it must survive.
func TestFormatBareUnwrapAssign(t *testing.T) {
	src := "f = (a []i64, i i64) (r ?i64) {\n" +
		"    ?= a[i]\n" +
		"    #{overflow=wrap}\n" +
		"    ?= r + 1\n" +
		"    r = 2\n" +
		"}\n"
	first := FormatFile(src)
	if !strings.Contains(first, "    ?= a[i]") {
		t.Fatalf("bare `?= a[i]` was not preserved:\n%s", first)
	}
	if !strings.Contains(first, "    ?= r + 1") {
		t.Fatalf("bare `?= r + 1` was not preserved:\n%s", first)
	}
	if !strings.Contains(first, "#{overflow=wrap}") {
		t.Fatalf("annotation on bare `?=` was dropped:\n%s", first)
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
