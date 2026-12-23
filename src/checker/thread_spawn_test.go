package checker

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// `th` 与 `co` 一样只启动过程、不产生值，结果须走通道；被调函数声明了回传值
// 时由 ValidateCoSpawn 报 th 专用诊断 thretval（co 仍报 c0retval）。
func TestValidateCoSpawnThreadReturnValue(t *testing.T) {
	const src = `f = () (r i64) {
    r = 1
}

p = () {
}

g = () {
    awy {
        th f()
        co f()
        th p()
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	results := ValidateCoSpawn(prog)
	if len(results) != 2 {
		t.Fatalf("ValidateCoSpawn = %d results, want 2: %+v", len(results), results)
	}
	if results[0].TraceID != "thretval" {
		t.Errorf("first diagnostic ID = %q, want thretval", results[0].TraceID)
	}
	if results[1].TraceID != "c0retval" {
		t.Errorf("second diagnostic ID = %q, want c0retval", results[1].TraceID)
	}
}
