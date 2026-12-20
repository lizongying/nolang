package mir

import (
	"strings"
	"testing"
)

// The DOWNSTREAM-release shape (NOLANG_FIX_BORROW_LIFETIME widened
// 2026-12-20): the retained field read and its owner's drop share one block,
// but the borrow's release sits in a SUCCESSOR — the match arms that consume
// the read. insertDrops places the owner's destructor drop at the end of the
// retain's block, so the deep free ran at rc==2, the rc>1 gate skipped element
// destruction, and the later release left the buffer at rc==1 with no owner.
// Measured on tests/mem-safety/vec-field-store-own.no test 2
// (`f = o.items[1]` where `o` dies at scope end): the cloned vec AND its
// element strs leaked every run (LSan 120 B / 6 objects), and the same shape
// use-after-freed on official v0.4.84 (rc_retain on a freed buffer).
//
// The fix demotes the read site: the getfield becomes an owned deep copy, so
// the owner's drop sees rc==1 and destroys its own, and the release points
// lower as deep drops of the private copy.
const demoteDownstreamReleaseSrc = `
inner { text str }
outer { items []inner }

main = () {
    local []inner = []
    i <- [0..2): {
        e inner
        e.text = 'x'
        local.push(e)
    }
    o outer
    o.items = local
    f = o.items[1]: {
        ok -> it

        -> _
    }
    _ = f.text
}
`

func TestDemoteDownstreamRelease(t *testing.T) {
	mod := lowerForTest(t, demoteDownstreamReleaseSrc)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatal("main not found")
	}
	f := mod.Func(fid)

	// The field read must be demoted to an owned copy.
	demotedVals := map[ValueID]bool{}
	demoted := 0
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpGetField {
				continue
			}
			if inst.DemotedBorrow {
				demoted++
				demotedVals[inst.Dst] = true
			}
		}
	}
	if demoted == 0 {
		t.Fatalf("no getfield was demoted; the owner's drop would run under a live borrow and leak:\n%s", mod.DumpAnnotated())
	}

	// EVERY release of a demoted value must be marked (lowered as a deep drop
	// of the private copy) — including the ones in blocks other than the one
	// that justified the demotion.
	retains, releases, shallowReleases := 0, 0, 0
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || len(inst.Args) == 0 || !demotedVals[inst.Args[0]] {
				continue
			}
			switch inst.Op {
			case OpRetain:
				retains++
				if !inst.DemotedBorrow {
					t.Errorf("retain of demoted value %d is still active", inst.Args[0])
				}
			case OpRelease:
				releases++
				if inst.DemotedBorrow {
					continue
				}
				shallowReleases++
				t.Errorf("release of demoted value %d in block %d is still shallow", inst.Args[0], bid)
			}
		}
	}
	if retains == 0 || releases == 0 {
		t.Fatalf("demoted borrow must keep its retain/release pair (marked): retains=%d releases=%d", retains, releases)
	}

	// Codegen: the read deep-clones (a private copy, not an alias) and the
	// disposal is the struct-aware deep free. Helper names carry type ids, so
	// assert on the stable prefixes.
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM: %v", err)
	}
	if !strings.Contains(ir, "__nolang_vec_clone_") {
		t.Error("demoted getfield did not emit a deep vec clone")
	}
	if !strings.Contains(ir, "__nolang_vec_free_") {
		t.Error("demoted release did not emit a deep vec free")
	}
}
