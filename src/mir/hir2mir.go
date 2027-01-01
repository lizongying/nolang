package mir

import (
	"fmt"
	"math"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// rebindOwnedStructFix gates the owned-struct old-value drop on reassignment
// (lowerAssignNode KIdent path). Default ON; NOLANG_FIX_REBIND_OWNED_STRUCT=0
// restores the old isOwnedLocal-only predicate for A/B measurement.
var rebindOwnedStructFix = os.Getenv("NOLANG_FIX_REBIND_OWNED_STRUCT") != "0"

// indexStoreStructDropFix gates releasing the overwritten struct element's
// owned leaves in emitIndexStore. Default ON;
// NOLANG_FIX_INDEXSTORE_STRUCT_DROP=0 restores the pre-fix behaviour for A/B.
var indexStoreStructDropFix = os.Getenv("NOLANG_FIX_INDEXSTORE_STRUCT_DROP") != "0"

// byteArrayRe matches a `[N]byte` / `[N]i8` nolang global type, used to fold
// module byte-array constants (SBOX, INV-SBOX) into compact c"..." data globals.
var byteArrayRe = regexp.MustCompile(`^\[(\d+)\](byte|i8)$`)

// formatFloat renders an f64 constant in a form LLVM's textual IR accepts.
// It uses the 16-hex-digit bit pattern (`0x3FF0000000000000`), NOT the
// shortest decimal form: `strconv.FormatFloat(0,'g',-1,64)` yields "0", and
// `double 0` is REJECTED by the LLVM parser (a decimal FP literal must
// contain '.' or an exponent). That broke every module-level float global
// (`@px2 = private global double 0` -> opt-verify failure, test-tmp-nbody).
// The hex form is always accepted and matches what instruction-level
// constants already emit (`store double 0x%016X`).
func formatFloat(f float64) string {
	return fmt.Sprintf("0x%016X", math.Float64bits(f))
}

// formatFloat32 emits an LLVM `float` constant. A decimal literal rounded to
// binary32 is accepted by llvm-as for both globals and stores; LLVM's
// hexadecimal FP literal is ALWAYS a 64-bit IEEE pattern (even for `float`),
// so a raw 8-digit Float32bits spelling is rejected. Decimal also keeps the
// constant parseable by scalarConstToI64 for ?f32 globals.
func formatFloat32(f float64) string {
	v := float64(float32(f))
	switch {
	case math.IsNaN(v):
		return "nan"
	case math.IsInf(v, 1):
		return "inf"
	case math.IsInf(v, -1):
		return "-inf"
	}
	// v is ALREADY binary32; render it with 64-bit precision in PLAIN decimal
	// (never exponent notation) so LLVM sees a real FP literal. llvm-as rejects
	// `float 0.1` (shortest round-trip), `float 1e+07` ("integer constant must
	// have integer type"), and hex Float32bits; it accepts the exact expansion
	// `float 0.10000000149011612` / `float 10000000.0`.
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Diagnostic (MIR-lowering-level) records a construct the current lowering subset
// does not yet handle. Unlike the memory Diagnostics in analysis.go, these are
// about coverage, not correctness; in the verification mode they are reported and
// the offending function falls back to the existing HIR path.
type LowerDiag struct {
	Func string
	Kind string
	Msg  string
	// ID is an optional 8-char base36 trace ID for user-facing diagnostics.
	// When set, the build layer renders a dedicated structured diagnostic
	// instead of the generic "unsupported construct in MIR backend" fallback.
	ID   string
	File string
	Line int32
	Col  int32
}

// ovfFlagMask is the union of the five `#{overflow=...}` HIR flag bits (see
// hir.FlagOverflowWrap). A node with ANY of these bits carries an explicit
// overflow annotation. lowerStmt decodes the bits with overflowModeFromFlags
// into a mode string; arithmetic Emits copy BOTH the resulting OvfAnnotated
// bool (which makes codegen skip the default option-wrapping runtime check)
// and the OvfMode string (which lets codegen pick wrap/clamp0/min/max/saturate).
// Do NOT collapse the mask to a bool here — that was the bug that made all
// five modes behave like wrap.
const ovfFlagMask = hir.FlagOverflowWrap | hir.FlagOverflowClamp0 | hir.FlagOverflowMin |
	hir.FlagOverflowMax | hir.FlagOverflowSaturate

// overflowModeFromFlags decodes the five mutually exclusive HIR overflow bits
// back into the normalized `#{overflow=...}` mode. The flags are the ONLY
// representation that survives HIR rebuild / AST disk cache (the mode string
// itself lives on parser AST nodes, which HIR regeneration reconstructs from
// flags), so this is the canonical decode point on the way to MIR.
//
// Before this existed, hir2mir OR-ed ovfFlagMask into a single bool and every
// annotated arithmetic instruction degraded to `wrap`; clamp0/min/max/
// saturate were accepted by the parser, offered by LSP quickfix and documented,
// but codegen never distinguished them.
func overflowModeFromFlags(flags uint32) string {
	switch {
	case flags&hir.FlagOverflowWrap != 0:
		return "wrap"
	case flags&hir.FlagOverflowClamp0 != 0:
		return "clamp0"
	case flags&hir.FlagOverflowMin != 0:
		return "min"
	case flags&hir.FlagOverflowMax != 0:
		return "max"
	case flags&hir.FlagOverflowSaturate != 0:
		return "saturate"
	}
	return ""
}

type loopCtx struct {
	exit   BlockID
	update BlockID
	// label 是這個循環的標籤（HIR interned string，無標籤為 hir.NoID）。
	// break/continue 帶標籤時必須跳到「最近的同名標籤循環」，而非棧頂；
	// 忽略它會讓 `break #outer` 在內層只跳內層（見 lowerStmt 的 KBreak）。
	label int32
}

// findLoopByLabel 從棧頂向下找最近一個標籤等於 label 的循環，回傳其在
// loopStack 中的下標；找不到回 -1。label == hir.NoID（無標籤 break/continue）
// 直接取棧頂——保持既有「跳最近循環」語義。
func (l *lowerer) findLoopByLabel(label int32) int {
	if label == hir.NoID {
		return len(l.loopStack) - 1
	}
	for i := len(l.loopStack) - 1; i >= 0; i-- {
		if l.loopStack[i].label == label {
			return i
		}
	}
	return -1
}

// funcNameFact is one top-level function's contribution to the three global-
// promotion scans (nameUsedInFuncBodies / nameAssignedInFuncBodies /
// nameDeclaredAsLocalInAnyFunc). Those scans used to re-walk every function's
// whole subtree for EACH top-level let — O(lets × funcs × subtree) — and
// funcDeclaresName was the single hottest Go function in the frontend on a
// 30MB-IR program. buildFuncNameFacts does the subtree walk ONCE per function;
// every query then becomes an O(1) set lookup. The predicates (kind, platform,
// owner scope, shadow rule) are copied verbatim into the facts so results are
// byte-for-byte identical — the A/B IR diff gate proves it.
type funcNameFact struct {
	id         int32
	kindOK     bool // KFuncDef or KExtern (used by used/assigned)
	isFuncDef  bool // KFuncDef only (used by declaredAsLocal)
	platformOK bool
	owner      string
	declared   map[string]bool // KParam / KResult / KIter names in subtree
	idents     map[string]bool // KIdent names in subtree
	assigned   map[string]bool // KLet names in subtree
}

type lowerer struct {
	pkg       *hir.Package
	mod       *Module
	b         *Builder
	funcNames map[string]int32 // nolang function name -> HIR node id
	// outReadCache memoises "does this callee read a result parameter before
	// assigning it" (see outReadFlags). Such a callee REQUIRES the borrow: on
	// the copy-back fallback it would read a zeroed temp and then overwrite the
	// caller's value with its no-op result, so lowering refuses to compile that
	// call site instead of emitting a silently-wrong one.
	outReadCache map[string]outReadInfo
	// layMod is a module-only codegen used purely for BYTE LAYOUT: option and
	// enum payload sizes. It exists so hir2mir asks the emitter's own layout
	// engine (layout.go) instead of re-deriving sizes — the two must agree to
	// the byte or the folded constant and the runtime store disagree.
	layMod *codegen
	// aliases maps a bare name declared with `@ <path>.<fn> <alias>` (see
	// hir.AliasDecl) to its target. Only names declared by a module in THIS
	// program are present; an alias never shadows a real definition.
	aliases map[string]aliasRef
	// hintDeclared records whether typeHint came from a DECLARATION (a typed
	// binding, a callee's parameter, a result type) rather than from inference
	// over the expression being lowered. resolveAlias needs the difference:
	// `x ?str` + `x = err('m')` (option variant) and a fresh `e = err('m')`
	// (the aliased constructor) are identical at HIR level and differ only in
	// whether the option type was DECLARED or merely inferred from the
	// argument.
	hintDeclared bool
	worklist     []string
	lowered      map[string]bool
	// cabiNames is the set of #{cabi}-exported Nolang function names. Exports
	// are extra LowerHIR roots and are pinned non-comptime-pure so a constant
	// call site can never fold away the only reference to the exported body.
	cabiNames map[string]bool
	locals    map[string]ValueID
	// elemPlaces maps a binding that ALIASES a container element instead of
	// owning a private slot: `x <- a` binds x to a[__i], and a match arm's
	// identity binding (`let it = x`) inherits the same place. A read re-reads
	// the element, a write stores into it — see elemplace.go.
	elemPlaces map[string]elemPlace
	// borrowValues records MIR values produced by a plain borrow read (an
	// element place read today; field reads can join here later). A move whose
	// SOURCE is one of these must carry Inst.Transfer = TransferAlias so the
	// ownership pass deep-copies instead of handing the container's buffer.
	borrowValues map[ValueID]bool
	// constLocals records, per function, the compile-time constant value of
	// each `let` binding whose initializer is a pure compile-time constant.
	// It feeds the implicit comptime evaluator (comptimeFold / evalConst).
	constLocals map[string]comptimeVal
	// constLocalWrites counts, per function, how many times each local name is
	// bound or assigned. A name written MORE THAN ONCE is never treated as a
	// compile-time constant: different branches can assign different values,
	// and recording only one of them lets a NON-TAKEN arm's literal leak into
	// later folds. Real bug this fixes: in
	//     x == 0 -> { e2 = -1074 } -> { e2 = x - 1075 }
	// (x == 1023, so the first arm never runs) `0 - e2` used to fold to
	// 0 - (-1074) = 1074 instead of the runtime 0 - (-52) = 52, which made
	// std f64.to-str emit garbage (den = 2^1074 instead of 2^52).
	constLocalWrites map[string]int
	// reassignedNames records, per function, every local name that is ever the
	// target of a reassignment (`x = expr` after `x` was already declared). A
	// name that is reassigned is NOT a single compile-time constant even if its
	// first `let` initializer folds: the reassignment can lower BEFORE a later
	// read in lowering order (e.g. `start = -1` followed by
	// `for { start < 0 -> start = i }`, where the loop body's first read of
	// `start` precedes its first `start = i`), so a constLocals entry would
	// leak the initializer literal into an unrelated comparison and silently
	// corrupt runtime control flow (txt.fields returned "e o e" instead of
	// "one two three"). Computed by a pre-scan of the function body before any
	// statement is lowered; names found here are never entered into constLocals.
	reassignedNames map[string]bool
	// shadowedResults records a named result parameter that the body constructs
	// in place — either `v []T = ...` (explicit payload annotation) or the plain
	// `v = ...` with a payload-typed RHS (`with-cap` / `with-len` / ...).
	// E.g. `(v ?[]i64)` followed by `v []i64 = with-cap(n)` or `v = with-cap(n)`.
	// Such a declaration is the idiomatic "construct the named result in place",
	// so it must get its OWN mutable slot (so `v.push(x)` mutates it directly)
	// and be written back to the result out-param at function exit. The value
	// is the result param's ValueID; the name's current binding (l.locals) is
	// the freshly built local to write back.
	shadowedResults map[string]ValueID
	// shadowAssigned records, per shadowed result, a bool slot that is set to
	// true on every path that actually assigns the payload. The exit writeback
	// publishes `ok(payload)` only when that slot is true, so a path that never
	// ran the assignment leaves whatever the out-param already holds (usually
	// the nil the prologue stored) instead of publishing a zero payload.
	shadowAssigned map[string]ValueID
	// constCache memoizes comptimeFold results for program nodes (env == nil).
	constCache map[int32]*comptimeVal
	// comptimePure maps a top-level function name to whether it is safe to
	// evaluate at compile time (no side effects, no loops, no impure/recursive
	// calls). Computed lazily by computeComptimePurity.
	comptimePure map[string]bool
	// localTypes records each local's DECLARED type by name, structurally. MIR
	// flattens every integer to i64 and registers u64 locals as i64, so the
	// signedness is lost from the lowered value — but it is needed to choose
	// `udiv`/`urem` over `sdiv`/`srem` for unsigned division (i64-to-str's u64
	// magnitude loop for i64.MIN). Populated from the KLet declaration's type
	// annotation; reassignments (no type) leave the earlier entry intact.
	//
	// This table is the FALLBACK, not the primary source. Value.Origin is what a
	// lowered value knows about its own provenance, and unlike a name it also
	// covers params, struct fields, map values and cross-module bindings. The
	// name table still answers the question asked BEFORE a value exists: folding
	// an unsigned literal inside a declaration's own initializer (`b byte = -1`).
	localTypes map[string]*ty.Type
	// localEnumTypes retains the source-level plain-enum type of a lowered
	// value. Plain enum values are represented as i64 in MIR, so value.Type no
	// longer identifies which enum a bare variant belongs to.
	localEnumTypes map[ValueID]string
	// movedSlots records ownership-transferred source slots. When an owned
	// value is moved (its heap ownership transferred into another slot / a
	// result param), its slot must NOT be re-dropped if that same slot is
	// later re-assigned: the original buffer already belongs to the move
	// destination, so dropping it again would double-free (trace/BPT trap).
	// See the `reassign-after-move` case in tests/mem-safety/move-eligibility-improved.no
	// and tests/mem-safety/clone-reset-is-moved.no.
	movedSlots map[ValueID]bool
	// paramVals marks the VALUE ids of the current function's INPUT params —
	// borrowed storage owned by the caller (see Module.isParamValue and the
	// insertDrops convention "input parameters are BORROWED"). A bitwise
	// setfield store of such a value SHARES the caller's buffer, so the field
	// dangles when the caller drops its argument (bufio.reader.init stored its
	// borrowed `buf []byte` into the returned reader; the caller's drop then
	// freed the buffer the reader still pointed at). cloneIfBorrowedParamSlice
	// consults this set.
	paramVals map[ValueID]bool
	curFunc   FuncID
	// curMod is the short module name owning the function currently being
	// lowered ("" for user-program code). resolveAlias needs it for the
	// self-module carve-out: io.no's own `err(...)` means io.err, not the
	// global `err` alias.
	curMod   string
	voidType TypeID
	curRecv  ValueID // current method's implicit `self` receiver value (first param)
	// synthRecv is set when the receiver passed to lowerCallArgs was
	// SYNTHESIZED (a `zero-recv` OpConst) because the call names a method
	// through a namespace/type prefix (`txt.from-str(x)`) instead of through a
	// value receiver. Such a call MUST prepend that synthesized receiver even
	// when the first HIR argument happens to be the identifier `self`: there the
	// `self` is a genuine INPUT argument (the enclosing method's own receiver),
	// not the callee's receiver. Conflating the two handed the callee the wrong
	// object — `txt.from-str(.)` inside a `str` method passed the %str-long*
	// receiver where the callee expected a %txt* and SIGSEGV'd.
	synthRecv bool
	diags     []LowerDiag
	loopStack []loopCtx // active for-loops, for break/continue targets

	// matchDepth counts how many enclosing match arms are currently being
	// lowered. A match desugars to a chain of `if`/`elif`/`else` (each arm a
	// `then`/`else` block whose FIRST statement is the synthetic `let it =
	// <matched>`). Because `it` is a single function-global slot, a NESTED
	// match's arm would rebind `it` to its own subject and clobber the outer
	// match's `it` — so a later `it.method()` inside the nested arm (or after
	// it) resolved to the wrong receiver type. Legacy preserves the outer `it`
	// across nested matches (src/build/llvm/expr.go saves/restores
	// g.varTypes["it"] around every branch; the parser's intent at
	// lowering.go:1138 is "嵌套 match 時這能保住外層的 `it`"). MIR mirrors that
	// by skipping the `it` rebind when matchDepth > 1 (i.e. the `let it` is
	// itself inside a nested match arm), so `it` keeps referring to the nearest
	// enclosing match's subject. See the `name == "it"` branch in lowerStmt and
	// the match-arm detection in lowerIf.
	matchDepth int

	// contStack is the chain of "merge"/continuation blocks for enclosing
	// control-flow constructs (if/for). When an if's merge block ends up empty
	// (the if is the LAST statement inside its enclosing block — exactly what a
	// desugared match produces: nested if/elif/else), its then/else branches
	// must redirect to the enclosing continuation instead of being orphaned and
	// terminated with `ret void` by ensureReturn (which used to drop every
	// statement after a nested match arm). See lowerIf.
	contStack []BlockID

	// contTargets maps an `if`/`for` merge/continuation block to the block it
	// must fall through to when it ends up unterminated (i.e. its enclosing
	// block's continuation). This is set by lowerIf/lowerFor for their merge
	// block and consulted by ensureReturn so that a merge which is NOT the last
	// statement of its enclosing block (e.g. a then-only `if` followed by
	// unconditional statements in a loop body — binary `pow`) branches to the
	// loop continuation, while a merge that IS the last statement of a nested
	// match arm branches to the enclosing match arm's merge instead of being
	// patched with `ret void` (which used to drop every statement after a match
	// arm). Using a deferred map (rather than redirecting immediately) avoids
	// the timing bug where post-if statements are lowered AFTER the if returns
	// and would otherwise land in the wrong block.
	contTargets map[BlockID]BlockID

	// inArmCond marks the condition position of a match arm, where a variant
	// constructor is a PATTERN (not a value being built). armEnum/armVariant
	// carry it into the arm body so field bindings can be projected onto the
	// payload (see lowerKLet).
	inArmCond     bool
	armEnum       *TaggedEnumInfo
	armVariant    *VariantInfo
	armOptionType TypeID
	// armEnumPrefer is the subject's enum type and armSubjectID the subject
	// expression, both captured while an arm condition is lowered; see lowerIf.
	armEnumPrefer string
	armSubjectID  int32
	// stmtCall is the HIR node id of the call being lowered as a DISCARDED
	// statement value (`mx(1, 2, r)` — a bare expression statement) rather than
	// in a value position (`v = mx(p, q)`, `print(mx(p, q))`). It is the only
	// way left to tell a variadic callee's two legal call shapes apart: the
	// spread parameter makes the argument count useless for deciding whether a
	// trailing identifier is a spread ELEMENT or an out-parameter ACTUAL, and
	// only the statement position can bind out-parameters (a value position
	// consumes the result through the assignment, so every argument there is a
	// spread element). Node ids start at 1 (hir.NoID == 0 resolves to no node),
	// so the zero value means "not a statement-position call". Set by lowerStmt's
	// KExprStmt case; consulted by lowerCallArgsWith and bindOutParams.
	stmtCall int32

	// callOutTargets records caller-side destination slots for a DIRECT call
	// used as the RHS of an assignment. Nolang's second parameter group is a
	// writable borrow: `z = f(...)` must lend z itself to f, not allocate a
	// temporary result slot and copy it back. Keyed by HIR call node id so
	// nested argument calls cannot consume another call's target metadata.
	// lowerCall consumes and deletes the entry when emitting the call.
	callOutTargets map[int32][]ValueID

	// localEnums records the PLAIN enums defined by the program being
	// compiled (as opposed to std's). It bounds the "resolve a bare variant
	// name globally" fallback below: std's variant tables contain very common
	// names, and matching those unconditionally turned ordinary identifiers
	// into enum constants (map tests regressed on it).
	localEnums map[string]bool

	// itSrc is the value the current match arm bound to `it` — i.e. the
	// matched subject itself. It is the projection source for a pattern's
	// field names. `it`'s own slot is shared across arms (and across matches
	// in a function) so its declared type may be a previous arm's; the SOURCE
	// value always has the right type.
	itSrc ValueID

	// armScoped is the per-arm restore stack for match-arm bindings. A
	// synthetic arm binding (`ok(v) -> ...` prepends `let v = <matched>`) is
	// scoped to its arm, but `locals` is function-global: without this, a
	// nested arm rebinding the same field name moved its payload into the
	// OUTER arm's slot, so `print(x)` after the nested match printed the inner
	// payload. lowerKLet pushes the enclosing entry the arm binding shadowed
	// and lowerIf pops + restores it when the arm body ends.
	armScoped []armScopedBind

	// armPlaces is the per-arm restore stack for element PLACES (elemplace.go).
	// An arm's synthetic `it` may alias a container element (`x <- a`); the
	// alias must die with the arm, or a later `it = v` would store into the
	// container. lowerKLet pushes, lowerIf pops when the arm body ends.
	armPlaces []armPlaceBind

	// armBoundNames records the field names the CURRENT match arm destructured
	// (`ok(v) ->` / `rect(w, h) ->`). A READ of such a name inside the arm must
	// return the arm's BINDING — which already took the payload out of the
	// enum's union — instead of re-projecting the field with a second
	// extraction. Two extractions of one owned payload means two drops of one
	// buffer (trace/BPT trap); see enumArmFieldValue. Reset per arm by lowerIf
	// (nil is a safe zero value: every lookup misses).
	armBoundNames map[string]bool

	// armPayloadNames maps destructured names in the current variant pattern to
	// payload positions. Imported matches are normalized before enum metadata is
	// merged, so their arm body may contain only `let it = matched`; the renamed
	// single-field payload (`valid(data) -> valid(payload) ->`) is otherwise
	// indistinguishable from a module namespace during receiver resolution.
	armPayloadNames map[string]int

	// armPayloadValues caches implicit imported-pattern projections for the
	// current arm. The names have no synthetic KLet binding, so repeated reads
	// must reuse one extraction instead of creating multiple owners of a payload.
	armPayloadValues map[string]ValueID

	// typeHint is the declared type of the binding currently being lowered.
	// Some builtins (with-len / with-cap / with-len-cap) declare an EMPTY
	// return list because their result type is inferred from the assignment's
	// left-hand side. Lowering consults this hint to give such a call a real
	// result type instead of treating it as void — otherwise the variable is
	// never bound and every later read of it becomes an "unresolved
	// identifier" gap. It is set for the duration of a KLet's value expression
	// and cleared immediately afterwards.
	typeHint TypeID

	// bareVariant marks the MIR values produced by a BARE option-variant
	// keyword (`ok` / `err` / `nil` / `some`) used as a PATTERN — i.e. the
	// right-hand side of a match arm (`o: { ok -> ... }`) or of an explicit
	// `o == nil` test. Such a value carries the discriminant only: its payload
	// is a zero constant (or absent, for `nil`), so it must NEVER be compared
	// field-by-field against a real option value.
	//
	// A match desugars to `subject == <variant>` in HIR, which makes the arm
	// test indistinguishable from a user-written `a == b` on two options by the
	// time it reaches MIR — this set is what keeps them apart. Consulted by
	// the KInfix lowering, which sets Inst.TagOnly on the comparison (see its
	// doc comment for why tag-only is the right reading).
	//
	// `ok(1)` / `err('msg')` are NOT bare: they build a real value and go
	// through the normal constructor path, so `a == ok(1)` compares payloads.
	bareVariant map[ValueID]bool

	// plainVariantPattern marks a bare option-variant keyword (`ok` / `err` /
	// `nil` / `some`) lowered in a NON-option context — i.e. the subject of the
	// match is a plain value, not a `?T`. Such a plain value can never match any
	// option variant arm (verified: `i: { ok -> …; -> default }` on a plain i64
	// always takes `default`), so an `==` against this pattern is a constant
	// false. The value itself is a zero constant of the subject's type, which
	// for an aggregate (struct / slice) cannot be compared with LLVM `icmp`
	// (`icmp eq %node`) — short-circuiting here avoids emitting illegal IR.
	plainVariantPattern map[ValueID]bool

	// funcOvfAnnotated records whether the current function carries a
	// function-level `#{overflow=...}` annotation (KFuncDef flags). It is the
	// BASE mode for every arithmetic instruction lowered inside the function.
	funcOvfAnnotated bool
	// stmtOvfAnnotated records whether the statement currently being lowered
	// (or any enclosing statement, e.g. a for-body let) carries a statement-
	// level `#{overflow=...}` annotation. lowerStmt sets it on entry from the
	// node's own flags OR'd with the saved outer value (so nested statements
	// inherit) and the function-level default, and restores the outer value on
	// exit. Arithmetic Emits check it to set Inst.OvfAnnotated, which codegen
	// consults to SKIP the runtime overflow check on the option-wrapping path.
	stmtOvfAnnotated bool
	// stmtOvfMode is the normalized mode of the innermost `#{overflow=...}`
	// annotation in scope. lowerStmt inherits it into nested statements exactly
	// like stmtOvfAnnotated; arithmetic emits copy it onto Inst.OvfMode so
	// codegen can pick the value taken on overflow instead of always wrapping.
	// Function-level annotations are NOT merged here: `#{overflow}` is an L3
	// (single-statement) key — see docs/docs/lang/annotation-scope.md §4.1.
	stmtOvfMode string

	// exprSink is the value slot that a control-flow expression (a `match`/`if`
	// used as a value, e.g. `r = n: { ok(v) -> v+1 }`) must write its RESULT
	// into. MIR is statement-oriented, so a match used as an expression value
	// is lowered as a STATEMENT whose arms each store their final value into
	// this slot; the enclosing `let`/`assign` then reads the slot as `r`'s
	// value. It is set by the enclosing binding for the duration of the
	// control-flow lowering and reset to NoVal afterwards. A NoVal exprSink
	// means "statement context" — arms run for side effects only, no capture.
	exprSink ValueID

	// exprCapture, when true, means the currently-lowered KIf is a match/if
	// used as an EXPRESSION value (`r = subject: { arms }` / `r = if c { a }
	// else { b }`). Each arm's final value is stored into exprSink (a shared
	// slot created on the first arm) so the enclosing binding can alias that
	// slot. Set by the enclosing KLet for the duration of the control-flow
	// lowering and restored afterwards. Crucially this is ONLY active while a
	// control-flow node is the RHS of a `let`/`assign` — statement-mode
	// matches (`{ cond -> ... }`) and ordinary uses of `if` never set it, so
	// they are unaffected (no regression of the 260 MATCH tests).
	exprCapture bool

	// exprSinkInit is the binding's CURRENT value while a capture is lowered.
	// The capture slot is seeded with it so a path that produces NO value —
	// a false condition, or a `?T` node that short-circuited the pipeline —
	// leaves the binding HOLDING ITS PREVIOUS VALUE instead of reading a slot
	// that was never stored to (uninitialised stack). Set by the enclosing
	// `let`/`assign` alongside exprCapture, NoVal when the binding is new.
	exprSinkInit ValueID

	// stmtVal carries the value produced by the most recent lowerStmt, so
	// lowerBlock can return the LAST statement's value (needed to capture a
	// match/if-arm's result into exprSink). Reset by lowerStmt at entry;
	// value-bearing statements overwrite it.
	stmtVal ValueID

	// globals maps a package-level binding name to its MIR value. Top-level
	// `let`s and constants (SBOX, TLS-FINISHED-SIZE, ...) live outside every
	// function, so l.locals (per-function) never contains them; without this
	// table every reference from inside a function was an unresolved
	// identifier. Values are created lazily on first reference.
	globals map[string]ValueID

	// globalTypes records the declared/inferred nolang type string of each
	// top-level binding, so a lazily created global value gets the right type.
	globalTypes map[string]string

	// globalNodes records the HIR node id of each top-level KLet so the global's
	// constant initializer can be folded on first reference.
	globalNodes map[string]int32

	// deadTopLets marks top-level `let`s that a LATER top-level assignment of the
	// same name overwrites before anything can observe the value. They are
	// dropped entirely (no global registration, no synthetic-main statement), so
	// `A = [1, 2]` / `A = [3, 4]` behaves exactly like the single `A = [3, 4]` —
	// see deadTopLevelLets.
	deadTopLets map[int32]bool

	// funcNameFacts caches, once per lowering, the name sets needed by the three
	// global-promotion scans. Built lazily by buildFuncNameFacts on first query.
	// The HIR function subtrees are immutable across the registration loop, so
	// this stays valid for every query in the pass.
	funcNameFacts      []funcNameFact
	funcNameFactsBuilt bool

	// globalVals is the reverse index of globals (value -> true). A module
	// binding outlives every function, so READING one hands out a borrow: a copy
	// out of it must deep-clone (transferForMove -> TransferAlias), never move
	// its buffer away. Without this, `t = GSTR` in a helper moved the global's
	// heap string into `t` and freed it at that function's exit, leaving @GSTR
	// dangling — tmp/glob-owned/probe-read.no printed a recycled buffer and died
	// with trace/BPT on the next read.
	globalVals map[ValueID]bool

	// globalOwners records, for each registered module binding, the short name
	// of the module that DECLARES it ("" = the main program), taken from
	// hir.Package.Owners. Together with curOwner it scopes global resolution:
	// a module binding is only visible to functions of its own module, so a std
	// module's local (`fmt-parse-spec`'s `i = 0`) can never resolve to — and
	// silently overwrite — a main-program binding of the same name.
	globalOwners map[string]string

	// curOwner is the module short name of the function currently being
	// lowered ("" = the main program, which also covers the synthetic main).
	// Set by lowerFunction from hir.Package.Owners.
	curOwner string

	// enumVariants maps an enum type name (e.g. "code") to its variant names in
	// declaration order. Used to resolve enum-typed top-level `let`s and enum
	// variant references (`code.io`) to i64 discriminants, and to map enum types
	// to i64 in type resolution.
	enumVariants map[string][]string

	// inPrintArgs is >0 while the arguments of a print-family call are being
	// lowered. A `{name}` field inside a string literal is ONLY substituted at
	// such a call site (legacy: llvm.shouldInterceptNamedFormat is consulted
	// from callFmt, i.e. print/eprint/printf/format and nothing else); every
	// other context — `s = 'x={n}'`, an argument to a user function, a struct
	// field — prints the braces LITERALLY. This flag lets lowerExpr's KStrLit
	// case raise the "interp" fallback diagnostic only for the print-family
	// case, instead of the old blanket `Contains("{") && Contains("}")` test
	// that also flagged plain brace-bearing literals (JSON, code templates)
	// whose legacy output is the literal text.
	inPrintArgs int

	// wrapPrintArgs is true only while the argument list of the OUTERMOST
	// print-family call is being lowered (see lowerCallArgs). It drives
	// printableValue, the to-str wrapping of container arguments; inPrintArgs
	// cannot be reused for it because that one intentionally stays >0 for the
	// whole argument subtree (the string-interpolation diagnostic must fire for
	// a nested literal too), which would make a nested method call wrap its own
	// receiver.
	wrapPrintArgs bool

	// structLitTypes maps an anonymous struct-literal HIR node id to the struct
	// type name it must be given. The parser records an EMPTY Type for a bare
	// `{ a: 1 }` literal (parseStructLit: "由 codegen 推斷" — inferred from
	// context), and legacy resolves that context at codegen time from the call
	// site. MIR has no call context at codegen, so lowerCallArgs seeds the
	// expected type here from the callee's declared parameter types (e.g.
	// `fs.open(p, opts file-opts)` makes `{ mode: 0 }` a `file-opts`) before the
	// argument is lowered. Without it lowerStructLit emits an untyped structlit
	// and emitSetField's FieldIndex lookup fails with "setfield field" — the
	// 10-test fs-open/errno family (test-open-*, test_fs_error_*, test-fs-struct,
	// test-uninit-output).
	structLitTypes map[int32]string

	// forceRunCall is the HIR node id of a KCall that must be lowered as an
	// async launch (OpRun) even though its callee name lacks the `-async`
	// suffix. nolang's async-ness is SYNTACTIC: `run f(args)` launches a task
	// for ANY callee (legacy generateRunExpression calls prepareAsyncCall
	// unconditionally). Only a BARE call to an `-async`-suffixed function
	// creates a future. lowerAsyncRun sets this to the direct call child while
	// lowering it, then restores the previous value; lowerCall consumes it by
	// comparing against n.Id so nested calls (e.g. `run f(g())`) are unaffected.
	forceRunCall int32
	// forceThreadRun / forceThreadTimeout carry the `th` spawn context from
	// lowerAsyncRun (KRun with FlagThreadRun) to lowerCall, so that exact KCall
	// emits OpThreadRun with the statement's #{timeout = <ms>} instead of OpRun.
	forceThreadRun     int32
	forceThreadTimeout int64

	// asyncResTypes maps the MIR value holding an async task handle to the
	// TypeID of that task's RESULT. The handle itself is an opaque i64, so the
	// result type would otherwise be lost between the `run` site (where the
	// result buffer's size/type is known from the callee signature) and the
	// `awy` site (which must read the result with the right type — e.g. a `str`
	// result read as i64 prints the length instead of the string). Populated in
	// lowerCall's OpRun branch and propagated through scalar let-copies.
	//
	// ⚠️ This map answers "what type is the task's RESULT?", NOT "is this value
	// a task handle?". A task whose result is void has no entry here, so using
	// presence in this map as the handle test silently exempted every void task
	// from the R-tier reference counting — see asyncHandles below.
	asyncResTypes map[ValueID]TypeID

	// asyncHandles is the set of MIR values that ARE task handles (the opaque
	// i64 that `run` yields). It exists as a SEPARATE set from asyncResTypes
	// because handle identity and result type are independent: a void task is a
	// handle with no result type.
	//
	// WHY IT MATTERS: the R-tier discipline is one reference count per handle
	// reference, released by OpAwait (§4.4). Every handle COPY must therefore
	// emit OpTaskRetain. Gating that retain on `asyncResTypes[v]` being present
	// missed every copy of a VOID task's handle, so
	//
	//	h = run void-async()   ; rc = 1
	//	h2 = h                 ; copy with NO retain -> still rc = 1
	//	awy h                  ; rc 1 -> 0, task freed
	//	awy h2                 ; release on a freed task -> SIGSEGV
	//
	// (measured rc=139 on the pre-fix binary). Populated unconditionally in
	// lowerCall's OpRun branch and propagated through every copy site.
	asyncHandles map[ValueID]bool

	// srcLine/srcCol/srcFile are the source span of the HIR node currently
	// being lowered. lowerStmt/lowerExpr save and restore them around each
	// node so every instruction emitted for that node inherits its location.
	srcLine int32
	srcCol  int32
	srcFile int32
}

// useNodeSpan points the MIR builder at an HIR node's source location and
// returns a restore closure. File names now live on every node via
// Package.FileOf (filled while lowering the AST); the old KCall-S2 convention
// stays as a fallback for hand-built packages that predate the parallel
// table. Defer the returned closure at the node's entry.
func (l *lowerer) useNodeSpan(id int32) func() {
	line, col, fileID := l.srcLine, l.srcCol, l.srcFile
	if n := l.pkg.Node(id); n != nil {
		l.srcLine, l.srcCol = n.Line, n.Col
		if fid := l.pkg.FileOf(id); fid != hir.NoID {
			fileID = l.mod.InternSourceFile(l.pkg.Str(fid))
		} else if n.Kind == hir.KCall && n.S2 != hir.NoID {
			fileID = l.mod.InternSourceFile(l.pkg.Str(n.S2))
		}
		l.srcFile = fileID
		l.b.SetSourcePos(l.srcLine, l.srcCol, fileID)
	}
	return func() {
		l.srcLine, l.srcCol, l.srcFile = line, col, fileID
		l.b.SetSourcePos(line, col, fileID)
	}
}

// armScopedBind is one `locals` entry that a match arm's synthetic binding
// shadowed. lowerIf restores it when the arm body ends, so a nested match's
// binding of the same field name cannot leak past its arm.
//
// absent 表示該名字在 arm 之前沒有本地綁定（陰影的是模組可見全域）：
// restoreArmScoped 要_delete_ 而不是回填，讓 arm 之後重新解析到全域。
type armScopedBind struct {
	name   string
	saved  ValueID
	absent bool
	// shadowRP, when set, is the out-param the name was a SHADOWED in-place
	// result of BEFORE the arm dropped the shadow (`unshadowNonPayloadResult`
	// on a whole-option value such as `?=`'s propagation seed). Restoring it
	// keeps the payload slot alive for the REST of the function: the seed only
	// applies to the arm that returns, while the ok path keeps mutating the
	// shadow slot and publishes it at the exit writeback.
	shadowRP ValueID
}

// copiedEnumVariants returns a private copy of the enum-variant table so the
// lowerer can add the program's own definitions without mutating the shared
// std cache that the caller passed in.
func copiedEnumVariants(src map[string][]string) map[string][]string {
	dst := make(map[string][]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// collectLocalEnumVariants registers the PLAIN (payload-less) enums defined by
// the program being compiled into l.enumVariants, which otherwise only holds
// std enums (checker.CollectStdEnumVariants). Without this a user enum's
// variant names were invisible to MIR: `c color = green` lowered to a void
// const and `c: { red -> ... }` could not resolve `red`
// (tests/tagged-enum.no).
//
// Only KEnumDef is registered here. A tagged enum (KTaggedEnumDef) is a
// struct value, not a plain i64 discriminant, so adding its variant names to
// this table would make isEnumTypeName report true for it and let it be
// inlined as an integer; its arms are resolved through mod.TaggedEnums.
func (l *lowerer) collectLocalEnumVariants() {
	if l.enumVariants == nil {
		l.enumVariants = map[string][]string{}
	}
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil || n.Kind != hir.KEnumDef {
			continue
		}
		name := l.pkg.Str(n.S)
		if name == "" {
			continue
		}
		if _, exists := l.enumVariants[name]; exists {
			continue // std definition wins
		}
		var vs []string
		for _, c := range l.pkg.Children(id) {
			cn := l.pkg.Node(c)
			if cn == nil || cn.Kind != hir.KEnumValue {
				continue
			}
			if vn := l.pkg.Str(cn.S); vn != "" {
				vs = append(vs, vn)
			}
		}
		if len(vs) > 0 {
			l.enumVariants[name] = vs
			if l.localEnums == nil {
				l.localEnums = map[string]bool{}
			}
			l.localEnums[name] = true
		}
	}
}

// collectTaggedEnums scans the HIR package for tagged-enum definitions and
// records their variant tables into mod.TaggedEnums. This must run before any
// function body is lowered: a variant constructor (`full(7)`) and a match arm
// (`full(v) -> ...`) are both resolved through this table.
func (l *lowerer) collectTaggedEnums() {
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil || n.Kind != hir.KTaggedEnumDef {
			continue
		}
		l.collectTaggedEnum(l.pkg, id)
	}
}

// fillTaggedEnumLayouts runs only after every enum and struct definition is
// registered. Layout interns field types, so computing it during the metadata
// pass would let an earlier variant cache a later enum as an unknown struct.
func (l *lowerer) fillTaggedEnumLayouts() {
	for _, info := range l.mod.TaggedEnums {
		l.fillEnumLayout(info)
	}
}

// collectTaggedEnum records one tagged-enum definition. The discriminant of a
// variant is its declaration order within the enum body, which is what the
// match desugar and the constructor both agree on.
func (l *lowerer) collectTaggedEnum(pkg *hir.Package, id int32) {
	n := pkg.Node(id)
	if n == nil {
		return
	}
	name := pkg.Str(n.S)
	if name == "" {
		return
	}
	_, inlineVal := l.inlineAnnotation(id)
	info := &TaggedEnumInfo{Name: name, Inline: inlineVal}
	for _, c := range pkg.Children(id) {
		vn := pkg.Node(c)
		if vn == nil || vn.Kind != hir.KVariant {
			continue
		}
		v := VariantInfo{Name: pkg.Str(vn.S), Tag: int64(len(info.Variants))}
		for _, fc := range pkg.Children(c) {
			fn := pkg.Node(fc)
			if fn == nil || fn.Kind != hir.KStructField {
				continue
			}
			raw := pkg.Type(fn.Type)
			if raw == "" {
				continue
			}
			v.Fields = append(v.Fields, raw)
			v.FieldNames = append(v.FieldNames, pkg.Str(fn.S))
		}
		if len(v.Fields) == 0 {
			// Single-field payloads are carried on the variant's own Type in
			// HIR (`ok(v i64)` -> KVariant.Type = i64) with no KStructField
			// children; multi-field ones use the children.
			if raw := pkg.Type(vn.Type); raw != "" && raw != "void" {
				v.Fields = append(v.Fields, raw)
				v.FieldNames = append(v.FieldNames, "")
			}
		}
		info.Variants = append(info.Variants, v)
	}
	l.mod.TaggedEnums[name] = info
}

// fillEnumLayout records the byte-level facts every consumer of the enum needs:
// the discriminant width, each variant's natural-aligned field offsets and own
// size, and the tight union (max variant size, NOT the sum).
//
// This is the ONLY place a tagged enum's layout is decided. codegen reads these
// numbers through layout.go's accessors (enumFieldOffset / enumStructBody), so a
// field written at hir2mir's offset is read at exactly the same offset — the
// drift between the slot-counting and the emitter that used to exist here is
// what produced out-of-bounds payload writes.
func (l *lowerer) fillEnumLayout(info *TaggedEnumInfo) {
	bits, lt := tagWidth(len(info.Variants))
	info.TagBits, info.TagLT = bits, lt
	lb := l.layoutCg()
	var unionBytes, unionAlign int64 = 0, 1
	for i := range info.Variants {
		v := &info.Variants[i]
		offs, size, align, rounded := lb.enumVariantLayout(v, map[string]bool{})
		v.FieldOffsets = offs
		v.VariantSize = size
		v.VariantAlign = align
		v.Rounded = rounded
		if size > unionBytes {
			unionBytes = size
		}
		if align > unionAlign {
			unionAlign = align
		}
	}
	info.UnionBytes, info.UnionAlign = unionBytes, unionAlign
	info.UnitOnly = unionBytes == 0
	if info.UnitOnly {
		info.PayloadSlots = 0
		return
	}
	words := (unionBytes + 7) / 8
	if words < 1 {
		words = 1
	}
	info.PayloadSlots = words
}

// inlineAnnotation returns the `#{inline}` annotation's boolean value on a
// definition node. It is the shared reader for the inline opt-in marker, used
// both for struct fields (fieldTag) and for the enum definition itself
// (`#{inline}` on its own line above the whole enum), which guarantees the
// stack-form enum layout.
//
// Three spellings, one meaning each:
//
//	#{inline}        -> true   (shorthand)
//	#{inline=true}   -> true
//	#{inline=false}  -> false  (explicitly the default, non-inline layout)
//
// present is false when there is no annotation at all, in which case the
// caller keeps the default layout.
func (l *lowerer) inlineAnnotation(id int32) (present, value bool) {
	return l.pkg.AnnotationBool(id, "inline")
}

// enumFieldIndex returns the payload-field index that `name` binds in a
// variant pattern, or -1. A single-field payload declared on the variant
// itself has no recorded name, so it matches any binding name at position 0.
func enumFieldIndex(v *VariantInfo, name string) int {
	if v == nil || len(v.Fields) == 0 {
		return -1
	}
	for i, fn := range v.FieldNames {
		if i < len(v.Fields) && fn == name {
			return i
		}
	}
	if len(v.Fields) == 1 && v.FieldNames[0] == "" {
		return 0
	}
	return -1
}

// layoutCg returns the module-only codegen used for byte-layout queries.
func (l *lowerer) layoutCg() *codegen {
	if l.layMod == nil {
		l.layMod = newLayoutCodegen(l.mod)
	}
	return l.layMod
}

// typeHintRaw returns the nolang type string of the type expected at the
// current lowering site (the declared type of the binding or the parameter
// type of the call being filled), or "" when it is unknown.
func (l *lowerer) typeHintRaw() string {
	if l.typeHint == NoType || l.typeHint == l.voidType {
		return ""
	}
	if t := l.mod.Type(l.typeHint); t != nil {
		return t.Raw
	}
	return ""
}

// enumVariantOf resolves a variant (constructor) name to its enum and variant
// entry. `prefer` is the enum raw type expected at this site — the declared
// type of the binding being initialized, or the parameter type at a call site.
//
// Disambiguation rule (deliberately strict): when `prefer` is known, ONLY that
// enum is searched. This is what keeps three different `ok`s apart —
// `a-res.ok(i64)`, `b-res.ok(str)` and the option constructor `ok(x)` of ?T —
// and it is why a failed lookup must NOT fall through to a global scan: with
// `x ?i64 = ok(5)` the expected type is an option, and a global scan would
// happily match some unrelated enum's `ok` and build the wrong value.
//
// With no expected type a global scan is the only option, but it is accepted
// only when the variant name is unique across all enums; an ambiguous name
// resolves to nothing rather than picking an arbitrary enum.
// enumPrefer returns the enum type to resolve a variant name against: the
// declared type at this site when it IS an enum, otherwise the enclosing
// match arm's subject type (see lowerIf). An empty result means "unknown",
// which restricts resolution to globally unique variant names.
func (l *lowerer) enumPrefer() string {
	if r := l.typeHintRaw(); r != "" {
		if _, ok := l.mod.TaggedEnums[r]; ok {
			return r
		}
	}
	return l.armEnumPrefer
}

func (l *lowerer) enumVariantOf(prefer, variant string) (*TaggedEnumInfo, *VariantInfo) {
	if variant == "" {
		return nil, nil
	}
	if prefer != "" {
		ei, ok := l.mod.TaggedEnums[prefer]
		if !ok {
			return nil, nil
		}
		for i := range ei.Variants {
			if ei.Variants[i].Name == variant {
				return ei, &ei.Variants[i]
			}
		}
		return nil, nil
	}
	var found *TaggedEnumInfo
	var vi *VariantInfo
	for _, ei := range l.mod.TaggedEnums {
		for i := range ei.Variants {
			if ei.Variants[i].Name != variant {
				continue
			}
			if found != nil {
				return nil, nil // ambiguous across enums
			}
			found, vi = ei, &ei.Variants[i]
		}
	}
	if found == nil {
		return nil, nil
	}
	return found, vi
}

// builtinLayoutStructs 是「佈局由編譯器持有、不來自 HIR」的內建型別名。
// 資料來源是 parser.BuiltinTypes()（見 src/parser/builtintype.go），不在此處
// 另立複本 —— 新增第五個佈局型別時只改一張表。
//
// std 裡這幾個名字各有一份 `#{buildin}` 佈局聲明（`str { len cap data }`、
// `vec { … }`、`txt { data len }`、`arr { len }`）。它們的職責只剩「給 checker
// 一份欄位型別」，真實佈局由本檔的手寫描述符（str / vec / txt）或編譯期常量
// （arr 的 .len）提供；LSP 的 hover / F12 走 parser.BuiltinTypes() + 模組文檔錨點，
// 與這些聲明無關。
//
// 因此這裡必須把它們從 collectStructFields 裡排除，否則 Pass 2 會用 HIR 的
// 欄位（型別字串是 Nolang 面向使用者的那一套）覆蓋手寫描述符：
//   - `str.data` 的手寫描述符刻意標 Inline（`FieldTagInline` 保證該欄位永不
//     被指標化），HIR 版本沒有 tag；
//   - `vec.data` 的真實型別是 i64（ptrtoint 編碼），HIR 宣告成 `i64` 也對，
//     但 `txt` 的 `[255]byte` 會讓 GEP 索引與 %txt 的實際佈局錯開。
//
// 這個判定用「名字」而不是「`#{buildin}` 標記」是刻意的：HIR 的 KStructDef
// 不帶註解（註解的消費點在 parser / build），而這四個名字是語言保留的內建
// 型別名 —— build 的模組前綴階段已拒絕給它們加前綴，checker 的
// ValidateBuiltinStructDecls 也會拒絕使用者用這些名字宣告 struct。所以到達
// MIR 的同名 KStructDef 只可能是那份佈局聲明。
func isBuiltinLayoutStruct(name string) bool {
	return parser.IsBuiltinLayoutStructName(name)
}

// collectStructFields scans the HIR package for struct definitions and records
// their ordered fields into mod.StructFields (name + nolang type string), so
// OpGetField/OpSetField can resolve field indices and codegen can emit LLVM
// struct type declarations. Field order is the child order of KStructField
// nodes, which matches the GEP index order.
// collectStructFields registers every struct's field layout, and with it each
// field's DEFINITION-SITE semantic tag (see mir.FieldTag).
//
// It runs in two passes because a field's tag depends on whether its declared
// type names a struct, and a struct may be declared AFTER the one that
// references it:
//
//	holder { p pt }   ; pt is declared below
//	pt { x i64  y i64 }
//
// Pass 1 therefore registers every struct NAME before any field type is
// interned. Without it internType's bare-identifier fixup collapses `pt` to
// KindInt and CACHES that in TypeMap, so the field stays mis-typed for the rest
// of the compilation: the field access then emits
// `getelementptr inbounds i64` and LLVM verification fails with "invalid
// getelementptr indices".
func (l *lowerer) collectStructFields() {
	// Pass 1: names only.
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil || n.Kind != hir.KStructDef {
			continue
		}
		if name := l.pkg.Str(n.S); name != "" && !isBuiltinLayoutStruct(name) {
			l.mod.StructNames[name] = true
		}
	}

	// Pass 2: fields and their tags.
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil || n.Kind != hir.KStructDef {
			continue
		}
		name := l.pkg.Str(n.S)
		if name == "" || isBuiltinLayoutStruct(name) {
			continue
		}
		_, isCStruct := l.pkg.AnnotationBool(id, "cstruct")
		var cinfo *CStructInfo
		if isCStruct {
			cinfo = &CStructInfo{Offset: map[string]int64{}}
			if _, v := l.pkg.AnnotationString(id, "size"); v != "" {
				if sz, err := strconv.ParseInt(v, 10, 64); err == nil {
					cinfo.Size = sz
				}
			}
			if _, v := l.pkg.AnnotationString(id, "align"); v != "" {
				if al, err := strconv.ParseInt(v, 10, 64); err == nil {
					cinfo.Align = al
				}
			}
		}
		var fields []FieldInfo
		for c := n.First; c != hir.NoID; c = l.pkg.Node(c).Next {
			fn := l.pkg.Node(c)
			if fn == nil || fn.Kind != hir.KStructField {
				continue
			}
			fname := l.pkg.Str(fn.S)
			ftype := hir.FieldType(l.pkg, fn)
			if fname == "" {
				continue
			}
			fields = append(fields, FieldInfo{
				Name:    fname,
				TypeRaw: ftype,
				Tag:     l.fieldTag(c, ftype),
				Layout:  l.fieldLayout(c),
			})
			if cinfo != nil {
				if _, v := l.pkg.AnnotationString(c, "offset"); v != "" {
					if off, err := strconv.ParseInt(v, 10, 64); err == nil {
						cinfo.Offset[fname] = off
					}
				}
			}
			// Make sure the field type is interned so codegen can resolve it.
			if ftype != "" {
				l.b.Type(ftype)
			}
		}
		if len(fields) > 0 {
			l.mod.StructFields[name] = fields
		}
		if cinfo != nil {
			l.mod.CStructs[name] = cinfo
		}
	}
}

// fieldLayout reads a field's explicit `#{inline=...}` override. It is the
// DECLARATION of intent, independent of the module-wide default: `#{inline}`
// and `#{inline=true}` ask for the by-value layout, `#{inline=false}` asks for
// a pointer, and no annotation asks for whatever the default is.
//
// This is deliberately a separate axis from fieldTag. Layout says where the
// bytes live; the tag says who owns them. A pointer field is Owned either way,
// so `#{inline=false}` must NOT change the tag — only where the pointee is
// stored.
func (l *lowerer) fieldLayout(fieldID int32) FieldLayout {
	present, value := l.inlineAnnotation(fieldID)
	if !present {
		return FieldLayoutDefault
	}
	if value {
		return FieldLayoutInline
	}
	return FieldLayoutPointer
}

// fieldTag computes a field's definition-site semantic tag from its declared
// type plus its OWN annotation. It is a pure function of the declaration: no
// use site is consulted, which is the whole point of the tag.
//
//	#{inline} / #{inline=true} on a struct-typed field -> Inline (by-value layout)
//	#{inline=false}                                   -> Owned  (forced pointer)
//	struct-typed field (default)      -> Owned  (pointer; recursive drop)
//	owned leaf (str/vec/[]T/map/?owned)-> Owned  (inline descriptor, owns heap)
//	?T where T is a struct            -> Owned  (nullable pointer)
//	everything else (scalars, txt)    -> Inline
//
// `#{inline=false}` falls through to the type-based rules on purpose: a forced
// pointer field OWNS its pointee, which is exactly what a default struct-typed
// field does. Only the layout differs, and that is fieldLayout's job.
func (l *lowerer) fieldTag(fieldID int32, raw string) FieldTag {
	if present, value := l.inlineAnnotation(fieldID); present && value {
		return FieldTagInline
	}
	if l.isStructType(raw) {
		return FieldTagOwned
	}
	if ty.IsOptionRaw(raw) && l.isStructType(ty.StripOptionRaw(raw)) {
		return FieldTagOwned
	}
	if ClassifyOwnership(raw) {
		return FieldTagOwned
	}
	return FieldTagInline
}

// isStructType reports whether raw names a struct whose layout this module
// knows. The definition lives on Module (see Module.IsStructType) so the
// analysis passes and codegen share it; this is the lowerer-side alias.
func (l *lowerer) isStructType(raw string) bool {
	return l.mod.IsStructType(raw)
}

// collectValueTypeAliases scans the HIR package for value-type alias
// definitions (e.g. `fd = i64`, `code = i32`) and records the mapping from the
// alias name to its underlying nolang type name in mod.ValueTypeAliases. A
// scalar newtype (`fd`) is represented in MIR as the same KindInt as its
// underlying `i64`, but its type Raw keeps the alias name (`fd`), so a method
// call `fd.to-str()` would otherwise form the callee `fd.to-str` instead of the
// `i64.to-str` the legacy backend emits. Expanding the alias at method-dispatch
// time fixes "unknown callee fd.to-str" (tests/errno-basic.no). Function
// type aliases (FlagFuncType) and unions (FlagUnion) are excluded — the former
// are tracked by mod.TypeAliases, the latter have no single underlying type.
func (l *lowerer) collectValueTypeAliases() {
	if l.mod.ValueTypeAliases == nil {
		l.mod.ValueTypeAliases = map[string]string{}
	}
	if l.mod.TypeAliases == nil {
		l.mod.TypeAliases = map[string]TypeID{}
	}
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil || n.Kind != hir.KTypeAlias {
			continue
		}
		if n.Has(hir.FlagUnion) || n.Type == hir.NoID {
			continue
		}
		name := l.pkg.Str(n.S)
		if name == "" {
			continue
		}
		if target := l.pkg.Type(n.Type); target != "" {
			if n.Has(hir.FlagFuncType) {
				// Register the function-type alias so internType resolves
				// `test-cb` to the KindFunc type (e.g. `fn()`), not a
				// misclassified KindInt. This lets resolveCallee detect
				// fn-typed parameters and emit indirect calls
				// (tests/named-fn-type.no).
				l.mod.TypeAliases[name] = l.b.Type(target)
				if i := strings.LastIndex(name, "."); i >= 0 {
					bare := name[i+1:]
					if _, ok := l.mod.TypeAliases[bare]; !ok {
						l.mod.TypeAliases[bare] = l.b.Type(target)
					}
				}
				continue
			}
			// Register under the module-qualified name (e.g. `fs.fd`) so a
			// fully-qualified receiver type resolves, AND under the bare name
			// (e.g. `fd`) because method dispatch sees the receiver's MIR type
			// Raw which keeps the BARE alias name (`fd`, not `fs.fd`) — the
			// type checker normalizes `fs.open-file`'s return to the alias `fd`
			// while the KTypeAlias node is stored module-qualified. Without the
			// bare entry, `fd.to-str` would not expand to `i64.to-str`.
			l.mod.ValueTypeAliases[name] = target
			if i := strings.LastIndex(name, "."); i >= 0 {
				if bare := name[i+1:]; bare != "" {
					if _, ok := l.mod.ValueTypeAliases[bare]; !ok {
						l.mod.ValueTypeAliases[bare] = target
					}
				}
			}
		}
	}
}

// aliasRef is one resolved callable alias: the bare name calls Module's Fn.
type aliasRef struct {
	Module string // short name of the target module ("err")
	Fn     string // target function name ("new")
}

// collectAliases records every `@ <path>.<fn> <alias>` statement in the merged
// program as a callable alias, so a bare call `<alias>(...)` lowers to the
// target function exactly as if the source had written `<path>.<fn>(...)`.
//
// This is the general mechanism behind src/std/global.no's
//
//	@ std/err.new err        ; err('msg')  ==  err.new('msg')
//
// Before it existed, `err(...)` was a compiler builtin stub with a hard-coded
// signature, and every tool that needed the signature (checker, LSP, dump
// tables) carried its own copy of the special case.
//
// The alias is only registered when the target is a real function in this
// program AND the alias name is not already taken by a definition: an alias is
// a second name, never an override.
func (l *lowerer) collectAliases() {
	l.aliases = map[string]aliasRef{}
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil || n.Kind != hir.KExport {
			continue
		}
		path, fn := l.pkg.Str(n.S), l.pkg.Str(n.S2)
		alias := ""
		if aid := l.slot(id, "alias"); aid != hir.NoID {
			if an := l.pkg.Node(aid); an != nil {
				alias = l.pkg.Str(an.S)
			}
		}
		if path == "" || fn == "" || alias == "" {
			continue
		}
		// A definition in the USER PROGRAM always wins: if the program defines
		// its own `err`, that is what `err(...)` means. A std module's function
		// does NOT veto the alias — std/io.no declares `err(s str)` (the stderr
		// writer) and the merge registers it under the bare name `err`, which is
		// precisely the collision this alias settles: `err(...)` in user code
		// means the alias, io's own body keeps calling io.err (see resolveAlias'
		// self-module carve-out), and an explicit `io.err(...)` stays io.err
		// (see hir.FlagQualifiedCall).
		if fid, taken := l.funcNames[alias]; taken {
			if owner := l.pkg.Owners[fid]; owner == "" {
				continue
			}
		}
		if _, dup := l.aliases[alias]; dup {
			continue
		}
		l.aliases[alias] = aliasRef{Module: hir.ModuleShortName(path), Fn: fn}
	}
}

// resolveAlias returns the funcNames key an alias name lowers to, and whether
// the name is an alias at all. Resolution goes through resolveModuleCallName so
// the alias reaches the same function a qualified `mod.fn(...)` call would — the
// merge sometimes keeps a module's free functions under their bare name.
func (l *lowerer) resolveAlias(name string) (string, bool) {
	a, ok := l.aliases[name]
	if !ok {
		return "", false
	}
	// Self-module carve-out. A std module that declares a function with the
	// alias's name keeps calling ITS OWN function: std/io.no's `errln` writes
	// `err(s)` meaning io.err, not the error constructor. The bare registration
	// only exists for calls made from inside the owning module, so the alias
	// must not take it over there.
	if owner, recorded := l.pkg.FuncOwners[name]; recorded && owner != "" && owner == l.curMod {
		return "", false
	}
	// Option-variant precedence. When the type expected at this site is an
	// option, `err(x)` / `ok(x)` / `some(x)` is the option's VARIANT
	// constructor, not a function call — and lowerCall's EmitOptionWrap branch
	// recognises it by its BARE name, so rewriting here would hide it. That
	// branch is what makes `x ?i64` + `x = err('boom')` set tag 2.
	if l.hintDeclared && l.hintIsOption() && (name == "err" || name == "ok" || name == "some") {
		return "", false
	}
	if target := l.resolveModuleCallName(a.Module, a.Fn); target != "" {
		if _, exists := l.funcNames[target]; exists {
			return target, true
		}
	}
	return "", false
}

// hasAlias reports whether name is declared as a callable alias.
func (l *lowerer) hasAlias(name string) bool {
	_, ok := l.aliases[name]
	return ok
}

// hintIsOption reports whether the binding currently being lowered expects an
// option type (l.typeHint), which is what makes `err(x)` mean the option's err
// VARIANT rather than the error constructor.
func (l *lowerer) hintIsOption() bool {
	if l.typeHint == NoType || l.typeHint == l.voidType {
		return false
	}
	t := l.mod.Type(l.typeHint)
	return t != nil && t.Kind == KindOption
}

// synthesizeMainForTopLevel builds a synthetic `main` function that wraps the
// package's top-level statements (every pkg.Top node that is not a definition:
// KLet / KExprStmt / KFor / KIf / KBlock / KReturn / ...). Top-level-statement
// programs are the common Nolang form and have no explicit `fn main`; without
// this wrapper the MIR lowering has no entry point and used to fall back to
// picking a *random* function from funcNames as entry — producing
// non-deterministic, sometimes-wrong output. Wrapping the top-level statements
// makes the entry deterministic and correct.
//
// The wrapper is constructed directly in the HIR arena: a KFuncDef("main") whose
// only child is a KSlot("body") pointing at a KBlock whose children are the
// top-level statements in source order. lowerFunction handles this shape exactly
// like any user-defined function body, so all existing statement/expression
// lowerers apply unchanged.
// topLevelWriteCounts counts writes to a name from INSIDE a nested statement
// tree of a top-level statement (guard bodies, if/match arms, loops). Direct
// top-level statements are deliberately NOT counted: a plain `n = T{...}`
// reassign is a normal module-global write and must keep that name global.
// Counting those broke tests/field.no, where `n node` is later reassigned to a
// different struct type — inlining it into main gave the slot a fixed LLVM type
// and the program segfaulted.
//
// A top-level `let` that folds to a module constant is normally kept as a
// global and omitted from the synthetic main; but if the same name is ALSO
// assigned inside a top-level statement (e.g. `pass byte = 1` then
// `cond -> pass = 0`), the guard-body assignment lowers as a fresh KLet in main
// where `l.locals` has no entry for the name — it binds a NEW slot instead of
// writing the global, so the initializer is lost and the guard appears to fire
// even when its condition is false. Keeping such constants in main (as real
// locals) makes both writes hit the same slot. This mirrors scanReassignedNames
// but runs over ALL top-level statements, because synthesizeMain drops constant
// lets BEFORE the synthetic main body is built and scanned.
func topLevelWriteCounts(pkg *hir.Package) map[string]int {
	counts := map[string]int{}
	var walk func(id int32, nested bool)
	walk = func(id int32, nested bool) {
		n := pkg.Node(id)
		if n == nil {
			return
		}
		switch n.Kind {
		case hir.KFuncDef, hir.KFuncLit:
			return // nested-function writes are a separate scope
		case hir.KLet:
			if nested {
				if nm := pkg.Str(n.S); nm != "" {
					counts[nm]++
				}
			}
		case hir.KAssign:
			if nested {
				for _, c := range pkg.Children(id) {
					if cn := pkg.Node(c); cn != nil && cn.Kind == hir.KIdent {
						if nm := pkg.Str(cn.S); nm != "" {
							counts[nm]++
						}
					}
					break // only the first child is the assignment target
				}
			}
		case hir.KMultiAssign:
			// `a, b = f()` writes to EVERY target, not just one. The HIR child
			// order is [value-slot, target-slot...] (see tohir.go): skip child 0
			// (the RHS call, whose identifiers are reads) and count each target.
			// Missing this made a top-level `i = 0` whose only nested write was
			// `i, _ = bump(i)` look never-reassigned, so it was promoted to a
			// module global constant slot and the loop condition kept reading
			// the stale value (r02-loop-double-bind).
			if nested {
				for i, c := range pkg.Children(id) {
					if i == 0 {
						continue // value/RHS slot: reads, not writes
					}
					// Each target is a KSlot wrapper around the real KIdent.
					cn := pkg.Node(c)
					if cn == nil {
						continue
					}
					tn := cn
					if cn.Kind == hir.KSlot {
						tn = pkg.Node(cn.First)
					}
					if tn != nil && tn.Kind == hir.KIdent {
						if nm := pkg.Str(tn.S); nm != "" && nm != "_" {
							counts[nm]++
						}
					}
				}
			}
		}
		for _, c := range pkg.Children(id) {
			walk(c, true)
		}
	}
	for _, id := range pkg.Top {
		// Platform variants of the same name (`#{mac-arm64} V = 1` /
		// `#{mac-amd64} V = 2`) are alternative DECLARATIONS, not two writes
		// to one variable. Only the host-matching variant participates, so
		// count just that one — otherwise a platform-variant constant looks
		// reassigned and stops being a module global.
		if !nodeMatchesPlatform(pkg, id) {
			continue
		}
		walk(id, false)
	}
	return counts
}

// deadTopLevelLets finds top-level `let`s that the IMMEDIATELY FOLLOWING top-level
// assignment of the same name overwrites before anything can observe the value.
//
// A script often states a binding twice to mean "placeholder, then real value":
//
//	GLIST = [1, 2]
//	GLIST = [3, 4]
//
// Nothing can run between two adjacent statements, so the first value is never
// observed and the module storage ends up holding only the second. Dropping the
// first `let` makes the program identical to the one-statement spelling, which is
// both the intended meaning and what lets the constant fold describe the REAL
// value — without it the global kept `[1, 2]` (folded to a fixed array) while the
// reassignment could not fit that type and silently landed in a fresh local.
//
// Anything between the two assignments makes it a real second assignment:
//
//	GLIST = [1, 2]
//	n = GLIST.len()     ; observes the first value
//	GLIST = [3, 4]
//
// hence "adjacent" is the whole test, and it is deliberately the ONLY test. A
// name-based reference scan cannot answer this: `pending = read-order()` between
// the two assignments reads the binding only INDIRECTLY, through a function whose
// body may be declared anywhere in the file (and is not even reachable from the
// statement tree here). Adjacency needs no such reasoning — two statements with
// nothing between them cannot observe anything.
//
// Three further restrictions, all load-bearing:
//   - SCRIPT MODE ONLY (no explicit `fn main`): a module's top-level `let` is its
//     exported state; dataflow over it is not this pass's business.
//   - Every dropped `let` AND the surviving one must have a compile-time foldable
//     initializer. Otherwise `A = side-effect()` would lose the call, and a
//     non-constant survivor would change which node the global folds from.
//   - Every statement in the chain must declare the SAME type. `q byte = 0` /
//     `q = 65` is a narrowing declaration followed by a reassignment: dropping
//     the declaration re-declared @q from the literal (`i64`) and killed
//     `q.to-i64()` (TestDeclaredScalarGlobalKeepsItsTypeOnReassign).
func (l *lowerer) deadTopLevelLets(pkg *hir.Package) map[int32]bool {
	dead := map[int32]bool{}
	type decl struct {
		pos int
		id  int32
	}
	byName := map[string][]decl{}
	for i, id := range pkg.Top {
		n := pkg.Node(id)
		if n == nil || n.Kind != hir.KLet || !nodeMatchesPlatform(pkg, id) {
			continue
		}
		if name := pkg.Str(n.S); name != "" {
			byName[name] = append(byName[name], decl{pos: i, id: id})
		}
	}
	for _, list := range byName {
		if len(list) < 2 {
			continue
		}
		// Advance only through ADJACENT pairs; the first gap ends the overwrite
		// chain, so that declaration is the survivor.
		live := 0
		for i := 0; i+1 < len(list); i++ {
			if list[i+1].pos != list[i].pos+1 {
				break
			}
			live = i + 1
		}
		if live == 0 {
			continue // the first declaration is already the survivor
		}
		ok := true
		// The chain may only collapse when every statement in it declares the
		// SAME storage type. An explicit annotation is the declaration's
		// information, and the surviving statement is an untyped recomputation
		// whose inferred type is wider, which changes what later method
		// resolution sees:
		//
		//	q byte = 0      ; killed here -> @q was declared i64 65
		//	q = 65
		//	print('q={q.to-i64()}')   ; unknown callee i64.to-i64
		//
		// Comparing the declared raws catches exactly that (`byte` vs `i64`)
		// without a syntactic test for "annotated": the parser writes the
		// inferred type back into Node.Type, so `pkg.Type(n.Type) != ""` is
		// true for unannotated lets too (it would also have stopped
		// `GLIST = [1,2]` / `GLIST = [3,4,5]` from collapsing).
		survRaw := l.letTypeRaw(pkg.Node(list[live].id))
		for i := 0; i <= live; i++ {
			nd := pkg.Node(list[i].id)
			if nd == nil || l.foldConstText(nd, l.letTypeRaw(nd)) == "" {
				ok = false
				break
			}
			if l.letTypeRaw(nd) != survRaw {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		for i := 0; i < live; i++ {
			dead[list[i].id] = true
		}
	}
	return dead
}

func (l *lowerer) synthesizeMainForTopLevel(pkg *hir.Package) {
	if _, ok := l.funcNames["main"]; ok {
		return // explicit fn main already present; nothing to synthesize
	}
	writes := topLevelWriteCounts(pkg)
	var stmts []int32
	for _, id := range pkg.Top {
		n := pkg.Node(id)
		if n == nil {
			continue
		}
		// A node carrying platform annotations (#{mac-arm64}, #{win-amd64}, ...)
		// participates only when one of its keys matches the target. The
		// registration loops above already apply this check to KFuncDef/KLet so
		// the MATCHING variant is the one that lands in the name tables (see
		// nodeMatchesPlatform). This inlining path must apply the SAME check:
		// without it a filtered-out variant was still inlined as a script local,
		// and its wrong-platform value overwrote the global registered by the
		// matching variant. Measured on arm64 macOS (a script, no `fn main`):
		//
		//	#{mac-arm64} V = 1
		//	#{mac-amd64} V = 2
		//	print(V)
		//
		// printed 2 instead of 1, and a lone `#{mac-amd64} V = 8` compiled and
		// printed 8 where the legacy backend correctly reports an undefined
		// `%V`. Filtering here makes both cases agree with legacy. Note the
		// bug was invisible in the test corpus because std's mac-amd64 and
		// mac-arm64 constants happen to hold equal values (std/fs.no O-CREAT
		// 512/512, O-TRUNC 1024/1024).
		if !nodeMatchesPlatform(pkg, id) {
			continue
		}
		// Overwritten before it can be observed (deadTopLevelLets): the
		// registration loop already ignored it, so drop the statement here too.
		if l.deadTopLets[id] {
			continue
		}
		// Tagged-enum definitions were collected and laid out before synthetic
		// main construction. Re-collecting them here would replace the populated
		// metadata with fresh zero-layout entries.
		switch n.Kind {
		case hir.KStructDef, hir.KFuncDef, hir.KExtern, hir.KEnumDef,
			hir.KTypeAlias, hir.KTaggedEnumDef, hir.KInterfaceDef,
			hir.KUse, hir.KExport, hir.KAnnotation:
			continue // definitions are not top-level statements
		case hir.KLet:
			// Module constants (FlagModuleConst) with a constant initializer
			// (int/float/bool/byte-array/fixed-array literal) are registered as
			// lazily-materialized globals by the registration loop above and must
			// NOT be inlined into the synthetic `main`. A FlagModuleConst `let`
			// whose initializer is NOT constant (e.g. `bad-fd fd = -1`,
			// `x = someFn()`) is NOT a real module constant — it must be inlined
			// as a script-local so it gets a runtime value. Skipping inlining
			// unconditionally used to leave such lets as unmaterialized global
			// markers -> every later read was `undef` (test-fd-newtype trapped at
			// `bad-fd < 0`).
			// `|| isGlobalStyleName(...)`: a global-style binding is module
			// storage even when a nested block also assigns it (see the
			// registration loop). Skipping the inlining is what makes the
			// nested store land in the GLOBAL rather than in a main-local of
			// the same name — inlining here would recreate the very split this
			// comment warns about.
			if n.Has(hir.FlagModuleConst) && l.foldConstText(n, l.letTypeRaw(n)) != "" &&
				(writes[pkg.Str(n.S)] == 0 || isGlobalStyleName(pkg.Str(n.S))) {
				continue
			}
			// A top-level `let` the registration loop already turned into module
			// storage (`declOnly`: `BUF []i64` with no initializer, read and
			// written by a helper function) must NOT also be inlined here.
			// Inlining gives the synthetic main its OWN local %vec, so the
			// helper pushes into @BUF while main reads its empty private copy —
			// the two sides silently diverge:
			//
			//   BUF []i64
			//   add = (v i64) { BUF.push(v) }
			//   add(1) / print(BUF.len())     ; 0, want 1
			//
			// (compiler/tests/probe-glob.no). The registration loop has already
			// decided the name is shared state, so honour that decision here
			// instead of re-deciding it from the initializer's foldability.
			//
			// A GLOBAL-STYLE container with a CALL initializer
			// (`BUF []i64 = with-len(3)`) is ALSO registered by the new
			// `globalRefInit` case, but unlike a bare declaration it HAS an
			// initializer that must run at startup: with-len allocates the
			// len-3 backing store. Skipping the KLet here would leave @BUF as
			// zeroinitializer (len 0), so helper functions see an empty vector
			// and BUF[0] is out of bounds. Keep such a let in main so with-len
			// executes and lowerStmtInner's owned-global write-back stores the
			// result into @BUF. A bare declOnly (`BUF []i64`, no initializer)
			// has nothing to execute and still takes this `continue`.
			// A struct literal WITH A SLICE FIELD (`G = hb { buf: b }`) is the
			// third shape: registered as module storage (case 5b) but NOT
			// foldable, so unlike a bare declaration it has an initializer that
			// must execute. Keep it in main for the same reason as the call
			// initializer above — the owned-global write-back stores the built
			// struct into @G. Skipping it left @G zeroinitializer, and every
			// field read from a helper saw an empty slice.
			if gnid, ok := l.globalNodes[pkg.Str(n.S)]; ok && gnid == id &&
				!l.letValueIsCall(n) && !l.structLitNeedsRuntimeInit(n) && !l.sliceLitNeedsRuntimeInit(n) {
				continue
			}
			raw := l.letTypeRaw(n)
			if raw != "" && l.foldConstText(n, raw) != "" {
				// A real COMPILE-TIME CONSTANT initializer. Scalars/enums/fixed
				// arrays fold to a genuine LLVM constant and stay module globals
				// (registered by the loop above). Slice/option/vec literals also
				// fold, but to a *fixed-array* text that disagrees with their
				// slice/option type, so they must NOT become module globals — they
				// are inlined below as locals (handled by the isUnsafeInlineType
				// branch), matching how a function-local `let v []i64 = [...]`
				// lowers to a real `%vec`. Skip the global keep for those.
				if l.isUnsafeInlineType(raw) {
					// fall through to inline as a local
				} else if gnid, ok := l.globalNodes[pkg.Str(n.S)]; ok && gnid == id &&
					(writes[pkg.Str(n.S)] == 0 || isGlobalStyleName(pkg.Str(n.S))) {
					// This `let` IS the registered module-constant declaration
					// (its initializer folds to a real LLVM constant and was
					// materialized as a lazily-materialized global). It must NOT
					// be inlined into the synthetic `main` — the global already
					// holds the value. A LATER top-level `let` of the SAME name
					// (a runtime reassignment, e.g. `x = 10` after `x i64 = 5`)
					// has `gnid != id`, so it is NOT skipped here: it is inlined
					// and lowerStmt/lowerAssignNode emit the runtime store into
					// the existing global (test-ifelse2: `five`/`not five`, not
					// `not five`/`not five`). Without this guard the reassignment
					// was folded into the initializer and the runtime store was
					// dropped, so the variable never changed value.
					//
					// NOTE: a GLOBAL-STYLE container with a CALL initializer
					// (`BUF []i64 = with-len(3)`) never reaches THIS branch —
					// foldConstText is empty for a call, so the enclosing
					// `if raw != "" && foldConstText != ""` is skipped entirely
					// and the let is inlined below. Its initializer is stored
					// into the global by the owned-global write-back in
					// lowerStmtInner (the `globalVisible(name)` gate), not here.
					continue
				}
				// Otherwise (a reassignment to a previously-declared global, or a
				// runtime-computed `let`): inline into `main` so it stores /
				// computes at runtime and stays consistent with the legacy
				// backend.
			}
			// Inline top-level `let`s that are COMPUTED at runtime (call results,
			// arithmetic, negative literals like `bad-fd fd = -1`, slice/array/
			// option/vec literals, uninitialized containers, ...) into the
			// synthetic `main` as locals. A function-local `let` of any of these
			// types lowers correctly (e.g. `let v []i64 = [10,20,30]` becomes a
			// real `%vec` with len 3 and the right elements, and an uninitialized
			// `data []i64` zero-inits to an empty `%vec` that `.push` can extend),
			// so inlining them here is exactly what legacy's top-level-statement
			// lowering does. Keeping them as module globals used to void them
			// (test-oob-ok: `v[0]` -> "index slot: void"; test_vec_push_clear:
			// `data.push(10)` -> "vec.push: needs receiver"; test-vec-assign:
			// `block[i] = x` -> "indexstore slot"). Scalars, integer newtypes
			// (fd), user structs and enums also inline safely.
			if l.letValueIsCall(n) && raw != "" && raw != "void" {
				// Inline a CALL-result top-level `let` into the synthetic `main`
				// as a runtime local. A call result is emitted via EmitCallMulti
				// (which allocates the destination slot for ANY type, including
				// slice/option/vec), so it is always safe to inline regardless of
				// the declared type. The old guard `!isUnsafeInlineType(raw)`
				// wrongly skipped slice/option/vec call-valued lets (e.g.
				// `v = get-slice()` where get-slice returns `[]i64`), dropping them
				// entirely so every later read resolved to a void `const` and
				// `v[0]` indexed void -> "no slot" compile error (slice1). Only
				// CONSTANT initializers of those types must stay module globals
				// (handled by the branch below, which is reached only when the
				// value is NOT a call).
			} else if raw != "" && l.isUnsafeInlineType(raw) {
				// Slice/vec literal or uninitialized container: inline as a local
				// (NOT a module global). `isUnsafeInlineType` matches []T / vec /
				// %vec / %option (a `?T` top-level let is handled by the
				// isInlineableLetType path below, which wraps the scalar payload).
				// See the foldConstText branch above
				// and the registration loop — these would otherwise void.
			} else if raw != "" && !l.isInlineableLetType(raw) {
				// A non-inlineable, non-unsafe type. std prelude structs are only
				// emittable into LLVM when their field layout is registered in
				// StructFields (the prelude declares `%path_path = type { ... }`
				// for every such struct it actually uses). A struct that IS
				// registered (path.path, err.error, os.utsname, io.reader, ...)
				// is genuinely used by the script and lowers cleanly via
				// lowerStructLit, so fall through and inline it as a local. A
				// struct that is NOT registered (e.g. fs.file when its module's
				// layout is not collected) has NO emitted LLVM type — inlining it
				// would produce an undeclared `%fs_file` and malformed IR, so skip
				// it (it is a dead prelude init for the MIR path: print writes to
				// fd 1 directly and never references it). The old heuristic
				// skipped ALL namespaced types (`strings.Contains(raw,".")`),
				// which wrongly dropped `path.path` too — path.path is a scalar-
				// free struct the script constructs and calls methods on
				// (test_path_char: `p = path { p: "." }; p.path_dir()` trapped
				// because `p` read as a void `undef`).
				base := strings.TrimPrefix(raw, "%")
				if _, ok := l.mod.StructFields[base]; !ok {
					continue // unemittable std prelude struct: dead for MIR path
				}
			}
		// otherwise (scalar / newtype / user struct / enum): inline into main
		case hir.KStructLit:
			// Top-level struct literals are std prelude inits (e.g. fs.file
			// structlits for <stdin>/<stdout>/<stderr>). They reference struct
			// types the v1 codegen does not emit, so lowerStructLit would produce
			// an undeclared `%fs.file` type -> malformed IR -> whole-module
			// fallback. MIR's `print` writes directly to fd 1 and never references
			// these globals, so they are dead for the MIR path; skip them. Only
			// inlineable struct literals (e.g. txt) are kept.
			if !l.isInlineableLetType(l.pkg.Str(n.S)) {
				continue
			}
		}
		stmts = append(stmts, id)
	}
	// NOTE: an empty statement list must still synthesize `main`. A script whose
	// top level is nothing but definitions (or whose every top-level `let` is a
	// module constant, e.g. `a = 1`) has no runnable statements, yet the link
	// step still needs a `_main` symbol. Returning early here used to produce an
	// object file with no entry point at all -> `Undefined symbols: "_main"`.
	// The synthetic body is a bare block, and lowerFunction/ensureReturn give it
	// the `ret void` terminator it needs.

	// KBlock body node.
	bodyID := int32(len(pkg.Nodes))
	pkg.Nodes = append(pkg.Nodes, hir.Node{Kind: hir.KBlock, Id: bodyID})
	// Link the top-level statements as the block's children. We set Next
	// explicitly so we never accidentally inherit a prior sibling chain that
	// might pull a definition node into the body.
	for i, id := range stmts {
		if i == 0 {
			pkg.Nodes[bodyID].First = id
		} else {
			pkg.Nodes[stmts[i-1]].Next = id
		}
		if i == len(stmts)-1 {
			pkg.Nodes[id].Next = hir.NoID
		}
	}

	// KSlot("body") -> bodyID
	slotID := int32(len(pkg.Nodes))
	pkg.Nodes = append(pkg.Nodes, hir.Node{
		Kind: hir.KSlot, Id: slotID,
		S: internStrPkg(pkg, "body"), First: bodyID,
	})
	// Top-level statements that directly call the suspending channel API have
	// no HIR function to color with `-async`, so they would lower through the
	// polling `_block` bridge. Move the whole top-level body into a synthetic
	// `-async` root task and make `main` run+await it instead; the body then
	// executes inside a real %task and parks on the channel waiter chain /
	// timer exactly like a `co` body.
	if topLevelHasSuspendingChanCall(pkg, stmts) {
		const topName = "__nolang_top-async"
		topID := appendHIRNode(pkg, hir.Node{
			Kind: hir.KFuncDef, S: internStrPkg(pkg, topName), First: slotID,
		})
		callee := appendHIRNode(pkg, hir.Node{Kind: hir.KIdent, S: internStrPkg(pkg, topName)})
		fnSlot := appendHIRNode(pkg, hir.Node{Kind: hir.KSlot, S: internStrPkg(pkg, "fn"), First: callee})
		call := appendHIRNode(pkg, hir.Node{Kind: hir.KCall, First: fnSlot})
		callStmt := appendHIRNode(pkg, hir.Node{Kind: hir.KExprStmt, First: call})
		mainBody := appendHIRNode(pkg, hir.Node{Kind: hir.KBlock, First: callStmt})
		mainSlot := appendHIRNode(pkg, hir.Node{Kind: hir.KSlot, S: internStrPkg(pkg, "body"), First: mainBody})
		mainID := appendHIRNode(pkg, hir.Node{Kind: hir.KFuncDef, S: internStrPkg(pkg, "main"), First: mainSlot})
		l.funcNames[topName] = topID
		l.funcNames["main"] = mainID
		return
	}

	// KFuncDef("main") -> slotID
	mainID := int32(len(pkg.Nodes))
	pkg.Nodes = append(pkg.Nodes, hir.Node{
		Kind: hir.KFuncDef, Id: mainID,
		S: internStrPkg(pkg, "main"), First: slotID,
	})
	l.funcNames["main"] = mainID
}

// topLevelHasSuspendingChanCall reports whether any statement in the synthetic
// main body directly invokes a suspending channel builtin. Nested function
// definitions are opaque: their own calls are handled by MonomorphizeGo's
// `-async` coloring, not by the synthetic root task.
func topLevelHasSuspendingChanCall(pkg *hir.Package, stmts []int32) bool {
	seen := map[int32]bool{}
	var walk func(id int32) bool
	walk = func(id int32) bool {
		for c := id; c != hir.NoID; c = pkg.Nodes[c].Next {
			if c < 0 || int(c) >= len(pkg.Nodes) || seen[c] {
				continue
			}
			seen[c] = true
			n := pkg.Node(c)
			if n == nil || n.Kind == hir.KFuncDef {
				continue
			}
			if n.Kind == hir.KCall && hir.SuspendingChanBuiltinKey(pkg, c) != "" {
				return true
			}
			if walk(n.First) {
				return true
			}
		}
		return false
	}
	for _, id := range stmts {
		if walk(id) {
			return true
		}
	}
	return false
}

// appendHIRNode appends n to pkg.Nodes and returns its assigned id.
func appendHIRNode(pkg *hir.Package, n hir.Node) int32 {
	id := int32(len(pkg.Nodes))
	n.Id = id
	pkg.Nodes = append(pkg.Nodes, n)
	return id
}

// internStrPkg interns s into the package's string table, returning its id.
func internStrPkg(pkg *hir.Package, s string) int32 {
	for i, x := range pkg.Strings {
		if x == s {
			return int32(i)
		}
	}
	id := int32(len(pkg.Strings))
	pkg.Strings = append(pkg.Strings, s)
	return id
}

// LowerHIR lowers a HIR package into a MIR module. It is reachability-driven:
// starting from `main`, only the functions the user's code (transitively)
// references are lowered — exactly the "user HIR -> MIR; referenced std HIR ->
// MIR" plan. Unreferenced std functions stay out of the MIR (dead-code
// elimination). After lowering, Analyze runs to insert drops and run the
// memory checks. The returned Report is the memory-safety report; diags are
// lowering-coverage gaps.
func LowerHIR(pkg *hir.Package, enumVariants map[string][]string) (*Module, *Report, []LowerDiag) {
	l := &lowerer{
		pkg:          pkg,
		funcNames:    map[string]int32{},
		lowered:      map[string]bool{},
		cabiNames:    map[string]bool{},
		locals:       map[string]ValueID{},
		elemPlaces:   map[string]elemPlace{},
		borrowValues: map[ValueID]bool{},
		paramVals:    map[ValueID]bool{},
		globals:      map[string]ValueID{},
		globalTypes:  map[string]string{},
		globalNodes:  map[string]int32{},
		globalOwners: map[string]string{},
		// Value-id reverse index of `globals`. It must live on the LOWERER, not
		// in the per-function reset block (lowerFunc clears locals /
		// movedSlots / borrowValues for every function): a global created while
		// lowering `main` is read by helpers later, and losing the index there
		// made every such read look like a fresh owned value — see
		// transferForMove.
		globalVals: map[ValueID]bool{},
		// Copy the caller's table: it is the SHARED std cache
		// (checker.stdEnumVariantsCache), and collectLocalEnumVariants adds the
		// program's own enum definitions to it. Writing into the shared map
		// would leak one program's enums into every later compilation.
		enumVariants:        copiedEnumVariants(enumVariants),
		asyncResTypes:       map[ValueID]TypeID{},
		asyncHandles:        map[ValueID]bool{},
		bareVariant:         map[ValueID]bool{},
		plainVariantPattern: map[ValueID]bool{},
		constCache:          map[int32]*comptimeVal{},
		constLocals:         map[string]comptimeVal{},
		constLocalWrites:    map[string]int{},
	}
	l.b = NewBuilder("hir")
	l.mod = l.b.Module()
	l.voidType = l.b.TypeExplicit("void", KindVoid, false, NoType)

	// Collect struct field layouts so OpGetField/OpSetField can resolve field
	// indices. Builtins have a fixed, known layout; user/std structs come from
	// HIR KStructDef nodes (field order = child order).
	// The builtin descriptors are registered by hand, so their field tags are
	// explicit. `str.data` / `vec.data` are the raw buffers the descriptor
	// itself owns: the tag is Inline (the field slot owns no SEPARATE heap
	// object) precisely so a drop walk stops here instead of freeing the buffer
	// twice — the descriptor's own drop already freed it.
	// The physical %str-long header is { i32 len, i32 cap, i8* data }: both
	// counters are u32 in storage, while every Nolang-facing API is i64
	// (str.len-bytes()/str.cap() and the private _len/_cap builtins widen).
	l.mod.StructFields["str"] = []FieldInfo{
		{Name: "len", TypeRaw: "u32", Tag: FieldTagInline},
		{Name: "cap", TypeRaw: "u32", Tag: FieldTagInline},
		{Name: "data", TypeRaw: "str", Tag: FieldTagInline},
	}
	// The physical %vec header is { i32 len, i32 cap, i64 data(ptrtoint) }: both
	// counters are u32 in storage (16-byte descriptor), while every
	// Nolang-facing API is i64 (vec.len()/cap() and the private _len/_cap
	// builtins widen at the boundary).
	l.mod.StructFields["vec"] = []FieldInfo{
		{Name: "len", TypeRaw: "u32", Tag: FieldTagInline},
		{Name: "cap", TypeRaw: "u32", Tag: FieldTagInline},
		{Name: "data", TypeRaw: "vec", Tag: FieldTagInline},
	}
	// txt: fixed 256-byte stack buffer { [255 x i8] data, i8 len } (capped at
	// 255 bytes). Field order MUST match emitStructTypes' %txt layout so GEP
	// indices stay consistent: data = field 0, len = field 1. A plain stack
	// buffer owns nothing, so both fields are Inline.
	l.mod.StructFields["txt"] = []FieldInfo{
		{Name: "data", TypeRaw: "byte", Tag: FieldTagInline},
		{Name: "len", TypeRaw: "byte", Tag: FieldTagInline},
	}
	// Register tagged-enum metadata before struct fields are interned: either kind
	// of definition may contain the other, and internType caches its first answer.
	l.collectTaggedEnums()
	l.collectStructFields()
	l.fillTaggedEnumLayouts()
	// The builtin option's err-variant payload (see Module.OptionErrRaw). std's
	// structured error is used whenever the std err module is part of the
	// compilation — which is every compilation, since global.no declares
	// `option { ..., err(e err.err) }` and imports it — and the historical
	// message string otherwise.
	if _, ok := l.mod.StructFields[errPayloadRawStd]; ok {
		l.mod.OptionErrRaw = errPayloadRawStd
	} else {
		l.mod.OptionErrRaw = "str"
	}
	l.collectLocalEnumVariants()
	l.collectValueTypeAliases()

	// Names assigned more than once anywhere in the script's top-level
	// statement trees must stay as synthetic-main locals, not module globals:
	// a guard-body `x = 0` lowers to a fresh KLet in main whose `l.locals` has
	// no entry when x is only a global, so the write misses and the initializer
	// is lost (tests/byte-overflow.no). See topLevelWriteCounts.
	topWrites := topLevelWriteCounts(pkg)
	hasExplicitMain := false
	// Script mode decides whether top-level `let`s may be dropped as dead stores
	// (deadTopLevelLets). Pre-scanned because the registration loop below
	// discovers `hasExplicitMain` only when it reaches the definition, which may
	// come after the `let`s this pass cares about.
	scriptMode := true
	for _, id := range pkg.Top {
		if n := pkg.Node(id); n != nil && (n.Kind == hir.KFuncDef || n.Kind == hir.KExtern) &&
			pkg.Str(n.S) == "main" {
			scriptMode = false
			break
		}
	}
	l.deadTopLets = map[int32]bool{}
	if scriptMode {
		l.deadTopLets = l.deadTopLevelLets(pkg)
	}
	// firstTopLet maps a name to the node id of its FIRST surviving top-level
	// `let` — the declaration. Every later one is a reassignment
	// (docs/design/NOLANG-OWNERSHIP-MODEL.md §1.3.2).
	//
	// The registration loop below must anchor module storage on that first
	// `let` and only on it. It used to take "the first one the rules accept",
	// which silently drifted to a LATER statement whenever the declaration's
	// initializer was not foldable:
	//
	//	S = bump()      ; not foldable, nothing outside main reads S -> skipped
	//	S = 9           ; foldable -> THIS one registered @S = i64 9
	//
	// The global's LLVM initializer then came from the second statement while
	// the first statement still ran, and it ran with @S as its writable
	// result slot (borrowTargetByName saw a visible global), so bump's `r = 0`
	// overwrote the 9. The "reassignment" itself lowered to a self-move of the
	// already-clobbered slot (`%mv = load @S` / `store %mv, @S`), and the
	// program printed 0. Anchoring registration at the declaration makes the
	// whole name stay a synthetic-main local in that case — bump's result is
	// the live value, and `S = 9` really stores 9.
	//
	// A name whose declaration IS registered is unaffected: the `already
	// registered` guard below keeps a later `let` from overwriting its slot,
	// and synthesizeMainForTopLevel inlines the later statement as a store.
	firstTopLet := map[string]int32{}
	for _, id := range pkg.Top {
		n := pkg.Node(id)
		if n == nil || n.Kind != hir.KLet || l.deadTopLets[id] || !nodeMatchesPlatform(pkg, id) {
			continue
		}
		if name := pkg.Str(n.S); name != "" {
			if _, seen := firstTopLet[name]; !seen {
				firstTopLet[name] = id
			}
		}
	}
	for _, id := range pkg.Top {
		n := pkg.Node(id)
		if n == nil {
			continue
		}
		switch n.Kind {
		case hir.KFuncDef, hir.KExtern:
			name := pkg.Str(n.S)
			if name == "main" {
				hasExplicitMain = true
			}
			// Skip the platform variants that do not apply to the target, so a
			// declaration with several platform bodies registers the matching
			// one (see nodeMatchesPlatform; `process.cmd`'s POSIX vs Win32 pair
			// otherwise collapsed onto a single mangled symbol and the Win32
			// body won).
			if !nodeMatchesPlatform(pkg, id) {
				continue
			}
			l.funcNames[name] = id
			// Imported module free functions are stored under their qualified
			// HIR name (for example process.spawn), while source in another
			// merged module may call the exported function by its bare name.
			// Keep the target-filtered bare alias too; this is especially
			// important for platform alternatives, which must not be mangled
			// into an overload-only name before the MIR filter runs.
			if strings.Count(name, ".") == 1 {
				if dot := strings.LastIndex(name, "."); dot > 0 {
					bare := name[dot+1:]
					// A bare name that is a registered builtin (e.g.
					// fs.open-file) must NOT be claimed as a bare alias by
					// a same-named free function in another module (e.g.
					// log.open-file). Doing so shadows the builtin for every
					// internal bare call, which is exactly what the invariant
					// in resolveCallee forbids ("a bare name that IS a builtin
					// must never be rewritten"). The qualified entry
					// (log.open-file) is registered above, so only the bare
					// alias is suppressed. (Regression: fs.open's internal
					// `open-file(...)` bound to log's ?no function -> wrong
					// fd -> every fs write leaked to stdout.)
					//
					// 🔴 A METHOD definition must not claim a bare alias either.
					// `funcNames` is the table a BARE call site resolves through
					// (resolveCallee's KIdent branch returns `name` as soon as
					// `funcNames[name]` exists), so aliasing `int.div` to the bare
					// key "div" made a plain `div(10, 2)` compile into the METHOD
					// call `10.div(2)`. `int.div` returns `?int`, so `x = div(10, 2)`
					// silently became an option (`some(5)` + one box/unbox) with no
					// diagnostic; and when the user ALSO defined a top-level `div`,
					// which of the two won depended on the order of pkg.Top — the
					// same source printed `5` in 9 of 12 runs and `some(5)` in 3.
					// A method is reachable ONLY through its dot form (`10.div(2)`,
					// resolved by the KDot branch below); a bare name must mean a
					// free function, or nothing.
					if owner, ok := pkg.FuncOwners[bare]; ok && !n.Has(hir.FlagMethod) && owner == name[:dot] && builtin.FindBuiltinMethod(bare) == nil {
						if _, exists := l.funcNames[bare]; !exists {
							l.funcNames[bare] = id
						}
					}
				}
			}
		case hir.KLet:
			if !nodeMatchesPlatform(pkg, id) {
				continue
			}
			// A later top-level assignment of the same name overwrites this one
			// before anything can observe it (deadTopLevelLets). Treat the
			// statement as absent: no global registration here, no synthetic-main
			// statement later.
			if l.deadTopLets[id] {
				continue
			}
			// A top-level `let` is registered as a lazily-materialized module
			// global when EITHER:
			//   (a) the package is a real module (explicit `fn main`), so every
			//       top-level `let` is a module-level binding (original behavior);
			//       OR
			//   (b) the `let` is a compile-time constant initializer (int/float/
			//       bool/byte-array/fixed-array literal) OR carries FlagModuleConst.
			//       This covers library-module constants whose initializer is a
			//       byte/fixed array (e.g. crypto/aes.SBOX = [256]byte{...}) which
			//       the FlagModuleConst flag does NOT mark (only scalar literals
			//       get that flag), yet which MUST resolve to a global rather than
			//       a void `const` placeholder. The legacy codegen likewise emits
			// every top-level constant `let` as a module global, so this matches
			// proven behavior.
			// Non-constant script top-level `let`s (e.g. `x = someFn()`) are NOT
			// registered here; synthesizeMainForTopLevel inlines the inlineable
			// ones as locals.
			// Register a top-level `let` as a module global ONLY when it is a
			// real compile-time constant. A FlagModuleConst `let` whose
			// initializer is NOT constant (e.g. `bad-fd fd = -1`, `x = someFn()`)
			// must NOT become an unmaterialized global marker — doing so leaves
			// every later read as `undef` and also blocks inlining. Such lets are
			// left for synthesizeMainForTopLevel, which inlines the inlineable
			// ones as locals (test-fd-newtype). For a real module (hasExplicitMain)
			// all top-level `let`s stay module-level globals, as before.
			// fixedGlobalType overrides the global's declared type when the
			// binding's own type cannot describe its constant initializer (a
			// slice-typed array literal folds to a FIXED array). See the
			// !hasExplicitMain guard below.
			fixedGlobalType := ""
			if !hasExplicitMain {
				raw := l.letTypeRaw(n)
				gname := pkg.Str(n.S)
				// A top-level binding that a named FUNCTION references must be
				// module storage, even when the rules below would normally skip
				// it. Those rules exist because a script's top-level binding is
				// materialized as a LOCAL of the synthetic main, which is correct
				// only while main is its sole consumer — a local of main cannot
				// serve another frame, so a helper function referencing the name
				// resolved it to a void `const` placeholder. Two shapes hit this:
				//
				//  1. A DECLARATION-ONLY binding (`zw-data []byte`, no
				//     initializer), written by add-file/finalize and read by
				//     create in notools' zip.no: "vec.push: needs receiver and
				//     element" / "write-file: data arg has no slot (arg type
				//     void)". There is no initializer to fold and no
				//     inline-as-local alternative, so register it as a mutable
				//     global — codegen emits `private global <T>
				//     zeroinitializer` for an empty ConstText, the correct
				//     zero-initialized shared state.
				//
				//  2. A CONSTANT array literal (`XZ-MAGIC = [0xfd, 0x37, ...]`)
				//     read by a std function (std/archive/xz.no's decompress
				//     does `data[i] != XZ-MAGIC[i]`). Its inferred type is a slice
				//     (`[]i64`) but foldConstText lowers the literal to a FIXED
				//     array `[6 x i64] [...]`, so the global must be declared with
				//     the fixed-array type or the declaration and initializer
				//     disagree and the verifier rejects the module.
				//
				// A binding WITH a runtime initializer and a non-fixed type
				// (e.g. `x = compute()`) is deliberately NOT covered: it would
				// need the initializer statement to write into the global plus
				// owned-value move/clone bookkeeping this path does not have.
				// The reference scans must use the SAME scope as globalVisible:
				// a std-module function can never resolve a main-program binding,
				// so its same-named local is NOT evidence that this binding needs
				// module storage. Without the owner argument, std/str.no's own
				// local `wv` promoted the script's lowercase `wv = [5,3,1,2,3]`
				// to a `[5 x i64]` global; `wv, _ = copy-slice(wv)` then wrote a
				// %vec header into that array slot (r26-fixedarray).
				bindingOwner := l.pkg.Owners[id]
				referencedByFunc := gname != "" && l.nameUsedInFuncBodies(gname, bindingOwner)
				// A helper that ASSIGNS the binding is just as much evidence as one
				// that reads it: `GSTR = mkstr(i)` inside a function needs the
				// binding registered, or the store lands in a function-local and
				// every other reader sees the (lazily created, zero) module slot.
				// The read-only scan missed it because a `let` stores its target
				// name in the node's string field, not as a KIdent child.
				// Restricted to GLOBAL-STYLE names: for a lowercase name an
				// in-function assignment may legitimately mean "shadow it with a
				// local" (tests/number.no's `test-clamp`), so it is not evidence.
				if !referencedByFunc && gname != "" && isGlobalStyleName(gname) {
					referencedByFunc = l.nameAssignedInFuncBodies(gname, bindingOwner)
				}
				declOnly := n.First == hir.NoID && raw != "" && raw != "void"
				// A non-empty slice literal whose elements cannot fold into a
				// fixed array (e.g. `S []str = ['']`) still needs module storage
				// when a helper reads it: the initializer runs in the synthetic
				// main and the owned-global write-back fills @S (see
				// sliceLitNeedsRuntimeInit). Without this the helper got a void
				// const and `S[0]` failed with "len/cap unsupported on void"
				// (m1rcg000).
				sliceLitRuntimeInit := referencedByFunc && isGlobalStyleName(gname) &&
					l.sliceLitNeedsRuntimeInit(n)
				constArr := false
				if referencedByFunc && l.isUnsafeInlineType(raw) {
					if ft := l.fixedArrayConstGlobalType(n, raw); ft != "" {
						fixedGlobalType = ft
						constArr = true
					} else if l.emptySliceConstGlobal(n, raw) {
						// An empty slice literal (`S []T = []`) has no elements
						// to fold into a fixed [N]T array, so
						// fixedArrayConstGlobalType returns "" and the binding
						// fell through to isUnsafeInlineType's skip below.
						// synthesizeMainForTopLevel then inlined it as a LOCAL
						// of main, while a helper resolving `S.push(...)` got a
						// void const — the receiver was dropped and codegen
						// failed with "vec.push: needs receiver and element"
						// (cgy953iu). The binding's own %vec type CAN hold a
						// valid static constant: zeroinitializer (len 0, cap 0,
						// data null), exactly the literal's value. Register it
						// with the slice type (no fixedGlobalType override) so
						// lowerGlobalRef emits `@S = global %vec zeroinitializer`
						// and both frames agree.
						constArr = true
					}
				}
				//  3. A top-level STRING constant (`TMP-FILE = '/tmp/nolang_x.txt'`)
				//     read from a helper function. foldConstText has no KStrLit
				//     case — a %str-long initializer needs its own backing
				//     byte-array global, which a pure fold of one node cannot
				//     express — so the `foldConstText(...) == ""` test below
				//     rejected it and the binding was never registered. The
				//     helper then resolved the name to a void `const`, and
				//     every builtin that marshals it as a C string failed with
				//     "builtin fs.is-file: cannot marshal arg 0 as C string"
				//     (test-std/src/fs.no). lowerGlobalRef materializes a KStrLit
				//     global properly (backing array + %str-long initializer),
				//     so registering it here is enough.
				constStr := false
				// Uppercase module data follows the same registration rule as
				// numeric constants. A qualified read such as `alg.VALUE` stores
				// VALUE as a KDot property, so nameUsedInFuncBodies cannot see it
				// as a bare KIdent. Without the global-style alternative the string
				// binding was skipped and value-position module resolution produced
				// NoVal even though the source was valid.
				if raw == "str" && (referencedByFunc || isGlobalStyleName(gname)) {
					constStr = l.topLevelStrConst(n)
				}
				//  4. A top-level TAGGED-ENUM constant (`a e-num = lo`,
				//     `b e-num = hi(42)`) read from a helper function.
				//     foldConstText has no constructor case (a variant is built
				//     by OpEnumNew at run time), so the `foldConstText == ""`
				//     test below rejected it and the binding was never
				//     registered. Every read inside a function then fell through
				//     to the unresolved-identifier path and produced a `void`
				//     const, which surfaced as `icmp eq void undef, %lv` (bug
				//     #85's guard) from clang, or — before that guard — as a
				//     match whose arms never fired. lowerGlobalRef folds the
				//     variant into a constant, so registering is enough.
				constEnum := false
				if referencedByFunc && raw != "" {
					if ei, isEnum := l.mod.TaggedEnums[raw]; isEnum {
						// Gate on foldability: an unfoldable variant (non-scalar
						// payload) must NOT become a zeroinitialized global —
						// that would be tag 0, i.e. a DIFFERENT variant.
						constEnum = l.foldTaggedEnumConst(l.letInitNode(n), ei) != ""
					}
				}
				//  5. A top-level STRUCT-LITERAL binding (`pr point = point{n: 7}`)
				//     read from a helper function. Same shape as the enum case:
				//     foldConstText cannot fold a struct literal, so without this
				//     the binding stayed a zeroinitialized global and every field
				//     read outside the synthetic main returned 0.
				constStruct := false
				if referencedByFunc && raw != "" {
					constStruct = l.foldStructLitConst(l.letInitNode(n), raw, gname) != ""
				}
				//  5b. The same binding when the struct has a SLICE field.
				//     foldStructLitConst refuses those (a %vec needs a real buffer, so
				//     a static constant can only spell it as zeroinitializer — an
				//     empty slice), which means `constStruct` is false and the binding
				//     would not be registered at all. A helper reading `G.buf` then
				//     resolved to void ("builtin str-len: missing receiver", measured)
				//     — strictly worse than the wrong-but-compiling zeros it had
				//     before. Register it as module storage instead: the top-level
				//     statement is inlined into the synthetic main and the owned-global
				//     write-back (ownedGlobalRebind / storeOwnedGlobal) stores the built
				//     struct into @G, so both frames see one copy.
				structRuntimeInit := false
				if referencedByFunc && isGlobalStyleName(gname) {
					structRuntimeInit = l.structLitNeedsRuntimeInit(n)
				}
				//  6. A top-level GLOBAL-STYLE container binding initialized by a
				//     runtime call (`BUF []i64 = with-len(0)`, `DATA []byte =
				//     with-cap(64)`), read/written from a helper function. The
				//     language reference requires module-level data to use an
				//     uppercase name ("全局常量、全局變量：必須使用大寫字母開頭",
				//     docs/docs/lang/syntax.md), and isGlobalStyleName enforces
				//     exactly that spelling. Without this case such a binding
				//     fell through to `foldConstText(...) == ""` → `continue` below
				//     (with-len is a call, not a foldable constant), so it was
				//     NOT registered as module storage. synthesizeMainForTopLevel
				//     then inlined it into main as a LOCAL %vec, while the helper
				//     function resolved the same name to a void `const` — the two
				//     sides silently diverged and every container builtin on the
				//     function side failed:
				//
				//       BUF []i64 = with-len(0)
				//       add = (v i64) { BUF.push(v) }
				//       add(1)                          ; EmitLLVM: vec.push: needs
				//                                       receiver and element
				//
				//     This is the same "local of main cannot serve another frame"
				//     bug as declOnly (#1), just with a call initializer. Register
				//     it as module storage so the function reads the same vector.
				//     LOWERCASE call-initialized bindings are deliberately NOT
				//     covered: syntax.md says a lowercase top-level binding is a
				//     local of main, so a function referencing it is a source-level
				//     error, not a global (matches the declOnly case, which is also
				//     name-agnostic only because a declaration has no initializer
				//     to inline at all).
				//     The container restriction (isUnsafeInlineType) was dropped:
				//     a SCALAR global-style binding with a call initializer has the
				//     exact same defect. `ED = cmp-editor()` read from a helper is
				//     left as a local of the synthetic main (foldConstText is empty
				//     for a call), so the helper resolved the name to `undef` and
				//     silently operated on a garbage handle — noui's
				//     cmp-editor-sync then attached its rows to handle undef while
				//     the real editor stayed empty (kids=0), or crashed. Registering
				//     it as module storage lets synthesizeMainForTopLevel inline
				//     the initializer and lowerStmtInner's owned-global write-back
				//     store the handle into @ED, so both frames agree.
				globalRefInit := referencedByFunc && isGlobalStyleName(gname) &&
					l.letValueIsCall(n)
				// A DECLARATION-ONLY top-level binding (`q byte`, `data []i64`)
				// is ALWAYS module storage, whatever the name's case: there is
				// no initializer to inline, so the only thing a later
				// `q = 65` can do is write somewhere. Leaving it unregistered
				// made the LATER let the registration point — it is the first
				// one with a foldable initializer — so `@q` was declared with
				// THAT let's inferred type and value (`i64 65`), the declared
				// `byte` was lost, and `q.to-i64()` resolved to the
				// nonexistent method `i64.to-i64`:
				//
				//	q byte
				//	q = 65
				//	print(q.to-i64())   -> unknown callee i64.to-i64 in main
				//
				// (`q byte` alone worked: it inlined as a byte local of the
				// synthetic main. The re-declaration then found no local and
				// bound a fresh i64 one.) Registering the declaration keeps
				// the type AND gives the later assignment a global to write
				// through lowerAssignNode / the visible-global write-back, so
				// `x i32 = big` + `x = big` keeps working too.
				// Only SCALARS take the unconditional path. A container or struct
				// declaration (`b big`, `data []i64`) has no literal to fold and
				// no inlinable value either, but registering it changes how the
				// body's own `b = big{...}` lowers: the module global's type then
				// becomes the write-back target and a later `b == 0` compares the
				// struct against i64 (tests/option-2.no). Scalars are safe — their
				// global is a plain i64 lane.
				declScalar := declOnly
				if declScalar {
					declScalar = false
					if t := l.mod.Type(l.b.Type(raw)); t != nil {
						switch t.Kind {
						case KindInt, KindBool, KindChar, KindFloat:
							declScalar = true
						}
					}
				}
				if !(declScalar || (referencedByFunc && (declOnly || constArr || constStr || constEnum || constStruct || globalRefInit || structRuntimeInit || sliceLitRuntimeInit))) &&
					!(constStr && isGlobalStyleName(gname)) {
					if raw == "" || l.foldConstText(n, raw) == "" {
						continue
					}
					// A top-level slice/array/option/vec `let` in a SCRIPT (no
					// explicit `fn main`) is NOT a module-scope constant that must
					// outlive every function — its only consumer is the synthetic
					// `main`, which materializes it as a local (synthesizeMainForTop-
					// Level inlines it). Registering it here would emit a broken
					// `@name = global <slice-type> <fixed-array-constant>` whose type
					// and initializer disagree: foldConstText lowers a slice literal
					// (`v []i64 = [10,20,30]`) to a fixed array `[3 x i64]`, but the
					// binding type is a slice (`%vec`), so the LLVM verifier rejects
					// the module and every later read resolves to a void `const`
					// (test-oob-ok: `v[0]` -> "index slot: value ... void"). Skip the
					// global registration so it is inlined as a real local instead.
					if l.isUnsafeInlineType(raw) {
						continue
					}
					// A foldable constant is the only shape that reaches here, and
					// it used to be registered UNCONDITIONALLY ("the legacy codegen
					// likewise emits every top-level constant `let` as a module
					// global"). Keep the global in the two cases that need it, and
					// only those:
					//
					//   * a GLOBAL-STYLE name (uppercase, or `_` + uppercase) — the
					//     documented spelling for module data. This is what keeps
					//     `#{mac-arm64} PV = 111` a real `@PV` global
					//     (TestSetTargetPlatformEmptyFallsBackToHost).
					//   * a name some real helper function READS (`SBOX`,
					//     `XZ-MAGIC`, std/log.no's lowercase `level`) — referencedByFunc
					//     is exactly that test, and it ignores functions that
					//     SHADOW the name with a parameter/result/loop variable.
					//
					// A lowercase constant that no function reads is consumed only by
					// the synthetic main, which inlines it as a local of main — which
					// is indistinguishable for every read main performs, and is what
					// the language reference promises ("小寫開頭的頂層變量會被編譯器
					// 視為局部變量", docs/docs/lang/syntax.md).
					//
					// ONLY when the name is actually SHADOWED somewhere — i.e. some
					// function declares a parameter / named result / loop variable of
					// the same name (nameDeclaredAsLocalInAnyFunc). Dropping the
					// global is not free — several top-level shapes (notably the
					// `int` newtype, which has no registered struct layout) are NOT
					// inlined by synthesizeMainForTopLevel, so a dropped binding
					// vanishes entirely and later uses lower to void/undef or read a
					// stale slot:
					//
					//	a int = 10 / b int = 2 / q = a / b   -> sdiv void undef, undef
					//	q = a / 2                            -> prints 0, not 5
					//	my-stdin fd = 0 / my-stdin == 0 ->   -> trace/BPT trap
					//
					// (test-div-mod-option, test-div-zero, test-fd-newtype), and
					// tests/test-div-zero.no's deliberately-UB probe numbers also
					// shift.
					//
					// ⚠️ This predicate is NOT what protects a script binding from
					// being clobbered by another module: that is globalVisible's job
					// (a module binding is only visible inside its own module). It
					// used to carry that burden via a package-wide "some function
					// declares this name as a local" scan, which both missed the
					// real mechanism and broke same-module accumulator helpers
					// (`total = 0` + `add = (n i64) { total = total + n }` printed
					// 0 instead of 7).
					if !referencedByFunc && !isGlobalStyleName(pkg.Str(n.S)) &&
						l.isInlineableLetType(raw) &&
						l.nameDeclaredAsLocalInAnyFunc(pkg.Str(n.S)) {
						continue
					}
				}
			}
			gname := pkg.Str(n.S)
			if gname != "" {
				// Only the FIRST top-level `let` of a name is a module-level
				// declaration whose LLVM constant initializer is materialized
				// once. A LATER `let` of the same name (`x = 10` after
				// `x i64 = 5`) is a runtime REASSIGNMENT, not a fresh
				// declaration: registering it would (a) overwrite the global's
				// `@x` initializer with the reassignment value (test-ifelse2:
				// `@x` became `i64 10` instead of `i64 5`) and (b) make
				// synthesizeMainForTopLevel skip it as a second module constant,
				// so the runtime store into `@x` was dropped and every later
				// read saw the (wrong) initializer. The reassignment is handled
				// by synthesizeMainForTopLevel, which inlines it so
				// lowerStmt/lowerAssignNode emit the store. Guard with existence
				// so reassignments never overwrite the declaration's slot.
				// A GLOBAL-STYLE name is documented module data
				// (docs/docs/lang/syntax.md: 全局變量必須大寫), so it is registered
				// even when it is also assigned inside a nested block. A later
				// top-level `let` of the same name is a REASSIGNMENT, not a fresh
				// declaration: since 2026-12-09 the front end no longer reports it
				// as a duplicate variable (duplicate assignment ≠ duplicate
				// declaration, docs/design/NOLANG-OWNERSHIP-MODEL.md §1.3.2), so
				// registration must keep the FIRST binding's slot and let
				// synthesizeMainForTopLevel emit the later store. Refusing to
				// register turned the binding into a local of the synthetic main:
				// a helper function then read `undef`/the stale initializer.
				// `ED = 0` + `ED = cmp-editor()` inside the init guard is exactly
				// main-editor.no's shape. The nested store is emitted into the
				// global by lowerAssignNode, so both frames agree.
				// ONLY the name's DECLARATION may become module storage. A later
				// top-level `let` of the same name is a reassignment, and letting
				// it be the registration point bakes ITS constant into the
				// global's LLVM initializer while the declaration's runtime
				// statement (which runs FIRST) overwrites it — see firstTopLet.
				if _, exists := l.globals[gname]; !exists && firstTopLet[gname] == id &&
					(topWrites[gname] == 0 || isGlobalStyleName(gname)) {
					// A fixed-array override wins: the binding's own type is a
					// slice, which cannot describe the fixed-array constant its
					// initializer folds to (see fixedArrayConstGlobalType).
					if fixedGlobalType != "" {
						l.globalTypes[gname] = fixedGlobalType
					} else if dt := l.typeOfNode(n); dt != NoType && dt != l.voidType {
						l.globalTypes[gname] = l.mod.Types[dt].Raw
					}
					l.globals[gname] = NoVal // marker: declared, not yet materialized
					l.globalNodes[gname] = id
					// Remember WHICH module owns this binding ("" = the main
					// program). Resolution of a module binding is scoped to its
					// own module — see globalVisible.
					l.globalOwners[gname] = l.pkg.Owners[id]
				}
			}
		}
	}

	// Top-level-statement programs (the common Nolang form) have no explicit
	// `fn main`. Synthesize one that wraps the package's top-level statements so
	// the MIR entry is deterministic and correct; without this, LowerHIR fell
	// back to picking a *random* function from funcNames as entry, yielding
	// non-deterministic (sometimes-wrong) output.
	l.synthesizeMainForTopLevel(pkg)

	// Callable aliases (`@ <path>.<fn> <alias>`, today only global.no's
	// `@ std/err.new err`). Collected AFTER the funcNames sweep above because
	// resolution reads that table, and BEFORE lowering because every call site
	// consults it.
	l.collectAliases()

	// #{cabi} exports are EXTRA reachability roots. Without this sweep a
	// library-only function (nothing in the synthesized main calls it) is never
	// passed to lowerFunction, so it never reaches FuncByName and there is no
	// LLVM body for the C ABI wrapper to call.
	l.diags = append(l.diags, l.collectCABIExports()...)

	// Record every HIR function name so emitCall can prefer a real Nolang
	// function over a builtin matched only via the bare-name fallback
	// (e.g. module function `fs.read-dir` vs the global builtin `read-dir`).
	l.mod.KnownFuncs = make(map[string]bool, len(l.funcNames))
	for name := range l.funcNames {
		l.mod.KnownFuncs[name] = true
	}

	entry := "main"
	if _, ok := l.funcNames[entry]; !ok {
		for n := range l.funcNames {
			entry = n
			break
		}
	}
	if entry != "" {
		l.worklist = append(l.worklist, entry)
	}
	for _, e := range l.mod.CABIExports {
		l.worklist = append(l.worklist, e.FuncName)
	}
	for len(l.worklist) > 0 {
		name := l.worklist[0]
		l.worklist = l.worklist[1:]
		if l.lowered[name] {
			continue
		}
		if id, ok := l.funcNames[name]; ok {
			l.lowerFunction(name, id)
		}
	}
	// Slice views alias their receiver's buffer, so a view that ESCAPES the
	// frame would leave the caller holding a pointer into storage that dies
	// with it. Demote those back to an owned copy before the analysis runs.
	l.mod.demoteUnsafeSliceViews()
	// The compiler's OWN optimiser (NOLANG_MIR_OPT / `no build -opt[=N]`).
	//
	// It runs HERE — after the last lowering rewrite and BEFORE Analyze — and
	// that position is load-bearing. Analyze is what decides ownership
	// (enumOwnsPayload, spawnArgMoves, spawnArgRetains) and where every drop is
	// placed; running the optimiser afterwards would leave all of those
	// decisions describing an instruction stream that no longer exists. Running
	// it first means Analyze sees the optimised program, so its answers are
	// correct by construction and no re-analysis is needed.
	//
	// Default is OFF (MIROptLevel returns 0 for an unset/invalid switch), so a
	// normal build is bit-identical to before this pass existed.
	if lvl := MIROptLevel(); lvl > OptOff {
		stats := l.mod.OptimizeMIR(lvl)
		if os.Getenv("NOLANG_MIR_OPT_STATS") != "" {
			fmt.Fprintf(os.Stderr, "[miropt] level=%d %s\n", lvl, stats)
		}
	}
	// Cache the option→slice clone decision on the peel instructions before any
	// ownership pass or codegen runs. Both consumers then read Inst.PeelCloneElem
	// instead of re-deriving vecDeepClone's condition from type shapes.
	l.mod.markPeelCloneFacts()
	rep := l.mod.Analyze()
	// The coroutine transformation runs AFTER Analyze, and that order is
	// load-bearing: drop insertion, view liveness and the spawn-argument
	// ownership decisions are all computed against the original CFG, where a
	// suspension point is an ordinary instruction inside a block. Splitting the
	// blocks afterwards cannot move a drop across a park, because none was ever
	// placed there. See coro.go's header.
	//
	// Default ON: only `-async` clones that actually contain a suspension point
	// are touched, so a module that never spawns is byte-identical to before.
	if os.Getenv("NOLANG_CORO") != "0" {
		l.mod.PlanCoroutines()
	}
	return l.mod, rep, l.diags
}

// ---- HIR navigation helpers ----

func (l *lowerer) slot(id int32, label string) int32 {
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn != nil && cn.Kind == hir.KSlot && l.pkg.Str(cn.S) == label {
			return cn.First
		}
	}
	return hir.NoID
}

func (l *lowerer) slotArgs(id int32, prefix string) []int32 {
	var out []int32
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn != nil && cn.Kind == hir.KSlot {
			s := l.pkg.Str(cn.S)
			if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
				if cn.First != hir.NoID {
					out = append(out, cn.First)
				}
			}
		}
	}
	return out
}

// existingBindingType returns the storage type of an ordinary, unannotated
// reassignment. The RHS type describes the value being converted; it is not the
// assignment target. Synthetic match bindings are excluded because their names
// are arm-scoped and may reuse a slot left by an arm with a different payload.
func (l *lowerer) existingBindingType(n *hir.Node) TypeID {
	if n == nil || n.Kind != hir.KLet ||
		n.Flags&(hir.FlagSynthetic|hir.FlagArmBinding) != 0 {
		return NoType
	}
	// A rebind of an option-typed out-parameter (`out = ok(n)` where `out ?i64`)
	// reaches HIR as `let out t=code`: the RHS-derived `code` is a placeholder,
	// not the target's declared type. Trusting it here makes typeOfNode report
	// `code`, so letDeclaredType's peel path re-wraps the already-wrapped
	// constructor (two `option-wrap` for one `ok(n)`). Ignore the placeholder
	// and fall back to the existing slot's real type.
	nt := l.pkg.Type(n.Type)
	if nt != "" && nt != "code" && nt != "void" {
		return NoType
	}
	name := l.pkg.Str(n.S)
	if name == "" {
		return NoType
	}
	slot, ok := l.locals[name]
	if !ok {
		return NoType
	}
	return l.valueTypeOf(slot)
}

func (l *lowerer) typeOfNode(n *hir.Node) TypeID {
	if n == nil {
		return l.voidType
	}
	// HIR literal/expression nodes carry no declared Type and InferredType is only
	// partially populated, so derive their types structurally. This is what keeps
	// integer literals/comparisons from collapsing to void (which previously
	// produced `alloca void` and broke the module).
	switch n.Kind {
	case hir.KLet:
		// An unannotated reassignment keeps the existing binding's type. In
		// particular, `out ?i64` followed by `out = err(...)` must not derive a
		// plain payload target from the constructor and peel the option tag.
		if t := l.existingBindingType(n); t != NoType && t != l.voidType {
			return t
		}
		// A top-level `let` binding (`SBOX [256]byte = [...]`, perm-600, ...) —
		// derive its type from the declared annotation so module-level constants
		// in imported library modules register as lazily-materialized globals
		// (without this they resolve to void here and never become globals, so a
		// helper fn referencing them hits the unresolved-identifier placeholder).
		if raw := l.letTypeRaw(n); raw != "" && raw != "void" {
			return l.b.Type(raw)
		}
		return l.inferredTypeOf(n)
	case hir.KIntLit:
		return l.b.Type("i64")
	case hir.KCharLit:
		// A char literal's value is produced by lowerCharLit with type `char`
		// (i32). Reporting i64 here would type the node wider than the value
		// actually materialized, so `c = 'A'` allocated an i64 slot and then
		// tried to store an i32 into it.
		return l.b.Type("char")
	case hir.KFloatLit:
		return l.b.Type("f64")
	case hir.KBoolLit:
		return l.b.Type("bool")
	case hir.KStrLit:
		return l.b.Type("str")
	case hir.KInfix:
		operator := l.pkg.Str(n.S)
		if _, isCmp := infixOp(operator); isCmp {
			return l.b.Type("bool")
		}
		// Integer division and remainder are recoverable operations: when the
		// enclosing assignment expects an option (`q ?int = a / b`), preserve
		// that option type here instead of deriving the plain payload type from
		// the left operand. This is what lets emitArith install the runtime
		// divisor-zero guard and write tag=err (2) rather than executing LLVM's
		// undefined sdiv/srem-by-zero. The same path is used by int.div/int.mod,
		// whose result parameters are ?int.
		if operator == "/" || operator == "%" {
			if ht := l.typeHint; ht != NoType && ht != l.voidType {
				if hty := l.mod.Type(ht); hty != nil && (hty.Kind == KindOption || ty.IsOptionRaw(hty.Raw)) {
					if c := n.First; c != hir.NoID {
						if lt := l.mod.Type(l.typeOfNode(l.pkg.Node(c))); lt != nil &&
							(lt.Kind == KindInt || lt.Raw == "int" || strings.HasSuffix(lt.Raw, ".int")) {
							return ht
						}
					}
				}
			}
		}
		if c := n.First; c != hir.NoID {
			if t := l.typeOfNode(l.pkg.Node(c)); t != l.voidType {
				return t
			}
		}
		return l.inferredTypeOf(n)
	case hir.KPrefix:
		if l.pkg.Str(n.S) == "!" {
			return l.b.Type("bool")
		}
		if c := n.First; c != hir.NoID {
			if t := l.typeOfNode(l.pkg.Node(c)); t != l.voidType {
				return t
			}
		}
		return l.inferredTypeOf(n)
	case hir.KCast:
		// `(x as i64)` — derive the cast target from the node's declared/resolved
		// type before falling back to the source operand.
		raw := l.pkg.InferredType(n.Id)
		if raw == "" {
			raw = l.pkg.Type(n.Type)
		}
		if raw != "" && raw != "void" {
			return l.b.Type(raw)
		}
		if c := n.First; c != hir.NoID {
			if t := l.typeOfNode(l.pkg.Node(c)); t != l.voidType {
				return t
			}
		}
		return l.inferredTypeOf(n)
	case hir.KIdent:
		name := l.pkg.Str(n.S)
		if v, ok := l.locals[name]; ok {
			if f := l.mod.Func(l.curFunc); f != nil {
				if t, ok := f.LocalTypes[v]; ok {
					return t
				}
			}
		}
		// A module-level binding has no local slot, so its type comes from the
		// registered global type. This matters for match subjects: an arm's
		// variant name (`fail`) is disambiguated by the SUBJECT's enum type
		// (lowerIf), and with the subject typed as void that lookup fell back
		// to a whole-program variant scan — `fail` exists in two enums, so it
		// resolved to nothing and the arm condition became
		// `icmp eq %tenum_a_res %lv, undef`.
		if raw := l.globalTypes[name]; raw != "" && raw != "void" {
			return l.b.Type(raw)
		}
	case hir.KCond:
		// Ternary `c ? a : b`: derive the result type from its arms. A nested
		// ternary has no inferred type on its HIR node, so falling through to
		// inferredTypeOf would report void and pin the outer result slot to i64
		// even when both arms are str/option/struct.
		i := 0
		for _, c := range l.pkg.Children(n.Id) {
			if i == 1 || i == 2 {
				if t := l.typeOfNode(l.pkg.Node(c)); t != NoType && t != l.voidType {
					return t
				}
			}
			i++
		}
		return l.inferredTypeOf(n)
	case hir.KIndex:
		// array/vec/str element read `a[i]`. The element type is the indexed
		// value's element type (vec -> i64, [N]T -> T, str -> i8) — exactly what
		// lowerExpr's KIndex computes via elementTypeOf. Without this, arithmetic
		// on vec elements (e.g. fe-mul) resolved the infix result type from the
		// index read, which fell through to void and produced `add void`.
		//
		// 🔴 THIS MUST BE A PURE TYPE QUERY. It used to call `l.lowerExpr(arrID)`
		// and then `elementTypeOf` on the resulting value. Because
		// `elementTypeOf(v)` is exactly `elemTypeOfType(typeOf(v))`, lowering the
		// container bought nothing — but it EMITTED INSTRUCTIONS every time any
		// caller asked for an index expression's type. `cmpIndexSafeHint` and
		// `lowerNestedSafeIndex` both do, so `tbl[oob][0]` ended up with the
		// container `tbl[oob]` lowered TWICE: once (bare, unhinted) by the type
		// query and once for real. The duplicate sat in the dominating block
		// unguarded, so the out-of-range nested read crashed before any check.
		// Derive the element type from the container's TYPE instead.
		var arrID int32
		for _, c := range l.pkg.Children(n.Id) {
			arrID = c
			break
		}
		if ct := l.typeOfNode(l.pkg.Node(arrID)); ct != l.voidType && ct != NoType {
			if et := l.elemTypeOfType(l.mod.Type(ct)); et != l.voidType && et != NoType {
				return et
			}
		}
		return l.inferredTypeOf(n)
	case hir.KSlice:
		// sub-slice `a[lo:hi]` yields the same (slice) type as its base.
		// Pure query — see the KIndex note above; the base used to be lowered
		// here only to be discarded.
		var arrID int32
		for _, c := range l.pkg.Children(n.Id) {
			arrID = c
			break
		}
		if t := l.typeOfNode(l.pkg.Node(arrID)); t != l.voidType {
			return t
		}
		return l.inferredTypeOf(n)
	case hir.KStructLit:
		// A struct literal's type is its declared type name (`point { … }` ->
		// "point"). The comptime path needs it to qualify a method call to
		// the method's HIR name ("<ReceiverType>.<method>").
		if name := l.pkg.Str(n.S); name != "" {
			return l.b.Type(name)
		}
		return l.inferredTypeOf(n)
	case hir.KCall:
		// A call expression's type is the callee's (first) result type. The
		// callee lives inside the call's "fn" slot, not on the call node itself.
		fnID := l.slot(n.Id, "fn")
		fnn := l.pkg.Node(fnID)
		if fnn != nil {
			switch fnn.Kind {
			case hir.KIdent:
				callee := l.pkg.Str(fnn.S)
				if callee != "" {
					// Match resolveCallee's alias precedence. A bare std name
					// can collide with another module's function (io.err vs the
					// global err -> err.new alias), so the raw table lookup is
					// not authoritative until aliases and qualified-call vetoes
					// have been considered.
					if _, bound := l.locals[callee]; !bound && !n.Has(hir.FlagQualifiedCall) {
						if target, ok := l.resolveAlias(callee); ok {
							callee = target
						}
					}
					if cid, ok := l.mod.FuncByName[callee]; ok {
						if cf := l.mod.Func(cid); cf != nil {
							resultIdx := 0
							if cf.IsMethod {
								resultIdx = 1
							}
							if len(cf.Results) > resultIdx {
								return cf.Results[resultIdx]
							}
						}
					}
					// Global registration runs before reachability-driven
					// function lowering populates mod.FuncByName. The merged
					// HIR signature is already available through funcNames,
					// including imported aliases.
					if rt := l.resultTypeOfCallee(callee); rt != NoType && rt != l.voidType {
						return rt
					}
				}
			case hir.KDot:
				// Resolve a method from its receiver's static type without
				// lowering the receiver or emitting stray instructions.
				if rt := l.methodResultType(n.Id); rt != NoType && rt != l.voidType {
					return rt
				}
			}
		}
		return l.inferredTypeOf(n)
	case hir.KDot:
		// recv.field: derive the field type from the receiver's struct layout
		// (StructFields). Without this, `p.x + p.y` resolved the infix type from
		// the field-read operand (a KDot), which fell through to void and produced
		// `print unsupported arg type void`.
		fieldName := l.pkg.Str(n.S)
		var recvID int32
		for _, c := range l.pkg.Children(n.Id) {
			recvID = c
			break
		}
		recvT := l.typeOfNode(l.pkg.Node(recvID))
		if rt := l.mod.Type(recvT); rt != nil && rt.Raw != "" {
			if fields, ok := l.mod.StructFields[rt.Raw]; ok {
				for _, fld := range fields {
					if fld.Name == fieldName {
						return l.b.Type(fld.TypeRaw)
					}
				}
			}
		}
	}
	return l.inferredTypeOf(n)
}

// inferredTypeOf resolves a node's type from HIR-inferred/declared type info. It
// is the universal fallback used when structural derivation (typeOfNode of a
// child) yields void — without it, arithmetic on vec elements / indexes / other
// node kinds collapsed to void and produced `add void` / `and void` IR.
func (l *lowerer) inferredTypeOf(n *hir.Node) TypeID {
	raw := l.pkg.InferredType(n.Id)
	if raw == "" {
		raw = l.pkg.Type(n.Type)
	}
	if raw == "" || raw == "void" {
		return l.voidType
	}
	// Enum types lower to i64; map them explicitly so enum-typed values
	// (`mc = e.code()`, `code.io`) get a real scalar type instead of collapsing
	// to void.
	if l.isEnumTypeName(raw) {
		return l.b.Type("i64")
	}
	return l.b.Type(raw)
}

// userFuncBody reports whether name resolves to a function DEFINED by the
// program with a non-empty body. The `#{buildin}` stubs kept in std/fmt.no
// for the removed printf/eprintf parse to a KFuncDef whose body block has no
// children, so an empty body means "this name is the builtin stub", and only
// a real body marks a user function the generic call path can emit.
func (l *lowerer) userFuncBody(name string) bool {
	id, ok := l.funcNames[name]
	if !ok {
		return false
	}
	n := l.pkg.Node(id)
	if n == nil || n.Kind != hir.KFuncDef {
		return false
	}
	bodyID := l.slot(id, "body")
	if bodyID == hir.NoID {
		return false
	}
	b := l.pkg.Node(bodyID)
	return b != nil && b.First != hir.NoID
}

func (l *lowerer) unsupported(funcName, kind, msg string) {
	d := LowerDiag{Func: funcName, Kind: kind, Msg: msg, Line: l.srcLine, Col: l.srcCol}
	if l.mod != nil {
		d.File = l.mod.SourceFile(l.srcFile)
	}
	l.diags = append(l.diags, d)
}

// Trace IDs for user-facing format-interpolation diagnostics. They are
// distinct from the generic s8gh6opt compilation-error ID so looking up the
// code in the catalog points directly at interpolation rules.
const (
	interpExprTraceID = "intpexpr" // expression / call inside `{...}`
	interpVarTraceID  = "intpvar1" // unresolved simple variable or path
	interpFailTraceID = "intpfail" // other interpolation lowering gaps
)

// fmtExprMinusRe matches '-' used as subtraction or unary minus, as opposed to
// the hyphen inside identifiers such as `len-bytes` or `to-str`.
var fmtExprMinusRe = regexp.MustCompile(`(?:^|[\s)\]])-`)

// fmtExprOpRe matches operators that cannot appear in an identifier, so an
// interpolation field containing one is an expression rather than a variable.
var fmtExprOpRe = regexp.MustCompile(`[+*/%&|^!~]|<<|>>|==|!=|<=|>=|&&|\|\|`)

// formatFieldDiagID classifies an unresolved format field for diagnostics.
// Supported path shapes (`a.b`, `hash[i]`, `x.len()`) are treated as unresolved
// variables/paths; arithmetic expressions and calls get the expression code.
func formatFieldDiagID(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return interpFailTraceID
	}
	// A zero-argument method call (`x.len()`) is lowered by lookupFormatValue;
	// if it failed, the receiver/path is the problem, not the call syntax.
	if fmtMethodFieldRe.MatchString(trimmed) {
		return interpVarTraceID
	}
	if strings.Contains(trimmed, "(") || fmtExprMinusRe.MatchString(trimmed) || fmtExprOpRe.MatchString(trimmed) {
		return interpExprTraceID
	}
	return interpVarTraceID
}

// unsupportedFormatField records a user-fixable interpolation error with its
// dedicated trace ID and source span, so the build layer can render an
// actionable message instead of the generic "unsupported construct in MIR
// backend" fallback.
func (l *lowerer) unsupportedFormatField(name string) {
	l.unsupported(l.curFuncName(), "interp-field", name)
	l.diags[len(l.diags)-1].ID = formatFieldDiagID(name)
}

// interpPreview returns a short, safe-to-log snippet of an interpolated string
// literal (the first ~40 runes around the first `{...}`), used in diagnostics
// so a failure is debuggable without dumping huge string constants.
func interpPreview(s string) string {
	i := strings.Index(s, "{")
	if i < 0 {
		return s
	}
	end := i + 40
	if end > len(s) {
		end = len(s)
	}
	return s[i:end]
}

// valueRaw returns the nolang raw type string of a lowered value, or "" if the
// value is invalid/unknown. Used to special-case operations whose legality
// depends on the operand type (e.g. string equality must route through @str_eq
// rather than a direct icmp).
// isNumericValue reports whether v is a scalar number (integer OR float).
//
// The option-promotion of `+ - * / %` under an option-typed target used to be
// gated on KindInt, which silently excluded f64/f32: `v ?f64 = a / b` produced a
// plain `fdiv` and codegen's float option path (the non-finite check) never ran,
// so `1.0 / 0.0` was stored as `ok +Inf`. Floats take the same path now —
// promoting a float arithmetic to `?f64` is what makes `#{overflow=error}`
// (`inferOptionFloatArith`) observable at runtime.
func (l *lowerer) isNumericValue(v ValueID) bool {
	raw := l.valueRaw(v)
	if raw == "int" || strings.HasSuffix(raw, ".int") {
		return true
	}
	if raw == "f64" || raw == "f32" || raw == "float" || raw == "double" {
		return true
	}
	if ty := l.mod.Type(l.valueTypeOf(v)); ty != nil {
		return ty.Kind == KindInt || ty.Kind == KindChar || ty.Kind == KindFloat
	}
	return false
}

func (l *lowerer) valueRaw(v ValueID) string {
	if v <= NoVal {
		return ""
	}
	val := l.mod.Value(v)
	if val == nil {
		return ""
	}
	if t := l.mod.Type(val.Type); t != nil {
		return t.Raw
	}
	return ""
}

// isInlineableLetType reports whether a top-level `let` of the given nolang type
// can be lowered as an executable statement in the synthesized `main`. Types the
// v1 codegen cannot emit (structs, qualified std prelude names like fs.file) are
// excluded so they are not inlined into main (which would produce malformed IR).
func (l *lowerer) isInlineableLetType(raw string) bool {
	switch raw {
	case "i64", "i32", "i16", "i8", "i128", "u64", "u32", "u16", "u8", "u128", "byte",
		// i128/u128 are 128-bit integer lanes (LLVM i128). Excluding them made
		// every top-level `x i128 = <runtime value>` (e.g. `x i128 = i128.MAX`,
		// whose initializer is NOT a foldable literal) fall into the
		// "non-inlineable" branch below and get dropped from the synthesized
		// `main` entirely, so the name never bound and the later read emitted
		// `i128 undef`. Inline them like any other scalar so the OpConst store
		// (emitConst `case "i128"`) materializes the value.
		"bool", "f64", "f32", "double", "str", "txt",
		// `char` is a scalar like any other integer lane (KindChar -> i32) and
		// lowers the same way. Leaving it out made EVERY top-level `x char =
		// <runtime value>` fall into the "non-inlineable" branch below and get
		// dropped from the synthesized `main` entirely, so the name never bound
		// and `print(x)` emitted nothing (codegen skipped the unresolved
		// argument). That is the shape the `s[i]`-returns-char semantics produce
		// all the time (`c char = s[0]`), so it has to inline like any other
		// scalar.
		"char":
		return true
	}
	if len(raw) > 0 && raw[0] == '[' {
		return true // fixed array
	}
	if len(raw) > 0 && raw[0] == '?' {
		return true // option (?i64, ?str, ?vec, ...) — elided to its inner value
	}
	// Registered struct types (user structs + std structs) lower cleanly as
	// inlineable top-level `let` statements: lowerStructLit allocates the local
	// and stores its field initializers, and any unused prelude struct (fs.file
	// for <stdin>/<stdout>/<stderr>) is dead code for the MIR path (print writes
	// to fd 1 directly). vec/option are excluded — their drop is a no-op and
	// their element codegen is incomplete in v1.
	if raw != "vec" && raw != "option" && raw != "%vec" && raw != "%option" {
		base := strings.TrimPrefix(raw, "%")
		if _, ok := l.mod.StructFields[base]; ok {
			// Std prelude structs are namespaced (fs.file, io.reader,
			// err.error, os.utsname, path.path). Their top-level inits
			// (<stdin> = fs.file{...}) carry EMPTY field names in HIR and are
			// dead for the MIR path, so skip them (they stay resolvable as
			// module globals). User structs are unqualified and inline normally.
			if strings.Contains(base, ".") {
				return false
			}
			return true
		}
	}
	// Enum types (`code`, `file-mode`, `file-perm`) lower to i64 and inline
	// cleanly into the synthetic `main`.
	if l.isEnumTypeName(raw) {
		return true
	}
	// TAGGED enums (`e-res`, `e-num`) are `%tenum_<name>` aggregates, not
	// scalars, but a top-level binding of one lowers exactly like a
	// function-local one: the variant constructor allocates the slot and stores
	// tag + payload. They are NOT in StructFields, so before this branch they
	// fell into the "non-inlineable, not a registered struct" case below and the
	// whole `let` was dropped from the synthetic `main` — every later read then
	// lowered to `undef`:
	//
	//	e-num { hi(v i64), lo }
	//	a e-num = lo            ; dropped
	//	take(a)                 -> store %tenum_e_num undef + call
	//
	// Consequence was silent, not loud: the argument slot holds whatever the
	// stack did, so the match could take ANY arm — `tests/tagged-enum-alias.no`
	// printed the ok-arm text for its `fail` cases and finally died with
	// `signal: bus error` when the garbage payload was used as a `str`.
	// An enum initialised from a CALL (`a e-num = hi(42)`) never hit this,
	// because letValueIsCall's branch above inlines it unconditionally.
	if _, ok := l.mod.TaggedEnums[strings.TrimPrefix(raw, "%")]; ok {
		return true
	}
	return false
}

// enumTypeKey resolves an enum type spelling to its metadata key. Imported
// enums may be referenced through a module-qualified name while their metadata
// retains the bare key, or referenced bare inside their defining module while
// the merged metadata key is qualified. Bare names prefer the current module;
// otherwise they must identify exactly one qualified enum.
func (l *lowerer) enumTypeKey(raw string) (string, bool) {
	return l.enumTypeKeyInModule(raw, l.curMod)
}

// enumTypeKeyInModule resolves a source-level enum spelling relative to the
// module that produced it. Call-result provenance must use the CALLEE's module,
// not the consumer's: two imported modules may define enums with the same bare
// name and different variant orders.
func (l *lowerer) enumTypeKeyInModule(raw, module string) (string, bool) {
	if raw == "" || len(l.enumVariants) == 0 {
		return "", false
	}
	if _, ok := l.enumVariants[raw]; ok {
		return raw, true
	}
	if i := strings.LastIndex(raw, "."); i >= 0 {
		bare := raw[i+1:]
		if _, ok := l.enumVariants[bare]; ok {
			return bare, true
		}
		return "", false
	}
	if module != "" {
		qualified := module + "." + raw
		if _, ok := l.enumVariants[qualified]; ok {
			return qualified, true
		}
	}
	match := ""
	for key := range l.enumVariants {
		i := strings.LastIndexByte(key, '.')
		if i < 0 || key[i+1:] != raw {
			continue
		}
		if match != "" {
			return "", false
		}
		match = key
	}
	return match, match != ""
}

// isEnumTypeName reports whether raw resolves to a known enum metadata key.
func (l *lowerer) isEnumTypeName(raw string) bool {
	_, ok := l.enumTypeKey(raw)
	return ok
}

// enumVariantValue resolves an enum variant reference ("code.io") to its
// zero-based discriminant value. The receiver segment must be a known enum name.
func (l *lowerer) enumVariantValue(key string) (int64, bool) {
	if l.enumVariants == nil {
		return 0, false
	}
	if i := strings.LastIndex(key, "."); i >= 0 {
		enum := key[:i]
		variant := key[i+1:]
		if variants, ok := l.enumVariants[enum]; ok {
			for idx, v := range variants {
				if v == variant {
					return int64(idx), true
				}
			}
		}
	}
	return 0, false
}

// enumVariantValueOf resolves the bare variant name `variant` against the enum
// type `enumRaw`, returning its zero-based discriminant. enumTypeKey handles
// both module-qualified references to bare metadata and bare references inside
// a module whose merged metadata key is qualified.
func (l *lowerer) enumVariantValueOf(enumRaw, variant string) (int64, bool) {
	if enumRaw == "" || variant == "" || l.enumVariants == nil {
		return 0, false
	}
	key, ok := l.enumTypeKey(enumRaw)
	if !ok {
		return 0, false
	}
	variants := l.enumVariants[key]
	for idx, v := range variants {
		if v == variant {
			return int64(idx), true
		}
	}
	return 0, false
}

// enumArmFieldValue projects a tagged-enum variant pattern's field name onto
// the matched subject's payload slot. It applies only while an arm body is
// being lowered (armVariant set by the arm's condition), and only when the
// name really is one of that variant's fields. The subject is the arm's `it`
// binding, which the parser always emits as the first statement of an arm.
func (l *lowerer) enumArmFieldValue(name string) (ValueID, bool) {
	if l.armVariant == nil || l.armEnum == nil || name == "" || name == "it" {
		return NoVal, false
	}
	fi, mapped := l.armPayloadNames[name]
	if !mapped {
		fi = enumFieldIndex(l.armVariant, name)
	}
	if fi < 0 || fi >= len(l.armVariant.Fields) {
		return NoVal, false
	}
	// This arm DESTRUCTURED the field to `name` (`ok(v) ->`): read the binding.
	// It already owns the payload the extraction moved out of the enum's union,
	// so projecting the field again would create a SECOND owner of one buffer
	// and both drops would free it (trace/BPT trap: `ok(v str) -> print(v)`).
	// The binding is also the value the arm body must see when a preceding
	// nested match has cleared `armVariant` — reading it here keeps both paths
	// on the same value.
	if l.armBoundNames[name] {
		if v, ok := l.locals[name]; ok {
			return v, true
		}
	}
	if v, ok := l.armPayloadValues[name]; ok {
		return v, true
	}
	subj := l.itSrc
	if subj == NoVal {
		// No `let it` seen (an arm whose body does not start with the
		// synthetic binding): fall back to the `it` local itself.
		if v, ok := l.locals["it"]; ok {
			subj = v
		}
	}
	if subj == NoVal {
		return NoVal, false
	}
	// The subject's declared type is NOT checked against the enum here: an
	// arm's `it` slot is shared across arms of the same match (and across
	// matches in a function), so it may still carry the first arm's type.
	// The arm's own variant table is authoritative — it was resolved from the
	// subject in the arm's condition.
	if subj == NoVal {
		return NoVal, false
	}
	ft := l.b.Type(l.armVariant.Fields[fi])
	if ft == NoType || ft == l.voidType {
		return NoVal, false
	}
	fv := l.b.Emit(OpEnumField, ft, []ValueID{subj}, "")
	l.mod.Insts[len(l.mod.Insts)-1].Int = l.layoutCg().enumFieldOffset(l.armVariant, fi)
	if l.armPayloadValues == nil {
		l.armPayloadValues = make(map[string]ValueID)
	}
	l.armPayloadValues[name] = fv
	return fv, true
}

// enumArmPositionalExtract lowers the synthetic `it.fN` initializer emitted for
// a multi-field tagged-enum pattern. It deliberately accepts only the compiler's
// positional form; ordinary source-level reads use lowerEnumPayloadFieldRead.
func (l *lowerer) enumArmPositionalExtract(n *hir.Node) (ValueID, bool) {
	if n == nil || n.Kind != hir.KDot || l.armVariant == nil || l.armEnum == nil {
		return NoVal, false
	}
	prop := l.pkg.Str(n.S)
	if len(prop) < 2 || prop[0] != 'f' {
		return NoVal, false
	}
	fi, err := strconv.Atoi(prop[1:])
	if err != nil || fi < 0 || fi >= len(l.armVariant.Fields) {
		return NoVal, false
	}
	children := l.pkg.Children(n.Id)
	if len(children) != 1 {
		return NoVal, false
	}
	recv := l.pkg.Node(children[0])
	if recv == nil || recv.Kind != hir.KIdent || l.pkg.Str(recv.S) != "it" {
		return NoVal, false
	}
	subj := l.itSrc
	if subj == NoVal {
		if v, ok := l.locals["it"]; ok {
			subj = v
		}
	}
	if subj == NoVal {
		return NoVal, false
	}
	ft := l.b.Type(l.armVariant.Fields[fi])
	if ft == NoType || ft == l.voidType {
		return NoVal, false
	}
	fv := l.b.Emit(OpEnumField, ft, []ValueID{subj}, "")
	l.mod.Insts[len(l.mod.Insts)-1].Int = l.layoutCg().enumFieldOffset(l.armVariant, fi)
	return fv, true
}

// plainEnumVariantValue resolves a bare variant name of a PLAIN (payload-less)
// enum to its discriminant. The expected type at the site is tried first; when
// it is not an enum name (a plain enum value is just an i64 in MIR, and a match
// arm's subject carries no hint at all) the name is resolved globally, but only
// if it is unique across all enums — an ambiguous name resolves to nothing
// rather than picking an arbitrary enum.
func (l *lowerer) plainEnumVariantValue(name string) (int64, bool) {
	if raw := l.typeHintRaw(); raw != "" {
		if val, ok := l.enumVariantValueOf(raw, name); ok {
			return val, true
		}
	}
	if raw := l.armEnumPrefer; raw != "" {
		if val, ok := l.enumVariantValueOf(raw, name); ok {
			return val, true
		}
	}
	// A plain enum value lowers to i64, so its declared enum type is usually
	// absent from the MIR type hint. Inside an imported module, prefer a unique
	// variant declared by that module before considering global ambiguity. For
	// example, value.truth.unknown must win over the unrelated err.code.unknown.
	if l.curMod != "" {
		prefix := l.curMod + "."
		var val int64
		found := false
		for en, vs := range l.enumVariants {
			if !strings.HasPrefix(en, prefix) {
				continue
			}
			for i, vn := range vs {
				if vn != name {
					continue
				}
				if found {
					return 0, false // ambiguous within the current module
				}
				val, found = int64(i), true
			}
		}
		if found {
			return val, true
		}
	}
	if l.enumVariants == nil || len(l.localEnums) == 0 {
		return 0, false
	}
	var val int64
	found := false
	for en, vs := range l.enumVariants {
		// Only the program's OWN enums participate in the global fallback.
		// std's variant names (found / removed / ok / ...) collide with
		// ordinary identifiers far too often to match them speculatively.
		if !l.localEnums[en] {
			continue
		}
		for i, vn := range vs {
			if vn != name {
				continue
			}
			if found {
				return 0, false // ambiguous across enums
			}
			val, found = int64(i), true
		}
	}
	return val, found
}

// recordLocalEnumType remembers the plain-enum type before MIR flattens its
// value to i64. Keying by ValueID keeps shadowed match-arm bindings independent.
func (l *lowerer) recordLocalEnumType(v ValueID, raw string) {
	raw = ty.StripOptionRaw(raw)
	if v <= NoVal || !l.isEnumTypeName(raw) {
		return
	}
	if l.localEnumTypes == nil {
		l.localEnumTypes = map[ValueID]string{}
	}
	l.localEnumTypes[v] = raw
}

// lowerBareEnumVariant resolves a match-arm variant reference with NO receiver.
// The parser desugars `m: { read -> ... }` (m: file-mode) into the condition
// `m == read`, where `read` is a bare KIdent carrying no type — HIR cannot say
// which enum it belongs to, so `lowerIdent` fell through to an unresolved
// placeholder and emitted `const void`, producing
// `icmp eq i64 %lv, undef` (verified: MIR `fs.open` compared opts.mode against
// undef instead of 0/1/2/3, so every file mode took the WRONG branch — the
// runtime trap behind the fs-open family).
//
// The enum type comes from the SIBLING operand (`m`), which is a real value
// of an enum-typed slot. Only a genuinely free identifier qualifies: a bound
// local is a value, not a variant.
func (l *lowerer) lowerBareEnumVariant(nd, sibling *hir.Node) (ValueID, bool) {
	if nd == nil || nd.Kind != hir.KIdent {
		return NoVal, false
	}
	name := l.pkg.Str(nd.S)
	if name == "" {
		return NoVal, false
	}
	// A bound local shadows any same-named variant (`read` as a variable).
	if _, isLocal := l.locals[name]; isLocal {
		return NoVal, false
	}
	if sibling == nil {
		return NoVal, false
	}
	enumRaw := ""
	switch sibling.Kind {
	case hir.KIdent:
		if sv, ok := l.locals[l.pkg.Str(sibling.S)]; ok {
			enumRaw = l.localEnumTypes[sv]
			if enumRaw == "" {
				if ty := l.mod.Type(l.valueTypeOf(sv)); ty != nil {
					enumRaw = ty.Raw
				}
			}
		}
	}
	if enumRaw == "" {
		if raw := l.pkg.Type(sibling.Type); raw != "" {
			enumRaw = raw
		}
		if enumRaw == "" {
			enumRaw = l.pkg.InferredType(sibling.Id)
		}
	}
	if enumRaw == "" {
		if st := l.typeOfNode(sibling); st != NoType && st != l.voidType {
			if ty := l.mod.Type(st); ty != nil {
				enumRaw = ty.Raw
			}
		}
	}
	if enumRaw == "" {
		return NoVal, false
	}
	enumRaw = ty.StripOptionRaw(enumRaw)
	v, ok := l.enumVariantValueOf(enumRaw, name)
	if !ok {
		// The sibling's MIR type is the enum's underlying i64, so it no longer
		// names the enum; fall back to a globally unique variant name.
		v, ok = l.plainEnumVariantValue(name)
	}
	if !ok {
		return NoVal, false
	}
	return l.b.EmitInt(OpConst, l.b.Type("i64"), v, ""), true
}

// letValueIsCall reports whether a top-level KLet's value expression is a
// function call (rather than a literal/struct-literal initializer).
func (l *lowerer) letValueIsCall(n *hir.Node) bool {
	for _, c := range l.pkg.Children(n.Id) {
		cn := l.pkg.Node(c)
		return cn != nil && cn.Kind == hir.KCall
	}
	return false
}

// isUnsafeInlineType reports whether a top-level `let` of the given type should
// NOT be inlined into the synthetic `main` because the v1 codegen cannot emit it
// as a statement (vec/option/slice element codegen is incomplete). Scalars,
// structs and enums inline safely.
func (l *lowerer) isUnsafeInlineType(raw string) bool {
	switch {
	case raw == "vec", raw == "option", raw == "%vec", raw == "%option":
		return true
	case strings.HasPrefix(raw, "[]"), strings.HasPrefix(raw, "%vec"), strings.HasPrefix(raw, "%option"):
		return true
	}
	return false
}

// letTypeRaw recovers the static type of a top-level KLet so the synthesizer
// can decide whether to inline it into the synthetic `main`. n.Type / the
// inferred type cover most cases, but std prelude lets (e.g. <stdin> =
// fs.file{...}) carry NO recoverable type on the KLet node — only the
// value expression knows (a KStructLit whose n.S is the struct name, or a
// plain literal). Recovering it lets us skip non-inlineable prelude lets
// instead of inlining a malformed `%fs_file` into main.
func (l *lowerer) letTypeRaw(n *hir.Node) string {
	if raw := l.pkg.Type(n.Type); raw != "" {
		return raw
	}
	if raw := l.pkg.InferredType(n.Id); raw != "" {
		return raw
	}
	for _, c := range l.pkg.Children(n.Id) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		// A unary prefix operator does not change the binding's type: `-7` is
		// an i64, `~b` is whatever `b` is, `!flag` is a bool. Without this
		// descent, `letTypeRaw` returned "" for EVERY unannotated negative
		// literal, which is not a cosmetic gap: the module-global registration
		// loop skips a `let` whose raw type is "" (hir2mir.go ~1292), while the
		// inlining loop skips the same `let` because it carries FlagModuleConst
		// with a foldable initializer (~928) — so the binding was materialised
		// by NEITHER path and every function that read it got a void `const`:
		//
		//	FNV-OFFSET = -3750763034362895579
		//	hashmap-str-tmpl.hash = (key str) (idx i64) { h = FNV-OFFSET ... }
		//	  -> EmitLLVM: move src slot v20 -> v18
		//
		// That single shape broke EVERY map, because std/collection/map.no's
		// hash starts from FNV-OFFSET (measured on a pristine HEAD build).
		// The folded constant already knows the type (foldConstText has a
		// KPrefix case); this only teaches the raw-type query the same thing.
		for hops := 0; cn != nil && cn.Kind == hir.KPrefix && hops < 8; hops++ {
			next := hir.NoID
			for _, cc := range l.pkg.Children(cn.Id) {
				next = cc
				break
			}
			if next == hir.NoID {
				cn = nil
				break
			}
			cn = l.pkg.Node(next)
		}
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KStructLit:
			return l.pkg.Str(cn.S) // struct name, e.g. "fs.file"
		case hir.KCall:
			// An unannotated call-initialized global (notably an imported
			// constructor) takes its type from the callee's HIR result.
			if rt := l.typeOfNode(cn); rt != NoType && rt != l.voidType {
				if typ := l.mod.Type(rt); typ != nil && typ.Raw != "" && typ.Raw != "void" {
					return typ.Raw
				}
			}
		case hir.KStrLit:
			return "str"
		case hir.KCharLit:
			// A char literal is a `char` (i32 code point), NOT a str. This
			// fallback previously mapped it to "str", which mistyped any
			// top-level `c = 'A'` whose type could not be recovered elsewhere.
			return "char"
		case hir.KIntLit:
			return "i64"
		case hir.KFloatLit:
			return "f64"
		case hir.KBoolLit:
			return "bool"
		}
	}
	return ""
}

// isIntLitText reports whether txt is a bare integer literal token LLVM can
// parse as an i128 immediate: decimal digits or a 0x/0X hex body, with no sign
// (a leading '-' is a KPrefix over the literal, never part of this text). Used
// to decide whether a KIntLit's original token text can stand in for its
// (possibly truncated) int64 Val when lowering a 128-bit constant.
func isIntLitText(txt string) bool {
	if txt == "" {
		return false
	}
	body := txt
	if len(txt) > 2 && txt[0] == '0' && (txt[1] == 'x' || txt[1] == 'X') {
		body = txt[2:]
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
			if len(body) == len(txt) {
				return false // hex digit in a decimal literal
			}
		default:
			return false
		}
	}
	return true
}

// intLitNeeds128 decides whether a KIntLit must lower as a 128-bit constant,
// returning the nolang raw to use ("i128"/"u128") or "" to keep the normal i64
// lane. It fires when (a) the surrounding binding's declared type hint is
// i128/u128, or (b) the literal's own token text is an integer that does NOT
// fit a 64-bit lane at all (BitLen > 64) yet still fits 128 bits. A bare
// literal is always non-negative, so values with BitLen in (64, 127] become
// i128 and BitLen 128 (i.e. [2^127, 2^128)) become u128.
//
// The BitLen > 64 threshold is deliberate: constants in (int64max, uint64max]
// (BitLen <= 64) are the domain of pre-existing u64/i64 code — sha512's K
// constants and `mask64 u64 = 18446744073709551615` — which relied on the
// 64-bit lane and must keep the old lowering. Only genuinely-wider-than-64-bit
// literals are reclassified here, so this never regresses 64-bit arithmetic.
func (l *lowerer) intLitNeeds128(n *hir.Node) string {
	if l.typeHint != NoType && l.typeHint != l.voidType {
		if ty := l.mod.Type(l.typeHint); ty != nil && (ty.Raw == "i128" || ty.Raw == "u128") {
			return ty.Raw
		}
	}
	txt := strings.TrimSpace(l.pkg.Str(n.S2))
	if txt == "" || !isIntLitText(txt) {
		return ""
	}
	base := 10
	if len(txt) > 2 && txt[0] == '0' && (txt[1] == 'x' || txt[1] == 'X') {
		base = 16
		txt = txt[2:]
	}
	txt = strings.ReplaceAll(txt, "_", "")
	bi, ok := new(big.Int).SetString(txt, base)
	if !ok {
		return ""
	}
	// Fits a 64-bit lane (including the u64 range above int64max): keep the
	// pre-existing lowering so u64/i64 code such as sha512 is unaffected.
	if bi.BitLen() <= 64 {
		return ""
	}
	// Genuinely wider than 64 bits: a bare literal is non-negative, so BitLen
	// 128 means [2^127, 2^128) which only an unsigned i128 lane can hold; anything
	// wider (BitLen > 128) does not fit 128 bits and stays on the old path.
	switch {
	case bi.BitLen() <= 127:
		return "i128"
	case bi.BitLen() == 128:
		return "u128"
	}
	return ""
}

// intLitTypeFromHint returns the DECLARED integer type name of the current type
// hint, so an integer literal can be emitted with the exact type its binding
// declares. Returns "" when the hint is absent or not an integer — the default
// `typeOfNode` lowering is then correct.
//
// It fixes the byte-overflow bug: `a byte = 250` must emit OpConst typed byte so
// subsequent byte arithmetic runs in i8 and wraps at 8 bits. Previously every
// KIntLit defaulted to i64 regardless of the hinted binding type, causing
// `250+10` to feed `add i64` whose result never truncated.
//
// 🔴 It must return the RAW name (u16 stays "u16", byte stays "byte"), NOT the
// LLVM type name. Type("u16") and Type("i16") both lower to i64, so the LLVM
// width is unaffected — but the resulting value's Raw carries the signedness
// into the enclosing binding's LocalTypes, and the narrow-wrap decision
// (wrapIntToStorage -> isUnsignedRaw) reads it back. Returning "i16" for a u16
// hint therefore erased the unsignedness of every narrow intermediate: inside
// `u16.sqrt`, `mid = (lo + hi) / 2` computed 1+32767 = 32768, truncated it to
// i16 and SIGN-extended to -32768, so the binary search never terminated
// (`no test test-std/src/math.no` spun forever printing "division by zero")
// while u16.MAX/2 and friends silently returned wrong values.
func (l *lowerer) intLitTypeFromHint() string {
	if l.typeHint == NoType || l.typeHint == l.voidType {
		return ""
	}
	ty := l.mod.Type(l.typeHint)
	if ty == nil || ty.Kind != KindInt {
		return ""
	}
	return ty.Raw
}

// floatLitTypeFromHint mirrors intLitTypeFromHint for floating literals. A
// bare `0.1` is structurally f64, but when the assignment target is f32 (or
// ?f32) the literal must be materialised at binary32 width — otherwise the
// store into an LLVM `float` slot reinterprets the double bit pattern and
// prints garbage. With native f32 this is the literal-side half of width
// agreement (arithmetic coercion is the other half).
func (l *lowerer) floatLitTypeFromHint() string {
	if l.typeHint == NoType || l.typeHint == l.voidType {
		return ""
	}
	ty := l.mod.Type(l.typeHint)
	if ty == nil {
		return ""
	}
	raw := ty.Raw
	if ty.Kind == KindOption {
		if et := l.mod.Type(ty.Elem); et != nil && et.Kind == KindFloat {
			raw = et.Raw
		}
	}
	if raw != "f32" && raw != "f64" && raw != "float" && raw != "double" {
		return ""
	}
	return raw
}

// ---- function lowering ----

// funcSigRaw builds a `fn(p0,p1,...)(r0,r1,...)?` type string from a HIR
// function definition's parameter and result nodes. This is used by lowerExpr's
// KIdent branch to create a KindFunc-typed value when a function name is used
// as a value (passed as an argument to another function). The string must
// match the format ty.Parse expects for `fn(...)`.
func (l *lowerer) funcSigRaw(hirID int32) string {
	var params, results []string
	for _, c := range l.pkg.Children(hirID) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KParam:
			if t := l.pkg.Type(cn.Type); t != "" {
				params = append(params, t)
			}
		case hir.KResult:
			if t := l.pkg.Type(cn.Type); t != "" {
				results = append(results, t)
			}
		}
	}
	sig := "fn(" + strings.Join(params, ",") + ")"
	if len(results) > 0 {
		sig += "(" + strings.Join(results, ",") + ")"
	}
	return sig
}

func (l *lowerer) lowerFunction(name string, hirID int32) {
	l.lowered[name] = true
	// Which module owns this function — the scope of the alias self-module
	// carve-out (see resolveAlias). Owners carries the merge's per-statement
	// module tag; the qualified-name fallback covers HIR that predates it.
	l.curMod = l.pkg.Owners[hirID]
	if l.curMod == "" {
		if i := strings.LastIndexByte(name, '.'); i > 0 {
			l.curMod = name[:i]
		}
	}
	// Reset the deferred merge-continuation map for this function. Block IDs
	// are unique per module, but clearing avoids stale cross-function entries
	// and keeps ensureReturn's lookup scoped to the current function.
	l.contTargets = make(map[BlockID]BlockID)
	// Reset the declared-type table
	// signedness lookup for unsigned division must not leak across functions).
	l.localTypes = make(map[string]*ty.Type)
	l.localEnumTypes = make(map[ValueID]string)
	// A function-level `#{overflow=...}` annotation is the default overflow
	// mode for every arithmetic instruction in this function; per-statement
	// annotations OR on top of it in lowerStmt.
	l.funcOvfAnnotated = false
	l.stmtOvfAnnotated = false
	l.stmtOvfMode = ""
	n := l.pkg.Node(hirID)
	if n != nil {
		// Give parameter/prologue instructions a location even before any
		// statement or expression sets a more precise span.
		fid := l.pkg.FileOf(hirID)
		if fid != hir.NoID {
			l.srcFile = l.mod.InternSourceFile(l.pkg.Str(fid))
		}
		l.b.SetSourcePos(n.Line, n.Col, l.srcFile)
	}
	if n != nil && n.Flags&ovfFlagMask != 0 {
		l.funcOvfAnnotated = true
	}

	var params []ValueID
	var paramNames []string
	var paramTypes []TypeID
	var results []TypeID
	var resultNames []string
	var resultVals []ValueID
	for _, c := range l.pkg.Children(hirID) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KParam:
			pt := l.typeOfNode(cn)
			pv := l.b.Param(l.pkg.Str(cn.S), pt)
			params = append(params, pv)
			paramNames = append(paramNames, l.pkg.Str(cn.S))
			paramTypes = append(paramTypes, pt)
		case hir.KResult:
			rt := l.typeOfNode(cn)
			rv := l.b.Param(l.pkg.Str(cn.S), rt)
			// The result parameter is a real LLVM parameter (the caller-passed
			// out-pointer), so it must appear in params as well as ResultParams.
			params = append(params, rv)
			results = append(results, rt)
			resultNames = append(resultNames, l.pkg.Str(cn.S))
			resultVals = append(resultVals, rv)
		}
	}
	isExtern := n.Kind == hir.KExtern
	fid := l.b.NewFunc(name, params, results, isExtern)
	if isExtern {
		if _, sym := l.pkg.AnnotationString(hirID, "sym"); sym != "" {
			if f := l.mod.Func(fid); f != nil {
				f.CSymbol = sym
			}
		}
	}
	l.curFunc = fid
	// Scope module-binding resolution to this function's own module ("" = the
	// main program, which includes the synthetic main and any top-level
	// statement sequence lowered into it). See globalVisible.
	l.curOwner = l.pkg.Owners[hirID]
	l.curRecv = NoVal
	// For a method, `self` is the first KResult (an out-param the caller
	// passes by pointer so mutations propagate).  It is the implicit
	// receiver that `.field` accesses resolve to when the KDot has no
	// explicit receiver child.  Before the self-to-Result refactor, self
	// was the first KParam and lived at params[0]; now it is the first
	// result value.
	if n.Has(hir.FlagMethod) && len(resultVals) > 0 {
		l.curRecv = resultVals[0]
	}
	l.locals = map[string]ValueID{}
	l.elemPlaces = map[string]elemPlace{}
	l.borrowValues = map[ValueID]bool{}
	l.constLocals = map[string]comptimeVal{}
	l.constLocalWrites = map[string]int{}
	l.reassignedNames = map[string]bool{}
	l.shadowedResults = map[string]ValueID{}
	l.shadowAssigned = map[string]ValueID{}
	l.movedSlots = map[ValueID]bool{}
	l.paramVals = map[ValueID]bool{}
	// l.globalVals is deliberately NOT reset here: it indexes module bindings,
	// which outlive every function (initialised once on the lowerer).
	// Build l.locals: each KParam/KResult name maps to its value. The params
	// slice is built in HIR children order (interleaving KParam and KResult),
	// so a simple index loop over paramNames is wrong when KResult (self)
	// precedes KParam children. Instead, iterate params in order and match
	// names from paramNames (for KParam) and resultNames (for KResult).
	{
		pIdx := 0 // index into paramNames
		rIdx := 0 // index into resultNames
		for _, c := range l.pkg.Children(hirID) {
			cn := l.pkg.Node(c)
			if cn == nil {
				continue
			}
			switch cn.Kind {
			case hir.KParam:
				if pIdx < len(paramNames) {
					l.locals[paramNames[pIdx]] = params[pIdx+rIdx]
					l.paramVals[params[pIdx+rIdx]] = true
					l.recordLocalEnumType(params[pIdx+rIdx], l.pkg.Type(cn.Type))
					// Record the DECLARED raw type for unsigned division.
					if pt := l.mod.Type(paramTypes[pIdx]); pt != nil && pt.T.IsInteger() && pt.T.IsUnsigned() {
						l.localTypes[paramNames[pIdx]] = pt.T
					}
					pIdx++
				}
			case hir.KResult:
				if rIdx < len(resultNames) {
					l.locals[resultNames[rIdx]] = params[pIdx+rIdx]
					l.recordLocalEnumType(params[pIdx+rIdx], l.pkg.Type(cn.Type))
					rIdx++
				}
			}
		}
	}
	f := l.mod.Func(fid)
	if f != nil {
		f.ResultParams = resultVals
		// `f (a ..T)` — record variadicness so emitCallBody knows to pack the
		// trailing scalar arguments into the []T spread parameter instead of
		// relying on an arg-count heuristic that explicit out-param actuals
		// make ambiguous.
		f.Variadic = n.Has(hir.FlagVariadic)
		// Mark method functions so codegen passes the receiver by reference
		// (aliases the caller's self pointer instead of copying into a local
		// alloca). Without this, mutating std methods (vec.insert/remove/…)
		// silently discard self mutations under the MIR backend.
		if n.Has(hir.FlagMethod) && len(results) > 0 {
			f.IsMethod = true
			f.Receiver = results[0]
		}
	}
	for i, rn := range resultNames {
		l.locals[rn] = resultVals[i]
		if f != nil {
			f.LocalTypes[resultVals[i]] = results[i]
		}
	}

	// A result parameter IS the caller's storage — readable AND writable for
	// EVERY type, scalar included (`f ≈ (args..., c mut T)`; `z = f()` lends z).
	// Do NOT zero-initialize result params in the prologue: that would clobber
	// the caller's old value on a borrowed call and break in-place reuse of
	// scalar accumulators/flags (`c, _ = f()` repeatedly).
	//
	// Deterministic zero on a fresh binding is the CALLER's job: emitCall's
	// non-borrowing `%cres` temporary is zeroed by emitBorrowSafeZero before
	// the call (codegen.go), so a result only assigned in one branch still
	// reads as the type's default (false/0/null) on the fall-through path.

	bodyID := l.slot(hirID, "body")
	// Pre-scan the function body for reassignments so that a local whose first
	// `let` folds to a constant is NOT recorded in constLocals when it is later
	// reassigned — otherwise the constant leaks into an unrelated comparison
	// and corrupts runtime control flow (see reassignedNames).
	if bodyID != hir.NoID {
		l.scanReassignedNames(bodyID)
	}
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	l.ensureReturn(fid)
}

// writebackShadowedResults publishes the final value of every named result that
// was re-declared in the body with an explicit payload annotation back into its
// out-param slot. See the shadowedResults field for the motivating case.
func (l *lowerer) writebackShadowedResults() {
	for name, rp := range l.shadowedResults {
		val, ok := l.locals[name]
		if !ok || val == NoVal || val == rp {
			continue
		}
		// Publish only a real payload of this result's option type. A `?=`
		// propagation let (`result = __unwrap_N`, whole option) re-binds the
		// same name and therefore lands in shadowedResults as well, but its
		// value is the OPERAND's option (`?json.value` seeding a `?i64`), not
		// a payload. Publishing it here would wrap it in `ok()` at every
		// fall-through exit of the function — including paths that never
		// executed the statement — reading an undefined slot and reporting
		// `ok(0)` instead of nil (json.pool.get-key on a missing key; the
		// failure cluster in test-std/src/json.no, noml.no, pool.no, ...).
		// Those options already reached the out-param through the arm's own
		// move (codegen's optPropagateState carries tag + boxed err across
		// payload types), so there is nothing left to publish.
		if paly := l.resultOptionPayloadRaw(rp); paly != "" {
			vt := l.valueTypeOf(val)
			if vt == NoType || vt == l.voidType || l.typeRaw(vt) != paly {
				continue
			}
		}
		// Publish CONDITIONALLY: only when this path actually assigned the
		// payload (shadowAssigned). The exit writeback runs on merge blocks that
		// several paths reach — `url-info.get-query` falls out of its search
		// loop after `val = nil`, but the last registered payload came from an
		// arm that never executed, so publishing unconditionally wrapped a
		// zeroed slot and reported ok('') for a miss. The flag turns the
		// publish into `if assigned { rp = ok(payload) }`; otherwise rp keeps
		// whatever whole-option value the body stored (nil, err, ...).
		if fl, assigned := l.shadowAssigned[name]; assigned && fl != NoVal {
			keep := l.b.NewBlock("shadow-keep")
			pub := l.b.NewBlock("shadow-pub")
			l.b.Terminate(OpCondBr, []ValueID{fl}, []BlockID{pub, keep}, "")
			l.b.SetBlock(pub)
			wrapped := l.wrapOptionIfNeeded(l.valueTypeOf(rp), val)
			l.b.EmitMoveIntoTransfer(rp, wrapped, l.transferForMoveInto(rp, wrapped))
			l.b.Terminate(OpBr, nil, []BlockID{keep}, "")
			l.b.SetBlock(keep)
			continue
		}
		val = l.wrapOptionIfNeeded(l.valueTypeOf(rp), val)
		l.b.EmitMoveIntoTransfer(rp, val, l.transferForMoveInto(rp, val))
	}
}

// markShadowAssigned records that this path assigns `val` as the payload of the
// shadowed result `name`. It allocates the per-name bool slot on first use and
// stores true into it, so writebackShadowedResults only publishes on paths where
// the payload was really built. Assignments of a non-payload value (nil / err /
// a whole option) are ignored — those go straight into the out-param and the
// publish must not overwrite them.
func (l *lowerer) markShadowAssigned(name string, val ValueID) {
	if name == "" || val == NoVal {
		return
	}
	rp, shadowed := l.shadowedResults[name]
	if !shadowed {
		return
	}
	paly := l.resultOptionPayloadRaw(rp)
	if paly == "" {
		return
	}
	vt := l.valueTypeOf(val)
	if vt == NoType || vt == l.voidType || l.typeRaw(vt) != paly {
		return
	}
	bt := l.b.Type("bool")
	if bt == NoType {
		return
	}
	fl, ok := l.shadowAssigned[name]
	if !ok {
		// A value that is only ever a move DESTINATION gets no alloca (codegen
		// allocates per instruction Dst), so the flag starts life as a `false`
		// constant: that gives it a defining instruction, its own zero-initialised
		// slot, and the correct initial value in one step. It MUST be defined in
		// the function's ENTRY block, not where the assignment happens: the first
		// assignment usually sits inside a loop, and an alloca emitted there is
		// re-executed (and re-zeroed) every iteration — the stack grows per
		// iteration and the flag forgets earlier assignments.
		entry := l.b.CurBlock
		if f := l.mod.Func(l.curFunc); f != nil && f.Entry != NoBlock {
			entry = f.Entry
		}
		saved := l.b.CurBlock
		l.b.SetBlock(entry)
		fl = l.b.EmitInt(OpConst, bt, 0, "")
		l.b.SetBlock(saved)
		if fl == NoVal {
			return
		}
		l.shadowAssigned[name] = fl
	}
	l.b.EmitMoveInto(fl, l.b.EmitInt(OpConst, bt, 1, ""))
}

// isResultParamSlot reports whether `v` is one of the current function's named
// result out-params. Used to keep the bare-`err.err` wrapping (see
// wrapBareErrForOptionTarget) to RESULT assignments: an ordinary option local is
// wrapped by the generic wrapOptionIfNeeded at its own store site, while a
// match arm's synthetic `it` binding must keep the bare error value it was just
// peeled from (wrapping it re-types `it` as the subject's ?T and `it.msg()`
// then dispatches on the OK element — "unknown callee i64.msg").
func (l *lowerer) isResultParamSlot(v ValueID) bool {
	if v == NoVal {
		return false
	}
	f := l.mod.Func(l.curFunc)
	if f == nil {
		return false
	}
	for _, rp := range f.ResultParams {
		if rp == v {
			return true
		}
	}
	return false
}

// resultOptionPayloadRaw returns the raw payload type of an option-typed result
// out-param, or "" when `rp` is not an option (nothing to guard).
func (l *lowerer) resultOptionPayloadRaw(rp ValueID) string {
	rt := l.valueTypeOf(rp)
	if rt == NoType || rt == l.voidType {
		return ""
	}
	mt := l.mod.Type(rt)
	if mt == nil || mt.Kind != KindOption || mt.T == nil {
		return ""
	}
	raw := mt.T.ElemRaw()
	if raw == "" || raw == "void" {
		return ""
	}
	return raw
}

// namedOptionResultPayload reports whether `name` is the current function's
// named result parameter of type `?Payload`. It returns the out-param slot and
// the payload type, so both the annotated `v []T = ...` form and the plain
// `v = ...` assignment form can construct the result in place.
//
// Why both forms need this: an option-typed result slot is a `{tag, payload}`
// aggregate. Assigning a bare payload into it with `EmitMoveInto` overwrites
// the tag with the payload's first word, and every later `v.push(x)` peels +
// CLONES the payload into a temporary, discarding the mutation. Giving the
// name an independent payload-typed slot and writing back at function exit
// avoids both failures.
func (l *lowerer) namedOptionResultPayload(name string) (ValueID, TypeID, bool) {
	if name == "" {
		return NoVal, NoType, false
	}
	slot, ok := l.locals[name]
	if !ok || slot == NoVal {
		return NoVal, NoType, false
	}
	f := l.mod.Func(l.curFunc)
	if f == nil {
		return NoVal, NoType, false
	}
	isResult := false
	for _, rp := range f.ResultParams {
		if rp == slot {
			isResult = true
			break
		}
	}
	if !isResult {
		return NoVal, NoType, false
	}
	rt := l.valueTypeOf(slot)
	if rt == NoType || rt == l.voidType {
		return NoVal, NoType, false
	}
	mt := l.mod.Type(rt)
	if mt == nil || mt.Kind != KindOption || mt.T == nil {
		return NoVal, NoType, false
	}
	raw := mt.T.ElemRaw()
	if raw == "" || raw == "void" {
		return NoVal, NoType, false
	}
	pt := l.b.Type(raw)
	if pt == NoType || pt == l.voidType {
		return NoVal, NoType, false
	}
	return slot, pt, true
}

// lhsInferredBuiltinCall reports whether id is a call to one of the builtins
// (with-len / with-cap / with-len-cap, ...) whose result type comes from the
// assignment's left-hand side. For such a call the normal left-hand-side hint
// would be the option type `?T`; constructing a result in place needs the
// payload type `T` instead.
func (l *lowerer) lhsInferredBuiltinCall(id int32) bool {
	if id == hir.NoID {
		return false
	}
	n := l.pkg.Node(id)
	if n == nil || n.Kind != hir.KCall {
		return false
	}
	fn := l.pkg.Node(l.slot(id, "fn"))
	if fn == nil || fn.Kind != hir.KIdent {
		return false
	}
	return lhsInferredBuiltins[l.pkg.Str(fn.S)]
}

func (l *lowerer) ensureReturn(fid FuncID) {
	f := l.mod.Func(fid)
	if f == nil {
		return
	}
	for _, bid := range f.Blocks {
		blk := l.mod.Block(bid)
		if blk == nil || blk.Term != nil {
			continue
		}
		// Auto-terminate every function body block that lacks an explicit
		// terminator. For functions with a result parameter (the Nolang
		// result-var convention) OpReturn writes the result param back to the
		// caller's out-pointer and then `ret void`; for void functions it is just
		// `ret void`. Extern functions have no body, so skip them.
		if f.IsExtern {
			continue
		}
		l.b.SetBlock(bid)
		if target, ok := l.contTargets[bid]; ok && target != NoBlock {
			// This merge/continuation block was registered by lowerIf/lowerFor
			// to fall through to the enclosing continuation (loop body -> update
			// block; nested match arm -> outer merge). Branch there instead of
			// returning, so control flow continues correctly past an `if` whose
			// merge is not the function's final block.
			l.b.Terminate(OpBr, nil, []BlockID{target}, "")
		} else {
			l.writebackShadowedResults()
			l.b.Terminate(OpReturn, nil, nil, "")
		}
	}
}

func (l *lowerer) lowerBlock(blockID int32) ValueID {
	var last ValueID
	for _, c := range l.pkg.Children(blockID) {
		l.stmtVal = NoVal
		l.lowerStmt(c)
		last = l.stmtVal
		// `return` / `break` / `continue` 结束这条语句序列：它们之后的同级语句
		// 不可达，必须丢弃，不能继续降到同一个 MIR 块里。
		//
		// WHY THIS IS A CORRECTNESS FIX, NOT TIDYING. `Builder.Terminate` only
		// writes `blk.Term`; it does not open a new block, and `emitBlock` emits
		// a block's instructions FIRST and its terminator LAST. So a statement
		// after the return landed in that same block, ahead of the `ret`, and
		// executed anyway:
		//
		//     d = 0
		//     return        ; ← ret written, but the next store still ran
		//     d = 1
		//
		// Comptime folding hid it: evalConst already stops at KReturn, so pure
		// constant functions folded to the right answer. Only unfoldable ones —
		// those with loops — showed it: `a = () (d i64) { d = 0; return; d = 1 }`
		// answered 0 with folding on and 1 with NOLANG_COMPTIME=0.
		//
		// The check is on the STATEMENT KIND, deliberately not on "does the
		// current block already have a terminator": structured statements
		// (if/match/loops) legitimately end with a terminated block and then
		// continue in a join block, so a block-state check discarded live code.
		if n := l.pkg.Node(c); n != nil {
			switch n.Kind {
			case hir.KReturn, hir.KBreak, hir.KContinue:
				return last
			}
		}
	}
	return last
}

func (l *lowerer) curFuncName() string {
	if f := l.mod.Func(l.curFunc); f != nil {
		return f.Name
	}
	return ""
}

// globalVisible reports whether the module binding `name` may be resolved from
// the function currently being lowered.
//
// A module binding belongs to the module that DECLARES it (hir.Package.Owners;
// "" = the main program). The main program and the std library are separate
// scopes: a std module function must never bind a bare identifier to a
// main-program binding. The alternative — resolving by name across the whole
// merged program — is what made a std module's private local silently
// overwrite the user's data:
//
//	n = 7 / i = 9 / m = 11
//	print('n={n}') / print('i={i}') / print('m={m}')   ->  7 / 0 / 11
//
// std's fmt-parse-spec declares its own `i`, and because the script's `i = 9`
// had been promoted to the module global `@i`, the std function's `i = 0`
// stored straight into the user's binding. With the scope in place the std
// function simply gets a fresh local, which is what it always meant.
//
// WHY THE STD SIDE IS *NOT* SCOPED PER-FILE. std is one shared namespace, not
// one namespace per file, and the merge in build/transpiler.go makes that
// explicit in two ways that a strict owner equality would break:
//
//   - cross-file reads are normal and are written QUALIFIED in the source.
//     std/net/tls.no does `tls-server-keys.TLS-SERVER-RSA-N[i]`, and the
//     qualifier is flattened to a bare `ident` before MIR ever sees it, so the
//     reader (`tls`) and the declarer (`tls-server-keys`) differ. Requiring
//     equality made that reference resolve to void and every TLS server test
//     failed to codegen ("index slot: value id N (type void) has no slot").
//   - cross-module constants are DEDUPED BY NAME — the merge keeps only the
//     first `let` of a name and drops later ones ("跨模組同名常量去重", e.g.
//     FNV-OFFSET in both collection/map.no and collection/static-hashmap.no).
//     The surviving binding carries the FIRST module's owner, so the second
//     module's own functions would be locked out of their own constant.
//
// So the boundary that is enforced is the one that matters: main-program state
// is private to the main program.
//
// Note the main-program half is the same principle prefixCollidingFunctions
// already applies to function NAMES ("主程序與模組同名時，模組側讓位"): a bare
// name is a local concern of one module, never a channel into another module's
// state.
func (l *lowerer) globalVisible(name string) bool {
	if _, isGlobal := l.globals[name]; !isGlobal {
		return false
	}
	// "" = the main program (its top-level statements are lowered into the
	// synthetic main, which carries no owner). A binding owned by the main
	// program is invisible to a std module function.
	if l.globalOwners[name] == "" && l.curOwner != "" {
		return false
	}
	return true
}

// isModuleGlobalValue reports whether v is the materialized storage of a
// top-level binding. Qualified reads such as alg.VALUE lower directly to that
// storage even though their HIR shape is KDot rather than KIdent.
func (l *lowerer) isModuleGlobalValue(v ValueID) bool {
	if v == NoVal {
		return false
	}
	for _, global := range l.globals {
		if global == v {
			return true
		}
	}
	return false
}

// intBitsOfRaw returns the DECLARED bit width of a nolang integer type name,
// or 0 when raw is not a builtin integer type. MIR flattens scalars to i64 at
// runtime (see unsignedIntWidth), but the declared width is what decides
// whether a binding-time conversion widens (allowed) or narrows (refused).
// Aliases / structs / unions return 0: their Kind is already filtered by the
// caller, and an unknown width must not authorise a narrowing conversion.
func intBitsOfRaw(raw string) int {
	switch raw {
	case "i8", "u8", "byte":
		return 8
	case "i16", "u16":
		return 16
	case "i32", "u32":
		return 32
	case "i64", "u64", "usize":
		return 64
	case "i128", "u128":
		return 128
	}
	return 0
}

// isIntLaneRaw reports whether `raw` is a value living on MIR's INTEGER lane:
// either a built-in integer, or a scalar newtype alias that expands to one
// (`fd = i64`).
//
// The alias needs the extra step because it is interned as its OWN type — a
// std alias arrives module-qualified (`fs.fd`) with Kind == KindStruct — yet
// in the emitted IR it is a bare i64: every integer raw lowers to the same
// i64 slot (see llvmTypeOf's KindInt branch), so a whole-lane move is
// well-typed regardless of which integer raw the value was declared with.
//
// Used by the module-global write-back gate, which must not let a value that
// is materially an integer fall into the "new local" path merely because its
// declared raw differs from the global's.
func (l *lowerer) isIntLaneRaw(raw string) bool {
	if intBitsOfRaw(raw) != 0 {
		return true
	}
	if u := l.expandTypeAlias(raw); u != raw {
		return intBitsOfRaw(u) != 0
	}
	return false
}

// ownedGlobalRebind reports whether `name` = `val` is an unambiguous rebind of
// the heap-owning module binding `gv`.
//
// "Unambiguous" is the whole point: inside a user function the same spelling can
// mean "declare a local and shadow the global" (tests/number.no's `test-clamp`
// writes `x = 5` while the script has `x u32 = 100`). Two shapes remove that
// ambiguity and nothing else does:
//
//   - a GLOBAL-STYLE name (uppercase / `_X`): the syntax itself says "module
//     binding", so read and write cannot target different storage;
//   - the entry (`main`, explicit or synthesised): a top-level `G = v` is the
//     script rebinding its own binding, there is no enclosing scope to shadow.
//
// The RHS type must match exactly. Unlike integers, owned types have no
// `<src>.to-<dst>` contract (no `str.to-txt`, no `[]i64.to-[]u8`), so a mismatch
// has no defined answer here and is left to the fresh-slot path.
func (l *lowerer) ownedGlobalRebind(name string, gv, val ValueID) bool {
	if name == "" || gv <= NoVal || val <= NoVal || !l.globalVisible(name) {
		return false
	}
	if l.curFuncName() != "main" && !isGlobalStyleName(name) {
		return false
	}
	gvt := l.valueTypeOf(gv)
	return gvt != NoType && gvt != l.voidType && gvt == l.valueTypeOf(val)
}

// storeOwnedGlobal overwrites an OWNED module binding, returning false when `gv`
// holds no heap and the caller should fall back to the plain move.
//
// Three things happen, and each has a failure mode it prevents:
//
//  1. release the OLD content exactly once. @str_free / @vec_free already skip
//     cap==0 and null, which is precisely the spelling a constant-initialised
//     global carries (foldStrLitConst writes cap=0 over a .rodata backing array),
//     so the drop is a no-op for `VERSION = '...'` and a real free otherwise. No
//     flag is needed to tell the two apart.
//  2. hand the new value over with the SAME clone-vs-move decision used for
//     locals (transferForMoveInto): a borrow read clones, an owned local moves.
//  3. record a moved owned source in movedSlots so a later rebind of that local
//     does not free the buffer the global now owns (that would leave @G dangling
//     and free a live buffer twice, at exit).
//
// A global has no scope-exit drop of its own (insertDrops keys on inst.Dst, and a
// module binding is not the Dst of any instruction), so the final content is
// released by the NEXT overwrite or never — the same lifetime rule the scalar
// globals already follow.
func (l *lowerer) storeOwnedGlobal(gv, val ValueID) bool {
	if gv <= NoVal || val <= NoVal || val == gv || !l.isOwnedLocal(gv) {
		return false
	}
	if !l.movedSlots[gv] {
		l.b.EmitVoid(OpDrop, []ValueID{gv}, "")
	}
	tr := l.transferForMoveInto(gv, val)
	l.b.EmitMoveIntoTransfer(gv, val, tr)
	l.carryAsyncResType(gv, val)
	if tr == TransferAuto && l.isOwnedLocal(val) {
		l.movedSlots[val] = true
	}
	return true
}

// intConvCallee returns the name of the conventional conversion method
// `<srcRaw>.to-<dstRaw>` — but only when it exists AND its contract holds
// exactly: receiver == srcRaw, single result == dstRaw (never an option), no
// extra parameters. Otherwise "" (the caller then falls back to its previous
// behaviour and never silently narrows without a method).
//
// This is the "assignment target type is known ⇒ look up to-T" rule. Numeric
// conversions use methods; KCast is reserved for FFI pointer casts. Two
// registries are consulted, in this order:
//
//  1. l.funcNames — real, user-visible Nolang methods (a user-defined
//     `u16.to-i64`, or any non-`#{buildin}` std method). Their signature is
//     checked through the HIR nodes so a same-named method with a different
//     shape (e.g. `str.to-i64`, which returns `?i64`) is rejected.
//  2. builtin.FindBuiltinMethod — `#{buildin}` stubs are STRIPPED from the
//     merged program (build/transpiler_inject.go stripBuiltinStubs), so they
//     never appear in funcNames; their real emission lives in Go
//     (src/builtin/strconv.go) and is dispatched by method name in codegen.
func (l *lowerer) intConvCallee(srcRaw, dstRaw string) string {
	if srcRaw == "" || dstRaw == "" || srcRaw == dstRaw {
		return ""
	}
	// Aliases / unions / structs / char: intBitsOfRaw == 0. Converting those is
	// out of scope (union aliases must keep their monomorphised member type).
	if intBitsOfRaw(srcRaw) == 0 || intBitsOfRaw(dstRaw) == 0 {
		return ""
	}
	callee := srcRaw + ".to-" + dstRaw
	// Self-recursion guard: a method NAMED X.to-Y whose own body binds
	// `v Y = .` (or assigns `out = .`) would otherwise call itself. Only the
	// callee's own body is affected; `i32.to-str`'s `v i64 = .` still benefits
	// from `i32.to-i64`.
	if f := l.mod.Func(l.curFunc); f != nil {
		if f.Name == callee || strings.HasSuffix(f.Name, "."+callee) {
			return ""
		}
	}
	// (1) real Nolang method
	if _, ok := l.funcNames[callee]; ok {
		params := l.paramRawTypesOfCallee(callee) // [0] is self
		res := l.resultTypesOfCallee(callee)
		if len(params) == 1 && params[0] == srcRaw && len(res) == 1 && l.typeRaw(res[0]) == dstRaw {
			return callee
		}
		return ""
	}
	// (2) #{buildin} conversion
	if bm := builtin.FindBuiltinMethod(callee); bm != nil &&
		bm.LLVMConv != nil && len(bm.Params) == 0 && len(bm.Return) == 1 &&
		bm.ReceiverType.String() == srcRaw && bm.Return[0].String() == dstRaw {
		return callee
	}
	return ""
}

// intConvValue lowers `v` through the conventional `<src>.to-<dst>` method
// when one satisfies intConvCallee. ok=false means the caller must keep its
// own path (implicit OpMove widening); it is never an error.
func (l *lowerer) intConvValue(v ValueID, dst TypeID, srcRaw, dstRaw string) (ValueID, bool) {
	callee := l.intConvCallee(srcRaw, dstRaw)
	if callee == "" {
		return v, false
	}
	l.enqueueCallee(callee) // no-op for builtins, real work for Nolang methods
	if d := l.b.EmitCallMulti([]TypeID{dst}, []ValueID{v}, callee); len(d) > 0 && d[0] != NoVal {
		return d[0], true
	}
	return v, false
}

// convertForDeclaredTarget applies the `<src>.to-<dst>` contract when the
// TARGET slot type is a concrete integer and the value carries a different
// integer type. Returns val unchanged when no such method exists, so callers
// keep their own fallback (implicit widening, or a rejection upstream).
//
// This is the one place the "assignment target type is known" rule is spelled
// out; the three assignment shapes (new binding, local re-binding, module-level
// write-back) all funnel through it.
func (l *lowerer) convertForDeclaredTarget(val ValueID, dst TypeID) ValueID {
	if val == NoVal || dst == NoType || dst == l.voidType {
		return val
	}
	dty := l.mod.Type(dst)
	if dty == nil || dty.Kind != KindInt {
		return val
	}
	vt := l.valueTypeOf(val)
	if vt == NoType || vt == l.voidType || vt == dst {
		return val
	}
	vty := l.mod.Type(vt)
	if vty == nil || vty.Kind != KindInt || vty.Raw == dty.Raw {
		return val
	}
	if conv, ok := l.intConvValue(val, dst, vty.Raw, dty.Raw); ok {
		return conv
	}
	return val
}

// unsignedIntWidth returns the bit width of an unsigned nolang raw integer
// type, or 0 when raw is not an unsigned integer type. MIR flattens every
// integer to i64, so u64/u128 are reported as 64 (no wider representation
// exists at runtime).
func unsignedIntWidth(raw string) int {
	switch raw {
	case "byte", "u8":
		return 8
	case "u16":
		return 16
	case "u32":
		return 32
	case "u64", "u128":
		return 64
	}
	return 0
}

// narrowDeclaredIntConst reinterprets an integer constant as the DECLARED
// integer type `raw`: truncate to that type's width, then extend back to the
// i64 lane the way the type's signedness demands (sign-extend for i16/i32,
// zero-extend for u16/u32).
//
// This is exactly what the conventional `<wider>.to-<raw>` method computes, so
// it keeps the two materialisation paths of a declared-type binding in
// agreement:
//
//	x i32 = 5000000000      ; top-level  → constant-folded global
//	f = () { x i32 = 5000000000 }  ; local → i64.to-i32 call at runtime
//
// Both must denote 705032704. Widths >= 64 (i64/u64/usize) and non-integer
// raws are returned unchanged: the literal is already on its own lane.
func narrowDeclaredIntConst(v int64, raw string) int64 {
	bits := intBitsOfRaw(raw)
	if bits <= 0 || bits >= 64 {
		return v
	}
	mask := uint64(1)<<uint(bits) - 1
	u := uint64(v) & mask
	if unsignedIntWidth(raw) == 0 && u>>uint(bits-1) == 1 {
		return int64(u | ^mask) // sign-extend
	}
	return int64(u)
}

// foldUnsignedIntConst converts a NEGATIVE integer constant into the value it
// denotes under the two's-complement bit pattern of an unsigned target type
// (e.g. -1 as byte becomes 255). Non-negative constants are returned unchanged.
//
// This is the codegen half of the checker's constant-conversion rule for
// `x byte = -1`: MIR flattens scalar integers to i64, so without the fold a
// byte-typed binding would store i64 -1 and read back as -1, while the same
// literal stored into a []byte element (truncated to i8, printed via zext)
// reads back as 255. Folding at the assignment makes both agree.
func foldUnsignedIntConst(v int64, width int) int64 {
	if v >= 0 || width <= 0 {
		return v
	}
	if width > 64 {
		width = 64
	}
	mask := uint64(1)<<uint(width) - 1
	return int64(uint64(v) & mask)
}

// tryUnsignedLitFold lowers an integer literal (optionally negated, e.g. -1)
// that is being assigned to a binding declared with the unsigned raw integer
// type raw. The constant is folded into the target's value range so the stored
// value matches unsigned semantics — `b byte = -1` stores 255, not -1.
//
// Returns (value, true) on success and (NoVal, false) when the node is not a
// negative integer literal, raw is not an unsigned integer type, or the fold is
// a no-op (u64/u128, where i64 cannot represent values above 2^63).
func (l *lowerer) tryUnsignedLitFold(nodeID int32, raw string) (ValueID, bool) {
	w := unsignedIntWidth(raw)
	if w == 0 || nodeID == hir.NoID {
		return NoVal, false
	}
	n := l.pkg.Node(nodeID)
	if n == nil {
		return NoVal, false
	}
	var val int64
	switch n.Kind {
	case hir.KIntLit:
		val = n.Val
	case hir.KPrefix:
		// `-1` lowers as KPrefix("-") over KIntLit(1).
		if l.pkg.Str(n.S) != "-" {
			return NoVal, false
		}
		operand := hir.NoID
		for _, c := range l.pkg.Children(n.Id) {
			operand = c
			break
		}
		if operand == hir.NoID {
			return NoVal, false
		}
		on := l.pkg.Node(operand)
		if on == nil || on.Kind != hir.KIntLit {
			return NoVal, false
		}
		val = -on.Val
	default:
		return NoVal, false
	}
	if val >= 0 {
		return NoVal, false
	}
	folded := foldUnsignedIntConst(val, w)
	if folded == val {
		return NoVal, false
	}
	// Keep the i64 MIR type: scalar integer bindings are flattened to i64
	// regardless of their declared width, so emitting a byte-typed constant
	// here would diverge from every other byte assignment path.
	return l.b.EmitInt(OpConst, l.b.Type("i64"), folded, ""), true
}

// lowerStmt lowers one statement node, tracking the statement-level
// `#{overflow=...}` annotation scope. A statement carrying an overflow
// annotation — or one nested inside an annotated statement, or any statement
// of an annotated function — makes every arithmetic instruction it lowers
// carry Inst.OvfAnnotated, which codegen consults to skip the option-wrapping
// runtime overflow check. The accompanying Inst.OvfMode records WHICH value
// the annotation asks for on overflow; without it codegen would still emit a
// bare add and every mode would degrade to wrap.
func (l *lowerer) lowerStmt(id int32) {
	defer l.useNodeSpan(id)()
	saved := l.stmtOvfAnnotated
	savedMode := l.stmtOvfMode
	if n := l.pkg.Node(id); n != nil && n.Flags&ovfFlagMask != 0 {
		l.stmtOvfAnnotated = true
		if mode := overflowModeFromFlags(n.Flags); mode != "" {
			l.stmtOvfMode = mode
		}
	}
	l.lowerStmtInner(id)
	l.stmtOvfAnnotated = saved
	l.stmtOvfMode = savedMode
}

func (l *lowerer) lowerStmtInner(id int32) {
	l.stmtVal = NoVal
	n := l.pkg.Node(id)
	if n == nil {
		return
	}
	switch n.Kind {
	case hir.KChanSend:
		// ch <- v : enqueue a copy of v. The deep copy that keeps the ring
		// independent of the sender's value is emitted by the codegen
		// (emitChanSend), NOT here — a clone lowered here would be an ordinary
		// owned local of this block and the scope-exit drop would free the
		// buffer the ring just kept.
		chID := l.slot(id, "chan")
		valID := l.slot(id, "value")
		if chID == hir.NoID || valID == hir.NoID {
			l.unsupported(l.curFuncName(), "chan-send", "missing chan/value operand")
			break
		}
		chV := l.lowerExpr(chID)
		if chV == NoVal {
			break
		}
		valV := l.lowerExpr(valID)
		if valV == NoVal {
			break
		}
		l.b.EmitVoid(OpChanSend, []ValueID{chV, valV}, "")
	case hir.KLet:
		name := l.pkg.Str(n.S)
		// A re-declaration without a new type (`z ?T = f(...)` where z already
		// exists) is an assignment to the existing variable, so the call's
		// writable group borrows that slot. Fresh declarations still use a
		// temporary result slot: they have no old value to lend.
		// borrowSlot is the pre-existing slot this name's initializer lends to
		// the call's writable result group. When the call is actually borrowed,
		// its result value IS this slot (EmitCallMultiBorrowed returns the
		// targets verbatim) — the callee writes the caller's storage directly.
		// The new-binding path below must then NOT emit another read-as-move of
		// that slot: the move creates a second heap-owning value whose drop
		// frees the slot's payload while the slot itself still points at it,
		// so the next borrow reads a dangling buffer (double free). Concretely,
		// `C-OLD = f(h)` with a module-level str C-OLD used to lower to
		//   %8(C-OLD) = call f(%7)   ; BorrowOutSlots
		//   %9 = move %8 <-          ; second owner
		//   drop(%9)                 ; frees @C-OLD's payload
		// and three calls aborted tests/no-diff.no.
		borrowSlot := NoVal
		if name != "" && name != "_" {
			if init := l.letInitNode(n); init != nil && init.Kind == hir.KCall {
				borrowSlot = l.borrowTargetByName(name)
				l.setCallOutTarget(init.Id, borrowSlot)
			}
		}
		// `_ = expr` is an explicit DISCARD, not a reusable local binding.
		// Keeping one local named `_` typed from the FIRST discard makes every
		// later `_ = expr` an EmitMoveInto rebind into that same slot, so the
		// end-of-scope drop is chosen by the FIRST value's type. With
		// heterogeneous ?T payloads that is a type pun: e.g. `?s` boxes its
		// payload (slot 0 = box pointer) while `?[]i64` stores the %vec inline
		// (slot 0 = len). Dropping the latter with the former's helper calls
		// free(len) -> SIGSEGV (tests/uninit-output.no printed everything then
		// crashed on the final drop). Give each discard its own fresh binding
		// keyed by the HIR node id: each gets its own type and its own drop,
		// which also stops the first four values leaking on overwrite.
		// `__` cannot be written in Nolang source, so no user name can collide.
		// The checker still sees `_ = expr` on the AST (it consumes the option),
		// so diagnostics are unchanged.
		if name == "_" {
			name = fmt.Sprintf("__discard_%d", id)
		}
		// Preserve a plain enum's source type before its value is flattened to
		// i64. Defer until the binding has selected its final slot; KLet has
		// several ownership-sensitive early exits.
		enumRaw := l.pkg.Type(n.Type)
		if enumRaw == "" {
			enumRaw = l.pkg.InferredType(n.Id)
		}
		defer func() {
			if slot, ok := l.locals[name]; ok {
				l.recordLocalEnumType(slot, enumRaw)
			}
		}()
		// Record the binding's DECLARED raw type (needed later to pick
		// `udiv`/`urem` for unsigned division — MIR flattens integers to i64
		// and loses the u64-ness of the lowered value). Only set when the
		// declaration actually carries an unsigned type; reassignments (no
		// type annotation) leave the earlier entry intact.
		if name != "" {
			if t := l.pkg.TypeRef(n.Type); t.IsInteger() && t.IsUnsigned() {
				l.localTypes[name] = t
			}
		}
		// `#{embed='path'}` binding (`DATA []byte`): the bytes are embedded at
		// compile time. Materialize the binding as a module-level `%vec` global
		// whose data pointer targets a private constant byte array, exactly as
		// the legacy backend does (build/llvm/generator.go). The MIR path had NO
		// embed handling at all, so DATA silently became an empty slice
		// (test-embed printed "embed len: 0", then an out-of-bounds read).
		if data := l.pkg.EmbedDataOf(id); len(data) > 0 && name != "" {
			l.lowerEmbedBinding(name, data)
			break
		}
		var val ValueID = NoVal
		// errArmPayload marks `val` as the arm's err PAYLOAD (an `err.err` peeled
		// out of the matched option by the `raw == "err"` branch below). Such a
		// value is the final binding — it must NOT be re-wrapped into the
		// subject's option type, or `err -> it.msg()` dispatches on `?i64` and
		// peels the option to its OK payload (i64), i.e. "unknown callee i64.msg".
		errArmPayload := false
		var childID int32
		// fromCapture records that the value came from the exprSink capture
		// below; freshCapture additionally records that the binding did not
		// exist yet, so the capture slot IS the binding (until a type
		// conversion replaces it — see the late rebind after the conversions).
		var fromCapture, freshCapture bool
		// Publish the binding's declared type as a hint while lowering the
		// value expression. Builtins like with-len/with-cap declare an empty
		// return list (the result type comes from the LHS), so without this
		// hint their call lowers to void, the variable never gets bound, and
		// every later read of it cascades into "unresolved identifier".
		l.typeHint = l.typeOfNode(n)
		// hintDeclared separates a hint the PARENT supplied (a typed binding, a
		// callee's parameter, a result type) from one inferred over this very
		// expression. It matters for `err(...)`, whose meaning depends on the
		// expected type: a FRESH `e = err('boom')` has no expected type, and
		// the only hint available is the parser's `?<argtype>` guess — which is
		// exactly the option-variant reading the alias must override.
		l.hintDeclared = l.pkg.Type(n.Type) != ""
		// Unannotated in-place construction of a named option result. In HIR,
		// `v = with-cap(n)` inside `f = (...) (v ?[]i64) { ... }` is a KLet
		// with NO type annotation, not a KAssign. Without this detection the
		// existing-slot override below hints with-cap with `?[]i64`, builds
		// the option layout, and every later `v.push` mutates a CLONE that is
		// never returned. Treat it like the annotated `v []i64 = with-cap(n)`
		// form: hint with the payload type and give the name its own slot.
		unannotatedRP, unannotatedPayload, unannotatedResult := NoVal, NoType, false
		if l.pkg.Type(n.Type) == "" {
			if _, already := l.shadowedResults[name]; !already {
				unannotatedRP, unannotatedPayload, unannotatedResult = l.namedOptionResultPayload(name)
			}
			if unannotatedResult {
				initNode := l.letInitNode(n)
				if initNode == nil || !l.lhsInferredBuiltinCall(initNode.Id) {
					unannotatedResult = false
				} else {
					l.typeHint = unannotatedPayload
					l.hintDeclared = true
				}
			}
		}
		// A RE-ASSIGNMENT's type is the existing binding's, not the RHS's
		// inferred one. `x ?i64` followed by `x = err('boom')` carries no type
		// on the second KLet, so the hint came from inference — and once
		// `err(...)` is inferable (global.no's `@ std/err.new err`) it infers
		// the error STRUCT while the binding is still ?i64. Left alone the hint
		// says "not an option", `err('boom')` lowers to the aliased constructor,
		// and a 72-byte struct is stored into a ?i64 slot: the match then reads
		// a garbage tag. The declared binding wins for every reassignment.
		//
		// BUT this override is ONLY for re-assignments, which carry NO declared
		// type on the KLet node. A name collision that DOES carry an explicit
		// annotation is a fresh typed declaration shadowing the old binding —
		// e.g. a named result parameter `v ?[]i64` shadowed in the body by
		// `v []i64 = with-cap(n)` (the idiomatic named-result construction).
		// Overriding its `[]i64` hint with the result slot's `?[]i64` made
		// with-cap build the option (str-long) layout: `v.push(x)` then wrote
		// into the wrong slot and the returned vector stayed empty.
		if name != "" && l.pkg.Type(n.Type) == "" && !unannotatedResult {
			if slot, ok := l.locals[name]; ok {
				t := l.valueTypeOf(slot)
				// A SHADOWED result param: `l.locals[name]` is the payload
				// construction slot (`v = true` in an arm), so its type says
				// "not an option". The name's declared type is the OUT-PARAM's
				// `?T`, and that is what the RHS must be lowered against —
				// otherwise `v = err('x')` reads the hint as the payload type,
				// skips the err-variant constructor, and stores the bare
				// err.err struct into the option (tag = first code byte = ok).
				if rp, shadowed := l.shadowedResults[name]; shadowed {
					if rt := l.valueTypeOf(rp); rt != NoType && rt != l.voidType {
						t = rt
					}
				}
				if t != NoType && t != l.voidType {
					l.typeHint = t
					l.hintDeclared = true
				}
			}
		}
		// A re-assignment to an already-declared binding (e.g. a result
		// parameter like `val = with-cap(.len)` inside a std method) carries
		// NO declared type on the KLet node. Fall back to the existing
		// local's type so the LHS-inferred builtin still gets a real result
		// type instead of lowering to void and dropping the assignment.
		if (l.typeHint == NoType || l.typeHint == l.voidType) && name != "" {
			if slot, ok := l.locals[name]; ok {
				if t := l.valueTypeOf(slot); t != NoType && t != l.voidType {
					l.typeHint = t
				}
			}
		}
		// An unnormalized option arm can repeat the raw matched expression in
		// its synthetic `let it = ...` instead of naming a typed ?T temporary.
		// Recover the option type from the arm condition so the repeated safe
		// index is wrapped, then peel its payload below.
		armOptionType := NoType
		itDeclared := l.pkg.Type(n.Type)
		itPayload := ""
		if itDeclared != "" && itDeclared != "err" && itDeclared != "nil" {
			if ot := l.mod.Type(l.armOptionType); ot != nil && ot.Kind == KindOption && ot.T != nil {
				itPayload = ot.T.ElemRaw()
			}
		}
		if name == "it" && (n.Flags&hir.FlagArmBinding != 0 || n.Flags&hir.FlagSynthetic != 0) &&
			l.armOptionType != NoType && (itDeclared == "" || (itDeclared != "err" && itDeclared != "nil" && itDeclared != itPayload)) {
			// The arm's subject option type WINS over a declared type on the
			// synthetic `let it`. The parser records `it` once per function, so
			// a second `<- ch:` with a different element type carries the FIRST
			// loop's payload spelling (`str` for a `?i64` subject). Trusting it
			// bit-cast the option instead of peeling it, and the bound value
			// read as 0 (tests/chan-it-types.no). The peel below re-derives the
			// real payload from the subject value; err/nil arms never reach here
			// (l.armOptionType is NoType for them, so their `err`/`nil` markers
			// still apply).
			armOptionType = l.armOptionType
			l.typeHint = armOptionType
			l.hintDeclared = true
		}
		for _, c := range l.pkg.Children(id) {
			childID = c
			cn := l.pkg.Node(c)
			// A `match`/`if` used as an EXPRESSION value: `r = subject: { arms }`
			// or `r = if cond { a } else { b }`. MIR is statement-oriented and
			// lowerExpr rejects control flow in expression position (returns
			// NoVal), so `r` was never bound and `print(r)` printed nothing. Lower
			// the if as a STATEMENT and capture each arm's final value into a
			// shared slot (l.exprSink); `r` then aliases that slot. Only the FIRST
			// arm creates the slot (typed from its value); later arms store into
			// the same slot. Statement-mode matches (`{ cond -> ... }`) and
			// ordinary `if` uses never set l.exprCapture, so they are unaffected
			// (no regression of the existing MATCH tests). Nested match guards
			// (`ok(it > 127) -> ...`) are themselves if-chains; lowerStmt recurses
			// with capture active, so their arms converge into the same slot.
			if cn != nil && cn.Kind == hir.KIf && name != "" {
				savedCap := l.exprCapture
				savedInit := l.exprSinkInit
				l.exprCapture = true
				l.exprSink = NoVal
				// Seed for a path that produces no value (see exprSinkInit).
				// A re-assignment keeps the binding's current value; a fresh
				// binding has none and falls back to the slot's zero.
				l.exprSinkInit = NoVal
				if old, ok := l.locals[name]; ok {
					l.exprSinkInit = old
				}
				l.lowerIf(cn)
				if l.exprSink != NoVal {
					// Report the captured slot as this statement's value. Without
					// it `val` stayed NoVal, the "declaration with no
					// initializer" zero-fill below fired (it only needs the
					// DECLARED type, which an annotated `b i64 = <match>` has),
					// and the rebind path then moved that zero into the very slot
					// the arms had just filled — the captured match value was
					// silently replaced by 0:
					//
					//   b i64 = o: { ok -> it  -> }   ; b == 0
					//   b     = o: { ok -> it  -> }   ; b == it  (no declared type,
					//                                 ;  so the zero-fill never fired)
					val = l.exprSink
					fromCapture = true
					if _, exists := l.locals[name]; exists {
						// Re-binding an existing slot — a result parameter
						// (`out = <match>`) or a reassignment. The sink is a
						// temporary: aliasing it here would repoint the NAME and
						// leave the real slot (and the out-parameter write-back)
						// untouched, which is how `out = o: { ok -> it  -> }`
						// returned 0 while the identical local-binding form
						// worked. The rebind path below moves the value in.
					} else if l.globalVisible(name) && n.Flags&hir.FlagArmBinding == 0 {
						// MODULE-LEVEL binding: do NOT alias the name to the
						// capture sink. Aliasing it makes the name a fresh
						// LOCAL, so the `globalVisible` write-back below is
						// never reached and the module slot is never stored —
						// the same "read and write target different storage"
						// defect the write-back path was added for, only via
						// the match-expression spelling of the right-hand side:
						//
						//   CNT i64 = 0
						//   bump = () { CNT = CNT + 1: { ok -> it  -> CNT } }
						//
						// `bump()` left @CNT at 0 (measured; the unwrapped value
						// only ever landed in the sink). D6 forces this spelling
						// — plain `CNT = CNT + 1` is an option-into-plain type
						// error — so every real global accumulator hits it.
						// Leave `val` = the sink and let the write-back store it
						// into the global; reads then reload @CNT (correct).
					} else {
						l.locals[name] = l.exprSink
						freshCapture = true
					}
					if f := l.mod.Func(l.curFunc); f != nil {
						if _, ok := f.LocalTypes[l.exprSink]; !ok {
							f.LocalTypes[l.exprSink] = l.valueTypeOf(l.exprSink)
						}
					}
				} else {
					// All arms side-effecting / no value produced: bind a zero so
					// later reads don't cascade to "unresolved identifier".
					l.locals[name] = l.b.EmitInt(OpConst, l.b.Type("i64"), 0, name)
				}
				l.exprCapture = savedCap
				l.exprSink = NoVal
				l.exprSinkInit = savedInit
				break
			}
			// An anonymous `{...}` initializer takes its struct type from the
			// binding's declared type. A call ARGUMENT is already seeded by
			// lowerCallArgs (see noteAnonymousStructLit); a let / re-assignment is
			// seeded here. Without it the literal stayed untyped, OpSetField had no
			// struct layout to index and the whole module failed with
			// "setfield field" (tests/uninit-output.no: `out = { val: 42,
			// data: [...] }` where `out ?uninit-struct` is the result parameter, so
			// the declared type is option-wrapped — strip the marker and let the
			// option-wrap path below re-add it).
			if l.typeHint != NoType && l.typeHint != l.voidType {
				if ty := l.mod.Type(l.typeHint); ty != nil && ty.Raw != "" {
					l.noteAnonymousStructLit(c, optionInnerRaw(ty))
				}
			}
			// Multi-field enum patterns are represented by synthetic positional
			// extracts (`let values = it.f0`). A normal dot read has no tagged-enum
			// payload layout, so project directly from the arm's matched subject and
			// make the extracted field the arm binding's sole owner.
			if n.Flags&hir.FlagArmBinding != 0 && cn != nil && cn.Kind == hir.KDot {
				if fv, ok := l.enumArmPositionalExtract(cn); ok {
					val = fv
					if l.armBoundNames == nil {
						l.armBoundNames = map[string]bool{}
					}
					l.armBoundNames[name] = true
					break
				}
			}
			// 整數字面量指派給無號型別的綁定：常數轉換（`b byte = -1` 存 255 而非 -1）。
			// 只對「整個初始化式就是（負）整數字面量」生效，不會外溢到巢狀呼叫實參。
			if name != "" {
				if t, ok := l.localTypes[name]; ok {
					if folded, foldedOK := l.tryUnsignedLitFold(c, t.Raw()); foldedOK {
						val = folded
						break
					}
				}
			}
			val = l.lowerExpr(c)
			if name != "" {
				if l.constLocalWrites == nil {
					l.constLocalWrites = map[string]int{}
				}
				// A local written more than once is not a single compile-time
				// constant: branches may assign different values, and keeping only
				// one of them lets a non-taken arm's literal leak into later folds.
				l.constLocalWrites[name]++
				if l.constLocalWrites[name] > 1 || l.reassignedNames[name] {
					delete(l.constLocals, name)
				} else if cv, _, ok := l.comptimeFold(c); ok {
					l.constLocals[name] = cv
				} else if cv, ok := l.comptimeAggValue(c); ok {
					// A binding to a struct / array literal is an AGGREGATE
					// constant: it has no scalar form to emit (the literal is
					// still lowered as a real value), but it is what makes the
					// binding usable as a compile-time constant RECEIVER for
					// a method call.
					l.constLocals[name] = cv
				}
			}
			break
		}
		if armOptionType != NoType && val != NoVal {
			if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
				if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindOption && vty.T != nil {
					if et := l.b.Type(vty.T.ElemRaw()); et != NoType && et != l.voidType {
						peeled := l.b.Emit(OpMove, et, []ValueID{val}, "")
						l.b.Mod.Insts[len(l.b.Mod.Insts)-1].Transfer = l.transferForMoveInto(peeled, val)
						if ety := l.mod.Type(et); ety != nil && l.mod.typeOwnsHeap(ety) {
							val = l.b.Emit(OpClone, et, []ValueID{peeled}, "")
						} else {
							val = peeled
						}
					}
				}
			}
		}
		l.typeHint = NoType
		if name == "it" && val != NoVal {
			l.itSrc = val
		}
		// Tagged-enum arm destructuring. Inside a `circle(r) -> ...` arm the
		// parser binds each field NAME to the matched subject, so `r` would
		// receive the whole `{tag, payload}` enum and `r * 3.0` then multiplied a
		// struct by a float (void result -> "move src slot" in codegen). Project
		// the binding onto the variant's payload slot instead.
		if l.armVariant != nil && val != NoVal && name != "" && name != "it" {
			if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
				if ty := l.mod.Type(vt); ty != nil && ty.Kind == KindEnum {
					if l.armEnum == nil || l.armEnum.Name == ty.Raw {
						fi := enumFieldIndex(l.armVariant, name)
						// A SINGLE-field variant's destructuring name is
						// ARBITRARY: the parser only records the arity
						// (`bindingName = names[0]`), and the multi-field form
						// already binds BY POSITION (`let w = it.f0`). Resolve
						// the sole field positionally, or a renamed binding
						// (`ok(s) ->` over a variant declared `ok(v str)`)
						// silently bound the WHOLE enum mis-typed as the payload
						// -> "print unsupported arg type %tenum_...".
						if fi < 0 && n.Flags&hir.FlagArmBinding != 0 && len(l.armVariant.Fields) == 1 {
							fi = 0
						}
						if fi >= 0 && fi < len(l.armVariant.Fields) {
							if ft := l.b.Type(l.armVariant.Fields[fi]); ft != NoType && ft != l.voidType {
								fv := l.b.Emit(OpEnumField, ft, []ValueID{val}, "")
								l.mod.Insts[len(l.mod.Insts)-1].Int = l.layoutCg().enumFieldOffset(l.armVariant, fi)
								val = fv
								// This arm now BINDS the field to `name`. Record
								// it so a read of `name` in the arm body reuses
								// the binding instead of projecting the field a
								// second time (see enumArmFieldValue).
								if n.Flags&hir.FlagArmBinding != 0 {
									if l.armBoundNames == nil {
										l.armBoundNames = map[string]bool{}
									}
									l.armBoundNames[name] = true
								}
							}
						}
					}
				}
			}
		}
		// Match-arm `it` binding whose declared HIR type is the `err` variant
		// marker (the parser puts `t=err` on the synthetic `it = matched` let of
		// an `err ->` arm). Bind `it` to the err-variant payload by peeling the
		// option: the historical message string, or std's structured err.err
		// now that `option { ..., err(e err.err) }` declares it so. The
		// previous code let `it` keep the WHOLE option type (?fs.file / ?[]byte /
		// ...), so uses like `print('...' - it)` peeled to the OK payload
		// (fs.file / []byte) instead of the err message (str) — tripping
		// opt-verify with a type mismatch (tests/fs-error-complete.no,
		// opt-struct-field.no).
		// Clone the peeled payload: the option ALSO owns the err payload (and
		// its box), so sharing it would double-free on drop — the same trap as
		// the ?str receiver unwrap (resolveCallee).
		if val != NoVal {
			if raw := l.pkg.Type(n.Type); raw == "err" {
				if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
					if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindOption {
						// The err payload is the option's declared err-variant
						// type (option { ..., err(e err.err) }), whatever the
						// OK element is, so peel + clone it into `it` as an
						// independently-owned value. The err payload is ALWAYS
						// heap-boxed (codegen.errPayloadBoxed), so the peel is
						// the same shape for every element kind: resolve the box
						// under `tag == 2`, dereference it, clone. Nothing here
						// depends on the OK payload's width any more — the old
						// `%option = { i64, i64 }` skipped the peel for scalar
						// options because an 8-byte slot could not hold a
						// %str-long message, and every str use of `it` then
						// emitted IR opt rejected ("defined with type 'i1' but
						// expected '%str-long'").
						// EVERY element kind peels the same way now. The old
						// code peeled only str / struct / scalar elements and
						// left a `?[]byte` err arm holding the OK payload
						// (`it` was a %vec reinterpretation of the slot). That
						// "worked" by accident while the err payload was a
						// 24-byte message: reading the slot as a %vec and
						// handing it back to `err(...)` copied the message's
						// bytes straight through. A boxed err.err breaks it —
						// `err(it)` would build an error whose msg is a %vec —
						// so there is no longer any kind for which keeping the
						// OK payload is right.
						if ot := vty.T; ot != nil && ot.IsOption() {
							// `it` is the err-variant PAYLOAD, whatever
							// the declared element is: the historical
							// message string, or std's structured
							// err.err now. Peel it out of the option
							// and clone it — the option owns the payload
							// (and, when it is boxed, the box), so
							// sharing would double-free on drop.
							//
							// A structured err.err is ~72 bytes and
							// the historical 16-byte message does not
							// fit a one-word `?i64` payload either, so
							// the err payload ALWAYS lives in a heap
							// box: optPayloadAddrAs resolves the box
							// under `tag == 2` and emitMove dereferences
							// it, which is why the read works for a
							// scalar option too (?i64 / ?bool / ...).
							errT := l.b.Type(l.mod.OptionErrRaw)
							if errT == NoType || errT == l.voidType {
								errT = l.b.Type("str")
							}
							peeled := l.b.Emit(OpMove, errT, []ValueID{val}, "")
							l.b.Mod.Insts[len(l.b.Mod.Insts)-1].Transfer = l.transferForMoveInto(peeled, val)
							val = l.b.Emit(OpClone, errT, []ValueID{peeled}, "")
							errArmPayload = val != NoVal
						}
					}
				}
			}
		}
		// A binding DECLARED as `str` whose initializer is a []byte value must
		// be reinterpreted, not stored as-is: `data str = fs.read-file(path)`
		// (tests/mem-safety/bug12-builtin-slice-to-str.no) assigns the read-file
		// %vec into a %str-long slot. Legacy does that reinterpret directly; MIR
		// needs an explicit conversion or every later use of `data` (concat,
		// `==`) passes a %vec where a %str-long is expected and opt rejects it.
		//
		// The same applies to a binding DECLARED as `str` whose initializer is a
		// `char` — the implicit `a str = s[0]` conversion (docs/docs/lang/str.md).
		// When the initializer is not a bare identifier the binder ALIASES the
		// name onto the initializer's value (`l.locals[name] = val`, further
		// down), so without an explicit conversion the declared `str` was
		// silently discarded and `a` stayed the char code point: `print(a)`
		// printed "104" instead of "h" and `a - b` did integer arithmetic
		// instead of concatenation. The conversion is an OpMove into `str`;
		// codegen's emitMove sees a char source against a %str-long destination
		// and encodes it with @str_from_cp (UTF-8) rather than @str_from_i64
		// (decimal text).
		//
		// Before any of the re-typing below runs, decide whether this RHS can
		// even BE the shadowed result's payload. `v ?i64` / `v ?bool` built in
		// place (`v = true`, `v = 1`) hold a payload-typed slot; `v = nil` and
		// `v = err('x')` are WHOLE options, and re-typing them as the payload
		// destroys the evidence (the peel below turns `?bool` into `bool` with
		// an OpMove, i.e. a bitwise reinterpretation of {tag,payload}), after
		// which the shadow looks legitimate and the exit writeback publishes
		// `ok(<stale payload>)`. Drop the shadow first: `l.locals[name]` goes
		// back to the out-param, every re-type block below then sees an
		// option-typed declaration and skips, and the value is written to the
		// result slot whole.
		l.unshadowNonPayloadResult(name, val)
		if val != NoVal {
			if dt := l.typeOfNode(n); dt != NoType && dt != l.voidType {
				if dty := l.mod.Type(dt); dty != nil && dty.Raw == "str" {
					if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
						if vty := l.mod.Type(vt); vty != nil {
							switch vty.Kind {
							case KindSlice:
								val = l.b.Emit(OpStrFromVec, l.b.Type("str"), []ValueID{val}, "")
							case KindChar:
								val = l.b.Emit(OpMove, l.b.Type("str"), []ValueID{val}, "")
								// Pin the value's type to `str`. The generic
								// LocalTypes back-fill further down derives the
								// type from the HIR child node, and a KIndex
								// child resolves to `char` — which would retype
								// this %str-long value as char and make codegen
								// emit a `store i64` into a %str-long slot.
								if f := l.mod.Func(l.curFunc); f != nil {
									f.LocalTypes[val] = l.b.Type("str")
								}
							}
						}
					}
				}
			}
		}
		// A binding DECLARED as `char` whose initializer is a plain integer
		// (i64/byte/u* 或算術得到的碼點) 必須端到端攜帶 char 型別。MIR 以 i32
		// (KindChar) 儲存 char；整數初始值 lower 成 KindInt，若不重新定型，
		// 該值的 source raw type 會停在 "i64"，於是所有 char-aware 路徑都誤判：
		//   - 隱式 `str - c` 串接字串化（codegen.strFromScalar）走 @str_from_i64
		//     印出十進位文字（"65"）而非 @str_from_cp 的 UTF-8（"A"）；
		//   - 串接鏈內聯的 `c.to-str()` 派发到 i64.to-str（十進位），而不是
		//     char.to-str。
		// 把整數截斷進一個 `char` 槽保留碼點值（合法值 0..0x10FFFF），並把它標
		// 成 char，與 `x char = 'A'` / `c char = s[0]` 這些原生 char 值一致。
		if val != NoVal {
			if dt := l.typeOfNode(n); dt != NoType && dt != l.voidType {
				if dty := l.mod.Type(dt); dty != nil && dty.Raw == "char" {
					if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
						if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindInt {
							val = l.b.Emit(OpMove, l.b.Type("char"), []ValueID{val}, "")
							// Pin the value's type to `char`: the generic
							// LocalTypes back-fill derives it from the HIR
							// child (a KIntLit → i64), which would undo the
							// retype above for strFromScalar's raw-type lookup.
							if f := l.mod.Func(l.curFunc); f != nil {
								f.LocalTypes[val] = l.b.Type("char")
							}
						}
					}
				}
			}
		}
		// A binding DECLARED with a wider INTEGER type takes THAT type at the
		// binding, even when the initializer is narrower. The fresh-binding
		// path below types the new value from the INITIALIZER, so without this
		// conversion the declaration was silently dropped:
		//
		//   v i64 = b        ; b: byte → %v.s = alloca i8,  `v*v` → mul i8
		//   v i64            ; → %v.s = alloca i64, zext, `v*v` → mul i64
		//   v = b
		//
		// Measured: `v i64 = b` with b=200 printed 64, the two-statement form
		// printed 40000. Method dispatch still used the DECLARED i64, so the
		// value was 8 bits wide while the type said 64 — the annotation only
		// survived as a hint (l.typeHint / builtin result types / method
		// resolution), never as storage. Numeric widening therefore belongs to
		// the DECLARATION, which is also what makes the fold
		//
		//   v T            →   v T = <expr>
		//   v = <expr>
		//
		// a pure layout change (no fmt rule may alter semantics).
		//
		// Direction and mechanism: the conventional conversion method
		// `<src>.to-<dst>` wins whenever it exists with a matching contract —
		// including NARROWING (`v i32 = <i64 expr>` → `i64.to-i32`, low 32
		// bits). The method is the explicit statement of intent; without one we
		// only ever widen implicitly (OpMove), never silently truncate.
		//
		// The initializer is evaluated in its OWN domain first, then converted:
		// `ai i64 = a[i] * b[j]` multiplies two bytes in the 256 domain and
		// only then widens, so it is NOT a substitute for binding each factor
		// first (`ai i64 = a[i]` + `bi i64 = b[j]` + `ai * bi`).
		// Interface targets are not KindInt and never reach this block (their
		// conversion is handled elsewhere).
		if val != NoVal {
			if dt := l.letDeclaredType(n); dt != NoType && dt != l.voidType {
				if dty := l.mod.Type(dt); dty != nil && dty.Kind == KindInt {
					if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType && vt != dt {
						if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindInt && vty.Raw != dty.Raw {
							if conv, ok := l.intConvValue(val, dt, vty.Raw, dty.Raw); ok {
								val = conv
							} else if dw, vw := intBitsOfRaw(dty.Raw), intBitsOfRaw(vty.Raw); dw > 0 && vw > 0 && dw >= vw {
								conv := l.b.Emit(OpMove, dt, []ValueID{val}, "")
								// Pin the converted value's type: the generic
								// LocalTypes back-fill derives it from the HIR child
								// (a KIdent → its own narrower type) and would undo
								// the widening for strFromScalar's raw-type lookup.
								if f := l.mod.Func(l.curFunc); f != nil {
									f.LocalTypes[conv] = dt
								}
								val = conv
							}
						}
					}
				}
				// Float counterpart of the integer block above. The initializer
				// is evaluated in its OWN width first (e.g. a folded `0.0 - 1.0`
				// literal is f64), so an annotated `v f32 = ...` must convert at
				// the declaration boundary. Without this the slot is allocated
				// as double while method dispatch says f32, and a later
				// `v.to-str()` reads f64 bits through a float pointer.
				if dty := l.mod.Type(dt); dty != nil && dty.Kind == KindFloat {
					if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType && vt != dt {
						if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindFloat &&
							floatLLVMType(vty.Raw) != floatLLVMType(dty.Raw) {
							conv := l.b.Emit(OpMove, dt, []ValueID{val}, "")
							if f := l.mod.Func(l.curFunc); f != nil {
								f.LocalTypes[conv] = dt
							}
							val = conv
						}
					}
				}
			}
		}
		// `?=` desugaring: the initializer is an OPTION but the binding's
		// declared type is the PAYLOAD (`let s=size t=i64` inside the
		// desugared `__unwrap` match — see fs.file.read-bytes). Legacy stores
		// the option's data field into the scalar (build/llvm
		// `__unwrap_606.data.gep`); MIR must do the same. Without this the
		// binding stays `?T` and every later use — `size == 0`,
		// `size - total`, `with-len(size)` — passes the whole %option struct
		// where an i64 is expected (tests/open-read.no).
		if val != NoVal {
			// A declared type of `err` / `err | nil` is a VARIANT MARKER the
			// parser puts on the synthetic `it` binding of a match arm
			// (`let s=it t=err`), not a real type. Taking it literally retypes
			// the binding as "err", and the next `it.read-bytes()` then
			// resolves to `err.read-bytes` — "unknown callee"
			// (tests/open-read.no, tests/fs-struct.no).
			if dt := l.letDeclaredType(n); dt != NoType && dt != l.voidType {
				if dty := l.mod.Type(dt); dty != nil && dty.Kind != KindOption {
					if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
						if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindOption {
							// Only peel a NON-HEAP payload. OpMove is a bitwise
							// copy, so peeling an owned payload (?str -> str)
							// aliases the SAME heap pointer: the binding would
							// then be dropped after the option's own drop frees
							// it, i.e. a real double-free that checkMoves
							// reports as "value N dropped after move". That is
							// exactly the match-arm narrowing (`n ?str` narrowed
							// to `str` in the default arm) — tests/option-test.no
							// and tests/option-match.no, which the legacy
							// backend handles by keeping the option intact.
							if ot := vty.T; ot != nil && ot.IsOption() && ot.Elem != nil {
								elem := ot.ElemRaw()
								if et := l.b.Type(elem); et != NoType {
									if ety := l.mod.Type(et); ety == nil || !ety.Owned {
										val = l.b.Emit(OpMove, dt, []ValueID{val}, "")
									} else if dty.Raw == elem {
										// Owned payload (?str -> str,
										// ?Struct -> Struct) whose type IS
										// the binding's declared type: the
										// match-arm narrowing (`it` in an
										// `ok ->` arm of a `?str` match) and
										// the `#{index-out=DEF}` desugar's
										// `x = it` arm both land here.
										//
										// A bare OpMove would alias the
										// option's heap buffer — the binding
										// gets its OWN drop while the option
										// keeps its own, so the same bytes
										// would be freed twice. That is why
										// this used to be skipped outright
										// (option-test.no / option-match.no).
										// Skipping is not an option either: the
										// binding's slot is allocated as the
										// payload type, so leaving the %option
										// in it made every later use emit IR
										// the verifier rejects ("'%lv' defined
										// with type '%option' ... but expected
										// '%str-long'") — `#{index-out=zero}
										// s = xs[i]` followed by `f(s)` was the
										// first live case (nonpm cmd-add).
										//
										// Peel + CLONE instead, exactly as the
										// err arm above does: the binding owns
										// an independent copy, the option keeps
										// its own, and each owner frees its
										// buffer exactly once.
										peeled := l.b.Emit(OpMove, dt, []ValueID{val}, "")
										l.b.Mod.Insts[len(l.b.Mod.Insts)-1].Transfer = l.transferForMoveInto(peeled, val)
										val = l.b.Emit(OpClone, dt, []ValueID{peeled}, "")
									}
								}
							}
						}
					}
				}
			}
		}
		if val == NoVal {
			// Declaration with NO initializer: `blk [16]byte` / `buf str`.
			// Nolang zero-initializes these. Lowering used to skip binding
			// entirely (there is no value to bind), so every later read of the
			// variable cascaded into "unresolved identifier" — one of the two
			// largest remaining sources of that diagnostic. Emit an explicit
			// zero-initialized value of the declared type and bind it.
			if dt := l.typeOfNode(n); dt != NoType && dt != l.voidType {
				val = l.b.EmitInt(OpConst, dt, 0, "")
				childID = id
			}
		}
		// VIEW binding (`&T` / `?&T`): `v &point = self` BORROWS the source's
		// storage instead of copying it. No allocation, no ownership transfer,
		// and no drop — this is what makes `json.get = (key str) (child ?&json)`
		// cheap (a pointer, not a copy of the struct).
		if !fromCapture && val != NoVal && l.viewTargetType(name, n) != NoType {
			if bv := l.lowerBorrow(childID); bv != NoVal {
				val = bv
			}
		}
		if val != NoVal {
			// If the binding's declared type is an option (?T) but the
			// initializer lowered to a bare scalar (e.g. `n ?i64 = 42`), wrap
			// the scalar as the option's "some" discriminant {tag=0,
			// payload=val} so the variable carries the option type end-to-end.
			// Without this, `n` collapsed to a bare i64 and later `n == err` /
			// `n == nil` match comparisons (and `print(n)`) saw the wrong type
			// -> opt-inserted trap / wrong output (test-self-write-str,
			// test-it-probe). A value that is ALREADY an option (e.g. from a
			// `?i64`-returning call) is left as-is.
			// An unannotated named-result construction must stay a PAYLOAD.
			// `typeOfNode(n)` falls back to the existing binding's `?T` type
			// for an unannotated reassignment, which would re-wrap the fresh
			// %vec into an option here: `l.locals[name]` then points at that
			// option slot, every `v.push` clones its payload, and the writeback
			// publishes those mutations away. The registered writeback adds
			// the `ok` tag once, at function exit, instead.
			if dt := l.typeOfNode(n); !unannotatedResult && !errArmPayload && dt != NoType && dt != l.voidType {
				val = l.wrapOptionIfNeeded(dt, val)
			}
			// txt is a fixed 256-byte stack struct ({ [255 x i8] data, i8 len }),
			// distinct from the heap-backed %str-long. When a `let x:txt = <str>`
			// is lowered, the RHS lowers to a %str-long value; convert it into a
			// %txt (bounded memcpy + len byte) so the binding carries the declared
			// txt type end-to-end. Without this, x would silently become a str and
			// print/.len would use str semantics (no 255 cap, heap not stack).
			if l.pkg.Type(n.Type) == "txt" {
				val = l.b.Emit(OpTxtFromStr, l.b.Type("txt"), []ValueID{val}, "")
			}
			// The conversions above may have produced a NEW value (an option
			// wrap, a txt re-layout). A fresh capture bound the name to the
			// capture slot, so repoint it at the converted value — otherwise the
			// name would keep reading the pre-conversion slot, which for `txt`
			// is a %str-long where a %txt is expected.
			if freshCapture {
				l.locals[name] = val
			}
			// A synthetic MATCH-ARM binding (`ok(v) -> ...` prepends
			// `let v = <matched>`, flagged FlagArmBinding) is SCOPED TO ITS
			// ARM. Re-binding an already-declared name normally moves the value
			// into the EXISTING slot (value semantics: `x = 2` modifies `x`),
			// but that slot may belong to an ENCLOSING arm's binding of the
			// same field name — a nested match then destroys the outer value:
			//   a ?i64 = ok(1)
			//   b ?i64 = ok(2)
			//   a: { ok(x) -> { b: { ok(x) -> print(x) }   ; 2
			//                   print(x) } }               ; printed 2, want 1
			// Bind the arm's OWN value instead (the same path a first-arm
			// binding takes) and record the shadowed entry so lowerIf can put
			// it back when the arm body ends. `it` is excluded: it already
			// rebinds to a fresh value, and lowerIf restores it separately.
			//
			// This applies to OWNED payloads too. It used to be gated on
			// `!dropOwnsHeap` because an owned binding that took a fresh slot
			// held a SECOND owner of the payload — the arm body read the field
			// straight out of the subject, so the slot's exit drop and the
			// read's drop freed one buffer (tests/tagged-enum.no). The read now
			// returns this binding instead of re-projecting (enumArmFieldValue
			// consults armBoundNames), so the binding is the ONLY owner and a
			// fresh, correctly-typed slot is both safe and necessary: the
			// rebind path would move the payload into a stale slot left by an
			// earlier arm of a DIFFERENT payload type (`box.full(v i64)` then
			// `b-res.ok(v str)` both bind `v`), and the read would then see the
			// old type's bits.
			armBinding := name != "it" && n.Flags&hir.FlagArmBinding != 0
			armScoped := armBinding
			existing, hasExisting := l.locals[name]
			// 非載荷值的 RHS（nil / err / 整個 option）寫不進「就地構造」的
			// 載荷槽：那個槽沒有 tag，寫進去之後出口回寫只會補 ok(...)，把
			// err 變成 ok(殘留載荷)。這裡先撤掉 shadow，整值寫進 out-param。
			//
			// `str.to-bool` 是活例：臂內 `val = true/false` 建立了載荷槽，
			// 末尾 `val = err('not a bool')` 卻被 move 進 bool 槽，出口再包成
			// ok(false) ⇒ `'TRUE'.to-bool()` 報 ok 而非 err。
			if hasExisting && val != NoVal {
				wrapTarget := existing
				if rp, shadowed := l.shadowedResults[name]; shadowed {
					wrapTarget = rp
				}
				if l.isResultParamSlot(wrapTarget) {
					if et := l.valueTypeOf(wrapTarget); et != NoType && et != l.voidType {
						val = l.wrapBareErrForOptionTarget(et, val)
					}
				}
				if rp, shadowed := l.shadowedResults[name]; shadowed {
					paly := l.resultOptionPayloadRaw(rp)
					vt := l.valueTypeOf(val)
					isPayload := paly != "" && vt != NoType && vt != l.voidType && l.typeRaw(vt) == paly
					if !isPayload {
						if n.Has(hir.FlagPropagation) {
							// `?=` 的整值傳播種子（`result = __unwrap_N`，見
							// hir.FlagPropagation）：只把整個 option 寫進 out-param，
							// **不撤 shadow、不改 locals**。
							//
							// 這條 let 位於 nil/err 臂內（緊接 return），而 arm 之後的
							// ok 路徑仍要繼續用那個「就地構造」的載荷槽。撤 shadow 是
							// 靜態（h2m 走訪）發生的，撤了之後連 ok 路徑的
							// `v.push(...)` 都會寫進 out-param 裡那個 nil option
							// ⇒ 成功路徑靜默變成 nil：
							//   v = with-cap(3) / v.push(7) / q ?= nextr()  ->  nil
							// （min 探針：標量載荷 `v = 1` + `q ?= …` 同樣丟成 nil）。
							// 出口回寫只在 fall-through 時發 `ok(載荷)`；err/nil 臂走
							// return，不經過回寫，所以保留 shadow 不會覆蓋這次傳播。
							l.b.EmitMoveIntoTransfer(rp, val, l.transferForMoveInto(rp, val))
							l.stmtVal = val
							return
						}
						delete(l.shadowedResults, name)
						l.locals[name] = rp
						l.b.EmitMoveIntoTransfer(rp, val, l.transferForMoveInto(rp, val))
						l.stmtVal = val
						return
					}
				}
			}
			// A named result parameter re-declared with an EXPLICIT annotation of
			// its option's payload type (`(v ?[]i64)` shadowed by
			// `v []i64 = with-cap(n)`) is the idiomatic "construct the result in
			// place". It must get its OWN mutable slot so `v.push(x)` mutates it
			// directly, then be written back to the out-param at function exit.
			// Without this, the KLet rebinds into the option slot and every later
			// `v.push` peels + CLONES the payload into a temporary — the mutation
			// is discarded and the result stays empty.
			shadowResult := false
			if hasExisting && !armScoped && unannotatedResult {
				// `v = with-cap(n)` (no annotation) constructs the named result
				// in place just like `v []T = with-cap(n)`. It needs the same
				// independent slot and end-of-function writeback.
				shadowResult = true
				l.shadowedResults[name] = unannotatedRP
			}
			if hasExisting && !armScoped && !shadowResult && l.pkg.Type(n.Type) != "" {
				if f := l.mod.Func(l.curFunc); f != nil {
					for _, rp := range f.ResultParams {
						if rp != existing {
							continue
						}
						rt := l.valueTypeOf(existing)
						if rt == NoType || rt == l.voidType {
							break
						}
						mt := l.mod.Type(rt)
						if mt == nil || mt.Kind != KindOption || mt.T == nil {
							break
						}
						// The annotation must name the option's payload type.
						if mt.T.ElemRaw() == l.pkg.Type(n.Type) {
							shadowResult = true
							l.shadowedResults[name] = rp
						}
						break
					}
				}
			}
			if hasExisting && armScoped {
				l.armScoped = append(l.armScoped, armScopedBind{name: name, saved: existing})
			} else if !hasExisting && armScoped && name != "" {
				// A fresh arm binding with NO prior local used to be left in
				// l.locals when the arm ended, leaking into the enclosing scope.
				// A later binding of the same name (e.g. `h = holder{...}` after
				// `rect(w f64, h f64)` matched) then hit the rebind path and wrote
				// into the stale f64 slot: `h.inl` lowered against f64 -> NoVal ->
				// codegen bug #85 (tests/enum-annotation.no). Record `absent` so
				// restoreArmScoped DELETES the binding at arm end, mirroring the
				// has-existing case above. `it` is excluded from armBinding and
				// keeps its own per-arm save/restore in lowerIf.
				l.armScoped = append(l.armScoped, armScopedBind{name: name, absent: true})
			}
			if existing, ok := l.locals[name]; ok && !armScoped && !shadowResult {
				// A re-assignment of a name that aliases a container element
				// (`it = v` inside `x: { ok -> ... }` over `x <- a`, or `x = v`
				// in the loop body): store into the element instead of moving
				// into a copy slot. This is the D9 place-match write for the
				// loop-variable form (elemplace.go).
				if p, ok := l.placeOf(name); ok {
					l.storePlace(p, val)
					break
				}
				// A match arm's synthetic binding re-established for a LATER
				// arm (the first arm created the `it` local, so every later
				// one lands here rather than on the fresh-binding path below).
				// It must alias the element place just like the first arm did,
				// otherwise only the first match in a function writes through.
				if l.aliasArmPlace(name, n.Flags&hir.FlagSynthetic != 0 || n.Flags&hir.FlagArmBinding != 0, childID, val) {
					// `itSrc` feeds tagged-enum field projection
					// (enumArmFieldValue); the arm's `it` is still the matched
					// value, only its storage is now the element place.
					if name == "it" {
						l.itSrc = val
					}
					l.locals[name] = val
					break
				}
				// Match-arm synthetic `it` is bound PER ARM but the `locals` map is
				// function-global, so every arm after the first finds `it` already
				// declared. The arms can carry DIFFERENT `it` types (err arm →
				// str, ok arm → fs.file / ?fs.file). The previous code mutated the
				// SHARED slot's LocalType to follow the new value
				// (`f.LocalTypes[existing] = typ`), which CORRUPTED the earlier
				// arm's bindings that already captured the same value id: the f1
				// err arm's `it` (value 24) holds a cloned `str` produced by FIX-1's
				// OpClone, but the f1 ok arm then retyped value 24 to %fs_file, so
				// at codegen time `ptype(24)` was %fs_file and the err clone emitted
				// `call %fs_file @str_clone` — an opt-verify mismatch
				// (tests/fs-error-complete.no). The fix is to give EACH arm its
				// OWN value for `it` (a fresh move of the arm's matched value) and
				// repoint `locals["it"]` at it, leaving the prior arm's value id and
				// its type untouched. Resolution of `it.foo` then uses the correct
				// per-arm type, and the prior arm's clone keeps its `str` type.
				// This introduces one extra move (a by-value copy of an option /
				// struct), which the memory analysis already handles with a single
				// drop for the fresh slot — no double-free.
				if name == "it" {
					if typ := l.valueTypeOf(val); typ != NoType && typ != l.voidType {
						l.locals[name] = val
						break
					}
					l.b.EmitMoveIntoTransfer(existing, val, l.transferForMoveInto(existing, val))
					break
				}
				// Self-assignment (`it = it`): the RHS lowered to the same slot as
				// the target, so no ownership transfer occurs. Emitting an OpDrop
				// here would free the slot's current content and the following
				// EmitMoveInto(existing, val) (== move slot->slot) would move
				// already-freed memory -> double free / use-after-free (observed as
				// a runtime SIGTRAP in str.replace-n). The memory analysis inserts
				// the single correct exit-drop for this slot, so skip entirely.
				if val == existing {
					break
				}
				// Re-binding an already-declared variable (e.g. assigning to a
				// result parameter like `out = a + b`, or a reassignment). Move the
				// rhs into the EXISTING slot so the name keeps pointing at the same
				// slot; this also makes result params get written back correctly.
				// Owned reassignment frees the old value exactly once (drop) then
				// transfers ownership of the new value via move; the memory analysis
				// inserts the slot's exit drop, which frees the NEW content.
				if l.rebindOwnsHeap(existing) {
					// Skip the manual drop when `existing` has already been
					// moved: its heap ownership was transferred into another
					// slot / a result parameter, so its buffer now belongs to
					// that destination. Dropping it here would free the SAME
					// buffer a second time when the destination is dropped ->
					// trace/BPT trap (tests/mem-safety/clone-reset-is-moved.no:
					// `out = b` moves b, then `b = a` reassigns b).
					if !l.movedSlots[existing] {
						l.b.EmitVoid(OpDrop, []ValueID{existing}, "")
					}
				}
				// Implicit `ok(v)` wrap, exactly as in the assignment path
				// (lowerAssign ~14212): re-binding an option-typed slot — most
				// importantly a RESULT PARAMETER (`f = (s str) (o ?str) { o = s }`)
				// — must build `{tag=0, payload}` rather than move the bare
				// payload over the slot. The bare move overwrote the
				// discriminant with the str's LENGTH (2 for 'hi', which reads as
				// tag 2 = err), so the caller's option held a %str-long whose
				// fields were the payload's own and the drop freed a bogus
				// pointer: `a ?str = f('hi')` died with trace/BPT.
				// A RE-assignment whose target slot already carries a concrete
				// integer type takes the same to-T contract as a single-line
				// declaration: `v i32` followed by `v = <i64 expr>` must equal
				// `v i32 = <i64 expr>`, or the `no fmt` decl+assign fold
				// (src/fmt/decl_assign_fold.go) would change semantics.
				// No method ⇒ leave `val` alone: EmitMoveInto/emitMove already
				// widens by slot width (that is why the two-statement form of
				// `v i64` + `v = <byte>` has always produced 64-bit arithmetic).
				if evt := l.valueTypeOf(existing); evt != NoType && evt != l.voidType {
					val = l.convertForDeclaredTarget(val, evt)
				}
				// A payload landing in a shadowed result's own slot is exactly
				// what the exit writeback must know about: `str.to-bool` sets
				// `val = true` in one arm (which registers the shadow) and
				// `val = false` in another (which lands here, re-binding the
				// existing payload slot). Without marking this path the flag is
				// false at the arm's `return`, the publish is skipped, and
				// 'false'.to-bool() reported nil instead of ok(false).
				l.markShadowAssigned(name, val)
				val = l.wrapOptionIfNeeded(l.valueTypeOf(existing), val)
				l.b.EmitMoveIntoTransfer(existing, val, l.transferForMoveInto(existing, val))
				// The handle now lives in `existing`; carry the task's result
				// type across, or `awy t` would await an untyped handle (see
				// carryAsyncResType).
				l.carryAsyncResType(existing, val)
				// A transferring move hands `val`'s heap ownership to
				// `existing`; record that `val` is no longer drop-responsible
				// so a later reassign of `val` does not double-free it.
				if l.isOwnedLocal(val) {
					l.movedSlots[val] = true
				}
				break
			}
			// Re-binding a MODULE-LEVEL binding. A script-level `px2 = 0.0`
			// whose initializer folds to a constant is registered as a module
			// global (synthesizeMainForTopLevel keeps it out of the synthetic
			// `main`), so it has no local slot. The READ side already resolves
			// it through lowerIdent -> lowerGlobalRef (the global's @slot), but
			// the WRITE side used to fall through to the "new binding" path
			// below, binding the name to a FRESH local slot. Read and write then
			// target different storage: a loop like `px2 = px2 + mi * vi` re-read
			// the never-updated global every iteration and produced only the
			// last term (test-tmp-nbody-debug printed -5.04e-05 instead of
			// -3.87e-04). Store into the global and bind the name to the global's
			// value so both sides agree. Owned (heap) types are left to the
			// fresh-slot path: their move needs clone/drop bookkeeping the
			// global slot does not have.
			// A GLOBAL-STYLE container initialized by a runtime call
			// (`BUF []i64 = with-len(3)`) is registered as module storage so
			// helper functions can push/index it. Its initializer is a HEAP-OWNED
			// %vec, which the plain write-back gate below refuses (owned values
			// normally get a fresh slot + clone/drop bookkeeping). For a TOP-LEVEL
			// initializer that refusal loses a real defect: the with-len(N) value
			// lands in a main local while the global stays zeroinitialized (len 0),
			// so helper functions see an empty vector. A module global's lifetime is
			// the whole program — it needs no scope-exit drop — so moving the
			// freshly built %vec into @BUF once, here, is safe. Restrict to
			// synthesized main + call initializer + visible global so no owned
			// function-local rebind is affected.
			ownedGlobalInit := l.curFuncName() == "main" &&
				(l.letValueIsCall(n) || l.sliceLitNeedsRuntimeInit(n)) &&
				name != "" && l.globalVisible(name)
			// 危綁 b：match arm 體內「手寫」的 let（非合成、無 FlagArmBinding）若與
			// 可見模組全域同名，上游仍是這裡的寫回分支——把值逕直寫進全域槽位，
			// arm 內外看到的是不同語義（外面以為自己改了本地，實則改了全域）。
			// arm 體是一個獨立作用域：這裡沒有已有 local 可改時，為名字建立臂局部
			// 繫結（shadow），並在 arm 結束時由 restoreArmScoped 刪除，使 arm 之後
			// 仍解析到全域。合成臂綁定（armBinding）走既有路徑，不受影響。
			if !armScoped && !hasExisting && name != "" && l.matchDepth > 0 && l.globalVisible(name) {
				l.armScoped = append(l.armScoped, armScopedBind{name: name, absent: true})
			}
			// OWNED GLOBAL REBIND. A str / []T / vec global holds a heap buffer, so
			// the plain scalar gate above (`!isOwnedLocal(gv)`) refuses it and the
			// write falls into "new binding": the name gets a fresh local slot
			// while @G keeps the old content — the same split-storage defect the
			// integer lane had (`GSTR = s` in a helper, readers elsewhere see the
			// initializer). ownedGlobalRebind admits the unambiguous shapes only:
			// GLOBAL-STYLE name (uppercase / `_X`) or the entry (`main`), plus an
			// identical RHS type — owned types have no `<a>.to-<b>` conversion, so
			// there is nothing to fall back on. Lowercase names inside user
			// functions keep the "new local" reading (tests/number.no's shadow).
			if l.globalVisible(name) && !armScoped && l.matchDepth == 0 {
				if gv := l.lowerGlobalRef(name); gv != NoVal &&
					(ownedGlobalInit || !l.isOwnedLocal(gv) || l.ownedGlobalRebind(name, gv, val)) {
					if gvt := l.valueTypeOf(gv); gvt != NoType && gvt != l.voidType {
						// 目標型別已寫明（全域宣告處）⇒ 先按 `<src>.to-<目標>`
						// 契約轉換，再談寫回。少了這一步，`x i32 = big` 之後的
						// `x = big`（值是 i64）不會通過下面的 `vt == gvt` 檢查，
						// 整條寫回被跳過、掉進「新綁定」把 x 綁到一個全新的區域
						// i64 slot：全域永不更新，宣告型別也一併丟失 ——
						// 後續 `x.to-i64()` 解析成不存在的 `i64.to-i64`。
						val = l.convertForDeclaredTarget(val, gvt)
						vt := l.valueTypeOf(val)
						// 「重新繫結一個模組級全域」有兩種寫入型別：
						//   1. 同型別：`px2 f64` 全域收到 f64 值，直接寫回。
						//   2. 值是 option、全域是 plain：D6 統一規則把有號整數
						//      算術（`+ - * / %`）一律產出 `?T`，`#{overflow=...}`
						//      註解亦同（見 parser/lowering inferOptionArith 的 D1）。
						//      於是 `cnt = cnt + 1 #{overflow=wrap}` 的右側在 MIR
						//      層被型別成 `?i64`，但目標 `cnt` 是頂層宣告的 plain
						//      i64 全域。這是对「已宣告純量全域」的重新赋值，绝不
						//      能落進下面的「新綁定」路徑（那會把 name 繫到一個區域
						//      slot、對 plain 全域 slot 的寫回整个丟失 → 全域永不
						//      更新。實測 nojq 詞法器 lx-bump 的 `_lx-pos = _lx-pos
						//      + 1 #{overflow=wrap}` 卡死：全域遊標不前進 → 死迴圈
						//      + 記憶體失控）。§13.1 option→plain sink 契約：把
						//      `?T` 剝成 payload 寫回 plain slot。codegen emitMove
						//      的 `!isOptionType(dstT) && isOptionType(srcT)` 分支
						//      已負責剝出（owned payload 會 clone），此處只需確認
						//      剝出的內部型別與 plain 全域同型。外層 `!isOwnedLocal
						//      (gv)` 已排除 owned 全域，故僅純量全域走到這條。
						writeback := vt == gvt
						if !writeback && vt != NoType && vt != l.voidType {
							if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindOption {
								if gty := l.mod.Type(gvt); gty != nil && gty.Kind != KindOption {
									if ot := vty.T; ot != nil && ot.IsOption() && ot.ElemRaw() == l.typeRaw(gvt) {
										writeback = true
									}
								}
							}
						}
						// 整數 → 整數同樣寫回（含收窄）：MIR 的整數 lane 一律是
						// i64，全域槽的宣告型別只決定後續 `<x>.to-<y>` 的方法
						// 解析與文件語義，不決定存儲寬度（llvmTypeOf 對每個整數
						// 型別都給 i64）。沒有這一步，`q byte` + `q = 65` 裡那個
						// i64 字面量值通不過 `vt == gvt`，寫回被跳過，掉進「新
						// 綁定」把 q 綁到一個全新 **i64** 局部 —— 全域 @q 永遠停在
						// 初值，宣告型別也一起丟失，之後的 `q.to-i64()` 解析成不
						// 存在的 `i64.to-i64`（`q byte` / `q = 65` 的頂層腳本）。
						//
						// 誰有資格吃這道逃生口：兩個條件取並集。
						//   (a) ENTRY（`main`，顯式或合成）。那裡的 `q = 65` 是對
						//       腳本頂層那個模組變數的重新賦值，名字就是全域本身，
						//       沒有「建立新局部」這層歧義。
						//   (b) GLOBAL-STYLE 名字（大寫 / `_X`，見
						//       docs/docs/lang/syntax.md「全局變量必須大寫」）。
						//       語法本身已經宣告了意圖，讀寫兩側不可能各指一份
						//       存儲。缺了 (b) 的後果是：同一句 `GI64 = v` 的語義
						//       取決於右值型別 —— `v` 是 i64 就寫回全域，是 u64 /
						//       fd（std 別名）就靜默變成新局部，函式內讀得到新值、
						//       別處讀到初值，且零診斷。復現見 tmp/glob-shadow/。
						// 型別判準用 isIntLaneRaw 而不是 KindInt：`fs.fd` 這種
						// 純量 newtype 別名被 intern 成 KindStruct，但它在 IR 裡
						// 就是一个裸 i64（所有整數 raw 都落在同一個 i64 槽）。
						// 使用者函數裡的小寫名字仍取「新局部」：tests/number.no 的
						// `test-clamp` 寫 `x = 5`，而頂層另有 `x u32 = 100`；若在
						// 這裡也寫回，`x` 會變成 u32 全域，下一行 `x.clamp(1, 10)`
						// 解析成不存在的 `u32.clamp__i64`。所以放寬只認 global-style
						// 名字，不能放寬到「全部函數」。
						if !writeback && (l.curFuncName() == "main" || isGlobalStyleName(name)) {
							if vty, gty := l.mod.Type(vt), l.mod.Type(gvt); vty != nil && gty != nil &&
								l.isIntLaneRaw(vty.Raw) && l.isIntLaneRaw(gty.Raw) {
								writeback = true
							}
						}
						if writeback {
							// An OWNED global owns its heap buffer: overwriting it
							// must release the old content exactly once and hand
							// the new buffer over. storeOwnedGlobal does that and
							// reports whether it took the write; scalars keep the
							// plain move (their slots hold no heap).
							if !l.storeOwnedGlobal(gv, val) {
								l.b.EmitMoveInto(gv, val)
								l.carryAsyncResType(gv, val)
							}
							l.locals[name] = gv
							break
						}
					}
				}
			}
			// Match-arm identity binding over a PLACE subject. For an element
			// that IS the arm's payload the parser prepends `let it = x` (see
			// buildItBindingForArm); when x aliases a container element
			// (`x <- a`) binding `it` to a COPY would make `it = v` a write to
			// a dead local — the silent no-op this machinery exists to fix.
			// Alias the same place instead, so `it = v` stores into the
			// element exactly like `a[i]: { ok -> it = v }`. A synthetic arm
			// binding over a NON-place clears any stale alias from a previous
			// arm, so the place can never outlive the arm that established it.
			if name != "" && (n.Flags&hir.FlagSynthetic != 0 || n.Flags&hir.FlagArmBinding != 0) {
				if l.aliasArmPlace(name, true, childID, val) {
					l.locals[name] = val
					break
				}
			}
			// New binding. If the initializer is a direct reference to an
			// existing NON-OWNED local (e.g. `tmp = n`), binding `name` to that
			// local's value id would ALIAS the two names onto one slot. A later
			// reassignment of `name` (a loop-carried variable such as
			// `tmp = tmp/10`) would then write back into the SHARED slot and
			// corrupt the original local — the bug behind `number.i64-to-str`
			// returning "" for multi-digit input (n was divided to 0 by the
			// digit-counting loop, so the second loop never ran). Give `name`
			// its OWN slot and COPY the value in, so the two names stay
			// independent. This also restores correct value semantics: a plain
			// `let x = y` (scalar) is a copy, not a live view of `y`.
			//
			// RULE 1 (NOLANG-OWNERSHIP-MODEL.md §1.1): an OWNED value now takes
			// the same path. It used to keep the alias — `l.locals[name] = val`
			// bound BOTH names to one SSA value, and therefore to one drop — so
			// `c = s` followed by `c[0] = "H"` really did change `s` (measured:
			// both printed `Hello`), and `n = m; n.put('b', 2)` changed `m`.
			// Value-to-value aliasing is exactly what the model forbids now.
			//
			// The copy is a bitwise OpMove into a FRESH value; insertDrops then
			// applies its existing liveness rule — source still live ⇒ rewrite
			// to OpClone (a deep copy, so each side owns its buffer), source
			// dead ⇒ keep the zero-copy move and exempt the source's drop.
			// Either way the two names never share. Owned SLICES keep their
			// dedicated path below (they are lowered to OpClone directly, and
			// lowerDeadSourceCopiesToMoves applies the same rule to them).
			if cn := l.pkg.Node(childID); cn != nil {
				// Same hazard for a module-level binding: `K = 100` lowers to a
				// global VALUE, so `t = K` binds `t` onto @K's own storage and a
				// later `t = t + 1` writes back into the GLOBAL — corrupting the
				// constant for every reader, and the next call then starts from
				// the previous call's leftover instead of from K. str-map's
				// FNV-OFFSET was the victim: the hash differed on every call, so
				// put() and get() landed on different slots and every lookup
				// missed. Scalars take the independent-slot path. Owned strings do
				// too, including qualified module reads (`local = alg.VALUE`):
				// aliasing that string slot lets a later local reassignment mutate
				// the module constant itself. Arrays/vecs/structs keep their direct
				// aggregate access to avoid large copies.
				isLocal := false
				isScalarGlobal := false
				if cn.Kind == hir.KIdent {
					cnName := l.pkg.Str(cn.S)
					_, isLocal = l.locals[cnName]
					if l.globalVisible(cnName) {
						if vt := l.mod.Type(l.valueTypeOf(val)); vt != nil {
							switch vt.Kind {
							case KindInt, KindFloat, KindBool, KindChar, KindPtr:
								isScalarGlobal = true
							}
						}
					}
				}
				isStringGlobal := false
				if l.isModuleGlobalValue(val) {
					if vt := l.mod.Type(l.valueTypeOf(val)); vt != nil && vt.Kind == KindStr {
						isStringGlobal = true
					}
				}
				// An owned `str` and an owned OPTION take this path too — see
				// the RULE 1 note above. Slices are excluded because they have
				// their own lowering below.
				//
				// The option case is `p ?T = o` with an owned payload
				// (`?str`, `?[]T`): `isOwnedLocal` is TRUE for those, so
				// without this the gate fell through and bound `p` to `o`'s
				// value id — one value, one drop, and a write through either
				// visible through the other.
				//
				// NOT the PEEL, though. When the binding's declared type is a
				// non-option, the block above has already replaced `val` with
				// the peeled (and, for an owned payload, cloned) value, so no
				// option is left here. The declared-type test below is
				// belt-and-braces for the one shape that block leaves alone —
				// a declared type that is neither the option nor its payload —
				// where routing the OPTION through this path would type the
				// fresh value as the option while the binding is not one.
				ownedStr := false
				ownedOpt := false
				if fn := l.mod.Func(l.curFunc); fn != nil {
					ownedStr = l.mod.typeIsOwnedStr(fn, val)
					if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
						if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindOption && vty.Owned {
							if dt := l.letDeclaredType(n); dt == NoType || dt == l.voidType {
								ownedOpt = true
							} else if dty := l.mod.Type(dt); dty != nil && dty.Kind == KindOption {
								ownedOpt = true
							}
						}
					}
				}
				// A borrowed call's result value IS the caller's slot itself. Binding
				// the name to that slot is already done by setCallOutTarget; emitting
				// a read-as-move here would create a second owner of the slot's heap
				// payload, and the drop inserted for that temporary frees storage the
				// slot still points at — the next borrow then double-frees it.
				if borrowSlot != NoVal && val == borrowSlot {
					l.locals[name] = val
					l.recordRawFromValue(name, val, l.pkg.Type(n.Type))
					break
				}
				if (isLocal || isScalarGlobal || isStringGlobal) && (!l.isOwnedLocal(val) || ownedStr || ownedOpt) {
					typ := l.valueTypeOf(val)
					if typ == NoType || typ == l.voidType {
						typ = l.typeOfNode(cn)
					}
					if typ != NoType && typ != l.voidType {
						fresh := l.b.Emit(OpMove, typ, []ValueID{val}, "")
						l.b.Mod.Insts[len(l.b.Mod.Insts)-1].Transfer = l.transferForMoveInto(fresh, val)
						// A copied async handle keeps its task's result type.
						if l.asyncHandles[val] {
							l.asyncHandles[fresh] = true
							if rt, ok := l.asyncResTypes[val]; ok {
								l.asyncResTypes[fresh] = rt
							}
							// …and the copy is a NEW reference to the same
							// %task, so it must retain. `run` owns the first
							// count and each OpAwait releases one; without this
							// the first await would free the task out from under
							// the aliased handle (measured SIGSEGV on
							// `h2 = h`). See NOLANG-OWNERSHIP-MODEL.md §4.4.
							//
							// ⚠️ The gate is asyncHandles, NOT `asyncResTypes[val]`:
							// a VOID task has no result type but its handle copy
							// still needs the retain (measured rc=139 on the
							// pre-fix binary for a void `h2 = h`).
							l.b.EmitVoid(OpTaskRetain, []ValueID{fresh}, "")
						}
						l.locals[name] = fresh
						l.recordRawFromValue(name, fresh, l.pkg.Type(n.Type))
						if f := l.mod.Func(l.curFunc); f != nil {
							if _, ok := f.LocalTypes[fresh]; !ok {
								f.LocalTypes[fresh] = typ
							}
						}
						break
					}
				}
			}
			// Owned SLICE (heap %vec) new binding: bind the name to an
			// INDEPENDENT deep copy, never to the source's slot. Aliasing the
			// source's slot means a later reassignment / move of the source
			// silently rewrites this binding's value — `b = a` then `a = [..]`
			// used to leave `b` holding a's reassigned buffer
			// (tests/mem-safety/move-eligibility-improved.no: r1[0] came out 4
			// instead of 1, and rhs-read-source / clone-then-move lost their
			// index-0 element for the same reason). A clone mallocs a fresh
			// buffer, so the binding owns its own data and is dropped
			// independently of the source. This is the binding-time counterpart
			// of the move-vs-clone handling the memory analysis already applies
			// to str/struct moves; a fresh binding has no pre-existing slot to
			// move into, so it always clones.
			// Only a NAME reference to an EXISTING owned local aliases a slot
			// that must stay independent: a fresh temporary (call result, slice
			// literal) is already uniquely owned by this binding, so cloning it
			// is both wasteful and observably wrong — a zero-length result
			// clones to a NULL-data vec where the temporary carried a harmless
			// non-null buffer, turning a benign out-of-range read into a NULL
			// dereference (tests/default-params.no: `fields = csv.parse-line(..)`
			// with the default max-fields, then `fields[0]`).
			cloneSrc := false
			if cn := l.pkg.Node(childID); cn != nil && cn.Kind == hir.KIdent {
				if _, isLocal := l.locals[l.pkg.Str(cn.S)]; isLocal && l.isOwnedLocal(val) {
					cloneSrc = true
				}
			}
			if cloneSrc {
				if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
					if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindSlice {
						if fresh := l.b.Emit(OpClone, vt, []ValueID{val}, ""); fresh != NoVal {
							val = fresh
						}
					}
				}
			}
			l.markShadowAssigned(name, val)
			l.locals[name] = val
			// Fallback declared-raw recording: a receiver binding like
			// `n u64 = .` in an instantiated std method loses its annotation
			// on the KLet node, so the check above never fired; read the
			// unsigned-ness off the lowered value instead (see recordRawFromValue).
			l.recordRawFromValue(name, val, l.pkg.Type(n.Type))
			if f := l.mod.Func(l.curFunc); f != nil {
				// Preserve the type Emit already assigned to val (authoritative for
				// call results, which the KLet child node does not carry a type for).
				// Only fill in when missing — e.g. a bare KIdent placeholder.
				if _, ok := f.LocalTypes[val]; !ok {
					nt := l.typeOfNode(l.pkg.Node(childID))
					if nt == NoType || nt == l.voidType {
						// The bound value usually ALREADY carries a real type: a
						// module global produced by lowerGlobalRef, or a call
						// result typed by Builder.Emit. The KLet's child node is
						// very often a bare `ident` / `call` that carries NO type
						// of its own, so typeOfNode returns void here. Propagating
						// that void would RETYPE a live value to void and make
						// codegen emit `undef` for every later use of it — e.g.
						// top-level `x = 3` referenced by a match arm's synthetic
						// `let it = x` (match on a module-global subject). Keep
						// the value's own type whenever it is known.
						if vt := l.valueTypeOf(val); vt != NoType && vt != l.voidType {
							nt = vt
						}
					}
					f.LocalTypes[val] = nt
				}
			}
		}
	case hir.KExprStmt:
		// An `if`/`for` used as a statement is wrapped in a KExprStmt whose child
		// is the KIf/KFor node (ForStatement lowers directly to KFor, but
		// IfExpression goes through the expression path and gets wrapped). Route
		// it to the control-flow lowerer instead of lowerExpr, which would reject
		// it as "control flow used as expression value" and drop the whole if.
		child := hir.NoID
		for _, c := range l.pkg.Children(id) {
			child = c
			break
		}
		if child == hir.NoID {
			return
		}
		cn := l.pkg.Node(child)
		if cn != nil && (cn.Kind == hir.KIf || cn.Kind == hir.KFor) {
			// Statement-mode control flow: lower it directly. When this
			// statement is itself an arm of a match/if being captured as an
			// expression value, publish the captured slot as this statement's
			// value so the caller can read it back.
			if cn.Kind == hir.KIf {
				l.lowerIf(cn)
			} else {
				l.lowerFor(cn)
			}
			if l.exprCapture && l.exprSink != NoVal {
				l.stmtVal = l.exprSink
			}
			return
		}
		// Bare expression statement (`'hello'` in `r = if 1 { 'hello' }`):
		// record its value for the enclosing control-flow-expression capture,
		// then lower it exactly ONCE. (Returning here is essential — the old
		// trailing `for` loop re-lowered this same child, duplicating every
		// statement in the program.)
		//
		// A call in this position has its value DISCARDED, which is the one
		// place where a variadic callee may bind out-parameters by trailing
		// argument (`mx(1, 2, r)`). Mark the node so the variadic heuristics in
		// lowerCallArgsWith / bindOutParams fire; a value position (`v = mx(p, q)`)
		// leaves stmtCall untouched and keeps every argument as a spread element.
		prevStmtCall := l.stmtCall
		if cn != nil && cn.Kind == hir.KCall {
			l.stmtCall = child
		}
		l.stmtVal = l.lowerExpr(child)
		l.stmtCall = prevStmtCall
	case hir.KReturn:
		// Surface the function's option result type so `return nil` lowers to an
		// %option constant (the "none" discriminant) rather than a bare i64 that
		// the %option codegen would misread as some(0).
		savedHint := l.typeHint
		savedDecl := l.hintDeclared
		if rf := l.mod.Func(l.curFunc); rf != nil && len(rf.ResultParams) == 1 {
			if rt := l.valueTypeOf(rf.ResultParams[0]); rt != NoType {
				if tt := l.mod.Type(rt); tt != nil && tt.Kind == KindOption {
					l.typeHint = rt
					l.hintDeclared = true
				}
			}
		}
		var vals []ValueID
		for _, c := range l.pkg.Children(id) {
			vals = append(vals, l.lowerExpr(c))
		}
		l.typeHint = savedHint
		l.hintDeclared = savedDecl
		// A bare `return` in a function with a shadowed named result must still
		// publish the local's final value into the out-param. A value-returning
		// `return <expr>` already wrote its result, so don't overwrite it.
		if len(vals) == 0 {
			l.writebackShadowedResults()
		}
		l.b.Terminate(OpReturn, vals, nil, "")
	case hir.KAssign:
		l.lowerAssignNode(id)
	case hir.KMultiAssign:
		l.lowerMultiAssign(id)
	case hir.KIf:
		l.lowerIf(n)
		if l.exprCapture && l.exprSink != NoVal {
			l.stmtVal = l.exprSink
		}
	case hir.KFor:
		l.lowerFor(n)
	case hir.KBreak:
		idx := l.findLoopByLabel(n.S)
		if idx < 0 {
			// 棧為空（無標籤）或找不到同名標籤循環：後者從前是靜默跳最近層，
			// 等於無視標籤——現在明確診斷，避免寫錯標籤還順利編譯。
			what := "break outside loop"
			if n.S != hir.NoID {
				what = "break to undefined loop label"
			}
			l.unsupported(l.curFuncName(), "break", what)
			return
		}
		top := l.loopStack[idx]
		l.b.Terminate(OpBr, nil, []BlockID{top.exit}, "")
	case hir.KContinue:
		idx := l.findLoopByLabel(n.S)
		if idx < 0 {
			what := "continue outside loop"
			if n.S != hir.NoID {
				what = "continue to undefined loop label"
			}
			l.unsupported(l.curFuncName(), "continue", what)
			return
		}
		top := l.loopStack[idx]
		l.b.Terminate(OpBr, nil, []BlockID{top.update}, "")
	case hir.KBlock:
		l.lowerBlock(id)
	default:
		l.unsupported(l.curFuncName(), hir.KindNames[n.Kind], "statement kind not lowered yet")
	}
}

// ---- control flow ----

// blockStartsWithIt reports whether the given block's first statement is the
// synthetic `let it = <matched>` that the parser prepends to every match arm
// body (lowering.go ~1180-1228). A plain `if` body never leads with `let it`,
// so this is a reliable match-arm detector used to maintain matchDepth.
func (l *lowerer) blockStartsWithIt(blockID int32) bool {
	if blockID == hir.NoID {
		return false
	}
	for _, c := range l.pkg.Children(blockID) {
		stmt := l.pkg.Node(c)
		if stmt == nil {
			continue
		}
		if stmt.Kind == hir.KLet && l.pkg.Str(stmt.S) == "it" {
			return true
		}
		// Only inspect the first top-level statement of the block.
		return false
	}
	return false
}

// restoreArmScoped undoes the arm-binding shadowing recorded since `base`:
// every match-arm binding that shadowed an enclosing `locals` entry is put
// back, so the code after the arm reads the enclosing binding again. Called
// when an arm body ends (see lowerIf). Nested arms push and pop their own
// entries, so the stack unwinds in reverse and an inner arm restores first.
func (l *lowerer) restoreArmScoped(base int) {
	for i := len(l.armScoped) - 1; i >= base; i-- {
		if b := l.armScoped[i]; b.shadowRP != NoVal {
			l.shadowedResults[b.name] = b.shadowRP
		}
		if l.armScoped[i].absent {
			delete(l.locals, l.armScoped[i].name)
			continue
		}
		l.locals[l.armScoped[i].name] = l.armScoped[i].saved
	}
	l.armScoped = l.armScoped[:base]
}

func (l *lowerer) bareOptionVariant(n *hir.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == hir.KNilLit {
		return true
	}
	if n.Kind != hir.KIdent {
		return false
	}
	switch l.pkg.Str(n.S) {
	case "err", "ok", "some", "nil":
		return true
	}
	return false
}

// optionArmType recovers the ?T tested by a desugared option arm. Normalized
// matches name a typed synthetic subject; this fallback covers raw index/call
// subjects whose parse-time type was unavailable.
func (l *lowerer) optionArmType(condID int32) TypeID {
	n := l.pkg.Node(condID)
	if n == nil || n.Kind != hir.KInfix {
		return NoType
	}
	op := l.pkg.Str(n.S)
	if op != "==" && op != "!=" {
		return NoType
	}
	children := l.pkg.Children(condID)
	if len(children) != 2 {
		return NoType
	}
	left, right := l.pkg.Node(children[0]), l.pkg.Node(children[1])
	var subject *hir.Node
	switch {
	case l.bareOptionVariant(right):
		subject = left
	case l.bareOptionVariant(left):
		subject = right
	default:
		return NoType
	}
	if subject == nil {
		return NoType
	}
	if t := l.typeOfNode(subject); t != NoType && t != l.voidType {
		if ty := l.mod.Type(t); ty != nil && ty.Kind == KindOption {
			return t
		}
	}
	if subject.Kind == hir.KIndex {
		return l.cmpIndexSafeHint(subject.Id, true)
	}
	return NoType
}

// bindUnnormalizedOptionArm binds `it` for a desugared option match whose HIR
// was NOT normalized — no `if 1 { let __match_subj ?T = <subject>; ... }`
// wrapper, so the arm block opens with a bare `it` instead of `let it`.
//
// Normalization happens in the parser only when it can resolve the subject's
// type (parser.returnTypeFromCallExpr). A method call on a local whose type
// never reached the side table fails that lookup: `raw = w.buf` is an
// unannotated field read, so `let raw` carries no type, `raw.to-str()` returns
// "", and the HIR keeps the raw shape
//
//	if (raw.to-str() == ok) { it } else { ... }
//
// Without this binding the ok arm's `it` resolved to nothing and the arm
// silently produced a zero value (`s = raw.to-str(): { ok -> it }` gave an
// empty str for a 6-byte buffer, while the same code with `raw []byte = w.buf`
// worked because the annotation made the parser normalize).
//
// The subject has ALREADY been lowered as the condition's left operand, so we
// reuse that MIR value instead of re-evaluating it: re-lowering would run a
// side-effecting subject twice.
func (l *lowerer) bindUnnormalizedOptionArm(condInst InstID) {
	if condInst < 0 || int(condInst) >= len(l.mod.Insts) {
		return
	}
	inst := l.mod.Inst(condInst)
	if inst == nil || (inst.Op != OpEq && inst.Op != OpNe) || len(inst.Args) == 0 {
		return
	}
	mv := inst.Args[0]
	mt := l.valueTypeOf(mv)
	oty := l.mod.Type(mt)
	if oty == nil || oty.Kind != KindOption || oty.T == nil {
		return
	}
	pt := l.b.Type(oty.T.ElemRaw())
	if pt == NoType || pt == l.voidType {
		return
	}
	// `it` is the arm's payload view: OpMove from ?T to T is the option peel
	// (codegen clones the payload, the option keeps its own drop).
	itV := l.b.Emit(OpMove, pt, []ValueID{mv}, "")
	// Emit returns the VALUE id; the instruction that just produced it is the
	// last one appended.
	l.mod.Insts[InstID(len(l.mod.Insts)-1)].Transfer = l.transferForMoveInto(itV, mv)
	if f := l.mod.Func(l.curFunc); f != nil {
		f.LocalTypes[itV] = pt
	}
	if saved, ok := l.locals["it"]; ok {
		l.armScoped = append(l.armScoped, armScopedBind{name: "it", saved: saved})
	} else {
		l.armScoped = append(l.armScoped, armScopedBind{name: "it", absent: true})
	}
	l.locals["it"] = itV
	l.armOptionType = mt
}

func (l *lowerer) lowerIf(n *hir.Node) {
	condID := l.slot(n.Id, "cond")
	thenID := l.slot(n.Id, "then")
	elseID := l.slot(n.Id, "else")

	// Detect match arms: a match desugars to an if-chain where each arm's body
	// block starts with the synthetic `let it = <matched>` (the parser prepends
	// it; see lowering.go ~1180-1228). A plain `if` never leads with `let it`,
	// so this reliably distinguishes a match arm from an ordinary block. We bump
	// matchDepth while lowering such a block so that a `let it` nested inside it
	// (a nested match arm) is recognized as nested and does NOT clobber the
	// outer `it` (parser intent: lowering.go:1138). The else-chain continuation
	// of a match is itself an `if`, not a `let it` block, so it is NOT counted —
	// only genuine arm bodies increment depth.
	thenIsArm := l.blockStartsWithIt(thenID)
	elseIsArm := l.blockStartsWithIt(elseID)

	// A nested match runs while the enclosing arm's variant and subject are
	// still active. Preserve that state across this if-chain: each arm may
	// install its own variant, but it must not erase the enclosing pattern or
	// leave the last arm's subject active in a later function. Keep the payload
	// maps active while lowering the condition: a safe-index match such as
	// `payload[0]: { ... }` reads the enclosing imported payload there. A real
	// enum constructor pattern replaces those maps in lowerEnumCtor.
	savedArmVariant, savedArmEnum := l.armVariant, l.armEnum
	savedArmOptionType := l.armOptionType
	savedItSrc := l.itSrc
	savedArmPayloadNames := l.armPayloadNames
	savedArmPayloadValues := l.armPayloadValues
	l.armSubjectID = hir.NoID
	l.armOptionType = NoType

	// Enclosing continuation: the merge block of the nearest enclosing
	// control-flow construct (pushed by the caller's lowerIf/lowerFor). When
	// THIS if's merge block ends up empty (the if is the last statement in its
	// enclosing block — the exact shape a desugared match yields: nested
	// if/elif/else), its then/else branches must redirect to enclosingCont
	// rather than be orphaned and terminated with `ret void` (which used to
	// drop every statement after a nested match arm).
	enclosingCont := NoBlock
	if len(l.contStack) > 0 {
		enclosingCont = l.contStack[len(l.contStack)-1]
	}

	thenBlk := l.b.NewBlock("if.then")
	elseBlk := l.b.NewBlock("if.else")
	mergeBlk := l.b.NewBlock("if.merge")
	l.contStack = append(l.contStack, mergeBlk)
	// initBlk dominates both arms; it is where the capture slot's seed has to
	// be stored (see the seeding block at the end of this function).
	initBlk := l.b.CurBlock
	// condInst is the instruction that produced the arm condition's value,
	// kept in the outer scope so the then-branch can recover the matched
	// subject from it (see bindUnnormalizedOptionArm).
	var condInst InstID = -1
	if condID != hir.NoID {
		// An arm condition may be a tagged-enum variant pattern
		// (`s: { circle(r) -> ... }`), which the parser desugars into an
		// equality test against the variant constructor. Mark the condition
		// position so lowerEnumCtor can record WHICH variant the arm is for;
		// the arm body's bindings (`r`) are then projected onto that variant's
		// payload instead of receiving the whole enum.
		// Disambiguate the arm's variant name by the SUBJECT's type: an
		// equality test `p == fail` does not say which enum `fail` belongs to
		// on its own, and both `a-res` and `b-res` declare one. Read the
		// subject's type from the HIR (no lowering, so no duplicate
		// instructions) instead of guessing globally.
		if cn := l.pkg.Node(condID); cn != nil && (l.pkg.Str(cn.S) == "==" || l.pkg.Str(cn.S) == "!=") {
			for _, ch := range l.pkg.Children(condID) {
				if chn := l.pkg.Node(ch); chn != nil {
					if lt := l.typeOfNode(chn); lt != NoType && lt != l.voidType {
						if ty := l.mod.Type(lt); ty != nil && ty.Kind == KindEnum {
							l.armEnumPrefer = ty.Raw
							// Only a plain identifier is safe to re-evaluate in
							// the arm body; anything else (a call, an index)
							// may have side effects.
							if chn.Kind == hir.KIdent {
								l.armSubjectID = ch
							}
						}
					}
				}
				break // first child is the subject
			}
		}
		// Capture the subject before lowering the constructor pattern activates
		// armVariant. Re-reading it in the arm body would make a subject named
		// like a payload field (for example `v` over `text(v str)`) look like a
		// field projection. Only identifiers reach here, so this extra read has
		// no side effects and mirrors the condition's own subject read.
		if l.armSubjectID != hir.NoID {
			if sv := l.lowerExpr(l.armSubjectID); sv != NoVal {
				l.itSrc = sv
			}
		}
		l.inArmCond = true
		condBefore := len(l.mod.Insts)
		c := l.lowerExpr(condID)
		l.inArmCond = false
		// Locate the instruction that PRODUCED the condition value; the
		// unnormalized option arm recovers its matched subject from it.
		for i := condBefore; i < len(l.mod.Insts); i++ {
			if l.mod.Insts[i].Dst == c {
				condInst = InstID(i)
				break
			}
		}
		l.armEnumPrefer = ""
		if c != NoVal {
			l.b.Terminate(OpCondBr, []ValueID{c}, []BlockID{thenBlk, elseBlk}, "")
		} else {
			l.b.Terminate(OpBr, nil, []BlockID{thenBlk}, "")
		}
	} else {
		l.b.Terminate(OpBr, nil, []BlockID{thenBlk}, "")
	}

	l.b.SetBlock(thenBlk)
	if thenID != hir.NoID {
		l.armSubjectID = hir.NoID
		// Arm-scoped bindings (see lowerer.armScoped): restore the enclosing
		// `locals` entries this arm's synthetic bindings shadowed as soon as
		// the arm body ends, so a nested match cannot leak its payload out.
		// Captured BEFORE the `it` binding below so that binding is arm-scoped
		// too.
		armScopedBase := len(l.armScoped)
		if thenIsArm {
			l.armOptionType = l.optionArmType(condID)
		} else if l.slot(n.Id, "matched") != hir.NoID && l.slot(n.Id, "eq") != hir.NoID {
			// Desugared option match whose HIR was NOT normalized (see
			// bindUnnormalizedOptionArm). The arm body starts with a bare `it`
			// instead of `let it = <subject>`, so nothing bound it.
			l.bindUnnormalizedOptionArm(condInst)
		}
		// A NESTED match arm (matchDepth > 0 before the increment) rebinds the
		// function-global `it` slot to its own subject — that rebinding is
		// REQUIRED, the arm body must see the inner value
		// (tests/mem-safety/json-nested-match.no). But `it` has to revert
		// to the enclosing arm's subject once this arm ENDS, otherwise every
		// `it` read after the nested match silently resolves to the INNER
		// subject:
		//   d ?yaml = yaml.parse(src)
		//   d: { -> {
		//           a ?yaml = it.at(0)      ; it = document
		//           a: { -> ... }           ; inner arm rebinds it = child
		//           b ?yaml = it.at(1)      ; ⚠ it is STILL the child -> nil
		//       } }
		// The parser cannot fix this (a match is an expression, so there is no
		// statement position after it to restore into), so restore here —
		// `locals["it"]` is a plain name->value map with no ownership attached.
		nestedArm := thenIsArm && l.matchDepth > 0
		var savedItVal ValueID
		var savedItOK bool
		if nestedArm {
			savedItVal, savedItOK = l.locals["it"]
		}
		if thenIsArm {
			l.matchDepth++
		}
		// Element places an arm's `it` aliased (elemplace.go) die with the arm
		// for the same reason.
		armPlaceBase := len(l.armPlaces)
		// The destructured field names are per-arm too (see
		// lowerer.armBoundNames): a later arm that does NOT destructure the
		// same name must fall back to re-projecting the field.
		savedArmBound := l.armBoundNames
		l.armBoundNames = nil
		armVal := l.lowerBlock(thenID)
		l.armBoundNames = savedArmBound
		l.restoreArmScoped(armScopedBase)
		l.restoreArmPlaces(armPlaceBase)
		// The variant pattern only applies to THIS arm's body. Restore the
		// enclosing pattern (if any) before lowering the else-chain.
		l.armVariant, l.armEnum = savedArmVariant, savedArmEnum
		l.armPayloadNames = savedArmPayloadNames
		l.armPayloadValues = savedArmPayloadValues
		l.armOptionType = savedArmOptionType
		l.itSrc = savedItSrc
		if thenIsArm {
			l.matchDepth--
		}
		if nestedArm {
			if savedItOK {
				l.locals["it"] = savedItVal
			} else {
				delete(l.locals, "it")
			}
		}
		l.captureArmValue(armVal)
		// A safe-index read inside the arm body (`lowerSafeIndex`) terminates the
		// arm's ENTRY block with a cond-br and resumes lowering in its own merge
		// block, so the body ends in a block different from `thenBlk`. That final
		// block is left unterminated and `ensureReturn` would otherwise patch it
		// with `ret void`, severing the arm's value from the rest of the function
		// (e.g. compound arithmetic with an embedded slice-index read:
		// `v = prod[idx] + a[i]*b[j] + carry` under `#{index-out=zero}`). Branch
		// the final block to mergeBlk so control continues past the match.
		if l.b.CurBlock != thenBlk && l.b.CurBlock != mergeBlk {
			if blk := l.mod.Block(l.b.CurBlock); blk != nil && blk.Term == nil {
				l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
			}
		}
	}
	if l.mod.Block(thenBlk).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	l.b.SetBlock(elseBlk)
	if elseID != hir.NoID {
		nestedArm := elseIsArm && l.matchDepth > 0
		var savedItVal ValueID
		var savedItOK bool
		if nestedArm {
			savedItVal, savedItOK = l.locals["it"]
		}
		if elseIsArm {
			l.matchDepth++
		}
		armScopedBase := len(l.armScoped)
		armPlaceBase := len(l.armPlaces)
		savedArmBound := l.armBoundNames
		l.armBoundNames = nil
		armVal := l.lowerBlock(elseID)
		l.armBoundNames = savedArmBound
		l.restoreArmScoped(armScopedBase)
		l.restoreArmPlaces(armPlaceBase)
		l.armVariant, l.armEnum = savedArmVariant, savedArmEnum
		l.armPayloadNames = savedArmPayloadNames
		l.armPayloadValues = savedArmPayloadValues
		l.armOptionType = savedArmOptionType
		l.itSrc = savedItSrc
		if elseIsArm {
			l.matchDepth--
		}
		// Same restore as the then-branch: a nested arm's `it` rebind must not
		// outlive the arm (see the comment there).
		if nestedArm {
			if savedItOK {
				l.locals["it"] = savedItVal
			} else {
				delete(l.locals, "it")
			}
		}
		l.captureArmValue(armVal)
		// Mirror the then-arm guard: a safe-index read in the else body switches
		// the current block to its own merge block, leaving the body's final
		// block unterminated. Branch it to mergeBlk so control continues past
		// the match instead of being dropped by ensureReturn's `ret void`.
		if l.b.CurBlock != elseBlk && l.b.CurBlock != mergeBlk {
			if blk := l.mod.Block(l.b.CurBlock); blk != nil && blk.Term == nil {
				l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
			}
		}
	}
	if l.mod.Block(elseBlk).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}
	// Also cover an empty then/else shape: no arm body may leak its pattern or
	// subject into code lowered after this if-chain.
	l.armVariant, l.armEnum = savedArmVariant, savedArmEnum
	l.armPayloadNames = savedArmPayloadNames
	l.armPayloadValues = savedArmPayloadValues
	l.armOptionType = savedArmOptionType
	l.itSrc = savedItSrc

	// Seed the capture slot in the block that DOMINATES both arms.
	//
	// captureArmValue creates the slot lazily, on the first arm that produces a
	// value — which puts its zero-initialiser INSIDE that arm. Any path that
	// skips the value-producing arm (a false condition, a `?T` pipeline node
	// that short-circuited, a match with no arm matching) therefore read a slot
	// that was never stored to, i.e. uninitialised stack. The garbage happened
	// to be the arm's value often enough to hide it: `x = cond -> 42` printed
	// 42 on the false path, and `x = print('F') -> might-fail(bad) -> 99`
	// ignored the short circuit entirely.
	//
	// Seeding here — in initBlk, after the arms are known — is defined for
	// every path: the arms overwrite it when they produce a value, and
	// everything else reads either the binding's previous value or zero.
	// (Appending an instruction to an already-terminated block is safe: MIR
	// keeps Term separate from Insts and codegen emits Insts first.)
	if l.exprCapture && l.exprSink != NoVal {
		st := l.valueTypeOf(l.exprSink)
		// The seed VALUE must be materialised in initBlk as well, not in
		// whatever block the last arm happened to leave current. Emitting the
		// zero constant before switching blocks put its defining `store` in the
		// else-arm's block while the move that reads it landed in initBlk — so
		// the dominating block loaded a slot nothing had stored to yet, i.e.
		// uninitialised stack, on every path that produced no value. (Measured:
		// `b = o: { ok -> it  -> }` emitted `%mv = load i64, i64* %const.s`
		// before the branch and `store i64 0, i64* %const.s` inside the else
		// arm.) Switch first, then create.
		savedBlk := l.b.CurBlock
		l.b.SetBlock(initBlk)
		src := l.exprSinkInit
		if src == NoVal || l.valueTypeOf(src) != st {
			src = l.b.EmitInt(OpConst, st, 0, "")
		}
		// Owned seed: the binding's own slot still drops its copy, so the seed
		// must own a separate one.
		if l.isOwnedLocal(src) {
			src = l.b.Emit(OpClone, st, []ValueID{src}, "")
		}
		// G2 (loop-carried seed overwrite leak): the seed store lands in the
		// dominating init block, so on a LOOP BACK-EDGE it executes AFTER the
		// previous iteration's value-producing arm has moved its owned result
		// into the sink slot. Statically the seed is the first def the analysis
		// sees (the arm's def comes later in program order), so the rebind drop
		// the analysis inserts at the arm's store frees the seed's constant —
		// dynamically useless — while the arm's buffer is silently overwritten
		// here. Drop the slot's current content right before the seed move:
		// on first entry the slot is zero-initialised (emitSlotZeroInit) and
		// str_free/vec_free no-op on cap==0/null, and on a back-edge it frees
		// exactly the buffer the previous arm deposited. Cloning `src` ABOVE
		// (when it is the binding's previous value) means the drop cannot
		// dangle the seed: the clone already copied the bytes. Guarded by
		// movedSlots like the textual rebind path (rebindOwnsHeap block above).
		if l.exprSink != src && l.rebindOwnsHeap(l.exprSink) && !l.movedSlots[l.exprSink] {
			l.b.EmitVoid(OpDrop, []ValueID{l.exprSink}, "")
		}
		l.b.EmitMoveInto(l.exprSink, src)
		l.b.SetBlock(savedBlk)
	}

	// Pop OUR merge before deciding its fate so that any nested construct that
	// already redirected its empty merge to mergeBlk sees the correct block.
	l.contStack = l.contStack[:len(l.contStack)-1]

	// Always continue lowering into the merge block. Post-if statements (the
	// code lexically following this if inside its enclosing block) are lowered
	// by the caller (lowerBlock) AFTER this if returns, so they must flow into
	// mergeBlk — not into the false/else branch. Previously the merge was
	// spliced to enclosingCont when it looked empty, which left the current
	// block as elseBlk and made those post-if statements run only on the false
	// branch -> e.g. binary `pow`'s `base*=base; n>>=1` never advanced on the
	// taken branch -> infinite loop (test-number-generic).
	l.b.SetBlock(mergeBlk)

	// Record where the merge must fall through when it ends up unterminated
	// (i.e. it is the last statement of its enclosing block OR carries post-if
	// code that then needs to reach the enclosing continuation). ensureReturn
	// consults this map so the merge branches to the enclosing continuation
	// (loop body -> update; nested match arm -> outer merge) instead of being
	// patched with `ret void` (which used to drop every statement after a
	// match arm, or silently broke the loop). We do NOT terminate it here
	// because post-if code is lowered later; the map defers the decision past
	// that timing.
	if enclosingCont != NoBlock {
		l.contTargets[mergeBlk] = enclosingCont
	}
}

// typeTail 取型別名的模組限定末段（剝一層 `mod.` 前綴），供靜態型別選臂把源碼
// 裸名 arm 模式（`bigint`）與 prefixMethodsAndTypes 前綴化後的具體主體型別
// （`bigint.bigint`）對齊。內建純量名無「.」時末段即原名，比對退化为精確匹配。
func typeTail(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// lowerTypeMatch lowers a `type-match` over a union / type-set via static
// single-dispatch. The matched value's static type is a union alias
// (e.g. `num = i32 | i64 | f64`). The build pipeline monomorphizes every union
// instance to a concrete type (see build/transpiler.go monomorphizeUnions), so by
// the time MIR runs the matched value is concrete (a function `clamp0(lo, hi num)
// (r num)` becomes `clamp0__i64(lo, hi i64) (r i64)`). We therefore DISPATCH
// STATICALLY: read the concrete type, pick the arm whose pattern equals it (or the
// default arm), and lower ONLY that arm's body. No OpCondBr, no phi — zero runtime
// cost and no type tag. Each arm body is a block the parser prepended a narrowing
// `let it = <matched>` (typed to the member) to, so the arm sees the matched value
// with its narrowed type (mirroring the option/enum match arm convention).
func (l *lowerer) lowerTypeMatch(n *hir.Node) ValueID {
	matchedID := l.slot(n.Id, "matched")
	if matchedID == hir.NoID {
		return NoVal
	}

	// Resolve the concrete (post-monomorphization) type of the matched value.
	// Prefer the node's recorded type; fall back to lowering the value and
	// reading its type (e.g. when the identifier has not been materialised yet).
	concrete := ""
	if mt := l.typeOfNode(l.pkg.Node(matchedID)); mt != NoType && mt != l.voidType {
		if t := l.mod.Type(mt); t != nil {
			concrete = t.Raw
		}
	}
	if concrete == "" {
		if mv := l.lowerExpr(matchedID); mv != NoVal {
			if t := l.valueTypeOf(mv); t != NoType && t != l.voidType {
				if tt := l.mod.Type(t); tt != nil {
					concrete = tt.Raw
				}
			}
		}
	}

	// Walk the arms. The first exact pattern match wins; otherwise the default
	// arm (`->`) is the fallback. A non-exhaustive match with no default is
	// rejected by the checker (see checker/match_exhaustive.go), but we degrade
	// to NoVal rather than crashing if one slips through.
	var chosenBody, defaultBody int32 = hir.NoID, hir.NoID
	for _, armID := range l.pkg.Children(n.Id) {
		an := l.pkg.Node(armID)
		if an == nil || an.Kind != hir.KTypeArm {
			continue
		}
		bodyID := l.slot(armID, "body")
		if an.Flags&hir.FlagTypeDefault != 0 {
			defaultBody = bodyID
			continue
		}
		// 靜態選臂：arm 模式（源碼裸名，如 std/bigint 的 `bigint`）需與單態化後
		// 主體的具體型別（prefixMethodsAndTypes 已前綴成 `bigint.bigint`）比對。
		// 內建純量（i32/i64/f64…）無「.」，末段==原名，精確匹配是嚴格超集；僅當
		// 兩端去前綴末段一致才選中該臂，讓跨模組前綴化型別也能靜態派發。
		pattern := l.pkg.Str(an.S)
		if pattern == concrete || typeTail(pattern) == typeTail(concrete) {
			chosenBody = bodyID
			break
		}
	}
	if chosenBody == hir.NoID {
		chosenBody = defaultBody
	}
	if chosenBody == hir.NoID {
		return NoVal
	}

	// Lower ONLY the statically-selected arm. The result is the arm body's value.
	armVal := l.lowerBlock(chosenBody)
	if l.exprCapture && l.exprSink != NoVal {
		l.captureArmValue(armVal)
		return l.exprSink
	}
	return armVal
}

// transferForMove returns the explicit ownership marker for a move whose SOURCE
// is src. A value produced by a borrow read must never be treated as a fresh
// ownership hand-off: the container still owns its buffer, so the move has to
// deep-copy (see Inst.Transfer).
func (l *lowerer) transferForMove(src ValueID) TransferKind {
	if l.borrowValues[src] || l.globalVals[src] {
		// A module global is read-only borrowed for the same reason a container
		// element is: the owner (the program) outlives the reader, so the reader
		// cannot take the buffer with it.
		return TransferAlias
	}
	return TransferAuto
}

// transferForMoveInto is transferForMove with the destination in scope. An
// option peel (`x = opt`, source ?T and destination T) is a peeling read, not
// an ownership hand-off and not a plain borrow: codegen clones the payload into
// x while the option keeps its own payload and its drop. Record that fact on
// the instruction so analysis and codegen stop re-deriving it from type shapes.
//
// The peel test runs BEFORE the borrow test on purpose. An option value read
// out of a container is itself a borrow, but the peel still clones its payload;
// marking it Alias would ask insertDrops to clone the option container instead
// of leaving the peel's payload clone to codegen.
func (l *lowerer) transferForMoveInto(dst, src ValueID) TransferKind {
	if dst > NoVal {
		if st := l.mod.Type(l.valueTypeOf(src)); st != nil && st.Kind == KindOption {
			if dt := l.mod.Type(l.valueTypeOf(dst)); dt != nil && dt.Kind != KindOption {
				return TransferPeel
			}
		}
	}
	return l.transferForMove(src)
}

// captureArmValue records one match/if arm's final value into the shared
// expression slot l.exprSink. The slot is created (zero-initialized, of the
// arm value's type) on the FIRST captured arm; later arms store into the same
// slot. Only active while l.exprCapture is set (a match/if used as an
// expression value). Owned values (str/vec/option) are CLONED before storing so
// the slot owns its own copy and the arm's original value drops exactly once
// (no double-free). A value equal to l.exprSink itself means a nested guard
// arm already wrote the slot — skip storing the slot into itself.
func (l *lowerer) captureArmValue(v ValueID) {
	if v == NoVal || !l.exprCapture {
		return
	}
	// A void/unknown arm value (e.g. an empty-str literal or `_`, which lowers
	// to void) must NOT define the shared sink's type. Otherwise the FIRST
	// captured arm being such a value pins the slot to i64, and a later
	// owned/str arm gets cloned into that i64 slot — codegen then sees the
	// match result as i64 and reports "unsupported receiver type i64" for a
	// subsequent str method call. Skip void arms; the first typed arm creates
	// the sink with the correct type.
	typ := l.valueTypeOf(v)
	if typ == NoType || typ == l.voidType {
		return
	}
	if l.exprSink == NoVal {
		l.exprSink = l.b.EmitInt(OpConst, typ, 0, "")
	}
	if v == l.exprSink {
		return
	}
	typ = l.valueTypeOf(l.exprSink)
	stored := v
	if l.isOwnedLocal(v) {
		stored = l.b.Emit(OpClone, typ, []ValueID{v}, "")
	}
	// A borrowed arm value (a container element read) must be deep-copied into
	// the capture slot: a bitwise move would let the slot and the container
	// drop the same buffer. Mark it explicitly for insertDrops and codegen.
	l.b.EmitMoveIntoTransfer(l.exprSink, stored, l.transferForMoveInto(l.exprSink, stored))
}

// lowerCond lowers the ternary `c ? a : b` (hir.KCond; children are
// [cond, consequence, alternative]).
//
// MIR had NO case for KCond at all, so the whole expression lowered to NoVal:
// `max = sum > 10 ? sum : 10` never bound `max`, and every later read of it
// cascaded into "unresolved identifier" / "unresolved format field max"
// (tests/all.no). A DECLARED binding (`max i64 = c ? a : b`) took the
// "declaration with no initializer" zero-init fallback, so it compiled but
// silently always held 0 — worse than an error, because the wrong value is
// invisible.
//
// The arms are lowered as real branches into a shared result slot, reusing the
// same capture machinery as `r = if c { a } else { b }`. Unlike that path the
// slot is created in the block that DOMINATES both arms (before the cond-br),
// so the merge block can legally read it whichever way the branch went.
func (l *lowerer) lowerCond(id int32) ValueID {
	var condID, thenID, elseID int32 = hir.NoID, hir.NoID, hir.NoID
	i := 0
	for _, c := range l.pkg.Children(id) {
		switch i {
		case 0:
			condID = c
		case 1:
			thenID = c
		case 2:
			elseID = c
		}
		i++
	}
	if condID == hir.NoID || thenID == hir.NoID {
		return NoVal
	}
	// Result slot type: prefer the consequence's inferred type, else the
	// alternative's, else i64. Created here so it dominates both arms.
	resT := l.typeOfNode(l.pkg.Node(thenID))
	if resT == NoType || resT == l.voidType {
		if elseID != hir.NoID {
			resT = l.typeOfNode(l.pkg.Node(elseID))
		}
	}
	if resT == NoType || resT == l.voidType {
		resT = l.b.Type("i64")
	}
	sink := l.b.EmitInt(OpConst, resT, 0, "")

	thenBlk := l.b.NewBlock("cond.then")
	elseBlk := l.b.NewBlock("cond.else")
	mergeBlk := l.b.NewBlock("cond.merge")
	cv := l.lowerExpr(condID)
	if cv != NoVal {
		l.b.Terminate(OpCondBr, []ValueID{cv}, []BlockID{thenBlk, elseBlk}, "")
	} else {
		l.b.Terminate(OpBr, nil, []BlockID{thenBlk}, "")
	}

	savedCap, savedSink := l.exprCapture, l.exprSink
	l.exprCapture = true
	l.exprSink = sink

	l.b.SetBlock(thenBlk)
	if v := l.lowerExpr(thenID); v != NoVal {
		l.captureArmValue(v)
	}
	// Terminate the block lowering actually ended in, not `thenBlk`: a nested
	// ternary moves the cursor to its own inner merge block, so checking
	// `thenBlk.Term` sees the inner cond-br and never branches the inner merge
	// to `mergeBlk`. Finalization then seals the inner merge with `return`,
	// silently truncating every statement after the ternary.
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	l.b.SetBlock(elseBlk)
	if elseID != hir.NoID {
		if v := l.lowerExpr(elseID); v != NoVal {
			l.captureArmValue(v)
		}
	}
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	l.exprCapture, l.exprSink = savedCap, savedSink
	l.b.SetBlock(mergeBlk)
	return sink
}

// cloneOptionElem clones a container element that is itself an option (`[]?T`)
// before it is moved into a read's sink slot.
//
// Moving it would be wrong in the same way a move of an owned `str` element is
// wrong (see the KindStr clone in lowerSafeIndex): `OpIndex` only BORROWS the
// container's storage, so the container keeps ownership of the element's
// payload. Handing that payload to the reader made the reader's drop free the
// buffer the container still points at — then the element's own overwrite-drop
// freed it a second time (`signal: trace/BPT trap`) — and any read after the
// arm saw a dangling pointer. OpClone on an option routes through codegen's
// emitClone option→option branch, which deep-copies an inline owned payload
// with @__nolang_opt_clone_<payload>.
func (l *lowerer) cloneOptionElem(optT TypeID, e ValueID) ValueID {
	if e == NoVal {
		return e
	}
	return l.b.Emit(OpClone, optT, []ValueID{e}, "")
}

// lowerNestedSafeIndex lowers `a[i][j]` — a subscript whose CONTAINER is itself
// a subscript — as two chained safe reads:
//
//	outer := a[i]                    ; ?Elem, bounds-checked
//	outer: { ok -> inner := outer[j] ; ?T, bounds-checked
//	                 sink = inner
//	         -> {}                   ; sink stays nil }
//
// Before this the outer read was left BARE (no hint reaches it — the consumer's
// hint belongs to the INNER read) and `[j]` was then lowered against it, so
// neither read was bounds-checked. Giving the inner read's hint to the outer one
// instead is worse: the KIndex case lowers its container with the same
// l.typeHint still in effect, so the hint landed on the outer VALUE and the
// inner read then did `len(?str)` / `index ?str` — "lencap kind: len/cap
// unsupported on ?char" on src/std/net/http.no's `.header-names[i][j] !=
// name.byte(j)`.
//
// The outer read is lowered with ITS OWN HIR type as the hint (`a[i]` on a
// `[32]str` is `?str`), which is exactly what a safe read produces, and any
// deeper nesting recurses through this same path.
// safeIndexHintFor returns the `?Elem` type a subscript node must be lowered
// with to get a BOUNDS-CHECKED read (docs 〈安全索引〉: an index read is always
// `?T`). `typeOfNode` cannot be used directly — by design it reports the BARE
// element type of `a[i]` — so the option is rebuilt here.
//
// The checker's inferred type for the node wins when it already spells an
// option (`x ?= v[i]`, `v ?str = a[i]`): that spelling carries the exact payload
// type the rest of the expression expects.
func (l *lowerer) safeIndexHintFor(nodeID int32) TypeID {
	if nodeID == hir.NoID {
		return NoType
	}
	if raw := l.pkg.InferredType(nodeID); raw != "" && raw != "void" && ty.IsOptionRaw(raw) {
		if t := l.b.Type(raw); t != l.voidType {
			return t
		}
	}
	et := l.typeOfNode(l.pkg.Node(nodeID))
	if et == NoType || et == l.voidType {
		return NoType
	}
	ety := l.mod.Type(et)
	if ety == nil || ety.Raw == "" {
		return NoType
	}
	if ety.Kind == KindOption || ty.IsOptionRaw(ety.Raw) {
		return et
	}
	if ot := l.b.Type("?" + ety.Raw); ot != l.voidType {
		return ot
	}
	return NoType
}

func (l *lowerer) lowerNestedSafeIndex(id, outerID, idxID int32) ValueID {
	optT := l.typeHint
	// The outer read's own result type is `?Elem`, NOT `Elem`. `typeOfNode` on a
	// subscript deliberately reports the BARE element type (it answers "what does
	// `a[i]` yield"), so using it directly as the hint made `hintIsOption()` false
	// and the outer read fell through to a bare, unchecked `OpIndex` — the read
	// this whole path exists to prevent.
	savedHint := l.typeHint
	// NEVER inherit the inner read's hint for the outer read: `optT` describes
	// what `a[i][j]` yields (e.g. `?char`), and hinting `a[i]` with it made the
	// outer read produce a `?char` whose payload is a `str`, which the inner
	// read then indexed as a char ("lencap kind: len/cap unsupported on ?char").
	// No hint at all (a bare outer read) is the old, honest behaviour.
	l.typeHint = NoType
	if h := l.safeIndexHintFor(outerID); h != NoType {
		l.typeHint = h
	}
	outerV := l.lowerExpr(outerID)
	l.typeHint = savedHint
	if outerV == NoVal {
		return NoVal
	}
	outerTy := l.valueTypeOf(outerV)
	if outerTy == NoType || outerTy == l.voidType {
		return NoVal
	}
	ot := l.mod.Type(outerTy)
	if ot == nil || ot.Kind != KindOption || ot.Elem == NoType {
		// Not an option after all (the checker typed `a[i]` as the bare
		// element): nothing to guard, keep the plain lowering.
		if idxV := l.lowerExpr(idxID); idxV != NoVal {
			if eT := l.elementTypeOf(outerV); eT != NoType && eT != l.voidType {
				return l.lowerIndexReadWith(id, outerV, idxV, eT, "")
			}
		}
		return NoVal
	}
	elemT := ot.Elem
	// Peel the payload into a slot in the dominating block (MIR has no phi, so
	// every branch convergence goes through a shared slot). The peel itself
	// happens in the ok arm, and it is only safe THERE: an absent option with a
	// BOXED payload (`?txt`, `?[]T`) has a null heap pointer, so peeling it would
	// dereference null. That is what the presence test below guards.
	peeled := l.b.Emit(OpConst, elemT, nil, "")
	if peeled == NoVal {
		return NoVal
	}
	// Present test: `outerV != nil` compares the TAG only (TagOnly), i.e.
	// "this option is not the none discriminant".
	nilConst := l.b.EmitInt(OpConst, outerTy, 0, "")
	boolT := l.b.Type("bool")
	present := l.b.Emit(OpNe, boolT, []ValueID{outerV, nilConst}, "")
	if present != NoVal {
		l.b.Mod.Insts[len(l.b.Mod.Insts)-1].TagOnly = true
	}
	// ERR test on the same tag-only basis. D11 起越界讀取回 err（tag 2）而非
	// nil，於是 `a[i]` 的「無元素」有兩種來源，語義完全不同：
	//   tag 1 (nil) —— 外層元素本身就是空的 `[]?T` 槽位，內層下標無從談起 → nil
	//   tag 2 (err) —— 外層下標越界 → 必須原樣上拋成 err
	// 只看 `!= nil` 會把 err 也當成「有元素」，接著把 err.err 的 payload 當成
	// 元素去下標（型別對不上，讀出垃圾/段錯誤）。
	errPattern := l.b.EmitOptionWrap(outerTy, 2, NoVal) // tag=2, zero payload
	isErr := NoVal
	if errPattern != NoVal {
		isErr = l.b.Emit(OpEq, boolT, []ValueID{outerV, errPattern}, "")
		if isErr != NoVal {
			l.b.Mod.Insts[len(l.b.Mod.Insts)-1].TagOnly = true
		}
	}

	sink := l.b.EmitInt(OpConst, optT, 0, "") // nil
	okBlk := l.b.NewBlock("nidx.ok")
	noneBlk := l.b.NewBlock("nidx.none")
	mergeBlk := l.b.NewBlock("nidx.merge")
	errBlk := NoBlock
	if isErr != NoVal && present != NoVal {
		// nidx.check 只在這裡建立：未建立卻先 NewBlock 會留下一個無前驅、無終止
		// 子的空塊，ensureReturn 會往裡補 `ret void`，非 void 函式直接驗證失敗。
		errBlk = l.b.NewBlock("nidx.err")
		checkBlk := l.b.NewBlock("nidx.check")
		l.b.Terminate(OpCondBr, []ValueID{isErr}, []BlockID{errBlk, checkBlk}, "")
		l.b.SetBlock(checkBlk)
		l.b.Terminate(OpCondBr, []ValueID{present}, []BlockID{okBlk, noneBlk}, "")
	} else if present != NoVal {
		l.b.Terminate(OpCondBr, []ValueID{present}, []BlockID{okBlk, noneBlk}, "")
	} else {
		l.b.Terminate(OpBr, nil, []BlockID{okBlk}, "")
	}

	l.b.SetBlock(okBlk)
	l.b.EmitMoveInto(peeled, outerV)
	savedIdxHint := l.typeHint
	l.typeHint = NoType
	idxV := l.lowerExpr(idxID)
	l.typeHint = savedIdxHint
	if idxV != NoVal {
		if eT := l.elementTypeOf(peeled); eT != NoType && eT != l.voidType {
			if inner := l.lowerIndexReadWith(id, peeled, idxV, eT, ""); inner != NoVal {
				l.b.EmitMoveInto(sink, inner)
			}
		}
	}
	// 🔴 Terminate the CURRENT block, not okBlk. The inner read is itself a
	// safe read, so it leaves the builder inside ITS merge block — terminating
	// okBlk (already terminated by the inner bounds check) left that merge block
	// open, and ensureReturn then appended `ret void` there: `main` returned
	// right after the nested read and every following statement vanished
	// (`tbl[i][0] == 'c'` printed nothing at all).
	if cur := l.b.CurrentBlock(); l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}
	l.b.SetBlock(noneBlk)
	if l.mod.Block(noneBlk).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}
	if errBlk != NoBlock {
		// 外層越界：重新建一個 err，訊息仍寫「index out of range」，位置用整個
		// 複合下標節點（外層與內層是同一個 `a[i][j]`）—— 上拋語義與
		// lowerSafeIndexAt 一致，slot 型別也仍舊是 optT。
		l.b.SetBlock(errBlk)
		if l.mod.Block(errBlk).Term == nil {
			if ev := l.indexOutOfRangeErr(optT, id); ev != NoVal {
				l.b.EmitMoveInto(sink, ev)
			}
			l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
		}
	}
	l.b.SetBlock(mergeBlk)
	return sink
}

// lowerIndexReadWith applies the read-side dispatch for `arrV[idxV]` once the
// element type is known: a consumer that wants an option gets a bounds-checked
// read (UTF-8 receiver / plain safe index), anything else gets a bare OpIndex.
// It is the KIndex case's own tail, factored out so the nested subscript path
// uses the identical rules.
//
// There is one write-side difference and it is not about cost: a write subject
// may also land on the APPEND position `i == len`, which creates the next
// lowerIndexReadWith lowers a subscript whose result is used as an option —
// both the READ `x ?= v[i]` and the match SUBJECT of a place-match write
// `v[i]: { ok -> it = x }`. They share ONE gate:
//
//	ok  iff  0 <= i < len
//
// There is no append position. A write that needs to grow the container says so
// with `push` (or `with-len` / `.len = n`); a subscript — read or write — only
// ever addresses an element that already exists. `i == len` and `i > len` are
// both errors (code.index-out), and neither invents a length.
func (l *lowerer) lowerIndexReadWith(id int32, arrV, idxV ValueID, elemT TypeID, promotedFrom string) ValueID {
	inBounds := l.pkg.Node(id).Has(hir.FlagInBounds)
	if l.hintIsOption() {
		if l.isUTF8IndexReceiver(arrV) {
			return l.lowerSafeUTF8Index(arrV, idxV, elemT, l.typeHint, inBounds, id)
		}
		return l.lowerSafeIndexAt(arrV, idxV, elemT, l.typeHint, inBounds, id)
	}
	iv := l.b.Emit(OpIndex, elemT, []ValueID{arrV, idxV}, "")
	l.mod.SetValueOrigin(iv, promotedFrom)
	// Mirror of the store side (see Inst.InBounds): the proof travels with the
	// instruction instead of dying in the branch above, so a consumer that only
	// sees MIR can tell a proven access from an unproven one. Purely
	// informational today — a bare OpIndex emits no check either way — but it is
	// what keeps read and write describable by one predicate.
	if inBounds {
		l.b.Mod.Insts[len(l.b.Mod.Insts)-1].InBounds = true
	}
	return iv
}

// lowerSafeIndexAt lowers a bounds-checked element read whose result is an
// option: in range -> ok(elem), out of range -> err (tag 2, code.index-out).
// It backs the parser's safe-index desugar (`x ?= v[i]` and
// `#{index-out=DEF} x = v[i]`), which both lower the read into a `?elem`
// binding and then match on it.
//
// The result slot is created in the block that dominates both arms (as an
// option-typed constant, i.e. nil), so the arms only ever overwrite it — MIR
// has no phi, every branch convergence goes through such a shared slot.
//
// `site` is the subscript node's id: the err built on the out-of-range branch
// carries that node's own file:line:col, so the user can locate the failing
// subscript. hir.NoID is only passed by internal callers that have no node.
func (l *lowerer) lowerSafeIndexAt(arrV, idxV ValueID, elemT, optT TypeID, inBounds bool, site int32) ValueID {
	i64T := l.b.Type("i64")
	boolT := l.b.Type("bool")
	if i64T == l.voidType || boolT == l.voidType {
		return NoVal
	}
	sink := l.b.EmitInt(OpConst, optT, 0, "") // nil: tag=1, zero payload
	// A container OF OPTIONS (`[]?T` / `[N]?T`): the element type already IS an
	// option, so the read yields the stored element as-is. Wrapping it again
	// would build a `?T` whose payload is a `?T` — the option struct is then
	// read as if it were the payload, so `v ?str = a[0]` bound garbage (an empty
	// string) and the subscript place-write SIGSEGV'd on the corrupted owned
	// pointer. `optT` and `elemT` are the same type in that case, which is the
	// test: it can only happen for `[]?T`, never for `[]T`.
	optElem := false
	if et := l.mod.Type(elemT); et != nil && et.Kind == KindOption && elemT == optT {
		optElem = true
	}
	if inBounds {
		// Provably in-bounds (constant subscript / for-range induction var /
		// fixed-len slice): skip the runtime idx<len comparison. The read still
		// yields ok(elem), so the user-side ?elem type is unchanged (D7/D9); the
		// dominated place-match write also needs no separate bound check.
		e := l.b.Emit(OpIndex, elemT, []ValueID{arrV, idxV}, "")
		if e != NoVal {
			if optElem {
				l.b.EmitMoveInto(sink, l.cloneOptionElem(optT, e))
			} else {
				if et := l.mod.Type(elemT); et != nil && et.Kind == KindStr {
					e = l.b.Emit(OpClone, elemT, []ValueID{e}, "")
				}
				wrapped := l.b.EmitOptionWrap(optT, 0, e)
				l.b.EmitMoveInto(sink, wrapped)
			}
		}
		return sink
	}
	n := l.b.Emit(OpLen, i64T, []ValueID{arrV}, "")
	if n == NoVal {
		return NoVal
	}
	zero := l.b.EmitInt(OpConst, i64T, 0, "")
	nonneg := l.b.Emit(OpGe, boolT, []ValueID{idxV, zero}, "")
	inRange := l.b.Emit(OpLt, boolT, []ValueID{idxV, n}, "")
	ok := l.b.Emit(OpAnd, boolT, []ValueID{nonneg, inRange}, "")

	okBlk := l.b.NewBlock("idx.ok")
	noneBlk := l.b.NewBlock("idx.none")
	mergeBlk := l.b.NewBlock("idx.merge")
	// "cold" on the terminator asks codegen to attach branch_weights so the
	// out-of-range arm (which builds a full err value: malloc + two str_clone +
	// memcpy) is laid out out of line instead of in the fall-through slot.
	l.b.Terminate(OpCondBr, []ValueID{ok}, []BlockID{okBlk, noneBlk}, "cold")

	l.b.SetBlock(okBlk)
	e := l.b.Emit(OpIndex, elemT, []ValueID{arrV, idxV}, "")
	if e != NoVal {
		// An owned element (str) read out of the container is only BORROWED
		// (OpIndex aliases the owner's storage). Wrapping it into the option
		// makes the move analysis treat the option as its owner, so the later
		// drop of the option would free a buffer the container still owns.
		// Clone so each side owns its own copy.
		//
		// `[]?T` is the exception (see the inBounds branch above): the element
		// is already the option the caller expects, so no re-wrap applies — but
		// it still has to be CLONED, because OpIndex only borrows it.
		if optElem {
			l.b.EmitMoveInto(sink, l.cloneOptionElem(optT, e))
		} else {
			if et := l.mod.Type(elemT); et != nil && et.Kind == KindStr {
				e = l.b.Emit(OpClone, elemT, []ValueID{e}, "")
			}
			wrapped := l.b.EmitOptionWrap(optT, 0, e)
			l.b.EmitMoveInto(sink, wrapped)
		}
	}
	if l.mod.Block(okBlk).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	// The out-of-range arm yields ERR (tag 2), not nil: D11 定案 —— 越界是程式
	// 錯誤，nil 專門留給「值確實不存在」（map 缺鍵 / `?T` 槽位為空）。兩者若
	// 都用 nil，`[N]?T` 的元素讀取就無法區分「越界」與「槽位是空的」。
	// 歷史版本只是「讓 sink 保持初始 nil」（當時第三態還沒用於越界）；改成 err
	// 後 sink 的 same-slot 語義不變（arm 只覆寫 sink），只是覆寫成一個帶
	// code.index-out + 下標位置的結構化 err。
	l.b.SetBlock(noneBlk)
	if l.mod.Block(noneBlk).Term == nil {
		if ev := l.indexOutOfRangeErr(optT, site); ev != NoVal {
			l.b.EmitMoveInto(sink, ev)
		}
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	l.b.SetBlock(mergeBlk)
	return sink
}

// indexOutOfRangeErr builds the `?T` value an out-of-range subscript yields:
// `err('index out of range', code.index-out)` carrying the subscript's own
// file:line:col. Returns NoVal when std's structured err is not linked (the
// historical %str-long message build), in which case the caller leaves the slot
// at nil and the old behaviour stands.
func (l *lowerer) indexOutOfRangeErr(optT TypeID, site int32) ValueID {
	if optT == NoType || optT == l.voidType {
		return NoVal
	}
	if l.mod.OptionErrRaw != errPayloadRawStd {
		return NoVal
	}
	msg := l.b.EmitStr(OpConst, l.b.Type("str"), "index out of range", "")
	code := l.codeValueByName("index-out")
	var node *hir.Node
	if site != hir.NoID {
		node = l.pkg.Node(site)
	}
	ev := l.buildErrValue(node, []ValueID{msg, code})
	if ev == NoVal {
		return NoVal
	}
	// tag 2 = err（見 codegen emitOptionWrap：0 = ok/val，1 = nil，2 = err）。
	return l.b.EmitOptionWrap(optT, 2, ev)
}

// codeValueByName returns the discriminant of the named `code` enum variant,
// falling back to `unknown` when std/err does not define it.
func (l *lowerer) codeValueByName(name string) ValueID {
	ct := l.b.Type("code")
	if ct == NoType || ct == l.voidType {
		ct = l.b.Type("i64")
	}
	idx := int64(0)
	vs, ok := l.enumVariants["code"]
	if !ok {
		return l.b.EmitInt(OpConst, ct, idx, "")
	}
	found := false
	for i, v := range vs {
		if v == name {
			idx, found = int64(i), true
			break
		}
	}
	if !found {
		for i, v := range vs {
			if v == "unknown" {
				idx = int64(i)
				break
			}
		}
	}
	return l.b.EmitInt(OpConst, ct, idx, "")
}

// isUTF8IndexReceiver reports whether indexing v must go through the UTF-8
// code-point read rather than a byte/element GEP — i.e. whether v is a `str`
// or a `txt` (codegen.isStrReceiver / isTxtReceiver express the same test, but
// that is the codegen's own view; here we read the MIR type directly).
func (l *lowerer) isUTF8IndexReceiver(v ValueID) bool {
	if v <= NoVal {
		return false
	}
	t := NoType
	if f := l.mod.Func(l.curFunc); f != nil {
		if tt, ok := f.LocalTypes[v]; ok {
			t = tt
		}
	}
	if t == NoType {
		if val := l.mod.Value(v); val != nil {
			t = val.Type
		}
	}
	if t == NoType {
		return false
	}
	ty := l.mod.Type(t)
	return ty != nil && (ty.Raw == "str" || ty.Raw == "txt")
}

// lowerSafeUTF8Index lowers a bounds-checked CODE POINT read `s[i]` on a str /
// txt receiver whose binding is an option: in range -> ok(code point), out of
// range -> err (tag 2, code.index-out) —— 與 lowerSafeIndexAt 同一定案：
// nil 只留給「值確實不存在」，碼點越界是程式錯誤，必須與 nil 可區分。
//
// 🔴 为什么不能用 lowerSafeIndex（OpLen 比较）：str 的 OpLen 是**字节**长度，
// 而 `s[i]` 的下标是**码点**下标；多字节串里后者恒不大于前者，却可以严格更小。
// `'héllo'` 的 OpLen=6 而只有 5 个码点，`s[5]` 于是通过 `5 < 6` 的界比较进入
// ok 分支，读到 @nolang.utf8_cp_at 的越界哨兵 -1，并把它当作 ok(-1) 交出去
// （实测：`ok branch it=4294967295`）。普通容器没有这个问题：那里的下标单位与
// OpLen 的单位同为「元素个数」。
//
// 修法是反过来信哨兵：先读，再拿读数与 -1 比较。这要求读数保持 i64 精度 ——
// 若 OpIndex 的目标型别是 i8/i32，-1 会被截断成 0xFF / 0xFFFFFFFF 而永远不等
// 于 -1，所以这里显式以 i64 发射读取，成功分支再 cast 回 elemT。
func (l *lowerer) lowerSafeUTF8Index(arrV, idxV ValueID, elemT, optT TypeID, inBounds bool, site int32) ValueID {
	i64T := l.b.Type("i64")
	boolT := l.b.Type("bool")
	if i64T == l.voidType || boolT == l.voidType {
		return l.lowerSafeIndexAt(arrV, idxV, elemT, optT, inBounds, site)
	}
	// Read at i64 so the -1 sentinel survives (see the comment above).
	cp := l.b.Emit(OpIndex, i64T, []ValueID{arrV, idxV}, "")
	if cp == NoVal {
		return NoVal
	}
	sink := l.b.EmitInt(OpConst, optT, 0, "") // nil: tag=1, zero payload
	if inBounds {
		// Provably in-bounds: skip the -1 sentinel check; the code-point read
		// at an in-range code-point index is always valid, wrap directly as ok.
		e := cp
		if elemT != i64T {
			e = l.b.Emit(OpCast, elemT, []ValueID{cp}, "")
		}
		wrapped := l.b.EmitOptionWrap(optT, 0, e)
		l.b.EmitMoveInto(sink, wrapped)
		return sink
	}
	minusOne := l.b.EmitInt(OpConst, i64T, -1, "")
	inRange := l.b.Emit(OpNe, boolT, []ValueID{cp, minusOne}, "")

	okBlk := l.b.NewBlock("cp.ok")
	noneBlk := l.b.NewBlock("cp.none")
	mergeBlk := l.b.NewBlock("cp.merge")
	l.b.Terminate(OpCondBr, []ValueID{inRange}, []BlockID{okBlk, noneBlk}, "")

	l.b.SetBlock(okBlk)
	e := cp
	if elemT != i64T {
		e = l.b.Emit(OpCast, elemT, []ValueID{cp}, "")
	}
	wrapped := l.b.EmitOptionWrap(optT, 0, e)
	l.b.EmitMoveInto(sink, wrapped)
	if l.mod.Block(okBlk).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	// The none arm yields err (tag 2), not the initial nil —— 與 lowerSafeIndexAt
	// 的越界語義一致；先前只讓 slot 停在 nil，`s[i]` 與「欄位不存在」就分不開。
	l.b.SetBlock(noneBlk)
	if l.mod.Block(noneBlk).Term == nil {
		if ev := l.indexOutOfRangeErr(optT, site); ev != NoVal {
			l.b.EmitMoveInto(sink, ev)
		}
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}

	l.b.SetBlock(mergeBlk)
	return sink
}

func (l *lowerer) lowerFor(n *hir.Node) {
	iterID := l.slot(n.Id, "iter")
	if iterID != hir.NoID {
		// Range-for: `for v in [a, b, c]` (v is the element) or `for v in lo..hi`.
		// Dispatch to the dedicated lowerer, which binds the loop variable so the
		// body can resolve it (previously `v` was never inserted into l.locals and
		// every use cascaded into an "unresolved identifier" lower-gap).
		bodyID := l.slot(n.Id, "body")
		l.lowerRangeFor(n, iterID, bodyID, l.b.CurrentBlock())
		return
	}

	// Repeat-N-times: `for ... * N { body }` (the HIR carries a `count` slot
	// with the integer N and no init/cond/update). Dispatch to the dedicated
	// lowerer, which runs body exactly N times. Without this, lowerFor ignored
	// the `count` slot and fell through to the init/cond/update path with all
	// three empty -> an unconditional `while(true)` -> infinite loop
	// (test-for3 hung under MIR=3 while legacy terminated correctly).
	countID := l.slot(n.Id, "count")
	if countID != hir.NoID {
		bodyID := l.slot(n.Id, "body")
		l.lowerCountFor(n, countID, bodyID)
		return
	}

	initID := l.slot(n.Id, "init")
	condID := l.slot(n.Id, "cond")
	updateID := l.slot(n.Id, "update")
	bodyID := l.slot(n.Id, "body")

	// Enclosing continuation: the merge block of the nearest enclosing
	// control-flow construct (pushed by the caller's lowerIf/lowerFor). We
	// terminate THIS loop's exit block to it when the loop is NOT the last
	// statement of its block — otherwise the exit block stays unterminated,
	// ensureReturn patches it with `ret void` (dropping every statement after
	// the loop), and the malformed CFG lets `opt` mangle the loop header into a
	// constant condition / infinite loop (e.g. `for v in [0..n)` inside an `if`
	// arm, and the fixed-array `to-str` method). At top level this is NoBlock,
	// so the fix is a no-op and ensureReturn still applies `ret` correctly.
	enclosingCont := NoBlock
	if len(l.contStack) > 0 {
		enclosingCont = l.contStack[len(l.contStack)-1]
	}

	pre := l.b.CurrentBlock()
	if initID != hir.NoID {
		l.lowerStmt(initID)
	}
	header := l.b.NewBlock("for.header")
	body := l.b.NewBlock("for.body")
	update := l.b.NewBlock("for.update")
	exit := l.b.NewBlock("for.exit")

	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update, label: n.S})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()

	// Register the loop continuation (the increment/update block) as the
	// enclosing continuation for any control-flow construct lowered inside the
	// body. Without this, an `if` that is the LAST statement of the loop body
	// sees no enclosing continuation, leaves its merge block unterminated, and
	// ensureReturn appends `ret void` — which terminates the WHOLE function
	// after the first iteration (e.g. str.to-upper emitting only the first
	// char). Pushing `update` makes the empty if-merge redirect here instead.
	l.contStack = append(l.contStack, update)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.SetBlock(pre)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(header)
	if condID != hir.NoID {
		c := l.lowerExpr(condID)
		if c != NoVal {
			l.b.Terminate(OpCondBr, []ValueID{c}, []BlockID{body, exit}, "")
		} else {
			l.b.Terminate(OpBr, nil, []BlockID{body}, "")
		}
	} else {
		l.b.Terminate(OpBr, nil, []BlockID{body}, "")
	}

	l.b.SetBlock(body)
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	if l.mod.Block(body).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}
	// Safety net: if the body fell off the end into a dangling (unterminated)
	// nested merge block — e.g. a non-terminal last statement after an `if`
	// whose merge stayed the current block — route it to the loop continuation
	// rather than leaving it orphaned for ensureReturn to patch with `ret void`.
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}

	l.b.SetBlock(update)
	if updateID != hir.NoID {
		l.lowerStmt(updateID)
	}
	if l.mod.Block(update).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{header}, "")
	}

	l.b.SetBlock(exit)
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
}

// resultOutParamFor returns the MIR value of the enclosing function's result
// out-parameter when `name` is currently bound to it, and NoVal otherwise.
//
// A Nolang function returns through named out-params (`skip-ws = (s str, pos i64)
// (p i64)`), so a loop that uses the result name as its loop variable
// (`p <- [pos..s.len-bytes()): { … }`) is writing the RETURN VALUE. Binding the
// loop variable to a freshly minted local therefore left the out-param at its
// zero-initialized default and the function always returned 0 — which made
// json-pool.skip-ws return 0 for every input and broke json.parse. Reusing the
// out-param's slot keeps the loop's writes visible to the caller.
func (l *lowerer) resultOutParamFor(name string) ValueID {
	if name == "" {
		return NoVal
	}
	f := l.mod.Func(l.curFunc)
	if f == nil {
		return NoVal
	}
	cur, ok := l.locals[name]
	if !ok || cur == NoVal {
		return NoVal
	}
	for _, rv := range f.ResultParams {
		if rv == cur {
			return rv
		}
	}
	return NoVal
}

// lowerChanRangeFor lowers `v <- ch:` — the channel receive loop.
//
// Two shapes share the syntax (see parser.parseChanLoopBody):
//
//	three-state  `<- ch: { ok -> ... nil -> ... err -> ... }`
//	             v is a ?T; the body runs on EVERY round (the last one is the
//	             nil/err that ends the loop), and `break` exits early.
//	element      `i <- ch: { co bar(i) }`
//	             v is the element T; the body runs only on rounds that produced
//	             a value, and nil/err end the loop without running the body.
//
// The back-edge condition is `status == 0` (the raw receive status), which is
// why OpChanRecv yields the status alongside the option: MIR has no instruction
// that reads an option's discriminant.
//
// CFG (no phi anywhere — every value lives in an alloca slot):
//
//	pre:    br header
//	header: (opt, status) = chan-recv ch ; ok = status == 0 ; br body
//	body:   v = opt (or its payload) ; <body> ; br cont
//	cont:   br ok ? header : exit
//	exit:   -> enclosing continuation
func (l *lowerer) lowerChanRangeFor(chV ValueID, varName string, elemForm bool, bodyID int32, pre BlockID, enclosingCont BlockID, label int32) {
	chanRaw := ""
	if t := l.valueTypeOf(chV); t != NoType {
		if mt := l.mod.Type(t); mt != nil {
			chanRaw = mt.Raw
		}
	}
	elemRaw := ""
	if strings.HasPrefix(chanRaw, "chan[") && strings.HasSuffix(chanRaw, "]") {
		elemRaw = chanRaw[len("chan[") : len(chanRaw)-1]
	}
	if elemRaw == "" {
		l.unsupported(l.curFuncName(), "chan-recv", "cannot determine the channel element type of "+chanRaw)
		return
	}
	optT := l.b.Type("?" + elemRaw)
	i64T := l.b.Type("i64")
	boolT := l.b.Type("bool")

	header := l.b.NewBlock("ch.header")
	body := l.b.NewBlock("ch.body")
	cont := l.b.NewBlock("ch.cont")
	exit := l.b.NewBlock("ch.exit")

	// `break` / `continue` inside the receive body target EXIT / cont: a
	// continue must re-run the back-edge test, not jump straight to header.
	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: cont, label: label})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	l.contStack = append(l.contStack, cont)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.SetBlock(pre)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(header)
	optV, statusV := l.b.EmitChanRecv(optT, i64T, chV)
	zero := l.b.EmitInt(OpConst, i64T, 0, "")
	okC := l.b.Emit(OpEq, boolT, []ValueID{statusV, zero}, "")
	if elemForm {
		// Only a round that produced a value enters the body.
		l.b.Terminate(OpCondBr, []ValueID{okC}, []BlockID{body, exit}, "")
	} else {
		l.b.Terminate(OpBr, nil, []BlockID{body}, "")
	}

	l.b.SetBlock(body)
	if elemForm {
		// Move the element OUT of the option: the option's payload is the only
		// owner, and OpMove peels it into a T-typed value that the body reads.
		if elemV := l.unwrapOptionOperand(optV); elemV != NoVal {
			l.locals[varName] = elemV
		} else {
			l.locals[varName] = optV
		}
	} else {
		l.locals[varName] = optV
	}
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	// Same continuation handling as the collection loop: a `break` terminates
	// the block early, and a nested if/merge may leave the CURRENT block (not
	// the body block) unterminated.
	if l.mod.Block(body).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{cont}, "")
	}
	if cur := l.b.CurrentBlock(); cur != NoBlock && cur != body && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{cont}, "")
	}

	l.b.SetBlock(cont)
	l.b.Terminate(OpCondBr, []ValueID{okC}, []BlockID{header, exit}, "")
	l.b.SetBlock(exit)
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
}

// lowerChanSelectFor lowers `i <- c1 | c2 | ...: { ... }`.
//
// Unlike a single-channel receive loop, the loop variable (and `it` inside the
// arms) binds the SELECTED CHANNEL itself (`chan[T]`), not an option. The body
// arms dispatch on channel identity; a bare `ok / nil / err ->` status match
// inside a channel arm is rewritten by the parser into a match on
// `<channel>.try-recv()`, so the ok arm's `it` (and the outer loop variable
// when it was named) is the received element. The loop ends when every channel
// is closed, drained, and has reported its nil status once (tracked by the
// per-loop retired mask passed to OpChanSelectRecv).
func (l *lowerer) lowerChanSelectFor(chans []ValueID, chanRaw string, varName string, bodyID int32, pre BlockID, enclosingCont BlockID, label int32) {
	if len(chans) == 0 {
		l.unsupported(l.curFuncName(), "chan-select", "missing channel expression")
		return
	}
	chanT := l.b.Type(chanRaw)
	if chanT == NoType {
		l.unsupported(l.curFuncName(), "chan-select", "cannot resolve channel type "+chanRaw)
		return
	}
	i64T := l.b.Type("i64")
	boolT := l.b.Type("bool")

	header := l.b.NewBlock("sel.header")
	body := l.b.NewBlock("sel.body")
	cont := l.b.NewBlock("sel.cont")
	exit := l.b.NewBlock("sel.exit")

	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: cont, label: label})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	l.contStack = append(l.contStack, cont)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.SetBlock(pre)
	// Per-entry retired mask: zeroed each time the loop is entered (a select
	// inside an outer loop must start with a fresh mask). The select runtime
	// sets a bit after selecting a closed+drained channel once, so its nil
	// status arm runs exactly once and the loop then ends.
	maskV := l.b.EmitInt(OpConst, i64T, 0, "")
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(header)
	selV, statusV := l.b.EmitChanSelectRecv(chanT, i64T, chans, maskV)
	zero := l.b.EmitInt(OpConst, i64T, 0, "")
	one := l.b.EmitInt(OpConst, i64T, 1, "")
	// status 0 = selected (enter body); 1 = all closed (exit); 2 = retry.
	okC := l.b.Emit(OpEq, boolT, []ValueID{statusV, zero}, "")
	isClosed := l.b.Emit(OpEq, boolT, []ValueID{statusV, one}, "")
	retryC := l.b.Emit(OpNot, boolT, []ValueID{isClosed}, "")
	l.b.Terminate(OpCondBr, []ValueID{okC}, []BlockID{body, cont}, "")

	l.b.SetBlock(body)
	// The loop variable is the channel handle itself.
	l.locals[varName] = selV
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	if l.mod.Block(body).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{cont}, "")
	}
	if cur := l.b.CurrentBlock(); cur != NoBlock && cur != body && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{cont}, "")
	}

	l.b.SetBlock(cont)
	l.b.Terminate(OpCondBr, []ValueID{retryC}, []BlockID{header, exit}, "")
	l.b.SetBlock(exit)
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
}

// lowerRangeFor lowers a range-for: `for v in COLLECTION { body }` where v is
// bound to each element of COLLECTION, and `for v in LO..HI { body }` where v is
// bound to each integer in [LO, HI). It is the loop-variable-binding counterpart
// of the classic init/cond/update for (which already worked). The variable is
// inserted into l.locals so body expressions resolve it instead of cascading into
// unresolved-identifier lower-gaps.
func (l *lowerer) lowerRangeFor(n *hir.Node, iterID int32, bodyID int32, pre BlockID) {
	// Enclosing continuation: the merge block of the nearest enclosing
	// control-flow construct (pushed by the caller's lowerIf/lowerFor). Same
	// rationale as lowerFor: terminate this range-for's exit block to it when
	// the loop is not the last statement of its block, so the loop exit is not
	// left unterminated (which mangles the CFG into a constant-condition /
	// infinite loop once `opt` sees it). At top level this is NoBlock.
	enclosingCont := NoBlock
	if len(l.contStack) > 0 {
		enclosingCont = l.contStack[len(l.contStack)-1]
	}

	iterNode := l.pkg.Node(iterID)
	if iterNode == nil {
		l.unsupported(l.curFuncName(), "for-range", "missing iter node")
		return
	}
	varName := l.pkg.Str(iterNode.S)
	// KIter.First is built by Builder.List, which DROPS NoID children — so for
	// `for i in [a,b,c]` (no KRange) First is just [KArrayLit], and for
	// `for i in lo..hi` (no RangeExpr) it is just [KRange]. Detect by child kind
	// rather than by position.
	var rangeNodeID, rangeExprID int32
	for _, c := range l.pkg.Children(iterID) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		if cn.Kind == hir.KRange {
			rangeNodeID = c
		} else {
			rangeExprID = c
		}
	}

	// --- channel receive form: v <- ch ---
	// Must come before the integer-range branch: a channel iteration carries
	// neither a KRange child nor a collection, so every later test would fall
	// through to "cannot determine element type of collection".
	if iterNode.Kind == hir.KChanIter {
		if rangeExprID == hir.NoID {
			l.unsupported(l.curFuncName(), "chan-recv", "missing channel expression")
			return
		}
		chV := l.lowerExpr(rangeExprID)
		if chV == NoVal {
			return
		}
		l.lowerChanRangeFor(chV, varName, iterNode.Has(hir.FlagChanElem), bodyID, pre, enclosingCont, n.S)
		return
	}
	if iterNode.Kind == hir.KChanSelectIter {
		chans := make([]ValueID, 0, len(l.pkg.Children(iterID)))
		chanRaw := ""
		for _, cid := range l.pkg.Children(iterID) {
			cv := l.lowerExpr(cid)
			if cv == NoVal {
				return
			}
			chans = append(chans, cv)
			raw := ""
			if t := l.valueTypeOf(cv); t != NoType {
				if mt := l.mod.Type(t); mt != nil {
					raw = mt.Raw
				}
			}
			if raw == "" {
				l.unsupported(l.curFuncName(), "chan-select", "cannot determine the channel element type")
				return
			}
			if chanRaw == "" {
				chanRaw = raw
			} else if chanRaw != raw {
				l.unsupported(l.curFuncName(), "chan-select", "all channels must share the same element type, got "+chanRaw+" and "+raw)
				return
			}
		}
		l.lowerChanSelectFor(chans, chanRaw, varName, bodyID, pre, enclosingCont, n.S)
		return
	}
	// --- integer range form: for v in lo..hi ---
	if rangeNodeID != hir.NoID {
		rn := l.pkg.Node(rangeNodeID)
		if rn == nil || rn.Kind != hir.KRange {
			l.unsupported(l.curFuncName(), "for-range", "unsupported iter form")
			return
		}
		leftInc := rn.Has(hir.FlagLeftInc)   // '[' -> start inclusive
		rightInc := rn.Has(hir.FlagRightInc) // ']' -> end inclusive
		elemT := l.b.Type("i64")
		// A for-range bound may be omitted (open interval): `[a..]` runs up to the
		// type maximum, `[..b]` starts from the type minimum, `[..]` spans the whole
		// type. tohir stores only present bounds as named slots, so an absent bound
		// has no slot; materialise it as the i64 extreme (loop element type is
		// always i64). Exclusivity of an OMITTED bracket is meaningless at the
		// extreme and is still applied by the shared exclOff / `<=` logic below.
		startID := l.slot(rangeNodeID, "start")
		endID := l.slot(rangeNodeID, "end")
		var startV, endV ValueID
		if startID != hir.NoID {
			startV = l.lowerExpr(startID)
		} else {
			startV = l.b.EmitInt(OpConst, elemT, math.MinInt64, "")
		}
		if endID != hir.NoID {
			endV = l.lowerExpr(endID)
		} else {
			endV = l.b.EmitInt(OpConst, elemT, math.MaxInt64, "")
		}
		if startV == NoVal || endV == NoVal {
			return
		}
		// Allocate the loop variable as a local with its own alloca slot. Using
		// b.Param would mint a value id WITHOUT a slot (params are only slotted
		// when registered into f.Params, which loop vars are not) -> the init
		// move would hit "move destination has no slot". Emitting a zero const
		// gives it a Dst-backed slot; the init move below overwrites it.
		// resultOutParamFor: when the loop variable IS the function's named
		// result out-param, drive that slot directly instead of a fresh local.
		iSlot := l.resultOutParamFor(varName)
		if iSlot == NoVal {
			iSlot = l.b.EmitInt(OpConst, elemT, 0, varName)
		}
		l.locals[varName] = iSlot
		// init v = lo +/- (leftInc?0:1), stepping toward hi. Nolang ranges are
		// bidirectional: `for i in [5..0)` counts DOWN (5,4,3,2,1). The loop
		// direction is inferred from the bounds (ascending iff lo <= hi); the
		// step and the comparison operator both depend on it. The IR has no
		// select/mux op, so the direction is resolved with branches on the
		// loop-invariant bounds (opt hoists them out of the loop body).
		exclOff := int64(0)
		if !leftInc {
			exclOff = 1
		}
		offV := l.b.EmitInt(OpConst, elemT, exclOff, "")
		initAsc := l.b.Emit(OpAdd, elemT, []ValueID{startV, offV}, "")
		initDesc := l.b.Emit(OpSub, elemT, []ValueID{startV, offV}, "")
		initAscB := l.b.NewBlock("rng.init.asc")
		initDescB := l.b.NewBlock("rng.init.desc")
		initJoin := l.b.NewBlock("rng.init.join")
		l.b.SetBlock(pre)
		l.b.Terminate(OpCondBr, []ValueID{l.b.Emit(OpLe, l.b.Type("bool"), []ValueID{startV, endV}, "")},
			[]BlockID{initAscB, initDescB}, "")
		l.b.SetBlock(initAscB)
		l.b.EmitMoveInto(iSlot, initAsc)
		l.b.Terminate(OpBr, nil, []BlockID{initJoin}, "")
		l.b.SetBlock(initDescB)
		l.b.EmitMoveInto(iSlot, initDesc)
		l.b.Terminate(OpBr, nil, []BlockID{initJoin}, "")

		header := l.b.NewBlock("for.header")
		body := l.b.NewBlock("for.body")
		update := l.b.NewBlock("for.update")
		exit := l.b.NewBlock("for.exit")
		l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update, label: n.S})
		defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
		// Register the loop continuation as the enclosing continuation so an
		// empty if-merge inside the body redirects here (see lowerFor).
		l.contStack = append(l.contStack, update)
		defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()
		l.b.SetBlock(initJoin)
		l.b.Terminate(OpBr, nil, []BlockID{header}, "")
		l.b.SetBlock(header)
		// Ascending: `i < hi` (']' -> `<=`). Descending: `i > hi` (']' -> `>=`).
		ascCmpOp, descCmpOp := OpLt, OpGt
		if rightInc {
			ascCmpOp, descCmpOp = OpLe, OpGe
		}
		hdAsc := l.b.NewBlock("for.hd.asc")
		hdDesc := l.b.NewBlock("for.hd.desc")
		l.b.Terminate(OpCondBr, []ValueID{l.b.Emit(OpLe, l.b.Type("bool"), []ValueID{startV, endV}, "")},
			[]BlockID{hdAsc, hdDesc}, "")
		l.b.SetBlock(hdAsc)
		ca := l.b.Emit(ascCmpOp, l.b.Type("bool"), []ValueID{iSlot, endV}, "")
		l.b.Terminate(OpCondBr, []ValueID{ca}, []BlockID{body, exit}, "")
		l.b.SetBlock(hdDesc)
		cd := l.b.Emit(descCmpOp, l.b.Type("bool"), []ValueID{iSlot, endV}, "")
		l.b.Terminate(OpCondBr, []ValueID{cd}, []BlockID{body, exit}, "")
		l.b.SetBlock(body)
		if bodyID != hir.NoID {
			l.lowerBlock(bodyID)
		}
		if l.mod.Block(body).Term == nil {
			l.b.Terminate(OpBr, nil, []BlockID{update}, "")
		}
		if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
			l.b.Terminate(OpBr, nil, []BlockID{update}, "")
		}
		l.b.SetBlock(update)
		// Step: +1 ascending, -1 descending (direction resolved by branch).
		upAsc := l.b.NewBlock("for.upd.asc")
		upDesc := l.b.NewBlock("for.upd.desc")
		l.b.Terminate(OpCondBr, []ValueID{l.b.Emit(OpLe, l.b.Type("bool"), []ValueID{startV, endV}, "")},
			[]BlockID{upAsc, upDesc}, "")
		l.b.SetBlock(upAsc)
		l.b.EmitMoveInto(iSlot, l.b.Emit(OpAdd, elemT, []ValueID{iSlot, l.b.EmitInt(OpConst, elemT, 1, "")}, ""))
		l.b.Terminate(OpBr, nil, []BlockID{header}, "")
		l.b.SetBlock(upDesc)
		l.b.EmitMoveInto(iSlot, l.b.Emit(OpSub, elemT, []ValueID{iSlot, l.b.EmitInt(OpConst, elemT, 1, "")}, ""))
		l.b.Terminate(OpBr, nil, []BlockID{header}, "")
		l.b.SetBlock(exit)
		if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
			l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
		}
		return
	}

	// --- collection form: for v in [a, b, c]  (v is the element) ---
	if rangeExprID == hir.NoID {
		l.unsupported(l.curFuncName(), "for-range", "empty range expression")
		return
	}
	arrV := l.lowerExpr(rangeExprID)
	if arrV == NoVal {
		return
	}
	// --- string form: for c <- s  (c is a CODE POINT, not a byte) ---
	// docs/docs/lang/str.md promises that `for c <- s` walks Unicode code
	// points and is the O(n) alternative to the O(n^2) `for i <- [0..s.len())`
	// + `s[i]` pattern. The generic collection loop below indexes with a
	// LINEAR index and steps by 1, which over a str walks BYTES (measured
	// before this branch: '日本語' yielded 230,151,165,230,156,172,232,170,158
	// instead of 26085,26412,35486). Give str its own loop: a byte cursor
	// advanced by the decoded code point's UTF-8 width.
	if ty := l.valueTypeOf(arrV); ty != NoType {
		if sty := l.mod.Type(ty); sty != nil && sty.Raw == "str" {
			l.lowerStrRangeFor(arrV, varName, bodyID, pre, enclosingCont, n.S)
			return
		}
	}
	elemT := l.elementTypeOf(arrV)
	if elemT == l.voidType {
		l.unsupported(l.curFuncName(), "for-range", "cannot determine element type of collection")
		return
	}
	idxT := l.b.Type("i64")
	// Determine the collection length. Fixed arrays have a compile-time
	// size (KindArray.Sizes[0]); slices/vecs need a runtime OpLen (field 0
	// of %vec). Support both so `for i in slice_expr` works, not just
	// `for i in [a, b, c]`.
	var lengthV ValueID = NoVal
	if t := l.valueTypeOf(arrV); t != NoType {
		if ty := l.mod.Type(t); ty != nil && ty.Kind == KindArray && len(ty.Sizes) > 0 {
			lengthV = l.b.EmitInt(OpConst, idxT, ty.Sizes[0], "")
		}
	}
	if lengthV == NoVal {
		// Runtime length: emit OpLen on the collection value. codegen
		// extracts field 0 (len) from %vec / %str-long.
		lengthV = l.b.Emit(OpLen, idxT, []ValueID{arrV}, "")
	}

	// Same slot-allocation rationale as the integer-range form: emit a zero
	// const so the index variable gets a Dst-backed alloca slot.
	idxSlot := l.b.EmitInt(OpConst, idxT, 0, varName+"#idx")
	// pre: idx = 0
	l.b.SetBlock(pre)
	l.b.EmitMoveInto(idxSlot, l.b.EmitInt(OpConst, idxT, 0, ""))

	header := l.b.NewBlock("for.header")
	body := l.b.NewBlock("for.body")
	update := l.b.NewBlock("for.update")
	exit := l.b.NewBlock("for.exit")
	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update, label: n.S})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	// Register the loop continuation as the enclosing continuation so an empty
	// if-merge inside the body redirects here (see lowerFor).
	l.contStack = append(l.contStack, update)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(header)
	condV := l.b.Emit(OpLt, l.b.Type("bool"), []ValueID{idxSlot, lengthV}, "")
	l.b.Terminate(OpCondBr, []ValueID{condV}, []BlockID{body, exit}, "")

	// Body entry: bind v = collection[idx]. Emitted here (not in pre) so it runs
	// once per iteration, reloading the current element into v's slot.
	l.b.SetBlock(body)
	iSlot := l.b.Emit(OpIndex, elemT, []ValueID{arrV, idxSlot}, "")
	if outP := l.resultOutParamFor(varName); outP != NoVal {
		// `for v in [a,b,c]` where v is the function's result out-param: move
		// each element into the out-param slot so the caller sees it.
		l.b.EmitMoveInto(outP, iSlot)
		iSlot = outP
		l.locals[varName] = iSlot
	} else {
		l.locals[varName] = iSlot
		// `x <- a` binds x to the ELEMENT, not to a copy: reads re-read a[idx]
		// and writes store into it (elemplace.go). Without this, every write
		// through the loop variable — `x = v`, and `it = v` in a match arm on
		// x — landed in the dead per-iteration slot and vanished, while the
		// equivalent `a[i]: { ok -> it = v }` wrote through. `iSlot` above
		// stays the binding's initial value for type queries and for readers
		// that bypass lowerExpr (it is a plain element read either way).
		//
		// A MAP is excluded: its "index" is a key and the positional element
		// store would GEP into the hashmap struct (the same reason `m[k] = v`
		// lowers to `.put`, see lowerAssignNode's KIndex case). Iterating a map
		// is not supported beyond this point anyway, so a write stays a local
		// rebind rather than corrupting the table.
		if _, _, _, isMap := l.mapIndexTypes(arrV); !isMap {
			baseName := l.dotRootName(rangeExprID)
			restore := l.bindElemPlace(varName, elemPlace{arr: arrV, idx: idxSlot, elemT: elemT, name: baseName})
			defer restore()
		}
	}
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	if l.mod.Block(body).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}

	l.b.SetBlock(update)
	one := l.b.EmitInt(OpConst, idxT, 1, "")
	nextIdx := l.b.Emit(OpAdd, idxT, []ValueID{idxSlot, one}, "")
	l.b.EmitMoveInto(idxSlot, nextIdx)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(exit)
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
}

// lowerStrRangeFor lowers `for c <- s` on a `str`: c is bound to each UTF-8
// CODE POINT of s, in order, as a `char` (i32) — the traversal counterpart of
// the code-point indexed `s[i]` (see codegen.emitStrCpIndex and
// docs/docs/lang/str.md).
//
// Shape:
//
//	off = 0
//	while off < s.len-bytes() {
//	    c   = utf8_at(s, off)        ; OpUtf8At — one sequence, O(1)
//	    w   = 1 + (c >= 0x80) + (c >= 0x800) + (c >= 0x10000)
//	    <body>
//	    off = off + w
//	}
//
// The byte length comes from OpLen (field 0 of %str-long, which is the BYTE
// count — `s.len()` is a std function that counts code points on top of it).
// The cursor advances by the width DERIVED FROM THE CODE POINT rather than by
// re-scanning: the three UTF-8 length classes are nested thresholds, so the
// arithmetic is exact, and the resulting walk is a single O(n) pass.
//
// The width is computed and parked in its own slot BEFORE the body runs, so a
// body that reassigns the loop variable cannot shift the cursor. `c` is bound
// to a private slot seeded from the decoded value; the body sees a copy.
func (l *lowerer) lowerStrRangeFor(arrV ValueID, varName string, bodyID int32, pre BlockID, enclosingCont BlockID, label int32) {
	idxT := l.b.Type("i64")
	charT := l.b.Type("char")
	boolT := l.b.Type("bool")
	zero := func() ValueID { return l.b.EmitInt(OpConst, idxT, 0, "") }

	// Byte length of the buffer (the cursor's bound).
	byteLen := l.b.Emit(OpLen, idxT, []ValueID{arrV}, "")
	// Each of these becomes a real Dst-backed alloca slot (see lowerRangeFor's
	// note: a bare Param value id would have no slot and the moves would fail).
	offSlot := l.b.EmitInt(OpConst, idxT, 0, varName+"#off")
	cpSlot := l.b.EmitInt(OpConst, charT, 0, varName+"#cp")
	widthSlot := l.b.EmitInt(OpConst, idxT, 0, varName+"#w")

	l.b.SetBlock(pre)
	l.b.EmitMoveInto(offSlot, zero())

	header := l.b.NewBlock("for.header")
	body := l.b.NewBlock("for.body")
	update := l.b.NewBlock("for.update")
	exit := l.b.NewBlock("for.exit")
	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update, label: label})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	// Register the loop continuation as the enclosing continuation so an empty
	// if-merge inside the body redirects here (see lowerFor / lowerRangeFor).
	l.contStack = append(l.contStack, update)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.Terminate(OpBr, nil, []BlockID{header}, "")
	l.b.SetBlock(header)
	condV := l.b.Emit(OpLt, boolT, []ValueID{offSlot, byteLen}, "")
	l.b.Terminate(OpCondBr, []ValueID{condV}, []BlockID{body, exit}, "")

	l.b.SetBlock(body)
	cpV := l.b.Emit(OpUtf8At, charT, []ValueID{arrV, offSlot}, "")
	l.b.EmitMoveInto(cpSlot, cpV)
	// w = 1 + (c >= 0x80) + (c >= 0x800) + (c >= 0x10000)
	w := l.b.EmitInt(OpConst, idxT, 1, "")
	for _, bound := range []int64{0x80, 0x800, 0x10000} {
		ge := l.b.Emit(OpGe, boolT, []ValueID{cpSlot, l.b.EmitInt(OpConst, charT, bound, "")}, "")
		gi := l.b.Emit(OpCast, idxT, []ValueID{ge}, "")
		w = l.b.Emit(OpAdd, idxT, []ValueID{w, gi}, "")
	}
	l.b.EmitMoveInto(widthSlot, w)

	// Bind the loop variable to a private slot holding this iteration's code
	// point (the body must not be able to move the cursor by writing to it).
	iSlot := l.b.EmitInt(OpConst, charT, 0, varName)
	l.b.EmitMoveInto(iSlot, cpSlot)
	if outP := l.resultOutParamFor(varName); outP != NoVal {
		l.b.EmitMoveInto(outP, iSlot)
		iSlot = outP
	}
	l.locals[varName] = iSlot
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	if l.mod.Block(body).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}

	l.b.SetBlock(update)
	l.b.EmitMoveInto(offSlot, l.b.Emit(OpAdd, idxT, []ValueID{offSlot, widthSlot}, ""))
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(exit)
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
}

// lowerCountFor lowers a repeat-N-times loop: `for ... * N { body }` (the HIR
// carries a `count` slot with the integer N and no init/cond/update). It runs
// body exactly N times. Without this, lowerFor ignored the `count` slot and
// fell through to the init/cond/update path with all three empty -> an
// unconditional `while(true)` -> infinite loop (test-for3 hung under MIR=3
// while legacy terminated correctly). The counter is a real local slot
// decremented each iteration; the loop terminates when it reaches zero.
func (l *lowerer) lowerCountFor(n *hir.Node, countID int32, bodyID int32) {
	// Enclosing continuation: the merge block of the nearest enclosing
	// control-flow construct (pushed by the caller's lowerIf/lowerFor). Same
	// rationale as lowerFor / lowerRangeFor: terminate this loop's exit block
	// to it when the loop is not the last statement of its block, so the loop
	// exit is not left unterminated (which mangles the CFG into a constant
	// condition / infinite loop once `opt` sees it).
	enclosingCont := NoBlock
	if len(l.contStack) > 0 {
		enclosingCont = l.contStack[len(l.contStack)-1]
	}

	cntV := l.lowerExpr(countID)
	if cntV == NoVal {
		return
	}
	idxT := l.valueTypeOf(cntV)
	if idxT == NoType || idxT == l.voidType {
		idxT = l.b.Type("i64")
	}
	// Counter variable: give it a real Dst-backed slot (same rationale as
	// lowerRangeFor — a bare Param value id has no slot and the init move
	// would hit "move destination has no slot"). The zero const below seeds
	// the slot; the move overwrites it with N.
	iSlot := l.b.EmitInt(OpConst, idxT, 0, "ri")
	pre := l.b.CurrentBlock()
	l.b.SetBlock(pre)
	l.b.EmitMoveInto(iSlot, cntV)

	header := l.b.NewBlock("for.header")
	body := l.b.NewBlock("for.body")
	update := l.b.NewBlock("for.update")
	exit := l.b.NewBlock("for.exit")
	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update, label: n.S})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	// Register the loop continuation as the enclosing continuation so an empty
	// if-merge inside the body redirects here (see lowerFor / lowerRangeFor).
	l.contStack = append(l.contStack, update)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.SetBlock(pre)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")
	l.b.SetBlock(header)
	zero := l.b.EmitInt(OpConst, idxT, 0, "")
	condV := l.b.Emit(OpGt, l.b.Type("bool"), []ValueID{iSlot, zero}, "")
	l.b.Terminate(OpCondBr, []ValueID{condV}, []BlockID{body, exit}, "")
	l.b.SetBlock(body)
	if bodyID != hir.NoID {
		l.lowerBlock(bodyID)
	}
	if l.mod.Block(body).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}
	l.b.SetBlock(update)
	one := l.b.EmitInt(OpConst, idxT, 1, "")
	nextV := l.b.Emit(OpSub, idxT, []ValueID{iSlot, one}, "")
	l.b.EmitMoveInto(iSlot, nextV)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")
	l.b.SetBlock(exit)
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
}

// valueTypeOf returns the static type id of a value, consulting the current
// function's LocalTypes first (authoritative for call results) then the global
// value table. Returns NoType when unknown.
func (l *lowerer) valueTypeOf(v ValueID) TypeID {
	if v <= NoVal {
		return NoType
	}
	if f := l.mod.Func(l.curFunc); f != nil {
		if t, ok := f.LocalTypes[v]; ok {
			return t
		}
	}
	if val := l.mod.Value(v); val != nil {
		return val.Type
	}
	return NoType
}

// fieldTypeOf returns the MIR TypeID of a named field within the struct type
// of the receiver value. It mirrors codegen's structKeyOf + FieldIndex lookup
// so the lowerer can set a type hint for LHS-inferred builtins assigned to a
// struct field (`.hs-buf = with-cap(65536)`). Returns NoType when the field
// or struct type cannot be resolved.
func (l *lowerer) fieldTypeOf(recvV ValueID, fieldName string) TypeID {
	raw := l.valueRaw(recvV)
	if raw == "" {
		return NoType
	}
	// Strip option prefix: `?T.field` should resolve to T's field.
	raw = ty.StripOptionRaw(raw)
	// Resolve the struct key: try exact, then suffix match (e.g. `conn` ->
	// `tls.conn`), mirroring codegen's structKeyOf.
	key := raw
	if _, ok := l.mod.StructFields[key]; !ok {
		found := ""
		for k := range l.mod.StructFields {
			if k == raw || strings.HasSuffix(k, "."+raw) {
				found = k
				break
			}
		}
		if found == "" {
			// Fallback for hashmap specialized structs: the generic_structs
			// pass instantiates hashmap-str-tmpl into hashmap-str-i64 (etc.),
			// but the HIR struct definition may use the template name while the
			// method's self parameter type uses the specialized name. Try
			// matching by prefix: if raw starts with "hashmap-", look for any
			// StructFields key that starts with the same prefix and ends with
			// "-tmpl".
			if strings.HasPrefix(raw, "hashmap-") {
				parts := strings.SplitN(raw, "-", 3)
				prefix := ""
				if len(parts) >= 2 {
					prefix = parts[0] + "-" + parts[1] + "-"
				}
				for k := range l.mod.StructFields {
					if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, "-tmpl") {
						found = k
						break
					}
				}
			}
			if found == "" {
				return NoType
			}
		}
		key = found
	}
	fields, ok := l.mod.StructFields[key]
	if !ok {
		return NoType
	}
	for _, f := range fields {
		if f.Name == fieldName && f.TypeRaw != "" {
			return l.b.Type(f.TypeRaw)
		}
	}
	return NoType
}

// expandTypeAlias resolves a nolang value-type alias (e.g. `fd` -> `i64`,
// recorded by collectValueTypeAliases) to its underlying type name. It is used
// so a method call on a newtype receiver (`fd.to-str`) forms the same callee
// the legacy backend emits (`i64.to-str`). Names that are not registered
// aliases are returned unchanged.
//
// The structured answer comes first: the module pool carries a mirTypeResolver
// over the very same registry, so `tyOf(name).Underlying()` is this lookup with
// the alias chain already parsed. The registry read after it is not a second
// source of truth — it covers the ordering window where a spelling was interned
// BEFORE collectValueTypeAliases ran (Under is recorded at parse time), so the
// expansion cannot be skipped just because the type came first.
func (l *lowerer) expandTypeAlias(name string) string {
	if name == "" {
		return name
	}
	if under := l.mod.tyOf(name).Underlying(); under != nil {
		if raw := under.Raw(); raw != "" && raw != name {
			return raw
		}
	}
	if l.mod.ValueTypeAliases != nil {
		if t, ok := l.mod.ValueTypeAliases[name]; ok {
			return t
		}
	}
	return name
}

// resolveModuleCallName resolves a MODULE-namespace call (`mod.fn`, e.g.
// `helper.compute-str`, `num.rotate-left`) to the funcNames key the MIR backend
// actually registered for that free function. nolang stores free functions from
// a `# /path` module under their BARE name (the HIR merge keeps `compute-str`,
// not `helper.compute-str`), while the source call uses the module prefix. The
// legacy backend resolves the module-prefixed call to the same bare function via
// its module table; mirroring that here lets cross-module calls lower instead of
// reporting "unknown callee helper.compute-str" (tests/mem-safety/bug13-*.no).
// When the prefixed name IS registered (e.g. `io.writer.write`, a method whose
// name is naturally qualified) it is preferred; otherwise the bare name wins.
func (l *lowerer) resolveModuleCallName(recvName, method string) string {
	qualified := recvName + "." + method
	if _, ok := l.funcNames[qualified]; ok {
		return qualified
	}
	// A module and a type with the same name are both prefixed during HIR
	// lowering, so transport.own-bytes is registered as
	// transport.transport.own-bytes. Resolve that exact collision before the
	// owner-checked bare fallback; an unrelated private helper named own-bytes
	// must neither hijack nor block the qualified call.
	if doubled := recvName + "." + qualified; doubled != qualified {
		if _, ok := l.funcNames[doubled]; ok {
			return doubled
		}
	}
	if _, ok := l.funcNames[method]; ok {
		// The bare-name fallback only serves module functions the merge kept
		// under their bare name. It MUST be validated against the defining
		// module: an unrelated same-named user function (main program or a
		// different module) would hijack a std-qualified call like
		// `fs.is-file()` — and if that function's body itself calls
		// `fs.is-file()`, the hijack is direct self-recursion: a
		// stack-overflow SIGSEGV at runtime instead of a compile error. When
		// the bare definition is owned by a different module, keep the
		// qualified name: a std builtin name still resolves via
		// lookupBuiltin's bare fallback in codegen, and a genuine mismatch
		// surfaces as "unknown callee" at compile time.
		if owner, recorded := l.pkg.FuncOwners[method]; !recorded || owner == recvName {
			return method
		}
	}
	return l.resolveOverloadedFuncName(qualified)
}

// mangleTypeReplacer mirrors build.sanitizeTypeForName — the surface-AST
// mangler that turns a declared parameter type into an LLVM-identifier-safe
// token. It is duplicated here (rather than imported) because package build
// depends on package mir, so the dependency cannot be inverted.
var mangleTypeReplacer = strings.NewReplacer(
	"[]", "slice.",
	"?", "opt.",
	"ptr ", "ptr.",
	"[", "arr",
	"]", ".",
	" ", "_",
	"|", "-",
)

// resolveOverloadedFuncName maps a callee whose overload-mangling suffix was
// lost back to the single HIR definition that carries it.
//
// Why it is needed: build.mangleOverloads renames every top-level function
// whose bare name collides with another definition to
// `<name>_<sanitized param types>` and rewrites *bare Identifier* call sites to
// match. A QUALIFIED call (`process.cmd(...)`) is a DotExpression, which that
// rewrite pass deliberately leaves alone, so the caller keeps the unmangled
// name while the only definition in the module carries the mangled one.
// `process.cmd` is exactly this case — it has a POSIX and a Win32 variant, both
// named `cmd`, so it is mangled to
// `process.cmd_str_slice.str_str_str_slice.str_i64_bool`.
//
// Without this the callee missed `funcNames` entirely, `resultTypesOfCallee`
// returned nothing, and every one of the four multi-assign targets was bound to
// an i64 zero placeholder (tests/process-run.no then reported the bogus
// "unknown callee i64.trim" for `out.trim()`, because `out` had become an i64).
//
// The substitution is verified, never guessed: a candidate is accepted only
// when its suffix is EXACTLY the sanitized parameter-type list of its own HIR
// definition. A different function whose name merely starts with `callee_`
// (say `x_y` for callee `x`) therefore can never be picked up by accident.
func (l *lowerer) resolveOverloadedFuncName(callee string) string {
	if callee == "" {
		return callee
	}
	if _, ok := l.funcNames[callee]; ok {
		return callee
	}
	prefix := callee + "_"
	match := ""
	found := 0
	for name, id := range l.funcNames {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if !l.mangledSuffixMatches(id, name[len(prefix):]) {
			continue
		}
		found++
		if found > 1 {
			// Genuinely overloaded: the request is ambiguous without argument
			// types, so leave the name untouched and let the caller's normal
			// diagnostic surface instead of silently picking one.
			return callee
		}
		match = name
	}
	if found == 1 {
		return match
	}
	return callee
}

// mangledSuffixMatches reports whether `suffix` is exactly the sanitized
// parameter-type list of the function definition node `id`.
func (l *lowerer) mangledSuffixMatches(id int32, suffix string) bool {
	if id == hir.NoID || suffix == "" {
		return false
	}
	var parts []string
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KParam {
			continue
		}
		raw := ""
		if cn.Type != hir.NoID {
			raw = l.pkg.Type(cn.Type)
		}
		if raw == "" {
			if ty := l.mod.Type(l.typeOfNode(cn)); ty != nil {
				raw = ty.Raw
			}
		}
		if raw == "" {
			return false
		}
		parts = append(parts, mangleTypeReplacer.Replace(raw))
	}
	return len(parts) > 0 && strings.Join(parts, "_") == suffix
}

// lowerArrayElems materializes a list of element expression node ids into a
// container, storing each element into its slot. Shared by KArrayLit (elems
// come from "elem" slots) and KSliceLit (elems are direct children).
//
// asSlice selects the container KIND, and it must mirror what the frontend
// decided: HIR emits `slice-lit` for a SLICE literal (`v = [1,2,3]` — the
// checker types the binding `[]i64`) and `array-lit` for a FIXED ARRAY literal
// (`a [3]i64 = [1,2,3]`). Materializing a slice literal as a stack `[N x elem]`
// is what MIR used to do unconditionally, and it is WRONG: every slice builtin
// (`[]t.asc` -> vec-sort-asc, `[]t.push` -> vec-push, ...) reads its
// receiver as `%vec { len, cap, data }`, so it interpreted the array's first
// three ELEMENTS as len/cap/data and dereferenced element 2 as a pointer —
// `v = [5,3,8]; v.asc()` read len=5, cap=3, data=8 and segfaulted on the
// first store (test-std/src/sort.no, tests reaching sort/push on a literal).
// A slice therefore gets a real heap-backed %vec: `with-len(N)` allocates and
// zero-fills the buffer and sets len=cap=N, then each element is stored through
// OpIndexStore exactly like `[n]t.to-vec` does, so owned element types (str,
// nested vec) keep their ownership instead of being memcpy'd into a second
// owner. Fixed arrays keep the stack `[N x elem]` form.
func (l *lowerer) lowerArrayElems(elems []int32, asSlice bool) ValueID {
	if len(elems) == 0 {
		// An EMPTY slice literal still has to produce a VALUE when it is not
		// immediately bound to a declared binding — most visibly as a call
		// argument (`process.cmd('echo', args, '', '', [], 0, false)`), where
		// NoVal reached the call as operand 0 and codegen rejected the whole
		// function (bug #85's "consumer reads value 0 (NoVal)" diagnostic,
		// test-std/src/process.no). Yield a zero-initialized %vec of the type the
		// site expects (len=cap=0, data=null — the same shape `v []i64 = []`
		// gets from its declared type), so `push` can extend it later.
		// A fixed-array literal has no length to infer, so it stays NoVal.
		if asSlice && l.typeHint != NoType && l.typeHint != l.voidType {
			if ht := l.mod.Type(l.typeHint); ht != nil && ht.Kind == KindSlice {
				return l.b.Emit(OpConst, l.typeHint, nil, "")
			}
		}
		return NoVal
	}
	// Determine the element type. Priority:
	//  1. The typeHint's element type (when assigning to a typed slice like
	//     `data []byte = [0x61, 0x62, 0x63]`, the hint is `[]byte` so the
	//     element should be `byte`, NOT `i64` from the integer literal).
	//  2. The first element's HIR type (authoritative when known, but void for
	//     some call expressions like `a = [a.len()]`).
	//  3. The first element's lowered value type.
	//  4. Fallback to `i64`.
	var firstVal ValueID = NoVal
	elemRaw := ""
	// Check typeHint for a slice/array element type first.
	if l.typeHint != NoType && l.typeHint != l.voidType {
		if ht := l.mod.Type(l.typeHint); ht != nil {
			if (ht.Kind == KindSlice || ht.Kind == KindArray) && ht.Elem != NoType {
				if et := l.mod.Type(ht.Elem); et != nil && et.Raw != "" && et.Raw != "void" {
					elemRaw = et.Raw
				}
			}
		}
	}
	elemT := l.typeOfNode(l.pkg.Node(elems[0]))
	if elemRaw == "" {
		if ty := l.mod.Type(elemT); ty != nil && ty.Raw != "" && ty.Raw != "void" {
			elemRaw = ty.Raw
		}
	}
	// Always lower the first element here (the store loop below reuses it, so
	// this emits nothing extra) to catch a genuine 128-bit value the coarse
	// hint / typeOfNode missed: an unannotated `xs = [a, b]` whose elements are
	// i128 locals is inferred `[]i64` by the checker AND `typeOfNode(ident a)`
	// resolves void, so only the materialized element VALUE carries the real
	// width. When it lands on the 128-bit lane, widen the container to match.
	// This is deliberately one-directional (64-bit -> 128-bit only): a narrow
	// slot hint like `data []byte = [0x61, ...]` keeps `byte`, because its
	// integer-literal elements lower to i64, never i128/u128.
	firstVal = l.lowerElemWithHint(elems[0], elemRaw)
	if firstVal != NoVal {
		if ty := l.mod.Type(l.valueTypeOf(firstVal)); ty != nil {
			if ty.Raw == "i128" || ty.Raw == "u128" {
				elemRaw = ty.Raw
			} else if elemRaw == "" && ty.Raw != "" && ty.Raw != "void" {
				elemRaw = ty.Raw
			}
			// An unannotated literal's element type can still be the coarse
			// `[]i64` default when the frontend could not resolve the first
			// element at parse time (e.g. `eps = [b1, b2]` with `ipc.ep` values
			// from a multi-return call). Trust the DECLARED hint over the
			// inferred one, but widen an INFERRED coarse i64 to the real
			// materialized element type so the OpIndexStore loop below never
			// tries to store an aggregate / str / option into an i64 slot
			// (`m1rcg000 index-store of a '%ipc_ep' value into a 'i64' element`).
			if !l.hintDeclared && elemRaw == "i64" && ty.Raw != "" && ty.Raw != "void" {
				switch ty.Kind {
				case KindStr, KindSlice, KindArray, KindMap, KindOption, KindStruct, KindEnum, KindChan:
					elemRaw = ty.Raw
				}
			}
		}
	}
	if elemRaw == "" || elemRaw == "void" {
		elemRaw = "i64"
	}
	// Pick the container. A slice literal gets a heap-backed %vec via the
	// `with-len` builtin (dispatched by Inst.Sym at codegen time, so no callee
	// has to be enqueued here); anything else keeps the stack [N x elem] form.
	//
	// The EXPECTED type wins over the node kind for a nested literal: the inner
	// `[1, 2, 3]` of `d [2][3]i64 = [[1, 2, 3], [4, 5, 6]]` is a `slice-lit`
	// node, but the slot it goes into is a fixed `[3]i64`, so materializing it
	// as a %vec produced "%lv defined with type '%vec' but expected '[3 x i64]".
	// lowerElemWithHint supplies that element type as the hint.
	if asSlice {
		if ht := l.mod.Type(l.typeHint); ht != nil && ht.Kind == KindArray {
			asSlice = false
		}
	}
	container := NoVal
	if asSlice {
		if sliceT := l.b.Type("[]" + elemRaw); sliceT != NoType {
			if st := l.mod.Type(sliceT); st != nil && st.Kind == KindSlice {
				nV := l.b.EmitInt(OpConst, l.b.Type("i64"), int64(len(elems)), "")
				container = l.b.Emit(OpCall, sliceT, []ValueID{nV}, "with-len")
			}
		}
	}
	if container == NoVal {
		arrRaw := fmt.Sprintf("[%d]%s", len(elems), elemRaw)
		arrT := l.b.Type(arrRaw)
		container = l.b.Emit(OpConst, arrT, nil, "")
	}
	// 槽位型別（`[N]?i64` 的 ?i64）：元素存儲要走隱式提升，見下方 wrap。
	elemStoreT := l.b.Type(elemRaw)
	for k, e := range elems {
		ev := firstVal
		if k != 0 || ev == NoVal {
			ev = l.lowerElemWithHint(e, elemRaw)
		}
		if ev == NoVal {
			return NoVal
		}
		// 值 -> option 的隱式提升（`T -> ?T` 永不失敗）：`b [4]?i64 = [1, nil, 3,
		// nil]` 的元素 `1` 降階後是 i64，OpIndexStore 卻按槽位型別 `?i64` 存，
		// 於是 LLVM 看到 `store %option %lv(i64)` 直接拒收整個函式。已在 option
		// 的元素（`nil` / `ok(x)`）由 wrapOptionIfNeeded 原樣放行。
		if elemStoreT != NoType && elemStoreT != l.voidType {
			ev = l.wrapOptionIfNeeded(elemStoreT, ev)
		}
		idxV := l.b.EmitInt(OpConst, l.b.Type("i64"), int64(k), "")
		l.b.EmitVoid(OpIndexStore, []ValueID{container, idxV, ev}, "")
	}
	return container
}

// lowerElemWithHint lowers one element of a container literal, giving an
// element whose own type cannot be read off the AST the ELEMENT type as its
// hint instead of the container type.
//
// `c [][]i64 = [[1], [2]]` used to lower the inner `[1]` with the outer hint
// `[][]i64`, so the inner container was built as `[][]i64` and its `i64`
// element was stored into a `%vec` slot — LLVM rejected the module with
// "%lv defined with type 'i64' but expected '%vec". The inner literal's own
// type is the outer element type (`[]i64`), which is what this supplies.
//
// `nil` gets the same treatment for the same reason: it has no intrinsic type,
// so `oa []?i64 = [ok(1), nil]` lowered the `nil` against the CONTAINER hint
// (`[]?i64`, not an option) and emitted a bare i64 zero, which the element
// store then rejected ("'%lv' defined with type 'i64' but expected '%option'").
//
// Only these context-typed elements get the override: other expressions keep
// the caller's hint, so nothing else about element lowering changes.
func (l *lowerer) lowerElemWithHint(elemID int32, elemRaw string) ValueID {
	en := l.pkg.Node(elemID)
	needsHint := en != nil && (en.Kind == hir.KSliceLit || en.Kind == hir.KArrayLit || en.Kind == hir.KNilLit)
	if !needsHint || elemRaw == "" || elemRaw == "void" {
		return l.lowerExpr(elemID)
	}
	elemT := l.b.Type(elemRaw)
	if elemT == NoType {
		return l.lowerExpr(elemID)
	}
	saved := l.typeHint
	l.typeHint = elemT
	v := l.lowerExpr(elemID)
	l.typeHint = saved
	return v
}

// lowerEmbedBinding materializes an `#{embed='file'}` top-level binding as a
// module-level `%vec` global over a private constant byte array. The global's
// fixedArrayConstGlobalType returns the Nolang FIXED-ARRAY type (`[N]i64`) that
// a slice-typed top-level slice-literal binding's constant initializer actually
// folds to, or "" when the binding is not such a literal (or its elements do not
// all fold).
//
// The type must be the fixed-array form, not the slice form the binding infers:
// a slice literal folds to `[N x i64] [...]`, so declaring the global as `%vec`
// would disagree with its initializer and the LLVM verifier would reject the
// module. The candidate type is confirmed against the SAME fold that produces the
// initializer, so the two can never drift; a literal whose elements do not fold
// stays on the previous skip path rather than silently registering a
// zero-initialized global carrying the wrong bytes.
func (l *lowerer) fixedArrayConstGlobalType(n *hir.Node, raw string) string {
	if n == nil || !strings.HasPrefix(raw, "[]") {
		return ""
	}
	var init *hir.Node
	for _, c := range l.pkg.Children(n.Id) {
		init = l.pkg.Node(c)
		break
	}
	if init == nil || init.Kind != hir.KSliceLit {
		return ""
	}
	count := 0
	for _, c := range l.pkg.Children(init.Id) {
		if l.pkg.Node(c) == nil {
			return ""
		}
		count++
	}
	if count == 0 {
		return ""
	}
	// The element type comes from the BINDING, not a hardcoded i64: a
	// `[]byte`/`[]u8`/`[]i8` literal must fold to `[N]byte` (LLVM `[N x i8]`,
	// one byte per element) exactly like a `[N]byte` array literal does.
	//
	// Hardcoding `[N]i64` made the global an `[N x i64]` ARRAY — 8 bytes per
	// element — while every reader treats the binding as `[]byte` and indexes
	// it per BYTE. Only element 0 survived: `data[0]` read the low byte of the
	// first i64 (correct by accident), and `data[1]` read that i64's high zero
	// byte. A 121-byte golden bzip2 stream therefore looked like
	// `66, 0, 0, 0, 0, 0, 0, 0, 90, ...` to the decompressor (test-std/src/bzip2.no,
	// which had to hand-copy the global into a local slice as a workaround).
	elem := strings.TrimPrefix(raw, "[]")
	if elem == "" {
		return ""
	}
	ft := fmt.Sprintf("[%d]%s", count, elem)
	if l.foldConstText(n, ft) == "" {
		return ""
	}
	return ft
}

// emptySliceConstGlobal reports whether n is a top-level KLet whose initializer
// is an empty slice literal (`S []T = []`).
//
// A non-empty slice literal folds to a fixed `[N]T` array constant — see
// fixedArrayConstGlobalType — but an empty one has no elements to fold and that
// helper returns "". The binding's own `%vec` type can still hold a valid static
// constant: `zeroinitializer` (len 0, cap 0, data null), exactly the value the
// literal denotes. Registering such a binding as module storage (instead of
// inlining it into the synthetic main as a local) lets helper functions resolve
// the receiver of `S.push(...)`; otherwise the receiver is lost and codegen
// fails with "vec.push: needs receiver and element" (cgy953iu).
func (l *lowerer) emptySliceConstGlobal(n *hir.Node, raw string) bool {
	if n == nil || !strings.HasPrefix(raw, "[]") {
		return false
	}
	init := l.letInitNode(n)
	if init == nil || init.Kind != hir.KSliceLit {
		return false
	}
	return len(l.pkg.Children(init.Id)) == 0
}

// sliceLitNeedsRuntimeInit reports whether n is a top-level KLet whose
// initializer is a NON-EMPTY slice literal that cannot be folded into a fixed
// array constant (e.g. `S []str = [”]` — a string element has no LLVM
// constant fold, so fixedArrayConstGlobalType returns "").
//
// Such a binding must be registered as module storage AND keep its initializer
// in the synthetic main: the statement builds the %vec at run time and the
// owned-global write-back stores it into @S. Skipping the statement leaves @S
// as zeroinitializer, and a helper resolving `S` to a void const makes
// `S[0]` / `S.len()` fail with "len/cap unsupported on void" (m1rcg000).
//
// An EMPTY slice is excluded: it has a valid zeroinitializer constant and is
// registered without a runtime initializer (see emptySliceConstGlobal).
func (l *lowerer) sliceLitNeedsRuntimeInit(n *hir.Node) bool {
	if n == nil {
		return false
	}
	init := l.letInitNode(n)
	if init == nil || init.Kind != hir.KSliceLit {
		return false
	}
	raw := l.letTypeRaw(n)
	if !strings.HasPrefix(raw, "[]") || len(l.pkg.Children(init.Id)) == 0 {
		return false
	}
	return l.fixedArrayConstGlobalType(n, raw) == ""
}

// buildFuncNameFacts walks each top-level function's subtree ONCE, collecting
// the three name sets the global-promotion scans ask about. It replaces three
// separate per-query subtree walks (see funcNameFact comment). MUST reproduce
// the exact node inspection of the old helpers:
//   - funcDeclaresName looked at CHILDREN of kind KParam/KResult/KIter;
//   - subtreeHasIdent looked at CHILDREN of kind KIdent;
//   - subtreeAssignsName looked at CHILDREN of kind KLet.
//
// All three start at n.First (they never inspect n itself), so the DFS below
// likewise begins at n.First.
func (l *lowerer) buildFuncNameFacts() {
	if l.funcNameFactsBuilt {
		return
	}
	l.funcNameFactsBuilt = true
	for _, id := range l.pkg.Top {
		n := l.pkg.Node(id)
		if n == nil {
			continue
		}
		f := funcNameFact{
			id:         id,
			kindOK:     n.Kind == hir.KFuncDef || n.Kind == hir.KExtern,
			isFuncDef:  n.Kind == hir.KFuncDef,
			platformOK: nodeMatchesPlatform(l.pkg, id),
			owner:      l.pkg.Owners[id],
			declared:   map[string]bool{},
			idents:     map[string]bool{},
			assigned:   map[string]bool{},
		}
		var walk func(c int32)
		walk = func(c int32) {
			for c != hir.NoID {
				cn := l.pkg.Node(c)
				if cn == nil {
					break
				}
				if s := cn.S; s != hir.NoID {
					switch cn.Kind {
					case hir.KParam, hir.KResult, hir.KIter:
						f.declared[l.pkg.Str(s)] = true
					case hir.KIdent:
						f.idents[l.pkg.Str(s)] = true
					case hir.KLet:
						f.assigned[l.pkg.Str(s)] = true
					}
				}
				walk(cn.First)
				c = cn.Next
			}
		}
		walk(n.First)
		l.funcNameFacts = append(l.funcNameFacts, f)
	}
}

// nameUsedInFuncBodies reports whether a top-level binding name is referenced
// from inside any top-level FUNCTION body (as opposed to only from the
// top-level statement sequence, which the synthetic main inlines).
//
// This is the discriminator that decides whether a script's top-level binding
// may be materialized as a local of the synthetic main or must live in module
// storage. A local of main is invisible to every other frame, so a helper
// function reading/writing the name would otherwise resolve it to a void
// `const` placeholder — see the guard in LowerHIR for the concrete failure
// (zip.no's `zw-data []byte`).
func (l *lowerer) nameUsedInFuncBodies(name, bindingOwner string) bool {
	if name == "" {
		return false
	}
	l.buildFuncNameFacts()
	for _, f := range l.funcNameFacts {
		if !f.kindOK || !f.platformOK {
			continue
		}
		// Mirror globalVisible's scope: a function owned by a std module can
		// never resolve the main program's binding, so its bare name is not
		// evidence that the binding needs module storage. (See the long scope
		// note retained on funcNameFact / the old scan comments.)
		if bindingOwner == "" && f.owner != "" {
			continue
		}
		// A function that shadows the name with a param/result/iter cannot be
		// evidence; a plain KLet is NOT a shadow and is deliberately absent
		// from f.declared (see funcDeclaresName's note).
		if f.declared[name] {
			continue
		}
		if f.idents[name] {
			return true
		}
	}
	return false
}

// isGlobalStyleName reports whether name is spelled the way the language
// reference requires for module-level data: an uppercase initial, or an
// underscore followed by an uppercase initial (`_NOLANG`, `_PRIVATE-CONST`).
//
// docs/docs/lang/syntax.md: "全局常量、全局變量：必須使用大寫字母開頭 …
// 小寫開頭的頂層變量會被編譯器視為局部變量". The compiler does NOT enforce the
// rule as an error, but it uses this predicate to decide whether a lowercase
// top-level constant may stay a local of the synthetic main instead of becoming
// module storage (see the global-registration loop).
func isGlobalStyleName(name string) bool {
	if name == "" {
		return false
	}
	if c := name[0]; c >= 'A' && c <= 'Z' {
		return true
	}
	if name[0] == '_' && len(name) > 1 {
		c := name[1]
		return c >= 'A' && c <= 'Z'
	}
	return false
}

// funcDeclaresName reports whether the function subtree rooted at n introduces
// its OWN binding called name that SHADOWS a same-named module binding — a
// parameter (KParam), a named result (KResult) or a loop variable (KIter).
//
// ⚠️ A plain `let` (KLet) is deliberately NOT counted. A bare `name = expr`
// inside a function body is an assignment when a module binding of that name is
// visible and a fresh local otherwise (see globalVisible), so treating it as a
// shadow is wrong for the same-module case and silently breaks accumulator
// helpers:
//
//	total = 0
//	add = (n i64) { total = total + n }    ; writes the module binding
//	add(3) / add(4) / print(total)         ; must print 7
//
// Counting KLet here made `add` look like a pure shadow, so `total` was not
// treated as function-shared, the global was dropped, and `add`'s
// `total = total + n` became a dead local — the program printed 0. The
// cross-module half of the same question (std's `fmt-parse-spec` doing
// `i = 0` while the script has a top-level `i`) is answered by globalVisible
// instead, which is what makes dropping the KLet case safe.
func (l *lowerer) funcDeclaresName(n *hir.Node, name string) bool {
	for c := n.First; c != hir.NoID; {
		cn := l.pkg.Node(c)
		if cn == nil {
			break
		}
		switch cn.Kind {
		case hir.KParam, hir.KResult, hir.KIter:
			if l.pkg.Str(cn.S) == name {
				return true
			}
		}
		if l.funcDeclaresName(cn, name) {
			return true
		}
		c = cn.Next
	}
	return false
}

// nameDeclaredAsLocalInAnyFunc reports whether ANY function in the merged
// package SHADOWS the name with its own parameter, named result or loop
// variable. Such a function cannot be a consumer of the module binding (see
// funcDeclaresName), so a lowercase script constant of that name has no
// cross-frame reader and may stay a local of the synthetic `main` — which is
// what docs/docs/lang/syntax.md promises ("小寫開頭的頂層變量會被編譯器視為局部
// 變量").
//
// Deliberately narrow. Dropping the global is not free (see the
// isInlineableLetType note in the registration loop), and the cross-module
// corruption the wider version used to guard against is now handled by
// globalVisible instead — so this predicate no longer has to fire on a mere
// same-named `let` somewhere in std.
func (l *lowerer) nameDeclaredAsLocalInAnyFunc(name string) bool {
	if name == "" {
		return false
	}
	l.buildFuncNameFacts()
	for _, f := range l.funcNameFacts {
		if !f.isFuncDef || !f.platformOK {
			continue
		}
		if f.declared[name] {
			return true
		}
	}
	return false
}

// nameAssignedInFuncBodies reports whether some real function ASSIGNS the
// module binding `name` (`name = ...`, lowered as a KLet whose target is stored
// in the node's string field rather than as a KIdent child).
//
// The read-only scan (nameUsedInFuncBodies) cannot see that shape, so a
// global-style binding with a runtime initializer that only helpers WRITE was
// left unregistered: the top-level declaration became a local of the synthetic
// main, a helper's `GSTR = f()` created its own local, and every read resolved
// the name to a lazily created zero `@GSTR` — three storages, no diagnostic
// (measured in tmp/glob-owned/loop-probe.no: `GSTR` stayed 0 outside the
// helper).
//
// Same shadow rule as nameUsedInFuncBodies: a function that declares the name as
// a parameter / named result / loop variable cannot be evidence.
func (l *lowerer) nameAssignedInFuncBodies(name, bindingOwner string) bool {
	if name == "" {
		return false
	}
	l.buildFuncNameFacts()
	for _, f := range l.funcNameFacts {
		if !f.kindOK || !f.platformOK || f.declared[name] {
			continue
		}
		// Same scope as nameUsedInFuncBodies / globalVisible: a std function's
		// assignment cannot target a main-program binding.
		if bindingOwner == "" && f.owner != "" {
			continue
		}
		if f.assigned[name] {
			return true
		}
	}
	return false
}

// subtreeAssignsName reports whether any node under n is a `let` binding `name`.
func (l *lowerer) subtreeAssignsName(n *hir.Node, name string) bool {
	for c := n.First; c != hir.NoID; {
		cn := l.pkg.Node(c)
		if cn == nil {
			break
		}
		if cn.Kind == hir.KLet && l.pkg.Str(cn.S) == name {
			return true
		}
		if l.subtreeAssignsName(cn, name) {
			return true
		}
		c = cn.Next
	}
	return false
}

// subtreeHasIdent walks n's First/Next subtree looking for a KIdent interned to
// name. Used by nameUsedInFuncBodies.
func (l *lowerer) subtreeHasIdent(n *hir.Node, name string) bool {
	for c := n.First; c != hir.NoID; {
		cn := l.pkg.Node(c)
		if cn == nil {
			break
		}
		if cn.Kind == hir.KIdent && l.pkg.Str(cn.S) == name {
			return true
		}
		if l.subtreeHasIdent(cn, name) {
			return true
		}
		c = cn.Next
	}
	return false
}

// topLevelStrConst reports whether n is a top-level `let` whose initializer
// expression is a plain STRING literal (`TMP-FILE = '/tmp/nolang_x.txt'`,
// `VERSION = '1.2.0'`).
//
// It exists because foldConstText deliberately has no KStrLit case: a
// %str-long constant cannot be written as a single self-contained initializer,
// it needs a second global holding the backing bytes. That makes the
// "does this fold?" test in the global-registration loop answer NO for every
// string constant, which is why the loop needs this separate predicate.
func (l *lowerer) topLevelStrConst(n *hir.Node) bool {
	if n == nil || n.Kind != hir.KLet {
		return false
	}
	for _, c := range l.pkg.Children(n.Id) {
		if cn := l.pkg.Node(c); cn != nil && cn.Kind == hir.KStrLit {
			return true
		}
	}
	return false
}

// lowerEmbedBinding resolves a `#{embed=...}` binding to a module global whose
// LLVM initializer is `%vec { N, N, ptrtoint([N x i8]* @.embed.<name> to i64) }`
// and its bytes are stashed on the GlobalDecl so codegen emits the backing
// `@.embed.<name>` constant. cap == len marks the vec owned, so the binding
// behaves like a real slice for reads; its data points into constant memory.
func (l *lowerer) lowerEmbedBinding(name string, data []byte) {
	if v, ok := l.globals[name]; ok && v != NoVal {
		l.locals[name] = v
		return
	}
	gv := l.b.Global(name, l.b.Type("[]byte"))
	n := len(data)
	for i := range l.mod.Globals {
		if l.mod.Globals[i].Init == gv {
			// The data field is a REAL pointer, so the constant names the
			// embedded global directly (opaque pointers make the [N x i8]
			// element type irrelevant to the reference).
			l.mod.Globals[i].ConstText = fmt.Sprintf(
				"%%vec { i32 %d, i32 %d, i8* @.embed.%s }",
				n, n, name)
			l.mod.Globals[i].EmbedBytes = data
			break
		}
	}
	l.globals[name] = gv
	l.locals[name] = gv
}

// lowerGlobalRef resolves a reference to a module-level binding (SBOX,
// TLS-FINISHED-SIZE, perm-600, ...) that lives outside every function. The
// global value is created lazily on first reference and its LLVM constant
// initializer is folded from the top-level KLet's expression. If the
// initializer cannot be constant-folded (ConstText == ""), the resulting
// `@name` is emitted as an external declaration; the LLVM verifier then rejects
// it, the function falls back to the proven legacy codegen, and — critically —
// we never emit wrong data for a crypto constant.
func (l *lowerer) lowerGlobalRef(name string) ValueID {
	if v, ok := l.globals[name]; ok && v != NoVal {
		return v
	}
	gtype := l.globalTypes[name]
	if gtype == "" {
		gtype = "i64"
	}
	typ := l.b.Type(gtype)
	gv := l.b.Global(name, typ)
	// Fold the constant initializer from the recorded top-level node.
	if nid, ok := l.globalNodes[name]; ok {
		if nn := l.pkg.Node(nid); nn != nil {
			// Descend through the KLet wrapper to the actual initializer
			// expression (foldConstText does the same for non-global constants).
			initNode := nn
			for initNode.Kind == hir.KLet {
				descended := false
				for _, c := range l.pkg.Children(initNode.Id) {
					initNode = l.pkg.Node(c)
					descended = true
					break
				}
				if !descended {
					break
				}
			}
			if ot := l.mod.tyOf(gtype); ot.IsOption() && ot.Elem != nil {
				elemRaw := ot.ElemRaw()
				// Option-typed module constant (`v ?i64 = 7`): fold the wrapped
				// element into a proper `%option_<key> { i8 tag, [K x i64] }`
				// initializer. The generic foldConstText only yields the bare
				// inner scalar ("i64 7"), which made the global declare as `i64`
				// while every read expected the option type — so the match-arm
				// comparison silently never matched (bug #1).
				if ct := l.foldOptionGlobalConst(nn, initNode, elemRaw, name); ct != "" {
					l.setGlobalConstText(gv, ct)
				}
			} else if ei := l.mod.TaggedEnums[gtype]; ei != nil {
				// Tagged-enum module constant (`a e-num = lo`, `b e-num = hi(42)`):
				// spell the variant out as a constant of the enum's own layout.
				// Without this the global stayed zeroinitialized, i.e. tag 0 —
				// the FIRST declared variant — so `a e-num = lo` read back as
				// `hi(0)` in any function that named it.
				if ct := l.foldTaggedEnumConst(initNode, ei); ct != "" {
					l.setGlobalConstText(gv, ct)
				}
			} else if initNode.Kind == hir.KStructLit {
				// Struct-literal module constant (`pr point = point{n: 7}`):
				// spell the fields out so a helper function reads 7 instead of
				// the zeroinitializer default.
				if ct := l.foldStructLitConst(initNode, gtype, name); ct != "" {
					l.setGlobalConstText(gv, ct)
				}
			} else if initNode.Kind == hir.KStrLit {
				// Module-level `VERSION = '...'` (and any top-level str constant):
				// emit a backing byte-array constant plus a %str-long struct
				// initializer so readers see the REAL string instead of an empty
				// (zeroinitializer) global. foldConstText has no KStrLit case and
				// falls through to "", which produced the empty `version` output
				// for every subproject (nogit/nonpm/noimg/nouv).
				l.setGlobalConstText(gv, l.foldStrLitConst(initNode, name))
			} else {
				l.setGlobalConstText(gv, l.foldConstText(nn, gtype))
			}
		}
	}
	l.globals[name] = gv
	l.globalVals[gv] = true
	return gv
}

// setGlobalConstText finds the module global whose Init value is gv and sets its
// LLVM constant-initializer text. (Multiple GlobalDecls may share backing data;
// the Init pointer uniquely identifies the one just created in lowerGlobalRef.)
func (l *lowerer) setGlobalConstText(gv ValueID, ct string) {
	if ct == "" {
		return
	}
	for i := range l.mod.Globals {
		if l.mod.Globals[i].Init == gv {
			l.mod.Globals[i].ConstText = ct
			return
		}
	}
}

// foldStrLitConst folds a top-level string literal into a `%str-long` constant
// initializer, emitting the backing byte-array global it references. `name` is
// the owning module-global's name, used to keep the backing symbol unique.
func (l *lowerer) foldStrLitConst(initNode *hir.Node, name string) string {
	text := l.pkg.Str(initNode.S)
	nb := len([]byte(text))
	backing := ".gstr." + name
	l.addStrBackingGlobal(backing, text)
	// cap MUST be 0 here: `data` points at a read-only .gstr backing array,
	// which is NOT malloc'd. A non-zero cap marks an OWNED buffer, so any
	// in-place growth (e.g. `s.push-str(...)` on a top-level constant) would
	// take ensureStrLongBuffer's grow branch and call @nolang_free on the
	// rodata pointer -> SIGABRT. cap=0 is the borrowed/const marker: str_free
	// skips it, and push-str COWs it into an owned buffer first.
	return fmt.Sprintf("%%str-long { i32 %d, i32 0, i8* bitcast ([%d x i8]* @%s to i8*) }", nb, nb, backing)
}

// addStrBackingGlobal registers the byte-array global that holds a folded string
// literal's characters. Idempotent on `backing`: the same binding may be folded
// more than once (a registration probe followed by the real materialization),
// and a second declaration of the same symbol would make the module ill-formed.
func (l *lowerer) addStrBackingGlobal(backing, text string) {
	for _, g := range l.mod.Globals {
		if g.Name == backing {
			return
		}
	}
	nb := len([]byte(text))
	l.mod.Globals = append(l.mod.Globals, GlobalDecl{
		Name:      backing,
		Type:      l.b.Type("str"),
		ConstText: fmt.Sprintf("[%d x i8] c\"%s\"", nb, dataStr(text)),
	})
}

// foldOptionGlobalConst folds a top-level option-typed `let` (e.g. `v ?i64 = 7`)
// into a `%option_<key> { i8 tag, [K x i64] }` LLVM constant. It mirrors the
// runtime layout produced by emitOptionWrap: tag 0 (ok) plus the payload stored
// inline in the slot's first i64 (scalars) or laid out word-by-word for
// aggregates (%str-long is 16 bytes = 2 words, %vec is 16 bytes = 2 words).
// Returns "" when
// the element cannot be folded, leaving the global zero-initialized rather than
// emitting malformed IR.
func (l *lowerer) foldOptionGlobalConst(nn, initNode *hir.Node, elemRaw, name string) string {
	// The option type and its payload width come from the emitter's layout
	// engine, so the constant is spelled exactly like the runtime struct.
	lay := l.layoutCg().optLayoutOfElem(elemRaw)
	if lay.Boxed {
		// A heap-boxed payload is a pointer that only exists at run time; a
		// static global cannot hold one, so leave it zero-initialised.
		return ""
	}
	n := int(lay.K)
	if n < 1 {
		n = 1
	}
	// String option (`v ?str = 'hello'`): the element is a %str-long
	// {u32 len, u32 cap, i8* data} — exactly 16 bytes = 2 i64s. We cannot
	// `bitcast` an aggregate literal (the LLVM assembler rejects it), so lay the
	// two words out explicitly into the payload slot (word 0 packs len+cap).
	if initNode.Kind == hir.KStrLit {
		text := l.pkg.Str(initNode.S)
		nb := len([]byte(text))
		backing := ".gstr." + name
		l.addStrBackingGlobal(backing, text)
		if n < 2 {
			return "" // a 16-byte %str-long cannot fit a smaller payload slot
		}
		parts := make([]string, n)
		// The 16-byte descriptor is { i32 len, i32 cap, i8* data }: the first
		// i64 word packs len in the low 32 bits and cap in the high 32 bits
		// (little-endian), the second word is the data pointer.
		packed := uint64(uint32(nb)) | (uint64(uint32(nb)) << 32)
		parts[0] = fmt.Sprintf("i64 %d", packed)
		parts[1] = fmt.Sprintf("i64 ptrtoint([%d x i8]* @%s to i64)", nb, backing)
		for i := 2; i < n; i++ {
			parts[i] = "i64 0"
		}
		slot := fmt.Sprintf("[%d x i64] [%s]", n, strings.Join(parts, ", "))
		return fmt.Sprintf("%s { i8 0, %s }", lay.LLVM, slot)
	}
	// Scalar element: fold and store into the slot's first i64.
	elemCT := l.foldConstText(nn, elemRaw)
	if elemCT == "" {
		return ""
	}
	var slot string
	if isScalarConst(elemCT) {
		// Scalars occupy the slot's first i64 (matching optStoreInlinePayload's
		// bitcast-to-payloadLT store). Floats/bools become their i64 bit-pattern.
		parts := make([]string, n)
		parts[0] = scalarConstToI64(elemCT)
		for i := 1; i < n; i++ {
			parts[i] = "i64 0"
		}
		slot = fmt.Sprintf("[%d x i64] [%s]", n, strings.Join(parts, ", "))
	} else {
		// Non-scalar aggregate we cannot safely lay out (vec/struct option
		// globals): emit a zeroed option rather than malformed IR.
		slot = fmt.Sprintf("[%d x i64] zeroinitializer", n)
	}
	return fmt.Sprintf("%s { i8 0, %s }", lay.LLVM, slot)
}

// foldTaggedEnumConst folds a top-level tagged-enum binding's initializer
// (`a e-num = lo`, `b e-num = hi(42)`) into a constant of the enum's own
// `%tenum_<name> { iN tag, [K x i64] payload }` layout.
//
// The generic foldConstText cannot do this: a variant value is produced by
// OpEnumNew at run time (tag write + payload store), not by folding the
// constructor expression. Without this fold the module global was emitted as
// `zeroinitializer`, which for a tagged enum means tag 0 — the FIRST declared
// variant — so `a e-num = lo` was read back as `hi(<zero payload>)` by any
// helper function, and a match on it took the wrong arm.
//
// The payload words are filled for SCALAR fields (the common case, and the only
// one that folds to a plain i64). Anything else (str/struct/vec payload, or a
// field whose initializer is not constant) stays zeroed: the tag is still
// right, so the match dispatches correctly, and a zeroed payload reads as a
// zero scalar / empty str rather than as another variant's data.
func (l *lowerer) foldTaggedEnumConst(initNode *hir.Node, ei *TaggedEnumInfo) string {
	if initNode == nil || ei == nil {
		return ""
	}
	// The initializer is either a bare unit variant (`lo`) or a constructor
	// call (`hi(42)`). Anything else is not a variant value at all.
	variant := ""
	var argIDs []int32
	switch initNode.Kind {
	case hir.KIdent:
		variant = l.pkg.Str(initNode.S)
	case hir.KCall:
		if fn := l.pkg.Node(l.slot(initNode.Id, "fn")); fn != nil && fn.Kind == hir.KIdent {
			variant = l.pkg.Str(fn.S)
		}
		argIDs = l.slotArgs(initNode.Id, "arg")
	default:
		return ""
	}
	_, vi := l.enumVariantOf(ei.Name, variant)
	if vi == nil {
		return ""
	}
	tag := fmt.Sprintf("%s %d", ei.TagLT, vi.Tag)
	// The initializer text carries its own type — GlobalDecl.ConstText is
	// written verbatim after `private global` (see codegen's emitGlobal).
	enumLT := "%tenum_" + sanitize(ei.Name)
	if !enumHasPayload(ei) {
		return fmt.Sprintf("%s { %s }", enumLT, tag)
	}
	words := make([]string, enumWords(ei))
	for i := range words {
		words[i] = "i64 0"
	}
	if len(argIDs) < len(vi.Fields) {
		// A partially written variant cannot be spelled as a constant.
		return ""
	}
	for i := 0; i < len(vi.Fields); i++ {
		arg := l.pkg.Node(argIDs[i])
		if arg == nil {
			return ""
		}
		// Place the value where OpEnumNew places it: the field's naturally
		// aligned BYTE offset inside the payload union, i.e. word
		// FieldOffsets[i]/8 of the `[K x i64]`.
		off := int64(0)
		if i < len(vi.FieldOffsets) {
			off = vi.FieldOffsets[i]
		}
		ct := l.foldConstText(arg, vi.Fields[i])
		if off%8 != 0 || !isScalarConst(ct) {
			// A non-scalar payload (a str/vec/struct field) is deliberately
			// NOT folded: the payload would point into static storage, and a
			// match on the global loads a COPY and drops it, so the enum drop
			// helper would free a static buffer (observed as `trace/BPT trap`
			// right after the first match). Such a binding stays unresolved
			// instead of becoming a global that crashes when read — the same
			// state it was in before this fold existed.
			return ""
		}
		if w := off / 8; w >= 0 && w < int64(len(words)) {
			words[w] = scalarConstToI64(ct)
		}
	}
	return fmt.Sprintf("%s { %s, %s [%s] }", enumLT, tag, enumPayloadLT(enumWords(ei)), strings.Join(words, ", "))
}

// foldStructLitConst folds a top-level struct-literal binding (`pr point =
// point{n: 7}`) into a constant of the struct's own `%<struct>` layout, so a
// helper function reading the binding sees the real field values instead of
// zeroes.
//
// foldConstText has no KStructLit case (a struct literal lowers to
// OpStructLit + per-field stores, not to an expression fold), so the global was
// either never registered or materialized with an EMPTY ConstText —
// `private global <T> zeroinitializer`. Every read of `pr.n` from a function
// then returned 0 while the same read in the synthetic main (which inlines the
// binding as a local) returned 7.
//
// Returns "" when any field would need a heap pointer (a pointerized field
// cannot live in a static constant), leaving the previous zero-initialized
// behaviour intact rather than emitting a wrong constant.
func (l *lowerer) foldStructLitConst(initNode *hir.Node, raw, name string) string {
	if initNode == nil || initNode.Kind != hir.KStructLit || raw == "" {
		return ""
	}
	key := l.canonStructRaw(raw)
	fields := l.mod.StructFields[key]
	if len(fields) == 0 {
		return ""
	}
	// A SLICE-typed field cannot live in a static constant: `%vec` is
	// `{ i32 len, i32 cap, i8* data }` and the buffer has to come from
	// somewhere real. The per-field fold below has no slice case, so the field
	// used to fall back to `%vec zeroinitializer` — and because a non-empty fold
	// makes the whole binding a CONSTANT global, the runtime initializer
	// statement was dropped with it. Every read then saw an EMPTY slice while
	// the source handed the field a fixed array:
	//
	//	hb { buf []i64 }
	//	b [2]i64 = [1, 2]
	//	x = hb { buf: b }
	//	print(x.buf.len())   -> 0      (expected 2)
	//	print(x.buf[1])      -> SIGSEGV (the header's data pointer is null)
	//
	// Measured on both this and the `rawbox { raw: [1,2,3] }` ([]byte) shape.
	// Returning "" refuses the fold so the binding goes down the runtime path
	// (a write-back module global, or a local of the synthetic main), where
	// emitSetField's array -> %vec coercion fills the field for real.
	if l.structFoldHasSliceField(key, nil) {
		return ""
	}
	lc := l.layoutCg()
	// A struct literal may name its fields in any order, so index the value
	// nodes by name rather than relying on positional equality.
	valOf := make(map[string]int32, len(fields))
	for _, fID := range l.pkg.Children(initNode.Id) {
		fn := l.pkg.Node(fID)
		if fn == nil || fn.Kind != hir.KStructField {
			continue
		}
		for _, c := range l.pkg.Children(fID) {
			valOf[l.pkg.Str(fn.S)] = c
			break
		}
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if l.mod.FieldIsPointer(f) {
			return ""
		}
		ft := l.mod.Type(l.mod.internType(f.TypeRaw))
		if ft == nil {
			return ""
		}
		lt := lc.llvmTypeOf(ft)
		if lt == "" || lt == "void" {
			return ""
		}
		ct := ""
		if vid, ok := valOf[f.Name]; ok {
			if vn := l.pkg.Node(vid); vn != nil {
				if vn.Kind == hir.KStrLit {
					ct = l.foldStrLitConst(vn, name+"."+f.Name)
				} else {
					ct = l.foldConstText(vn, f.TypeRaw)
				}
			}
		}
		// A field that does not fold (or folds to a different LLVM type) keeps
		// its zero value — `zeroinitializer` is a legal element constant for
		// every type, so the enclosing struct literal stays well-formed.
		//
		// EXCEPT for an option, where all-zero means tag 0 = some(zero payload),
		// not nil. A `?actor[T]` field would then read back as some(handle 0) —
		// handle 0 being the root process. Spell the nil discriminant instead;
		// same rule as seedMissingOptionFields on the runtime literal path.
		if ct == "" || !strings.HasPrefix(ct, lt+" ") {
			if ty.IsOptionRaw(f.TypeRaw) {
				if nc := l.nilOptionConstText(f.TypeRaw); nc != "" {
					ct = nc
				}
			}
			if ct == "" || !strings.HasPrefix(ct, lt+" ") {
				ct = lt + " zeroinitializer"
			}
		}
		parts = append(parts, ct)
	}
	return fmt.Sprintf("%%%s { %s }", sanitize(key), strings.Join(parts, ", "))
}

// structLitNeedsRuntimeInit reports whether `n` (a top-level KLet) is a struct
// LITERAL whose type carries a slice field — the shape foldStructLitConst
// refuses, so its value can only be produced at run time.
//
// Both decisions key off it and must agree: the registration loop uses it to
// register such a binding as module storage (case 5b), and
// synthesizeMainForTopLevel uses it to keep the initializer statement in the
// synthetic main. Registering without inlining yields `@G = global %T
// zeroinitializer` that nobody ever fills — the exact silent-zero defect the
// registration was meant to fix.
func (l *lowerer) structLitNeedsRuntimeInit(n *hir.Node) bool {
	if n == nil {
		return false
	}
	init := l.letInitNode(n)
	if init == nil || init.Kind != hir.KStructLit {
		return false
	}
	raw := l.letTypeRaw(n)
	if raw == "" {
		return false
	}
	return l.structFoldHasSliceField(l.canonStructRaw(raw), nil)
}

// structFoldHasSliceField reports whether the struct type `key` (a StructFields
// key) carries a slice anywhere in its layout — directly (`[]T`), through an
// option (`?[]T`), inside a fixed array (`[3][]T`), or inside a nested struct.
//
// It exists for foldStructLitConst: a slice needs a real buffer, so a struct
// containing one cannot be spelled as an LLVM constant initializer. Segments of
// C's "static initializer" rule — no, the practical criterion is simply "does
// the type contain a %vec".
//
// `seen` breaks self-referential struct graphs (`node { next ?node, kids []node }`
// is fine at type level; the walk must not loop).
func (l *lowerer) structFoldHasSliceField(key string, seen map[string]bool) bool {
	if key == "" {
		return false
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	if seen[key] {
		return false
	}
	seen[key] = true
	for _, f := range l.mod.StructFields[key] {
		raw := f.TypeRaw
		if strings.Contains(raw, "[]") {
			return true
		}
		sub := strings.TrimSpace(ty.StripOptionRaw(raw))
		if _, ok := l.mod.StructFields[sub]; ok {
			if l.structFoldHasSliceField(sub, seen) {
				return true
			}
		}
	}
	return false
}

// nilOptionConstText spells an option-typed constant with the NIL discriminant
// (tag 1). The spelling lives on codegen (same file as the layout engine) so
// the lowering-time and emission-time forms cannot drift; see
// codegen.nilOptionConstText for why all-zero is wrong here.
func (l *lowerer) nilOptionConstText(optRaw string) string {
	return l.layoutCg().nilOptionConstText(optRaw)
}

// letInitNode returns the initializer expression of a top-level KLet — the
// node every constant folder works on — or nil when the binding has none (a
// declaration-only `x []byte`).
func (l *lowerer) letInitNode(n *hir.Node) *hir.Node {
	for n != nil && n.Kind == hir.KLet {
		var next *hir.Node
		for _, c := range l.pkg.Children(n.Id) {
			next = l.pkg.Node(c)
			break
		}
		if next == nil {
			return nil
		}
		n = next
	}
	return n
}

// isScalarConst reports whether ct is a scalar LLVM constant (i1/i8/i16/i32/i64/
// double/float/half) that can be stored into the option payload slot's first i64.
func isScalarConst(ct string) bool {
	switch {
	case strings.HasPrefix(ct, "i1 "), strings.HasPrefix(ct, "i8 "),
		strings.HasPrefix(ct, "i16 "), strings.HasPrefix(ct, "i32 "),
		strings.HasPrefix(ct, "i64 "), strings.HasPrefix(ct, "double "),
		strings.HasPrefix(ct, "float "), strings.HasPrefix(ct, "half "):
		return true
	}
	return false
}

// scalarConstToI64 converts a scalar LLVM constant to the i64 bit-pattern stored
// in the option payload slot. Integers keep their value; floats/bools become
// their i64 bit-pattern (matching how optStoreInlinePayload pun the slot).
func scalarConstToI64(ct string) string {
	fields := strings.Fields(ct)
	if len(fields) != 2 {
		return "i64 0"
	}
	typ, lit := fields[0], fields[1]
	switch typ {
	case "float":
		// A binary32 payload is stored inline as the RAW 4-byte bit pattern in
		// the low half of the i64 slot. A `bitcast (float X to i64)` is illegal
		// (different widths), so parse the decimal literal and emit the
		// zero-extended Float32bits value directly. This is the bit pattern
		// optStoreInlinePayload writes at runtime.
		if v, err := strconv.ParseFloat(lit, 32); err == nil {
			return fmt.Sprintf("i64 %d", uint64(math.Float32bits(float32(v))))
		}
	case "double", "half":
		return fmt.Sprintf("i64 bitcast (%s %s to i64)", typ, lit)
	default: // integer family
		return "i64 " + lit
	}
	return "i64 0"
}

// foldIntConst128 returns the LLVM i128 constant-initializer text (e.g.
// `i128 170141183460469231731687303715884105727`) for a KIntLit that must live
// on the 128-bit lane, or "" when it belongs on the pre-existing 64-bit lane.
// It mirrors intLitNeeds128's width threshold but reads the explicit global
// type (gtype) instead of the lowering typeHint, because foldConstText runs
// during module-global registration where no statement type hint is in scope.
// Without this, a top-level `a i128 = 2^127-1` folded to `i64 <truncated>`
// (`@a = private global i64 0`), so every later `load i128 @a` read the wrong
// width and printed 0 — the same silent truncation the array-element path
// guards against, one layer up.
func (l *lowerer) foldIntConst128(n *hir.Node, gtype string) string {
	raw := ""
	if gtype == "i128" || gtype == "u128" {
		raw = gtype
	}
	txt := strings.TrimSpace(l.pkg.Str(n.S2))
	if txt == "" || !isIntLitText(txt) {
		return ""
	}
	base := 10
	body := txt
	if len(txt) > 2 && txt[0] == '0' && (txt[1] == 'x' || txt[1] == 'X') {
		base = 16
		body = txt[2:]
	}
	body = strings.ReplaceAll(body, "_", "")
	bi, ok := new(big.Int).SetString(body, base)
	if !ok {
		return ""
	}
	if raw == "" {
		// No explicit 128-bit global type: reclassify only genuinely-wider-than-64
		// literals (BitLen > 64) so 64-bit constants (incl. the u64 range above
		// int64max) keep their pre-existing i64 folding and never regress.
		if bi.BitLen() <= 64 || bi.BitLen() > 128 {
			return ""
		}
	} else if bi.BitLen() > 128 {
		return "" // does not fit 128 bits: leave it to the caller's fallback
	}
	// i128/u128 share the LLVM i128 lane; the raw only picks the printer later.
	// A bare literal is non-negative, so bi.String() is the correct unsigned
	// magnitude for a u128 value above int128max.
	return fmt.Sprintf("i128 %s", bi.String())
}

// foldConstText folds an HIR constant expression into LLVM constant-initializer
// text (e.g. `i64 12`, `[256 x i8] c"\63\7c..."`). Returns "" when the
// expression is not a compile-time constant (caller then emits an external
// global and falls back to legacy — never wrong data).
func (l *lowerer) foldConstText(n *hir.Node, gtype string) string {
	if n == nil {
		return ""
	}
	switch n.Kind {
	case hir.KLet:
		// A module-level `let` constant (`SBOX [256]byte = [...]`): descend to
		// its initializer expression so the global folds to a real LLVM constant
		// (e.g. `[256 x i8] c"..."`) instead of an unresolvable external
		// declaration (which would make the referencing function fall back to
		// legacy codegen).
		for _, c := range l.pkg.Children(n.Id) {
			return l.foldConstText(l.pkg.Node(c), gtype)
		}
		return ""
	case hir.KIntLit:
		if t := l.foldIntConst128(n, gtype); t != "" {
			return t
		}
		// 收窄字面量，但**只限 byte/u8/i8**：這三者的 LLVM 槽位真的是 i8
		// （見 llvmTypeOf 的 KindInt 分支），所以 `global i8 <val>` 與
		// 讀寫端一致，且讓算術在 i8 域完成、自然模 2^8 回繞。少了這一支，
		// `b byte = 10` 會變成 `@b = global i64 10`，被當 i64 讀出、
		// 餵給 `add i64` 後永不截斷 —— 250+10 得 260。
		//
		// ⚠️ 其餘寬度（u16/i16/u32/i32）**不可**在此收窄。MIR 把 non-byte
		// 整數一律拉平為 i64（llvmTypeOf 與 GlobalDecl.Type 都給 i64），
		// 只有 ConstText 的文字會決定實際配置寬度。一旦在此發 `i16`，
		// 全域就真的只佔 2 位元組，而所有讀取端（loadVal、emitMove、
		// 以及 by-ref 傳參 `i64* @g`）仍按 i64 存取 —— opaque pointer 下
		// LLVM 不報錯，靜默讀走相鄰 6 位元組記憶體。實測 `i16 = -100`
		// 印成 65436、`u16 65535` 印成 -1、`u16 65535.sqrt()` 取到垃圾
		// mid 而無限迴圈（`no test test-std/src/math.no` 直接卡死），
		// std/crypto/blake2 的 `BLAKE2S-MASK u32` 遮罩失配使 BLAKE2s
		// 全部向量錯誤。
		if gtype == "byte" || gtype == "u8" {
			return fmt.Sprintf("i8 %d", uint64(n.Val)&0xff)
		}
		if gtype == "i8" {
			v := n.Val & 0xff
			if v >= 0x80 {
				v -= 0x100
			}
			return fmt.Sprintf("i8 %d", v)
		}
		// 其餘寬度（i16/u16/i32/u32）**只收窄值、不收窄槽位**：槽位仍是 i64
		// （上面那句註解解釋了為什麼不能發 `global i16`），但常值本身必須是
		// 「把字面量轉成宣告型別」的結果 —— 也就是 `i64.to-i32` 會算出來的值。
		// 少了這一步，頂層 `x i32 = 5000000000` 會摺成 `i64 5000000000` 塞進
		// 只有 i64 語意的槽位，印出 5000000000；同樣的程式碼寫在函式裡
		// （走 hir2mir 的宣告型別轉換）卻是 705032704。兩條路徑必須一致。
		return fmt.Sprintf("i64 %d", narrowDeclaredIntConst(n.Val, gtype))
	case hir.KCharLit:
		// The code point lives in S (the interned character TEXT), not in Val:
		// tohir stores a char literal as `{Kind: KCharLit, S: <text>}` and
		// leaves Val at 0 (see parser.tohir's *CharLiteral case). Reading Val
		// here folded EVERY module-level char literal to `i64 0`, so a
		// top-level `p char = 'p'` materialized as `@p = private global i64 0`
		// and printed 0 instead of 112 — while the same literal inside a
		// function printed 112 (lowerCharLit decodes S correctly). Decode it
		// the same way lowerCharLit does.
		cp := int64(0)
		for _, r := range strings.Trim(l.pkg.Str(n.S), "'") {
			cp = int64(r)
			break
		}
		// char is i32 (Unicode scalar value), so the global's declared type and
		// its initializer must agree at that width.
		return fmt.Sprintf("i32 %d", cp)
	case hir.KBoolLit:
		if n.Bool() {
			return "i1 1"
		}
		return "i1 0"
	case hir.KFloatLit:
		// A declared f32 global must fold to a binary32 constant text. Using
		// `double` here while the slot is `float` (native f32) emits a global
		// of the wrong width and every read reinterprets the IEEE bits.
		if gtype == "f32" {
			return fmt.Sprintf("float %s", formatFloat32(n.Float()))
		}
		return fmt.Sprintf("double %s", formatFloat(n.Float()))
	case hir.KPrefix:
		// Negation / bitwise-complement of a constant operand: fold the operand
		// and apply the operator so negative module constants (e.g.
		// `bad-fd fd = -1`, `min = -128`) become real LLVM constants instead of
		// unmaterialized global markers (which read as `undef` and trap).
		var operand int32
		for _, c := range l.pkg.Children(n.Id) {
			operand = c
			break
		}
		if operand == hir.NoID {
			return ""
		}
		// Fold the MAGNITUDE without the declared-domain narrowing that the
		// KIntLit branch applies: on `x i16 = -32768` the magnitude 32768 would
		// narrow to -32768 and the negation below would then yield +32768. The
		// narrowing belongs AFTER the operator; byte/u8/i8 keep it on the
		// operand because there the LLVM lane really is i8 and the existing
		// branches below rely on that text.
		opGtype := gtype
		if b := intBitsOfRaw(gtype); b > 0 && b < 64 &&
			gtype != "byte" && gtype != "u8" && gtype != "i8" {
			opGtype = "i64"
		}
		ct := l.foldConstText(l.pkg.Node(operand), opGtype)
		if ct == "" {
			return ""
		}
		fields := strings.Fields(ct)
		if len(fields) != 2 {
			return ""
		}
		typ, lit := fields[0], fields[1]
		switch l.pkg.Str(n.S) {
		case "-":
			if typ == "i128" {
				// A 128-bit lane constant (e.g. top-level `b i128 = -2^127`):
				// the operand folded to `i128 <magnitude>`; negate it with
				// big.Int because ParseInt(64) overflows on values past int64.
				if bi, ok := new(big.Int).SetString(lit, 10); ok {
					return fmt.Sprintf("i128 %s", bi.Neg(bi).String())
				}
				return ""
			}
			v, err := strconv.ParseInt(lit, 10, 64)
			if err != nil {
				return ""
			}
			res := -v
			if opGtype != gtype {
				res = narrowDeclaredIntConst(res, gtype)
			}
			return fmt.Sprintf("%s %d", typ, res)
		case "~":
			v, err := strconv.ParseUint(lit, 10, 64)
			if err != nil {
				return ""
			}
			res := int64(^v)
			if opGtype != gtype {
				res = narrowDeclaredIntConst(res, gtype)
			}
			return fmt.Sprintf("%s %d", typ, res)
		}
		return ""
	case hir.KIdent:
		// A reference to another module constant (e.g. `copy-fd fd = my-stdin`):
		// fold to that constant's initializer text so the alias becomes a real
		// LLVM constant instead of an unmaterialized global marker (which reads
		// as `undef`). Only resolves when the referenced name is already a
		// registered module constant (registration runs in source order, so
		// preceding `let`s are available).
		name := l.pkg.Str(n.S)
		if nid, ok := l.globalNodes[name]; ok {
			if nn := l.pkg.Node(nid); nn != nil {
				if ct := l.foldConstText(nn, gtype); ct != "" {
					return ct
				}
			}
		}
		return ""
	case hir.KArrayLit:
		var elems []int32
		// HIR array literals carry a leading KSlot("size") plus one KSlot("elem")
		// per element; unwrap the "elem" slots to the actual element expressions
		// and ignore the "size" slot.
		for _, c := range l.pkg.Children(n.Id) {
			cn := l.pkg.Node(c)
			if cn == nil || cn.Kind != hir.KSlot || l.pkg.Str(cn.S) != "elem" {
				continue
			}
			elems = append(elems, cn.First)
		}
		if len(elems) == 0 {
			return ""
		}
		// Byte arrays fold to a compact c"..." data global (used by SBOX /
		// INV-SBOX substitution boxes). Match on the declared global type to
		// be robust against element-literal type inference defaults.
		if m := byteArrayRe.FindStringSubmatch(gtype); m != nil {
			n2 := len(elems)
			var data strings.Builder
			for _, e := range elems {
				ev := l.pkg.Node(e)
				// Byte-array elements are plain integer literals in HIR. (The
				// removed `xNN` spelling used to produce a dedicated byte kind;
				// `0xfd` has always been an int literal, so this branch is
				// unchanged in behaviour.)
				if ev == nil || ev.Kind != hir.KIntLit {
					return ""
				}
				data.WriteString(fmt.Sprintf(`\%02X`, ev.Val&0xff))
			}
			_ = n2
			return fmt.Sprintf("[%d x i8] c\"%s\"", len(elems), data.String())
		}
		// Generic integer/float array: [N x i64] [i64 .., ...].
		var parts []string
		for _, e := range elems {
			ct := l.foldConstText(l.pkg.Node(e), "")
			if ct == "" {
				return ""
			}
			parts = append(parts, ct)
		}
		return fmt.Sprintf("[%d x i64] [%s]", len(elems), strings.Join(parts, ", "))
	case hir.KSliceLit:
		// A SLICE literal used as a module constant (`XZ-MAGIC = [0xfd, ...]`).
		// Its children ARE the element expressions — unlike KArrayLit, there are
		// no "elem" slots to unwrap.
		//
		// Folded ONLY when the requested type is a FIXED array. A slice-typed
		// binding must stay unfoldable: registering `@x = global %vec <fixed
		// array constant>` makes the declaration and initializer disagree and
		// the LLVM verifier reject the module, which is exactly why LowerHIR's
		// isUnsafeInlineType guard skips slice literals in scripts. Keeping the
		// `gtype` test here means the guard's behaviour is unchanged for every
		// slice-typed binding, and the fixed-array type supplied by
		// fixedArrayConstGlobalType is the only thing that unlocks the fold.
		if !ty.IsContainerRaw(gtype) {
			return ""
		}
		// Byte-element slices (`[]byte` / `[]u8` / `[]i8`) fold to the same
		// compact `[N x i8] c"..."` constant a `[N]byte` array literal does.
		// Without this they fell through to the generic `[N x i64]` branch
		// below, so the global carried 8 bytes per element while every reader
		// indexed it per byte — see fixedArrayConstGlobalType.
		if byteArrayRe.FindStringSubmatch(gtype) != nil {
			var data strings.Builder
			nb := 0
			for _, c := range l.pkg.Children(n.Id) {
				ev := l.pkg.Node(c)
				if ev == nil || ev.Kind != hir.KIntLit {
					return ""
				}
				data.WriteString(fmt.Sprintf(`\%02X`, ev.Val&0xff))
				nb++
			}
			return fmt.Sprintf("[%d x i8] c\"%s\"", nb, data.String())
		}
		var parts []string
		for _, c := range l.pkg.Children(n.Id) {
			ct := l.foldConstText(l.pkg.Node(c), "i64")
			if ct == "" {
				return ""
			}
			parts = append(parts, ct)
		}
		if len(parts) == 0 {
			return ""
		}
		return fmt.Sprintf("[%d x i64] [%s]", len(parts), strings.Join(parts, ", "))
	}
	return ""
}

// operandUnsigned reports whether the expression subtree rooted at id is
// unsigned for instruction-selection purposes: a KIdent whose DECLARED raw
// type (localTypes) is unsigned, or a compound expression with an unsigned
// operand anywhere below. The flat KIdent-only check used to MISS nested
// shapes like `(lo + hi) / 2` — the direct child is a KInfix group, not an
// identifier — so the division stayed signed and u64.sqrt's binary search
// collapsed above i64.MAX. Recursing through the group's operand children
// matches the same declared-unsigned-anywhere rule the flat check applies,
// bounded by a depth cap so pathological trees cannot stall lowering.
func (l *lowerer) operandUnsigned(id int32, depth int) bool {
	if depth > 4 {
		return false
	}
	nd := l.pkg.Node(id)
	if nd == nil {
		return false
	}
	switch nd.Kind {
	case hir.KIdent:
		t, ok := l.localTypes[l.pkg.Str(nd.S)]
		return ok && t != nil && t.IsUnsigned()
	case hir.KInfix, hir.KPrefix:
		for _, c := range l.pkg.Children(id) {
			if l.operandUnsigned(c, depth+1) {
				return true
			}
		}
	}
	return false
}

// sourceUnsigned reports whether a LOWERED value's source type is unsigned.
//
// This is the provenance-aware replacement for consulting l.localTypes: it works
// for parameters, struct fields, map values and cross-module bindings, which is
// exactly where the name table had nothing to say (fix #2).
func (l *lowerer) sourceUnsigned(v ValueID) bool {
	if v == NoVal {
		return false
	}
	if o := l.mod.ValueOrigin(v); o != nil && isUnsignedRaw(o.Raw) {
		return true
	}
	if t := l.mod.Type(l.valueTypeOf(v)); t != nil && isUnsignedRaw(t.Raw) {
		return true
	}
	return false
}

// recordRawFromValue is the fallback for the KLet declared-type recording: a
// std method's receiver binding `n T = .` loses its annotation on the node
// after generic instantiation (l.pkg.Type(n.Type) misses), so localTypes["n"]
// stayed empty and `n < 2` / `n / 2` lowered to SIGNED ops — u64.MAX.sqrt()
// returned 0. The lowered MIR value still carries the true Raw (the dump
// shows `move dst=20:u64`), so read the unsigned-ness back from the value.
// An EXPLICITLY signed declaration still wins: `x i64 = u64val` must not be
// routed through udiv/ult just because the initializer happened to be u64.
// declaredRaw is the SAME annotation string the KLet fast path reads
// (l.pkg.Type(n.Type)); when it is empty or unresolved (e.g. a leftover
// generic `T`) the value-derived Raw decides.
func (l *lowerer) recordRawFromValue(name string, val ValueID, declaredRaw string) {
	if name == "" || val == NoVal {
		return
	}
	if _, ok := l.localTypes[name]; ok {
		return
	}
	switch declaredRaw {
	case "i64", "i32", "i16", "i8":
		return
	}
	vt := l.valueTypeOf(val)
	if vt == NoType || vt == l.voidType {
		return
	}
	if vty := l.mod.Type(vt); vty != nil && isUnsignedRaw(vty.Raw) {
		l.localTypes[name] = vty.T
	}
}

// cloneIfBorrowedParamSlice returns an independent OpClone of v when v is a
// borrowed INPUT PARAM of the current function and a slice (`%vec`). The
// bitwise setfield store for a non-allowlist %vec field SHARES the RHS's
// buffer and MovesArg suppresses the RHS's drop — sound when the buffer was
// allocated in this frame, fatal when it belongs to the caller: the caller
// keeps ownership of a passed argument (input params are borrowed) and frees
// it at its scope end, leaving the stored field dangling (bufio.reader.init:
// `r.buf = buf` → the SECOND read-byte freed the caller's already-dropped
// buffer — mfm_free abort). Cloning gives the field a buffer this frame owns
// (the clone itself is consumed by MovesArg), matching RULE 1: no value
// aliasing. Non-slice and non-param values are returned unchanged.
func (l *lowerer) cloneIfBorrowedParamSlice(v ValueID) ValueID {
	if v == NoVal || !l.paramVals[v] {
		return v
	}
	vt := l.valueTypeOf(v)
	if vt == NoType || vt == l.voidType {
		return v
	}
	if vty := l.mod.Type(vt); vty == nil || vty.Kind != KindSlice {
		return v
	}
	if fresh := l.b.Emit(OpClone, vt, []ValueID{v}, ""); fresh != NoVal {
		// The param is a BUFFER handed in by the caller (bufio's with-cap), so
		// the copy must keep cap and the backing store even at len==0 — the
		// value-list vecDeepClone would clamp cap to len and hand back
		// {0,0,0}, leaving every fill() to read into a cap-0 descriptor.
		l.mod.Insts[len(l.mod.Insts)-1].BufClone = true
		return fresh
	}
	return v
}

// ─────────────────────────────────────────────────────────────────────────
// Implicit comptime (compile-time evaluation by inference)
//
// No user annotation is required. When the whole value of an expression can be
// inferred to be a pure compile-time constant — it is built only from literals,
// operators, references to compile-time-constant `let` bindings, and calls to
// pure functions with constant arguments — the MIR lowerer evaluates it during
// compilation and emits the constant directly (an OpConst).
//
// Soundness rules (see evalConst / evalInfix / evalConstCall):
//   - integer arithmetic is folded only under the default wrap overflow mode;
//     an explicit `#{overflow=...}` annotation defers to the runtime path.
//   - division/remainder by zero is NOT folded (the runtime traps); folding
//     would hide the trap.
//   - shifts are only folded for 0 <= shift < 64.
//   - a function is comptime-pure only if it has no loops, no assignment to
//     non-local state, and calls only pure functions (no I/O, no builtins,
//     no FFI, no extern, no recursion, no methods). Otherwise its calls are
//     left to run at run time.
//   - expressions with any impure sub-expression (print, file I/O, mutation)
//     are never folded.
// ─────────────────────────────────────────────────────────────────────────

type comptimeKind int

const (
	cvInt comptimeKind = iota
	cvFloat
	cvBool
	cvStr
	cvChar
	// cvAgg is an aggregate constant: a struct (named fields) or an
	// array/slice (positional fields, empty name). It exists so a struct
	// RECEIVER can be a compile-time constant — without it a method call
	// could never be folded, because the receiver is the method's first
	// argument.
	cvAgg
)

type comptimeVal struct {
	kind comptimeKind
	i    int64
	f    float64
	b    bool
	s    string
	agg  *comptimeAgg
}

// comptimeAgg is the value of a struct / array / slice constant: an ordered
// list of (field name, value) pairs. Struct fields keep their name; array
// and slice elements have an empty name and are reached by index only.
//
// typeName is the aggregate's declared type name (e.g. "point"). It is what
// qualifies a method call: a method's HIR name is "<ReceiverType>.<method>",
// so the receiver's type has to be known to find the method at all.
type comptimeAgg struct {
	typeName string
	names    []string
	vals     []comptimeVal
}

// get returns the field named `name`. Positional elements (arrays) carry an
// empty name and are NOT reachable by name.
func (a *comptimeAgg) get(name string) (comptimeVal, bool) {
	if a == nil || name == "" {
		return comptimeVal{}, false
	}
	for i, n := range a.names {
		if n == name {
			return a.vals[i], true
		}
	}
	return comptimeVal{}, false
}

// at returns the i-th element (arrays / slices).
func (a *comptimeAgg) at(i int) (comptimeVal, bool) {
	if a == nil || i < 0 || i >= len(a.vals) {
		return comptimeVal{}, false
	}
	return a.vals[i], true
}

// comptimeEnabled reports whether the implicit compile-time evaluator is on.
//
// It is ON by default: comptime is an implicit, annotation-free feature and
// must apply to ordinary builds. NOLANG_COMPTIME=0|off disables it. That switch
// exists for the MIR-optimiser tests, which use NOLANG_MIR_OPT="" as a
// genuinely-unoptimised CONTROL program and assert that it still contains the
// add/mul the pass is supposed to fold; with comptime on, the control is
// already folded at lowering time and "did the pass change anything?" becomes
// unanswerable. Disabling comptime in those tests keeps them measuring the
// optimiser pass and nothing else.
func comptimeEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("NOLANG_COMPTIME")))
	if v == "" {
		return true
	}
	switch v {
	case "0", "off", "false", "no", "none":
		return false
	}
	return true
}

// narrowIntRange returns the representable value range of a declared narrow
// integer type, for compile-time folding guards. Returns guarded=true for
// byte/i8/u16/.../char; guarded=false for the i64 family and unknown types —
// those fold in the i64 domain where no wrap occurs. NOTE: char's "range"
// [0, 0x10FFFF] is a valid-code-point guard, NOT a wrap guard — char folds
// that land outside must refuse to fold (and let the runtime option path
// report err), not emit the old -1 sentinel (see evalInfix).
func narrowIntRange(raw string) (lo, hi int64, guarded bool) {
	switch raw {
	case "byte", "u8":
		return 0, 255, true
	case "i8":
		return -128, 127, true
	case "u16":
		return 0, 65535, true
	case "i16":
		return -32768, 32767, true
	case "u32":
		return 0, 4294967295, true
	case "i32":
		return -2147483648, 2147483647, true
	case "char":
		return 0, 0x10FFFF, true
	}
	return 0, 0, false
}

// comptimeFold reports whether the expression node `id` is a pure compile-time
// constant. If so it returns the constant value and the MIR type it should be
// emitted with. Only expression forms that can be constant are considered;
// everything else (identifiers, indices, struct literals, ...) falls through to
// the normal lowering.
func (l *lowerer) comptimeFold(id int32) (comptimeVal, TypeID, bool) {
	if !comptimeEnabled() {
		return comptimeVal{}, NoType, false
	}
	// Never fold an async spawn site. `run <call>` / `awy <call>` force the
	// call node to lower as OpRun (a task); replacing it with a constant would
	// delete the task and everything the spawn-graph / tier analysis derives
	// from it — even when the callee is pure. forceRunCall is scoped to that
	// exact node id, so arguments are still free to fold.
	if l.forceRunCall != hir.NoID && id == l.forceRunCall {
		return comptimeVal{}, NoType, false
	}
	n := l.pkg.Node(id)
	if n == nil {
		return comptimeVal{}, NoType, false
	}
	switch n.Kind {
	case hir.KInfix, hir.KPrefix, hir.KCond, hir.KCall:
	default:
		return comptimeVal{}, NoType, false
	}
	cv, ok := l.evalConst(id, nil, nil)
	if !ok {
		return comptimeVal{}, NoType, false
	}
	typ := l.typeOfNode(n)
	if typ == NoType || typ == l.voidType {
		if n.Kind == hir.KCall {
			if l.isMethodCallNode(id) {
				// A method call's result type comes straight from the HIR
				// (the method's KResult). resolveCallee must NOT be used here:
				// it LOWERs the receiver, and the receiver's lowering would
				// be left behind as stray instructions once the call is
				// replaced by the folded constant.
				if rt := l.methodResultType(id); rt != NoType && rt != l.voidType {
					typ = rt
				}
			} else if callee, _ := l.resolveCallee(n); callee != "" {
				if rt := l.resultTypeOfCallee(callee); rt != NoType && rt != l.voidType {
					typ = rt
				}
			}
		}
	}
	if typ == NoType || typ == l.voidType {
		switch cv.kind {
		case cvInt:
			typ = l.b.Type("i64")
		case cvFloat:
			typ = l.b.Type("f64")
		case cvBool:
			typ = l.b.Type("bool")
		case cvStr:
			typ = l.b.Type("str")
		case cvChar:
			typ = l.b.Type("char")
		}
	}
	// An Option is a {tag, payload} pair; comptimeVal models neither the tag nor
	// the nil/err states, so emitting a folded value with an option type writes
	// a bare scalar where the caller expects an option — the match then reads a
	// garbage tag. Folding `mk-ok()` (result `?i64`) to 11 turned
	// `p: { ok(v) -> … }` into the nil arm. Option results are never folded.
	if t := l.mod.Type(typ); t != nil && (t.Kind == KindOption || ty.IsOptionRaw(t.Raw)) {
		return comptimeVal{}, NoType, false
	}
	// Narrow-int range guard: a folded value must fit the RESULT type's range
	// (nolang: the arith result carries the LEFT operand's type). If it does not
	// fit, do NOT fold — defer to the runtime path, where the option-on-overflow
	// machinery turns the out-of-range result into err (or honors an explicit
	// #{overflow=wrap}). Folding 250 + 10 into a byte const would either
	// truncate silently (the exact "value out of the first operand's range"
	// hazard) or emit an invalid `store i8 260` immediate.
	if t := l.mod.Type(typ); t != nil && t.Kind == KindInt && cv.kind == cvInt {
		if lo, hi, guarded := narrowIntRange(t.Raw); guarded && (cv.i < lo || cv.i > hi) {
			return comptimeVal{}, NoType, false
		}
	}
	// A char expression now folds correctly: char arithmetic preserves the
	// char kind (evalInfix) and emitConstVal emits the char type (i32) rather
	// than widening to i64, so the folded constant carries the char type
	// downstream and `.to-str()` still resolves to `char.to-str`.
	return cv, typ, true
}

// indexBaseID returns the base (container) node id of a KIndex node, or NoID.
// The first child of a KIndex is always the container.
func indexBaseID(pkg *hir.Package, n *hir.Node) int32 {
	if pkg == nil || n == nil {
		return hir.NoID
	}
	for _, c := range pkg.Children(n.Id) {
		return c
	}
	return hir.NoID
}

// dropConstAgg forgets a name's compile-time AGGREGATE constant.
//
// A container literal (`a []i64 = [0, 0]`) is recorded as a cvAgg so that
// `a.len()` / `a[0]` can fold. The folder has no notion of mutation, so any
// element write must drop the entry — otherwise a read after the write folds
// back to the initializer's value. Scalar constants are untouched: a scalar's
// single write is already handled by constLocalWrites / scanReassignedNames.
func (l *lowerer) dropConstAgg(name string) {
	if name == "" || l.constLocals == nil {
		return
	}
	if cv, ok := l.constLocals[name]; ok && cv.kind == cvAgg {
		delete(l.constLocals, name)
	}
}

// dotRootName walks a (possibly projected) expression down to its LEFTMOST
// identifier: `a.b.c` -> "a", a bare `p` -> "p", anything else (call result,
// literal, ...) -> "". constLocals is keyed by plain NAME, so a nested write can
// only invalidate the aggregate recorded under the root name; projection steps
// (field access and element indexing) are transparent because they address a
// part of that same root value.
func (l *lowerer) dotRootName(id int32) string {
	for depth := 0; depth < 64; depth++ {
		n := l.pkg.Node(id)
		if n == nil {
			return ""
		}
		switch n.Kind {
		case hir.KIdent:
			return l.pkg.Str(n.S)
		case hir.KDot, hir.KIndex:
			var childID int32
			for _, c := range l.pkg.Children(id) {
				childID = c
				break
			}
			if childID == hir.NoID {
				return ""
			}
			id = childID
		default:
			return ""
		}
	}
	return ""
}

// dropConstAggRootOf is dropConstAgg applied to the leftmost name of an
// assignment target's base expression. Nested targets (`o.p.y = v`,
// `a.b[i] = v`) mutate through the ROOT variable, whose cvAgg — including any
// nested aggregate it carries — becomes stale even though no plain name is
// rebound. Without this the folder keeps folding reads of the whole structure
// back to the initializer.
func (l *lowerer) dropConstAggRootOf(id int32) {
	if name := l.dotRootName(id); name != "" {
		l.dropConstAgg(name)
	}
}

// scanReassignedNames walks the function body (without descending into nested
// function definitions) and records every local name that is written MORE THAN
// ONCE. Such names are excluded from constLocals so a folded `let` initializer
// cannot leak into an unrelated comparison and corrupt runtime control flow.
//
// A name is a "write" if it is the target of a `let` binding OR an `assign` to a
// bare identifier. Nolang lowers an identifier-LHS assignment (`x = expr`) to a
// KLet even when `x` is a reassignment of an already-declared local, so the
// FIRST `let x = …` and every later reassignment all carry the same KLet kind —
// counting KLet targets catches both. A name written exactly once is a genuine
// single-assignment constant and stays eligible for folding.
//
// Computing this UP FRONT (before any statement is lowered) is essential: a loop
// body's first read of `start` precedes its first `start = i` reassignment in
// lowering order, so deleting constLocals only when the reassignment is seen
// (the old constLocalWrites path) is too late and lets the initializer literal
// leak into the comparison.
func (l *lowerer) scanReassignedNames(id int32) {
	if l.reassignedNames == nil {
		l.reassignedNames = map[string]bool{}
	}
	writeCount := map[string]int{}
	stack := []int32{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := l.pkg.Node(cur)
		if n == nil {
			continue
		}
		switch n.Kind {
		case hir.KFuncDef, hir.KFuncLit:
			// Do not descend into a nested function: its writes belong to a
			// separate scope and must not poison the enclosing function's
			// constLocals.
			continue
		case hir.KLet:
			// Identifier-LHS assignment lowers to KLet even for reassignments,
			// so every KLet target counts as a write.
			if nm := l.pkg.Str(n.S); nm != "" {
				writeCount[nm]++
			}
		case hir.KAssign:
			// The assignment target is the FIRST child. A bare-identifier
			// target is a local (or result-param) reassignment.
			for _, c := range l.pkg.Children(cur) {
				cn := l.pkg.Node(c)
				if cn == nil {
					break
				}
				switch cn.Kind {
				case hir.KIdent:
					if nm := l.pkg.Str(cn.S); nm != "" {
						writeCount[nm]++
					}
				case hir.KDot, hir.KIndex:
					// `p.y = v` and `a[i] = v` both MUTATE an aggregate
					// value: `p = Point{x:1,y:2}` / `a []i64 = [0, 0]` are
					// cvAgg constants, and the folder cannot see a later store,
					// so a read after the write folded back to the initializer
					// (`p.y = 9` then `p.x + p.y` gave 3; `a[0]: { ok -> it =
					// 5 }` then `a[0] == 5` compared false). A container built by
					// a call (`mk()`, `with-len(2)`) is never a cvAgg, which is
					// why only literal-initialized aggregates showed the bug.
					//
					// This runs UP FRONT because a loop body's READ precedes its
					// WRITE in lowering order: `while` 內 `p.y + 1: { ok -> p.y =
					// it }` folds `p.y + 1` before the arm's store is ever seen,
					// so deleting constLocals only at the store (dropConstAgg)
					// is too late and the stale initializer leaks into every
					// iteration (residual ⑰, §111／§115). Any such store
					// disqualifies the ROOT name — one write already makes the
					// aggregate wrong, unlike a scalar where one write still
					// leaves a single-assignment constant. Projection steps are
					// transparent, so `a.b[i] = v` disqualifies `a`.
					if nm := l.dotRootName(c); nm != "" {
						l.reassignedNames[nm] = true
					}
				}
				break
			}
		case hir.KMultiAssign:
			// `a, b = f()` writes every target, but the KLet / KAssign cases
			// above never see them: the targets live in `target` slots. Missing
			// this made a result parameter whose only visible write was
			// `v = -2` look like a single-assignment compile-time constant, so
			// `v, w = pair()` followed by `ok = v >= 0` folded `v` back to -2
			// and answered false for a run-time v of 1.
			for _, c := range l.pkg.Children(cur) {
				cn := l.pkg.Node(c)
				if cn != nil && cn.Kind == hir.KSlot && l.pkg.Str(cn.S) == "target" {
					l.noteWriteTarget(cn.First, writeCount)
				}
			}
		case hir.KCall:
			// The other multi-assign shape (`a, b = obj.m()`) is a KCall whose
			// `fn` slot is the INNER call and whose `arg` slots are the LHS
			// targets — see lowerMultiAssignCall. A plain call's `arg` slots are
			// arguments, not writes, so only the nested-call shape counts; that
			// is exactly the test lowerMultiAssignCall is reached under.
			if fnID := l.slot(cur, "fn"); fnID != hir.NoID {
				if fnn := l.pkg.Node(fnID); fnn != nil && fnn.Kind == hir.KCall {
					for _, a := range l.slotArgs(cur, "arg") {
						l.noteWriteTarget(a, writeCount)
					}
				}
			}
		}
		for _, c := range l.pkg.Children(cur) {
			stack = append(stack, c)
		}
	}
	for nm, c := range writeCount {
		if c > 1 {
			l.reassignedNames[nm] = true
		}
	}
}

// noteWriteTarget counts one write to an assignment target, for
// scanReassignedNames. Shared by the multi-assign shapes so they invalidate
// constLocals exactly like the single-assign ones: a bare identifier is a
// scalar write, while a field / element target mutates an aggregate and
// disqualifies its ROOT name outright (same rule as the KAssign case).
func (l *lowerer) noteWriteTarget(id int32, writeCount map[string]int) {
	n := l.pkg.Node(id)
	if n == nil {
		return
	}
	switch n.Kind {
	case hir.KIdent:
		if nm := l.pkg.Str(n.S); nm != "" && nm != "_" {
			writeCount[nm]++
		}
	case hir.KDot, hir.KIndex:
		if nm := l.dotRootName(id); nm != "" {
			l.reassignedNames[nm] = true
		}
	}
}

// evalConst evaluates the HIR expression `id` to a compile-time constant.
// `env` binds names (function parameters, body lets) to constants during a
// comptime function-body evaluation; `stack` records the active comptime call
// chain to guard against infinite recursion.
func (l *lowerer) evalConst(id int32, env map[string]comptimeVal, stack []string) (comptimeVal, bool) {
	if id == hir.NoID {
		return comptimeVal{}, false
	}
	if env == nil && len(stack) == 0 {
		if c, ok := l.constCache[id]; ok {
			if c == nil {
				return comptimeVal{}, false
			}
			return *c, true
		}
	}
	n := l.pkg.Node(id)
	if n == nil {
		return comptimeVal{}, false
	}
	var res comptimeVal
	var ok bool
	switch n.Kind {
	case hir.KIntLit:
		res, ok = comptimeVal{kind: cvInt, i: n.Val}, true
	case hir.KFloatLit:
		res, ok = comptimeVal{kind: cvFloat, f: n.Float()}, true
	case hir.KBoolLit:
		res, ok = comptimeVal{kind: cvBool, b: n.Bool()}, true
	case hir.KCharLit:
		s := strings.Trim(l.pkg.Str(n.S), "'")
		var cp int64
		for _, r := range s {
			cp = int64(r)
			break
		}
		res, ok = comptimeVal{kind: cvChar, i: cp}, true
	case hir.KStrLit:
		res, ok = comptimeVal{kind: cvStr, s: l.pkg.Str(n.S)}, true
	case hir.KPrefix:
		// A `-` under a non-wrap `#{overflow=...}` must not be folded by the
		// plain two's-complement rule: -MIN is exactly the case where the
		// annotation picks a different value. Defer to the runtime path so the
		// emitted OpNeg carries Inst.OvfMode and codegen applies the clamp.
		if l.pkg.Str(n.S) == "-" &&
			((n.Flags&ovfFlagMask != 0 && overflowModeFromFlags(n.Flags) != "wrap") ||
				(l.stmtOvfAnnotated && l.stmtOvfMode != "" && l.stmtOvfMode != "wrap")) {
			return comptimeVal{}, false
		}
		var operand int32
		for _, c := range l.pkg.Children(id) {
			operand = c
			break
		}
		if operand == hir.NoID {
			return comptimeVal{}, false
		}
		ov, ok2 := l.evalConst(operand, env, stack)
		if !ok2 {
			return comptimeVal{}, false
		}
		switch l.pkg.Str(n.S) {
		case "-":
			if ov.kind == cvFloat {
				res, ok = comptimeVal{kind: cvFloat, f: -ov.f}, true
			} else {
				res, ok = comptimeVal{kind: cvInt, i: -ov.i}, true
			}
		case "!":
			res, ok = comptimeVal{kind: cvBool, b: !ov.b}, true
		case "~":
			res, ok = comptimeVal{kind: cvInt, i: ^ov.i}, true
		default:
			return comptimeVal{}, false
		}
	case hir.KInfix:
		var lr [2]int32
		i := 0
		for _, c := range l.pkg.Children(id) {
			if i < 2 {
				lr[i] = c
				i++
			}
		}
		if i < 2 {
			return comptimeVal{}, false
		}
		op := l.pkg.Str(n.S)
		if op == "&&" || op == "||" {
			lv, ok2 := l.evalConst(lr[0], env, stack)
			if !ok2 || lv.kind != cvBool {
				return comptimeVal{}, false
			}
			if op == "&&" {
				if !lv.b {
					return comptimeVal{kind: cvBool, b: false}, true
				}
				rv, ok3 := l.evalConst(lr[1], env, stack)
				if !ok3 || rv.kind != cvBool {
					return comptimeVal{}, false
				}
				return comptimeVal{kind: cvBool, b: rv.b}, true
			}
			if lv.b {
				return comptimeVal{kind: cvBool, b: true}, true
			}
			rv, ok3 := l.evalConst(lr[1], env, stack)
			if !ok3 || rv.kind != cvBool {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: cvBool, b: rv.b}, true
		}
		lv, ok2 := l.evalConst(lr[0], env, stack)
		if !ok2 {
			return comptimeVal{}, false
		}
		rv, ok3 := l.evalConst(lr[1], env, stack)
		if !ok3 {
			return comptimeVal{}, false
		}
		// An explicit non-default overflow mode changes the result vs. the
		// plain two's-complement fold, so defer to the runtime path.
		if n.Flags&ovfFlagMask != 0 {
			return comptimeVal{}, false
		}
		res, ok = l.evalInfix(op, lv, rv, n)
	case hir.KCond:
		var cr [3]int32
		i := 0
		for _, c := range l.pkg.Children(id) {
			if i < 3 {
				cr[i] = c
				i++
			}
		}
		if cr[0] == hir.NoID || cr[1] == hir.NoID {
			return comptimeVal{}, false
		}
		cv, ok2 := l.evalConst(cr[0], env, stack)
		if !ok2 || cv.kind != cvBool {
			return comptimeVal{}, false
		}
		branch := cr[1]
		if !cv.b {
			branch = cr[2]
		}
		if branch == hir.NoID {
			return comptimeVal{}, false
		}
		return l.evalConst(branch, env, stack)
	case hir.KIdent:
		name := l.pkg.Str(n.S)
		if env != nil {
			if v, e := env[name]; e {
				return v, true
			}
		}
		if v, e := l.constLocals[name]; e {
			return v, true
		}
		return comptimeVal{}, false
	case hir.KStructLit:
		// A struct literal is an aggregate constant: every field is evaluated
		// and kept under its name. This is what makes a struct RECEIVER a
		// compile-time constant, so a method call on it can be folded.
		agg := &comptimeAgg{typeName: l.pkg.Str(n.S)}
		for _, c := range l.pkg.Children(id) {
			f := l.pkg.Node(c)
			if f == nil || f.Kind != hir.KStructField {
				return comptimeVal{}, false
			}
			fv, ok2 := l.evalConst(f.First, env, stack)
			if !ok2 {
				return comptimeVal{}, false
			}
			agg.names = append(agg.names, l.pkg.Str(f.S))
			agg.vals = append(agg.vals, fv)
		}
		res, ok = comptimeVal{kind: cvAgg, agg: agg}, true
	case hir.KArrayLit, hir.KSliceLit:
		// Array / slice literal: a positional aggregate (empty field name).
		agg := &comptimeAgg{}
		for _, c := range l.pkg.Children(id) {
			ev, ok2 := l.evalConst(c, env, stack)
			if !ok2 {
				return comptimeVal{}, false
			}
			agg.names = append(agg.names, "")
			agg.vals = append(agg.vals, ev)
		}
		res, ok = comptimeVal{kind: cvAgg, agg: agg}, true
	case hir.KDot:
		// A field read on a constant aggregate. Inside a method body the
		// receiver is implicit, so `.field` lowers to a KDot with NO child:
		// the base is then the `self` binding of the current frame.
		var base comptimeVal
		if len(l.pkg.Children(id)) == 0 {
			v, found := env["self"]
			if !found {
				return comptimeVal{}, false
			}
			base = v
		} else {
			bv, ok2 := l.evalConst(n.First, env, stack)
			if !ok2 {
				return comptimeVal{}, false
			}
			base = bv
		}
		if base.kind != cvAgg {
			return comptimeVal{}, false
		}
		fv, found := base.agg.get(l.pkg.Str(n.S))
		if !found {
			return comptimeVal{}, false
		}
		res, ok = fv, true
	case hir.KIndex:
		// An element read on a constant array / slice aggregate.
		var baseID, idxID int32
		i := 0
		for _, c := range l.pkg.Children(id) {
			if i == 0 {
				baseID = c
			} else {
				idxID = c
				break
			}
			i++
		}
		if baseID == hir.NoID || idxID == hir.NoID {
			return comptimeVal{}, false
		}
		bv, ok2 := l.evalConst(baseID, env, stack)
		if !ok2 || bv.kind != cvAgg {
			return comptimeVal{}, false
		}
		iv, ok2 := l.evalConst(idxID, env, stack)
		if !ok2 || iv.kind != cvInt {
			return comptimeVal{}, false
		}
		ev, found := bv.agg.at(int(iv.i))
		if !found {
			return comptimeVal{}, false
		}
		res, ok = ev, true
	case hir.KCall:
		// A spawn (`co f(x)` / `run f(x)`) creates a task. Folding it would
		// silently delete that task and everything the spawn-graph analysis
		// derives from it, so spawns are never folded.
		if l.isSpawnCall(id) {
			return comptimeVal{}, false
		}
		return l.evalConstCall(id, env, stack)
	default:
		return comptimeVal{}, false
	}
	if env == nil && len(stack) == 0 {
		c := res
		if !ok {
			l.constCache[id] = nil
		} else {
			l.constCache[id] = &c
		}
	}
	return res, ok
}

func toF64(v comptimeVal) float64 {
	if v.kind == cvFloat {
		return v.f
	}
	return float64(v.i)
}

func (l *lowerer) evalInfix(op string, lv, rv comptimeVal, n *hir.Node) (comptimeVal, bool) {
	// String concatenation: `'a' - 'b'` (Nolang uses `-` for string concat).
	if op == "-" && lv.kind == cvStr && rv.kind == cvStr {
		if t := l.mod.Type(l.typeOfNode(n)); t != nil && t.Raw == "txt" {
			return comptimeVal{}, false
		}
		return comptimeVal{kind: cvStr, s: lv.s + rv.s}, true
	}
	lf := lv.kind == cvFloat || rv.kind == cvFloat
	li := (lv.kind == cvInt || lv.kind == cvChar) && (rv.kind == cvInt || rv.kind == cvChar)
	if lf {
		a, b := toF64(lv), toF64(rv)
		switch op {
		case "+":
			return comptimeVal{kind: cvFloat, f: a + b}, true
		case "-":
			return comptimeVal{kind: cvFloat, f: a - b}, true
		case "*":
			return comptimeVal{kind: cvFloat, f: a * b}, true
		case "/":
			if b == 0 {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: cvFloat, f: a / b}, true
		case "%":
			if b == 0 {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: cvFloat, f: math.Mod(a, b)}, true
		case "==":
			return comptimeVal{kind: cvBool, b: a == b}, true
		case "!=":
			return comptimeVal{kind: cvBool, b: a != b}, true
		case "<":
			return comptimeVal{kind: cvBool, b: a < b}, true
		case "<=":
			return comptimeVal{kind: cvBool, b: a <= b}, true
		case ">":
			return comptimeVal{kind: cvBool, b: a > b}, true
		case ">=":
			return comptimeVal{kind: cvBool, b: a >= b}, true
		}
		return comptimeVal{}, false
	}
	if li {
		// char arithmetic stays char (Nolang: a char plus an int is still a
		// char). When either operand is a char, the result keeps the char kind
		// so the folded constant carries the char type (i32) downstream and
		// method resolution (`.to-str()` -> `char.to-str`) is unchanged.
		resKind := cvInt
		if lv.kind == cvChar || rv.kind == cvChar {
			resKind = cvChar
		}
		// Narrow-int range guard (same rule as comptimeFold): the result must
		// fit the EXPRESSION's result type — the LEFT operand's declared type
		// (KInfix typeOfNode). 255+1 folds to 256 in the i64 domain, but the
		// result type is byte: folding would silently truncate at the point of
		// storage. Refuse to fold; the runtime option-on-overflow path reports
		// err instead (or wraps under #{overflow=wrap}). Only the operators
		// that can leave the narrow range are guarded: & | ^ of in-range
		// operands stay in range, and / % cannot exceed the dividend's range.
		//
		// char is a valid-code-point type in [0, 0x10FFFF]: a negative or
		// too-large result is an ERROR (err on the option path), never a
		// sentinel value. Refuse to fold out-of-range char arithmetic so the
		// runtime option check reports err instead of materialising an invalid
		// char constant.
		var lo, hi int64
		guarded := false
		isChar := resKind == cvChar
		if isChar {
			lo, hi, guarded = 0, 0x10FFFF, true
		} else if resKind == cvInt {
			if t := l.mod.Type(l.typeOfNode(n)); t != nil && t.Kind == KindInt {
				lo, hi, guarded = narrowIntRange(t.Raw)
			}
		}
		fold := func(v int64) (comptimeVal, bool) {
			if guarded && (v < lo || v > hi) {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: resKind, i: v}, true
		}
		a, b := lv.i, rv.i
		switch op {
		case "+":
			return fold(a + b)
		case "-":
			return fold(a - b)
		case "*":
			return fold(a * b)
		case "/":
			if b == 0 {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: resKind, i: a / b}, true
		case "%":
			if b == 0 {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: resKind, i: a % b}, true
		case "&":
			return comptimeVal{kind: resKind, i: a & b}, true
		case "|":
			return comptimeVal{kind: resKind, i: a | b}, true
		case "^":
			return comptimeVal{kind: resKind, i: a ^ b}, true
		case "<<":
			if b < 0 || b >= 64 {
				return comptimeVal{}, false
			}
			return fold(a << uint64(b))
		case ">>":
			if b < 0 || b >= 64 {
				return comptimeVal{}, false
			}
			return comptimeVal{kind: resKind, i: a >> uint64(b)}, true
		case "==":
			return comptimeVal{kind: cvBool, b: a == b}, true
		case "!=":
			return comptimeVal{kind: cvBool, b: a != b}, true
		case "<":
			return comptimeVal{kind: cvBool, b: a < b}, true
		case "<=":
			return comptimeVal{kind: cvBool, b: a <= b}, true
		case ">":
			return comptimeVal{kind: cvBool, b: a > b}, true
		case ">=":
			return comptimeVal{kind: cvBool, b: a >= b}, true
		}
		return comptimeVal{}, false
	}
	return comptimeVal{}, false
}

func (l *lowerer) evalConstCall(id int32, env map[string]comptimeVal, stack []string) (comptimeVal, bool) {
	fnID := l.slot(id, "fn")
	if fnID == hir.NoID {
		return comptimeVal{}, false
	}
	fnn := l.pkg.Node(fnID)
	if fnn == nil {
		return comptimeVal{}, false
	}
	var (
		name   string       // callee key in funcNames
		recv   *comptimeVal // receiver constant (method calls only)
		method bool
	)
	switch fnn.Kind {
	case hir.KIdent:
		name = l.pkg.Str(fnn.S)
	case hir.KDot:
		// A method call `recv.method(args)`: the fn slot is a KDot whose
		// property is the method name and whose single child is the receiver
		// expression. The receiver is the method's FIRST argument, so it must
		// be a compile-time constant for the call to be foldable.
		method = true
		mname := l.pkg.Str(fnn.S)
		if mname == "" {
			return comptimeVal{}, false
		}
		var recvID int32 = hir.NoID
		for _, c := range l.pkg.Children(fnID) {
			recvID = c
			break
		}
		if recvID == hir.NoID {
			// Implicit receiver (`.method()` inside a method body). Its type
			// is the enclosing method's receiver type, which is not available
			// here — refuse (conservative, and it also covers the module
			// namespace form `fs.open(...)`, whose "receiver" is a module).
			return comptimeVal{}, false
		}
		rv, ok2 := l.evalConst(recvID, env, stack)
		if !ok2 {
			return comptimeVal{}, false
		}
		// A method's HIR name is "<ReceiverType>.<method>" (the parser builds
		// it from the declaring type name), so the receiver's static type is
		// what qualifies the callee.
		rtype := l.recvTypeName(recvID, rv)
		if rtype == "" {
			return comptimeVal{}, false
		}
		name = rtype + "." + mname
		recv = &rv
	default:
		// field / indirect calls are not comptime-foldable.
		return comptimeVal{}, false
	}
	if name == "" {
		return comptimeVal{}, false
	}
	// An `-async` callee lowers to OpRun (a lazily-enqueued task) even as a
	// bare call, so folding it would drop the task. Same rule as the
	// forceRunCall guard in comptimeFold, applied by name because the bare
	// spelling has no `run`/`awy` wrapper to key off.
	if strings.HasSuffix(name, "-async") {
		return comptimeVal{}, false
	}
	fid, ok := l.funcNames[name]
	if !ok {
		return comptimeVal{}, false
	}
	if !l.isComptimePure(name) {
		return comptimeVal{}, false
	}
	for _, s := range stack {
		if s == name {
			return comptimeVal{}, false
		}
	}
	fnNode := l.pkg.Node(fid)
	if fnNode == nil || fnNode.Kind != hir.KFuncDef {
		return comptimeVal{}, false
	}
	// A method's implicit receiver is its FIRST result parameter, named
	// `self` (parser/tohir.go emits the self KResult before the KParams);
	// the remaining KResults are the method's real results.
	var recvParam string
	var paramNames []string
	var resultNames []string
	var resultTypeRaw string
	seenResult := false
	for _, c := range l.pkg.Children(fid) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KParam:
			paramNames = append(paramNames, l.pkg.Str(cn.S))
		case hir.KResult:
			if method && !seenResult && l.pkg.Str(cn.S) == "self" {
				seenResult = true
				recvParam = l.pkg.Str(cn.S)
				continue
			}
			resultNames = append(resultNames, l.pkg.Str(cn.S))
			if resultTypeRaw == "" {
				resultTypeRaw = l.pkg.Type(cn.Type)
			}
		}
	}
	// Comptime folding supports exactly one (named) result parameter in v1.
	if len(resultNames) != 1 {
		return comptimeVal{}, false
	}
	// A char RESULT now folds correctly: char arithmetic preserves the char
	// kind (evalInfix) and emitConstVal emits the char type (i32), so the
	// folded constant keeps the char type and `.to-str()` still resolves to
	// `char.to-str`.
	if method && (recvParam == "" || recv == nil) {
		// A method without a bindable receiver cannot be folded.
		return comptimeVal{}, false
	}
	args := l.slotArgs(id, "arg")
	if len(args) != len(paramNames) {
		return comptimeVal{}, false
	}
	callEnv := map[string]comptimeVal{}
	if env != nil {
		for k, v := range env {
			callEnv[k] = v
		}
	}
	if method {
		callEnv[recvParam] = *recv
	}
	for i, aid := range args {
		av, ok2 := l.evalConst(aid, env, stack)
		if !ok2 {
			return comptimeVal{}, false
		}
		callEnv[paramNames[i]] = av
	}
	bodyID := l.slot(fid, "body")
	if bodyID == hir.NoID {
		return comptimeVal{}, false
	}
	newStack := append(append([]string{}, stack...), name)
	res, rok := l.evalConstBody(bodyID, callEnv, newStack, resultNames[0])
	if rok && res.kind == cvAgg {
		// An aggregate RESULT cannot be emitted as a constant yet (the
		// receiver may be an aggregate, but the folded value may not be).
		return comptimeVal{}, false
	}
	return res, rok
}

// foldMultiResultCall evaluates a pure HIR function with more than one named
// result at compile time and returns the constant results in result-parameter
// order, paired with their static types. It is the statement-position
// counterpart to evalConstCall (which folds a single-result call into one value
// usable as an expression). Returns ok=false for anything that cannot be
// folded: non-HIR callees, methods, variadic callees, impure bodies, results
// of an option / aggregate type, arguments that are not compile-time
// constants, or a body that is not straight-line (loops, branches, early
// returns via `if`).
//
// The caller is expected to feed the returned constants into bindOutParams so
// they land in the caller's out-parameter destinations — reusing the EXACT
// same destination binding the runtime call would have performed.
func (l *lowerer) foldMultiResultCall(n *hir.Node, callee string) ([]comptimeVal, []TypeID, bool) {
	if !comptimeEnabled() {
		return nil, nil, false
	}
	fid, ok := l.funcNames[callee]
	if !ok {
		return nil, nil, false
	}
	fdef := l.pkg.Node(fid)
	if fdef == nil || fdef.Kind != hir.KFuncDef {
		return nil, nil, false
	}
	if fdef.Has(hir.FlagMethod) {
		// Multi-result METHOD folding would need the receiver bound as a
		// constant too (evalConstCall's method path); out of scope for v1.
		return nil, nil, false
	}
	if fdef.Has(hir.FlagVariadic) {
		return nil, nil, false
	}
	if !l.isComptimePure(callee) {
		return nil, nil, false
	}
	var paramNames, resultNames []string
	var resultTypes []TypeID
	for _, c := range l.pkg.Children(fid) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KParam:
			paramNames = append(paramNames, l.pkg.Str(cn.S))
		case hir.KResult:
			resultNames = append(resultNames, l.pkg.Str(cn.S))
			resultTypes = append(resultTypes, l.typeOfNode(cn))
		}
	}
	if len(resultNames) < 2 {
		return nil, nil, false
	}
	// Reject result types that cannot be emitted as a bare constant: an option
	// is a {tag, payload} pair with no comptimeVal form, and an aggregate
	// (struct/array/slice) has no scalar constant form. Folding any of these
	// would corrupt the caller, so refuse the WHOLE call rather than fold a
	// subset. char results fold correctly (evalInfix keeps the char kind and
	// emitConstVal emits the char type, i32) — see comptimeFold / evalInfix.
	for _, rt := range resultTypes {
		t := l.mod.Type(rt)
		if t == nil {
			return nil, nil, false
		}
		if t.Kind == KindOption || ty.IsOptionRaw(t.Raw) {
			return nil, nil, false
		}
		if t.Kind == KindStruct || t.Kind == KindArray || t.Kind == KindSlice {
			return nil, nil, false
		}
	}
	args := l.slotArgs(n.Id, "arg")
	if len(args) != len(paramNames)+len(resultNames) {
		// Only the ARG-FORM call (every param supplied AND every result
		// destination supplied as a trailing identifier argument) can be
		// folded here. LHS-form (`r, s = f(x)`, which reaches
		// lowerMultiAssignCall with an empty callee) is not handled.
		return nil, nil, false
	}
	callEnv := map[string]comptimeVal{}
	for i, aid := range args[:len(paramNames)] {
		av, ok2 := l.evalConst(aid, nil, nil)
		if !ok2 {
			return nil, nil, false
		}
		callEnv[paramNames[i]] = av
	}
	bodyID := l.slot(fid, "body")
	if bodyID == hir.NoID {
		return nil, nil, false
	}
	vals, ok2 := l.evalConstBodyMulti(bodyID, callEnv, []string{callee}, resultNames)
	if !ok2 {
		return nil, nil, false
	}
	out := make([]comptimeVal, len(resultNames))
	for i, rn := range resultNames {
		v, bound := vals[rn]
		if !bound {
			return nil, nil, false
		}
		out[i] = v
	}
	return out, resultTypes, true
}

// evalConstBodyMulti is the multi-result sibling of evalConstBody. It walks a
// function body the same way but collects a value for EVERY named result
// (resultNames) instead of a single one. It is deliberately conservative for
// v1: any branch (KIf / KExprStmt-KIf) or loop aborts the fold, and a valued
// `return` with more than one result is not (yet) supported — only bare
// `return` (use the current bindings) or falling off the end of the body is
// folded. Nolang returns by BINDING result parameters (an identifier-LHS
// assignment lowers to KLet, not KAssign), so a KLet/KAssign targeting a
// result name records that result's value.
func (l *lowerer) evalConstBodyMulti(blockID int32, env map[string]comptimeVal, stack []string, resultNames []string) (map[string]comptimeVal, bool) {
	res := map[string]comptimeVal{}
	inResults := map[string]bool{}
	for _, rn := range resultNames {
		inResults[rn] = true
	}
	for _, c := range l.pkg.Children(blockID) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KLet:
			var child int32
			for _, cc := range l.pkg.Children(c) {
				child = cc
				break
			}
			if l.evalConstBindsNarrowDecl(cn, child) {
				return nil, false
			}
			v, ok2 := l.evalConst(child, env, stack)
			if !ok2 {
				return nil, false
			}
			name := l.pkg.Str(cn.S)
			env[name] = v
			if inResults[name] {
				res[name] = v
			}
		case hir.KAssign:
			var lhs, rhs int32
			i := 0
			for _, cc := range l.pkg.Children(c) {
				if i == 0 {
					lhs = cc
				} else if i == 1 {
					rhs = cc
				}
				i++
			}
			ln := l.pkg.Node(lhs)
			if ln == nil || ln.Kind != hir.KIdent {
				return nil, false
			}
			name := l.pkg.Str(ln.S)
			if !inResults[name] {
				// A non-result assignment (e.g. a field/index write): evaluate
				// its RHS for env consistency but it is not a result binding.
				if _, ok2 := l.evalConst(rhs, env, stack); !ok2 {
					return nil, false
				}
				continue
			}
			v, ok2 := l.evalConst(rhs, env, stack)
			if !ok2 {
				return nil, false
			}
			res[name] = v
		case hir.KReturn:
			var child int32
			for _, cc := range l.pkg.Children(c) {
				child = cc
				break
			}
			if child == hir.NoID {
				// Bare return: the current bindings ARE the results.
				for _, rn := range resultNames {
					if _, bound := res[rn]; bound {
						continue
					}
					if v, bb := env[rn]; bb {
						res[rn] = v
						continue
					}
					return nil, false
				}
				return res, true
			}
			// Valued return: only the single-result form is representable here;
			// a multi-result valued return is not supported in v1.
			if len(resultNames) != 1 {
				return nil, false
			}
			v, ok2 := l.evalConst(child, env, stack)
			if !ok2 {
				return nil, false
			}
			res[resultNames[0]] = v
			return res, true
		case hir.KExprStmt:
			var child int32
			for _, cc := range l.pkg.Children(c) {
				child = cc
				break
			}
			if cn := l.pkg.Node(child); cn != nil && cn.Kind == hir.KIf {
				return nil, false // conservative: no branches in v1 multi-result
			}
			if _, ok2 := l.evalConst(child, env, stack); !ok2 {
				return nil, false
			}
		case hir.KIf:
			return nil, false // conservative
		case hir.KFor, hir.KRange, hir.KBreak, hir.KContinue:
			return nil, false
		default:
			return nil, false
		}
	}
	// Fell off the end: every result must be bound.
	for _, rn := range resultNames {
		if _, bound := res[rn]; bound {
			continue
		}
		if v, bb := env[rn]; bb {
			res[rn] = v
			continue
		}
		return nil, false
	}
	return res, true
}

// comptimeAggValue evaluates a node to an AGGREGATE constant (a struct /
// array / slice literal). It is deliberately separate from comptimeFold:
// comptimeFold only accepts the expression kinds that have a scalar constant
// form to EMIT, and an aggregate has none — the literal must still be lowered
// as a real struct / array value at run time. It exists so a binding to such
// a literal can serve as a compile-time constant RECEIVER for a method call.
func (l *lowerer) comptimeAggValue(id int32) (comptimeVal, bool) {
	n := l.pkg.Node(id)
	if n == nil {
		return comptimeVal{}, false
	}
	switch n.Kind {
	case hir.KStructLit, hir.KArrayLit, hir.KSliceLit:
	default:
		return comptimeVal{}, false
	}
	return l.evalConst(id, nil, nil)
}

// recvTypeName returns the static type name of a receiver expression, e.g.
// "point" for a local of struct type `point`. It is what qualifies a method
// call to the method's HIR name ("<ReceiverType>.<method>").
//
// The aggregate constant's OWN type name is preferred: it is the declared
// type of the literal the receiver was bound to, which is exactly what the
// method was declared on. typeOfNode is the fallback for a receiver that is
// not an aggregate constant.
func (l *lowerer) recvTypeName(recvID int32, recv comptimeVal) string {
	if recv.kind == cvAgg && recv.agg != nil && recv.agg.typeName != "" {
		return recv.agg.typeName
	}
	t := l.typeOfNode(l.pkg.Node(recvID))
	if t == NoType || t == l.voidType {
		return ""
	}
	ti := l.mod.Type(t)
	if ti == nil || ti.Raw == "" {
		return ""
	}
	return ti.Raw
}

// isMethodCallNode reports whether a call node's callee is a method selector
// (its fn slot is a KDot) rather than a plain function name.
func (l *lowerer) isMethodCallNode(callID int32) bool {
	fnID := l.slot(callID, "fn")
	if fnID == hir.NoID {
		return false
	}
	fnn := l.pkg.Node(fnID)
	return fnn != nil && fnn.Kind == hir.KDot
}

// methodResultType returns the result type of the method a call node names,
// read straight from the HIR (the method's own KResult child). The comptime
// path uses it so it never has to call resolveCallee, which lowers the
// receiver and would leave stray instructions behind once the call is
// replaced by a folded constant.
func (l *lowerer) methodResultType(callID int32) TypeID {
	fnID := l.slot(callID, "fn")
	if fnID == hir.NoID {
		return NoType
	}
	fnn := l.pkg.Node(fnID)
	if fnn == nil || fnn.Kind != hir.KDot {
		return NoType
	}
	mname := l.pkg.Str(fnn.S)
	if mname == "" {
		return NoType
	}
	var recvID int32 = hir.NoID
	for _, c := range l.pkg.Children(fnID) {
		recvID = c
		break
	}
	if recvID == hir.NoID {
		return NoType
	}
	rtype := l.recvTypeName(recvID, comptimeVal{})
	if rtype == "" {
		return NoType
	}
	fid, ok := l.funcNames[rtype+"."+mname]
	if !ok {
		return NoType
	}
	seenResult := false
	for _, c := range l.pkg.Children(fid) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KResult {
			continue
		}
		if !seenResult && l.pkg.Str(cn.S) == "self" {
			seenResult = true
			continue
		}
		if raw := l.pkg.Type(cn.Type); raw != "" && raw != "void" {
			return l.b.Type(raw)
		}
		return NoType
	}
	return NoType
}

// evalConstBindsNarrowDecl refuses to fold a binding whose DECLARED integer
// type is narrower than the i64 lane and whose initializer is not a literal.
//
// The comptime evaluator has no method dispatch: it would alias the value into
// the name, while the runtime binder routes the very same statement through the
// `<src>.to-<dst>` contract (hir2mir.intConvCallee). Measured divergence — a
// user-defined `u16.to-i32 = () (out i32) { out = 7 }` plus
//
//	user-conv-probe = (v u16) (out i32) { x i32 = v ; out = x }
//
// folded to 3 (the receiver) instead of 7 (the method). Refusing the fold makes
// the real lowering run, which is the only place the contract is honoured.
//
// Literals are exempt: their value is already exact, and the fold-time range
// guard (narrowIntRange on the declared type) rejects anything that does not
// fit. 64-bit declarations are exempt too — they cannot narrow, and the
// byte→i64 widening they usually express coincides with plain aliasing.
func (l *lowerer) evalConstBindsNarrowDecl(let *hir.Node, child int32) bool {
	dRaw := l.pkg.Type(let.Type)
	if bits := intBitsOfRaw(dRaw); bits <= 0 || bits >= 64 {
		return false
	}
	in := l.pkg.Node(child)
	if in != nil && (in.Kind == hir.KIntLit || in.Kind == hir.KCharLit) {
		return false
	}
	return true
}

func (l *lowerer) evalConstBody(blockID int32, env map[string]comptimeVal, stack []string, resultName string) (comptimeVal, bool) {
	var last comptimeVal
	found := false
	for _, c := range l.pkg.Children(blockID) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KLet:
			var child int32
			for _, cc := range l.pkg.Children(c) {
				child = cc
				break
			}
			if l.evalConstBindsNarrowDecl(cn, child) {
				return comptimeVal{}, false
			}
			v, ok2 := l.evalConst(child, env, stack)
			if !ok2 {
				return comptimeVal{}, false
			}
			name := l.pkg.Str(cn.S)
			env[name] = v
			// Nolang returns by BINDING the result parameter, and an
			// identifier-LHS assignment (`r = <expr>`) lowers to KLet, not
			// KAssign (parser/stmt.go -> parseLetStatement; AssignExpression is
			// only built for dot/index LHS). So binding the result name IS the
			// return: without this, only KAssign/KExprStmt ever set `found`
			// and every pure call fold was dropped at the end of this loop.
			if name == resultName {
				last, found = v, true
			}
		case hir.KReturn:
			var child int32
			for _, cc := range l.pkg.Children(c) {
				child = cc
				break
			}
			if child == hir.NoID {
				// A BARE `return` carries no value: the function returns whatever
				// its result parameter currently holds. Nolang returns by BINDING
				// the result name, so that binding IS the return value.
				//
				// Reporting (zero,false) here was read by the callers as "this
				// branch did NOT return", so they kept scanning PAST the return and
				// executed the statements that follow it:
				//
				//	leap = false
				//	{ y % 4 != 0 -> return }   ; taken for 2023
				//	leap = true                ; ran anyway -> folded to true
				//
				// is-leap(1900) and is-leap(2023) therefore answered true, which
				// test-std/src/time.no caught ("1900 not leap" / "2023 not leap") while
				// the same binary with NOLANG_COMPTIME=0 passed 41/41.
				if v, bound := env[resultName]; bound {
					return v, true
				}
				// The result was never bound, so there is no value to return:
				// stay conservative rather than invent one.
				return comptimeVal{}, false
			}
			return l.evalConst(child, env, stack)
		case hir.KExprStmt:
			var child int32
			for _, cc := range l.pkg.Children(c) {
				child = cc
				break
			}
			if cn := l.pkg.Node(child); cn != nil && cn.Kind == hir.KIf {
				// An `if` placed in statement position is wrapped in a
				// KExprStmt. Fold only the taken branch: if it returns, we
				// return; if it falls through, keep scanning (its local
				// bindings are already in `env`). Do NOT set `found` here.
				bl, bf, okIf := l.evalConstIfBranch(child, env, stack, resultName)
				if !okIf {
					return comptimeVal{}, false
				}
				if bf {
					return bl, true
				}
				continue
			}
			// Do not discard ok: the zero comptimeVal is {cvInt, i:0}, so a
			// failed evaluation would silently fold the function to 0.
			v, ok2 := l.evalConst(child, env, stack)
			if !ok2 {
				return comptimeVal{}, false
			}
			last, found = v, true
		case hir.KAssign:
			// In Nolang a function returns by binding its result parameter
			// (which lowers to KLet, see above). KAssign only survives for
			// dot/index LHS; treat it as a return for symmetry, and refuse any
			// other target.
			var lhs, rhs int32
			i := 0
			for _, cc := range l.pkg.Children(c) {
				if i == 0 {
					lhs = cc
				} else if i == 1 {
					rhs = cc
				}
				i++
			}
			ln := l.pkg.Node(lhs)
			if ln == nil || ln.Kind != hir.KIdent || l.pkg.Str(ln.S) != resultName {
				return comptimeVal{}, false
			}
			v, ok2 := l.evalConst(rhs, env, stack)
			if !ok2 {
				return comptimeVal{}, false
			}
			last, found = v, true
		case hir.KIf:
			// Constant-condition `if` (appears as a direct block child when not
			// wrapped in a KExprStmt). Same logic as the KExprStmt-KIf path.
			bl, bf, okIf := l.evalConstIfBranch(c, env, stack, resultName)
			if !okIf {
				return comptimeVal{}, false
			}
			if bf {
				return bl, true
			}
		case hir.KFor, hir.KRange, hir.KBreak, hir.KContinue:
			// Loops / non-local control flow: not foldable in v1. Folding a
			// loop would require unrolling or proving an invariant, so we stay
			// conservative and refuse.
			return comptimeVal{}, false
		default:
			// Any other statement kind: be conservative and refuse to fold.
			return comptimeVal{}, false
		}
	}
	if !found {
		return comptimeVal{}, false
	}
	return last, true
}

// evalConstIfBranch folds a constant-condition `if`: if the condition evaluates
// to a compile-time bool, only the taken branch can actually run, so we evaluate
// just that branch block (via evalConstBody) and never touch the other one —
// folding a branch that cannot execute would be unsound. A `match` desugars to
// exactly this if-chain (each arm body is a then-block), so constant matches fold
// for free too.
//
// It returns (val, returned, ok):
//
//	ok == false      — the `if` cannot be interpreted at compile time: its
//	                   condition is not a foldable bool, or the taken branch hit
//	                   something the evaluator refuses. The caller MUST abandon
//	                   the whole fold, because `continue`ing past an if we did
//	                   not understand silently skips any `return` inside it.
//	returned == true — the taken branch returned; val is the function's result.
//	otherwise        — the taken branch fell through; the caller keeps scanning.
//
// The ok/returned split is the whole point. A braced cond-chain
// (`{ c -> s }`, the form std/time.no's is-leap uses) desugars to a SYNTHETIC
// `if 1 { … }` wrapper whose condition is not a bool — the arm-ifs live inside
// it. With a single bool return, that wrapper was read as "fell through", so the
// scan continued PAST the chain's `return` and ran the statements after it:
//
//	leap = false
//	{ y % 4 != 0 -> return }   ; taken for 2023
//	leap = true                ; ran anyway -> is-leap(2023) folded to true
//
// test-std/src/time.no caught exactly that ("1900 not leap" / "2023 not leap") while
// the same binary with NOLANG_COMPTIME=0 passed 41/41. The wrapper is now
// INTERPRETED (it always runs its then-block, so the evaluator descends into it
// and an `return` inside it propagates out as `returned`); any `if` whose
// condition is neither a foldable bool nor that integer-1 marker stays refused,
// because `continue`ing past an if we did not understand is what produced the
// silent wrong answer above.
func (l *lowerer) evalConstIfBranch(ifID int32, env map[string]comptimeVal, stack []string, resultName string) (comptimeVal, bool, bool) {
	cv, ok := l.evalConst(l.slot(ifID, "cond"), env, stack)
	if !ok {
		return comptimeVal{}, false, false
	}
	taken := l.slot(ifID, "then")
	if cv.kind == cvBool {
		if !cv.b {
			taken = l.slot(ifID, "else")
		}
	} else if cv.kind == cvInt && cv.i == 1 && l.slot(ifID, "else") == hir.NoID {
		// The match / if-group WRAPPER `if (1) { … }`, synthesized by
		// parser/lowering.go for two shapes: the independent-guard bare match
		// (>= 2 non-wildcard arms, resolveBareMatchPlan's fast path) and the
		// trailing wildcard `->` arm (the else of an if/else group). Both carry
		// an integer 1 condition and NO else slot, and both mean "run these
		// statements" — so descending into the then-block is exact, not a guess.
		//
		// Refusing it (what this used to do) is what kept a grouped if/else
		// un-foldable: the taken branch of `{ c -> x -> y }` is `if c` for the
		// true side but `if (1) { y }` for the else side, so the else side always
		// aborted the whole fold even when `c` was a compile-time constant.
		//
		// A user-written arm condition cannot reach here by accident: a bare
		// match arm condition is type-checked as bool, and the fall-through
		// semantics below (every statement runs in order, an early `return`
		// stops the scan) match what the wrapper does at runtime either way.
	} else {
		return comptimeVal{}, false, false
	}
	if taken == hir.NoID {
		// No branch can run, so the `if` is a no-op that we DO understand.
		return comptimeVal{}, false, true
	}
	res, rok := l.evalConstBody(taken, env, stack, resultName)
	if !rok {
		// The TAKEN branch is where the `if` goes, but the evaluator refused
		// something inside it. Reporting this as "fell through" (returned =
		// false, ok = true) let the caller keep scanning PAST a body it never
		// evaluated — so every binding the branch makes was silently skipped
		// while the value bound before the `if` survived:
		//
		//	yes = 1
		//	{ pol == asp.P-NON-EMPTY -> { yes = 0
		//	                             val.len-bytes() > 0 -> yes = 1 } }
		//
		// folded to 1 for EVERY `pol`, because `val.len-bytes() > 0` is a call
		// the folder cannot interpret, the whole then-block was abandoned, and
		// the scan resumed after it (ast-test's `wanted` assertions). The
		// caller MUST abandon the whole fold instead — that is the contract
		// documented on evalConstIfBranch, and `undef`/wrong constants are the
		// price of breaking it.
		return comptimeVal{}, false, false
	}
	return res, true, true
}

// isSpawnCall reports whether id is a `co <call>` / `run <call>` spawn site
// (hir.Package.GoSpawns). A spawn creates a task, so it is never folded and any
// function containing one counts as impure: dropping the task would change the
// program's concurrency structure even when the callee itself is pure.
func (l *lowerer) isSpawnCall(id int32) bool {
	for _, s := range l.pkg.GoSpawns {
		if s == id {
			return true
		}
	}
	return false
}

func (l *lowerer) isComptimePure(name string) bool {
	if l.comptimePure == nil {
		l.computeComptimePurity()
	}
	if v, ok := l.comptimePure[name]; ok {
		return v
	}
	// Methods are NOT in the eager table: walking every std method body at
	// compile time is expensive, and only the methods a call site actually
	// reaches need a verdict. Compute one on demand and cache it.
	if fid, ok := l.funcNames[name]; ok {
		if fn := l.pkg.Node(fid); fn != nil && fn.Kind == hir.KFuncDef && fn.Has(hir.FlagMethod) {
			pure := !l.funcImpure(name, map[string]bool{})
			l.comptimePure[name] = pure
			return pure
		}
	}
	return false
}

func (l *lowerer) computeComptimePurity() {
	l.comptimePure = map[string]bool{}
	for name, fid := range l.funcNames {
		fn := l.pkg.Node(fid)
		if fn == nil || fn.Kind != hir.KFuncDef || fn.Has(hir.FlagMethod) {
			continue
		}
		l.comptimePure[name] = true
	}
	for name := range l.comptimePure {
		if l.funcImpure(name, map[string]bool{}) {
			l.comptimePure[name] = false
		}
	}
	// An exported function must keep a callable body even when its only Nolang
	// call site has all-constant arguments: comptime folding may erase the call,
	// but never the exported symbol itself.
	for name := range l.cabiNames {
		l.comptimePure[name] = false
	}
}

func (l *lowerer) funcImpure(name string, visiting map[string]bool) bool {
	if visiting[name] {
		return true
	}
	visiting[name] = true
	defer delete(visiting, name)
	fid, ok := l.funcNames[name]
	if !ok {
		return true
	}
	bodyID := l.slot(fid, "body")
	if bodyID == hir.NoID {
		return false
	}
	return l.blockImpure(bodyID, visiting)
}

func (l *lowerer) blockImpure(blockID int32, visiting map[string]bool) bool {
	for _, c := range l.pkg.Children(blockID) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KLet:
			// A binding whose name is a MODULE GLOBAL is a side effect, not a
			// local: folding the function would drop the store. The write is
			// observable — `counter = 0` + `bump = () { counter = 5 }` printed
			// 5 with the evaluator off and 0 with it on, because the folded
			// call took the write with it.
			//
			// The check is conservative: a LOCAL that shadows a global name
			// (a parameter of the same name) is also reported impure, which
			// only costs a folding opportunity, never soundness.
			if name := l.pkg.Str(cn.S); name != "" {
				if _, isGlobal := l.globals[name]; isGlobal {
					return true
				}
			}
			for _, cc := range l.pkg.Children(c) {
				if l.subtreeImpure(cc, visiting) {
					return true
				}
			}
		case hir.KReturn, hir.KExprStmt:
			for _, cc := range l.pkg.Children(c) {
				if l.subtreeImpure(cc, visiting) {
					return true
				}
			}
		case hir.KIf:
			// A constant-condition `if` IS foldable (evalConstBody folds only
			// the taken branch), so it is not inherently impure. Recurse into
			// both arms to catch REAL side effects (print / impure calls). A
			// runtime-condition `if` stays pure too — evalConstBody bails on a
			// non-constant condition, so it simply is not folded. `match`
			// desugars to this same if-chain, so constant matches fold as well.
			if t := l.slot(c, "then"); t != hir.NoID {
				if l.blockImpure(t, visiting) {
					return true
				}
			}
			if e := l.slot(c, "else"); e != hir.NoID {
				if l.blockImpure(e, visiting) {
					return true
				}
			}
		case hir.KFor, hir.KRange, hir.KAssign, hir.KBreak, hir.KContinue:
			// Loops / local mutation / loop control: not foldable in v1, so
			// stay conservative. (evalConstBody also bails on a loop.)
			return true
		case hir.KCall:
			fnID := l.slot(c, "fn")
			if fnID == hir.NoID || l.isSpawnCall(c) {
				return true
			}
			fnn := l.pkg.Node(fnID)
			if fnn == nil || fnn.Kind != hir.KIdent {
				return true
			}
			callee := l.pkg.Str(fnn.S)
			if _, ok := l.funcNames[callee]; !ok {
				return true
			}
			if l.funcImpure(callee, visiting) {
				return true
			}
			for _, a := range l.slotArgs(c, "arg") {
				if l.subtreeImpure(a, visiting) {
					return true
				}
			}
		default:
			return true
		}
	}
	return false
}

func (l *lowerer) subtreeImpure(id int32, visiting map[string]bool) bool {
	n := l.pkg.Node(id)
	if n == nil {
		return false
	}
	switch n.Kind {
	case hir.KCall:
		fnID := l.slot(id, "fn")
		if fnID == hir.NoID || l.isSpawnCall(id) {
			return true
		}
		fnn := l.pkg.Node(fnID)
		if fnn == nil || fnn.Kind != hir.KIdent {
			return true
		}
		callee := l.pkg.Str(fnn.S)
		if _, ok := l.funcNames[callee]; !ok {
			return true
		}
		if l.funcImpure(callee, visiting) {
			return true
		}
		for _, a := range l.slotArgs(id, "arg") {
			if l.subtreeImpure(a, visiting) {
				return true
			}
		}
		return false
	case hir.KIf:
		// A constant-condition `if` is foldable (evalConstBody folds only the
		// taken branch); it is not inherently impure. Recurse into both arms to
		// catch real side effects. (Same reasoning as blockImpure's KIf case —
		// `if` reaches here wrapped inside a KExprStmt.)
		if t := l.slot(id, "then"); t != hir.NoID {
			if l.blockImpure(t, visiting) {
				return true
			}
		}
		if e := l.slot(id, "else"); e != hir.NoID {
			if l.blockImpure(e, visiting) {
				return true
			}
		}
		return false
	case hir.KFor, hir.KRange, hir.KAssign, hir.KBreak, hir.KContinue:
		return true
	default:
		for _, cc := range l.pkg.Children(id) {
			if l.subtreeImpure(cc, visiting) {
				return true
			}
		}
		return false
	}
}

func (l *lowerer) emitConstVal(cv comptimeVal, typ TypeID) ValueID {
	switch cv.kind {
	case cvInt:
		if typ == NoType || typ == l.voidType {
			typ = l.b.Type("i64")
		}
		return l.b.EmitInt(OpConst, typ, cv.i, "")
	case cvChar:
		if typ == NoType || typ == l.voidType {
			typ = l.b.Type("char")
		}
		return l.b.EmitInt(OpConst, typ, cv.i, "")
	case cvBool:
		if typ == NoType || typ == l.voidType {
			typ = l.b.Type("bool")
		}
		v := int64(0)
		if cv.b {
			v = 1
		}
		return l.b.EmitInt(OpConst, typ, v, "")
	case cvFloat:
		if typ == NoType || typ == l.voidType {
			typ = l.b.Type("f64")
		}
		v := l.b.Emit(OpConst, typ, nil, "")
		if v != NoVal {
			l.mod.Insts[len(l.mod.Insts)-1].Flt = cv.f
		}
		return v
	case cvStr:
		if typ == NoType || typ == l.voidType {
			typ = l.b.Type("str")
		}
		return l.b.EmitStr(OpConst, typ, cv.s, "")
	}
	return NoVal
}

// ---- expressions ----

func (l *lowerer) lowerExpr(id int32) ValueID {
	n := l.pkg.Node(id)
	if n == nil {
		return NoVal
	}
	defer l.useNodeSpan(id)()
	// Implicit comptime: if the whole expression is a pure compile-time
	// constant (literals + operators + const lets + pure fn calls), evaluate
	// it now and emit the constant directly (OpConst). Runtime behaviour is
	// unchanged — we only substitute a value the program could never observe
	// differing at run time.
	if cv, typ, ok := l.comptimeFold(id); ok {
		return l.emitConstVal(cv, typ)
	}
	switch n.Kind {
	case hir.KAssign:
		// An assignment used as an expression (e.g. `if (x = read())` or an
		// assignment wrapped in a KExprStmt) evaluates to its right-hand side.
		return l.lowerAssignNode(id)
	case hir.KCond:
		// ternary: `c ? a : b`
		return l.lowerCond(id)
	case hir.KCast:
		// FFI pointer casts are real expressions. Leaving KCast unhandled made
		// every `slice as *T` argument lower to NoVal before codegen could
		// marshal it for the C ABI.
		src := l.lowerExpr(n.First)
		if src == NoVal {
			return NoVal
		}
		raw := l.pkg.Type(n.Type)
		if raw == "" {
			raw = l.pkg.InferredType(n.Id)
		}
		if raw == "" || raw == "void" {
			return NoVal
		}
		dstType := l.b.Type(raw)
		dst := l.b.Emit(OpCast, dstType, []ValueID{src}, "")
		// A raw `*T` cast of an owned heap buffer produces an untyped i64
		// pointer that is handed to C. Record the source so drop placement
		// pins the buffer until the pointer's last use (see Inst.BorrowSrc).
		// Ask the structural type (dstType.T.Kind == ty.Ptr) rather than
		// scanning the raw spelling: `&T` views share the KindPtr layout but
		// have T.Kind == ty.View and must not be treated as raw pointer escapes.
		if dt := l.mod.Type(dstType); dt != nil && dt.T != nil && dt.T.Kind == ty.Ptr {
			if val := l.mod.Value(src); val != nil {
				if srcTy := l.mod.Type(val.Type); srcTy != nil && srcTy.Owned &&
					(srcTy.Kind == KindSlice || srcTy.Kind == KindStr) {
					l.mod.Insts[len(l.mod.Insts)-1].BorrowSrc = src
				}
			}
		}
		return dst
	case hir.KIndex:
		// array/slice element read: a[i]
		var arrID, idxID int32
		i := 0
		for _, c := range l.pkg.Children(id) {
			if i == 0 {
				arrID = c
			} else {
				idxID = c
				break
			}
			i++
		}
		// Nested subscript `a[i][j]`: the CONTAINER is itself an index read, so
		// the outer read has to be bounds-checked before the inner one may look
		// at its value. See lowerNestedSafeIndex.
		if cn := l.pkg.Node(arrID); cn != nil && cn.Kind == hir.KIndex && l.hintIsOption() {
			return l.lowerNestedSafeIndex(id, arrID, idxID)
		}
		arrV := l.lowerExpr(arrID)
		// An index expression is ALWAYS integer-typed. Lower it with a cleared
		// typeHint so the read's target type (e.g. the `str`/`?str` binding of a
		// safe index `x = lines[pre + k]`) can never leak into the index
		// arithmetic and pollute its result type — which otherwise emitted
		// `add %str-long ...` and made the bounds-check ge/lt see string operands.
		savedIdxHint := l.typeHint
		l.typeHint = NoType
		idxV := l.lowerExpr(idxID)
		l.typeHint = savedIdxHint
		if arrV == NoVal || idxV == NoVal {
			return NoVal
		}
		// A MAP base is a key lookup, not a positional read: lower to
		// `hashmap-<K>-<V>.get` and return its `?V`. This must come BEFORE the
		// array element typing and the safe-index branch below, because both
		// assume a positional container:
		//   * elementTypeOf on a map struct yields void (the hashmap layout has
		//     no element type), which is exactly the "index dst slot (dst=N
		//     type=void)" failure;
		//   * the safe-index branch would emit OpLen/OpGe on the hashmap struct
		//     and a bounds check that means nothing for a key lookup.
		// Note the parser DOES classify a map base as an option-indexed
		// container (parser.containerElemType returns "i64" for "[str]i64"), so
		// `x ?i64 = m[k]` reaches here with an option type hint — the get's
		// ?V result is what that hint expects, so the hint needs no handling.
		if mapRaw, _, _, isMap := l.mapIndexTypes(arrV); isMap {
			return l.lowerMapIndexRead(arrV, idxV, mapRaw)
		}
		elemT := l.elementTypeOf(arrV)
		// promotedFrom is the element spelling that the i64 promotion below
		// erases; it becomes the read's Origin.
		promotedFrom := ""
		// A narrow (byte/u8) element READ is promoted to i64, matching the
		// legacy backend, which materializes a byte loaded out of a
		// byte-addressed buffer as a full i64 register. Keeping the read at i8
		// made every wider expression built on it truncate: `padded[i] << 24`
		// in std/crypto/sha1 yielded 0 (0x61 << 24 truncated to one byte)
		// instead of 0x61000000, producing a wrong-but-exit-0 SHA-1 digest.
		// Only the READ is promoted — OpIndexStore keeps the true element type
		// (see codegen.elemTypeOfReceiver) so a write still stores one byte.
		if elemT != l.voidType {
			if et := l.mod.Type(elemT); et != nil && (et.Raw == "byte" || et.Raw == "u8" || et.Raw == "i8") {
				// `[]i8` and `[]byte` share the LLVM i8 load, so the ELEMENT's
				// own spelling is the only thing that says whether the value
				// must be sign- or zero-extended into the i64 register. Record
				// it as the read's provenance; codegen consults it instead of
				// assuming every i8 came from a byte buffer.
				promotedFrom = et.Raw
				if i64T := l.b.Type("i64"); i64T != l.voidType {
					elemT = i64T
				}
			}
		}
		// Safe index: when the binding site is declared as an option (?elem)
		// the read must be bounds-checked and yield nil when out of range.
		// This is what the parser's safe-index desugar emits for
		// `x ?= v[i]` and `#{index-out=DEF} x = v[i]`:
		//
		//	__idx_out_N ?i64 = v[i]
		//	__idx_out_N: { ok -> { x = it }  ok -> { x = DEF } }
		//
		// Without the check OpIndex read raw out-of-bounds memory, wrapped the
		// garbage into ok(...) and the `ok` arm then assigned it — a silent
		// wrong answer at best, and for owned element types (str) a wild
		// buffer pointer that SIGSEGVs on the first use
		// (tests/safe-index.no: `get-default OOB`).
		if os.Getenv("NOLANG_DEBUG_IDX") != "" {
			dbgHT := "<none>"
			if l.typeHint != NoType && l.typeHint != l.voidType {
				if ht := l.mod.Type(l.typeHint); ht != nil {
					dbgHT = ht.Raw
				}
			}
			fmt.Fprintf(os.Stderr, "[debug-idx] arr=%v elemT=%v typeHint=%v inBounds=%v\n", l.pkg.Str(l.pkg.Node(arrID).S), elemT, dbgHT, l.pkg.Node(id).Has(hir.FlagInBounds))
		}
		if l.typeHint != NoType && l.typeHint != l.voidType {
			if ht := l.mod.Type(l.typeHint); ht != nil && ht.Kind == KindOption {
				// D6：str/txt 的下标是**码点**下标，而 OpLen 给的是**字节**长度。
				// 用 lowerSafeIndex 的 OpLen 比较会放过「字节数之内、码点数之外」
				// 的下标（`'héllo'[5]`：OpLen=6 → 误判在界内），读出来却是
				// @nolang.utf8_cp_at 的越界哨兵 -1，于是把它当成 ok(-1) 交给用户。
				// 这两类接收者必须改用哨兵判定。
				inBounds := l.pkg.Node(id).Has(hir.FlagInBounds)
				// `-unsafe` (mir.SetNoBoundsCheck): a range comparison is
				// precisely what this switch removes, so force the
				// provably-in-bounds arm — no idx/len compare, no err arm, no
				// code.index-out construction. The subscript then reads or
				// writes at the raw address (garbage or a fault when the index
				// is out of range), which is the documented contract of the flag.
				//
				// READ AND WRITE TAKE THE SAME BRANCH. A place-match subject
				// `a[i]: {...}` shares the read's gate (0 <= i < len) and has no
				// append position, so there is no write-specific behaviour left
				// for this flag to treat differently.
				if NoBoundsCheck() {
					inBounds = true
				}
				if l.isUTF8IndexReceiver(arrV) {
					return l.lowerSafeUTF8Index(arrV, idxV, elemT, l.typeHint, inBounds, id)
				}
				return l.lowerSafeIndexAt(arrV, idxV, elemT, l.typeHint, inBounds, id)
			}
		}
		iv := l.b.Emit(OpIndex, elemT, []ValueID{arrV, idxV}, "")
		l.mod.SetValueOrigin(iv, promotedFrom)
		return iv
	case hir.KArrayLit:
		// Typed fixed array literal: `a [N] = [e0, e1, ...]`. In HIR the KArrayLit
		// has a "size" slot followed by "elem" slots; gather the element
		// expressions via slotArgs and store each into its slot.
		elems := l.slotArgs(id, "elem")
		return l.lowerArrayElems(elems, false)
	case hir.KSliceLit:
		// Slice literal: `[e0, e1, ...]`. In HIR the elements are direct
		// children (no "size"/"elem" slots). It materializes as a heap-backed
		// %vec — see lowerArrayElems; the frontend types the binding `[]T`, and
		// every `[]t.*` builtin reads its receiver as `%vec { len, cap, data }`.
		var elems []int32
		for _, c := range l.pkg.Children(id) {
			elems = append(elems, c)
		}
		return l.lowerArrayElems(elems, true)
	case hir.KIdent:
		name := l.pkg.Str(n.S)
		// Option variant bare references (`err`, `ok`, `some`, `nil`): lower to
		// the option discriminant constant so comparisons / match patterns
		// resolve to the RIGHT tag. `nil` is the "none" discriminant (tag 1);
		// `ok`/`some` are "some" (tag 0); `err` is "err" (tag 2). A bare variant
		// identifier carries NO type in HIR (it resolves to void), so the ?T type
		// must be read from context: the infix comparison sibling (seeded into
		// l.typeHint by the KInfix lowering below) or the active type hint.
		// `err`/`ok`/`nil` may also be registered as module globals, so this
		// MUST run BEFORE the locals / globals lookup — otherwise they resolve to
		// a plain ?T global that codegen materializes as the nil tag (or undef),
		// breaking `n == err`/`v == nil` matches and `it.to-str()` arms (the
		// trap/BPT behind several corpus crashes, including `[n]t.at` / `.fl` /
		// `.last` which compare the option result against `nil` inside their
		// desugared `UnwrapAssign` match).
		if name == "err" || name == "ok" || name == "some" || name == "nil" {
			// A variable/parameter sharing one of these names must resolve as a
			// normal identifier, NEVER as a variant keyword. Check locals/globals
			// FIRST so we never short-circuit a real variable (this is exactly
			// what caused the 19th-round regression on test-ok-shadow /
			// test-bare-match / bug13, which all declare `ok bool`).
			//
			// EXCEPTION: in an option-tag TEST context the bare name is the
			// variant keyword even when a local shadows it. A match arm
			// `m: { ok -> ... }` desugars to `m == ok`, and lowerInfix seeds
			// l.typeHint with the SUBJECT's ?T type for exactly this position
			// (see the isVar cases). A real read of a bool/option local `ok`
			// never carries an option type hint here, so gating on "expected
			// type is ?T" separates the arm label from the shadowing variable
			// without breaking the `ok bool` tests. Without it, semver's
			// `ok bool` result parameter made every `ok ->` arm compare the
			// option against the bool's runtime value, so the `it` payload
			// binding was skipped (parse("1.2.3") produced minor/patch 0).
			variantCtx := false
			if ht := l.typeHint; ht != NoType && ht != l.voidType {
				if tt := l.mod.Type(ht); tt != nil && tt.Kind == KindOption {
					variantCtx = true
				}
			}
			if !variantCtx {
				if v, ok := l.locals[name]; ok {
					return v
				}
				if l.globalVisible(name) {
					return l.lowerGlobalRef(name)
				}
			}
			// A tagged enum may declare a variant named `ok` / `err` / `nil`
			// (`b-res { ok(v str), fail }`). When the expected type at this
			// site is such an enum the name is that enum's constructor, NOT
			// the option variant keyword: the keyword path below would emit a
			// plain const of the enum type, leaving the arm to compare against
			// discriminant 0 regardless of the variant's real tag
			// (tests/tagged-enum.no prints `0` instead of `hi`).
			//
			// ⚠️ But NOT in an option-tag TEST context. There the subject is a
			// `?T`, so a bare `ok` is ALWAYS the option's "some" discriminant —
			// an enum constructor of that name could never type-check against
			// `?T`. Letting the enum win here corrupted every option match in
			// std once the program declared an enum with an `ok` variant: the
			// arm compared the option tag against a ZERO-INITIALISED value of
			// that enum (`icmp eq i64 %tag, %enumstruct`, ill-typed IR →
			// `linking failed [wjju8z98]`). `enumPrefer()` fell back to the
			// stale `armEnumPrefer` of an enclosing user enum match, so the
			// leak crossed module boundaries into `std/fmt.no`'s
			// `c char = spec[i]` unwrap — that is why four `tests/tagged-enum*`
			// files failed to LINK while the enum-free corpus was green.
			if !variantCtx {
				if ei, vi := l.enumVariantOf(l.enumPrefer(), name); ei != nil && vi != nil {
					return l.lowerEnumUnit(ei, vi)
				}
			}
			// Genuine bare variant keyword. Determine the option type from the
			// surrounding context (the matched subject's type).
			optTyp := l.typeOfNode(n)
			if t := l.mod.Type(optTyp); t == nil || t.Kind != KindOption {
				if ht := l.typeHint; ht != NoType && ht != l.voidType {
					if tt := l.mod.Type(ht); tt != nil && tt.Kind == KindOption {
						optTyp = ht
					}
				}
			}
			if optTyp != NoType && optTyp != l.voidType {
				if tt := l.mod.Type(optTyp); tt != nil && tt.Kind == KindOption {
					tag := int64(0)
					switch name {
					case "err":
						tag = 2
					case "nil":
						tag = 1
					}
					var payload ValueID = NoVal
					// `err` is a tag-only discriminant: the enclosing `==`/`!=` compares
					// the TAG alone (see bareVariant[v]=true / Inst.TagOnly), so its
					// payload is never read. Emitting the *element* type would box it
					// into the err slot; once the err payload is a heap-boxed struct
					// (structured error) the drop helper would walk past it. `nil`
					// already takes this path (NoVal); `err` must too. `ok`/`some`
					// (tag 0) keep the zero-element payload — the ok slot really is
					// the element type.
					if name != "nil" && name != "err" && tt.Elem != NoType {
						payload = l.b.Emit(OpConst, tt.Elem, nil, "")
					}
					v := l.b.EmitOptionWrap(optTyp, tag, payload)
					// This value is a DISCRIMINANT PATTERN, not a real option:
					// its payload is a zero constant (or absent). Record it so
					// the enclosing `==` / `!=` compares tags only — see
					// lowerer.bareVariant and Inst.TagOnly. Without it a match
					// arm `o: { ok -> ... }` would compare the subject's payload
					// against this zero and never fire.
					if v != NoVal {
						l.bareVariant[v] = true
					}
					return v
				}
			}
			// Non-option context: `match 42: { err -> ... }` compares a plain
			// integer against the `err` discriminant, which is meaningless. The
			// old path fell through to the unresolved-identifier emission (an
			// `undef` constant) and `subject == undef` is LLVM poison that opt
			// folds into a runtime trace/BPT trap (a red-line crash). Emit a
			// concrete zero of the subject's (inferred) type so the comparison
			// is well-defined (false → no match → fall through) instead of
			// poisoning. Legacy's output for such a program (it prints the `err`
			// arm) is itself a quirk and is deliberately NOT replicated.
			var plainPattern ValueID
			if ht := l.typeHint; ht != NoType && ht != l.voidType {
				if tt := l.mod.Type(ht); tt != nil && tt.Kind != KindOption {
					plainPattern = l.b.EmitInt(OpConst, ht, 0, "")
				}
			}
			if plainPattern == NoVal {
				plainPattern = l.b.EmitInt(OpConst, l.b.Type("i64"), 0, "")
			}
			// Mark this zero as a "plain-value variant pattern": the enclosing
			// `==` / `!=` must fold to a constant instead of comparing against
			// it. For aggregate subject types the comparison would be an
			// illegal `icmp eq %struct`; for scalars it happened to work but
			// still represented a meaningless test.
			l.plainVariantPattern[plainPattern] = true
			return plainPattern
		}
		if p, ok := l.placeOf(name); ok {
			// `x <- a` / a match arm's `let it = x`: the name IS a[__i], so a
			// read must re-read the element (a write earlier in this iteration
			// must be visible — elemplace.go).
			if pv := l.readPlace(p); pv != NoVal {
				return pv
			}
		}
		if v, ok := l.locals[name]; ok {
			return v
		}
		// A unit variant of a tagged enum used as a VALUE (`c color = green`).
		// It is a constructor with no payload; the enum is taken from the type
		// expected at this site, which is what distinguishes `color.green`
		// from an identically named variant of another enum. Checked after the
		// locals lookup so a local binding still shadows a variant name.
		if ei, vi := l.enumVariantOf(l.enumPrefer(), name); ei != nil && vi != nil {
			return l.lowerEnumUnit(ei, vi)
		}
		// A top-level module binding (SBOX, TLS-FINISHED-SIZE, perm-600, ...)
		// lives outside every function; resolve it as a module global. This is
		// the last resort before declaring the identifier unresolved, so it
		// must come AFTER the locals lookup above (a local shadow wins) — and
		// it is scoped to the binding's own module (see globalVisible), so a
		// function in module M cannot reach a same-named binding of another
		// module and silently share its storage.
		if l.globalVisible(name) {
			return l.lowerGlobalRef(name)
		}
		// A tagged-enum pattern field is implicit only when no lexical binding
		// owns the name. Destructured payloads and ordinary locals/parameters
		// have already returned above. In particular, the match subject itself
		// may be named `v` while the current variant declares `v str`; that
		// subject read must remain the whole enum, not a payload projection.
		if fv, ok := l.enumArmFieldValue(name); ok {
			return fv
		}
		// A function name used as a value (not called): `run-suite(my-setup,
		// my-teardown)` passes the function's address as a callable argument.
		// resolveCallee already handles the CALL site (`setup()` inside the
		// callee body), but the ARGUMENT site (where the function name is
		// passed BY VALUE) falls through to "unresolved identifier" because the
		// name is neither a local nor a global. Emit an OpFuncRef that yields a
		// KindFunc-typed value whose Name carries the function name; codegen's
		// loadVal resolves it to `@funcname` (tests/named-fn-type.no).
		if hirID, ok := l.funcNames[name]; ok {
			fnStr := l.funcSigRaw(hirID)
			fnTyp := l.b.Type(fnStr)
			v := l.b.Emit(OpFuncRef, fnTyp, nil, name)
			// Set the Value's Name so loadVal can resolve it to @funcname.
			l.mod.Values[v].Name = name
			// Enqueue the function for lowering so its body is emitted.
			l.enqueueCallee(name)
			return v
		}
		// A unit variant of a PLAIN (payload-less) enum used as a VALUE:
		// `c color = green` in a let, and `red` in a match arm. The parser
		// classifies `color { red, green, blue }` as a plain EnumDefinition
		// (no variant carries a payload), whose values are plain i64
		// discriminants — the same representation `Color.red`-style qualified
		// references already use.
		//
		// The declared type at this site is usually NOT the enum name: a plain
		// enum value IS its i64 discriminant in MIR, so `c color = green`
		// exposes `i64` as the hint and a match arm's subject carries no hint
		// at all. Fall back to a globally unique variant name in that case,
		// which is why this sits after the local/global lookups — a real
		// binding must always win.
		if val, ok := l.plainEnumVariantValue(name); ok {
			return l.b.EmitInt(OpConst, l.b.Type("i64"), val, "")
		}
		// Tagged-enum arm destructuring. A variant pattern's field names
		// (`s: { rect(w, h) -> ... }`) are NOT local bindings — the parser only
		// binds the subject to `it`, so `w` / `h` reached this point as
		// unresolved identifiers and lowered to void constants, making
		// `a = w * h` a void multiply. Project them onto the matched subject's
		// payload slot instead.
		// unresolved: create a placeholder value of the inferred type so later
		// instructions can still reference it; flag for diagnostics.
		l.unsupported(l.curFuncName(), "ident", "unresolved identifier "+name)
		return l.b.Emit(OpConst, l.typeOfNode(n), nil, "")
	case hir.KIntLit:
		// A 128-bit integer literal. Two triggers:
		//   1. the binding's declared type is i128/u128 (hint), so even an
		//      in-range value like `a i128 = 5` lives in a 128-bit slot; and
		//   2. the literal does not fit int64 (e.g. `10^21`, `2^64-1`, used in a
		//      comparison or expression), which an i64 lane would truncate to a
		//      wrong value. Emitting it as an exact i128 immediate keeps every
		//      context faithful, not just typed bindings.
		// MIR otherwise flattens integers to i64 — the original `print blank /
		// wrong value` bug. The full-precision decimal comes from the ORIGINAL
		// token text (S2), which the parser preserves even when int64 overflows.
		if w128 := l.intLitNeeds128(n); w128 != "" {
			tid := l.b.Type(w128)
			v := l.b.EmitInt(OpConst, tid, n.Val, "")
			if txt := strings.TrimSpace(l.pkg.Str(n.S2)); txt != "" && isIntLitText(txt) {
				l.mod.Insts[len(l.mod.Insts)-1].IntBig = txt
			}
			return v
		}
		// Respect surrounding narrow-integer type hint (byte/u8/i8/u16/i16/u32/i32).
		// Without this every KIntLit defaulted to i64, so `a byte = 250` stored
		// to an i64 slot and `a + b` fed `add i64` whose result was never truncated.
		// The arithmetic-wrapping logic assumed operands were already i8; a
		// constant-folding path bypassed that assumption.
		if lt := l.intLitTypeFromHint(); lt != "" {
			return l.b.EmitInt(OpConst, l.b.Type(lt), n.Val, "")
		}
		return l.b.EmitInt(OpConst, l.typeOfNode(n), n.Val, "")
	case hir.KFloatLit:
		lt := l.typeOfNode(n)
		if hint := l.floatLitTypeFromHint(); hint != "" {
			lt = l.b.Type(hint)
		}
		v := l.b.Emit(OpConst, lt, nil, "")
		l.mod.Insts[len(l.mod.Insts)-1].Flt = n.Float()
		return v
	case hir.KBoolLit:
		val := int64(0)
		if n.Bool() {
			val = 1
		}
		return l.b.EmitInt(OpConst, l.typeOfNode(n), val, "")
	case hir.KStrLit:
		s := l.pkg.Str(n.S)
		l.reportUnloweredInterp(s)
		return l.b.EmitStr(OpConst, l.b.Type("str"), s, "")
	case hir.KRegexLit:
		return l.lowerRegexLit(n)
	case hir.KCharLit:
		return l.lowerCharLit(n)
	case hir.KNilLit:
		return l.lowerNilLit(n)
	case hir.KStructLit:
		return l.lowerStructLit(n)
	case hir.KMapLit:
		return l.lowerMapLit(n)
	case hir.KSlice:
		return l.lowerSlice(n)
	case hir.KPrefix:
		if l.pkg.Str(n.S) == "&" {
			return l.lowerAddressOf(id)
		}
		var operand int32
		for _, c := range l.pkg.Children(id) {
			operand = c
			break
		}
		ov := l.lowerExpr(operand)
		op := prefixOp(l.pkg.Str(n.S))
		if l.pkg.Str(n.S) == "~" {
			// Bitwise complement (`~x`): x XOR all-ones. Nolang `~` is NOT logical
			// NOT — mapping it to OpNot (which emits `xor 1`) gives 100^1=101
			// instead of the legacy ~100 = 4294967195. Route through OpXor with an
			// all-ones constant of the operand's (integer) type.
			rt := l.typeOfNode(n)
			if rt == l.voidType || rt == NoType {
				if ot := l.valueTypeOf(ov); ot != l.voidType && ot != NoType && l.valueRaw(ov) != "str" {
					rt = ot
				}
			}
			if rt == l.voidType || rt == NoType {
				rt = l.b.Type("i64")
			}
			allOnes := l.b.EmitInt(OpConst, rt, -1, "")
			return l.b.Emit(OpXor, rt, []ValueID{ov, allOnes}, "")
		}
		rt := l.typeOfNode(n)
		if rt == l.voidType || rt == NoType {
			// Unary result type unknown here (e.g. `!x` where x is a global) —
			// derive it from the operand value type so we don't emit `xor void`.
			if ot := l.valueTypeOf(ov); ot != l.voidType && ot != NoType && l.valueRaw(ov) != "str" {
				rt = ot
			}
		}
		// `-x` whose target is an option (`a ?i64 = -x`) must keep `?T` so
		// codegen takes the wrapResult path and reports the single overflowing
		// input (MIN) as err. Mirrors the infix promotion above.
		if op == OpNeg && l.typeHint != NoType && l.typeHint != l.voidType {
			if ht := l.mod.Type(l.typeHint); ht != nil && (ht.Kind == KindOption || ty.IsOptionRaw(ht.Raw)) {
				if ty := l.mod.Type(l.valueTypeOf(ov)); ty != nil && ty.Kind == KindInt {
					rt = l.typeHint
				}
			}
		}
		// A `-<128-bit literal>` must negate in the SAME 128-bit lane: typeOfNode
		// reports i64 for a prefix by default, and negating an i128 operand in an
		// i64 slot truncates it first (so -9223372036854775809 came back as
		// +9223372036854775807). Inherit the operand's i128/u128 type.
		if op == OpNeg {
			if oraw := l.valueRaw(ov); oraw == "i128" || oraw == "u128" {
				rt = l.b.Type(oraw)
			}
		}
		v := l.b.Emit(op, rt, []ValueID{ov}, "")
		if l.stmtOvfAnnotated && op == OpNeg && v != NoVal {
			last := &l.b.Mod.Insts[len(l.b.Mod.Insts)-1]
			last.OvfAnnotated = true
			last.OvfMode = l.stmtOvfMode
		}
		return v
	case hir.KInfix:
		// Compile-time fold of a literal-only string concatenation
		// (`'a=' - 'b'` is the constant `'a=b'`): emit ONE str literal instead
		// of a runtime @str_concat. It must run BEFORE the operands are
		// lowered, because lowering a literal that contains `{name}` while
		// `inPrintArgs > 0` records the "interpolation not lowered" fallback
		// diagnostic — which is exactly what made `print('a=' - '{x}')` a
		// compile error before the format string was folded as a whole.
		//
		// A `txt` destination is excluded on purpose: `%txt` is a second,
		// incompatible string layout (inline buffer + i8 length), so a `txt`
		// target keeps the old arith path and its conversion.
		if s, _, ok := l.foldStrConcat(id); ok {
			if ty := l.mod.Type(l.typeOfNode(n)); ty == nil || ty.Raw != "txt" {
				// Same guard as a bare literal, applied to the PARTS: a
				// fragment that carries an unsubstituted {field} must not be
				// emitted verbatim into a print-family call.
				l.reportUnloweredInterpLeaves(id)
				return l.b.EmitStr(OpConst, l.b.Type("str"), s, "")
			}
		}
		var lr [2]int32
		i := 0
		for _, c := range l.pkg.Children(id) {
			if i < 2 {
				lr[i] = c
				i++
			}
		}
		op, isCmp := infixOp(l.pkg.Str(n.S))
		// Unsigned division/remainder: nolang's u64/u32/u16/u8/byte family uses
		// unsigned semantics, but MIR flattens every integer to the LLVM i64
		// width and registers u64 locals as i64, so the signedness is NOT
		// recoverable from the lowered value. Route through OpUDiv/OpUMod so
		// codegen emits `udiv`/`urem`. The signedness is read from the
		// DECLARED raw type of the operand variables (recorded when their KLet
		// was lowered), since MIR flattens u64 to i64 everywhere else. Without
		// this, i64.MIN's 2^63 magnitude (which carries the i64.MIN bit
		// pattern) signed-divides to garbage in i64-to-str / u64-to-str.
		if !isCmp && (op == OpDiv || op == OpMod) {
			unsigned := false
			for _, cid := range lr[:i] {
				if l.operandUnsigned(cid, 0) {
					unsigned = true
					break
				}
			}
			if unsigned {
				if op == OpDiv {
					op = OpUDiv
				} else {
					op = OpUMod
				}
			}
		}
		// Unsigned ordering comparisons: same declared-type routing as OpUDiv/
		// OpUMod above. `< <= > >=` on a u64/u32/u16/u8 local must emit ult/ule/
		// ugt/uge; the signed predicates misorder any operand above the sign bit
		// (u64.MAX.sqrt() binary-searched with slt and returned the MAX itself).
		if isCmp {
			var uop Op
			switch op {
			case OpLt:
				uop = OpULt
			case OpLe:
				uop = OpULe
			case OpGt:
				uop = OpUGt
			case OpGe:
				uop = OpUGe
			default:
				// OpEq/OpNe are sign-agnostic (same bit compare); leave alone.
			}
			if uop != 0 {
				for _, cid := range lr[:i] {
					if l.operandUnsigned(cid, 0) {
						op = uop
						break
					}
				}
			}
		}
		// Option/nil pattern matching (`it == nil`): the nil operand must lower
		// to the option's "none" discriminant (%option {tag=1, val=0}), never a
		// bare i64 0. Publish the *sibling* operand's actual type as a hint so
		// lowerNilLit emits the option constant; emitCmp then extracts the tag
		// from BOTH sides and compares tag==1 (the meaning of `== nil`). Without
		// the hint, nil stays i64 0, emitCmp checks tag==0, and the match INVERTS
		// (some(x) falls into the nil arm, nil falls into the default arm) — the
		// bug behind `a.at(0)` matching nil and `?i64 = nil` matching default.
		//
		// An index read that is a COMPARISON operand must be the documented
		// safe index read — `?elem`, bounds-checked, nil when out of range —
		// exactly like every other index read (docs 〈安全索引〉: 「索引讀取的
		// 結果恆為 ?T」).
		//
		// Why it needs its own hint: the safe-index branch in the KIndex case
		// below fires on the CONSUMER's type hint. A typed binding
		// (`v ?i64 = a[i]`), `?=` and `#{index-out=…}` all supply one; a
		// comparison does not (its own type is bool), so `a[i] == 5` used to
		// fall through to a bare `OpIndex` — an UNCHECKED read with no nil:
		//
		//     a []i64 = [5, 6, 7]; oob = 9
		//     if a[oob] != 5 { … }   ; read past the vec, garbage / SIGTRAP
		//
		// `s[0] == 'a'` (a documented idiom) was worse than unchecked: it read
		// the code point and then compared it against a string with no payload
		// extraction. Both are fixed by giving the read the `?elem` hint, which
		// makes emitCmp compare the PAYLOAD — the same reading `?T == 5` has.
		patternCmp := false
		if i == 2 && (op == OpEq || op == OpNe) {
			ln := l.pkg.Node(lr[0])
			rn := l.pkg.Node(lr[1])
			patternCmp = (ln != nil && ln.Kind == hir.KIndex && l.bareOptionVariant(rn)) ||
				(rn != nil && rn.Kind == hir.KIndex && l.bareOptionVariant(ln))
		}
		lowerOperand := func(cid int32) ValueID {
			saved := l.typeHint
			if isCmp {
				if optT := l.cmpIndexSafeHint(cid, patternCmp); optT != NoType {
					l.typeHint = optT
				}
			}
			v := l.lowerExpr(cid)
			l.typeHint = saved
			return v
		}
		var lv, rv ValueID
		if i == 2 && (op == OpEq || op == OpNe) {
			ln := l.pkg.Node(lr[0])
			rn := l.pkg.Node(lr[1])
			// A container element matched against a bare option variant
			// (`x: { ok -> ... }` over `x <- a`): the element is always present,
			// so the presence test is a constant — the same answer the
			// provably-in-bounds subscript form `a[i]: { ok -> ... }` gives.
			// See elemplace.go (placePresenceConst).
			if pv := l.placePresenceConst(ln, rn, op); pv != NoVal {
				return pv
			}
			if ln != nil && rn != nil {
				// A bare option-variant operand (`nil`, `err`, `ok`, `some`)
				// carries no type of its own; seed l.typeHint with its sibling's
				// ?T type so the variant lowers to the correct discriminant.
				switch {
				case l.bareOptionVariant(ln) && !l.bareOptionVariant(rn):
					rv = lowerOperand(lr[1])
					saved := l.typeHint
					l.typeHint = l.valueTypeOf(rv)
					lv = lowerOperand(lr[0])
					l.typeHint = saved
				case l.bareOptionVariant(rn) && !l.bareOptionVariant(ln):
					lv = lowerOperand(lr[0])
					saved := l.typeHint
					l.typeHint = l.valueTypeOf(lv)
					rv = lowerOperand(lr[1])
					l.typeHint = saved
				default:
					// Bare user-enum variant (`m: { read -> ... }`): the variant
					// carries no receiver and no type, so resolve it from the
					// sibling's enum type. Must be tried BEFORE lowering the bare
					// operand, which would otherwise emit an unresolved `void` const.
					if ev, ok := l.lowerBareEnumVariant(ln, rn); ok {
						rv = lowerOperand(lr[1])
						lv = ev
						break
					}
					if ev, ok := l.lowerBareEnumVariant(rn, ln); ok {
						lv = lowerOperand(lr[0])
						rv = ev
						break
					}
					lv = lowerOperand(lr[0])
					rv = lowerOperand(lr[1])
				}
			} else {
				lv = lowerOperand(lr[0])
				rv = lowerOperand(lr[1])
			}
		} else {
			lv = lowerOperand(lr[0])
			rv = lowerOperand(lr[1])
		}
		// ARITHMETIC on an option-typed operand must use the PAYLOAD. `?=` is
		// desugared by the parser into a plain assignment from the option
		// value, so `size ?= fstat-size(.fd)` leaves `size` typed `?T` and
		// `size - total` would otherwise hand the whole `%option` struct to
		// `sub` (EmitLLVM: "cannot coerce arg from %option to i64",
		// tests/open-read.no). Moving into the element type lowers to an
		// `extractvalue` of the payload field. Comparisons are left alone:
		// `x == err` / `x == nil` are TAG comparisons handled above.
		unwrapped := false
		if !isCmp {
			nlv := l.unwrapOptionOperand(lv)
			nrv := l.unwrapOptionOperand(rv)
			unwrapped = nlv != lv || nrv != rv
			lv, rv = nlv, nrv
		}
		// Arithmetic on a single-character string literal (`"A" + 1`) is BYTE
		// arithmetic, not string concatenation: legacy's isStringExpr rejects
		// one-rune string literals, so `"A"` folds to 65 and the result is 66.
		// Without this the literal stayed a %str-long, the infix fell through to
		// `add i64 <str>, 1`, and LLVM verification rejected the module
		// (tests/str-ops.no). Comparisons are left alone — `s == "A"` is a
		// string compare, handled by the OpStrEq path below.
		// Determine str-ness of each operand BEFORE any byte folding below.
		rawOf := func(v ValueID) string {
			t := l.valueTypeOf(v)
			if t == l.voidType || t == NoType {
				return ""
			}
			if ty := l.mod.Type(t); ty != nil {
				return ty.Raw
			}
			return ""
		}
		lStr := rawOf(lv) == "str"
		rStr := rawOf(rv) == "str"
		// Nolang quoting: `'...'` is a StringLiteral, `"..."` is a CharLiteral
		// (already a byte-valued i64 here). A ONE-character StringLiteral paired
		// with an INTEGER/CHAR operand is BYTE arithmetic, not concatenation:
		// `'A' + 1` is 66 (tests/str-ops.no). Legacy's isStringExpr gates
		// this on the sibling NOT being a string, so `'a' + 'b'` stays "ab".
		// It applies to `+`/`-` only — for `*` a string literal is always a
		// string (`'x' * 5` is repeat -> "xxxxx"), never a byte.
		//
		// "Integer/char operand" is narrower than "not a string" and has to
		// stay that way: a bool sibling used to fold too, so `'x' - flag`
		// computed 120 - 1 = 119 instead of concatenating to "xtrue". Only
		// operands that can mean a byte value keep the fold.
		//
		// A `char` LITERAL sibling is the one exception: when both operands
		// are literals the `'...'` operand stays a STRING, so `'x' - "a"` is
		// the concatenation "xa" (the char is UTF-8 encoded by the materialize
		// step below). The exception is deliberately narrow — it must be the
		// `"..."` literal NODE, not merely a char-typed VALUE — because the
		// byte fold is what makes the digit-to-value idiom work: with a char
		// VARIABLE sibling, `c - '0'` is the digit value 5, and `c - '0'`
		// concatenating into "50" would be a silent corruption. Byte folding
		// therefore still applies to `'A' + 1` (66), `c - '0'` (5) and
		// `'x' - c` (23), and `"z" - "a"` stays char-minus-char (25) because
		// NEITHER operand is a StringLiteral, so no fold is ever attempted.
		charLitSibling := func(i int) bool {
			sn := l.pkg.Node(lr[i])
			return sn != nil && sn.Kind == hir.KCharLit
		}
		// The byte fold above is only sound when the OTHER operand can actually
		// take part in byte arithmetic. `'A' + 1` is 66 and `c - '0'` is the
		// digit value 5 — those siblings are integer/char-valued. A bool,
		// float, struct, map or slice sibling has no byte meaning at all:
		// `'x' - flag` folded `'x'` to 120 and answered 119, a number that
		// silently replaced the intended concatenation "xtrue". `'...'` is a
		// STRING literal, so when the sibling is not byte-arith the literal
		// stays a str and the infix is concatenation.
		// isIntegerMIRType is unusable as the predicate here: it reports true
		// for "bool", which is exactly the case this has to exclude.
		byteArithOperand := func(v ValueID) bool {
			t := l.valueTypeOf(v)
			if t == l.voidType || t == NoType {
				return false
			}
			ty := l.mod.Type(t)
			if ty == nil {
				return false
			}
			return ty.Kind == KindInt || ty.Kind == KindChar
		}
		srcOp := l.pkg.Str(n.S)
		if !isCmp && (srcOp == "+" || srcOp == "-") {
			if sn := l.pkg.Node(lr[0]); sn != nil && sn.Kind == hir.KStrLit && !rStr && !charLitSibling(1) && byteArithOperand(rv) {
				if b, ok := singleCharStrByte(l.pkg.Str(sn.S)); ok {
					lv = l.b.EmitInt(OpConst, l.b.Type("i64"), b, "")
					lStr = false
				}
			}
			if sn := l.pkg.Node(lr[1]); sn != nil && sn.Kind == hir.KStrLit && !lStr && !charLitSibling(0) && byteArithOperand(lv) {
				if b, ok := singleCharStrByte(l.pkg.Str(sn.S)); ok {
					rv = l.b.EmitInt(OpConst, l.b.Type("i64"), b, "")
					rStr = false
				}
			}
		}
		// ORDERING comparison against a ONE-character string literal is a CHAR
		// comparison (`'e' >= 'a'`, `'e' >= "a"`, `['a'..'m')`): fold the literal
		// to its code point so both sides are integers. nolang has no
		// lexicographic string comparison — without this the operands stayed
		// %str-long, fell into the @str_eq path in codegen, and EVERY ordering
		// comparison returned false (only `==` was ever meaningful).
		// The checker (checker.ValidateStrOrdering) rejects the multi-character
		// case at compile time, so a %str-long operand surviving here is a bug
		// (codegen fails loudly rather than answering `false`).
		// Equality is deliberately excluded: `s == 'A'` / `'ab' == 'ab'` are real
		// string comparisons and must stay in the @str_eq path.
		if isCmp && (srcOp == "<" || srcOp == "<=" || srcOp == ">" || srcOp == ">=") {
			if sn := l.pkg.Node(lr[0]); sn != nil && sn.Kind == hir.KStrLit {
				if b, ok := singleCharStrByte(l.pkg.Str(sn.S)); ok {
					lv = l.b.EmitInt(OpConst, l.b.Type("i64"), b, "")
					lStr = false
				}
			}
			if sn := l.pkg.Node(lr[1]); sn != nil && sn.Kind == hir.KStrLit {
				if b, ok := singleCharStrByte(l.pkg.Str(sn.S)); ok {
					rv = l.b.EmitInt(OpConst, l.b.Type("i64"), b, "")
					rStr = false
				}
			}
		}
		// `str <op> char` (`hi - "B"`) is concatenation with the character
		// rendered as a ONE-character string, not as its decimal code — legacy
		// uses byteToSingleCharStr here. Materialize the character as a str
		// constant so emitArith sees two %str-long operands and never falls
		// into emitIntToStr (which would print "hello66" instead of "helloB").
		if !isCmp && (srcOp == "+" || srcOp == "-" || srcOp == "*") {
			if lStr && !rStr {
				if sn := l.pkg.Node(lr[1]); sn != nil && sn.Kind == hir.KCharLit {
					if cp, ok := charLitCode(l.pkg.Str(sn.S)); ok {
						rv = l.b.EmitStr(OpConst, l.b.Type("str"), string(rune(cp)), "")
						rStr = true
					}
				}
			}
			if rStr && !lStr {
				if sn := l.pkg.Node(lr[0]); sn != nil && sn.Kind == hir.KCharLit {
					if cp, ok := charLitCode(l.pkg.Str(sn.S)); ok {
						lv = l.b.EmitStr(OpConst, l.b.Type("str"), string(rune(cp)), "")
						lStr = true
					}
				}
			}
		}
		resTyp := l.typeOfNode(n)
		if isCmp {
			resTyp = l.b.Type("bool")
		} else if unwrapped {
			// Both operands were option payloads (see unwrapOptionOperand):
			// the node's declared type is still the `?T` the operand carried,
			// but ordinary arithmetic on unwrapped payloads computes a plain
			// `T`. Division/remainder are the exception when the surrounding
			// target is an option: they must keep `?T` so the zero-divisor guard
			// below can publish tag=err instead of losing the option in a later
			// implicit wrap.
			if lt := l.valueTypeOf(lv); lt != l.voidType && lt != NoType {
				resTyp = lt
			}
		}
		if !isCmp && (srcOp == "/" || srcOp == "%") && l.typeHint != NoType && l.typeHint != l.voidType {
			if ht := l.mod.Type(l.typeHint); ht != nil && (ht.Kind == KindOption || ty.IsOptionRaw(ht.Raw)) {
				if l.isNumericValue(lv) && l.isNumericValue(rv) {
					resTyp = l.typeHint
				}
			}
		}
		// Same promotion for `+ - *` and `<<`, so that an assignment whose
		// target is an OPTION (`a ?i64 = m + 1`) keeps `?T` on the arithmetic
		// itself. codegen then takes the wrapResult path and can publish
		// tag=err on signed overflow instead of silently wrapping around.
		// A non-option target is deliberately NOT promoted: plain arithmetic
		// must stay a plain add/sub/mul, or every expression in the corpus
		// would become an option and std would fall over.
		if !isCmp && (srcOp == "+" || srcOp == "-" || srcOp == "*" || srcOp == "<<") && l.typeHint != NoType && l.typeHint != l.voidType {
			if ht := l.mod.Type(l.typeHint); ht != nil && (ht.Kind == KindOption || ty.IsOptionRaw(ht.Raw)) {
				if l.isNumericValue(lv) && l.isNumericValue(rv) {
					resTyp = l.typeHint
				}
			}
		}
		// Rust-style float promotion: f32 op f64 (EITHER order) computes in f64.
		// typeOfNode derives an infix's type from its LEFT child, so without
		// this an `f32 + f64` would truncate the f64 operand to binary32 and
		// silently lose precision. f32 op f32 keeps its f32 result type and is
		// lowered to LLVM `fadd float`. Option-wrapped results are left alone:
		// emitArith takes the payload width from the destination's declared
		// option element, and widening the result node would only desync the
		// two.
		if !isCmp {
			if rt := l.mod.Type(resTyp); rt == nil || rt.Kind != KindOption {
				lt, rt := l.mod.Type(l.valueTypeOf(lv)), l.mod.Type(l.valueTypeOf(rv))
				if lt != nil && rt != nil && lt.Kind == KindFloat && rt.Kind == KindFloat {
					if floatLLVMType(lt.Raw) != floatLLVMType(rt.Raw) {
						resTyp = l.b.Type("f64")
					} else if ht := l.mod.Type(l.typeHint); ht != nil && ht.Kind == KindFloat {
						// Both operands already share one width, so use the
						// assignment target's float width. Without this,
						// `j f32 = 1.0 / 0.0` materialises both literals as
						// f32 but leaves the infix result f64 (typeOfNode
						// reads only structural hints), storing a double bit
						// pattern into the f32 slot and corrupting to-str.
						resTyp = l.typeHint
					}
				}
			}
		}
		if !isCmp && (resTyp == l.voidType || resTyp == NoType) {
			// Arithmetic result type unknown here (e.g. an operand is a
			// module-level global whose KIdent type resolves to void, or a
			// char-code expression `c + 1`). Derive it from the lowered operand
			// value types so we never emit an illegal `add void` / `sub void`.
			// Skip str operands — `str + str` is handled just below, and
			// `str + int` must not be forced to a str result type.
			if lt := l.valueTypeOf(lv); lt != l.voidType && lt != NoType && l.valueRaw(lv) != "str" {
				resTyp = lt
			} else if rt := l.valueTypeOf(rv); rt != l.voidType && rt != NoType && l.valueRaw(rv) != "str" {
				resTyp = rt
			}
		}
		// String concatenation (`a - b` / `a + b` with a str operand) yields a
		// str, never void or a scalar. Without this the infix result value is
		// typed i64 and emitArith emits an illegal `sub i64 %str-long, ...`
		// (tests/str-ops.no: `hi - "B"`).
		//
		// A single str operand is enough: mixed `str + int` promotes the int to
		// a decimal string (emitArith does exactly that), and `str * int` is
		// string repeat, not multiplication — both need the str result type.
		// Only `+`, `-` (concat) and `*` (repeat) are string operators; for
		// every other op a str operand is a type error and we keep the old
		// behaviour rather than silently turning it into a concat.
		if !isCmp && (srcOp == "+" || srcOp == "-" || srcOp == "*") && (lStr || rStr) {
			resTyp = l.b.Type("str")
		}
		// A `+`/`-` where NEITHER operand is a string after the folding above is
		// byte/int arithmetic even when the checker inferred `str` from the
		// literal (`'A' + 1` -> inferred str, but legacy yields the int 66).
		// Without this the result stays a str and emitArith concatenates the
		// decimal forms — "651" instead of 66.
		if !isCmp && (srcOp == "+" || srcOp == "-") && !lStr && !rStr {
			if ty := l.mod.Type(resTyp); ty != nil && ty.Raw == "str" {
				resTyp = l.b.Type("i64")
			}
		}
		// `str - X` / `str + X` must render X as a string. codegen natively
		// renders integers (decimal) and chars (UTF-8) and widens a `txt`
		// operand, so those keep the direct path. Everything else — bool,
		// f64, struct, map, slice, array — has no native rendering and used
		// to reach @str_concat as a raw value, which LLVM rejects outright:
		//   `'b=' - flag`  -> call @str_concat(%str-long, i1)     (bool)
		//   `'f=' - ratio` -> call @str_concat(%str-long, double) (f64)
		//   `'p=' - pt`    -> call @str_concat(%str-long, %point) (struct)
		// Stringify them through the language's `to-str` auto-execution — the
		// same choke point print uses — so the concatenation form agrees with
		// `flag.to-str()` / `pt.to-str()`. `*` is deliberately excluded: `s * n`
		// is string repeat, and its count must stay an integer.
		// Gate on a genuine concatenation (at least one operand is a string):
		// plain `f + g` float / `pt - pt` arithmetic must never stringify.
		if !isCmp && (srcOp == "+" || srcOp == "-") && (lStr || rStr) {
			lv = l.concatOperandToStr(lv, lStr)
			rv = l.concatOperandToStr(rv, rStr)
		}
		// String equality/inequality cannot be a direct `icmp` (str is a struct),
		// so route it through the runtime @str_eq helper via OpStrEq. `!=` negates
		// the equality result with a boolean icmp.
		if (op == OpEq || op == OpNe) && l.valueRaw(lv) == "str" {
			eq := l.b.Emit(OpStrEq, l.b.Type("bool"), []ValueID{lv, rv}, "")
			if op == OpEq {
				return eq
			}
			// `!=` is the negation of ==. OpNe(eq, false) would be
			// `eq != false` which is just `eq` — not a negation.
			// Use OpNot (xor with 1) to correctly invert the result.
			return l.b.Emit(OpNot, l.b.Type("bool"), []ValueID{eq}, "")
		}
		// An arithmetic/bitwise op whose DECLARED result type is a narrow int
		// but whose operands lowered to a WIDER value must keep the wider type.
		// `padded[i] << 24` (a byte element, promoted to i64 by the KIndex read
		// above) would otherwise truncate straight back to one byte — 0x61 << 24
		// becomes 0, and `(a<<24)|(b<<16)|c` collapses to just `c` — which
		// silently corrupted std/crypto/sha1's message schedule and digest.
		// Legacy behaves the same way: it computes in the operand's register
		// width, so a byte VARIABLE (`b byte = 255; b << 4` -> 240) still wraps
		// at 8 bits while a byte read out of a buffer yields the full value.
		// Only widen when an operand really IS wider; never narrow a result.
		//
		// (2026-11-03) LIMITED to shifts and bitwise ops (`<< >> & | ^`).
		// Additive arithmetic (`+ - * / %`) must keep the LEFT operand's
		// declared type — that IS the language rule (`byte + i64` yields byte
		// semantics: the i64-domain sum is range-checked by emitArith and
		// becomes err, or wraps under #{overflow=wrap}). Widening `byte + 1`
		// to ?i64 silently defeated that check: the sum stayed in the i64
		// domain (never "overflows") and the payload truncation wrapped
		// 256 -> 0 without any err. The shift/bitwise widening stays because
		// those compose wide values from narrow elements by design (sha1's
		// `(b & 127) << m` accumulation, hpack decode-int) where a narrow
		// result is simply wrong, not a language-level overflow.
		if !isCmp && (srcOp == "<<" || srcOp == ">>" || srcOp == "&" || srcOp == "|" || srcOp == "^") {
			if rt := l.mod.Type(resTyp); rt != nil {
				// The narrow spelling can also arrive WRAPPED in an option: a
				// sub-expression whose left operand is a `?byte` (e.g.
				// `(b & 127) << m` with `b = s.byte(i)`) inherits `?byte` from
				// typeOfNode's KInfix rule (type = left operand's type), so the
				// declared result is `?byte` while the lowered operands are
				// already i64. Without unwrapping the option here the widening
				// below never fired and the shift wrapped at 8 bits:
				// `98 << 7` became 0, silently swallowing every accumulation
				// (`val + ((b & 127) << m)`) — std/net/hpack's decode-int
				// returned 144 instead of 400.
				narrow := ""
				wrapped := false
				switch rt.Raw {
				case "byte", "u8", "i8":
					narrow = rt.Raw
				}
				if rt.Kind == KindOption {
					if e := optionElemRaw(rt); e == "byte" || e == "u8" || e == "i8" {
						narrow = e
						wrapped = true
					}
				}
				if narrow != "" {
					for _, side := range [...]ValueID{lv, rv} {
						if side == NoVal {
							continue
						}
						st := l.valueTypeOf(side)
						if st == l.voidType || st == NoType {
							continue
						}
						if stt := l.mod.Type(st); stt != nil && stt.Kind == KindInt && stt.Raw != "byte" && stt.Raw != "u8" && stt.Raw != "i8" {
							// Keep the option wrapper: codegen's wrapResult path needs
							// it to publish tag=err on checked overflow.
							if wrapped {
								resTyp = l.b.Type("?" + stt.Raw)
							} else {
								resTyp = st
							}
							break
						}
					}
				}
			}
		}
		// The 128-bit sibling of the rule above: a 128-bit OPERAND makes the
		// result 128-bit, whatever the node's inferred type says. typeOfNode
		// takes an infix's type from its LEFT operand (see its KInfix case), so
		// `0 - d` with an i128 `d` infers i64 while `d - 100` correctly infers
		// i128 — the asymmetry is the whole bug. With an i64 result both
		// operands are `trunc`-ed to 64 bits and the answer is silently wrong
		// for any value that does not fit (`r = 0 - d` printed
		// 18446744073709551609 instead of -7; the same shape in std's
		// `int.to-str__i128` writes `d = 0 - d`). Only widen; never narrow, so
		// every existing 64-bit and narrower path is untouched.
		if !isCmp && isArithOrBitwiseOp(op) {
			if rt := l.mod.Type(resTyp); rt != nil {
				// The guard must look THROUGH an option wrapper. Comparing
				// rt.Raw against "i128" made `?i128` (the declared result of
				// int.div / int.mod for a 128-bit receiver) look like "not yet
				// 128-bit", so it was overwritten by the bare operand type: the
				// division lost its option, codegen took the plain (non
				// wrapResult) path, and a zero divisor silently produced 0 with
				// a runtime notice instead of tag=err. Widening now KEEPS the
				// wrapper.
				optional := rt.Kind == KindOption
				payload := rt.Raw
				if optional {
					if t := ty.Parse(rt.Raw); t != nil && t.Kind == ty.Option {
						payload = t.ElemRaw()
					}
				}
				if payload != "i128" && payload != "u128" {
					for _, side := range [...]ValueID{lv, rv} {
						if side == NoVal {
							continue
						}
						st := l.valueTypeOf(side)
						if st == l.voidType || st == NoType {
							continue
						}
						if stt := l.mod.Type(st); stt != nil && (stt.Raw == "i128" || stt.Raw == "u128") {
							if optional {
								resTyp = l.b.Type("?" + stt.Raw)
							} else {
								resTyp = st
							}
							break
						}
					}
				}
			}
		}
		// POST-LOWERING unsigned routing. The two passes above can only see the
		// DECLARED spelling of a bare identifier (l.localTypes), so a u64 that
		// arrived as a parameter, a struct field, a map value or a cross-module
		// binding was still divided and ordered SIGNED. The operands are lowered
		// now, so their provenance is authoritative: if either side's SOURCE type
		// is unsigned, the operation is unsigned. This is what makes
		// `u64.MAX / 2` correct for a parameter instead of only for a local.
		if l.sourceUnsigned(lv) || l.sourceUnsigned(rv) {
			switch op {
			case OpDiv:
				op = OpUDiv
			case OpMod:
				op = OpUMod
			case OpLt:
				op = OpULt
			case OpLe:
				op = OpULe
			case OpGt:
				op = OpUGt
			case OpGe:
				op = OpUGe
			}
		}
		// A bare option-variant keyword matched against a PLAIN (non-option)
		// subject never matches — verified by `i: { ok -> …; err -> …; nil -> …;
		// -> default }` on a plain i64/str, which always takes `default`. The
		// keyword lowers to a zero constant of the SUBJECT's type (see the
		// plainVariantPattern marking at the bare-variant lowering site); for
		// an aggregate subject that constant is a struct, so emitting the
		// comparison would produce illegal `icmp eq %struct` IR. Fold to a bool
		// constant instead: `==` is false, `!=` is true.
		if (op == OpEq || op == OpNe) && (l.plainVariantPattern[lv] || l.plainVariantPattern[rv]) {
			fold := int64(0)
			if op == OpNe {
				fold = 1
			}
			return l.b.EmitInt(OpConst, l.b.Type("bool"), fold, "")
		}
		v := l.b.Emit(op, resTyp, []ValueID{lv, rv}, "")
		// A `==` / `!=` against a BARE option-variant keyword is a variant TEST,
		// not a value comparison: the keyword side carries a zero payload (or
		// none at all), so a structural comparison would answer `false` for
		// every arm of every match on a ?T. See Inst.TagOnly.
		if (op == OpEq || op == OpNe) && v != NoVal && (l.bareVariant[lv] || l.bareVariant[rv]) {
			l.b.Mod.Insts[len(l.b.Mod.Insts)-1].TagOnly = true
		}
		// Carry the statement/function-level `#{overflow=...}` annotation onto
		// the arithmetic instruction so codegen's option-wrapping path skips the
		// runtime overflow check (the annotation chooses wrap/clamp/... instead).
		if l.stmtOvfAnnotated && isArithOrBitwiseOp(op) && v != NoVal {
			last := &l.b.Mod.Insts[len(l.b.Mod.Insts)-1]
			last.OvfAnnotated = true
			last.OvfMode = l.stmtOvfMode
		}
		return v
	case hir.KCall:
		return l.lowerCall(n)
	case hir.KRun:
		return l.lowerAsyncRun(n)
	case hir.KAwait:
		return l.lowerAsyncAwait(n)
	case hir.KDot:
		// Enum variant reference (`code.io`, `code.not-found`): the receiver is
		// an enum type and the field is a variant name. Lower to the variant's
		// i64 discriminant constant instead of a field read (which would be a
		// void op on an enum type and produce `icmp eq void undef, undef`).
		var recvID int32
		for _, c := range l.pkg.Children(id) {
			recvID = c
			break
		}
		if recvID != hir.NoID {
			// Imported enum types may be module-qualified after merging
			// (`value.affinity`), while enumVariants retains the bare type
			// key (`affinity`). Resolve the whole dotted receiver rather than
			// requiring a direct identifier. A lexical binding still shadows
			// the type namespace, so `obj.affinity.x` remains a field chain
			// when `obj` is a real local or global.
			recvName := l.dotExprAsString(recvID)
			if recvName != "" && l.isEnumTypeName(recvName) {
				baseName := strings.SplitN(recvName, ".", 2)[0]
				_, localBound := l.locals[baseName]
				if !localBound && !l.globalVisible(baseName) {
					fieldName := l.pkg.Str(n.S)
					if v, ok := l.enumVariantValueOf(recvName, fieldName); ok {
						return l.b.EmitInt(OpConst, l.b.Type("i64"), v, "")
					}
				}
			}
		}
		// Standalone field/property access `recv.field` (NOT a method call — a
		// method call has the KDot as the KCall's `fn` slot and is handled in
		// lowerCall). Lowers to OpGetField with the field name carried in Str.
		return l.lowerDotRead(n)
	case hir.KIf:
		// A `match`/`if` used as an expression value (`r = subject: { arms }`)
		// is lowered by the enclosing `let`/`assign` via the exprSink capture
		// mechanism: lowerIf stores each arm's result into l.exprSink and the
		// binding aliases that slot. When capture is active, run the if as a
		// statement and return the shared slot so nested arms (match guards)
		// converge correctly. When NOT capturing (ordinary use of `if` in
		// expression position) we keep the historical "unsupported" behaviour.
		if l.exprCapture && l.exprSink != NoVal {
			l.lowerIf(n)
			return l.exprSink
		}
		l.unsupported(l.curFuncName(), "expr-ctrl", "control flow used as expression value")
		return NoVal
	case hir.KTypeMatch:
		// Type-match over a union is static single-dispatch: the matched value's
		// concrete type is known at MIR time (after union monomorphization), so
		// only the matching arm is lowered — see lowerTypeMatch.
		return l.lowerTypeMatch(n)
	case hir.KFor:
		l.unsupported(l.curFuncName(), "expr-ctrl", "control flow used as expression value")
		return NoVal
	default:
		l.unsupported(l.curFuncName(), hir.KindNames[n.Kind], "expression kind not lowered yet")
		return NoVal
	}
}

// lowerRegexLit lowers a `/pattern/flags` regex literal.
//
// The legacy backend desugars this at CODEGEN time, rewriting the AST node into
// a `regexp-compile('pattern')` call (build/llvm/expr.go). MIR has no codegen-
// stage AST — lowering is the last point where the shape exists — so the
// desugaring has to happen here. Without it the literal produced no value at
// all: the enclosing `let re2 = /hello/gi` never bound a local, and every later
// use of `re2` surfaced as "unresolved identifier" / "unresolved format field"
// (which reads like an interpolation bug but is really a missing literal).
//
// Flags are carried on the node (n.S2) but the regexp engine does not consume
// them yet — legacy drops them the same way, so we stay byte-compatible.
func (l *lowerer) lowerRegexLit(n *hir.Node) ValueID {
	pat := l.pkg.Str(n.S)
	reT := l.b.Type("regexp")
	// std functions register under their bare name; fall back to the
	// module-qualified spelling in case only that one was loaded.
	callee := "regexp-compile"
	if _, ok := l.funcNames[callee]; !ok {
		if _, ok2 := l.funcNames["regexp."+callee]; ok2 {
			callee = "regexp." + callee
		}
	}
	l.enqueueCallee(callee)
	argV := l.b.EmitStr(OpConst, l.b.Type("str"), pat, "")
	if dsts := l.b.EmitCallMulti([]TypeID{reT}, []ValueID{argV}, callee); len(dsts) > 0 {
		return dsts[0]
	}
	l.unsupported(l.curFuncName(), "regex", "regexp-compile produced no result")
	return l.b.Emit(OpConst, reT, nil, "")
}

// lowerCharLit lowers a character literal `'a'` to a `char` (i32) constant
// holding its Unicode code point. Nolang char is a single Unicode scalar value
// stored as i32 (matching KindChar -> i32 in codegen); a code point needs only
// 21 bits, so i32 is exact.
func (l *lowerer) lowerCharLit(n *hir.Node) ValueID {
	s := strings.Trim(l.pkg.Str(n.S), "'")
	var cp int64
	for _, r := range s {
		cp = int64(r)
		break
	}
	return l.b.EmitInt(OpConst, l.b.Type("char"), cp, "")
}

// lowerNilLit lowers `nil` to a zero constant of the inferred (option) type. The
// type is usually absent on the node itself; when present (e.g. a typed `?T`
// context) it is used so later field/use analysis has a concrete type to work
// with. v1 emits a zero value; option-layout codegen falls back to legacy.
func (l *lowerer) lowerNilLit(n *hir.Node) ValueID {
	t := l.typeOfNode(n)
	if t == NoType || t == l.voidType {
		t = l.b.Type("i64")
	}
	// nolang `nil` assigned to an option-typed binding (`val = nil`, val : ?T,
	// or `return nil` from an ?T function) is the option's "none" discriminant.
	// Emit it as an %option constant so the later move/store is type-correct: a
	// bare i64 would be misread as the tag field by the %option load/store
	// codegen, turning none into some(0). Only switch when the surrounding
	// context is an option type, so non-option `nil` (e.g. for %err_error) keeps
	// its own representation.
	if ht := l.typeHint; ht != NoType && ht != l.voidType {
		if tt := l.mod.Type(ht); tt != nil {
			if tt.Kind == KindOption {
				t = ht
			} else if tt.Kind == KindStr {
				// nolang `nil` compared against / assigned to a plain `str`
				// means the null/empty string. Emit an empty %str-long so the
				// later @str_eq (or move/store) is type-correct AND semantically
				// right (a null str equals the empty string). Without this,
				// `r == nil` where r : str lowers `nil` to a bare i64 0 and
				// emitStrEq emits an illegal `@str_eq(%str-long, i64)`
				// (tests/mem-safety/ffi-str-return.no: `r == nil`).
				return l.b.EmitStr(OpConst, l.b.Type("str"), "", "")
			}
		}
	}
	// An option-typed `nil` is the DISCRIMINANT PATTERN "none" (codegen's
	// emitConst turns an option-typed OpConst into tag=1 + zeroed payload).
	// Record it as a bare variant so an enclosing `==` / `!=` compares tags
	// only — see lowerer.bareVariant and Inst.TagOnly. Without it
	// `o == nil` (and every `nil ->` match arm) would compare the subject's
	// real payload against this zeroed one and answer `false` for a genuine nil.
	v := l.b.EmitInt(OpConst, t, 0, "")
	if tt := l.mod.Type(t); tt != nil && tt.Kind == KindOption {
		l.bareVariant[v] = true
		return v
	}
	// 非 option 上下文里的 `nil` 是**模式**，不是值：主语是聚合型别
	// （vec / struct / enum / chan / actor）时，这个 i64 零与主语比较会发出
	// 非法 IR —— `p []byte; p: { nil -> ... }` 实测就是
	// `icmp eq i64 %vec, i64` 直接 linking failed（`?[]byte` 本身是好的，
	// 坏的是「把非 option 主语当 option 匹配」）。标记成 plainVariantPattern，
	// 外层 == / != 折叠成常量（false / true）。
	//
	// 语义依据：ok / err 走同一族折叠（见 lowerIdent 的 plainPattern 段），
	// `tests/match.no` 的 `n: { err -> …; -> '' }`（n i64）与 `tests/fmt.no`
	// 的 `fixed: { ok -> …; -> … }`（[3]u16）都把「裸变体关键字对普通值永不
	// 匹配」钉住了。这里让 nil 与它们同口径 —— 之前只有 nil 漏了这步，
	// 于是同一段语义在聚合主语上变成编译失败。回归：tests/match-nil-arm-plain-subject.no
	if ht := l.typeHint; ht != NoType && ht != l.voidType {
		if h := l.mod.Type(ht); h != nil && !nilCompareScalarKind(h.Kind) {
			l.plainVariantPattern[v] = true
		}
	}
	return v
}

// nilCompareScalarKind reports whether a `nil` pattern compared against a value
// of kind k can be lowered as an ordinary scalar comparison. Scalars keep the
// legacy behaviour (`x == nil` on a plain integer means `x == 0`); every
// aggregate kind must go through the plainVariantPattern fold instead, because
// `icmp eq <aggregate>, i64` is illegal IR. `str` is excluded too: lowerNilLit
// returns an empty %str-long for it before reaching the fold.
func nilCompareScalarKind(k TypeKind) bool {
	switch k {
	case KindInt, KindFloat, KindBool, KindChar, KindPtr, KindVoid, KindUnknown:
		return true
	}
	return false
}

// canonStructRaw resolves a possibly-unqualified struct type name to the exact
// key used by mod.StructFields. std structs are module-qualified there (e.g.
// `fs.file-opts`), so a bare `file-opts` must be canonicalized to the qualified
// key before it is used as a MIR type: codegen names the LLVM struct type from
// the StructFields key (`%` + sanitize(raw)), so a mismatch would make the
// struct's alloca reference a non-existent LLVM type.
func (l *lowerer) canonStructRaw(raw string) string {
	if raw == "" {
		return raw
	}
	if _, ok := l.mod.StructFields[raw]; ok {
		return raw
	}
	for k := range l.mod.StructFields {
		if strings.HasSuffix(k, "."+raw) {
			return k
		}
	}
	return raw
}

// paramRawTypesOfCallee returns the declared parameter type strings of a nolang
// function in declaration order. For a method, the first entry is the receiver
// (self) type — taken from the first KResult — so that lowerCallArgs' argOffset
// alignment stays correct (argv[0] is the receiver, argv[1+] are real args,
// paramRaws[0] is the receiver type, paramRaws[1+] are real param types).
// Returns nil when the callee has no HIR definition (builtins).
func (l *lowerer) paramRawTypesOfCallee(callee string) []string {
	if callee == "" {
		return nil
	}
	id, ok := l.funcNames[callee]
	if !ok {
		return nil
	}
	fnNode := l.pkg.Node(id)
	isMethod := fnNode != nil && fnNode.Has(hir.FlagMethod)
	var out []string
	// For a method, prepend self's type (from the first KResult) so that
	// paramRaws aligns with argv (which has the receiver at index 0).
	if isMethod {
		for _, c := range l.pkg.Children(id) {
			cn := l.pkg.Node(c)
			if cn == nil || cn.Kind != hir.KResult {
				continue
			}
			raw := ""
			if t := l.mod.Type(l.typeOfNode(cn)); t != nil {
				raw = t.Raw
			}
			out = append(out, raw)
			break // only the first KResult (self)
		}
	}
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KParam {
			continue
		}
		raw := ""
		if t := l.mod.Type(l.typeOfNode(cn)); t != nil {
			raw = t.Raw
		}
		out = append(out, raw)
	}
	return out
}

// paramNodesOfCallee returns the callee's real (non-receiver) KParam node IDs
// in declaration order. Parameter default values no longer exist, so these
// nodes carry no default expression; the list is used only to count declared
// parameters and to locate the trailing caller-location slot of a
// `#{track-caller}` callee (see lowerCallArgs). The returned order matches
// paramRawTypesOfCallee's entries *excluding* the prepended receiver (for
// methods the receiver is a KResult, not a KParam, so it is absent here by
// construction).
func (l *lowerer) paramNodesOfCallee(callee string) []int32 {
	if callee == "" {
		return nil
	}
	id, ok := l.funcNames[callee]
	if !ok {
		return nil
	}
	fnNode := l.pkg.Node(id)
	if fnNode == nil {
		return nil
	}
	var out []int32
	// Methods prepend the receiver (a KResult), not a KParam, so KParam
	// children already start at the first real parameter here.
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KParam {
			continue
		}
		out = append(out, c)
	}
	return out
}

// noteAnonymousStructLit records the struct type an anonymous `{...}` literal
// argument should take, derived from the callee's parameter type at that
// position. Only bare literals (empty n.S) and non-option parameter types are
// seeded: an option-typed parameter (`?T`) would additionally need wrapping,
// which is out of scope here and left to the existing promotion path.
func (l *lowerer) noteAnonymousStructLit(id int32, typeRaw string) {
	if id == hir.NoID || typeRaw == "" || ty.IsOptionRaw(typeRaw) {
		return
	}
	n := l.pkg.Node(id)
	if n == nil || n.Kind != hir.KStructLit || l.pkg.Str(n.S) != "" {
		return
	}
	raw := l.canonStructRaw(typeRaw)
	if raw == "" {
		return
	}
	if _, ok := l.mod.StructFields[raw]; !ok {
		// Not a known struct (e.g. a builtin like `txt`): leave it alone rather
		// than inventing a struct type codegen cannot lay out.
		return
	}
	if l.structLitTypes == nil {
		l.structLitTypes = map[int32]string{}
	}
	l.structLitTypes[id] = raw
}

// lowerStructLit lowers `T{ f: v, ... }` into a struct value: allocate the
// struct, then store each field initializer into it via OpSetField. The result
// value is the (addressable) struct slot, so later field reads GEP into it.
func (l *lowerer) lowerStructLit(n *hir.Node) ValueID {
	raw := l.pkg.Str(n.S)
	if raw == "" {
		// Anonymous `{...}` literal: the type is inferred from context. Use the
		// parameter type seeded by lowerCallArgs, canonicalized to the
		// StructFields key so codegen's LLVM struct type matches.
		if ov, ok := l.structLitTypes[n.Id]; ok {
			raw = l.canonStructRaw(ov)
		}
	}
	typ := l.b.Type(raw)
	res := l.b.Emit(OpStructLit, typ, nil, raw)
	given := make(map[string]bool, len(l.pkg.Children(n.Id)))
	for _, fID := range l.pkg.Children(n.Id) {
		fn := l.pkg.Node(fID)
		if fn == nil || fn.Kind != hir.KStructField {
			continue
		}
		fieldName := l.pkg.Str(fn.S)
		given[fieldName] = true
		var valID int32
		for _, c := range l.pkg.Children(fID) {
			valID = c
			break
		}
		// Publish the FIELD's declared type as the hint while lowering the
		// field's initializer. An array/slice literal takes its ELEMENT type
		// from the hint, so `data []byte` + `data: [1, 2, 3]` lowers to a
		// []byte with 1-byte elements instead of falling back to the integer
		// literal's own i64 — which emitSetField rejects as an element-stride
		// mismatch ("declared '[]byte' but the assigned value is '[]i64'",
		// tests/uninit-output.no). Only the literal's own lowering sees the
		// hint; the enclosing context is restored immediately after.
		savedHint := l.typeHint
		if fr := l.structFieldTypeRaw(raw, fieldName); fr != "" {
			l.typeHint = l.b.Type(fr)
		}
		vv := l.lowerExpr(valID)
		l.typeHint = savedHint
		if vv == NoVal {
			continue
		}
		// Store the field name in inst.Str (not inst.Sym) so emitSetField's
		// FieldIndex lookup matches the GETFIELD convention in lowerDotRead.
		// A borrowed-param slice RHS would SHARE the caller's buffer through the
		// bitwise store (bufio.reader.init's `r.buf = buf`): clone it first so
		// the field owns a buffer of this frame, only when the codegen would
		// actually move (an allowlist-cloned leaf does not need the extra copy).
		if l.mod.SetFieldConsumesRHS(res, fieldName) {
			vv = l.cloneIfBorrowedParamSlice(vv)
		}
		sid := l.b.EmitVoid(OpSetField, []ValueID{res, vv}, "")
		l.mod.Insts[sid].Str = fieldName
		// The field initializer is consumed by the constructor ONLY when the
		// codegen moves it: emitSetField deep-copies an owned leaf (`str`
		// always, a `%vec` leaf opted in by ownedVecLeafAllowed) and every
		// struct/pointer field, so for those the initializer still owns its
		// buffer and must be dropped. SetFieldConsumesRHS is the same predicate
		// the `obj.field = v` site uses, so the two cannot drift. The old
		// unconditional `true` leaked one buffer per literal field (measured
		// 32 B/iter for `inner { name: s }` over 600k iterations); the
		// container cases it was written for still keep their suppression.
		l.mod.Insts[sid].MovesArg = l.mod.SetFieldConsumesRHS(res, fieldName)
	}
	l.seedMissingOptionFields(res, raw, given)
	return res
}

// seedMissingOptionFields writes `nil` into every OPTION-typed field the
// literal did not mention.
//
// Why: OpStructLit zero-initialises the whole slot, and an option is
// `{ i8 tag, payload }` with tag 0 = ok/some, 1 = nil (see layout.go's
// optionTagOffset). All-zero therefore means some(zeroed payload) — NOT nil.
// For `?i64` that is a harmless-looking some(0); for `?actor[T]` it is
// some(handle 0), and handle 0 IS the root process, so a field nobody
// assigned reads back as a live handle pointing at main. Chained actors
// (`kid ?actor[link]`) then forward past the tail instead of stopping, which
// shows up as a phantom `actor deadlock: 0 -> 1 -> 257 -> 0`.
//
// The language's canonical zero value for an option is stated as `nil`
// (docs/docs/lang/code-style.md: the return path zero-fills untouched out
// params with `nil` for options) — the literal path was the one place that
// disagreed. This restores it, and it is exactly the instruction sequence a
// hand-written `kid: nil` produces (option-typed OpConst -> emitConst emits
// tag=1 + zeroed payload), so `x T{ f: nil }` and `x T{}` now agree.
//
// Residual (not covered here): a struct declared without a literal
// (`x T` with no initialiser) is zeroed by the PROLOGUE, not by OpStructLit,
// so its option fields still read some(zero). Same class of bug; fixing it
// needs the owned-slot zero-fill to know the field layout. Tracked in
// MEMORY-RISKS.md.
func (l *lowerer) seedMissingOptionFields(res ValueID, structRaw string, given map[string]bool) {
	key := l.mod.StructKeyOf(structRaw)
	if key == "" {
		return
	}
	for _, f := range l.mod.StructFields[key] {
		if given[f.Name] || !ty.IsOptionRaw(f.TypeRaw) {
			continue
		}
		t := l.b.Type(f.TypeRaw)
		if tt := l.mod.Type(t); tt == nil || tt.Kind != KindOption {
			continue
		}
		nv := l.b.EmitInt(OpConst, t, 0, "")
		sid := l.b.EmitVoid(OpSetField, []ValueID{res, nv}, "")
		l.mod.Insts[sid].Str = f.Name
	}
}

// structFieldTypeRaw returns the declared nolang type string of fieldName on
// the struct structRaw, or "" when the struct layout or the field is unknown.
// Modeled on the resolution lowerDotRead already uses: std structs are
// registered under their module-qualified raw name (e.g. `os.utsname`) while a
// literal only knows the bare name, so fall back to a suffix match.
func (l *lowerer) structFieldTypeRaw(structRaw, fieldName string) string {
	if structRaw == "" || fieldName == "" {
		return ""
	}
	fields, ok := l.mod.StructFields[structRaw]
	if !ok {
		for k := range l.mod.StructFields {
			if k == structRaw || strings.HasSuffix(k, "."+structRaw) {
				fields = l.mod.StructFields[k]
				ok = true
				break
			}
		}
	}
	if !ok {
		return ""
	}
	for i := range fields {
		if fields[i].Name == fieldName {
			return fields[i].TypeRaw
		}
	}
	return ""
}

// lowerMapLit lowers a map literal `{ k1:v1, k2:v2, ... }` into a series of
// calls: first `hashmap-<K>-<V>.init(self)`, then `hashmap-<K>-<V>.put(self,
// key, val, &is_new)` for each pair. This mirrors the legacy backend's
// generateLet MapType path (stmt.go ~9199). The map type is carried by the
// KMapLit node's Type field (e.g. [str]i64); it is resolved to the specialized
// hashmap struct name (hashmap-str-i64) for the callee.
func (l *lowerer) lowerMapLit(n *hir.Node) ValueID {
	mapRaw := l.pkg.Type(n.Type)
	if mapRaw == "" {
		mapRaw = l.pkg.InferredType(n.Id)
	}
	mt := l.mod.tyOf(mapRaw)
	if !mt.IsMap() {
		l.unsupported(l.curFuncName(), "map-lit", "cannot parse map type "+mapRaw)
		return NoVal
	}
	k, v := mt.Key.Raw(), mt.Elem.Raw()
	vSan := strings.ReplaceAll(v, "[]", "slice_")
	hmName := "hashmap-" + k + "-" + vSan
	hmT := l.b.Type(hmName)

	// Allocate the hashmap struct (OpStructLit zeroes it).
	res := l.b.Emit(OpStructLit, hmT, nil, hmName)

	// Call hashmap.init(self) — enqueue so the function is lowered.
	initCallee := hmName + ".init"
	l.enqueueCallee(initCallee)
	if _, ok := l.funcNames[initCallee]; ok {
		l.b.EmitVoid(OpCall, []ValueID{res}, initCallee)
	}

	// For each key:value pair, call hashmap.put(self, key, val, &is_new).
	// The put method has a bool result param (is-new); allocate a local for it.
	putCallee := hmName + ".put"
	l.enqueueCallee(putCallee)
	if _, ok := l.funcNames[putCallee]; !ok {
		return res
	}
	for _, pairID := range l.pkg.Children(n.Id) {
		pn := l.pkg.Node(pairID)
		if pn == nil || pn.Kind != hir.KMapPair {
			continue
		}
		pairChildren := l.pkg.Children(pairID)
		if len(pairChildren) < 2 {
			continue
		}
		keyV := l.lowerExpr(pairChildren[0])
		valV := l.lowerExpr(pairChildren[1])
		if keyV == NoVal || valV == NoVal {
			continue
		}
		// put(self, key, val, &is_new) — the bool result param is an out-param.
		isNewT := l.b.Type("bool")
		isNew := l.b.Emit(OpConst, isNewT, nil, "")
		l.b.EmitVoid(OpCall, []ValueID{res, keyV, valV, isNew}, putCallee)
	}
	return res
}

// mapIndexTypes reports whether an index base value is a MAP, and if so returns
// its map type text plus the key/value type texts (`[str]i64` -> "str", "i64").
//
// A map's index is a KEY, not a position: there is no out-of-bounds case, so
// `m[k]` is a get and `m[k] = v` is a put — neither needs the option
// unwrapping D9 demands for arr/vec/slice/str/txt (see
// docs/design/option-unified.md §12.2.1). This predicate is what keeps a map
// base out of the array paths in this file; without it `m['b'] = 2` fell into
// OpIndexStore's array GEP (the str key was used as an i64 index, producing
// invalid IR) and `m['a']` failed with "index dst slot (dst=N type=void)".
//
// An option-wrapped map (`?[K]V`) is unwrapped: `it['k']` inside a match arm
// binds the option itself, exactly like the container case in elemTypeOfType.
//
// TWO spellings denote the same map and both must be recognised:
//
//	"[str]i64"         — the source-level type, carried by a declared local
//	"hashmap-str-i64"  — the SPECIALISED struct, carried by a map literal
//	                     (lowerMapLit allocates OpStructLit with hmName) and
//	                     by anything copied out of one
//
// Only the first is spelled `[K]V`, so a KindMap-only check
// silently missed `m = {...}` bindings — the value is a struct, and the index
// then fell through to the array GEP path (str key used as an i64 index).
// For the second spelling valRaw is left empty (the value type is sanitised in
// the struct name and cannot be un-sanitised); callers recover it from the
// specialised method's own signature.
func (l *lowerer) mapIndexTypes(v ValueID) (mapRaw, keyRaw, valRaw string, ok bool) {
	if v <= NoVal {
		return "", "", "", false
	}
	mt := l.mod.Type(l.valueTypeOf(v))
	for mt != nil && mt.Kind == KindOption && mt.Elem != NoType {
		mt = l.mod.Type(mt.Elem)
	}
	if mt == nil {
		return "", "", "", false
	}
	if st := mt.T; st != nil && st.IsMap() {
		return mt.Raw, st.Key.Raw(), st.Elem.Raw(), true
	}
	if strings.HasPrefix(mt.Raw, "hashmap-") {
		if parts := strings.SplitN(mt.Raw, "-", 3); len(parts) == 3 {
			// The value type is SANITISED in the struct name (`[]str` ->
			// `slice_str`) and a nested map's own name contains '-', so the tail
			// is only a trustworthy type text when it is plainly one: no
			// "slice_", no '-', no option marker. Otherwise leave it empty and
			// let the caller read the type off the specialised callee.
			val := parts[2]
			if val != "" && !strings.Contains(val, "slice_") && !strings.Contains(val, "-") && !strings.Contains(val, "?") {
				return mt.Raw, parts[1], val, true
			}
			return mt.Raw, parts[1], "", true
		}
	}
	return "", "", "", false
}

// mapCalleeOutRaw returns the source-level type text of the first real result
// of a callee (`hashmap-str-i64.get` -> "?i64"). It is the authoritative answer
// for the option type a map read produces: the value type is a generic `v` in
// the template, and only the specialised callee's signature carries the
// substituted form. Reuses resultTypesOfCallee so the map path and the ordinary
// call path agree on which KResult is a return value (the first one is `self`
// for a method).
func (l *lowerer) mapCalleeOutRaw(callee string) string {
	rts := l.resultTypesOfCallee(callee)
	if len(rts) == 0 {
		return ""
	}
	if t := l.mod.Type(rts[0]); t != nil {
		return t.Raw
	}
	return ""
}

// mapMethodCallee returns the specialised callee `hashmap-<K>-<V>.<method>` for
// a map type and enqueues it for lowering, mirroring resolveMapMethod's naming
// (the value type is sanitised: `[]str` -> `slice_str`, so `[str][]str` is
// `hashmap-str-slice_str`). Returns "" when the specialised method does not
// exist (e.g. a map type whose std template was never instantiated).
func (l *lowerer) mapMethodCallee(mapRaw, method string) string {
	hm := mapRaw
	if !strings.HasPrefix(mapRaw, "hashmap-") {
		mt := l.mod.tyOf(mapRaw)
		if !mt.IsMap() {
			return ""
		}
		k, v := mt.Key.Raw(), mt.Elem.Raw()
		hm = "hashmap-" + k + "-" + strings.ReplaceAll(v, "[]", "slice_")
	}
	callee := hm + "." + method
	l.enqueueCallee(callee)
	if _, ok := l.funcNames[callee]; !ok {
		return ""
	}
	return callee
}

// lowerMapIndexRead lowers `m[k]` (read) to `hashmap-<K>-<V>.get(m, k, &out)`
// and returns the `?V` option value it writes. `get` already has exactly the
// semantics the read side promises: nil when the key is absent, ok(v)
// otherwise. The option type is derived from the map's VALUE type, not from the
// binding site's type hint — a map read is always `?V`, whatever context it
// appears in (same rule as an array read's `?elem`).
func (l *lowerer) lowerMapIndexRead(arrV, keyV ValueID, mapRaw string) ValueID {
	callee := l.mapMethodCallee(mapRaw, "get")
	if callee == "" {
		l.unsupported(l.curFuncName(), "map-index", "no specialised map method for "+mapRaw+".get")
		return NoVal
	}
	// The option type comes from the specialised callee's own result param
	// ("?i64"), which is the only place the template's generic `v` has been
	// substituted. mapIndexTypes' valRaw is the fallback: it is known when the
	// value carried the source-level map type, and empty when it carried the
	// sanitised `hashmap-<k>-<v>` struct name.
	optRaw := l.mapCalleeOutRaw(callee)
	if optRaw == "" {
		if _, _, valRaw, ok := l.mapIndexTypes(arrV); ok && valRaw != "" {
			optRaw = "?" + valRaw
		}
	}
	if optRaw == "" {
		l.unsupported(l.curFuncName(), "map-index", "cannot resolve result type of "+callee)
		return NoVal
	}
	optT := l.b.Type(optRaw)
	if optT == l.voidType {
		l.unsupported(l.curFuncName(), "map-index", "cannot intern option type "+optRaw)
		return NoVal
	}
	dsts := l.b.EmitCallMulti([]TypeID{optT}, []ValueID{arrV, keyV}, callee)
	if len(dsts) == 0 {
		return NoVal
	}
	return dsts[0]
}

// lowerMapIndexStore lowers `m[k] = v` (write) to
// `hashmap-<K>-<V>.put(m, k, v, &is-new)`.
//
// This is the whole point of the map exemption in D9: put is an INSERT/UPDATE,
// defined for every key, so there is nothing to unwrap and no out-of-bounds
// store to guard. The `is-new` result is discarded — the language's
// `m[k] = v` statement has no value; callers wanting the flag use `.put()`
// directly.
func (l *lowerer) lowerMapIndexStore(arrV, keyV, valV ValueID, mapRaw string) {
	// A `?V` value must not be fed to put's `v` parameter. `m['a'] = m['b']` reads
	// an option and the checker does not reject it (the RHS of an index write is
	// not run through the option-capture pass), so without this guard codegen
	// emitted `store %str-long %lvN` where %lvN was a `%option` — an LLVM
	// verifier error with no source-level explanation. A clean diagnostic beats
	// that; the fix is to unwrap explicitly.
	//
	// Checked BEFORE resolving the callee: this is a property of the value, and
	// the build-side fatal list treats every "map-index" diag as fatal, so the
	// diagnostic must not be preempted by "no specialised method" (which is what
	// happens in a unit test harness that does not load std).
	//
	// Only fires when the map's own value type is NOT an option, so a
	// `[str]?i64` map keeps accepting an option value. The value type comes from
	// the source-level map type when the base carries it, and otherwise from the
	// specialised `get`'s `?V` result — a map literal's value carries the
	// sanitised `hashmap-<k>-<v>` struct name, where V cannot be recovered
	// (`[]str` became `slice_str`).
	valRaw := ""
	if _, _, vr, ok := l.mapIndexTypes(arrV); ok {
		valRaw = vr
	}
	if valRaw == "" {
		if gr := l.mapCalleeOutRaw(l.mapMethodCallee(mapRaw, "get")); ty.IsOptionRaw(gr) {
			valRaw = ty.StripOptionRaw(gr)
		}
	}
	if valRaw != "" && !ty.IsOptionRaw(valRaw) {
		if vt := l.mod.Type(l.valueTypeOf(valV)); vt != nil && vt.Kind == KindOption {
			l.unsupported(l.curFuncName(), "map-index",
				"map subscript write value is an option, not `"+valRaw+"`; unwrap it first (e.g. `v ?= m[k]` then `m[j] = v`, or read it through a match arm)")
			return
		}
	}
	callee := l.mapMethodCallee(mapRaw, "put")
	if callee == "" {
		l.unsupported(l.curFuncName(), "map-index", "no specialised map method for "+mapRaw+".put")
		return
	}
	boolT := l.b.Type("bool")
	l.b.EmitCallMulti([]TypeID{boolT}, []ValueID{arrV, keyV, valV}, callee)
}

// sliceIsForward reports whether a sub-range is statically known to run
// FORWARD, which is the precondition for representing it as a zero-copy VIEW
// (cap=0 alias of the receiver buffer). A REVERSED range cannot be a view:
// codegen's view path ignores revCmp and hands out srcBase + lo*stride, so the
// "second" element would read past the source allocation (R14: a(3..1] caused
// an 8-byte heap-buffer-overflow in test-vec-reverse_left_excl).
//
// The direction codegen actually observes is `lo > hi` on the RAW hi, i.e.
// BEFORE the inclusive-']' +1 used for the length. Comparing against hi+1 here
// would classify a(2..2] (lo=3, hi=2, hi'=3) as forward even though codegen
// sees a reverse range. Exclusive-'(' adds 1 to lo, mirroring the operand
// adjustment in lowerSlice.
//
// haveStart/haveEnd distinguish an OMITTED bound (a[..3]: lo=0, provably
// forward) from a DYNAMIC bound (a[i..3]: direction unknown, stay conservative).
func sliceIsForward(haveStart, haveEnd, haveLo, haveHi, leftInc bool, loLit, hiLit int64) bool {
	switch {
	case !haveStart && !haveEnd:
		// a[..]: lo = 0, hi = len — always forward.
		return true
	case !haveStart && haveEnd:
		// a[..n]: lo = 0; forward iff the literal end is non-negative.
		// A dynamic end needs the copy path (conservative).
		return haveHi && hiLit >= 0
	case haveStart && !haveEnd:
		// a[n..]: hi is the container length, unknown at compile time.
		return false
	default:
		// Both bounds written: direction is provable only if both are literals.
		if !haveLo || !haveHi {
			return false
		}
		lo := loLit
		if !leftInc {
			lo++
		}
		return lo <= hiLit
	}
}

// lowerSlice lowers `a[lo:hi]` (KSlice: First = [array, RangeExpression]) into an
// OpSliceOp. Open bounds (missing start/end) lower to NoVal operands; codegen
// lowers the sub-range for vec/array receivers and falls back to legacy for types
// it does not yet lay out.
func (l *lowerer) lowerSlice(n *hir.Node) ValueID {
	var leftID, rangeID int32
	i := 0
	for _, c := range l.pkg.Children(n.Id) {
		if i == 0 {
			leftID = c
		} else {
			rangeID = c
			break
		}
		i++
	}
	arrV := l.lowerExpr(leftID)
	if arrV == NoVal {
		return NoVal
	}
	var loV, hiV ValueID = NoVal, NoVal
	var leftInc, rightInc bool = true, true
	// Static values of the bounds, used to prove the range is FORWARD (see
	// sliceIsForward below). haveStart/haveEnd record whether a bound was
	// written at all; haveLo/haveHi record whether it is a compile-time int.
	// Keeping these distinct matters: `a[..3]` (open start) is provably forward,
	// but `a[i..3]` (dynamic start) is not — the old code collapsed both into
	// "haveLo == false" and mis-flagged reverse ranges as views (R14).
	var loLit, hiLit int64
	var haveStart, haveEnd, haveLo, haveHi bool
	if rangeID != hir.NoID {
		rn := l.pkg.Node(rangeID)
		if rn != nil {
			leftInc = rn.Has(hir.FlagLeftInc)
			rightInc = rn.Has(hir.FlagRightInc)
			for _, c := range l.pkg.Children(rangeID) {
				cn := l.pkg.Node(c)
				if cn == nil {
					continue
				}
				switch l.pkg.Str(cn.S) {
				case "start":
					haveStart = true
					loV = l.lowerExpr(cn.First)
					// Record the literal regardless of leftInc: sliceIsForward
					// applies the exclusive-'(' +1 itself, matching the loV
					// adjustment below. Gating on leftInc used to lose the
					// bound entirely for `a(3..1]`.
					if bn := l.pkg.Node(cn.First); bn != nil && bn.Kind == hir.KIntLit {
						loLit, haveLo = bn.Val, true
					}
				case "end":
					haveEnd = true
					hiV = l.lowerExpr(cn.First)
					if bn := l.pkg.Node(cn.First); bn != nil && bn.Kind == hir.KIntLit {
						hiLit, haveHi = bn.Val, true
					}
				}
			}
		}
	}
	args := []ValueID{arrV}
	if loV != NoVal {
		// Exclusive lower bound `(` excludes the start index -> start+1.
		// Inclusive `[` keeps it; an absent lower bound defaults to 0.
		if !leftInc {
			one := l.b.EmitInt(OpConst, l.b.Type("i64"), 1, "")
			loV = l.b.Emit(OpAdd, l.b.Type("i64"), []ValueID{loV, one}, "")
		}
		args = append(args, loV)
	} else {
		args = append(args, l.b.EmitInt(OpConst, l.b.Type("i64"), 0, ""))
	}
	if hiV != NoVal {
		// The exclusive upper bound is computed in codegen (emitSliceOp) so
		// that reverse slices (start > end) are handled uniformly: codegen
		// applies +1 for rightInc in BOTH forward and reverse directions, then
		// takes abs(hi - lo) for the length.  Recording rightInc on the inst
		// (Int field) lets codegen know to add 1.
		args = append(args, hiV)
	} else {
		// open upper bound: use the container length
		args = append(args, l.b.Emit(OpLen, l.b.Type("i64"), []ValueID{arrV}, ""))
	}
	resTyp := l.typeOfNode(n)
	if resTyp == NoType || resTyp == l.voidType {
		// typeOfNode(KSlice) returns void when the receiver's declared type is
		// unreachable from the KIdent node (the declared type lives on the KLet,
		// not on every KIdent reference). Derive the slice result type from the
		// lowered receiver value instead: a fixed array [N]Elem slices to []Elem.
		// Without this the result collapsed to the bare element type (i64), so
		// b[0]'s index result was void-typed and got no alloca slot -> "index
		// dst slot" (tests/arr-slice.no). Mirrors the KindArray->[]Elem conversion
		// below for the reachable-type path.
		if rt := l.valueTypeOf(arrV); rt != NoType && rt != l.voidType {
			if rty := l.mod.Type(rt); rty != nil && rty.Kind == KindArray {
				if at := rty.T; at != nil && at.Kind == ty.Array && at.Len >= 0 && at.Elem != nil {
					resTyp = l.b.Type("[]" + at.Elem.Raw())
				}
			} else if rty != nil && rty.Kind == KindSlice {
				resTyp = rt
			}
		}
	}
	if resTyp == NoType || resTyp == l.voidType {
		resTyp = l.b.Type("i64")
	} else if t := l.mod.Type(resTyp); t != nil && t.Kind == KindArray {
		// Slicing a fixed array yields a SLICE (vec), never a fixed array. The
		// HIR node type is the array type ([N]Elem), but the slice result must
		// be []Elem so codegen builds a heap %vec (matching the legacy backend).
		// Without this, emitSliceOp sees a fixed-array destination, copies the
		// element bytes into a stack slot, and the subsequent move into the
		// []i64 result reinterpreters those bytes as a %vec header — leaving a
		// garbage data pointer that aborts (trace/BPT trap) on first use.
		if at := t.T; at != nil && at.Kind == ty.Array && at.Len >= 0 && at.Elem != nil {
			resTyp = l.b.Type("[]" + at.Elem.Raw())
		}
	}
	// Slicing a `txt` yields a `txt`: the receiver is the fixed inline
	// { [255 x i8] data, i8 len } struct, and codegen's txt slice path copies
	// the sub-range straight into a fresh %txt slot. Without pinning the result
	// to the receiver's txt type, typeOfNode falls back to i64 and emitSliceOp
	// would take the %vec store path on a %txt receiver.
	if rt := l.valueTypeOf(arrV); rt != NoType && rt != l.voidType {
		if rty := l.mod.Type(rt); rty != nil && rty.Raw == "txt" {
			resTyp = rt
		}
	}
	sliceDst := l.b.Emit(OpSliceOp, resTyp, args, "")
	// Record rightInc on the instruction (Int=1) so codegen knows the upper
	// bound is inclusive and must add 1 to hi before computing the length.
	// This is needed for BOTH forward and reverse slices; codegen takes
	// abs(hi - lo) to handle reverse (start > end) correctly.
	//
	// Only when the upper bound was written EXPLICITLY. An open upper bound
	// (`a[1..]`, `a[..]`) lowers hi to the container length, which is already
	// one-past-the-end (exclusive); layering the inclusive `]` +1 on top of it
	// over-extends by one element (`a[..]` on a 5-vec yielded len 6 and read
	// past the buffer). With no bound written, its inclusivity is meaningless,
	// so the flag is not set.
	if rightInc && hiV != NoVal {
		l.mod.Insts[len(l.mod.Insts)-1].Int = SliceFlagRightInc
	}
	// Mark the slice as a VIEW candidate: it aliases the receiver's buffer
	// (cap = 0 ⇒ never freed) instead of copying it. Only a provably forward
	// range qualifies. The safety pass (demoteUnsafeSliceViews) turns the flag
	// back off for any result that outlives its source.
	if sliceIsForward(haveStart, haveEnd, haveLo, haveHi, leftInc, loLit, hiLit) {
		l.mod.Insts[len(l.mod.Insts)-1].Int |= SliceFlagView
	}
	return sliceDst
}

// OpGetField instruction. The receiver is either the KDot's single child (explicit
// `recv.field`) or, when the KDot has no child, the enclosing method's implicit
// `self` (captured as l.curRecv / the `self` local). The field name is the KDot's
// S string and is carried on the instruction's Str so codegen can resolve the
// struct field index.
// typeConstantValue resolves a primitive integer type's MIN/MAX compile-time
// constant (e.g. `i8.MIN`, `u32.MAX`). nolang integer types are all i64 in the
// MIR backend, so the value is returned as the i64 BIT PATTERN, together with
// the raw type name the constant must be emitted with.
//
// The raw type matters only for u64. Every other width fits int64, so emitting
// it as i64 is the historical behaviour and printing/dispatch are unchanged
// (a positive i64 prints the same as its unsigned counterpart). u64.MAX
// (18446744073709551615 = all-ones, i.e. the i64 bit pattern -1) does NOT fit
// int64: clamping it to int64max printed 9223372036854775807 — a wrong value,
// and it also made `u64.MAX / 2` route to SDIV. Emitting the constant as
// `u64` with bits -1 keeps the exact 64-bit pattern (`store i64 -1`), lets
// `u64.to-str` print 18446744073709551615, and lets sourceUnsigned() route
// arithmetic on it unsigned — the same lane a literal `0xFFFF...FFFF` takes.
//
// Returns ok=false when the receiver is not a primitive integer type or the
// field is not MIN/MAX.
func typeConstantValue(typeName, field string) (bits int64, raw string, ok bool) {
	if field != "MIN" && field != "MAX" {
		return 0, "", false
	}
	var minv, maxv int64
	raw = "i64"
	switch typeName {
	case "i8":
		minv, maxv = -128, 127
	case "u8", "byte":
		minv, maxv = 0, 255
	case "i16":
		minv, maxv = -32768, 32767
	case "u16":
		minv, maxv = 0, 65535
	case "i32":
		minv, maxv = -2147483648, 2147483647
	case "u32":
		minv, maxv = 0, 4294967295
	case "i64":
		minv, maxv = -9223372036854775808, 9223372036854775807
	case "u64":
		// MIN = 0 (identical in both signednesses); MAX = all-ones = -1 as an
		// i64 carrier, emitted under the u64 raw type so every consumer sees
		// the unsigned 18446744073709551615.
		minv, maxv = 0, -1
		raw = "u64"
	default:
		return 0, "", false
	}
	if field == "MIN" {
		return minv, raw, true
	}
	return maxv, raw, true
}

// typeConstantTarget reports whether an assignment target node is
// `<PrimType>.MIN` / `<PrimType>.MAX` spelled on a type the compiler already
// resolves as a built-in compile-time constant (typeConstantValue for the
// int64-backed widths, typeConstantText128 for i128/u128). It returns the type
// and field names so the caller can build a diagnostic.
//
// This is the ASSIGNMENT-side twin of the value-position resolution: the pair
// existence check is deliberately the same two functions, so only a spelling
// the compiler actually understands (e.g. `i8.MAX`, not `foo.MAX`) is treated
// as a built-in constant declaration. A struct field or module binding spelled
// the same way is not affected, because those names never reach these tables.
func (l *lowerer) typeConstantTarget(target int32) (string, string, bool) {
	if target == hir.NoID {
		return "", "", false
	}
	tn := l.pkg.Node(target)
	if tn == nil || tn.Kind != hir.KDot {
		return "", "", false
	}
	var recvID int32
	for _, c := range l.pkg.Children(target) {
		recvID = c
		break
	}
	if recvID == hir.NoID {
		return "", "", false
	}
	rn := l.pkg.Node(recvID)
	if rn == nil || rn.Kind != hir.KIdent {
		return "", "", false
	}
	typeName := l.pkg.Str(rn.S)
	field := l.pkg.Str(tn.S)
	if typeName == "" || field == "" {
		return "", "", false
	}
	if _, _, ok := typeConstantValue(typeName, field); ok {
		return typeName, field, true
	}
	if _, _, ok := typeConstantText128(typeName, field); ok {
		return typeName, field, true
	}
	return "", "", false
}

// typeConstantText128 resolves an i128/u128 MIN/MAX compile-time constant (e.g.
// `i128.MAX`, `u128.MIN`). typeConstantValue is capped at int64, so the full 128-
// bit range cannot flow through it; these return the exact decimal text plus the
// MIR raw type ("i128"/"u128"), which the caller emits on the i128 lane carrying
// the text on the inst's IntBig — the same mechanism the 128-bit integer LITERAL
// lowering uses (see the KIntLit branch). Returns ("","",false) when the receiver
// is not i128/u128 or the field is not MIN/MAX.
func typeConstantText128(typeName, field string) (string, string, bool) {
	if field != "MIN" && field != "MAX" {
		return "", "", false
	}
	var minTxt, maxTxt string
	switch typeName {
	case "i128":
		// -2^127 .. 2^127-1. MIN is the exact i128 two's-complement value; the
		// i128 store path (codegen `store i128 <IntBig>`) already handles the
		// negative decimal (a `x i128 = -2^127` local prints faithfully).
		minTxt = "-170141183460469231731687303715884105728"
		maxTxt = "170141183460469231731687303715884105727"
	case "u128":
		// 0 .. 2^128-1. MAX exceeds signed i128 magnitude but is a valid 128-bit
		// bit pattern (@str_from_u128 reads it unsigned).
		minTxt = "0"
		maxTxt = "340282366920938463463374607431768211455"
	default:
		return "", "", false
	}
	if field == "MIN" {
		return minTxt, typeName, true
	}
	return maxTxt, typeName, true
}

// lowerModuleScopedBinding resolves `<module>.<name>` in VALUE position: the
// leftmost ident is a module NAMESPACE (neither a local nor a global), so the
// property names a module-level binding owned by that module.
//
// The merged HIR registers a module's top-level `let` under its BARE name
// (`K-PROGRAM`) and records the owner separately in globalOwners, because the
// cross-module merge keeps only the first `let` of a given name. Both
// spellings are therefore tried, and the recorded owner is enforced so a
// namespace can never reach another module's same-named binding.
func (l *lowerer) lowerModuleScopedBinding(module, name string) (ValueID, bool) {
	if module == "" || name == "" {
		return NoVal, false
	}
	// A real value binding of the same spelling shadows the namespace reading.
	if _, bound := l.locals[module]; bound {
		return NoVal, false
	}
	if _, gbound := l.globals[module]; gbound {
		return NoVal, false
	}
	qualified := module + "." + name
	if _, ok := l.globals[qualified]; ok {
		return l.lowerGlobalRef(qualified), true
	}
	if _, declared := l.globals[name]; !declared {
		return NoVal, false
	}
	if _, tracked := l.globalOwners[name]; tracked {
		if owner := l.globalOwners[name]; owner != "" && owner != module {
			return NoVal, false
		}
	}
	if !l.globalVisible(name) {
		return NoVal, false
	}
	return l.lowerGlobalRef(name), true
}

func (l *lowerer) lowerDotRead(n *hir.Node) ValueID {
	fieldName := l.pkg.Str(n.S)

	var recvID int32
	for _, c := range l.pkg.Children(n.Id) {
		recvID = c
		break
	}

	// Type-level constant access: `i8.MIN`, `u32.MAX`, ... The receiver is the
	// PRIMITIVE TYPE NAME (a KIdent like `i8`), not a value, so it has no slot
	// to read a field from. Emit the compile-time constant directly. Without
	// this, `m = i8.MIN` resolved `i8` as an (unbound) identifier, returned
	// NoVal, and the top-level global `m` was left uninitialized -> `undef`
	// -> opt-inserted trap at the `m == -128` comparison (test-i8-debug2).
	if recvID != hir.NoID {
		if rn := l.pkg.Node(recvID); rn != nil && rn.Kind == hir.KIdent {
			tname := l.pkg.Str(rn.S)
			// 128-bit range constants go on the i128 lane with the full decimal
			// carried on IntBig (typeConstantValue below is int64-capped).
			if txt, w, ok := typeConstantText128(tname, fieldName); ok {
				tid := l.b.Type(w)
				v := l.b.EmitInt(OpConst, tid, 0, "")
				l.mod.Insts[len(l.mod.Insts)-1].IntBig = txt
				return v
			}
			if v, raw, ok := typeConstantValue(tname, fieldName); ok {
				return l.b.EmitInt(OpConst, l.b.Type(raw), v, "")
			}
			// Module-scoped binding read (`asp.K-PROGRAM`, `fs.SEEK-SET`).
			// The receiver is a MODULE NAMESPACE, not a value: a bare ident
			// that is neither a local nor a global names the module that owns
			// the property. Treating it as a value made the receiver lower to
			// an "unresolved identifier" void const, the field read then had
			// no receiver, and the whole expression became NoVal — which
			// surfaces far away as
			//   EmitLLVM: func ...: consumer reads value 0 (NoVal)  (bug #85)
			// e.g. `print(asp.K-PROGRAM)` / `runner.eq(asp.KIND-COUNT, …)`.
			// The call form (`asp.kind-name(x)`) already has this branch in
			// resolveCallee; this is its value-position counterpart.
			if v, ok := l.lowerModuleScopedBinding(tname, fieldName); ok {
				return v
			}
		}
	}

	var recvV ValueID
	switch {
	case recvID != hir.NoID:
		// 接收者是自足的子表达式，其类型由自身决定，不能沿用外层绑定/调用的
		// typeHint。`v ?str = .nodes[.root].text` 就是反例：`?str` 泄漏进
		// 接收者里的下标读取，KIndex 的 safe-index 分支把**中间节点**当成
		// ?str 的元素读并包成 option，末尾的 `.text` 投影因此整个丢失 ——
		// yaml.str / yaml.find-str 等「点号路径取标量」全部返回 nil。
		// 与 lowerMethodCall 对调用接收者的处理（见那里 “must NOT be lowered
		// under the outer result-binding's typeHint”）保持同一规则：只清接收者，
		// 恢复后 dot 的结果仍按外层 hint 处理。
		savedRecvHint := l.typeHint
		l.typeHint = NoType
		recvV = l.lowerExpr(recvID)
		l.typeHint = savedRecvHint
	case l.curRecv != NoVal:
		recvV = l.curRecv
	case l.locals["self"] != NoVal:
		recvV = l.locals["self"]
	}
	if recvV == NoVal {
		l.unsupported(l.curFuncName(), "dot", "field "+fieldName+": no receiver (not in a method body)")
		return NoVal
	}

	v, _ := l.lowerFieldReadOn(recvV, fieldName)
	return v
}

// hasFunc 报告 funcNames 里是否有这个函数（生成物在合并后才进表）。
func (l *lowerer) hasFunc(name string) bool {
	_, ok := l.funcNames[name]
	return ok
}

// lowerFieldReadOn reads `fieldName` off the value recvV.
//
// It is the shared tail of lowerDotRead (an explicit `recv.field` in HIR) and
// lookupFormatValue's `ident.field` format-field pattern. The latter has no HIR
// node of its own — a format string carries SOURCE TEXT (`{img.width}`) and MIR
// only sees the base binding — so the receiver arrives as a bare ValueID.
//
// Reports failure with (NoVal,false); the caller decides how to diagnose (an
// explicit `recv.field` records an "unsupported" lower gap, a format field
// refuses the field so the print-family call can fall back).
func (l *lowerer) lowerFieldReadOn(recvV ValueID, fieldName string) (ValueID, bool) {
	recvRaw := ""
	recvT := l.valueTypeOf(recvV)
	if t := l.mod.Type(recvT); t != nil {
		recvRaw = t.Raw
	}
	if recvRaw == "" {
		l.unsupported(l.curFuncName(), "dot", "field "+fieldName+": cannot determine receiver type")
		return NoVal, false
	}
	// A `?T.field` read peels the option to reach the inner struct's layout.
	// The method-call path already strips the leading '?' (see resolveCallee:
	// `v.to-str()` on ?i64 -> "i64.to-str"), but the FIELD path looked up
	// StructFields["?conn"], which is never registered -> "no struct layout for
	// ?conn" -> the binding never materialized, so a later `port.to-str()` saw
	// `port` as an unbound name and resolved it as a MODULE namespace
	// ("unknown callee port.to-str", test-opt-struct-field). emitGetField
	// already emits the option peel, so only the lookup key needs fixing.
	recvRaw = ty.StripOptionRaw(recvRaw)
	// A VIEW (`&T`) read reaches transparently through the borrow: `v.x` on a
	// `&point` resolves against `point`'s field layout, and codegen's
	// emitGetField loads the pointer before the GEP. `viewOf` remembers the
	// borrowed type so container properties (`.len` / `.cap`) can be dispatched
	// on the POINTEE's kind rather than the pointer's.
	viewOf := ""
	if ty.IsViewRaw(recvRaw) {
		viewOf = ty.StripViewRaw(recvRaw)
		recvRaw = viewOf
	}

	// Container builtin properties: `.len` / `.cap` are properties of the
	// container itself, not struct fields. There is one such layout per
	// element type (`[]byte`, `[]i64`, `[3]i64`, ...), so a name-keyed
	// StructFields lookup can never resolve them — that mismatch alone
	// accounted for every "no struct layout for []byte (field len)" gap on the
	// corpus. Dispatch on the type KIND and emit a dedicated op instead.
	if ty := l.mod.Type(recvT); ty != nil {
		effTy := ty
		if viewOf != "" && ty.Elem != NoType {
			if et := l.mod.Type(ty.Elem); et != nil {
				effTy = et
			}
		}
		if fieldName == "len" || fieldName == "cap" {
			switch {
			case effTy.Kind == KindStr || effTy.Kind == KindSlice || effTy.Kind == KindArray || effTy.Kind == KindMap:
				op := OpLen
				if fieldName == "cap" {
					op = OpCap
				}
				return l.b.Emit(op, l.b.Type("i64"), []ValueID{recvV}, ""), true
			case recvRaw == "txt" && fieldName == "len":
				// txt.len reads the i8 len byte and zero-extends to i64 (legacy
				// semantics); cap is not meaningful for a fixed buffer.
				return l.b.Emit(OpLen, l.b.Type("i64"), []ValueID{recvV}, ""), true
			}
		}
	}
	// Tagged-enum payload projections are source-level field reads, not match
	// bindings. Resolve the payload variant structurally: a named payload field
	// can be read directly, and an unnamed struct payload (valid(v cell)) can be
	// projected through to one of its fields (out.data). Keep the struct payload
	// as an intermediate OpEnumField instead of flattening offsets here; codegen's
	// lvalue path follows both projections back to the enum's real storage.
	if ei := l.mod.TaggedEnums[recvRaw]; ei != nil {
		return l.lowerEnumPayloadFieldRead(recvV, ei, fieldName)
	}
	if q := l.mod.uniqueQualifiedTaggedEnum(recvRaw); q != "" {
		if ei := l.mod.TaggedEnums[q]; ei != nil {
			return l.lowerEnumPayloadFieldRead(recvV, ei, fieldName)
		}
	}
	fields, ok := l.mod.StructFields[recvRaw]
	if !ok {
		// std structs are registered under their module-qualified raw name
		// (e.g. `os.utsname`), but a field read on a local binding only knows
		// the bare type name (`utsname`). Resolve the bare name to its
		// qualified key by suffix so `uts.sysname` finds `os.utsname`, matching
		// the structKeyOf resolution already done in emitGetField.
		for k := range l.mod.StructFields {
			if k == recvRaw || strings.HasSuffix(k, "."+recvRaw) {
				recvRaw = k
				fields, ok = l.mod.StructFields[k]
				break
			}
		}
	}
	if !ok {
		l.unsupported(l.curFuncName(), "dot", "no struct layout for "+recvRaw+" (field "+fieldName+")")
		return NoVal, false
	}
	idx := -1
	var fieldTypeRaw string
	for i, f := range fields {
		if f.Name == fieldName {
			idx = i
			fieldTypeRaw = f.TypeRaw
			break
		}
	}
	if idx < 0 {
		l.unsupported(l.curFuncName(), "dot", "field "+fieldName+" not found on "+recvRaw)
		return NoVal, false
	}
	fieldT := l.b.Type(fieldTypeRaw)
	v := l.b.Emit(OpGetField, fieldT, []ValueID{recvV}, "")
	// carry the field name on the instruction for codegen index resolution
	l.mod.Insts[len(l.mod.Insts)-1].Str = fieldName
	// A field read borrows storage owned by the receiver struct: the receiver
	// (not this value) drops the field's heap on scope exit. When the read is
	// later used as a move source (`out = s.field`, `x = s.field`), the move
	// MUST deep-copy instead of handing out the receiver's buffer, or the two
	// owners free the same allocation (double free on glibc; reproduced by a
	// method returning an owned struct field). Register the TransferAlias
	// borrow fact for the field shapes that alias the receiver; mirror
	// Module.isBorrowRead / emitGetField:
	//   - owned str and opted-in %vec leaves are CLONED on read, not borrows;
	//   - owned slices go through the separate refcount retain/release path
	//     (borrowRetained) — marking them here would bypass that encoding
	//     (see TestMovedBorrowReferenceIsReleasedOnTheDestination).
	// What remains — an owned struct / option field read — aliases the receiver.
	if ft := l.mod.Type(fieldT); ft != nil && ft.Kind != KindSlice &&
		ft.Kind != KindStr && l.mod.typeOwnsHeap(ft) {
		if l.borrowValues == nil {
			l.borrowValues = map[ValueID]bool{}
		}
		l.borrowValues[v] = true
	}
	return v, true
}

// lowerEnumPayloadFieldRead resolves a source-level dot read through a tagged
// enum. Unlike enumFieldIndex, it never treats an unnamed single payload as an
// arbitrary positional binding: that rule belongs to match arms only. A field
// must therefore be either explicitly named on a variant or found in a struct
// payload. Multiple viable layouts are rejected instead of selecting a variant.
func (l *lowerer) lowerEnumPayloadFieldRead(recvV ValueID, ei *TaggedEnumInfo, fieldName string) (ValueID, bool) {
	if ei == nil {
		return NoVal, false
	}
	type candidate struct {
		variant *VariantInfo
		field   int
		nested  bool
	}
	var candidates []candidate
	for vi := range ei.Variants {
		v := &ei.Variants[vi]
		for fi, raw := range v.Fields {
			if fi < len(v.FieldNames) && v.FieldNames[fi] == fieldName {
				candidates = append(candidates, candidate{variant: v, field: fi})
				continue
			}
			key := l.mod.StructKeyOf(raw)
			if key == "" {
				continue
			}
			if _, ok := l.mod.FieldIndex(key, fieldName); ok {
				candidates = append(candidates, candidate{variant: v, field: fi, nested: true})
			}
		}
	}
	if len(candidates) == 0 {
		l.unsupported(l.curFuncName(), "dot", "field "+fieldName+" not found on tagged enum "+ei.Name)
		return NoVal, false
	}
	if len(candidates) > 1 {
		l.unsupported(l.curFuncName(), "dot", "ambiguous field "+fieldName+" on tagged enum "+ei.Name)
		return NoVal, false
	}
	c := candidates[0]
	payloadRaw := c.variant.Fields[c.field]
	payloadT := l.b.Type(payloadRaw)
	if payloadT == NoType || payloadT == l.voidType {
		l.unsupported(l.curFuncName(), "dot", "cannot type payload field "+fieldName+" on "+ei.Name)
		return NoVal, false
	}
	payloadV := l.b.Emit(OpEnumField, payloadT, []ValueID{recvV}, "")
	l.mod.Insts[len(l.mod.Insts)-1].Int = l.layoutCg().enumFieldOffset(c.variant, c.field)
	if c.nested {
		return l.lowerFieldReadOn(payloadV, fieldName)
	}
	return payloadV, true
}

// sliceMangledName returns the transpiler's mangled form of a slice/array type
// name, matching the rule in transpiler.go:
//
//	`[]t`  -> `_xt`
//	`[N]t` -> `_Nxt`
//
// This is used to match the implicit-self call name (`_xt.len`) against the
// receiver's raw type (`[]t`) in resolveCallee.
func sliceMangledName(raw string) string {
	raw = ty.StripOptionRaw(raw)
	if strings.HasPrefix(raw, "[]") {
		return "_x" + raw[2:]
	}
	if ty.IsContainerRaw(raw) {
		if idx := strings.IndexByte(raw, ']'); idx > 0 {
			return "_" + raw[1:idx] + "x" + raw[idx+1:]
		}
	}
	return raw
}

// canonSliceRecv maps a concrete slice/array receiver type name (e.g.
// "[]i64", "[3]i64", "[]byte", "?[]i64") to the generic "[]t" used to key
// slice-method builtins and the generated `[]t.*` HIR funcs. Non-slice names
// pass through unchanged.
//
// Why: method calls on a slice must resolve to the SAME symbol regardless of the
// element type, because the slice methods are element-type-generic. The legacy
// backend resolves `data.clear()` / `data.push(x)` against the `vec.*` builtins;
// the MIR table mirrors that under the canonical `[]t.<method>` key, so any
// `[]i64.clear` / `[3]i64.reverse` / `[]byte.push` call lowers to `[]t.clear`
// / `[]t.reverse` / `[]t.push` and finds its builtin.
func canonSliceRecv(name string) string {
	dot := strings.LastIndex(name, ".")
	if dot < 0 {
		return name
	}
	recv := ty.StripOptionRaw(name[:dot])
	meth := name[dot:] // includes the leading "."
	if strings.HasPrefix(recv, "[]") {
		return "[]t" + meth
	}
	// Map types like [str]i64 start with '[' but must NOT be canonicalised
	// to []t — they have their own concrete method definitions.
	if strings.HasPrefix(recv, "[") && strings.Contains(recv, "]") && !syntaxPool.Parse(recv).IsMap() {
		return "[]t" + meth
	}
	// chan[T].m -> chan.m. The channel control block carries the element stride,
	// so .len()/.cap()/.close() are element-type-agnostic and registered once.
	// Without this the callee stayed "chan[i64].len", the exact lookup missed,
	// and lookupBuiltin's bare-name fallback resolved it to str's `len` — which
	// then rejected the receiver ("unsupported receiver type i64").
	if strings.HasPrefix(recv, "chan[") && strings.HasSuffix(recv, "]") {
		return "chan" + meth
	}
	return name
}

// dotExprAsString recursively extracts the full dotted name from a nested
// KDot/KIdent expression chain. For `bufio.reader` (KDot with S="reader" and
// child KIdent("bufio")), it returns "bufio.reader". Returns "" when the chain
// contains anything other than KIdent/KDot nodes.
func (l *lowerer) dotExprAsString(id int32) string {
	n := l.pkg.Node(id)
	if n == nil {
		return ""
	}
	switch n.Kind {
	case hir.KIdent:
		return l.pkg.Str(n.S)
	case hir.KDot:
		var childID int32
		for _, c := range l.pkg.Children(id) {
			childID = c
			break
		}
		if childID == hir.NoID {
			return ""
		}
		prefix := l.dotExprAsString(childID)
		if prefix == "" {
			return ""
		}
		return prefix + "." + l.pkg.Str(n.S)
	}
	return ""
}

// implicitSelfCall reports whether the call n may borrow the enclosing
// method's receiver (`l.curRecv`) as its receiver argument. calleeName is the
// callee ident read from the call's `fn` slot (e.g. "f64.log"); it is used
// only to look up the callee's declared parameter count.
//
// nolang spells an implicit-self call `.method(args)`; the HIR then lists the
// receiver as the FIRST argument — an ident named "self". An EXPLICIT receiver
// (`local.method(args)`) lowers to the very same bare `Type.method` callee
// ident, so the callee name alone cannot tell the two apart. What differs is
// the argument list: the explicit form's first argument is the receiver
// EXPRESSION, and its count covers the callee's declared parameters exactly as
// written (receiver + real args).
//
// 🔴 Without this distinction `resolveCallee` rewrote `ax.log()` inside
// `f64.cbrt` into `self.log(ax)`: curRecv was prepended as the receiver and the
// real receiver `ax` slid into parameter position. `f64.log` then logged the
// ENCLOSING receiver, so `(-8.0).cbrt()` computed log(-8) = nan and the
// negative branch returned 0 instead of -2 (test-std/src/math.no asserts
// `(-8.0).cbrt() == -2`).
//
// Deliberately conservative: the rewrite is refused ONLY when the call
// demonstrably carries an explicit receiver — a non-`self` first argument AND
// more arguments than the callee declares. A receiver-less implicit-self call
// (real first argument, count == param count) keeps the previous behaviour.
func (l *lowerer) implicitSelfCall(n *hir.Node, calleeName string) bool {
	args := l.slotArgs(n.Id, "arg")
	if len(args) == 0 {
		return true
	}
	if an := l.pkg.Node(args[0]); an != nil && an.Kind == hir.KIdent && l.pkg.Str(an.S) == "self" {
		return true
	}
	paramCount := 0
	if fid, ok := l.funcNames[calleeName]; ok {
		for _, c := range l.pkg.Children(fid) {
			if cn := l.pkg.Node(c); cn != nil && cn.Kind == hir.KParam {
				paramCount++
			}
		}
	}
	return len(args) <= paramCount
}

// resolveCallee determines the callee symbol and (for a method call) the
// receiver value of a KCall node. Shared by the single-result expression path
// and the multi-assign statement path.
func (l *lowerer) resolveCallee(n *hir.Node) (callee string, recvV ValueID) {
	// callee: fn slot (KIdent or KDot)
	fnID := l.slot(n.Id, "fn")
	if fnID == hir.NoID {
		return "", NoVal
	}
	fnn := l.pkg.Node(fnID)
	if fnn == nil {
		return "", NoVal
	}
	switch fnn.Kind {
	case hir.KIdent:
		name := l.pkg.Str(fnn.S)
		// Callable alias (`@ <path>.<fn> <alias>`, global.no's
		// `@ std/err.new err`): a BARE name that declares another module's
		// function IS that function, so the call below becomes an ordinary call
		// to the target — argument marshalling, defaults, result types,
		// enqueueing and codegen all see what `mod.fn(...)` would.
		//
		// Checked FIRST, because the tables underneath resolve a bare name to
		// whatever std module happened to register it: io.no's stderr writer is
		// registered as bare `err` and used to win here, so `e = err('boom')`
		// typed as i64.
		//
		// Two vetoes, both meaning "the source did NOT write the bare name":
		//   - a local of that name shadows it (it is a value, not a function);
		//   - hir.FlagQualifiedCall: the callee was written `io.err(...)` and
		//     flattened to the bare name by checker.ResolveModuleCalls. Without
		//     this veto `n = io.err('E')` became err.new('E') and test-std/src/io.no
		//     stopped compiling ('%lv126' is '%err_err', expected 'i64').
		if _, bound := l.locals[name]; !bound && !n.Has(hir.FlagQualifiedCall) {
			if target, ok := l.resolveAlias(name); ok {
				return target, NoVal
			}
		}
		if _, isAlias := l.aliases[name]; isAlias && os.Getenv("NOLANG_DEBUG_ALIAS") != "" {
			hk, hr := -1, ""
			if t := l.mod.Type(l.typeHint); t != nil {
				hk, hr = int(t.Kind), t.Raw
			}
			fmt.Fprintf(os.Stderr, "[alias] KIdent name=%q args=%d hint=%v kind=%d raw=%q isOpt=%v declared=%v qualified=%v owner=%q\n", name, len(l.slotArgs(n.Id, "arg")), l.typeHint, hk, hr, l.hintIsOption(), l.hintDeclared, n.Has(hir.FlagQualifiedCall), l.pkg.FuncOwners[name])
		}
		// Indirect call through a fn-typed local/parameter: `setup()` where
		// `setup` is a parameter of named function type (e.g. `test-cb`).
		// The callee is the VALUE held in the local's slot (a function pointer),
		// not a function NAME. Return the local's ValueID as recvV with an
		// empty callee so lowerCall emits an OpCall with inst.Callee set
		// (triggering emitIndirectCall in codegen). Without this the callee
		// falls through to canonSliceRecv("setup") which is not a registered
		// function name -> "unknown callee setup" (tests/named-fn-type.no).
		if v, ok := l.locals[name]; ok && v != NoVal {
			if vt := l.valueTypeOf(v); vt != NoType {
				if ty := l.mod.Type(vt); ty != nil && ty.Kind == KindFunc {
					return "", v
				}
			}
		}
		// A registered non-method is a free function even when its name contains
		// a dot. prefixCollidingFunctions renames same-named module helpers to
		// `module.helper` and rewrites their in-module calls to that flat spelling;
		// it does not turn them into methods. Resolve the definition before the
		// implicit-self heuristic below, which would otherwise borrow the enclosing
		// namespace receiver whenever its type name matches the module prefix.
		if fid, ok := l.funcNames[name]; ok {
			if fn := l.pkg.Node(fid); fn != nil && !fn.Has(hir.FlagMethod) {
				return name, NoVal
			}
		}
		// Implicit-self method call. nolang lowers `.emit(...)` (called from
		// inside `regexp.regexp.compile`) to a bare KIdent `regexp.regexp.emit`
		// with NO receiver child. The MIR function `regexp.regexp.emit`, however,
		// is a method on the module instance and declares a `self` first param.
		// Inside a method (`self` = l.curRecv), a bare qualified call
		// `Type.method` whose Type prefix matches the receiver's type is that
		// same `self.method(args)` — prepend the current receiver as the first
		// argument. Free functions like `fmt.int` / `u64-to-str` have a Type
		// prefix that never equals a value's receiver type, so they are left
		// receiverless.
		if l.curRecv != NoVal {
			if dot := strings.LastIndex(name, "."); dot > 0 {
				tname := name[:dot]
				method := name[dot+1:]
				recvRaw := ""
				if ty := l.mod.Type(l.valueTypeOf(l.curRecv)); ty != nil && ty.Raw != "" {
					recvRaw = ty.Raw
				}
				// The transpiler mangles `[]t.method` to `_xt.method` and
				// `[N]t.method` to `_Nxt.method` (see transpiler.go). The
				// generic stub's body calls `.method()` which resolves to the
				// mangled name, but `tname` (`_xt`) never equals `recvRaw`
				// (`[]t`). Match the mangled form too, and route slice/array
				// builtins (len/cap) through sliceMethodBuiltin to avoid the
				// self-recursive call `_xt.len` -> `_xt.len`.
				if recvRaw != "" && (tname == recvRaw || tname == sliceMangledName(recvRaw)) && l.implicitSelfCall(n, name) {
					if bm := sliceMethodBuiltin(recvRaw, method); bm != "" {
						return bm, l.curRecv
					}
					// txt.cap: txt is a fixed buffer, cap is not meaningful, so
					// keep routing cap() to the bare builtin. txt.len() is NOT
					// routed here anymore: it now dispatches to the std txt.len
					// method (which returns the UTF-8 codepoint count, aligning txt
					// with str). The byte length stays reachable via the `.len`
					// property (lowerDotRead -> OpLen) and `.len-bytes()`, which is
					// what every internal byte-indexed loop now uses, so the old
					// self-recursion cycle no longer exists.
					if method == "cap" && recvRaw == "txt" {
						return method, l.curRecv
					}
					return canonSliceRecv(name), l.curRecv
				}
			}
		}
		// Union-method dispatch (bug #85): a method declared on a union type
		// (e.g. `number.int.div`) is monomorphized into a union-level TEMPLATE
		// (`number.int.div__number.int_TEMPLATE`) whose params/result carry the
		// union type. When the receiver is a union-typed value (not a
		// statically-known member) the call site keeps the bare `union.method`
		// name. Resolve it to the template so the union value flows through
		// directly — MIR supports union-typed locals/params/results.
		if tmpl := l.unionTemplateCalleeFromName(name); tmpl != "" {
			return tmpl, NoVal
		}
		// A bare call to an LHS-inferred global builtin (with-cap / with-len /
		// with-len-cap) must resolve to the GLOBAL builtin, never to a same-suffix
		// type-method such as `str.with-cap` (std/str.no), which returns `str`.
		// The global `#{buildin}` stub is removed from funcNames by the checker,
		// so the module-qualified fallback below would otherwise hijack
		// `x []str = with-cap(n)` to `str.with-cap`, mistyping the slice as `str`
		// and turning every `x[i]` read into a `char` -> `vec.push` of that element
		// into a `[]str` fails with "cannot push a value of type 'char'".
		if lhsInferredBuiltins[name] {
			return name, NoVal
		}
		// A free function imported from a module can appear as a bare
		// identifier in merged HIR (for example spawn), while the registered
		// definition is qualified (process.spawn). Resolve that spelling only
		// when there is exactly one qualified candidate; ambiguous names must
		// remain unresolved rather than selecting an arbitrary module function.
		//
		// ⚠️ `builtin.FindBuiltinMethod(name) == nil` is load-bearing, and it is
		// NOT an optimisation. `l.funcNames` also holds METHOD entries, whose
		// "owner" is a TYPE rather than a module. So this suffix scan can rewrite
		// a BARE builtin name into a same-suffix method. Two measured cases:
		//
		//   with-len  — polymorphic (its type comes from the assignment's LHS);
		//               rewritten to `str.with-len`, which returns `str`, so
		//               `b []byte = with-len(4)` lowered a %str-long into a %vec
		//               slot and died with SIGSEGV. (Also covered by
		//               lhsInferredBuiltins above, kept as an early return.)
		//   close     — `src/std/fs.no` calls the libc `close(.fd)` by BARE
		//               name inside `fs.file.close`; rewritten to `fs.file.close`
		//               itself, i.e. a RECURSIVE SELF-CALL whose type flips from
		//               i64 to bool, so every fs open/close test blew the stack.
		//
		// The invariant is general, not a list: a bare name that IS a builtin
		// must never be rewritten to a qualified method. A whitelist (the
		// lhsInferredBuiltins table) only enumerates the cases someone already
		// hit — it missed `close`, and the symptom there (infinite recursion)
		// looked nothing like the with-len symptom (a mistyped value), so the
		// shared root cause was easy to miss.
		if _, ok := l.funcNames[name]; !ok && builtin.FindBuiltinMethod(name) == nil {
			qualified := ""
			qualifiedDots := int(^uint(0) >> 1)
			ambiguous := false
			for fn := range l.funcNames {
				if !strings.HasSuffix(fn, "."+name) {
					continue
				}
				// A bare (dotless) call must never match a METHOD definition
				// (FlagMethod): methods exist only in their dot form
				// (`recv.m(args)`). Without this skip, a bare `eq(s, 0)`
				// matched the unique qualified `txt.eq` method and lowered to
				// `call void @txt_eq(%txt* …)` with %str-long/i64 slots passed
				// as %txt* — invalid IR that crashed with trace/BPT trap at
				// runtime. The bare name must stay unresolved (codegen reports
				// unknown callee) instead.
				//
				// Only dotless names: a QUALIFIED spelling like `err.is`
				// (module-qualified method call whose registered definition is
				// `err.err.is`) legitimately resolves to a method here.
				if !strings.Contains(name, ".") {
					if fnode := l.pkg.Node(l.funcNames[fn]); fnode != nil && fnode.Has(hir.FlagMethod) {
						continue
					}
				}
				dots := strings.Count(fn, ".")
				if dots < qualifiedDots {
					qualified, qualifiedDots, ambiguous = fn, dots, false
				} else if dots == qualifiedDots {
					ambiguous = true
				}
			}
			if qualified != "" && !ambiguous {
				return qualified, NoVal
			}
		}
		// A concrete slice/array method name that IS a registered function
		// (e.g. `[]i64.test-len`, a user method defined on `[]i64`) must be kept
		// verbatim. canonSliceRecv is only the fallback for GENERIC slice methods
		// whose concrete name is NOT itself defined (`[]t.len`). Rewriting a real
		// registered `[]i64.test-len` to `[]t.test-len` (never defined) produced
		// "unknown callee []t.test-len". This mirrors the concrete-name preference
		// the KDot path applies at `if _, ok := l.funcNames[concrete]; ok`.
		//
		// ⚠️ A **dotless** name that resolves to a METHOD definition is NOT a
		// valid call target: methods exist only in their dot form
		// (`10.div(2)` → KDot). Accepting one here is how a bare `div(10, 2)`
		// silently turned into `10.div(2)` (returning `?i64`) whenever the
		// bare alias existed; see the funcNames registration note. Qualified
		// names (`[]i64.test-len`, `pkg.Type.method`) keep the behaviour above.
		if fid, ok := l.funcNames[name]; ok {
			// A registered non-method is a free function even when its name contains
			// a dot (prefixCollidingFunctions renames same-named module helpers to
			// `module.helper` without turning them into methods).
			if fn := l.pkg.Node(fid); fn == nil || !fn.Has(hir.FlagMethod) || strings.Contains(name, ".") {
				return name, NoVal
			}
		}
		if dot := strings.LastIndex(name, "."); dot > 0 {
			mangled := sliceMangledName(name[:dot]) + "." + name[dot+1:]
			if _, ok := l.funcNames[mangled]; ok {
				return mangled, NoVal
			}
		}
		return canonSliceRecv(name), NoVal
	case hir.KDot:
		method := l.pkg.Str(fnn.S) // property name, e.g. "to-bytes"
		// The receiver is the KDot's single child (e.Receiver).
		var recvID int32
		for _, c := range l.pkg.Children(fnID) {
			recvID = c
			break
		}
		// Implicit receiver `.method()` used OUTSIDE a method body. The parser
		// lowers a bare `.method(args)` to `self.method(args)` (see
		// parser/expr.go, lexer.DOT), but `self` is only bound inside a method
		// body: in a match arm the enclosing subject is bound to `it`, so
		// `.method()` there denotes `it.method()` — precisely the explicit form
		// the sibling arm pattern uses (`it.write-str(payload)`, cf.
		// tests/open-read.no, which already lowers correctly). Without this
		// the unbound `self` fell into the module-namespace branch below and the
		// callee became "self.write-str" -> "unknown callee self.write-str"
		// (tests/open-perm.no, open-write.no, fs-error-complete.no).
		var implicitIt ValueID = NoVal
		var armRecv ValueID = NoVal
		if rn := l.pkg.Node(recvID); rn != nil && rn.Kind == hir.KIdent &&
			l.pkg.Str(rn.S) == "self" {
			if _, bound := l.locals["self"]; !bound {
				if itv, ok := l.locals["it"]; ok {
					implicitIt = itv
				}
			}
		}
		// `<Prim>.MIN` / `<Prim>.MAX` written in RECEIVER position is a VALUE —
		// the built-in compile-time constant — not a type namespace. So
		// `i8.MAX.to-str()` must dispatch on the constant's MIR type (i64 for
		// every int64-backed width), exactly like the bare read `i8.MAX` does.
		// Without this the receiver fell into the module-namespace route below,
		// the callee came out as "i8.MAX.to-str", and codegen reported
		// "unknown callee i8.MAX.to-str" (the same spelling that works standalone
		// as `print(i8.MAX)`, so the read side was already value-shaped).
		if _, _, isTypeConst := l.typeConstantTarget(recvID); isTypeConst {
			savedRecvHint := l.typeHint
			l.typeHint = NoType
			rv := l.lowerExpr(recvID)
			l.typeHint = savedRecvHint
			if rv == NoVal {
				return "", NoVal
			}
			recvTypeName := "i64"
			if ty := l.mod.Type(l.valueTypeOf(rv)); ty != nil && ty.Raw != "" {
				recvTypeName = l.expandTypeAlias(ty.Raw)
			}
			if bm := sliceMethodBuiltin(recvTypeName, method); bm != "" {
				return bm, rv
			}
			return recvTypeName + "." + method, rv
		}
		// A bare identifier that is NOT a bound local is a MODULE namespace,
		// not a value: `number.rotate-left(t, 7)`, `net.send(fd, buf, n)`,
		// `fs.open(path)`. Lowering those as a method call tried to evaluate
		// the module name as a value and reported "unresolved identifier
		// <module>" — a large share of the remaining ident gaps. They lower to
		// a plain qualified call with NO receiver argument.
		if implicitIt == NoVal {
			if rn := l.pkg.Node(recvID); rn != nil && rn.Kind == hir.KIdent {
				if recvName := l.pkg.Str(rn.S); recvName != "" {
					if _, bound := l.locals[recvName]; !bound {
						// A normalized imported pattern keeps its payload names only
						// in the constructor condition. Resolve an explicitly mapped
						// name before the module-namespace fallback; otherwise
						// `payload.len()` becomes a receiverless `payload.len` call.
						if _, mapped := l.armPayloadNames[recvName]; mapped {
							armRecv, _ = l.enumArmFieldValue(recvName)
						}
						if armRecv == NoVal {
							if _, gbound := l.globals[recvName]; !gbound {
								// A module namespace (`fs`, `os`, `net`, ...) is NOT a
								// bound value: lower to a plain qualified call with NO
								// receiver argument. Crucially, do NOT prepend the
								// enclosing method's `self` type: inside `path.path.is-file`
								// the call `fs.is_file(self.p)` has receiver child `fs`
								// (a module), so its callee must stay `fs.is-file`. The
								// old code rewrote it to `path.path.is-file` (using self's
								// type) which resolved to the enclosing function itself ->
								// infinite recursion -> stack-overflow SIGSEGV at runtime
								// (test-path_char). The implicit-self case
								// (`regexp.regexp.emit`) is a BARE KIdent with no receiver
								// child and is handled by the KIdent branch above.
								return l.resolveModuleCallName(recvName, method), NoVal
							}
						}
						// recvName is a bound GLOBAL (e.g. a top-level `data [4]i64`
						// or `v []str`); fall through to the method-call path below
						// so it is lowered as a real receiver value, not a module.
					}
				}
			}
			// §5.1 bufio fix: `pkg.Type.method(args)` form (e.g. `bufio.reader.init(fd, buf)`).
			// The receiver node is KDot (chain `bufio.reader`) whose leftmost is a module
			// name. Previously only KIdent receivers entered the module branch above;
			// a KDot receiver fell to lowerExpr→NoVal→call silently dropped (reader.init
			// body never executed, returning zeroinitializer). Now detect the dotted
			// module namespace and route to the static method call.
			if rn := l.pkg.Node(recvID); rn != nil && rn.Kind == hir.KDot {
				if dotted := l.dotExprAsString(recvID); dotted != "" {
					// Verify the leftmost component is an unbound module name
					dotParts := strings.SplitN(dotted, ".", 2)
					baseName := dotParts[0]
					if _, bound := l.locals[baseName]; !bound {
						if _, gbound := l.globals[baseName]; !gbound {
							qualified := dotted + "." + method
							if _, ok := l.funcNames[qualified]; ok {
								return qualified, NoVal
							}
							// Try overloaded variants (mangled param types)
							if resolved := l.resolveOverloadedFuncName(qualified); resolved != qualified {
								if _, ok := l.funcNames[resolved]; ok {
									return resolved, NoVal
								}
							}
							// Fall through: might still be a valid builtin-style name
							return qualified, NoVal
						}
					}
				}
			}
		}
		// Method call: `obj.method(args)` lowers to `ReceiverType.method` with
		// the receiver passed as the FIRST argument (by pointer for
		// owned/struct receivers, matching the legacy ABI:
		//   call @str.to-bytes(%str-long* %recv, ...)).
		rv := implicitIt
		if rv == NoVal {
			rv = armRecv
		}
		if rv == NoVal {
			// The receiver is a self-contained value expression whose type is
			// intrinsic; it must NOT be lowered under the outer result-binding's
			// typeHint. A leftover option hint (e.g. `v ?i64 = arr[0].to-i64()`)
			// otherwise leaks into the receiver sub-expression and, for an index
			// receiver, the KIndex path (the KindOption typeHint check in lowerExpr,
			// see the safe-index branch) treats the read as a SAFE INDEX typed by the
			// hint rather than by the element type — so `arr[0]` (: str) is re-typed
			// i64 and the callee resolves as `i64.to-i64` / `i64.trim`, failing codegen
			// with "unknown callee" / "unsupported builtin" (net.ifconfig-list parses
			// `fields[i].to-i64()` straight off a []str). Clear the hint for the
			// receiver only — mirroring the deliberate clearing already done for the
			// index operand — then restore it so the call RESULT still coerces to the
			// binding type.
			savedRecvHint := l.typeHint
			l.typeHint = NoType
			rv = l.lowerExpr(recvID)
			l.typeHint = savedRecvHint
		}
		if rv == NoVal {
			return "", NoVal
		}
		// Receiver type name: use the nolang type of the receiver value. For a
		// `str` receiver this is "str"; for `io.writer` it is "io.writer",
		// etc. The callee is then "str.to-bytes".
		recvT := l.valueTypeOf(rv)
		recvTypeName := "str"
		if ty := l.mod.Type(recvT); ty != nil && ty.Raw != "" {
			recvTypeName = ty.Raw
		}
		// A scalar newtype (`fd = i64`) is interned as a KindInt with Raw
		// "fd"; expand it to the underlying type so the callee matches the
		// legacy method table (`i64.to-str`, not `fd.to-str`).
		recvTypeName = l.expandTypeAlias(recvTypeName)
		// Optionals wrap their inner type with a leading '?'
		// (e.g. `?i64`). A method call on the unwrapped value of an optional
		// (`v.to-str()` where v: ?i64) would otherwise form the callee
		// "?i64.to-str", which does not exist — the method table holds
		// "i64.to-str". Strip the marker so the callee matches the legacy
		// backend, which resolves optional receivers to their inner type.
		//
		// The RECEIVER VALUE must be peeled too, not just the type name. Legacy
		// stores `?T` inline as {tag, T}, so handing the whole optional to a
		// method call already yields the payload for free. MIR keeps non-scalar
		// payloads in a dedicated `%option_<elem>` struct, so the peel is only
		// explicit here: without it `r.len()` on `r ?[]byte` reached
		// emitBuiltinLen with a `%option___byte` receiver -> "unsupported receiver
		// type %option___byte" (tests/fs-struct.no).
		// `.pretty()` is the one option method that must NOT peel here: it
		// needs the WHOLE option so the inline renderer can branch on the tag
		// (ok -> payload value, nil/err -> nil). Route it to the std
		// option.pretty method, whose body is rendered inline by lowerCall.
		if method == "pretty" && ty.IsOptionRaw(recvTypeName) {
			// Marker handled by lowerCall: emit the payload / nil shape inline
			// against the ORIGINAL option receiver (no peeling, no std body).
			return "$option.pretty", rv
		}
		if ty.IsOptionRaw(recvTypeName) {
			if uv := l.unwrapOptionOperand(rv); uv != NoVal {
				rv = uv
				// Owned-string receivers (?str -> str) share their heap buffer with
				// the original option value: the unwrap is an `extractvalue` of the
				// payload, so the fresh unwrapped value aliases the option's data
				// pointer. The unwrapped value is a separate owned local (it gets
				// its own drop), while the option keeps a drop at function exit —
				// so both would free the same buffer (double free / use-after-free,
				// observed as a runtime SIGTRAP in str.replace-n's `s = parts[i]`
				// + `s.len-bytes()` / `s.byte(j)` inner loop). Clone the unwrapped
				// receiver so it owns an independent copy. String methods are
				// read-only (strings are immutable), so the clone is
				// behaviour-identical and the printed output is unchanged — the
				// clone is simply dropped alongside the original.
				if ty := l.mod.Type(l.valueTypeOf(rv)); ty != nil && ty.Kind == KindStr {
					rv = l.b.Emit(OpClone, l.b.Type("str"), []ValueID{rv}, "")
				}
				if ty := l.mod.Type(l.valueTypeOf(rv)); ty != nil && ty.Raw != "" {
					recvTypeName = ty.Raw
				}
				recvTypeName = l.expandTypeAlias(recvTypeName)
			}
		}
		recvTypeName = ty.StripOptionRaw(recvTypeName)
		// A VIEW receiver (`&T`, e.g. a struct field declared `p &point`) reads
		// through the borrow: the method is defined on the BORROWED type, so the
		// callee must be `point.sum`, not `&point.sum` ("unknown callee
		// &point.sum"). Only the NAME is stripped — the receiver VALUE stays the
		// view, which is already `T*` and is passed to `self` unchanged by
		// emitCallBody's view branch.
		recvTypeName = ty.StripViewRaw(recvTypeName)
		// A slice/array method that the builtin table supplies for a vec/array
		// receiver must be emitted as that BUILTIN, not as a call to the generic
		// stub (see sliceMethodBuiltin). Otherwise `v.len()` lowers to
		// `[]t.len` -> `_xt.len` -> `self.len` -> `[]t.len` ...: infinite
		// recursion, which is a stack-overflow SIGSEGV at runtime, not a compile
		// error. This single mis-resolution accounted for ~20 of the 37 MIR=3
		// runtime crashes in the corpus sweep.
		if bm := sliceMethodBuiltin(recvTypeName, method); bm != "" {
			return bm, rv
		}
		// Map types ([str]i64, [i64]bool, ...) have user-defined methods on the
		// concrete hashmap struct (hashmap-str-i64, hashmap-i64-bool, ...), not
		// on the [key]val form. The generic_structs pass in the legacy backend
		// instantiates hashmap-<key>-<val> from the hashmap-str-tmpl template and
		// renames all methods accordingly. Without this mapping, m.len() on a
		// [str]i64 map searched for "[str]i64.len" which does not exist, falling
		// through to canonSliceRecv → "[]t.len" → "unknown callee" (or worse,
		// before the map guard was added, dispatching to the str-len builtin on
		// an i64 receiver). The naming convention is:
		//   [key]val → hashmap-<key>-<val>
		// e.g. [str]i64 → hashmap-str-i64, [i64]bool → hashmap-i64-bool.
		if mt := l.mod.tyOf(recvTypeName); mt.IsMap() {
			k, v := mt.Key.Raw(), mt.Elem.Raw()
			// Match the legacy generic_structs naming: the value type is sanitised
			// (e.g. []str → slice_str) so hashmap-str-[]str becomes
			// hashmap-str-slice_str. Key types in the corpus are always scalar
			// (str/i64/bool) and need no sanitisation.
			vSan := strings.ReplaceAll(v, "[]", "slice_")
			hashmapName := "hashmap-" + k + "-" + vSan
			hashmapCallee := hashmapName + "." + method
			if _, ok := l.funcNames[hashmapCallee]; ok {
				return hashmapCallee, rv
			}
		}
		// A CONCRETE slice method (`[]byte.slice`, `[]char.to-str`, `[]ord.asc`,
		// `[]str.join`, ...) is a real function with a real body, defined by the std
		// library for that element type. It must win over the canonicalised `[]t.m`
		// form: canonSliceRecv is a fallback for GENERIC slice methods (`[]t.len`),
		// and it maps unconditionally, so `buf.slice(0, n)` on a `[]byte` became the
		// non-existent `[]t.slice` -> "unknown callee []t.slice"
		// (tests/mem-safety/bug15-read-dowhile-copyfile.no). Preferring the concrete
		// name also matches the legacy backend, which tries `[]<elem>.m` before the
		// `_x<elem>.m` / generic candidates.
		concrete := recvTypeName + "." + method
		if _, ok := l.funcNames[concrete]; ok {
			return concrete, rv
		}
		// Monomorphized slice/array methods are registered under the transpiler's
		// concrete mangled receiver name ([]byte.fill -> _xbyte.fill). Prefer that
		// definition before falling back to the generic []t method namespace.
		mangled := sliceMangledName(recvTypeName) + "." + method
		if _, ok := l.funcNames[mangled]; ok {
			return mangled, rv
		}
		// Union-method dispatch (bug #85): a method declared on a union type
		// (e.g. `num.clamp`, `int.div`, `float.is-nan`, `num.sign`) is
		// monomorphized by the front end into per-member variants
		// (`num.clamp__i64`, ...) PLUS a union-level TEMPLATE
		// (`num.clamp__num_TEMPLATE`) whose `self`/`params`/`result` carry the
		// UNION type itself. When the receiver is a union-typed value (not a
		// statically-known member) the call site keeps the bare
		// `union.method` name, which never matches a registered function. Route
		// it to the template so the union value flows through directly — MIR
		// supports union-typed locals/params/results, so the template body
		// (which operates on `self: num`) lowers correctly.
		//
		// The template name is `<union>.<method>__<union>_TEMPLATE`. Try both
		// the fully-qualified receiver type and its bare tail (module prefix
		// variants) since either may be the registered HIR fn name.
		if tmpl := l.unionTemplateCallee(recvTypeName, method); tmpl != "" {
			return tmpl, rv
		}
		// Union-method COPY dispatch on a concrete receiver (counterpart of the
		// block above). monomorphizeUnions registers every per-member copy under
		// the DECLARING union (`num.clamp__i64`), but the call-site rewrite
		// (rewriteUnionCallExpr, DotExpression branch) can only append
		// `__<member>` to the method name — it has no way to retarget the
		// receiver. A receiver whose static type IS the member therefore asks for
		// `i64.clamp__i64`, a name that was never generated: `x.clamp(1, 10)` on
		// an `i64` died with "unknown callee i64.clamp__i64"
		// (tests/number-div-mod-clamp.no). Resolve the copy by its registered
		// name instead.
		if copy := l.unionMethodCopyCallee(recvTypeName, method); copy != "" {
			return copy, rv
		}
		return canonSliceRecv(concrete), rv
	}
	return "", NoVal
}

// unionTemplateCallee returns the monomorphized union-template callee name for
// a method call on a union-typed receiver, or "" when none matches. See the
// bug #85 note in resolveCallee.
func (l *lowerer) unionTemplateCallee(recvTypeName, method string) string {
	if recvTypeName == "" || method == "" {
		return ""
	}
	candidates := []string{
		recvTypeName + "." + method + "__" + recvTypeName + "_TEMPLATE",
	}
	// Also try the bare tail of a module-qualified receiver type
	// (e.g. `number.num` -> `num`), in case the HIR registered the template
	// under the unqualified union name.
	if idx := strings.LastIndex(recvTypeName, "."); idx >= 0 {
		short := recvTypeName[idx+1:]
		if short != recvTypeName {
			candidates = append(candidates, short+"."+method+"__"+short+"_TEMPLATE")
		}
	}
	for _, c := range candidates {
		if _, ok := l.funcNames[c]; ok {
			return c
		}
	}
	return ""
}

// unionMethodCopyCallee returns the monomorphized copy of a union method for a
// receiver whose static type is one of the union's members, or "" when none
// matches. See the "Union-method COPY dispatch" note in resolveCallee.
//
// The lookup is deliberately narrow so it can never hijack an unrelated
// function that merely ends in `__<member>`:
//   - the receiver must BE that member (same name, or module-qualified
//     `mod.member`); `[]bigint` must not match `bigint`;
//   - the owner must still carry the union template symbol
//     `<owner>.<base>__<owner>_TEMPLATE`, i.e. the copy really came out of
//     monomorphizeUnions;
//   - an ambiguous match (two owners producing the same copy suffix) is
//     rejected, leaving the original diagnostic in place.
func (l *lowerer) unionMethodCopyCallee(recvTypeName, method string) string {
	i := strings.LastIndex(method, "__")
	if i <= 0 || i+2 >= len(method) {
		return ""
	}
	base, member := method[:i], method[i+2:]
	if recvTypeName != member && !strings.HasSuffix(recvTypeName, "."+member) {
		return ""
	}
	found := ""
	for fn := range l.funcNames {
		if !strings.HasSuffix(fn, "."+base+"__"+member) {
			continue
		}
		owner := strings.TrimSuffix(fn, "."+base+"__"+member)
		if owner == "" {
			continue
		}
		if _, ok := l.funcNames[owner+"."+base+"__"+owner+"_TEMPLATE"]; !ok {
			continue
		}
		if found != "" {
			return ""
		}
		found = fn
	}
	return found
}

// unionTemplateCalleeFromName resolves a bare `union.method` callee name (e.g.
// `number.int.div`, as produced by the checker for a method call on a
// union-typed receiver) to its monomorphized union-template function. See the
// bug #85 note in resolveCallee.
func (l *lowerer) unionTemplateCalleeFromName(name string) string {
	if i := strings.LastIndex(name, "."); i > 0 {
		recvTypeName := name[:i]
		method := name[i+1:]
		return l.unionTemplateCallee(recvTypeName, method)
	}
	return ""
}

// sliceMethodBuiltin reports the BARE builtin method name to use for a
// slice/array-receiver method call, or "" when the ordinary qualified call
// must be kept.
//
// Why it exists: nolang materializes a generic slice method as a chain of
// compiler-generated forwarding stubs with no real body —
//
//	[]i64.len  ->  _xi64.len  ->  self.len
//	                             ^ canonSliceRecv -> "[]t.len"
//	[]t.len    ->  _xt.len    ->  self.len  -> "[]t.len"  (cycle!)
//
// `[]t.len` is a real function in the HIR package, so codegen prefers it over
// the bare-name builtin `len` (ForwardFunc vec-len) and emits a self-recursive
// call. Because the chain is generic it is invisible at the call site: the
// only symptom is a runtime stack overflow.
//
// Resolution rule (deliberately narrow so it can never shadow user code):
//   - receiver must be a slice `[]T` or fixed array `[N]T`;
//   - an EXACT `[]t.<method>` builtin entry (vec.push, []t.pop, ...) already
//     routes correctly, so keep the qualified name;
//   - otherwise, if the bare `<method>` is a vec/array-receiver builtin with a
//     ForwardFunc, return it so codegen emits the builtin inline.
func sliceMethodBuiltin(recvTypeName, method string) string {
	if recvTypeName == "" || method == "" {
		return ""
	}
	// Map types like [str]i64 also start with '[', but they are NOT slices —
	// their .len() / .put() / .get() etc. are user-defined methods, not
	// builtins. Without this guard, m.len() on a [str]i64 map was dispatched
	// to the str-len builtin, which then rejected the i64 (opaque handle)
	// receiver with "unsupported receiver type i64".
	if syntaxPool.Parse(recvTypeName).IsMap() {
		return ""
	}
	if !ty.IsContainerRaw(recvTypeName) {
		return ""
	}
	if bm := builtin.FindBuiltinMethod("[]t." + method); bm != nil {
		return ""
	}
	// NOTE: FindBuiltinMethod returns the FIRST entry with that method name,
	// which for `len` is the str one (ForwardFunc str-len) — the vec entry
	// (ForwardFunc vec-len) is registered later. A slice receiver must get the
	// vec/array entry, so scan for the receiver kind explicitly.
	for i := range builtin.BuiltinMethodList {
		bm := &builtin.BuiltinMethodList[i]
		if bm.MethodName != method || bm.ForwardFunc == "" {
			continue
		}
		if bm.ReceiverType == builtin.ReceiverVec || bm.ReceiverType == builtin.ReceiverArr {
			return method
		}
	}
	return ""
}

// variantCtorOptType derives the ?T result type of an option-variant
// constructor call (`err(x)` / `ok(x)` / `some(x)`). It prefers the LHS/context
// type hint when that is an option (e.g. `x3 ?str = err('msg')` publishes
// `?str` via lowerAssignNode), and otherwise derives `?<elem>` from the single
// payload argument's type. Returns NoType when neither is available, so the
// caller falls through to the (incorrect) generic path and surfaces a
// diagnostic instead of building a malformed option.
func (l *lowerer) variantCtorOptType(argv []ValueID) TypeID {
	if ht := l.typeHint; ht != NoType && ht != l.voidType {
		if tt := l.mod.Type(ht); tt != nil && tt.Kind == KindOption {
			return ht
		}
	}
	if len(argv) > 0 {
		at := l.valueTypeOf(argv[0])
		if at != NoType && at != l.voidType {
			if at2 := l.mod.Type(at); at2 != nil && at2.Raw != "" {
				if ot := l.b.Type("?" + at2.Raw); ot != l.voidType {
					return ot
				}
			}
		}
	}
	return NoType
}

// namedFormatKind describes how a print-family callee consumes its format
// string: which stream it writes to, whether a trailing newline is appended,
// and whether it RETURNS the formatted string instead of writing it.
type namedFormatKind struct {
	stderr  bool
	newline bool
	retStr  bool
}

// namedFormatFns mirrors llvm.shouldInterceptNamedFormat: exactly these
// builtins perform {name:spec} substitution. `println` is deliberately ABSENT
// — the legacy table does not list it either, so `println('x={n}')` prints the
// braces literally in both backends.
var namedFormatFns = map[string]namedFormatKind{
	"print":   {newline: true},
	"eprint":  {stderr: true, newline: true},
	"printf":  {},
	"eprintf": {stderr: true},
	"format":  {retStr: true},
	"sprintf": {retStr: true},
}

// isPrintFamilyCallee reports whether callee is one of the builtins that
// perform named-format substitution (possibly `fmt.`-qualified). A method call
// such as `w.print(...)` is NOT one of them.
func isPrintFamilyCallee(callee string) bool {
	base := callee
	if i := strings.LastIndex(base, "."); i >= 0 {
		if base[:i] != "fmt" {
			return false
		}
		base = base[i+1:]
	}
	_, ok := namedFormatFns[base]
	return ok
}

// removedPrintfHint is the migration hint for the removed print-family builtins
// printf / eprintf, used by the lowering backstop in lowerNamedFormat.
//
// ⚠️ Keep the wording in sync with checker.removedPrintfBuiltins — that map is
// the PRIMARY gate (it runs first and produces the nice source-located error);
// this copy only fires if a call site somehow reaches lowering without passing
// the checker. mir cannot import checker (layering), hence the duplication.
func removedPrintfHint(name string) string {
	switch name {
	case "printf":
		return "printf() is removed; use print(...) for stdout with a newline, or io.out(...) for stdout without one"
	case "eprintf":
		return "eprintf() is removed; use eprint(...) for stderr with a newline, or io.err(...) for stderr without one"
	}
	return name + "() is removed"
}

// formatStringHasField reports whether `s` really is a named-format string,
// i.e. it parses as one AND carries at least one {name} / {name:spec} field.
// The cheap `Contains` pre-tests matter: an ordinary brace-bearing literal
// (JSON, a code template, `{}` in an embedded source) is NOT a format string,
// and treating it as one used to force a whole-module fallback.
func formatStringHasField(s string) bool {
	if !strings.Contains(s, "{") || !strings.Contains(s, "}") {
		return false
	}
	segs, err := parser.ParseFormatString(s)
	if err != nil {
		return false
	}
	for _, sg := range segs {
		if sg.Field != nil {
			return true
		}
	}
	return false
}

// reportUnloweredInterp records the "this really is a format string, but
// nothing substituted its fields" diagnostic for a string literal that is
// being emitted verbatim as a print-family argument. Emitting the raw text
// there would be silently wrong, so it has to stay an error — which is why it
// is shared by the bare-literal emit site and the folded-concat one (see
// foldStrConcat / reportUnloweredInterpLeaves).
func (l *lowerer) reportUnloweredInterp(s string) {
	// Nolang string interpolation (`print('x={expr}')`) is substituted ONLY
	// at a print-family call site; see lowerNamedFormat. Everything else
	// (`s = 'x={n}'`, a struct field, an argument to a user function) emits
	// the braces literally — verified against the legacy backend, whose
	// named-format interception is reachable solely from callFmt.
	if l.inPrintArgs > 0 && formatStringHasField(s) {
		l.unsupported(l.curFuncName(), "interp", "string interpolation not lowered: "+interpPreview(s))
	}
}

// foldStrConcat returns the compile-time value of the string expression at HIR
// node `id` when every part of it is a string LITERAL: either the literal
// itself, or a `+`/`-` concatenation whose BOTH sides fold. Nolang concatenates
// strings with `-` (and `+`), so `format('a=' - '{x}')` is the compile-time
// constant `format('a={x}')`.
//
// Why it has to happen before anything is lowered: the named-format
// interception below reads the format string out of ONE literal argument, so a
// format string assembled from pieces used to reach the generic path; the
// `{x}` fragment then hit KStrLit lowering while `inPrintArgs > 0` and was
// reported as "interp: string interpolation not lowered" — a hard compile
// error for code that is perfectly well-defined.
//
// The second result says whether any literal PART is itself a format string.
// It is what keeps the fold from inventing interpolation: `'{' - 'x}'` joins
// into `{x}`, but the author wrote two pieces of ordinary text, so treating
// the join as a format string would silently change what the program prints.
// Only a part that already carries a {field} marks the whole thing as
// "meant to be interpolated".
//
// `ok` is false for anything that is not literal-only (a variable, a call, a
// char/int operand, `str * n` repeat, ...), so no caller ever substitutes a
// guess for a runtime value.
func (l *lowerer) foldStrConcat(id int32) (s string, hasField bool, ok bool) {
	n := l.pkg.Node(id)
	if n == nil {
		return "", false, false
	}
	switch n.Kind {
	case hir.KStrLit:
		s = l.pkg.Str(n.S)
		return s, formatStringHasField(s), true
	case hir.KInfix:
		// Only concatenation. `*` is string REPEAT (`s * n`) and every other
		// operator is not a string operation at all — none of them fold.
		switch l.pkg.Str(n.S) {
		case "-", "+":
		default:
			return "", false, false
		}
		var parts [2]int32
		i := 0
		for _, c := range l.pkg.Children(id) {
			if i < 2 {
				parts[i] = c
				i++
			}
		}
		if i != 2 {
			return "", false, false
		}
		ls, lf, ok := l.foldStrConcat(parts[0])
		if !ok {
			return "", false, false
		}
		rs, rf, ok := l.foldStrConcat(parts[1])
		if !ok {
			return "", false, false
		}
		return ls + rs, lf || rf, true
	}
	return "", false, false
}

// reportUnloweredInterpLeaves applies reportUnloweredInterp to every string
// literal inside a literal-only concatenation, so a folded constant is judged
// by its PARTS and not by the joined text. `'{' - 'x}'` joins into `{x}`, but
// neither part is a format string, so printing it verbatim is correct — while
// `'{x}'` on its own (or `'{x}' - 'a' - n`) still has to be refused, because
// there the braces really were meant to be substituted.
func (l *lowerer) reportUnloweredInterpLeaves(id int32) {
	n := l.pkg.Node(id)
	if n == nil {
		return
	}
	switch n.Kind {
	case hir.KStrLit:
		l.reportUnloweredInterp(l.pkg.Str(n.S))
	case hir.KInfix:
		for _, c := range l.pkg.Children(id) {
			l.reportUnloweredInterpLeaves(c)
		}
	}
}

// formatSegmentsOf parses a candidate named-format string: it must carry a
// `{`/`}` pair, parse cleanly as a format string, and contain at least one
// {name[:spec]} FIELD. Returns false for an ordinary brace-bearing literal
// (JSON, a code template, `{}` in an embedded source), which is NOT a format
// string — the cheap Contains pre-tests keep such literals from forcing a
// ParseFormatString call (and from being treated as templates).
func formatSegmentsOf(s string) ([]parser.FormatSegment, bool) {
	if !strings.Contains(s, "{") || !strings.Contains(s, "}") {
		return nil, false
	}
	segs, err := parser.ParseFormatString(s)
	if err != nil {
		return nil, false
	}
	for _, sg := range segs {
		if sg.Field != nil {
			return segs, true
		}
	}
	return nil, false
}

// formatTemplateOf folds the argument at HIR node `id` into a named-format
// TEMPLATE, returning its source text and parsed segments. It folds a
// literal-only concatenation (`'a=' - '{x}'`) so the interception sees the
// whole string, but requires — via foldStrConcat's hasField — that some PART
// already carries a {field}, so a join of ordinary text fragments that merely
// looks brace-shaped (`'{' - 'x}'`) is left alone.
func (l *lowerer) formatTemplateOf(id int32) (string, []parser.FormatSegment, bool) {
	s, hasField, ok := l.foldStrConcat(id)
	if !ok || !hasField {
		return "", nil, false
	}
	segs, ok := formatSegmentsOf(s)
	if !ok {
		return "", nil, false
	}
	return s, segs, true
}

// lowerNamedFormat lowers a print-family call that carries a named-format
// string with {name} / {name:spec} fields. It mirrors the legacy path
// (llvm.callNamedFormat) in the respects that matter for output equality:
//
//   - interception happens ONLY for a print-family callee, and only for an
//     argument that really is a literal template; and
//   - each literal segment is written verbatim, each field is rendered by the
//     std fmt-* helper (fmt-int / fmt-uint / fmt-f64 / fmt-str / fmt-bool),
//     and print/eprint append a single trailing newline.
//
// Returns false when the call is not a named-format call (or the format string
// parses but has no fields), so the generic path handles it. Returns true when
// the call was lowered — or when it deliberately refused to lower and recorded
// an "interp" fallback diagnostic, because emitting the un-substituted text
// would be silently wrong.
//
// print/eprint accept MULTIPLE arguments, and each string LITERAL among them is
// a template in its own right (`print('result={val}', 42, 'result={val}')`).
// A literal is NOT a C-style format string describing the other arguments: the
// fields resolve against the enclosing scope at this call site, and every other
// argument is printed by the ordinary variadic path — see
// lowerNamedFormatMulti.
func (l *lowerer) lowerNamedFormat(callee string, n *hir.Node, recvV ValueID) (bool, ValueID) {
	base := callee
	if i := strings.LastIndex(base, "."); i >= 0 {
		if base[:i] != "fmt" {
			return false, NoVal
		}
		base = base[i+1:]
	}
	k, ok := namedFormatFns[base]
	if !ok {
		return false, NoVal
	}
	// printf / eprintf are REMOVED. The names stay in the symbol table so the
	// call still resolves, but calling one is rejected by the checker
	// (ValidateDeprecatedPrintf) with a migration hint — this is the backstop
	// for a call site that reached lowering anyway. It must refuse here rather
	// than fall through to the generic path, whose diagnostics name neither the
	// builtin nor the fix ("unknown callee fmt-int in func main" for a field
	// argument, "unsupported builtin printf" for a plain one). Note it sits
	// BEFORE the zero-argument early return: `printf()` is still a call.
	//
	// The one shape that must NOT be caught: a program that DEFINES its own
	// printf (notools/src/printf.no implements POSIX printf(1)). A qualified
	// call `printf.printf()` passes the checker (only bare printf / fmt.printf
	// are deprecated names) but the `#`-use merge collapses it to the bare
	// callee "printf" by lowering time. funcNames is the exact table the
	// generic path will use to emit the call, so deferring to it keeps the
	// backstop aimed at the removed builtin — the stub in std/fmt.no has an
	// EMPTY body, a user function never does.
	if base == "printf" || base == "eprintf" {
		if l.userFuncBody(callee) {
			return false, NoVal
		}
		l.unsupported(l.curFuncName(), "deprecated", removedPrintfHint(base))
		return true, NoVal
	}
	args := l.slotArgs(n.Id, "arg")
	if len(args) == 0 {
		// `print()` / `eprint()` — nothing to substitute.
		return false, NoVal
	}
	// format()/sprintf() RETURN the formatted string instead of writing it, so
	// they keep the single-format-string form they always had.
	if k.retStr {
		s, segs, ok := l.formatTemplateOf(args[0])
		if !ok {
			// Not a named-format TEMPLATE. If the argument is still a
			// compile-time string literal (e.g. `format('plain')`), it is a
			// legal call that simply returns itself — emit the literal verbatim
			// instead of falling through to the generic path, whose builtin
			// emit for `format` is unsupported. A genuinely non-literal argument
			// (`format(var)` / `format(format(...))`) keeps reporting the
			// unsupported-builtin diagnostic.
			if lit, _, lok := l.foldStrConcat(args[0]); lok {
				strT := l.b.Type("str")
				return true, l.b.EmitStr(OpConst, strT, lit, "")
			}
			return false, NoVal
		}
		// format()/sprintf() CONCATENATE the segments into one str result.
		return l.lowerNamedFormatResult(segs, s)
	}
	// print / eprint.
	if len(args) == 1 {
		_, segs, ok := l.formatTemplateOf(args[0])
		if !ok {
			return false, NoVal
		}
		return l.lowerNamedFormatStream(k, segs)
	}
	return l.lowerNamedFormatMulti(callee, n, recvV, args)
}

// lowerNamedFormatStream writes the segments of a named-format string to the
// stream named by k (stdout/stderr, with or without a trailing newline). Each
// literal segment is written verbatim and each {field} is rendered by the
// matching std fmt-* helper.
func (l *lowerer) lowerNamedFormatStream(k namedFormatKind, segs []parser.FormatSegment) (bool, ValueID) {
	writeFn := "$print_str"
	nlFn := "$print_nl"
	if k.stderr {
		writeFn = "$eprint_str"
		nlFn = "$eprint_nl"
	}
	for _, sg := range segs {
		if sg.Field == nil {
			if sg.Literal == "" {
				continue
			}
			lit := l.b.EmitStr(OpConst, l.b.Type("str"), sg.Literal, "")
			l.b.EmitVoid(OpCall, []ValueID{lit}, writeFn)
			continue
		}
		v, ok := l.lowerFormatField(sg.Field)
		if !ok {
			// lowerFormatField already recorded the fallback diagnostic.
			return true, NoVal
		}
		l.b.EmitVoid(OpCall, []ValueID{v}, writeFn)
	}
	if k.newline {
		l.b.EmitVoid(OpCall, nil, nlFn)
	}
	return true, NoVal
}

// lowerNamedFormatMulti lowers a MULTI-argument print/eprint call whose
// arguments include at least one literal template, e.g.
//
//	print('result={val}', 42, 'result={val}')
//
// Each string LITERAL argument is a template in its own right: its
// {name:spec} fields are substituted from the enclosing scope at this call
// site, exactly as in the single-argument form. A literal is NOT a C-style
// format string describing the other arguments — `print('x={a}', b)` prints the
// substituted template and then b; it does not format b into the template.
// Non-literal arguments keep the ordinary variadic print behaviour (a space
// between arguments, one trailing newline), so `print('a={n}', 42)` yields
// `a=7 42`.
//
// Interception happens ONLY when at least one argument really is a literal
// template. A call with no template (`print(a, b, c)`) returns false and falls
// through to the generic path, whose output is unchanged.
func (l *lowerer) lowerNamedFormatMulti(callee string, n *hir.Node, recvV ValueID, args []int32) (bool, ValueID) {
	tmpl := map[int32][]parser.FormatSegment{}
	src := map[int32]string{}
	for _, a := range args {
		s, segs, ok := l.formatTemplateOf(a)
		if !ok {
			continue
		}
		tmpl[a] = segs
		src[a] = s
	}
	if len(tmpl) == 0 {
		return false, NoVal
	}
	// A template is consumed as SOURCE TEXT, so it must not be lowered as an
	// ordinary literal — that would both waste work and trip the
	// "interpolation not lowered" diagnostic (the literal sits inside a
	// print-family call, which is exactly when that diagnostic fires). The
	// replacement value is built LAZILY, when the argument's turn comes, so
	// left-to-right evaluation order — and therefore side-effect order — is the
	// same as the generic path's.
	bad := false
	pre := func(nodeID int32) (ValueID, bool) {
		segs, ok := tmpl[nodeID]
		if !ok {
			return NoVal, false
		}
		_, v := l.lowerNamedFormatResult(segs, src[nodeID])
		if v == NoVal {
			bad = true
		}
		return v, true
	}
	l.enqueueCallee(callee)
	l.inPrintArgs++
	savedWrap := l.wrapPrintArgs
	l.wrapPrintArgs = true
	argv := l.lowerCallArgsWith(n, recvV, callee, pre)
	l.inPrintArgs--
	l.wrapPrintArgs = savedWrap
	if bad {
		// lowerNamedFormatResult already recorded the fallback diagnostic.
		return true, NoVal
	}
	if len(argv) == 0 {
		return true, NoVal
	}
	// The built templates arrive as ordinary `str` values, so the generic
	// variadic print/eprint path does the spacing and the trailing newline.
	l.b.EmitVoid(OpCall, argv, callee)
	return true, NoVal
}

// lowerNamedFormatResult builds the str RESULT of format()/sprintf() by folding
// every rendered segment with the synthetic $str_concat helper (legacy folds the
// same way in callNamedFormat via concatStrLongPtrs). A single segment is
// returned as-is; an empty format string yields an empty str constant.
func (l *lowerer) lowerNamedFormatResult(segs []parser.FormatSegment, src string) (bool, ValueID) {
	strT := l.b.Type("str")
	var pieces []ValueID
	for _, sg := range segs {
		if sg.Field == nil {
			if sg.Literal == "" {
				continue
			}
			pieces = append(pieces, l.b.EmitStr(OpConst, strT, sg.Literal, ""))
			continue
		}
		v, ok := l.lowerFormatField(sg.Field)
		if !ok {
			// lowerFormatField already recorded the fallback diagnostic.
			return true, NoVal
		}
		pieces = append(pieces, v)
	}
	if len(pieces) == 0 {
		return true, l.b.EmitStr(OpConst, strT, "", "")
	}
	acc := pieces[0]
	for _, p := range pieces[1:] {
		dsts := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{acc, p}, "$str_concat")
		if len(dsts) == 0 {
			l.unsupported(l.curFuncName(), "interp", "format() concat produced no result: "+interpPreview(src))
			return true, NoVal
		}
		acc = dsts[0]
	}
	return true, acc
}

// lowerFormatField renders one {name[:spec]} field into a str value by calling
// the matching std fmt-* helper. It handles only fields whose name is a simple
// identifier bound in the current function or as a module global — an
// expression field (`{hash[i]:02x}`) is source text that can no longer be
// parsed here, so it is refused with an "interp" fallback diagnostic.
func (l *lowerer) lowerFormatField(f *parser.FormatField) (ValueID, bool) {
	if f == nil || f.Name == "" {
		l.unsupported(l.curFuncName(), "interp", "empty format field")
		return NoVal, false
	}
	v, ok := l.lookupFormatValue(f.Name)
	if !ok {
		l.unsupportedFormatField(f.Name)
		return NoVal, false
	}
	// A bare field `{x}` (no `:spec`) renders through .pretty(), so str keeps
	// its single quotes, char uses double quotes, and an option renders its
	// payload value for ok / "nil" for nil / err.pretty() for err — including
	// `?no`, whose ok arm is unreachable but whose err box is very much real.
	// A field WITH a spec keeps the fmt-* path below because numeric specs
	// must see the raw value.
	if f.Parsed == nil && l.prettyAvailable(v) {
		if pv := l.valueToPretty(v); pv != NoVal {
			return pv, true
		}
		return NoVal, false
	}
	// A bare field in an isolated lowering (Go unit tests, snippet tools) may
	// have no `.pretty()` callee registered at all. Keep the historical fmt-*
	// path there instead of turning the field into a hard failure — those
	// tests are about format/concat/codegen mechanics, not about std pretty
	// rendering, and the new semantics are covered by test-std/src/pretty.no.
	// A format field whose value is an `?T` option must be PEELED before it
	// reaches a fmt-* helper, because the helpers are typed on the payload
	// (fmt-str takes a %str-long, fmt-int an i64) and never on the option.
	//
	// The option case is the common one, not a corner: the parser types a
	// match arm's synthetic `it` binding as the option's PAYLOAD
	// (`let it=matched t=str` for an `ok ->` arm of a `?str` match — see
	// buildItBindingForArm), but the let-lowering deliberately refuses to peel
	// an OWNED payload, so `it` keeps the whole %option end-to-end. `print(it)`
	// is fine (emitCall has a dedicated option-print path), but
	// `print('{it} is installed')` lowered the field straight into fmt-str and
	// emitted `store %str-long %lv<option>` -> LLVM verifier "defined with
	// type '%option' ... but expected '%str-long'" (nonpm cmd-why).
	//
	// Mirror the optional-RECEIVER unwrap in resolveCallee: extractvalue the
	// payload, and CLONE an owned payload so the temp owns an independent
	// buffer — the unwrapped value aliases the option's data pointer, and the
	// option keeps its own drop, so sharing would free the same bytes twice.
	if t := l.mod.Type(l.valueTypeOf(v)); t != nil && t.Kind == KindOption {
		if uv := l.unwrapOptionOperand(v); uv != NoVal {
			v = uv
			if ty := l.mod.Type(l.valueTypeOf(v)); ty != nil && ty.Kind == KindStr {
				v = l.b.Emit(OpClone, l.b.Type("str"), []ValueID{v}, "")
			}
		}
	}
	// Aggregates (struct / map / slice / array) auto-stringify through to-str,
	// exactly like print(). This lifts the legacy "format field type ... not
	// lowered" refusal for slice/struct.
	if ty := l.mod.Type(l.valueTypeOf(v)); ty != nil {
		switch ty.Kind {
		case KindStruct, KindMap, KindSlice, KindArray:
			if sv := l.valueToStr(v); sv != NoVal {
				return sv, true
			}
		}
	}
	raw := ""
	if t := l.mod.Type(l.valueTypeOf(v)); t != nil {
		raw = t.Raw
	}
	raw = ty.StripOptionRaw(raw)
	// 128-bit integers render through the native str_from_i128/u128 helpers, not
	// fmt-int (which is i64-only and would truncate the value to 64 bits).
	if raw == "i128" || raw == "u128" {
		if sv := l.int128ToStr(v, raw, l.b.Type("str")); sv != NoVal {
			return sv, true
		}
	}
	fn := ""
	switch {
	case raw == "str":
		fn = "fmt-str"
	// `f32` 在 MIR 以 double 承載（無獨立 f32 型別），所以也走 fmt-f64。
	// 漏列會讓 `print('{g}')`（g 為 f32）撞上
	// "unsupported construct ... format field type f32 not lowered"。
	case raw == "f64" || raw == "f32" || raw == "float" || raw == "double":
		fn = "fmt-f64"
	case raw == "bool":
		// std fmt-bool renders "true"/"false" (and honours the format spec,
		// e.g. `{b:>6}`), agreeing with print(b), `'b=' - b` and b.to-str().
		// fmt-int — the branch that would otherwise catch bool, since
		// isIntegerMIRType accepts it — renders the i1 representation as
		// "1"/"0".
		fn = "fmt-bool"
	case raw == "" || strings.HasPrefix(raw, "option") || strings.HasPrefix(raw, "[]") ||
		ty.IsContainerRaw(raw) || strings.Contains(raw, "{"):
		// Container / option / unknown: legacy has no fmt-* helper for these
		// either (it routes them through .to-str or emits ""). Refuse instead
		// of guessing.
		l.unsupported(l.curFuncName(), "interp", "format field type "+raw+" not lowered")
		return NoVal, false
	case isIntegerMIRType(raw):
		// Integer (i8..i64, u8..u64, byte, int, ...) and bool. The unsigned renderings
		// (b/o/x/X/p) go through fmt-uint, everything else through fmt-int —
		// exactly llvm.dispatchFmtCall.
		fn = "fmt-int"
		if f.Parsed != nil {
			switch f.Parsed.Type {
			case 'b', 'o', 'x', 'X', 'p':
				fn = "fmt-uint"
			}
		}
	default:
		// Structs (regexp, user types) and anything else unrecognised: there is
		// no fmt-* helper for them. The old `default:` branch assumed "not one
		// of the special cases ⇒ integer" and handed a %struct value to
		// fmt-int, which produced invalid IR ("'%lv' defined with type
		// '%regexp_regexp' but expected 'i64'") instead of a clean refusal.
		// Refusing lets the caller fall back rather than emit garbage.
		l.unsupported(l.curFuncName(), "interp", "format field type "+raw+" not lowered")
		return NoVal, false
	}
	l.enqueueCallee(fn)
	strT := l.b.Type("str")
	specV := l.b.EmitStr(OpConst, strT, f.Spec, "")
	argV := v
	if fn == "fmt-int" || fn == "fmt-uint" {
		// fmt-int / fmt-uint take an i64; widen a narrower integer so the
		// out-parameter store is not a type mismatch.
		if i64T := l.b.Type("i64"); l.valueTypeOf(v) != i64T {
			if lt := l.mod.Type(l.valueTypeOf(v)); lt != nil && isIntegerMIRType(lt.Raw) && lt.Raw != "i64" {
				argV = l.b.Emit(OpCast, i64T, []ValueID{v}, "")
			}
		}
	}
	dsts := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{argV, specV}, fn)
	if len(dsts) == 0 {
		l.unsupported(l.curFuncName(), "interp", "fmt call "+fn+" produced no result")
		return NoVal, false
	}
	return dsts[0], true
}

// fmtIndexFieldRe matches a container element read `path[key]`, where path is
// a bare identifier or a chained field/method path (`{a.b[i]}`, `{e.msg[0]}`)
// and the key is a quoted string (`{m['k']}`, `{m["k"]}`), an integer
// constant, or a bound identifier. The base is deliberately a general path:
// lookupFormatValue recurses on it, so chained shapes lower by peeling one
// suffix at a time. The key text is re-read from the field name (see the index
// branch) rather than captured, so an EMPTY key (`{m[”]}`) stays
// distinguishable from a numeric/identifier one.
var fmtIndexFieldRe = regexp.MustCompile(`^(.+)\[(?:'[^']*'|"[^"]*"|[A-Za-z_][A-Za-z0-9_-]*|[0-9]+)\]$`)

// fmtMethodFieldRe matches a zero-argument method call on a path:
// `ident.method()` (e.g. `{content.len-bytes()}`) or a chained receiver
// (`{it.msg.len()}`, `{res.rows[0].to-str()}`). This covers all the `.len()`,
// `.len-bytes()`, `.to-str()` calls that appear in debug print statements. Only
// NO-ARGUMENT methods are supported — the format field syntax has no way to
// express arguments, and any method that takes args would need a full re-parse.
//
// The trailing `()` keeps this pattern disjoint from fmtDotFieldRe (a field name
// never contains `(`), so the order the caller tries them in does not matter.
var fmtMethodFieldRe = regexp.MustCompile(`^(.+)\.([A-Za-z_][A-Za-z0-9_-]*)\(\)$`)

// fmtDotFieldRe matches a single property/field read on a path: `ident.field`
// (e.g. `{img.width}`, `{resolved.len}`) and chained reads (`{a.b.c}`,
// `{it.msg}`). Struct fields and the container properties `.len` / `.cap` both
// land here — lowerFieldReadOn dispatches on the receiver's kind (and on
// whether the property names a method of a user-defined type).
var fmtDotFieldRe = regexp.MustCompile(`^(.+)\.([A-Za-z_][A-Za-z0-9_-]*)$`)

// lookupFormatValue resolves the value a {name} format field refers to.
//
// A field name is SOURCE TEXT (`hash[i]`, `content.len-bytes()`), and MIR sees
// only HIR — there is no parser left at this stage, so a general expression
// field cannot be lowered and is refused (legacy re-parses it with
// lexer+parser+checker, which is not available here). Three suffix shapes are
// supported, each peeling ONE suffix off the name and recursing into what is
// left — which is what makes chained paths such as `{it.msg.len()}`,
// `{a.b[0]}` or `{res.field.to-str()}` lower without a re-parse:
//
//   - `[index]` (e.g. `{hash[i]:02x}`, `{e.f0[0]}`) — container element read,
//     lowered to OpIndex. The key may be an integer constant, a bound
//     identifier, or a QUOTED string (`{m['k']}`); a map base takes it as a
//     key lookup (specialised `.get`, returning `?V`) instead of OpIndex.
//   - `.method()` (e.g. `{content.len-bytes()}`, `{it.msg.len()}`) —
//     zero-argument method call, lowered to OpCall with the receiver as the
//     first argument.
//   - `.field` (e.g. `{img.width}`, `{resolved.len}`, `{a.b.c}`) — struct field
//     or container property read on the base, lowered through
//     lowerFieldReadOn (the shared tail of `recv.field`).
//
// A method call WITH arguments (e.g. `{s.slice(0)}`) is still refused: the
// format field syntax has no way to express the argument list.
func (l *lowerer) lookupFormatValue(name string) (ValueID, bool) {
	if p, ok := l.placeOf(name); ok {
		// `print('{x}')` where x aliases a container element (`x <- a`): read
		// the element, not the per-iteration copy (elemplace.go).
		if pv := l.readPlace(p); pv != NoVal {
			return pv, true
		}
	}
	if v, ok := l.locals[name]; ok {
		return v, true
	}
	if l.globalVisible(name) {
		return l.lowerGlobalRef(name), true
	}
	// `path[key]` pattern — element read. A MAP base is a KEY lookup and goes
	// through the specialised `.get` (yielding `?V`, which lowerFormatField
	// peels); a positional container (`[]T`, `[N]T`) reads through OpIndex.
	if m := fmtIndexFieldRe.FindStringSubmatch(name); m != nil {
		base, ok := l.lookupFormatValue(m[1])
		if !ok {
			return NoVal, false
		}
		keyTxt := name[strings.LastIndexByte(name, '[')+1 : len(name)-1]
		strKey, isStrKey := "", false
		if len(keyTxt) >= 2 && (keyTxt[0] == '\'' || keyTxt[0] == '"') && keyTxt[len(keyTxt)-1] == keyTxt[0] {
			strKey, isStrKey = keyTxt[1:len(keyTxt)-1], true
		}
		if mapRaw, keyRaw, _, isMap := l.mapIndexTypes(base); isMap {
			var keyV ValueID
			switch {
			case isStrKey:
				// `{m['k']}`: the quoted key IS a str literal, so a map keyed
				// by something else cannot be satisfied — refuse rather than
				// hand a %str-long to a .get that takes i64 (which surfaced as
				// a raw "aggregate cannot be passed where a scalar is
				// expected" from codegen).
				if keyRaw != "str" {
					return NoVal, false
				}
				keyV = l.b.EmitStr(OpConst, l.b.Type("str"), strKey, "")
			default:
				if n, err := strconv.ParseInt(keyTxt, 0, 64); err == nil {
					if keyRaw != "" && keyRaw != "i64" {
						return NoVal, false
					}
					keyV = l.b.EmitInt(OpConst, l.b.Type("i64"), n, "")
				} else if kv, ok := l.lookupFormatValue(keyTxt); ok {
					keyV = kv
				}
			}
			if keyV == NoVal {
				return NoVal, false
			}
			if v := l.lowerMapIndexRead(base, keyV, mapRaw); v != NoVal {
				return v, true
			}
			return NoVal, false
		}
		var idxV ValueID
		if n, err := strconv.ParseInt(keyTxt, 0, 64); err == nil {
			idxV = l.b.EmitInt(OpConst, l.b.Type("i64"), n, "")
		} else if iv, ok := l.lookupFormatValue(keyTxt); ok {
			idxV = iv
		} else {
			return NoVal, false
		}
		elemT := l.elementTypeOf(base)
		if elemT == l.voidType {
			return NoVal, false
		}
		return l.b.Emit(OpIndex, elemT, []ValueID{base, idxV}, ""), true
	}
	// `path.field` pattern — struct field / container property read. The base is
	// any resolvable path, so chained reads (`a.b.c`) peel one field at a time;
	// `ident.method()` never reaches it because a field name has no `()`.
	if m := fmtDotFieldRe.FindStringSubmatch(name); m != nil {
		if base, ok := l.lookupFormatValue(m[1]); ok {
			if v, ok := l.lowerFieldReadOn(base, m[2]); ok {
				return v, true
			}
		}
		// Fall through to the refusal below: an unresolvable base or a field
		// that does not exist on it must still be reported as an interp gap.
	}
	// ident.method() pattern — zero-argument method call
	if m := fmtMethodFieldRe.FindStringSubmatch(name); m != nil {
		base, ok := l.lookupFormatValue(m[1])
		if !ok {
			return NoVal, false
		}
		// An `?T` base must be PEELED before the method dispatch: the
		// receiver-type naming below reads ty.Raw, and an option wrapper
		// (empty Raw) defaults to "str", so `{v.len()}` on a `?[]i64`
		// emitted `str-len` against a %option value — LLVM verifier
		// "unsupported receiver type %option" (opt-container-len.no).
		// Mirror lowerFormatField's option peel, incl. the owned-str clone
		// that keeps the option's drop from freeing shared bytes twice.
		if t := l.mod.Type(l.valueTypeOf(base)); t != nil && t.Kind == KindOption {
			if uv := l.unwrapOptionOperand(base); uv != NoVal {
				base = uv
				if ty := l.mod.Type(l.valueTypeOf(base)); ty != nil && ty.Kind == KindStr {
					base = l.b.Emit(OpClone, l.b.Type("str"), []ValueID{base}, "")
				}
			}
		}
		method := m[2]
		// Determine the receiver type to form the callee name.
		recvT := l.valueTypeOf(base)
		recvTypeName := "str"
		if ty := l.mod.Type(recvT); ty != nil && ty.Raw != "" {
			recvTypeName = ty.Raw
		}
		recvTypeName = l.expandTypeAlias(recvTypeName)
		recvTypeName = ty.StripOptionRaw(recvTypeName)
		// Check if there's a builtin for this receiver+method.
		// Builtins are dispatched by the Inst.Sym string at codegen time
		// (emitBuiltinForward), so we just emit the call with the right
		// symbol — no enqueue needed (builtins have no HIR body to lower).
		if bm := sliceMethodBuiltin(recvTypeName, method); bm != "" {
			// Builtin slice/array method (e.g. len, cap, ...).
			callee := bm
			if bmEntry := builtin.FindBuiltinMethod(recvTypeName + "." + method); bmEntry != nil {
				callee = bmEntry.ForwardFunc
			}
			return l.b.Emit(OpCall, l.b.Type("i64"), []ValueID{base}, callee), true
		}
		// Check the builtin table for a str/scalar method (e.g. str.len-bytes).
		if bm := builtin.FindBuiltinMethod(recvTypeName + "." + method); bm != nil {
			callee := bm.ForwardFunc
			if callee == "" {
				// Intrinsic / C-lib builtins carry no forward symbol; the
				// qualified name itself is the dispatch key (lookupBuiltin
				// exact hit at emitCall, e.g. f64.ceil → llvm.ceil.f64).
				callee = recvTypeName + "." + method
			}
			resT := l.b.Type("i64")
			if len(bm.Return) > 0 && bm.Return[0] != nil {
				switch bm.Return[0] {
				case parser.TypeStr:
					resT = l.b.Type("str")
				case parser.TypeF64:
					resT = l.b.Type("f64")
				}
			}
			return l.b.Emit(OpCall, resT, []ValueID{base}, callee), true
		}
		// Not a builtin — try a user-defined method. The callee is
		// "recvType.method" (e.g. "str.to-str").
		callee := canonSliceRecv(recvTypeName + "." + method)
		l.enqueueCallee(callee)
		// The call's result type must come from the callee's declared
		// signature: a `to-str` method returns a str (%str-long), and
		// hardcoding i64 here reinterpreted that 24-byte struct as an
		// integer, so `print('{n.to-str()}')` rendered garbage (1/2)
		// instead of the digits. resultTypeOfCallee also covers std
		// methods whose module is loaded on demand (scalarMethodResult).
		// Only fall back to i64 when the signature is unknown/void.
		resT := l.resultTypeOfCallee(callee)
		if resT == NoType || resT == l.voidType {
			resT = l.b.Type("i64")
		}
		return l.b.Emit(OpCall, resT, []ValueID{base}, callee), true
	}
	return NoVal, false
}

// isIntegerMIRType reports whether a nolang type string is a scalar integer
// that needs widening before being handed to fmt-int / fmt-uint.
func isIntegerMIRType(raw string) bool {
	switch raw {
	case "i8", "i16", "i32", "i64", "u8", "u16", "u32", "u64", "byte", "char", "int", "uint":
		return true
	}
	// `bool` is an i1 at the LLVM level and is rendered through fmt-int
	// (see lowerFormatField); it needs the same zext to i64.
	return raw == "bool"
}

// letDeclaredType returns a KLet's declared type, or NoType when that type is
// a bare option-variant marker (`err`, `ok`, `err | nil`) rather than a real
// Nolang type.
func (l *lowerer) letDeclaredType(n *hir.Node) TypeID {
	dt := l.typeOfNode(n)
	if dt == NoType || dt == l.voidType {
		return dt
	}
	mt := l.mod.Type(dt)
	if mt == nil || mt.Raw == "" {
		return dt
	}
	for _, p := range typeMembersOrSelf(mt) {
		switch strings.TrimSpace(p) {
		case "err", "ok", "some", "nil", "":
		default:
			return dt
		}
	}
	return NoType
}

// unwrapOptionOperand rewrites a `?T`-typed operand into its payload `T`
// (emitMove lowers the move as an `extractvalue` of the option's payload
// field). Non-option operands are returned unchanged.
func (l *lowerer) unwrapOptionOperand(v ValueID) ValueID {
	if v == NoVal {
		return v
	}
	t := l.valueTypeOf(v)
	if t == NoType || t == l.voidType {
		return v
	}
	ty := l.mod.Type(t)
	if ty == nil || ty.Kind != KindOption {
		return v
	}
	if ty.T == nil || !ty.T.IsOption() || ty.T.Elem == nil {
		return v
	}
	elem := ty.T.ElemRaw()
	if elem == "" {
		return v
	}
	et := l.b.Type(elem)
	if et == NoType {
		return v
	}
	peeled := l.b.Emit(OpMove, et, []ValueID{v}, "")
	l.b.Mod.Insts[len(l.b.Mod.Insts)-1].Transfer = l.transferForMoveInto(peeled, v)
	return peeled
}

// bareCalleeName strips a module prefix from a callee name (`fs.stat-size` ->
// `stat-size`) so builtin tables keyed by bare method name can be consulted.
func bareCalleeName(callee string) string {
	if i := strings.LastIndex(callee, "."); i >= 0 {
		return callee[i+1:]
	}
	return callee
}

// synthesizeModuleMethodReceiver supplies the hidden self out-parameter for a
// method invoked through a module/type namespace (for example kex.server-reply).
// Explicit receiver calls already carry it in their HIR argument list; namespace
// calls carry only the declared input parameters and need a zero-initialized
// receiver. The bool reports whether synthesis happened so the caller can mark
// the value as synthetic while lowering the argument list.
func (l *lowerer) synthesizeModuleMethodReceiver(n *hir.Node, callee string, recvV ValueID) (ValueID, bool) {
	if recvV != NoVal {
		return recvV, false
	}
	fid, ok := l.funcNames[callee]
	if !ok {
		return recvV, false
	}
	fn := l.pkg.Node(fid)
	if fn == nil || !fn.Has(hir.FlagMethod) {
		return recvV, false
	}
	paramCount := 0
	for _, c := range l.pkg.Children(fid) {
		cn := l.pkg.Node(c)
		if cn != nil && cn.Kind == hir.KParam {
			paramCount++
		}
	}
	// An explicit receiver adds one argument beyond the declared inputs.
	if len(l.slotArgs(n.Id, "arg")) > paramCount {
		return recvV, false
	}
	for _, c := range l.pkg.Children(fid) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KResult {
			continue
		}
		recvTyp := l.typeOfNode(cn)
		if recvTyp == NoType || recvTyp == l.voidType {
			return recvV, false
		}
		recvV = l.b.Emit(OpConst, recvTyp, nil, "")
		l.mod.Values[recvV].Name = "zero-recv"
		return recvV, true
	}
	return recvV, false
}

func (l *lowerer) lowerCall(n *hir.Node) ValueID {
	callee, recvV := l.resolveCallee(n)
	// The checker rewrites `o.pretty()` on ?T straight to the PAYLOAD's
	// concrete method (`int.int.pretty__i64`), so the KDot marker above never
	// fires. Detect that shape by the first argument still carrying the option
	// type and route it through the inline payload / nil renderer.
	if strings.Contains(callee, ".pretty") && !strings.HasPrefix(callee, "$") {
		if args := l.slotArgs(n.Id, "arg"); len(args) > 0 {
			if rv := l.lowerExpr(args[0]); rv != NoVal {
				if rt := l.valueTypeOf(rv); rt != NoType {
					if pt := l.mod.Type(rt); pt != nil && pt.Kind == KindOption && l.prettyAvailable(rv) {
						if pv := l.lowerOptionPrettyInline(rv, rt); pv != NoVal {
							return pv
						}
					}
				}
			}
		}
	}
	if callee == "$option.pretty" && recvV != NoVal {
		if l.prettyAvailable(recvV) {
			if pv := l.lowerOptionPrettyInline(recvV, l.valueTypeOf(recvV)); pv != NoVal {
				return pv
			}
			l.unsupported(l.curFuncName(), "pretty", "option.pretty lowering failed")
			return NoVal
		}
		// No implicit pretty callee (isolated lowering, or float whose print
		// path is kept capture-stable). An explicit option .pretty() still
		// owes the caller the payload value / nil rendering, so render it with
		// the fmt-* payload fallback instead of returning the raw option.
		if pv := l.lowerOptionPrettyInline(recvV, l.valueTypeOf(recvV)); pv != NoVal {
			return pv
		}
		return l.valueToStr(recvV)
	}
	// Implicit comptime folding of a multi-result (out-parameter) call. If the
	// callee is a pure HIR function with MORE THAN ONE named result, evaluate
	// it at compile time and move the constant results straight into the
	// caller's out-parameter destinations (the trailing identifier arguments),
	// skipping the real call entirely. Single-result calls are folded elsewhere
	// (comptimeFold in lowerExpr); this path handles the statement-position
	// multi-result form, which cannot be represented as a single expression
	// value. Methods, variadic callees, and callers that are not in arg-form
	// are rejected so the ordinary call path runs unchanged.
	if comptimeEnabled() && callee != "" {
		if rp := l.countResultParams(callee); rp > 1 {
			if vals, typs, ok := l.foldMultiResultCall(n, callee); ok && len(vals) == rp {
				dsts := make([]ValueID, len(vals))
				folded := true
				for i, v := range vals {
					dsts[i] = l.emitConstVal(v, typs[i])
					if dsts[i] == NoVal {
						folded = false
						break
					}
				}
				if folded {
					l.bindOutParams(n, callee, dsts)
					return NoVal
				}
			}
		}
	}
	if callee == "" && recvV != NoVal {
		// Indirect call through a fn-typed local/parameter (e.g. `setup()`
		// where `setup` has named function type `test-cb`). resolveCallee
		// returned the local's ValueID as recvV with an empty callee.
		// Emit an OpCall with inst.Callee = recvV so codegen's
		// emitIndirectCall loads the function pointer and calls through it.
		argv := l.lowerCallArgs(n, NoVal, "")
		resTyp := l.typeOfNode(n)
		if resTyp == NoType || resTyp == l.voidType {
			resTyp = l.b.Type("i64")
		}
		v := l.b.Emit(OpCall, resTyp, argv, "")
		l.mod.Insts[len(l.mod.Insts)-1].Callee = recvV
		return v
	}
	if callee == "" {
		// Multi-assign shape: nolang lowers `a, b = f()` to a KCall whose
		// `fn` slot is the inner call and whose `arg` slots are the LHS target
		// identifiers (`tmp-name, tmp-fd = fs.mkstemp(...)`). resolveCallee
		// reads the `fn` slot as a callee and finds a call node, not an
		// ident/dot, so it returns "". Redirect to the multi-assign path
		// instead of emitting a call with an empty callee (which crashes codegen
		// with "no callee").
		if fnID := l.slot(n.Id, "fn"); fnID != hir.NoID {
			if fnn := l.pkg.Node(fnID); fnn != nil && (fnn.Kind == hir.KCall || fnn.Kind == hir.KDot) {
				return l.lowerMultiAssignCall(n, fnID)
			}
		}
		return NoVal
	}
	// Tagged-enum variant constructor: `full(7)` / `rect(2.0, 3.0)` / `ok(5)`.
	// Checked BEFORE the option constructors below, because a tagged enum may
	// legitimately declare a variant named `ok` — and when it does, the
	// expected type at this site is the enum, not an option
	// (tests/tagged-enum.no: `a-res` and `b-res` both declare `ok` with
	// different payload types and different tags).
	if ei, vi := l.enumVariantOf(l.enumPrefer(), callee); ei != nil && vi != nil {
		return l.lowerEnumCtor(n, ei, vi)
	}

	// reachability: enqueue the referenced function for lowering
	// Option variant constructors `err(x)` / `ok(x)` / `some(x)` are CALLS
	// (they carry a payload argument), distinct from the bare variant
	// identifiers handled in the KIdent case (hir2mir.go). Route them through
	// EmitOptionWrap so the ?T option value is built inline with the correct
	// discriminant and payload type. The generic call path mis-resolves `err`
	// to the std io.err stderr-writer (i64 result) and the caller then inserts
	// that i64 into the %str-long option payload slot, which opt rejects
	// (tests/option-test.no, tests/option-match.no, ...). This is the
	// documented intent of Builder.EmitOptionWrap — see its comment.
	if callee == "err" || callee == "ok" || callee == "some" {
		// `err(...)` is ambiguous by construction: it is the option's err
		// VARIANT constructor and — since global.no declares
		// `@ std/err.new err` — also the error-struct constructor. The type
		// expected at this site decides which one the source means:
		//
		//	x ?i64
		//	x = err('boom')     ; hint ?i64  → option variant (tag 2)
		//	e = err('boom')     ; hint err   → err.new('boom')
		//
		// Only an OPTION hint can select the variant reading. The payload-type
		// fallback below (which infers `?str` from a str argument) must not run
		// for an aliased `err`, or the alias would never be reachable:
		// `e = err('boom')` has no hint, yet it means the constructor, not a
		// `?str`. `ok`/`some` have no alias and keep the old inference.
		aliasCtor := callee == "err" && l.hasAlias("err") && !n.Has(hir.FlagQualifiedCall)
		if !(aliasCtor && !l.hintIsOption()) {
			argv := l.lowerCallArgs(n, recvV, callee)
			if optTyp := l.variantCtorOptType(argv); optTyp != NoType {
				tag := int64(0)
				if callee == "err" {
					tag = 2
					// The err variant's payload is std's structured error, not the
					// message string: `err(msg)` / `err(msg, code)` build an
					// err.err { code, msg, file, line, col } whose position fields
					// are filled from THIS CALL SITE. That is the whole point of
					// the structured error — an option used to carry the message
					// and nothing else, so a `?i64` failure said "boom" with no
					// idea where it came from.
					if ev := l.buildErrValue(n, argv); ev != NoVal {
						return l.b.EmitOptionWrap(optTyp, tag, ev)
					}
				}
				var payload ValueID = NoVal
				if len(argv) > 0 {
					payload = argv[0]
				}
				return l.b.EmitOptionWrap(optTyp, tag, payload)
			}
		}
	}

	// Callable aliases are resolved in resolveCallee's bare-identifier branch
	// (so a module-qualified `io.err(...)` is never mistaken for the alias);
	// by the time control reaches here `callee` is already the target.

	// Named-format interception: `print('x={n}')` / `eprint('{a}:{b}')` /
	// `printf('{pi:.2f}')`. The legacy backend substitutes {name[:spec]}
	// fields at the print site only (llvm.callFmt -> callNamedFormat); MIR
	// must do the same HERE, at lowering time, because the field name is
	// source text that is gone by codegen. Returns true when the call has
	// been fully lowered (or deliberately refused with a fallback
	// diagnostic) and the generic path below must not run.
	if handled, res := l.lowerNamedFormat(callee, n, recvV); handled {
		return res
	}

	l.enqueueCallee(callee)

	// #84: A method called via module namespace (e.g. `json.parse('')`) has
	// recvV == NoVal because `json` was treated as a module name, not a
	// receiver value. But the callee is registered as a method
	// (f.IsMethod=true) and its first parameter is the implicit `self`
	// receiver. Without a receiver value, lowerCallArgs does not prepend one,
	// so inst.Args[0] is the first REAL argument (e.g. `s str`), which
	// emitCallBody's `cf.IsMethod && i == 0` branch then mistakes for the
	// receiver — passing a %str-long alloca (16 bytes) where the callee
	// expects a %json_json struct (22KB), causing a SIGSEGV when the callee
	// reads self fields past the 16-byte boundary.
	//
	// Fix: synthesize a zero-initialized receiver of the callee's declared
	// receiver type and set recvV to it, so lowerCallArgs prepends it as the
	// first argument. The zero value is safe because `json.parse` (and similar
	// module-namespace methods) do not read from `self` — they construct a new
	// value and return it. Methods that DO read self are always called with an
	// explicit receiver (obj.method()), never via module namespace.
	if recvV == NoVal {
		synthesized := false
		recvV, synthesized = l.synthesizeModuleMethodReceiver(n, callee, recvV)
		if synthesized {
			savedSynth := l.synthRecv
			l.synthRecv = true
			defer func() { l.synthRecv = savedSynth }()
		}
	}

	if isPrintFamilyCallee(callee) {
		l.inPrintArgs++
		defer func() { l.inPrintArgs-- }()
		savedWrap := l.wrapPrintArgs
		l.wrapPrintArgs = true
		defer func() { l.wrapPrintArgs = savedWrap }()
	}
	argv := l.lowerCallArgs(n, recvV, callee)
	// A `run`-launched call is async regardless of its name (syntactic async);
	// a bare call to an `-async`-suffixed function also yields a lazily
	// enqueued handle. Both lower to OpRun — a lazily-enqueued %task whose
	// opaque i8* handle is returned as an i64. The matching `awy` (OpAwait)
	// drives the task to completion and reads the result. This keeps async
	// calls out of the normal out-param call path (which would execute the
	// function eagerly and return its value, not a handle).
	//
	// forced == true means hir.DesugarAsyncGroups already rewrote this exact
	// call node into `__agN = run f(...)` and planted the KAwait that consumes
	// the handle, so the handle must survive.
	//
	// forced == false with an `-async` callee is the #108 shape: a `co` the
	// group pass did NOT claim — a function literal nested inside a group
	// (collectFlowArmSpawns stops at KFuncLit), or any other site with no
	// enclosing group schedule. Bare blocks and control-flow arms are no
	// longer in this set: DesugarAsyncGroups handles straight-line nesting
	// with static slots and loops / if / match with the runtime join-set.
	// Nothing will ever await such a handle, so returning it bare left the
	// task enqueued forever: the call never ran (measured:
	// `awy { i <- [0..2]: { co foo(i) } }` printed nothing) and `r = co foo(i)`
	// bound the slot pointer instead of the result (measured: printing
	// 4337147120). Pair the spawn with an IMMEDIATE await instead — correct,
	// and no orphan task, at the cost of serial execution.
	forced := l.forceRunCall != hir.NoID && n.Id == l.forceRunCall
	if l.forceThreadRun == n.Id {
		threadHandle := l.b.Type("i64")
		v := l.b.Emit(OpThreadRun, threadHandle, argv, callee)
		l.mod.Insts[len(l.mod.Insts)-1].Int = l.forceThreadTimeout
		return v
	}
	if forced || strings.HasSuffix(callee, "-async") {
		handleTyp := l.b.Type("i64")
		v := l.b.Emit(OpRun, handleTyp, argv, callee)
		// This value IS a task handle — record that unconditionally. A void
		// task has no result type (so it gets no asyncResTypes entry) but is
		// still a handle whose every copy must retain. See asyncHandles.
		l.asyncHandles[v] = true
		// Remember the task's result type: the handle is an opaque i64, so the
		// matching `awy` cannot recover it and would otherwise read the result
		// buffer as i64 (e.g. printing a str result as its length).
		if rt := l.resultTypeOfCallee(callee); rt != l.voidType && rt != NoType {
			l.asyncResTypes[v] = rt
		}
		if forced {
			return v
		}
		return l.awaitHandleInline(v)
	}
	// The KCall node carries NO type — the AST CallExpression has no Type field,
	// so InferredType/KType are both empty for it. Derive the result type from
	// the callee's signature, in three tiers:
	//   1. a KFuncDef/KExtern in the HIR package (its KResult child),
	//   2. the builtin signature table (print/sqrt/str.to-bytes/...), which is
	//      authoritative for the ~190 builtins that have no HIR definition,
	//   3. the LHS type hint, for builtins whose result type is inferred from
	//      the assignment (with-len/with-cap/with-len-cap).
	// Only when all three come up empty is the call genuinely void.
	resTyp := l.resultTypeOfCallee(callee)
	// Option-returning builtins (stat-size / file-size / fstat-size) are
	// declared in std as a single `?i64`, but the builtin table describes
	// them as a (value, ok) PAIR. Legacy collapses that pair into
	// `%option { tag = ok ? 0 : 1, data = value }` (generateOptionAssign /
	// optionReturnBuiltinName in build/llvm/stmt.go). MIR must do the same:
	// otherwise the call lowers to a BARE i64, and `size ?= fstat-size(.fd)`
	// then compares it against `err` — a bare variant whose type can only be
	// recovered from an option hint, which a non-option i64 cannot supply —
	// so it degrades to a void `undef` constant, `icmp eq i64 %size, undef`
	// folds to `unreachable`, and the program dies with SIGTRAP
	// (tests/open-read.no).
	optRet := callee != "" && builtin.IsOptionReturnBuiltin(bareCalleeName(callee))
	if optRet {
		resTyp = l.b.Type("?i64")
	}
	if resTyp == l.voidType {
		if br := builtinResultOf(callee); br.Known {
			switch {
			case br.Raw != "":
				resTyp = l.b.Type(br.Raw)
			case br.LHSInferred && l.typeHint != NoType && l.typeHint != l.voidType:
				resTyp = l.typeHint
			}
		}
	}
	// Multi-result builtins (`stat-size` -> (i64, bool), `readlink` ->
	// (str, bool), `mkstemp` -> (str, fd)) declare more than one Return entry.
	// Allocate a destination per entry so `path, ok = fs.readlink(p)` binds both
	// names; a single-destination lowering leaves the second reading an
	// uninitialized slot.
	if resTyp != l.voidType {
		var brs []string
		if _, inHIR := l.funcNames[callee]; !inHIR {
			brs = builtinResultTypes(callee)
		}
		// An option-returning builtin's (T, ok) pair is NOT a two-result
		// contract at the language level — std declares it as a single `?T`.
		// Lowering it as two results hands the caller a bare i64 and loses the
		// discriminant entirely (see the optionRet note above).
		if len(brs) > 1 && !optRet {
			types := make([]TypeID, 0, len(brs))
			for _, raw := range brs {
				types = append(types, l.b.Type(raw))
			}
			dsts := l.emitCallWithTargets(n.Id, types, argv, callee)
			if len(dsts) == 0 {
				return NoVal
			}
			return dsts[0]
		}
	}
	if resTyp == l.voidType {
		// void call: emit without a destination value (statement, not expression)
		l.b.EmitVoid(OpCall, argv, callee)
		return NoVal
	}
	// A single-result call uses the SAME out-parameter convention as a
	// multi-result call: the callee writes its result into a caller-passed
	// out-pointer (Function.ResultParams). EmitCallMulti allocates the result
	// value(s) and records them in inst.Results so emitCall (codegen) can load
	// the out-pointer back into the result slot. Using bare Emit() would set
	// inst.Dst but leave inst.Results empty, so emitCall would never store the
	// returned value — every `x = f()` would read an uninitialized slot (0 /
	// garbage). Routing through EmitCallMulti keeps the single- and multi-result
	// paths identical and correct.
	callTypes := []TypeID{resTyp}
	// A caller may receive several named results through explicit trailing
	// out-arguments (`resolve(name, source, column, matches)`). Allocate every
	// real result before binding them back; methods omit their implicit `self`
	// result in resultTypesOfCallee. Single-result and builtin calls retain the
	// existing result type selected above.
	if resultTypes := l.resultTypesOfCallee(callee); len(resultTypes) > 1 {
		callTypes = resultTypes
	}
	dsts := l.emitCallWithTargets(n.Id, callTypes, argv, callee)
	if len(dsts) == 0 {
		return NoVal
	}
	// Out-parameter binding: a call like `src.copy(dst)` passes `dst` as the
	// caller-side argument of `str.copy`'s named result parameter
	// (`str.copy = () (dst str)`). Nolang's out-parameter convention writes the
	// callee's result into `dst`, so the caller's `dst` must be updated. The
	// HIR represents this with no result binding (a bare expr-stmt), so without
	// this the returned value is discarded and the caller keeps reading the
	// pre-call `dst` (test-str's copy test prints the unmodified '------').
	// Only fire when every callee parameter is supplied as an argument: if the
	// argument count is short, the result params are pure RETURN values bound by
	// an LHS assign (`s = src.to-upper()`), not caller-supplied out-arguments.
	l.bindOutParams(n, callee, dsts)
	// Plain enums lower to i64, which erases the source type needed to resolve a
	// later bare variant comparison. Preserve the callee's declared enum result
	// on the returned MIR value before KLet binds it to an inferred local.
	l.recordLocalEnumType(dsts[0], l.resultEnumTypeOfCallee(callee))
	return dsts[0]
}

// resultEnumTypeOfCallee returns the canonical metadata key of a callee's first
// declared plain-enum result. The callee's owner scopes bare enum spellings; the
// consumer module is deliberately irrelevant.
func (l *lowerer) resultEnumTypeOfCallee(callee string) string {
	id, ok := l.funcNames[callee]
	if !ok {
		return ""
	}
	fn := l.pkg.Node(id)
	if fn == nil {
		return ""
	}
	owner := l.pkg.Owners[id]
	if owner == "" {
		owner = l.pkg.FuncOwners[callee]
	}
	if owner == "" {
		if dot := strings.IndexByte(callee, '.'); dot > 0 {
			owner = callee[:dot]
		}
	}
	firstSkipped := false
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KResult {
			continue
		}
		if fn.Has(hir.FlagMethod) && !firstSkipped {
			firstSkipped = true
			continue
		}
		raw := l.pkg.Type(cn.Type)
		if raw == "" {
			raw = l.pkg.InferredType(cn.Id)
		}
		if key, ok := l.enumTypeKeyInModule(ty.StripOptionRaw(raw), owner); ok {
			return key
		}
		return ""
	}
	return ""
}

// countResultParams returns the number of named result (out-) parameters of the
// given callee, EXCLUDING `self` for methods (self is an out-param but is not a
// return value the caller receives). Returns 0 for builtins/externs not present
// in the HIR package.
func (l *lowerer) countResultParams(callee string) int {
	fid, ok := l.funcNames[callee]
	if !ok {
		return 0
	}
	fdef := l.pkg.Node(fid)
	if fdef == nil {
		return 0
	}
	isMethod := fdef.Has(hir.FlagMethod)
	n := 0
	firstSkipped := false
	for _, c := range l.pkg.Children(fid) {
		if cn := l.pkg.Node(c); cn != nil && cn.Kind == hir.KResult {
			if isMethod && !firstSkipped {
				firstSkipped = true
				continue // skip self
			}
			n++
		}
	}
	return n
}

// bindOutParams moves the results of a call whose callee has named result
// (out-) parameters back into the caller-side variables supplied at those
// parameter positions. See the call site above for the nolang out-parameter
// semantics. The k-th result parameter binds the
// (len(args)-len(resultParams)+k)-th HIR argument, which is the variable that
// receives the result. Only identifiers (not arbitrary expressions) are bound,
// matching legacy (which passes the variable's address as the out-pointer).
func (l *lowerer) bindOutParams(n *hir.Node, callee string, dsts []ValueID) {
	fid, ok := l.funcNames[callee]
	if !ok {
		return
	}
	fdef := l.pkg.Node(fid)
	if fdef == nil {
		return
	}
	kParam, kResult := 0, 0
	isMethod := fdef.Has(hir.FlagMethod)
	resultSkipped := false
	for _, c := range l.pkg.Children(fid) {
		cn := l.pkg.Node(c)
		if cn == nil {
			continue
		}
		switch cn.Kind {
		case hir.KParam:
			kParam++
		case hir.KResult:
			// For a method, the first KResult is `self` (the receiver
			// out-param), not a real result — do not count it.
			if isMethod && !resultSkipped {
				resultSkipped = true
				continue
			}
			kResult++
		}
	}
	if kResult == 0 || len(dsts) < kResult {
		return
	}
	args := l.slotArgs(n.Id, "arg")
	if len(args) < kResult {
		return
	}
	// Arg-form vs LHS-form detection.
	//   - Non-variadic callee: arg-form requires len(args) == kParam+kResult;
	//     otherwise the result params are pure RETURN values bound by an LHS
	//     assign (`r = f(...)`), not caller-supplied out-arguments.
	//   - A METHOD written as a dot call keeps its receiver in the callee's
	//     KDot node, so `src.copy(dst)` has args=[dst]. A flattened method
	//     call (`str.copy(src, dst)`) uses a KIdent callee and carries the
	//     receiver as args[0]. Only the latter needs the +1 offset; applying
	//     it to both shapes rejects ordinary dot-call output binding.
	//   - Variadic callee: the spread makes the count meaningless — `mx(p, q)`
	//     (2 spread elements, no out-argument) has len(args) == kParam+kResult by
	//     pure coincidence, while `mx(1, 2, r)` (1 out-argument) does not. So a
	//     variadic callee binds out-parameters ONLY in the statement position,
	//     where its value is discarded; anywhere else every argument is a spread
	//     element and the trailing identifier must be left alone (writing the
	//     result over it both corrupted the caller's variable and — because the
	//     same test stripped it from the argument list in lowerCallArgsWith —
	//     shortened the %vec, so the callee read past the end and died with a
	//     trace/BPT trap: `r = number.max(a, b)`).
	recvOffset := 0
	if isMethod {
		fnID := l.slot(n.Id, "fn")
		if fn := l.pkg.Node(fnID); fn != nil && fn.Kind == hir.KIdent && !n.Has(hir.FlagQualifiedCall) {
			// Flattened/self method calls carry the receiver in args[0].
			// Module-qualified free functions are KIdent calls too, but their
			// first argument is an ordinary input, not `self`.
			recvOffset = 1
		}
	}
	variadicArgForm := fdef.Has(hir.FlagVariadic) && l.stmtCall == n.Id
	if fdef.Has(hir.FlagVariadic) && !variadicArgForm {
		return
	}
	if len(args) != recvOffset+kParam+kResult && !variadicArgForm {
		return
	}
	base := len(args) - kResult
	// Arg-form requires every trailing kResult argument to be an identifier; a
	// non-ident trailing argument means this is an LHS-form call and the result
	// is bound by the assignment instead.
	for k := 0; k < kResult; k++ {
		an := l.pkg.Node(args[base+k])
		if an == nil || an.Kind != hir.KIdent {
			return
		}
	}
	for k := 0; k < kResult; k++ {
		ai := base + k
		if ai < 0 || ai >= len(args) || k >= len(dsts) {
			continue
		}
		an := l.pkg.Node(args[ai])
		if an == nil || an.Kind != hir.KIdent {
			continue
		}
		nm := l.pkg.Str(an.S)
		slot, ok := l.locals[nm]
		if !ok {
			if !l.globalVisible(nm) {
				continue
			}
			slot = l.lowerGlobalRef(nm)
		}
		if dsts[k] == slot {
			// Self-move: the callee's result slot coincides with the caller's
			// out-parameter slot. A move slot->slot is a no-op; skip it to
			// avoid a redundant (and potentially unsafe) transfer.
			continue
		}
		l.b.EmitMoveInto(slot, dsts[k])
	}
}

// lowerAsyncRun lowers `run <expr>` (hir.KRun). The operand is either a call
// (lowered into an OpRun handle — `run` is synchronous-async for ANY callee,
// not just `-async`-suffixed ones) or an existing handle variable (`run f`
// where f already holds a handle) — in the latter case we simply return the
// handle value. Returns the opaque handle (i64).
func (l *lowerer) lowerAsyncRun(n *hir.Node) ValueID {
	child := n.First
	if child == hir.NoID {
		return NoVal
	}
	cn := l.pkg.Node(child)
	if cn != nil && cn.Kind == hir.KIdent {
		// `run <handle-var>`: the operand is ALREADY a handle, so this is not a
		// spawn site — it yields another REFERENCE to the same %task, exactly
		// like `h2 = h`. It must therefore obey the same one-count-per-reference
		// discipline: emit a fresh value and retain it.
		//
		// Returning the operand value AS-IS made `run h` a second reference with
		// no count. `h2 = run h; awy h; awy h2` then released one reference
		// twice: the first await freed the task, and the second hit the
		// slot-zero guard and silently read 0 instead of the task's result
		// (measured `42 0`, while the `h2 = h` spelling prints `42 42`).
		//
		// A non-handle operand is returned unchanged: `run x` on something that
		// is not a handle is not this rule's business, and guessing would add a
		// retain to a value that has no count.
		h := l.lowerExpr(child)
		if h == NoVal || !l.asyncHandles[h] {
			return h
		}
		fresh := l.b.Emit(OpMove, l.b.Type("i64"), []ValueID{h}, "")
		l.asyncHandles[fresh] = true
		if rt, ok := l.asyncResTypes[h]; ok {
			l.asyncResTypes[fresh] = rt
		}
		l.b.EmitVoid(OpTaskRetain, []ValueID{fresh}, "")
		return fresh
	}
	// run <call>: force THIS call node to lower as OpRun, regardless of the
	// callee's name. The flag is scoped to the exact node id and restored
	// afterwards so argument sub-calls stay ordinary eager calls.
	if cn != nil && cn.Kind == hir.KCall {
		prev := l.forceRunCall
		l.forceRunCall = child
		prevThread, prevTimeout := l.forceThreadRun, l.forceThreadTimeout
		if n.Flags&hir.FlagThreadRun != 0 {
			l.forceThreadRun = child
			l.forceThreadTimeout = n.Val
		}
		v := l.lowerExpr(child)
		l.forceRunCall = prev
		l.forceThreadRun, l.forceThreadTimeout = prevThread, prevTimeout
		return v
	}
	return l.lowerExpr(child)
}

// lowerAsyncAwait lowers `awy <expr>` (hir.KAwait) into an OpAwait that drives
// the task to completion and loads the result. The operand is either an
// `-async` call (lowered to a handle first) or a handle variable.
func (l *lowerer) lowerAsyncAwait(n *hir.Node) ValueID {
	child := n.First
	if child == hir.NoID {
		return NoVal
	}
	// awy <call>: same syntactic-async rule as run — a direct call operand is
	// launched as a task and then awaited (mirrors legacy generateAwaitForCoro
	// Case 1, which routes any direct call through createTaskAndEnqueue).
	h := NoVal
	if cn := l.pkg.Node(child); cn != nil && cn.Kind == hir.KCall {
		prev := l.forceRunCall
		l.forceRunCall = child
		h = l.lowerExpr(child)
		l.forceRunCall = prev
	} else {
		h = l.lowerExpr(child) // OpRun handle for a call, or the handle var
	}
	if h == NoVal {
		return NoVal
	}
	if n.Flags&hir.FlagThreadAwait != 0 {
		return l.b.Emit(OpThreadJoin, l.b.Type("i64"), []ValueID{h}, "")
	}
	resTyp := l.b.Type("i64")
	if rt, ok := l.asyncResTypes[h]; ok {
		// 1. The handle value carries the task's result type (recorded at the
		//    run site). This is the only reliable source for `awy <handle-var>`.
		resTyp = rt
	} else if cn := l.pkg.Node(child); cn != nil && cn.Kind == hir.KCall {
		// 2. Direct call operand: derive the async result type from the callee.
		if callee, _ := l.resolveCallee(cn); callee != "" {
			if rt := l.resultTypeOfCallee(callee); rt != l.voidType && rt != NoType {
				resTyp = rt
			}
		}
	}
	return l.b.Emit(OpAwait, resTyp, []ValueID{h}, "")
}

// awaitHandleInline emits the OpAwait that pairs with a handle this lowerer just
// produced, reading the result through the type recorded at the spawn site.
//
// It exists for the #108 fallback in lowerCall: a `co` that no group schedule
// will ever await still has to be driven to completion, and the handle is an
// opaque i64, so the result type has to come from asyncResTypes (a void callee
// has no entry there and is read as i64, which is what emitAsyncRun allocated).
func (l *lowerer) awaitHandleInline(h ValueID) ValueID {
	resTyp := l.b.Type("i64")
	if rt, ok := l.asyncResTypes[h]; ok {
		resTyp = rt
	}
	return l.b.Emit(OpAwait, resTyp, []ValueID{h}, "")
}

// resultTypeOfCallee derives the return type of a called function from its
// signature in the HIR package. Because the KCall node carries no type (the AST
// CallExpression has no Type field, so PopulateInferredTypes never records one),
// we read the callee's KResult child type directly. Unknown callees (builtins
// like print that are not in the HIR function table) return voidType, which is
// correct for void calls.
func (l *lowerer) resultTypeOfCallee(callee string) TypeID {
	if callee == "" {
		return l.voidType
	}
	id, ok := l.funcNames[callee]
	if !ok {
		// The callee is not a registered HIR function. Before falling back to
		// void, check whether it is a known scalar method whose definition
		// lives in a std module that may not have been loaded (e.g. i64.to-str
		// is in number.no, which is loaded on-demand only when the `number`
		// module is explicitly referenced). The checker has the same special-
		// case table (checker.go §inferExprType). Without this fallback, the
		// call is mis-lowered as void and the consumer reads NoVal — the
		// silent-undef bug #85.
		if rt := scalarMethodResult(callee); rt != "" {
			return l.b.Type(rt)
		}
		// Module-qualified bare conversion helper (e.g. `number.i64-to-str`,
		// `math.i64-to-str`). See bareConvertResult in builtins.go.
		if rt := bareConvertResult(callee); rt != "" {
			return l.b.Type(rt)
		}
		return l.voidType
	}
	n := l.pkg.Node(id)
	if n == nil {
		return l.voidType
	}
	// For a method, the first KResult is `self` (the out-param receiver),
	// not a real return value.  Skip it so the result type is the actual
	// return value, not the receiver's type.
	isMethod := n.Has(hir.FlagMethod)
	firstSkipped := false
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn != nil && cn.Kind == hir.KResult {
			if isMethod && !firstSkipped {
				firstSkipped = true
				continue // skip self
			}
			t := l.typeOfNode(cn)
			if t != l.voidType {
				return t
			}
		}
	}
	return l.voidType
}

// resultTypesOfCallee returns EVERY declared result type of a called function,
// in declaration order. A Nolang function may return several values
// (`f = () (a i64, b i64)`), which the caller receives via a multi-assign
// (`x, y = f()`); each result becomes an out-parameter at the LLVM level.
func (l *lowerer) resultTypesOfCallee(callee string) []TypeID {
	if callee == "" {
		return nil
	}
	id, ok := l.funcNames[callee]
	if !ok {
		return nil
	}
	var out []TypeID
	// For a method, the first KResult is `self` (the out-param receiver),
	// not a real return value.  Skip it.
	fnNode := l.pkg.Node(id)
	isMethod := fnNode != nil && fnNode.Has(hir.FlagMethod)
	firstSkipped := false
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn != nil && cn.Kind == hir.KResult {
			if isMethod && !firstSkipped {
				firstSkipped = true
				continue // skip self
			}
			out = append(out, l.typeOfNode(cn))
		}
	}
	return out
}

// lowerMultiAssign lowers `a, b = f()` — a statement with one `value` slot and
// N `target` slots. It is how Nolang receives a multi-value return.
//
// The call itself is emitted ONCE with one result value per declared result;
// each target name is then bound to its corresponding result. Lowering this
// statement used to be unsupported, which left every target unbound and turned
// each later read of `a` / `b` into an "unresolved identifier" gap.
func (l *lowerer) lowerMultiAssign(id int32) {
	var valueID int32 = hir.NoID
	var targets []int32
	for _, c := range l.pkg.Children(id) {
		cn := l.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KSlot {
			continue
		}
		switch l.pkg.Str(cn.S) {
		case "value":
			valueID = cn.First
		case "target":
			if cn.First != hir.NoID {
				targets = append(targets, cn.First)
			}
		}
	}
	if valueID == hir.NoID || len(targets) == 0 {
		l.unsupported(l.curFuncName(), "multi-assign", "malformed multi-assign")
		return
	}
	vn := l.pkg.Node(valueID)
	if vn == nil {
		l.unsupported(l.curFuncName(), "multi-assign", "missing value node")
		return
	}
	if vn.Kind != hir.KCall {
		// Not a call: only a single value is available, so a 1-target form can
		// reuse the plain assignment path (`a = <expr>`).
		if len(targets) == 1 {
			l.lowerAssignTargets([]int32{valueID}, targets)
			return
		}
		l.unsupported(l.curFuncName(), "multi-assign", "unsupported value kind "+hir.KindNames[vn.Kind])
		return
	}

	callee, recvV := l.resolveCallee(vn)
	if callee == "" {
		l.unsupported(l.curFuncName(), "multi-assign", "unresolved callee")
		return
	}
	l.enqueueCallee(callee)
	recvV, synthesized := l.synthesizeModuleMethodReceiver(vn, callee, recvV)
	if synthesized {
		savedSynth := l.synthRecv
		l.synthRecv = true
		defer func() { l.synthRecv = savedSynth }()
	}

	resTypes := l.resultTypesOfCallee(callee)
	if len(resTypes) == 0 {
		// Builtins have no HIR definition, so resultTypesOfCallee finds nothing.
		// Their signature lives in the builtin table instead: consult it before
		// giving up, or every `size, ok = fs.stat-size(p)` would bind both
		// targets to zero placeholders and silently produce wrong numbers.
		if _, inHIR := l.funcNames[callee]; !inHIR {
			for _, raw := range builtinResultTypes(callee) {
				resTypes = append(resTypes, l.b.Type(raw))
			}
		}
	}
	if len(resTypes) == 0 {
		// Unknown/void callee: emit a plain void call and give each target a
		// zero-initialized placeholder so later reads still resolve.
		l.lowerCallArgs(vn, recvV, callee)
		for _, t := range targets {
			l.bindPlaceholder(t)
		}
		return
	}

	argv := l.lowerCallArgs(vn, recvV, callee)
	targetSlots := make([]ValueID, 0, len(targets))
	for i, t := range targets {
		slot := l.identBorrowTarget(l.pkg.Node(t))
		if slot == NoVal && i < len(resTypes) {
			slot = l.freshBorrowTarget(resTypes[i])
		}
		targetSlots = append(targetSlots, slot)
	}
	// ASYNC MULTI-RESULT: `a, b = f(...)` where f was cloned to `-async` by the
	// colorless pass. There is no synchronous out-param call to emit — launch a
	// task and await every result into the caller's slots. The task's result
	// block layout (asyncResLayout) is derived from the same signature on both
	// sides, so the stores land in the right slots.
	if strings.HasSuffix(callee, "-async") {
		// Owned/aggregate results have no pre-existing caller slot and
		// freshBorrowTarget only mints scalars, so give every missing target its
		// own zero-init temporary. The await writes each result into that slot
		// and bindTarget below publishes it under the target's name.
		for i := range targetSlots {
			if targetSlots[i] == NoVal && i < len(resTypes) {
				targetSlots[i] = l.b.EmitStr(OpConst, resTypes[i], "", "")
			}
		}
		i64T := l.b.Type("i64")
		h := l.b.Emit(OpRun, i64T, argv, callee)
		l.asyncHandles[h] = true
		resT := i64T
		if len(resTypes) > 0 {
			resT = resTypes[0]
		}
		l.b.Emit(OpAwait, resT, []ValueID{h}, "")
		ai := &l.mod.Insts[len(l.mod.Insts)-1]
		ai.Results = targetSlots
		if len(targetSlots) > 0 {
			ai.Dst = targetSlots[0]
		}
		for i, t := range targets {
			if i < len(targetSlots) {
				l.bindTarget(t, targetSlots[i])
			}
		}
		return
	}
	l.setCallOutTarget(valueID, targetSlots...)
	dsts := l.emitCallWithTargets(valueID, resTypes, argv, callee)
	for i, t := range targets {
		if i >= len(dsts) {
			break
		}
		l.bindTarget(t, dsts[i])
	}
}

// lowerMultiAssignCall lowers the `a, b = f()` KCall shape: `n` is the outer
// call whose `fn` slot (innerCallID) is the actual callee and whose `arg`
// slots are the LHS target identifiers. It emits the inner call once with one
// result per declared return and binds each target to its result — identical to
// lowerMultiAssign, but for the KCall representation (lowerMultiAssign handles
// the KMultiAssign statement kind, which this program does not always produce).
func (l *lowerer) lowerMultiAssignCall(n *hir.Node, innerCallID int32) ValueID {
	inner := l.pkg.Node(innerCallID)
	if inner == nil {
		return NoVal
	}
	callee, recvV := l.resolveCallee(inner)
	if callee == "" {
		return NoVal
	}
	l.enqueueCallee(callee)
	recvV, synthesized := l.synthesizeModuleMethodReceiver(inner, callee, recvV)
	if synthesized {
		savedSynth := l.synthRecv
		l.synthRecv = true
		defer func() { l.synthRecv = savedSynth }()
	}

	targets := l.slotArgs(n.Id, "arg")
	argv := l.lowerCallArgs(inner, recvV, callee)

	resTypes := l.resultTypesOfCallee(callee)
	if len(resTypes) == 0 {
		// Builtins have no HIR definition; consult the builtin table before
		// giving up, or `name, ok = fs.mkdtemp(p)` would bind both targets to
		// zero placeholders.
		if _, inHIR := l.funcNames[callee]; !inHIR {
			for _, raw := range builtinResultTypes(callee) {
				resTypes = append(resTypes, l.b.Type(raw))
			}
		}
	}
	if len(resTypes) == 0 {
		l.lowerCallArgs(inner, recvV, callee)
		for _, t := range targets {
			l.bindPlaceholder(t)
		}
		return NoVal
	}
	targetSlots := make([]ValueID, 0, len(targets))
	for i, t := range targets {
		slot := l.identBorrowTarget(l.pkg.Node(t))
		if slot == NoVal && i < len(resTypes) {
			slot = l.freshBorrowTarget(resTypes[i])
		}
		targetSlots = append(targetSlots, slot)
	}
	l.setCallOutTarget(inner.Id, targetSlots...)
	dsts := l.emitCallWithTargets(inner.Id, resTypes, argv, callee)
	for i, t := range targets {
		if i >= len(dsts) {
			break
		}
		l.bindTarget(t, dsts[i])
	}
	return NoVal
}

// lowerCallArgs lowers the `arg` slots of a call node and prepends an explicit
// receiver when the call is a method call. `callee` is used to seed the type of
// any anonymous `{...}` literal argument from the callee's declared parameter
// types (see structLitTypes); pass "" when there is no meaningful callee.
// lowerEnumCtor lowers a tagged-enum variant constructor call (`full(7)`,
// `rect(2.0, 3.0)`). The payload arguments are evaluated in order and packed
// into the enum's shared payload area; the discriminant comes from the
// variant's declaration order.
func (l *lowerer) lowerEnumCtor(n *hir.Node, ei *TaggedEnumInfo, vi *VariantInfo) ValueID {
	enumT := l.b.Type(ei.Name)
	if enumT == l.voidType || enumT == NoType {
		return NoVal
	}
	// Constructor arguments have the same contextual typing needs as callee
	// parameters. In particular, a slice literal takes its element type from the
	// expected type; without the variant field it defaults to []i64 even when the
	// field is []byte, and codegen then stores the type-erased descriptor under
	// the wrong element stride.
	patternBindings := false
	if l.inArmCond {
		// This constructor belongs to the condition currently being lowered,
		// not to an enclosing arm. Start a fresh payload scope so a nested
		// variant cannot reuse the outer arm's cached projection. The enclosing
		// maps remain available to the condition up to this point and are
		// restored by lowerIf when the arm ends.
		l.armPayloadNames = nil
		l.armPayloadValues = nil
		args := l.slotArgs(n.Id, "arg")
		if len(args) == len(vi.Fields) {
			names := make(map[string]int, len(args))
			patternBindings = true
			for i, arg := range args {
				an := l.pkg.Node(arg)
				if an == nil || an.Kind != hir.KIdent {
					patternBindings = false
					break
				}
				name := l.pkg.Str(an.S)
				if name == "" || name == "it" {
					patternBindings = false
					break
				}
				names[name] = i
			}
			if patternBindings {
				l.armPayloadNames = names
			}
		}
	}
	var argv []ValueID
	if !patternBindings {
		argv = l.lowerCallArgsWithHints(n, NoVal, "", nil, vi.Fields)
	}
	if len(argv) > len(vi.Fields) {
		// A unit variant written in call position (`green()`) carries no
		// payload; drop any stray (e.g. out-param) trailing arguments rather
		// than storing them past the declared fields.
		argv = argv[:len(vi.Fields)]
	}
	v := l.b.Emit(OpEnumNew, enumT, argv, "")
	inst := &l.mod.Insts[len(l.mod.Insts)-1]
	inst.Int = vi.Tag
	if l.inArmCond {
		// This constructor is a match-arm PATTERN. Record the variant so the
		// arm body's field bindings can be projected onto the payload.
		l.armEnum, l.armVariant = ei, vi
	}
	return v
}

// lowerEnumUnit lowers a bare unit-variant reference (`green` in
// `c color = green`): a constructor with no payload.
func (l *lowerer) lowerEnumUnit(ei *TaggedEnumInfo, vi *VariantInfo) ValueID {
	enumT := l.b.Type(ei.Name)
	if enumT == l.voidType || enumT == NoType {
		return NoVal
	}
	v := l.b.Emit(OpEnumNew, enumT, nil, "")
	inst := &l.mod.Insts[len(l.mod.Insts)-1]
	inst.Int = vi.Tag
	if l.inArmCond {
		// Same as lowerEnumCtor: a variant name in an arm condition is a
		// PATTERN, so record it for the arm body's field bindings.
		l.armEnum, l.armVariant = ei, vi
	}
	return v
}

func (l *lowerer) lowerCallArgs(n *hir.Node, recvV ValueID, callee string) []ValueID {
	return l.lowerCallArgsWith(n, recvV, callee, nil)
}

// lowerCallArgsWith is lowerCallArgs with an optional per-argument override:
// when `pre` returns ok for an argument node, that value is used INSTEAD of
// lowering the node. The hook is consulted in argument order, so a caller that
// builds the replacement lazily inside it keeps left-to-right evaluation order
// (and therefore side-effect order) intact.
//
// The only caller today is the multi-argument named-format path
// (lowerNamedFormatMulti), which consumes a literal template as SOURCE TEXT and
// hands over the str value its {fields} were substituted into.
func (l *lowerer) lowerCallArgsWith(n *hir.Node, recvV ValueID, callee string, pre func(nodeID int32) (ValueID, bool)) []ValueID {
	return l.lowerCallArgsWithHints(n, recvV, callee, pre, nil)
}

// lowerCallArgsWithHints additionally accepts declared argument types from a
// synthetic callee, such as a tagged-enum variant. A non-nil hint list replaces
// callee/builtin parameter lookup while retaining the normal per-argument hint
// save/restore, anonymous-struct seeding, and left-to-right evaluation.
func (l *lowerer) lowerCallArgsWithHints(n *hir.Node, recvV ValueID, callee string, pre func(nodeID int32) (ValueID, bool), hintRaws []string) []ValueID {
	args := l.slotArgs(n.Id, "arg")
	// For a VARIADIC callee in arg-form (`f(..., r)`), drop the trailing
	// out-parameter arguments: the result is returned via the out-pointer, not
	// as a normal LLVM argument. If left in, emitCallBody's variadic spread packs
	// them into the %vec (corrupting the slice and dropping the out-pointer) —
	// e.g. `number.max(10, 20, r)` would bundle `r`'s value into the variadic
	// slice and never write the result back. Arg-form is recognised ONLY in the
	// statement position, where the call's value is discarded; in any value
	// position (`v = mx(p, q)`, `print(mx(p, q))`) the trailing identifier is a
	// spread element and must stay. Restricted to variadic callees so
	// non-variadic / method out-parameters (e.g. `str.copy = () (dst str)`) keep
	// their existing, working path.
	if fid, ok := l.funcNames[callee]; ok && l.stmtCall == n.Id {
		if fdef := l.pkg.Node(fid); fdef != nil && fdef.Has(hir.FlagVariadic) {
			if kResult := l.countResultParams(callee); kResult > 0 && len(args) >= kResult {
				isArgForm := true
				for k := 0; k < kResult; k++ {
					an := l.pkg.Node(args[len(args)-kResult+k])
					if an == nil || an.Kind != hir.KIdent {
						isArgForm = false
						break
					}
				}
				if isArgForm {
					args = args[:len(args)-kResult]
				}
			}
		}
	}
	var argv []ValueID
	argOffset := 0
	// Only the OUTERMOST print-family call wraps its arguments in to-str. The
	// flag is cleared while each argument expression is lowered: `inPrintArgs`
	// alone is not enough, because it stays >0 for the whole subtree, so a
	// nested method call such as `print(b.to-str())` saw the flag and wrapped
	// `b.to-str()`'s own RECEIVER — lowering the source to
	// `print(b.to-str().to-str())`. The outer to-str then received a str and
	// produced garbage (`[9, 9, <address>]` for a `[3]i64`).
	wrapArgs := l.wrapPrintArgs
	l.wrapPrintArgs = false
	defer func() { l.wrapPrintArgs = wrapArgs }()
	if recvV != NoVal {
		// nolang's implicit-self convention: a bare `.method(args)` call inside a
		// method already lists the receiver as the FIRST argument node (an ident
		// named "self") in the HIR call args. Prepending recvV again would
		// double the receiver (e.g. `regexp.regexp.emit` would get [self, self,
		// op, arg1, arg2]). Only prepend when the HIR has NOT already supplied
		// the receiver — i.e. explicit-receiver calls (`obj.method()`) whose
		// first arg node is a real value, not the synthetic "self" ident.
		//
		// EXCEPTION: a SYNTHESIZED receiver (synthRecv) is never the one the HIR
		// already supplied. It exists only for namespace/type-prefixed calls
		// (`txt.from-str(x)`), whose HIR args are the callee's INPUTS — so a
		// leading `self` there is the CALLER's receiver (the value being passed),
		// not this callee's receiver. Refusing to prepend in that case handed the
		// callee the caller's object as its own receiver: `txt.from-str(.)` in a
		// `str` method passed a %str-long* where a %txt* was expected and
		// SIGSEGV'd (the same call written as `s = self` / `txt.from-str(s)`
		// worked, because the first arg was then a plain local, not `self`).
		synth := l.synthRecv
		l.synthRecv = false // nested argument expressions must not inherit it
		firstIsSelf := false
		if !synth && len(args) > 0 {
			if an := l.pkg.Node(args[0]); an != nil && an.Kind == hir.KIdent && l.pkg.Str(an.S) == "self" {
				firstIsSelf = true
			}
		}
		if !firstIsSelf {
			argv = append(argv, recvV)
			argOffset = 1
		}
	}
	// Seed anonymous struct-literal argument types from the callee's declared
	// parameter types before lowering, so lowerStructLit can emit a typed
	// structlit (see structLitTypes).
	paramRaws := l.paramRawTypesOfCallee(callee)
	if hintRaws != nil {
		paramRaws = hintRaws
	}
	// A PURE builtin (`#{buildin}` — `os.arg`, `os.args`, …) has no HIR body,
	// so it is not in funcNames and paramRawTypesOfCallee finds nothing for
	// it. Its declared parameter types live in the builtin registry, which is
	// also the table the call is DISPATCHED with — so those are the right
	// expected types at the argument positions. Without them the expected type
	// was unknown and the enclosing statement's hint leaked into the argument
	// (see the comment above the per-argument loop): `x ?str = os.arg(i + 1)`
	// handed the `?str` hint to the `i + 1` argument, the infix lowered as a
	// string concatenation, and codegen emitted `add %str-long <i64>, <i64>`,
	// which LLVM rejects. See builtinParamTypes.
	if hintRaws == nil && len(paramRaws) == 0 {
		paramRaws = builtinParamTypes(callee)
	}
	// Real (non-receiver) KParam node IDs, in declaration order. Used to fill
	// trailing parameters the caller omitted via their default expressions.
	paramNodes := l.paramNodesOfCallee(callee)
	for i, a := range args {
		if pi := i + argOffset; pi < len(paramRaws) {
			l.noteAnonymousStructLit(a, paramRaws[pi])
		}
	}
	for i, a := range args {
		// The caller has already produced this argument's value (a named-format
		// template consumed as source text): use it as-is, without lowering the
		// node. The hook is called IN ORDER, so lazily-built values still land
		// in evaluation order.
		if pre != nil {
			if pv, ok := pre(a); ok {
				argv = append(argv, pv)
				continue
			}
		}
		// The EXPECTED TYPE at an argument position is the CALLEE's declared
		// parameter type — NOT the enclosing statement's hint. Letting the
		// statement hint through leaked an OPTION type into plain-`T`
		// parameters: in `r = fs.read-str(files[fi])` the binding `r` is
		// inferred `?str` (read-str returns ?str), that hint reached the
		// `files[fi]` argument, and the index then lowered as a SAFE index
		// yielding `?str`, which was stored into read-str's plain-`str`
		// parameter slot — opt-verify: "%lv defined with type '%option' but
		// expected '%str-long'". Seeding from paramRaws also covers the
		// tagged-enum case this code originally existed for: `area(rect(2.0,
		// 3.0))` only knows `rect` belongs to `shape` from the parameter's
		// declared type (tests/tagged-enum.no).
		saved := l.typeHint
		savedDecl := l.hintDeclared
		if pi := i + argOffset; pi < len(paramRaws) {
			if raw := paramRaws[pi]; raw != "" {
				if t := l.b.Type(raw); t != NoType && t != l.voidType {
					l.typeHint = t
					l.hintDeclared = true
				}
			}
		}
		v := l.lowerExpr(a)
		l.typeHint = saved
		l.hintDeclared = savedDecl
		// A match arm's shared `it` binding keeps the WHOLE %option at the value
		// level (the parser types it as the payload, but let-lowering deliberately
		// refuses to peel an owned payload — see the format-field unwrap in
		// lowerFormatField). When such an `it` flows STRAIGHT into a call argument
		// whose declared parameter type is the plain payload (e.g. `str`) — as in
		// `toml.parse-array(it)` / `utils.starts-with-str(it, x)` — the raw %option
		// would otherwise be stored into the callee's plain-%str-long argument slot:
		// opt-verify "%lv defined with type '%option' but expected '%str-long'"
		// (nouv config.no get-dev-dependencies/get-name). Peel it to the payload
		// exactly like the `v = it` local-move and the format-field path: emit an
		// OpMove(payload,[option]) that the MIR→LLVM backend already lowers with
		// the correct peel+clone. Only applies when the parameter is a NON-option
		// type and the argument value is an option whose payload resolves.
		if pi := i + argOffset; pi < len(paramRaws) {
			if praw := paramRaws[pi]; praw != "" && !ty.IsOptionRaw(praw) {
				if t := l.mod.Type(l.valueTypeOf(v)); t != nil && t.Kind == KindOption {
					if uv := l.unwrapOptionOperand(v); uv != NoVal && uv != v {
						v = uv
					}
				}
			}
		}
		if wrapArgs {
			v = l.printableValue(v)
		}
		argv = append(argv, v)
	}
	// Parameter default values are GONE from the language: nothing is
	// synthesized from a parameter declaration anymore, so the per-call-site
	// default-expression lowering (and the monomorphisation blow-up it caused)
	// is gone with them.
	//
	// The ONLY reason a caller may pass fewer arguments than declared is
	// `#{track-caller}` (std/log debug/info/...). Its LAST parameter is a
	// caller-location slot (`loc str`, no default); when the caller omits
	// exactly that one, inject a compile-time "file:line:col" string built from
	// this call node (see hir.Node.S2 / hir.FlagTrackCaller). An empty location
	// (call node without a source file) injects "" — the same value the old
	// `loc str = ''` default produced, so std/log's `!loc.empty()` guard is
	// unchanged. When the caller supplies the slot explicitly the counts match
	// and nothing is injected, so a wrapper forwarding its own loc is never
	// overwritten. Variadic callees are skipped: their trailing args are real.
	if fid, ok := l.funcNames[callee]; ok {
		if fdef := l.pkg.Node(fid); fdef != nil &&
			!fdef.Has(hir.FlagVariadic) &&
			fdef.Has(hir.FlagTrackCaller) &&
			len(args) == len(paramNodes)-1 {
			loc := l.callerLocation(n)
			argv = append(argv, l.b.EmitStr(OpConst, l.b.Type("str"), loc, ""))
		}
	}
	return argv
}

// buildErrValue materialises the builtin option's err payload: a std err.err
// struct { code, msg, file, line, col }.
//
// `err(msg)` / `err(msg, code)` are the source forms. msg and code come from the
// call's arguments; file / line / col are the CALL SITE's own coordinates, which
// is the reason the payload is a struct at all — the old str payload had nowhere
// to put them, so a `?i64` failure carried "boom" and nothing else.
//
// Returns NoVal when the option's err payload is still the historical string
// (std's err module not part of this compilation), so the caller falls back to
// wrapping the message itself.
func (l *lowerer) buildErrValue(n *hir.Node, argv []ValueID) ValueID {
	if l.mod.OptionErrRaw != errPayloadRawStd {
		return NoVal
	}
	// `err(e)` where e is ALREADY an err.err: propagate it verbatim instead of
	// building a new one. This is how std re-raises an error —
	// `err -> val = err(it)` in str.no / txt.no / fs.no. Treating `it` as a
	// message there would not even type-check, and rebuilding from
	// `it.msg()` would silently drop the code and the position, which is the
	// whole reason the payload is a struct.
	if len(argv) > 0 && argv[0] != NoVal {
		if vt := l.valueTypeOf(argv[0]); vt != NoType {
			if t := l.mod.Type(vt); t != nil && t.Raw == errPayloadRawStd {
				return argv[0]
			}
		}
	}
	typ := l.b.Type(errPayloadRawStd)
	if typ == NoType || typ == l.voidType {
		return NoVal
	}
	fields := l.mod.StructFields[errPayloadRawStd]
	if len(fields) == 0 {
		return NoVal
	}
	res := l.b.Emit(OpStructLit, typ, nil, errPayloadRawStd)
	set := func(field string, v ValueID) {
		if v == NoVal {
			return
		}
		sid := l.b.EmitVoid(OpSetField, []ValueID{res, v}, "")
		l.mod.Insts[sid].Str = field
		// Same ownership rule the `obj.field = v` and struct-literal sites use:
		// the initializer is consumed only when emitSetField MOVES it (an owned
		// leaf is deep-copied instead), so the two cannot drift.
		l.mod.Insts[sid].MovesArg = l.mod.SetFieldConsumesRHS(res, field)
	}
	msg := NoVal
	if len(argv) > 0 {
		msg = argv[0]
	}
	if msg == NoVal {
		// A bare `err()`: an empty message, exactly as the old inline payload
		// read back (the slot was zeroed).
		msg = l.b.EmitStr(OpConst, l.b.Type("str"), "", "")
	}
	file := ""
	line, col := int64(0), int64(0)
	if n != nil {
		if n.S2 != hir.NoID {
			file = l.pkg.Str(n.S2)
		}
		line, col = int64(n.Line), int64(n.Col)
	}
	i64T := l.b.Type("i64")
	set("code", l.errCodeValue(argv))
	set("msg", msg)
	set("file", l.b.EmitStr(OpConst, l.b.Type("str"), file, ""))
	set("line", l.b.EmitInt(OpConst, i64T, line, ""))
	set("col", l.b.EmitInt(OpConst, i64T, col, ""))
	return res
}

// errCodeValue returns the `code` argument of `err(msg, code)` when one was
// given, and the `code.unknown` discriminant otherwise. This is the option
// err-variant constructor's own fallback; it is independent of std's `err.new`
// (which now takes an explicit `?code` and unwraps it itself).
func (l *lowerer) errCodeValue(argv []ValueID) ValueID {
	if len(argv) > 1 && argv[1] != NoVal {
		return argv[1]
	}
	ct := l.b.Type("code")
	if ct == NoType || ct == l.voidType {
		ct = l.b.Type("i64")
	}
	// A plain enum is inlined as an integer, so the discriminant IS the
	// declaration index of `unknown` within `code`.
	idx := int64(0)
	if vs, ok := l.enumVariants["code"]; ok {
		for i, name := range vs {
			if name == "unknown" {
				idx = int64(i)
				break
			}
		}
	}
	return l.b.EmitInt(OpConst, ct, idx, "")
}

// callerLocation builds a "file:line:col" string from a call node, for
// `#{track-caller}` callees (see lowerCallArgs). Returns "" when the node lacks
// a source file (KCall S2 is NoID); the caller injects that empty string, which
// makes std/log omit the location prefix.
func (l *lowerer) callerLocation(n *hir.Node) string {
	if n == nil || n.S2 == hir.NoID {
		return ""
	}
	file := l.pkg.Str(n.S2)
	if file == "" {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", file, n.Line, n.Col)
}

// printableValue renders a print-family argument through its receiver's
// `.pretty()` method. This makes ordinary `print(a, b, c)` agree with the
// bare fields of an implicit `format` template: every displayed value goes
// through the same literal-style rendering, including scalars and str.
//
// When no pretty callee is registered (isolated Go lowerings), fall back to
// the legacy aggregate-only `to-str` rendering so existing mechanics tests
// keep exercising what they were written for.
//
// Nested call arguments are protected by wrapPrintArgs being cleared while
// their own arguments are lowered (see lowerCallArgs), so `print(b.to-str())`
// does not gain a second wrapper.
func (l *lowerer) printableValue(v ValueID) ValueID {
	if v == NoVal {
		return v
	}
	if l.prettyAvailable(v) {
		if pv := l.valueToPretty(v); pv != NoVal {
			return pv
		}
	}
	return l.legacyPrintableValue(v)
}

// legacyPrintableValue is the pre-pretty print rendering: only containers,
// maps and structs are auto-stringified; scalars reach codegen untouched.
func (l *lowerer) legacyPrintableValue(v ValueID) ValueID {
	if v == NoVal {
		return v
	}
	t := l.valueTypeOf(v)
	ty := l.mod.Type(t)
	if ty == nil {
		return v
	}
	switch ty.Kind {
	case KindStruct, KindMap, KindSlice, KindArray:
		return l.valueToStr(v)
	}
	return v
}

// valueToStr renders ANY value as a `%str-long` by auto-executing its `to-str`
// (or, for structs/maps without one, the compiler default). It is the single
// choke point that makes print / format / eprint auto-stringify every
// aggregate type (arr, vec, map, struct).
//
// Dispatch order:
//   - option  -> peel the payload, then recurse on it
//   - str     -> already a string, return as-is
//   - struct  -> `<Type>.to-str` if defined, else a `{field: value, ...}` dump
//   - map     -> `<[k]v>.to-str` if defined, else a `{...}` dump for str-maps
//   - slice/array -> the generic `[]t.to-str` / `[n]t.to-str` (already works)
//   - scalar  -> the matching fmt-* helper (fmt-int / fmt-f64 / fmt-str)
func (l *lowerer) valueToStr(v ValueID) ValueID {
	if v == NoVal {
		return v
	}
	t := l.valueTypeOf(v)
	ty := l.mod.Type(t)
	if ty == nil {
		return v
	}
	if ty.Kind == KindOption {
		if uv := l.unwrapOptionOperand(v); uv != NoVal && uv != v {
			v = uv
			ty = l.mod.Type(l.valueTypeOf(v))
			if ty == nil {
				return v
			}
		}
	}
	switch ty.Kind {
	case KindStr:
		return v
	case KindSlice, KindArray:
		return l.sliceToStr(v, ty)
	case KindMap:
		if callee := l.mapToStrCalleeFor(ty); callee != "" {
			l.enqueueCallee(callee)
			if d := l.b.EmitCallMulti([]TypeID{l.b.Type("str")}, []ValueID{v}, callee); len(d) > 0 {
				return d[0]
			}
		}
		return l.mapFieldsToStr(v, ty)
	case KindStruct:
		if callee := l.structToStrCalleeFor(ty); callee != "" {
			l.enqueueCallee(callee)
			if d := l.b.EmitCallMulti([]TypeID{l.b.Type("str")}, []ValueID{v}, callee); len(d) > 0 {
				return d[0]
			}
		}
		// Built-in maps ([str]i64, [str]point, ...) lower to a struct carrying
		// cap/keys/vals/occ fields. Render them as `{k: v, ...}` rather than a
		// raw field dump (which would expose the internal layout).
		if l.isMapStruct(ty) {
			return l.mapFieldsToStr(v, ty)
		}
		return l.structFieldsToStr(v, ty)
	default:
		return l.scalarOrStrToStr(v, ty)
	}
}

// structToStrCalleeFor returns the user-defined `<Type>.to-str` callee for a
// struct receiver, or "" when none exists (valueToStr then falls back to the
// compiler-default field dump). The qualified-type fallback mirrors
// lowerDotField: a local binding may only know the bare type name (`point`)
// while the method is registered under its module-qualified key.
func (l *lowerer) structToStrCalleeFor(ty *Type) string {
	_, qual := l.structFieldsOf(ty.Raw)
	cands := []string{ty.Raw + ".to-str", qual + ".to-str"}
	for _, c := range cands {
		if _, ok := l.funcNames[c]; ok {
			return c
		}
	}
	return ""
}

// mapToStrCalleeFor returns the `<[k]v>.to-str` callee for a built-in map
// receiver, or "" when none exists. str-maps are laid out as structs
// (KindStruct) and handled by structToStrCalleeFor / structFieldsToStr.
// optionInnerRaw drops one option layer from a MIR type: `?T` -> `T`.
//
// Types are structures now, so the answer comes from Type.T; the spelling is
// only the fallback for a type interned without a structural view.
func optionInnerRaw(t *Type) string {
	if t == nil {
		return ""
	}
	if t.T != nil {
		return t.T.OptionInner().Raw()
	}
	return ty.StripOptionRaw(t.Raw)
}

// typeMembersOrSelf returns the union member spellings of a MIR type, or the
// type's own spelling when it is not a union. It is the structured replacement
// for splitting a type text on "|" (the split always yields at least one part).
func typeMembersOrSelf(t *Type) []string {
	if t == nil {
		return nil
	}
	if t.T != nil {
		return t.T.MembersOrSelfRaw()
	}
	return ty.UnionMembersOrSelfRaw(t.Raw)
}

func (l *lowerer) mapToStrCalleeFor(t *Type) string {
	raw := optionInnerRaw(t)
	if ty.IsContainerRaw(raw) {
		if idx := strings.IndexByte(raw, ']'); idx > 0 {
			inner := raw[1:idx] + raw[idx+1:] // "K V"
			mangled := "_" + strings.ReplaceAll(inner, " ", "_x") + ".to-str"
			for _, c := range []string{mangled, "[k]v.to-str"} {
				if _, ok := l.funcNames[c]; ok {
					return c
				}
			}
		}
	}
	return ""
}

// structFieldsOf resolves the ordered FieldInfo slice for a struct raw-type
// name, applying the same qualified-name fallback as lowerDotField.
func (l *lowerer) structFieldsOf(raw string) ([]FieldInfo, string) {
	if fs, ok := l.mod.StructFields[raw]; ok {
		return fs, raw
	}
	for k, fs := range l.mod.StructFields {
		if k == raw || strings.HasSuffix(k, "."+raw) {
			return fs, k
		}
	}
	return nil, raw
}

// isMapStruct reports whether a struct type is a built-in map layout (carrying
// the cap/keys/vals/occ fields that hashmap-*-tmpl instantiates into). Such
// structs must be rendered as `{k: v, ...}`, not as a raw field dump.
func (l *lowerer) isMapStruct(ty *Type) bool {
	if ty == nil {
		return false
	}
	fields, _ := l.structFieldsOf(ty.Raw)
	if len(fields) == 0 {
		return false
	}
	want := map[string]bool{"cap": false, "keys": false, "vals": false, "occ": false}
	for _, f := range fields {
		if _, ok := want[f.Name]; ok {
			want[f.Name] = true
		}
	}
	return want["cap"] && want["keys"] && want["vals"] && want["occ"]
}

// structFieldsToStr renders a struct value as `{name: value, name2: value2}`.
// Each field value is recursively stringified through valueToStr so nested
// aggregates (structs, slices, str-maps) render correctly. Owned string fields
// are cloned before concatenation so the dump does not free the struct's own
// field storage.
func (l *lowerer) structFieldsToStr(v ValueID, ty *Type) ValueID {
	strT := l.b.Type("str")
	fields, _ := l.structFieldsOf(ty.Raw)
	if fields == nil {
		return l.b.EmitStr(OpConst, strT, "<"+ty.Raw+">", "")
	}
	cur := l.b.EmitStr(OpConst, strT, "{", "")
	for i, f := range fields {
		nameSeg := l.b.EmitStr(OpConst, strT, f.Name+": ", "")
		cur = l.concatStr(cur, nameSeg)
		fv := l.b.Emit(OpGetField, l.b.Type(f.TypeRaw), []ValueID{v}, "")
		l.mod.Insts[len(l.mod.Insts)-1].Str = f.Name
		if ft := l.mod.Type(l.b.Type(f.TypeRaw)); ft != nil && ft.Kind == KindStr {
			fv = l.b.Emit(OpClone, l.b.Type("str"), []ValueID{fv}, "")
		}
		cur = l.concatStr(cur, l.valueToStr(fv))
		if i < len(fields)-1 {
			cur = l.concatStr(cur, l.b.EmitStr(OpConst, strT, ", ", ""))
		}
	}
	return l.concatStr(cur, l.b.EmitStr(OpConst, strT, "}", ""))
}

// sliceToStr renders a slice/array as `[e0, e1, ...]`. Every element is
// recursively stringified through valueToStr so scalars, strings, structs,
// nested slices and maps all render faithfully — the std `[]t.to-str` /
// `[n]t.to-str` templates hardcode i64 conversion and mis-render non-i64
// elements (e.g. `['a','b','c']` printed as `[1, 1, ...]`).
//
// It mirrors the loop-control bookkeeping of lowerFor (loopStack/contStack push
// with deferred pop, pre→header→body→update→exit, and terminating `exit` to
// `enclosingCont` only when one exists, leaving it dangling otherwise) so the
// loop composes inside any enclosing control flow — including nested inside
// structFieldsToStr, where valueToStr is called inline to dump a slice field.
func (l *lowerer) sliceToStr(v ValueID, ty *Type) ValueID {
	strT := l.b.Type("str")
	i64T := l.b.Type("i64")
	boolT := l.b.Type("bool")
	if v == NoVal {
		return l.b.EmitStr(OpConst, strT, "<slice>", "")
	}
	elemT := NoType
	if ty != nil && ty.Elem != NoType {
		elemT = ty.Elem
	}
	n := l.b.Emit(OpLen, i64T, []ValueID{v}, "")
	// Seed owned string slots: a concat of two empties yields an alloca-backed
	// slot we can EmitMoveInto into. A bare OpConst "" would be a read-only
	// global and non-movable.
	out := l.concatStr(l.b.EmitStr(OpConst, strT, "", ""), l.b.EmitStr(OpConst, strT, "", ""))
	sep := l.concatStr(l.b.EmitStr(OpConst, strT, "", ""), l.b.EmitStr(OpConst, strT, "", ""))
	comma := l.b.EmitStr(OpConst, strT, ", ", "")

	enclosingCont := NoBlock
	if len(l.contStack) > 0 {
		enclosingCont = l.contStack[len(l.contStack)-1]
	}
	pre := l.b.CurrentBlock()
	header := l.b.NewBlock("slice.hdr")
	body := l.b.NewBlock("slice.body")
	update := l.b.NewBlock("slice.upd")
	exit := l.b.NewBlock("slice.exit")
	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	l.contStack = append(l.contStack, update)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.SetBlock(pre)
	l.b.EmitMoveInto(out, l.b.EmitStr(OpConst, strT, "[", ""))
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	iSlot := l.b.EmitInt(OpConst, i64T, 0, "slice.i")
	l.b.SetBlock(header)
	cond := l.b.Emit(OpLt, boolT, []ValueID{iSlot, n}, "")
	l.b.Terminate(OpCondBr, []ValueID{cond}, []BlockID{body, exit}, "")

	l.b.SetBlock(body)
	var elemV ValueID
	if elemT != NoType {
		elemV = l.b.Emit(OpIndex, elemT, []ValueID{v, iSlot}, "")
	} else {
		elemV = v
	}
	elemStr := l.valueToStr(elemV)
	tmp := l.concatStr(out, sep)
	tmp = l.concatStr(tmp, elemStr)
	l.b.EmitMoveInto(out, tmp)
	l.b.EmitMoveInto(sep, comma)
	// valueToStr may have redirected the current block (e.g. when the element is
	// itself a slice) and already terminated it to `update`; only patch the
	// current block when it is still open.
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}

	l.b.SetBlock(update)
	one := l.b.EmitInt(OpConst, i64T, 1, "")
	nextI := l.b.Emit(OpAdd, i64T, []ValueID{iSlot, one}, "")
	l.b.EmitMoveInto(iSlot, nextI)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(exit)
	l.b.EmitMoveInto(out, l.concatStr(out, l.b.EmitStr(OpConst, strT, "]", "")))
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
	return out
}

// mapFieldsToStr renders a built-in map ([k]v, KindMap) as `{k0: v0, k1: v1,
// ...}`. It mirrors sliceToStr's loop bookkeeping and recursively stringifies
// keys and values through valueToStr. str-maps lower to a KindStruct and are
// handled by their own str-map.to-str / the struct field dump; this is the
// faithful default for the generic map types (e.g. `[str]i64`).
func (l *lowerer) mapFieldsToStr(v ValueID, ty *Type) ValueID {
	strT := l.b.Type("str")
	i64T := l.b.Type("i64")
	boolT := l.b.Type("bool")
	if v == NoVal || ty == nil {
		return l.b.EmitStr(OpConst, strT, "<map>", "")
	}
	fields, _ := l.structFieldsOf(ty.Raw)
	if fields == nil {
		return l.b.EmitStr(OpConst, strT, "<map>", "")
	}
	fieldVal := func(name string) (ValueID, TypeID) {
		for _, f := range fields {
			if f.Name == name {
				ft := l.b.Type(f.TypeRaw)
				fv := l.b.Emit(OpGetField, ft, []ValueID{v}, "")
				l.mod.Insts[len(l.mod.Insts)-1].Str = f.Name
				return fv, ft
			}
		}
		return NoVal, NoType
	}
	capV, _ := fieldVal("cap")
	keysV, keysT := fieldVal("keys")
	valsV, valsT := fieldVal("vals")
	occV, occT := fieldVal("occ")
	if capV == NoVal || keysV == NoVal || valsV == NoVal || occV == NoVal {
		return l.b.EmitStr(OpConst, strT, "<map>", "")
	}
	elemOf := func(t TypeID) TypeID {
		if t == NoType {
			return NoType
		}
		if et := l.mod.Type(t); et != nil && et.Elem != NoType {
			return et.Elem
		}
		return NoType
	}
	occElemT := elemOf(occT)
	keyElemT := elemOf(keysT)
	valElemT := elemOf(valsT)

	out := l.concatStr(l.b.EmitStr(OpConst, strT, "", ""), l.b.EmitStr(OpConst, strT, "", ""))
	sep := l.concatStr(l.b.EmitStr(OpConst, strT, "", ""), l.b.EmitStr(OpConst, strT, "", ""))
	comma := l.b.EmitStr(OpConst, strT, ", ", "")
	colon := l.b.EmitStr(OpConst, strT, ": ", "")

	enclosingCont := NoBlock
	if len(l.contStack) > 0 {
		enclosingCont = l.contStack[len(l.contStack)-1]
	}
	pre := l.b.CurrentBlock()
	header := l.b.NewBlock("map.hdr")
	body := l.b.NewBlock("map.body")
	update := l.b.NewBlock("map.upd")
	exit := l.b.NewBlock("map.exit")
	l.loopStack = append(l.loopStack, loopCtx{exit: exit, update: update})
	defer func() { l.loopStack = l.loopStack[:len(l.loopStack)-1] }()
	l.contStack = append(l.contStack, update)
	defer func() { l.contStack = l.contStack[:len(l.contStack)-1] }()

	l.b.SetBlock(pre)
	l.b.EmitMoveInto(out, l.b.EmitStr(OpConst, strT, "{", ""))
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	iSlot := l.b.EmitInt(OpConst, i64T, 0, "map.i")
	l.b.SetBlock(header)
	cond := l.b.Emit(OpLt, boolT, []ValueID{iSlot, capV}, "")
	l.b.Terminate(OpCondBr, []ValueID{cond}, []BlockID{body, exit}, "")

	// body: only emit `key: value` when this slot is occupied (occ[i] == 1).
	l.b.SetBlock(body)
	occEl := l.b.Emit(OpIndex, occElemT, []ValueID{occV, iSlot}, "")
	oneOcc := l.b.EmitInt(OpConst, occElemT, 1, "")
	isOcc := l.b.Emit(OpEq, boolT, []ValueID{occEl, oneOcc}, "")
	bt := l.b.NewBlock("map.t")
	bf := l.b.NewBlock("map.f")
	l.b.Terminate(OpCondBr, []ValueID{isOcc}, []BlockID{bt, bf}, "")

	l.b.SetBlock(bt)
	keyEl := l.b.Emit(OpIndex, keyElemT, []ValueID{keysV, iSlot}, "")
	valEl := l.b.Emit(OpIndex, valElemT, []ValueID{valsV, iSlot}, "")
	keyStr := l.valueToStr(keyEl)
	valStr := l.valueToStr(valEl)
	tmp := l.concatStr(out, sep)
	tmp = l.concatStr(tmp, keyStr)
	tmp = l.concatStr(tmp, colon)
	tmp = l.concatStr(tmp, valStr)
	l.b.EmitMoveInto(out, tmp)
	l.b.EmitMoveInto(sep, comma)
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}

	l.b.SetBlock(bf)
	if cur := l.b.CurrentBlock(); cur != NoBlock && l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{update}, "")
	}

	l.b.SetBlock(update)
	one := l.b.EmitInt(OpConst, i64T, 1, "")
	nextI := l.b.Emit(OpAdd, i64T, []ValueID{iSlot, one}, "")
	l.b.EmitMoveInto(iSlot, nextI)
	l.b.Terminate(OpBr, nil, []BlockID{header}, "")

	l.b.SetBlock(exit)
	l.b.EmitMoveInto(out, l.concatStr(out, l.b.EmitStr(OpConst, strT, "}", "")))
	if enclosingCont != NoBlock && l.mod.Block(exit).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{enclosingCont}, "")
	}
	return out
}

// concatOperandToStr renders one operand of a `+`/`-` string concatenation as
// a `%str-long`. Operands codegen can already render are returned untouched:
//
//   - str          already a string
//   - int / char   codegen's strFromScalar (decimal, or UTF-8 for a char)
//   - txt          codegen widens it to %str-long. It also LAYS OUT as a
//     struct, so it must be excluded before the KindStruct
//     branch: valueToStr would call txt.to-str instead of widening.
//   - option / ptr no string form; keep the old path so the error surfaces
//     instead of being masked by a bogus conversion.
//
// Everything else — bool, f64, struct, map, slice, array — goes through
// valueToStr, the same `to-str` auto-execution print uses. bool therefore
// renders "true"/"false" here for the same reason print(b) does.
func (l *lowerer) concatOperandToStr(v ValueID, alreadyStr bool) ValueID {
	if alreadyStr || v == NoVal {
		return v
	}
	ty := l.mod.Type(l.valueTypeOf(v))
	if ty == nil || ty.Raw == "txt" {
		return v
	}
	switch ty.Kind {
	case KindInt, KindChar, KindOption, KindPtr, KindVoid, KindUnknown, KindEnum, KindFunc:
		return v
	}
	return l.valueToStr(v)
}

// concatStr concatenates two `%str-long` values via the synthetic $str_concat
// helper used elsewhere by the named-format lowering.
func (l *lowerer) concatStr(a, b ValueID) ValueID {
	if a == NoVal || b == NoVal {
		return a
	}
	d := l.b.EmitCallMulti([]TypeID{l.b.Type("str")}, []ValueID{a, b}, "$str_concat")
	if len(d) > 0 {
		return d[0]
	}
	return a
}

// scalarOrStrToStr renders a scalar (or str) value as a `%str-long` via the
// matching fmt-* helper, mirroring lowerFormatField's scalar dispatch.
func (l *lowerer) scalarOrStrToStr(v ValueID, t *Type) ValueID {
	if v == NoVal || t == nil {
		return v
	}
	strT := l.b.Type("str")
	raw := ty.StripOptionRaw(t.Raw)
	switch {
	case raw == "str":
		return v
	case raw == "f64" || raw == "f32" || raw == "float" || raw == "double":
		l.enqueueCallee("fmt-f64")
		if d := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{v, l.b.EmitStr(OpConst, strT, "", "")}, "fmt-f64"); len(d) > 0 {
			return d[0]
		}
		return v
	case raw == "bool":
		// bool.to-str renders "true"/"false" — the documented form, and the one
		// `b.to-str()` produces. fmt-int (the generic integer path) would leak
		// the i1 representation as "1"/"0", so print(b), `{b}` and `'b=' - b`
		// would all disagree with an explicit to-str call.
		// No enqueueCallee: a builtin has no HIR body to lower; codegen
		// dispatches the forward symbol straight to emitBuiltinBoolToStr.
		if d := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{v}, "bool-to-str"); len(d) > 0 {
			return d[0]
		}
		return v
	case isIntegerMIRType(raw):
		l.enqueueCallee("fmt-int")
		argV := v
		i64T := l.b.Type("i64")
		if l.valueTypeOf(v) != i64T {
			if lt := l.mod.Type(l.valueTypeOf(v)); lt != nil && isIntegerMIRType(lt.Raw) && lt.Raw != "i64" {
				argV = l.b.Emit(OpCast, i64T, []ValueID{v}, "")
			}
		}
		if d := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{argV, l.b.EmitStr(OpConst, strT, "", "")}, "fmt-int"); len(d) > 0 {
			return d[0]
		}
		return v
	case raw == "i128" || raw == "u128":
		// 128-bit integers bypass fmt-int (i64-only, would truncate) and route to
		// the native @str_from_i128/@str_from_u128 helpers via these callees.
		return l.int128ToStr(v, raw, strT)
	default:
		return v
	}
}

// int128ToStr renders an i128/u128 MIR value as a fresh `str` by calling the
// `i128-to-str`/`u128-to-str` callee, which codegen dispatches to the native
// @str_from_i128/@str_from_u128 decimal helpers. Used by string conversion
// (valueToStr) and interpolation (lowerFormatField) so 128-bit values print in
// full rather than being truncated to the low 64 bits by fmt-int.
func (l *lowerer) int128ToStr(v ValueID, raw string, strT TypeID) ValueID {
	fn := "i128-to-str"
	if raw == "u128" {
		fn = "u128-to-str"
	}
	l.enqueueCallee(fn)
	if d := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{v}, fn); len(d) > 0 {
		return d[0]
	}
	return v
}

// lowerOptionPrettyInline renders an option by its discriminant: tag 0 (ok)
// shows the payload's own pretty value, tag 1 (nil) renders "nil", and tag 2
// (err) peels the error payload and calls its .pretty() (std err.pretty). It runs
// without a std helper: global.no only declares option methods, so their bodies
// never enter the merged HIR program. The shared sink slot mirrors the no-phi
// convergence used by lowerNestedIndex.
func (l *lowerer) lowerOptionPrettyInline(v ValueID, optT TypeID) ValueID {
	strT := l.b.Type("str")
	// `?no` — an option whose payload type is UNINHABITED. Its `ok` (tag 0)
	// arm is unreachable by construction (no `no` value exists), so skip the
	// payload peel below. The `err` (tag 2) arm IS reachable and its payload
	// is a boxed err.err — it must be rendered by the tag dispatch below, not
	// short-circuited to the constant "nil" (which hid err returns behind a
	// false nil in `{e}` / `e.pretty()` and contradicted option.pretty's
	// "err → err.pretty" contract). See uninhabitedOptionType.
	noPayload := uninhabitedOptionType(l.mod.Type(optT))
	sink := l.b.EmitStr(OpConst, strT, "", "")
	if sink == NoVal {
		return NoVal
	}
	boolT := l.b.Type("bool")
	// Present test (tag-only): true for ok (0) and err (2), false for nil (1).
	nilConst := l.b.EmitInt(OpConst, optT, 0, "")
	present := l.b.Emit(OpNe, boolT, []ValueID{v, nilConst}, "")
	if present != NoVal {
		l.b.Mod.Insts[len(l.b.Mod.Insts)-1].TagOnly = true
	}
	// Err test (tag-only): tag 2. Use the same EmitOptionWrap pattern as
	// lowerNestedIndex, which is proven for every element kind.
	errPattern := l.b.EmitOptionWrap(optT, 2, NoVal)
	isErr := NoVal
	if errPattern != NoVal {
		isErr = l.b.Emit(OpEq, boolT, []ValueID{v, errPattern}, "")
		if isErr != NoVal {
			l.b.Mod.Insts[len(l.b.Mod.Insts)-1].TagOnly = true
		}
	}
	okBlk := l.b.NewBlock("optpretty.ok")
	nilBlk := l.b.NewBlock("optpretty.nil")
	mergeBlk := l.b.NewBlock("optpretty.merge")
	errBlk := NoBlock
	if isErr != NoVal && present != NoVal {
		// optpretty.check is built only here: an unbuilt block with no
		// predecessor and no terminator would get a stray `ret void` from
		// ensureReturn and fail verification in non-void functions.
		errBlk = l.b.NewBlock("optpretty.err")
		checkBlk := l.b.NewBlock("optpretty.check")
		l.b.Terminate(OpCondBr, []ValueID{isErr}, []BlockID{errBlk, checkBlk}, "")
		l.b.SetBlock(checkBlk)
		l.b.Terminate(OpCondBr, []ValueID{present}, []BlockID{okBlk, nilBlk}, "")
	} else if present != NoVal {
		l.b.Terminate(OpCondBr, []ValueID{present}, []BlockID{okBlk, nilBlk}, "")
	} else {
		l.b.Terminate(OpBr, nil, []BlockID{okBlk}, "")
	}
	l.b.SetBlock(okBlk)
	if !noPayload {
		if payload := l.unwrapOptionOperand(v); payload != NoVal {
			ps := NoVal
			if l.prettyAvailable(payload) {
				ps = l.valueToPretty(payload)
			}
			if ps == NoVal {
				// Floats (and isolated lowerings) skip implicit pretty so that
				// print keeps the capture-stable builtin renderer. An explicit
				// option .pretty() must still render the payload value, so fall
				// back to the fmt-* path for the payload here.
				ps = l.scalarOrStrToStr(payload, l.mod.Type(l.valueTypeOf(payload)))
			}
			if ps != NoVal {
				// ok renders the payload itself (no `ok(...)` wrapper): the
				// caller sees the concrete value, e.g. `?i64 = 7` prints "7".
				l.b.EmitMoveInto(sink, ps)
			}
		}
	}
	if cur := l.b.CurrentBlock(); l.mod.Block(cur).Term == nil {
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}
	l.b.SetBlock(nilBlk)
	if l.mod.Block(nilBlk).Term == nil {
		if nv := l.b.EmitStr(OpConst, strT, "nil", ""); nv != NoVal {
			l.b.EmitMoveInto(sink, nv)
		}
		l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
	}
	if errBlk != NoBlock {
		// err renders the error payload's .pretty() (std err.pretty:
		// 'code.<variant>: <msg> at <file>:<line>:<col>'). Peel the boxed
		// err.err via TransferPeel, which CLONES its owned leaves — the
		// option keeps its own payload and frees it once, so no double-free.
		l.b.SetBlock(errBlk)
		if l.mod.Block(errBlk).Term == nil {
			errT := l.b.Type(l.mod.OptionErrRaw)
			if errT == NoType || errT == l.voidType {
				errT = l.b.Type("str")
			}
			if errT != NoType && errT != l.voidType {
				peeled := l.b.Emit(OpMove, errT, []ValueID{v}, "")
				if peeled != NoVal {
					l.b.Mod.Insts[len(l.b.Mod.Insts)-1].Transfer = l.transferForMoveInto(peeled, v)
					ps := NoVal
					if l.prettyAvailable(peeled) {
						ps = l.valueToPretty(peeled)
					}
					if ps == NoVal {
						ps = l.scalarOrStrToStr(peeled, l.mod.Type(l.valueTypeOf(peeled)))
					}
					if ps != NoVal {
						l.b.EmitMoveInto(sink, ps)
					}
				}
			}
			l.b.Terminate(OpBr, nil, []BlockID{mergeBlk}, "")
		}
	}
	l.b.SetBlock(mergeBlk)
	return sink
}

// uninhabitedOptionType reports whether t is an option over an UNINHABITED
// payload (`?no`). Such an option can only ever be `nil` or `err(…)`: its ok
// arm cannot be constructed, and its payload word is never written.
//
// Structural view first; the spelling is the fallback for a type interned
// without one (isolated lowerings), mirroring optionInnerRaw.
func uninhabitedOptionType(t *Type) bool {
	if t == nil {
		return false
	}
	if t.T != nil {
		return t.T.IsUninhabited()
	}
	return ty.IsNoRaw(ty.StripOptionRaw(t.Raw))
}

// prettyAvailable reports whether the current module has a callable
// `.pretty()` for v. It is deliberately side-effect free: unlike
// unwrapOptionOperand it inspects the option's Elem type instead of emitting
// an extract, so callers can probe before committing to a lowering path.
func (l *lowerer) prettyAvailable(v ValueID) bool {
	if v == NoVal {
		return false
	}
	t := l.valueTypeOf(v)
	ty := l.mod.Type(t)
	if ty == nil {
		return false
	}
	if ty.Kind == KindOption {
		// `?no` has an uninhabited ok payload, but lowerOptionPrettyInline
		// renders its nil / boxed-err tag without ever peeling a payload.
		if uninhabitedOptionType(ty) {
			return true
		}
		if ty.Elem == NoType {
			return false
		}
		payload := l.mod.Type(ty.Elem)
		return payload != nil && l.prettyCalleeFor(payload) != ""
	}
	return l.prettyCalleeFor(ty) != ""
}

// valueToPretty renders a value as a source-literal-style `%str-long` by
// calling its receiver's `.pretty()` method. It is the shared entry point for
// bare format fields and for ordinary print-family arguments.
//
// Unlike valueToStr, an option is rendered by lowerOptionPrettyInline: ok
// shows the payload's own pretty value, nil shows "nil", and err shows the
// error's pretty value (including for `?no`, whose ok arm is unreachable).
func (l *lowerer) valueToPretty(v ValueID) ValueID {
	if v == NoVal {
		return v
	}
	t := l.valueTypeOf(v)
	ty := l.mod.Type(t)
	if ty == nil {
		l.unsupported(l.curFuncName(), "pretty", "value has no type for .pretty()")
		return NoVal
	}
	strT := l.b.Type("str")
	if ty.Kind == KindOption {
		// global.no only declares option methods; its bodies never reach the
		// merged HIR program. Render inline instead: branch on the option tag,
		// call the PAYLOAD's .pretty() only in the ok arm, and converge through
		// a shared str slot (MIR has no phi; see lowerNestedIndex).
		if pv := l.lowerOptionPrettyInline(v, t); pv != NoVal {
			return pv
		}
		l.unsupported(l.curFuncName(), "pretty", "option.pretty lowering failed")
		return NoVal
	}
	callee := l.prettyCalleeFor(ty)
	if callee == "" {
		// Isolated lowerings (Go unit tests, snippet tools) do not load the
		// std prelude. Return NoVal so callers can fall back deliberately;
		// feeding the raw scalar to $str_concat would produce broken IR.
		return NoVal
	}
	l.enqueueCallee(callee)
	if d := l.b.EmitCallMulti([]TypeID{strT}, []ValueID{v}, callee); len(d) > 0 {
		return d[0]
	}
	l.unsupported(l.curFuncName(), "pretty", "call to "+callee+" produced no result")
	return NoVal
}

// prettyCalleeFor resolves the `.pretty()` callee for a MIR type. It mirrors
// toStrCalleeFor's mangled-generic priority (a monomorphised `_xi64.pretty`
// must beat the bare `[]t.pretty` template) and adds the scalar/option names
// used by the new std pretty methods.
func (l *lowerer) prettyCalleeFor(ty *Type) string {
	if ty == nil {
		return ""
	}
	elem := ""
	if ty.Elem != NoType {
		if et := l.mod.Type(ty.Elem); et != nil {
			elem = et.Raw
		}
	}
	raw := optionInnerRaw(ty)
	var cands []string
	if ty.Kind == KindOption {
		cands = append(cands, "option.pretty", "global.option.pretty")
	}
	if elem != "" {
		if closeB := strings.IndexByte(raw, ']'); closeB > 0 {
			size := raw[1:closeB]
			if size != "" {
				cands = append(cands, "_"+size+"x"+elem+".pretty")
			}
		}
		cands = append(cands, "_x"+elem+".pretty", "[]"+elem+".pretty")
	}
	if raw != "" {
		cands = append(cands, raw+".pretty")
	}
	switch raw {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128":
		cands = append(cands, "int.pretty")
	case "no":
		// `?no` — the payload type is UNINHABITED, so no payload value can ever
		// exist and no `no.pretty` can be defined (methods live on values).
		// Answering `int.pretty` here is a PROBE, not a call: it makes
		// prettyAvailable report "this option knows how to render itself", after
		// which lowerOptionPrettyInline dispatches on the tag (nil → "nil",
		// err → boxed err.err pretty), skipping the unreachable ok payload peel.
		cands = append(cands, "int.pretty")
	}
	// Do NOT fall back to the bare `[]t.pretty` / `[n]t.pretty` templates:
	// they are unmonomorphised, their bodies call `t.pretty`/`t.to-str`, and
	// enqueueing one produces `unknown callee t.to-str` (decl_widen_test).
	// Concrete containers must resolve to `_xElem.pretty` / `_NxElem.pretty`.
	for _, c := range cands {
		if _, ok := l.funcNames[c]; ok {
			return c
		}
	}
	return ""
}

// toStrCalleeFor returns the `to-str` callee registered for a slice/array
// receiver type, or "" when none exists (the argument is then printed as-is,
// which codegen will report rather than silently mis-render).
//
// Generic std methods are monomorphized by the front end under a mangled name
// (`[]t.to-str` on a []i64 becomes `_xi64.to-str`, `[n]t.to-str` on a [4]i64
// becomes `_4xi64.to-str`), so the mangled forms must be tried BEFORE the
// generic template names — a call to the bare template has no body and would
// be reported as an undefined callee.
func (l *lowerer) toStrCalleeFor(ty *Type) string {
	elem := ""
	if ty.Elem != NoType {
		if et := l.mod.Type(ty.Elem); et != nil {
			elem = et.Raw
		}
	}
	raw := optionInnerRaw(ty)
	var cands []string
	if elem != "" {
		if closeB := strings.IndexByte(raw, ']'); closeB > 0 {
			size := raw[1:closeB]
			if size != "" {
				cands = append(cands, "_"+size+"x"+elem+".to-str")
			}
		}
		cands = append(cands, "_x"+elem+".to-str", "[]"+elem+".to-str")
	}
	cands = append(cands, "[]t.to-str", "[n]t.to-str")
	for _, c := range cands {
		if _, ok := l.funcNames[c]; ok {
			return c
		}
	}
	return ""
}

// bindTarget binds a multi-assign target node (normally a KIdent) to the given
// MIR value. An already-bound name is written into its existing slot (a
// reassignment) rather than rebound, matching the single-assign path.
func (l *lowerer) bindTarget(targetID int32, v ValueID) {
	tn := l.pkg.Node(targetID)
	if tn == nil {
		return
	}
	if tn.Kind == hir.KIndex {
		// a[i] = v — the multi-assign form of an indexed store. Mirrors the
		// KIndex case of lowerAssignNode so `fields[n], pos = f()` writes each
		// returned value into the container element instead of dropping the
		// target. Previously this hit `unsupported`, which left the element
		// unwritten and the slot unbound: csv.parse-line ran the loop (pos/n
		// advanced) but every fields[n] store was silently discarded, so the
		// returned slice had n elements that were all empty/uninitialised.
		if v == NoVal {
			return
		}
		var arrID, idxID int32
		i := 0
		for _, c := range l.pkg.Children(targetID) {
			if i == 0 {
				arrID = c
			} else {
				idxID = c
				break
			}
			i++
		}
		arrV := l.lowerExpr(arrID)
		// An index expression is ALWAYS integer-typed. Lower it with a cleared
		// typeHint so the read's target type never leaks into the index
		// arithmetic (mirrors lowerAssignNode's KIndex case).
		savedIdxHint := l.typeHint
		l.typeHint = NoType
		idxV := l.lowerExpr(idxID)
		l.typeHint = savedIdxHint
		if arrV == NoVal || idxV == NoVal {
			return
		}
		// A map target is a put (`x, m['k'] = f()` writes by key), not an
		// element store — same rule as lowerAssignNode's KIndex case.
		if mapRaw, _, _, isMap := l.mapIndexTypes(arrV); isMap {
			l.lowerMapIndexStore(arrV, idxV, v, mapRaw)
			return
		}
		// Implicit `ok(v)` wrap for `a[i] = scalar` where `a` is a `[]?T`
		// (same rule as the KIdent reassignment / lowerAssignNode paths); the
		// mirror case (a `?T` value into a plain `T` element) keeps the payload.
		if eT := l.indexElemType(arrV); eT != NoType {
			v = l.wrapOptionIfNeeded(eT, v)
			v = l.unwrapOptionForElem(eT, v)
		}
		stID := l.b.EmitVoid(OpIndexStore, []ValueID{arrV, idxV, v}, "")
		l.mod.Insts[stID].InBounds = l.pkg.Node(targetID).Has(hir.FlagInBounds)
		return
	}
	if tn.Kind != hir.KIdent {
		l.unsupported(l.curFuncName(), "multi-assign", "unsupported target kind "+hir.KindNames[tn.Kind])
		return
	}
	nm := l.pkg.Str(tn.S)
	// `_` is a DISCARD, not a binding: `ref, _ = f()` must drop the second
	// result without touching `locals`. Without this the result is moved into
	// whatever local was previously named `_` (a discarded loop variable picks
	// up a stale, wrong-typed slot) and that name stays bound for the rest of
	// the function. See identBorrowTarget for the fatal shape this produced.
	if nm == "_" {
		return
	}
	// A multi-assign target is a WRITE, so any compile-time constant recorded
	// for that name is stale from here on. scanReassignedNames catches the
	// common (loop-body-reads-first) case up front; this half covers the
	// straightforward ordering where the read follows the write.
	delete(l.constLocals, nm)
	if v == NoVal {
		l.bindPlaceholder(targetID)
		return
	}
	if existing, ok := l.locals[nm]; ok {
		if v == existing {
			// Self-assignment (`it = it`): the RHS lowered to the same slot as
			// the target. Skipping the drop+move avoids freeing already-freed
			// memory (double free / use-after-free). See lowerAssignNode /
			// lowerLet for the rationale.
			return
		}
		if l.isOwnedLocal(existing) {
			// Owned reassignment: free the old value, move the new one in. See
			// lowerAssignNode for the memory-safety rationale.
			l.b.EmitVoid(OpDrop, []ValueID{existing}, "")
		}
		l.b.EmitMoveInto(existing, v)
		return
	}
	// A multi-assign target may name a MODULE-LEVEL global rather than a
	// function local (e.g. a top-level `i = 0` rebound by `i, _ = bump(i)`
	// inside a loop). The single-target path (lowerAssignNode) resolves such a
	// name via globalVisible/lowerGlobalRef and stores into the global's slot.
	// Without the same write-back here, bindTarget created a fresh LOCAL
	// binding: the new value reached only that local while every later read of
	// the name — notably the enclosing loop condition — kept reading the stale
	// global, so the loop never advanced (r02-loop-double-bind: 569529 lines of
	// `0` in 3 s). Mirror lowerAssignNode's global store exactly, including the
	// owned-global drop/transfer bookkeeping.
	if l.globalVisible(nm) {
		if gslot, ok := l.globals[nm]; ok && gslot == v {
			// Self-assignment to a module global: no-op.
			return
		}
		gv := l.lowerGlobalRef(nm)
		if gv == NoVal {
			l.unsupported(l.curFuncName(), "multi-assign", "assignment to unresolvable global "+nm)
			return
		}
		if t := l.valueTypeOf(gv); t == NoType || t == l.voidType {
			l.unsupported(l.curFuncName(), "multi-assign", "assignment to void-typed global "+nm)
			return
		}
		if !l.storeOwnedGlobal(gv, v) {
			l.b.EmitMoveInto(gv, v)
		}
		return
	}
	l.locals[nm] = v
}

// bindPlaceholder binds a target name to a zero-initialized value of its
// declared type. Used when a multi-assign's callee has no known result types,
// so the target still resolves for later reads instead of cascading into
// "unresolved identifier" for the rest of the function.
func (l *lowerer) bindPlaceholder(targetID int32) {
	tn := l.pkg.Node(targetID)
	if tn == nil || tn.Kind != hir.KIdent {
		return
	}
	nm := l.pkg.Str(tn.S)
	if nm == "_" {
		return // discard target, never a binding
	}
	if _, ok := l.locals[nm]; ok {
		return
	}
	t := l.typeOfNode(tn)
	if t == NoType || t == l.voidType {
		t = l.b.Type("i64")
	}
	l.locals[nm] = l.b.EmitInt(OpConst, t, 0, "")
}

// lowerAssignTargets binds N target nodes from N value expressions. Used for
// the non-call form of a multi-assign.
func (l *lowerer) lowerAssignTargets(valueIDs, targets []int32) {
	for i, t := range targets {
		if i >= len(valueIDs) {
			break
		}
		l.bindTarget(t, l.lowerExpr(valueIDs[i]))
	}
}

// enqueueCallee schedules a referenced function for lowering (reachability).
func (l *lowerer) enqueueCallee(callee string) {
	if callee == "" {
		return
	}
	if id, ok := l.funcNames[callee]; ok && !l.lowered[callee] {
		already := false
		for _, w := range l.worklist {
			if w == callee {
				already = true
				break
			}
		}
		if !already {
			l.worklist = append(l.worklist, callee)
			_ = id
		}
	}
}

// isOwnedLocal reports whether v is an owned (heap-owning) value that is local to
// the current function — i.e. defined by an instruction, not a parameter. Params
// are borrowed (owned by the caller), so assignment to an owned local is the only
// reassignment case that would leak under the v1 move model.
// trimViewPrefix strips the option and view markers from a receiver type name
// so a method call through a view resolves against the BORROWED type:
// `?&point` / `&point` -> `point`. A view is `T*` at the LLVM level and a
// method's `self` parameter is also `T*`, so the receiver passes through
// unchanged — only the callee NAME needs the strip.
func trimViewPrefix(raw string) string {
	raw = ty.StripOptionRaw(raw)
	raw = ty.StripViewRaw(raw)
	return raw
}

// isViewRaw reports whether a nolang type string is a VIEW type (`&T`) or an
// option of one (`?&T`). Views are non-owning borrows: they are never dropped
// (ClassifyOwnership returns false) and are represented as `T*` in LLVM.
func isViewRaw(raw string) bool {
	raw = ty.StripOptionRaw(raw)
	return ty.IsViewRaw(raw)
}

// typeRaw returns the nolang type string of a MIR type id ("" when unknown).
func (l *lowerer) typeRaw(t TypeID) string {
	if t == NoType {
		return ""
	}
	if ty := l.mod.Type(t); ty != nil {
		return ty.Raw
	}
	return ""
}

// viewTargetType returns the type ID when `name` is a VIEW-typed binding
// (already declared, or declared on this very `let`), and NoType otherwise.
// Views are `&T` / `?&T` and are bound by borrow, not by copy.
func (l *lowerer) viewTargetType(name string, n *hir.Node) TypeID {
	if ex, ok := l.locals[name]; ok {
		if t := l.valueTypeOf(ex); t != NoType && isViewRaw(l.typeRaw(t)) {
			return t
		}
	}
	if n == nil {
		return NoType
	}
	if dt := l.letDeclaredType(n); dt != NoType && dt != l.voidType {
		if dty := l.mod.Type(dt); dty != nil && isViewRaw(dty.Raw) {
			return dt
		}
	}
	return NoType
}

// lowerBorrow lowers the `&x` half of a view binding: it emits an OpBorrow on
// the value `x` named by the HIR node id, yielding a `&T` pointer to x's
// storage. Returns NoVal when the node is not a borrowable local/parameter
// reference (the checker has already rejected such a binding).
func (l *lowerer) lowerBorrow(id int32) ValueID {
	n := l.pkg.Node(id)
	if n == nil || n.Kind != hir.KIdent {
		return NoVal
	}
	nm := l.pkg.Str(n.S)
	// A view's lifetime is the RECEIVER's: it may only bind to `self`. Binding
	// it to any other local would leave it dangling the moment the method
	// returns, which is exactly what "view 只綁定 self" rules out.
	if nm != "self" {
		l.unsupported(l.curFuncName(), "view", "a view can only bind to 'self', not '"+nm+"' (the borrow would outlive it)")
		return NoVal
	}
	src, ok := l.locals[nm]
	if !ok {
		return NoVal
	}
	st := l.valueTypeOf(src)
	if st == NoType || st == l.voidType {
		return NoVal
	}
	// The borrow's type is `&T` where T is the SOURCE's type. Strip a leading
	// `?` so binding to an optional view (`v ?&point = self`) yields `&point`
	// (the option wrap is applied afterwards) rather than `&?point`.
	raw := ty.StripOptionRaw(l.typeRaw(st))
	if raw == "" {
		return NoVal
	}
	// A source that is ALREADY a view (e.g. the peeled payload of a `?&T`, or
	// a `&T` local) is already a pointer — borrowing it again would produce a
	// `&&T` and point at the view's own slot instead of the borrowed value.
	// Leave those to the normal (copy / alias) path.
	if ty.IsViewRaw(raw) {
		return NoVal
	}
	return l.borrowValue(src)
}

// lowerAddressOf lowers the native `&x` address-of expression to an OpCast
// with Inst.AddrOf set: the LLVM backend takes the address of x's storage slot
// (ptrtoint to i64), yielding the raw `*T` pointer expected by FFI calls.
// Only addressable local/parameter identifiers are supported for now; lifting
// this restriction to arbitrary lvalues requires a general lvalue-address
// lowering path.
func (l *lowerer) lowerAddressOf(id int32) ValueID {
	n := l.pkg.Node(id)
	if n == nil {
		return NoVal
	}
	var operand int32
	for _, c := range l.pkg.Children(id) {
		operand = c
		break
	}
	on := l.pkg.Node(operand)
	if on == nil || on.Kind != hir.KIdent {
		l.unsupported(l.curFuncName(), "address-of", "`&` requires an addressable local variable")
		return NoVal
	}
	name := l.pkg.Str(on.S)
	src, ok := l.locals[name]
	if !ok || src == NoVal {
		l.unsupported(l.curFuncName(), "address-of", "cannot take the address of '"+name+"': no local slot")
		return NoVal
	}
	raw := l.valueRaw(src)
	if raw == "" || raw == "void" || ty.IsPtrRaw(raw) || ty.IsViewRaw(raw) {
		l.unsupported(l.curFuncName(), "address-of", "cannot take the address of '"+name+"' of type "+raw)
		return NoVal
	}
	dst := l.b.Emit(OpCast, l.b.Type("*"+raw), []ValueID{src}, "")
	if dst == NoVal {
		return NoVal
	}
	inst := &l.mod.Insts[len(l.mod.Insts)-1]
	inst.AddrOf = true
	// Pin any heap-owning source until the raw pointer's last use (mirrors
	// `as *byte` / Inst.BorrowSrc), so `p = &a` cannot outlive a's buffer.
	if val := l.mod.Value(src); val != nil {
		if t := l.mod.Type(val.Type); t != nil && t.Owned && (t.Kind == KindSlice || t.Kind == KindStr) {
			inst.BorrowSrc = src
		}
	}
	return dst
}

// borrowValue emits an OpBorrow on an already-lowered value, yielding a `&T`
// pointer to that value's storage.
//
// It is the generalized form of lowerBorrow: that one only ever borrows `self`
// (a method-result view, whose lifetime is the receiver's), whereas a STRUCT
// FIELD declared `f &T` borrows whatever value the field is initialized or
// assigned from. Returns NoVal when the value has no addressable storage or is
// already a pointer, in which case the caller falls back to the copy path.
func (l *lowerer) borrowValue(v ValueID) ValueID {
	if v == NoVal {
		return NoVal
	}
	st := l.valueTypeOf(v)
	if st == NoType || st == l.voidType {
		return NoVal
	}
	raw := ty.StripOptionRaw(l.typeRaw(st))
	if raw == "" || ty.IsViewRaw(raw) {
		return NoVal
	}
	return l.b.Emit(OpBorrow, l.b.Type("&"+raw), []ValueID{v}, "")
}

func (l *lowerer) isOwnedLocal(v ValueID) bool {
	if v <= NoVal {
		return false
	}
	f := l.mod.Func(l.curFunc)
	if f == nil {
		return false
	}
	for _, p := range f.Params {
		if p == v {
			return false
		}
	}
	return l.mod.isOwnedVal(f, v)
}

// rebindOwnsHeap reports whether re-binding `v` must free its OLD content
// before the new value is moved in.
//
// It is isOwnedLocal (str / vec / []T / map / ?owned) PLUS a struct that owns
// heap through inline `str` leaves or pointer-laid-out fields. Such a struct is
// deliberately NOT Type.Owned — see isOwnedVal's comment: Type.Owned doubles as
// the lowerer's "does a binding alias" signal, and widening it would turn every
// struct binding into an alias. But the DROP machinery DOES own it
// (dropOwnsHeap -> typeOwnsHeap, and emitDrop frees it with the recursive
// struct destructor), so a rebind that skips the drop leaks every owned field.
//
// Measured before this: re-binding a `holder { s str }` local leaked one
// 40-byte string buffer per rebind. The leak was also LOAD-BEARING: it kept the
// caller's buffer alive after the rebind, which is the only reason the async
// spawn-boundary argbuf aliasing it did not read freed memory
// (tests/async-ownership.no test 7).
//
// Params stay excluded, exactly as in isOwnedLocal: an input param is borrowed
// and a result param is caller-owned, so neither may be freed here. Result
// params are a subset of f.Params, so one loop covers both.
func (l *lowerer) rebindOwnsHeap(v ValueID) bool {
	if v <= NoVal {
		return false
	}
	if l.isOwnedLocal(v) {
		return true
	}
	if f := l.mod.Func(l.curFunc); f != nil {
		for _, p := range f.Params {
			if p == v {
				return false
			}
		}
	}
	t := l.mod.Type(l.valueTypeOf(v))
	if t == nil || t.Kind != KindStruct {
		return false
	}
	key := l.mod.StructKeyOf(t.Raw)
	if key == "" {
		return false
	}
	return l.mod.StructHasOwnedLeafFields(key) || l.mod.StructHasPtrFields(key)
}

// carryAsyncResType propagates a task's result type from the value holding an
// OpRun handle to the slot that value is being moved into.
//
// asyncResTypes is keyed by MIR value id, but `awy <handle-var>` resolves the
// handle through the LOCAL's current value id — which is the slot the OpRun
// result was moved into, not the OpRun result id itself. Without propagation an
// already-declared handle variable is awaited as an untyped i64 and the result
// buffer is reinterpreted: a `str` result comes out as its LENGTH.
//
//	holder { s str }
//	echo-holder-async = (h holder) (r str) { r = h.s }
//	t i64 = 0
//	t = run echo-holder-async(h)   ; reassignment, not a fresh binding
//	print(awy t)                   ; printed 40, want the 40-char string
//
// The entry is CLEARED when src is not a handle, so a later `awy t` cannot pick
// up a stale result type left by a previous task.
//
// The destination is also a NEW REFERENCE to the same %task, so it retains
// (OpTaskRetain) — the R-tier discipline is one count per reference, released by
// OpAwait. Both call sites invoke this immediately after the EmitMoveInto that
// created the reference, so the retain lands in the right order.
//
// ⚠️ The retain is gated on asyncHandles (handle IDENTITY), not on the result
// type being present: a void task is a handle with no result type, and gating on
// asyncResTypes made every rebind of a void task's handle skip the retain
// (measured SIGSEGV). Both maps are carried, and both are cleared for a
// non-handle source so neither a stale result type nor a stale handle identity
// can survive a rebind.
func (l *lowerer) carryAsyncResType(dst, src ValueID) {
	if dst <= NoVal {
		return
	}
	if !l.asyncHandles[src] {
		delete(l.asyncResTypes, dst)
		delete(l.asyncHandles, dst)
		return
	}
	l.asyncHandles[dst] = true
	if rt, ok := l.asyncResTypes[src]; ok {
		l.asyncResTypes[dst] = rt
	} else {
		delete(l.asyncResTypes, dst)
	}
	if dst != src {
		l.b.EmitVoid(OpTaskRetain, []ValueID{dst}, "")
	}
}

// elementTypeOf returns the element type of a value that is an array/slice/option.
// Used to type the result of an index expression or the target of an index store.
func (l *lowerer) elementTypeOf(v ValueID) TypeID {
	if v <= NoVal {
		return l.voidType
	}
	var t TypeID
	if f := l.mod.Func(l.curFunc); f != nil {
		if tt, ok := f.LocalTypes[v]; ok {
			t = tt
		}
	}
	if t == NoType {
		if val := l.mod.Value(v); val != nil {
			t = val.Type
		}
	}
	if t == NoType {
		return l.voidType
	}
	ty := l.mod.Type(t)
	if ty != nil {
		return l.elemTypeOfType(ty)
	}
	return l.voidType
}

// indexElemHintType returns the element type an index READ is typed with when it
// appears as a comparison operand.
//
// The checker's inferred type for the subscript wins when it is a concrete
// non-option type, because that is the type the rest of the pipeline already
// agrees on. `[]?T` is skipped (its read already yields the option, and `??T` is
// not a type any read produces).
//
// A `txt` receiver is the case that needs the override. `elemTypeOfType(txt)`
// reports the raw `i8` the backend loads (that is the BYTE identity the write
// side needs), but a code-point read is what the language exposes: the checker
// rejects `b byte = t[0]` with "cannot assign char value to byte". Typing the
// comparison read `?i8` made `t[0] == 'c'` render the byte as DECIMAL TEXT
// ("99" vs "c") and answer false with no diagnostic — while `s[0] == 'a'` on a
// `str` was true. Comparing through `?char` makes the two receivers agree; an
// integer literal (`t[0] == 99`) still compares numerically.
func (l *lowerer) indexElemHintType(id int32, cty *Type) TypeID {
	if raw := l.pkg.InferredType(id); raw != "" && raw != "void" && !ty.IsOptionRaw(raw) {
		if t := l.b.Type(raw); t != l.voidType {
			if tt := l.mod.Type(t); tt != nil && tt.Kind != KindOption {
				return t
			}
		}
	}
	if cty != nil && cty.Raw == "txt" {
		return l.b.Type("char")
	}
	return l.elemTypeOfType(cty)
}

// cmpIndexSafeHint returns the `?elem` type an index read must be lowered with
// when it is an operand of a comparison, or NoType when the node is not an
// index read (or is a map lookup, whose read is already `?V`).
//
// It exists because the safe-index branch in the KIndex case keys off the
// CONSUMER's type hint: a typed binding supplies one, a comparison does not.
// Without this, `a[i] == 5` lowered to a bare unchecked `OpIndex` — the read the
// docs say cannot happen (〈安全索引〉: 索引讀取的結果恆為 ?T，越界回傳 nil).
//
// Map subscripts are excluded on purpose: `m[k]` lowers to hashmap.get, which
// already returns `?V`, and forcing an option hint here would wrap it twice.
func (l *lowerer) cmpIndexSafeHint(id int32, variantPattern bool) TypeID {
	n := l.pkg.Node(id)
	if n == nil || n.Kind != hir.KIndex {
		return NoType
	}
	arrID := hir.NoID
	for _, c := range l.pkg.Children(id) {
		arrID = c
		break
	}
	if arrID == hir.NoID {
		return NoType
	}
	// NOTE: a container that is itself an index read (`a[i][j]`) IS supported —
	// the hint set here is the INNER read's (`a[i][j]` on a `[32]str` is
	// `?char`), and the KIndex case routes the whole expression through
	// lowerNestedSafeIndex, which gives the OUTER read its own hint from the
	// container node's HIR type. The guard that used to bail here existed only
	// because the hint was inherited by the container lowering.
	ct := l.typeOfNode(l.pkg.Node(arrID))
	if ct == NoType || ct == l.voidType {
		return NoType
	}
	cty := l.mod.Type(ct)
	if cty == nil {
		return NoType
	}
	if cty.T != nil && cty.T.Kind == ty.Map {
		return NoType
	}
	// A container of option type that is NOT an index read (`v ?str` then
	// `v[j]`): there is no payload to read without unwrapping, and no
	// `index ?T` in the backend — bail and keep the pre-existing lowering. The
	// `a[i][j]` shape reaches here with the same option container, but it IS
	// handled (lowerNestedSafeIndex peels the outer read), so only the
	// non-index case bails.
	if cty.Kind == KindOption {
		if cn := l.pkg.Node(arrID); cn == nil || cn.Kind != hir.KIndex {
			return NoType
		}
	}
	elemT := l.indexElemHintType(id, cty)
	if elemT == NoType || elemT == l.voidType {
		return NoType
	}
	et := l.mod.Type(elemT)
	if et == nil || et.Raw == "" {
		return NoType
	}
	// The payload the comparison will actually look at: for `[]?T` the element
	// IS the option, so the payload is its inner type.
	payload := et
	if et.Kind == KindOption && et.Elem != NoType {
		if pt := l.mod.Type(et.Elem); pt != nil {
			payload = pt
		}
	}
	// Only scalar/string payloads get the option-wrapped read in an ordinary
	// value comparison. A container or struct payload keeps the BARE read there,
	// on purpose: comparing two `?[]i64` would go through emitOptionValueEq, whose
	// payload test cannot compare a %vec (there is no structural option-payload
	// equality), so it would fall back to the DISCRIMINANT and turn `a[i] == b[j]`
	// on `[][]i64` into "are both present" — silently true for `[1] == [9]`.
	//
	// A bare option variant is different: `a[i] == ok` / `a[i] == nil` is a TAG
	// test, never a payload comparison. It must safe-wrap aggregate elements too,
	// including when parser-side type recovery left the match unnormalized.
	if !variantPattern {
		switch payload.Kind {
		case KindInt, KindFloat, KindBool, KindChar, KindStr:
		default:
			return NoType
		}
	}
	// `[]?T` already reads an option: the element IS the option, so the hint is
	// the element type itself (`??T` is not a type any read can produce).
	if ty.IsOptionRaw(et.Raw) {
		return elemT
	}
	optT := l.b.Type("?" + et.Raw)
	if optT == l.voidType {
		return NoType
	}
	return optT
}

// elemTypeOfType is the type-level half of elementTypeOf: it maps a container
// type to the type produced by a single index operation.
func (l *lowerer) elemTypeOfType(ty *Type) TypeID {
	if ty != nil {
		// An option wrapping a container is indexed THROUGH its payload. A
		// match arm binds `it` to the option itself, so `it[0]` on the `?[]byte`
		// returned by `'6162'.from-hex()` must unwrap twice: `?[]byte` ->
		// `[]byte` -> `byte`. Without this the index result was typed `[]byte`
		// and codegen GEP'd into the option struct itself, which opt rejects
		// with "invalid getelementptr indices" (tests/strconv.no,
		// test-from-hex-even).
		if ty.Kind == KindOption && ty.Elem != NoType {
			if et := l.mod.Type(ty.Elem); et != nil {
				return l.elemTypeOfType(et)
			}
			return ty.Elem
		}
		// A str is `{len(bytes), cap, i8* data}`; `s[i]` reads the i-th CODE
		// POINT as a nolang `char` (docs/docs/lang/str.md), not a byte. char
		// lowers to i32 (KindChar -> i32) — a code point fits in 21 bits — so
		// the i64 the UTF-8 runtime returns is truncated into the i32 slot by
		// emitStrCpIndex. The raw type MUST be "char" and not an integer
		// spelling: it is the only carrier of the code-point identity, and it
		// is what codegen.rawTypeOfValue consults to pick @str_from_cp (UTF-8
		// encoding) over @str_from_i64 (decimal text) for the implicit
		// `a str = s[0]` conversion — otherwise that printed "104" for "h".
		//
		// The BYTE identity is preserved on the write side: `s[i] = v` goes
		// through OpIndexStore, whose element width comes from
		// codegen.elemTypeOfReceiver (str -> i8), not from here.
		if ty.Raw == "str" {
			return l.b.Type("char")
		}
		// A txt is `{ [255 x i8], i8 }`; indexing a txt yields a single byte
		// (i8), just like indexing a str. Without this, `t[0]` on a txt-typed
		// value lowered to void and codegen failed with "index dst slot
		// (type=void)" (tests/txt.no).
		if ty.Raw == "txt" {
			return l.b.Type("i8")
		}
		if ty.Elem != NoType {
			return ty.Elem
		}
		// Defensive fallback: some array/slice types in the table lack a
		// registered Elem (e.g. a slice sliced from a fixed array, whose type
		// is `[]Elem` but Elem was never set). Derive the element from the raw
		// type string so `b[0]` is typed `Elem` (i64 for []i64) instead of
		// void. Without this the index result is void-typed, gets no alloca
		// slot, and codegen fails with "index dst slot" (tests/arr-slice.no).
		// Mirrors codegen.elemTypeOfReceiver's defensive path. Only reached
		// when Elem is missing, so it can never change a currently-correct
		// (non-void) element type.
		if at := l.mod.tyOf(ty.Raw); at.Elem != nil {
			if k := kindOfTy(at); k == KindArray || k == KindSlice {
				if et := l.b.Type(at.ElemRaw()); et != l.voidType {
					return et
				}
			}
		}
	}
	return l.voidType
}

// setCallOutTarget records the caller-side slot that a direct call must borrow
// for its writable parameter group. See lowerer.callOutTargets.
func (l *lowerer) setCallOutTarget(callID int32, targets ...ValueID) {
	if callID == hir.NoID || len(targets) == 0 {
		return
	}
	valid := make([]ValueID, 0, len(targets))
	for _, t := range targets {
		if t > NoVal {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		return
	}
	if l.callOutTargets == nil {
		l.callOutTargets = map[int32][]ValueID{}
	}
	l.callOutTargets[callID] = valid
}

// takeCallOutTargets consumes the target metadata for a call node. It is
// deliberately destructive: a stale entry must never leak into a later call
// with the same HIR id after cache / rebuild.
func (l *lowerer) takeCallOutTargets(callID int32) []ValueID {
	if l.callOutTargets == nil {
		return nil
	}
	targets := l.callOutTargets[callID]
	delete(l.callOutTargets, callID)
	return targets
}

// emitCallWithTargets emits a call, borrowing caller slots for its results when
// assignment lowering supplied them. The target count must match the callee's
// declared result count; otherwise we keep the ordinary temporary-slot path.
func (l *lowerer) emitCallWithTargets(callID int32, callTypes []TypeID, argv []ValueID, callee string) []ValueID {
	targets := l.takeCallOutTargets(callID)
	// Escape hatch for bisecting a borrow-related regression against the old
	// copy-back semantics (`NOLANG_NO_OUT_BORROW=1 no test ...`). It must still
	// consume the target metadata: a stale entry would leak into a later call.
	if os.Getenv("NOLANG_NO_OUT_BORROW") != "" {
		return l.b.EmitCallMulti(callTypes, argv, callee)
	}
	// Builtins do not have HIR-declared named result parameters. Binding them
	// by assignment (with-cap, txt.byte, ...) must keep the ordinary temporary
	// result path — those calls have no writable parameter group to borrow.
	// Writable output parameters are borrows BY DEFAULT: there is no opt-in
	// annotation and no per-function whitelist. Every real HIR function with
	// a declared result group that is bound by assignment lends the caller's
	// slot to the callee; only signatures without a source-level writable
	// group (builtins / compiler helpers, see hasHIRResultParams) keep the
	// temporary %cres + copy-back path.
	if len(targets) > 0 && len(targets) == len(callTypes) &&
		l.hasHIRResultParams(callee) && l.borrowTargetsMatchTypes(targets, callTypes) &&
		!borrowAliasesReadArg(targets, argv) {
		return l.b.EmitCallMultiBorrowed(callTypes, targets, argv, callee)
	}
	l.reportUnborrowableRead(callee, targets, callTypes)
	return l.b.EmitCallMulti(callTypes, argv, callee)
}

// reportUnborrowableRead refuses the copy-back fallback for a callee that reads
// an out-parameter before assigning it.
//
// The borrow path gives such a callee the caller's storage, which is exactly the
// semantics it was written against ("`z = f()` lends z to f"). The fallback
// hands it a fresh zeroed %cres and copies the result back, so the callee reads
// a blank slot and then overwrites the caller's value with its no-op result:
//
//	g = () (r []byte) { n = r.len(); r = with-len-cap(n, n) }
//	src []byte = [1,2,3,4]
//	src = g()        -> 4   (borrowed)
//	o ?[]byte = g()  -> 0   (fallback: `?[]byte` != `[]byte`, so no borrow)
//
// Compiling that silently is worse than refusing it, so the call site becomes a
// fatal lower diagnostic (kind "outparam", see build.firstFatalLowerDiag).
func (l *lowerer) reportUnborrowableRead(callee string, targets []ValueID, callTypes []TypeID) {
	// No destination slots at all: a new binding. The callee sees a zeroed slot
	// because the caller genuinely has nothing to lend yet — `x = f()` where x
	// does not exist is "you handed it an empty slot", which is well-defined.
	if len(targets) == 0 || len(targets) != len(callTypes) {
		return
	}
	if !l.hasHIRResultParams(callee) {
		// Builtins / compiler helpers / externs have no source-level readable
		// out-parameter contract; their pointer is a plain out-buffer.
		return
	}
	flags, names, at := l.outReadFlags(callee)
	for i := range targets {
		if i >= len(flags) || !flags[i] {
			continue
		}
		name := callee
		if i < len(names) {
			name = names[i]
		}
		where := ""
		if i < len(at) && at[i] > 0 {
			// Locator is appended untranslated on purpose: it is metadata
			// (a body line number), not prose, and keeps the message ids free
			// of a placeholder that would print "line 0" when unknown.
			where = fmt.Sprintf("\n  first read at line %d of its body", at[i])
		}
		msg := ""
		if tt, rt := l.typeRawOf(l.valueTypeOf(targets[i])), l.typeRawOf(callTypes[i]); tt != rt {
			msg = i18n.T("outprmty", "in '%s': '%s' reads its out-parameter '%s' before writing it, so it needs the caller's storage; but the destination is '%s' while the result is '%s', so the slot cannot be lent. It would read a zeroed temporary and then overwrite the caller's value with the result. Use a second variable of the declared result type, or stop reading '%s' before it is written",
				l.curFuncName(), callee, name, tt, rt, name)
		} else {
			msg = i18n.T("outprmal", "in '%s': '%s' reads its out-parameter '%s' before writing it, so it needs the caller's storage; but this call passes that same variable as an argument ('z = f(z)'), so the slot cannot be lent. It would read a zeroed temporary and then overwrite the caller's value with the result. Use a second variable for the result, or stop reading '%s' before it is written",
				l.curFuncName(), callee, name, name)
		}
		l.unsupported(l.curFuncName(), "outparam", msg+where)
		return
	}
}

// typeRawOf renders a MIR type id as its source spelling, for diagnostics.
func (l *lowerer) typeRawOf(id TypeID) string {
	if id == NoType {
		return "?"
	}
	if t := l.mod.Type(id); t != nil && t.Raw != "" {
		return t.Raw
	}
	return "?"
}

// borrowTargetsMatchTypes reports whether every caller slot has exactly the
// type the callee's writable group expects. A mismatch must NOT borrow: the
// motivating case is an option-typed result name being assigned a bare
// payload (`c ?bigint` ← `c = .add-bigint(v)`, whose result is `bigint`).
// Lowering constructs that payload in a SHADOW slot and wraps it at function
// exit; lending the option aggregate itself would make the callee write
// `bigint.field` offsets into `{tag, payload}` and corrupt both. Falling back
// to the temp path leaves the shadow/wrap machinery in charge.
func (l *lowerer) borrowTargetsMatchTypes(targets []ValueID, types []TypeID) bool {
	if len(targets) != len(types) {
		return false
	}
	for i, t := range targets {
		if t <= NoVal || types[i] == NoType {
			return false
		}
		tt := l.valueTypeOf(t)
		if tt == NoType || tt == l.voidType {
			return false
		}
		a := l.mod.Type(tt)
		b := l.mod.Type(types[i])
		if a == nil || b == nil || a.Raw != b.Raw {
			return false
		}
	}
	return true
}

// borrowAliasesReadArg reports whether lending one of the caller slots would
// alias a value the callee also reads. `v = f(v)` is the motivating case: the
// callee may overwrite v (its writable group) while still reading src, so a
// true borrow would make src observe the new value mid-call. Such a call falls
// back to the zeroed-temp + copy-back path, which hides the caller's old value
// exactly as the pre-borrow ABI did.
func borrowAliasesReadArg(targets, argv []ValueID) bool {
	for _, t := range targets {
		if t <= NoVal {
			continue
		}
		for _, a := range argv {
			if a == t {
				return true
			}
		}
	}
	return false
}

// hasHIRResultParams reports whether callee is a real HIR function with a
// declared writable result group. Builtin signatures are deliberately excluded.
func (l *lowerer) hasHIRResultParams(callee string) bool {
	// Compiler-generated builtin helpers (__byte_to_str, __i64_to_str, ...)
	// are lowered into the module with a KResult node, but they have no
	// source-level writable parameter group to borrow. Lending them a caller
	// slot bypasses their copy-back contract and corrupts option ownership
	// (measured: str_split abort). Only real source functions participate.
	if strings.HasPrefix(callee, "__") {
		return false
	}
	switch callee {
	case "char-to-str", "i64-to-str", "f64-to-str", "bool-to-str", "byte-to-str",
		"load-le-u16", "load-le-u32", "load-le-u64":
		return false
	}
	fid, ok := l.funcNames[callee]
	if !ok {
		return false
	}
	// An extern has a writable group in its declared signature but no Nolang
	// body: its ABI contract is external (the pointer is a plain out-buffer),
	// so it must keep the zeroed-temp + copy-back path.
	if fn := l.pkg.Node(fid); fn != nil && fn.Kind == hir.KExtern {
		return false
	}
	for _, c := range l.pkg.Children(fid) {
		if cn := l.pkg.Node(c); cn != nil && cn.Kind == hir.KResult {
			return true
		}
	}
	return false
}

// identBorrowTarget resolves a simple identifier assignment target to the
// caller slot that can be lent to a call's writable parameter group. Field and
// index targets stay on the temporary-slot path until their real lvalue
// addresses are threaded through MIR.
func (l *lowerer) identBorrowTarget(tn *hir.Node) ValueID {
	if tn == nil || tn.Kind != hir.KIdent {
		return NoVal
	}
	name := l.pkg.Str(tn.S)
	// `_` is the DISCARD target, not a variable. It must never resolve to
	// whatever local happened to be called `_` earlier in the function — a
	// `_ <- [0..n)` loop variable, for instance. Doing so handed the call a
	// slot of the WRONG type, borrowTargetsMatchTypes then refused the whole
	// result group, and the copy-back fallback turned a legal
	// `ref, _ = f()` into the fatal "out-parameter read at a call site that
	// cannot lend its slot ('z = f(z)')" one line later:
	//
	//	_ <- [0..5): { base.push(it) }
	//	ref, _ = sorting.bubble-sort()      ; bubble-sort takes NO arguments
	//
	// NoVal makes freshBorrowTarget supply a correctly typed throwaway slot for
	// that position, so the group stays borrowable.
	if name == "_" {
		return NoVal
	}
	return l.borrowTargetByName(name)
}

// freshBorrowTarget materializes a zero/nil slot for a NEW assignment target
// that must participate in a call's borrowed result group. This is needed for
// multi-result calls like `doc, idx = f()` where doc already exists but idx is
// introduced by the assignment: codegen borrows the whole result group, so
// every result needs a real caller slot.
func (l *lowerer) freshBorrowTarget(rt TypeID) ValueID {
	t := l.mod.Type(rt)
	if t == nil || rt == NoType || rt == l.voidType {
		return NoVal
	}
	switch t.Kind {
	case KindInt, KindBool, KindOption:
		return l.b.EmitInt(OpConst, rt, 0, "")
	case KindFloat:
		return l.b.EmitStr(OpConst, rt, "0", "")
	}
	return NoVal
}

// borrowTargetByName resolves a local/global variable name to its storage slot.
func (l *lowerer) borrowTargetByName(name string) ValueID {
	if name == "" {
		return NoVal
	}
	if slot, ok := l.locals[name]; ok {
		return slot
	}
	if l.globalVisible(name) {
		return l.lowerGlobalRef(name)
	}
	return NoVal
}

// lowerAssignNode lowers an assignment node whose first child is the target and
// second child is the value. It supports both identifier targets (`x = v`) and
// indexed targets (`a[i] = v`). It returns the value's MIR value so an assignment
// used as an expression (e.g. wrapped in KExprStmt, or `if (x = f())`) yields its
// right-hand side.
func (l *lowerer) lowerAssignNode(assignID int32) ValueID {
	var target, value int32
	count := 0
	for _, c := range l.pkg.Children(assignID) {
		if count == 0 {
			target = c
			count++
		} else {
			value = c
			break
		}
	}
	tn := l.pkg.Node(target)
	if tn == nil {
		l.unsupported(l.curFuncName(), "assign", "assignment with no target")
		return NoVal
	}
	// A documentation-level re-declaration of a BUILT-IN type constant.
	//
	// `std/number.no` lists every primitive width's range as
	// `i8.MIN = -128` … `u128.MAX = …`, so the generated module docs show the
	// constants as members of the module. The receiver there is a TYPE name,
	// not a value: reads of `i8.MIN` never consult that statement, they resolve
	// through the compiler's own table (typeConstantValue / typeConstantText128,
	// the same one hir2mir uses for `i8.MAX` in value position). The statement
	// therefore has nothing to store into, and lowering it to OpSetField aborted
	// codegen with "setfield receiver has no slot in func 1" (every std build
	// and `no test src/std` died on number.no:27).
	//
	// What is kept: the RHS must still be a comptime-evaluable constant, so a
	// run-time side effect is never dropped silently (`i8.MIN = bump()` is
	// reported). The declared VALUE is intentionally not compared against the
	// table: number.no writes u64.MAX as the all-ones pattern (`0 - 1`, i.e.
	// -1 on the 64-bit lane) while u64.to-str prints it as
	// 18446744073709551615 — the table is authoritative for both spellings.
	if tn.Kind == hir.KDot {
		if typeName, field, ok := l.typeConstantTarget(target); ok {
			if _, constOK := l.evalConst(value, nil, nil); !constOK {
				l.unsupported(l.curFuncName(), "typeconst",
					"built-in type constant '"+typeName+"."+field+"' is compile-time only; the assignment must be a constant expression")
			}
			return NoVal
		}
	}
	// A plain assignment to an option-typed named result (`v = with-cap(n)`
	// where the signature is `(v ?[]i64)`) is the unannotated spelling of
	// "construct the named result in place". Detect it BEFORE lowering the
	// RHS: the left-hand-side hint must be the payload type, not `?[]i64`,
	// or with-cap builds the option layout and every later `v.push` mutates
	// a clone. A result already shadowed by an annotated declaration keeps
	// the normal rebind path (its slot is already the payload type).
	assignName := ""
	shadowRP, shadowPayload, canShadowResult := NoVal, NoType, false
	if tn.Kind == hir.KIdent {
		assignName = l.pkg.Str(tn.S)
		if _, already := l.shadowedResults[assignName]; !already {
			shadowRP, shadowPayload, canShadowResult = l.namedOptionResultPayload(assignName)
		}
	}
	lhsBuiltin := canShadowResult && l.lhsInferredBuiltinCall(value)
	// Publish the assignment TARGET's type as a hint while lowering the RHS.
	// Builtins like with-len/with-cap leave the result type to the LHS, and the
	// dominant std idiom is an assignment rather than a declaration:
	//
	//	str.to-upper = () (val str) { val = with-cap(.len) ... }
	//
	// Without the hint the call lowers to void, the assignment binds nothing and
	// every later read of `val` cascades into "unresolved identifier".
	if tn.Kind == hir.KIdent {
		if nm := l.pkg.Str(tn.S); nm != "" {
			if lhsBuiltin {
				// In-place result construction: hint the LHS-inferred builtin
				// with the option's PAYLOAD type so it materialises the real
				// %vec / %str-long rather than the option aggregate.
				l.typeHint = shadowPayload
				l.hintDeclared = true
			} else if slot, ok := l.locals[nm]; ok {
				if t := l.valueTypeOf(slot); t != NoType && t != l.voidType {
					l.typeHint = t
				}
			} else if l.globalVisible(nm) {
				// Target is a module-level binding, not a function local.
				// The type hint matters here too: a global `px2 f64 = 0.0`
				// has no local slot, and without the hint a void-typed RHS
				// would make the store a no-op.
				if gv := l.lowerGlobalRef(nm); gv != NoVal {
					if t := l.valueTypeOf(gv); t != NoType && t != l.voidType {
						l.typeHint = t
					}
				}
			}
		}
	} else if tn.Kind == hir.KDot {
		// Field assignment `.field = with-cap(n)`: the LHS-inferred builtin
		// needs the FIELD's type as a hint, not the receiver's. Without this,
		// `.hs-buf = with-cap(65536)` inside a method lowers the call to void
		// (no typeHint set), the field gets NoVal, and codegen fails with
		// "builtin with-cap: no result slot" (tests/net-http.no, which
		// pulls in tls.no's conn.init).
		//
		// For implicit-self field assignments (`.keys = with-len(16)` inside
		// a method body), the KDot target has NO child node — the receiver is
		// the method's implicit `self`/`curRecv`. Without this fallback, the
		// typeHint is never set and `with-len` lowers to void (NoVal Dst),
		// causing "builtin with-len: no result slot" at codegen. This affects
		// all hashmap methods (init/rehash/clear) that use `with-len` to
		// allocate keys/vals/occ slices (tests/map.no, basic.no).
		fieldName := l.pkg.Str(tn.S)
		if fieldName != "" {
			var recvID int32
			for _, c := range l.pkg.Children(target) {
				recvID = c
				break
			}
			var recvV ValueID
			if recvID != hir.NoID {
				recvV = l.lowerExpr(recvID)
			} else {
				// Implicit self receiver: .field = ... inside a method body.
				recvV = l.curRecv
				if recvV == NoVal {
					recvV = l.locals["self"]
				}
			}
			if recvV != NoVal {
				if ft := l.fieldTypeOf(recvV, fieldName); ft != NoType && ft != l.voidType {
					l.typeHint = ft
				}
			}
		}
	} else if tn.Kind == hir.KIndex {
		// Indexed assignment `a[i] = with-len(n)`: the LHS-inferred builtin
		// needs the ELEMENT type as a hint. Without this, `.keys[cnt] = with-len(...)`
		// inside json.no lowers the call to void (no typeHint), and codegen fails
		// with "builtin with-len: no result slot" (tests/mem-safety/json-nested-match.no).
		var arrID int32
		for _, c := range l.pkg.Children(target) {
			arrID = c
			break
		}
		if arrID != hir.NoID {
			arrV := l.lowerExpr(arrID)
			if arrV != NoVal {
				if et := l.elementTypeOf(arrV); et != NoType && et != l.voidType {
					l.typeHint = et
				}
			}
		}
	}
	// 值位 match / if 作為指派右值（`obj.f = k: { ok -> it  -> 0 }`）：
	// MIR 是 statement-oriented，lowerExpr 的 KIf 分支在沒有 exprCapture 時
	// 直接回 NoVal（「control flow used as expression value」）。舊程式拿到
	// NoVal 就 `return NoVal`，**整條指派被靜默丟棄** —— 生成的 LLVM IR
	// 既沒有 match 鏈也沒有 setfield，欄位維持舊值（觀測恆為 0）。這正是
	// `b.n = k: { ok -> it  -> }` 印 0、而同一 match 寫成 statement
	//（`k: { ok -> b.n = it  -> _ }`）卻正確的原因，也是 bzip2 解碼迴圈
	// 計數器不推進的同源缺陷。
	//
	// KLet 分支（~3108）早有 exprSink capture 機制，KAssign 缺這一段。
	// 這裡對稱補上：把 if 鏈當語句 lower，各 arm 的值經 captureArmValue
	// 匯入共享 slot，再讓該 slot 走原本的 KIdent / KDot / KIndex store
	// 分支；型別註冊也比照 KLet，讓後續 ownership / drop 分析看得到它。
	var v ValueID = NoVal
	if value != hir.NoID {
		if vn := l.pkg.Node(value); vn != nil && vn.Kind == hir.KIf {
			savedCap, savedSink := l.exprCapture, l.exprSink
			savedInit := l.exprSinkInit
			l.exprCapture = true
			l.exprSink = NoVal
			l.exprSinkInit = NoVal
			l.lowerIf(vn)
			v = l.exprSink
			l.exprCapture, l.exprSink, l.exprSinkInit = savedCap, savedSink, savedInit
			if v != NoVal {
				if f := l.mod.Func(l.curFunc); f != nil {
					if _, ok := f.LocalTypes[v]; !ok {
						f.LocalTypes[v] = l.valueTypeOf(v)
					}
				}
			}
		}
	}
	// 整數字面量指派給無號型別的綁定：常數轉換（`b = -1`（b 為 byte）存 255 而非 -1）。
	// 與 KLet 分支同源，只對「整個右側就是（負）整數字面量」生效。
	if tn.Kind == hir.KIdent && value != hir.NoID {
		if nm := l.pkg.Str(tn.S); nm != "" {
			if t, ok := l.localTypes[nm]; ok {
				v, _ = l.tryUnsignedLitFold(value, t.Raw())
			}
		}
	}
	// VIEW binding (`&T` / `?&T`): assigning to a view-typed target BORROWS the
	// source's storage instead of copying it. `json.get = (key str) (child ?&json)`
	// binds `child` to `self` — no struct copy, no heap allocation, and nothing
	// to free (ClassifyOwnership reports `&T` as not owned, so the analysis
	// inserts no drop). The checker restricts the source to `self` (or a
	// self-rooted lvalue), which is what keeps the borrow from dangling.
	if v == NoVal && tn.Kind == hir.KIdent && value != hir.NoID {
		if nm := l.pkg.Str(tn.S); nm != "" {
			if slot, ok := l.locals[nm]; ok {
				if t := l.valueTypeOf(slot); t != NoType && isViewRaw(l.typeRaw(t)) {
					if bv := l.lowerBorrow(value); bv != NoVal {
						v = bv
					}
				}
			}
		}
	}
	if v == NoVal {
		// `z = f(...)` lends z to f's writable parameter group. Record the
		// caller slot BEFORE lowering the RHS; lowerCall then passes that slot
		// as the out-pointer instead of a fresh %cres temporary.
		if vn := l.pkg.Node(value); vn != nil && vn.Kind == hir.KCall {
			if target := l.identBorrowTarget(tn); target != NoVal {
				l.setCallOutTarget(value, target)
			}
		}
		v = l.lowerExpr(value)
	}
	l.typeHint = NoType
	if v == NoVal {
		return NoVal
	}
	// A result param that is currently SHADOWED by a payload slot (see
	// shadowedResults) cannot express nil/err: the shadow slot is payload-typed
	// and therefore has no tag, so `v = nil` / `v = err(...)` would store the
	// option into a `bool`/`i64` slot and the exit writeback would publish
	// `ok(<stale payload>)`. Assigning a non-payload value drops the shadow and
	// writes the whole option straight into the out-param.
	//
	// Why this matters (2026-12-05): `str.to-bool` assigns `val = true` /
	// `val = false` in its arms and falls through to `val = err('not a bool')`.
	// The err landed in the bool shadow slot, the writeback wrapped it as
	// ok(false), and `'TRUE'.to-bool()` reported ok instead of err.
	if tn.Kind == hir.KIdent {
		nm := l.pkg.Str(tn.S)
		if slot, ok := l.locals[nm]; ok && slot != NoVal && l.isResultParamSlot(slot) {
			if et := l.valueTypeOf(slot); et != NoType && et != l.voidType {
				v = l.wrapBareErrForOptionTarget(et, v)
			}
		}
		if rp, shadowed := l.shadowedResults[nm]; shadowed {
			paly := l.resultOptionPayloadRaw(rp)
			vt := l.valueTypeOf(v)
			isPayload := paly != "" && vt != NoType && vt != l.voidType && l.typeRaw(vt) == paly
			if !isPayload {
				if l.matchDepth > 0 {
					l.armScoped = append(l.armScoped, armScopedBind{name: nm, saved: l.locals[nm], shadowRP: rp})
				}
				prevSlot := l.locals[nm]
				delete(l.shadowedResults, nm)
				l.locals[nm] = rp
				// `?=` 寫穿種子（`out = __unwrap_N`，見 parser/lowering.go 的
				// resultName 分支）把**整個 option** 寫進 out-param，而函式內
				// 對 `out` 的讀取早已綁定在「就地構造」的載荷槽（prevSlot）上。
				// 循環體只降級一次，於是下一輪讀到的還是舊載荷 ⇒ 累加器每輪從
				// 初值重算、函式最後只剩最後一個元素：
				//   out = 0 / i <- v: { out ?= out + i }   →  sum([1,2,3,4]) = 4
				// 標量載荷沒有所有權，這裡把解包後的載荷鏡像回 prevSlot，讓已降
				// 級的讀取看見新值。err 路徑在種子之後立刻 return（nil/err 臂），
				// 所以鏡像進去的那份殘值不會被讀到；exit 回寫已隨 shadow 撤銷而
				// 停用，out-param 里仍是剛寫入的整個 option（含 err）。
				if l.propagationSeedScalarPayload(value, paly) {
					if pv := l.unwrapOptionOperand(v); pv != NoVal && pv != v &&
						prevSlot != NoVal && prevSlot != rp {
						l.b.EmitMoveIntoTransfer(prevSlot, pv, l.transferForMoveInto(prevSlot, pv))
					}
				}
				l.b.EmitMoveIntoTransfer(rp, v, l.transferForMoveInto(rp, v))
				return v
			}
		}
	}
	// The RHS really is the payload (not an option): bind it to its own
	// payload-typed slot instead of moving it into the `?T` out-param, and
	// register the writeback that publishes the final value at function exit.
	// This mirrors the annotated KLet path (`v []T = ...`) but needs no
	// annotation in the source.
	//
	// Gated on lhsBuiltin: only an LHS-inferred builtin (`with-cap` /
	// `with-len`) NEEDS the payload slot, because the body mutates it in place
	// afterwards (`v.push(x)`). For every other RHS the slot is pure loss — the
	// exit writeback then publishes `ok(<slot>)` on paths that never ran the
	// assignment, so a miss reported `ok(undefined)` instead of staying nil:
	// url-info.get-query assigned `val = nil` up front and `val = url-decode(v)`
	// / `val = ''` inside the loop, and a non-matching query returned ok('').
	// A plain payload RHS is written into the out-param immediately below, which
	// is exactly right for `v = ''`, `v = f(x)`, `v = true`.
	if lhsBuiltin && v != NoVal {
		if vt := l.valueTypeOf(v); vt != NoType && vt != l.voidType {
			vty := l.mod.Type(vt)
			pty := l.mod.Type(shadowPayload)
			if vty != nil && pty != nil && vty.Raw == pty.Raw {
				// A bare RHS variable must not alias its source slot: a later
				// reassignment through either name would silently change the
				// other (same rule as the KLet new-binding path).
				if vn := l.pkg.Node(value); vn != nil && vn.Kind == hir.KIdent {
					if _, bound := l.locals[l.pkg.Str(vn.S)]; bound && l.isOwnedLocal(v) {
						if cloned := l.b.Emit(OpClone, shadowPayload, []ValueID{v}, ""); cloned != NoVal {
							v = cloned
						}
					}
				}
				l.locals[assignName] = v
				if f := l.mod.Func(l.curFunc); f != nil {
					if _, ok := f.LocalTypes[v]; !ok {
						f.LocalTypes[v] = shadowPayload
					}
				}
				l.shadowedResults[assignName] = shadowRP
				l.markShadowAssigned(assignName, v)
				return v
			}
		}
	}
	switch tn.Kind {
	case hir.KIdent:
		nm := l.pkg.Str(tn.S)
		// The target aliases a container element (`x <- a`, or a match arm's
		// `it` over such an x): store into the element. The name owns no slot
		// of its own, so the move below would write a dead per-iteration copy
		// and the container would keep its old value (elemplace.go).
		if p, ok := l.placeOf(nm); ok {
			return l.storePlace(p, v)
		}
		// Keep the arm-projection source in sync: after the first arm has
		// bound `it`, later arms re-assign it (same slot) rather than
		// declaring it, so a `let`-only update missed every arm but the first
		// and projected the field names onto the FIRST arm's subject
		// (tests/tagged-enum.no printed an empty string for `b-res`).
		if nm == "it" && v != NoVal {
			l.itSrc = v
		}
		slot, ok := l.locals[nm]
		if !ok {
			// The target may be a module-level binding (a script-level
			// `px2 = 0.0` with a constant initializer stays a module global
			// rather than being inlined into the synthetic `main`). Reading
			// such a global already works (lowerIdent -> lowerGlobalRef), but
			// the STORE was missing: the old code reported "assignment to
			// unresolved identifier" and dropped the value, so a loop like
			// `px2 = px2 + mi * vi` silently kept its initial value and every
			// iteration recomputed from zero (test-tmp-nbody-debug printed
			// only the last term). Resolve the global and move into it.
			if l.globalVisible(nm) {
				if slot, ok := l.globals[nm]; ok && slot == v {
					// Self-assignment to a module global: no-op.
					return v
				}
				gv := l.lowerGlobalRef(nm)
				if gv == NoVal {
					l.unsupported(l.curFuncName(), "assign", "assignment to unresolvable global "+nm)
					return NoVal
				}
				if t := l.valueTypeOf(gv); t == NoType || t == l.voidType {
					l.unsupported(l.curFuncName(), "assign", "assignment to void-typed global "+nm)
					return NoVal
				}
				// Owned globals need the drop/transfer bookkeeping; the scalar
				// spelling below would leak the old buffer and let the source
				// slot drop what the global now owns.
				if !l.storeOwnedGlobal(gv, v) {
					l.b.EmitMoveInto(gv, v)
				}
				return v
			}
			l.unsupported(l.curFuncName(), "assign", "assignment to unresolved identifier "+nm)
			return NoVal
		}
		if slot == v {
			// Self-assignment (`it = it`): the target and the value are the
			// same owned slot, so no ownership transfer occurs. Emitting an
			// OpDrop here would free the slot's current content, and the
			// following EmitMoveInto(slot, v) (== move slot->slot) would then
			// move already-freed memory, i.e. a double free / use-after-free
			// (observed as a runtime SIGTRAP in str.replace-n). The memory
			// analysis inserts the single correct exit-drop for this slot,
			// so skipping the manual drop+move entirely is sound.
			return v
		}
		// Use rebindOwnsHeap, not isOwnedLocal: a struct with owned leaves
		// (`inner { text str }`) is deliberately NOT Type.Owned (Owned doubles
		// as the lowerer's alias signal), but the DROP machinery owns it and
		// emitDrop frees it via the recursive struct destructor. Testing
		// isOwnedLocal here skipped the old-value drop on `it = alt` inside a
		// match arm, leaking the previous binding's str leaf every time
		// (measured: 40 B/2 on a `local[1]: { ok -> it = alt }` probe; the
		// unboxed payload's str_clone was overwritten by the move and never
		// freed). NOLANG_FIX_REBIND_OWNED_STRUCT=0 restores the old predicate.
		rebindOwnsHeapSlot := l.isOwnedLocal(slot)
		if !rebindOwnsHeapSlot && rebindOwnedStructFix {
			rebindOwnsHeapSlot = l.rebindOwnsHeap(slot)
		}
		if rebindOwnsHeapSlot {
			// Owned reassignment: the old value must be freed exactly once, then
			// the new value is moved into the existing slot (ownership transfer,
			// so the new value is exempt from the slot's own drop). The memory
			// analysis inserts a drop for the slot at every exit path, which frees
			// the NEW content; the manual drop here frees the OLD content. So each
			// physical allocation is freed exactly once.
			//
			// Skip the manual drop when `slot` has already been moved (its heap
			// ownership transferred into another slot / a result parameter) —
			// dropping it again would double-free the destination's buffer
			// (tests/mem-safety/clone-reset-is-moved.no: `out = b` moves b, then
			// `b = a` reassigns b).
			if !l.movedSlots[slot] {
				l.b.EmitVoid(OpDrop, []ValueID{slot}, "")
			}
		}
		// Implicit `ok(v)` wrap: assigning a non-option value `v` to an
		// option-typed local (`val ?bool = true`) must build the option
		// {tag=0, payload=v}, NOT move the bare scalar into the option slot
		// (which would overwrite the discriminant, turning `ok(true)` into
		// `nil` and corrupting `== nil` / `== err` comparisons and prints).
		// A value that is ALREADY an option (e.g. `val = otherOpt` / `val =
		// nil` / `val = err(...)`) is left as-is. This mirrors the wrap already
		// done for `let` declarations (lowerStmt ~1368); this assignment path
		// was missing it (tests/test-bool-debug, test-bool-direct,
		// test-min-u8-bool.minimal and the §16 bool-print family).
		l.markShadowAssigned(nm, v)
		v = l.wrapOptionIfNeeded(l.valueTypeOf(slot), v)
		l.b.EmitMoveInto(slot, v)
		// A transferring move hands `v`'s heap ownership to `slot`; record that
		// `v` is no longer drop-responsible so a later reassign of `v` does not
		// double-free it.
		if l.isOwnedLocal(v) {
			l.movedSlots[v] = true
		}
		return v
	case hir.KIndex:
		// a[i] = v  -> store v into element i of a.
		var arrID, idxID int32
		i := 0
		for _, c := range l.pkg.Children(target) {
			if i == 0 {
				arrID = c
			} else {
				idxID = c
				break
			}
			i++
		}
		arrV := l.lowerExpr(arrID)
		// A write to an element KILLS the container's compile-time aggregate
		// constant. `a []i64 = [0, 0]` is recorded in constLocals as a cvAgg
		// (that is what makes `a.len()` / `a[0]` foldable), and the folder has
		// no notion of a later store: `a[0]: { ok -> it = 5 }` followed by
		// `a[0] == 5` folded the READ back to the initializer's 0 and compared
		// false. A container built by a call (`mk()`, `with-len(2)`) is never a
		// cvAgg, which is why only literal-initialized containers showed it.
		// 走 dotRootName：`a.b[i] = v` 寫的是 a 的巢狀容器，a 的 cvAgg（含巢狀聚合）
		// 同樣作廢。
		l.dropConstAggRootOf(arrID)
		// An index expression is ALWAYS integer-typed. Lower it with a cleared
		// typeHint so the read's target type (e.g. the `str`/`?str` binding of a
		// safe index `x = lines[pre + k]`) can never leak into the index
		// arithmetic and pollute its result type — which otherwise emitted
		// `add %str-long ...` and made the bounds-check ge/lt see string operands.
		savedIdxHint := l.typeHint
		l.typeHint = NoType
		idxV := l.lowerExpr(idxID)
		l.typeHint = savedIdxHint
		if arrV == NoVal || idxV == NoVal {
			return NoVal
		}
		// A MAP base is a put, not an element store: `m[k] = v` lowers to
		// `hashmap-<K>-<V>.put(m, k, v, &is-new)`. This is the D9 map
		// exemption in code: put is an insert-or-update defined for EVERY key,
		// so there is no out-of-bounds store to unwrap (and no place-match /
		// `?=` form to demand). OpIndexStore's array GEP on a hashmap struct
		// used the str key as an i64 index and emitted invalid IR.
		if mapRaw, _, _, isMap := l.mapIndexTypes(arrV); isMap {
			l.lowerMapIndexStore(arrV, idxV, v, mapRaw)
			return v
		}
		// Implicit `ok(v)` wrap for `a[i] = scalar` where `a` is a `[]?T` (same
		// rule as the KIdent reassignment path above); symmetrically, a `?T`
		// value stored into a plain `T` element keeps only its payload (see
		// unwrapOptionForElem — std/dom.no's `%option`-vs-`%str-long` store).
		if eT := l.indexElemType(arrV); eT != NoType {
			v = l.wrapOptionIfNeeded(eT, v)
			v = l.unwrapOptionForElem(eT, v)
		}
		stID := l.b.EmitVoid(OpIndexStore, []ValueID{arrV, idxV, v}, "")
		// The SAME proof the read side consumes, consumed by the store. See
		// Inst.InBounds: `hir.FlagInBounds` is a fact about the ACCESS, so a
		// proven store pays no range test, no capacity test, no grow block and
		// no len extension — exactly like a proven read pays no range test.
		l.mod.Insts[stID].InBounds = l.pkg.Node(target).Has(hir.FlagInBounds)
		return v
	case hir.KDot:
		// obj.field = v  -> set field of struct/option receiver.
		var recvID int32
		for _, c := range l.pkg.Children(target) {
			recvID = c
			break
		}
		var recvV ValueID
		if recvID != hir.NoID {
			recvV = l.lowerExpr(recvID)
			// Residual ⑱（§113／§115／§128）：欄位賦值後必須遺忘根部名字的 comptime
			// AGGREGATE 常數。struct 字面量以 cvAgg 記錄、供 `p.x + p.y` 之類的摺疊使用，
			// 而資料表沒有「mutation」概念：寫過 p.y 之後，讀取端仍拿去摺疊成初值
			// （`p.y = 9` 後 `p.x + p.y` 得 3）。KLet／局部重綁由 constLocalWrites 處理、
			// 元素寫入（KIndex）走同一條 dropConstAggRootOf。這裡走 dotRootName 走到
			// 最左名字，故巢狀目標 `o.p.y = v` 一併覆蓋（§127 留下的已知限制）。
			l.dropConstAggRootOf(recvID)
		} else {
			// Implicit self receiver: .field = ... inside a method body.
			recvV = l.curRecv
			if recvV == NoVal {
				recvV = l.locals["self"]
			}
		}
		if recvV == NoVal {
			return NoVal
		}
		fieldName := l.pkg.Str(tn.S)
		// A borrowed-param slice RHS would SHARE the caller's buffer through the
		// bitwise store (bufio.reader.init's `r.buf = buf` — the caller's drop
		// then dangled the field and the second read-byte aborted in mfm_free):
		// clone it first so the field owns a buffer of this frame, only when
		// the codegen would actually move it.
		if l.mod.SetFieldConsumesRHS(recvV, fieldName) {
			v = l.cloneIfBorrowedParamSlice(v)
		}
		// 值 → option 欄位的隐式 ok 包裝：`.n = 42`（n 是 `?i64`）必須存成
		// {tag=0, payload=42}，不能把裸 i64 寫進 %option 槽 —— 後者 LLVM 直接
		// 拒絕模組（`'%lv.29' defined with type 'i64' but expected '%option'`），
		// 也就是「值可以賦值給 option」這條規則在**欄位**上完全沒兌現。
		//
		// KLet（新綁定）、局部重綁、元素存儲三處早已各自呼叫 wrapOptionIfNeeded，
		// 只有 setfield 漏了；本支補上即四類目標同口徑。RHS 本身已是 option
		// （`?i64` 變數 / nil / err(...)）時 wrap 原樣返回，故對既有程式零影響。
		if key, idx, ok := l.mod.setFieldTarget(recvV, fieldName); ok {
			if fields := l.mod.StructFields[key]; idx < len(fields) {
				fieldType := l.b.Type(fields[idx].TypeRaw)
				v = l.wrapOptionIfNeeded(fieldType, v)
				v = l.unwrapOptionForElem(fieldType, v)
			}
		}
		// Store the field name in inst.Str (not inst.Sym) so emitSetField's
		// FieldIndex lookup matches the GETFIELD convention in lowerDotRead.
		sid := l.b.EmitVoid(OpSetField, []ValueID{recvV, v}, "")
		l.mod.Insts[sid].Str = fieldName
		// The field assignment consumes the RHS value ONLY when the codegen
		// actually moves it. emitSetField deep-copies every owned leaf and
		// every struct/pointer field (so the RHS temporary still owns its
		// buffer and must be dropped), and bitwise-stores only a container it
		// does not clone (`%vec` outside the tier allowlist, a map, an
		// `%option`). SetFieldConsumesRHS mirrors that decision exactly; the
		// old unconditional `true` suppressed the drop for the copy cases and
		// leaked one buffer per assignment (measured 32 B/iter for a `str`
		// field over 600k iterations). The share case is what needs the
		// suppression: `.keys = with-len(n)` inside hashmap.rehash would
		// otherwise drop the freshly allocated slice right after the store and
		// every later read would crash (tests/map.no).
		l.mod.Insts[sid].MovesArg = l.mod.SetFieldConsumesRHS(recvV, fieldName)
		return v
	default:
		l.unsupported(l.curFuncName(), "assign", "unsupported assign target kind "+hir.KindNames[tn.Kind])
		return NoVal
	}
}

// optionPayloadCoerced converts v to the option element's raw type when the two
// differ inside the str/txt family. That is the one implicit coercion nolang
// allows which also changes the LAYOUT: `str` is a heap-backed 16-byte
// %str-long, while `txt` is a 256-byte stack buffer `{ [255 x i8], i8 }`.
//
// Wrapping without converting put a %str-long into a slot that the read side
// interprets as a (boxed) %txt — `o ?txt = <str>` then read 256 bytes of garbage
// as the payload, so `?txt == txt` answered false and the following read
// SEGFAULTed. The opposite direction was just as wrong: `o ?str = <txt>` handed
// a 256-byte buffer to a %str-long reader, and the ok arm printed the empty
// string.
func (l *lowerer) optionPayloadCoerced(elemRaw string, v ValueID) ValueID {
	if v == NoVal || (elemRaw != "txt" && elemRaw != "str") {
		return v
	}
	vt := l.valueTypeOf(v)
	if vt == NoType || vt == l.voidType {
		return v
	}
	vty := l.mod.Type(vt)
	if vty == nil {
		return v
	}
	switch {
	case elemRaw == "txt" && vty.Raw == "str":
		return l.b.Emit(OpTxtFromStr, l.b.Type("txt"), []ValueID{v}, "")
	}
	// The opposite direction (`?str` holding a `txt`) is NOT handled here: the
	// conversion lives in std's `txt-to-str`, which a program that never writes
	// `.to-str()` does not link, and a hand-made call would be an "unknown
	// callee". Codegen materialises the str from the buffer instead — see
	// emitOptionWrap's %txt -> %str-long case.
	return v
}

// propagationSeedScalarPayload reports whether `value` is the whole-option
// write-through seed that `?=` lowering emits when the assignment target is
// ALREADY a named result parameter (`out = __unwrap_N`, parser/lowering.go
// resultName branch) and that result's payload is a SCALAR.
//
// Only the scalar case is admitted: the caller mirrors the peeled payload back
// into the payload slot that already-lowered reads are bound to, which is a bit
// copy. A heap payload would need an owner (clone) and a drop, and the err path
// — which returns immediately after the seed — would leave that owner dangling.
func (l *lowerer) propagationSeedScalarPayload(value int32, payloadRaw string) bool {
	if value == hir.NoID || payloadRaw == "" {
		return false
	}
	vn := l.pkg.Node(value)
	if vn == nil || vn.Kind != hir.KIdent {
		return false
	}
	if !strings.HasPrefix(l.pkg.Str(vn.S), "__unwrap_") {
		return false
	}
	t := l.b.Type(payloadRaw)
	if t == NoType {
		return false
	}
	if mt := l.mod.Type(t); mt != nil {
		switch mt.Kind {
		case KindInt, KindBool, KindChar, KindFloat:
			return true
		}
	}
	return false
}

// unwrapOptionForElem stores the PAYLOAD when a `?T`-typed value is written into
// a NON-option element or field slot (`x[i] = v` / `x.field = v`, target `T`).
//
// The value can be option-typed without the user ever writing `?`, and that part
// is BY DESIGN, not a mis-inference: an unannotated `y = f(p + 2)` is a capture
// site, so the parser types the target `?<ret of f>` and stores nil/err in it on
// failure (parser/lowering.go maybeCaptureOptionAssign / synthesizeNullableType
// — `a = g(b / c)` is the documented example). The user is expected to consume
// it with `y: { ok -> … }`.
//
// What made std/dom.no fail is that the element store was the ONE consumer that
// did not take the payload: `.names[idx] = tgt` (names is []str) handed the raw
// `%option` struct to a `%str-long` slot and LLVM rejected the module —
//
//	std/dom.no dom-pool.xml-parse-pi
//	'%lv.7954' defined with type '%option = type { i64, [3 x i64] }'
//	  but expected '%str-long = type { i64, i64, ptr }'
//
// — while every other consumer (call argument, method receiver, `tgt.len()`)
// already reads the payload. So the store must agree; the capture typing stays.
func (l *lowerer) unwrapOptionForElem(elemT TypeID, v ValueID) ValueID {
	if elemT == NoType || elemT == l.voidType || v == NoVal {
		return v
	}
	if et := l.mod.Type(elemT); et == nil || et.Kind == KindOption {
		return v
	}
	return l.unwrapOptionOperand(v)
}

// unshadowNonPayloadResult drops an in-place payload shadow of a named option
// result when the value being assigned is NOT a payload of that result's type —
// i.e. `nil`, `err(...)`, or a whole `?T`. Returns true when the shadow was
// dropped.
//
// The shadow exists so `v []i64 = with-cap(n)` (and the unannotated
// `v = with-cap(n)`) can mutate the out-param's payload in place; the exit
// writeback then publishes it as `ok(payload)`. That only makes sense while
// the function is still heading for an ok result. Once `v = nil` / `v = err(x)`
// arrives, the name must go back to meaning "the whole option": the shadow slot
// has no tag, so the value would be stored into a payload-typed slot and read
// back as `ok(<garbage>)`.
//
// Dropping it early (before the KLet re-typing chain) is what makes the
// re-typing blocks harmless: they key off the binding's declared type, which is
// the out-param's `?T` again once `l.locals[name]` points back at it.
func (l *lowerer) unshadowNonPayloadResult(name string, val ValueID) bool {
	if name == "" || val == NoVal {
		return false
	}
	rp, shadowed := l.shadowedResults[name]
	if !shadowed {
		return false
	}
	vt := l.valueTypeOf(val)
	if vt == NoType || vt == l.voidType {
		return false
	}
	if vty := l.mod.Type(vt); vty == nil || vty.Kind != KindOption {
		// A real payload keeps the shadow — `v = with-cap(n)` / `v = true`.
		if paly := l.resultOptionPayloadRaw(rp); paly != "" && l.typeRaw(vt) == paly {
			return false
		}
	}
	// ARM-SCOPED: "this value is not the payload" is true only for the arm
	// that assigns it (`?=`'s nil/err seed, `v = err(...)` at the end of an
	// arm). The name must keep its in-place payload slot for the paths that
	// do NOT run this arm — the ok path keeps calling `v.push(...)` on it and
	// the exit writeback publishes it. Dropping the shadow for the whole
	// remainder of the function left that slot orphaned and the ok path
	// pushing into the nil option parked in the out-param (measured: `v =
	// with-cap(3) / v.push(7) / q ?= nextr()` returned nil).
	if l.matchDepth > 0 {
		l.armScoped = append(l.armScoped, armScopedBind{name: name, saved: l.locals[name], shadowRP: rp})
	}
	delete(l.shadowedResults, name)
	l.locals[name] = rp
	return true
}

// wrapBareErrForOptionTarget turns a bare `err.err` RHS into the option's err
// VARIANT before it is stored into an option-typed target.
//
// `v = err('x')` — `err(...)` is the err CONSTRUCTOR and lowers to a bare
// `err.err` struct, while `v` is a `?T`. Moving the struct straight into the
// option slot leaves the tag byte equal to the struct's first byte (the error
// code), so an err reads back as `ok(...)`: `str.to-bool`'s `val = err('not a
// bool')` reported ok(false). `?err.err` itself is exempt — there the struct
// really is the payload.
func (l *lowerer) wrapBareErrForOptionTarget(targetType TypeID, v ValueID) ValueID {
	if targetType == NoType || targetType == l.voidType || v == NoVal {
		return v
	}
	tt := l.mod.Type(targetType)
	if tt == nil || tt.Kind != KindOption || tt.T == nil {
		return v
	}
	if l.mod.OptionErrRaw != errPayloadRawStd || tt.T.ElemRaw() == errPayloadRawStd {
		return v
	}
	vt := l.valueTypeOf(v)
	if vt == NoType || vt == l.voidType || l.typeRaw(vt) != errPayloadRawStd {
		return v
	}
	return l.b.EmitOptionWrap(targetType, 2, v)
}

// wrapOptionIfNeeded implements nolang's implicit `ok(v)` wrap on assignment: a
// non-option value `v` assigned to an option-typed target (`?T`) must be built
// into the option {tag=0, payload=v}, never moved in as a bare scalar (which
// would clobber the discriminant and turn `ok(true)` into `nil`, corrupting
// `== nil` / `== err` comparisons and `print`). A `v` that is ALREADY an option
// (reassignment of an option, `nil`, `err(...)`) is returned unchanged.
func (l *lowerer) wrapOptionIfNeeded(targetType TypeID, v ValueID) ValueID {
	if targetType == NoType || targetType == l.voidType {
		return v
	}
	tt := l.mod.Type(targetType)
	if tt == nil || tt.Kind != KindOption {
		return v
	}
	vt := l.valueTypeOf(v)
	if vt != NoType && vt != l.voidType {
		if vty := l.mod.Type(vt); vty != nil && vty.Kind == KindOption {
			return v // already an option — leave as-is
		}
	}
	// A BARE `err.err` on the right of a `?T` binding is the err VARIANT, not an
	// `ok(err.err)` payload: `str.to-bool` ends with `val = err('not a bool')`,
	// and wrapping that struct as ok(v) made the function report ok(false) (the
	// caller's own test: `'TRUE'.to-bool()` must be `err`). Every other payload
	// type keeps the ok wrap; `?err.err` itself keeps it too, because there the
	// struct really is the payload.
	if tt.T != nil && l.mod.OptionErrRaw == errPayloadRawStd {
		if vt2 := l.valueTypeOf(v); vt2 != NoType && vt2 != l.voidType &&
			l.typeRaw(vt2) == errPayloadRawStd && tt.T.ElemRaw() != errPayloadRawStd {
			return l.b.EmitOptionWrap(targetType, 2, v)
		}
	}
	// The payload must be stored AS THE ELEMENT TYPE — see optionPayloadCoerced.
	if tt.T != nil && tt.T.IsOption() && tt.T.Elem != nil {
		v = l.optionPayloadCoerced(tt.T.ElemRaw(), v)
	}
	// The option OWNS its payload, so a BORROWED payload must be cloned first.
	// An input param is owned by the CALLER, which frees it at its scope end;
	// wrapping it as-is left the option holding the caller's buffer, so both
	// the caller's drop and the option's drop freed it:
	//
	//     f = (s str) (o ?str) { o = s }
	//     a ?str = f('hi')            ; trace/BPT trap (double free)
	//
	// Same rule (and the same reason) as cloneIfBorrowedParamSlice on a setfield
	// store: no value aliasing across the ownership boundary.
	if l.paramVals[v] {
		if vt2 := l.valueTypeOf(v); vt2 != NoType && vt2 != l.voidType {
			if vty2 := l.mod.Type(vt2); vty2 != nil && vty2.Owned {
				if vty2.Kind == KindSlice {
					v = l.cloneIfBorrowedParamSlice(v)
				} else if fresh := l.b.Emit(OpClone, vt2, []ValueID{v}, ""); fresh != NoVal {
					v = fresh
				}
			}
		}
	}
	return l.b.EmitOptionWrap(targetType, 0, v)
}

// indexElemType returns the element type of a slice/array value (used to apply
// the implicit `ok(v)` wrap when storing into a `[]?T` / `[N]?T`).
func (l *lowerer) indexElemType(arrV ValueID) TypeID {
	at := l.mod.Type(l.valueTypeOf(arrV))
	if at == nil {
		return NoType
	}
	if at.Kind == KindSlice || at.Kind == KindArray {
		return at.Elem
	}
	return NoType
}

func prefixOp(s string) Op {
	switch s {
	case "-":
		return OpNeg
	case "!":
		return OpNot
	case "~":
		return OpNot
	}
	return OpInvalid
}

// isArithOrBitwiseOp reports whether op is an integer arithmetic / bitwise
// infix operator (i.e. NOT a comparison and NOT a string op), used by the
// narrow-result widening rule in lowerExpr's KInfix case.
// isArithOrBitwiseOp reports whether op is a numeric/bitwise operator.
func isArithOrBitwiseOp(op Op) bool {
	switch op {
	case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpUDiv, OpUMod, OpBitAnd, OpBitOr, OpXor, OpShl, OpShr:
		return true
	}
	return false
}

// singleCharStrByte returns the byte value of a one-rune string literal
// (`"A"` -> 65). In arithmetic context nolang treats a single-character string
// literal as a BYTE, not a string — legacy's isStringExpr returns false for it,
// which is why `"A" + 1` is 66 and not "A1" (tests/str-ops.no). Returns
// false for the empty string and for multi-rune literals, which stay strings.
// charLitCode returns the code point of a char literal node's text. The raw
// text may or may not still carry quotes (`'B'`, `"B"` or bare `B` depending on
// where in the pipeline it was produced), so strip both quote styles and take
// the first rune — mirroring lowerCharLit.
func charLitCode(s string) (int64, bool) {
	t := strings.Trim(s, "'\"")
	for _, r := range t {
		return int64(r), true
	}
	return 0, false
}

func singleCharStrByte(s string) (int64, bool) {
	rs := []rune(s)
	if len(rs) != 1 {
		return 0, false
	}
	return int64(rs[0]), true
}

func infixOp(s string) (Op, bool) {
	cmp := true
	var op Op
	switch s {
	case "+":
		op, cmp = OpAdd, false
	case "-":
		op, cmp = OpSub, false
	case "*":
		op, cmp = OpMul, false
	case "/":
		op, cmp = OpDiv, false
	case "%":
		op, cmp = OpMod, false
	case "==":
		op = OpEq
	case "!=":
		op = OpNe
	case "<":
		op = OpLt
	case "<=":
		op = OpLe
	case ">":
		op = OpGt
	case ">=":
		op = OpGe
	case "&&":
		op, cmp = OpAnd, false
	case "||":
		op, cmp = OpOr, false
	case "&":
		op, cmp = OpBitAnd, false
	case "|":
		op, cmp = OpBitOr, false
	case "^":
		op, cmp = OpXor, false
	case "<<":
		op, cmp = OpShl, false
	case ">>":
		op, cmp = OpShr, false
	default:
		op, cmp = OpInvalid, false
	}
	return op, cmp
}
