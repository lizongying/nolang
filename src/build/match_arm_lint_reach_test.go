//go:build !wasm

package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 本檔釘住「nolang-match-arm（chbx2waz）在 merged 程式上真的報得出」。
//
// 背景：該規則長期不給診斷填 File，而 finalizeLintResults 會丟棄 File 為空的診斷
// ——於是只要主檔導入任何模組（std 也算），規則在 `no vet` 上就整條靜默，只有
// 單檔 LSP 路徑靠行號回退才看得到。單元測試（checker 套件只 ParseProgram）測不出
// 這一點，必須走真正的合併管線。
//
// 同時釘住另一半口徑：`#{overflow = wrap|...}` 管轄的算術不報（使用者的聲明），
// 而**沒有**注解的同樣算術必須報 —— 只看「有沒有診斷」而不看「該不該有」，規則
// 被整條關掉也測得過。

// vetTempMain 把 src 寫成臨時主檔並跑合併 vet，回傳全部 lint。
func vetTempMain(t *testing.T, src string) (path string, lines []string, lints []lintResultView) {
	t.Helper()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.no")
	if err := os.WriteFile(mainPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workspace.noml"), []byte("{ test: '.' }"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := VetFileWithLints(mainPath, BuildOptions{})
	if err != nil {
		t.Fatalf("vet failed: %v", err)
	}
	out := make([]lintResultView, 0, len(res))
	for _, l := range res {
		out = append(out, lintResultView{
			file: l.File, line: l.Line, trace: l.TraceID, severity: string(l.Severity),
		})
	}
	return mainPath, strings.Split(src, "\n"), out
}

type lintResultView struct {
	file     string
	line     int
	trace    string
	severity string
}

// countArmLints 統計 match-arm 規則的兩類診斷（並可印出全部，便於失敗時排查）。
func countArmLints(lints []lintResultView) (should, unreach int) {
	for _, l := range lints {
		switch l.trace {
		case "chbx2waz":
			should++
		case "fw8rehzu":
			unreach++
		}
	}
	return should, unreach
}

// TestMatchArmLintSurvivesMerge：帶 std 的 merged 程式下，未注解的算術 + 空兜底臂
// 必須報 chbx2waz，且診斷歸因到真正的來源檔與行號。
func TestMatchArmLintSurvivesMerge(t *testing.T) {
	const src = `f = (x i64, y i64) (res i64) {
    t = x + y
    v = t: {
        ok -> it

        ->
    }
    res = v
}

entry = () {
    print(f(1, 2))
}
`
	path, lines, lints := vetTempMain(t, src)
	should, _ := countArmLints(lints)
	if should != 1 {
		t.Fatalf("expected exactly 1 chbx2waz on merged program, got %d; lints=%+v", should, lints)
	}

	// 診斷錨點是 match 本身（`v = t: {` 那一行）。
	wantLine := 0
	for i, ln := range lines {
		if strings.Contains(ln, "v = t: {") {
			wantLine = i + 1
			break
		}
	}
	if wantLine == 0 {
		t.Fatal("fixture 找不到 match 那一行")
	}
	for _, l := range lints {
		if l.trace != "chbx2waz" {
			continue
		}
		if l.file == "" {
			t.Error("診斷沒有來源檔（會被 merged 程式丟棄）")
		}
		if !strings.HasSuffix(l.file, "main.no") {
			t.Errorf("診斷歸因到 %q，應為主檔", l.file)
		}
		if l.line != wantLine {
			t.Errorf("診斷行號 %d，應為 %d", l.line, wantLine)
		}
	}
	_ = path
}

// TestMatchArmLintSilentForWrappedArith：同一形態加上 `#{overflow=wrap}` 後必須
// 完全靜默 —— 這正是 rust2no 的生成碼形態，若報，`no vet --strict` 在轉譯產物上
// 永遠紅。
func TestMatchArmLintSilentForWrappedArith(t *testing.T) {
	const src = `f = (x i64, y i64) (res i64) {

    #{overflow=wrap}
    t = x + y
    v = t: {
        ok -> it

        ->
    }
    res = v
}

entry = () {
    print(f(1, 2))
}
`
	_, _, lints := vetTempMain(t, src)
	if should, unreach := countArmLints(lints); should != 0 || unreach != 0 {
		t.Fatalf("wrapped arith must be silent, got should=%d unreach=%d; lints=%+v", should, unreach, lints)
	}
}
