package mir

import "testing"

// TestOptionPeelCarriesExplicitTransfer pins the second half of the single
// source of truth: a peel (`x = opt`) is an ownership fact known at lowering
// time, so it must be recorded on the instruction instead of being re-derived
// by analysis from source/destination type shapes.
func TestOptionPeelCarriesExplicitTransfer(t *testing.T) {
	mod := lowerHIR(t, `
main = () {
    o ?str = 'hi'
    s str = o
    print(s)
}
`)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatalf("main not found in lowered module\n%s", mod.String())
	}
	f := mod.Func(fid)
	var peel *Inst
	for _, bid := range f.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpMove {
				continue
			}
			src, dst := moveSrc(inst), moveDst(inst)
			if src <= NoVal || dst <= NoVal {
				continue
			}
			st := mod.valueTypeOf(f, src)
			dt := mod.valueTypeOf(f, dst)
			if st != nil && st.Kind == KindOption && dt != nil && dt.Kind == KindStr {
				peel = inst
				break
			}
		}
		if peel != nil {
			break
		}
	}
	if peel == nil {
		t.Fatalf("no option-to-str peel found in lowered module\n%s", mod.String())
	}
	if peel.Transfer != TransferPeel {
		t.Fatalf("option peel must carry TransferPeel, got %v\n%s", peel.Transfer, mod.String())
	}
	if !mod.isOptionPeel(f, peel) {
		t.Fatalf("analysis must read the explicit peel marker\n%s", mod.String())
	}
	if mod.moveTransfersOwnership(f, peel) {
		t.Fatalf("option peel must not exempt the source option from its drop\n%s", mod.String())
	}
}

// TestOptionSlicePeelCarriesCloneElem pins the single fact shared by drop
// placement and vecDeepClone emission: an option of slice whose element type
// resolves records that element on the peel instruction itself.
func TestOptionSlicePeelCarriesCloneElem(t *testing.T) {
	mod := lowerForTest(t, `
main = () {
    o ?[]i64 = ok([1, 2, 3])
    s []i64 = o
    print(s.len().to-str())
}
`)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatalf("main not found in lowered module\n%s", mod.String())
	}
	f := mod.Func(fid)
	var peel *Inst
	for _, bid := range f.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst == nil || !moveLike(inst) {
				continue
			}
			src, dst := moveSrc(inst), moveDst(inst)
			st := mod.valueTypeOf(f, src)
			dt := mod.valueTypeOf(f, dst)
			if st != nil && st.Kind == KindOption && dt != nil && dt.Kind == KindSlice {
				peel = inst
				break
			}
		}
		if peel != nil {
			break
		}
	}
	if peel == nil {
		t.Fatalf("no option-to-slice peel found in lowered module\n%s", mod.String())
	}
	if peel.Transfer != TransferPeel {
		t.Fatalf("option-to-slice peel must carry TransferPeel, got %v\n%s", peel.Transfer, mod.String())
	}
	elem := mod.optionPeelCloneElem(f, peel)
	if elem == NoType {
		t.Fatalf("option-to-slice peel must cache the clone element type\n%s", mod.String())
	}
	if et := mod.Type(elem); et == nil || et.Kind != KindInt || et.Raw != "i64" {
		t.Fatalf("cached clone element = %v, want i64\n%s", et, mod.String())
	}
}
