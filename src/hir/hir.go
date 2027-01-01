// Package hir defines the Nolang high-level intermediate representation.
//
// HIR is a flat arena. Every node is a fixed-size struct living in a single
// []Node slice; children are referenced by integer id through a
// first-child/next-sibling linked list; every string payload is interned into
// a side table and referenced by index. There are no Go pointers between
// nodes, so the GC cost of a package is proportional to the handful of slices
// it owns rather than to the node count.
//
// The package deliberately does NOT import parser. hir must stay independent
// of the surface syntax it is lowered from; the dependency runs one way,
// parser -> hir.
//
// Design note: an earlier sketch used `Data any` per node. That was rejected
// because an interface field adds two words to every node and allocates a
// heap object per payload, which defeats the point of storing the tree in
// flat slices. Kind + fixed integer fields keeps the node a plain value type.
package hir

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/lizongying/nolang/ty"
)

// Kind identifies the shape of a Node.
type Kind int32

// Node kinds. Statements, expressions, types and auxiliary syntax nodes all
// share one arena; KindNames must stay in sync (TestKindNamesComplete).
const (
	KUnknown Kind = iota

	// ---- program + statements ----
	KProgram
	KUse
	KExport
	KMultiAssign
	KUnwrapAssign
	KLet
	KReturn
	KExprStmt
	KBlock
	KFuncDef
	KExtern
	KAnnotation
	KFor
	KBreak
	KContinue
	KEnumDef
	KTypeAlias
	KTaggedEnumDef
	KInterfaceDef
	KStructDef

	// ---- expressions ----
	KIdent
	KIntLit
	KFloatLit
	KStrLit
	KCharLit
	KRegexLit
	KBoolLit
	KNilLit
	KPrefix
	KInfix
	KRun
	KAwait
	KIf
	KRange
	KSlice
	KIndex
	KAssign
	KCond
	KCast
	KIter
	KArrayLit
	KMapLit
	KSliceLit
	KStructLit
	KCall
	KDot
	KFuncLit
	// KGrouped 是 tombstone（2026-10-21 起）：括号是纯语法、无语义，H0
	// 已抹除（tohir 透传内层表达式，§10.2），语料计数恒为 0。枚举名保留
	// 以免搅动 KindNames/金标序号；G3 门禁（sugar_kinds_test.go）钉住零值，
	// golden_test 的豁免条目保证「被产出即 FAIL」。
	KGrouped

	// ---- types ----
	TNamed
	TArray
	TSlice
	TMap
	TNullable
	TPointer
	TFunc
	TUnion

	// ---- auxiliary ----
	KParam
	KResult
	KStructField
	KEnumValue
	KVariant
	KInterfaceMethod
	KMapPair
	KName
	KAnnEntry
	KGeneric
	KUnionName
	// KSlot labels an optional or repeatable named child so that consumers
	// never have to guess which positional slot an id landed in. S holds the
	// label ("cond", "then", "arg", ...); First holds the wrapped child.
	KSlot

	// 類型解構 match（union / type-set 靜態單態化派發）
	KTypeMatch
	KTypeArm

	// ---- channels (appended 2026-11-17 so no existing Kind number shifts) ----
	// KChanSend is `ch <- value`. S is empty; the slots are "chan" and "value".
	KChanSend
	// KChanIter is the channel receive loop `v <- ch: { ... }`. S carries the
	// loop variable name, First holds the channel expression. It is a distinct
	// Kind (not KIter + flag) because every flag bit is already allocated.
	KChanIter
	// KChanSelectIter is the multi-channel select loop
	// `v <- c1 | c2 | ...: { ... }`. S carries the loop variable name, First
	// holds the list of channel expressions (in source order).
	KChanSelectIter

	kindCount
)

// KindNames maps every Kind to a stable, human-readable name used by Dump and
// by test failure messages. Index order must match the const block above.
var KindNames = [kindCount]string{
	KUnknown: "unknown",

	KProgram: "program", KUse: "use", KExport: "export",
	KMultiAssign: "multi-assign", KUnwrapAssign: "unwrap-assign",
	KLet: "let", KReturn: "return", KExprStmt: "expr-stmt",
	KBlock: "block", KFuncDef: "fn", KExtern: "extern",
	KAnnotation: "annotation", KFor: "for", KBreak: "break",
	KContinue: "continue", KEnumDef: "enum", KTypeAlias: "alias",
	KTaggedEnumDef: "tagged-enum", KInterfaceDef: "interface",
	KStructDef: "struct",

	KIdent: "ident", KIntLit: "int",
	KFloatLit: "float", KStrLit: "str", KCharLit: "char",
	KRegexLit: "regex", KBoolLit: "bool", KNilLit: "nil",
	KPrefix: "prefix", KInfix: "infix", KRun: "run", KAwait: "awy",
	KIf: "if", KRange: "range", KSlice: "slice", KIndex: "index",
	KAssign: "assign", KCond: "cond", KCast: "cast", KIter: "iter",
	KArrayLit: "array-lit", KMapLit: "map-lit", KSliceLit: "slice-lit",
	KStructLit: "struct-lit", KCall: "call", KDot: "dot",
	KFuncLit: "fn-lit", KGrouped: "grouped",

	TNamed: "t-name", TArray: "t-array", TSlice: "t-slice",
	TMap: "t-map", TNullable: "t-nullable", TPointer: "t-pointer",
	TFunc: "t-fn", TUnion: "t-union",

	KParam: "param", KResult: "result", KStructField: "field",
	KEnumValue: "enum-value", KVariant: "variant",
	KInterfaceMethod: "iface-method", KMapPair: "map-pair",
	KName: "name", KAnnEntry: "ann-entry",
	KGeneric: "generic", KUnionName: "union-name", KSlot: "slot",
	KTypeMatch: "type-match", KTypeArm: "type-arm",
	KChanSend: "chan-send", KChanIter: "chan-iter",
	KChanSelectIter: "chan-select-iter",
}

