package parser_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// coroutine 配置可以写在顶层，也可以写在 `awy` 组内（此时是组内局部绑定，
// 名字可以小写）。折叠必须**就近解析**：同组有同名配置就用同组的，没有
// 再回退顶层。两个组各写一个同名 `feed` 时，旧实现的一张全局
// map[string]config 会让后者覆盖前者，从而悄悄串台 —— 这条测试就是钉它。
func TestCoroutineConfigUsesNearestScope(t *testing.T) {
	src := `TOP = coroutine({ timeout: 100 })

work = () {
}

f = () {
    awy {
        feed = coroutine({ timeout: 500 })
        co feed work()
    }
}

g = () {
    awy {
        feed = coroutine({ timeout: 700 })
        co feed work()
    }
}

h = () {
    awy {
        co TOP work()
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	// 具名 `co` 的语法已禁用（c0nm1a1a），但 AST 与折叠逻辑保留；
	// 这里只容忍这一条诊断，其余解析错误仍必须为零。
	if errs := p.Errors(); len(errs) > 0 {
		for _, e := range errs {
			if !strings.Contains(e, "c0nm1a1a") {
				t.Fatalf("parse errors: %v", errs)
			}
		}
	}

	type coCfg struct {
		name string
		ms   int64
	}
	var got []coCfg
	parser.WalkProgramNodes(prog, func(n parser.Node) {
		if co, ok := n.(*parser.CoExpression); ok && co.Name != nil {
			got = append(got, coCfg{name: co.Name.Value, ms: co.TimeoutMs})
		}
	})
	want := []coCfg{{"feed", 500}, {"feed", 700}, {"TOP", 100}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("folded configs = %v, want %v", got, want)
	}
}

// 声明写在 `co` 之后也要生效：Nolang 不要求先声明后使用，所以折叠必须在
// 整层语句收集完之后才给 CoExpression 打标记。
func TestCoroutineConfigDeclaredAfterUse(t *testing.T) {
	src := `work = () {
}

f = () {
    awy {
        co feed work()
        feed = coroutine({ timeout: 900 })
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	// 具名 `co` 的语法已禁用（c0nm1a1a），但 AST 与折叠逻辑保留；
	// 这里只容忍这一条诊断，其余解析错误仍必须为零。
	if errs := p.Errors(); len(errs) > 0 {
		for _, e := range errs {
			if !strings.Contains(e, "c0nm1a1a") {
				t.Fatalf("parse errors: %v", errs)
			}
		}
	}
	parser.WalkProgramNodes(prog, func(n parser.Node) {
		if co, ok := n.(*parser.CoExpression); ok && co.Name != nil {
			if co.TimeoutMs != 900 {
				t.Fatalf("timeout = %d, want 900 (declared after use)", co.TimeoutMs)
			}
		}
	})
}
