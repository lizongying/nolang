package mir

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Diagnostic is a memory-safety finding produced by the analysis passes. These
// are the systematic detectors for the "lots of memory problems" the user is
// seeing: use-after-move, missing/duplicate drop, borrow escape.
type Diagnostic struct {
	Kind  string // "use-after-move" | "missing-drop" | "duplicate-drop" | "borrow-escape" | "raw-ptr-use-after-drop" | "unsupported"
	Func  string
	Block BlockID
	Inst  InstID
	Msg   string
}

// Report aggregates the outcome of Analyze.
type Report struct {
	DropsInserted int
	Diagnostics   []Diagnostic
}

// HasErrors reports whether any diagnostic was emitted.
func (r *Report) HasErrors() bool { return len(r.Diagnostics) > 0 }

// Error implements the error interface so a Report can be returned as an error.
func (r *Report) Error() string {
	if !r.HasErrors() {
		return ""
	}
	s := fmt.Sprintf("%d diagnostic(s):", len(r.Diagnostics))
	for _, d := range r.Diagnostics {
		s += fmt.Sprintf("\n  [%s] %s: %s (func=%s block=%d inst=%d)", d.Kind, d.Msg, "", d.Func, d.Block, d.Inst)
	}
	return s
}

// Analyze runs the full MIR analysis pipeline on the module: builds the CFG,
// inserts exactly-one Drop per owned local (respecting moves), and runs the
// move/borrow checks. It mutates the module (drop insertion) and returns a
// report summarizing what it did and any diagnostics.
// escapingValues returns the set of values in f that OUTLIVE the frame: the
// result / out parameters, anything stored into a struct field or container,
// and — transitively — anything copied into one of those.
//
// The propagation is a linear worklist over srcOf, so escape THROUGH ANOTHER
// VARIABLE (`y = x[0..1]` then `res = y`) is caught, which a
// look-at-the-assignment-target-only rule would miss.
func (m *Module) escapingValues(f *Function) map[ValueID]bool {
	escaped := map[ValueID]bool{}
	var work []ValueID
	mark := func(v ValueID) {
		if v <= NoVal || escaped[v] {
			return
		}
		escaped[v] = true
		work = append(work, v)
	}
	for _, rp := range f.ResultParams {
		mark(rp)
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpSetField:
				// Args = [receiver, value]: stored into the struct, so it
				// outlives the frame.
				if len(inst.Args) >= 2 {
					mark(inst.Args[1])
				}
			case OpIndexStore:
				// Args = [container, index, value]
				if len(inst.Args) >= 3 {
					mark(inst.Args[2])
				}
			}
		}
	}
	// srcOf[v] = the values v was COPIED FROM. Built once, then the escape set
	// is propagated with a linear worklist instead of rescanning every
	// instruction per escaping value (quadratic on large std functions).
	srcOf := map[ValueID][]ValueID{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpMove:
				// BOTH encodings of OpMove — see moveSrc/moveDst in mir.go.
				if dst := moveDst(inst); dst > NoVal && len(inst.Args) >= 1 {
					srcOf[dst] = append(srcOf[dst], inst.Args[0])
				}
			case OpOptionWrap:
				if inst.Dst > NoVal && len(inst.Args) >= 1 {
					srcOf[inst.Dst] = append(srcOf[inst.Dst], inst.Args[0])
				}
			}
		}
	}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		for _, s := range srcOf[v] {
			mark(s)
		}
	}
	return escaped
}

// frameEscapingValues returns the values in f that provably OUTLIVE the frame.
//
// It is the STRICT counterpart of escapingValues. That one is deliberately
// over-approximating — it treats every OpSetField / OpIndexStore target as
// escaping — which is right for slice views, where the only consequence of a
// false positive is a redundant copy. It is wrong for `&T` borrows, which
// cannot be demoted to a copy: `h.p = pt` into a LOCAL holder would be
// rejected even though nothing leaves the frame.
//
// So here a stored value escapes only when the CONTAINER escapes: the escape
// set is seeded from the result / out parameters and propagated along
// "container escapes => stored value escapes" and "copy escapes => source
// escapes" edges.
func (m *Module) frameEscapingValues(f *Function) map[ValueID]bool {
	// deps[v] = the values that escape WHEN v escapes.
	deps := map[ValueID][]ValueID{}
	add := func(v, w ValueID) {
		if v > NoVal && w > NoVal {
			deps[v] = append(deps[v], w)
		}
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpMove:
				// BOTH encodings of OpMove — see moveSrc/moveDst in mir.go.
				add(moveDst(inst), moveSrc(inst))
			case OpOptionWrap:
				add(inst.Dst, inst.Args[0])
			case OpSetField:
				// Args = [receiver, value]: the value outlives the frame only
				// if the struct does.
				if len(inst.Args) >= 2 {
					add(inst.Args[0], inst.Args[1])
				}
			case OpIndexStore:
				// Args = [container, index, value]
				if len(inst.Args) >= 3 {
					add(inst.Args[0], inst.Args[2])
				}
			}
		}
	}
	escaped := map[ValueID]bool{}
	var work []ValueID
	mark := func(v ValueID) {
		if v <= NoVal || escaped[v] {
			return
		}
		escaped[v] = true
		work = append(work, v)
	}
	for _, rp := range f.ResultParams {
		mark(rp)
	}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		for _, w := range deps[v] {
			mark(w)
		}
	}
	return escaped
}

// checkBorrowEscapes rejects a `&T` (view) borrow that OUTLIVES the storage it
// points at.
//
// A view is a raw pointer to another value's slot. Borrowing from a PARAMETER
// is fine — the caller owns it, so it outlives this frame — and that is exactly
// what a method-result view (`v ?&point = self`) does. Borrowing from a LOCAL
// and then letting the pointer escape (returned, or written into a struct the
// caller receives) leaves the caller holding an address into a dead frame:
//
//	mk = () (h holder) { pt = point{...}; h = holder { p: pt, n: 0 } }
//
// `h` is the result out-param, `pt` is a local, so `h.p` dangles the moment
// `mk` returns — this silently read 0 instead of 1. There is no way to repair
// it at codegen time (the field is a pointer by declaration), so the program is
// REFUSED rather than miscompiled.
func (m *Module) checkBorrowEscapes(f *Function, rep *Report) {
	isParam := map[ValueID]bool{}
	for _, p := range f.Params {
		isParam[p] = true
	}
	escaped := m.frameEscapingValues(f)
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpBorrow || len(inst.Args) == 0 {
				continue
			}
			if !escaped[inst.Dst] {
				continue
			}
			src := inst.Args[0]
			// Borrowed from a parameter: the caller owns the storage, so the
			// view remains valid after this frame returns.
			if isParam[src] {
				continue
			}
			rep.Diagnostics = append(rep.Diagnostics, Diagnostic{
				Kind:  "borrow-escape",
				Func:  f.Name,
				Block: bid,
				Inst:  iid,
				Msg: fmt.Sprintf("view %s borrows a local value but escapes the function; "+
					"the borrowed storage dies with the frame, so the caller would hold a "+
					"dangling pointer (borrow from a parameter or from 'self' instead)",
					m.typeStr(inst.Type)),
			})
		}
	}
}

// demoteUnsafeSliceViews turns an OpSliceOp's VIEW flag back off whenever the
// borrowed sub-range cannot be proven to stay valid for as long as the view is
// live. Two hazards, both of which would otherwise leave a dangling alias:
//
//  1. ESCAPE. The result outlives the frame that owns the source — moved into a
//     result / out parameter, stored into a struct field or container, or moved
//     into a value that itself escapes. The caller would be handed a pointer
//     into storage that dies with the frame (tests/slice1.no,
//     tests/move-slice.no).
//
//  2. CLOBBER. The source container's backing buffer is freed or replaced at or
//     after the point the slice is taken — reassigned (`arr = [...]`), mutated
//     through a call that may grow or reallocate it, or written anywhere inside
//     a loop, where a lexically earlier write still executes after the slice on
//     the next iteration (tests/mem-safety/slice-view-escape.no, test 5).
//
// A slice view aliases the source's buffer and carries cap == 0 so it is never
// freed; either hazard turns that into a use-after-free, so the sub-range is
// materialized as an owned copy instead.
//
// The escape set is computed with a small worklist over the instruction stream;
// it is deliberately transitive, so a view that escapes THROUGH ANOTHER VARIABLE
// (`y = x[0..1]` then `res = y`) is caught, which a look-at-the-target-only rule
// would miss.
func (m *Module) demoteUnsafeSliceViews() {
	for fi := range m.Funcs {
		f := &m.Funcs[fi]
		if f.IsExtern {
			continue
		}
		escaped := m.escapingValues(f)
		// ---- program order -------------------------------------------------
		// A linear index over (block, instruction) so we can ask "does the
		// source get clobbered AFTER the slice is taken?".
		ord := map[InstID]int{}
		blockIdx := map[BlockID]int{}
		n := 0
		for bi, bid := range f.Blocks {
			blockIdx[bid] = bi
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				ord[iid] = n
				n++
			}
		}
		// A block is a loop header when a predecessor reaches it via a real
		// back edge (h dominates p). There, program order says nothing about
		// execution order across iterations, so any write to the source at all
		// is treated as a clobber. The old proxy ("pred index >= own index")
		// mislabelled forward edges on irreducible CFGs and reversed layouts.
		inLoop := m.loopHeaders(f)
		// clobbers[v] = program-order positions at which v's backing buffer may
		// be freed or replaced, invalidating every alias into it.
		clobbers := map[ValueID][]int{}
		addClobber := func(v ValueID, at int) {
			if v > NoVal {
				clobbers[v] = append(clobbers[v], at)
			}
		}
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil {
					continue
				}
				at := ord[iid]
				switch inst.Op {
				case OpMove:
					// `dst = src` (EmitMoveInto records the target in Args[1]).
					// Either shape replaces what dst held, and the drop that
					// follows frees the old buffer. Both encodings: moveDst.
					addClobber(moveDst(inst), at)
				case OpCall, OpCallExtern, OpCallFFI:
					// A callee handed the container may reassign, grow or free
					// it; conservatively treat every argument as clobbered.
					for _, a := range inst.Args {
						addClobber(a, at)
					}
				}
			}
		}

		// Demote every slice view that is not provably safe to an owned copy.
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || inst.Op != OpSliceOp {
					continue
				}
				if inst.Int&SliceFlagView == 0 {
					continue
				}
				if escaped[inst.Dst] {
					inst.Int &= ^int64(SliceFlagView)
					continue
				}
				if len(inst.Args) == 0 {
					continue
				}
				// The view aliases Args[0]'s buffer.
				src := inst.Args[0]
				at := ord[iid]
				if inLoop[bid] {
					if len(clobbers[src]) > 0 {
						inst.Int &= ^int64(SliceFlagView)
					}
					continue
				}
				for _, c := range clobbers[src] {
					if c >= at {
						inst.Int &= ^int64(SliceFlagView)
						break
					}
				}
			}
		}
	}
}

// buildViewSrc records, for every surviving slice VIEW, the value whose backing
// buffer it aliases. A view of a view is resolved to the original owner, so a
// single hop in defUse is enough.
//
// Only OpSliceOp with SliceFlagView is an alias; a demoted slice (bit cleared by
// demoteUnsafeSliceViews) owns its own buffer and must NOT keep its source live.
// The resolution is bounded so a malformed cycle cannot hang the compiler.
func (m *Module) buildViewSrc() map[ValueID]ValueID {
	direct := map[ValueID]ValueID{}
	for i := range m.Insts {
		inst := &m.Insts[i]
		if !isLiveSliceView(inst) || inst.Dst <= NoVal {
			continue
		}
		if len(inst.Args) == 0 || inst.Args[0] <= NoVal {
			continue
		}
		direct[inst.Dst] = inst.Args[0]
	}
	resolved := make(map[ValueID]ValueID, len(direct))
	for dst, s := range direct {
		for n := 0; n < 64; n++ {
			up, ok := direct[s]
			if !ok || up == s {
				break
			}
			s = up
		}
		if s != dst {
			resolved[dst] = s
		}
	}
	return resolved
}

// isLiveSliceView reports whether inst produces a slice VIEW that survived
// demoteUnsafeSliceViews: a sub-range aliasing its receiver's backing buffer and
// carrying cap == 0, so it is never itself freed.
//
// Such a value does NOT own what it points at — the RECEIVER frees the buffer —
// which gives two rules that must not drift apart:
//
//	liveness  the receiver must stay alive while the view is used
//	          (buildViewSrc / defUse);
//	ownership an assignment `v = view` is a COPY, never an ownership transfer
//	          (lowerDeadSourceCopiesToMoves).
func isLiveSliceView(inst *Inst) bool {
	return inst != nil && inst.Op == OpSliceOp && inst.Int&SliceFlagView != 0
}

// checkRawPtrUseAfterDrop enforces the invariant that insertDrops must keep
// when a raw `*T` pointer aliases an owned heap buffer: no OpDrop of the owner
// may precede a non-drop use of any pointer in rawPtrSrc, on any CFG path.
//
// It runs a small may-drop fixpoint over the FINAL instruction stream (after
// all drops are placed), independent of defUse: a block kills an owner from the
// incoming set when the block (re)defines it, and an OpDrop adds the owner to
// the outgoing set. Reporting is done in a second pass over the converged sets,
// so a single misplaced drop is reported exactly once.
func (m *Module) checkRawPtrUseAfterDrop(f *Function, rep *Report) {
	if len(m.rawPtrSrc) == 0 {
		return
	}
	isParam := map[ValueID]bool{}
	for _, p := range f.Params {
		isParam[p] = true
	}
	for _, p := range f.ResultParams {
		isParam[p] = true
	}
	in := map[BlockID]map[ValueID]bool{}
	out := map[BlockID]map[ValueID]bool{}
	for _, b := range f.Blocks {
		in[b] = map[ValueID]bool{}
		out[b] = map[ValueID]bool{}
	}
	changed := true
	for changed {
		changed = false
		for _, b := range f.Blocks {
			blk := m.Block(b)
			if blk == nil {
				continue
			}
			cur := map[ValueID]bool{}
			for _, p := range blk.Preds {
				for v := range out[p] {
					cur[v] = true
				}
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst != nil && inst.Dst > NoVal {
					delete(cur, inst.Dst)
				}
			}
			if !sameSet(cur, in[b]) {
				in[b] = cur
				changed = true
			}
			exit := map[ValueID]bool{}
			for v := range cur {
				exit[v] = true
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || inst.Op != OpDrop {
					continue
				}
				for _, a := range inst.Args {
					if a > NoVal && !isParam[a] {
						exit[a] = true
					}
				}
			}
			if !sameSet(exit, out[b]) {
				out[b] = exit
				changed = true
			}
		}
	}
	for _, b := range f.Blocks {
		blk := m.Block(b)
		if blk == nil {
			continue
		}
		dropped := map[ValueID]bool{}
		for v := range in[b] {
			dropped[v] = true
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Op == OpDrop {
				for _, a := range inst.Args {
					if a > NoVal && !isParam[a] {
						dropped[a] = true
					}
				}
				continue
			}
			for _, a := range inst.Args {
				owner, ok := m.rawPtrSrc[a]
				if !ok || owner <= NoVal || isParam[owner] || !dropped[owner] {
					continue
				}
				rep.Diagnostics = append(rep.Diagnostics, Diagnostic{
					Kind:  "raw-ptr-use-after-drop",
					Func:  f.Name,
					Block: b,
					Inst:  iid,
					Msg: fmt.Sprintf("raw pointer %d is used after its owner %d was dropped",
						a, owner),
				})
			}
		}
	}
}

// checkRawPtrClobberEscape closes the two bypasses of the P0 owner pin:
//
//  1. ESCAPE. A raw `*T` derived from an owned heap buffer is an untyped i64
//     handed to C. If that pointer escapes the frame (returned, stored into a
//     result/out parameter or an escaping container), C may keep it after the
//     owner's drop — the P0 pin only lasts until the frame ends.
//  2. CLOBBER. Even while the pointer stays in the frame, reassigning the owner
//     (`a = [...]`), passing it to a call that may grow/reallocate it, or
//     storing over its slot replaces the heap buffer that the raw pointer
//     addresses. Writing inside a loop is additionally unsafe: a clobber on the
//     next iteration invalidates a pointer derived on this one.
//
// Grayscale rollout: NOLANG_MIR_RAW_PTR_GUARD=1 prints report-only diagnostics
// to stderr; NOLANG_MIR_RAW_PTR_GUARD_GATE=1 turns them into hard build errors.
func (m *Module) checkRawPtrClobberEscape(f *Function, rep *Report, hard bool) {
	if len(m.rawPtrSrc) == 0 {
		return
	}
	ord := map[InstID]int{}
	n := 0
	clobbers := map[ValueID][]int{}
	derivation := map[ValueID]int{}
	escaped := m.frameEscapingValues(f)
	inLoop := m.loopHeaders(f)
	// Collect program-order positions and owner clobber sites from the final
	// instruction stream (after insertDrops). OpDrop is deliberately excluded:
	// checkRawPtrUseAfterDrop already owns that invariant.
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			at := n
			ord[iid] = at
			n++
			if inst.BorrowSrc > NoVal && inst.Dst > NoVal {
				derivation[inst.Dst] = at
			}
			switch inst.Op {
			case OpMove:
				if d := moveDst(inst); d > NoVal {
					clobbers[d] = append(clobbers[d], at)
				}
			case OpStore:
				// `store slot, value` replaces the slot's contents (Args[0]),
				// not the value being stored.
				if len(inst.Args) > 0 && inst.Args[0] > NoVal {
					clobbers[inst.Args[0]] = append(clobbers[inst.Args[0]], at)
				}
			case OpCall, OpCallExtern, OpCallFFI:
				// A callee handed the container may grow or reallocate it.
				// Pure container queries (`len`, `cap`) only read the header.
				if inst.Sym == "len" || inst.Sym == "cap" {
					continue
				}
				for _, a := range inst.Args {
					if a > NoVal {
						clobbers[a] = append(clobbers[a], at)
					}
				}
			}
		}
	}
	emit := func(kind string, bid BlockID, iid InstID, msg string) {
		if hard {
			rep.Diagnostics = append(rep.Diagnostics, Diagnostic{
				Kind: kind, Func: f.Name, Block: bid, Inst: iid, Msg: msg,
			})
		} else {
			fmt.Fprintf(os.Stderr,
				"raw-ptr-guard-probe: [%s] %s block=%d inst=%d %s (report-only)\n",
				kind, f.Name, bid, iid, msg)
		}
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			for _, a := range inst.Args {
				owner, ok := m.rawPtrSrc[a]
				if !ok || owner <= NoVal {
					continue
				}
				if escaped[a] {
					emit("raw-ptr-escape", bid, iid, fmt.Sprintf(
						"raw pointer %d derived from owned value %d escapes the function; "+
							"C may retain it past the owner's drop", a, owner))
					continue
				}
				// Only OpCall/... uses of the raw pointer matter for clobber:
				// value-preserving copies (OpMove/OpCast/OpPhi) keep the same
				// buffer, and their own uses are checked in their own block.
				if inst.Op != OpCall && inst.Op != OpCallExtern && inst.Op != OpCallFFI {
					continue
				}
				at := ord[iid]
				from := derivation[a]
				safe := true
				for _, c := range clobbers[owner] {
					if c > from && c < at {
						safe = false
						break
					}
				}
				if safe && inLoop[bid] && len(clobbers[owner]) > 0 {
					safe = false
				}
				if !safe {
					emit("raw-ptr-clobber", bid, iid, fmt.Sprintf(
						"owner %d of raw pointer %d is reassigned or grown before its last use; "+
							"the pointer may address a freed buffer", owner, a))
				}
			}
		}
	}
}