func (k Kind) String() string {
	if k < 0 || k >= kindCount {
		return fmt.Sprintf("Kind(%d)", int32(k))
	}
	if n := KindNames[k]; n != "" {
		return n
	}
	return fmt.Sprintf("Kind(%d)", int32(k))
}

// Flag bits. These carry the boolean fields of the surface AST that have
// semantic meaning downstream (codegen, validators, formatter), so that HIR
// consumers never need to reach back into the AST.
const (
	FlagMethod uint32 = 1 << iota // fn is a method definition
	FlagVariadic
	FlagSynthetic // compiler-injected binding, not from source
	FlagModuleConst
	FlagInline
	FlagColon // `foo: (a i64) { }` colon syntax
	FlagSkipNaming
	FlagCondWrapper
	FlagWasSlice
	FlagExplicit // enum value written as `= <int>`
	FlagUnion    // alias binds a union
	FlagInferred
	FlagReadOnly
	FlagSealed
	FlagImplicitGeneric
	FlagGenericReceiver
	FlagLeftInc
	FlagRightInc
	FlagAsKeyword // `use path.fn as alias`
	FlagSlice     // StructField.IsSlice (legacy slice modifier)
	FlagFuncType  // declared type renders as a function type
	// FlagInBounds: the subscript is proven in range by the bounds analyzer. A
	// property of the ACCESS, not of reading — a store target `v[i] = x` carries
	// the same bit and the store side consumes it identically (no range test, no
	// capacity test, no grow block, no len extension). The old wording here said
	// "index READ"; that wording was the bug.
	FlagInBounds uint32 = 1 << 22
	// FlagGrowWrite marks a place-match write subject `a[i]: { ok -> it = v }`.
	// It no longer changes the gate: a write addresses an element that already
	// exists, exactly like a read (`0 <= i < len`). Growing a container is a
	// separate, explicit operation — `push`, `with-len`, or `.len = n`. The flag
	// survives only so the HIR still distinguishes a write target from a read
	// when dumping / debugging; lowering ignores it.
	//
	// History: it used to gate on `i >= 0` alone and let the store grow to
	// `i + 1`, so `v []i64 = with-len(2); v[5] ?= 7` silently produced a
	// six-element vector. Then it allowed the single append position `i == len`.
	// Both are gone: no subscript write ever invents a length.
	FlagGrowWrite uint32 = 1 << 23
	// FlagTypeDefault marks a KTypeArm of a KTypeMatch that catches every union
	// member not covered by an explicit type pattern (the `->` default arm).
	// KTypeMatch performs static single-dispatch by the monomorphized concrete
	// type, so the default arm is the fallback when no explicit pattern matches.
	FlagTypeDefault uint32 = 1 << 21
	// FlagChanElem marks a KChanIter whose loop variable binds the ELEMENT (T)
	// rather than the three-state `?T`: `<elem> <- ch: { body }`. The body then
	// runs only on the rounds that produced a value, and nil/err end the loop.
	// Without it the variable would be a `?T` and `co bar(i)` would hand an
	// option to a parameter declared `i64`.
	FlagChanElem uint32 = 1 << 20
	// FlagAwaitGroup marks a KBlock that came from an `awy { ... }` coroutine
	// group. DesugarAsyncGroups uses it instead of the old "parent is a block"
	// heuristic to identify coroutine groups.
	//
	// NOTE: this bit is also FlagPropagation below. The two never meet: this
	// one is read on KBlock, that one on KLet, and every consumer tests the
	// node kind first. The u32 flag space is full, so KLet-scoped bits reuse
	// the ones other kinds own rather than widening Node.Flags.
	FlagAwaitGroup uint32 = 1 << 24
	// FlagPropagation marks a KLet that is `?=`'s whole-option seed into an
	// option-typed result parameter (`result = __unwrap_N`, emitted by
	// lowerUnwrapAssign's nil/err arms). KLet-scoped.
	//
	// The MIR lowerer must move the option into the out-param WITHOUT
	// re-binding the name. A result constructed in place
	// (`v []T = with-cap(n)` / `v = with-cap(n)`) lives in a SHADOW slot
	// (see shadowedResults) that the ok path keeps mutating; re-pointing the
	// name at the out-param instead (the generic non-payload rebind below)
	// drops that slot and leaves the ok path pushing into the nil option
	// parked in the out-param. Measured: `v = with-cap(3); v.push(7);
	// q ?= nextr()` returned nil instead of a len-1 vector.
	FlagPropagation uint32 = 1 << 24
	// FlagOverflowWrap / FlagOverflowClamp0 / FlagOverflowMin / FlagOverflowMax /
	// FlagOverflowSaturate 攜帶函數級 #{overflow=wrap|clamp0|min|max|saturate}
	// 註解指定的「整數算術溢位」處理模式，貫穿 HIR 重建（parser -> hir ->
	// hir -> AST 重建），使泛型/聯集單態化複本在 HIR codegen 路徑仍能解析模式，
	// 不依賴語意 side-table 時機。互斥：皆未設表示未標註（預設回傳 option）。
	FlagOverflowWrap     uint32 = 1 << 25
	FlagOverflowClamp0   uint32 = 1 << 26
	FlagOverflowMin      uint32 = 1 << 27
	FlagOverflowMax      uint32 = 1 << 28
	FlagOverflowSaturate uint32 = 1 << 29
	// FlagArmBinding marks the synthetic `let <name> = <matched>` the parser
	// prepends to a match arm body to destructure its payload (`ok(v) -> ...`).
	// Such a binding is scoped to its arm: the MIR lowerer gives it its own
	// slot and restores an enclosing binding of the same name when the arm
	// ends, so a nested match cannot make the outer arm read the inner payload.
	FlagArmBinding uint32 = 1 << 30
	// FlagTrackCaller marks a function whose LAST parameter is a caller-location
	// slot (declared as a plain `loc str` — parameter default values no longer
	// exist). The checker lets the caller omit that trailing argument, and the
	// MIR lowerer injects a compile-time "file:line:col" string literal built
	// from the call node's S2/Line/Col (S2 carries the interned source-file base
	// name on KCall — see Node.S2). Used by std/log to attribute log lines to the
	// caller without a runtime backtrace.
	FlagTrackCaller uint32 = 1 << 31
	// FlagQualifiedCall marks a KCall whose callee was written QUALIFIED
	// (`io.err(...)`) and flattened to the bare name by
	// checker.ResolveModuleCalls. The bare name alone cannot tell the two
	// apart: `io.err(...)` and a user's own `err(...)` both arrive as
	// KIdent "err", owned by module io (io.no declares a top-level `err`).
	//
	// MIR needs the difference because a global callable alias
	// (`@ std/err.new err` in std/global.no) claims the BARE name only.
	// Without this bit `n = io.err('E')` lowered to the alias target and
	// test-std/src/io.no stopped compiling ('%lv126' defined with type
	// '%err_err' but expected 'i64'). See mir/hir2mir.go resolveCallee.
	FlagQualifiedCall uint32 = 1 << 24
	// FlagCurrentPackage marks a KUse / KExport written in the adjacency form
	// `#/mod` / `@/mod`: Path is relative to the containing package root, not
	// to the workspace root and not a package-name alias. Bit 19 is already
	// used by FlagSlice on StructField nodes; KUse/KExport never carry that
	// flag (same reuse pattern as FlagQualifiedCall vs FlagAwaitGroup).
	FlagCurrentPackage uint32 = 1 << 19
	// FlagThreadCall marks a KCall originated by a `th` spawn. It is KCall-scoped
	// (bit 23 is used only on place-match arms by FlagGrowWrite). MonomorphizeGo
	// must NOT rewrite such a call to `-async` — `th` runs the plain function on
	// an OS thread with its own native stack, not a cooperative coroutine clone.
	FlagThreadCall uint32 = 1 << 23
	// FlagThreadRun marks a KRun that spawns an OS thread (OpThreadRun), as
	// opposed to a cooperative coroutine (OpRun). KRun-scoped.
	FlagThreadRun uint32 = 1 << 23
	// FlagThreadAwait marks a KAwait that joins an OS thread (OpThreadJoin).
	// KAwait-scoped.
	FlagThreadAwait uint32 = 1 << 23
	// FlagPrStep marks a KLet / KExprStmt synthesised by `pr` expansion
	// (process_ep.go / expandOneProcess). Such steps are pure parent-side
	// bookkeeping around the fork and must NOT act as barriers for in-flight
	// `co` / `th` spawns in the enclosing `awy` group: AsyncGroupPlan passes
	// them through without flushing `pending`. Bit 1 is FlagVariadic, which is
	// only ever read on KFuncDef / KInterfaceMethod nodes, so reusing it on
	// KLet / KExprStmt is safe.
	FlagPrStep uint32 = 1 << 1
)

