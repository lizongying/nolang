package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// TestMatchArmItAliasInference 釘住「match 臂內 `x = it` 自動推得載荷型別」。
//
// 臂內的 `it` 綁定是降糖階段才合成的，AST 上沒有顯式宣告可查；若純別名
// `i = it` 推不出型別，後續 `s + i` 就不是 ?T 算術，`??` 的合成 match 會退化
// 成素值比較、ok 臂永不命中（`s = s + i ?? s` 恆回退到 s，sum 永遠是 0）。
// 這正是 no fmt 移除冗餘標註 `i i64 = it` 後會踩到的坑。
func TestMatchArmItAliasInference(t *testing.T) {
	src := `f = (v ?i64) (s i64) {
    s = 0
    v: {
        ok -> {
            i = it
            s = s + i ?? s
        }

        -> {
        }
    }
    s = 0
}

print(f(5))
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		t.Fatalf("parse errors: %v", p.Errors())
	}
	p.LowerSurface(prog)
	if got := p.astLocalVarType("f", "i"); got != "i64" {
		t.Fatalf("`i = it`（ok 臂）應推斷為 i64，got %q", got)
	}
	if got := p.astLocalVarType("f", "s"); got != "i64" {
		t.Fatalf("`s` 應為 i64，got %q", got)
	}
	dump := dumpHIR(t, src)
	if !strings.Contains(dump, "let s=__co_1 t=?i64") {
		t.Fatalf("`s + i` 應推斷為 ?i64（i 已有型別）:\n%s", dump)
	}
}

// TestMatchArmItAliasInferenceErrArm 防呆：err/nil 哨兵臂不是 ok 載荷，不得把
// 主語的 option payload 型別套到 `x = it` 上。
func TestMatchArmItAliasInferenceErrArm(t *testing.T) {
	src := `f = (v ?i64) (r i64) {
    r = 0
    v: {
        ok -> r = it
        err -> {
            i = it
            r = 0
        }
        nil -> r = 0
    }
    r = 0
}

print(f(5))
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		t.Fatalf("parse errors: %v", p.Errors())
	}
	p.LowerSurface(prog)
	if got := p.astLocalVarType("f", "i"); got == "i64" {
		t.Fatalf("err 臂的 `i = it` 不得被當成 ok 載荷 i64")
	}
}