// buildRawPtrSrc resolves every raw `*T` pointer derived from an owned heap
// buffer to the value that owns that buffer. Inst.BorrowSrc is stamped by
// KCast lowering for `ownedSliceOrStr as *T`; the edge is then carried through
// value-preserving copies (OpMove/OpCast/OpPhi) and resolved transitively so a
// single defUse hop reaches the original owner.
//
// Unlike viewSrc this is about UNTYPED pointers: codegen hands the i64 address
// to C, so LLVM sees no dataflow edge back to the %vec/%str-long. Without this
// map insertDrops sees the owner's last use at the cast and frees the buffer
// before the extern call that still holds the pointer (see Inst.BorrowSrc).
func (m *Module) buildRawPtrSrc() map[ValueID]ValueID {
	direct := map[ValueID]ValueID{}
	for i := range m.Insts {
		inst := &m.Insts[i]
		if inst.BorrowSrc <= NoVal || inst.Dst <= NoVal || inst.Dst == inst.BorrowSrc {
			continue
		}
		direct[inst.Dst] = inst.BorrowSrc
	}
	// A few fixpoint passes: OpPhi operands can come from blocks lowered after
	// the phi itself, so program order alone is not enough.
	for pass := 0; pass < 8; pass++ {
		changed := false
		for i := range m.Insts {
			inst := &m.Insts[i]
			if inst.Dst <= NoVal || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
				continue
			}
			if inst.Op != OpMove && inst.Op != OpCast && inst.Op != OpPhi {
				continue
			}
			if up, ok := direct[inst.Args[0]]; ok && direct[inst.Dst] != up {
				direct[inst.Dst] = up
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	resolved := make(map[ValueID]ValueID, len(direct))
	for dst, s := range direct {
		for n := 0; n < 64; n++ {
			up, ok := direct[s]
			if !ok || up == s {
				break
			}
			s = up
		}
		if s != dst {
			resolved[dst] = s
		}
	}
	return resolved
}

func (m *Module) Analyze() *Report {
	m.BuildCFG()
	// Rebuild the owning-enum marks from scratch: Analyze may run more than once
	// on the same Module (tests re-analyze after mutating the IR), and a stale
	// ValueID left owning would keep a drop the new IR no longer warrants.
	m.enumOwnsPayload = map[ValueID]bool{}
	// Same reasoning for the spawn-argument move set: it is recomputed by
	// insertDrops below, and a stale entry would make emitAsyncRun skip a deep
	// copy for a value whose drop was NOT suppressed this time — a double free.
	m.spawnArgMoves = map[ValueID]bool{}
	// Recomputed by insertDrops; stale entries would make checkDropCount skip a
	// legitimate missing-drop check and checkMoves skip a real double-free.
	m.peelAliasSuppressed = map[ValueID]bool{}
	m.peelSourceDrops = map[ValueID]bool{}
	// Same reasoning again for the spawn-argument SHARE set (§4.2 b): a stale
	// entry would make emitAsyncRun skip the deep copy AND emit a retain for a
	// value whose gate no longer holds — a double reference with no matching
	// release, i.e. a leak or a double free.
	m.spawnArgRetains = map[ValueID]bool{}
	// Slice-view aliases: a surviving view (SliceFlagView) shares its source's
	// buffer, so the source must stay live wherever the view is used. Rebuilt
	// here (after demoteUnsafeSliceViews has cleared the bit on every view it
	// refused) and read back by defUse. A stale entry would extend the live
	// range of a value that is no longer an alias.
	m.viewSrc = m.buildViewSrc()
	// Same liveness contract for raw `*T` pointers derived from owned heap
	// buffers: a use of p is a use of its owner, so the owner's drop cannot
	// land before the extern call that receives p.
	m.rawPtrSrc = m.buildRawPtrSrc()
	// Phase 2 needs a whole-module pre-pass: a caller must know whether a callee
	// consumes the enum it passes, and a callee may be analyzed after its caller.
	m.markEnumParamOwners()
	rep := &Report{}
	// Report-only partial-move probe. Default OFF: the hard must-moved gate
	// above stays the sole authority and the extra fixpoint is not paid for.
	mayMovedProbeOn := os.Getenv("NOLANG_MIR_MAY_MOVED") != ""
	mayMovedTotal := 0
	// Path-sensitive duplicate-drop probe. Default OFF: a corpus sweep found
	// 19 REAL same-block double disposals (e.g. test-vec-str-assign: i65 and
	// i623 both drop v44 with no redefinition between) that stdout/RSS gates
	// miss because freeing a small buffer twice often does not abort. Until
	// insertDrops is fixed, a hard gate here would reject valid programs.
	//   NOLANG_MIR_DUP_DROP=1       -> report-only stderr (measurement)
	//   NOLANG_MIR_DUP_DROP_GATE=1  -> hard diagnostics (post-fix gate)
	dupDropProbe := os.Getenv("NOLANG_MIR_DUP_DROP") != ""
	dupDropGate := os.Getenv("NOLANG_MIR_DUP_DROP_GATE") != ""
	// P1 raw-pointer clobber/escape guard. Grayscale first: report-only with
	// NOLANG_MIR_RAW_PTR_GUARD=1, hard build gate with
	// NOLANG_MIR_RAW_PTR_GUARD_GATE=1.
	rawPtrGuardProbe := os.Getenv("NOLANG_MIR_RAW_PTR_GUARD") != ""
	rawPtrGuardGate := os.Getenv("NOLANG_MIR_RAW_PTR_GUARD_GATE") != ""
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.IsExtern {
			continue
		}
		// P4 / tier C: refcount every borrow read BEFORE the drops are placed,
		// so the drop pass sees the retain when it decides what to drop.
		m.insertBorrowRetains(f)
		m.insertDrops(f, rep)
		// P4 contract guard: a borrow retained before its owner's drop makes
		// the owner's deep free skip element destruction (rc>1), and the last
		// shallow release never frees those elements. Demote exactly those
		// read sites to owned deep copies; cheap borrows that die first keep
		// their retain/release path.
		m.demoteOutlivingBorrowReleases(f)
		m.checkMoves(f, rep)
		if mayMovedProbeOn {
			for _, d := range m.probeMayMoved(f) {
				mayMovedTotal++
				fmt.Fprintf(os.Stderr,
					"may-moved-probe: %s block=%d inst=%d value=%d (report-only, not a build failure)\n",
					d.Func, d.Block, d.Inst, d.Value)
			}
		}
		m.checkDropCount(f, rep)
		// Path-sensitive second-disposal check. checkDropCount only sees the
		// global instruction count (c>1 is legal across paths); this closes the
		// same-path double-free gap with a must-dropped fixpoint.
		if dupDropProbe || dupDropGate {
			for _, d := range m.findDuplicateDrops(f) {
				if dupDropGate {
					rep.Diagnostics = append(rep.Diagnostics, d)
				} else {
					fmt.Fprintf(os.Stderr, "duplicate-drop-probe: %s block=%d inst=%d %s (report-only)\n",
						d.Func, d.Block, d.Inst, d.Msg)
				}
			}
		}
		// R-tier counterpart of checkDropCount: invariant I3 for task handles
		// (NOLANG-OWNERSHIP-MODEL.md §3.5 / §4.5, roadmap P6). Runs after the
		// drops are placed so it sees the final instruction stream.
		m.checkRefBalance(f, rep)
		// Invariant I1 for the tier partition (§3.1 / §3.3). It must run AFTER
		// insertDrops: the partition reads back the RECORDED decisions
		// (spawnArgRetains) and the final instruction stream, so running it
		// earlier would compare the inference against a program that no longer
		// exists. A diagnostic here is a hard build failure (§3.3 / §6.2).
		m.checkTierSoundness(f, rep)
		m.checkBorrowEscapes(f, rep)
		// Hard gate for the `as *byte` pin invariant: no OpDrop of an owner
		// may precede a use of a raw pointer derived from it.
		m.checkRawPtrUseAfterDrop(f, rep)
		if rawPtrGuardProbe || rawPtrGuardGate {
			m.checkRawPtrClobberEscape(f, rep, rawPtrGuardGate)
		}
	}
	// P3 (NOLANG-OWNERSHIP-MODEL.md §4.3): spawn-graph linearization. Report
	// only — it decides nothing, and DumpSpawnGraph is a no-op unless
	// NOLANG_MIR_SPAWN_GRAPH=1 is set.
	m.DumpSpawnGraph()
	// P5 sizing (NOLANG-OWNERSHIP-MODEL.md §5 P5, "參數側"): how many spawn
	// arguments could avoid the P0 deep copy by being MOVED instead of copied.
	// Report only, gated on NOLANG_MIR_SPAWN_ARG_MOVE=1.
	m.DumpSpawnArgMoveStats()
	// P1 (NOLANG-OWNERSHIP-MODEL.md §3.1/§4.1): the tier partition. Since v2.6
	// the inference is REAL (tierConstraint answers §3.1's table, the C-tier
	// borrow views are seeded from the IR) and checkTierSoundness above makes it
	// a build gate — so DumpTiers is no longer the only observable, it is the
	// measurement surface. Still a no-op unless NOLANG_MIR_TIER=1 is set.
	m.DumpTiers()
	// DETERMINISTIC DIAGNOSTIC ORDER. Several checks append their diagnostics
	// while ranging a Go map (checkDropCount's `for v := range declared`, and
	// the drop-count walk itself), so a build that hard-fails could print the
	// same set of `[missing-drop]` lines in a different order on every run.
	// That makes CI logs and any diff-based triage non-reproducible. The order
	// carries no meaning — sort it. Sorting is stable on the full tuple, so
	// identical diagnostics keep their relative order.
	sort.SliceStable(rep.Diagnostics, func(i, j int) bool {
		a, b := rep.Diagnostics[i], rep.Diagnostics[j]
		if a.Func != b.Func {
			return a.Func < b.Func
		}
		if a.Block != b.Block {
			return a.Block < b.Block
		}
		if a.Inst != b.Inst {
			return a.Inst < b.Inst
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Msg < b.Msg
	})
	if mayMovedProbeOn {
		fmt.Fprintf(os.Stderr, "may-moved-probe: %d candidate(s) across %d function(s)\n",
			mayMovedTotal, len(m.Funcs))
	}
	return rep
}

// isOwnedVal reports whether v is an OWNED value in the pre-existing sense
// (`Type.Owned`: str / vec / []T / map / ?owned).
//
// This is the LOWERER-facing predicate, and its meaning is narrower than it
// looks: hir2mir uses it (via isOwnedLocal) to decide whether a binding
// `let x = y` ALIASES `y` or gets its own copied slot — owned values alias, so
// only one drop is needed for the shared slot. Widening it would silently turn
// every struct binding into an alias.
//
// The DROP machinery must therefore ask a different question; see
// dropOwnsHeap below.
func (m *Module) isOwnedVal(f *Function, v ValueID) bool {
	if v <= NoVal {
		return false
	}
	if t, ok := f.LocalTypes[v]; ok {
		if ty := m.Type(t); ty != nil {
			return ty.Owned
		}
	}
	if val := m.Value(v); val != nil {
		if ty := m.Type(val.Type); ty != nil {
			return ty.Owned
		}
	}
	return false
}

// dropOwnsHeap reports whether v must be freed when it dies. It is
// isOwnedVal's answer PLUS structs whose pointer layout gives them
// separately-allocated pointees (Module.typeOwnsHeap).
//
// The two predicates are deliberately separate. `Type.Owned` is stamped into
// TypeMap at intern time and doubles as the lowerer's "does a binding alias"
// signal; a struct is not owned in that sense (binding one must COPY it), yet
// it does own heap that a drop has to free.
func (m *Module) dropOwnsHeap(f *Function, v ValueID) bool {
	if v <= NoVal {
		return false
	}
	// OWNING TAGGED ENUM (see enumOwnsPayload): the value is matched two or more
	// times, so no single extraction could take the payload out. The enum keeps
	// it and frees it through a tag-switched destructor. This is a VALUE-level
	// answer and must be asked BEFORE the type-level one: the enum's own
	// Type.Owned is false by design (widening it would change the ABI for every
	// enum and make single-use enums double-free).
	if m.enumOwnsPayload[v] {
		return true
	}
	if t, ok := f.LocalTypes[v]; ok {
		if ty := m.Type(t); ty != nil {
			return m.typeOwnsHeap(ty)
		}
	}
	if val := m.Value(v); val != nil {
		if ty := m.Type(val.Type); ty != nil {
			return m.typeOwnsHeap(ty)
		}
	}
	return false
}

// markEnumPayloadOwners decides, for one function, which tagged-enum VALUES own
// their payload. It is the Phase-1 core of
// docs/design/tagged-enum-payload-ownership.md, and it implements the language
// principle "one use is a move, several uses are a clone".
//
// Rationale. A tagged enum is a union whose payload extraction
// (OpEnumField/emitEnumField) is a plain by-value load — it MOVES the payload
// out, and the extraction result becomes the owner the drop pass frees. That is
// exactly right when the value is matched once. Matched twice, the first
// extraction's drop frees the buffer the second extraction still reads: the
// second match printed an empty string (and, before the arm-binding fix,
// double-freed). The fix has to be at the VALUE level, not the TYPE level —
// making every payload-carrying enum owning would double-free the single-use
// ones, whose payload was already moved out.
//
// The criterion is "matched twice", NOT "extracted twice", and the difference
// is load-bearing. ONE match of a multi-field variant extracts EVERY field:
//
//	rect(w, h) -> ...      ; emits OpEnumField slot 0 AND slot 1
//
// so counting extractions would call `rect` matched-once "owning", suppress the
// move-source exemption, and trip checkMoves' use-after-move on the value
// (observed on tests/tagged-enum.no's `shape`). What actually identifies a
// repeated MATCH is the ARM BODY, and each arm body is lowered into its own
// basic block, so:
//
//	owning(v) <=> two or more blocks extracted v with the SAME slot set
//
// One block extracting several slots is a single match of one variant; two
// blocks extracting the same slot set is the same variant matched twice. Two
// blocks extracting DIFFERENT slot sets are different arms of one match (the
// variant was not statically known) and are deliberately left on the move path.
//
// Two exclusions, both to keep the "exactly one drop per payload" invariant:
//
//   - MOVE DESTINATIONS. `r e-res = q` lowers to a bitwise OpMove of the
//     { tag, payload } struct, i.e. an ALIAS, not a transfer (an enum's payload
//     lives inline in the enum, so a bitwise copy copies the data pointer).
//     If both `q` and `r` were marked owning, both would be dropped and the
//     shared payload freed twice. Only the origin of the alias chain owns;
//     insertDrops' moveSrc rule is adjusted in the same way (see there).
//   - ENUMS WHOSE PAYLOAD THE HELPER CANNOT FREE. enumPayloadFreeable gates on
//     the field shapes emitEnumDropHelper knows: `str`, slices/`vec`, and
//     inline structs with owned leaves or pointees. An enum with, say, an
//     `?T` payload is left on the pre-existing move-once path rather than
//     half-freed — leaking is the safe side to err on.
//
// Values extracted ZERO times are deliberately left alone: that is the
// pre-existing leak tracked as Phase 3, and fixing it here would widen the
// blast radius of this change for no benefit to the reported bug.
func (m *Module) markEnumPayloadOwners(f *Function) {
	if f == nil {
		return
	}
	// byBlock[v][block] = the set of payload slots that block extracted from v.
	byBlock := map[ValueID]map[BlockID]map[int64]bool{}
	moveDest := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpEnumField:
				if len(inst.Args) == 0 || inst.Args[0] <= NoVal {
					continue
				}
				v := inst.Args[0]
				if byBlock[v] == nil {
					byBlock[v] = map[BlockID]map[int64]bool{}
				}
				if byBlock[v][bid] == nil {
					byBlock[v][bid] = map[int64]bool{}
				}
				byBlock[v][bid][inst.Int] = true
			case OpMove:
				// Record enum-typed move DESTINATIONS so the alias's own slot
				// is never given a second drop (see the doc comment above).
				//
				// ⚠️ BOTH encodings (moveDst). `t e-res = q` defines a fresh t
				// (Dst set), but the REASSIGNMENT `t = q` stores into t's
				// existing slot through EmitMoveInto (Dst == NoVal, target in
				// Args[1]). Reading only inst.Dst left the assignment target out
				// of moveDest, so R5 marked BOTH t and q owning and emitted two
				// drops for one buffer — a double free:
				//
				//	t e-res = fail
				//	q e-res = ok('hi')
				//	t = q            ; move dst=0 args=[q t]
				//	                 ; -> drop q AND drop t, one shared payload
				if moveSrc(inst) <= NoVal {
					continue
				}
				if dst := moveDst(inst); dst > NoVal {
					if ty := m.valueTypeOf(f, dst); ty != nil && ty.Kind == KindEnum {
						moveDest[dst] = true
					}
				}
			}
		}
	}
	// R3 (same function): two arm bodies extracted the same slot set — the same
	// variant matched twice, so no single extraction can take the payload.
	candidates := map[ValueID]bool{}
	for v, blocks := range byBlock {
		if sameSlotSetTwice(blocks) {
			candidates[v] = true
		}
	}

	// R2 (cross-function): v is handed to a callee that CONSUMES its enum
	// parameter. R1 already made that parameter owning, so the callee only
	// borrows or clones; the payload must therefore be freed HERE, by the side
	// that owns the storage. Values that also escape into a sink are excluded —
	// see enumEscapeSinks for why a leak beats a dangling alias there.
	escaped := m.enumEscapeSinks(f)
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpCall || inst.Callee != NoVal {
				continue // not a direct call to a named function
			}
			if !m.calleeConsumesEnumArg(inst.Sym) {
				continue
			}
			for _, a := range inst.Args {
				if a <= NoVal || escaped[a] {
					continue
				}
				if ty := m.valueTypeOf(f, a); ty != nil && ty.Kind == KindEnum {
					candidates[a] = true
				}
			}
		}
	}

	// R5 (Phase 3, same function): the payload was NEVER extracted here, so
	// nothing took it out and this value is still the only possible drop site.
	// Before this rule `q e-res = ok('hi')` with no match at all — or handed
	// only to a callee that does not extract — leaked the payload silently:
	// no extraction meant no owner, and an unowned enum is never dropped.
	//
	// Excluded, each for a concrete reason:
	//   - parameters: a borrowed input is not owned here, and marking one would
	//     also flip R2's trigger (calleeConsumesEnumArg) for a callee that in
	//     fact consumes nothing. The CALLER's own value picks R5 up instead.
	//   - move destinations: an alias, not an owner (the moveDest gate below);
	//     the alias's SOURCE is the value R5 marks, which is also what makes
	//     Phase 2b's dead-alias transfer case drop.
	//   - escaped values: a sink (container element, option/struct field,
	//     opaque call) keeps a shallow alias that the drop machinery never
	//     traverses, so freeing here would leave it dangling. Same gate as R2.
	isParam := map[ValueID]bool{}
	for _, p := range f.Params {
		isParam[p] = true
	}
	for _, p := range f.ResultParams {
		isParam[p] = true
	}
	sites := m.enumExtractSites[f.ID]
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Dst <= NoVal {
				continue
			}
			v := inst.Dst
			if sites[v] || isParam[v] || escaped[v] {
				continue
			}
			candidates[v] = true
		}
	}

	for v := range candidates {
		if moveDest[v] {
			continue
		}
		ty := m.valueTypeOf(f, v)
		if ty == nil || ty.Kind != KindEnum || !m.enumPayloadFreeable(ty) {
			continue
		}
		if m.enumOwnsPayload == nil {
			m.enumOwnsPayload = map[ValueID]bool{}
		}
		m.enumOwnsPayload[v] = true
	}
}

// markEnumParamOwners is the Phase-2 (cross-function) pre-pass. A tagged enum
// crosses a call boundary as a POINTER TO THE CALLER'S SLOT
//
//	call void @show(ptr %v1.s)                        ; caller
//	define void @show(ptr readonly captures(none) %p0) ; callee reads caller's storage
//
// so the callee's parameter IS the caller's storage: the callee must never free
// that payload, and the caller must. This function does the callee half (R1) and
// records the per-function extraction sites the caller half (R2, in
// markEnumPayloadOwners) consults.
//
// It must run for the WHOLE module before any per-function drop analysis, since
// a callee can be analyzed after its caller. See
// docs/design/tagged-enum-payload-ownership.md §9.
func (m *Module) markEnumParamOwners() {
	m.enumExtractSites = map[FuncID]map[ValueID]bool{}
	m.enumCtorMoveParams = map[FuncID]map[int]bool{}
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.IsExtern {
			continue
		}
		sites := map[ValueID]bool{}
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || inst.Op != OpEnumField {
					continue
				}
				if len(inst.Args) == 0 || inst.Args[0] <= NoVal {
					continue
				}
				sites[inst.Args[0]] = true
			}
		}
		if len(sites) > 0 {
			m.enumExtractSites[f.ID] = sites
		}
	}
	// A single-block wrapper that constructs a tagged enum directly from one of
	// its parameters transfers that parameter into the enum. Record the exact
	// argument positions so the caller can suppress the matching drop. Requiring
	// one total use avoids claiming a move when the parameter is read elsewhere;
	// requiring one block keeps the transfer unconditional.
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.IsExtern || f.Variadic || len(f.Blocks) != 1 {
			continue
		}
		paramIndex := make(map[ValueID]int, len(f.Params))
		for idx, p := range f.Params {
			paramIndex[p] = idx
		}
		uses := map[ValueID]int{}
		ctorParams := map[int]bool{}
		blk := m.Block(f.Blocks[0])
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			for _, a := range inst.Args {
				if a > NoVal {
					uses[a]++
				}
			}
			if inst.Op != OpEnumNew {
				continue
			}
			for _, a := range inst.Args {
				if idx, ok := paramIndex[a]; ok {
					ctorParams[idx] = true
				}
			}
		}
		moved := map[int]bool{}
		for idx := range ctorParams {
			if uses[f.Params[idx]] == 1 {
				moved[idx] = true
			}
		}
		if len(moved) > 0 {
			m.enumCtorMoveParams[f.ID] = moved
		}
	}
	// R1: a borrowed enum parameter the callee extracts must be owning IN THE
	// CALLEE, so its extraction clones (owned `str`) or borrows (%vec / inline
	// struct) instead of moving the payload out and dropping it. Parameters are
	// already excluded from `droppable`, so this never makes the callee free
	// anything — it only stops the callee from freeing the CALLER's buffer.
	//
	// Gated on enumPayloadFreeable for the same reason as the other rules: if
	// the helper cannot free the payload, the callee must keep moving it out
	// (today's behaviour) rather than borrow it and leave it unfreed forever.
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.IsExtern {
			continue
		}
		sites := m.enumExtractSites[f.ID]
		if len(sites) == 0 {
			continue
		}
		for _, p := range f.Params {
			if !sites[p] {
				continue
			}
			ty := m.valueTypeOf(f, p)
			if ty == nil || ty.Kind != KindEnum || !m.enumPayloadFreeable(ty) {
				continue
			}
			m.enumOwnsPayload[p] = true
		}
	}
}

// markEnumConstructorCallMoves records the call arguments whose ownership is
// transferred into the callee's returned enum. Drop insertion and leak checking
// must use the same whole-module decision; otherwise suppressing the caller's
// drop without the matching leak exemption rejects valid constructor wrappers.
func (m *Module) markEnumConstructorCallMoves(inst *Inst, moveSrc map[ValueID]bool) {
	if inst == nil || inst.Op != OpCall || inst.Callee != NoVal {
		return
	}
	cid, ok := m.FuncByName[inst.Sym]
	if !ok {
		return
	}
	for idx := range m.enumCtorMoveParams[cid] {
		if idx < len(inst.Args) && inst.Args[idx] > NoVal {
			moveSrc[inst.Args[idx]] = true
		}
	}
}

// calleeConsumesEnumArg reports whether the named callee takes ownership-relevant
// action on an enum parameter — precisely, whether markEnumParamOwners marked one
// of its parameters owning (R1). Only then must the caller take the payload's
// ownership over, which is what keeps R2's blast radius to the calls that
// actually move the payload rather than to every enum argument in the corpus.
//
// Variadic callees are skipped: their actual arguments do not map one-to-one
// onto parameters, so "this callee consumes an enum" cannot be attributed to a
// specific argument.
func (m *Module) calleeConsumesEnumArg(sym string) bool {
	if sym == "" {
		return false
	}
	cid, ok := m.FuncByName[sym]
	if !ok {
		return false
	}
	callee := m.Func(cid)
	if callee == nil || callee.IsExtern || callee.Variadic {
		return false
	}
	for _, p := range callee.Params {
		if m.enumOwnsPayload[p] {
			return true
		}
	}
	return false
}

