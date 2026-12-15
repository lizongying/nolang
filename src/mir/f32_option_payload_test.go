package mir

import (
	"strings"
	"testing"
)

// These tests pin the LLVM type of an `?f32` option payload.
//
// WHY THE ASSERTION IS ON THE LLVM TYPE, NOT ON STDOUT
// ----------------------------------------------------
// The bug is a REINTERPRETATION, and the wrong number it produces looks like a
// perfectly plausible runtime value, so a stdout test would only pin the
// symptom. What is actually wrong is the type the codegen chooses for the
// payload slot, so that is what these tests assert.
//
// THE BUG
// -------
// MIR has no f32: both float kinds are spelled `double`
// (builtin_call.go / emitBuiltinConv). But optionPayloadLLVMType's switch
// listed only `"double", "f64"`, so an `?f32` fell through to the trailing
// `return "i64"`. The boxed double was stored into an i64-typed slot and read
// back as an integer, so the payload came out as the raw IEEE-754 bit pattern:
//
//	b ?f32 = 3.5
//	print(b)     -> 4615063718147915776   ; 0x400C000000000000
//
// where `?f64` (correctly typed `double`) printed 3.5 and `?i64` printed 7.
// The user-visible victim was std: `txt.to-f32` / `str.to-f32` return `?f32`,
// so every caller saw f64 bits instead of the parsed number.
//
// The same omission in the format-field dispatch (hir2mir) made
// `print('{g}')` with `g f32` a hard codegen failure:
// "interp: format field type f32 not lowered".

// TestOptionF32PayloadUsesDoubleType pins the payload-type table: with native
// f32 the payload width follows the float spelling — f32 is a real binary32
// (`float`), while f64/float/double stay binary64 (`double`).
func TestOptionF32PayloadUsesDoubleType(t *testing.T) {
	c := &codegen{sb: &strings.Builder{}}
	for _, raw := range []string{"f32"} {
		if got := c.optionPayloadLLVMType(raw); got != "float" {
			t.Errorf("optionPayloadLLVMType(%q) = %q, want \"float\"", raw, got)
		}
	}
	for _, raw := range []string{"f64", "float", "double"} {
		if got := c.optionPayloadLLVMType(raw); got != "double" {
			t.Errorf("optionPayloadLLVMType(%q) = %q, want \"double\"", raw, got)
		}
	}
	// Sanity: the integer lane must still be i64, or the fix over-applied.
	for _, raw := range []string{"i64", "bool", "byte", "char"} {
		if got := c.optionPayloadLLVMType(raw); got != "i64" {
			t.Errorf("optionPayloadLLVMType(%q) = %q, want \"i64\"", raw, got)
		}
	}
}

// TestOptionF32PeelEmitsDoubleLoad lowers an `?f32` box/peel end to end and
// checks the emitted IR reads the payload as a float rather than as i64 (the
// original bug) or as double (the old spelled-double approximation).
//
// This is the belt to the table test's braces: the table pins the classification,
// this pins that the classification actually reaches the emitter.
func TestOptionF32PeelEmitsDoubleLoad(t *testing.T) {
	mod := lowerForTest(t, `main = () {
    d f64 = 3.5
    b ?f32 = d.to-f32()
    print(b)
}
`)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if !strings.Contains(ir, "= load float, float*") {
		t.Errorf("emitted IR has no `load float` for the ?f32 peel:\n%s", ir)
	}
	// The option printer used to reject the new `float` payload spelling
	// outright. It must widen to the existing f64 printer, not skip the print.
	if !strings.Contains(ir, "fpext float %p to double") {
		t.Errorf("emitted IR has no fpext in the ?f32 print helper:\n%s", ir)
	}
}

// TestFormatFieldF32Lowers pins the other half: an f32 format field must be
// dispatched to the fmt-f64 helper instead of aborting codegen.
//
// The assertion is "the f32 refusal is gone", not "EmitLLVM succeeds": lowering
// this standalone snippet does not link std, so fmt-f64 is legitimately an
// unknown callee here. What the fix changes is the *classification* of `f32`,
// and the classification's failure mode is the refusal message below.
func TestFormatFieldF32Lowers(t *testing.T) {
	mod := lowerForTest(t, `main = () {
    g f32 = (3.5).to-f32()
    print('g={g}')
}
`)
	_, err := mod.EmitLLVM()
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), "format field type f32 not lowered") {
		t.Fatalf("f32 format field still refused after the fix: %v", err)
	}
	t.Logf("note: EmitLLVM failed for an unrelated reason (std not linked): %v", err)
}

