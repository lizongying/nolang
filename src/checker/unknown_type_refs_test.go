package checker

// unknown_type_refs_test.go — 「声明位上的型别名是否真的存在」这条新校验的双向钉死：
// 不存在的名字必须报（此前一路静默），而语言本身合法的写法（隐式泛型、类型模板、
// 模组级函式的合成接收者、内建名）一个都不许报 —— std 全库 0 deny 是硬指标。

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// parseSurface 只做 Surface 解析（不开降糖），与 vet 单档路径看到的是同一棵树。
func parseSurface(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	p.SkipLowering = true
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

func unknownTypeNames(t *testing.T, src string) []string {
	t.Helper()
	var names []string
	for _, r := range ValidateUnknownTypeRefs(parseSurface(t, src)) {
		if r.TraceID != UnknownTypeTraceID {
			t.Fatalf("unexpected trace id %q: %s", r.TraceID, r.Message)
		}
		names = append(names, r.Message)
	}
	return names
}

// TestUnknownTypeRefReported 未定义的型别名必须报 —— 此前 `x zz = 1` 编译通过、
// `no vet` 0 条，是这份校验存在的唯一理由。
func TestUnknownTypeRefReported(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"let", "x zz = 1\nprint(x)\n"},
		{"struct-field", "p {\n    d zz\n}\nq p\nprint(q.d)\n"},
		{"param", "f = (a zz) {\n}\n"},
		{"result", "f = () (r zz) {\n}\n"},
		{"array-elem", "f = (a [3]zz) {\n}\n"},
		{"chan-elem", "f = (c chan[zz]) {\n}\n"},
		{"union-rhs", "my = zz|i64\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := unknownTypeNames(t, c.src); len(got) != 1 {
				t.Fatalf("want exactly 1 unknown-type error, got %d: %v", len(got), got)
			}
		})
	}
}

// TestUnknownTypeRefAcceptsKnownNames 合法写法必须沉默。
func TestUnknownTypeRefAcceptsKnownNames(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"builtin", "x i64 = 1\nprint(x)\n"},
		{"builtin-layout", "v vec = vec.new()\nprint(v.len())\n"},
		{"struct", "p {\n    d i64\n}\nq p\nprint(q.d)\n"},
		{"alias", "my = i64\nx my = 1\nprint(x)\n"},
		{"union-alias", "num = i64|f64\nx num = 1\nprint(x)\n"},
		{"tag-enum", "e = ok(i64) | bad\nx e = ok(1)\nprint(x)\n"},
		{"iface", "s {\n    show()\n}\n"},
		{"chan", "c chan[i64] = with-cap(1)\nprint(c.len())\n"},
		{"map", "m [str]i64\nprint(m.len())\n"},
		// 单个小写字母 = 隐式型别参数（语言规则，不是宽松）。
		{"implicit-generic", "f = (v t) (r t) {\n    r = v\n}\n"},
		// 泛型结构体模板：字段里的 `v` 由 specializeGenericStruct 替换。
		{"struct-template", "h-tmpl {\n    vals []v\n    size i64\n}\nh h-tmpl\nprint(h.size)\n"},
		// 模组级函式（`md` 不是 struct）的合成接收者不是型别引用。
		{"module-function-self", "md.render = () (self) {\n}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := unknownTypeNames(t, c.src); len(got) != 0 {
				t.Fatalf("want no unknown-type error, got %v", got)
			}
		})
	}
}

// TestUnknownTypeRefSkipsArmBinding match 臂绑定的合成 let 把「臂模式名」写进
// Type 字段（`ok` / `err` / `nil`），那不是型别名。漏掉这个豁免时 std 的 dom.no
// 一处空指针解引用就带 8 条 nil 误报。
func TestUnknownTypeRefSkipsArmBinding(t *testing.T) {
	src := "f = (s []i64, i i64) (r i64) {\n" +
		"    r = s[i]: {\n" +
		"        ok -> it\n" +
		"\n" +
		"        -> 0\n" +
		"    }\n" +
		"}\n"
	if got := unknownTypeNames(t, src); len(got) != 0 {
		t.Fatalf("arm binding must not be read as a type reference, got %v", got)
	}
}
