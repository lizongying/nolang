package mir

import (
	"strings"

	"github.com/lizongying/nolang/builtin"
)

// This file bridges the builtin signature table (src/builtin) into MIR.
//
// Why it is needed: a Nolang call may target a builtin (print, sqrt, with-len,
// str.to-bytes, ...) that has NO KFuncDef in the HIR package. Lowering used to
// treat every unknown callee as a void call, which meant
//
//	x []byte = with-len(32)
//
// produced no destination value, so `x` was never bound in l.locals and EVERY
// later read of `x` cascaded into an "unresolved identifier" lowering gap. On
// the corpus that single mistake accounted for the overwhelming majority of all
// reported gaps. Consulting the real signature table fixes the whole class.
//
// Dependency direction: builtin imports only parser, so mir -> builtin adds no
// cycle and keeps mir free of build/llvm (it stays independently testable).

// lhsInferredBuiltins are builtins whose result type is NOT declared in the
// signature table because it is inferred from the assignment's left-hand side:
//
//	v []i64 = with-len(10)     -> vec with len=10, cap=10
//	s str   = with-cap(256)    -> str-long with cap=256
//
// For these the declared Return list is empty, so lowering falls back to the
// KLet's declared type (see lowerer.typeHint).
var lhsInferredBuiltins = map[string]bool{
	"with-len":         true,
	"with-cap":         true,
	"with-len-cap":     true,
	"with-bound":       true,
	"recv":             true,
	"send":             true,
	"try-recv":         true,
	"recv-timeout":     true,
	"vec.with-len":     true,
	"vec.with-cap":     true,
	"vec.with-len-cap": true,
	// new: `txt.new(cs)` / `str.new(cs)` — same empty-Return + LHS-inferred
	// contract as with-len. Registered under the BARE name "new"; module-qualified
	// callees (`txt.new`, `str.new`) are matched by bareCalleeName in
	// builtinResultOf below.
	"new": true,
}

// builtinResult describes what a builtin call produces.
type builtinResult struct {
	Known       bool   // the callee is a builtin at all
	Raw         string // nolang type string of the result; "" when void
	LHSInferred bool   // result type comes from the assignment LHS
}

// lookupBuiltin resolves a callee name against the builtin table.
//
// Naming in the table is inconsistent by historical accident: methods are
// registered both qualified ("str.eq") and bare ("len", with a ReceiverType).
// Lowering always builds the qualified form (`recvType.method`), so we try the
// exact name first and then fall back to the bare method name.
//
// The second return, exact, reports whether the match used the fully-qualified
// name. A fallback match (`fs.read-dir` -> bare `read-dir`) must NOT shadow a
// real Nolang function that happens to share the bare name: `fs.read-dir` is a
// module function, while the global builtin `read-dir` is a different thing.
// emitCall consults exact to prefer a real function over a fallback-shadowed
// builtin (see codegen.go emitCall).
func lookupBuiltin(callee string) (*builtin.BuiltinMethod, bool, bool) {
	if callee == "" {
		return nil, false, false
	}
	if bm := builtin.FindBuiltinMethod(callee); bm != nil {
		return bm, true, true
	}
	if i := strings.LastIndex(callee, "."); i >= 0 && i+1 < len(callee) {
		if bm := builtin.FindBuiltinMethod(callee[i+1:]); bm != nil {
			return bm, false, true
		}
	}
	return nil, false, false
}

// isVecPushSym reports whether sym names the vector push builtin.
//
// Lowering canonicalizes slice method calls to the element-generic `[]t.push`
// symbol (see canonSliceRecv), while older AST/MIR inputs may still carry
// `vec.push` or the bare `push`. Consumers that need to recognize a push must
// use this helper instead of hard-coding one spelling: the old `vec.push`-only
// check silently stopped matching after generic slice builtins were added.
func isVecPushSym(sym string) bool {
	switch sym {
	case "[]t.push", "vec.push", "push":
		return true
	}
	bm, _, ok := lookupBuiltin(sym)
	return ok && bm.ForwardFunc == "vec-push"
}

