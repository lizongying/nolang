package mir

import (
	"strings"
	"testing"
)

// Regression tests for the two halves of the owned-struct write-through leak
// (`local[1]: { ok -> it = alt }` on a `[]inner` where `inner { text str }`):
//
//   1. A match-arm rebind of a struct local (`it = alt`) overwrites the old
//      binding without dropping it — the unboxed option payload's cloned `str`
//      leaf leaked (LSan 20 B). Root cause: lowerAssignNode's KIdent path
//      tested isOwnedLocal(slot), which is false for a struct (Type.Owned is
//      the lowerer's alias signal and deliberately excludes structs), instead
//      of rebindOwnsHeap(slot) which adds owned-leaf / pointer-field structs.
//
//   2. emitIndexStore overwrote a struct element's slot without releasing the
//      previous element's owned leaves (LSan 20 B). cloneStructElemLeaves
//      deep-clones the incoming element AFTER the store, so the symmetric
//      pre-store drop was missing.
//
// Both are invisible to stdout (the program prints the right answer either
// way) and show up only as LSan leaks, so the assertions are on MIR / IR.

// structRebindArmSrc 是 match 臂内 struct 重绑定的最小源：`it` 是 option 解包
// 出来的 inner 绑定，`it = alt` 覆盖它——旧值带 owned str 叶子。
const structRebindArmSrc = `
inner { text str }

main = () {
    a []inner = []
    e inner
    e.text = 'v-1'
    a.push(e)
    alt inner
    alt.text = 'mutated'
    a[0]: {
        ok -> it = alt

        -> _
    }
    s = a[0]: {
        ok -> it

        -> _
    }
    print(s.text)
}
`

// armRebindValue finds the value bound by the match arm's `it = alt` and the
// instruction index of the EmitMoveInto that rebinds it. The arm lowers to
// "unbox the option payload into a fresh slot, then move alt into that slot";
// the index store of `it` back into the container names the same value.
func armRebindValue(mod *Module, f *Function) ([]*Inst, int, ValueID) {
	var insts []*Inst
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			if inst := mod.Inst(iid); inst != nil {
				insts = append(insts, inst)
			}
		}
	}
	// Locate the index store whose stored value was defined by a fresh move
	// (the arm's `it = <alt>` produces `move dst=0 args=[src dst]` right
	// before the store).
	for i, inst := range insts {
		if inst.Op != OpIndexStore || len(inst.Args) < 3 {
			continue
		}
		v := inst.Args[2]
		for j := i - 1; j >= 0; j-- {
			prev := insts[j]
			if prev.Op != OpMove || len(prev.Args) != 2 || prev.Args[1] != v {
				continue
			}
			// Only an EmitMoveInto whose destination was ALREADY defined
			// (a rebind, not the first binding) must carry a pre-drop.
			for k := 0; k < j; k++ {
				if insts[k].Dst == v {
					return insts, j, v
				}
			}
		}
	}
	return insts, -1, NoVal
}

// TestStructRebindThroughMatchArmDropsOldBinding pins fix 1: the struct rebind
// must emit an OpDrop of the destination slot BEFORE the moving store.
func TestStructRebindThroughMatchArmDropsOldBinding(t *testing.T) {
	mod := lowerForTest(t, structRebindArmSrc)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatal("main not found in lowered module")
	}
	f := mod.Func(fid)
	insts, moveIdx, dst := armRebindValue(mod, f)
	if moveIdx < 0 {
		t.Fatalf("no arm rebind (two-operand OpMove into an already-defined slot) found:\n%s", mod.DumpAnnotated())
	}
	for i := 0; i < moveIdx; i++ {
		if insts[i].Op == OpDrop && len(insts[i].Args) > 0 && insts[i].Args[0] == dst {
			return
		}
	}
	t.Errorf("struct rebind does not free the destination's old fields: no OpDrop of value %d before the OpMove at index %d (leak).\n%s",
		dst, moveIdx, mod.DumpAnnotated())
}