// enumEscapeSinks returns the enum values in f whose payload may be aliased by
// storage that outlives the current statement: a container element, an option
// payload, another tagged enum's payload, a struct field, a result parameter, a
// call that may store its argument (see the OpCall case), or — transitively — a
// value that itself escapes.
//
// R2 declines to make such a value owning. Freeing it at its own last use would
// leave the sink pointing at freed memory, and the sink is NOT something the
// drop machinery frees (a tagged enum is not an owned type and its payload slots
// are not traversed), so the alias would dangle. A leak is the safe side to err
// on: see docs/design/tagged-enum-payload-ownership.md §9.3/§9.5.
//
// Every argument of a sink op counts, not just the stored one. Over-approximating
// escape is safe — it can only make R2 more conservative — whereas guessing the
// argument positions wrong could miss a real escape.
func (m *Module) enumEscapeSinks(f *Function) map[ValueID]bool {
	escaped := map[ValueID]bool{}
	for _, p := range f.ResultParams {
		escaped[p] = true // handed back to the caller: outlives this frame
	}
	for {
		changed := false
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil {
					continue
				}
				switch inst.Op {
				case OpSetField, OpEnumNew:
					for _, a := range inst.Args {
						if a > NoVal && !escaped[a] {
							escaped[a] = true
							changed = true
						}
					}
				case OpOptionWrap:
					// A cloneable enum is either transferred to a dead option or
					// deep-copied into a live one. In neither case does the option
					// retain an alias to the source's payload.
					if len(inst.Args) > 0 {
						a := inst.Args[0]
						if t := m.valueTypeOf(f, a); t != nil && t.Kind == KindEnum && m.enumPayloadCloneable(t) {
							continue
						}
						if a > NoVal && !escaped[a] {
							escaped[a] = true
							changed = true
						}
					}
				case OpIndexStore:
					// Args[2] is the stored value. Container stores clone enum
					// payloads, while the receiver and index remain conservative.
					for i, a := range inst.Args {
						if i == 2 {
							if t := m.valueTypeOf(f, a); t != nil && t.Kind == KindEnum && m.enumPayloadCloneable(t) {
								continue
							}
						}
						if a > NoVal && !escaped[a] {
							escaped[a] = true
							changed = true
						}
					}
				case OpMove:
					// A move is a bitwise alias, so v's payload is reachable
					// through w: if w escapes, so does v.
					//
					// ⚠️ Read BOTH encodings of an OpMove (moveSrc/moveDst in
					// mir.go):
					//   `dst=w args=[v]`   the scrutinee binding
					//   `dst=0 args=[v w]` an assignment statement (EmitMoveInto)
					// Only reading the first left the second invisible, so
					// `r = q` with `r` a RESULT PARAMETER never propagated the
					// escape back to `q`. R5 then made `q` owning and dropped
					// the very payload the caller had been handed: `got: made`
					// became `got:    ` (silent use-after-free) — see
					// tests/tagged-enum-zero-match.no case 11/12.
					src := moveSrc(inst)
					if src > NoVal {
						if dst := moveDst(inst); dst > NoVal && escaped[dst] && !escaped[src] {
							escaped[src] = true
							changed = true
						}
					}
				case OpCall, OpCallExtern, OpCallFFI:
					// A call to a Nolang function is R2's own trigger and is
					// analysed by its callee's extraction sites — do not treat
					// its arguments as escaping, or R2 could never fire.
					if inst.Op == OpCall && inst.Callee == NoVal {
						if _, _, ok := lookupBuiltin(inst.Sym); !ok {
							continue
						}
						if isVecPushSym(inst.Sym) && len(inst.Args) > 1 && inst.Args[1] > NoVal {
							if ty := m.valueTypeOf(f, inst.Args[1]); ty != nil && ty.Kind == KindEnum && m.enumPayloadCloneable(ty) {
								continue
							}
						}
					}
					// Everything else is opaque storage. `l.push(q)` is the
					// motivating case: it is an OpCall to the `vec.push`
					// builtin, NOT an OpIndexStore, and it copies q into a
					// container whose elements the drop machinery never
					// traverses (a tagged enum is not an owned type, so its
					// payload slots are not visited) — so the element aliases
					// q's buffer without owning it. Extern/FFI calls and
					// indirect calls through a function pointer are equally
					// opaque. Mark every argument escaped: over-approximating
					// can only make R2 decline to free, which leaks instead of
					// dangling — the same safe side as the sinks above.
					for _, a := range inst.Args {
						if a > NoVal && !escaped[a] {
							escaped[a] = true
							changed = true
						}
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	return escaped
}

// sameSlotSetTwice reports whether two of the given blocks extracted the same
// set of payload slots — i.e. the same variant was matched by two arm bodies.
func sameSlotSetTwice(blocks map[BlockID]map[int64]bool) bool {
	seen := map[string]bool{}
	for _, slots := range blocks {
		keys := make([]int64, 0, len(slots))
		for s := range slots {
			keys = append(keys, s)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		parts := make([]string, 0, len(keys))
		for _, s := range keys {
			parts = append(parts, fmt.Sprintf("%d", s))
		}
		key := strings.Join(parts, ",")
		if seen[key] {
			return true
		}
		seen[key] = true
	}
	return false
}

// enumPayloadFreeable reports whether every owned payload field of the enum
// type is one emitEnumDropHelper can free, so marking the value owning cannot
// produce a half-freed payload. Conservative by construction: an unrecognised
// owned field shape returns false, leaving that enum on the move-once path.
func (m *Module) enumPayloadFreeable(ty *Type) bool {
	if ty == nil || ty.Kind != KindEnum {
		return false
	}
	ei := m.TaggedEnums[ty.Raw]
	if ei == nil {
		return false
	}
	for vi := range ei.Variants {
		for _, raw := range ei.Variants[vi].Fields {
			ft := m.Type(m.internType(raw))
			if ft == nil {
				return false
			}
			if !m.typeOwnsHeap(ft) {
				continue // owns nothing: nothing to free, nothing to get wrong
			}
			if !m.enumFieldFreeable(ft) {
				return false
			}
		}
	}
	return true
}

// enumFieldFreeable is the field-shape whitelist behind enumPayloadFreeable; it
// must stay in lockstep with the free cases in emitEnumDropHelper.
func (m *Module) enumFieldFreeable(ft *Type) bool {
	switch ft.Kind {
	case KindStr, KindSlice:
		return true
	case KindStruct:
		key := m.StructKeyOf(ft.Raw)
		return key != "" && (m.StructHasPtrFields(key) || m.StructHasOwnedLeafFields(key))
	}
	return false
}

// enumPayloadCloneable reports whether every owned payload field of the enum
// type has a deep-copy helper available, so a bitwise alias of the enum can be
// BROKEN with a real copy rather than merely freed.
//
// Deliberately narrower than enumPayloadFreeable: freeing a field needs only its
// address, whereas cloning it needs a cloner, and today only `str` (@str_clone)
// and slice (vecDeepClone) have one. A struct-with-pointees field therefore
// returns false, which keeps that enum on the pre-existing path — a leak, or the
// analyzer's loud `[use-after-move]` — rather than emitting a half-deep copy
// that would double-free. See docs/design/tagged-enum-payload-ownership.md §10.
func (m *Module) enumPayloadCloneable(ty *Type) bool {
	if ty == nil || ty.Kind != KindEnum {
		return false
	}
	ei := m.TaggedEnums[ty.Raw]
	if ei == nil {
		return false
	}
	for vi := range ei.Variants {
		for _, raw := range ei.Variants[vi].Fields {
			ft := m.Type(m.internType(raw))
			if ft == nil {
				return false
			}
			if !m.typeOwnsHeap(ft) {
				continue // owns nothing: nothing to copy, nothing to get wrong
			}
			switch ft.Kind {
			case KindStr:
				// @str_clone
			case KindSlice:
				// vecDeepClone; the element type must be resolvable for the
				// helper to be specialised on it.
				if ft.Elem == NoType {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// moveEnumSharesHeap reports whether inst is an OpMove of a tagged enum whose
// payload owns heap. Such a move is a bitwise ALIAS of that heap, not a transfer
// of it: the payload lives INLINE in the enum, so the copy leaves both slots
// pointing at one buffer.
func (m *Module) moveEnumSharesHeap(f *Function, inst *Inst) bool {
	if inst == nil || inst.Op != OpMove || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
		return false
	}
	ty := m.valueTypeOf(f, inst.Args[0])
	return ty != nil && ty.Kind == KindEnum && m.enumPayloadCloneable(ty)
}

// valueTypeOf resolves v's nolang type the same way isOwnedVal / dropOwnsHeap
// (and codegen's ptype) do: the function-local type table first, then the value
// table. Returns nil when the type is unknown.
func (m *Module) valueTypeOf(f *Function, v ValueID) *Type {
	if v <= NoVal {
		return nil
	}
	if t, ok := f.LocalTypes[v]; ok {
		if ty := m.Type(t); ty != nil {
			return ty
		}
	}
	if val := m.Value(v); val != nil {
		if ty := m.Type(val.Type); ty != nil {
			return ty
		}
	}
	return nil
}

// readAfterInBlock reports whether v is read by any instruction that comes AFTER
// `after` in the same block, in program order.
//
// Liveness alone cannot answer this. `liveOut[b][v]` says "v is read in some
// SUCCESSOR of b", so a value whose last read sits in the same block as the
// instruction under test reports liveOut == false even though it is plainly
// still needed — and `h2 = h; print(h.p.x)` is exactly that shape, which would
// wrongly classify a copy as a move.
//
// This mirrors the linear program-order index demoteUnsafeSliceViews builds
// (`ord[InstID]`); a loop back-edge makes program order a conservative
// approximation, which is the safe direction here: it can only make us choose
// CLONE over MOVE.
func (m *Module) readAfterInBlock(bid BlockID, after InstID, v ValueID) bool {
	if v <= NoVal {
		return false
	}
	blk := m.Block(bid)
	if blk == nil {
		return false
	}
	seen := false
	for _, iid := range blk.Insts {
		if iid == after {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		inst := m.Inst(iid)
		if inst == nil {
			continue
		}
		for _, a := range inst.Args {
			if a == v {
				return true
			}
		}
	}
	return false
}

// readNonDropAfterInBlock is readAfterInBlock minus the DISPOSAL ops (OpDrop /
// OpRelease): it answers "is v's DATA still used after this point", which is
// what decides clone-vs-transfer for a bitwise-copied value. Neither op reads
// the bytes — each just gives up ownership — so neither counts as a use.
// readAfterInBlock itself is left alone because the struct-pointer path wants
// the conservative answer (any later mention).
func (m *Module) readNonDropAfterInBlock(bid BlockID, after InstID, v ValueID) bool {
	if v <= NoVal {
		return false
	}
	blk := m.Block(bid)
	if blk == nil {
		return false
	}
	seen := false
	for _, iid := range blk.Insts {
		if iid == after {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		inst := m.Inst(iid)
		if inst == nil || inst.Op == OpDrop || inst.Op == OpRelease {
			continue
		}
		for _, a := range inst.Args {
			if a == v {
				return true
			}
		}
	}
	return false
}

// moveStructHasPtrFields reports whether an OpMove's payload is a struct with
// pointer-laid-out fields, i.e. whether a bitwise copy of it would make the
// source and destination SHARE their pointees.
//
// The test is on the DESTINATION when the move has one (the copy is typed by the
// destination in emitMove), falling back to the source. Both shapes of OpMove
// are covered: `b.Emit(OpMove, typ, [src])` (Dst set) and
// `EmitMoveInto(dst, src)` (Dst NoVal, Args=[src, dst]).
func (m *Module) moveStructHasPtrFields(f *Function, inst *Inst) bool {
	// NOT gated on FieldPtrLayout: typeIsPtrStruct walks FieldIsPointer, which
	// is the authority on whether a field is a `%T*`. Gating on the global
	// switch here would skip the clone promotion for a `#{inline=false}` field
	// in the default state, leaving source and destination sharing one pointee
	// that both then free.
	if inst.Op != OpMove || len(inst.Args) == 0 {
		return false
	}
	dst := moveDst(inst)
	if m.typeIsPtrStruct(f, dst) {
		return true
	}
	return m.typeIsPtrStruct(f, inst.Args[0])
}

// moveStructSharesHeap reports whether a BITWISE copy of this OpMove's payload
// would leave source and destination sharing heap — either through
// pointer-laid-out fields (pointees) or through an inline owned leaf selected by
// StructOwnedLeafFieldIdxs (currently `str` everywhere and opted-in `%vec` leaves),
// whose descriptor is copied while its buffer is not.
//
// Both cases need the same treatment: promote to OpClone while the source is
// still live, so each side ends up owning its own memory.
//
// The leaf half is deliberately NOT gated on FieldPtrLayout. Sharing an inline
// str buffer is a property of the bitwise copy, not of the field layout flip —
// and emitSetField now clones AND frees the old occupant unconditionally, so
// leaving the copy sharing would make that free a use-after-free in BOTH switch
// states, not just under the pointer layout.
func (m *Module) moveStructSharesHeap(f *Function, inst *Inst) bool {
	// An option PEEL (`x = opt` into a NON-option) is not a struct copy, even
	// when the peeled payload IS a struct. emitMove's peel branch already gives
	// the destination its own memory — cloneOptionPayloadInto for a struct
	// payload, @str_clone / vecDeepClone for `?str` / `?[]T` — and the option
	// deliberately KEEPS its payload and its drop (isOptionPeelMove). Claiming
	// the peel here marks the OPTION as a move source and suppresses exactly
	// that drop, which is how a `?json` / `?person` match arm leaked its whole
	// payload every iteration: the ptr/leaf tests below ask about the
	// DESTINATION, which for a peel is the payload's own struct type.
	//
	// The ptr/leaf tests below ask about the DESTINATION, which for a peel is
	// the payload's own struct type, so they answer true for every OWNING
	// payload struct. A payload struct that owns nothing (a POD such as
	// `big { pad [32]i64 }`) was already immune — both tests answer false for
	// it — but the owning ones were not. Measured: tests/opt-box-drop.no's
	// `?big` match arm (`big { name str; pad [4]i64 }`, boxed) leaked its box
	// every iteration and dropped from 7.4 MB to 1.76 MB once this guard was
	// added, with byte-identical output. moveTransfersOwnership's
	// isOptionPeelMove guard is the same rule applied to the residual case.
	if m.isOptionPeel(f, inst) {
		return false
	}
	// A WRAP into an option (`o ?T = y`) shares heap for exactly the same
	// reason a struct copy does: the payload is stored by a BITWISE copy
	// (memcpy'd into the box, or straight into the inline slot), so the
	// option's leaves and pointees alias y's. It therefore goes through the
	// same liveness rule as any other heap-sharing copy — live source ->
	// OpClone (emitClone deep-copies the payload into the option, so each side
	// owns its memory and each is dropped once), dead source -> bitwise move (a
	// real transfer: insertDrops' OpOptionWrap rule exempts the source and the
	// option's drop is the single free site).
	//
	// This used to be excluded here, because emitClone's struct-clone paths
	// resolve the SOURCE's struct key and memcpy the whole struct over the
	// destination — which for a 32-byte %option writes the struct across the
	// tag and slot, so `o = c` read back EMPTY (verified on HEAD). emitClone
	// now has its own option branch and never routes a wrap through those
	// paths, so the liveness rule is safe to apply.
	if m.optionCopySharesHeap(f, inst) {
		return true
	}
	if m.moveStructHasPtrFields(f, inst) {
		return true
	}
	if inst.Op != OpMove || len(inst.Args) == 0 {
		return false
	}
	dst := moveDst(inst)
	return m.typeIsLeafStruct(f, dst) || m.typeIsLeafStruct(f, inst.Args[0])
}

// optionCopySharesHeap reports whether inst STORES a heap-sharing payload into
// an option — either shape:
//
//   - a WRAP (`o ?T = y`, OpOptionWrap): the payload is stored by a BITWISE
//     copy (memcpy'd into the box, or straight into the inline slot), so the
//     option's leaves and pointees alias y's.
//   - an option-to-option copy of a payload the DESTINATION's drop frees:
//     emitClone gives the copy its own heap (optBoxClone for a boxed payload,
//     the opt-clone helper for an inline `?str` / `?[]T` / owning-struct one),
//     so the copy does not consume the source.
//
// Both must go through the live-source liveness rule instead of being assumed
// to consume the source; see the call site in moveStructSharesHeap.
func (m *Module) optionCopySharesHeap(f *Function, inst *Inst) bool {
	switch inst.Op {
	case OpOptionWrap:
		// `?str` / `?[]T` payloads are deliberately NOT included: the option's
		// drop frees the payload itself and the wrap is the transfer that hands
		// it over, so a bitwise move is exactly right there.
		if len(inst.Args) == 0 || inst.Args[0] <= NoVal {
			return false
		}
		src := m.valueTypeOf(f, inst.Args[0])
		if src == nil {
			return false
		}
		if src.Kind == KindEnum {
			return m.enumPayloadCloneable(src)
		}
		if src.Kind != KindStruct {
			return false
		}
		key := m.StructKeyOf(src.Raw)
		return key != "" && (m.StructHasOwnedLeafFields(key) || m.StructHasPtrFields(key))
	case OpMove:
		if len(inst.Args) == 0 || inst.Args[0] <= NoVal {
			return false
		}
		st := m.valueTypeOf(f, inst.Args[0])
		if st == nil || st.Kind != KindOption {
			return false
		}
		dst := moveDst(inst)
		if dst <= NoVal {
			return false
		}
		dt := m.valueTypeOf(f, dst)
		if dt == nil || dt.Kind != KindOption {
			return false
		}
		if st.T == nil || !st.T.IsOption() || st.T.Elem == nil {
			return false
		}
		elem := st.T.ElemRaw()
		// The question is "will the DESTINATION free what it would share?" —
		// NOT "is the payload boxed?". Those differ for `?str` / `?[]T`, whose
		// payload is stored INLINE but is freed by the option's own drop, so a
		// bitwise copy leaves both options freeing one block.
		return m.optionCopyOwnsPayload(elem)
	}
	return false
}

// optionCopyOwnsPayload reports whether an option's drop FREES the heap the
// payload it holds points at.
//
// This is the analysis-side mirror of codegen's emitOptionPayloadContentFree —
// the switch that decides what an `%option*` destructor frees. The two must
// agree case for case, because the copy-side question is exactly "what does the
// destination's drop free?": an option→option bitwise copy that shares such a
// payload gives both sides the same block and both sides a drop for it.
//
// It is deliberately NOT OptionOwnsHeap. That predicate answers the different
// question "does this VALUE need a drop at all" (it feeds typeOwnsHeap →
// dropOwnsHeap, so widening it ADDS drops); this one only decides clone-vs-
// transfer for a copy that already happens, so it cannot change what is freed.
//
// `?str` / `?[]T` are the cases this exists for: ClassifyOwnership(elem) is
// true, so the option owns its payload and emitOptionDrop's "str" / "vec"
// branches free it — while OptionPayloadBoxed is FALSE for them (a 16-byte
// payload fits the default 256-byte payload limit), which is why the copy used to be
// exempted from the liveness rule and silently aliased.
func (m *Module) optionCopyOwnsPayload(elemRaw string) bool {
	if elemRaw == "" {
		return false
	}
	// Size questions go through the emitter's own code, exactly as
	// OptionPayloadBoxed does, so the analysis and codegen can never disagree
	// about which layout a payload gets.
	c := newLayoutCodegen(m)
	_, payloadLT := c.optionType(elemRaw)
	if payloadLT == "" {
		return false
	}
	if !c.optionPayloadInline(payloadLT) {
		// Heap-boxed: optBoxClone gives the copy a fresh box and re-clones the
		// payload's contents, and it handles the err tag itself.
		return true
	}
	// An INLINE ok payload does NOT mean the copy is free of sharing: the err
	// variant's payload is sized independently of the element, so a `?i64` can
	// hold a boxed err.err while its ok payload is a plain inline i64. Both
	// sides would then drop the same box, so the copy must re-box it.
	if m.ErrPayloadOwnsHeap() {
		return true
	}
	// An INLINE payload. The clone helper must also duplicate the err payload,
	// and its inline shape only applies when this option HAS an inline payload
	// area at all: an option whose own payload is boxed was taken by the branch
	// above, so asking about %str-long here is asking about the smallest case
	// that still has a slot to put it in.
	if !c.optionPayloadInline("%str-long") {
		return false
	}
	// The two inline payload shapes the clone helper has always given their own
	// heap. This is NOT a type taxonomy — it is that helper's switch written as
	// a predicate, and the two must stay in step.
	if payloadLT == "%str-long" || payloadLT == "%vec" {
		return true
	}
	// A tagged enum has the same inline-payload ownership as a struct, but
	// its clone/drop dispatch is tag-switched rather than field-linear.
	if et := m.Type(m.internType(elemRaw)); et != nil && et.Kind == KindEnum {
		return m.enumPayloadCloneable(et)
	}
	// An INLINE struct payload that owns heap: emitOptionPayloadContentClone's
	// struct arm duplicates its pointees and leaves through the generated
	// @__nolang_struct_clone_<key> helper, which is emitOptionPayloadContentFree's
	// struct arm read backwards. Shared with OptionOwnsHeap through
	// inlineStructPayloadOwnsHeap so the drop side and the clone side cannot
	// disagree about which payloads own heap.
	return m.inlineStructPayloadOwnsHeap(elemRaw)
}

// moveStrSharesHeap reports whether an OpMove copies an owned `str` BITWISE,
// which leaves the source and the destination pointing at the SAME heap buffer.
//
// %str-long = { u32 len, u32 cap, i8* data } and `data` is malloc'd, so a
// load+store (what emitMove emits) duplicates the TRIPLE, not the bytes. That is
// only safe when the source dies right there and hands its drop responsibility to
// the destination; if the source is read again, both values' drops free the same
// pointer.
//
// The classic repro is a loop re-assigning one string from another:
//
//	src str = 'hello'
//	back str = 'seed'
//	j <- [0..3): { back = src }
//
// Each iteration drops `back` (freeing the buffer that is also `src`'s) and then
// bitwise-copies `src` into it again — iteration 2 frees src's buffer and
// iteration 3 frees it a second time -> `trace/BPT trap`; with no reads in
// between the symptom is just `back.len() == 0`. i64 and %txt are unaffected:
// neither owns heap (i64 is scalar, %txt keeps its bytes inline).
func (m *Module) moveStrSharesHeap(f *Function, inst *Inst) bool {
	if inst.Op != OpMove || len(inst.Args) == 0 {
		return false
	}
	src := inst.Args[0]
	if src <= NoVal {
		return false
	}
	dst := moveDst(inst)
	if dst <= NoVal || dst == src {
		return false
	}
	return m.typeIsOwnedStr(f, src) && m.typeIsOwnedStr(f, dst)
}

// typeIsOwnedSlice reports whether v is an owned slice — i.e. a %vec whose
// backing buffer is a heap allocation this value is responsible for freeing.
func (m *Module) typeIsOwnedSlice(f *Function, v ValueID) bool {
	t := m.valueTypeOf(f, v)
	return t != nil && t.Kind == KindSlice && t.Owned
}

// moveSliceSharesHeap reports whether inst is a slice move that shares the heap
// backing store. A %vec is {len, cap, data}; a bitwise OpMove copies the triple
// and aliases the SAME data pointer, so a later drop of the destination frees
// the source's buffer too. That is only safe as a transfer when the source is
// provably dead. When the source is still live (read or reassigned after the
// move) the move must be rewritten to OpClone — vecDeepClone gives the
// destination an independent buffer — exactly the move-vs-clone rule already
// applied to str and struct moves.
//
// Concretely, `a = x; b = x` with x used twice makes `a = x` a clone (a owns
// its own copy) and `b = x` a transfer; without this, both a and b aliased x's
// buffer and the caller double-freed it (tests/mem-safety/
// move-eligibility-improved.no: clone-then-move lost rb[0]).
func (m *Module) moveSliceSharesHeap(f *Function, inst *Inst) bool {
	if inst.Op != OpMove || len(inst.Args) == 0 {
		return false
	}
	src := inst.Args[0]
	if src <= NoVal {
		return false
	}
	dst := moveDst(inst)
	if dst <= NoVal || dst == src {
		return false
	}
	return m.typeIsOwnedSlice(f, src) && m.typeIsOwnedSlice(f, dst)
}

// aliasMoveSharesHeap reports whether an explicitly alias-marked move would
// share heap if emitted as a bitwise copy. It is deliberately separate from
// moveStructSharesHeap / moveStrSharesHeap / moveSliceSharesHeap: those answer
// "would this copy share heap" for AUTO moves, while an alias move additionally
// needs the knowledge that the SOURCE is a borrow whose own liveness says
// nothing about the real owner (the container / struct it came from).
//
// A scalar alias is a no-op: no heap is shared, so clone and move emit the same
// bytes. Keeping that case out avoids turning every `it` capture of an `i64`
// element into a pointless OpClone (and avoids emitClone/emitMove recursion).
func (m *Module) aliasMoveSharesHeap(f *Function, inst *Inst) bool {
	if inst == nil || inst.Op != OpMove || inst.Transfer != TransferAlias || len(inst.Args) == 0 {
		return false
	}
	src, dst := inst.Args[0], moveDst(inst)
	if src <= NoVal || dst <= NoVal || src == dst {
		return false
	}
	// An option PEEL already clones its payload in emitMove; the option is not
	// consumed. Leave it to the existing option-specific path.
	if m.isOptionPeelMove(f, inst) {
		return false
	}
	if st := m.valueTypeOf(f, src); st != nil && st.Kind == KindOption {
		return true
	}
	if dt := m.valueTypeOf(f, dst); dt != nil && dt.Kind == KindOption {
		return true
	}
	return m.typeIsPtrStruct(f, src) || m.typeIsPtrStruct(f, dst) ||
		m.typeIsLeafStruct(f, src) || m.typeIsLeafStruct(f, dst) ||
		m.typeIsOwnedStr(f, src) || m.typeIsOwnedStr(f, dst) ||
		m.typeIsOwnedSlice(f, src) || m.typeIsOwnedSlice(f, dst)
}

// typeIsOwnedStr reports whether v is an owned `str` — i.e. a %str-long whose
// `data` pointer is a heap allocation this value is responsible for freeing.
func (m *Module) typeIsOwnedStr(f *Function, v ValueID) bool {
	t := m.valueTypeOf(f, v)
	return t != nil && t.Kind == KindStr && t.Owned
}

// typeIsLeafStruct reports whether value v has a struct type with an inline
// owned leaf (`str`) that a bitwise copy would share.
func (m *Module) typeIsLeafStruct(f *Function, v ValueID) bool {
	if v <= NoVal {
		return false
	}
	var tid TypeID = NoType
	if t, ok := f.LocalTypes[v]; ok {
		tid = t
	} else if val := m.Value(v); val != nil {
		tid = val.Type
	}
	ty := m.Type(tid)
	if ty == nil || ty.Kind != KindStruct {
		return false
	}
	return m.StructHasOwnedLeafFields(m.StructKeyOf(ty.Raw))
}

// typeIsPtrStruct reports whether value v has a struct type that owns
// separately-allocated pointees.
func (m *Module) typeIsPtrStruct(f *Function, v ValueID) bool {
	if v <= NoVal {
		return false
	}
	var tid TypeID = NoType
	if t, ok := f.LocalTypes[v]; ok {
		tid = t
	} else if val := m.Value(v); val != nil {
		tid = val.Type
	}
	ty := m.Type(tid)
	if ty == nil || ty.Kind != KindStruct {
		return false
	}
	return m.StructHasPtrFields(m.StructKeyOf(ty.Raw))
}

// isModuleGlobal reports whether v is the storage of a module-level binding.
//
// Such a binding lives for the whole program, so it never gets a function-exit
// drop: it is released by the NEXT overwrite (hir2mir.storeOwnedGlobal) or never.
// The exclusion matters because a direct call may borrow the global as its
// writable out slot (`G = f()` — the parameter ABI lends the destination), which
// makes an instruction's Dst equal to the global value. Without this,
// insertDrops saw "an owned value defined here" and added an exit drop that
// freed the global's fresh content when the helper returned (measured: setbuf's
// `GBUF = mkvec(10)` printed len=2 inside the function and len=0 right after).
func (m *Module) isModuleGlobal(v ValueID) bool {
	if v <= NoVal {
		return false
	}
	for i := range m.Globals {
		if m.Globals[i].Init == v {
			return true
		}
	}
	return false
}

// isSliceViewOfArray reports whether inst is an OpSliceOp whose receiver is a
// fixed array (`[N x T]`). Such a slice is a VIEW over the array's own stack
// storage (emitted by emitSliceOp's fixed-array->%vec aliasing path), so it
// owns no backing buffer and must NOT be vec_free'd. Dropping it would free the
// fixed array's stack memory and abort (the arr-slice.no "pointer being freed
// was not allocated" crash under NOLANG_MIR=3). A slice of a %vec or %str-long
// gets its own freshly-malloc'd copy and IS owned, so it is still dropped.
func (m *Module) isSliceViewOfArray(f *Function, inst *Inst) bool {
	if inst.Op != OpSliceOp || len(inst.Args) == 0 {
		return false
	}
	recvT := NoType
	if t, ok := f.LocalTypes[inst.Args[0]]; ok {
		recvT = t
	} else if val := m.Value(inst.Args[0]); val != nil {
		recvT = val.Type
	}
	if ty := m.Type(recvT); ty != nil && ty.Kind == KindArray {
		if dt := m.Type(inst.Type); dt != nil && dt.Kind == KindSlice {
			return true
		}
	}
	return false
}

// isBorrowRead reports whether inst yields a BORROWED value: a read of a
// container/struct element that aliases the owner's storage and therefore must
// NOT be dropped by the reader. The owner (vec / array / str / map / struct)
// owns and drops the element; a read merely borrows it.
//
// The ops that can yield a borrowed read are OpIndex (array/slice/str/map
// element read) and OpGetField (struct field read); see each branch below for
// the exact condition, which is NOT simply "the destination is owned".
// emitIndex lowers a NON-str element read by GEP + load with NO clone — the
// destination aliases the element in place (for constant elements the
// destination's data pointer points straight into read-only global memory).
// A %str-long element read is instead DEEP-CLONED (see the OpIndex branch
// below); the branches must stay in lockstep with emitIndex's clone decision.
// Dropping a borrowed read
// would `free` the owner's storage (or, for constant elements, read-only
// memory) and abort, exactly the `trace/BPT trap` we hit for `['a','b','c']
// .to-str()`: the loop read `.[i]` into a local and `insertDrops` emitted
// `@str_free` on it. The principled, lowering-consistent model is that an
// element READ borrows — the container owns the element and frees it once.
// (Ownership transfer out of a container is a distinct op, e.g. the `pop` /
// `remove` methods, never a bare OpIndex; those are handled by the move
// machinery instead.)
func (m *Module) isBorrowRead(f *Function, inst *Inst) bool {
	// demoteOutlivingBorrowReleases turned this site into an owned deep copy.
	// Keeping the predicate in lockstep with emitGetField's clone decision is
	// what lets insertDrops' consumers (and later audits) see it as owned.
	if inst.DemotedBorrow {
		return false
	}
	// OpIndex: array/slice element read. The OLD model — "the destination
	// aliases the owner's storage, so it must never be dropped" — matched
	// emitIndex only while it lowered the read to a bare GEP + load. That is
	// no longer true for str elements: emitIndex (its "owned element types"
	// branch) DEEP-CLONES a %str-long element read into the destination, so
	// the result owns a PRIVATE buffer and suppressing its drop leaks one
	// heap copy per read (measured: 12.8M reads of ~50B payloads = 1.6GB RSS
	// in a probe loop; this was the dominant leak behind `no vet` on the
	// self-host compiler, ~65MB per ck.check call over h2m.no).
	//
	// Mirror emitIndex's clone condition EXACTLY (same discipline as the
	// OpGetField branch below): the destination is cloned iff its type is an
	// owned `str` (ptype derives "%str-long" from Kind==KindStr, and the
	// destination's LLVM type IS the element type — for a safe index the
	// lowerer emits OpIndex with the bare elem type before wrapping it into
	// the option). For such a read return false so insertDrops frees the
	// private copy; the container still owns and frees its own element, so
	// there is no double-free. Every other element type (%vec triples, scalars,
	// bytes) is still a genuine borrow: the load aliases the owner's storage
	// and dropping it would free the owner's buffer.
	//
	// NOLANG_FIX_INDEX_STR_DROP=0 restores the pre-fix (leaking) behaviour
	// for A/B.
	if inst.Op == OpIndex {
		if os.Getenv("NOLANG_FIX_INDEX_STR_DROP") != "0" {
			if ty := m.valueTypeOf(f, inst.Dst); ty != nil && ty.Owned && ty.Kind == KindStr {
				return false
			}
		}
		return m.dropOwnsHeap(f, inst.Dst)
	}
	// OpGetField: struct field read. There are two shapes, and which one
	// applies is decided by whether codegen CLONED the result:
	//
	//   - owned `str` field -> emitGetField calls @str_clone, so the read
	//     result owns a PRIVATE heap buffer. This is not a borrow at all, and
	//     suppressing its drop leaks one heap copy per read (a loop reading
	//     `s.name` leaked a copy every iteration). Return false so insertDrops
	//     frees it — the clone is exactly what makes that safe: the struct
	//     frees its own buffer, the reader frees its copy, no double-free.
	//   - every other owned field (e.g. `self.keys: []str` -> %vec) -> NOT
	//     cloned (there is no @vec_clone in the runtime), so the result really
	//     does alias the struct's storage. Dropping it would free the struct's
	//     internal buffer, causing a double-free when the struct itself is
	//     later freed (or when another getfield re-reads the same field and
	//     the now-freed buffer is accessed). The struct owns its fields; a
	//     field read borrows. This mirrors the OpIndex rationale above.
	//
	// The test must mirror emitGetField's clone condition EXACTLY. That
	// condition is `owned && fieldLT == "%str-long"`, and ptype derives both
	// halves from the same Type: llvmTypeOf(ty) == "%str-long" iff
	// ty.Kind == KindStr, and owned == ty.Owned. Checking Raw == "str" instead
	// would be a proxy that a future alias/qualified spelling could break.
	if inst.Op == OpGetField {
		if ty := m.valueTypeOf(f, inst.Dst); ty != nil && ty.Owned && ty.Kind == KindStr {
			return false
		}
		if ty := m.valueTypeOf(f, inst.Dst); ty != nil && ty.Owned && ty.Kind == KindSlice {
			// Mirror emitGetField's clone condition EXACTLY: only an owned %vec
			// leaf that the classifier has opted in (StructFieldIsOwnedLeaf) is
			// cloned on read, so it must be dropped — not borrowed. A %vec leaf
			// NOT opted in still aliases the struct's storage and must stay a
			// borrow, or the struct's drop would double-free it.
			if rt := m.valueTypeOf(f, inst.Args[0]); rt != nil {
				raw := rt.Raw
				if rt.Kind == KindOption {
					if ot := m.tyOf(raw); ot.IsOption() && ot.Elem != nil {
						raw = ot.Elem.Raw()
					}
				}
				key := m.StructKeyOf(raw)
				if key == "" {
					key = raw
				}
				if idx, ok := m.FieldIndex(key, inst.Str); ok && m.StructFieldIsOwnedLeaf(key, idx) && !m.ownedVecBorrowRead(key) {
					return false
				}
			}
		}
		return m.dropOwnsHeap(f, inst.Dst)
	}
	// OpEnumField: tagged-enum payload extraction. Its answer must MIRROR
	// emitEnumField's clone condition exactly (same reasoning as OpGetField
	// above), and the two shapes are chosen by whether the enum owns the
	// payload:
	//
	//   - NOT owning (the common single-use enum): the extraction MOVES the
	//     payload out and its result is the one and only owner. Return false so
	//     insertDrops frees it — this is the pre-existing path, untouched.
	//   - owning (two or more extractions, see markEnumPayloadOwners): the enum
	//     frees the payload itself, so an extraction must NOT free it too.
	//     - owned `str` -> emitEnumField calls @str_clone, so the result owns a
	//       PRIVATE buffer and must be dropped (false).
	//     - owned slice with a resolvable element type -> emitEnumField calls
	//       vecDeepClone, so the result is likewise private and must be dropped.
	//     - any other owned field -> not cloned, so the result aliases the enum's
	//       storage and is a genuine borrow (dropOwnsHeap).
	if inst.Op == OpEnumField {
		if !m.enumOwnsPayload[inst.Args[0]] {
			return false
		}
		if ty := m.valueTypeOf(f, inst.Dst); ty != nil && ty.Owned && ty.Kind == KindStr {
			return false
		}
		if ty := m.valueTypeOf(f, inst.Dst); ty != nil && ty.Owned && ty.Kind == KindSlice {
			// Mirror emitEnumField's vecDeepClone condition. The element TypeID
			// resolving is the analysis-side proxy for vecDeepClone returning a
			// helper; option peels use the shared Inst.PeelCloneElem fact.
			if ty.Elem != NoType && m.Type(ty.Elem) != nil {
				return false
			}
		}
		return m.dropOwnsHeap(f, inst.Dst)
	}
	// OpMove that peels an option into a SLICE: emitMove copies the %vec triple
	// out of the option's payload slot, so the result ALIASES the option's
	// backing store (only the %str-long peel clones, via @str_clone). Dropping
	// the copy frees the option's buffer out from under it. The option is the
	// owner and frees the payload on its own drop (see the matching exemption
	// from `moveSrc` in insertDrops).
	//
	// ⚠️ Widened to moveSrc/moveDst for uniformity, but — unlike the two
	// consumers named in the note above — this one is a NO-OP today, and that is
	// provable rather than measured: both call sites (insertDrops, checkDropCount)
	// reach isBorrowRead only under `inst.Dst > NoVal`, and moveDst returns
	// inst.Dst whenever it is set. So the EmitMoveInto spelling of a peel can
	// never arrive here. Kept in the widened form so the branch stays correct if
	// a future call site ever drops that guard — do not "simplify" it back to
	// inst.Dst on the strength of it being dead, and do not assume the
	// assignment-shaped peel is covered here; it is not.
	//
	// (The premise above was ALSO stale for `?[]T`: emitMove CLONES a %vec
	// payload via vecDeepClone as soon as the element type resolves, so for that
	// case the result owns a private buffer and suppressing its drop leaked the
	// clone. Fixed 2026-09-25 — the exemption now applies only when codegen could
	// NOT clone, i.e. when Inst.PeelCloneElem is NoType. Measured BEFORE the
	// fix, fresh-binding spelling `s []i64 = o`: MIR has
	// `move dst=10:[]i64(owned=true) args=[9]` and no `drop 10` at all, while
	// the assignment spelling `s = o` does drop its destination.)
	if inst.Op == OpMove {
		src, dst := moveSrc(inst), moveDst(inst)
		if src > NoVal && dst > NoVal {
			// A move-alias of the channel returned by OpChanSelectRecv still
			// borrows one of the select's owned channel arguments (e.g. `it`
			// bound to the match subject inside an arm). Dropping the alias
			// frees the control block twice.
			if m.isChanSelectBorrowed(f, src) {
				return m.dropOwnsHeap(f, dst)
			}
			if st := m.valueTypeOf(f, src); st != nil && st.Kind == KindOption {
				if dt := m.valueTypeOf(f, dst); dt != nil && dt.Kind == KindSlice {
					return m.optionPeelCloneElem(f, inst) == NoType && m.dropOwnsHeap(f, dst)
				}
			}
		}
	}
	// OpChanSelectRecv returns the handle of one of its `chan[T]` arguments —
	// a borrowed read of an already-owned channel, never a new owner. Dropping
	// it would free the underlying control block while the original binding
	// (and the other select arms) still use it: double-free at scope exit.
	if inst.Op == OpChanSelectRecv {
		return m.dropOwnsHeap(f, inst.Dst)
	}
	return false
}

// isChanSelectBorrowed reports whether v is the result of OpChanSelectRecv or
// an OpMove alias chain rooted at one. Such a channel handle borrows one of
// the select arguments; the original bindings own and drop the channels.
func (m *Module) isChanSelectBorrowed(f *Function, v ValueID) bool {
	seen := map[ValueID]bool{}
	for depth := 0; depth < 16 && v > NoVal && !seen[v]; depth++ {
		seen[v] = true
		var def *Inst
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst != nil && inst.Dst == v {
					def = inst
					break
				}
			}
			if def != nil {
				break
			}
		}
		if def == nil {
			return false
		}
		if def.Op == OpChanSelectRecv {
			return true
		}
		if def.Op != OpMove {
			return false
		}
		v = moveSrc(def)
	}
	return false
}

// borrowRetained reports whether a borrow read is REFCOUNTED: insertBorrowRetains
// emits an OpRetain for it, which is what keeps the grow paths sound.
//
// Only a `%vec` borrow qualifies. That is not a stylistic choice — it is the
// exact scope of the problem the retain solves. emitBuiltinVecPush & friends now
// release the buffer they replace UNCONDITIONALLY, because no static "does the
// receiver own this?" test can see every alias shape (see builtin_call.go). A
// release of a buffer someone else still points at is a use-after-free, and the
// borrower's retain is what turns it into a mere decrement. Only a SLICE can be
// grown, so only a slice borrow can ever be the receiver of such a release.
//
// A `%str-long` borrow is deliberately NOT retained. A str is never grown, so a
// retain on it protects nothing, and retaining without releasing pins the buffer
// forever. Measured (allocator accounting, borrow-in-loop probe): str borrows
// gain nothing from the retain and cost nothing to drop it, while retaining them
// only adds a reference nobody releases.
//
// THE MATCHING RELEASE IS AN OpRelease, AND IT IS DELIBERATELY NOT AN OpDrop.
// A borrow read does need its reference given back — @nolang_free frees only at
// zero, so a retain with no release pins the buffer forever (measured: one
// block per iteration for `x = a[0]` in a loop) — and insertDrops does place
// that disposal. See borrowReleaseValues for where. What it must not be is an
// OpDrop, for two independent reasons:
//
//   - An OpDrop would put the value in `wouldDrop`, the predicate the
//     clone-vs-move analysis reads (a value in wouldDrop is a value that can be
//     MOVED), so admitting it changes lowering decisions elsewhere. Measured:
//     tests/tagged-enum-two-match.no segfaults 20/20 with the borrow admitted
//     there, while it passes 20/20 without. Every other signal was unchanged —
//     the 512-file compile scan, `no test`'s FAIL list apart from that entry,
//     and the allocator accounting.
//   - Even with that avoided, OpDrop is the wrong destructor for this value.
//     emitDrop dispatches on the ELEMENT TYPE and takes the DEEP free when the
//     element owns heap (%str-long / %vec) — correct for a value that owns its
//     elements, a double free for one that merely aliases them. A borrow owns
//     its buffer's elements no more than it owns the buffer.
//
// OpRelease is admitted through `droppable` instead (local to insertDrops,
// feeding nothing but drop placement) and lowers to the shallow @vec_free /
// @str_free, the exact inverse of @vec_retain.
//
// (`Owned` is what excludes `&T` views: the syntax classifier reports a view as its
// pointee's kind, so without it a `&[]T` would look retained here while
// emitRetain emitted nothing — a retain that silently does nothing.)
func (m *Module) borrowRetained(f *Function, inst *Inst) bool {
	if !m.isBorrowRead(f, inst) {
		return false
	}
	ty := m.valueTypeOf(f, inst.Dst)
	return ty != nil && ty.Owned && ty.Kind == KindSlice
}

// insertDrops places exactly one OpDrop for every owned local on EVERY
// control-flow path, after the value's last use on that path. It is derived from
// the live sets (not textual position), which is what makes it correct across
// loops and branches:
//
//   - loop-invariant value (defined outside a loop, used inside): dropped ONCE,
//     AFTER the loop exits. Dropping it inside the loop would use-after-free the
//     still-needed value on later iterations (the crash we were hitting).
//   - loop-local value (defined inside the loop): dropped once PER ITERATION at
//     the end of the body, because its slot is overwritten each iteration with a
//     fresh allocation that must be freed.
//   - branch-only value (used on one arm of an if, dead afterwards): dropped at
//     the merge block's start, which executes on EVERY arm — exactly one drop per
//     path (no leak on the unused arm, no use-after-free on the used arm).
//
// Placement is computed from liveness:
//
//	(A) edge drop: for each CFG edge b->s, if v is live-in to b but NOT live-in
//	    to s, v dies on that edge and is dropped at the START of s (for a
//	    function's return edge, at the END of b before the return).
//	(B) intra-block drop: if v is DEFINED in b and is not live-out of b, it dies
//	    at the end of b and is dropped there.
//
// A move source (ownership transferred) is exempt; parameters and result params
// are borrowed and owned by the caller, so they are never dropped here (dropping
// them would double-free the caller's buffer).
func (m *Module) insertDrops(f *Function, rep *Report) {
	// Decide which tagged-enum values own their payload BEFORE anything asks
	// dropOwnsHeap about them (below, and via isBorrowRead). See
	// markEnumPayloadOwners.
	m.markEnumPayloadOwners(f)

	// Rule 1 (NOLANG-OWNERSHIP-MODEL.md §1.1): `a = b` never aliases — it is a
	// deep copy, or a MOVE when the source is dead at the copy. This pass
	// performs only that second half: an OpClone whose source has no use left
	// is rewritten to OpMove. The read-only / written-alias FORWARDING that
	// used to live here was removed with the tier-C design; it turned `a = b`
	// into two names for one buffer.
	//
	// Must run after markEnumPayloadOwners (the "source must own its buffer"
	// guard asks isBorrowRead, which consults enumOwnsPayload) and before the
	// liveness/drop computation, which has to see the final instruction stream.
	m.lowerDeadSourceCopiesToMoves(f)

	// An enum peeled out of an option is a shallow temporary: the option still
	// owns the payload. A later copy of that temporary may become an independent
	// owner, but promoting it to OpClone must never make the shallow source a
	// second owner. Record these destinations before the loop below rewrites any
	// moves; lowerDeadSourceCopiesToMoves only handles owned-slice clones and does
	// not alter enum option peels.
	optionPeelEnums := map[ValueID]bool{}
	// A `?str` (or any owned-payload option) used as a match scrutinee is read
	// by TWO different shapes in different arms: the ok/err arms PEEL it
	// (`ok(x)`, `err(e)` — codegen clones the payload into the binding while the
	// option keeps its own buffer), and the nil arm binds the WHOLE option
	// (`let it = matched` -> option->option OpMove). moveTransfersOwnership
	// treats that whole-option move as a transfer and marks the scrutinee as a
	// move source, which suppresses its drop on EVERY path — including the ok
	// path that only peeled it, where the option is still the sole owner of the
	// original payload. Measured: fs.get-line() leaked 4112 B/call (its 4096 B
	// fgets buffer), a dynamic `?str` match leaked 26 B/call.
	//
	// Collect the peel sources and their whole-option alias copies so the
	// droppable set below can keep the source's drop and suppress the alias's
	// (otherwise both would free the same buffer -> double free).
	// NOLANG_FIX_OPT_PEEL_SUBJECT=0 restores the pre-fix behaviour for A/B.
	peeledOptionSrcs := map[ValueID]bool{}
	peelAliasCopies := map[ValueID]bool{}
	peelAliasOfSrc := map[ValueID]bool{}
	if os.Getenv("NOLANG_FIX_OPT_PEEL_SUBJECT") != "0" {
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || len(inst.Args) == 0 || !m.isOptionPeel(f, inst) {
					continue
				}
				peeledOptionSrcs[inst.Args[0]] = true
			}
		}
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if !m.isOptionPeel(f, inst) {
				continue
			}
			dst := moveDst(inst)
			if ty := m.valueTypeOf(f, dst); ty != nil && ty.Kind == KindEnum {
				optionPeelEnums[dst] = true
			}
		}
	}

	// Liveness is needed to decide whether a constructor store CONSUMES its
	// value (only when the value is dead after the store — a still-live value
	// keeps its own drop at its last use).
	liveIn, liveOut := m.Liveness(f)

	// isParam is computed up here because two later steps need it: the
	// spawn-argument move decision and the wouldDrop set.
	isParam := map[ValueID]bool{}
	for _, p := range f.Params {
		isParam[p] = true
	}
	for _, p := range f.ResultParams {
		isParam[p] = true
	}

	// A heap-owning value can be the source of BOTH a clone (on paths where it
	// stays live) and a move (on a path where it dies) — the "reused template,
	// moved once on exit" shape (nodb's exec-context in execute-select). moveSrc
	// is a FUNCTION-WIDE set: exempting the source for the one dead move also
	// suppresses its drop on every clone path, where the buffer was NOT handed
	// over and must be freed by the source itself. That leaked ~2 MB per 5000
	// DB.query calls.
	//
	// Pre-scan the values whose heap-sharing move is rewritten to OpClone (the
	// source is still live there, so it keeps its buffer). A later dead-source
	// move of the SAME value must not make it a global move source: keep that
	// move a clone too, so the source retains one buffer it can drop on every
	// path. NOLANG_FIX_MIXED_MOVE=0 is a kill switch for the pre-fix behaviour;
	// the fix is otherwise unconditional. Verified with a 209-file corpus A/B
	// (only the two known-unstable address-printing number tests differ).
	clonedSrc := map[ValueID]bool{}
	if os.Getenv("NOLANG_FIX_MIXED_MOVE") != "0" {
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
					continue
				}
				src := inst.Args[0]
				if m.moveStructSharesHeap(f, inst) &&
					(liveOut[bid][src] || m.readAfterInBlock(bid, iid, src)) {
					clonedSrc[src] = true
				}
			}
		}
	}

	moveSrc := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			// Constructor wrappers consume these exact call arguments into an
			// enum payload. The callee has no independent parameter drop, so the
			// caller must not free the same payload after the call.
			m.markEnumConstructorCallMoves(inst, moveSrc)
			// An explicit alias transfer is NOT a liveness question: the borrow
			// value may be dead while the CONTAINER it aliases is still live.
			// Liveness-based clone-vs-move decisions below would keep the bitwise
			// move in that case and let two owners drop one buffer. Always pick
			// the deep copy for Alias; Auto keeps the historical liveness rule.
			if m.aliasMoveSharesHeap(f, inst) {
				inst.Op = OpClone
				continue
			}
			// STRUCT WITH POINTER FIELDS: `b = a` lowers to OpMove, and
			// emitMove lowers OpMove as a BITWISE copy. Under the inline layout
			// that *is* a value copy, so it was always correct. Under the
			// pointer layout it copies only the POINTER, so `b` and `a` would
			// share one pointee and `b.p.x = 9` would be visible through `a`
			// (tests/mem-safety/nested-container-clone.no, test 8).
			//
			// Liveness answers the clone-vs-move question directly: liveOut is
			// "this value is read on some path after here", which is exactly the
			// may-read set the plan's L3 calls for.
			//
			//   source still live  -> CLONE. Rewrite to OpClone, which
			//     isTransferringMove does NOT treat as a transfer, so BOTH sides
			//     keep their drop and each frees its own pointee.
			//   source provably dead -> MOVE. Keep the bitwise copy (zero-copy)
			//     and exempt the source from dropping, as before.
			//
			// OpClone and OpMove have the same def/use shape, so rewriting the
			// op does not invalidate the liveness sets computed above.
			if m.moveStructSharesHeap(f, inst) {
				// A parameter is BORROWED (the caller keeps ownership and drops it):
				// copying from it can never be a transfer, even when the param has no
				// later use in this frame. Keep the deep copy so the destination owns
				// its own buffer; a bitwise move + destination drop here freed the
				// caller's payload (`v = o ?? ''` on a `?str` param, then caller's
				// drop → double free / trace-BPT trap).
				if liveOut[bid][inst.Args[0]] || m.readAfterInBlock(bid, iid, inst.Args[0]) || clonedSrc[inst.Args[0]] || isParam[inst.Args[0]] {
					inst.Op = OpClone
				} else {
					moveSrc[inst.Args[0]] = true
				}
				continue
			}
			// Same question, one level down: a plain `str` move. A %str-long
			// bitwise copy shares the heap buffer, so it is only safe when the
			// source is provably dead here. When the source is still live (the
			// loop case in moveStrSharesHeap's comment) rewrite to OpClone:
			// emitClone deep-copies through @str_clone, and because
			// isTransferringMove only recognises OpMove, BOTH sides keep their
			// drop and each frees its own buffer.
			if m.moveStrSharesHeap(f, inst) {
				// A later OpDrop of the source does NOT count as "still live":
				// that is the source releasing its own ownership, not a use of
				// the bytes. Counting it would clone on `w = v` followed by
				// `drop v`, which is the transfer case the use-after-move check
				// exists to catch (and TestAnalyzeUseAfterMoveDetected asserts).
				// Every other later use — including the source being read again
				// as the next iteration's move source — is a genuine read and
				// forces a clone.
				if liveOut[bid][inst.Args[0]] || m.readNonDropAfterInBlock(bid, iid, inst.Args[0]) || isParam[inst.Args[0]] {
					inst.Op = OpClone
				} else {
					moveSrc[inst.Args[0]] = true
				}
				continue
			}
			// Same liveness rule for an owned-slice move: a bitwise copy of a
			// %vec aliases the backing buffer, so the destination and source
			// would share one malloc. Promote to OpClone (vecDeepClone) when the
			// source is still live; otherwise treat it as a transfer that
			// exempts the source from dropping.
			if m.moveSliceSharesHeap(f, inst) {
				if liveOut[bid][inst.Args[0]] || m.readNonDropAfterInBlock(bid, iid, inst.Args[0]) || isParam[inst.Args[0]] {
					inst.Op = OpClone
				} else {
					moveSrc[inst.Args[0]] = true
				}
				continue
			}
			// A tagged enum whose payload owns heap is the same hazard as the
			// three cases above, one level down: `r e-res = q` lowers to OpMove,
			// which bit-copies {tag, payload}, so BOTH slots point at the SAME
			// payload buffer. The ownership model here is "the SOURCE owns" (see
			// the note below), which is sound only while the alias stays dead: if
			// the alias is READ later, freeing at the source's last use would
			// leave it dangling, while letting both own would double-free —
			// checkMoves reports exactly that, as
			// `[use-after-move] ... (double-free risk)`.
			//
			// Break the alias with a deep copy instead: each side then owns its
			// own buffer and both drop independently, whatever the block layout.
			// Only when the alias is actually read — a dead alias leaves the
			// single-buffer transfer, and the existing "source owns" rule, intact
			// (that is the `let it = q` scrutinee shape, which must not clone).
			if m.moveEnumSharesHeap(f, inst) {
				dst := moveDst(inst)
				if dst > NoVal && (liveOut[bid][dst] || m.readNonDropAfterInBlock(bid, iid, dst) || isParam[inst.Args[0]]) {
					inst.Op = OpClone
					if !optionPeelEnums[inst.Args[0]] {
						m.enumOwnsPayload[inst.Args[0]] = true
					}
					m.enumOwnsPayload[dst] = true
				}
			}
			// An OWNING tagged enum is exempt from this rule (see
			// moveTransfersOwnership): its move is a bitwise ALIAS (`let it = q`
			// for the match scrutinee, `r e-res = q` for a copy) and carries no
			// ownership — the payload lives inline in the enum, so the
			// destination shares it rather than receiving it. Marking the source
			// as a move source would suppress exactly the drop that frees the
			// payload, turning the fix into a leak; the destination is kept out
			// of enumOwnsPayload by markEnumPayloadOwners' moveDest rule (and
			// Phase 2b only ever lets it own when it got its own deep copy), so
			// there is still exactly one drop per payload.
			if m.moveTransfersOwnership(f, inst) {
				moveSrc[inst.Args[0]] = true
			}
			// OpOptionWrap transfers ownership of its payload into the option
			// (the option's drop is the single free site), so the payload value
			// must be exempt from dropping — just like a move source. Without
			// this an owned payload (str/vec/heap-option) is str_freed both on
			// its own drop and on the option's drop -> double free.
			if inst.Op == OpOptionWrap && len(inst.Args) > 0 && inst.Args[0] > NoVal {
				moveSrc[inst.Args[0]] = true
			}
			// OpStrFromVec reinterprets a []byte as a str WITHOUT copying: the
			// result aliases the slice's buffer, so the slice must not be
			// dropped separately (double free -> trace/BPT trap in
			// tests/mem-safety/bug12-builtin-slice-to-str.no).
			if inst.Op == OpStrFromVec && len(inst.Args) > 0 && inst.Args[0] > NoVal {
				moveSrc[inst.Args[0]] = true
			}
			// A struct-literal field store (OpSetField with MovesArg) consumes
			// its value: ownership transfers into the field, so the value's
			// temporary must not be freed separately — that would free a buffer
			// the (possibly escaped) struct still points to. Only when the value
			// is dead after the store; a value still live afterwards keeps its
			// drop at its last use.
			// A tagged-enum constructor consumes its payload fields: the variant
			// value holds them inline in its payload union, so their ownership
			// transfers into the enum and they must not be reported as leaked.
			if inst.Op == OpEnumNew {
				for _, a := range inst.Args {
					if a > NoVal {
						moveSrc[a] = true
					}
				}
			}
			if inst.Op == OpSetField && inst.MovesArg && len(inst.Args) >= 2 && inst.Args[1] > NoVal {
				if !liveOut[bid][inst.Args[1]] {
					moveSrc[inst.Args[1]] = true
				}
			}
			// A tagged-enum constructor CONSUMES its payload fields: the
			// variant value holds them inline in its payload union, so the
			// source temporaries must not be freed separately — that would
			// leave the enum holding a freed buffer (tests/tagged-enum.no:
			// `q b-res = ok('hi')` printed nothing because the string was
			// freed at the end of the enclosing block).
			if inst.Op == OpEnumNew {
				for _, a := range inst.Args {
					if a > NoVal && !liveOut[bid][a] {
						moveSrc[a] = true
					}
				}
			}
		}
	}

	// A whole-option (option -> option) move of a peeled source is a bitwise
	// alias: both names designate the same payload, so only the source drops.
	// This scan MUST run after the moveSrc loop above: that loop promotes some
	// option moves to OpClone (moveEnumSharesHeap), and a promoted destination
	// owns its OWN payload and must keep its drop. Scanning earlier mistook
	// `propagate`'s `out ?= c / d` clones in tests/option-2.no for aliases and
	// stripped their drops, crashing at `prop: ok`.
	if os.Getenv("NOLANG_FIX_OPT_PEEL_SUBJECT") != "0" {
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || inst.Op != OpMove || len(inst.Args) == 0 {
					continue
				}
				src := inst.Args[0]
				dst := moveDst(inst)
				if !peeledOptionSrcs[src] || dst <= NoVal || isParam[dst] {
					// A move into a parameter (notably a result parameter, e.g.
					// `out ?= ...` in json.pool.parse-str) is a REAL transfer:
					// the caller owns the payload after return. It is not the
					// nil-arm `let it = matched` whole-option alias this fix
					// targets; treating it as one re-adds the source's drop and
					// double-frees the payload.
					continue
				}
				st := m.valueTypeOf(f, src)
				dt := m.valueTypeOf(f, dst)
				if st != nil && st.Kind == KindOption && dt != nil && dt.Kind == KindOption {
					peelAliasCopies[dst] = true
					peelAliasOfSrc[src] = true
				}
			}
		}
	}

	// wouldDrop is the predicate that decides whether a value gets a drop at
	// all, and droppable below is now literally "wouldDrop minus moveSrc" —
	// where it used to be a second spelling of the same condition. A second
	// spelling is how the two would drift.
	//
	// ⚠️ IT MUST BE COMPUTED HERE, AFTER the moveSrc loop above, and not
	// earlier. That loop MUTATES module state: the moveEnumSharesHeap branch
	// marks `m.enumOwnsPayload[src]` and `[dst]`, and dropOwnsHeap consults
	// enumOwnsPayload FIRST. Collecting wouldDrop before that loop therefore
	// misses every value that only becomes an owning enum there, which strips
	// its drop and turns into a hard `[missing-drop]` build failure — measured
	// on tests/tagged-enum-zero-match.no and tests/tagged-enum-alias.no (3 and
	// 1 diagnostics respectively).
	wouldDrop := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Dst > NoVal && m.dropOwnsHeap(f, inst.Dst) && !isParam[inst.Dst] && !m.isSliceViewOfArray(f, inst) && !m.isBorrowRead(f, inst) && !m.isModuleGlobal(inst.Dst) {
				wouldDrop[inst.Dst] = true
			}
		}
	}

	// SPAWN ARGUMENT AS A MOVE (NOLANG-OWNERSHIP-MODEL.md §1.3.1, the non-ABI
	// intermediate). `run f(x)` deep-copies every heap-owning argument into the
	// task's own buffer (P0), because the task may run at `awy`, long after the
	// caller reassigned or dropped x. When x is PROVABLY DEAD at the spawn, that
	// copy is pure waste: ownership can transfer into the task instead —
	// zero-copy, and §3.3's "a move is count-neutral" is exactly the licence for
	// it.
	//
	// Three conditions, all required:
	//
	//   1. there is a drop to suppress (wouldDrop) — otherwise the value is
	//      borrowed (a slice view, a borrow read) or is a parameter, and the
	//      caller never owned it, so moving would free someone else's buffer;
	//   2. the source is dead here, spelled with the SAME two predicates the
	//      clone-vs-move rewrites above use: not live out of the block, and no
	//      non-drop read after this instruction;
	//   3. the wrapper will FREE the payload, i.e. the callee's parameter
	//      classifies as str/vec/struct (SpawnArgClasses). Without this the
	//      wrapper frees only the container and a moved payload leaks.
	//      Condition 3 is why this decision needs the callee's classification
	//      and cannot be made from liveness alone — and why the classification
	//      must be shared with codegen rather than re-derived.
	//
	//      Why condition 3 is SUFFICIENT: for each of those three kinds the
	//      wrapper's free and the caller's OpDrop lower to the SAME helper —
	//      emitDrop emits @str_free for %str-long, @vec_free for %vec, and the
	//      struct destructor for a struct with ptr fields or owned inline
	//      leaves; asyncWrapperFor's w_free emits exactly the same three. So
	//      transferring ownership moves one free from the caller to the task
	//      without changing WHAT is freed. (A kind the wrapper cannot free — a
	//      map, an owning tagged enum, a slice of non-deep-cloneable elements —
	//      is classified "" and therefore excluded, even though dropOwnsHeap
	//      says it owns heap.)
	//
	// `inst.Sym == ""` is `run <handle>`, which forwards an existing task and
	// spawns nothing: there is no argbuf to move into.
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for spawnIdx, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpRun || inst.Sym == "" {
				continue
			}
			cid, ok := m.FuncByName[inst.Sym]
			if !ok {
				continue
			}
			classes, elems, _ := m.SpawnArgClasses(cid)
			for idx, a := range inst.Args {
				if a <= NoVal || !wouldDrop[a] {
					continue
				}
				if idx >= len(classes) || classes[idx] == "" {
					continue
				}
				if !liveOut[bid][a] && !m.readNonDropAfterInBlock(bid, iid, a) {
					// DEAD source: transfer ownership (the zero-copy move).
					moveSrc[a] = true
					m.spawnArgMoves[a] = true
					continue
				}
				// STILL LIVE: the §4.2(b) static gate. Share the buffer with a
				// second reference (retain) instead of deep-copying — but ONLY
				// when the caller provably never writes it in place from the
				// spawn onward, so the task keeps observing the spawn-time
				// snapshot. Everything else keeps the P0 deep copy.
				if m.spawnArgMoves[a] {
					continue
				}
				elem := NoType
				if idx < len(elems) {
					elem = elems[idx]
				}
				if !m.spawnArgRetainSafe(classes[idx], elem) {
					continue
				}
				if m.spawnArgWritesAfter(bid, spawnIdx+1, a) {
					continue
				}
				m.spawnArgRetains[a] = true
			}
		}
	}

	// RELEASE THE BORROW REFERENCES (P4, NOLANG-OWNERSHIP-MODEL.md §3.4).
	//
	// insertBorrowRetains gave every borrow read a reference (+1) so the grow
	// paths could release the buffer they replace without freeing one the owner
	// still points at. That retain is only half the story: @nolang_free
	// decrements the header refcount and frees ONLY at zero, so a retain with no
	// release pins the buffer forever. Measured before this pass existed:
	// `x = a[0]` in a loop leaked one block per iteration, with the count stuck
	// at 1.
	//
	// The values in releaseVals owe that release, and they are added to
	// `droppable` — but deliberately NOT to `wouldDrop`. wouldDrop is the
	// predicate the clone-vs-move analysis reads (see its comment above), so
	// widening IT changes lowering decisions elsewhere: doing that instead was
	// measured to segfault tests/tagged-enum-two-match.no 20/20. `droppable` is
	// local to this function and feeds nothing but drop placement, so widening
	// it adds the release instruction and changes no other decision.
	releaseVals := m.borrowReleaseValues(f, moveSrc)

	// droppable: every owned, non-param, non-moveSource value defined in f.
	// It is wouldDrop minus the move sources — one predicate, not two spellings
	// of it (see wouldDrop's comment).
	droppable := map[ValueID]bool{}
	for v := range wouldDrop {
		if !moveSrc[v] {
			droppable[v] = true
		}
	}
	// A borrow-held reference is not an owned value, so it is absent from
	// wouldDrop and has to be admitted here. A value that MOVED the reference on
	// is excluded for the same reason a move source is: the responsibility left
	// with it (and the destination is in releaseVals in its place).
	for v := range releaseVals {
		if !moveSrc[v] {
			droppable[v] = true
		}
	}
	// Peeled-option scrutinee: keep the source's drop (it still owns the
	// original payload on the ok path) and suppress the whole-option alias
	// copy's drop (same payload, would double-free). See the collection pass
	// above for the measured leak this closes.
	for v := range peeledOptionSrcs {
		if wouldDrop[v] && peelAliasOfSrc[v] {
			droppable[v] = true
			// Record the exact source/alias pair so checkMoves ignores only
			// THIS non-transferring move, not every move of a peeled value.
			m.peelSourceDrops[v] = true
		}
	}
	for v := range peelAliasCopies {
		delete(droppable, v)
		// Record the decision for checkDropCount, which must not demand a drop
		// for this alias copy (same cross-layer discipline as spawnArgMoves).
		m.peelAliasSuppressed[v] = true
	}
	if len(droppable) == 0 {
		return
	}

	// (B) intra-block drops: defined in b, dead after b — PLUS per-edge drops
	// for values defined in b that stay live into SOME successors but die
	// entering others. The second half used to be missing: a value defined in
	// a diamond head (bufio.reader.read-byte's `getfield -> retain` of `.buf`)
	// is not in liveIn[b], so pass (A) never considered it, and the all-dead
	// test below placed nothing on the edge where it died — the borrow's
	// release (and any owned temp's drop) simply never ran on that arm
	// (a retained refcount per call that took the dead edge).
	// Placement mirrors (A): END of b when dead on every edge, START of each
	// dead successor otherwise (a value read by a block is in its liveIn, so
	// the START drop only ever fires on paths that never read it again).
	dropAtEnd := map[BlockID][]ValueID{}
	type startKey struct {
		v ValueID
		s BlockID
	}
	type endKey struct {
		v ValueID
		b BlockID
	}
	seenStart := map[startKey]bool{}
	seenEnd := map[endKey]bool{}
	dropAtStart := map[BlockID][]ValueID{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		def, _ := m.defUse(bid)
		for v := range def {
			if !droppable[v] {
				continue
			}
			if !liveOut[bid][v] {
				dropAtEnd[bid] = append(dropAtEnd[bid], v)
				continue
			}
			for _, s := range blk.Succs {
				if liveIn[s][v] {
					continue
				}
				k := startKey{v, s}
				if seenStart[k] {
					continue
				}
				seenStart[k] = true
				dropAtStart[s] = append(dropAtStart[s], v)
			}
		}
	}

	// Loop headers: a block that can reach one of its own predecessors via a
	// back-edge. Dropping a value at a loop-header's START (or END) is unsafe
	// because the header executes on EVERY iteration: a value that merely dies
	// entering the header (e.g. a pre-loop local last used before the loop) would
	// be freed once per iteration -> multi-free / use-after-free. For such edges
	// we drop at the SOURCE block's END instead (the pre-loop block runs once),
	// and only fall back to dropping at the TARGET's START when the SOURCE itself
	// is a loop header (header -> exit edge), which also runs once per exit.
	isHeader := map[BlockID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, p := range blk.Preds {
			if m.blockReaches(bid, p) {
				isHeader[bid] = true
				break
			}
		}
	}

	// (A) edge drops: live into b, dead entering successor s.
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		li := liveIn[bid]
		if len(li) == 0 {
			continue
		}
		var succs []BlockID
		if blk.Term != nil && (blk.Term.Op == OpReturn || blk.Term.Op == OpSwitch) {
			succs = []BlockID{NoBlock} // virtual exit: drop at end of b
		} else {
			succs = blk.Succs
		}
		// For each owned value live into b, decide WHERE its (per-path) drop goes.
		// A drop must run exactly once on every path that no longer needs v:
		//   - if v dies entering EVERY outgoing edge (and the return edge): a single
		//     drop at the END of b is correct and runs once per path;
		//   - if v dies entering SOME successors but is still LIVE into others, the
		//     drop must go at the START of each dead successor so it executes only
		//     on that path. Dropping at the source block's end would free v before a
		//     sibling path that still reads it => use-after-free (the conditional /
		//     match-block crash: `ka`/`kb` compared in the guard then re-read in the
		//     other arm).
		for v := range li {
			if !droppable[v] {
				continue
			}
			deadSuccs := []BlockID{}
			liveIntoAnySucc := false
			returnEdgeDead := false
			for _, s := range succs {
				if s == NoBlock {
					returnEdgeDead = true // v dies at the function return
					continue
				}
				if liveIn[s][v] {
					liveIntoAnySucc = true
				} else {
					deadSuccs = append(deadSuccs, s)
				}
			}
			if len(deadSuccs) == 0 && !returnEdgeDead {
				continue // live into every successor: not dead on any edge
			}
			if liveIntoAnySucc {
				// Dies on some edges, live on others: drop at the START of each
				// dead successor (executes only on that path).
				for _, s := range deadSuccs {
					k := startKey{v, s}
					if seenStart[k] {
						continue
					}
					seenStart[k] = true
					dropAtStart[s] = append(dropAtStart[s], v)
				}
				// returnEdgeDead with a live sibling cannot happen (a return edge
				// leaves the function); if it ever did, the source-end drop below
				// would wrongly free the live sibling, so we deliberately do NOT
				// emit it here.
				continue
			}
			// Dead on ALL outgoing edges (and/or the return edge): one drop at the
			// END of b runs once per path and is safe for every successor.
			k := endKey{v, bid}
			if seenEnd[k] {
				continue
			}
			seenEnd[k] = true
			dropAtEnd[bid] = append(dropAtEnd[bid], v)
		}
	}

	// Emit edge drops at the START of the target block (executes on every path
	// that reaches the block, so a merge drop covers all its incoming arms).
	// insertDropAt already prepends into blk.Insts, so we must NOT re-assemble
	// blk.Insts here (that would double-insert the prepended drops).
	//
	// A start-drop is REDUNDANT when every path leaving its block runs into
	// another block that already drops the same value on entry. This is exactly
	// the `break` shape: `i > 2 -> break` compiles to a trampoline block whose
	// only instruction is `br <loop-exit>`, and the loop exit legitimately needs
	// a start-drop for the loop-invariant value (it dies on the header's exit
	// edge). Emitting one for the trampoline too freed the value TWICE on the
	// break path — the loop-invariant buffer/string was released at the
	// trampoline's start and again at the loop exit's start, aborting the
	// process (SIGTRAP/SIGABRT) on every
	// `{ ...; cond -> break } (true)` loop that reads an owned value declared
	// before the loop (minimal repro: `s str = 'xy'` + a loop that prints `s`
	// and breaks).
	//
	// Only single-successor chains are followed, so a justification can never
	// sit on a path a branch could skip. Blocks are visited in a deterministic
	// ascending order and a skip is only ever justified by a block that has NOT
	// been skipped itself, so a cycle of droppers can never justify removing
	// every drop in the cycle — at least one always survives. The residual risk
	// is the benign direction: over-removal leaks, it cannot double free.
	startDropSet := map[BlockID]map[ValueID]bool{}
	for bid, vs := range dropAtStart {
		startDropSet[bid] = map[ValueID]bool{}
		for _, v := range vs {
			startDropSet[bid][v] = true
		}
	}
	skipped := map[BlockID]map[ValueID]bool{}
	order := make([]BlockID, 0, len(dropAtStart))
	for bid := range dropAtStart {
		order = append(order, bid)
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	for _, bid := range order {
		vs := dropAtStart[bid]
		kept := vs[:0]
		for _, v := range vs {
			if m.redundantStartDrop(bid, v, startDropSet, skipped, map[BlockID]bool{}) {
				if skipped[bid] == nil {
					skipped[bid] = map[ValueID]bool{}
				}
				skipped[bid][v] = true
				continue
			}
			kept = append(kept, v)
		}
		dropAtStart[bid] = kept
	}
	// DETERMINISM. dropAtStart/dropAtEnd are keyed by BlockID and their VALUE
	// LISTS were appended to while ranging Go maps (the per-block `def` set at
	// the pass-(B) loop above, and the live-in set `li` at the pass-(A) loop),
	// so both the block order and the within-block value order were randomized
	// per run. insertDropAt PREPENDS a start-drop into blk.Insts, so that value
	// order is directly the emitted instruction order: two compiles of one
	// source produced modules with identical line SETS but permuted
	// `call void @str_free` / `call void @__nolang_drop_*` runs (measured on
	// test-std/src/aes-ctr.no). Sort both axes — it is order-only, every value
	// still gets exactly one drop at exactly the same place.
	//
	// `order` is already the ascending block list built for the redundancy pass
	// above (every bid still has its key: that pass rewrites the slice, never
	// deletes the map entry), so reuse it for dropAtStart.
	for _, bid := range order {
		vs := dropAtStart[bid]
		if m.Block(bid) == nil {
			continue
		}
		sort.Slice(vs, func(i, j int) bool { return vs[i] < vs[j] })
		for _, v := range vs {
			m.insertDropAt(bid, v, true, releaseVals[v])
			rep.DropsInserted++
		}
	}
	// Emit intra-block / return drops at the END of the block (before terminator).
	endOrder := make([]BlockID, 0, len(dropAtEnd))
	for bid := range dropAtEnd {
		endOrder = append(endOrder, bid)
	}
	sort.Slice(endOrder, func(i, j int) bool { return endOrder[i] < endOrder[j] })
	for _, bid := range endOrder {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		vs := dropAtEnd[bid]
		sort.Slice(vs, func(i, j int) bool { return vs[i] < vs[j] })
		for _, v := range vs {
			m.insertDropAt(bid, v, false, releaseVals[v])
			rep.DropsInserted++
		}
	}
}

