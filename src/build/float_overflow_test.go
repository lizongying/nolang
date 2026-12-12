package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFloatCase 把 src 寫成一個最小工作區並回傳主檔路徑。
func writeFloatCase(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "workspace.noml"), []byte("{ test: '.' }"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "main.no")
	if err := os.WriteFile(mainPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return mainPath
}

// floatLints 依 trace id 篩選 vet 結果。
func floatLints(t *testing.T, mainPath string) map[string]int {
	t.Helper()
	lints, err := VetFileWithLints(mainPath, BuildOptions{})
	if err != nil {
		t.Fatalf("vet failed: %v", err)
	}
	out := map[string]int{}
	for _, l := range lints {
		out[l.TraceID]++
	}
	return out
}

// TestFloatMultiAssignTargetsNotIntegerOverflow 釘住誤報迴歸：
//
//	p, q = fracs(2.0)   ; fracs 回傳 (f64, f64)
//	v = p + q
//
// 這兩個目標在 AST 上沒有型別節點（多返回值解構），型別只由 lowering 依被呼叫者
// 的回傳型別登記進語義副表，頂層語句還會被 appendTopLevelStatements 改寫成巢狀
// 呼叫 `fracs(2.0)(p, q)`。修復前宣告表拿不到 p/q 型別 → 保守假定有號整數 →
// `p + q` 被報成「integer `a OP b` has no `#{overflow}`」（ovfhndld / xmicjezl）。
//
// 修復後同一個站點必須被判成**浮點**：只准出現 fltovflw（浮點溢出行為未聲明），
// 一個整數域 trace 都不准有。
func TestFloatMultiAssignTargetsNotIntegerOverflow(t *testing.T) {
	src := `fracs = (x f64) (r0 f64, r1 f64) {
    half = x * 0.5
    r0 = half
    r1 = x + half
}

p, q = fracs(2.0)
v = p + q
print(v.to-str())
`
	mainPath := writeFloatCase(t, src)
	got := floatLints(t, mainPath)
	for _, trace := range []string{"ovfhndld", "xmicjezl", "8t1jaj02"} {
		if n := got[trace]; n != 0 {
			t.Fatalf("%s reported %d time(s) for a pure float `p + q` (multi-assign targets lost their declared type)", trace, n)
		}
	}
	if got["fltovflw"] == 0 {
		t.Fatalf("expected fltovflw (float overflow behaviour undeclared), got %v", got)
	}
}

// TestFloatOverflowInfSilencesHint：`#{overflow = inf}` 是顯式接受 IEEE 的聲明，
// 語義與未標註相同，但診斷必須消失（否則「明示意圖」毫無回報）。
func TestFloatOverflowInfSilencesHint(t *testing.T) {
	src := `sq = (x f64) (r f64) {
    #{overflow=inf}
    r = x * x
}
print(sq(3.0).to-str())
`
	got := floatLints(t, writeFloatCase(t, src))
	if n := got["fltovflw"]; n != 0 {
		t.Fatalf("fltovflw still reported %d time(s) under #{overflow=inf}", n)
	}
}

// TestFloatOverflowErrorRunsCheck：`#{overflow = error}` 讓該運算的結果成為
// `?f64`，codegen 必須發出非有限檢查（x - x 與 0.0 的 fcmp uno），而不是裸 fdiv。
// 這裡用 IR 斷言：有 `fcmp uno` 才算運行期兌現；只有 ?f64 型別而沒有檢查會讓
// `1.0 / 0.0` 靜默變成 `ok +Inf`。
func TestFloatOverflowErrorRunsCheck(t *testing.T) {
	src := `div-f = (a f64, b f64) (r ?f64) {
    #{overflow=error}
    v = a / b
    r = v
}

x ?f64 = div-f(1.0, 0.0)
s = x: {
    ok -> it.to-str()
    -> 'err'
}
print(s)
`
	mainPath := writeFloatCase(t, src)
	got := floatLints(t, mainPath)
	if n := got["fltovflw"]; n != 0 {
		t.Fatalf("fltovflw reported %d time(s) under #{overflow=error} (already declared)", n)
	}
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(src)
	if err != nil {
		t.Fatalf("compile error: %v", err)
	}
	if !strings.Contains(ir, "fcmp uno") {
		t.Fatalf("expected a non-finite check (`fcmp uno`) for #{overflow=error}, got IR without it")
	}
	if strings.Contains(ir, "fcmp uno") && !strings.Contains(ir, "nolang_errmsg_float_overflow") {
		t.Fatalf("non-finite check emitted without the float-overflow error message global")
	}
}

// TestFloatModeOnIntegerArithmeticReported：`inf` / `error` 只對浮點有意義。
// 落在整數運算上時必須報 fltovfms（否則註解靜默無效：整數側把它當「已標註」
// 而跳過 ovfhndld，浮點側又找不到浮點站點）。
func TestFloatModeOnIntegerArithmeticReported(t *testing.T) {
	src := `f = (a i64, b i64) (r i64) {
    #{overflow=inf}
    print(a.to-str())
    r = a
}
print(f(1, 2).to-str())
`
	got := floatLints(t, writeFloatCase(t, src))
	if n := got["fltovfms"]; n == 0 {
		t.Fatalf("expected fltovfms for `#{overflow=inf}` on a non-float statement, got %v", got)
	}
}
