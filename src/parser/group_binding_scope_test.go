package parser_test

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// P6（设计文档 §6「逃逸与作用域」）：`awy` 组里 `ac h` 的 h 在降糖期做 alpha
// 重命名成 `__ag<N>_<原名>`，并把**组内**引用一起改写；组外那个名字保持原样
// —— 于是组外引用变成「未定义标识符」。
//
// `co <name>` 自 2026-12-09 起**不参与**这套重命名：它的名字是组外的
// `X = coroutine(...)` 绑定（策略来源），不是组内句柄名。改掉它会让配置折叠
// 对不上名字，也会把组外变量的引用改坏。
//
// 这里钉的是机制本身，不是诊断：诊断（`'h' is not defined`）由 checker 出，
// 见 src/checker/group_binding_escape_test.go。分成两层是因为它们守的是两件
// 不同的事 —— 前者「组内还认不认这个名字」，后者「组外还认不认」。
func TestGroupBindingsAreRenamedInsideOnly(t *testing.T) {
	src := `#{actor}
ctr {
    n i64
}

J = coroutine({ timeout: 0 })

t = () {
    awy {
        ac h {
            it.meta = ctr{
                n: 0
            }
        }
        co {
        }
        u = h
    }
    k = h
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	body := funcBody(t, prog, "t")
	group := awaitGroup(t, body)

	// ① 组内 spawn 的绑定名已重命名。
	var acName, coName string
	for _, st := range group.Statements {
		if let, ok := st.(*parser.LetStatement); ok && let.Value != nil {
			if call, ok := let.Value.(*parser.CallExpression); ok {
				if dot, ok := call.Function.(*parser.DotExpression); ok && dot.Property == "spawn" {
					acName = let.Name.Value
				}
			}
		}
		if es, ok := st.(*parser.ExpressionStatement); ok {
			if co, ok := es.Expression.(*parser.CoExpression); ok && co.Name != nil {
				coName = co.Name.Value
			}
		}
	}
	if !strings.HasPrefix(acName, "__ag") || !strings.HasSuffix(acName, "_h") {
		t.Fatalf("ac spawn target = %q, want __ag<N>_h", acName)
	}
	// 具名 `co <name>` 语法暂时禁用，组内只能写匿名形态，因此这里没有名字。
	// （内部仍保留 Name 字段与折叠逻辑，只是用户不可见。）
	if coName != "" {
		t.Fatalf("anonymous co name = %q, want empty (named co syntax is disabled)", coName)
	}

	// ② 组内引用同一个名字 —— 已改成新名。
	inner := lastLetIdent(t, group.Statements, "u")
	if inner != acName {
		t.Fatalf("in-group reference 'u = h' = %q, want %q (rewritten)", inner, acName)
	}

	// ③ 组外引用保持原样 —— 正是「组外不可见」的落点。
	outer := lastLetIdent(t, body.Statements, "k")
	if outer != "h" {
		t.Fatalf("out-of-group reference 'k = h' = %q, want bare 'h' (must NOT be rewritten)", outer)
	}
}

// 嵌套组各拿一个前缀：同一名字在两个组里互不相干，不能一个名字被包两层。
func TestNestedGroupsGetDistinctPrefixes(t *testing.T) {
	src := `#{actor}
ctr {
    n i64
}

t = () {
    awy {
        ac h {
            it.meta = ctr{
                n: 0
            }
        }
        awy {
            ac h {
                it.meta = ctr{
                    n: 1
                }
            }
        }
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	body := funcBody(t, prog, "t")
	outer := awaitGroup(t, body)
	var names []string
	for _, st := range outer.Statements {
		if let, ok := st.(*parser.LetStatement); ok && let.Value != nil {
			if call, ok := let.Value.(*parser.CallExpression); ok {
				if dot, ok := call.Function.(*parser.DotExpression); ok && dot.Property == "spawn" {
					names = append(names, let.Name.Value)
				}
			}
		}
		if bs, ok := st.(*parser.BlockStatement); ok && bs.IsAwaitGroup {
			for _, inner := range bs.Statements {
				if let, ok := inner.(*parser.LetStatement); ok && let.Value != nil {
					if call, ok := let.Value.(*parser.CallExpression); ok {
						if dot, ok := call.Function.(*parser.DotExpression); ok && dot.Property == "spawn" {
							names = append(names, let.Name.Value)
						}
					}
				}
			}
		}
	}
	if len(names) != 2 {
		t.Fatalf("got %d spawns, want 2: %v", len(names), names)
	}
	if names[0] == names[1] {
		t.Fatalf("nested groups share one name %q; second binding would shadow the first", names[0])
	}
	for _, n := range names {
		if strings.Count(n, "__ag") != 1 {
			t.Fatalf("name %q carries more than one rename prefix", n)
		}
	}
}

// 组内如果**自己另声明**了同名局部变量，那个块里的引用不能被改名 ——
// 否则改的是另一个变量（张冠李戴）。
func TestInnerBlockShadowingStopsRename(t *testing.T) {
	src := `#{actor}
ctr {
    n i64
}

t = () {
    awy {
        ac h {
            it.meta = ctr{
                n: 0
            }
        }
        flag bool = true
        flag: {
            true -> {
                h i64 = 7
                z = h
            }

            -> {
            }
        }
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	body := funcBody(t, prog, "t")
	group := awaitGroup(t, body)

	var shadowed string
	for _, st := range group.Statements {
		es, ok := st.(*parser.ExpressionStatement)
		if !ok {
			continue
		}
		m, ok := es.Expression.(*parser.SurfaceMatch)
		if !ok {
			continue
		}
		for _, arm := range m.Arms {
			if arm.Body == nil {
				continue
			}
			for _, inner := range arm.Body.Statements {
				if let, ok := inner.(*parser.LetStatement); ok && let.Name != nil && let.Name.Value == "z" {
					if id, ok := let.Value.(*parser.Identifier); ok {
						shadowed = id.Value
					}
				}
			}
		}
	}
	if shadowed == "" {
		t.Fatal("did not find 'z = h' inside the shadowing block")
	}
	if shadowed != "h" {
		t.Fatalf("'z = h' inside a block that declares its own 'h' was rewritten to %q", shadowed)
	}
}

// ---- helpers ----

func funcBody(t *testing.T, prog *parser.Program, name string) *parser.BlockStatement {
	t.Helper()
	for _, st := range prog.Statements {
		if fd, ok := st.(*parser.FunctionDefinition); ok && fd.Name == name {
			if fd.Body == nil {
				t.Fatalf("function %s has no body", name)
			}
			return fd.Body
		}
	}
	t.Fatalf("no function %s", name)
	return nil
}

func awaitGroup(t *testing.T, body *parser.BlockStatement) *parser.BlockStatement {
	t.Helper()
	for _, st := range body.Statements {
		if bs, ok := st.(*parser.BlockStatement); ok && bs.IsAwaitGroup {
			return bs
		}
	}
	t.Fatal("no awy group")
	return nil
}

// lastLetIdent 找到目标名为 want 的 `want = <Identifier>` 形式，返回右值名字。
func lastLetIdent(t *testing.T, stmts []parser.Statement, want string) string {
	t.Helper()
	for _, st := range stmts {
		let, ok := st.(*parser.LetStatement)
		if !ok || let.Name == nil || let.Name.Value != want {
			continue
		}
		if id, ok := let.Value.(*parser.Identifier); ok {
			return id.Value
		}
	}
	t.Fatalf("no '%s = <identifier>' statement", want)
	return ""
}
