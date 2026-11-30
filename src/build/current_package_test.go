package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func currentPackageUse(t *testing.T, src string) *parser.UseStatement {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse %q: %v", src, errs)
	}
	if len(prog.Statements) != 1 {
		t.Fatalf("parse %q: got %d statements, want 1", src, len(prog.Statements))
	}
	use, ok := prog.Statements[0].(*parser.UseStatement)
	if !ok {
		t.Fatalf("parse %q: got %T, want use", src, prog.Statements[0])
	}
	return use
}

// `# /helper`（有空格）必須從含源檔的 package.noml 目錄解析，不是 workspace
// 根、也不是包名別名；CLI 嚴格模式下仍可用。無空格的 `#/helper` 必須被拒。
func TestCurrentPackageImportResolvesFromPackageRoot(t *testing.T) {
	tmp := t.TempDir()
	pkgDir := filepath.Join(tmp, "app")
	if err := os.MkdirAll(filepath.Join(pkgDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.noml"), []byte("{ name: 'app' }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(pkgDir, "src", "helper.no")
	if err := os.WriteFile(helper, []byte("h = () (r i64) {\n    r = 42\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(pkgDir, "main.no")

	SetEnforcePackageImports(true)
	t.Cleanup(func() { SetEnforcePackageImports(false) })

	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	prog, err := tr.resolveUseWithExportFilter(currentPackageUse(t, "# /src/helper\n"), false)
	if err != nil {
		t.Fatalf("resolve # /src/helper: %v", err)
	}
	if prog == nil || len(prog.Statements) == 0 {
		t.Fatal("# /src/helper resolved to an empty program")
	}
	if got := tr.moduleFilePathForUse(currentPackageUse(t, "# /src/helper\n")); got != helper {
		t.Fatalf("module path = %q, want %q", got, helper)
	}

	// 無空格寫法不允許：必須保留前導 '/' 且被嚴格模式拒絕。
	use := currentPackageUse(t, "#/src/helper\n")
	if use.CurrentPackage || !strings.HasPrefix(use.Path, "/") {
		t.Fatalf("#/src/helper must stay a local path: %+v", use)
	}
	if _, err := tr.resolveUseWithExportFilter(use, false); err == nil {
		t.Fatal("strict mode must reject no-space '#/src/helper'")
	}
}

// lib.no 的 `@ /helper` 必須解析到同一包內的模組，且不被
// ValidateExportPathsInLib 當成舊的 `@ /local` 拒絕。無空格的 `@/helper` 被拒。
func TestCurrentPackageExportResolvesFromLib(t *testing.T) {
	tmp := t.TempDir()
	pkgDir := filepath.Join(tmp, "app")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.noml"), []byte("{ name: 'app' }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	libPath := filepath.Join(pkgDir, "lib.no")
	helper := filepath.Join(pkgDir, "helper.no")
	if err := os.WriteFile(libPath, []byte("@ /helper\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte("h = () (r i64) {\n    r = 42\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	SetEnforcePackageImports(true)
	t.Cleanup(func() { SetEnforcePackageImports(false) })

	if err := checker.ValidateExportPathsInLib(libPath); err != nil {
		t.Fatalf("@ /helper must be allowed in strict mode: %v", err)
	}
	if got := checker.ResolvePackageExport("app/helper", tmp); got != helper {
		t.Fatalf("ResolvePackageExport = %q, want %q", got, helper)
	}

	// 無空格的 `@/helper` 必須被 ValidateExportPathsInLib 拒絕。
	libNoSpace := filepath.Join(pkgDir, "lib-nospace.no")
	if err := os.WriteFile(libNoSpace, []byte("@/helper\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checker.ValidateExportPathsInLib(libNoSpace); err == nil {
		t.Fatal("ValidateExportPathsInLib must reject no-space '@/helper'")
	}

	// 符號導出走 ValidateExportSymbols：`@ /helper.h h` 不可被誤判成舊的本
	// 地路徑，且必須能找到同包的 helper.no。
	libPath2 := filepath.Join(pkgDir, "lib2.no")
	if err := os.WriteFile(libPath2, []byte("@ /helper.h hh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	libSource, err := os.ReadFile(libPath2)
	if err != nil {
		t.Fatal(err)
	}
	lp := parser.New(lexer.NewCached("lib2.no", string(libSource)))
	libProg := lp.ParseProgram()
	if errs := lp.Errors(); len(errs) > 0 {
		t.Fatalf("parse lib2.no: %v", errs)
	}
	for _, res := range checker.ValidateExportSymbols(libProg, filepath.Join(pkgDir, "lib.no")) {
		if strings.Contains(res.Message, "no longer allowed") || strings.Contains(res.Message, "module file not found") {
			t.Fatalf("unexpected diagnostic for @ /helper.h: %s", res.Message)
		}
	}
}
