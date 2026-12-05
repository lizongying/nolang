//go:build !wasm

package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeDiscardWorkspace 建立一個最小工作區：模組 `pair` 導出一個「兩個具名輸出
// 參數」的函式（`v []i64, r ?i64`），入口檔在**頂層** `_ <- [0..n)` 迴圈之後用
// `x, _ = pair.some-pair()` 丟棄第二個結果。
func writeDiscardWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("workspace.noml", "{\n  test: '/test'\n}\n")
	write("test/lib.no", "@/test/src/pair\n")
	// `n = v.len()` 是關鍵：被調者在寫之前**讀**自己的輸出參數，所以它必須拿到
	// 呼叫方的存儲（借槽路徑）。若被調者先寫後讀，整組本就不需要借，退化成
	// copy-back 也不會走到 `_` 的解析（回歸不會被觸發，測試形同虛設）。
	write("test/src/pair.no", `some-pair = () (v []i64, r ?i64) {
    n = v.len()
    v = with-cap(n)
    r = 7
}
`)
	write("main.no", `# /test/src/pair
_ <- [0..3): {
}
x []i64 = with-cap(0)
x, _ = pair.some-pair()
print(x.len())
`)
	return ws
}

// TestDiscardOutParamBorrowAfterBlankLoop 釘住「頂層 `_ <- [..]` 迴圈之後
// `x, _ = f()` 仍可借用輸出參數槽」。
//
// 回歸點：`_` 是**丟棄位**，不是變數。整組輸出參數走借槽路徑時，`identBorrowTarget`
// 曾把 `_` 當名字去 `borrowTargetByName("_")`，命中前一個 `_ <- [0..n)` 綁下的
// 迴圈變數槽（型別 i64 ≠ 結果參數的 `?i64`），於是整組判定「不能借」，退回
// `%cres`+copy-back 兜底並報 `z = f(z)` 誤診——即使被調者連參數都沒有。
//
// 這一條刻意走 `#` 模組導入的跨模組被調者：單檔（無 import）的同一形狀在
// h2m 內不復現（見 src/mir 無對應單元測試的原因），只有 CLI/合併後的路徑才觸發。
func TestDiscardOutParamBorrowAfterBlankLoop(t *testing.T) {
	ws := writeDiscardWorkspace(t)
	if _, err := BuildFile(filepath.Join(ws, "main.no"), BuildOptions{CheckOnly: true}); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "= f(z)") || strings.Contains(msg, "unborrowable") {
			t.Fatalf("`x, _ = pair.some-pair()` after a top-level `_ <- [..]` loop was "+
				"rejected as a self-aliasing output borrow (the `_` discard resolved to the "+
				"stale loop-variable slot): %v", err)
		}
		t.Fatalf("BuildFile failed: %v", err)
	}
}