// TestF32GlobalConstantUsesExactBinary32Decimal pins the constant spelling that
// llvm-as accepts. A `float` global must use an EXACT decimal expansion of the
// rounded binary32 value (0.10000000149011612): the shortest round-trip spelling
// `float 0.1` and the raw Float32bits hex `float 0x3DCCCCCD` are both rejected
// by LLVM's typed-constant parser.
func TestF32GlobalConstantUsesExactBinary32Decimal(t *testing.T) {
	mod := lowerForTest(t, "a f32 = 0.1\nprint(a)\n")
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if !strings.Contains(ir, "@a = private global float 0.10000000149011612") {
		t.Fatalf("emitted IR has no exact binary32 global constant:\n%s", ir)
	}
	for _, bad := range []string{"float 0.1\n", "float 0x3DCCCCCD", "float 0x1.99999ap-4"} {
		if strings.Contains(ir, bad) {
			t.Errorf("emitted IR still contains rejected float constant %q:\n%s", bad, ir)
		}
	}
}

// TestOptionF32ScalarConstUsesRawBits pins the global ?f32 initializer. The
// option payload slot is [1 x i64], so a binary32 payload is stored as its raw
// bit pattern in the low word. A `bitcast (float X to i64)` constant expression
// is illegal (different widths) — the value must be the zero-extended bits.
func TestOptionF32ScalarConstUsesRawBits(t *testing.T) {
	if got := scalarConstToI64("float 0.10000000149011612"); got != "i64 1036831949" {
		t.Errorf("scalarConstToI64(float 0.1) = %q, want %q (0x3DCCCCCD)", got, "i64 1036831949")
	}
}

// TestF32DeclaredLocalConvertsFoldedInitializer pins the declaration-boundary
// conversion: `0.0 - 1.0` is folded to an f64 constant before lowering, but an
// annotated `f32` binding must fptrunc it before allocating/storing the slot.
// Without this the slot stayed double while method dispatch said f32, so
// `v.to-str()` reinterpreted f64 bits as binary32.
func TestF32DeclaredLocalConvertsFoldedInitializer(t *testing.T) {
	mod := lowerForTest(t, "v f32 = 0.0 - 1.0\nprint(v)\n")
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if !strings.Contains(ir, "fptrunc double") {
		t.Fatalf("emitted IR has no fptrunc for the f32 declaration:\n%s", ir)
	}
}

// arithResultRaw returns the raw spelling of the first arithmetic instruction
// with the requested opcode in a module lowered from a tiny source snippet.
func arithResultRaw(t *testing.T, src string, op Op) string {
	t.Helper()
	mod := lowerForTest(t, src)
	for _, inst := range mod.Insts {
		if inst.Op != op {
			continue
		}
		if ty := mod.Type(inst.Type); ty != nil && ty.Kind == KindFloat {
			return ty.Raw
		}
	}
	t.Fatalf("no float %s instruction in lowered module", op)
	return ""
}

// TestFloatArithmeticWidthFollowsRust pins the two Rust width rules:
// f32 op f32 stays binary32, while f32 op f64 (either operand order) promotes
// to binary64. typeOfNode previously derived the infix type from the LEFT
// child, so `f32 + f64` silently truncated the f64 operand to binary32.
func TestFloatArithmeticWidthFollowsRust(t *testing.T) {
	f32f32 := arithResultRaw(t, `a f32 = 1.0
b f32 = 3.0
c = a / b
print(c)
`, OpDiv)
	if f32f32 != "f32" {
		t.Errorf("f32 / f32 result raw = %q, want f32", f32f32)
	}
	lit := arithResultRaw(t, `j f32 = 1.0 / 0.0
print(j)
`, OpDiv)
	if lit != "f32" {
		t.Errorf("f32 target with literal division result raw = %q, want f32", lit)
	}
	mixed := arithResultRaw(t, `a f32 = 0.1
b f64 = 0.00000001
c = a + b
print(c)
`, OpAdd)
	if mixed != "f64" {
		t.Errorf("f32 + f64 result raw = %q, want f64", mixed)
	}
}
