package mir

import "testing"

// Regression guards for r02-loop-double-bind. Two independent holes made
// `i, _ = bump(i)` inside a loop spin forever instead of advancing i.
//
// HOLE 1 — topLevelWriteCounts counted nested KLet/KAssign writes but NOT
// KMultiAssign. A top-level lowercase `i = 0` whose only nested write is a
// multi-assign therefore looked write-once, got promoted to the module global
// slot `@i = 0`, and the loop condition read that stale 0 forever.
//
// HOLE 2 — bindTarget (the multi-assign target binder) created a fresh LOCAL
// binding when the target resolved to a real module global, instead of
// storing into the global slot as lowerAssignNode does.
//
// The two tests below pin one hole each; each is non-vacuous against a
// compiler that fixed only the other one.

// multiAssignLocalSrc: lowercase top-level i, only written by a multi-assign.
// Correct behavior: i stays a LOCAL of the synthetic main (SSA value), with an
// in-place move, so the loop advances 0,1,2.
const multiAssignLocalSrc = `add = (a i64, b i64) (t i64) {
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

// hasGlobalNamed reports whether the module registered a module-level global
// with the given name.
func hasGlobalNamed(mod *Module, name string) bool {
	for _, g := range mod.Globals {
		if g.Name == name {
			return true
		}
	}
	return false
}

// movesIntoValue counts move-like instructions in func `name` whose
// destination is `slot` — i.e. in-place updates of that value.
func movesIntoValue(mod *Module, name string, slot ValueID) int {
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

func TestMultiAssignTargetKeepsTopLevelBindingLocal(t *testing.T) {
	mod := lowerForTest(t, multiAssignLocalSrc)
	if hasGlobalNamed(mod, "i") {
		t.Fatal("top-level lowercase `i` was promoted to a module global, but its only nested write " +
			"is `i, _ = bump(i)` — topLevelWriteCounts must count KMultiAssign targets so the " +
			"binding stays a local of the synthetic main.\n" + mod.String())
	}
}

// multiAssignTrueGlobalSrc: a TRUE module global (SCREAMING name, read from a
// function) written by a multi-assign must receive a store into its slot.
const multiAssignTrueGlobalSrc = `add = (a i64, b i64) (t i64) {
    t = a
}
bump = (x i64) (y i64, e i64) {
    y = add(x, 1)
    e = 0
}
I = 0
read-I = () (r i64) {
    r = I
}
(I < 3) {
    I, _ = bump(I)
}
print(read-I())
`

func trueGlobalSlot(t *testing.T, mod *Module) ValueID {
	t.Helper()
	for _, g := range mod.Globals {
		if g.Name == "I" {
			return g.Init
		}
	}
	t.Fatalf("module global `I` not registered (SCREAMING name referenced from a function):\n%s", mod.String())
	return NoVal
}

func TestMultiAssignTargetWritesBackToTrueGlobal(t *testing.T) {
	mod := lowerForTest(t, multiAssignTrueGlobalSrc)
	slot := trueGlobalSlot(t, mod)
	if n := movesIntoValue(mod, "main", slot); n < 1 {
		t.Fatalf("func main performs %d move(s) into the true global `I` slot (id %d), want >= 1. "+
			"bindTarget must resolve a multi-assign target that is a module global and store into "+
			"its slot, exactly as lowerAssignNode does.\n%s", n, slot, mod.String())
	}
}
