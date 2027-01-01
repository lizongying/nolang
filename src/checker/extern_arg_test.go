package checker

// extern_arg_test.go — `#{c}` extern 呼叫實參校驗的回歸守門。
//
// 背景（2026-12-31）：extern 宣告此前不進 checker 的 sigs 表，呼叫點的實參
// 個數/型別整條跳過。`_atoi('123')` 對 `(s *byte)` 的宣告不報 6fgg3htw，
// codegen 照 *byte 發 `inttoptr i64 %str-long`，直到 LLVM 才炸
// `'%lv' defined with type '%str-long' but expected 'i64'`。
// 本組測試鎖住：
//  1. 入口程式：extern 實參型別不符報 6fgg3htw（與普通函式同規則）；
//  2. `as *byte` 與 `str` 形參兩種正確寫法不報；
//  3. extern 實參個數不符報 uea62he5；
//  4. 指標形參（`*byte`/`**byte`）收 nil 不報；
//  5. 導入模組獨立 AST：ValidateExternCallArgs 抓 extern 實參錯誤，
//     且不碰普通函數呼叫（後者需跨模組簽名，獨立 AST 下不判）。

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func parseExternArgTestProgram(t *testing.T, src string) *parser.Program {
	t.Helper()
	l := lexer.NewCached("extern_arg_test.no", src)
	p := parser.New(l)
	p.Filename = "extern_arg_test.no"
	prog := p.ParseProgram()
	if prog == nil {
		t.Fatal("ParseProgram returned nil")
	}
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

func TestExternArgStrToByteRejected(t *testing.T) {
	src := `#{native}

#{c}
_atoi = (s *byte) (n i32)

main-test = () (r i32) {
    r = _atoi('123')
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateFuncArgs(prog, "")
	if n := countTrace(got, "6fgg3htw"); n != 1 {
		t.Fatalf("expected 1 6fgg3htw for extern *byte param given str literal, got %d: %+v", n, got)
	}
}

func TestExternArgStrToByteVarRejected(t *testing.T) {
	src := `#{native}

#{c}
_atoi = (s *byte) (n i32)

S = '123'
main-test = () (r i32) {
    r = _atoi(S)
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateFuncArgs(prog, "")
	if n := countTrace(got, "6fgg3htw"); n != 1 {
		t.Fatalf("expected 1 6fgg3htw for extern *byte param given str var, got %d: %+v", n, got)
	}
}

func TestExternArgCorrectFormsAccepted(t *testing.T) {
	src := `#{native}

#{c}
_atoi = (s *byte) (n i32)

#{c}
_abs = (x i32) (r i32)

#{c}
_puts = (s str) (r i32)

S = '123'
main-test = () (r i32) {
    a = _atoi(S as *byte)
    b = _abs(7)
    c = _puts('hi')
    r = a + b + c
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateFuncArgs(prog, "")
	if len(got) != 0 {
		t.Fatalf("expected no diagnostics for valid extern calls, got %d: %+v", len(got), got)
	}
}

func TestExternArgCountChecked(t *testing.T) {
	src := `#{native}

#{c}
_atoi = (s *byte) (n i32)

main-test = () (r i32) {
    r = _atoi('123' as *byte, 456)
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateFuncArgs(prog, "")
	if n := countTrace(got, "uea62he5"); n != 1 {
		t.Fatalf("expected 1 uea62he5 for extra argument to extern, got %d: %+v", n, got)
	}
}

func TestExternArgNilForPointerAccepted(t *testing.T) {
	src := `#{native}

#{c}
_sqlite3-open = (filename str, db **byte) (rc i32)

main-test = () (r i32) {
    r = _sqlite3-open('x.db', nil)
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateFuncArgs(prog, "")
	if len(got) != 0 {
		t.Fatalf("expected nil accepted for **byte extern param, got %d: %+v", len(got), got)
	}
}

func TestArrowReassignKeepsParamType(t *testing.T) {
	// `ms < 0 -> ms = 0` 的箭頭糖生成 LetStatement{ms, Type: i64(IsInferred)}，
	// 此前把 i32 參數改登記成 i64，後續 `f(ms)` 誤報 expected 'i32', got 'i64'
	//（探針 sig33，與 extern 無關的既有 checker 誤報）。
	src := `f = (x i32) (r i32) {
    r = x
}
g = (ms i32) (r i32) {
    ms < 0 -> ms = 0
    r = f(ms)
}
r = g(5)
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateFuncArgs(prog, "")
	if len(got) != 0 {
		t.Fatalf("expected no diagnostics for arrow reassign of i32 param, got %d: %+v", len(got), got)
	}
}

func TestExternCallArgsModuleStandalone(t *testing.T) {
	// 模組獨立 AST：extern 呼叫實參錯誤必須被抓到。
	src := `#{native}

#{c}
_atoi = (s *byte) (n i32)

get = () (r i32) {
    r = _atoi('123')
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateExternCallArgs(prog)
	if n := countTrace(got, "6fgg3htw"); n != 1 {
		t.Fatalf("expected 1 6fgg3htw from ValidateExternCallArgs, got %d: %+v", n, got)
	}
}

func TestExternCallArgsModuleIgnoresPlainCalls(t *testing.T) {
	// 模組內的普通函數呼叫不在 ValidateExternCallArgs 範圍內（跨模組簽名
	// 在獨立 AST 下不可見，全面校驗會誤報）；extern 正確寫法不報。
	src := `#{native}

#{c}
_atoi = (s *byte) (n i32)

f = (x i64) (r i64) {
    r = x
}
get = () (r i32) {
    q = f('abc')
    r = _atoi('123' as *byte)
}
`
	prog := parseExternArgTestProgram(t, src)
	got := ValidateExternCallArgs(prog)
	if len(got) != 0 {
		t.Fatalf("expected no diagnostics from ValidateExternCallArgs, got %d: %+v", len(got), got)
	}
}
