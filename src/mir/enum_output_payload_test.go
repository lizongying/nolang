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
				if isVecPushSym(inst.Sym) {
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
	if storesVecThroughEnumPayload(body) {
		return
	}
	if !strings.Contains(body, "@nolang_rc_alloc") {
		t.Fatalf("emitted function contains no vector growth path\n%s", body)
	}
	t.Fatalf("payload mutation did not publish the vector descriptor through tagged-enum storage\n%s", body)
}

// storesVecThroughEnumPayload follows the address chain used by vec.push back
// to a tagged-enum slot. A payload may be a nested struct, so the chain can be
// either:
//
//	enum slot -> byte displacement -> %vec*
//	enum slot -> byte displacement -> payload struct -> field -> %vec*
//
// A load from an enum payload is deliberately not enough: emitEnumField emits
// one for the by-value extraction, which writes only to a temporary alloca.
func storesVecThroughEnumPayload(body string) bool {
	enumBytes := map[string]bool{}
	payloadStructs := map[string]bool{}
	vecSlots := map[string]bool{}
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if m := regexp.MustCompile(`^(%\S+) = bitcast %tenum_[^\s*]+\* (%\S+) to i8\*$`).FindStringSubmatch(line); m != nil {
			enumBytes[m[1]] = true
			continue
		}
		if m := regexp.MustCompile(`^(%\S+) = getelementptr inbounds i8, i8\* (%\S+), i64 \d+$`).FindStringSubmatch(line); m != nil && enumBytes[m[2]] {
			enumBytes[m[1]] = true
			continue
		}
		if m := regexp.MustCompile(`^(%\S+) = bitcast i8\* (%\S+) to %vec\*$`).FindStringSubmatch(line); m != nil && enumBytes[m[2]] {
			vecSlots[m[1]] = true
			continue
		}
		if m := regexp.MustCompile(`^(%\S+) = bitcast i8\* (%\S+) to %[^\s*]+\*$`).FindStringSubmatch(line); m != nil && enumBytes[m[2]] {
			payloadStructs[m[1]] = true
			continue
		}
		if m := regexp.MustCompile(`^(%\S+) = getelementptr inbounds %[^\s,]+, %[^\s*]+\* (%\S+), i32 0, i32 \d+$`).FindStringSubmatch(line); m != nil && payloadStructs[m[2]] {
			vecSlots[m[1]] = true
			continue
		}
		if m := regexp.MustCompile(`^store %vec %[^,]+, %vec\* (%\S+)$`).FindStringSubmatch(line); m != nil && vecSlots[m[1]] {
			return true
		}
	}
	return false
}
