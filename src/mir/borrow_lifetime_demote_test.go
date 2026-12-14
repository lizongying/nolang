package mir

import (
	"strings"
	"testing"
)

// demoteOutlivingBorrowReleases must fire on the exact shape that broke the
// borrow-release / deep-free contract: a retained field read whose owner is
// dropped before the release. Before the fix the owner's deep free saw rc>1
// and skipped element destruction, while the final shallow release freed only
// the outer buffer (measured: 685 KB / 5000 nodb queries).
const borrowLifetimeDemoteSrc = `
token_token {
    text str
}

token_tokenizer {
    tokens []token_token
}

make-tokenizer = () (z token_tokenizer) {
    t = token_token{ text: 'x' }
    z.tokens.push(t)
}

main = () {
    i <- [0..2): {
        lexed = make-tokenizer()
        borrowed = lexed.tokens
    }
}
`

func TestDemoteBorrowThatOutlivesOwner(t *testing.T) {
	mod := lowerForTest(t, borrowLifetimeDemoteSrc)
	fid, ok := mod.FuncByName["main"]
	if !ok {
		t.Fatal("main not found")
	}
	f := mod.Func(fid)

	demoted := 0
	borrowedVals := map[ValueID]bool{}
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst != nil && inst.Op == OpGetField && inst.DemotedBorrow {
				demoted++
				borrowedVals[inst.Dst] = true
			}
		}
	}
	if demoted == 0 {
		t.Fatalf("no getfield was demoted; the contract gap would still leak:\n%s", mod.DumpAnnotated())
	}

	// The retained reference must be suppressed (otherwise the deep copy is
	// pinned), and its paired release must lower as a deep drop.
	retains, releases := 0, 0
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || len(inst.Args) == 0 || !borrowedVals[inst.Args[0]] {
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
				if !inst.DemotedBorrow {
					t.Errorf("release of demoted value %d did not become a deep drop", inst.Args[0])
				}
			}
		}
	}
	if retains == 0 || releases == 0 {
		t.Fatalf("demoted borrow must still have its retain/release pair marked: retains=%d releases=%d", retains, releases)
	}

	// Codegen must clone on the read (not alias) and use the struct-aware vec
	// deep free on the disposal. Helper names are type-id based, so assert on
	// the stable prefix shared by both helpers.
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
