//go:build !wasm

package build

// ─────────────────────────────────────────────────────────────────────────────
// 一個 `?POD` 的析構不得讓 option 槽逃逸。
//
// 析構 helper 原本收 `%option*`。只要有一個 call site 傳位址，mem2reg/SROA 就
// 再也無法把那個槽提升成 SSA —— 於是**每次下標讀取**都要付「tag store + payload
// store」，再加上守衛與呼叫的管線。2000 元素冒泡探針（`tmp/b4/bench2.no`）上，
// 內層循環 47 條指令裡有 8 條是這種 store、2 條是這類 load、2 條是這個 call。
//
// `optionHelperSplit` 早一步把 tag 測試 inline 了，但 `.slow` 那半仍收位址，逃逸
// 照舊。這裡把「唯一要釋放的東西」——err 盒指標，也就是 payload 的第 0 個 word
// ——改成按值傳：守衛已經載入它並證明非空，`.slow` 不需要別的東西。
//
// 門禁看的是**未經 opt** 的 IR（見 emitIR 的註解）：要釘住「編譯器發了什麼」。
// ─────────────────────────────────────────────────────────────────────────────

import (
	"strings"
	"testing"
)

// podOptionDropSource：`v` 由 `with-cap` + `push` 建立，長度不可靜態確定，所以
// `v[k]` 走完整的守衛 + option 物化 + 析構路徑；`-> _` 讓 err 臂丟棄（不逃逸到
// 使用者碼），因此必然生成 `?i64` 的析構 helper。
const podOptionDropSource = `run = () (r ?no) {
    r = nil
    v []i64 = with-cap(8)
    k <- [0..8): {
        v.push(k)
    }
    s = 0
    k <- [0..8): {
        v[k]: {
            ok -> s = s + it
            -> _
        }
    }
    print('{s}')
}

run() (_)
`

func TestPODOptionDropPassesTheBoxByValue(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}
	ws := t.TempDir()
	t.Setenv("NOLANG_AST_CACHE_OFF", "1")
	t.Setenv("NOLANG_MIR_OPT", "")
	t.Setenv("NOLANG_OPT_LEVEL", "")

	ir := emitIR(t, ws, "poddrop", podOptionDropSource)

	if !strings.Contains(ir, "define void @__nolang_opt_drop_i64.slow(i64 %raw)") {
		t.Fatalf("the ?i64 drop body does not take the box pointer by value — " +
			"the option slot escapes again, so mem2reg cannot promote it and every " +
			"subscript read pays a tag store + a payload store")
	}
	if strings.Contains(ir, "@__nolang_opt_drop_i64.slow(%") {
		t.Fatalf("a call site still passes %%option* to the ?i64 drop body; " +
			"the box pointer must go in by value (see the guard in emitOptionDrop)")
	}
	if !strings.Contains(ir, "@__nolang_opt_drop_i64.slow(i64 %") {
		t.Fatalf("no call site passes the box pointer by value — the fixture no " +
			"longer reaches the split drop path, so this gate cannot see it")
	}
}
