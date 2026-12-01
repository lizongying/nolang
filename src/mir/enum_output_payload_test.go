package mir

import (
	"regexp"
	"strings"
	"testing"
)

// A named output may be assigned a tagged-enum variant and then mutated through
// a payload field. The field read lowers to OpEnumField, but a mutating builtin
// such as vec.push must receive the address of the enum's real payload storage,
// not the temporary alloca produced by the by-value extraction.
func TestEnumOutputPayloadMutationUsesEnumStorage(t *testing.T) {
	mod, _, diags := LowerHIR(parseHIR(t, `cell {
    rowid i64
    data []byte
}

cell-result {
    valid(v cell),
    invalid,
}

make-cell = (rowid i64) (out cell-result) {
    out = valid(cell{
        rowid: rowid
        data: []
    })
    out.data.push(0x41)
}

main = () {
    result = make-cell(42)
}
`), nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module: %v", diags)
	}
	if len(diags) != 0 {
		t.Fatalf("unexpected lowering diagnostics: %v\n%s", diags, mod.String())
	}
	fid, ok := mod.FuncByName["make-cell"]
	if !ok {
		t.Fatalf("make-cell not found in lowered module\n%s", mod.String())
	}
	var enumFields, pushCalls int
	for _, bid := range mod.Func(fid).Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpEnumField:
				enumFields++
			case OpCall:
				if inst.Sym == "vec.push" {
					pushCalls++
				}
			}
		}
	}
	if enumFields == 0 || pushCalls == 0 {
		t.Fatalf("enum payload mutation lost during lowering: enum fields=%d vec.push calls=%d\n%s",
			enumFields, pushCalls, mod.DumpAnnotated())
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.String())
	}
	body := definedBody(t, ir, "make_cell")
	// Follow the exact address chain used by vec.push: enum slot -> payload byte
	// displacement -> %vec field. A load from an enum payload is not enough;
	// emitEnumField itself emits one for the by-value extraction.
	enumPtrs := regexp.MustCompile(`(?m)^\s*(%\S+) = bitcast %tenum_cell_result\* (%\S+) to i8\*$`).FindAllStringSubmatch(body, -1)
	for _, enumPtr := range enumPtrs {
		geps := regexp.MustCompile(`(?m)^\s*(%\S+) = getelementptr inbounds i8, i8\* `+regexp.QuoteMeta(enumPtr[1])+`, i64 \d+$`).FindAllStringSubmatch(body, -1)
		for _, gep := range geps {
			vecPtrs := regexp.MustCompile(`(?m)^\s*(%\S+) = bitcast i8\* `+regexp.QuoteMeta(gep[1])+` to %vec\*$`).FindAllStringSubmatch(body, -1)
			for _, vecPtr := range vecPtrs {
				store := regexp.MustCompile(`(?m)^\s*store %vec %[^,]+, %vec\* ` + regexp.QuoteMeta(vecPtr[1]) + `$`)
				if store.MatchString(body) {
					return
				}
			}
		}
	}
	if !strings.Contains(body, "vec.push") && !strings.Contains(body, "@nolang_rc_alloc") {
		t.Fatalf("emitted function contains no vector growth path\n%s", body)
	}
	t.Fatalf("payload mutation did not publish the vector descriptor through tagged-enum storage\n%s", body)
}
