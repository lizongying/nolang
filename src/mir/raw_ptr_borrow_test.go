package mir

import "testing"

// These tests pin the `as *byte` owner-edge rule.
//
// WHAT THE BUG WAS. `p = a as *byte` lowers to OpCast, which turned the owned
// %vec/%str-long into a bare i64 with no link back to a. insertDrops then saw
// a's last use at the cast and emitted vec_free(a) there, while p was still
// passed to C in a later block (after an intervening allocation reused a's
// buffer):
//
//     a = [7, 8, 9]
//     p = a as *byte
//     _memcpy(b1 as *byte, p, 24)   ; ok
//     c = [100, 200, 300]           ; reuses a's freed block
//     _memcpy(b2 as *byte, p, 24)   ; UAF -> 0 instead of 7
//
// Inst.BorrowSrc / Module.rawPtrSrc restore the alias edge; defUse counts a
// use of p as a use of a, so insertDrops pins the drop after p's last use.
// End-to-end behaviour is pinned by tests/mem-safety/raw-ptr-borrow.no.

const rawPtrBorrowTestSrc = `#{native}

#{c}
_memcpy = (dst *byte, src *byte, n i64) (r *byte)

b1 []i64 = with-len(3)
b2 []i64 = with-len(3)
a = [7, 8, 9]
p = a as *byte
_memcpy(b1 as *byte, p, 24)
v1 = b1[0] ?? 0
c = [100, 200, 300]
_memcpy(b2 as *byte, p, 24)
v2 = b2[0] ?? 0
print(v1)
print(v2)
`

// rawPtrCast returns the first cast whose source is a heap-owning slice/str.
func rawPtrCast(t *testing.T, mod *Module) (ptr, owner ValueID) {
	t.Helper()
	for i := range mod.Insts {
		inst := &mod.Insts[i]
		if inst.Op == OpCast && inst.BorrowSrc > NoVal && inst.Dst > NoVal {
			return inst.Dst, inst.BorrowSrc
		}
	}
	return NoVal, NoVal
}

// TestRawPtrCastKeepsOwnerAlive is the positive case: the owner's drop must
// come after the last non-drop use of the derived raw pointer.
func TestRawPtrCastKeepsOwnerAlive(t *testing.T) {
	mod := lowerForTest(t, rawPtrBorrowTestSrc)
	ptr, owner := rawPtrCast(t, mod)
	if ptr == NoVal {
		t.Fatal("no OpCast with BorrowSrc found — the shape under test did not lower as expected")
	}
	if got := mod.rawPtrSrc[ptr]; got != owner {
		t.Fatalf("rawPtrSrc[%d] = %d, want %d", ptr, got, owner)
	}
	ord := linearOrder(mod, "main")
	if len(ord) == 0 {
		t.Fatal("no linear instruction order for main")
	}
	dropPos, lastUse := -1, -1
	for i := range mod.Insts {
		inst := &mod.Insts[i]
		p, ok := ord[InstID(i)]
		if !ok {
			continue
		}
		if inst.Op == OpDrop && len(inst.Args) > 0 && inst.Args[0] == owner {
			dropPos = p
		}
		if inst.Op == OpDrop {
			continue // a drop is not a use
		}
		for _, a := range inst.Args {
			if a == ptr && p > lastUse {
				lastUse = p
			}
		}
	}
	if dropPos < 0 || lastUse < 0 {
		t.Fatalf("missing drop(%d)=%d or last use(%d)=%d", owner, dropPos, ptr, lastUse)
	}
	if dropPos < lastUse {
		t.Fatalf("owner %d dropped at %d before raw pointer %d's last use at %d",
			owner, dropPos, ptr, lastUse)
	}
}

// TestRawPtrUseAfterDropValidatorFires proves the gate is not vacuous: moving
// the owner's drop ahead of the pointer's last use must produce a diagnostic.
func TestRawPtrUseAfterDropValidatorFires(t *testing.T) {
	mod := lowerForTest(t, rawPtrBorrowTestSrc)
	ptr, owner := rawPtrCast(t, mod)
	if ptr == NoVal {
		t.Fatal("no OpCast with BorrowSrc found")
	}
	// Find the block holding the owner's drop and move that drop to the
	// beginning of the block (before any use of ptr in that block), simulating
	// a regression in drop placement.
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatal("main not found")
	}
	f := mod.Func(fid)
	dropIID := NoInst
	var dropBlock BlockID
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst.Op == OpDrop && len(inst.Args) > 0 && inst.Args[0] == owner {
				dropIID, dropBlock = iid, bid
			}
		}
	}
	if dropIID == NoInst {
		t.Fatalf("no drop of owner %d found", owner)
	}
	blk := mod.Block(dropBlock)
	rest := make([]InstID, 0, len(blk.Insts))
	rest = append(rest, dropIID)
	for _, iid := range blk.Insts {
		if iid != dropIID {
			rest = append(rest, iid)
		}
	}
	blk.Insts = rest

	rep := &Report{}
	mod.checkRawPtrUseAfterDrop(f, rep)
	found := false
	for _, d := range rep.Diagnostics {
		if d.Kind == "raw-ptr-use-after-drop" {
			found = true
		}
	}
	if !found {
		t.Fatal("checkRawPtrUseAfterDrop did not fire on an early drop; raw-ptr-use-after-drop gate is vacuous")
	}
}

