package build

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/mmast"
	"github.com/lizongying/nolang/parser"
)

const (
	astOverrideTool   = "nogit"
	astOverrideDepKey = "nogit@127.0.0.1:1/o/r"
)

// astOverrideWorkspace 建立一個 temp workspace：
//
//	root/workspace.noml  → { nogit: '/local/mymod' }
//	root/package.noml    → dependencies: ['nogit:v1.0.0@127.0.0.1:1/o/r']
//	root/local/mymod/    → 含 src/remote.no（本地原始碼包）
func astOverrideWorkspace(t *testing.T, mapping string) (root, localDir string) {
	t.Helper()
	root, _ = filepath.EvalSymlinks(t.TempDir())
	localDir = filepath.Join(root, "local", "mymod")
	if err := os.MkdirAll(filepath.Join(localDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "package.noml"), []byte("{\n  name: 'mymod'\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "src", "remote.no"), []byte(astDepModuleSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "package.noml"), []byte(
		"{\n  name: 'app'\n  dependencies: ['nogit:v1.0.0@127.0.0.1:1/o/r']\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if mapping != "" {
		if err := os.WriteFile(filepath.Join(root, "workspace.noml"), []byte(mapping), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root, localDir
}

func astOverrideTranspiler(t *testing.T, root string, onFetch func()) *Transpiler {
	t.Helper()
	bakeStdSigKeyForTest(t)
	t.Setenv("NOLANG_AST_CACHE_DIR", t.TempDir())
	if onFetch != nil {
		// 假 server 只在真的打了下載請求時被呼叫：本地命中用例據此 fail。
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			onFetch()
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
	}
	p, err := LoadPackage(root)
	if err != nil || p == nil {
		t.Fatalf("LoadPackage(%s): %v", root, err)
	}
	tr := NewTranspiler(p)
	t.Cleanup(func() { mmast.UnregisterModuleAST(astOverrideDepKey) })
	return tr
}

func TestASTOverride_LocalSourceUsed(t *testing.T) {
	root, _ := astOverrideWorkspace(t, "{\n  nogit: '/local/mymod'\n}\n")
	tr := astOverrideTranspiler(t, root, func() {
		t.Error("network fetch must NOT happen when workspace override is available")
	})

	// 直接模組導入：nogit/src/remote → 本地 src/remote.no。
	got, err := tr.resolveUse(&parser.UseStatement{Path: astOverrideTool + "/src/remote"})
	if err != nil {
		t.Fatalf("resolveUse: %v", err)
	}
	if got == nil || got.ModulePath != "src/remote" {
		t.Fatalf("expected local module src/remote, got %+v", got)
	}
	if !strings.Contains(got.SourcePath, "remote.no") {
		t.Fatalf("expected local source path, got %q", got.SourcePath)
	}
}

func TestASTOverride_PackageAliasLocalSource(t *testing.T) {
	root, _ := astOverrideWorkspace(t, "{\n  nogit: '/local/mymod'\n}\n")
	tr := astOverrideTranspiler(t, root, func() {
		t.Error("network fetch must NOT happen when workspace override is available")
	})

	// 包別導入：# nogit → 佔位 Program；Set 內應含本地模組。
	got, err := tr.resolveUse(&parser.UseStatement{Path: astOverrideTool})
	if err != nil {
		t.Fatalf("resolveUse: %v", err)
	}
	if got == nil || got.ModulePath != astPackageModulePath {
		t.Fatalf("expected package alias placeholder, got %+v", got)
	}
	// registry 裡已是本地來源（而非 ast.zip）。
	prog, ok := mmast.LookupModuleAST(astOverrideDepKey, "src/remote")
	if !ok || prog == nil {
		t.Fatal("local module src/remote not registered from workspace override")
	}
}

func TestASTOverride_FallbackToZip(t *testing.T) {
	// 映射 key 存在但目錄不存在 → ensureASTOverride 靜默 no-op，退化到 ast.zip。
	root, _ := astOverrideWorkspace(t, "{\n  nogit: '/does-not-exist'\n}\n")
	t.Setenv("NOLANG_AST_CACHE_DIR", t.TempDir())
	p, err := LoadPackage(root)
	if err != nil || p == nil {
		t.Fatalf("LoadPackage: %v", err)
	}
	tr := NewTranspiler(p)
	t.Cleanup(func() { mmast.UnregisterModuleAST(astOverrideDepKey) })
	if err := tr.ensureASTOverride(astOverrideDepKey, "v1.0.0"); err != nil {
		t.Fatalf("ensureASTOverride on missing dir should no-op: %v", err)
	}
	if _, ok := mmast.LookupModuleAST(astOverrideDepKey, "src/remote"); ok {
		t.Fatal("missing dir must not register local AST")
	}

	// 下游 EnsureModuleAST 應從 zip 抓取（此處備一份 zip 供假 server 提供）。
	pp := parser.New(lexer.NewCached("remote.no", astDepModuleSrc))
	pp.Filename = "remote.no"
	prog := pp.ParseProgram()
	if prog == nil || len(pp.Errors()) > 0 {
		t.Fatalf("parse: %v", pp.Errors())
	}
	var zipBuf bytes.Buffer
	if _, err := mmast.WriteASTZip(&zipBuf, prog, nil); err != nil {
		t.Fatalf("WriteASTZip: %v", err)
	}
	zipBytes := zipBuf.Bytes()
	var hit int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit++
		if !strings.HasSuffix(r.URL.Path, "/"+astOverrideTool+"-ast.zip") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	fallbackKey := astOverrideTool + "@" + host + "/o/r"
	got, err := mmast.EnsureModuleAST(fallbackKey, "v1.0.0", "main")
	if err != nil || got == nil {
		t.Fatalf("fallback to ast.zip failed: %v", err)
	}
	if hit == 0 {
		t.Fatal("expected ast.zip download on fallback")
	}
	mmast.UnregisterModuleAST(fallbackKey)
}

func TestASTOverride_CycleIsHardError(t *testing.T) {
	root, localDir := astOverrideWorkspace(t, "{\n  nogit: '/local/mymod'\n}\n")
	// 在本地包內加一層映射指回 root，形成循環。
	if err := os.WriteFile(filepath.Join(localDir, "workspace.noml"), []byte(
		"{\n  nogit: '"+root+"'\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	tr := astOverrideTranspiler(t, root, nil)
	if err := tr.ensureASTOverride(astOverrideDepKey, "v1.0.0"); err == nil {
		t.Fatal("circular workspace mapping must be a hard error")
	}
}
