//go:build !wasm

package build

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lizongying/nolang/checker"
)

// writeImportedFuncArgsFixture 建立「入口 → 導入模組 → 傳遞導入模組」三層固件：
//   - main.no 呼叫 dep.g()
//   - dep.no 呼叫 util.f(...)，其中 f 形參為 i64
//   - util.no 定義 f
//
// depCall 決定 dep.no 裡的呼叫形式（裸名 / 限定 / 合法），mainCall 決定
// 入口對 dep.g 的呼叫形式，用來同時覆蓋入口與導入模組兩側的實參校驗。
func writeImportedFuncArgsFixture(t *testing.T, mainCall, depCall string) (mainPath, depPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(tmpDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("workspace.noml", `{ test: '.' }`)
	write("util.no", "f = (x i64) (r i64) {\n    r = x\n}\n")
	depUse := "# /util.f"
	if strings.HasPrefix(depCall, "util.") {
		depUse = "# /util"
	}
	depPath = filepath.Join(tmpDir, "dep.no")
	write("dep.no", depUse+"\n\ng = (x i64) (r i64) {\n    r = "+depCall+"\n}\n")
	mainUse := "# /dep.g"
	if strings.HasPrefix(mainCall, "dep.") {
		mainUse = "# /dep"
	}
	mainPath = filepath.Join(tmpDir, "main.no")
	write("main.no", mainUse+"\n\nr = "+mainCall+"\nprint('r={r}')\n")
	return mainPath, depPath
}

func hasFuncArgLint(lints []checker.LintResult, wantFile string) bool {
	for _, l := range lints {
		if l.TraceID == "6fgg3htw" && l.Severity == checker.LintError && (wantFile == "" || l.File == wantFile) {
			return true
		}
	}
	return false
}

// TestVetImportedModuleFuncArgs 釘住：導入模組內的普通函式呼叫實參也必須檢查，
// 且 no vet 要走這條模組硬錯誤路徑（此前只查 extern，裸名 f('abc') 靜默通過）。
func TestVetImportedModuleFuncArgs(t *testing.T) {
	cases := []struct {
		name     string
		mainCall string
		depCall  string
		wantFile string // 空表示入口 main.no
	}{
		{"imported bare call", "dep.g(7)", "f('abc')", "dep.no"},
		{"imported qualified call", "dep.g(7)", "util.f('abc')", "dep.no"},
		{"entry qualified call", "dep.g('abc')", "f(7)", "main.no"},
		{"clean calls", "dep.g(7)", "f(7)", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mainPath, depPath := writeImportedFuncArgsFixture(t, tc.mainCall, tc.depCall)
			lints, err := VetFileWithLints(mainPath, BuildOptions{})
			if err != nil {
				t.Fatalf("vet failed: %v", err)
			}
			want := tc.wantFile != ""
			if got := hasFuncArgLint(lints, ""); got != want {
				t.Fatalf("6fgg3htw 診斷 = %v，期望 %v；lints=%+v", got, want, lints)
			}
			if want {
				if tc.wantFile == "dep.no" {
					if !hasFuncArgLint(lints, depPath) {
						t.Errorf("診斷未歸因到 %q：%+v", depPath, lints)
					}
				} else {
					// 入口診斷的 File 為空（由 CLI 以入口路徑呈現），或已填 mainPath。
					found := false
					for _, l := range lints {
						if l.TraceID == "6fgg3htw" && (l.File == "" || l.File == mainPath) {
							found = true
						}
					}
					if !found {
						t.Errorf("入口診斷未呈現：%+v", lints)
					}
				}
			}
		})
	}
}

// TestBuildImportedModuleFuncArgsFails build 路徑必須把導入模組的實參錯誤
// 當成硬錯誤，避免編出把 str 當 i64 靜默降級為 0 的二進位。
func TestBuildImportedModuleFuncArgsFails(t *testing.T) {
	mainPath, _ := writeImportedFuncArgsFixture(t, "dep.g(7)", "f('abc')")
	src, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	_, err = trans.Compile(string(src))
	if err == nil {
		t.Fatal("build 應因導入模組的實參型別錯誤失敗，但其實成功了")
	}
	var diag *DiagnosticError
	if !errors.As(err, &diag) {
		t.Fatalf("錯誤應為 *DiagnosticError，實際 %T: %v", err, err)
	}
	found := false
	for _, l := range diag.Lints {
		if l.TraceID == "6fgg3htw" && strings.HasSuffix(l.File, "dep.no") {
			found = true
		}
	}
	if !found {
		t.Fatalf("DiagnosticError 未攜帶 dep.no 的 6fgg3htw 診斷：%+v", diag.Lints)
	}
}
