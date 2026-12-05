package mir

import "testing"

// Regression guard for the "named option result silently becomes nil" defect
// (noleetcode: every function that built its result in place and ALSO used `?=`
// anywhere in its body returned nil on the success path).
//
// THE BUG
// -------
// A named option result constructed in place gets its OWN payload slot
// (`l.shadowedResults[name]`) and is published at function exit with
// `ok(payload)`:
//
//	v = () (r ?[]i64) { v = with-cap(3); v.push(7) }
//
// `?=` desugars into a `let result = __unwrap_N` inside the nil/err arm. That
// let's value is the WHOLE option, not a payload, so it took hir2mir's
// "non-payload value cancels the shadow" branch: `delete(l.shadowedResults,
// name)` plus `l.locals[name] = rp` (the out-param). Both are STATIC (h2m walks
// the body once), so they applied to the ok path too: the following
// `v.push(7)` pushed into the nil option parked in the out-param and the exit
// writeback had no shadow left to publish. Net effect: `ok([])` instead of
// `ok([7])`, with no diagnostic.
//
// THE FIX
// -------
// The `?=` seed is flagged hir.FlagPropagation and handled as a pure transfer
// into the out-param: no shadow cancellation, no locals rebind. The
// "cancel the shadow" paths that a non-propagating value still needs
// (`v = err(...)` at the end of an arm) are ARM-SCOPED instead of permanent
// (armScopedBind.shadowRP + restoreArmScoped), so they undo at arm end and the
// ok path keeps its own slot.
//
// WHY THE OBSERVABLE IS "WHICH VALUE GETS PUBLISHED", NOT STDOUT
// --------------------------------------------------------------
// The MIR has to answer one question: is the slot the ok path MUTATES the same
// value the exit wraps into the result? Pre-fix it is not (the mutation goes to
// the out-param, the publish is gone), and that is exactly the decision the fix
// changes. A stdout assertion would need the whole llc/clang chain; the lowered
// module already carries the answer.

const resultParamPropagationSrc = `nextr = () (out ?i64) {
    out = 7
}

; container payload, ` + "`?=`" + ` present
m1 = () (v ?[]i64) {
    v = with-cap(3)
    v.push(7)
    q ?= nextr()
}

; control: same construction, NO ` + "`?=`" + ` (must stay correct)
m2 = () (v ?[]i64) {
    v = with-cap(3)
    v.push(7)
}

; scalar payload + ` + "`?=`" + `
m3 = () (v ?i64) {
    v = 1
    q ?= nextr()
}

; Lowering is reachability-driven: a function nobody calls never reaches MIR.
m1()
m2()
m3()
`

// publishedPayload returns the payload value of the OpOptionWrap that the
// function publishes into its FIRST result param, or NoVal when nothing is
// published (pre-fix shape: the exit writes nothing and the out-param keeps the
// nil the prologue stored).
func publishedPayload(t *testing.T, mod *Module, fn string) ValueID {
	t.Helper()
	fid, ok := mod.FuncByName[fn]
	if !ok {
		t.Fatalf("function %q not found in lowered module", fn)
	}
	f := mod.Func(fid)
	if f == nil || len(f.ResultParams) == 0 {
		t.Fatalf("function %q has no result param", fn)
	}
	rp := f.ResultParams[0]
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpOptionWrap || len(inst.Args) == 0 {
				continue
			}
			for _, bid2 := range f.Blocks {
				blk2 := mod.Block(bid2)
				if blk2 == nil {
					continue
				}
				for _, iid2 := range blk2.Insts {
					mv := mod.Inst(iid2)
					if mv == nil || !moveLike(mv) || moveDst(mv) != rp {
						continue
					}
					if moveSrc(mv) == inst.Dst {
						return inst.Args[0]
					}
				}
			}
		}
	}
	return NoVal
}

// pushedInto reports whether the body calls a `.push`-like method with v as the
// receiver — i.e. whether v is the slot the ok path mutates in place.
func pushedInto(mod *Module, fn string, v ValueID) bool {
	fid, ok := mod.FuncByName[fn]
	if !ok || v == NoVal {
		return false
	}
	f := mod.Func(fid)
	if f == nil {
		return false
	}
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpCall || inst.Callee != NoVal {
				continue
			}
			if len(inst.Args) < 2 || inst.Args[0] != v {
				continue
			}
			// `[]t.push` / `[]t.push-str` — the receiver is Args[0].
			if len(inst.Sym) >= 5 && inst.Sym[len(inst.Sym)-5:] == ".push" {
				return true
			}
		}
	}
	return false
}

func TestPropagationSeedDoesNotCancelResultPayloadSlot(t *testing.T) {
	mod := lowerForTest(t, resultParamPropagationSrc)

	for _, fn := range []string{"m1", "m2", "m3"} {
		if v := publishedPayload(t, mod, fn); v == NoVal {
			t.Errorf("`%s` publishes NOTHING into its result param: a named option result "+
				"constructed in place must be published as `ok(payload)` at exit. The "+
				"`?=` seed cancelled the shadow slot for the whole body, so the ok path "+
				"had nothing to publish (pre-fix: ok([]) / nil, silently).\n%s", fn, mod.String())
		}
	}

	// The two container cases must publish the SAME slot the ok path mutates.
	// A published-but-orphan payload would pass the check above while the push
	// still went somewhere else.
	for _, fn := range []string{"m1", "m2"} {
		v := publishedPayload(t, mod, fn)
		if v == NoVal {
			continue // already reported above
		}
		if !pushedInto(mod, fn, v) {
			t.Errorf("`%s` publishes %d but never pushes into it: the ok path mutates a "+
				"DIFFERENT slot than the one wrapped as ok at exit.\n%s", fn, v, mod.String())
		}
	}
}

// The negative half of the same predicate: a function whose body never builds a
// payload must not publish one either. Without this, "always publishes
// something" would pass the test above while changing the meaning of every
// ordinary result param.
func TestNoPublishWithoutInPlaceConstruction(t *testing.T) {
	mod := lowerForTest(t, `f = () (r ?i64) {
}
print(f())
`)
	if v := publishedPayload(t, mod, "f"); v != NoVal {
		t.Fatalf("`f` publishes payload %d although its body never assigns the result: "+
			"the publish machinery must be driven by the in-place construction, not run "+
			"unconditionally.\n%s", v, mod.String())
	}
}