// NoID marks an absent child, sibling, string or type reference.
//
// It is deliberately 0, not -1. Index 0 of Package.Nodes is a reserved nil
// node and index 0 of Package.Strings is the empty string, so the zero value
// of a Node means "leaf with no next sibling" and the zero value of S / S2 /
// Type means "no payload".
//
// The alternative (-1) was tried and rejected: it makes the zero value of
// Node claim node 0 as both its first child and its next sibling, so any node
// built without explicitly writing First and Next produces a cyclic tree that
// hangs the first traversal. Reserving slot 0 makes the safe state the default
// one, which is the whole point of a sentinel.
const NoID int32 = 0

// Node is a single HIR node. Id equals its index in Package.Nodes at build
// time; rewrite passes allocate new nodes and record an old -> new mapping
// instead of mutating nodes in place (see Package.Remap).
type Node struct {
	Kind  Kind
	Id    int32
	First int32 // first child, NoID when leaf
	Next  int32 // next sibling, NoID when last
	S     int32 // primary interned string: name, literal text, operator
	S2    int32 // secondary interned string: property, alias, receiver, lang.
	// On a KCall node S2 is repurposed to hold the interned base name of the
	// source file the call originated from (NoID when unknown), so a
	// FlagTrackCaller callee can bake a caller "file:line:col" literal at
	// compile time (see the FlagTrackCaller note and mir callerLocation).
	// KCall never uses S2 for its other meanings, and the arena stays
	// pointer-free / 48 bytes (TestNodeIsPointerFree).
	Type  int32 // interned type-string id, NoID when unknown
	Flags uint32
	Line  int32
	Col   int32
	Val   int64 // int/bool/enum ordinal, or IEEE-754 bits of a float
}

