package build

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// `awy { ... }: { arms }` 的 Body 裡藏著 `pr` 的組尾降糖
// (`__acworstN = task-group.wait-all(...)` + `eprint('... {__acworstN}')`)。
// 按需 std 載入的兩個 walker 若漏掉 *parser.BlockMatchStatement：
//   - task-group 本體不進 merged ⇒ ResolveModuleCalls 不敢攤平 wait-all；
//   - fmt/io/str/byte 不因 eprint 載入。
//
// 症狀是 MIR 報 `interp: unresolved format field __acworst0`。本測試直接釘住
// 引用掃描與 print 推斷，不依賴完整連結。
func TestAwaitBlockMatchStdModuleReachability(t *testing.T) {
	src := `out = 'init'
awy {
    pr {
        print('child')
    }
}: {
    err -> out = 'caught'

    -> _
}
print(out)
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	// LowerSurface 已把 pr 展開到 BlockMatchStatement.Body 的 Statements 尾巴，
	// 並在模組末尾追加提升出來的子進程函式 `__acN`。
	var bm *parser.BlockMatchStatement
	for _, s := range prog.Statements {
		if candidate, ok := s.(*parser.BlockMatchStatement); ok {
			bm = candidate
			break
		}
	}
	if bm == nil {
		t.Fatal("no *parser.BlockMatchStatement after lowering")
	}
	if bm.Body == nil || !bm.Body.IsAwaitGroup {
		t.Fatal("block-match Body lost IsAwaitGroup after lowering")
	}

	tr := NewTranspiler(nil)
	refs := tr.collectReferencedStdModules(prog)
	if !refs["task-group"] {
		t.Errorf("task-group not auto-loaded from pr inside awy block match; refs=%v", refs)
	}
	if !tr.programUsesPrint(prog) {
		t.Error("programUsesPrint missed print/eprint inside awy block match")
	}
}

// 端到端裝配：先前這份程式在 MIR 報 `interp: unresolved format field
// __acworst0`（task-group.wait-all 未被攤平）；能生成非空 IR 即守住修復。
func TestCompileAwaitBlockMatchWithPr(t *testing.T) {
	src := `out = 'init'
awy {
    pr {
        print('child')
    }
}: {
    err -> out = 'caught'

    -> _
}
print(out)
`
	ir := compileWith(t, src, "main.no")
	if ir == "" {
		t.Fatal("empty LLVM IR")
	}
}
