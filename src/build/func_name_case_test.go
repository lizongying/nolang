package build

import (
	"strings"
	"testing"
)

// 函式名必須小寫 kebab-case；全大寫留給模組級常數。
// build 路徑不跑 RunAllLints，checkUppercaseFunctionNames 是 build / vet
// 共用的硬錯誤閘，這裡釘住它對大小寫函式名的判定。

func TestUppercaseFunctionNameReported(t *testing.T) {
	prog := parseGlobalCase(t, `ADD = (a i64, b i64) (out i64) {
    out = a
}
print(ADD(1, 2).to-str())
`)
	errs := checkUppercaseFunctionNames(prog)
	if len(errs) == 0 {
		t.Fatal("uppercase function name was accepted; expected a diagnostic")
	}
	msg := strings.Join(errs, "\n")
	for _, want := range []string{"ADD", "uppercase", "lowercase kebab-case", "add"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("diagnostic missing %q: %s", want, msg)
		}
	}
}

func TestLowercaseFunctionNamePassesUppercaseCheck(t *testing.T) {
	prog := parseGlobalCase(t, `add = (a i64, b i64) (out i64) {
    out = a
}
print(add(1, 2).to-str())
`)
	if errs := checkUppercaseFunctionNames(prog); len(errs) > 0 {
		t.Fatalf("lowercase function name rejected: %v", errs)
	}
}

// 全大寫是常數的合法命名，不是函式綁定，不得被誤報。
func TestUppercaseConstantAccepted(t *testing.T) {
	prog := parseGlobalCase(t, `SEEDV []i64 = [12345]
add = (a i64) (out i64) {
    out = a
}
print(add(SEEDV[0]).to-str())
`)
	if errs := checkUppercaseFunctionNames(prog); len(errs) > 0 {
		t.Fatalf("uppercase constant rejected as a function: %v", errs)
	}
}

// `_` 前綴的函式名（私有函式）與編譯器合成名（含底線）不受此閘約束，
// 與 checkNaming 的豁免保持一致。
func TestUnderscoreFunctionNameAccepted(t *testing.T) {
	prog := parseGlobalCase(t, `_helper = (a i64) (out i64) {
    out = a
}
print(_helper(1).to-str())
`)
	if errs := checkUppercaseFunctionNames(prog); len(errs) > 0 {
		t.Fatalf("underscore-prefixed function name rejected: %v", errs)
	}
}

// merged program 上的檢查必須覆蓋 `#` 導入模組，不受「只有入口檔過 checker」限制。
func TestUppercaseFunctionNameInImportedModuleReported(t *testing.T) {
	prog := parseGlobalCase(t, `print(mylib.get().to-str())
`)
	mod := parseGlobalCase(t, `GET = () (v i64) {
    v = 7
}
`)
	for _, stmt := range mod.Statements {
		prog.Sem.SetModuleOwnerOf(stmt, "mylib")
		prog.Statements = append(prog.Statements, stmt)
	}
	errs := checkUppercaseFunctionNames(prog)
	if len(errs) == 0 {
		t.Fatal("uppercase function name in an imported module was not diagnosed")
	}
	if !strings.Contains(strings.Join(errs, "\n"), "GET") {
		t.Fatalf("diagnostic does not name the imported module's function: %v", errs)
	}
}
