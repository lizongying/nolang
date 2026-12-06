package mir

// place_write_subject_test.go — place-match 寫主體（`a[i]: { ok -> it = v }`）
// 的 MIR 級回歸。
//
// 規則：寫比讀多**一個**合法位置 —— append 位 `i == len`（建立下一個元素，
// 等同 push）。除此之外與讀取同一條界：
//
//	ok  iff  0 <= i <= len        （寫主體）
//	ok  iff  0 <= i <  len        （讀取）
//
// `i > len` 是程式錯誤，走 err（code.index-out）。歷史上寫主體的門控是
// `i >= 0`，於是 `v []i64 = with-len(2); v[5] ?= 7` 靜默把 len 長到 6 ——
// 沒有錯誤、沒有診斷、出現一個沒人寫過的長度。本檔釘住它不再發生。
//
// 兩條不變量：
//   - slice 寫主體（非可證下標）：必須走 pwo.* 塊（ok 條件含 `idx <= len`），
//     且不得出現純讀語義的 idx.* 塊（那會連 append 位一起判越界）。
//   - 固定陣列寫主體（非可證下標）：走 idx.* 塊 —— 定長陣列沒有 append 位。

import "testing"

func TestPlaceWriteSubjectAllowsAppendPositionOnly(t *testing.T) {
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
	if !hasBlockNamed(m, "pwo.ok") || !hasBlockNamed(m, "pwo.none") || !hasBlockNamed(m, "pwo.merge") {
		t.Fatalf("slice place-write subject did not lower via lowerPlaceWriteSubject (missing pwo.ok/pwo.none/pwo.merge)")
	}
	if hasBlockNamed(m, "idx.ok") || hasBlockNamed(m, "idx.none") || hasBlockNamed(m, "idx.merge") {
		t.Fatalf("slice place-write subject used the read gate (idx.*); the append position `i == len` must stay legal for a write")
	}
	// The gate must compare against len with `<=` (append allowed) and `>= 0`.
	if mirCountOp(m, OpLe) == 0 {
		t.Fatalf("slice place-write subject never compares idx <= len; a jump write would be accepted again")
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
		t.Fatalf("fixed-array place-write subject wrongly routed to the append-aware write gate")
	}
}
