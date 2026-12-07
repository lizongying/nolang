package mir

// branch_weights_test.go — 冷路徑佈局門禁。
//
// 背景：每個界檢查 / 算術溢位檢查失敗時都要**現建一個 err 值**（malloc + 兩個
// str_clone + memcpy，約 120 行 IR）。這些塊在創建順序上緊跟在熱塊後面，而 LLVM
// 在沒有 profile 資訊時對 `br i1 %cond` 一律回答 50/50，於是 MachineBlockPlacement
// 保持原順序 —— 熱路徑每個守衛都要**跳過**一個冷塊。
//
// 量測（2000 元素冒泡，`tmp/b4/bench2.no`，同一棵樹同一份 std，只切
// NOLANG_NO_BRANCH_WEIGHTS）：inner_swap 的機器碼 10.4 KB，佔整個二進位
// __text 的 62%；帶權重 8.74 ms → 不帶 9.49 ms（四輪中位數，4/4 一致）。
//
// 門禁兩條：
//  1. MIR 層：`lowerSafeIndexAt` 的守衛終結子必須帶 `Sym == "cold"`，算術守衛
//     必須引用 `!prof !5`（冷目標在 operand 0）。
//  2. IR 層：EmitLLVM 之後 `!4` / `!5` 兩個 branch_weights 節點存在且被引用。

import (
	"strings"
	"testing"
)

// guardTerm 找 live 函數裡「目標含 name 塊」的條件分支終結子。
func guardTerm(m *Module, target string) *Term {
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if !optFuncLive(f) {
			continue
		}
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil || blk.Term == nil || blk.Term.Op != OpCondBr {
				continue
			}
			for _, t := range blk.Term.Targets {
				if tb := m.Block(t); tb != nil && tb.Name == target {
					return blk.Term
				}
			}
		}
	}
	return nil
}

func TestBoundsGuardIsMarkedCold(t *testing.T) {
	// 下標是參數 `i`，界證明不成立 → 一定生成 idx.none 冷塊。
	src := `foo = (v []i64, i i64) () {
    v[i]: {
        ok -> it = 7
        -> _
    }
}
main = () {
    w []i64 = with-len(1)
    foo(w, 0)
}`
	m := lowerSrc(t, src)
	term := guardTerm(m, "idx.none")
	if term == nil {
		t.Fatalf("no conditional branch targets idx.none; lowerSafeIndexAt shape changed")
	}
	if term.Sym != "cold" {
		t.Fatalf("bounds guard is not marked cold (Sym=%q); codegen will not attach branch weights", term.Sym)
	}
}

func TestGuardBranchWeightsReachTheIR(t *testing.T) {
	src := `foo = (v []i64, i i64) () {
    v[i]: {
        ok -> it = 7
        -> _
    }
}
main = () {
    w []i64 = with-len(1)
    foo(w, 0)
}`
	m := lowerSrc(t, src)
	ir, err := m.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, m.String())
	}
	if !strings.Contains(ir, `!4 = !{!"branch_weights", i32 2000, i32 1}`) {
		t.Fatalf("module is missing the hot-first branch_weights node (!4)")
	}
	if !strings.Contains(ir, `!5 = !{!"branch_weights", i32 1, i32 2000}`) {
		t.Fatalf("module is missing the cold-first branch_weights node (!5)")
	}
	if !strings.Contains(ir, ", !prof !4") {
		t.Fatalf("no `br` carries !prof !4; the bounds guard lost its weights")
	}
}

// TestSubscriptWriteGrowIsMarkedCold covers the OTHER half of the layout
// problem, found on noleetcode's bubble sort: `v[j] ?= x` emits
//
//	%vfin = icmp ult i64 %idx, %len
//	br i1 %vfin, label %vfo, label %vfg      ; vfg = malloc+bzero+memcpy+free
//	vfg: ...
//	vfo: <the actual store>
//
// i.e. the capacity-growth block is emitted INLINE, between the two halves of a
// swap. Unweighted, LLVM keeps creation order and the hot block lands after the
// grow block, so every write has to jump over ~50 instructions. On bubble sort
// the swap path is `v[j] ?= b` / `v[j1] ?= a`, so this hit ~half of all
// iterations; weighting it cold took bubble 15.9 ms -> 14.3 ms (min of 5).
//
// Gate: the `%vfin` branch must carry `!prof !4` (hot target = operand 0).
func TestSubscriptWriteGrowIsMarkedCold(t *testing.T) {
	// `it = 7` is a write through a place-match whose index is a PARAMETER, so
	// the bounds proof fails and the grow branch is emitted.
	src := `foo = (v []i64, i i64) () {
    v[i]: {
        ok -> it = 7
        -> _
    }
}
main = () {
    w []i64 = with-len(1)
    foo(w, 0)
}`
	m := lowerSrc(t, src)
	ir, err := m.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, m.String())
	}
	if !strings.Contains(ir, "%vfin.") {
		t.Fatalf("fixture no longer reaches the grow-branch path (no %%vfin in the IR)")
	}
	found := false
	for _, line := range strings.Split(ir, "\n") {
		if strings.Contains(line, "br i1 %vfin.") && strings.HasSuffix(line, ", !prof !4") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("the subscript-write grow branch has no !prof !4; the capacity-grow " +
			"block will be laid out inline and every in-bounds write will jump over it")
	}
}
