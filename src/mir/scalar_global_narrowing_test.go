package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// Regression guard for `q byte` + `q = 65` + `q.to-i64()` reporting
// "unknown callee i64.to-i64" (found via noleetcode: a `byte` scratch buffer
// reassigned from an integer literal, then read through `.to-i64()`).
//
// THE BUG
// -------
// At SCRIPT top level a declaration-only binding (`q byte`, no initializer) was
// left unregistered as module storage unless some function referenced it. The
// later `q = 65` became the registration point instead, so `@q` was declared
// with THAT let's inferred type and value (`i64 65`) — the declared `byte` was
// lost. `q` then resolved to an i64 local and `.to-i64()` looked for the
// nonexistent method `i64.to-i64`: a whole program rejected for a legal
// narrowing re-assignment.
//
// THE FIX (two halves, both needed for this shape)
// -----------------------------------------------
//  1. A declaration-only SCALAR top-level binding is always registered as
//     module storage (`declScalar` in the top-level registration gate), so the
//     declared type is what `@q` is built from. Non-scalar declarations stay on
//     the old path: registering `b big` / `data []i64` changes how the body's own
//     `b = big{...}` lowers (tests/option-2.no compares a struct against i64).
//  2. The module write-back accepts an INTEGRAL value for an INTEGRAL global even
//     when the type raws differ: every integer occupies the same i64 MIR lane,
//     and the declared type only decides later `<x>.to-<y>` resolution. Without
//     this the store was skipped (`vt != gvt`) and the name fell through to the
//     "new binding" path.
//     Restricted to the ENTRY function: `x = 5` inside a user function is a
//     fresh local even when a same-named module global exists
//     (tests/number.no's `test-clamp` reassigns `x` while top level declares
//     `x u32 = 100`; lending the global there turns `x.clamp(1, 10)` into
//     `u32.clamp__i64`, which does not resolve).
//
// WHY THE OBSERVABLE IS THE GLOBAL SLOT AND THE CALLEE NAME
// ---------------------------------------------------------
// Both pre-fix and post-fix programs are *rejected or accepted* at compile time;
// there is no stdout to compare. The two decisions the fix makes are visible in
// MIR: is `@q` a byte global, and does the entry body move into it at all. A
// third assertion bans the specific wrong callee, so a future regression that
// rebinds the name to an i64 local fails with the user-visible message quoted.

// lowerTyped is lowerForTest on the checker-realistic path: with an HIR id map
// and the inferred-type side table the CLI also has. `q.to-i64()` cannot resolve
// without it.
func lowerTyped(t *testing.T, src string) *Module {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	pkg, idMap := parser.ASTToHIRWithMap(prog)
	if pkg == nil {
		t.Fatal("ASTToHIRWithMap returned nil")
	}
	parser.PopulateInferredTypes(pkg, idMap, nil)
	mod, _, diags := LowerHIR(pkg, nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module; diags=%v", diags)
	}
	return mod
}

// declaredGlobalRaw returns the declared type raw of module global `name`.
func declaredGlobalRaw(t *testing.T, mod *Module, name string) string {
	t.Helper()
	for i := range mod.Globals {
		if mod.Globals[i].Name != name {
			continue
		}
		if ty := mod.Type(mod.Globals[i].Type); ty != nil {
			return ty.Raw
		}
	}
	return ""
}

// callsNamed reports whether fn calls any symbol whose name ends with `suffix`.
func callsNamed(mod *Module, fn, suffix string) []string {
	fid, ok := mod.FuncByName[fn]
	if !ok {
		return nil
	}
	f := mod.Func(fid)
	if f == nil {
		return nil
	}
	var out []string
	for _, bid := range f.Blocks {
		blk := mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := mod.Inst(iid)
			if inst == nil || inst.Op != OpCall || inst.Callee != NoVal {
				continue
			}
			if strings.HasSuffix(inst.Sym, suffix) {
				out = append(out, inst.Sym)
			}
		}
	}
	return out
}

// Both spellings: a declaration-only `q byte` (noleetcode's scratch buffer) and
// `q byte = 0`. They reach the fix through different gates — only the former is
// `declOnly`, so only it needs the `declScalar` registration half — and the
// defect reproduced with both.
var scalarGlobalNarrowSrcs = map[string]string{
	"declaration-only": `q byte
q = 65
print('q={q.to-i64()}')
`,
	"with-initializer": `q byte = 0
q = 65
print('q={q.to-i64()}')
`,
}

func TestDeclaredScalarGlobalKeepsItsTypeOnReassign(t *testing.T) {
	for name, src := range scalarGlobalNarrowSrcs {
		t.Run(name, func(t *testing.T) {
			mod := lowerTyped(t, src)

			if raw := declaredGlobalRaw(t, mod, "q"); raw != "byte" {
				t.Errorf("module global `q` is declared %q, want \"byte\": the declaration "+
					"must be the registration point, so no later `q = 65` can re-declare @q "+
					"with the literal's inferred type.\n%s", raw, mod.String())
			}

			slot := globalValueID(mod, "q")
			if slot == NoVal {
				t.Fatalf("module global `q` was never registered:\n%s", mod.String())
			}
			if n := globalWriteBackMoves(mod, "main", slot); n < 1 {
				t.Errorf("`q = 65` performs %d move(s) into @q (slot %d), want >= 1: the "+
					"integral write-back must accept an i64 lane value for a byte global.\n%s",
					n, slot, mod.String())
			}

			for _, sym := range callsNamed(mod, "main", ".to-i64") {
				if sym == "i64.to-i64" {
					t.Fatalf("main calls %q: `q` was rebound to an i64 local instead of the "+
						"declared byte global, which is the exact 'unknown callee i64.to-i64' "+
						"the fix removes.\n%s", sym, mod.String())
				}
			}
		})
	}
}

// The non-vacuous control: the SAME narrowing-shape re-assignment inside a user
// function must keep a fresh local, because there the name is ambiguous and the
// current language semantics resolve it locally (tests/number.no).
func TestUserFunctionReassignKeepsFreshLocal(t *testing.T) {
	mod := lowerTyped(t, `x u32 = 100
f = () {
    x = 5
    print(x.clamp(1, 10))
}
f()
`)
	slot := globalValueID(mod, "x")
	if slot == NoVal {
		t.Fatalf("module global `x` was never registered:\n%s", mod.String())
	}
	if n := globalWriteBackMoves(mod, "f", slot); n != 0 {
		t.Fatalf("`f` performs %d move(s) into the u32 global `x`, want 0: an integral "+
			"re-assignment inside a user function stays a fresh local, otherwise "+
			"`x.clamp(1, 10)` dispatches to the unresolvable `u32.clamp__i64` "+
			"(tests/number.no).\n%s", n, mod.String())
	}
}