// redundantStartDrop reports whether every path leaving block b reaches a block
// that unconditionally drops v at its START — which makes b's own start-drop a
// redundant second free.
//
// It deliberately walks ONLY through single-successor blocks: on such a chain
// there is no branch that could avoid the downstream drop, so a drop placed at
// the chain's end is guaranteed to run for every path out of b. A block with two
// or more successors returns false immediately, and so does a revisit (a cycle),
// which keeps the caller's drop.
//
// `skipped` holds the values already deemed redundant; a block that was skipped
// cannot serve as justification for another skip, so a cycle cannot cancel out
// all of its own drops.
func (m *Module) redundantStartDrop(b BlockID, v ValueID, startDrop, skipped map[BlockID]map[ValueID]bool, seen map[BlockID]bool) bool {
	if seen[b] {
		return false
	}
	seen[b] = true
	blk := m.Block(b)
	if blk == nil || len(blk.Succs) != 1 {
		return false
	}
	t := blk.Succs[0]
	if startDrop[t][v] && !skipped[t][v] {
		return true
	}
	return m.redundantStartDrop(t, v, startDrop, skipped, seen)
}

// insertBorrowRetains emits one OpRetain immediately after every borrow read.
//
// WHY THIS EXISTS (P4, NOLANG-OWNERSHIP-MODEL.md §3.4)
//
// A borrow read — an element read (`a[0]`), a non-cloning field read, an enum
// payload read, or the option→slice peel — hands out a BITWISE COPY of the
// owner's descriptor. Two values therefore name the same heap buffer. The
// static model got away with that because only the owner ever freed it; but the
// grow paths (`v.push`, `a[i]=x`, `v.insert`, `v.remove`) free the buffer they
// replace. If the value being grown is such a copy, the grow frees a buffer the
// owner still points at — a use-after-free, and fatal under the header ABI
// (measured: tests/mem-safety/nested-container-clone.no).
//
// Refcounting is the fix: the copy retains, so the grow's release only drops the
// count instead of freeing. The reference is given back when the borrow's value
// dies, by an OpRelease rather than an OpDrop — borrowRetained and
// borrowReleaseValues record why those two are not interchangeable.
//
// Only %vec borrows are retained; borrowRetained is the single place that
// decides, and the helper guards live in @vec_retain.
func (m *Module) insertBorrowRetains(f *Function) {
	type site struct {
		block BlockID
		after InstID
		val   ValueID
	}
	var sites []site
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Dst <= NoVal {
				continue
			}
			if !m.borrowRetained(f, inst) {
				continue
			}
			sites = append(sites, site{bid, iid, inst.Dst})
		}
	}
	for _, s := range sites {
		m.insertRetainAfter(s.block, s.after, s.val)
	}
}