// builtinResultTypes returns the nolang type string of EVERY declared result of
// a builtin, in declaration order.
//
// Multi-result builtins are far from exotic: `stat-size` yields (i64, bool),
// `readlink` yields (str, bool), `mkstemp` yields (str, fd). Lowering only the
// first (as builtinResultOf does) silently drops the second — `path, ok =
// fs.readlink(p)` would leave `ok` reading an uninitialized slot. It also
// starves the C-call emitter of the result count it needs to know how many
// destinations to fill.
func builtinResultTypes(callee string) []string {
	bm, _, ok := lookupBuiltin(callee)
	if !ok || len(bm.Return) == 0 {
		return nil
	}
	var out []string
	for _, r := range bm.Return {
		if r == nil {
			continue
		}
		raw := r.String()
		if raw == "" {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// variadicPlaceholderBuiltins lists the builtins whose registry `Params` is a
// PLACEHOLDER rather than a real signature (see builtin/fmt.go):
//
//	print / eprint   — variadic: any number of values, separated by spaces
//	printf / sprintf / eprintf — removed; kept only so the symbol resolves
//
// `format` is NOT here: it genuinely takes exactly one str template.
//
// 🔴 Why a name list rather than a flag: BuiltinMethod has no "variadic" field,
// and the placeholder is documented only in the fmt registrations. A future
// variadic builtin must be added here; the symptom of forgetting is a silent
// value coercion at the call site (an option argument losing its nil branch).
var variadicPlaceholderBuiltins = map[string]bool{
	"print":   true,
	"eprint":  true,
	"printf":  true,
	"sprintf": true,
	"eprintf": true,
}

// builtinParamTypes returns the nolang type string of a GLOBAL builtin's
// declared parameters, in declaration order.
//
// 🔴 Why this exists: a pure builtin (`#{buildin}`) has NO HIR body, so it is
// absent from `l.funcNames` and `paramRawTypesOfCallee` finds nothing for it.
// The builtin registry is then the ONLY place its parameter types are declared
// (`os.arg` → `(idx i64)`). Without them the expected type at an argument
// position was UNKNOWN, and the enclosing statement's hint leaked in instead
// (see lowerCallArgsWith): `x ?str = os.arg(i + 1)` handed the `?str` hint to
// the `i + 1` argument, the infix lowered as a string concatenation, and
// codegen emitted `add %str-long <i64>, <i64>` — LLVM rejects it ("'%lv.29'
// defined with type 'i64' but expected '%str-long'"). The same leak made the
// plain `x str = os.arg(i + 1)` silently drop the option's nil branch.
//
// Method builtins qualify too: prepend the receiver's raw type so the list
// lines up with lowerCallArgsWith's argv layout (argv[0] is the receiver,
// whether it was prepended explicitly or came from the HIR's `self` arg).
// Without this, a builtin method with no HIR body (e.g. `str.byte`) leaves the
// argument position without an expected type, and the enclosing statement's
// hint leaks in: `cbv = s.byte(a + i)` inferred `a + i` as `?byte`, so a byte
// range check (>255) turned every index >= 256 into nil — the 4+ entry index
// bug in nogit. Generic receivers ([]t / [n]t / chan) have no concrete raw
// name here, so they stay unknown rather than seeding a bogus hint.
//
// The resolution deliberately reuses `lookupBuiltin`, i.e. the SAME table the
// call is dispatched with: if the callee has no HIR definition, the call WILL
// be lowered by that builtin's emitter, so the builtin's declared parameter
// types are by construction the right expected types at the argument positions.
//
// 🔴 EXCEPTION — the fmt family. `print` / `eprint` are VARIADIC and
// `printf` / `sprintf` / `eprintf` are removed-but-still-resolvable, so their
// registry `Params` is a PLACEHOLDER (`[str]`) that describes neither the
// accepted count nor the accepted types (builtin/fmt.go says so explicitly).
// Feeding it into the per-argument expected-type hint coerces every argument
// against `str`, which silently changed observable behaviour: with
// `print(a.at(5))` the `?i64` argument was lowered against a declared `str`
// hint and the nil branch was lost, printing `0` instead of `nil`
// (tests/arr-at1.no, tests/arr-c2.no). Variadic builtins must therefore be
// skipped — see variadicPlaceholderBuiltins.
func builtinParamTypes(callee string) []string {
	if variadicPlaceholderBuiltins[bareCalleeName(callee)] {
		return nil
	}
	bm, _, ok := lookupBuiltin(callee)
	if !ok {
		return nil
	}
	var out []string
	if bm.ReceiverType != builtin.ReceiverGlobal {
		switch bm.ReceiverType {
		case builtin.ReceiverVec, builtin.ReceiverArr, builtin.ReceiverChan:
			return nil // generic/indirect receiver: no concrete raw type
		}
		recv := bm.ReceiverType.String()
		if recv == "" || recv == "unknown" {
			return nil
		}
		out = append(out, recv)
	}
	for _, p := range bm.Params {
		if p == nil {
			continue
		}
		raw := p.String()
		if raw == "" {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// builtinResultOf reports what a call to `callee` yields.
func builtinResultOf(callee string) builtinResult {
	bm, _, ok := lookupBuiltin(callee)
	if !ok {
		return builtinResult{}
	}
	if len(bm.Return) > 0 && bm.Return[0] != nil {
		if raw := bm.Return[0].String(); raw != "" && raw != "void" {
			return builtinResult{Known: true, Raw: raw}
		}
	}
	if lhsInferredBuiltins[bareCalleeName(callee)] {
		return builtinResult{Known: true, LHSInferred: true}
	}
	return builtinResult{Known: true} // known builtin, void result
}

// scalarMethodResult returns the nolang type string of the result of a known
// scalar-type method whose definition lives in a std module that may not have
// been loaded into the HIR package. This mirrors the checker's special-case
// table (checker.go inferExprType: isValidationIntType → to-str/to-i64/...).
//
// Without this, when a scalar method like `i64.to-str()` is called but the
// defining module (e.g. number.no) was not auto-loaded, resultTypeOfCallee
// returns voidType and the call is mis-lowered as a void statement — the
// silent-undef bug #85.
//
// The table is intentionally narrow: only methods that (a) are defined in
// std modules loaded on-demand and (b) have a fixed, type-known result.
// Methods routed through the builtin table (bool.to-str, str.to-bool, ...)
// are already handled by builtinResultOf and need not appear here.
func scalarMethodResult(callee string) string {
	dot := strings.LastIndex(callee, ".")
	if dot < 0 {
		return ""
	}
	recv := callee[:dot]
	method := callee[dot+1:]
	if !isScalarNolangType(recv) {
		return ""
	}
	switch method {
	case "to-str":
		return "str"
	case "to-i64":
		return "i64"
	case "to-u64":
		return "u64"
	case "to-bool":
		return "bool"
	case "to-f64":
		return "f64"
	case "to-f32":
		return "f32"
	}
	return ""
}

// isScalarNolangType reports whether raw is a scalar nolang type that has
// std-defined methods (to-str, to-i64, ...).
func isScalarNolangType(raw string) bool {
	switch raw {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128",
		"byte", "char", "int", "uint",
		"f32", "f64":
		return true
	}
	return false
}

// bareConvertResult returns the result type of a module-qualified bare numeric
// conversion helper such as `number.i64-to-str` or `math.i64-to-str`. These
// are compiler-supplied builtins that return str but are NOT registered as HIR
// functions, and scalarMethodResult (which only recognizes the dot-method form
// `i64.to-str`) does not match the dash form `i64-to-str`. Without this
// fallback, resultTypeOfCallee mis-lowers the call as void, dropping the result
// slot, and codegen's i64-to-str inline emit then fails with "no result slot"
// (the bug that blocked nonpm's semver.to-string and the std i64.to-str method
// body when invoked through the bare helper). The helper name is the segment
// after the final dot, so `number.i64-to-str` and `math.i64-to-str` both
// reduce to the bare `i64-to-str`.
func bareConvertResult(callee string) string {
	i := strings.LastIndex(callee, ".")
	base := callee
	if i >= 0 {
		base = callee[i+1:]
	}
	switch base {
	case "i64-to-str", "i128-to-str", "u128-to-str":
		return "str"
	}
	return ""
}