// Float returns Val reinterpreted as a float64.
func (n *Node) Float() float64 { return math.Float64frombits(uint64(n.Val)) }

// SetFloat stores f's bit pattern in Val.
func (n *Node) SetFloat(f float64) { n.Val = int64(math.Float64bits(f)) }

// Bool returns Val as a boolean.
func (n *Node) Bool() bool { return n.Val != 0 }

// Has reports whether all the given flags are set.
func (n *Node) Has(f uint32) bool { return n.Flags&f == f }

// Embed carries compile-time embedded bytes / directory files for a node.
//
// `#{embed=...}` (a single file) and `#{embed=dir}` (a directory map) are not
// statements in the surface AST: the parser files them in a semantic side table
// keyed by AST pointer identity. HIR has no pointers, so lowering re-keys them
// onto node ids here. build/llvm reads these to inline embedded assets into the
// binary, so a HIR that loses them would silently compile an embed-free program.
type Embed struct {
	Owner int32             // annotated node id
	Data  []byte            // single-file embed bytes (nil when only a dir map)
	Files map[string][]byte // directory embed: relative path -> content
}

// Ann attaches an annotation group to a node.
//
// #{...} annotations do not exist as statements in the surface AST: the parser
// records them in a semantic side table keyed by AST pointer identity. HIR has
// no pointers, so lowering re-keys them onto node ids here. Owner is the
// annotated node; Node is a KAnnotation whose children are KAnnEntry, and an
// entry with no child is a bare boolean key such as #{linux-amd64}.
//
// Carrying these is not cosmetic. build/llvm.FilterByPlatform drops every
// statement whose platform annotation does not match the target, so an HIR
// that loses annotations would compile another platform's code with no
// diagnostic at all.
type Ann struct {
	Owner int32 // annotated node id
	Node  int32 // KAnnotation node id
}

// MethodRef is the receiver type + method name recorded for `recv.m(...)`.
type MethodRef struct {
	Type   string
	Method string
}

// Package is a fully built, immutable HIR unit: plain data slices plus an
// optional symbol table. It owns no maps, so copying and caching it is cheap.
//
// THIR (L1) spec: a Package together with its typed side tables (Anns,
// Embeds, FuncOwners, Owners, GoSpawns, Inferred, plus SrcFile/FuncUnions
// once the THIR side-table migration lands) IS the THIR layer — the only legal
// program representation between the checker and MIR. Base HIR is merely the
// conversion intermediate produced by H0; node types travel only via
// Node.Type (declared) and Inferred (inferred), never re-derived from shape.
// Formatter trivia (RTFlags, OpeningBraceComment) must NOT live here.
type Package struct {
	Name  string
	Nodes []Node
	// NodeFiles is parallel to Nodes: for each HIR node, the interned string
	// id of the base name of the source file it came from (NoID when
	// unknown). The compact 48-byte Node has no room for a per-node file
	// field — S2 only carries it on KCall — so MIR diagnostics on non-call
	// instructions read their file from here instead of rendering as
	// ":line:col:". Use NodeFile(id) to look it up.
	NodeFiles []int32
	Strings   []string
	// Types is the STRUCTURED view of the id space Node.Type points into.
	// Node.Type (and every InternType id) indexes Strings; Types[id] holds the
	// parsed *ty.Type for that spelling once someone asked for it (SetTypeRef /
	// TypeRef). It is a cache, not a second identity: the identity of a type is
	// still its raw spelling, so Types[id].Raw() always equals Strings[id] when
	// the entry is present.
	Types  []*ty.Type
	Top    []int32 // top-level node ids, in source order
	Anns   []Ann   // annotation groups, sorted by Owner
	Embeds []Embed // embed data groups, sorted by Owner
	// FuncOwners maps each top-level free-function name (as registered in
	// the package) to the short name of the module that DEFINES it ("" =
	// the main program). Filled by parser.ASTToHIRWithMap from the AST
	// ModuleOwner side-table. The MIR backend uses it to validate bare-name
	// fallbacks for module-qualified calls: `fs.is-file()` may only resolve
	// to a bare `is-file` definition when that definition is actually owned
	// by `fs` — otherwise a user function from an unrelated module (or the
	// main program) would hijack the std call (and, when its body itself
	// calls `fs.is-file()`, recurse infinitely: stack-overflow SIGSEGV).
	FuncOwners map[string]string
	// Owners maps each top-level declaration node id (the ids in Top) to the
	// short name of the module that declares it; an absent entry means the
	// main program. Filled by parser.ASTToHIRWithMap from the same AST
	// ModuleOwner side-table as FuncOwners, but keyed by NODE so it covers
	// every top-level statement — methods, struct/enum declarations and, most
	// importantly, plain top-level `let` bindings, none of which FuncOwners
	// (a name -> owner map of free functions only) can describe.
	//
	// The MIR backend uses it to scope module-binding resolution: a module
	// binding owned by module M is only visible to functions ALSO owned by M.
	// Without that scope a std module function's own local (`fmt-parse-spec`'s
	// `i = 0`) resolved to the main program's same-named top-level binding and
	// silently overwrote it — see nameUsedInFuncBodies in src/mir/hir2mir.go.
	Owners map[int32]string
	// GoSpawns records the HIR node ids of every `co <call>` KCall lowered from
	// a CoExpression. `co { ... }` (closure form) also lands here: tohir
	// synthesizes an ordinary function `__coN` whose parameters are the block's
	// captured free variables, then records the call to it. The
	// monomorphization pass (MonomorphizeGo) reads it to
	// clone the callee's `-async` variant and rewrite each spawn's callee from
	// the uncolored name to its `-async` monomorph; the coroutine-group pass
	// then treats the rewritten bare `-async` calls as spawnable. It is empty
	// for programs that never use `co`, which keeps MonomorphizeGo a no-op.
	GoSpawns []int32
	// CoAssign maps a `co { x = f(...) }` spawn's KCall id to the target name
	// x. MonomorphizeGo treats the call as a normal spawn; DesugarAsyncGroups
	// emits `x = <await handle>` at the group tail (and at barrier flushes)
	// instead of a bare await, so the result is written back only after the
	// task finishes. A missing entry is a plain `co` spawn.
	CoAssign map[int32]string
	// MethodCallees records, for a KCall written as `recv.m(...)`, the static
	// receiver type the lowering could establish (local variable or `self`).
	// MonomorphizeGo uses it to resolve the async color key `Type.m` even when
	// the bare method name is shared by many types (send/recv/init/...).
	MethodCallees map[int32]MethodRef
	// Inferred holds the checker's inferred types, keyed by node id, as
	// structured *ty.Type values. HIR nodes only carry *declared* types in
	// Node.Type; the rich inferred types (which the checker computes by
	// mutating the AST) live here so codegen can read them without reaching
	// back into the AST. Filled by parser.PopulateInferredTypes after type
	// checking. Nil until populated.
	//
	// The value is structured rather than a string so that consumers ask
	// structural questions (Kind, Bits, Signed) instead of re-parsing the
	// spelling; InferredType keeps the string form for diagnostics.
	Inferred map[int32]*ty.Type
	Syms     *SymbolTable
}

