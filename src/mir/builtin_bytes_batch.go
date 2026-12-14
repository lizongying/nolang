package mir

// builtin_bytes_batch.go — the memcpy-level byte primitives (P4-2).
//
// WHY
// ---
// The P4 benchmark (bench/actor/BENCHMARK-actor.md) measured a payload
// round-trip at 22.7 ns/byte ≈ 44 MB/s, and attributed roughly 60% of the cost
// to two Nolang-source loops that copy ONE BYTE PER ITERATION:
//
//	[]byte.to-str     -> cs.push(.[i] & 0xff) for i in [0, n)   then str.from-chars
//	str.slice-bytes   -> buf[i] = .byte(start + i) for i in [0, n)
//
// Both are pure data movement. Neither has per-element semantics: a byte is a
// byte, and `[]byte.to-str` already declares "1:1 copy, never fails". The loop
// body only adds a bounds check, a method call and an option peel per byte.
//
// So the work belongs in the compiler, exactly like str.bytes: one allocation
// plus one @llvm.memcpy. The std surface keeps its shape (same names, same
// option results), and the only thing that changes is that the payload is no
// longer touched byte-by-byte.
//
// THE TWO PRIMITIVES
// ------------------
//	"str-from-bytes-copy"  str.from-bytes(bs []byte) (s str)
//	    PUBLIC safe constructor: alloc(len) + memcpy, len = cap = n.
//	    Contrast "str-from-bytes" (_from-bytes), which TAKES OVER the caller's
//	    buffer with no copy and is module-internal for exactly that reason.
//
//	"str-slice-bytes"      s._slice-bytes-raw(start, end) (buf []byte)
//	    PRIVATE raw slicer: alloc(n) + memcpy. The caller (str.slice-bytes)
//	    clamps [start, end) and rejects the empty range before calling, so this
//	    emitter never has to widen a signed/unsigned boundary or invent a nil.
//	    n == 0 would allocate and copy nothing, which is correct but pointless;
//	    the std wrapper never calls it that way.
//
// LAYOUT DISCIPLINE
// -----------------
// Nothing here spells a %str-long or %vec field width. strLenI64 / vecLenI64
// own the u32/i64 header widening, dataPtrOf / strLongFromParts / vecFromParts
// own the field offsets. Same rule as builtin_str_bytes.go, for the same
// reason: this file must not become a second source of truth for the header.

import (
	"fmt"

	"github.com/lizongying/nolang/i18n"
)

// emitBuiltinStrFromBytesCopy lowers "str-from-bytes-copy".
// inst.Args[0] is the []byte source; the result (inst.Dst) is a fresh %str-long
// that OWNS its buffer.
func (c *codegen) emitBuiltinStrFromBytesCopy(inst *Inst) error {
	const ff = "str-from-bytes-copy"
	if len(inst.Args) < 1 {
		return i18n.Errorf("btb1a1aa", "builtin %s: missing source slice", ff)
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("btb1a1ab", "builtin %s: no result slot", ff)
	}
	if dstLT != "%str-long" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: result must be str, got %s", ff, dstLT)
	}
	vt, vv := c.loadVal(inst.Args[0])
	if vt != "%vec" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: expected []byte argument, got %s", ff, vt)
	}
	n := c.vecLenI64(vv)
	data := c.treg("bbs")
	fmt.Fprintf(c.sb, "  %s = extractvalue %%vec %s, 2\n", data, vv)

	// An empty string is spelled `data == NULL, cap == 0` by convention, and
	// @str_free deliberately skips cap==0 (it is also how borrowed views are
	// encoded). Calling @nolang_rc_alloc(0) here used to allocate a 16-byte
	// header that nobody could ever free: the descriptor had cap==0, so the
	// matching @str_free no-oped (measured: 80 KB / 5000 `''.to-upper()`).
	// Branch on n instead: malloc+memcpy only for non-empty input, null for
	// the empty case.
	lCopy := c.label("bbs.copy")
	lEmpty := c.label("bbs.empty")
	lDone := c.label("bbs.done")
	nonEmpty := c.treg("bbs.ne")
	fmt.Fprintf(c.sb, "  %s = icmp ne i64 %s, 0\n", nonEmpty, n)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", nonEmpty, lCopy, lEmpty)
	fmt.Fprintf(c.sb, "%s:\n", lCopy)
	buf := c.treg("bbb")
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, n)
	c.decl("declare void @llvm.memcpy.p0i8.p0i8.i64(i8*, i8*, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", buf, data, n)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)
	fmt.Fprintf(c.sb, "%s:\n", lEmpty)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)
	fmt.Fprintf(c.sb, "%s:\n", lDone)
	ptr := c.treg("bbs.ptr")
	fmt.Fprintf(c.sb, "  %s = phi i8* [ %s, %%%s ], [ null, %%%s ]\n", ptr, buf, lCopy, lEmpty)

	s := c.strLongFromParts(n, n, ptr)
	fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", s, dstSlot)
	return nil
}

// emitBuiltinStrSliceBytes lowers "str-slice-bytes".
// inst.Args[0] is the str receiver, Args[1] the start offset, Args[2] the end
// offset (exclusive). Both bounds are already clamped by str.slice-bytes, and
// start < end is guaranteed, so `end - start` is a positive length.
func (c *codegen) emitBuiltinStrSliceBytes(inst *Inst) error {
	const ff = "str-slice-bytes"
	if len(inst.Args) < 3 {
		return i18n.Errorf("btb1a1ac", "builtin %s: missing receiver or range", ff)
	}
	if inst.Dst <= NoVal {
		return nil
	}
	rt, _ := c.ptype(inst.Args[0])
	if rt != "%str-long" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: unsupported receiver type %s", ff, rt)
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("btb1a1ad", "builtin %s: no result slot", ff)
	}
	if dstLT != "%vec" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: result must be []byte, got %s", ff, dstLT)
	}
	dataPtr := c.dataPtrOf(inst.Args[0])
	if dataPtr == "" {
		return i18n.Errorf("btb1a1ae", "builtin %s: receiver has no slot", ff)
	}

	start := c.i64Operand(inst.Args[1], ff)
	end := c.i64Operand(inst.Args[2], ff)
	if start == "" || end == "" {
		return i18n.Errorf("btb1a1af", "builtin %s: range operands must be i64", ff)
	}

	n := c.treg("bsn")
	fmt.Fprintf(c.sb, "  %s = sub i64 %s, %s\n", n, end, start)
	src := c.treg("bsp")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", src, dataPtr, start)
	buf := c.treg("bsb")
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, n)
	c.decl("declare void @llvm.memcpy.p0i8.p0i8.i64(i8*, i8*, i64, i1)")
	// memcpy, not memmove: the destination is always a fresh allocation, so it
	// cannot overlap the source.
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", buf, src, n)

	// len = cap = n: the result owns a buffer of exactly the copied length.
	v := c.vecFromParts(n, n, buf)
	fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", v, dstSlot)
	return nil
}

// i64Operand loads a builtin argument and coerces it to i64, returning "" when
// the coercion is impossible (so the caller can report a precise gap instead of
// emitting a store into the wrong type).
func (c *codegen) i64Operand(id ValueID, ff string) string {
	t, v := c.loadVal(id)
	if t == "i64" {
		return v
	}
	if v == "" {
		return ""
	}
	return c.coerce(t, v, "i64")
}
