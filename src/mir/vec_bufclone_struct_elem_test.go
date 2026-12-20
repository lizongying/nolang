package mir

import (
	"strings"
	"testing"
)

// vecBufClone is the cap-preserving slice copy used when an owned `%vec` leaf
// is stored into a struct field. It must still deep-clone STRUCT elements that
// own heap leaves: a flat memcpy leaves each copied element's str/%vec fields
// aliasing the source's blocks, so freeing either side pulls them out from
// under the other. This regressed on v0.4.83 when owned-leaf field stores
// switched from vecDeepClone (which handles vecElemStructKey) to vecBufClone;
// nodb's parser (`sql-parser.tokens []token`) then double-freed on drop.
func TestVecBufCloneClonesOwnedStructElements(t *testing.T) {
	const src = `
item {
    text str
}
holder {
    items []item
}
make-holder = (items []item) (out holder) {
    out = holder{ items: items }
}
items []item = []
items.push(item{ text: 'hello' })
h = make-holder(items)
print(h.items.len())
`
	m := lowerForTest(t, src)
	ir, err := m.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	// Find the bufclone helper emitted for `[]item` and assert its per-element
	// loop calls the pointer-ABI struct clone.
	needle := "define %vec @__nolang_vec_bufclone_"
	idx := strings.Index(ir, needle)
	if idx < 0 {
		t.Fatal("no vec_bufclone helper emitted for owned field store")
	}
	end := strings.Index(ir[idx:], "\n}\n")
	if end < 0 {
		t.Fatal("vec_bufclone helper has no terminator")
	}
	body := ir[idx : idx+end]
	if !strings.Contains(body, "@__nolang_struct_clone_item") {
		t.Fatalf("vec_bufclone for []item does not deep-clone struct elements:\n%s", body)
	}
}
