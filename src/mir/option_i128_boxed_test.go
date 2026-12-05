package mir

import (
	"strings"
	"testing"
)

// A `?i128` / `?u128` option payload is BOXED: layout.go keeps the payload area
// to one word for anything whose alignment exceeds 8, and a 128-bit integer is
// 16-byte aligned. Everything that stores an ok payload therefore has to go
// through the layout decision, not straight to `optStoreInlinePayload`.
//
// The regression these two tests pin:
//
//	`int.div` on an i128 returned 0 (or garbage) instead of the quotient.
//	%option_i128 = type { i8, [1 x i64] }          ; boxed, 8-byte payload area
//	%oip = bitcast i8* %osl to i128*               ; <-- 16-byte store into it
//	store i128 %c48, i128* %oip                    ;     8 bytes past the slot
//
// The store clobbered the neighbouring slot AND left word 0 holding the low
// half of the value, which the read side (optPayloadAddrAs, obeying the same
// layout table) then dereferenced as a box pointer. test-std/src/int.no's
// t-div-wide / t-mod-wide cover the value; these two cover the decision itself
// so a future "inline everything" simplification fails here, in the backend,
// rather than as a silently wrong quotient.

// TestOptionI128PayloadIsBoxed pins the layout facts optStoreValuePayload is
// derived from. If a future change makes a 16-byte-aligned payload inline, this
// test must be updated TOGETHER with the alignment annotations on every payload
// load/store — writing `store i128` to an 8-aligned address without `align 8`
// assumes 16-byte alignment that the option struct does not provide.
func TestOptionI128PayloadIsBoxed(t *testing.T) {
	c := newLayoutCodegen(lowerForTest(t, layoutSrc))
	c.optPayloadInlineLimit = optionPayloadInlineLimitDefault

	lay := c.optLayoutOfElem("i128")
	if lay.PayloadLT != "i128" {
		t.Fatalf("?i128 payload LT = %q, want i128 (a 128-bit payload must keep its own LLVM width)", lay.PayloadLT)
	}
	if !lay.Boxed {
		t.Fatalf("?i128 must be boxed (align 16 > 8), got boxed=false K=%d", lay.K)
	}
	if lay.K != 1 || lay.Size != 16 || lay.SlotLT != "[1 x i64]" {
		t.Fatalf("?i128 layout = K=%d size=%d slot=%q, want K=1 size=16 slot=[1 x i64]",
			lay.K, lay.Size, lay.SlotLT)
	}
	if c.optionPayloadInline("i128") {
		t.Fatal("optionPayloadInline(i128) must be false")
	}
	// The u128 sibling shares the same LLVM width and the same decision.
	if u := c.optLayoutOfElem("u128"); !u.Boxed || u.LLVM != lay.LLVM {
		t.Fatalf("?u128 = {boxed=%v LLVM=%q}, want the same layout as ?i128 (%q)", u.Boxed, u.LLVM, lay.LLVM)
	}
	// Narrow scalars stay inline, so the box decision is not a blanket change.
	if !c.optionPayloadInline("i64") {
		t.Fatal("optionPayloadInline(i64) must stay true")
	}
}

// TestOptionStoreValuePayloadBoxesI128 drives the emitter entry point every ok
// payload producer uses and asserts on the IR it writes: a box allocation plus
// a word-0 pointer store, and NO `store i128` into the payload area.
func TestOptionStoreValuePayloadBoxesI128(t *testing.T) {
	c := newLayoutCodegen(lowerForTest(t, layoutSrc))
	c.sb = &strings.Builder{}
	c.optPayloadInlineLimit = optionPayloadInlineLimitDefault

	c.optStoreValuePayload("%oslot", "i128", "i128", "%v")
	ir := c.sb.String()

	if !strings.Contains(ir, "@nolang_rc_alloc(i64 16)") {
		t.Errorf("boxed ?i128 payload must allocate a 16-byte box, got IR:\n%s", ir)
	}
	// No 16-byte-typed view of the payload area may appear. The spill's own
	// `alloca i128` is correctly aligned and is NOT such a view: it is reached
	// as `i128* %osv`, never through a bitcast of the payload address.
	if strings.Contains(ir, "to i128*") {
		t.Errorf("?i128 payload must NOT be stored inline (payload area is 8 bytes), got IR:\n%s", ir)
	}
	if !strings.Contains(ir, "call void @llvm.memcpy") {
		t.Errorf("boxed payload must be copied into the box, got IR:\n%s", ir)
	}
	if !strings.Contains(ir, "store i64 %obn") || !strings.Contains(ir, "bitcast i8*") {
		t.Errorf("boxed payload must record its pointer in word 0, got IR:\n%s", ir)
	}

	// The inline counterpart must keep emitting a plain typed store, so the two
	// storage classes stay distinguishable.
	c.sb = &strings.Builder{}
	c.optStoreValuePayload("%oslot", "i64", "i64", "%v64")
	ir64 := c.sb.String()
	if strings.Contains(ir64, "nolang_rc_alloc") {
		t.Errorf("?i64 payload must stay inline, got IR:\n%s", ir64)
	}
	if !strings.Contains(ir64, "store i64 %v64, i64*") {
		t.Errorf("?i64 inline payload must be a typed store, got IR:\n%s", ir64)
	}
}
