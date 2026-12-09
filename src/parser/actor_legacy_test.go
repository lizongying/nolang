package parser_test

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 旧形态 `ac h = ctr{...}` / `ac ctr{...}` 保留为「默认配置」简写：只给状态，
// 其余选项全默认。它们必须在 ParseProgram 的默认路径上（lowering 已展开）变成
// 与配置块**完全相同**的 `actor.spawn(T{...})` 调用。
//
// 为什么用 Go 单测而不是 tests/*.no：`no fmt` 会把旧形态印成块形式（AST 里
// 两者是同一个节点），所以任何进语料的档都只留得下块形式。真正需要钉住的是
// 「旧写法仍然解析得动、降糖结果一致」，那正是这一层的职责。
func TestActorLegacyFormsLowerToSpawn(t *testing.T) {
	src := `#{actor}
ctr {
    n i64
}

t = () {
    awy {
        ac h = ctr{
            n: 0
        }
        ac ctr{
            n: 1
        }
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	// 找 t 的 body，再找里面的 awy 组。
	var body *parser.BlockStatement
	for _, st := range prog.Statements {
		if fd, ok := st.(*parser.FunctionDefinition); ok && fd.Name == "t" {
			body = fd.Body
		}
	}
	if body == nil {
		t.Fatal("no body for t")
	}
	var group *parser.BlockStatement
	for _, st := range body.Statements {
		if bs, ok := st.(*parser.BlockStatement); ok && bs.IsAwaitGroup {
			group = bs
		}
	}
	if group == nil {
		t.Fatal("no awy group in t")
	}

	var spawns []*parser.CallExpression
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
		if !ok || dot.Property != "spawn" {
			continue
		}
		spawns = append(spawns, call)
	}
	if len(spawns) != 2 {
		t.Fatalf("got %d spawn calls, want 2 (one per ac form)", len(spawns))
	}
	for i, call := range spawns {
		if len(call.Arguments) == 0 {
			t.Fatalf("spawn %d has no state argument", i)
		}
		lit, ok := call.Arguments[0].(*parser.StructLiteral)
		if !ok {
			t.Fatalf("spawn %d state is %T, want *parser.StructLiteral", i, call.Arguments[0])
		}
		if lit.Type != "ctr" {
			t.Fatalf("spawn %d state type = %q, want ctr", i, lit.Type)
		}
		// 旧形态没有 opts ⇒ 只有状态这一个实参。多出来就说明空 opts 被无谓地
		// 生成了一份（会改变 IR 形状，且让「默认配置」多一次结构体构造）。
		if len(call.Arguments) != 1 {
			t.Fatalf("spawn %d has %d args, want 1 (no opts for the default form)", i, len(call.Arguments))
		}
	}
}
