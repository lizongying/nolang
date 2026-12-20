package mir

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// These tests pin the ownership of a `?str` MATCH SCRUTINEE whose arms read it
// in two different ways: ok/err PEEL the payload (`ok(x)`), while a bare nil
// arm binds the WHOLE option (`let it = matched`).
//
// The defect was a LEAK, invisible to stdout gates: the whole-option binding
// lowered to an option->option OpMove; moveTransfersOwnership read it as an
// ownership transfer and suppressed the scrutinee's drop on EVERY path,
// including the ok path that only peeled it. Measured on v0.4.81:
//
//	fs.get-line() 4112 B/call, dynamic `?str` match 26 B/call.
//
// The fix keeps the scrutinee's drop and suppresses only the whole-option
// alias copy's drop. checkMoves must not reject that intentional drop, and
// checkDropCount must not demand a drop for the alias copy.

// lowerForTestWithReport is lowerForTest plus the Analyze report, which is the
// only way to assert the ownership passes did not reject their own drop.
func lowerForTestWithReport(t *testing.T, src string) (*Module, *Report) {
	t.Helper()
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	pkg := parser.ASTToHIR(prog)
	if pkg == nil {
		t.Fatal("ASTToHIR returned nil")
	}
	mod, rep, diags := LowerHIR(pkg, nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module; diags=%v", diags)
	}
	return mod, rep
}

const strOptionPeelSrc = `main = () {
    v ?str = 'hello'
    v: {
        nil -> { _ = 0 }
        err -> { _ = 0 }
        ok(x) -> { _ = x }
    }
}
`

func TestStrOptionPeelKeepsScrutineeDrop(t *testing.T) {
	mod, rep := lowerForTestWithReport(t, strOptionPeelSrc)
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("ownership analysis rejected the option peel shape: %v\n%s",
			rep.Diagnostics, mod.String())
	}
	if len(mod.peelSourceDrops) == 0 || len(mod.peelAliasSuppressed) == 0 {
		t.Fatalf("test did not exercise the whole-option alias shape: "+
			"peelSourceDrops=%v peelAliasSuppressed=%v\n%s",
			mod.peelSourceDrops, mod.peelAliasSuppressed, mod.String())
	}
	if n := optionTypedDrops(t, mod, "main"); n < 1 {
		t.Fatalf("no option-typed value is dropped: the whole-option binding "+
			"suppressed the scrutinee's drop, leaking its payload on the ok path.\n%s",
			mod.String())
	}
}

// Smoke test for a peeled option assigned directly to a result parameter.
// The real double-free regression is pinned end-to-end by tests/option-2.no's
// json.pool.parse-str (`trace/BPT trap` at `prop: ok` when a result parameter
// was treated as a nil-arm alias); this unit test only checks that the
// shape analyzes cleanly.
func TestPeeledOptionMoveToResultParamIsNotAlias(t *testing.T) {
	mod, rep := lowerForTestWithReport(t, `make = () (out ?i64) {
    #{overflow=wrap}
    out = 1 + 1: {
        ok -> it

        -> 0
    }
}
v = make()
v: {
    nil -> { _ = 0 }
    err -> { _ = 0 }
    ok(x) -> { _ = x }
}
`)
	fid, ok := mod.FuncByName["make"]
	if !ok {
		t.Fatalf("function make not found:\n%s", mod.String())
	}
	f := mod.Func(fid)
	params := map[ValueID]bool{}
	for _, p := range f.ResultParams {
		params[p] = true
	}
	found := false
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || !isTransferringMove(inst) || len(inst.Args) == 0 {
				continue
			}
			dst := moveDst(inst)
			if !params[dst] {
				continue
			}
			st := mod.valueTypeOf(f, inst.Args[0])
			dt := mod.valueTypeOf(f, dst)
			if st == nil || dt == nil || st.Kind != KindOption || dt.Kind != KindOption {
				continue
			}
			found = true
			if mod.peelAliasSuppressed[dst] {
				t.Fatalf("result parameter %d treated as a peeled-option alias; "+
					"the source's drop would be kept and the payload double-freed.\n%s",
					dst, mod.String())
			}
		}
	}
	if !found {
		t.Fatalf("test did not exercise an option move into a result parameter:\n%s", mod.String())
	}
	for _, d := range rep.Diagnostics {
		if d.Kind == "use-after-move" || d.Kind == "missing-drop" {
			t.Fatalf("result-parameter move regressed: %v\n%s", d, mod.String())
		}
	}
}
