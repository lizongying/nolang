package mir

import "testing"

// blankDiscardSrc is a minimal reproducer of tests/uninit-output.no's SIGSEGV.
//
// The historical reproducer had `_ = a` / `_ = b` after the bindings. MIR then
// bound every discard to ONE local named `_`, typed by the FIRST discard, so
// the end-of-scope drop helper was chosen by the FIRST payload's type — a
// `?str` drop called on a `?[]i64` value, whose payload is a %vec header rather
// than a %str-long, freed the wrong field and SIGSEGVed after the program had
// already printed everything. The bare-variable discard was removed from the
// language on 2026-12-04; the release comes from the EXIT PATH, which is
// exactly what this test pins.
//
// The two owned options carry DIFFERENT payload TYPES (`%str-long` vs `%vec`),
// which is what makes them need two different drop helpers. That, not the
// boxing threshold, is the property under test: an option is dropped because
// its payload OWNS heap, and both of these do at any threshold.
const blankDiscardSrc = `fb = () (r ?str) {
    r = 'x'
}
fv = () (r ?[]i64) {
    r = [10, 20, 30]
}
a = fb()
b = fv()
print('done')
`

// blankDiscardOneSrc is the negative control: with only ONE owned option there is
// nothing to type-pun, so exactly one option drop may be emitted. Without this
// the "two option drops" assertion could pass on an implementation that drops
// every value unconditionally.
const blankDiscardOneSrc = `fv = () (r ?[]i64) {
    r = [10, 20, 30]
}
b = fv()
print('done')
`

// blankDiscardOptionDrops returns the distinct option-typed values dropped in
// func `name`. Collapsing several owned options into ONE slot makes the later
// values invisible to the drop pass, so fewer releases are emitted than there
// are owned options.
func blankDiscardOptionDrops(t *testing.T, mod *Module, name string) map[ValueID]bool {
	t.Helper()
	fid, ok := mod.FuncByName[name]
	if !ok {
		t.Fatalf("function %q not found in lowered module", name)
	}
	f := mod.Func(fid)
	if f == nil {
		t.Fatalf("function %q (id %d) not resolvable", name, fid)
	}
	out := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpDrop || len(inst.Args) == 0 {
				continue
			}
			ty := mod.valueTypeOf(f, inst.Args[0])
			if ty != nil && ty.Kind == KindOption {
				out[inst.Args[0]] = true
			}
		}
	}
	return out
}

func TestBlankDiscardsGetIndependentTypedDrops(t *testing.T) {
	mod := lowerForTest(t, blankDiscardSrc)
	got := blankDiscardOptionDrops(t, mod, "main")
	// Two `_ =` statements discard two DIFFERENT owned option payloads. Pre-fix
	// MIR was `%3 = move %1; move %3 <- %2; drop(%3)` — one slot, one drop.
	if len(got) != 2 {
		t.Errorf("want 2 distinct option drops (one per owned option), got %d (%v): "+
			"heterogeneous options collapsed into one slot typed by the first value",
			len(got), got)
	}
}

func TestBlankDiscardSingleValueHasExactlyOneOptionDrop(t *testing.T) {
	mod := lowerForTest(t, blankDiscardOneSrc)
	got := blankDiscardOptionDrops(t, mod, "main")
	if len(got) != 1 {
		t.Errorf("want exactly 1 option drop for a single owned option, got %d (%v)", len(got), got)
	}
}
