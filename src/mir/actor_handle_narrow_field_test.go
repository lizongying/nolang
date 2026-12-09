package mir

import "testing"

// `%actor-handle` is the ONE struct that keeps a compact layout:
// `{ i64, i32, i32, i32, i32 }` = 24 bytes (id, pid, gen, node, tmo).
// Every other user struct has its narrow fields widened to i64, so the generic
// "derive the load width from the destination slot" rule is correct for them
// and wrong for the handle only.
//
// Before actorHandleFieldLoadType existed, `h.tmo` (field 4, offset 20) was read
// with `load i64`, which reaches 4 bytes past the end of the 24-byte struct and
// folds the neighbouring memory into the high half of the value. Measured on
// tests/actor-ac.no: 17179874184 instead of 5000 = `(4 << 32) + 5000`. Under
// `opt -O2` it sometimes looked correct because the neighbour happened to be
// zero, which is exactly why this hid for so long behind a "flaky" label.
func TestActorHandleNarrowFieldLoadType(t *testing.T) {
	cases := []struct {
		name       string
		structLT   string
		field      string
		in         string
		wantLT     string
		wantNarrow bool
	}{
		// id is the only i64 member; loading it as i32 would truncate the id.
		{"id-stays-i64", "%actor-handle", "id", "i64", "i64", false},
		{"pid-is-i32", "%actor-handle", "pid", "i64", "i32", true},
		{"gen-is-i32", "%actor-handle", "gen", "i64", "i32", true},
		{"node-is-i32", "%actor-handle", "node", "i64", "i32", true},
		{"tmo-is-i32", "%actor-handle", "tmo", "i64", "i32", true},
		// A non-handle struct must be untouched, even with a colliding field name:
		// user structs store their narrow fields widened, so i64 is correct there.
		{"other-struct-tmo", "%cfg", "tmo", "i64", "i64", false},
		// Unknown field: leave the caller's width alone (emitGetField reports the
		// missing field itself, with a much better message).
		{"unknown-field", "%actor-handle", "nope", "i64", "i64", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotLT, gotNarrow := actorHandleFieldLoadType(c.structLT, c.field, c.in)
			if gotLT != c.wantLT || gotNarrow != c.wantNarrow {
				t.Fatalf("actorHandleFieldLoadType(%q, %q, %q) = (%q, %v), want (%q, %v)",
					c.structLT, c.field, c.in, gotLT, gotNarrow, c.wantLT, c.wantNarrow)
			}
		})
	}
}
