package mir

import "testing"

// checkDropCount used to count drop INSTRUCTIONS globally, so it could only
// flag c==0 (leak). c>1 is legitimate when insertDrops places one drop per
// control-flow path. findDuplicateDrops adds the path-sensitive counterpart:
// a second disposal on a path that ALREADY disposed of the value is a real
// double-free, even though the global instruction count is 2 either way.
//
// These tests build the CFGs by hand so the must-dropped lattice is exercised
// by construction, independent of how a particular source lowers. Inst.ID and
// Block.ID must equal their slice index (m.Inst / m.Block index directly).

func TestDuplicateDropSameBlockDetected(t *testing.T) {
	// Two drops of the same value in one straight-line block: every path that
	// reaches the second drop has already disposed of v -> double-free.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1, 2, 3}},
		},
		Insts: []Inst{
			{},
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpDrop, Args: []ValueID{1}, Block: 1},
			{ID: 3, Op: OpDrop, Args: []ValueID{1}, Block: 1},
		},
		Funcs: []Function{{ID: 1, Name: "twice", Entry: 1, Blocks: []BlockID{1}}},
	}
	dups := m.findDuplicateDrops(&m.Funcs[0])
	if len(dups) != 1 {
		t.Fatalf("same-block double drop: got %d diagnostics, want 1: %+v", len(dups), dups)
	}
	if dups[0].Kind != "duplicate-drop" || dups[0].Inst != 3 {
		t.Fatalf("unexpected diagnostic %+v, want duplicate-drop at inst 3", dups[0])
	}
}

func TestDuplicateDropOnePerPathIsLegal(t *testing.T) {
	// b2 drops v, b3 does not, merge b4 has no drop: the "one drop per path"
	// shape. Global instruction count is 1; must-dropped at merge is {v}∩{} = {}
	// so the new detector must stay silent.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1}, Succs: []BlockID{2, 3}},
			{ID: 2, Insts: []InstID{2}, Preds: []BlockID{1}, Succs: []BlockID{4}},
			{ID: 3, Preds: []BlockID{1}, Succs: []BlockID{4}},
			{ID: 4, Preds: []BlockID{2, 3}},
		},
		Insts: []Inst{
			{},
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpDrop, Args: []ValueID{1}, Block: 2},
		},
		Funcs: []Function{{ID: 1, Name: "branch", Entry: 1, Blocks: []BlockID{1, 2, 3, 4}}},
	}
	if dups := m.findDuplicateDrops(&m.Funcs[0]); len(dups) != 0 {
		t.Fatalf("one-drop-per-path shape must stay clean, got %+v", dups)
	}
}

func TestDuplicateDropAtMergeAfterBothArms(t *testing.T) {
	// Both arms drop v and the merge drops it again. must-dropped at the merge
	// is {v}∩{v} = {v}, so the merge disposal is a genuine double-disposal.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1}, Succs: []BlockID{2, 3}},
			{ID: 2, Insts: []InstID{2}, Preds: []BlockID{1}, Succs: []BlockID{4}},
			{ID: 3, Insts: []InstID{3}, Preds: []BlockID{1}, Succs: []BlockID{4}},
			{ID: 4, Insts: []InstID{4}, Preds: []BlockID{2, 3}},
		},
		Insts: []Inst{
			{},
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpDrop, Args: []ValueID{1}, Block: 2},
			{ID: 3, Op: OpDrop, Args: []ValueID{1}, Block: 3},
			{ID: 4, Op: OpDrop, Args: []ValueID{1}, Block: 4},
		},
		Funcs: []Function{{ID: 1, Name: "both", Entry: 1, Blocks: []BlockID{1, 2, 3, 4}}},
	}
	dups := m.findDuplicateDrops(&m.Funcs[0])
	if len(dups) != 1 {
		t.Fatalf("drop at merge after both arms: got %d diagnostics, want 1: %+v", len(dups), dups)
	}
	if dups[0].Block != 4 || dups[0].Inst != 4 {
		t.Fatalf("expected the finding at merge block 4 / inst 4, got %+v", dups[0])
	}
}

func TestDuplicateDropReleaseCounts(t *testing.T) {
	// OpRelease is a disposal too (checkDropCount counts it as such), so a
	// drop followed by a release of the same value on one path is a duplicate.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1, 2, 3}},
		},
		Insts: []Inst{
			{},
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpDrop, Args: []ValueID{1}, Block: 1},
			{ID: 3, Op: OpRelease, Args: []ValueID{1}, Block: 1},
		},
		Funcs: []Function{{ID: 1, Name: "mixed", Entry: 1, Blocks: []BlockID{1}}},
	}
	if dups := m.findDuplicateDrops(&m.Funcs[0]); len(dups) != 1 {
		t.Fatalf("drop+release double disposal: got %d, want 1: %+v", len(dups), dups)
	}
}

func TestDuplicateDropDifferentValuesAreLegal(t *testing.T) {
	// Two drops in one block of DIFFERENT values is not a duplicate.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1, 2, 3, 4}},
		},
		Insts: []Inst{
			{},
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpConst, Dst: 2, Block: 1},
			{ID: 3, Op: OpDrop, Args: []ValueID{1}, Block: 1},
			{ID: 4, Op: OpDrop, Args: []ValueID{2}, Block: 1},
		},
		Funcs: []Function{{ID: 1, Name: "distinct", Entry: 1, Blocks: []BlockID{1}}},
	}
	if dups := m.findDuplicateDrops(&m.Funcs[0]); len(dups) != 0 {
		t.Fatalf("drops of distinct values must stay clean, got %+v", dups)
	}
}