// Node returns a pointer into the arena, or nil when id is absent (NoID) or
// out of range. The pointer is only valid for the lifetime of the Package and
// must not be retained across a rewrite.
func (p *Package) Node(id int32) *Node {
	if id <= NoID || int(id) >= len(p.Nodes) {
		return nil
	}
	return &p.Nodes[id]
}

// FileOf returns the interned string id of the source file a node came from,
// or NoID when unknown (also for out-of-range ids). Package.Str(id) turns it
// into the base name. Newly built packages carry this for every node; older
// hand-built ones may have an empty table, in which case callers fall back to
// the KCall S2 convention.
func (p *Package) FileOf(id int32) int32 {
	if id <= NoID || int(id) >= len(p.NodeFiles) {
		return NoID
	}
	return p.NodeFiles[id]
}

// Str resolves an interned string id. NoID and out-of-range ids return "".
func (p *Package) Str(id int32) string {
	if id <= NoID || int(id) >= len(p.Strings) {
		return ""
	}
	return p.Strings[id]
}

// typePool is the resolver-free structural pool for HIR. HIR never needs a
// module registry to answer a structural question (an unresolved alias simply
// stays Named) and Parse is total, so one package-level pool serves every
// Package, including the per-target Packages built in parallel.
var typePool = ty.NewPool(nil)

// Ty returns the structural view of a raw type spelling, interning it in the
// shared HIR pool. Never returns nil.
func (p *Package) Ty(raw string) *ty.Type { return typePool.Parse(raw) }

// Type resolves an interned type-string id to its raw spelling: the
// diagnostic / IR-name form. Use TypeRef when a structural answer is needed.
func (p *Package) Type(id int32) string {
	if t := p.TypeRef(id); t != nil {
		return t.Raw()
	}
	return p.Str(id)
}

// TypeRef resolves an interned type-string id to its structured type, or nil
// when the id carries no type. An entry recorded through SetTypeRef wins;
// otherwise the spelling is parsed on demand (and not cached, so TypeRef stays
// read-only and safe on a shared Package).
func (p *Package) TypeRef(id int32) *ty.Type {
	if p == nil || id <= NoID {
		return nil
	}
	if int(id) < len(p.Types) {
		if t := p.Types[id]; t != nil {
			return t
		}
	}
	raw := p.Str(id)
	if raw == "" {
		return nil
	}
	return typePool.Parse(raw)
}

// SetTypeRef records the structured type for an id in the Node.Type space so
// that later TypeRef / Type calls skip the parse.
func (p *Package) SetTypeRef(id int32, t *ty.Type) {
	if p == nil || id <= NoID || t == nil {
		return
	}
	for int(id) >= len(p.Types) {
		p.Types = append(p.Types, nil)
	}
	p.Types[id] = t
}

// Children returns the direct children of id as a freshly allocated slice.
// Hot paths should walk First/Next directly to avoid the allocation.
func (p *Package) Children(id int32) []int32 {
	n := p.Node(id)
	if n == nil {
		return nil
	}
	var out []int32
	for c := n.First; c != NoID; c = p.Nodes[c].Next {
		out = append(out, c)
	}
	return out
}