// TestStructRebindThroughMatchArmKillSwitchRestoresLeak makes sure the test
// above is coupled to the fix predicate: with the kill switch flipped the
// lowering must go back to not dropping the old binding (otherwise the test
// would pass for an unrelated reason).
func TestStructRebindThroughMatchArmKillSwitchRestoresLeak(t *testing.T) {
	old := rebindOwnedStructFix
	rebindOwnedStructFix = false
	defer func() { rebindOwnedStructFix = old }()

	mod := lowerForTest(t, structRebindArmSrc)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatal("main not found in lowered module")
	}
	f := mod.Func(fid)
	insts, moveIdx, dst := armRebindValue(mod, f)
	if moveIdx < 0 {
		t.Fatalf("no arm rebind found:\n%s", mod.DumpAnnotated())
	}
	for i := 0; i < moveIdx; i++ {
		if insts[i].Op == OpDrop && len(insts[i].Args) > 0 && insts[i].Args[0] == dst {
			t.Fatalf("kill switch: expected NO pre-rebind OpDrop of value %d, but found one at index %d", dst, i)
		}
	}
}

// indexStoreStructOwnSrc 是 struct 元素写入的最小源：a[0] 的旧元素带 owned
// str 叶子，`a[0] = b` 必须释放旧叶子再深拷贝新叶子。
const indexStoreStructOwnSrc = `
inner { text str }

main = () {
    a []inner = []
    e inner
    e.text = 'x'
    a.push(e)
    b inner
    b.text = 'y'
    a[0] = b
    print(a[0].text)
}
`

// indexStorePlainStructSrc is the negative control: a struct with no owned
// leaf fields needs no destructor at the element store (zero cost preserved).
const indexStorePlainStructSrc = `
plain { n i64 }

main = () {
    a []plain = []
    e plain
    e.n = 1
    a.push(e)
    b plain
    b.n = 2
    a[0] = b
    print(a[0].n)
}
`

// TestIndexStoreStructElemDropsOldOwner pins fix 2: storing a struct element
// must call the recursive struct destructor on the overwritten element's slot
// (`%ep` — the element address the store writes to).
func TestIndexStoreStructElemDropsOldOwner(t *testing.T) {
	ir := mustEmit(t, indexStoreStructOwnSrc)
	main := irFunc(ir, "_nolang_main")
	if !strings.Contains(ir, "define void @__nolang_drop_inner(") {
		t.Fatalf("no @__nolang_drop_inner helper was emitted:\n%s", main)
	}
	if !strings.Contains(main, "call void @__nolang_drop_inner(%inner* %ep") {
		t.Errorf("the struct-element index store does not drop the overwritten element:\n%s", main)
	}
}

// TestIndexStoreStructElemKillSwitchRestoresLeak flips the switch and checks
// the pre-store drop disappears.
func TestIndexStoreStructElemKillSwitchRestoresLeak(t *testing.T) {
	old := indexStoreStructDropFix
	indexStoreStructDropFix = false
	defer func() { indexStoreStructDropFix = old }()

	ir := mustEmit(t, indexStoreStructOwnSrc)
	main := irFunc(ir, "_nolang_main")
	if strings.Contains(main, "call void @__nolang_drop_inner(%inner* %ep") {
		t.Errorf("kill switch: expected NO element drop call in main, but found one:\n%s", main)
	}
}

// TestIndexStorePlainStructElemStaysDropFree is the negative control: a struct
// without owned leaves must not gain a drop call at its element store.
func TestIndexStorePlainStructElemStaysDropFree(t *testing.T) {
	ir := mustEmit(t, indexStorePlainStructSrc)
	main := irFunc(ir, "_nolang_main")
	if strings.Contains(main, "__nolang_drop_plain") {
		t.Errorf("a plain struct element store emitted a drop (should be free):\n%s", main)
	}
}
