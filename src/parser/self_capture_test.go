package parser_test

import (
	"reflect"
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 方法体里的 `.field` / `.method()` 在 AST 上是 `self.<...>`（expr.go 的 DOT
// 分支），而 `self` 既不是局部变量、也不在 FuncVarTypes 里 —— 捕获集若只按
// 「局部名」收集，就会漏掉接收者，提升出来的 `__acN` / `__coN` 里 `self` 无
// 绑定，MIR 一路滑到 `[m1rcg000] NoVal`（父侧先写 `v i64 = .n` 能绕过，因为
// 那只是把字段读成局部变量，不需要 `self` 这个名字活到块里）。
//
// 两条形态各钉一次：`pr { ... }` 在 LowerSurface 里提升成 AST 函数，`co { ... }`
// 在 H0 里提升成 HIR 函数 —— 两处的捕获收集是两份独立实现，改一个很容易忘另
// 一个。
const selfCaptureSrc = `box {
    n i64
}

box.show = () {
    awy {
        pr {
            print(.n)
        }
        co {
            print(.n)
        }
    }
}
`

func TestProcessBlockCapturesReceiver(t *testing.T) {
	p := parser.New(lexer.New(selfCaptureSrc))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	var lifted *parser.FunctionDefinition
	for _, st := range prog.Statements {
		if fd, ok := st.(*parser.FunctionDefinition); ok && fd.Name == "__ac0" {
			lifted = fd
		}
	}
	if lifted == nil {
		t.Fatal("no __ac0 lifted function")
	}
	if len(lifted.Parameters) != 1 {
		t.Fatalf("__ac0 has %d parameters, want 1 (the receiver)", len(lifted.Parameters))
	}
	got := lifted.Parameters[0]
	if got.Name != "self" || got.Type == nil || got.Type.String() != "box" {
		t.Fatalf("__ac0 parameter = %v %v, want self box", got.Name, got.Type)
	}

	// 调用点必须传父侧的 `self`。名字对不上（或漏传）时 MIR 把查不到的标识符
	// 当 NoVal 跳过，子进程里读到的是垃圾值而不是编译错误。
	// 这条调用在**子进程分支**里（`pid == 0 -> { ... __ac0(self) ... }`），
	// 不是组的直接子语句，所以要递归找。
	group := awaitGroupOf(t, prog, "box.show")
	if group == nil {
		t.Fatal("no awy group in box.show")
	}
	calls := callsNamed(reflect.ValueOf(group.Statements), "__ac0")
	if len(calls) != 1 {
		t.Fatalf("got %d __ac0 calls, want 1", len(calls))
	}
	call := calls[0]
	if len(call.Arguments) != 1 {
		t.Fatalf("__ac0 call has %d arguments, want 1 (the receiver)", len(call.Arguments))
	}
	if id, ok := call.Arguments[0].(*parser.Identifier); !ok || id.Value != "self" {
		t.Fatalf("__ac0 argument = %v, want the receiver `self`", call.Arguments[0])
	}
}

func TestCoClosureCapturesReceiver(t *testing.T) {
	p := parser.New(lexer.New(selfCaptureSrc))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	pkg := parser.ASTToHIR(prog)

	fid := hir.NoID
	for _, id := range pkg.Top {
		if n := pkg.Node(id); n != nil && n.Kind == hir.KFuncDef && pkg.Str(n.S) == "__co0" {
			fid = id
			break
		}
	}
	if fid == hir.NoID {
		t.Fatal("no __co0 function in HIR")
	}
	var params []string
	for _, c := range pkg.Children(fid) {
		if cn := pkg.Node(c); cn != nil && cn.Kind == hir.KParam {
			params = append(params, pkg.Str(cn.S)+" "+pkg.Type(cn.Type))
		}
	}
	if len(params) != 1 || params[0] != "self box" {
		t.Fatalf("__co0 params = %v, want [self box]", params)
	}
}
