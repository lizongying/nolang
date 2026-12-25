package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// r45: `x ?= s[0].to-i64()` 的 option 來自鏈根索引，而 ok 臂呼叫的
// `char.to-i64()` 回傳 plain i64。舊版用 inferTypeFromCallExpr 推最外層回傳型別，
// 它會把 i64 濾成 ""，令 x 退回鏈根元素型別 char（結果槽仍是 char、print 出 'b'）。
func TestUnwrapAssignIndexChainPlainReturnType(t *testing.T) {
	src := `f = (s str) (out i64, e ?no) {
    x ?= s[0].to-i64()
    out = x
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	fd := prog.Statements[0].(*FunctionDefinition)
	uas := fd.Body.Statements[0].(*UnwrapAssignStatement)
	// 註冊 char.to-i64 的真實簽名（plain i64）。
	p.methodSignatures = map[string][]string{"char.to-i64": {"i64"}}
	p.curFuncName = fd.Name
	l := &lowerer{
		p:              p,
		visited:        map[uintptr]bool{},
		declaredLocals: map[string]bool{},
		curFuncDef:     fd,
		curFuncName:    fd.Name,
	}
	blk, ok := l.lowerUnwrapAssign(uas).(*BlockStatement)
	if !ok {
		t.Fatalf("lowerUnwrapAssign returned nil or non-block")
	}
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("lowering errors: %v", errs)
	}
	var lets []*LetStatement
	collectLets(blk.Statements, &lets)
	found := false
	for _, ls := range lets {
		if ls.Name != nil && ls.Name.Value == "x" {
			found = true
			if ls.Type == nil || typeString(ls.Type) != "i64" {
				t.Fatalf("x declared type = %v, want i64", ls.Type)
			}
		}
	}
	if !found {
		t.Fatal("no pre-declaration for x in lowered ?= block")
	}
	if got, ok2 := p.sem.FuncVarTypeRef(fd.Name, "x"); !ok2 || got.Raw() != "i64" {
		t.Fatalf("FuncVarType(f, x) = %v (ok=%v), want i64", got, ok2)
	}
}

// r46: `?=` 右側是已知回傳 plain 值的呼叫時，必須報 5l952ztl 提示改用 `=`，
// 而不是降糖成無型別 __unwrap_N 讓目標靜默得 0。
func TestUnwrapAssignRejectsKnownPlainCallReturn(t *testing.T) {
	src := `f = (s str) (out i64, e ?no) {
    c ?= s[0]
    w ?= c.to-i64()
    out = w
}
`
	p := New(lexer.New(src))
	p.SkipLowering = true
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	if prog.Sem == nil {
		prog.Sem = &SemanticContext{}
	}
	prog.Sem.ExternMethodSigs = map[string][]string{"char.to-i64": {"i64"}}
	ASTToHIR(prog)
	joined := strings.Join(prog.Errors, "\n")
	if !strings.Contains(joined, "`?=` RHS `w ?= c.to-i64()` is not an option — use `=` instead") {
		t.Fatalf("expected 5l952ztl diagnostic for plain call return with ?=, got: %q", joined)
	}
}

// r47: 純別名 `ct = num`（num 為 str 參數）須能經由 AST 回放解析出 str，
// 使 `ci3 ?= ct[t]` 降糖期間 __unwrap_N 拿到 ?char、ci3 拿到 char；
// 且降糖結束後不得把 ct 留在全域 idxLocalTypes（避免改動 `=` 索引既有語意）。
func TestUnwrapAssignStrAliasIndexType(t *testing.T) {
	src := `f = (num str) (out i64, e ?no) {
    ct = num
    t = 0
    ci3 ?= ct[t]
    x = ci3.to-i64()
    out = x
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	p.precomputeIdxLocalTypes(prog)
	p.curFuncName = "f"
	if got := p.astLocalVarType("f", "ct"); got != "str" {
		t.Fatalf("astLocalVarType(f, ct) = %q, want str", got)
	}
	fd := prog.Statements[0].(*FunctionDefinition)
	var uas *UnwrapAssignStatement
	collectUnwrap := func(stmts []Statement) {
		for _, st := range stmts {
			if u, ok := st.(*UnwrapAssignStatement); ok && uas == nil {
				uas = u
			}
		}
	}
	collectUnwrap(fd.Body.Statements)
	if uas == nil {
		t.Fatal("no UnwrapAssignStatement in f")
	}
	l := &lowerer{
		p:              p,
		visited:        map[uintptr]bool{},
		declaredLocals: map[string]bool{},
		curFuncDef:     fd,
		curFuncName:    fd.Name,
	}
	blk, ok := l.lowerUnwrapAssign(uas).(*BlockStatement)
	if !ok {
		t.Fatal("lowerUnwrapAssign returned nil or non-block")
	}
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("lowering errors: %v", errs)
	}
	var lets []*LetStatement
	collectLets(blk.Statements, &lets)
	found := false
	for _, ls := range lets {
		if ls.Name != nil && strings.HasPrefix(ls.Name.Value, "__unwrap_") {
			found = true
			if ls.Type == nil || typeString(ls.Type) != "?char" {
				t.Fatalf("%s type = %v, want ?char", ls.Name.Value, ls.Type)
			}
		}
	}
	if !found {
		t.Fatal("no __unwrap_N let in lowered ?= block")
	}
	if got, ok2 := p.sem.FuncVarTypeRef(fd.Name, "ci3"); !ok2 || got.Raw() != "char" {
		t.Fatalf("FuncVarType(f, ci3) = %v (ok=%v), want char", got, ok2)
	}
	if _, exists := p.idxLocalTypes["f"]["ct"]; exists {
		t.Fatal("ct leaked into global idxLocalTypes after ?= lowering")
	}
}
