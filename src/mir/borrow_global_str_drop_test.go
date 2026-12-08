package mir

import (
	"fmt"
	"testing"
)

// A borrow call into a heap-owning GLOBAL slot (`C-OLD = f(h)` where C-OLD is a
// module-level str and f has a named result) must not leave a second owning
// temporary that gets dropped. Before the fix lowering produced:
//
//	%8(C-OLD) = call f(%7)   ; BorrowOutSlots — callee writes @C-OLD directly
//	%9 = move %8 <-          ; read-as-move of the borrowed slot
//	drop(%9)                 ; frees @C-OLD's payload -> next borrow double-frees
//
// Three calls in a loop made tests/no-diff.no abort (pointer freed twice).
const borrowGlobalStrSrc = `G []str = with-len(1)
G[0] = 'hello'
C-OLD = 'old'
f = (h i64) (s str) {
    s = G[h]: {
        ok -> it

        -> ''
    }
}
b = (h i64) {
    C-OLD = f(h)
}
b(0)
`

func TestBorrowGlobalStrNoExtraDrop(t *testing.T) {
	mod, _, diags := LowerHIR(parseHIR(t, borrowGlobalStrSrc), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil: %v", diags)
	}
	var fn *Function
	for i := range mod.Funcs {
		if mod.Funcs[i].Name == "b" {
			fn = &mod.Funcs[i]
			break
		}
	}
	if fn == nil {
		t.Fatalf("no function b in MIR:\n%s", mod.String())
	}
	// Find the borrow call and any read-as-move of its result slot.
	var slot ValueID = NoVal
	for _, bid := range fn.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst.Op == OpCall && inst.BorrowOutSlots && len(inst.Results) > 0 {
				slot = inst.Results[0]
			}
		}
	}
	if slot == NoVal {
		t.Fatalf("no borrow call found in b:\n%s", mod.String())
	}
	// `z = f()` lowering normally emits a read of the result slot as a
	// one-arg OpMove (`%9 = move %8 <-`) into a fresh value. When the call was
	// a BORROW, that fresh value is a second owner of the borrowed slot's
	// payload and gets a drop — the double free. Assert no such move exists.
	for _, bid := range fn.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst.Op != OpMove || inst.Dst <= NoVal || len(inst.Args) < 1 {
				continue
			}
			if inst.Args[0] == slot {
				t.Fatalf("read-as-move of borrowed slot %d found: %s\n%s", slot, fmt.Sprint(inst.Dst), mod.String())
			}
		}
	}
}
