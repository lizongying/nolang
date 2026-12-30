package checker

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func parseHierarchyProg(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

// 调用形态的层级约束：co f() 的 f 内部不得再 th / pr，th f() 的 f 内部不得再 pr。
// 诊断须带具体原因，不只是「只能在 awy 组内」。
func TestValidateSpawnHierarchyCallTarget(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		why  string
	}{
		{
			name: "co-target-th",
			src: `w = () {
}
f = () {
    awy {
        th w()
    }
}
g = () {
    awy {
        co f()
    }
}
`,
			code: "c0thnest",
			why:  "stall the cooperative scheduler",
		},
		{
			name: "co-target-pr",
			src: `w = () {
}
f = () {
    awy {
        pr w()
    }
}
g = () {
    awy {
        co f()
    }
}
`,
			code: "c0prnest",
			why:  "block the cooperative scheduler",
		},
		{
			name: "th-target-pr",
			src: `w = () {
}
f = () {
    awy {
        pr w()
    }
}
g = () {
    awy {
        th f()
    }
}
`,
			code: "thprnest",
			why:  "multithreaded process",
		},
		{
			// 方法调用形态经 byBase 索引解析到 Type.m 的函数体。
			name: "co-target-method-by-base",
			src: `w = () {
}
t.work = () {
    awy {
        th w()
    }
}
g = (obj t) {
    awy {
        co obj.work()
    }
}
`,
			code: "c0thnest",
			why:  "stall the cooperative scheduler",
		},
		{
			// 包装函数不能绕过：co f() -> f 调 g -> g 内起 th。
			name: "co-target-transitive-th",
			src: `w = () {
}
g = () {
    awy {
        th w()
    }
}
f = () {
    g()
}
t = () {
    awy {
        co f()
    }
}
`,
			code: "c0thnest",
			why:  "stall the cooperative scheduler",
		},
		{
			name: "co-target-transitive-pr",
			src: `w = () {
}
g = () {
    awy {
        pr w()
    }
}
f = () {
    g()
}
t = () {
    awy {
        co f()
    }
}
`,
			code: "c0prnest",
			why:  "block the cooperative scheduler",
		},
		{
			name: "th-target-transitive-pr",
			src: `w = () {
}
g = () {
    awy {
        pr w()
    }
}
f = () {
    g()
}
t = () {
    awy {
        th f()
    }
}
`,
			code: "thprnest",
			why:  "multithreaded process",
		},
		{
			// 递归链环保护：仍能命中链上的违例且不死循环。
			name: "th-target-recursive-pr",
			src: `w = () {
}
g = (n i64) {
    n > 0 -> g(n - 1)
    awy {
        pr w()
    }
}
t = () {
    awy {
        th g(2)
    }
}
`,
			code: "thprnest",
			why:  "multithreaded process",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			results := ValidateSpawnHierarchy(parseHierarchyProg(t, tc.src))
			if len(results) != 1 {
				t.Fatalf("ValidateSpawnHierarchy = %d results, want 1: %+v", len(results), results)
			}
			if results[0].TraceID != tc.code {
				t.Errorf("TraceID = %q, want %q", results[0].TraceID, tc.code)
			}
			if !strings.Contains(results[0].Message, tc.why) {
				t.Errorf("message %q does not explain %q", results[0].Message, tc.why)
			}
		})
	}
}

func TestValidateSpawnHierarchyAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "co-target-co",
			src: `w = () {
}
f = () {
    awy {
        co w()
    }
}
g = () {
    awy {
        co f()
    }
}
`,
		},
		{
			name: "th-target-th",
			src: `w = () {
}
f = () {
    awy {
        th w()
    }
}
g = () {
    awy {
        th f()
    }
}
`,
		},
		{
			name: "side-by-side",
			src: `w = () {
}
g = () {
    awy {
        co w()
        th w()
        pr w()
    }
}
`,
		},
		{
			// 传递闭包里出现同层或更轻的 spawn 是合法的。
			name: "transitive-co-under-co",
			src: `w = () {
}
g = () {
    awy {
        co w()
    }
}
f = () {
    g()
}
t = () {
    awy {
        co f()
    }
}
`,
		},
		{
			// 纯递归链无违例：闭包不死循环、不误报。
			name: "recursive-clean-chain",
			src: `g = (n i64) {
    n > 0 -> g(n - 1)
}
t = () {
    awy {
        co g(2)
    }
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidateSpawnHierarchy(parseHierarchyProg(t, tc.src)); len(got) != 0 {
				t.Fatalf("want zero diagnostics, got: %+v", got)
			}
		})
	}
}
