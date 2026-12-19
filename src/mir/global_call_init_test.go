package mir

import "testing"

// A GLOBAL-STYLE container initialized by a runtime call and referenced from a
// helper function must be module storage (BUG: it used to be inlined into the
// synthetic main as a local %vec, while the helper resolved the same name to a
// void const — "vec.push: needs receiver and element").
//
//	BUF []i64 = with-len(0)
//	add = (v i64) { BUF.push(v) }
//	add(7)
//
// The language reference requires module-level data to use an uppercase name
// (docs/docs/lang/syntax.md; isGlobalStyleName), so a lowercase call-initialized
// binding is a main-local by design and is NOT covered here.
func TestGlobalCallInitIsNotInlinedIntoMain(t *testing.T) {
	mod := lowerForTest(t, `BUF []i64 = with-len(0)
add = (v i64) {
    BUF.push(v)
}
add(7)
print(BUF.len().to_str())
`)
	slot := globalSlotNamed(t, mod, "BUF")
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatalf("synthetic main not found in lowered module:\n%s", mod.String())
	}
	if !funcReferencesValue(mod, fid, slot) {
		t.Fatalf("synthetic main never references module global `BUF` (value %d): a "+
			"with-len-initialized global was inlined as a local %%vec, so the helper `add` "+
			"pushes into a different (empty) global.\n%s", slot, mod.String())
	}
}

// The with-len(N) initializer of a referenced module global must actually run
// and write its sized %%vec into @BUF. Registering the global without executing
// the initializer leaves it as zeroinitializer (len 0), so BUF[N-1] is OOB and
// helper functions observe an empty vector even though the source asked for N.
func TestGlobalCallInitWritesSizedVecIntoGlobal(t *testing.T) {
	mod := lowerForTest(t, `BUF []i64 = with-len(3)
mark = () {
    BUF[0] = 10
    BUF[1] = 20
    BUF[2] = 30
}
mark()
print(BUF[2].to_str())
`)
	slot := globalSlotNamed(t, mod, "BUF")
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatalf("synthetic main not found:\n%s", mod.String())
	}
	// main must (a) emit a with-len call and (b) move the result into @BUF.
	if n := funcCallCount(mod, fid, "with-len"); n < 1 {
		t.Fatalf("synthetic main emits %d with-len call(s), want >= 1 — the global's "+
			"size initializer was dropped.\n%s", n, mod.String())
	}
	if n := globalWriteBackMoves(mod, "main", slot); n < 1 {
		t.Fatalf("synthetic main performs %d move(s) into module global `BUF` (value %d), "+
			"want >= 1 — with-len's sized %%vec never reached the global.\n%s", n, slot, mod.String())
	}
}

// funcCallCount counts OpCall instructions in fid whose symbol text contains sym.
func funcCallCount(mod *Module, fid FuncID, sym string) int {
	f := mod.Func(fid)
	if f == nil {
		return 0
	}
	n := 0
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst != nil && inst.Op == OpCall && containsFold(inst.Sym, sym) {
				n++
			}
		}
	}
	return n
}

func containsFold(s, sub string) bool {
	if sub == "" {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A top-level empty-slice binding (`S []T = []`) referenced from a helper
// function must be module storage, not a local of the synthetic main.
//
// Before the fix, fixedArrayConstGlobalType returned "" for an empty literal
// (zero elements to fold), so the binding fell through to the
// isUnsafeInlineType skip and synthesizeMainForTopLevel inlined it as a local
// %vec. A helper then resolved `S` to a void const, dropping the receiver of
// `S.push(...)` and failing codegen with "vec.push: needs receiver and
// element" (cgy953iu):
//
//	S []i64 = []
//	reset = () { S = [] }
//	run = () { reset(); S.push(1) }
//	run()
//
// The binding's %vec type CAN hold a valid static constant (zeroinitializer:
// len 0, cap 0, data null), so registering it is safe.
func TestGlobalEmptySliceInitKeepsReceiver(t *testing.T) {
	mod := lowerForTest(t, `S []i64 = []
reset = () {
    S = []
}
run = () {
    reset()
    S.push(1)
}
run()
`)
	slot := globalSlotNamed(t, mod, "S")
	fid, ok := mod.FuncByName["run"]
	if !ok {
		t.Fatalf("function run not found in lowered module:\n%s", mod.String())
	}
	if !funcReferencesValue(mod, fid, slot) {
		t.Fatalf("run never references module global S (value %d): the empty-slice "+
			"binding was inlined into main, so S.push lost its receiver.\n%s", slot, mod.String())
	}
	pushArgs := funcVecPushArgs(mod, fid)
	if len(pushArgs) != 1 || len(pushArgs[0]) != 2 {
		t.Fatalf("run emits %d push call(s) with arg counts %v, want exactly one "+
			"with 2 args (receiver + element); a 1-arg push is the lost-receiver "+
			"defect.\n%s", len(pushArgs), argCounts(pushArgs), mod.String())
	}
	if pushArgs[0][0] != slot {
		t.Fatalf("push receiver is value %d, want module global S (value %d).\n%s",
			pushArgs[0][0], slot, mod.String())
	}
}

// funcVecPushArgs returns the Args of every push call in fid.
func funcVecPushArgs(mod *Module, fid FuncID) [][]ValueID {
	f := mod.Func(fid)
	if f == nil {
		return nil
	}
	var out [][]ValueID
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst != nil && inst.Op == OpCall && containsFold(inst.Sym, "push") {
				out = append(out, append([]ValueID(nil), inst.Args...))
			}
		}
	}
	return out
}

func argCounts(calls [][]ValueID) []int {
	out := make([]int, len(calls))
	for i, c := range calls {
		out[i] = len(c)
	}
	return out
}

// A top-level slice literal whose elements cannot fold into a fixed array
// (`S []str = ['']`) must still be module storage when a helper reads it, and
// its initializer must RUN in the synthetic main so the owned %vec is written
// into @S. Before the fix the binding was skipped entirely (no LLVM constant
// fold), synthesizeMain inlined it as a local, and the helper resolved `S` to
// a void const — `S[0]` / `S.len()` then failed with "len/cap unsupported on
// void" (m1rcg000):
//
//	S []str = ['']
//	run = () { S[0]: { ok -> it = 'hi'  -> _ } }
//	run()
func TestGlobalUnfoldableSliceLitKeepsReceiver(t *testing.T) {
	mod := lowerForTest(t, `S []str = ['']
run = () {
    S[0]: {
        ok -> it = 'hi'

        -> _
    }
}
run()
`)
	slot := globalSlotNamed(t, mod, "S")
	fid, ok := mod.FuncByName["run"]
	if !ok {
		t.Fatalf("function run not found in lowered module:\n%s", mod.String())
	}
	if !funcReferencesValue(mod, fid, slot) {
		t.Fatalf("run never references module global S (value %d): the unfoldable "+
			"slice literal was inlined into main, so S[0] lost its receiver.\n%s", slot, mod.String())
	}
	// The initializer must still execute: main has to build a %vec and move it
	// into @S, otherwise the global stays zeroinitializer for every helper.
	if n := globalWriteBackMoves(mod, "main", slot); n < 1 {
		t.Fatalf("synthetic main performs %d move(s) into module global S (value %d), "+
			"want >= 1 — the slice literal's vector never reached the global.\n%s", n, slot, mod.String())
	}
}
