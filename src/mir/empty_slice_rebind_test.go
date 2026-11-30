package mir

import (
	"strings"
	"testing"
)

// An empty slice rebind must inherit the existing binding's element type. If it
// defaults to []i64, a later branch can retype the binding and silently redirect
// an earlier []byte.extend call to []i64.extend; both slices share the same LLVM
// %vec representation, so the bad specialization still compiles and corrupts
// the destination bytes.
const emptySliceRebindSrc = `
; The standalone MIR fixture must register the concrete dispatch target; it does
; not load std, where []t.extend is normally monomorphized to _xbyte.extend.
_xbyte.extend = (b []byte) {}

box {
    data []byte
}

build = (flag bool) (out box) {
    inner []byte = with-cap(1)
    inner.push(7)
    frame []byte = with-cap(8)
    flag -> {
        frame.extend(inner)
    }
    flag == false -> {
        frame = []
    }
    out.data = frame
}

main = () {
    result box
    flag bool = true
    result = build(flag)
    print(result.data.len())
}
`

func TestEmptySliceRebindKeepsReceiverElementType(t *testing.T) {
	mod := lowerForTest(t, emptySliceRebindSrc)
	var f *Function
	for id := 1; id < len(mod.Funcs); id++ {
		candidate := mod.Func(FuncID(id))
		if candidate != nil && (candidate.Name == "build" || candidate.SourceName == "build") {
			f = candidate
			break
		}
	}
	if f == nil {
		for id := 1; id < len(mod.Funcs); id++ {
			if candidate := mod.Func(FuncID(id)); candidate != nil {
				t.Logf("lowered function id=%d name=%q source=%q", id, candidate.Name, candidate.SourceName)
			}
		}
		t.Fatal("build function is not resolvable")
	}
	foundExtend := false
	for _, bid := range f.Blocks {
		if block := mod.Block(bid); block != nil {
			for _, iid := range block.Insts {
				inst := mod.Inst(iid)
				if inst == nil || inst.Op != OpCall || inst.Sym != "_xbyte.extend" {
					continue
				}
				foundExtend = true
				if len(inst.Args) == 0 {
					t.Fatal("extend call has no receiver argument")
				}
				typ := mod.valueTypeOf(f, inst.Args[0])
				if typ == nil || typ.Raw != "[]byte" {
					t.Fatalf("extend receiver type = %v, want []byte", typ)
				}
			}
		}
	}
	if !foundExtend {
		t.Fatal("byte slice extend call was not preserved")
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	body := irFunc(ir, "build")
	if body == "" {
		t.Fatalf("build function missing from IR")
	}
	if strings.Contains(body, "@_xi64_extend") {
		t.Fatalf("empty [] rebind retyped an earlier []byte receiver as []i64:\n%s", body)
	}
	if !strings.Contains(body, "@_xbyte_extend") {
		t.Fatalf("earlier []byte.extend call was not preserved:\n%s", body)
	}
}
