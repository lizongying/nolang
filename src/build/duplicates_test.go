package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/checker/stdastembed"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// parseForDup 用裸 lexer/parser 解析，供两条验证路径共用。
func parseForDup(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		t.Fatalf("parse errors: %v", p.Errors())
	}
	return prog
}

// vetDupErr 走 no vet 路径（build.validateDuplicates）。
func vetDupErr(t *testing.T, src string) error {
	t.Helper()
	return validateDuplicates(parseForDup(t, src))
}

// lspDupMsgs 走 LSP 路径（checker.ValidateDuplicateVars）。
func lspDupMsgs(t *testing.T, src string) []string {
	t.Helper()
	var msgs []string
	for _, r := range checker.ValidateDuplicateVars(parseForDup(t, src)) {
		if strings.Contains(r.Message, "already declared") {
			msgs = append(msgs, r.Message)
		}
	}
	return msgs
}

// TestDuplicateVarSemantics 鎖定「重複賦值 ≠ 重複宣告」的完整判據。
//
// Nolang 的首次賦值即定義：頂層 `GN = 0` 建立模組存儲，之後任何 `GN = v` 都是對
// 同一個槽的寫入（MIR 的全局回寫門把它落到 @GN，見
// docs/design/NOLANG-OWNERSHIP-MODEL.md §1.3.2）。因此**無顯式型別**的重複不報錯，
// 頂層與函式體內同口徑（sm7rjfcm）。顯式型別（`x i64 = 1` 再來一遍）仍算重複宣告，
// 這條是既有明文語義（checker/lint_file_attribution_test.go 與
// vet_fix_surface_test.go 的 dup_var 用例都釘住它）。
//
// 兩條路徑（no vet 與 LSP）必須同結論，否則編輯器會對一段能編譯的程式碼持續報紅。
func TestDuplicateVarSemantics(t *testing.T) {
	t.Run("top_level_reassign_not_reported", func(t *testing.T) {
		src := `GN = 0
GN = 100
`
		if err := vetDupErr(t, src); err != nil {
			t.Errorf("top-level reassign must not be a duplicate: %v", err)
		}
		if msgs := lspDupMsgs(t, src); len(msgs) > 0 {
			t.Errorf("LSP reported duplicate for top-level reassign: %v", msgs)
		}
	})

	// 大寫常量名的重複賦值同樣是對模組存儲的寫入，不再是「頂層寫兩遍就是筆誤」。
	t.Run("uppercase_constant_reassign_not_reported", func(t *testing.T) {
		for _, src := range []string{
			"A = 0\nA = 1\n",
			"SBOX = 0\nSBOX = 1\n",
			"FNV-OFFSET = 1\nFNV-OFFSET = 2\n",
		} {
			if err := vetDupErr(t, src); err != nil {
				t.Errorf("%q: uppercase reassign must not be a duplicate: %v", src, err)
			}
			if msgs := lspDupMsgs(t, src); len(msgs) > 0 {
				t.Errorf("%q: LSP reported duplicate: %v", src, msgs)
			}
		}
	})

	// 小寫變數允許後續賦值（既有語義，不得回退）。
	t.Run("lowercase_reassign_not_reported", func(t *testing.T) {
		src := `i = 0
i = 1
`
		if err := vetDupErr(t, src); err != nil {
			t.Errorf("unexpected duplicate error for lowercase variable: %v", err)
		}
		if msgs := lspDupMsgs(t, src); len(msgs) > 0 {
			t.Errorf("unexpected duplicate error for lowercase variable: %v", msgs)
		}
	})

	// 大寫常量與小寫變數同名不衝突（複合 key 不同）。
	t.Run("uppercase_and_lowercase_no_conflict", func(t *testing.T) {
		src := `A = 0
a = 1
`
		if msgs := lspDupMsgs(t, src); len(msgs) > 0 {
			t.Errorf("unexpected duplicate error for A vs a: %v", msgs)
		}
	})

	// 混合大小寫名稱（如 Foo）不是常量，但它是頂層值綁定 ⇒ 重複賦值仍放行。
	t.Run("mixed_case_reassign_not_reported", func(t *testing.T) {
		src := `Foo = 0
Foo = 1
`
		if err := vetDupErr(t, src); err != nil {
			t.Errorf("mixed-case reassign must not be a duplicate: %v", err)
		}
	})

	// 顯式型別重複仍報（兩條路徑）。
	t.Run("explicit_type_duplicate_reported", func(t *testing.T) {
		src := `x i64 = 1
x i64 = 1
`
		err := vetDupErr(t, src)
		if err == nil {
			t.Error("expected duplicate error for explicit-typed redeclaration, got nil")
		} else if !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("expected duplicate error, got: %v", err)
		}
		if msgs := lspDupMsgs(t, src); len(msgs) == 0 {
			t.Error("LSP missed duplicate for explicit-typed redeclaration")
		}
	})

	// 頂層全局 + 顯式型別，同樣算重複宣告。
	t.Run("explicit_type_global_duplicate_reported", func(t *testing.T) {
		src := `A i64 = 0
A i64 = 1
`
		if err := vetDupErr(t, src); err == nil {
			t.Error("expected duplicate error for explicit-typed global redeclaration, got nil")
		}
		if msgs := lspDupMsgs(t, src); len(msgs) == 0 {
			t.Error("LSP missed duplicate for explicit-typed global redeclaration")
		}
	})
}

// TestDuplicateVarFuncBody 函式體內的兩種情形。裸 AST 路徑不展開函數字面量
// （`f = () { ... }` 是 LetStatement + FunctionLiteral），所以走完整的
// VetFileWithLints，確保前端把 FunctionLiteral 提升為 FunctionDefinition 之後
// 判據仍然正確。
func TestDuplicateVarFuncBody(t *testing.T) {
	bakeStdSigKeyForTest(t)
	checker.SetStdASTBlob(stdastembed.Blob)

	vetTraceIDs := func(t *testing.T, src string) map[string]bool {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "m.no")
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatalf("write temp: %v", err)
		}
		lints, err := VetFileWithLints(path, BuildOptions{})
		if err != nil {
			t.Fatalf("VetFileWithLints returned error: %v", err)
		}
		ids := make(map[string]bool, len(lints))
		for i := range lints {
			ids[lints[i].TraceID] = true
		}
		return ids
	}

	// 函式體內對頂層值綁定的重複賦值是寫回，不是宣告（sm7rjfcm 的原始場景）。
	t.Run("func_body_global_reassign_not_reported", func(t *testing.T) {
		src := `G = 0
f = () {
  G = 1
  G = 2
}
`
		if ids := vetTraceIDs(t, src); ids["sm7rjfcm"] {
			t.Error("reassigning a module-level binding inside a function was reported as duplicate")
		}
	})

	// 函式體內的局部變數重複宣告仍報。
	t.Run("func_body_local_duplicate_reported", func(t *testing.T) {
		src := `f = () {
  x i64 = 1
  x i64 = 1
}
`
		if ids := vetTraceIDs(t, src); !ids["sm7rjfcm"] {
			t.Errorf("expected sm7rjfcm for duplicate local in function body, got: %v", ids)
		}
	})
}
