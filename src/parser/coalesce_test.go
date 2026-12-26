package parser

import (
	"regexp"
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

var diagIDRe = regexp.MustCompile(`\[([0-9a-z]{8})\]`)

func coalesceErrorIDs(t *testing.T, src string) []string {
	t.Helper()
	p := New(lexer.New(src))
	p.ParseProgram()
	var ids []string
	for _, e := range p.Errors() {
		if m := diagIDRe.FindStringSubmatch(e); m != nil {
			ids = append(ids, m[1])
		} else {
			t.Fatalf("diagnostic without 8-char base36 id: %q", e)
		}
	}
	return ids
}

func hasErrorID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func countCoalesceNodes(prog *Program) int {
	n := 0
	walkNodes(prog, func(v interface{}) {
		if _, ok := v.(*CoalesceExpression); ok {
			n++
		}
	})
	return n
}

func countIdentifiersNamed(prog *Program, name string) int {
	n := 0
	walkNodes(prog, func(v interface{}) {
		if id, ok := v.(*Identifier); ok && id.Value == name {
			n++
		}
	})
	return n
}

// fmt / LSP 走 SkipLowering 保留糖节点；编译路径在 ParseProgram 内展开为
// 核心 AST 前置语句，H0 不再见到 CoalesceExpression。
func TestCoalesceSugarPreservedAndExpanded(t *testing.T) {
	src := `f = (d i64) (r ?i64) {
    r = ok(d)
}
g = (d i64) (r ?i64) {
    a ?= f(d) ? 0
    r = ok(a)
}
h = (d i64) (r i64) {
    a = f(d) ?? 0
    r = a
}
`
	sugar := New(lexer.New(src))
	sugar.SkipLowering = true
	sprog := sugar.ParseProgram()
	if errs := sugar.Errors(); len(errs) > 0 {
		t.Fatalf("sugar parse errors: %v", errs)
	}
	if got := countCoalesceNodes(sprog); got != 2 {
		t.Fatalf("SkipLowering coalesce nodes = %d, want 2", got)
	}

	compiled := New(lexer.New(src))
	prog := compiled.ParseProgram()
	if errs := compiled.Errors(); len(errs) > 0 {
		t.Fatalf("compiled parse errors: %v", errs)
	}
	if got := countCoalesceNodes(prog); got != 0 {
		t.Fatalf("compiled coalesce nodes = %d, want 0", got)
	}
	if countIdentifiersNamed(prog, "__co_1") == 0 ||
		countIdentifiersNamed(prog, "__co_out_1") == 0 ||
		countIdentifiersNamed(prog, "__co_2") == 0 ||
		countIdentifiersNamed(prog, "__co_out_2") == 0 {
		t.Fatal("expanded synthetic bindings __co_N / __co_out_N missing")
	}
}

// `?` 与三元 `? :` 同字形；嵌套括号里的三元不能被误判为 nil 兜底。
func TestCoalesceTernaryDisambiguation(t *testing.T) {
	src := `f = (d i64) (r ?i64) {
    r = ok(d)
}
pick = (a i64, b i64, c i64, x i64, y i64, z i64, w i64) (r i64) {
    r = a ? (b ? (c ? x : y) : z) : w
}
use-coalesce = (d i64) (r i64) {
    a = f(d) ? 0
    b = f(d) ?? 0
    r = a + b
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	if got := countCoalesceNodes(prog); got != 0 {
		t.Fatalf("compiled coalesce nodes = %d, want 0", got)
	}
	sp := New(lexer.New(src))
	sp.SkipLowering = true
	sprog := sp.ParseProgram()
	if got := countCoalesceNodes(sprog); got != 2 {
		t.Fatalf("sugar coalesce nodes = %d, want 2", got)
	}
}

func TestCoalesceDiagnostics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "nested question",
			src:  "f = (d i64) (r ?i64) { r = ok(d) }\ng = () { a = f(1) ? 0 ? 1 }",
			want: "c0nlc001",
		},
		{
			name: "nested question-question",
			src:  "f = (d i64) (r ?i64) { r = ok(d) }\ng = () { a = (f(1) ? 0) ?? 1 }",
			want: "c0nlc001",
		},
		{
			name: "unwrap assign with ??",
			src:  "f = (d i64) (r ?i64) { r = ok(d) }\ng = (d i64) (r ?i64) { a ?= f(d) ?? 0\n r = ok(a) }",
			want: "c0nlc002",
		},
		{
			name: "non-option left",
			src:  "g = () { a = 5 ? 0 }",
			want: "c0nlc003",
		},
		{
			name: "option fallback",
			src:  "f = (d i64) (r ?i64) { r = ok(d) }\ng = () { a = f(1) ? f(2) }",
			want: "c0nlc004",
		},
		{
			name: "option fallback for ??",
			src:  "f = (d i64) (r ?i64) { r = ok(d) }\ng = () { a = f(1) ?? f(2) }",
			want: "c0nlc004",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids := coalesceErrorIDs(t, tc.src)
			if !hasErrorID(ids, tc.want) {
				t.Fatalf("errors %v, want %s", ids, tc.want)
			}
			for _, id := range ids {
				if len(id) != 8 || strings.Trim(id, "0123456789abcdefghijklmnopqrstuvwxyz") != "" {
					t.Fatalf("diagnostic id %q is not 8-char base36", id)
				}
			}
		})
	}
}

// 合成 `__co_out_N` 必须登记在 FuncVarTypes，否则 `?=` 降糖无法推导出
// `?T`，ok 臂的 `it` 解包会被静默丢弃（实测 g(2) 返回 ok(0)）。
func TestCoalesceRegistersSyntheticTypes(t *testing.T) {
	src := `f = (d i64) (r ?i64) { r = ok(d) }
g = (d i64) (r ?i64) {
    a ?= f(d) ? 0
    r = ok(a)
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	vars := prog.Sem.FuncVarTypes["g"]
	if vars == nil {
		t.Fatal("FuncVarTypes[g] is empty")
	}
	co1 := vars["__co_1"]
	out1 := vars["__co_out_1"]
	if co1 == nil || co1.Raw() != "?i64" || out1 == nil || out1.Raw() != "?i64" {
		t.Fatalf("synthetic types = __co_1:%v __co_out_1:%v, want ?i64/?i64", co1, out1)
	}
}
