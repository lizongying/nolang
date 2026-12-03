package mir

import "testing"

// demoteUnsafeSliceViews used to call a block a loop header when any of its
// predecessors appeared at or after it in f.Blocks order. That is a
// program-order proxy for a back edge, and it breaks on irreducible CFGs
// where block order is arbitrary: a normal forward edge can look like a back
// edge, and a real cycle can be missed.
//
// loopHeaders replaces it with the textbook criterion: edge p -> h is a back
// edge iff h DOMINATES p. These tests pin both a reducible loop and an
// irreducible two-entry cycle where the old proxy mislabels blocks.

func TestLoopHeadersReducibleLoop(t *testing.T) {
	// 1 -> 2 -> 3 -> 2. The only back edge is 3 -> 2, so b2 is the header.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Succs: []BlockID{2}},
			{ID: 2, Preds: []BlockID{1, 3}, Succs: []BlockID{3}},
			{ID: 3, Preds: []BlockID{2}, Succs: []BlockID{2}},
		},
		Funcs: []Function{{ID: 1, Name: "loop", Entry: 1, Blocks: []BlockID{1, 2, 3}}},
	}
	got := m.loopHeaders(&m.Funcs[0])
	if !got[2] || got[1] || got[3] {
		t.Fatalf("loopHeaders = %v, want only {2}", got)
	}
}

func TestLoopHeadersIrreducibleNoFalseHeaders(t *testing.T) {
	// Two-entry cycle: 1 -> 2, 1 -> 3, 2 -> 4, 3 -> 2, 4 -> 3.
	// No block dominates the tail of any cycle edge, so there is NO natural
	// loop header. The old proxy mislabels b2 (pred b3 at a later index) and
	// b3 (pred b4 at a later index) purely from block ordering.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Succs: []BlockID{2, 3}},
			{ID: 2, Preds: []BlockID{1, 3}, Succs: []BlockID{4}},
			{ID: 3, Preds: []BlockID{1, 4}, Succs: []BlockID{2}},
			{ID: 4, Preds: []BlockID{2}, Succs: []BlockID{3}},
		},
		Funcs: []Function{{ID: 1, Name: "irr", Entry: 1, Blocks: []BlockID{1, 2, 3, 4}}},
	}
	got := m.loopHeaders(&m.Funcs[0])
	if len(got) != 0 {
		t.Fatalf("irreducible CFG has no natural loop header, got %v", got)
	}
}

func TestLoopHeadersForwardEdgeLaterInOrder(t *testing.T) {
	// A chain whose f.Blocks order is reversed: every forward edge p -> h has
	// p at a LATER program-order index than h, so the old proxy would call
	// both b2 and b3 loop headers. Dominators correctly find no back edges.
	// Slice indices still equal Block.ID (m.Block indexes directly).
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Succs: []BlockID{2}},
			{ID: 2, Preds: []BlockID{1}, Succs: []BlockID{3}},
			{ID: 3, Preds: []BlockID{2}},
		},
		Funcs: []Function{{ID: 1, Name: "chain", Entry: 1, Blocks: []BlockID{3, 2, 1}}},
	}
	got := m.loopHeaders(&m.Funcs[0])
	if len(got) != 0 {
		t.Fatalf("pure forward chain must have no loop headers, got %v", got)
	}
}
