//go:build !wasm

package build

import (
	"bytes"
	"compress/gzip"
	"encoding/gob"
	"os"
	"path/filepath"
	"testing"

	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/checker/stdastembed"
	"github.com/lizongying/nolang/parser"
)

// bakeStdSigKeyForTest replicates checker.useBakedStdSigKey without importing its
// unexported helper: it decodes the embedded std AST blob and sets
// checker.StdSigKey to the blob's StdKey, so the transpiler can load the std
// tables without relying on -ldflags injection. This keeps the test runnable via
// a bare `go test ./build/` as well as `make test`.
func bakeStdSigKeyForTest(t *testing.T) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(stdastembed.Blob))
	if err != nil {
		t.Fatalf("gunzip baked blob: %v", err)
	}
	defer zr.Close()
	var blob checker.StdASTBlob
	if err := gob.NewDecoder(zr).Decode(&blob); err != nil {
		t.Fatalf("decode baked blob: %v", err)
	}
	if blob.StdKey == "" {
		t.Fatal("baked blob carries no StdKey; regenerate with `make gen`")
	}
	orig := checker.StdSigKey
	checker.StdSigKey = blob.StdKey
	t.Cleanup(func() { checker.StdSigKey = orig })
}

// TestVetFileWithLints_BuildLayerFixes 回歸保障：build 層編譯期診斷
// （sm7rjfcm / sjuueqqo / 5jsd564o / uqby2pvs / gyuohhum / xo6e53hm /
// xgs17cqx / 2243l8if）在 no vet 路徑下必須攜帶 DiagnosticFix（Fixes 非空），
// 否則 CLI 文本 / JSON 報告 / LSP 診斷三處表面都無法展示「建議修復」。
//
// 這些診斷原本以 i18n.Errorf 字串返回，經 parseCompileErrorToLints 正則反解析後
// 會丟失 Fixes；本測試確保它們改走結構化 *DiagnosticError 路徑，Fixes 被原樣透傳。
func TestVetFileWithLints_BuildLayerFixes(t *testing.T) {
	bakeStdSigKeyForTest(t)
	checker.SetStdASTBlob(stdastembed.Blob)

	cases := []struct {
		name    string
		source  string
		wantTID string
	}{
		{"dup_var", "x i64 = 1\nx i64 = 1\n", "sm7rjfcm"},
		{"loop_uninit", "g = () {\n  for i = 0, i < 10, i = i + 1 {\n    x i64 = 0\n  }\n  r i64 = x\n}\n", "sjuueqqo"},
		{"str_assign", "s str = 42\n", "5jsd564o"},
		{"oob", "a [3]i64 = [1, 2, 3]\nb i64 = a[5]\n", "uqby2pvs"},
		{"neg_str_idx", "s str = 'abc'\nb i64 = s[-1]\n", "gyuohhum"},
		{"len_ro", "a [3]i64 = [1, 2, 3]\na.len = 1\n", "xo6e53hm"},
		{"main_reserved", "main = () {\n}\n", "xgs17cqx"},
		{"any_user", "f = (args ..any) {\n}\n", "2243l8if"},
		// optunuse：捕捉到 option 卻從未消費（既不 `?=` 上拋也不 match / `_ =`）。
		// 這是 checker 層（非 build 層）的硬錯誤，走 ValidateUnhandledOverflowTHIR
		// → validateResultToLint 透傳 Fixes；同時 RunAllLints 的 runLintUnhandledOverflow
		// 也會在 no vet 路徑下回傳同一 Fixes。本用例鎖定兩條路徑都帶 Fixes。
		{"opt_unused", "b i64 = 6\nc i64 = 2\na = b + c / 2\n", "optunuse"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "m.no")
			if err := os.WriteFile(path, []byte(tc.source), 0o644); err != nil {
				t.Fatalf("write temp: %v", err)
			}
			lints, err := VetFileWithLints(path, BuildOptions{})
			if err != nil {
				t.Fatalf("VetFileWithLints returned error: %v", err)
			}
			var found *checker.LintResult
			for i := range lints {
				if lints[i].TraceID == tc.wantTID {
					found = &lints[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("expected lint with TraceID %s, got: %+v", tc.wantTID, lints)
			}
			if len(found.Fixes) == 0 {
				t.Errorf("lint %s has no Fixes; no 'fix:' will surface in no vet", tc.wantTID)
			}
			if found.Fixes[0].Description == "" && found.Fixes[0].Snippet == "" {
				t.Errorf("lint %s Fix[0] is empty (no Description and no Snippet)", tc.wantTID)
			}
		})
	}
}

// TestValidateUndefinedVarsCaptureChainScope 回歸：option 捕獲降糖會把頂層
// `x = <option expr>` 改寫成一個合成 BlockStatement（塊首 `x ?T = nil` 預宣告、
// 塊內巢狀 match 賦值）。這個合成塊對作用域是透明的——x 仍屬外層作用域，
// 後續 `print(x)` 必須看得見。checker 曾對所有 BlockStatement 無條件 cloneScope，
// 把合成塊的 x 隔離，導致 4bek3xc6 誤報（TestCaptureTracksProduceIdenticalLLVMIR
// 的第一條軌因此掛掉）。此測試用真實 parse 路徑取得降糖後的 program 直接验证。
func TestValidateUndefinedVarsCaptureChainScope(t *testing.T) {
	bakeStdSigKeyForTest(t)
	checker.SetStdASTBlob(stdastembed.Blob)

	src := "o ?i64 = 1\nx = o + 1\nprint(x)\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "workspace.noml"), []byte(`{ test: '.' }`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "main.no")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	trans := NewTranspiler(nil)
	trans.sourcePath = path
	ef, em, es := trans.preloadModuleSignatures(src)
	trans.externFuncSigs = ef
	trans.externMethodSigs = em
	trans.externStructFields = es
	prog, err := trans.parseEntryProgram(src)
	if err != nil {
		t.Fatal(err)
	}

	// 降糖確認：至少有一個合成 BlockStatement（否則測試沒鎖到目標形態）。
	hasCaptureBlock := false
	for _, s := range prog.Statements {
		if bs, ok := s.(*parser.BlockStatement); ok {
			for _, inner := range bs.Statements {
				if ls, ok := inner.(*parser.LetStatement); ok && ls.IsSynthetic {
					if _, isNil := ls.Value.(*parser.NilLiteral); isNil {
						hasCaptureBlock = true
					}
				}
			}
		}
	}
	if !hasCaptureBlock {
		t.Fatalf("no synthetic capture block in desugared AST; test premise invalid")
	}

	errs := checker.ValidateUndefinedVars(prog, dir, path)
	if len(errs) != 0 {
		t.Fatalf("expected no undefined-var errors across transparent capture block, got: %+v", errs)
	}
}
