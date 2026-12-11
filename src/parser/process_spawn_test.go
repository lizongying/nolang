package parser_test

import (
	"reflect"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// `pr f(args)` / `pr { ... }` 在 LowerSurface 里展开成 fork 序列，形状见
// parser/lowering.go 的 expandProcessGroup：
//
//	__ackeepG_K []ipc.ep = with-cap(m)
//	__acpidG_K = process.process-fork()
//	__acpidG_K == 0 -> { ipc.child-reset(...); <call>; exit(0) }
//	ipc.parent-drop(...)
//	__acpidsG.push(__acpidG_K)
//	task-group.wait-all(__acpidsG)          ; 组尾
//
// 为什么用 Go 单测而不是 tests/*.no：这份断言要检查**降糖后的 AST**（内部
// 名字、调用链、插入位置）。`.no` 档只能跑运行期行为，看不到这些；而运行
// 期行为另有一份 `tests/pr-block.no` 端到端覆盖。
func TestProcessSpawnsLowerToFork(t *testing.T) {
	src := `w = (ep i64) {
}

t = () {
    awy {
        pr w(1)
        pr {
            x = 2
        }
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}

	// 组首必须是 pid 表：组尾的 wait-all 靠它拿到本组的全部 pid。
	if len(group.Statements) < 2 {
		t.Fatalf("group has %d statements, want the pid table + expansion", len(group.Statements))
	}
	first, ok := group.Statements[0].(*parser.LetStatement)
	if !ok {
		t.Fatalf("first group statement is %T, want *parser.LetStatement (the pid table)", group.Statements[0])
	}
	if first.Type == nil || first.Type.String() != "[]i64" {
		t.Fatalf("pid table type = %v, want []i64", first.Type)
	}

	// 每条 pr 展开出：keep 表 + fork + 子进程分支 + parent-drop + pid 登记。
	// 两条 pr ⇒ 两个 fork 调用。
	var forks []*parser.LetStatement
	for _, st := range group.Statements {
		let, ok := st.(*parser.LetStatement)
		if !ok {
			continue
		}
		call, ok := let.Value.(*parser.CallExpression)
		if !ok {
			continue
		}
		dot, ok := call.Function.(*parser.DotExpression)
		if ok && dot.Property == "process-fork" {
			forks = append(forks, let)
		}
	}
	if len(forks) != 2 {
		t.Fatalf("got %d process-fork calls, want 2 (one per pr form)", len(forks))
	}
	for i, f := range forks {
		if f.Name == nil || f.Name.Value == "" {
			t.Fatalf("fork %d has no pid binding", i)
		}
	}

	// 组尾是「接住 wait-all 的最坏退出码 + 非 0 汇报」一条对：实参必须是组首
	// 那张 pid 表（见 process_worst_report_test.go 对汇报臂的详细断言）。
	if len(group.Statements) < 2 {
		t.Fatalf("group has %d statements, want the tail pair", len(group.Statements))
	}
	let, ok := group.Statements[len(group.Statements)-2].(*parser.LetStatement)
	if !ok {
		t.Fatalf("second-to-last group statement is %T, want *parser.LetStatement (wait-all)", group.Statements[len(group.Statements)-2])
	}
	wait, ok := let.Value.(*parser.CallExpression)
	if !ok {
		t.Fatalf("group tail is not a call: %T", let.Value)
	}
	wdot, ok := wait.Function.(*parser.DotExpression)
	if !ok || wdot.Property != "wait-all" {
		t.Fatalf("group tail is not task-group.wait-all")
	}
	if len(wait.Arguments) != 1 {
		t.Fatalf("wait-all takes %d args, want 1", len(wait.Arguments))
	}
	if id, ok := wait.Arguments[0].(*parser.Identifier); !ok || id.Value != first.Name.Value {
		t.Fatalf("wait-all argument = %v, want the pid table %q", wait.Arguments[0], first.Name.Value)
	}

	// 块形态提升出来的顶层函数必须挂在模块末尾：块体在组里已经没有位置了。
	var lifted int
	for _, st := range prog.Statements {
		if fd, ok := st.(*parser.FunctionDefinition); ok && fd.Name == "__ac0" {
			lifted++
			if fd.Body == nil {
				t.Fatal("__ac0 has no body")
			}
		}
	}
	if lifted != 1 {
		t.Fatalf("got %d __ac0 definitions, want 1", lifted)
	}
}

// #{timeout} 必须挂在 `pr` 语句本身，且在降糖后变成子进程分支里的第一件事
// （在 child-reset 之后、执行体之前）。父侧不能写 deadline：fork 之后进程内存
// 已经分叉，只有子进程自己写下的 deadline 才会被它自己的 it.cancelled() 看到。
func TestProcessSpawnTimeoutAnnotation(t *testing.T) {
	t.Run("surface", func(t *testing.T) {
		src := `w = (ep i64) {
}

t = () {
    awy {
        #{timeout = 50}
        pr w(1)
        pr {
            x = 2
        } #{timeout = 70}
    }
}
`
		p := parser.New(lexer.New(src))
		p.SkipLowering = true
		prog := p.ParseProgram()
		if errs := p.Errors(); len(errs) > 0 {
			t.Fatalf("parse errors: %v", errs)
		}
		group := awaitGroupOf(t, prog, "t")
		if group == nil {
			t.Fatal("no awy group in t")
		}
		var got []int64
		for _, st := range group.Statements {
			if as, ok := st.(*parser.ProcessSpawnStatement); ok {
				got = append(got, as.TimeoutMs)
			}
		}
		if len(got) != 2 || got[0] != 50 || got[1] != 70 {
			t.Fatalf("pr TimeoutMs = %v, want [50 70]", got)
		}
	})

	t.Run("lowered", func(t *testing.T) {
		src := `w = (ep i64) {
}

t = () {
    awy {
        #{timeout = 50}
        pr w(1)
    }
}
`
		p := parser.New(lexer.New(src))
		prog := p.ParseProgram()
		if errs := p.Errors(); len(errs) > 0 {
			t.Fatalf("parse errors: %v", errs)
		}
		group := awaitGroupOf(t, prog, "t")
		if group == nil {
			t.Fatal("no awy group in t")
		}
		calls := callsNamed(reflect.ValueOf(group.Statements), "__set-current-timeout")
		if len(calls) != 1 {
			t.Fatalf("got %d __set-current-timeout calls, want 1", len(calls))
		}
		if len(calls[0].Arguments) != 1 {
			t.Fatalf("__set-current-timeout has %d args, want 1", len(calls[0].Arguments))
		}
		lit, ok := calls[0].Arguments[0].(*parser.IntegerLiteral)
		if !ok || lit.Value != 50 {
			t.Fatalf("__set-current-timeout arg = %#v, want 50", calls[0].Arguments[0])
		}
	})
}

// callsNamed 在 AST 里递归找裸调用 fn(args...)。测试只看降糖产物，不需要
// checker 的 builtin 解析表。
func callsNamed(v reflect.Value, name string) []*parser.CallExpression {
	var out []*parser.CallExpression
	seen := map[*parser.CallExpression]bool{}
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		if n, ok := v.Interface().(*parser.CallExpression); ok && n != nil {
			// 同一节点会经 CommentedNode / AST 侧表被反射到两次；按指针去重。
			if !seen[n] {
				seen[n] = true
				if id, ok := n.Function.(*parser.Identifier); ok && id.Value == name {
					out = append(out, n)
				}
			}
		}
		switch v.Kind() {
		case reflect.Interface, reflect.Pointer:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f)
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(v)
	return out
}

// awaitGroupOf 找到名为 name 的函数体里那个 `awy` 组。
func awaitGroupOf(t *testing.T, prog *parser.Program, name string) *parser.BlockStatement {
	t.Helper()
	var body *parser.BlockStatement
	for _, st := range prog.Statements {
		if fd, ok := st.(*parser.FunctionDefinition); ok && fd.Name == name {
			body = fd.Body
		}
	}
	if body == nil {
		t.Fatalf("no body for %s", name)
	}
	for _, st := range body.Statements {
		if bs, ok := st.(*parser.BlockStatement); ok && bs.IsAwaitGroup {
			return bs
		}
	}
	return nil
}
