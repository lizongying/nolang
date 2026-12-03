package mir

import "testing"

// This file pins the report-only may-moved probe added for audit risk R2.
//
// checkMoves computes a MUST-moved (intersection / greatest fixpoint) set and
// is the hard gate: it reports only disposals that are unsafe on EVERY path.
// That is sound but under-approximates. probeMayMoved computes the MAY-moved
// (union / least fixpoint) dual and reports the gap as a NON-blocking lead.
//
// The tests below use a hand-assembled diamond so the two lattices differ by
// construction, without depending on how a particular Nolang source lowers.

// diamondPartialMoveModule builds:
//
//	b1(entry): v = const            v=1, out=2 is a result parameter
//	b2(then):  move v -> out        ownership leaves the frame on this path
//	b3(else):  (no move)
//	b4(merge): drop v
//
// must at b4 = {1} ∩ {} = {}  -> checkMoves stays SILENT (the program is valid)
// may  at b4 = {1} ∪ {} = {1} -> the probe must report exactly one lead
func diamondPartialMoveModule() *Module {
	return &Module{
		Blocks: []Block{
			{}, // index 0 is the NoBlock sentinel
			{ID: 1, Insts: []InstID{1}, Succs: []BlockID{2, 3}},
			{ID: 2, Insts: []InstID{2}, Preds: []BlockID{1}, Succs: []BlockID{4}},
			{ID: 3, Preds: []BlockID{1}, Succs: []BlockID{4}},
			{ID: 4, Insts: []InstID{3}, Preds: []BlockID{2, 3}},
		},
		Insts: []Inst{
			{}, // index 0 is the NoInst sentinel
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpMove, Args: []ValueID{1, 2}, Block: 2},
			{ID: 3, Op: OpDrop, Args: []ValueID{1}, Block: 4},
		},
		Funcs: []Function{{
			ID:     1,
			Name:   "branch",
			Entry:  1,
			Blocks: []BlockID{1, 2, 3, 4},
			Params: []ValueID{2}, // a move into an out-param transfers ownership
		}},
	}
}

func TestMayMovedProbeFindsPartialMoveAtMerge(t *testing.T) {
	m := diamondPartialMoveModule()
	f := &m.Funcs[0]

	// The hard gate must NOT fire: on the else path v was never moved, so the
	// drop at the merge is legal. Reporting here would reject valid code.
	rep := &Report{}
	m.checkMoves(f, rep)
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("must-moved gate fired on a legitimate partial move: %v", rep.Diagnostics)
	}

	// The probe must surface the under-approximation as a report-only lead.
	deltas := m.probeMayMoved(f)
	if len(deltas) != 1 {
		t.Fatalf("probe returned %d lead(s), want 1: %+v", len(deltas), deltas)
	}
	d := deltas[0]
	if d.Func != "branch" || d.Block != 4 || d.Inst != 3 || d.Value != 1 {
		t.Fatalf("lead = %+v, want {branch b4 i3 v1}", d)
	}
}

func TestMayMovedProbeDoesNotDuplicateHardFindings(t *testing.T) {
	// Straight-line move then drop: the hard gate reports a double-disposal,
	// and the probe must stay silent because may == must here. A probe that
	// also reported it would inflate the lead count with known findings.
	m := &Module{
		Blocks: []Block{
			{},
			{ID: 1, Insts: []InstID{1, 2, 3}},
		},
		Insts: []Inst{
			{},
			{ID: 1, Op: OpConst, Dst: 1, Block: 1},
			{ID: 2, Op: OpMove, Args: []ValueID{1, 2}, Block: 1},
			{ID: 3, Op: OpDrop, Args: []ValueID{1}, Block: 1},
		},
		Funcs: []Function{{
			ID: 1, Name: "straight", Entry: 1,
			Blocks: []BlockID{1}, Params: []ValueID{2},
		}},
	}
	f := &m.Funcs[0]

	rep := &Report{}
	m.checkMoves(f, rep)
	if len(rep.Diagnostics) == 0 {
		t.Fatal("straight-line move+drop must remain a hard use-after-move")
	}
	if got := m.probeMayMoved(f); len(got) != 0 {
		t.Fatalf("probe reported leads already covered by the gate: %+v", got)
	}
}

func TestMayMovedProbeIsReportOnly(t *testing.T) {
	// Same program analyzed with the env var off and on: the hard Report must
	// be identical. This is the "zero behaviour change" contract of A1 — the
	// probe writes only to stderr and never touches rep.Diagnostics.
	const src = `branch-move = (cond bool) (out str) {
    x = 'from x'
    y = 'from y'
    {
        cond -> out = x

        -> out = y
    }
}
main = () {
    s1 = branch-move(true)
    print(s1)
    s2 = branch-move(false)
    print(s2)
}
`
	off := lowerForTest(t, src).Analyze()
	t.Setenv("NOLANG_MIR_MAY_MOVED", "1")
	on := lowerForTest(t, src).Analyze()

	if len(off.Diagnostics) != len(on.Diagnostics) {
		t.Fatalf("env-gated probe changed the hard report: off=%d on=%d diagnostics",
			len(off.Diagnostics), len(on.Diagnostics))
	}
}
