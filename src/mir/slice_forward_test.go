package mir

import "testing"

// TestSliceIsForward pins the predicate that decides whether a slice may be a
// zero-copy VIEW (aliasing the receiver buffer) instead of taking the copy
// path. R14 (a(3..1]) regressed because the old predicate ignored an exclusive
// left bound and compared against hi+1, classifying a REVERSE range as forward.
// A reverse range can never be a view: codegen's view path ignores revCmp and
// hands out srcBase + lo*stride with cap=0, so reading the "second" element
// walks off the end of the source buffer.
func TestSliceIsForward(t *testing.T) {
	cases := []struct {
		name                                        string
		haveStart, haveEnd, haveLo, haveHi, leftInc bool
		loLit, hiLit                                int64
		want                                        bool
	}{
		// No bounds at all: a[..] is lo=0, hi=len — always forward.
		{"open-both a[..]", false, false, false, false, true, 0, 0, true},
		// Explicit forward ranges, both inclusivity combinations.
		{"forward-incl a[1..3]", true, true, true, true, true, 1, 3, true},
		{"forward-excl a[1..3)", true, true, true, true, true, 1, 3, true},
		{"left-excl forward a(1..3]", true, true, true, true, false, 1, 3, true},
		// Explicit reverse ranges must NEVER be views.
		{"reverse-incl a[3..1]", true, true, true, true, true, 3, 1, false},
		{"reverse-excl a[3..1)", true, true, true, true, true, 3, 1, false},
		// R14: exclusive left (lo = 3+1 = 4), inclusive right (hi = 1).
		{"R14 a(3..1]", true, true, true, true, false, 3, 1, false},
		// Same trap with lo == hi+1 after the exclusive-left adjustment:
		// comparing against hiEff=hi+1 would wrongly call this forward.
		{"left-excl a(2..2] is reverse", true, true, true, true, false, 2, 2, false},
		// Dynamic bounds cannot prove direction: stay conservative.
		{"dynamic start a[i..3]", true, true, false, true, true, 0, 3, false},
		{"dynamic end a[1..i]", true, true, true, false, true, 1, 0, false},
		{"open end a[1..]", true, false, true, false, true, 1, 0, false},
		// Open start with a literal end: a[..n] is lo=0..n.
		{"open-start a[..3]", false, true, false, true, true, 0, 3, true},
		{"open-start negative a[..-1]", false, true, false, true, true, 0, -1, false},
		{"open-start dynamic a[..i]", false, true, false, false, true, 0, 0, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sliceIsForward(tc.haveStart, tc.haveEnd, tc.haveLo, tc.haveHi,
				tc.leftInc, tc.loLit, tc.hiLit)
			if got != tc.want {
				t.Fatalf("sliceIsForward(%+v) = %v, want %v", tc, got, tc.want)
			}
		})
	}
}
