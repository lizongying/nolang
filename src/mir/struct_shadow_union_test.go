package mir

import (
	"strings"
	"testing"
)

// A source-declared struct may reuse a builtin scalar/union type name (`num`
// is `int | float` in std/num.no). tyOf classifies that spelling as ty.Union,
// so internType used to intern it as KindInt: a struct literal then got an
// `i64` slot while emitSetField still emitted a field GEP against it, and
// LLVM rejected the module with "invalid getelementptr indices".
//
// The regression below pins both halves of the contract: the type table keeps
// the definition-site struct layout, and the emitted call passes the receiver
// as `%T*`.
func TestStructNamedNumKeepsStructLayout(t *testing.T) {
	const src = `
num {
    n i64
}

num.twice = () (r i64) {
    r = .n
}

num.set = (x i64) (self) {
    .n = x
}

double = (n i64) (r i64) {
    c = num {
        n: n
    }
    c.set(42)
    r = c.twice()
}

print(double(7).to-str())
`
	mod := lowerSourceForTest(t, src)
	tid, ok := mod.TypeMap["num"]
	if !ok {
		t.Fatal("num type was not interned")
	}
	ty := mod.Type(tid)
	if ty == nil || ty.Kind != KindStruct {
		t.Fatalf("num interned as %v, want KindStruct", ty)
	}
	if fields := mod.StructFields["num"]; len(fields) != 1 || fields[0].Name != "n" {
		t.Fatalf("unexpected num fields: %+v", fields)
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM: %v", err)
	}
	for _, want := range []string{
		"%num = type { i64 }",
		"alloca %num",
		"getelementptr inbounds %num, %num*",
		"call void @num_twice(%num*",
		"call void @num_set(",
	} {
		if !strings.Contains(ir, want) {
			t.Errorf("IR is missing %q", want)
		}
	}
	if bad := "getelementptr inbounds i64, i64*"; strings.Contains(ir, bad) {
		t.Errorf("IR still contains %q", bad)
	}
}
