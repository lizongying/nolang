package build

// whole_module_import_test.go — 钉住「整模块导入 vs 函数级导入」的绑定语义：
//
//   - `# lib/helper`        ：绑定模块名，跨模块调用必须写 `helper.fn(...)`
//   - `# lib/helper.fn`     ：绑定函数名，允许直接写 `fn(...)`
//
// 先前两条路径都被合并成裸函数，裸调用与限定调用都能编译，模块前缀规则
// 只在同名冲突时才生效。这里分别从正反两侧钉住它们。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wholeModuleImportFixture(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("NOLANG_COMPTIME", "0")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "workspace.noml"), []byte("{ test: '.' }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	helper := "no-set-key = (k i64) (r i64) {\n    r = k\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "lib", "helper.no"), []byte(helper), 0644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "main.no")
	return dir, mainPath
}

func TestWholeModuleImportRejectsBareCall(t *testing.T) {
	_, mainPath := wholeModuleImportFixture(t)
	src := "# /lib/helper\n\nr = no-set-key(1)\nprint(r)\n"
	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	_, err := tr.Compile(src)
	if err == nil {
		t.Fatal("bare cross-module call must be rejected for a whole-module import")
	}
	if !strings.Contains(err.Error(), "no-set-key") {
		t.Fatalf("diagnostic should name the offending callee, got: %v", err)
	}
	if !strings.Contains(err.Error(), "helper.no-set-key") {
		t.Fatalf("diagnostic should suggest the qualified form, got: %v", err)
	}
}

// noui 的實際形狀：元件檔本身是模組，裸呼叫 core 的函式。
func TestWholeModuleImportRejectsBareCallFromAnotherModule(t *testing.T) {
	dir, mainPath := wholeModuleImportFixture(t)
	app := "# /lib/helper\n\nrun = () (r i64) {\n    r = no-set-key(1)\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "lib", "app.no"), []byte(app), 0644); err != nil {
		t.Fatal(err)
	}
	src := "# /lib/app\n\nr = app.run()\nprint(r)\n"
	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	_, err := tr.Compile(src)
	if err == nil {
		t.Fatal("bare core.fn call from another module must be rejected")
	}
	if !strings.Contains(err.Error(), "helper.no-set-key") {
		t.Fatalf("diagnostic should point at the qualified form, got: %v", err)
	}
}

func TestWholeModuleImportQualifiedCall(t *testing.T) {
	_, mainPath := wholeModuleImportFixture(t)
	src := "# /lib/helper\n\nr = helper.no-set-key(1)\nprint(r)\n"
	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	llvmIR, err := tr.Compile(src)
	if err != nil {
		t.Fatalf("qualified cross-module call must compile: %v", err)
	}
	if !irHasFunc(llvmIR, "helper.no-set-key") {
		t.Errorf("LLVM IR does not contain @helper.no-set-key; got:\n%s", llvmIR)
	}
}

func TestFunctionImportAllowsBareCall(t *testing.T) {
	_, mainPath := wholeModuleImportFixture(t)
	src := "# /lib/helper.no-set-key\n\nr = no-set-key(1)\nprint(r)\n"
	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	llvmIR, err := tr.Compile(src)
	if err != nil {
		t.Fatalf("function-level import must keep the bare name callable: %v", err)
	}
	if !irHasFunc(llvmIR, "no-set-key") {
		t.Errorf("LLVM IR does not contain the imported @no-set-key; got:\n%s", llvmIR)
	}
}
