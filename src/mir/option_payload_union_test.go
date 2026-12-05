package mir

import (
	"strings"
	"testing"
)

// The union alias `int` is a type NAME, not a struct; `bigint.bigint` merely
// ends with the same four letters. Resolving a bare name by "any tail that
// happens to match" therefore turned `?int`'s payload into the 32-byte
// `%bigint_bigint` aggregate while the value stored into it was an i64:
//
//	%lv.2686 = load i64, i64* %v0.s
//	%dz.2687 = icmp eq %bigint_bigint %lv.2686, 0    ; LLVM: %lv is i64
//
// which made test-std/src/int.no fail to link. The rule is the one
// Module.StructKeyOf already uses: dropping a module prefix means removing
// "<module>.", so the remainder must end at a '.' boundary.
func TestStructLLVMTypeSuffixStopsAtNameBoundary(t *testing.T) {
	mod := lowerForTest(t, `main = () { print(1) }`)
	mod.StructFields["bigint.bigint"] = []FieldInfo{{Name: "sign", TypeRaw: "i64"}}
	mod.StructFields["os.utsname"] = []FieldInfo{{Name: "sysname", TypeRaw: "str"}}
	mod.StructFields["fs.file-opts"] = []FieldInfo{{Name: "mode", TypeRaw: "i64"}}
	c := &codegen{mod: mod, sb: &strings.Builder{}}

	// Exact key still resolves.
	if got := c.structLLVMType("bigint.bigint"); got != "%bigint_bigint" {
		t.Errorf("structLLVMType(%q) = %q, want the exact-key match", "bigint.bigint", got)
	}
	// A bare name across a '.' boundary still resolves (the reason the suffix
	// scan exists: std structs are registered module-qualified).
	for raw, want := range map[string]string{
		"utsname":   "%os_utsname",
		"file-opts": "%fs_file_opts",
	} {
		if got := c.structLLVMType(raw); got != want {
			t.Errorf("structLLVMType(%q) = %q, want %q", raw, got, want)
		}
	}
	// A coincidental tail is NOT a match: "int" must not become "bigint.bigint".
	if got := c.structLLVMType("int"); got != "" {
		t.Errorf("structLLVMType(%q) = %q, want no match: `bigint.bigint` merely "+
			"ENDS with \"int\", it is not the type `int`", "int", got)
	}
	// ... so an option over it keeps the integer lane instead of an aggregate
	// payload that the stored i64 can never fill.
	if got := c.optionPayloadLLVMType("int"); got != "i64" {
		t.Errorf("optionPayloadLLVMType(%q) = %q, want \"i64\"", "int", got)
	}
}

// TestStructKeyOfMatchesSuffixNames pins the sibling resolver so the two
// functions cannot drift: StructKeyOf is the boundary-aware form this fix
// brought structLLVMType in line with.
func TestStructKeyOfMatchesSuffixNames(t *testing.T) {
	mod := lowerForTest(t, `main = () { print(1) }`)
	mod.StructFields["bigint.bigint"] = []FieldInfo{{Name: "sign", TypeRaw: "i64"}}
	mod.StructFields["os.utsname"] = []FieldInfo{{Name: "sysname", TypeRaw: "str"}}
	if got := mod.StructKeyOf("utsname"); got != "os.utsname" {
		t.Errorf("StructKeyOf(%q) = %q, want %q", "utsname", got, "os.utsname")
	}
	if got := mod.StructKeyOf("int"); got != "" {
		t.Errorf("StructKeyOf(%q) = %q, want no match", "int", got)
	}
}
