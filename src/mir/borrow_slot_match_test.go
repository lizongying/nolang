package mir

import "testing"

// A borrowed call (`z = f()` binding f's writable parameter group) lends the
// caller's slot z to the callee, which READS z's current value on entry before
// overwriting it. defUse must therefore record the lent slot as a USE, even
// though it is also the call's Dst. Without this, liveness thinks z dies at a
// match between two borrows of the same slot, insertDrops frees its payload in
// each match arm, and the next borrow reads a dangling pointer (double free).
func TestDefUseBorrowedCallTargetIsUse(t *testing.T) {
	// Block 1: a borrowed call defining v=7 from targets {7,8}, plus an
	// ordinary arg v=9. v=7 is defined by the call itself, so the ordinary
	// Args walk alone would NOT count it as a use.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1}},
		},
		Insts: []Inst{
			{},
			{
				ID:             1,
				Op:             OpCall,
				Dst:            7,
				Results:        []ValueID{7, 8},
				BorrowOutSlots: true,
				Args:           []ValueID{9},
				Block:          1,
			},
		},
	}
	_, use := m.defUse(1)
	for _, v := range []ValueID{7, 8} {
		if !use[v] {
			t.Errorf("borrowed call target v%d not recorded as a use; use=%v", v, use)
		}
	}
	if !use[9] {
		t.Errorf("ordinary call arg v9 not recorded as a use; use=%v", use)
	}
}

// The end-to-end regression for "borrow slot match is non-consuming". It
// compiles a self-contained program (no std imports) that borrows the same ?str
// slot twice with a match in between. The bug was in liveness: because the
// borrow call's target was never recorded as a use, the slot looked dead at the
// second borrow (liveIn empty), so insertDrops freed its payload in the match
// arms and the second borrow read a dangling pointer -> trace/BPT trap. This
// test asserts the fix at the liveness level, which is payload-layout
// independent (it does not hinge on inline vs boxed option lowering):
// the borrowed slot must be LIVE-IN to the block of the SECOND borrow call.
func TestBorrowedSlotMatchIsNonConsuming(t *testing.T) {
	src := `bump = () (v ?str) {
    s ?= v
    v = s
}
z ?str = 'abc'
z = bump()
z: {
    ok -> _

    -> _
}
z = bump()
`
	mod, _, diags := LowerHIR(parseHIR(t, src), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	var fn *Function
	for i := range mod.Funcs {
		if mod.Funcs[i].Name == "main" {
			fn = &mod.Funcs[i]
			break
		}
	}
	if fn == nil {
		t.Fatalf("synthetic main not found in MIR:\n%s", mod.String())
	}
	// Find the borrowed slot (Dst of the BorrowOutSlots calls to bump) and the
	// block of each borrow call.
	var slot ValueID = NoVal
	var borrowBlocks []BlockID
	for _, bid := range fn.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst.Op != OpCall || !inst.BorrowOutSlots || inst.Sym != "bump" {
				continue
			}
			if slot == NoVal {
				slot = inst.Dst
			} else if slot != inst.Dst {
				t.Fatalf("two borrows target different slots (%d vs %d); fixture changed", slot, inst.Dst)
			}
			borrowBlocks = append(borrowBlocks, bid)
		}
	}
	if slot == NoVal {
		t.Fatalf("no borrowed bump call found in main:\n%s", mod.String())
	}
	if len(borrowBlocks) != 2 {
		t.Fatalf("want exactly 2 borrowed bump calls, got %d:\n%s", len(borrowBlocks), mod.String())
	}
	// Guard against a vacuous test: the slot must actually own heap.
	if !mod.dropOwnsHeap(fn, slot) {
		t.Fatalf("borrowed slot %d does not own heap; fixture no longer exercises drop placement", slot)
	}
	liveIn, _ := mod.Liveness(fn)
	second := borrowBlocks[1]
	if !liveIn[second][slot] {
		t.Fatalf("borrowed slot %d is not live-in to second borrow block %d; liveness thinks it died at the match "+
			"(would-be double free). liveIn=%v\n%s", slot, second, liveIn[second], mod.String())
	}
	// LLVM emission must stay valid after the liveness change.
	if _, err := mod.EmitLLVM(); err != nil {
		t.Fatalf("EmitLLVM failed after lowering: %v\n%s", err, mod.String())
	}
}