// TestRawPtrCastNoPinForCstruct verifies the edge is recorded only for owned
// heap buffers, not for stack cstructs that have no drop.
func TestRawPtrCastNoPinForCstruct(t *testing.T) {
	const src = `#{native}

#{cstruct}
pt { x i64 y i64 }
#{c}
_take = (p *byte) (r i64)
main = () {
    p pt = pt { x: 1 y: 2 }
    r = _take(p as *byte)
    print(r)
}
`
	mod := lowerForTest(t, src)
	if len(mod.rawPtrSrc) != 0 {
		t.Fatalf("rawPtrSrc must be empty for cstruct casts, got %v", mod.rawPtrSrc)
	}
}

// TestRawPtrCastNoPinForScalar verifies a non-heap scalar cast never gets an
// owner edge, and that string-literal casts (whose constant buffer has no
// drop) do not trip the validator.
func TestRawPtrCastNoPinForScalar(t *testing.T) {
	const src = `#{native}

#{c}
_take = (p *byte) (r i64)
main = () {
    x i64 = 42
    r = _take(x as *byte)
    s = _take('abc' as *byte)
    print(r)
    print(s)
}
`
	mod := lowerForTest(t, src)
	for dst, owner := range mod.rawPtrSrc {
		val := mod.Value(owner)
		if val == nil {
			t.Fatalf("rawPtrSrc[%d] -> %d has no value", dst, owner)
		}
		ty := mod.Type(val.Type)
		if ty == nil || (ty.Kind != KindStr && ty.Kind != KindSlice) {
			t.Fatalf("rawPtrSrc[%d] -> %d pins non-heap type %v", dst, owner, ty)
		}
	}
	rep := &Report{}
	mod.checkRawPtrUseAfterDrop(mod.Func(mod.FuncByName["main"]), rep)
	if rep.HasErrors() {
		t.Fatalf("unexpected diagnostics for scalar/literal casts: %v", rep.Diagnostics)
	}
}

// ---- P1: clobber / escape guard ----

func rawPtrGuardDiagnostics(t *testing.T, src string, hard bool) []Diagnostic {
	t.Helper()
	mod := lowerForTest(t, src)
	rep := &Report{}
	for i := range mod.Funcs {
		f := &mod.Funcs[i]
		if f.IsExtern {
			continue
		}
		mod.checkRawPtrClobberEscape(f, rep, hard)
	}
	return rep.Diagnostics
}

func hasDiagKind(ds []Diagnostic, kind string) bool {
	for _, d := range ds {
		if d.Kind == kind {
			return true
		}
	}
	return false
}

// TestRawPtrClobberGuardDetectsReassignment pins the P1 clobber rule: the
// owner must not be replaced before the derived raw pointer's last use.
func TestRawPtrClobberGuardDetectsReassignment(t *testing.T) {
	const src = `#{native}

#{c}
_memcpy = (dst *byte, src *byte, n i64) (r *byte)

b []i64 = with-len(3)
a = [7, 8, 9]
p = a as *byte
a = [10, 11, 12]
_memcpy(b as *byte, p, 24)
print(b[0] ?? 0)
`
	if ds := rawPtrGuardDiagnostics(t, src, false); len(ds) != 0 {
		t.Fatalf("report-only probe must not add diagnostics, got %v", ds)
	}
	ds := rawPtrGuardDiagnostics(t, src, true)
	if !hasDiagKind(ds, "raw-ptr-clobber") {
		t.Fatalf("expected raw-ptr-clobber diagnostic, got %v", ds)
	}
}

// TestRawPtrEscapeGuardDetectsReturn pins the P1 escape rule: a raw pointer to
// a frame-local heap buffer must not be returned to the caller.
func TestRawPtrEscapeGuardDetectsReturn(t *testing.T) {
	const src = `#{native}

mk = () (out *byte) {
    a = [7, 8, 9]
    out = a as *byte
    return
}
p = mk()
print(p)
`
	ds := rawPtrGuardDiagnostics(t, src, true)
	if !hasDiagKind(ds, "raw-ptr-escape") {
		t.Fatalf("expected raw-ptr-escape diagnostic, got %v", ds)
	}
}

// TestRawPtrGuardCleanProgram verifies the guard is not vacuously firing on
// the well-formed P0 pin case.
func TestRawPtrGuardCleanProgram(t *testing.T) {
	ds := rawPtrGuardDiagnostics(t, rawPtrBorrowTestSrc, true)
	if len(ds) != 0 {
		t.Fatalf("unexpected diagnostics on clean program: %v", ds)
	}
}
