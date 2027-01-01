package mir

import (
	"strings"
	"testing"
)

const cstructValidSource = `#{cstruct, size=12, align=4}
cs-sample {
    a u32 #{offset=0}
    b u32 #{offset=4}
    c u8 #{offset=8}
}
s = cs-sample{ a: 1, b: 2, c: 3 }
`

// TestCStructLayoutContracts pins the compile-time size/align/offset checks
// for `#{cstruct}`. Previously hir.Package.AnnotationString ignored KIntLit
// values, so every numeric annotation was silently discarded and a wrong
// layout compiled into memory corruption.
func TestCStructLayoutContracts(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr string
	}{
		{
			name: "valid",
			src:  cstructValidSource,
		},
		{
			name:    "bad size",
			src:     strings.Replace(cstructValidSource, "size=12", "size=13", 1),
			wantErr: `declared size=13 but C layout is 12 bytes`,
		},
		{
			name:    "bad align",
			src:     strings.Replace(cstructValidSource, "align=4", "align=8", 1),
			wantErr: `declared align=8 but C layout alignment is 4`,
		},
		{
			name:    "bad offset",
			src:     strings.Replace(cstructValidSource, "offset=4", "offset=5", 1),
			wantErr: `declared offset=5 but C layout offset is 4`,
		},
		{
			name:    "unknown field offset",
			src:     strings.Replace(cstructValidSource, "offset=8", "offset=80", 1),
			wantErr: `declared offset=80 but C layout offset is 8`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod := lowerSourceForTest(t, tc.src)
			_, err := mod.EmitLLVM()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("EmitLLVM: %v", err)
				}
				info := mod.CStructs["cs-sample"]
				if info == nil || info.Size != 12 || info.Align != 4 {
					t.Fatalf("CStructs[cs-sample] = %+v, want size=12 align=4", info)
				}
				if info.Offset["a"] != 0 || info.Offset["b"] != 4 || info.Offset["c"] != 8 {
					t.Fatalf("CStructs[cs-sample].Offset = %+v, want {a:0 b:4 c:8}", info.Offset)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("EmitLLVM error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

// TestCStructEmitsNarrowLLVMType ensures a `#{cstruct}` really uses C ABI
// field widths rather than Nolang's uniform i64 integer slots.
func TestCStructEmitsNarrowLLVMType(t *testing.T) {
	mod := lowerSourceForTest(t, `#{cstruct, size=8, align=4}
cs-small {
    a i32 #{offset=0}
    b u16 #{offset=4}
    c u8 #{offset=6}
    d bool #{offset=7}
}
v = cs-small{ a: 0, b: 0, c: 0, d: false }
`)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM: %v", err)
	}
	if !strings.Contains(ir, "%cs_small = type { i32, i16, i8, i8 }") {
		t.Fatalf("expected narrow C struct LLVM type in emitted IR")
	}
}

// TestValidateSignalSafeBody checks that a `fn!` callback may only reach pure
// integer/atomic code, while arbitrary Nolang calls and externs are rejected.
func TestValidateSignalSafeBody(t *testing.T) {
	mod := NewModule("signal-safe")
	b := &Builder{Mod: mod}
	allowed := b.NewFunc("safe-helper", nil, nil, false)
	unsafe := b.NewFunc("alloc-helper", nil, nil, true)
	mod.FuncByName["safe-helper"] = allowed
	mod.FuncByName["alloc-helper"] = unsafe

	build := func(sym string) *Function {
		fid := b.NewFunc("cb", nil, nil, false)
		b.CurFunc = fid
		b.CurBlock = b.NewBlock("entry")
		b.EmitVoid(OpCall, nil, sym)
		b.EmitVoid(OpReturn, nil, "")
		return mod.Func(fid)
	}
	cg := &codegen{mod: mod}
	if err := cg.validateSignalSafeBody(build("safe-helper")); err != nil {
		t.Fatalf("expected pure Nolang callee to be accepted: %v", err)
	}
	if err := cg.validateSignalSafeBody(build("alloc-helper")); err == nil {
		t.Fatal("expected extern callee to be rejected")
	}
	if err := cg.validateSignalSafeBody(build("atomic._atomic-store")); err != nil {
		t.Fatalf("expected atomic builtin to be accepted: %v", err)
	}
}
