package mir

import "testing"

// R1 static guarantee. The MIR duplicate-drop probe cannot be a hard gate:
// MIR ValueIDs are reusable stack slots, and its 19 corpus findings were all
// proven false by ASan. This lint works on LLVM IR instead, where by-value
// free operands are SSA values (one name = one value). These tests pin the
// soundness rules that keep it free of false positives.

// TestValidateDoubleFreeIRCatchesSamePathDoubleFree is the positive half:
// two str_free calls on the same SSA value in one block must be reported.
func TestValidateDoubleFreeIRCatchesSamePathDoubleFree(t *testing.T) {
	ir := `define void @twice() {
entry:
  %p = call i8* @malloc(i64 16)
  %s = bitcast i8* %p to %str-long
  call void @str_free(%str-long %s)
  call void @str_free(%str-long %s)
  ret void
}`
	errs := ValidateDoubleFreeIR(ir)
	if len(errs) != 1 {
		t.Fatalf("want 1 double-free, got %d: %v", len(errs), errs)
	}
}

// TestValidateDoubleFreeIRAllowsMutuallyExclusiveBranches: the diamond
// shape. Both arms dispose of %s, but no single path disposes twice -- this
// is the legitimate "one drop per path" shape that checkDropCount already
// accepts and that a naive instruction-count check would reject.
func TestValidateDoubleFreeIRAllowsMutuallyExclusiveBranches(t *testing.T) {
	ir := `define void @diamond(i1 %c) {
entry:
  %s = bitcast i8* %p to %str-long
  br i1 %c, label %then, label %else
then:
  call void @str_free(%str-long %s)
  br label %merge
else:
  call void @str_free(%str-long %s)
  br label %merge
merge:
  ret void
}`
	if errs := ValidateDoubleFreeIR(ir); len(errs) != 0 {
		t.Fatalf("mutually exclusive frees must stay clean, got %v", errs)
	}
}

// TestValidateDoubleFreeIRCatchesDropAtMergeAfterBothArms: both arms free
// and the merge frees again -> must-freed at merge = {s}, real double-free.
func TestValidateDoubleFreeIRCatchesDropAtMergeAfterBothArms(t *testing.T) {
	ir := `define void @both(i1 %c) {
entry:
  %s = bitcast i8* %p to %str-long
  br i1 %c, label %then, label %else
then:
  call void @str_free(%str-long %s)
  br label %merge
else:
  call void @str_free(%str-long %s)
  br label %merge
merge:
  call void @str_free(%str-long %s)
  ret void
}`
	if errs := ValidateDoubleFreeIR(ir); len(errs) != 1 {
		t.Fatalf("want 1 double-free at merge, got %d: %v", len(errs), errs)
	}
}

// TestValidateDoubleFreeIRIgnoresByRefAllocas is the critical non-vacuity
// control: __nolang_opt_drop_str_long(%option* %v.s) twice is NOT a double
// free -- the alloca slot is rewritten between calls (B1's 19 FPs). Same for
// an operand that was itself produced by alloca.
func TestValidateDoubleFreeIRIgnoresByRefAllocas(t *testing.T) {
	ir := `define void @slots() {
entry:
  %v.s = alloca %option_i64
  call void @__nolang_opt_drop_str_long(%option_i64* %v.s)
  call void @__nolang_opt_drop_str_long(%option_i64* %v.s)
  %raw = alloca i8*
  call void @nolang_free(ptr %raw)
  call void @nolang_free(ptr %raw)
  ret void
}`
	if errs := ValidateDoubleFreeIR(ir); len(errs) != 0 {
		t.Fatalf("by-ref alloca slots must stay clean, got %v", errs)
	}
}

// TestValidateDoubleFreeIRScopesNamesToDefines: the same SSA name in two
// defines is unrelated. A lint carrying state across the define boundary
// would report a false positive here.
func TestValidateDoubleFreeIRScopesNamesToDefines(t *testing.T) {
	ir := `define void @f1() {
entry:
  %s = bitcast i8* %p to %str-long
  call void @str_free(%str-long %s)
  ret void
}

define void @f2() {
entry:
  %s = bitcast i8* %q to %str-long
  call void @str_free(%str-long %s)
  ret void
}`
	if errs := ValidateDoubleFreeIR(ir); len(errs) != 0 {
		t.Fatalf("per-define SSA names must stay clean, got %v", errs)
	}
}

// TestValidateDoubleFreeIRLoopHeaderConservative: a value freed inside a
// loop body is freed once per iteration on distinct heap objects; treating
// the back edge as a regular predecessor would flag it. Loop headers start
// with an empty must-freed set.
func TestValidateDoubleFreeIRLoopHeaderConservative(t *testing.T) {
	ir := `define void @loop(i1 %c) {
entry:
  br label %head
head:
  %s = bitcast i8* %p to %str-long
  call void @str_free(%str-long %s)
  %more = icmp eq i1 %c, true
  br i1 %more, label %head, label %done
done:
  ret void
}`
	if errs := ValidateDoubleFreeIR(ir); len(errs) != 0 {
		t.Fatalf("loop-header frees must stay clean, got %v", errs)
	}
}

// TestValidateDoubleFreeIRIgnoresNonFreeCalls: a lint matching every call
// whose argument repeats would drown in noise.
func TestValidateDoubleFreeIRIgnoresNonFreeCalls(t *testing.T) {
	ir := `define void @user() {
entry:
  %s = bitcast i8* %p to %str-long
  call void @print_str(%str-long %s)
  call void @print_str(%str-long %s)
  ret void
}`
	if errs := ValidateDoubleFreeIR(ir); len(errs) != 0 {
		t.Fatalf("non-free calls must stay clean, got %v", errs)
	}
}
