package mir

import (
	"regexp"
	"strings"
	"testing"
)

// arrayToSliceStructField pins the [N]T -> []T coercion on the STRUCT-FIELD
// store path (codegen.emitSetField).
//
// The shape: a fixed-array value assigned to a slice-typed field. The field's
// DECLARED type is `%vec` and every slice is the same 24-byte {len,cap,data}
// header, so the assignment type-checks in the frontend; the damage was in
// codegen. emitSetField re-derives the store type from the field DECLARATION
// (`declaredFieldLT`) BEFORE the array->slice coercion test, so that test kept
// looking at `fieldLT == "%vec"` and never fired: the raw array value was stored
// into a %vec slot and opt-verify aborted the build with
//
//	'%lv.x' defined with type '[2 x i64]' but expected '%vec'
//
// (reported shape: `box { buf []i64 }` + `out.buf = b` with `b [2]i64` a
// parameter). The test must therefore be on the RHS's own type (`valLT`) — this
// test asserts the coercion actually ran by requiring a %vec SSA value in the
// field's store, which is what vecFromArraySink produces.
const arrayToSliceStructFieldSrc = `
box2 {
    buf []i64
}

mk = (b [2]i64) (out box2) {
    out.buf = b
}

b [2]i64 = [1, 2]
x = mk(b)
print(x.buf.len())
`

