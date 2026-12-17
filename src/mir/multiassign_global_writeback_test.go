package mir

import "testing"

// Regression guard for r02-loop-double-bind: a MULTI-target assignment whose
// left-hand side is a module-level global must write back into the global's
// storage, exactly like a single-target assignment does.
//
// THE BUG
// -------
// `i, _ = bump(i)` inside a loop lowers through lowerMultiAssign ->
// bindTarget. bindTarget only looked in l.locals; when the target name was NOT a
// local but a module global (top-level `i = 0`), it fell through to
// `l.locals[nm] = v`, creating a fresh LOCAL binding instead of storing into the
// global slot. The loop condition kept reading the global (value 13, const 0),
// the increment landed in an invisible local, and the loop never terminated —
// 569529 lines of `0` in 3 s on the repro.
//
// The single-target spelling `i = add(i, 1)` goes through lowerAssignNode, which
// resolves the global via globalVisible/lowerGlobalRef and emits
// `move dst=<global slot> args=[result, global]`. The observable the fix
// restores is that same move into the global slot, so assert it directly: the
// pre-fix compiler emits zero such moves (the value only reaches a local), which
// makes the guard non-vacuous without relying on a non-terminating program.
const multiAssignGlobalWritebackSrc = `add = (a i64, b i64) (t i64) {
    t = a
}
bump = (x i64) (y i64, e i64) {
    y = add(x, 1)
    e = 0
}
i = 0
(i < 3) {
    print(i)
    i, _ = bump(i)
}
print(i)
`

// multiAssignGlobalSlot returns the global value id for a module-level
// `i = 0` and confirms it is a plain i64 global.
func multiAssignGlobalSlot(t *testing.T, mod *Module) ValueID {
	t.Helper()
	for _, g := range mod.Globals {
		if g.Name != "i" {
			continue
		}
		ty := mod.Type(g.Type)
		if ty == nil {
			t.Fatalf("global i has no resolvable type (id %d):\n%s", g.Type, mod.String())
		}
		if ty.Kind == KindOption {
			t.Fatalf("regression guard expects a PLAIN global, but i is option-typed (%s):\n%s", ty.Raw, mod.String())
		}
		return g.Init
	}
	t.Fatalf("module global `i` not registered (multi-target assignment must read it):\n%s", mod.String())
	return NoVal
}

// countMovesInto counts move-like instructions in function `name` whose
// destination is `slot` — i.e. writes back into the shared global slot.
func countMovesInto(mod *Module, name string, slot ValueID) int {
	fid, ok := mod.FuncByName[name]
	if !ok {
		return -1
	}
	f := mod.Func(fid)
	if f == nil {
		return -1
	}
	n := 0
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || !moveLike(inst) {
				continue
			}
			if moveDst(inst) == slot {
				n++
			}
		}
	}
	return n
}

func TestMultiAssignGlobalWritesBackIntoGlobalSlot(t *testing.T) {
	mod := lowerForTest(t, multiAssignGlobalWritebackSrc)
	slot := multiAssignGlobalSlot(t, mod)
	if n := countMovesInto(mod, "main", slot); n < 1 {
		t.Fatalf("func main performs %d move(s) into the global `i` slot (id %d), want >= 1. "+
			"bindTarget must resolve a multi-assign target that is a module global via "+
			"globalVisible/lowerGlobalRef and store into its slot; pre-fix it created a fresh "+
			"local instead, so the loop condition kept reading the stale global and never "+
			"terminated.\n%s", n, slot, mod.String())
	}
}
