package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/hir"
)

const optionArithMatchSrc = `calc = (a i64, b i64) (out i64) {
    delta = a + b
    out = delta: {
        ok -> it
        -> 0
    }
}

holder {
    pos i64
}

holder.advance = (n i64) {
    delta = self.pos + n
    self.pos = delta: {
        ok -> it
        ->
    }
}

result = calc(2, 3)
state = holder {
    pos: 1
}
state.advance(4)
`

func TestOptionArithmeticTemporaryValueMatchKeepsSuccessTag(t *testing.T) {
	mod, diags := lowerSrcWithDiags(t, optionArithMatchSrc)
	if len(diags) != 0 {
		t.Fatalf("unexpected lowering diagnostics: %v", diags)
	}
	ll, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}

	for _, sym := range []string{"@calc", "@holder_advance"} {
		t.Run(sym, func(t *testing.T) {
			fn := extractDefineBlock(t, ll, sym)
			if strings.Contains(fn, "store i1 false") || strings.Contains(fn, "br i1 false") {
				t.Fatalf("%s: option match condition was folded to false before testing the arithmetic result\n---\n%s", sym, fn)
			}
			if !strings.Contains(fn, "extractvalue %option") {
				t.Errorf("%s: option match does not read an option discriminant\n---\n%s", sym, fn)
			}
			if !strings.Contains(fn, "icmp eq") {
				t.Errorf("%s: option match has no discriminant comparison\n---\n%s", sym, fn)
			}
		})
	}
}

const optionArithChainedFieldMatchSrc = `payload-cell {
    rowid i64
    data []byte
}

payload-group {
    cells []payload-cell
    page-size i64
}

empty-payload-cell = () (out payload-cell) {
    out = payload-cell {
        rowid: 0
        data: []
    }
}

payload-group.calc = () (out i64) {
    current = payload-group {
        cells: .cells
        page-size: .page-size
    }
    i <- [0..current.cells.len()): {
        selected = current.cells[i]: {
            ok -> it

            -> empty-payload-cell()
        }
        required = 8 + (current.cells.len() + 1) * 2 + selected.data.len(): {
            ok -> it

            -> self.page-size
        }
        out = out + required
    }
}

current = payload-group {
    cells: [payload-cell {
        rowid: 1
        data: [1, 2, 3]
    }]
    page-size: 4096
}
result = current.calc()
`

func TestOptionArithmeticChainedFieldCallsDoNotReuseStructIt(t *testing.T) {
	pkg := parseHIR(t, optionArithChainedFieldMatchSrc)
	// The real consumer sees these structs through a merged import. Reproduce
	// that boundary after surface lowering, where the chained-field arithmetic
	// still lacks its synthetic subject and typed arm binding.
	for i := range pkg.Strings {
		switch pkg.Strings[i] {
		case "payload-cell":
			pkg.Strings[i] = "codec.payload-cell"
		case "payload-group":
			pkg.Strings[i] = "codec.payload-group"
		case "payload-group.calc":
			pkg.Strings[i] = "codec.payload-group.calc"
		case "empty-payload-cell":
			pkg.Strings[i] = "codec.empty-payload-cell"
		}
	}
	for _, id := range pkg.Top {
		n := pkg.Node(id)
		if n == nil || n.Kind != hir.KFuncDef {
			continue
		}
		name := pkg.Str(n.S)
		if name == "codec.payload-group.calc" || name == "codec.empty-payload-cell" {
			pkg.Owners[id] = "codec"
			pkg.FuncOwners[name] = "codec"
		}
	}
	mod, _, diags := LowerHIR(pkg, nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil: %v", diags)
	}
	if len(diags) != 0 {
		t.Fatalf("unexpected lowering diagnostics: %v", diags)
	}
	ll, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	fn := extractDefineBlock(t, ll, "@codec_payload_group_calc")
	if !strings.Contains(fn, "add i64") {
		t.Fatalf("chained field lengths did not lower to integer arithmetic.\n---\n%s", fn)
	}
}