func TestSetFieldCoercesArrayToSliceField(t *testing.T) {
	mod := lowerForTest(t, arrayToSliceStructFieldSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	// vecFromParts builds the header with insertvalue and names the result
	// %vlh<N>.<M>; the field store must consume THAT value. Under the universal
	// borrow-read tier the store goes through the cap-preserving deep clone
	// (emitOwnedLeafFieldStore -> @__nolang_vec_bufclone), so the value stored
	// is the clone result %olc<N> built FROM the coerced %vlh header — the
	// coercion itself is unchanged, which is what `%vlh` feeding the clone
	// pins either way.
	coerced := regexp.MustCompile(`store %vec (?:%vlh|%olc)[0-9.]+, %vec\* %gp\.\d+`)
	if !coerced.MatchString(ir) {
		t.Errorf("the fixed-array -> slice-field store was not coerced: expected "+
			"`store %%vec %%vlh<N>, %%vec* %%gp.<M>` (an owned heap copy from "+
			"vecFromArraySink), i.e. the array value was written into a %%vec slot and "+
			"opt-verify would abort with \"'...' defined with type '[2 x i64]' but "+
			"expected '%%vec'\"\n%s", ir)
	}
	// The array must be COPIED to the heap, not aliased: a struct field outlives
	// the frame that built it (here `out` is the caller's storage). Under the
	// universal borrow-read tier the owned copy is materialised by
	// @__nolang_vec_bufclone inside the helper (its size is computed at run
	// time), so assert on the call to the helper itself; the helper's body is
	// pinned separately by the vec_bufclone tests.
	if !strings.Contains(ir, "@__nolang_vec_bufclone_") {
		t.Errorf("the array -> slice field store did not allocate an owned buffer "+
			"(a borrow view over the caller's/stack array would dangle)\n%s", ir)
	}
}

// Same coercion on the ELEMENT-store path (codegen.emitIndexStore): assigning a
// fixed array into a `[][]i64` element went out as `store %vec <array value>`
// with no conversion and failed the verifier identically.
const arrayToSliceElemSrc = `
ss [][]i64 = [[9]]
s2 [2]i64 = [4, 5]
ss[0] = s2
print(ss[0].len())
`

func TestIndexStoreCoercesArrayToSliceElement(t *testing.T) {
	mod := lowerForTest(t, arrayToSliceElemSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if !regexp.MustCompile(`store %vec %vlh\d+\.\d+, %vec\* %ep\.\d+`).MatchString(ir) {
		t.Errorf("the fixed-array -> slice-eLEMENT store was not coerced: expected "+
			"`store %%vec %%vlh<N>, %%vec* %%ep.<M>` from vecFromArraySink\n%s", ir)
	}
}

// A module-level struct-literal binding with a SLICE field must not be folded to
// a constant: `%vec` needs a real buffer, and a successful fold dropped the
// runtime initializer statement with it, leaving `%vec zeroinitializer` — an
// EMPTY slice that also segfaults on the first element read
// (`hb { buf []i64 }` ; `b [2]i64` ; `x = hb { buf: b }` printed len 0).
//
// foldStructLitConst now refuses such a struct (structFoldHasSliceField), so the
// binding goes down the runtime path and emitSetField fills the field for real.
const structLitGlobalSliceFieldSrc = `
hb2 {
    buf []i64
}

b [2]i64 = [1, 2]
x = hb2 { buf: b }
print(x.buf.len())
`

func TestStructLitGlobalWithSliceFieldIsNotConstFolded(t *testing.T) {
	mod := lowerForTest(t, structLitGlobalSliceFieldSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if strings.Contains(ir, "%hb2 { %vec zeroinitializer }") {
		t.Errorf("a struct-literal binding with a slice field was folded into a constant "+
			"global with `%%vec zeroinitializer`: every read sees an empty slice while the "+
			"source assigned an array\n%s", ir)
	}
	if !regexp.MustCompile(`store %vec (?:%vlh|%olc)[0-9.]+, %vec\* %gp\.\d+`).MatchString(ir) {
		t.Errorf("the struct literal's slice field was never initialized at run time\n%s", ir)
	}
}

// A module-level (SCREAMING) struct-literal binding with a slice field, READ
// FROM A FUNCTION, is the third shape: the binding must be registered as module
// storage (a helper cannot see a local of the synthetic main) AND its
// initializer must still run in main, because foldStructLitConst refuses to
// spell a %vec as a constant. Registering without inlining leaves
// `@G = global %T zeroinitializer` that nobody fills; inlining without
// registering makes the helper resolve to void ("builtin str-len: missing
// receiver"). Both halves key off structLitNeedsRuntimeInit.
func TestStructLitGlobalSliceFieldReadFromFunc(t *testing.T) {
	mod := lowerForTest(t, `
hb3 {
    buf []i64
}

rdlen = () (r i64) {
    r = GB.buf.len()
}

b [2]i64 = [1, 2]
GB = hb3 { buf: b }
print(rdlen())
`)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	// The global must exist (a helper needs module storage) ...
	if !regexp.MustCompile(`@GB = private global %hb3`).MatchString(ir) {
		t.Errorf("the struct-literal binding read from a function was not registered "+
			"as module storage\n%s", ir)
	}
	// ... and it must be FILLED at run time: a `store %vec` into a GEP off @GB.
	if !regexp.MustCompile(`%gp\.\d+ = getelementptr inbounds %hb3, %hb3\* @GB, i32 0, i32 0`).MatchString(ir) {
		t.Errorf("no field store targeting @GB.buf: the literal's initializer never ran\n%s", ir)
	}
	if !regexp.MustCompile(`store %vec (?:%vlh|%olc)[0-9.]+, %vec\* %gp\.\d+`).MatchString(ir) {
		t.Errorf("the field of the registered struct global was never initialized at run time\n%s", ir)
	}
}

// Negative control: a struct literal whose fields are all constant-foldable
// (scalar + str) must STILL fold, so a helper function reading the binding sees
// the real values regardless of statement order. structFoldHasSliceField must
// not turn into "never fold a struct".
//
// The binding has to be READ FROM A FUNCTION for the fold to be on the table at
// all (a binding only main consumes is inlined as a local of the synthetic main,
// which needs no global — see the top-level `let` registration in LowerHIR).
func TestStructLitGlobalWithoutSliceFieldStillFolds(t *testing.T) {
	mod := lowerForTest(t, `
pt2 {
    n i64
    s str
}

rd = () (r i64) {
    r = G.n
}

G = pt2 { n: 7, s: 'hi' }
print(rd())
`)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if !regexp.MustCompile(`@G = private global %pt2 \{ i64 7`).MatchString(ir) {
		t.Errorf("a constant-foldable struct-literal binding stopped folding: "+
			"a helper function reading it would see zeros\n%s", ir)
	}
}
