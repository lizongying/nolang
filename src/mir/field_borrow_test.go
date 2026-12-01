package mir

import "testing"

// TestStructFieldReadIsBorrow pins the ownership fact for a field read used as
// a move source. `out = s.field` where s is the receiver of a method must
// deep-copy the field's owned payload: the receiver still owns the field and
// drops it on scope exit. Without the borrow marker the move hands the same
// heap buffer to the out param and both owners free it (double free on glibc).
func TestStructFieldReadIsBorrow(t *testing.T) {
	mod := lowerForTest(t, `result {
    message str
}

db-state {
    last result
}

db-state.execute = () (out result) {
    out = .last
}

s = db-state{ last: result{ message: 'hello world' } }
r = s.execute()
print(r.message)
`)
	fid, ok := mod.FuncByName["db-state.execute"]
	if !ok {
		t.Fatalf("method not found in lowered module\n%s", mod.String())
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
			if inst == nil || inst.Op != OpClone || inst.Transfer != TransferAlias || len(inst.Args) == 0 {
				continue
			}
			def := defInstOfValue(mod, inst.Args[0])
			if def != nil && def.Op == OpGetField {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("field read used as move source must deep-copy (OpClone/TransferAlias from OpGetField):\n%s", mod.String())
	}
}
