package mir

import (
	"testing"
)

// TestSliceLiteralInferredStructElemType pins the MIR element type of an
// unannotated slice literal built from non-literal-typed values:
//
//	a1, b1 = mk()   ; mk returns (box, box)
//	eps = [b1, b2]
//
// The frontend parses `eps = [b1, b2]` before the multi-return binding's
// element type is known, so it defaults to `[]i64`. Codegen then materializes
// the `%box` values and tries to store them into i64 slice elements, failing
// with `m1rcg000 index-store of a '%box' value into a 'i64' element`.
// Both the parser type refinement and the MIR coarse-hint widening must keep
// the container element type aligned with the materialized value type.
func TestSliceLiteralInferredStructElemType(t *testing.T) {
	src := `box {
    n i64
}

mk = () (a box, b box) {
    a.n = 1
    b.n = 2
}

a1, b1 = mk()
a2, b2 = mk()
eps = [b1, b2]
print(eps.len())
`
	m := lowerSrc(t, src)
	var container ValueID = NoVal
	for i := range m.Insts {
		inst := &m.Insts[i]
		if inst.Op == OpCall && inst.Sym == "with-len" && inst.Dst != NoVal {
			container = inst.Dst
			break
		}
	}
	if container == NoVal {
		t.Fatalf("no with-len container for slice literal in MIR:\n%s", m.String())
	}
	ct := m.Type(m.Value(container).Type)
	if ct == nil || ct.Elem == NoType {
		t.Fatalf("slice container has no element type: %v", ct)
	}
	if got := m.Type(ct.Elem).Raw; got != "box" {
		t.Fatalf("slice literal element type = %q, want box", got)
	}
	stores := 0
	for i := range m.Insts {
		inst := &m.Insts[i]
		if inst.Op != OpIndexStore || len(inst.Args) < 3 || inst.Args[0] != container {
			continue
		}
		stores++
		vt := m.Type(m.Value(inst.Args[2]).Type)
		if vt == nil || vt.Raw != "box" {
			t.Errorf("index-store value type = %v, want box", vt)
		}
	}
	if stores != 2 {
		t.Errorf("expected 2 index-store ops into the slice literal, got %d", stores)
	}
}
