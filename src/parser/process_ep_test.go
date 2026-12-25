package parser_test

// process_ep_test.go — `pr` 展开后的 AST 形状断言（实参预求值 / keep 与 drop
// 分离 / last-handover / fork 失败分支 / 子进程 __raw-exit）。

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func parsePrProgram(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

// dotCalls 在 AST 里递归找 `recv.prop(...)` 形态的调用。
func dotCalls(v reflect.Value, prop string) []*parser.CallExpression {
	var out []*parser.CallExpression
	seen := map[*parser.CallExpression]bool{}
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		if n, ok := v.Interface().(*parser.CallExpression); ok && n != nil {
			if !seen[n] {
				seen[n] = true
				if d, ok := n.Function.(*parser.DotExpression); ok && d != nil && d.Property == prop {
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

// armOfMatch 在组内找满足 cond(pid, op) 的 SurfaceMatch 臂体。
func armOfMatch(t *testing.T, group *parser.BlockStatement, pid, op string) *parser.BlockStatement {
	t.Helper()
	for _, st := range group.Statements {
		es, ok := st.(*parser.ExpressionStatement)
		if !ok {
			continue
		}
		sm, ok := es.Expression.(*parser.SurfaceMatch)
		if !ok {
			continue
		}
		for _, arm := range sm.Arms {
			cond, ok := arm.Condition.(*parser.InfixExpression)
			if !ok || cond.Operator != op {
				continue
			}
			if id, ok := cond.Left.(*parser.Identifier); ok && id.Value == pid {
				return arm.Body
			}
		}
	}
	return nil
}

// 同一组内把同一个 b 交给两条 pr：只有最后一次交接的 pr 才在父侧 parent-drop。
func TestProcessLastHandoverDropsOnce(t *testing.T) {
	src := `w = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr w(b)
        pr w(b)
    }
}
`
	prog := parsePrProgram(t, src)
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	var drops []string
	var forkPids []string
	for _, st := range group.Statements {
		let, ok := st.(*parser.LetStatement)
		if !ok || let.Name == nil {
			continue
		}
		if strings.HasPrefix(let.Name.Value, "__acdrop") {
			drops = append(drops, let.Name.Value)
		}
		if call, ok := let.Value.(*parser.CallExpression); ok {
			if d, ok := call.Function.(*parser.DotExpression); ok && d.Property == "process-fork" {
				forkPids = append(forkPids, let.Name.Value)
			}
		}
	}
	if len(forkPids) != 2 {
		t.Fatalf("forks = %v, want 2", forkPids)
	}
	if len(drops) != 1 || drops[0] != "__acdrop0_1" {
		t.Fatalf("drop tables = %v, want only __acdrop0_1 (last handover)", drops)
	}
	if n := len(dotCalls(reflect.ValueOf(group.Statements), "parent-drop")); n != 1 {
		t.Fatalf("parent-drop calls = %d, want 1", n)
	}
	// 第一条 pr 的父侧分支里不得有 parent-drop；第二条必须有。
	first := armOfMatch(t, group, forkPids[0], ">")
	if first == nil {
		t.Fatal("first pr has no pid > 0 arm")
	}
	if n := len(dotCalls(reflect.ValueOf(first.Statements), "parent-drop")); n != 0 {
		t.Fatalf("first handover must defer parent-drop, got %d", n)
	}
	second := armOfMatch(t, group, forkPids[1], ">")
	if second == nil {
		t.Fatal("second pr has no pid > 0 arm")
	}
	if n := len(dotCalls(reflect.ValueOf(second.Statements), "parent-drop")); n != 1 {
		t.Fatalf("last handover parent-drop calls = %d, want 1", n)
	}
	// 第二条 pr 之后有裸重绑，旧 b 与新的 b 各交一次：两条都 drop。
	rebindSrc := `w = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr w(b)
        b, c = ipc.pair()
        pr w(b)
    }
}
`
	rebindProg := parsePrProgram(t, rebindSrc)
	rebindGroup := awaitGroupOf(t, rebindProg, "t")
	if rebindGroup == nil {
		t.Fatal("no awy group in t (rebind)")
	}
	if n := len(dotCalls(reflect.ValueOf(rebindGroup.Statements), "parent-drop")); n != 2 {
		t.Fatalf("rebind between handovers: parent-drop calls = %d, want 2", n)
	}
}

// 调用形态实参在 fork 之前由父侧预求值到 __acargG_K_i，子进程调用拿临时变量。
func TestProcessCallArgsPreEvaluatedInParent(t *testing.T) {
	src := `w = (x i64) {
}
next = () (n i64) {
    n = 1
}
t = () {
    awy {
        pr w(next())
    }
}
`
	prog := parsePrProgram(t, src)
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	argIdx, forkIdx := -1, -1
	var pid string
	for i, st := range group.Statements {
		let, ok := st.(*parser.LetStatement)
		if !ok || let.Name == nil {
			continue
		}
		if let.Name.Value == "__acarg0_0_0" {
			argIdx = i
			if _, ok := let.Value.(*parser.CallExpression); !ok {
				t.Fatalf("__acarg0_0_0 value = %T, want the original call", let.Value)
			}
		}
		if call, ok := let.Value.(*parser.CallExpression); ok {
			if d, ok := call.Function.(*parser.DotExpression); ok && d.Property == "process-fork" {
				forkIdx = i
				pid = let.Name.Value
			}
		}
	}
	if argIdx < 0 || forkIdx < 0 {
		t.Fatalf("arg let idx=%d fork idx=%d", argIdx, forkIdx)
	}
	if argIdx > forkIdx {
		t.Fatalf("arg pre-eval (idx %d) must precede fork (idx %d)", argIdx, forkIdx)
	}
	child := armOfMatch(t, group, pid, "==")
	if child == nil || len(child.Statements) == 0 {
		t.Fatal("no child branch")
	}
	last := child.Statements[len(child.Statements)-1].(*parser.ExpressionStatement)
	raw, ok := last.Expression.(*parser.CallExpression)
	if !ok {
		t.Fatalf("last child stmt = %T, want __raw-exit(0)", last.Expression)
	}
	if id, ok := raw.Function.(*parser.Identifier); !ok || id.Value != "__raw-exit" {
		t.Fatalf("last child call = %v, want __raw-exit", raw.Function)
	}
	callStmt := child.Statements[len(child.Statements)-2].(*parser.ExpressionStatement)
	call, ok := callStmt.Expression.(*parser.CallExpression)
	if !ok || len(call.Arguments) != 1 {
		t.Fatalf("child body call = %T, want w(<temp>)", callStmt.Expression)
	}
	argId, ok := call.Arguments[0].(*parser.Identifier)
	if !ok || argId.Value != "__acarg0_0_0" {
		t.Fatalf("child call arg = %v, want __acarg0_0_0 (parent snapshot)", call.Arguments[0])
	}
	// 父侧 fork 失败分支必须在：pid < 0 臂里有一条 eprint。
	failArm := armOfMatch(t, group, pid, "<")
	if failArm == nil || len(failArm.Statements) != 1 {
		t.Fatalf("pid < 0 arm = %v, want one eprint", failArm)
	}
	failCall, ok := failArm.Statements[0].(*parser.ExpressionStatement).Expression.(*parser.CallExpression)
	if !ok {
		t.Fatalf("pid < 0 body = %T, want eprint call", failArm.Statements[0])
	}
	if id, ok := failCall.Function.(*parser.Identifier); !ok || id.Value != "eprint" {
		t.Fatalf("pid < 0 callee = %v, want eprint", failCall.Function)
	}
}

// 非标识符的 ipc.ep 实参（h.e）：进 keep（子进程保留快照），但不进 drop
// （父侧仍持有自己的副本，不 parent-drop）。
func TestProcessFieldEpArgKeptNotDropped(t *testing.T) {
	src := `holder {
    e ipc.ep
}
w = (ep ipc.ep) {
}
t = (b ipc.ep) {
    h holder = holder{
        e: b
    }
    awy {
        pr w(h.e)
    }
}
`
	prog := parsePrProgram(t, src)
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	for _, st := range group.Statements {
		if let, ok := st.(*parser.LetStatement); ok && let.Name != nil && strings.HasPrefix(let.Name.Value, "__acdrop") {
			t.Fatalf("non-identifier ep arg must not build a drop table: %s", let.Name.Value)
		}
	}
	if n := len(dotCalls(reflect.ValueOf(group.Statements), "parent-drop")); n != 0 {
		t.Fatalf("parent-drop calls = %d, want 0", n)
	}
	pushes := dotCalls(reflect.ValueOf(group.Statements), "push")
	found := false
	for _, p := range pushes {
		d, ok := p.Function.(*parser.DotExpression)
		if !ok {
			continue
		}
		if recv, ok := d.Receiver.(*parser.Identifier); ok && recv.Value == "__ackeep0_0" {
			if len(p.Arguments) == 1 {
				if id, ok := p.Arguments[0].(*parser.Identifier); ok && id.Value == "__acarg0_0_0" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("keep table must push the pre-evaluated field ep temp; pushes = %v", pushes)
	}
}

// 块形态捕获 []ipc.ep：keep 里逐元素 push（不移动、不 drop）。
func TestProcessBlockSliceCaptureKeepsElements(t *testing.T) {
	src := `t = (eps []ipc.ep) {
    awy {
        pr {
            n = eps.len()
        }
    }
}
`
	prog := parsePrProgram(t, src)
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	if n := len(dotCalls(reflect.ValueOf(group.Statements), "parent-drop")); n != 0 {
		t.Fatalf("slice capture must not parent-drop, got %d", n)
	}
	pushes := dotCalls(reflect.ValueOf(group.Statements), "push")
	keepPush := false
	for _, p := range pushes {
		if d, ok := p.Function.(*parser.DotExpression); ok {
			if recv, ok := d.Receiver.(*parser.Identifier); ok && recv.Value == "__ackeep0_0" {
				keepPush = true
			}
		}
	}
	if !keepPush {
		t.Fatalf("slice capture must push elements into __ackeep0_0; pushes = %v", pushes)
	}
}

// 块形态捕获含 ipc.ep 字段的 struct：keep 里逐字段 push（不移动、不 drop）。
func TestProcessBlockStructCaptureKeepsEpFields(t *testing.T) {
	src := `holder {
    e ipc.ep
    n i64
}
t = (h holder) {
    awy {
        pr {
            n = h.n
        }
    }
}
`
	prog := parsePrProgram(t, src)
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	if n := len(dotCalls(reflect.ValueOf(group.Statements), "parent-drop")); n != 0 {
		t.Fatalf("struct capture must not parent-drop, got %d", n)
	}
	pushes := dotCalls(reflect.ValueOf(group.Statements), "push")
	found := false
	for _, p := range pushes {
		d, ok := p.Function.(*parser.DotExpression)
		if !ok {
			continue
		}
		if recv, ok := d.Receiver.(*parser.Identifier); !ok || recv.Value != "__ackeep0_0" {
			continue
		}
		if len(p.Arguments) == 1 {
			if dot, ok := p.Arguments[0].(*parser.DotExpression); ok && dot.Property == "e" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("struct capture must push h.e into __ackeep0_0; pushes = %v", pushes)
	}
}