// AnnotationsOf returns the KAnnotation node id attached to id, or NoID when
// the node carries no annotations. Anns is kept sorted by Owner so this is a
// binary search rather than a map lookup, which keeps Package map-free.
func (p *Package) AnnotationsOf(id int32) int32 {
	if id <= NoID {
		return NoID
	}
	i := sort.Search(len(p.Anns), func(i int) bool { return p.Anns[i].Owner >= id })
	if i < len(p.Anns) && p.Anns[i].Owner == id {
		return p.Anns[i].Node
	}
	return NoID
}

// EmbedDataOf returns the embedded bytes attached to id, or nil when the node
// carries no single-file embed. Embeds is kept sorted by Owner so this is a
// binary search, which keeps Package map-free.
func (p *Package) EmbedDataOf(id int32) []byte {
	if id <= NoID {
		return nil
	}
	i := sort.Search(len(p.Embeds), func(i int) bool { return p.Embeds[i].Owner >= id })
	if i < len(p.Embeds) && p.Embeds[i].Owner == id {
		return p.Embeds[i].Data
	}
	return nil
}

// EmbedFilesOf returns the directory embed map attached to id, or nil when the
// node carries no directory embed.
func (p *Package) EmbedFilesOf(id int32) map[string][]byte {
	if id <= NoID {
		return nil
	}
	i := sort.Search(len(p.Embeds), func(i int) bool { return p.Embeds[i].Owner >= id })
	if i < len(p.Embeds) && p.Embeds[i].Owner == id {
		return p.Embeds[i].Files
	}
	return nil
}

// InferredType returns the inferred type string recorded for id, or "" when no
// type has been inferred for that node. Codegen reads this instead of the AST's
// mutated Type field.
func (p *Package) InferredType(id int32) string {
	if t := p.InferredRef(id); t != nil {
		return t.Raw()
	}
	return ""
}

// InferredRef returns the structured inferred type for id, or nil when the
// checker inferred nothing there.
func (p *Package) InferredRef(id int32) *ty.Type {
	if p == nil || id <= NoID || id >= int32(len(p.Nodes)) || p.Inferred == nil {
		return nil
	}
	return p.Inferred[id]
}

// SetInferred records the inferred type for id from its raw spelling. Safe to
// call multiple times; later calls overwrite. Used by
// parser.PopulateInferredTypes, which only ever holds strings.
func (p *Package) SetInferred(id int32, typ string) {
	if typ == "" {
		return
	}
	p.SetInferredRef(id, typePool.Parse(typ))
}

// SetInferredRef records an already-parsed inferred type for id.
func (p *Package) SetInferredRef(id int32, t *ty.Type) {
	if id <= NoID || id >= int32(len(p.Nodes)) || t == nil {
		return
	}
	if p.Inferred == nil {
		p.Inferred = make(map[int32]*ty.Type, 64)
	}
	p.Inferred[id] = t
}

// AnnotationKeys returns the annotation keys attached to id, in source order.
// A key whose entry has no child value is a bare flag (#{linux-amd64}); the
// second return value reports, per key, whether it had a value.
func (p *Package) AnnotationKeys(id int32) (keys []string, hasValue []bool) {
	group := p.AnnotationsOf(id)
	if group == NoID {
		return nil, nil
	}
	for _, e := range p.Children(group) {
		n := p.Node(e)
		if n == nil || n.Kind != KAnnEntry {
			continue
		}
		keys = append(keys, p.Str(n.S))
		hasValue = append(hasValue, n.First != NoID)
	}
	return keys, hasValue
}

// AnnotationBool returns the boolean value of the named annotation attached to
// id. present reports whether the annotation exists at all; value is its
// boolean value. A bare flag (`#{inline}`) means true.
//
// The value lives in the entry's child node: `#{inline=true}` lowers to a
// KBoolLit, `#{inline=1}` to a KIntLit, `#{inline=foo}` to a KIdent. Anything
// not recognisable as a boolean falls back to true, i.e. the bare-flag meaning;
// rejecting a non-boolean value is the checker's job, not this accessor's.
func (p *Package) AnnotationBool(id int32, key string) (present, value bool) {
	group := p.AnnotationsOf(id)
	if group == NoID {
		return false, false
	}
	for _, e := range p.Children(group) {
		n := p.Node(e)
		if n == nil || n.Kind != KAnnEntry {
			continue
		}
		if p.Str(n.S) != key {
			continue
		}
		if n.First == NoID {
			return true, true // 獨立布爾鍵 `#{inline}`
		}
		v := p.Node(n.First)
		if v == nil {
			return true, true
		}
		switch v.Kind {
		case KBoolLit, KIntLit:
			return true, v.Bool()
		case KIdent, KStrLit:
			return true, p.Str(v.S) != "false"
		}
		return true, true
	}
	return false, false
}

// AnnotationString returns the textual value of the named annotation attached
// to id. present reports whether the annotation exists; value is the raw string
// for a quoted (#{cabi='foo'}) or identifier (#{cabi=foo}) value, and "" for a
// bare flag (#{cabi}) or a non-text value (bool/int/array/struct).
//
// Used by the C ABI export path: the annotation carries the public C symbol
// name. Consumers that only need a yes/no answer should use AnnotationBool;
// AnnotationKeys deliberately reports only whether a value is present, not what
// it is.
func (p *Package) AnnotationString(id int32, key string) (present bool, value string) {
	group := p.AnnotationsOf(id)
	if group == NoID {
		return false, ""
	}
	for _, e := range p.Children(group) {
		n := p.Node(e)
		if n == nil || n.Kind != KAnnEntry || p.Str(n.S) != key {
			continue
		}
		if n.First == NoID {
			return true, ""
		}
		v := p.Node(n.First)
		if v == nil {
			return true, ""
		}
		switch v.Kind {
		case KStrLit, KIdent:
			return true, p.Str(v.S)
		case KIntLit:
			// Numeric annotation values (`#{size=12}`, `#{align=4}`,
			// `#{offset=8}`) are KIntLit, not KStrLit. Without this branch
			// AnnotationString returned ("", present) for them and every
			// #{cstruct} size/align/offset contract was silently unchecked.
			return true, fmt.Sprintf("%d", int64(v.Val))
		}
		return true, ""
	}
	return false, ""
}

