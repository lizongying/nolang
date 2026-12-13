package mir

import "testing"

// A heap-owning struct can be the source of BOTH a clone (on a path where it
// stays live) and a move (on a path where it dies) — the "reused template,
// moved once on exit" shape that nodb's exec-context has in execute-select.
//
// THE BUG
// -------
// insertDrops' moveSrc is a FUNCTION-WIDE set. One dead-source move marks the
// value as a move source, which suppresses its drop on EVERY path — including
// the clone paths, where the buffer was deep-copied into the destination and
// the SOURCE still owns its own buffer that must be freed. The leaked bytes
// are invisible in stdout (a small buffer that is never freed still reads
// back fine), so only the MIR drop count can pin it: pre-fix the source had
// clones=1, moves=1, drops=0; a correct build has clones=2, moves=0, drops=1.
//
// WHY A STRUCT WITH BOTH AN INLINE OWNED STRUCT AND A VEC
// -------------------------------------------------------
// moveStructSharesHeap recognizes a leaf struct (or a ptr-field struct) and
// applies the live-source -> clone rule. A struct with ONLY a leaf struct
// field here would already be covered. The mixed-clone+move defect needs the
// value to reach that same branch on two paths with different liveness; the
// inner-owned-struct + vec shape reproduces exactly the classifier outcome
// of exec-context, so the test discriminates on the same code path.
func TestMixedCloneMoveSourceGetsOneDrop(t *testing.T) {
	src := `
inner { s str }
box {
    a inner
    xs []i64
}
make = () (out box) {
    out = box{a: inner{s:'x'}, xs: []}
}
main = () {
    b = make()
    i <- [0..2): {
        c = b
        print(c.a.s)
    }
    d = b
    print(d.a.s)
}
`
	mod := lowerForTest(t, src)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatal("main not found")
	}
	f := mod.Func(fid)

	// Value 1 is the `box` returned by make() — the shared source of the
	// clone in the loop and the final move into d. Locate it defensively:
	// it is the first OpClone source in main.
	src1 := NoVal
	for _, bid := range f.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst.Op == OpClone && len(inst.Args) > 0 {
				src1 = inst.Args[0]
				break
			}
		}
		if src1 != NoVal {
			break
		}
	}
	if src1 == NoVal {
		t.Fatal("no clone source found in main")
	}

	clones, moves, drops := 0, 0, 0
	for _, bid := range f.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			isSrc := false
			for _, a := range inst.Args {
				if a == src1 {
					isSrc = true
					break
				}
			}
			if !isSrc {
				continue
			}
			switch inst.Op {
			case OpClone:
				clones++
			case OpMove:
				moves++
			case OpDrop:
				drops++
			}
		}
	}

	if drops != 1 {
		t.Errorf("source of a clone+move mix is never dropped (leak): clones=%d moves=%d drops=%d, want drops=1",
			clones, moves, drops)
	}
	if moves != 0 {
		t.Errorf("all uses of a mixed source must be clones so it keeps one buffer: moves=%d, want 0", moves)
	}
	assertEveryOperandDefined(t, mod, "main")
}
