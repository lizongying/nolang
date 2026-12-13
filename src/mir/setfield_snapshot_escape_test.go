package mir

import (
	"strings"
	"testing"
)

// An OpSetField that overwrites an owned-struct field snapshots the old value
// and frees it after cloning the new value's leaves. That is sound only when
// the old value cannot still be reached through ANOTHER field of the receiver.
//
// noedit's `editor` is the counter-example:
//
//	editor { current buffer  tabs []buffer }
//
// `editor.load-path` pushes `current` into `tabs` before overwriting `current`
// with a fresh buffer. The push deep-clones the buffers, so the app is correct;
// freeing the old `current` from the snapshot nevertheless corrupted a buffer
// still reachable through `tabs` and crashed test_tabs.
//
// The conservative structural guard below skips snapshot-free when the owning
// struct has a container field whose element type is the overwritten struct
// type. A container of the same type is a potential alias sink; without full
// interprocedural escape analysis, the compiler must not free the old value.
//
// The positive half is equally important: commit 7350e794 added snapshot-free
// to plug `.result = ok-result()` leaks in nodb. A receiver with no such
// container must still free the overwritten struct.
func TestSetFieldSnapshotFreeSkipsPossibleContainerEscape(t *testing.T) {
	tests := []struct {
		name       string
		holderDecl string
		wantFree   bool
	}{
		{
			name:       "container-of-field-type keeps old value alive",
			holderDecl: "holder { current inner  saved []inner }",
			wantFree:   false,
		},
		{
			name:       "no container still frees overwritten value",
			holderDecl: "holder { current inner }",
			wantFree:   true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := `
inner { name str }
` + tc.holderDecl + `
main = () {
    h holder
    fresh inner
    fresh.name = 'new'
    h.current = fresh
}
`
			ir, err := lowerSourceForTest(t, src).EmitLLVM()
			if err != nil {
				t.Fatalf("EmitLLVM failed: %v", err)
			}
			body := mainFnIR(t, ir)
			gotFree := strings.Contains(body, "call void @__nolang_drop_inner(%inner* %osv.")
			if gotFree != tc.wantFree {
				t.Errorf("snapshot-free = %v, want %v\n%s", gotFree, tc.wantFree, body)
			}
		})
	}
}