// Walk visits id and all of its descendants in pre-order.
func (p *Package) Walk(id int32, fn func(id int32, n *Node) bool) {
	n := p.Node(id)
	if n == nil {
		return
	}
	if !fn(id, n) {
		return
	}
	for c := n.First; c != NoID; c = p.Nodes[c].Next {
		p.Walk(c, fn)
	}
}

// WalkTop visits every top-level node and its descendants in source order.
func (p *Package) WalkTop(fn func(id int32, n *Node) bool) {
	for _, id := range p.Top {
		p.Walk(id, fn)
	}
}

// KindCounts returns how many nodes of each kind exist, excluding the reserved
// nil node at index 0. Used by coverage tests to prove a lowering pass
// exercised a representative corpus, and to assert no KUnknown was emitted.
func (p *Package) KindCounts() map[Kind]int {
	m := make(map[Kind]int, kindCount)
	for i := 1; i < len(p.Nodes); i++ {
		m[p.Nodes[i].Kind]++
	}
	return m
}

// Remap applies an old -> new id mapping produced by a rewrite pass. Nodes
// created by that pass are appended to the arena and referenced through the
// map; ids absent from the map are left alone. This is how lowering replaces a
// node without mutating the original tree.
//
// Contract: Remap only rewrites references *to* a remapped id. A replacement
// node must carry the outgoing links it needs itself — in particular it should
// copy the replaced node's Next, or it will terminate the sibling chain early.
func (p *Package) Remap(m map[int32]int32) {
	fix := func(id *int32) {
		if *id == NoID {
			return
		}
		if to, ok := m[*id]; ok {
			*id = to
		}
	}
	for i := range p.Nodes {
		fix(&p.Nodes[i].First)
		fix(&p.Nodes[i].Next)
	}
	for i := range p.Top {
		fix(&p.Top[i])
	}
	// Annotations are keyed by node id, so a rewrite that replaces an
	// annotated statement must carry its annotations over to the replacement,
	// or platform filtering silently stops applying to it.
	for i := range p.Anns {
		fix(&p.Anns[i].Owner)
		fix(&p.Anns[i].Node)
	}
	sort.SliceStable(p.Anns, func(a, b int) bool { return p.Anns[a].Owner < p.Anns[b].Owner })
	// Embeds are keyed by node id, same contract as Anns.
	for i := range p.Embeds {
		fix(&p.Embeds[i].Owner)
	}
	sort.SliceStable(p.Embeds, func(a, b int) bool { return p.Embeds[a].Owner < p.Embeds[b].Owner })
}

// Dump renders the tree as indented text. Intended for golden tests and for
// debugging a lowering pass; it is not a source formatter.
func (p *Package) Dump() string {
	var sb strings.Builder
	for _, id := range p.Top {
		p.dumpNode(&sb, id, 0)
	}
	return sb.String()
}

func (p *Package) dumpNode(sb *strings.Builder, id int32, depth int) {
	n := p.Node(id)
	if n == nil {
		return
	}
	sb.WriteString(strings.Repeat("  ", depth))
	sb.WriteString(n.Kind.String())
	if s := p.Str(n.S); s != "" {
		sb.WriteString(" s=")
		sb.WriteString(s)
	}
	if s := p.Str(n.S2); s != "" {
		sb.WriteString(" s2=")
		sb.WriteString(s)
	}
	if n.Type != NoID {
		sb.WriteString(" t=")
		sb.WriteString(p.Type(n.Type))
	}
	if n.Flags != 0 {
		fmt.Fprintf(sb, " flags=%#x", n.Flags)
	}
	if n.Val != 0 {
		fmt.Fprintf(sb, " val=%d", n.Val)
	}
	if n.Line != 0 {
		fmt.Fprintf(sb, " @%d:%d", n.Line, n.Col)
	}
	sb.WriteByte('\n')
	// Annotations are not part of the child chain, so render them explicitly;
	// otherwise a lowering pass could drop them without any golden test
	// noticing.
	if a := p.AnnotationsOf(id); a != NoID {
		p.dumpNode(sb, a, depth+1)
	}
	for c := n.First; c != NoID; c = p.Nodes[c].Next {
		p.dumpNode(sb, c, depth+1)
	}
}

// ---- builder ----

// Builder accumulates nodes and interns payload strings. It is not safe for
// concurrent use; build each package on its own Builder.
type Builder struct {
	nodes     []Node
	nodeFiles []int32 // parallel to nodes; interned source-file name id
	strings   []string
	strIdx    map[string]int32
	top       []int32
	anns      []Ann
	annSeen   map[int32]bool // dedup for AddAnn; discarded when Package is built
	embeds    []Embed
	embedSeen map[int32]bool // dedup for AddEmbed; discarded when Package is built
	name      string
	types     map[int32]*ty.Type // structured view of the InternType ids
	// CurFile is the interned string id of the source file that nodes added
	// from now on came from. hirConv.stmt sets it from the statement's
	// SourceFile; synthetic nodes appended while lowering that statement
	// inherit it. NoID means unknown.
	CurFile int32
}

