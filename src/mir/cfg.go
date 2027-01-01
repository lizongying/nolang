package mir

// BuildCFG recomputes predecessor/successor edges for every block from their
// terminators. It is idempotent and cheap; call it before any dataflow pass.
func (m *Module) BuildCFG() {
	for i := range m.Blocks {
		m.Blocks[i].Preds = m.Blocks[i].Preds[:0]
		m.Blocks[i].Succs = m.Blocks[i].Succs[:0]
	}
	for i := range m.Blocks {
		blk := &m.Blocks[i]
		if blk.Term == nil {
			continue
		}
		for _, t := range blk.Term.Targets {
			if t <= NoBlock || int(t) >= len(m.Blocks) {
				continue
			}
			blk.Succs = append(blk.Succs, t)
			// avoid duplicate predecessors from a self-cond-br
			dup := false
			for _, p := range m.Blocks[t].Preds {
				if p == BlockID(i) {
					dup = true
					break
				}
			}
			if !dup {
				m.Blocks[t].Preds = append(m.Blocks[t].Preds, BlockID(i))
			}
		}
	}
}

// defUse computes, for a single block, the set of values defined within it and the
// set of values used before their (intra-block) definition. Use is conservative
// in the forward direction: an argument that appears before the instruction that
// defines it counts as a use (live-in needed); an argument defined later in the
// same block is not a live-in. This is sufficient for correct drop placement.
func (m *Module) defUse(b BlockID) (def map[ValueID]bool, use map[ValueID]bool) {
	def = map[ValueID]bool{}
	use = map[ValueID]bool{}
	definedSoFar := map[ValueID]bool{}
	blk := m.Block(b)
	if blk == nil {
		return
	}
	for _, iid := range blk.Insts {
		inst := m.Inst(iid)
		if inst == nil {
			continue
		}
		// A borrowed call (`z = f()` where f's writable parameter group is a
		// borrow of z's slot) has the callee READ z's current value on entry
		// before overwriting it — that is the whole point of Nolang's writable
		// parameter model. Record the lent slots as USES, even when they were
		// defined earlier in this same block: a borrow slot is a reusable
		// alloca, so the SSA-style `definedSoFar` gate below would otherwise
		// hide the read. Concretely, without this a match between two borrows
		// of one slot looks like the slot's last use, insertDrops frees its
		// payload at the match arms, and the next borrow reads a dangling
		// payload -> double free (dm-regmatch-nextmatch repro).
		if inst.BorrowOutSlots {
			for _, t := range inst.Results {
				if t > NoVal {
					use[t] = true
				}
			}
		}
		for _, a := range inst.Args {
			if a <= NoVal {
				continue
			}
			// A slice VIEW shares its source's backing buffer, so using the view
			// is a use of the source: the source must stay live up to here, or
			// insertDrops places its drop at the source's own last use — BEFORE
			// the view's — and the view reads a freed buffer.
			//   a = [10,20,30,40,50]
			//   b = a[2..4]        ; view: cap == 0, data == a.data + 16
			//   print(b)           ; a already freed -> heap addresses
			// m.viewSrc is nil before Analyze (e.g. lowerDeadSourceCopiesToMoves),
			// which leaves the pre-existing behaviour intact.
			for v, guard := a, 0; v > NoVal && guard < 64; guard++ {
				if !definedSoFar[v] {
					use[v] = true
				}
				// A raw `*T` pointer from `owned as *byte` carries no LLVM
				// dataflow back to its source: extending the owner's live range
				// to the pointer's last use is what stops insertDrops from
				// freeing the buffer before the extern call that reads it.
				up, ok := m.rawPtrSrc[v]
				if !ok {
					up, ok = m.viewSrc[v]
				}
				if !ok || up == v {
					break
				}
				v = up
			}
		}
		if inst.Dst > NoVal {
			def[inst.Dst] = true
			definedSoFar[inst.Dst] = true
		}
	}
	return
}

// Dominators computes the immediate dominator of each block using the iterative
// dataflow algorithm. entry dominates itself. Returns a map block -> idom (NoBlock
// for unreachable/entry). Used by borrow-lifetime checks (a borrow must not
// escape its owner's dominator scope).
func (m *Module) Dominators(entry BlockID) map[BlockID]BlockID {
	idom := map[BlockID]BlockID{}
	// collect reachable blocks in some order
	var order []BlockID
	seen := map[BlockID]bool{}
	var visit func(b BlockID)
	visit = func(b BlockID) {
		if b <= NoBlock || seen[b] || int(b) >= len(m.Blocks) {
			return
		}
		seen[b] = true
		order = append(order, b)
		for _, s := range m.Block(b).Succs {
			visit(s)
		}
	}
	visit(entry)

	// initialize: idom[entry]=entry, others undefined
	for _, b := range order {
		if b == entry {
			idom[b] = entry
		} else {
			idom[b] = NoBlock
		}
	}
	changed := true
	for changed {
		changed = false
		for _, b := range order {
			if b == entry {
				continue
			}
			var newIdom BlockID = NoBlock
			for _, p := range m.Block(b).Preds {
				if idom[p] != NoBlock {
					if newIdom == NoBlock {
						newIdom = p
					} else {
						newIdom = intersect(m, idom, p, newIdom)
					}
				}
			}
			if newIdom != NoBlock && idom[b] != newIdom {
				idom[b] = newIdom
				changed = true
			}
		}
	}
	return idom
}

func intersect(m *Module, idom map[BlockID]BlockID, a, b BlockID) BlockID {
	for a != b {
		// walk the deeper of the two up; use block order index as a proxy for depth
		if blockIndex(m, a) < blockIndex(m, b) {
			b = idom[b]
		} else {
			a = idom[a]
		}
		if a == NoBlock || b == NoBlock {
			return NoBlock
		}
	}
	return a
}

func blockIndex(m *Module, b BlockID) int {
	for i, blk := range m.Blocks {
		if blk.ID == b {
			return i
		}
	}
	return 0
}