// insertRetainAfter appends an OpRetain for val to the module and splices it
// into the block immediately after the given instruction.
func (m *Module) insertRetainAfter(block BlockID, after InstID, val ValueID) InstID {
	iid := InstID(len(m.Insts))
	m.Insts = append(m.Insts, Inst{
		ID:    iid,
		Op:    OpRetain,
		Args:  []ValueID{val},
		Block: block,
	})
	blk := m.Block(block)
	if blk == nil {
		return iid
	}
	for i, id := range blk.Insts {
		if id == after {
			out := make([]InstID, 0, len(blk.Insts)+1)
			out = append(out, blk.Insts[:i+1]...)
			out = append(out, iid)
			out = append(out, blk.Insts[i+1:]...)
			blk.Insts = out
			return iid
		}
	}
	blk.Insts = append(blk.Insts, iid)
	return iid
}

// demoteOutlivingBorrowReleases closes the borrow-release / deep-free
// contract gap for the exact shape that leaks: a borrow read is retained,
// the OWNER is dropped while the retained reference is still outstanding
// (so vecDeepFree skips element destruction at rc>1), and the paired
// release later brings rc to 0 with a shallow @vec_free.
//
// The canonical MIR (nodb/tmp/leak-tok-retain.no before this pass) is:
//
//	getfield dst=25:[]token.token args=[24]
//	retain  args=[25]        rc: 1 -> 2
//	drop    args=[24]        rc: 2 -> 1, elements NOT destroyed
//	release args=[25]        rc: 1 -> 0, buffer freed, elements leaked
//
// Any fix that makes the LAST release deep is unsafe in a multi-branch
// function (docs/design/borrow-release-deepfree.md §3.1: alloca slot reuse
// turns it into a typed UAF). This pass instead removes the shared window:
// the read site becomes an owned deep copy, so its own drop destroys the
// elements and the owner's drop sees rc==1 and destroys its own.
//
// Scope is per-instruction, and per-block with ONE widened case. A read site
// is demoted when the owner's drop sits strictly between the retain and the
// release on every path:
//
//   - SAME block: drop between retain and release (the canonical shape above).
//   - SAME block, release DOWNSTREAM (NOLANG_FIX_BORROW_LIFETIME widened
//     2026-12-20): the retain and the owner's drop are in block B, but the
//     release is not in B at all — the borrow value is live-out of B and its
//     release lands in a successor. Measured:
//     tests/mem-safety/vec-field-store-own.no test 2 (`f = o.items[1]` under
//     the universal borrow-read tier): block 23 emits getfield+retain+drop(o),
//     the match arms 26/27 release the borrow — o's destructor ran at rc==2,
//     deep free was skipped by the rc>1 gate, the later release left the
//     buffer at rc==1 with no owner: the cloned vec AND its five element strs
//     leaked (LSan, every run). Keeping the read as a borrow cannot work
//     here: the rc gate cannot tell "another owner will deep-free" from "the
//     only deep-free owner already ran", so the shared window itself has to
//     go. The demoted read is an owned copy; its release points (now emits
//     emitDrop) destroy it once per path, and the owner's drop sees rc==1.
//     COST: the read site deep-clones the field — O(field size), fired only
//     where an owner dies under a live borrow. Cross-block cases where the
//     retain and the owner's drop are in DIFFERENT blocks still stay on the
//     existing path; widening those needs the same liveness proof for a
//     drop-placement rewrites, not a read-site demotion.
//     NOLANG_FIX_BORROW_LIFETIME=0 restores the old behaviour for A/B.
func (m *Module) demoteOutlivingBorrowReleases(f *Function) {
	if os.Getenv("NOLANG_FIX_BORROW_LIFETIME") == "0" {
		return
	}
	// Owners of retained borrows. isBorrowRead is consulted BEFORE any mark
	// is applied, so this pass is idempotent when called twice.
	owners := map[ValueID]struct {
		inst  *Inst
		owner ValueID
	}{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Dst <= NoVal || len(inst.Args) == 0 || inst.DemotedBorrow {
				continue
			}
			// Only getfield has a clone-on-read lowering we can turn on per
			// instruction. Demoting an OpIndex/OpEnumField here would suppress
			// its retain without giving it a private copy (measured:
			// tests/index-compare.no SIGTRAP), so those stay on the existing
			// borrow path until their emitters gain the same flag.
			if inst.Op != OpGetField || !m.isBorrowRead(f, inst) || !m.borrowRetained(f, inst) {
				continue
			}
			owners[inst.Dst] = struct {
				inst  *Inst
				owner ValueID
			}{inst, inst.Args[0]}
		}
	}
	if len(owners) == 0 {
		return
	}
	// liveOut is needed only by the downstream-release case below; compute it
	// once for the whole function (the same liveOut insertDrops used — the
	// instruction stream has not changed since: this pass only MARKS).
	// Liveness returns (liveIn, liveOut) — the blank discards liveIn.
	_, liveOut := m.Liveness(f)
	// demotedVals collects every borrow value whose read site was demoted in
	// ANY block. Every OpRelease of such a value must be marked too, wherever
	// it sits: the read no longer shares the owner's buffer, so a shallow
	// @vec_free would free the private copy's block while leaking its
	// elements — emitDrop (the marked-release lowering) destroys them. This
	// also closes the multi-path hole in the same-block rule above, where a
	// second release of the same value in another block used to stay shallow.
	demotedVals := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		pos := map[InstID]int{}
		for i, iid := range blk.Insts {
			pos[iid] = i
		}
		retains := map[ValueID]*Inst{}
		releases := map[ValueID][]*Inst{}
		drops := map[ValueID][]int{}
		for i, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
				continue
			}
			switch inst.Op {
			case OpRetain:
				if !inst.DemotedBorrow {
					retains[inst.Args[0]] = inst
				}
			case OpRelease:
				releases[inst.Args[0]] = append(releases[inst.Args[0]], inst)
			case OpDrop:
				drops[inst.Args[0]] = append(drops[inst.Args[0]], i)
			}
		}
		for val, retain := range retains {
			site, ok := owners[val]
			if !ok || site.owner <= NoVal {
				continue
			}
			ri, ok := pos[retain.ID]
			if !ok {
				continue
			}
			// Same-block shape: a release of val later in THIS block, with the
			// owner's drop between the two.
			for _, rel := range releases[val] {
				xi, ok := pos[rel.ID]
				if !ok || xi <= ri {
					continue
				}
				for _, di := range drops[site.owner] {
					if di > ri && di < xi {
						site.inst.DemotedBorrow = true
						retain.DemotedBorrow = true
						rel.DemotedBorrow = true
						demotedVals[val] = true
						if os.Getenv("NOLANG_MIR_DEMOTE_DEBUG") != "" {
							fmt.Fprintf(os.Stderr,
								"borrow-lifetime-demote: %s block=%d value=%d owner=%d field=%q retain=%d drop=%d release=%d\n",
								f.Name, bid, val, site.owner, site.inst.Str, retain.ID, di, rel.ID)
						}
						break
					}
				}
			}
			// Downstream-release shape: NO release of val in this block, but
			// val is live-out — its release lands in a successor, strictly
			// after any owner drop in this block. Demote so the read becomes a
			// private copy and the rc gate never sees the borrowed count. (If
			// a release DID exist in this block before the owner's drop, the
			// pairing on that path is already balanced and the existing
			// same-block rule handles the rest; mixing both shapes in one
			// block is left to the existing rule to keep the proof local.)
			if len(releases[val]) == 0 && liveOut[bid][val] {
				for _, di := range drops[site.owner] {
					if di > ri {
						site.inst.DemotedBorrow = true
						retain.DemotedBorrow = true
						demotedVals[val] = true
						if os.Getenv("NOLANG_MIR_DEMOTE_DEBUG") != "" {
							fmt.Fprintf(os.Stderr,
								"borrow-lifetime-demote(downstream): %s block=%d value=%d owner=%d field=%q retain=%d drop=%d\n",
								f.Name, bid, val, site.owner, site.inst.Str, retain.ID, di)
						}
						break
					}
				}
			}
		}
	}
	if len(demotedVals) == 0 {
		return
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpRelease || len(inst.Args) == 0 || inst.DemotedBorrow {
				continue
			}
			if demotedVals[inst.Args[0]] {
				inst.DemotedBorrow = true
			}
		}
	}
}

