package mir

import (
	"strings"
	"testing"
)

const debugRCSrc = `s str = 'a' - 'b'
print(s)
`

// TestDebugRCRuntimeIR pins the opt-in ABI. The normal runtime must stay at the
// original two-word header; NOLANG_DEBUG_RC widens it and emits the diagnostic
// helpers that record an allocation caller plus two release callers.
func TestDebugRCRuntimeIR(t *testing.T) {
	t.Setenv(nolangDebugRCEnv, "1")
	mod := lowerForTest(t, debugRCSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM: %v", err)
	}
	want := []string{
		"%nolang_hdr = type { i64, i64, i64, i64, i64, i64, i64, i64 }",
		"@nolang_debug_double_free",
		"@llvm.returnaddress(i32 0)",
		"@backtrace(ptr, i32)",
		"@backtrace_symbols_fd(ptr, i32, i32)",
		"add i64 %n, 64",
		"getelementptr inbounds i8, i8* %p, i64 -64",
	}
	for _, needle := range want {
		if !strings.Contains(ir, needle) {
			t.Errorf("debug runtime IR missing %q", needle)
		}
	}
}

func TestDebugRCRuntimeOffByDefault(t *testing.T) {
	t.Setenv(nolangDebugRCEnv, "")
	mod := lowerForTest(t, debugRCSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM: %v", err)
	}
	if !strings.Contains(ir, "%nolang_hdr = type { i64, i64 }") {
		t.Fatal("default runtime must keep the two-word header")
	}
	if strings.Contains(ir, "@nolang_debug_double_free") || strings.Contains(ir, "@backtrace(") {
		t.Fatal("default runtime must not carry debug diagnostics")
	}
	if !strings.Contains(ir, "add i64 %n, 16") {
		t.Fatal("default runtime must keep the 16-byte header allocation")
	}
}
