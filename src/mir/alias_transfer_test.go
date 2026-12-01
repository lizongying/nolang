package mir

import "testing"

func defInstOfValue(mod *Module, v ValueID) *Inst {
	for i := len(mod.Insts) - 1; i >= 0; i-- {
		if mod.Insts[i].Dst == v {
			return &mod.Insts[i]
		}
	}
	return nil
}

// A match arm that unwraps a container iteration variable binds `it` to a
// borrow of the element, not to fresh storage. The capture move into the
// match expression's result slot must therefore carry TransferAlias and be
// rewritten to OpClone: with a plain bitwise move, the slot and the container
// both drop the element's owned fields.
func TestElementPlacePeelUsesAliasTransfer(t *testing.T) {
	src := `
person {
    name str
}

scan = (people []person) {
    p <- people: {
        v = p: {
            ok -> it

            -> continue
        }
        print(v.name)
    }
}

main-fn = () {
    scan([])
}

main-fn()
`
	mod := lowerForTest(t, src)

	fid, ok := mod.FuncByName["scan"]
	if !ok {
		t.Fatalf("function scan not found:\n%s", mod.String())
	}
	f := mod.Func(fid)

	found := false
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpClone || inst.Transfer != TransferAlias {
				continue
			}
			if len(inst.Args) == 0 || inst.Args[0] <= NoVal {
				continue
			}
			def := defInstOfValue(mod, inst.Args[0])
			if def != nil && def.Op == OpIndex {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no OpClone with TransferAlias from an element read:\n%s", mod.String())
	}

	// The marker itself must also be authoritative for the analysis predicates,
	// not merely decoration on the emitted clone.
	move := &Inst{Op: OpMove, Args: []ValueID{1, 2}, Transfer: TransferAlias}
	if isTransferringMove(move) {
		t.Fatal("an alias-marked move must not be treated as an ownership transfer")
	}
}
