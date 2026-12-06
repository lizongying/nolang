package mir

// place_write_subject_test.go — place-match 寫主體（`a[i]: { ok -> it = v }`）
// 的 MIR 級回歸。
//
// 規則：寫與讀**同一條界**，沒有 append 位。
//
//	ok  iff  0 <= i < len        （讀取與寫主體共用）
//
// 下標寫只尋址已存在的元素，永不增長容器。增長是顯式操作（`push` /
// `with-len` / `.len = n`）。`i == len` 與 `i > len` 都是程式錯誤，走 err
// （code.index-out），len 不變。
//
// 歷史：門控先是 `i >= 0`（store 擴容到 i+1，`v[5] ?= 7` 靜默把 len 長到 6），
// 再是 `0 <= i <= len`（允許 append 位）。兩者都已移除 —— 寫主體現在直接走
// lowerSafeIndexAt，與讀共用 idx.* 塊。
//
// 兩條不變量：
//   - 寫主體（非可證下標）必須走 idx.* 塊，且不得再出現 pwo.* 這套寫專用門控。
//   - 門控比較用 `<`，不是 `<=`：出現 `<=` 就意味著 append 位又回來了。

import "testing"

func TestPlaceWriteSubjectSharesTheReadGate(t *testing.T) {
	src := `foo = (v []i64) () {
    v[3]: {
        ok -> it = 7
        -> _
    }
}
main = () {
    w []i64 = with-len(1)
    foo(w)
}`
	m := lowerSrc(t, src)
	if !hasBlockNamed(m, "idx.ok") || !hasBlockNamed(m, "idx.none") || !hasBlockNamed(m, "idx.merge") {
		t.Fatalf("place-write subject did not lower via lowerSafeIndexAt (missing idx.ok/idx.none/idx.merge)")
	}
	if hasBlockNamed(m, "pwo.ok") || hasBlockNamed(m, "pwo.read") || hasBlockNamed(m, "pwo.zero") {
		t.Fatalf("place-write subject still uses a write-specific gate (pwo.*); read and write must share one predicate")
	}
	if mirCountOp(m, OpLe) != 0 {
		t.Fatalf("place-write subject compares with `<=`; the append position `i == len` must be an error again")
	}
}

func TestFixedArraySubjectKeepsSafeIndexBlocks(t *testing.T) {
	// 局部固定陣列（陣列「參數」會退化成 slice，故不用參數形態）。下標用參數 i，
	// 與 mir/d9_write_bce_test.go 用例 C 同構。
	src := `foo = (i i64) () {
    a [4]i64 = [0, 0, 0, 0]
    a[i]: {
        ok -> it = 7
        -> _
    }
}
main = () {
    foo(3)
}`
	m := lowerSrc(t, src)
	if !hasBlockNamed(m, "idx.ok") || !hasBlockNamed(m, "idx.none") || !hasBlockNamed(m, "idx.merge") {
		t.Fatalf("fixed-array place-write subject lost the lowerSafeIndex blocks")
	}
	if hasBlockNamed(m, "pwo.ok") {
		t.Fatalf("fixed-array place-write subject wrongly routed to a write-specific gate")
	}
}
