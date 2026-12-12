package build

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 單字母型別名（`p`）在本語言裡是二義的：parser 的 detectImplicitGeneric 把函式
// 簽名裡的任何單字母 a-z 都記成隱式泛型參數，而它看不到「同一份程式裡宣告了同名
// 型別」。下面幾條測試釘住消歧規則：**已宣告的型別名優先**。

func parseIGProbe(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.NewCached("probe.no", src))
	prog := p.ParseProgram()
	if prog == nil || len(p.Errors()) > 0 {
		t.Fatalf("parse failed: %v", p.Errors())
	}
	return prog
}

func findIGFunc(t *testing.T, prog *parser.Program, name string) *parser.FunctionDefinition {
	t.Helper()
	for _, s := range prog.Statements {
		if fd, ok := s.(*parser.FunctionDefinition); ok && fd.Name == name {
			return fd
		}
	}
	t.Fatalf("function %q not found", name)
	return nil
}

func findIGStruct(t *testing.T, prog *parser.Program, name string) *parser.StructDefinition {
	t.Helper()
	for _, s := range prog.Statements {
		if sd, ok := s.(*parser.StructDefinition); ok && sd.Name == name {
			return sd
		}
	}
	t.Fatalf("struct %q not found", name)
	return nil
}

func igGenericNames(fd *parser.FunctionDefinition) []string {
	var out []string
	for _, gp := range fd.GenericParams {
		if gp != nil {
			out = append(out, gp.Value)
		}
	}
	return out
}

// 定長陣列欄位（`[N]p`）不是模板變數的載體；這裡只借用 sliceTemplateVarName 的
// 判定入口，因此直接用裸露單字母欄位型別的最短形態。

func TestDropShadowedImplicitGenericInResultPosition(t *testing.T) {
	const src = `
p {
    x i64
}

mk = (n i64) (out p) {
    out = p { x: n }
}
`
	prog := parseIGProbe(t, src)
	fd := findIGFunc(t, prog, "mk")
	// 先钉住 parser 的既有行为：单字母结果型别确实被记成隐式泛型参数。
	// 没有这条断言，下面的断言在「parser 已经不再这么做」时会空洞地通过。
	if got := igGenericNames(fd); len(got) != 1 || got[0] != "p" {
		t.Fatalf("parser should register `p` as an implicit generic param on mk, got %v", got)
	}
	dropShadowedImplicitGenerics(prog)
	if got := igGenericNames(fd); len(got) != 0 {
		t.Errorf("`p` names a declared struct, so mk must not stay generic (that turns it into a "+
			"template that result-position inference can never instantiate, and the definition is "+
			"then dropped by the uninstantiated-generic filter -> `unknown callee mk`); got %v", got)
	}
}

// 反向保障：名字**没有**被宣告成型别时，单字母仍是隐式泛型参数（泛型 std 依赖它）。
func TestUndelaredSingleLetterStaysImplicitGeneric(t *testing.T) {
	const src = `
ident = (a p) (out i64) {
    out = 0
}
`
	prog := parseIGProbe(t, src)
	fd := findIGFunc(t, prog, "ident")
	dropShadowedImplicitGenerics(prog)
	if got := igGenericNames(fd); len(got) != 1 || got[0] != "p" {
		t.Errorf("`p` is not declared anywhere, so it is still an implicit type parameter; got %v", got)
	}
}

// 边界：显式 `#{generic=[...]}` 声明的型别参数不受影响 —— 用户自己说的泛型优先。
func TestExplicitGenericParamSurvivesShadowing(t *testing.T) {
	const src = `
p {
    x i64
}

#{generic=[p]}
same = (a p) (out i64) {
    out = 0
}
`
	prog := parseIGProbe(t, src)
	fd := findIGFunc(t, prog, "same")
	dropShadowedImplicitGenerics(prog)
	if got := igGenericNames(fd); len(got) == 0 {
		t.Errorf("an EXPLICIT #{generic=[p]} must not be cleared by the shadowing rule; got %v", got)
	}
}

// 切片字段模板的判定必须用同一把尺子：`wrap3 { one p }` 的 `p` 是具体 struct，
// 不是型别变量；否则 wrap3 会被 removeSliceTemplates 整条删除（`unknown type`）。
func TestSliceTemplateVarNameIgnoresDeclaredType(t *testing.T) {
	const src = `
p {
    x i64
}

wrap3 {
    one p
}

stackbox {
    buf []t
}
`
	prog := parseIGProbe(t, src)
	declared := declaredTypeNamesOf(prog)
	if !declared["p"] || !declared["wrap3"] {
		t.Fatalf("declaredTypeNamesOf missed a struct: %v", declared)
	}
	if vn := sliceTemplateVarName(findIGStruct(t, prog, "wrap3"), declared); vn != "" {
		t.Errorf("wrap3 { one p } must NOT be classified as a slice template (p is a declared "+
			"struct); its uninstantiated template would be deleted and every reference to wrap3 "+
			"would report `unknown type 'wrap3'`. got varName=%q", vn)
	}
	// 反向保障：真正未宣告的单字母仍是型别变量，模板照旧成立。
	if vn := sliceTemplateVarName(findIGStruct(t, prog, "stackbox"), declared); vn != "t" {
		t.Errorf("stackbox { buf []t } should still be a slice template over `t`, got varName=%q", vn)
	}
}