// NewBuilder returns an empty Builder sized for a typical module.
//
// Slot 0 of both the node arena and the string table is reserved so that NoID
// can be 0; see the comment on NoID for why that matters.
func NewBuilder(name string) *Builder {
	b := &Builder{
		nodes:     make([]Node, 1, 1024),
		nodeFiles: make([]int32, 1, 1024),
		strings:   make([]string, 1, 128),
		strIdx:    make(map[string]int32, 256),
		name:      name,
	}
	b.strIdx[""] = NoID
	return b
}

// Intern returns the id of s in the string table, adding it when unseen.
// NoID is returned for "" so that empty payloads stay distinguishable from
// present-but-empty ones.
func (b *Builder) Intern(s string) int32 {
	if id, ok := b.strIdx[s]; ok {
		return id
	}
	id := int32(len(b.strings))
	b.strings = append(b.strings, s)
	b.strIdx[s] = id
	return id
}

// InternType interns a rendered type string into the same table as Intern and
// records its STRUCTURED form (Package.Types) so that a later TypeRef on the
// returned id needs no re-parse. Types share the string table so that Dump and
// Str keep working uniformly.
func (b *Builder) InternType(s string) int32 {
	id := b.Intern(s)
	if b.types == nil {
		b.types = make(map[int32]*ty.Type, 64)
	}
	if _, ok := b.types[id]; !ok {
		b.types[id] = typePool.Parse(s)
	}
	return id
}

// Add appends n, assigns its Id, and returns the new id.
func (b *Builder) Add(n Node) int32 {
	id := int32(len(b.nodes))
	n.Id = id
	b.nodes = append(b.nodes, n)
	b.nodeFiles = append(b.nodeFiles, b.CurFile)
	return id
}

// SetFlag ORs flag into an already-added node. Used by the parser's HIR
// converter to tag a rewrite-sensitive call without rebuilding its subtree.
func (b *Builder) SetFlag(id int32, flag uint32) {
	if id > 0 && int(id) < len(b.nodes) {
		b.nodes[id].Flags |= flag
	}
}

// List ties ids together as a sibling chain and returns the head, dropping
// any NoID entries. Returns NoID for an empty list.
func (b *Builder) List(ids []int32) int32 {
	head := NoID
	var prev int32 = NoID
	for _, id := range ids {
		if id == NoID {
			continue
		}
		if prev == NoID {
			head = id
		} else {
			b.nodes[prev].Next = id
		}
		prev = id
	}
	return head
}

// AppendChild links child as the last child of parent. Used by lowering
// passes that grow a node's operand list after it was created.
func (b *Builder) AppendChild(parent, child int32) {
	if parent == NoID || child == NoID {
		return
	}
	if b.nodes[parent].First == NoID {
		b.nodes[parent].First = child
		return
	}
	last := b.nodes[parent].First
	for b.nodes[last].Next != NoID {
		last = b.nodes[last].Next
	}
	b.nodes[last].Next = child
}

// AddTop records a top-level statement node id.
func (b *Builder) AddTop(id int32) {
	if id != NoID {
		b.top = append(b.top, id)
	}
}

// AddAnn attaches an annotation group to owner. Later calls for the same owner
// are ignored: the parser stores one annotation list per node, so a second
// group would mean the caller lowered the same node twice.
func (b *Builder) AddAnn(owner, node int32) {
	if owner == NoID || node == NoID {
		return
	}
	if b.annSeen == nil {
		b.annSeen = make(map[int32]bool, 16)
	} else if b.annSeen[owner] {
		return
	}
	b.annSeen[owner] = true
	b.anns = append(b.anns, Ann{Owner: owner, Node: node})
}

// AddEmbed attaches compile-time embedded bytes / directory files to owner.
// Later calls for the same owner are ignored, mirroring AddAnn: the parser
// stores one embed group per node.
func (b *Builder) AddEmbed(owner int32, data []byte, files map[string][]byte) {
	if owner == NoID || (len(data) == 0 && len(files) == 0) {
		return
	}
	if b.embedSeen == nil {
		b.embedSeen = make(map[int32]bool, 8)
	} else if b.embedSeen[owner] {
		return
	}
	b.embedSeen[owner] = true
	b.embeds = append(b.embeds, Embed{Owner: owner, Data: data, Files: files})
}

// Package finalises the builder into an immutable Package.
func (b *Builder) Package() *Package {
	sort.SliceStable(b.anns, func(i, j int) bool { return b.anns[i].Owner < b.anns[j].Owner })
	sort.SliceStable(b.embeds, func(i, j int) bool { return b.embeds[i].Owner < b.embeds[j].Owner })
	var types []*ty.Type
	if len(b.types) > 0 {
		types = make([]*ty.Type, len(b.strings))
		for id, t := range b.types {
			types[id] = t
		}
	}
	return &Package{
		Name:      b.name,
		Nodes:     b.nodes,
		NodeFiles: b.nodeFiles,
		Strings:   b.strings,
		Types:     types,
		Top:       b.top,
		Anns:      b.anns,
		Embeds:    b.embeds,
	}
}
