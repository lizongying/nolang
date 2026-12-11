package parser_test

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 组尾必须**接住** `wait-all` 的最坏退出码，非 0 就 `eprint` 一行
// （docs/design/nolang-ipc-task.md §4 / §7.3）。
//
// 这条曾经是「只发一条调用语句、返回值丢弃」：子进程崩了完全静默 —— 进程没起
// 或崩掉都看不出来，档还是绿的。反过来也不能让它判红：一次失败的 worker 不该
// 把整档拉黑，用户要看的是断言。所以钉两件事：一是 eprint 必须**在父侧**、
// 每组建一行；二是组尾本身不产生失败。
func TestGroupTailReportsWorstExit(t *testing.T) {
	src := "w = (v i64) {\n}\nt = () {\n    awy {\n        pr w(1)\n        pr w(2)\n    }\n}\n"
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	n := len(group.Statements)
	if n < 2 {
		t.Fatalf("group has %d statements, want the tail pair", n)
	}

	// ① 倒数第二条：__acworst0 = task-group.wait-all(__acpids0)
	let, ok := group.Statements[n-2].(*parser.LetStatement)
	if !ok || let.Name == nil || !strings.HasPrefix(let.Name.Value, "__acworst") {
		t.Fatalf("second-to-last statement = %T, want `__acworstN = ...`", group.Statements[n-2])
	}
	worst := let.Name.Value
	call, ok := let.Value.(*parser.CallExpression)
	if !ok {
		t.Fatalf("__acworst value = %T, want a call", let.Value)
	}
	dot, ok := call.Function.(*parser.DotExpression)
	if !ok || dot.Property != "wait-all" {
		t.Fatalf("__acworst value = %v, want task-group.wait-all(...)", call.Function)
	}
	if recv, ok := dot.Receiver.(*parser.Identifier); !ok || recv.Value != "task-group" {
		t.Fatalf("__acworst value receiver = %v, want task-group", dot.Receiver)
	}
	if len(call.Arguments) != 1 {
		t.Fatalf("wait-all takes %d args, want 1 (the pid table)", len(call.Arguments))
	}
	if id, ok := call.Arguments[0].(*parser.Identifier); !ok || !strings.HasPrefix(id.Value, "__acpids") {
		t.Fatalf("wait-all arg = %v, want the pid table", call.Arguments[0])
	}

	// ② 最后一条：`__acworst0 != 0 -> { eprint('... {__acworst0}') }`
	es, ok := group.Statements[n-1].(*parser.ExpressionStatement)
	if !ok {
		t.Fatalf("last statement = %T, want the report arm", group.Statements[n-1])
	}
	sm, ok := es.Expression.(*parser.SurfaceMatch)
	if !ok || len(sm.Arms) != 1 {
		t.Fatalf("last statement expression = %T, want a one-arm match", es.Expression)
	}
	arm := sm.Arms[0]
	cond, ok := arm.Condition.(*parser.InfixExpression)
	if !ok || cond.Operator != "!=" {
		t.Fatalf("report condition = %v, want `__acworstN != 0`", arm.Condition)
	}
	if id, ok := cond.Left.(*parser.Identifier); !ok || id.Value != worst {
		t.Fatalf("report condition left = %v, want %s", cond.Left, worst)
	}
	if lit, ok := cond.Right.(*parser.IntegerLiteral); !ok || lit.Value != 0 {
		t.Fatalf("report condition right = %v, want 0", cond.Right)
	}
	if arm.Body == nil || len(arm.Body.Statements) != 1 {
		t.Fatalf("report arm body = %v, want exactly one eprint", arm.Body)
	}
	body, ok := arm.Body.Statements[0].(*parser.ExpressionStatement)
	if !ok {
		t.Fatalf("report body statement = %T, want the eprint call", arm.Body.Statements[0])
	}
	ep, ok := body.Expression.(*parser.CallExpression)
	if !ok {
		t.Fatalf("report body expression = %T, want a call", body.Expression)
	}
	if fn, ok := ep.Function.(*parser.Identifier); !ok || fn.Value != "eprint" {
		t.Fatalf("report body callee = %v, want eprint", ep.Function)
	}
	if len(ep.Arguments) != 1 {
		t.Fatalf("eprint takes %d args, want 1", len(ep.Arguments))
	}
	msg, ok := ep.Arguments[0].(*parser.StringLiteral)
	if !ok {
		t.Fatalf("eprint arg = %T, want a string literal", ep.Arguments[0])
	}
	// 插值必须引用那个变量：否则打出来的是一句没有码的废话。
	if !strings.Contains(msg.Value, "{"+worst+"}") {
		t.Fatalf("eprint message %q must interpolate {%s}", msg.Value, worst)
	}
}

// 纯 `co` 组没有 `pr`，组尾不该凭空长出一条 wait-all / eprint：那会让每个
// 协程组都多一行无用语句，也会让「组尾顺序」的注释与实际产物不符。
func TestGroupTailReportOnlyForProcessGroups(t *testing.T) {
	src := "w = (v i64) {\n}\nt = () {\n    awy {\n        co w(1)\n    }\n}\n"
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	group := awaitGroupOf(t, prog, "t")
	if group == nil {
		t.Fatal("no awy group in t")
	}
	for _, st := range group.Statements {
		switch v := st.(type) {
		case *parser.LetStatement:
			if v.Name != nil && strings.HasPrefix(v.Name.Value, "__acworst") {
				t.Fatalf("co-only group must not report a process exit code, got %s", v.Name.Value)
			}
		case *parser.ExpressionStatement:
			if sm, ok := v.Expression.(*parser.SurfaceMatch); ok {
				for _, arm := range sm.Arms {
					if cond, ok := arm.Condition.(*parser.InfixExpression); ok {
						if id, ok := cond.Left.(*parser.Identifier); ok && strings.HasPrefix(id.Value, "__acworst") {
							t.Fatalf("co-only group must not carry the report arm")
						}
					}
				}
			}
		}
	}
}