// spawnArgRetainSafe reports whether the spawn boundary may SHARE an argument
// of the given class instead of deep-copying it (NOLANG-OWNERSHIP-MODEL.md
// §4.2 b). "Sharing" means: skip the copy, keep the caller's descriptor in the
// argbuf, emit one @str_retain / @vec_retain, and let the wrapper's w_free give
// that reference back.
//
// Only classes where ONE outer retain balances the TWO releases are admitted:
//
//   - "str": the buffer is a single block. @str_retain bumps it, the caller's
//     @str_free and the wrapper's @str_free each release it — freed at zero.
//   - "vec" with elements that own NO heap (`[]i64`, `[]f64`, `[]byte`, a slice
//     of POD structs): vecDeepClone is a bare malloc+memcpy, the caller's drop
//     is the shallow @vec_free, and so is the wrapper's — again one buffer, one
//     retain, two releases.
//
// Everything else is refused, and the reason is the SAME in each case — the
// caller's drop releases MORE than the single outer buffer:
//
//   - "vec" with owned elements (`[]str`, `[][]i64`): the caller's drop is the
//     DEEP free, which also releases every ELEMENT buffer. One outer retain does
//     not cover those, so sharing would let the caller's drop free an element
//     the task is still reading — a use-after-free.
//   - "struct": its owned leaves / pointees are reached by the recursive clone
//     and the recursive destructor. Sharing would need a recursive RETAIN
//     mirroring emitPtrFieldsClone + emitLeafFieldsClone, which does not exist
//     yet. Refused rather than approximated — a partial retain leaks or
//     double-frees exactly the fields it skipped.
//   - "": nothing is copied, so there is nothing to share; the argbuf already
//     holds the descriptor and owns nothing.
func (m *Module) spawnArgRetainSafe(kind string, elem TypeID) bool {
	switch kind {
	case "str":
		return true
	case "vec":
		return !m.VecElemOwnsHeap(elem)
	}
	return false
}

// VecElemOwnsHeap reports whether a slice's element type owns heap memory that
// the container is responsible for releasing. It answers exactly the question
// codegen.vecElemNeedsDeepFree answers, reached through the same throwaway-codegen
// idiom SpawnArgClasses uses — one predicate, one implementation, so the retain
// gate and the clone/free pair can never disagree about which elements are owned.
func (m *Module) VecElemOwnsHeap(elem TypeID) bool {
	if elem == NoType {
		return false
	}
	c := &codegen{mod: m, sb: &strings.Builder{}, extraFuncs: map[string]bool{}}
	return c.vecElemNeedsDeepFree(elem)
}

// spawnArgWritesAfter reports whether the caller may write IN PLACE through the
// buffer named by value v anywhere the spawned task could still observe it —
// i.e. from (startBlk, startIdx) onward in the CFG. This is the §4.2(b) gate:
// a "false" answer is what lets the spawn boundary share the buffer instead of
// copying it, because then the task keeps seeing the value AS OF SPAWN.
//
// It walks the CFG forward exactly as spawnAwaitPaths does. Reaching a block
// again through a back edge re-checks it from index 0, which is what catches a
// write that sits BEFORE the spawn inside a loop body — on the next iteration it
// runs after the spawn. The walk starts just past the spawn instruction, so the
// spawn itself is never mistaken for a write.
//
// Conservative in the two ways that matter for soundness:
//   - a CALL counts as a write, because a mutating method (`a.push(1)`,
//     `a.insert(…)`) lowers to OpCall with the receiver as Args[0], and the
//     callee's effect is not visible here (see spawnArgUseWrites);
//   - exhausting the step budget answers TRUE, so a CFG too large to prove
//     clean falls back to the deep copy rather than assuming the best.
func (m *Module) spawnArgWritesAfter(startBlk BlockID, startIdx int, v ValueID) bool {
	type state struct {
		b   BlockID
		idx int
	}
	const maxSteps = 200000
	start := state{startBlk, startIdx}
	seen := map[state]bool{start: true}
	stack := []state{start}
	steps := 0
	for len(stack) > 0 {
		st := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		steps++
		if steps > maxSteps {
			return true
		}
		blk := m.Block(st.b)
		if blk == nil {
			continue
		}
		if st.idx >= len(blk.Insts) {
			if blk.Term != nil {
				for _, t := range blk.Term.Targets {
					s2 := state{t, 0}
					if !seen[s2] {
						seen[s2] = true
						stack = append(stack, s2)
					}
				}
			}
			continue
		}
		if inst := m.Inst(blk.Insts[st.idx]); inst != nil && spawnArgUseWrites(inst, v) {
			return true
		}
		s2 := state{st.b, st.idx + 1}
		if !seen[s2] {
			seen[s2] = true
			stack = append(stack, s2)
		}
	}
	return false
}

// spawnArgUseWrites reports whether instruction inst may write IN PLACE through
// the buffer named by value v. It is a WHITELIST of read-only uses: anything not
// on the list — a call, an element/field store, an OpStore, a move, a return —
// is treated as a write, so an op that mutates a buffer cannot silently make the
// retain unsound by being forgotten here.
//
// OpMove is deliberately NOT whitelisted even though a move only copies the
// descriptor: a move TRANSFERS the caller's reference, so the caller's drop
// would be suppressed and the retain taken at the spawn would have no second
// release to give back — the count would be pinned. Refusing the move keeps the
// invariant "the caller still drops what we retained" structural.
func spawnArgUseWrites(inst *Inst, v ValueID) bool {
	used := false
	for _, a := range inst.Args {
		if a == v {
			used = true
			break
		}
	}
	if !used {
		return false
	}
	switch inst.Op {
	case OpLoad, OpClone, OpDrop, OpRelease, OpRetain, OpBorrow,
		OpIndex, OpSliceOp, OpLen, OpCap, OpUtf8At, OpGetField,
		OpCast, OpTxtFromStr, OpStrFromVec,
		OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpULt, OpULe, OpUGt, OpUGe, OpStrEq,
		OpAdd, OpSub, OpMul, OpDiv, OpMod, OpUDiv, OpUMod, OpNeg, OpNot,
		OpAnd, OpOr, OpBitAnd, OpBitOr, OpXor, OpShl, OpShr,
		OpPhi, OpEnumTag, OpEnumField,
		OpAwait, OpTaskRetain:
		return false
	}
	return true
}

// borrowReleaseValues returns the values that owe a release for the reference
// insertBorrowRetains took — the dual of that pass, and the only place that
// decides it.
//
//   - The seeds are the OpRetain instructions ACTUALLY IN THE STREAM. They are
//     read back, not re-derived: borrowRetained's answer depends on
//     enumOwnsPayload (via isBorrowRead), and that map is mutated by
//     markEnumPayloadOwners and by insertDrops' moveSrc loop between the retain
//     pass and this one. Re-evaluating the predicate here therefore does NOT
//     reproduce the retain set, and the difference is not benign — it emits a
//     release for a value that was never retained, which is an underflow on a
//     count the container still owns. Measured: tests/tagged-enum-two-match.no
//     got a bare `release args=[76]` (its enum-field read) with no retain
//     anywhere in the file, and segfaulted 20/20. Reading the retain back makes
//     the pairing structural: a release exists iff a retain does.
//
//   - OUT-PARAM ESCAPE (NOLANG_FIX_OUT_BORROW_ESCAPE). When the move's
//     destination is a RESULT PARAMETER, the reference does not stay in this
//     function: the EmitMoveInto store writes it into the caller's slot, so
//     the +1 the retain took leaves with it. Propagating the release
//     obligation onto the out param makes the callee spend that +1 at scope
//     exit — the caller's copy of the descriptor then shares the buffer with
//     the owner at refcount 1, and the owner's deep free (or the caller's
//     own drop, whichever runs last-but-one) frees a buffer the other still
//     points at. Measured: tests/mem-safety/struct-field-move-test.no
//     (`out = c.data`, `d = extract-data(c)`) crashed with mfm_free
//     "malloc assertion main_address failed" on stdout redirection, 20/20,
//     once structs grew destructors (universal borrow-read tier); before
//     that the same release merely leaked-masked as a missing destructor.
//     Skipping the propagation leaves the retain unbalanced HERE, but the
//     reference itself escapes: the caller's drop of its variable consumes
//     exactly that count, and vecDeepFree's rc>1 shallow-release gate keeps
//     the shared window safe. Result params are caller-owned (see
//     checkDropCount), so they are never in wouldDrop and skipping the
//     propagation cannot turn the release into a deeper OpDrop.
//
//   - A chain `x -> b -> c` need not be linked in
//     program order across blocks. It terminates because the set only grows and
//     is bounded by the number of values.
//
// The destination is read with moveDst, not inst.Dst: the EmitMoveInto form
// (`out = c.data`, two-operand `move dst=0 args=[src dst]`) carries the
// destination in Args[1] with no Dst, so reading inst.Dst would silently miss
// every assignment-shaped move.
func (m *Module) borrowReleaseValues(f *Function, moveSrc map[ValueID]bool) map[ValueID]bool {
	releaseVals := map[ValueID]bool{}
	resultParam := map[ValueID]bool{}
	if outBorrowEscapeFix {
		for _, p := range f.ResultParams {
			resultParam[p] = true
		}
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpRetain || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
				continue
			}
			releaseVals[inst.Args[0]] = true
		}
	}
	// Fixpoint, not one sweep: a chain `x -> b -> c` need not be linked in
	// program order across blocks. It terminates because the set only grows and
	// is bounded by the number of values.
	for changed := true; changed; {
		changed = false
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || inst.Op != OpMove || len(inst.Args) == 0 {
					continue
				}
				src := inst.Args[0]
				if src <= NoVal || !releaseVals[src] || !moveSrc[src] {
					continue
				}
				dst := moveDst(inst)
				if dst <= NoVal || dst == src || releaseVals[dst] || resultParam[dst] {
					continue
				}
				releaseVals[dst] = true
				changed = true
			}
		}
	}
	return releaseVals
}

