package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStrictImportPaths_RejectsLocalPath 驗證 CLI 嚴格模式（SetEnforcePackageImports）
// 下，`#` 導入以 "/" 開頭時被硬拒絕，並給出改用包名的提示。
func TestStrictImportPaths_RejectsLocalPath(t *testing.T) {
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "workspace.noml"),
		[]byte("{ mod: '.' }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tmp, "main.no")
	src := "# /local-mod\n\nprint('x')\n"
	if err := os.WriteFile(mainPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	SetEnforcePackageImports(true)
	t.Cleanup(func() { SetEnforcePackageImports(false) })

	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	_, err := tr.Compile(src)
	if err == nil {
		t.Fatal("strict mode must reject a '/'-prefixed import")
	}
	if !strings.Contains(err.Error(), "no longer allowed") || !strings.Contains(err.Error(), "workspace.noml") {
		t.Fatalf("error must explain the package-name requirement: %v", err)
	}
}

// TestLenientImportPaths_AcceptsLocalPath 驗證未開啟嚴格模式時（編譯器測試
// 夾具的路徑），`# /xxx` 本地導入仍可解析——保護既有跨模組測試基建。
func TestLenientImportPaths_AcceptsLocalPath(t *testing.T) {
	t.Setenv("NOLANG_COMPTIME", "0")
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "workspace.noml"),
		[]byte("{ test: '.' }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "helper.no"),
		[]byte("h = () (r i64) {\n    r = 42\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tmp, "main.no")
	src := "# /helper\n\nprint(h())\n"
	if err := os.WriteFile(mainPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	SetEnforcePackageImports(false)
	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	if _, err := tr.Compile(src); err != nil {
		t.Fatalf("lenient mode must accept a '/'-prefixed import: %v", err)
	}
}
