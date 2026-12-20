package build

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestPackageNameExportSymbolImport pins down the `# <pkg>.<symbol>` form:
// core/lib.no re-exports `@ /src/pure.pure` (the `pure` function defined in
// core/src/pure.no), and the external app imports it as `# core.pure` — only a
// package name plus an exported symbol, with no module path in between.
//
// Before the fix, the parser split this into Path="core", Function="pure";
// dependency resolution matched key "core" but found no module path after it
// and reported `no module path after dependency key core [1qz0p808]`.
// The import must instead consult core/lib.no's export table, resolve `pure`
// to core/src/pure.no, and merge the function under its bare name (the same
// path already proven by `# core/src/pure.pure`).
func TestPackageNameExportSymbolImport(t *testing.T) {
	t.Setenv("NOLANG_COMPTIME", "0")
	root := t.TempDir()

	writeTestFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	writeTestFile(filepath.Join(root, "workspace.noml"),
		"{\n  core: '/core'\n  app: '/app'\n}\n")
	writeTestFile(filepath.Join(root, "core", "package.noml"),
		"{\n  name: 'core'\n  description: 'core'\n  category: 'utilities'\n  keywords: []\n  author: 'x'\n  email: 'x@x.com'\n  organization: ''\n  repository: ''\n  homepage: ''\n  license: 'MIT'\n  dependencies: []\n  compiler: {\n    version: 'v0.4.81'\n  }\n}\n")
	writeTestFile(filepath.Join(root, "core", "lib.no"), "@ /src/pure.pure\n")
	writeTestFile(filepath.Join(root, "core", "src", "pure.no"),
		"pure = (a i64) (v i64) {\n"+
			"    k ?i64 = a + 1\n"+
			"    v = k: {\n"+
			"        ok -> it\n"+
			"        -> 0\n"+
			"    }\n"+
			"}\n")
	writeTestFile(filepath.Join(root, "app", "package.noml"),
		"{\n  name: 'app'\n  description: 'app'\n  category: 'utilities'\n  keywords: []\n  author: 'x'\n  email: 'x@x.com'\n  organization: ''\n  repository: ''\n  homepage: ''\n  license: 'MIT'\n  dependencies: ['core']\n  compiler: {\n    version: 'v0.4.81'\n  }\n}\n")

	mainPath := filepath.Join(root, "app", "main.no")
	mainSrc := "# core.pure\nprint(pure(41))\n0\n"
	writeTestFile(mainPath, mainSrc)

	pkgObj, err := LoadPackage(filepath.Join(root, "app"))
	if err != nil {
		t.Fatal(err)
	}
	trans := NewTranspiler(pkgObj)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(mainSrc)
	if err != nil {
		t.Fatalf("Compile(# core.pure): %v", err)
	}
	if !irHasFunc(ir, "pure") {
		t.Errorf("LLVM IR does not contain @pure — the `# core.pure` export symbol was not merged")
	}
}

// TestPackageNameExportSymbolAlias 钉住 alias 形式：lib.no 用 `@ /src/pure.pure p`
// 把 pure 以别名 p 导出，外部 `# core.p` 引用时 merge 必须把真实函数 pure
// 改名为 p，而不是留下 unknown callee p。
func TestPackageNameExportSymbolAlias(t *testing.T) {
	t.Setenv("NOLANG_COMPTIME", "0")
	root := t.TempDir()

	writeTestFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	pkgNoml := "{\n  name: '%s'\n  description: '%s'\n  category: 'utilities'\n  keywords: []\n  author: 'x'\n  email: 'x@x.com'\n  organization: ''\n  repository: ''\n  homepage: ''\n  license: 'MIT'\n  dependencies: [%s]\n  compiler: {\n    version: 'v0.4.81'\n  }\n}\n"
	writeTestFile(filepath.Join(root, "workspace.noml"),
		"{\n  core: '/core'\n  app: '/app'\n}\n")
	writeTestFile(filepath.Join(root, "core", "package.noml"), fmt.Sprintf(pkgNoml, "core", "core", ""))
	writeTestFile(filepath.Join(root, "core", "lib.no"), "@ /src/pure.pure p\n")
	writeTestFile(filepath.Join(root, "core", "src", "pure.no"),
		"pure = (a i64) (v i64) {\n"+
			"    k ?i64 = a + 1\n"+
			"    v = k: {\n"+
			"        ok -> it\n"+
			"        -> 0\n"+
			"    }\n"+
			"}\n")
	writeTestFile(filepath.Join(root, "app", "package.noml"), fmt.Sprintf(pkgNoml, "app", "app", "'core'"))

	mainPath := filepath.Join(root, "app", "main.no")
	mainSrc := "# core.p\nprint(p(41))\n0\n"
	writeTestFile(mainPath, mainSrc)

	pkgObj, err := LoadPackage(filepath.Join(root, "app"))
	if err != nil {
		t.Fatal(err)
	}
	trans := NewTranspiler(pkgObj)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(mainSrc)
	if err != nil {
		t.Fatalf("Compile(# core.p): %v", err)
	}
	if !irHasFunc(ir, "p") {
		t.Errorf("LLVM IR does not contain @p — the aliased export symbol was not renamed")
	}
}