// insertDropAt appends an OpDrop for val to the module and inserts it into the
// block either at the start (atStart=true) or at the end (before the terminator,
// atStart=false). It returns the new instruction id.
//
// release selects OpRelease instead of OpDrop. The two have the same shape and
// the same placement rules — they differ only in what codegen does with them:
// OpDrop is the destructor (deep for a container whose element type owns heap),
// while OpRelease is the shallow give-back of a BORROW's reference, whose buffer
// belongs to the container it was read from. See releaseVals.
func (m *Module) insertDropAt(block BlockID, val ValueID, atStart bool, release bool) InstID {
	op := OpDrop
	if release {
		op = OpRelease
	}
	iid := InstID(len(m.Insts))
	m.Insts = append(m.Insts, Inst{
		ID:    iid,
		Op:    op,
		Args:  []ValueID{val},
		Block: block,
	})
	if blk := m.Block(block); blk != nil {
		if atStart {
			blk.Insts = append([]InstID{iid}, blk.Insts...)
		} else {
			blk.Insts = append(blk.Insts, iid)
		}
	}
	return iid
}

// valueSet is a small set of ValueIDs used by the move dataflow.
type valueSet map[ValueID]bool

func cloneSet(s valueSet) valueSet {
	out := make(valueSet, len(s))
	for k := range s {
		out[k] = true
	}
	return out
}

// intersectSet returns s ∩ o (a new set).
func intersectSet(s, o valueSet) valueSet {
	out := valueSet{}
	if len(s) < len(o) {
		s, o = o, s
	}
	for k := range o {
		if s[k] {
			out[k] = true
		}
	}
	return out
}

// unionSet returns s ∪ o (a new set). It is the join of the report-only
// may-moved probe in probeMayMoved; checkMoves keeps using intersectSet for
// its hard, sound must-moved gate. Keeping the two joins side by side makes the
// must/may duality explicit and prevents the probe from silently drifting to
// the gate's lattice.
func unionSet(s, o valueSet) valueSet {
	out := make(valueSet, len(s)+len(o))
	for k := range s {
		out[k] = true
	}
	for k := range o {
		out[k] = true
	}
	return out
}

func equalSet(a, b valueSet) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// isTransferringMove reports whether an OpMove transfers ownership out of its
// source. A SELF-move (`move [x -> x]`, emitted by the lowering for a
// redundant re-assignment such as `x = x`) copies a slot onto itself and moves
// nothing: treating it as a transfer made the very next `drop x` look like a
// double-free ("value 1400 dropped after move"), which blocked the MIR backend
// on tests/str-more.no (renamed from str-test.no) (std str.replace-n).
// isOptionPeelMove reports whether inst is the OpMove that reads an option's
// payload out into a slice value (`x = opt` where opt : ?[]T). That move is a
// BORROW, not an ownership transfer: emitMove copies the %vec triple out of the
// option's payload slot (only a %str-long peel clones, via @str_clone), so the
// extracted slice ALIASES the option's backing store. Treating it as a transfer
// exempted the OPTION from dropping and left the copy as the only free site, so
// the buffer was freed while the option was still live — `v ?[]i64 = [10,20,30]`
// followed by `v.len().to-str()` (which peels) and then `v[0]` read freed memory
// and printed 0. The option keeps ownership and frees the payload exactly once
// on its own drop; isBorrowRead exempts the extracted copy (no @vec_clone).
// isOptionPeelMove reports whether inst is the option PEEL shape `x = opt`,
// i.e. a move out of an option into a NON-option destination.
//
// A peel does not consume the option. emitMove's peel branch gives the
// destination its OWN copy of the payload (@str_clone for `?str`, vecDeepClone
// for `?[]T`, plus a leaf/pointee deep copy for a struct payload), and the
// option keeps its payload — it may be peeled again (str.replace-n unwraps the
// same `?str` twice) and it drops on its own. So the option must NOT be exempt
// from dropping, which is what returning true here achieves.
//
// The test used to be "the destination is a slice", which left every other peel
// — including `it.pad[0]` on a `?big` match arm — marking the option as a move
// source and suppressing its drop. With a boxed payload that meant the box was
// never freed: 200k iterations of `v ?big = b` leaked 104 MB.
func (m *Module) isOptionPeelMove(f *Function, inst *Inst) bool {
	if inst == nil || inst.Op != OpMove || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
		return false
	}
	st := m.valueTypeOf(f, inst.Args[0])
	if st == nil || st.Kind != KindOption {
		return false
	}
	// Both OpMove encodings — see moveSrc/moveDst.
	dst := moveDst(inst)
	if dst <= NoVal {
		return false
	}
	dt := m.valueTypeOf(f, dst)
	return dt != nil && dt.Kind != KindOption
}

// isPeelAliasMove identifies the one whole-option OpMove that insertDrops
// resolved as a bitwise alias of a peeled scrutinee: source keeps the drop,
// destination is explicitly kept out of droppable. Reading it as an ownership
// transfer in checkMoves makes the compiler reject its own correct drop.
// Both sides come from insertDrops' recorded decision, so this exemption is
// deliberately narrower than "any move of a peeled value".
func (m *Module) isPeelAliasMove(inst *Inst) bool {
	if inst == nil || !isTransferringMove(inst) || len(inst.Args) == 0 {
		return false
	}
	src := inst.Args[0]
	dst := moveDst(inst)
	return src > NoVal && dst > NoVal && m.peelSourceDrops[src] && m.peelAliasSuppressed[dst]
}

// isOptionPeel is the ownership passes' reading of the peel fact. Lowering
// writes TransferPeel at the peeling site; analysis must read that marker
// instead of re-deriving the answer from source/destination types. TransferAuto
// keeps the old shape check for hand-built MIR in tests; a conflicting explicit
// marker is never second-guessed.
func (m *Module) isOptionPeel(f *Function, inst *Inst) bool {
	if inst == nil || !moveLike(inst) {
		return false
	}
	if inst.Transfer == TransferPeel {
		return true
	}
	if inst.Transfer != TransferAuto {
		return false
	}
	return m.isOptionPeelMove(f, inst)
}

// ── OpMove has TWO encodings; every consumer must read both ──────────────────
//
//	b.Emit(OpMove, typ, [src])   // Dst = the fresh destination value
//	b.EmitMoveInto(dst, src)     // Dst = NoVal, Args = [src, dst]
//
// The second is what an ASSIGNMENT to an already-bound variable lowers to
// (`t = q`, `s = opt`, `x = x`, and any write to a result parameter), and it is
// the common shape in real code. An analysis that resolves the destination as
// `inst.Dst` alone therefore silently sees HALF the moves — with no error and no
// test failure, because the half it misses is simply never analysed.
//
// The encoding is shared by three ops, all of which must be covered:
//
//	OpMove        the move itself
//	OpClone       a move that insertDrops rewrote to a deep copy (same def/use
//	              shape, same operands — see the note in insertDrops)
//	OpOptionWrap  `o = c` on an already-bound option is an EmitMoveInto wrap
//	              (see emitOptionWrap)
//
// That is not hypothetical. Two ownership bugs in this file came from reading
// only inst.Dst, both of them silent:
//
//   - enumEscapeSinks did not propagate "the destination escapes" back to the
//     source for the EmitMoveInto shape, so `r = q` with `r` a RESULT PARAMETER
//     left `q` looking frame-local. The tagged-enum owner pass then freed the
//     very payload being handed back to the caller (`got: made` -> `got:    `).
//   - markEnumPayloadOwners never registered an assignment target as a move
//     DESTINATION, so for `t = q` it marked BOTH `t` and `q` as payload owners
//     and emitted two drops for one buffer — a double free.
//
// isBorrowRead's option-peel branch was widened too, but it is a NO-OP today
// (both its call sites already require inst.Dst > NoVal) — see the note there.
// That is worth knowing precisely: not every widened site was a live bug, and
// guessing which is which is how a "fix" gets credited for something it did not
// do.
//
// moveSrc/moveDst are the single place that knows the two shapes. Use them
// instead of reading inst.Dst / inst.Args[1] by hand, so the next walk cannot
// reintroduce the blind spot. Both return NoVal when the instruction is not
// move-like or the value is absent.
func moveSrc(inst *Inst) ValueID {
	if !moveLike(inst) || len(inst.Args) == 0 {
		return NoVal
	}
	return inst.Args[0]
}

// moveDst returns a move-like instruction's destination across BOTH encodings
// (see moveSrc): Dst when the instruction defines a fresh value, Args[1] when
// EmitMoveInto stores into an existing slot. NoVal when there is no destination.
func moveDst(inst *Inst) ValueID {
	if !moveLike(inst) {
		return NoVal
	}
	if inst.Dst > NoVal {
		return inst.Dst
	}
	if len(inst.Args) >= 2 {
		return inst.Args[1]
	}
	return NoVal
}

// moveLike reports whether inst uses OpMove's operand encoding — OpMove itself,
// the OpClone it may be rewritten to, or OpOptionWrap (which has the same two
// shapes). See the note above moveSrc.
func moveLike(inst *Inst) bool {
	if inst == nil {
		return false
	}
	switch inst.Op {
	case OpMove, OpClone, OpOptionWrap:
		return true
	}
	return false
}

// definedValue returns the value an instruction DEFINES, across every shape the
// MIR uses for a binding: `Dst` when the instruction produces a fresh value, and
// moveDst's Args[1] when EmitMoveInto stores into an existing one. NoVal when the
// instruction defines nothing (stores, drops, terms, calls with no result).
//
// A MIR value id is a VARIABLE, not an SSA name, so the same id can be defined
// by several instructions. Callers that need "the value's storage" must treat a
// second definition as invalidating the first — see codegen's defInst map.
func definedValue(inst *Inst) ValueID {
	if inst == nil {
		return NoVal
	}
	if inst.Dst > NoVal {
		return inst.Dst
	}
	return moveDst(inst)
}

func isTransferringMove(inst *Inst) bool {
	if inst == nil || inst.Op != OpMove || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
		return false
	}
	if inst.Transfer == TransferAlias || inst.Transfer == TransferPeel {
		return false
	}
	return len(inst.Args) < 2 || inst.Args[1] != inst.Args[0]
}

// moveTransfersOwnership is isTransferringMove as the OWNERSHIP passes must read
// it: a move whose source hands its heap to the destination, so the source must
// NOT be dropped afterwards.
//
// An OWNING tagged enum is excluded. Its payload lives INLINE in the enum, so
// the move is a bitwise ALIAS rather than a hand-off: the SOURCE keeps the single
// drop (the destination is held out of enumOwnsPayload by markEnumPayloadOwners'
// moveDest rule, and Phase 2b only ever lets a destination own when it has been
// given its own deep copy). insertDrops and checkMoves must agree on this — with
// the exemption only in insertDrops, the drop it emitted for the source was then
// reported as `[use-after-move] value N dropped after move (double-free risk)`,
// i.e. the compiler refused to build its own correct output.
//
// ⚠️ The alias reading holds only while BOTH sides stay in this frame. A move
// whose destination is a PARAMETER hands the payload to the caller — the callee's
// parameter IS the caller's storage (see markEnumParamOwners), and a result
// parameter outlives this frame — so even an owning enum must be a transfer
// there. Getting this wrong drops a buffer the caller is about to read:
//
//	make = () (r e-res) { q e-res = ok('made'); r = q }
//
// lowered as `move dst=0 args=[q r]`, where q is owning (R5 marks it, or Phase 2b
// clones into a value that is then moved out). Without this arm the drop of the
// source freed the returned payload: `got: made` became `got:    ` — a silent
// use-after-free that 4ed84631 (before the enum work) did not have.
func (m *Module) moveTransfersOwnership(f *Function, inst *Inst) bool {
	if !isTransferringMove(inst) || m.isOptionPeel(f, inst) {
		return false
	}
	dst := moveDst(inst)
	if dst > NoVal && m.isParamValue(f, dst) {
		return true
	}
	return !m.enumOwnsPayload[inst.Args[0]]
}

// moveExemptsSource reports whether insertDrops is allowed to suppress the
// SOURCE's drop for this OpMove — i.e. whether the move hands the heap over
// instead of aliasing it.
//
// This is the predicate checkDropCount must use. insertDrops answers the same
// question with FOUR tests, in this order, and `continue`s after the first
// three:
//
//	moveStructSharesHeap(f, inst)   // dst/src is a leaf or ptr struct, or an
//	                                // option peel whose payload owns heap
//	moveStrSharesHeap(f, inst)      // owned str -> owned str
//	moveSliceSharesHeap(f, inst)    // owned slice -> owned slice
//	moveTransfersOwnership(f, inst) // everything else
//
// The first three carry a LIVENESS condition there: a source still live after
// the move is rewritten to OpClone instead (each side then owns its own copy and
// keeps its own drop), so a surviving OpMove in the analysed IR is exactly the
// "source was provably dead" branch — which is the exemption. That is why this
// helper needs no liveness argument.
//
// Using moveTransfersOwnership ALONE here was wrong and refused 14 corpus
// programs. For `f ?fs.file = fs.open(...)` matched on, the peel
// `move dst=<fs.file> args=[f]` is moveStructSharesHeap — the destination is a
// leaf struct AND the option's payload has an owned `path str` leaf, which is
// optionCopySharesHeap's OpMove case — so insertDrops exempted `f` while the
// check demanded a drop for it: a false positive that gated codegen (14 REGRESS
// in the golden sweep, every one of them an option-match shape). See
// docs/design/tagged-enum-payload-ownership.md §8 row 3b.
func (m *Module) moveExemptsSource(f *Function, inst *Inst) bool {
	if inst == nil || inst.Op != OpMove || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
		return false
	}
	return m.moveStructSharesHeap(f, inst) || m.moveStrSharesHeap(f, inst) ||
		m.moveSliceSharesHeap(f, inst) || m.moveTransfersOwnership(f, inst)
}

// isParamValue reports whether v is one of f's parameters — an input parameter
// (borrowed storage owned by the caller) or a result parameter (the caller's
// slot for the return value). Both outlive this frame, so a move into one is an
// ownership transfer out of the function rather than an intra-frame alias.
func (m *Module) isParamValue(f *Function, v ValueID) bool {
	if f == nil || v <= NoVal {
		return false
	}
	for _, p := range f.Params {
		if p == v {
			return true
		}
	}
	for _, p := range f.ResultParams {
		if p == v {
			return true
		}
	}
	return false
}

// checkMoves flags use-after-move in nolang's sense: a value DISPOSED OF after
// it has been moved (its ownership transferred to the move destination) is a
// double-disposal — the destination already owns the heap pointer, so disposing
// of the source touches the same pointer twice. Both disposal ops count:
// OpDrop frees the buffer twice, and OpRelease gives back a reference that
// already left with the destination. nolang's OpMove is a BITWISE COPY
// (emitMove does load+store), NOT a C++-style move that invalidates the source,
// so a plain READ of a moved value is always SAFE and is deliberately NOT
// flagged. Flagging reads was a false positive that blocked the MIR backend on
// std-hash.no (md5 reads its `data` []byte many times after moving it in).
//
// The analysis is path-sensitive. The original implementation kept a single
// module-wide "moved at inst X" map, which falsely flagged a value moved on one
// branch of a match/if and read on a *different*, mutually-exclusive branch
// (e.g. o-match: each arm reads the scrutinee, but only one arm may move it).
// We instead compute, for every program point, the set of values moved on ALL
// paths reaching that point (must-moved), via a forward dataflow fixpoint with
// INTERSECTION merge at join points. Only DROPS of must-moved values are
// reported, which is SOUND: it never produces a false positive. It may
// under-report a genuine partial-move across a merge, but under-reporting is
// safe for a strangler-fig backend (it does not disable a valid program), and
// within-block and same-path moves are still caught exactly as before.
func (m *Module) checkMoves(f *Function, rep *Report) {
	// Universe of values in this function (the TOP lattice element: every value
	// is tentatively "must-moved").
	allVals := valueSet{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Dst > NoVal {
				allVals[inst.Dst] = true
			}
			for _, a := range inst.Args {
				if a > NoVal {
					allVals[a] = true
				}
			}
		}
	}
	for _, p := range f.Params {
		allVals[p] = true
	}

	movedIn := map[BlockID]valueSet{}
	movedOut := map[BlockID]valueSet{}
	for _, bid := range f.Blocks {
		movedOut[bid] = cloneSet(allVals) // TOP
	}
	entry := f.Entry
	if entry == NoBlock && len(f.Blocks) > 0 {
		entry = f.Blocks[0]
	}

	// Forward fixpoint: movedOut[b] = movedIn[b] ∪ {moved within b};
	// movedIn[b] = ∩ movedOut[preds] (empty for entry / unreachable blocks).
	changed := true
	for changed {
		changed = false
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			var newIn valueSet
			if bid == entry || len(blk.Preds) == 0 {
				newIn = valueSet{} // entry and unreachable blocks have no moved-in
			} else {
				newIn = cloneSet(movedOut[blk.Preds[0]])
				for _, p := range blk.Preds[1:] {
					newIn = intersectSet(newIn, movedOut[p])
				}
			}
			cur := cloneSet(newIn)
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil {
					continue
				}
				if m.moveTransfersOwnership(f, inst) && !m.isPeelAliasMove(inst) {
					cur[inst.Args[0]] = true
				}
			}
			if !equalSet(cur, movedOut[bid]) {
				movedOut[bid] = cur
				changed = true
			}
			movedIn[bid] = newIn
		}
	}

	// Flagging pass. nolang's OpMove is a BITWISE COPY (emitMove does
	// load+store), not a C++-style move that invalidates the source. So a
	// plain READ of a moved value is always safe — its bytes remain valid and
	// only its DROP responsibility transfers to the move destination. The real
	// memory hazard is a SECOND DISPOSAL of a moved value (the destination
	// already owns it, so disposing of the source too touches the same heap
	// pointer twice). We therefore flag OpDrop AND OpRelease of a moved value,
	// and never flag reads of one. (OpRelease is the same hazard, one reference
	// instead of one buffer: the reference moved to the destination, so
	// releasing the source gives it back a second time.)
	// This matches the legacy backend, where md5 passes its `data` []byte to
	// `load-le-u32` many times without moving it — flagging the reads there was
	// a false positive that blocked the MIR backend on std-hash.no.
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		cur := cloneSet(movedIn[bid])
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			// A moved value disposed of again is a double-disposal. OpMove
			// defines the move (its source is not a drop) and is excluded here.
			if inst.Op == OpDrop || inst.Op == OpRelease {
				if len(inst.Args) > 0 && inst.Args[0] > NoVal && cur[inst.Args[0]] {
					rep.Diagnostics = append(rep.Diagnostics, Diagnostic{
						Kind:  "use-after-move",
						Func:  f.Name,
						Block: bid,
						Inst:  iid,
						Msg:   fmt.Sprintf("value %d dropped after move at inst %d (double-free risk)", inst.Args[0], iid),
					})
				}
			}
			if m.moveTransfersOwnership(f, inst) && !m.isPeelAliasMove(inst) {
				cur[inst.Args[0]] = true
			}
		}
	}
}

// MayMovedDelta is a report-only lead produced by probeMayMoved: a disposal
// (OpDrop/OpRelease) of a value that was moved on SOME but not all paths
// reaching that point. It is deliberately NOT a Diagnostic — the must-moved
// gate in checkMoves is intentionally under-approximate, and promoting these
// leads to hard errors would reject valid programs (see checkMoves' comment).
// The probe exists to make that under-approximation measurable: a non-zero
// count means insertDrops placed a disposal where a partial move is possible.
type MayMovedDelta struct {
	Func  string
	Block BlockID
	Inst  InstID
	Value ValueID
}

// probeVals mirrors checkMoves' TOP universe: every value defined or used by
// an instruction, plus in- and out-parameters. Kept as a separate helper so
// the hard gate's own collection loop stays byte-for-byte untouched.
func (m *Module) probeVals(f *Function) valueSet {
	all := valueSet{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Dst > NoVal {
				all[inst.Dst] = true
			}
			for _, a := range inst.Args {
				if a > NoVal {
					all[a] = true
				}
			}
		}
	}
	for _, p := range f.Params {
		all[p] = true
	}
	for _, p := range f.ResultParams {
		all[p] = true
	}
	return all
}

// probeMayMoved computes the union ("may") dual of checkMoves' intersection
// ("must") dataflow and returns every disposal point where may-moved holds but
// must-moved does not. Both fixpoints share the same transfer function
// (moveTransfersOwnership); only the initial value and the join differ:
//
//	must: out = TOP (allVals), join = ∩   -> greatest fixpoint, sound gate
//	may:  out = BOTTOM (empty), join = ∪  -> least fixpoint, report-only leads
//
// The function is pure (no Report mutation, no I/O) so it can be unit-tested
// directly. Analyze calls it only when NOLANG_MIR_MAY_MOVED is set, so the
// default build path pays no second fixpoint and produces no new diagnostics.
func (m *Module) probeMayMoved(f *Function) []MayMovedDelta {
	allVals := m.probeVals(f)
	entry := f.Entry
	if entry == NoBlock && len(f.Blocks) > 0 {
		entry = f.Blocks[0]
	}

	inFixpoint := func(top valueSet, join func(valueSet, valueSet) valueSet) map[BlockID]valueSet {
		in := map[BlockID]valueSet{}
		out := map[BlockID]valueSet{}
		for _, bid := range f.Blocks {
			out[bid] = cloneSet(top)
		}
		changed := true
		for changed {
			changed = false
			for _, bid := range f.Blocks {
				blk := m.Block(bid)
				if blk == nil {
					continue
				}
				var newIn valueSet
				if bid == entry || len(blk.Preds) == 0 {
					newIn = valueSet{}
				} else {
					newIn = cloneSet(out[blk.Preds[0]])
					for _, p := range blk.Preds[1:] {
						newIn = join(newIn, out[p])
					}
				}
				cur := cloneSet(newIn)
				for _, iid := range blk.Insts {
					inst := m.Inst(iid)
					if inst == nil {
						continue
					}
					if m.moveTransfersOwnership(f, inst) {
						cur[inst.Args[0]] = true
					}
				}
				if !equalSet(cur, out[bid]) {
					out[bid] = cur
					changed = true
				}
				in[bid] = newIn
			}
		}
		return in
	}
	mustIn := inFixpoint(allVals, intersectSet)
	mayIn := inFixpoint(valueSet{}, unionSet)

	var deltas []MayMovedDelta
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		mustCur := cloneSet(mustIn[bid])
		mayCur := cloneSet(mayIn[bid])
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Op == OpDrop || inst.Op == OpRelease {
				if len(inst.Args) > 0 {
					v := inst.Args[0]
					if v > NoVal && mayCur[v] && !mustCur[v] {
						deltas = append(deltas, MayMovedDelta{
							Func: f.Name, Block: bid, Inst: iid, Value: v,
						})
					}
				}
			}
			if m.moveTransfersOwnership(f, inst) {
				mustCur[inst.Args[0]] = true
				mayCur[inst.Args[0]] = true
			}
		}
	}
	return deltas
}

