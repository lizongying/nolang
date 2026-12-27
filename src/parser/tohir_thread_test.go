package parser

import (
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
)

// `th { x = f() }` 是线程内的一次普通局部赋值，不是 `co` 的结果回写糖：
// 它必须走 coClosure 提升 + FlagThreadCall，绝不进入 CoAssign 表或丢掉
// FlagThreadCall（否则 DesugarAsyncGroups 会把它当协程 spawn 处理）。
func TestThreadAssignBlockIsThreadCallNotCoAssign(t *testing.T) {
	src := `f = () (r i64) {
    r = 42
}

awy {
    th { x = f() }
    co { y = f() }
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	pkg := ASTToHIR(prog)
	if pkg == nil {
		t.Fatal("ASTToHIR returned nil")
	}
	if len(pkg.CoAssign) != 1 {
		t.Fatalf("CoAssign entries = %d, want 1 (only co assign-form; entries=%v)", len(pkg.CoAssign), pkg.CoAssign)
	}
	threadCalls := 0
	coAssignFlagged := 0
	for i := int32(0); i < int32(len(pkg.Nodes)); i++ {
		n := pkg.Node(i)
		if n == nil {
			continue
		}
		if n.Flags&hir.FlagThreadCall != 0 {
			threadCalls++
		}
		if _, ok := pkg.CoAssign[i]; ok && n.Flags&hir.FlagThreadCall != 0 {
			coAssignFlagged++
		}
	}
	if threadCalls == 0 {
		t.Errorf("FlagThreadCall nodes = 0, want at least 1 for the th spawn")
	}
	if coAssignFlagged != 0 {
		t.Errorf("CoAssign targets carrying FlagThreadCall = %d, want 0", coAssignFlagged)
	}
}