// checkDropCount verifies that every owned local ends up with exactly one Drop.
// Zero means a leak; more than one means a double-free risk. Move sources are
// exempt: their drop responsibility was transferred to the move destination, so a
// missing drop there is correct, not a leak.
//
// The exemption is `moveExemptsSource` — the SAME predicate insertDrops uses to
// decide whether it may suppress a source's drop. Reading it as a bare "source
// of any OpMove" made this check blind to every move that is an ALIAS rather
// than a hand-off, i.e. to the owning tagged enum (and the option peel); reading
// it as moveTransfersOwnership alone made it report leaks insertDrops had
// deliberately exempted. See the comment on the OpMove branch below and
// docs/design/tagged-enum-payload-ownership.md §8 row 3b.
// findDuplicateDrops is the path-sensitive counterpart of checkDropCount.
// checkDropCount counts disposal INSTRUCTIONS globally and only reports c==0,
// because c>1 is legitimate when insertDrops places exactly one drop per
// control-flow path. This detector instead computes the MUST-dropped set at
// each program point (forward fixpoint, INTERSECTION at joins, TOP = allVals)
// and reports a disposal of v only when v was ALREADY must-dropped on every
// path reaching that point.
//
// Soundness: like checkMoves, intersection makes this a zero-false-positive
// check — a finding is a double-disposal on every reaching path. It may
// under-report a partial double-drop across a merge; that gap is covered by
// the report-only may-moved probe (probeMayMoved) rather than by rejecting a
// potentially valid program.
func (m *Module) findDuplicateDrops(f *Function) []Diagnostic {
	allVals := m.probeVals(f)
	entry := f.Entry
	if entry == NoBlock && len(f.Blocks) > 0 {
		entry = f.Blocks[0]
	}

	// MIR is NOT SSA: a ValueID is a stack slot that can be reassigned. A
	// second drop of v is only a double-free if v was NOT redefined between
	// the two disposals. Without this kill, the corpus produces 83 false
	// positives (str.replace-str, json.pool.parse, process.cmd, ...) where
	// each drop pairs with its own definition of the same slot.
	killRedefined := func(cur valueSet, inst *Inst) {
		if inst == nil {
			return
		}
		if inst.Dst > NoVal {
			delete(cur, inst.Dst)
		}
		for _, r := range inst.Results {
			if r > NoVal {
				delete(cur, r)
			}
		}
		if inst.Op == OpMove {
			if d := moveDst(inst); d > NoVal {
				delete(cur, d)
			}
		}
	}

	droppedIn := map[BlockID]valueSet{}
	droppedOut := map[BlockID]valueSet{}
	for _, bid := range f.Blocks {
		droppedOut[bid] = cloneSet(allVals) // TOP
	}
	changed := true
	for changed {
		changed = false
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			var newIn valueSet
			// A loop header's must-in must NOT include the back edge's out:
			// "dropped on every path" across iterations is not the same as
			// "already dropped on THIS iteration". Treating the back edge as
			// a regular predecessor produced 19 false positives in
			// hashmap.rehash / nested-reassign where the slot is redefined
			// each iteration. Conservatively start loop headers empty — this
			// under-reports a same-iteration double drop in the header itself,
			// the safe direction for a verifier.
			isLoopHeader := false
			for _, p := range blk.Preds {
				if m.blockReaches(bid, p) {
					isLoopHeader = true
					break
				}
			}
			if bid == entry || len(blk.Preds) == 0 || isLoopHeader {
				newIn = valueSet{}
			} else {
				newIn = cloneSet(droppedOut[blk.Preds[0]])
				for _, p := range blk.Preds[1:] {
					newIn = intersectSet(newIn, droppedOut[p])
				}
			}
			cur := cloneSet(newIn)
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil {
					continue
				}
				killRedefined(cur, inst)
				if (inst.Op == OpDrop || inst.Op == OpRelease) && len(inst.Args) > 0 && inst.Args[0] > NoVal {
					cur[inst.Args[0]] = true
				}
			}
			if !equalSet(cur, droppedOut[bid]) {
				droppedOut[bid] = cur
				changed = true
			}
			droppedIn[bid] = newIn
		}
	}

	var diags []Diagnostic
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		cur := cloneSet(droppedIn[bid])
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			killRedefined(cur, inst)
			if inst.Op == OpDrop || inst.Op == OpRelease {
				if len(inst.Args) > 0 {
					v := inst.Args[0]
					if v > NoVal && cur[v] {
						diags = append(diags, Diagnostic{
							Kind: "duplicate-drop", Func: f.Name,
							Block: bid, Inst: iid,
							Msg: fmt.Sprintf("value %d disposed of twice on the same path", v),
						})
					}
					cur[v] = true
				}
			}
		}
	}
	return diags
}

func (m *Module) checkDropCount(f *Function, rep *Report) {
	moveSrc := map[ValueID]bool{}
	// Result parameters are OUT-PARAMETERS owned by the caller: the callee FILLS
	// them but never frees them (the caller drops after the call returns). They
	// are therefore never the callee's drop responsibility and must not be
	// flagged as leaks. Marking them in `declared` (as if the callee owned them)
	// produced a spurious `missing-drop` on EVERY function returning an owned
	// value — which is exactly the corpus-wide Stage-3 blocker. Input params are
	// handled by the existing `f.Params` loop below (Nolang passes owned params
	// by move, so the callee owns and drops them, or by reference; either way
	// the original accounting stands).
	resultParamSet := map[ValueID]bool{}
	for _, p := range f.ResultParams {
		resultParamSet[p] = true
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Op == OpMove {
				// Only the moved-from source (Args[0]) is exempt from dropping; the
				// destination keeps its own drop responsibility. EmitMoveInto carries
				// Args=[src, dst], so we must not mark dst as a move source.
				//
				// ⚠️ The exemption must be the SAME predicate insertDrops uses
				// (moveExemptsSource), NOT a bare "source of any OpMove" and NOT
				// moveTransfersOwnership alone. Two things go wrong otherwise:
				//
				//   - too WIDE (bare source): an OWNING tagged enum's move is a
				//     bitwise ALIAS — its payload lives INLINE in the enum, so the
				//     source keeps the single drop and the destination is held out
				//     of enumOwnsPayload by markEnumPayloadOwners' moveDest rule.
				//     Exempting it made checkDropCount blind to exactly the leak
				//     the ownership work exists to prevent. Measured on
				//     `q e-res = ok('hi'); t e-res = q` with the owning source's
				//     drop stripped: ZERO diagnostics before this fix, a
				//     `missing-drop` after it.
				//   - too NARROW (moveTransfersOwnership alone): insertDrops'
				//     three "shares heap" branches also exempt the source, so
				//     option-match shapes were reported as leaks and their builds
				//     were refused (14 REGRESS in the golden sweep). See
				//     moveExemptsSource for the full predicate list.
				//
				// insertDrops and checkMoves were already unified on the transfer
				// predicate (docs/design/tagged-enum-payload-ownership.md §8 row
				// 3b, §10.6); checkDropCount was the last caller reading it the
				// old way.
				if m.moveExemptsSource(f, inst) {
					moveSrc[inst.Args[0]] = true
				}
			}
			// OpOptionWrap transfers ownership of its payload into the option (the
			// option's single drop is the free site), so the payload, like a move
			// source, must be exempt from dropping. Without this an owned payload
			// (str/vec/heap-option) is reported as a leak even though it is freed
			// exactly once by the option's drop.
			if inst.Op == OpOptionWrap && len(inst.Args) > 0 && inst.Args[0] > NoVal {
				moveSrc[inst.Args[0]] = true
			}
			// OpStrFromVec takes over the slice's buffer (see insertDrops above).
			if inst.Op == OpStrFromVec && len(inst.Args) > 0 && inst.Args[0] > NoVal {
				moveSrc[inst.Args[0]] = true
			}
			// A struct-literal field store consumes its value: ownership moves into
			// the field, so the value is freed by the struct (not by its own drop).
			// Exempt it here to match insertDrops, which suppresses its drop when it
			// is dead after the store — otherwise the leak check spuriously reports
			// `missing-drop` for every struct-literal field initializer.
			if inst.Op == OpSetField && inst.MovesArg && len(inst.Args) >= 2 && inst.Args[1] > NoVal {
				moveSrc[inst.Args[1]] = true
			}
			// A tagged-enum constructor CONSUMES its payload fields: the variant
			// value holds them inline in its payload union, so ownership transfers
			// into the enum and the fields must not be reported as leaked.
			if inst.Op == OpEnumNew {
				for _, a := range inst.Args {
					if a > NoVal {
						moveSrc[a] = true
					}
				}
			}
			// A spawn argument whose ownership was MOVED into the task is freed
			// by the task's wrapper (asyncWrapperFor's w_free), not by the
			// caller, so it is exempt here too — exactly as it is exempt from
			// the drop insertion in insertDrops. Without this the leak check
			// reports `missing-drop` for the very value the move was made for,
			// which is a HARD BUILD FAILURE (Analyze's report gates codegen).
			//
			// The exemption is read back from m.spawnArgMoves rather than
			// re-derived: that map IS insertDrops' decision, so the two passes
			// cannot drift. insertDrops runs before checkDropCount for the same
			// function, so the entry is already there.
			if inst.Op == OpRun && inst.Sym != "" {
				for _, a := range inst.Args {
					if a > NoVal && m.spawnArgMoves[a] {
						moveSrc[a] = true
					}
				}
			}
			// A whole-option alias copy of a peeled scrutinee has no drop by
			// design (the option itself is the single free site). insertDrops
			// decided this in m.peelAliasSuppressed; mirror it here so the leak
			// verifier does not demand a drop that would double-free.
			for v := range m.peelAliasSuppressed {
				moveSrc[v] = true
			}
			// Keep the leak verifier aligned with insertDrops: a constructor
			// call owns its transferred arguments through the returned enum.
			m.markEnumConstructorCallMoves(inst, moveSrc)
		}
	}
	dropCount := map[ValueID]int{}
	declared := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil {
				continue
			}
			// OpRelease disposes of the value exactly as OpDrop does, so it
			// satisfies the "exactly one disposal" obligation. It must be
			// counted here: the destination of `b = x` (x a borrow-held
			// reference) carries the reference on and is released, not dropped,
			// so omitting it would report a leak — and Analyze's report gates
			// codegen, making that a hard build failure.
			if (inst.Op == OpDrop || inst.Op == OpRelease) && len(inst.Args) > 0 {
				dropCount[inst.Args[0]]++
			}
			if inst.Dst > NoVal {
				if resultParamSet[inst.Dst] {
					// Caller-owned out-param: not dropped by the callee.
					continue
				}
				if m.dropOwnsHeap(f, inst.Dst) && !m.isSliceViewOfArray(f, inst) && !m.isBorrowRead(f, inst) && !m.isModuleGlobal(inst.Dst) {
					declared[inst.Dst] = true
				}
			}
		}
	}
	// Input parameters are BORROWED, not owned by the callee. Nolang passes owned
	// arguments by reference: the caller retains ownership and drops them at the
	// caller's own scope exit (the legacy emitHeapFree frees only LOCAL heap
	// variables, never input params). The callee must NOT drop a borrowed param,
	// so input params are intentionally NOT added to `declared` — doing so
	// produced a spurious `missing-drop` on EVERY function that takes an owned
	// parameter (str/vec/fe/...), which was the single largest Stage-3 blocker.
	// Result parameters (out-params) are already excluded above via resultParamSet
	// because they too are caller-owned.
	for v := range declared {
		if moveSrc[v] {
			continue
		}
		c := dropCount[v]
		// Only a missing drop (leak) is reported. A drop instruction count > 1 for a
		// single value is correct and expected: insertDrops places exactly one drop
		// PER CONTROL-FLOW PATH (e.g. a branch-only value is dropped once at the
		// merge, which executes on every arm). The structural guarantee is that no
		// single path ever drops the same value twice; counting instructions across
		// all paths would falsely flag those legitimate multi-path drops.
		if c == 0 {
			rep.Diagnostics = append(rep.Diagnostics, Diagnostic{
				Kind: "missing-drop", Func: f.Name,
				Msg: fmt.Sprintf("owned value %d has no drop (leak)", v),
			})
		}
	}
}

// checkRefBalance enforces the R-tier reference discipline for task handles —
// invariant I3 of NOLANG-OWNERSHIP-MODEL.md §3.5, in the direction that is
// sound. It is the R-tier counterpart of checkDropCount, which covers I4 for
// the S/C tiers.
//
// THE DISCIPLINE (one count per REFERENCE, §4.4):
//
//	run f(x)       -> rc = 1   (the handle it returns)
//	copy of handle -> retain   (OpTaskRetain; `h2 = h` and `h2 = run h`)
//	awy h          -> release  (OpAwait)
//
// WHY THE LITERAL FORM OF I3 IS NOT USABLE AS A HARD ERROR. §3.5 states I3 as an
// EQUALITY — `#retain == #release + 1` on every path. That is FALSE for a handle
// reference that is never awaited, which §1.3.1 accepts as a documented leak
// (`h = run f(); h2 = h` and only `h` is awaited leaves rc at 1). A validator
// enforcing the equality would fire on an accepted program, and a false positive
// here is a HARD BUILD FAILURE: Analyze's report gates codegen (§4.5).
//
// So this check enforces the direction that is both TRUE and load-bearing:
// every alias of a task's handle must carry its own count. A copy WITHOUT a
// retain makes two references share one count, so the first `awy` drives rc to 0
// and frees the task while the second reference still points at it — the second
// release then touches freed memory. That is not a leak, it is a use-after-free,
// and it was measured:
//
//	void-async = () { print('inside') }
//	h = run void-async()   ; rc = 1
//	h2 = h                 ; copy with NO retain -> still rc = 1
//	awy h                  ; rc 1 -> 0, task freed
//	awy h2                 ; release on a freed task -> rc = 139 (SIGSEGV)
//
// The concrete cause was gating the retain on `asyncResTypes[v]` being present,
// which skipped every VOID task — a handle with no result type. hir2mir now
// tracks handle identity in a dedicated `asyncHandles` set.
//
// The alias set comes from handleAliasSet — the SAME predicate the spawn-graph
// analysis uses. §4.5: a new validator must share the existing predicates, not
// grow its own.
func (m *Module) checkRefBalance(f *Function, rep *Report) {
	// Which values are the operand of at least one OpTaskRetain. Collected once
	// for the whole function; the per-spawn loop below is then a lookup.
	retained := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpTaskRetain || len(inst.Args) == 0 {
				continue
			}
			if inst.Args[0] > NoVal {
				retained[inst.Args[0]] = true
			}
		}
	}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := m.Inst(iid)
			if inst == nil || inst.Op != OpRun || inst.Sym == "" {
				continue
			}
			// `run <handle-var>` (Sym == "") forwards an existing handle: no new
			// task, so there is no new count to balance. Only a real spawn site
			// establishes rc = 1.
			members := m.handleAliasSet(f, inst.Dst)
			if len(members) <= 1 {
				continue
			}
			for _, mem := range members {
				if mem == inst.Dst || retained[mem] {
					continue
				}
				rep.Diagnostics = append(rep.Diagnostics, Diagnostic{
					Kind: "missing-task-retain", Func: f.Name, Block: bid, Inst: iid,
					Msg: fmt.Sprintf("task handle %d has alias %d with no OpTaskRetain: "+
						"the two references share one refcount, so the first await frees the "+
						"task and the second releases freed memory", inst.Dst, mem),
				})
			}
		}
	}
}

// Liveness computes live-in/live-out sets for every block of f via a backward
// dataflow fixpoint. It is used by validators and future borrow checks. Values
// are tracked by ValueID; the returned maps are keyed by BlockID.
func (m *Module) Liveness(f *Function) (liveIn, liveOut map[BlockID]map[ValueID]bool) {
	liveIn = map[BlockID]map[ValueID]bool{}
	liveOut = map[BlockID]map[ValueID]bool{}
	// def/use depend only on the block's instructions and m.viewSrc, neither of
	// which changes during this fixpoint. The old code recomputed defUse(b) on
	// EVERY iteration of EVERY block — a measured hot spot (cloneSet/defUse
	// churn). Compute each block's def/use ONCE up front; the iteration below
	// is then pure set algebra over stable inputs. Byte-for-byte identical
	// result (same defUse calls, same fixpoint order) — the A/B IR diff gates it.
	defs := make(map[BlockID]map[ValueID]bool, len(f.Blocks))
	uses := make(map[BlockID]map[ValueID]bool, len(f.Blocks))
	for _, b := range f.Blocks {
		liveIn[b] = map[ValueID]bool{}
		liveOut[b] = map[ValueID]bool{}
		d, u := m.defUse(b)
		defs[b], uses[b] = d, u
	}
	changed := true
	for changed {
		changed = false
		// reverse order for faster convergence
		for i := len(f.Blocks) - 1; i >= 0; i-- {
			b := f.Blocks[i]
			out := map[ValueID]bool{}
			blk := m.Block(b)
			if blk != nil {
				for _, s := range blk.Succs {
					for v := range liveIn[s] {
						out[v] = true
					}
				}
			}
			use, def := uses[b], defs[b]
			in := map[ValueID]bool{}
			for v := range use {
				in[v] = true
			}
			for v := range out {
				if !def[v] {
					in[v] = true
				}
			}
			if !sameSet(in, liveIn[b]) || !sameSet(out, liveOut[b]) {
				changed = true
			}
			liveIn[b] = in
			liveOut[b] = out
		}
	}
	return
}

// dominatorSets computes dom[b] = the set of blocks that dominate b, using
// the standard iterative fixpoint: dom[entry] = {entry}, and for any other
// block dom[b] = {b} ∪ (∩ dom[p] over predecessors b's). Unreachable blocks
// keep their TOP initial set, which only makes the back-edge test conservative.
func (m *Module) dominatorSets(f *Function) map[BlockID]map[BlockID]bool {
	entry := f.Entry
	if entry == NoBlock && len(f.Blocks) > 0 {
		entry = f.Blocks[0]
	}
	top := map[BlockID]bool{}
	for _, bid := range f.Blocks {
		top[bid] = true
	}
	dom := map[BlockID]map[BlockID]bool{}
	for _, bid := range f.Blocks {
		if bid == entry {
			dom[bid] = map[BlockID]bool{entry: true}
		} else {
			dom[bid] = make(map[BlockID]bool, len(top))
			for k := range top {
				dom[bid][k] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for _, bid := range f.Blocks {
			if bid == entry {
				continue
			}
			blk := m.Block(bid)
			if blk == nil || len(blk.Preds) == 0 {
				continue
			}
			next := map[BlockID]bool{}
			for k := range top {
				next[k] = true
			}
			first := true
			for _, p := range blk.Preds {
				pred := dom[p]
				if first {
					next = map[BlockID]bool{}
					for k := range pred {
						next[k] = true
					}
					first = false
					continue
				}
				for k := range next {
					if !pred[k] {
						delete(next, k)
					}
				}
			}
			next[bid] = true
			if len(next) != len(dom[bid]) {
				changed = true
			} else {
				for k := range next {
					if !dom[bid][k] {
						changed = true
						break
					}
				}
			}
			dom[bid] = next
		}
	}
	return dom
}

// loopHeaders returns the set of natural loop headers in f. Edge p -> h is a
// back edge iff h dominates p; h is a header if any predecessor reaches it
// through such an edge. This replaces the old program-order proxy (a pred at
// index >= the block's own index), which mislabels forward edges on
// irreducible CFGs and reversed block layouts.
func (m *Module) loopHeaders(f *Function) map[BlockID]bool {
	dom := m.dominatorSets(f)
	headers := map[BlockID]bool{}
	for _, bid := range f.Blocks {
		blk := m.Block(bid)
		if blk == nil {
			continue
		}
		for _, p := range blk.Preds {
			if pred := dom[p]; pred != nil && pred[bid] {
				headers[bid] = true
				break
			}
		}
	}
	return headers
}

// blockReaches reports whether there is a control-flow path from `from` to
// `target` (following block successors). Used to detect loop headers: a block
// is a loop header iff it can reach one of its own predecessors.
func (m *Module) blockReaches(from, target BlockID) bool {
	seen := map[BlockID]bool{}
	stack := []BlockID{from}
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if b == target {
			return true
		}
		if seen[b] {
			continue
		}
		seen[b] = true
		blk := m.Block(b)
		if blk == nil {
			continue
		}
		for _, s := range blk.Succs {
			if !seen[s] {
				stack = append(stack, s)
			}
		}
	}
	return false
}

func sameSet(a, b map[ValueID]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// DumpAnnotated prints a compact, human-readable view of the module for
// debugging the drop-insertion / move analysis. Gated by NOLANG_MIR_DUMP_MIR.
func (m *Module) DumpAnnotated() string {
	var b strings.Builder
	// Struct layouts with their definition-site field tags. Sorted, so map
	// iteration order never leaks into the dump.
	if len(m.StructFields) > 0 {
		names := make([]string, 0, len(m.StructFields))
		for name := range m.StructFields {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(&b, "### structs (%d)\n", len(names))
		for _, name := range names {
			fmt.Fprintf(&b, "  %s\n", name)
			for _, f := range m.StructFields[name] {
				fmt.Fprintf(&b, "    %s %s [%s]\n", f.Name, f.TypeRaw, f.Tag)
			}
		}
	}
	if len(m.Globals) > 0 {
		fmt.Fprintf(&b, "### globals (%d)\n", len(m.Globals))
		for _, g := range m.Globals {
			ct := g.ConstText
			if len(ct) > 48 {
				ct = ct[:48] + "..."
			}
			fmt.Fprintf(&b, "  @%s = value %d type %d const=%q\n", g.Name, g.Init, g.Type, ct)
		}
	}
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.Name == "" {
			continue
		}
		fmt.Fprintf(&b, "### func %s (extern=%v params=%v results=%v resultParams=%v)\n", f.Name, f.IsExtern, f.Params, f.Results, f.ResultParams)
		for _, p := range f.Params {
			pt := TypeID(0)
			if t, ok := f.LocalTypes[p]; ok {
				pt = t
			} else if v := m.Value(p); v != nil {
				pt = v.Type
			}
			own := false
			if ty := m.Type(pt); ty != nil {
				own = ty.Owned
			}
			raw := ""
			if ty := m.Type(pt); ty != nil {
				raw = ty.Raw
			}
			fmt.Fprintf(&b, "    PARAM %d type=%s owned=%v\n", p, raw, own)
		}
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			fmt.Fprintf(&b, "  block %d (preds=%v succs=%v)\n", bid, blk.Preds, blk.Succs)
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil {
					continue
				}
				dt := ""
				if inst.Dst > NoVal {
					if t := m.Type(inst.Type); t != nil {
						dt = fmt.Sprintf(":%s(owned=%v)", t.Raw, t.Owned)
					}
				}
				fmt.Fprintf(&b, "    %-10s dst=%d%s args=%v", inst.Op, inst.Dst, dt, inst.Args)
				// The symbol is the whole story for OpCall (which builtin or
				// which callee was resolved) and it is invisible in the args
				// list, so print it whenever it is set.
				if inst.Sym != "" {
					fmt.Fprintf(&b, " sym=%s", inst.Sym)
				}
				b.WriteString("\n")
			}
			if blk.Term != nil {
				fmt.Fprintf(&b, "    TERM %s args=%v targets=%v\n", blk.Term.Op, blk.Term.Args, blk.Term.Targets)
			}
		}
	}
	return b.String()
}
