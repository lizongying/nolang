package mir

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/ty"

	"github.com/lizongying/nolang/i18n"
)

// ---------------------------------------------------------------------------
// MIR -> LLVM codegen (v1: core subset + self-contained minimal runtime)
//
// Design goals:
//   - Every MIR value is backed by an LLVM alloca slot, so ownership / drop are
//     trivial: a Drop lowers to `call void @str_free(%str-long loaded-from-slot)`.
//     Exactly-one-drop is guaranteed by the analysis, which eliminates the entire
//     double-free class that plagues the 450KB emitter.
//   - Owned types (str, vec, ...) are passed/returned BY POINTER (sret-like);
//     scalars by value. This mirrors the legacy ABI and sidesteps SSA/phi for
//     owned merges across branches.
//   - A self-contained minimal runtime (%str-long, @malloc/@free, @str_concat,
//     @str_from_const, @digits, @print_*) is emitted into every module, so the
//     output is a complete, linkable LLVM IR text independent of the legacy
//     2.6MB runtime.
//
// Unsupported ops / types return an error so the transpiler can fall back to the
// proven HIR path (strangler-fig).
// ---------------------------------------------------------------------------

type strGlobal struct {
	name string
	n    int
	str  string
}

type codegen struct {
	mod *Module
	// sb is the LLVM-text sink currently being written to. It is a POINTER so
	// emitFunc can redirect it at a per-function scratch builder: a call
	// temporary (`%cargN` / `%cresN`) is only discovered while a later block is
	// being emitted, but it must be moved into the function's ENTRY block
	// afterwards (see hoistEntryAllocas). Everything else writes straight
	// through to the module builder.
	sb   *strings.Builder
	errs []CodegenDiag

	fname    map[FuncID]string // MIR func id -> llvm function name
	labelFor map[BlockID]string
	valSlot  map[ValueID]string // MIR value -> alloca name
	// valSlotLT 記錄槽位**實際分配**的 LLVM 型別。它不一定等於值的 ptype：
	// byte/u8/i8 值會被分配到 1 位元組槽，而 MIR 把整數拉平為 i64。loadVal 必須
	// 以槽位寬度載入再擴展，否則會從 1 位元組槽發出 `load i64`（opaque pointer
	// 下 LLVM 不報錯，靜默讀走相鄰棧垃圾）——option 寫入 `x[i]: { ok -> it = T[b] }`
	// 的 ok 臂即由此取到垃圾索引，crypto/aes 的 SBOX 查表因此越界 SIGSEGV。
	valSlotLT   map[ValueID]string // MIR value -> alloca llvm type
	globalSlots map[ValueID]string // module-global ValueID -> "@name" (preserved across functions)
	globalName  []string           // parallel to mod.Globals: emitted symbol (disambiguated vs functions)
	paramPtr    map[ValueID]string // MIR param value -> incoming llvm param name
	resultParam map[ValueID]bool   // MIR value is an out-param
	// resultParamAlias marks out-params whose valSlot IS the caller's storage
	// (the default writable-borrow ABI). Overwriting such a slot must release
	// the caller's previous value exactly once; see emitMove.
	resultParamAlias map[ValueID]bool
	// borrowTargets holds the caller-side slots this function lends to a
	// callee's writable group at least once. Only these slots are cleared
	// after a drop (see clearDroppedSlot): zeroing every dropped slot changes
	// the value observed by code that (incorrectly but harmlessly) reads a
	// moved-out binding, which regressed unrelated parsers.
	borrowTargets map[ValueID]bool
	strGlobals    map[ValueID]strGlobal
	cf            FuncID
	curFn         *Function // function currently being emitted (for param ownership checks)
	loadSeq       int       // unique suffix for materialized load registers

	// mirSliceCopyEmitted tracks whether @mir_slice_copy has been emitted.
	mirSliceCopyEmitted bool

	// aliasSlots is a per-function entry-block alloca of [K x i8*] holding the
	// SOURCE buffer + lo offset for COPY-path OpSliceOp results. A copy slice
	// owns a fresh malloc buffer, so handing that buffer to a C callee that
	// WRITES into it (read(fd, buf[lo..], n)) loses the write; OutDataArg
	// marshalling loads the aliased base from this slot instead.
	//
	// A MEMORY slot (not a raw SSA register) is load-bearing: a slice created
	// in one arm and read after the merge still resolves correctly, and the
	// verifier never sees a value that fails to dominate the call. Slots start
	// null => fall back to the ordinary data pointer; VIEW results stay null
	// because their data field already aliases the source (double offset).
	// The index covers every OpSliceOp dst and every OpMove src/dst in the
	// function; OpMove propagates the pointer, anything else redefining a slot
	// clears it. Rebuilt per function.
	aliasSlotsPtr string
	aliasSlotIdx  map[ValueID]int

	// externals discovered during emission: a CLibCall may reach a C symbol
	// that the prelude does not know about, so declarations are accumulated
	// here and appended to the module once every function has been emitted
	// (LLVM module order is irrelevant, forward references are legal).
	extDecls     map[string]bool
	extDeclOrder []string
	extraGlobals []string
	strConsts    map[string]string // dedupe string-constant globals by content
	// errMsgGlobals tracks which synthetic-err message globals have already been
	// emitted (the codegen-side division/overflow errors build a real err.err,
	// whose message is a compile-time string constant).
	errMsgGlobals map[string]bool

	// extraFuncs / extraFuncsBody hold helper functions that emission discovers
	// while lowering a function body but that must NOT be spliced into it.
	// Phase 1's lazy-pointee accessors (`@__nolang_get_<T>`) need their own
	// basic blocks, and codegen cannot open new blocks inside a function body
	// (blocks come from iterating f.Blocks) — so the body is buffered here and
	// flushed once every function has been emitted. extraFuncs is the
	// already-emitted set, so a helper is written exactly once.
	extraFuncs     map[string]bool
	extraFuncsBody strings.Builder

	// sanIdx maps a sanitized LLVM struct name (`json_json_pool`) back to its
	// StructFields key (`json.json-pool`), built lazily by sanitizedStructKey.
	//
	// WHY IT IS NEEDED: sanitize() maps EVERY non-alphanumeric rune to '_', so
	// both '.' and '-' collapse and the mapping is many-to-one. unsanitize()
	// only tries the dotted form, so any key containing '-' (e.g.
	// `json.json-pool`) is unreachable that way. computeTypeSize then reports
	// the type as unsizable, which silently disables shouldUseMemcpy for it.
	// Ambiguous collisions are omitted (see sanitizedStructKey), so lookups stay
	// deterministic and never more aggressive than before.
	sanIdx map[string]string

	// async task runtime: per-callee wrapper define blocks (callee raw name ->
	// wrapper LLVM name) and a monotonic sequence counter for fresh names.
	asyncWrappers    map[string]string
	asyncWrapperSeq  int
	threadWrappers   map[string]string
	threadWrapperSeq int
	cabiThunks       map[cabiCallbackThunkKey]string
	cabiThunkSeq     int

	// usesJoinSet is set by scanJoinSetUse before emitAsyncScheduler. It gates
	// the join-set globals + functions (4 BSS globals incl. a 128 KiB table,
	// plus 5 defines). A program without an `awy` control-flow-arm `co` never
	// calls __join-*, so emitting them is pure dead weight: ~160 lines of IR
	// and a 128 KiB BSS allocation on EVERY build. The core scheduler runtime
	// is left unconditional — only the join-set leaf is gated.
	usesJoinSet bool
	// usesThreads is set before emitAsyncScheduler when any function contains
	// OpThreadRun. It switches the emitted runtime to the thread-safe variant:
	// TLS current-task / deadline / join-set, atomic RC, and mutex-protected
	// ready queue and channels. Programs without `th` are byte-identical to
	// before.
	usesThreads bool
	// needsActiveThreads gates @nolang_active_threads and @sched_yield: needed
	// by `th` as well as by the sync bridge for `ch.send(v)`.
	needsActiveThreads bool

	// coroFrameReg is the register holding the current coroutine's frame
	// pointer (`%cs`, a %frame.N*). It is defined once in the function's
	// dispatch block, which dominates every other block, so the park
	// terminators and the __state loads can all read it. Empty outside a
	// coroutine body.
	coroFrameReg string
	coroStateReg string
	coroTaskReg  string
	// coroInit buffers the frame's zero-initialisation stores. They may only
	// run on the state-0 path — re-running them on every resume would clobber
	// exactly the values the park saved — so they are collected here and
	// emitted into the dedicated cs.init block instead of the dispatch block.
	coroInit strings.Builder
	// coroFrameDecls accumulates the `%frame.N = type { ... }` lines, which are
	// spliced into the finished module just before the first function body
	// (same treatment as injectMissingOptionTypeDecls, and for the same reason:
	// the prelude is written before the coroutine plan is consulted).
	coroFrameDecls []string
	coroFrameDone  map[FuncID]bool

	// awaitConsumedMsgEmitted gates the one-shot emission of the diagnostic
	// string constant used by emitAsyncAwait's consumed-handle guard. The
	// constant is only added to a module that actually awaits twice, so no
	// correct program's IR is perturbed by it.
	awaitConsumedMsgEmitted bool

	// divZeroMsgEmitted gates the one-shot emission of the diagnostic string
	// constant used by divZeroReport (the plain-int integer division-by-zero
	// guard). Same lazy rule: only a module that divides on the plain-int path
	// gets the constant.
	divZeroMsgEmitted bool

	// optPrintHelper maps an option PAYLOAD LLVM type to the dedicated print
	// helper function name (e.g. @print_option_str) that performs the nil-tag
	// check and prints "nil" or the payload inside its OWN function body.
	// Routed through from emitCall's print special-case so that no new basic
	// blocks are emitted mid-function (which breaks LLVM verification).
	optPrintHelper map[string]string

	// optPrintHelperBool is optPrintHelper for `?bool`: same struct as `?i64`,
	// different rendering ("true"/"false" instead of "1"/"0").
	optPrintHelperBool map[string]string

	// optBoxRebox maps an option's PAYLOAD LLVM type to its re-box helper
	// `@__nolang_opt_rebox_<key>`, which gives a freshly copied option its own
	// heap block. Keyed by payload type because the option type IS a function of
	// it (`?i32` and `?i64` both lower their payload to i64 and therefore ARE
	// the same `%option_i64`).
	optBoxRebox map[string]string

	// optPayloadInlineLimit is the per-module `option-payload-inline-threshold`: bytes of PAYLOAD
	// only (the 8-byte tag area is not counted). Default 256.
	// optLayouts is keyed by the payload LLVM type and optByLLVM by the emitted
	// `%option_<key>` name; see layout.go.
	optPayloadInlineLimit int64
	optLayouts            map[string]*OptionLayout
	optByLLVM             map[string]*OptionLayout

	// optBoxZero maps a BOXED option payload LLVM type to a private zero-filled
	// global of that type, `@__nolang_opt_zero_<key>`. It is what
	// optPayloadAddr returns for a non-ok tag — see there for why pointing at
	// the slot instead is not an option.
	optBoxZero map[string]string

	// defInst maps a MIR value to the instruction that defined it (by InstID),
	// so emitCallBody can detect when a method-call receiver is the result of an
	// OpGetField. In that case the callee receives the struct field's GEP
	// address directly (so mutations propagate back to the struct), instead of
	// a pointer to a temporary alloca slot (which silently discards writes).
	// This is the `m.rows.push(x)` case: without it, push modifies a copy of
	// m.rows and the struct field stays unchanged.
	//
	// An entry is RETRACTED (deleted) as soon as the value is defined a second
	// time: the projection describes where the FIRST definition's storage
	// lives, and a rebinding moves the value back into its own slot. See
	// defCount and the recording loop in emitFunc.
	defInst map[ValueID]InstID

	// defCount counts how many instructions DEFINE each value (see
	// definedValue: both `Dst` and OpMove's EmitMoveInto encoding). 1 means
	// defInst's projection is still sound; >1 means the value was rebound and
	// defInst must hold no entry for it.
	defCount map[ValueID]int
}

// ptype returns the LLVM type string for a MIR value and whether it is owned.
// elemToStrMethod maps an LLVM element type (as produced by loadVal for the
// argument of `number.i64-to-str` / `i64-to-str`) to the nolang `.to-str`
// method that should format it. Returns "" when the native i64_to_str handles
// the type (i64) or when no dedicated method exists (str/i1). The target
// methods are std methods enqueued by hir2mir for the generic container
// to-str templates, so they are guaranteed to be present in the module.
func (c *codegen) elemToStrMethod(lt string) string {
	base := strings.TrimPrefix(lt, "%")
	switch base {
	case "i64", "str", "i1":
		return ""
	case "double":
		return "f64.to-str"
	case "float":
		return "f32.to-str"
	case "txt":
		return "txt.to-str"
	}
	if strings.HasPrefix(base, "i") || strings.HasPrefix(base, "u") ||
		base == "byte" || base == "char" {
		return base + ".to-str"
	}
	return ""
}

func (c *codegen) ptype(v ValueID) (llvm string, owned bool) {
	return c.ptypeIn(c.cf, v)
}

// ptypeIn is ptype resolved against an EXPLICIT function (see localTypeOfIn for
// why the callee's params must never be looked up through c.cf).
func (c *codegen) ptypeIn(fid FuncID, v ValueID) (llvm string, owned bool) {
	if t := c.localTypeOfIn(fid, v); t != NoType {
		if ty := c.mod.Type(t); ty != nil {
			return c.llvmTypeOf(ty), ty.Owned
		}
	}
	return "i64", false
}

// CodegenDiag is a source-located backend diagnostic. Unlike the old
// `[]string` of internal MIR messages, it keeps the file/line/col carried by
// HIR->MIR lowering so build/CLI can render the same shape as checker errors.
type CodegenDiag struct {
	File    string
	Line    int32
	Col     int32
	Message string
	ID      string
}

// Trace IDs for backend diagnostics, split by class the same way checker
// diagnostics carry per-rule IDs. Stable IDs let CI/LSP separate user-fixable
// source errors from compiler-invariant violations.
const (
	codegenTraceID    = "m1rcg000" // internal invariant / uncategorised
	codegenArgTraceID = "m1rcg001" // user-fixable argument / receiver / result type mismatch
	codegenOpTraceID  = "m1rcg002" // user-fixable unsupported op or construct
)

func (d CodegenDiag) Error() string {
	ref := d.ID
	if ref == "" {
		ref = codegenTraceID
	}
	var b strings.Builder
	if d.File != "" || d.Line > 0 {
		fmt.Fprintf(&b, "%s:%d:%d: ", d.File, d.Line, d.Col)
	}
	b.WriteString(d.Message)
	b.WriteString(" [")
	b.WriteString(ref)
	b.WriteString("]")
	return b.String()
}

// CodegenDiagnostics aggregates every diagnostic found during emission so
// one build reports all independent bad instructions instead of only the
// first one that returned an error.
type CodegenDiagnostics []CodegenDiag

func (ds CodegenDiagnostics) Error() string {
	parts := make([]string, 0, len(ds))
	for _, d := range ds {
		parts = append(parts, d.Error())
	}
	return strings.Join(parts, "; ")
}

// The two sentinels make the control-flow intent of a failure site explicit.
// Both mean "a diagnostic was already recorded": EmitLLVM must not append the
// returned error again (that would duplicate it, and without a source span).
//   - errCodegenDeferred: skip the bad instruction and keep scanning, so one
//     build reports every independent error (aggregation mode).
//   - errCodegenAbort: stop emitting this function (short-circuit mode) because
//     continuing could emit illegal IR; the diagnostic is still source-located.
var (
	errCodegenDeferred = errors.New("codegen diagnostic recorded (deferred)")
	errCodegenAbort    = errors.New("codegen aborted after diagnostic")
)

// branchWeightsOff disables the `!prof branch_weights` attached to the bounds /
// overflow guards (see the !4 / !5 metadata). Set NOLANG_NO_BRANCH_WEIGHTS=1 to
// get the pre-2026-12-07 layout back — that is the A/B switch this change was
// measured with (same binary, same std, only the metadata differs).
var branchWeightsOff = os.Getenv("NOLANG_NO_BRANCH_WEIGHTS") != ""

// coldProf returns the `, !prof !4` suffix for a `br i1 %hot, label %hot,
// label %cold` — i.e. the COLD target is operand 1. `!4` is the 2000:1
// hot-first weight declared in the module metadata; see the !4 / !5 comment
// there and `coldProfFirst` for the reversed operand order.
func (c *codegen) coldProf(enabled bool) string {
	if !enabled {
		return ""
	}
	return ", !prof !4"
}

// coldProfFirst is coldProf for a `br i1 %cond, label %cold, label %hot` — the
// error/overflow guards, where the cold target is operand 0 and `!5` (1:2000)
// applies.
func (c *codegen) coldProfFirst(enabled bool) string {
	if !enabled {
		return ""
	}
	return ", !prof !5"
}

// diag is the single recording primitive. inst may be nil for failures with
// no IR instruction (module-level checks); otherwise the diagnostic inherits
// the instruction's file/line/col established by HIR->MIR lowering.
func (c *codegen) diag(inst *Inst, id, format string, args ...interface{}) {
	d := CodegenDiag{Message: fmt.Sprintf(format, args...), ID: id}
	if inst != nil {
		d.Line, d.Col = inst.Line, inst.Col
		d.File = c.mod.SourceFile(inst.FileID)
	}
	c.errs = append(c.errs, d)
}

// failAbort records a source-located diagnostic and returns the abort sentinel.
// Use it where emitting further instructions would produce illegal IR.
func (c *codegen) failAbort(inst *Inst, id, format string, args ...interface{}) error {
	c.diag(inst, id, format, args...)
	return errCodegenAbort
}

// failDeferred records a source-located diagnostic and returns the deferred
// sentinel. Enclosing emitBlock/emitFunc loops recognise it and continue, so
// independent errors are all reported in one build.
func (c *codegen) failDeferred(inst *Inst, id, format string, args ...interface{}) error {
	c.diag(inst, id, format, args...)
	return errCodegenDeferred
}

// diagnosticFromRawError adapts the few remaining codegen paths that still
// return an i18n error directly (internal-invariant checks without an IR
// instruction). Reuse the error's own ID instead of stamping a second one on
// top — otherwise the CLI renders "message [j8e31b1f] [m1rcg000]".
func diagnosticFromRawError(err error) CodegenDiag {
	d := CodegenDiag{Message: err.Error(), ID: codegenTraceID}
	if id := i18n.IDOf(err); id != "" {
		d.ID = id
		// i18n.Error.Error() appends " [id]" itself; CodegenDiag.Error() adds
		// one too, so strip the embedded copy to keep exactly one suffix.
		suffix := " [" + id + "]"
		d.Message = strings.TrimSuffix(d.Message, suffix)
	}
	return d
}

// optionElemKind returns the nolang element Kind of an option-typed value (the
// Kind of T for a ?T), or KindUnknown if the value isn't a (flat) option or the
// element type is unavailable. Used at print time to route a flat `%option` to a
// type-aware printer — e.g. `?bool` must print "true"/"false", not the i64
// payload "1"/"0" that the generic @print_option would emit. The LLVM `%option`
// type is the same for every scalar option (?i64, ?bool, ?u8, ...) so the element
// Kind can only be recovered from the nolang type table.
func (c *codegen) optionElemKind(v ValueID) TypeKind {
	var tid TypeID
	if c.cf != NoFunc {
		if f := c.mod.Func(c.cf); f != nil {
			if t, ok := f.LocalTypes[v]; ok {
				tid = t
			}
		}
	}
	if tid == NoType {
		if val := c.mod.Value(v); val != nil {
			tid = val.Type
		}
	}
	if tid == NoType {
		return KindUnknown
	}
	ty := c.mod.Type(tid)
	if ty == nil || ty.Kind != KindOption {
		return KindUnknown
	}
	if ty.Elem == NoType {
		return KindUnknown
	}
	et := c.mod.Type(ty.Elem)
	if et == nil {
		return KindUnknown
	}
	return et.Kind
}

func supportedLLVM(lt string) bool {
	switch lt {
	case "i64", "i32", "double", "float", "i1", "void", "%str-long", "i8", "%txt", "%vec", "i128":
		return true
	}
	// Fixed arrays of supported element types are emitted as [N x elem]; the
	// element type check is enforced at index/store emission time (owned-element
	// arrays fall back to the legacy path there).
	if len(lt) > 0 && lt[0] == '[' {
		return true
	}
	// Named struct types (user structs and std structs such as fs.file,
	// err.error) are laid out by emitStructTypes and supported by OpGetField/
	// OpSetField. %vec and %option are now first-class: their by-value codegen
	// (alloca/load/store/arith/field) is handled generically via ptype, and their
	// drops are implemented in emitDrop (vec_free / option element free).
	//
	// 判据是 `len > 1`（`%` + 至少一个名字字符），不是 `len > 2`：LLVM 具名类型的
	// 拼写是 `%` + 名字，**单字符**用户类型名（`struct p` → `%p`，长度正好 2）也是
	// 合法具名类型。旧的 `len > 2` 把每一个单字符类型名都拒了，症状有两种拼写：
	//   - 参数位 → `unsupported param type %p in func f`
	//   - 结果位 / 调用返回值 → `unsupported value type %p in func main`
	// 后者的报错文本里 `unsupported value type %s in func %s` 的第一个 %s 会被类型名
	// `%s` 自己替换，看起来像"格式串没填参数"。
	//
	// 🔴 这一行**不能单独改**：单字符名字在签名里还会被 parser 的
	// detectImplicitGeneric 记成隐式泛型参数，函数因此变成泛型模板；结果位的
	// 类型参数没有实参可推断 ⇒ 永不具现化 ⇒ runMonomorphizationLoop 把它整条删掉，
	// 调用点报 `unknown callee <f>`（换个更难查的错法）。消歧规则落在 build 侧
	// （见 build/implicit_generics.go 的 dropShadowedImplicitGenerics：已宣告型别优先），
	// 两处必须同时在场。单字符 struct 名当作**字段类型**时还有第三处同类判定
	// （sliceTemplateVarName 会把 `one p` 当成型别变数，把整个 struct 当切片模板删掉），
	// 由同一个 declared 集合兜住。
	if len(lt) > 1 && lt[0] == '%' {
		return true
	}
	return false
}

// isScalarLLVM reports whether an LLVM type is a non-pointer scalar (i64, i32,
// i1, double, i8). Such parameters are passed BY VALUE in the MIR call ABI; every
// other type (aggregate / pointer / struct) is passed BY POINTER.
func isScalarLLVM(lt string) bool {
	switch lt {
	case "i64", "i32", "i1", "double", "float", "i8":
		return true
	}
	return false
}

// isAggregateLLVM reports whether an LLVM type is an aggregate — a named struct
// / %vec / %option / %txt (`%`-prefixed), a fixed array (`[N x T]`), or an
// anonymous struct (`{...}`). Used to tell "a value of the wrong KIND" (a real
// type error) apart from "a scalar of a different width" (which coerceInt can
// legitimately convert).
func isAggregateLLVM(lt string) bool {
	if lt == "" {
		return false
	}
	return strings.HasPrefix(lt, "%") || strings.HasPrefix(lt, "[") || strings.HasPrefix(lt, "{")
}

// byPointerLLVM reports whether a parameter / argument of LLVM type lt must be
// passed BY POINTER in the function signature rather than by value. Scalars and
// already-pointer types are passed by value; every aggregate (fixed array
// `[N x T]`, struct / %vec / %option / named struct) is passed by pointer so the
// MIR body — which GEPs c.valSlot / c.paramPtr as a pointer for indexing and
// field access — always sees a legal pointer. Owned values are already passed by
// pointer (the caller owns the buffer); this extends that to non-owned aggregates.
//
// Without this, a non-owned fixed-array receiver (e.g. `[3 x i64] %p0`) is
// declared by value while the body emits `getelementptr [3 x i64], [3 x i64]*
// %p0`, and opt rejects it ("%p0 defined with type '[3 x i64]' but expected
// 'ptr'"). See tests/arr-more.no (renamed from arr-test.no).
func byPointerLLVM(lt string, owned bool) bool {
	if owned {
		return true
	}
	if strings.HasSuffix(lt, "*") {
		return false // already a pointer; pass by value
	}
	if strings.HasPrefix(lt, "[") {
		return true // fixed array aggregate
	}
	if strings.HasPrefix(lt, "%") {
		return true // struct / %vec / %option / named struct aggregate
	}
	return false
}

// isViewValue reports whether v is a VIEW (`&T` / `?&T`) — a non-owning
// borrow. Used to gate the view-specific codegen paths so no other receiver
// shape can fall into them by accident.
func (c *codegen) isViewValue(v ValueID) bool {
	raw := ""
	if f := c.mod.Func(c.cf); f != nil {
		if t, ok := f.LocalTypes[v]; ok {
			if ty := c.mod.Type(t); ty != nil {
				raw = ty.Raw
			}
		}
	}
	if raw == "" {
		if val := c.mod.Value(v); val != nil {
			if ty := c.mod.Type(val.Type); ty != nil {
				raw = ty.Raw
			}
		}
	}
	raw = ty.StripOptionRaw(raw)
	return ty.IsViewRaw(raw)
}

func sizeOfArray(t *Type) int64 {
	if len(t.Sizes) > 0 {
		return t.Sizes[0]
	}
	return 0
}

// isFuncParam reports whether v is an input/result parameter of f. Parameters are
// borrowed by the callee (the caller retains ownership and drops them), so a move
// OUT of a parameter cannot transfer heap ownership — it must clone.
func isFuncParam(f *Function, v ValueID) bool {
	for _, p := range f.Params {
		if p == v {
			return true
		}
	}
	return false
}

// isSymChar reports whether c can appear in a sanitize()d LLVM symbol name.
func isSymChar(c byte) bool {
	return c == '_' || c == '.' || c == '$' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// definedSymbols returns every LLVM symbol a module fragment DEFINES: the name
// of each `define ... @name(...)` function and of each `@name = ...` global.
// `declare` lines are not definitions and are skipped. EmitLLVM uses this to
// reserve the prelude's runtime helper names before naming user functions, so a
// user function that sanitizes onto a helper (e.g. `str-eq` -> `str_eq`) is
// suffixed instead of emitting a second definition that opt rejects.
func definedSymbols(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		var at int
		isGlobal := false
		switch {
		case strings.HasPrefix(trimmed, "define"):
			at = strings.IndexByte(trimmed, '@')
			if at < 0 {
				continue
			}
			at++ // first char of the name
		case strings.HasPrefix(trimmed, "@"):
			at, isGlobal = 1, true
		default:
			continue
		}
		end := at
		for end < len(trimmed) && isSymChar(trimmed[end]) {
			end++
		}
		if end == at {
			continue
		}
		if isGlobal {
			// Only `@name = ...` defines a symbol; anything else is not a def.
			if !strings.HasPrefix(strings.TrimSpace(trimmed[end:]), "=") {
				continue
			}
		}
		out = append(out, trimmed[at:end])
	}
	return out
}

// EmitLLVM lowers the analyzed MIR module into a complete, linkable LLVM IR
// string. It returns an error if any construct is outside the v1 subset, so the
// caller can fall back to the legacy codegen.
//
// Panic safety: the v1 codegen still has gaps (field access / array / vec /
// option paths can hit a nil dereference on constructs outside the supported
// subset). Any such panic is recovered and converted into an error so the
// caller's strangler-fig fallback (NOLANG_MIR=2) always triggers — MIR can
// never crash the compiler; it only ever gracefully degrades to the legacy
// path.
// EmitLLVM is the compatibility entry point: callers that only want a string
// error keep working, but the error is now an aggregate of source-located
// CodegenDiag entries instead of one internal MIR message.
func (m *Module) EmitLLVM() (string, error) {
	out, diags := m.emitLLVM()
	if len(diags) > 0 {
		return "", CodegenDiagnostics(diags)
	}
	return out, nil
}

// EmitLLVMDiagnostics exposes the same emission pass with structured
// diagnostics, so build can turn them into checker-compatible lints and the
// CLI can print file:line:col like it does for checker errors.
func (m *Module) EmitLLVMDiagnostics() (string, []CodegenDiag) {
	return m.emitLLVM()
}

func (m *Module) emitLLVM() (out string, diags []CodegenDiag) {
	defer func() {
		if r := recover(); r != nil {
			out = ""
			diags = append(diags, CodegenDiag{
				Message: fmt.Sprintf("MIR->LLVM panicked (recovered): %v", r),
				ID:      codegenTraceID,
			})
		}
	}()
	c := &codegen{
		mod:                m,
		sb:                 &strings.Builder{},
		fname:              map[FuncID]string{},
		labelFor:           map[BlockID]string{},
		valSlot:            map[ValueID]string{},
		paramPtr:           map[ValueID]string{},
		resultParam:        map[ValueID]bool{},
		resultParamAlias:   map[ValueID]bool{},
		borrowTargets:      map[ValueID]bool{},
		strGlobals:         map[ValueID]strGlobal{},
		extDecls:           map[string]bool{},
		aliasSlotIdx:       map[ValueID]int{},
		optPrintHelper:     map[string]string{},
		optPrintHelperBool: map[string]string{},
		optBoxRebox:        map[string]string{},
		optBoxZero:         map[string]string{},
		defInst:            map[ValueID]InstID{},
		defCount:           map[ValueID]int{},
		extraFuncs:         map[string]bool{},
		errMsgGlobals:      map[string]bool{},
		coroFrameDone:      map[FuncID]bool{},
	}
	// Sanitize LLVM symbol names, disambiguating collisions. Nolang method
	// names embed their receiver type (e.g. `[]t.len`, `vec.reverse`,
	// `fs.file.close`); `[` `]` `<` `>` `*` are reserved tokens in LLVM IR, so a
	// raw `define void @[]t.len` is rejected by opt ("expected value token").
	// sanitize() maps every non-[a-zA-Z0-9_] char to `_`, yielding a legal
	// symbol. The SAME sanitized name is used at every call site (c.fname[cid])
	// and in FuncByName lookups, so definitions and references stay consistent.
	//
	// Two DISTINCT Nolang functions can sanitize to the SAME symbol — the
	// classic case is the method `i64.to_str` (HIR name `i64.to_str`) and the
	// free helper `i64_to_str` (HIR name `i64_to_str`): both become `i64_to_str`.
	// Emitting two `define @i64_to_str` is rejected by opt ("redefinition of
	// '@i64_to_str'"). When a sanitized name is already taken we suffix it with a
	// numeric index. Crucially, FuncByName is keyed by the RAW HIR name (which
	// still distinguishes `i64.to_str` from `i64_to_str`), so each call resolves
	// to the correct FuncID; c.fname[that FuncID] then yields the (suffixed,
	// unique) symbol used by both the definition and the call site. The call
	// graph is therefore preserved and no two definitions collide.
	//
	// The PRELUDE's own symbols must be reserved too. emitPrelude() defines the
	// runtime helpers (`str_eq`, `str_free`, `str_clone`, `str_from_const`, ...)
	// and is emitted before every user function, so a user function that
	// sanitizes to one of those names produced a SECOND `define @str_eq` and opt
	// rejected the module with "invalid redefinition of function 'str_eq'".
	// nogit hits this exactly: src/util.no declares a top-level `str-eq`, which
	// sanitizes to `str_eq`. Emit the prelude first, harvest every symbol it
	// defines, and seed usedFname with them so the loop below suffixes the user
	// function instead. collectStrings/initOptionSlot do not consult c.fname, and
	// emitPrelude needs initOptionSlot's optSlotLT/optSlotBytes, so hoisting them
	// ahead of the prelude is safe.
	// emitPrelude needs usesThreads to size %task (owner_sched field) and to
	// declare %sched, so scan before the prelude rather than after it.
	c.usesThreads = m.scanThreadUse()
	c.needsActiveThreads = c.usesThreads || m.scanChanAsyncSendUse()
	c.collectStrings()
	c.collectOptionLayouts()
	usedFname := map[string]bool{}
	preludeStart := c.sb.Len()
	c.emitPrelude()
	preludeEnd := c.sb.Len()
	for _, sym := range definedSymbols(c.sb.String()[preludeStart:]) {
		usedFname[sym] = true
	}
	// Declarations/globals that emitPrelude buffered (c.decl/c.global) are
	// flushed later, so harvest them out of extraGlobals as well.
	for _, g := range c.extraGlobals {
		for _, sym := range definedSymbols(g) {
			usedFname[sym] = true
		}
	}
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.ID == NoFunc {
			continue
		}
		// user `main` collides with the C entry `i32 @main`; rename it.
		var base string
		if f.Name == "main" {
			base = "_nolang_main"
		} else {
			base = sanitize(f.Name)
		}
		name := base
		if usedFname[name] {
			k := 1
			for usedFname[fmt.Sprintf("%s_%d", base, k)] {
				k++
			}
			name = fmt.Sprintf("%s_%d", base, k)
		}
		usedFname[name] = true
		c.fname[f.ID] = name
	}
	// LLVM functions and globals share ONE symbol namespace, and emitGlobals
	// emits each module global as `@<name>` — so a global whose name equals a
	// function's (already reserved above) yields `@s = global ...` beside
	// `define ... @s(...)` and opt rejects the whole module with "redefinition
	// of function '@s'". tests/std-hash.no is exactly that shape: a top-level
	// variable `s` (the "quick brown fox" input) and the std blake2 `s`
	// function. Disambiguate the GLOBAL here (the function keeps its name, so
	// externs still match their C symbol) and record the chosen symbol so both
	// the definition in emitGlobals and every reference (globalSlots/valSlot)
	// agree on it. This mirrors the function-name reservation just above.
	// Keyed by INDEX, not by g.Init: hir2mir appends backing globals (e.g. the
	// `.gstr.<name>` byte array behind a top-level string) with Init left at
	// zero, so every one of them would share the key 0 and collapse onto a
	// single name.
	c.globalName = make([]string, len(m.Globals))
	for i := range m.Globals {
		nm := m.Globals[i].Name
		if usedFname[nm] {
			k := 1
			for usedFname[fmt.Sprintf("%s_%d", nm, k)] {
				k++
			}
			nm = fmt.Sprintf("%s_%d", nm, k)
		}
		usedFname[nm] = true
		c.globalName[i] = nm
	}
	if err := c.verifyCStructLayouts(); err != nil {
		return "", []CodegenDiag{{Message: err.Error(), ID: codegenOpTraceID}}
	}
	c.emitStructTypes()
	c.emitGlobals()
	// Async cooperative scheduler runtime (globals + nolang_async_* functions).
	// Buffered into extraGlobals so it is emitted after every function body;
	// forward references to these functions from OpRun/OpAwait caller code are
	// legal in LLVM. The %task type itself is declared in the prelude so it is
	// visible to the function bodies that reference %task*.
	c.asyncWrappers = map[string]string{}
	c.threadWrappers = map[string]string{}
	c.cabiThunks = map[cabiCallbackThunkKey]string{}
	c.usesJoinSet = m.scanJoinSetUse()
	c.usesThreads = m.scanThreadUse()
	c.emitAsyncScheduler()
	// Channel runtime (`chan[T]`): control block + new/send/recv/close/free.
	// Also buffered into extraGlobals; %chancb is declared there.
	c.emitChanRuntime()
	c.emitThreadRuntime()
	// Module globals resolve to their @name (a pointer); register the slot so
	// any instruction referencing the global value emits `@name` directly.
	c.globalSlots = map[ValueID]string{}
	for i, g := range m.Globals {
		nm := ""
		if i < len(c.globalName) {
			nm = c.globalName[i]
		}
		if nm == "" {
			nm = g.Name
		}
		c.globalSlots[g.Init] = "@" + nm
		c.valSlot[g.Init] = "@" + nm
	}
	for i := range m.Funcs {
		f := &m.Funcs[i]
		if f.ID == NoFunc || f.IsExtern {
			continue
		}
		if err := c.emitFunc(f); err != nil {
			if errors.Is(err, errCodegenDeferred) {
				// The function's bad instructions were recorded; emit the
				// remaining functions so one build reports every independent
				// source error.
				continue
			}
			// errCodegenAbort means a failAbort site already recorded a
			// source-located diagnostic; appending err.Error() would duplicate
			// it without a span. Keep a fallback for a raw error from a path
			// that did not go through diag, so nothing is silently lost.
			if len(c.errs) == 0 {
				c.errs = append(c.errs, diagnosticFromRawError(err))
			}
			return "", c.errs
		}
	}
	// Stable C ABI wrappers for #{cabi} exports. Buffered into extraFuncsBody
	// and flushed with the other helper functions at the end of the module.
	if err := c.emitCABIWrappers(usedFname); err != nil {
		c.errs = append(c.errs, diagnosticFromRawError(err))
		return "", c.errs
	}
	// The argc/argv globals belong to the module, not to the C entry: emit them
	// unconditionally. Only a `no build --shared` module (m.NoMainEntry) omits
	// `define i32 @main`, since a dynamic library must not export a process
	// entry symbol that could interpose on the host executable's own main.
	c.emitEntryGlobals()
	if !m.NoMainEntry {
		if mid := findMainFunc(m); mid != NoFunc {
			if _, ok := c.fname[mid]; ok {
				c.emitEntry(m.Func(mid))
			}
		}
	}
	// Module-level trailing section: globals and external declarations that
	// emission discovered along the way (MIR has no separate "declare" pass).
	// Helper bodies come first: a later function may call them, and while LLVM
	// allows forward references, keeping definitions ahead of the globals that
	// sometimes reference them reads better in a dump.
	if c.extraFuncsBody.Len() > 0 {
		c.sb.WriteString(c.extraFuncsBody.String())
	}
	for _, g := range c.extraGlobals {
		c.sb.WriteString(g + "\n")
	}
	for _, d := range c.extDeclOrder {
		c.sb.WriteString(d + "\n")
	}
	// Marker: this module was produced by the MIR backend. The build pipeline
	// detects it (see build.builder.go's llc invocation) to select MIR-specific
	// codegen flags — notably --fp-contract=off, because MIR's IR shape lets
	// llc fuse `fmul`+`fadd` into an FMA where the legacy IR does not, which
	// shifts float results by 1 ulp relative to legacy (test-tmp-nbody-debug).
	c.sb.WriteString("!nolang.mir.backend = !{!0}\n!0 = !{i32 1}\n" +
		// Scoped-alias domain for the %vec HEADER (fields 0/1/2). Header
		// accesses carry `!alias.scope !1`; element-buffer accesses carry
		// `!noalias !1`. The two never overlap (data points at a separate
		// malloc'd block, a borrowed view, or an @.embed global), so telling
		// LLVM this is sound — and it is what lets LICM hoist `len` out of a
		// loop that stores elements but never grows the vector.
		"!1 = !{!\"nolang.root\"}\n" +
		"!2 = !{!\"nolang.vec.hdr\", !1}\n" +
		"!3 = !{!2}\n" +
		// Branch weights for the bounds / overflow guards. A guard's failure
		// edge is taken ~never, but LLVM has no way to know: without weights
		// BranchProbabilityInfo answers 50/50, so MachineBlockPlacement keeps
		// the blocks in creation order — and since every guard creates its
		// cold "build the error value" block right after the hot one, the hot
		// path ends up jumping OVER each cold block. Measured on a 2000-element
		// bubble probe: inner_swap was 10.4 KB of machine code (62% of the
		// binary's whole __text) laid out as hot/cold/hot/cold, and the loop
		// body was one unconditional branch per guard plus two per iteration
		// for the `j+1` overflow check. Declaring the guard edges cold lets
		// LLVM lay the cold blocks out of line, which removes those jumps.
		// 2000:1 is the ratio LLVM's own `likely`/`unlikely` builtins use.
		"!4 = !{!\"branch_weights\", i32 2000, i32 1}\n" +
		// Same weights, reversed: the overflow guard branches TO the error
		// block on the first edge (`br i1 %errCond, label %arerr, label %arok`),
		// so the cold target is operand 0.
		"!5 = !{!\"branch_weights\", i32 1, i32 2000}\n")
	if len(c.errs) > 0 {
		return "", c.errs
	}
	ir := c.sb.String()
	// A `?T` layout registered after emitPrelude (std module loading /
	// emitStructTypes' print-helper loop can intern new option types) has no
	// `%option_<key> = type { ... }` line. LLVM then treats the by-value
	// argument as an opaque struct and rejects the function header. Repair the
	// finished text by inserting the missing declarations at the end of the
	// prelude, before the first use. See injectMissingOptionTypeDecls.
	ir = injectMissingOptionTypeDecls(ir, preludeEnd, c.sortedOptionLayouts())
	// Coroutine frame types. They are named structs that can only be built while
	// a coroutine's body is being emitted (their fields are the LLVM types of
	// that function's frame slots), but LLVM's parser validates a
	// `getelementptr %frame.N, ...` only once the type is defined, so the
	// declarations are spliced in at the same prelude boundary as the option
	// ones — before the first function that uses them.
	if len(c.coroFrameDecls) > 0 && preludeEnd >= 0 && preludeEnd <= len(ir) {
		ir = ir[:preludeEnd] + strings.Join(c.coroFrameDecls, "") + ir[preludeEnd:]
	}
	// Behind the optimiser switch, so a default build emits byte-identical IR.
	// This has to run on the FINISHED text: the prelude is written before any
	// of the functions that reference it, and the trailing helper/global/declare
	// sections are written after them, so neither the prelude nor the user code
	// knows the whole reference set on its own.
	if MIROptLevel() >= OptCFG {
		var removed int
		ir, removed = optPrunePrelude(ir, preludeStart, preludeEnd)
		if os.Getenv("NOLANG_MIR_OPT_STATS") != "" && removed > 0 {
			fmt.Fprintf(os.Stderr, "[miropt] prelude: dropped %d unreferenced helpers\n", removed)
		}
	}
	// A shared library must expose ONLY the C ABI wrappers. Tag every other
	// function and module global `hidden` and tag the wrappers `default`, so the
	// dynamic symbol table holds just the stable nolang_* entries a host links
	// against — not __nolang_main, _nolang_rc_*, _nolang_async_*, @nolang_argc,
	// etc. Executable builds skip this and stay byte-identical.
	if m.NoMainEntry {
		exports := make(map[string]bool, len(m.CABIExports))
		for _, e := range m.CABIExports {
			exports[e.Symbol] = true
		}
		ir = hideInternalSymbols(ir, exports)
	}
	// R1 + R6 IR-level hard gates (NOLANG-OWNERSHIP-MODEL.md §4.4). Both run on
	// the FINISHED IR and refuse codegen on a finding:
	//   R1 double free — MIR slots are reusable (19 proven-false findings), so
	//     only SSA free operands in the emitted IR can be checked soundly.
	//   R6 descriptor header — LLVM's verifier accepts an i64 access to the
	//     u32 len/cap fields under opaque pointers; this text lint is the only
	//     guard against silent header corruption.
	// Both verified 0 findings across all 110 corpus IR files (55 tests x 2
	// layouts), including files where emitArithErrBox runs (it emits %err_err
	// or early-returns, never a %str-long header write — the old "false-rejects
	// err box" concern is obsolete). The two env vars are diagnostic-only
	// escape hatches; they must stay unset in CI. See irHardGateDiagnostics.
	diags = append(diags, irHardGateDiagnostics(ir,
		os.Getenv("NOLANG_MIR_NO_DF_GATE") != "",
		os.Getenv("NOLANG_MIR_NO_DESC_GATE") != "")...)
	return ir, diags
}

// hideInternalSymbols rewrites a finished module so that a shared-library build
// exports ONLY the C ABI wrapper symbols. It is the textual-IR equivalent of
// compiling with -fvisibility=hidden and then marking the wrappers
// __attribute__((visibility("default"))): every non-local function and
// module-level global/constant is tagged `hidden`, and each #{cabi} wrapper is
// tagged `default`. Visibility does not affect references inside the module, so
// hiding nolang's private helpers leaves the calls the wrappers/runtime make to
// them intact; it only removes the symbols from the dynamic export table.
//
// LLVM IR requires `define [linkage] [visibility] <ret> @name`, so visibility
// is inserted AFTER an optional leading linkage keyword. Local linkage
// (internal / private) is already non-exported and forbids non-default
// visibility, so those symbols are left untouched.
func hideInternalSymbols(ir string, exports map[string]bool) string {
	reDefine := regexp.MustCompile(`^define(?: (internal|private|linkonce|weak|common|appending|extern_weak|available_externally|linkonce_odr|weak_odr))? `)
	reDefineName := regexp.MustCompile(`@([A-Za-z_][\w.]*)\(`)
	isLocalLinkage := func(linkage string) bool {
		return linkage == "internal" || linkage == "private"
	}
	var b strings.Builder
	b.Grow(len(ir) + 64)
	for _, line := range strings.Split(ir, "\n") {
		if strings.HasPrefix(line, "define ") {
			m := reDefine.FindStringSubmatch(line)
			linkage := ""
			if m != nil {
				linkage = m[1]
			}
			if isLocalLinkage(linkage) {
				// internal/private is already non-exported AND must keep
				// default visibility; leave it alone.
				b.WriteString(line)
				b.WriteByte('\n')
				continue
			}
			name := ""
			if nm := reDefineName.FindStringSubmatch(line); nm != nil {
				name = nm[1]
			}
			vis := "hidden "
			if exports[name] {
				vis = "default "
			}
			line = reDefine.ReplaceAllString(line, m[0]+vis)
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		if strings.HasPrefix(line, "@") {
			// Local-linkage globals (private/internal constant) are non-exported
			// and must keep default visibility; skip them.
			if strings.Contains(line, "private ") || strings.Contains(line, "internal ") {
				b.WriteString(line)
				b.WriteByte('\n')
				continue
			}
			if strings.Contains(line, " = global") {
				line = strings.Replace(line, " = global", " = hidden global", 1)
			} else if strings.Contains(line, " = constant") {
				line = strings.Replace(line, " = constant", " = hidden constant", 1)
			}
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func findMainFunc(m *Module) FuncID {
	for i := range m.Funcs {
		if m.Funcs[i].Name == "main" {
			return m.Funcs[i].ID
		}
	}
	return NoFunc
}

func (c *codegen) collectStrings() {
	for _, inst := range c.mod.Insts {
		if inst.Op == OpConst && inst.Type != NoType {
			lt := c.mod.Type(inst.Type)
			if lt != nil && lt.Kind == KindStr {
				if _, ok := c.strGlobals[inst.Dst]; !ok {
					c.strGlobals[inst.Dst] = strGlobal{
						name: fmt.Sprintf("@.mir.str.%d", inst.Dst),
						n:    len(inst.Str),
						str:  inst.Str,
					}
				}
			}
		}
	}
}

// optPrunePrelude drops the runtime helpers that nothing in the module
// references, and returns the new IR plus how many definitions it removed.
//
// WHY THIS IS WORTH DOING — AND WHY `opt -O2` CANNOT DO IT FOR US
// --------------------------------------------------------------
// emitPrelude writes the ENTIRE runtime into every module — `str_*`, `print_*`,
// `eprint_*`, `vec_*`, `nolang_*` — whether or not the program calls any of it.
// The cost is fixed and large: a one-line `print('hi')` program emits 60
// function definitions, 51 of which are helpers it never calls.
//
// The obvious objection is that `opt -O2` already deletes unused functions. It
// does not, here. LLVM's GlobalDCE only removes INTERNAL definitions, and the
// prelude is emitted with external linkage. Measured on that one-line program:
// of the 60 definitions exactly 7 are `define internal` (the utf8 helpers), and
// `opt -O2` removes exactly those 7 — the other 53 survive, and the .ll even
// GROWS (61,812 -> 69,948 bytes) because inlining attaches metadata to what it
// keeps.
//
// Marking the prelude `internal` is not the fix: a `no` module is linkable
// against C, and a helper the linker may legitimately need cannot be internal.
// The only correct way to get the size back is to prove, for THIS module, which
// helpers nothing can reach — a whole-module question, and the reason this lives
// here rather than in opt.go.
//
// HOW IT WORKS
// ------------
// Textual, over the finished IR, because the prelude is emitted before the
// functions that reference it and so cannot decide its own liveness.
// [start,end) is the prelude region. Everything else — globals, user functions,
// buffered helpers, declarations — is scanned for `@name` mentions to seed the
// live set, which is then closed transitively over the prelude's own bodies.
// Only `define` blocks are candidates for removal; `declare` lines, globals and
// type definitions inside the region are kept verbatim, so the module stays
// well-formed even when a helper is dropped.
//
// A dropped definition also takes its doc comment with it (optTrailingComment).
// That is not cosmetic: the prelude documents itself heavily, and a comment is
// not a `define` block, so an earlier version of this pass left 12,434 bytes of
// prose describing 44 functions it had just deleted — 35.9% on top of the
// 34,651 bytes of code. Removing them together is what took the one-line
// program from 26,973 bytes to 14,539.
//
// Every approximation errs toward KEEPING: a block whose name cannot be parsed
// is treated as a literal, and a block with no closing brace aborts pruning from
// that point on. A missed optimisation costs bytes; a wrong removal costs a link
// error. The one thing deliberately NOT treated as a reference is a name inside
// an LLVM comment — see the `;` cut in addRefs.
func optPrunePrelude(ir string, start, end int) (string, int) {
	if start < 0 || end > len(ir) || start >= end {
		return ir, 0
	}
	lines := strings.SplitAfter(ir[start:end], "\n")

	type seg struct {
		literal bool
		text    string
		name    string
		// doc is the length of the trailing run of comment and blank lines in
		// the LITERAL SEGMENT IMMEDIATELY BEFORE this definition — in other
		// words, the doc comment that was written for it. It is measured even
		// when the definition survives, so that the output loop can drop it
		// together with a definition it decides to remove. Zero when this
		// definition has no literal predecessor.
		doc int
	}
	var seq []seg
	for i := 0; i < len(lines); {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "define") {
			var lit strings.Builder
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "define") {
				lit.WriteString(lines[i])
				i++
			}
			seq = append(seq, seg{literal: true, text: lit.String()})
			continue
		}
		// A definition runs from its header to the line that is exactly "}".
		// Nested braces are indented, so only the function's own close matches.
		var b strings.Builder
		j, closed := i, false
		for j < len(lines) {
			b.WriteString(lines[j])
			if strings.TrimRight(lines[j], "\n") == "}" {
				closed = true
				j++
				break
			}
			j++
		}
		if !closed {
			// No closing brace: the region is not shaped the way this function
			// assumes, so stop pruning and keep the remainder verbatim.
			var lit strings.Builder
			for ; i < len(lines); i++ {
				lit.WriteString(lines[i])
			}
			seq = append(seq, seg{literal: true, text: lit.String()})
			continue
		}
		text := b.String()
		var name string
		if syms := definedSymbols(text); len(syms) == 1 {
			name = syms[0]
		}
		if name == "" {
			// Could not attribute the block to exactly one symbol — keep it.
			seq = append(seq, seg{literal: true, text: text})
		} else {
			s := seg{text: text, name: name}
			if k := len(seq) - 1; k >= 0 && seq[k].literal {
				s.doc = optTrailingComment(seq[k].text)
			}
			seq = append(seq, s)
		}
		i = j
	}

	live := map[string]bool{}
	addRefs := func(text string) {
		for _, line := range strings.Split(text, "\n") {
			// A `;` starts an LLVM comment, and a name inside one is not a
			// reference — nothing executes it and the linker never sees it.
			// Cutting here is what makes the pass actually bite: the prelude
			// documents itself heavily, and without the cut those comments keep
			// whole families alive. Measured on a one-line `print('hi')`: the
			// async cluster survives because a comment NAMES
			// @nolang_async_wait, and every utf8 helper survives because the
			// block comment above them lists all seven. That was 24 of the 33
			// definitions left behind by a first version that scanned raw text.
			//
			// Cutting at `;` can truncate a string literal that contains a
			// semicolon, which is harmless: a literal is never a reference.
			if i := strings.IndexByte(line, ';'); i >= 0 {
				line = line[:i]
			}
			for i := 0; i < len(line); i++ {
				if line[i] != '@' {
					continue
				}
				j := i + 1
				for j < len(line) && isSymChar(line[j]) {
					j++
				}
				if j > i+1 {
					live[line[i+1:j]] = true
				}
			}
		}
	}
	// Seeds: everything outside the prelude, plus the prelude's own non-define
	// lines (a global initializer can name a helper).
	addRefs(ir[:start])
	addRefs(ir[end:])
	for _, s := range seq {
		if s.literal {
			addRefs(s.text)
		}
	}
	// Close transitively: a live helper keeps the helpers ITS body calls.
	for changed := true; changed; {
		changed = false
		for _, s := range seq {
			if s.literal || !live[s.name] {
				continue
			}
			before := len(live)
			addRefs(s.text)
			if len(live) != before {
				changed = true
			}
		}
	}

	var out strings.Builder
	out.Grow(len(ir))
	out.WriteString(ir[:start])
	removed := 0
	for i, s := range seq {
		if s.literal {
			text := s.text
			// If the definition this literal's doc comment was written for is
			// about to be dropped, drop the comment with it. The body is gone;
			// prose describing it now describes nothing, and the prelude is
			// heavily self-documented. Measured on a one-line `print('hi')`:
			// of the 47,085 bytes this pass removes, 12,434 are exactly this
			// kind of orphaned comment — the single largest remaining item, and
			// 35.9% on top of the 34,651 bytes of code already dropped.
			if i+1 < len(seq) && !seq[i+1].literal && !live[seq[i+1].name] && seq[i+1].doc > 0 {
				text = text[:len(text)-seq[i+1].doc]
			}
			out.WriteString(text)
			continue
		}
		if live[s.name] {
			out.WriteString(s.text)
			continue
		}
		removed++
	}
	out.WriteString(ir[end:])
	return out.String(), removed
}

// optTrailingComment returns the length of the trailing run of comment and
// blank lines in lit — the doc comment that was written for the definition
// following lit.
//
// The scan walks backwards and STOPS at the first line that is neither blank
// nor starts with `;`. That stop is what makes it safe to delete what it
// returns: a comment that documents a TYPE or a GLOBAL rather than the
// definition below it always has that declaration between it and the
// definition, so it is never reached. The module header is protected the same
// way — it ends in `declare` lines.
func optTrailingComment(lit string) int {
	end := len(lit)
	for end > 0 {
		start := strings.LastIndexByte(lit[:end-1], '\n') + 1
		line := strings.TrimRight(lit[start:end], "\n")
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, ";") {
			return len(lit) - end
		}
		end = start
	}
	return len(lit)
}

// viewPtrType renders the LLVM type of a view (`&T`) as a pointer to the
// pointee's LLVM type: `&view-point` -> `%view-point*`, `&str` -> `%str-long*`,
// `&[]i64` -> `%vec*`, `&i64` -> `i64*`.
//
// A view is an ALIAS: writing through it must be visible on the original
// object, so the value it carries is the address, never a copy.
func (c *codegen) viewPtrType(t *Type) string {
	if t.Elem != NoType {
		if et := c.mod.Type(t.Elem); et != nil {
			return c.llvmTypeOf(et) + "*"
		}
	}
	if et := c.mod.internType(ty.StripViewRaw(t.Raw)); et != NoType {
		if ety := c.mod.Type(et); ety != nil {
			return c.llvmTypeOf(ety) + "*"
		}
	}
	return "i8*"
}

// floatLLVMType maps a floating-point raw spelling to its LLVM type.
// f32 is a real IEEE-754 binary32 (LLVM `float`); every other float spelling
// (f64 / float / double) is binary64 (LLVM `double`). Centralising this keeps
// the width decision at one point — the many per-site `case "double"` tables
// must all agree, or an f32 value gets reinterpreted as a double bit pattern.
func floatLLVMType(raw string) string {
	b := raw
	if i := strings.IndexByte(b, '?'); i >= 0 {
		b = b[i+1:]
	}
	switch b {
	case "f32":
		return "float"
	}
	return "double"
}

// isFloatLLVM reports whether an LLVM type string is a floating-point scalar.
// Both widths (float=binary32, double=binary64) are floating point; every
// integer-overflow guard and float-arithmetic opcode decision goes through here.
func isFloatLLVM(lt string) bool {
	return lt == "float" || lt == "double"
}

func (c *codegen) llvmTypeOf(t *Type) string {
	// VIEW (`&T`) lowers to a POINTER regardless of T's kind — and it must be
	// handled BEFORE the kind switch below, because the syntax classifier
	// deliberately reports `&T` as T's OWN kind (`&` is a lifetime annotation
	// bound to `self`, not a distinct type). The `case KindPtr`
	// branch below is therefore unreachable for views, and without this early
	// return every `&T` lowers to the bare pointee type: emitGetField's view
	// auto-deref (`HasSuffix(recvLT, "*")`) then never fires and the field GEP
	// indexes into the pointer slot itself -> "getfield field"
	// (tests/view-basic.no / tests/view-optional.no).
	if ty.IsViewRaw(t.Raw) {
		return c.viewPtrType(t)
	}
	switch t.Kind {
	case KindInt:
		if t.Raw == "byte" || t.Raw == "u8" || t.Raw == "i8" {
			return "i8"
		}
		if t.Raw == "i128" || t.Raw == "u128" {
			return "i128"
		}
		return "i64"
	case KindChar:
		// `char` is a single Unicode scalar value (0 ..= 0x10FFFF), which fits
		// in 21 bits — i32 is the storage type, deliberately NOT i64. The only
		// place a char widens to i64 is the call boundary into @str_from_cp,
		// whose IR signature takes i64; that zero-extension is a transient
		// call argument, it does not change the char's own type (see
		// strFromScalar and the str-parameter promotion in emitCall).
		return "i32"
	case KindFloat:
		return floatLLVMType(t.Raw)
	case KindBool:
		return "i1"
	case KindVoid:
		return "void"
	case KindStr:
		return "%str-long"
	case KindSlice:
		return "%vec"
	case KindMap:
		// Map types ([str]i64, [i64]bool, ...) are backed by a specialized
		// hashmap struct (hashmap-str-i64, hashmap-i64-bool, ...) generated by
		// the generic_structs pass. Without this mapping, a map value's LLVM
		// type falls through to "i64" (8 bytes), while the real struct needs
		// 4 fields (keys/vals/occ/cap = 4×24+8 bytes). Every getfield/setfield
		// then writes out-of-bounds -> SIGSEGV. The naming convention mirrors
		// hir2mir's resolveMapMethod: [key]val → hashmap-<key>-<val>, with
		// []-bearing value types sanitised (e.g. []str → slice_str).
		if mt := t.T; mt != nil && mt.IsMap() && mt.Key != nil && mt.Elem != nil {
			k, v := mt.Key.Raw(), mt.Elem.Raw()
			vSan := strings.ReplaceAll(v, "[]", "slice_")
			hmName := "hashmap-" + k + "-" + vSan
			if _, ok := c.mod.StructFields[hmName]; ok {
				return "%" + sanitize(hmName)
			}
			// Fall back to suffix match (module-qualified registration).
			if s := c.structLLVMType(hmName); s != "" {
				return s
			}
		}
		return "i64"
	case KindChan:
		// chan[T] is an opaque handle: a pointer to a heap control block whose
		// element stride lives in the block itself, so the LLVM type does not
		// depend on T.
		//
		// The MIR-level type is i64, NOT i8*: every value in this backend is a
		// machine word (the same choice `%task` makes), which keeps the handle
		// usable in option payloads, comparisons and drops without teaching
		// supportedLLVM about a bare pointer type. The ptr<->int conversion
		// happens at the runtime call boundary in codegen_chan.go.
		return "i64"
	case KindOption:
		// A `?T` lowers to its OWN `%option_<key>`, sized from the payload
		// (layout.go). The element survives in the nolang type and is what
		// selects the layout, so an unresolvable element degrades to the i64
		// layout rather than to a type that no longer exists.
		if ot := t.T; ot != nil && ot.IsOption() && ot.Elem != nil {
			e := ot.ElemRaw()
			lt, _ := c.optionType(e)
			return lt
		}
		return c.optLayoutOfPayload("i64").LLVM
	case KindEnum:
		// Tagged enum: `{ iN tag, [K x i64] payload }` — the tag is as wide as
		// the variant count needs and K is the widest variant, not the sum of
		// them (layout.go). The payload is a UNION shared by every variant, so
		// it is a flat word array rather than a per-variant struct, and a field
		// access bitcasts to the field's real type at its byte offset.
		return "%tenum_" + sanitize(t.Raw)
	case KindArray:
		// Fixed array: LLVM [N x elem]. Element type is required for the layout.
		if t.Elem != NoType && c.mod.Type(t.Elem) != nil {
			return fmt.Sprintf("[%d x %s]", sizeOfArray(t), c.llvmTypeOf(c.mod.Type(t.Elem)))
		}
		return "[0 x i64]"
	case KindCFunc:
		// C ABI function pointer in a `#{c}` declaration: an opaque machine word
		// whose actual thunk address is materialized at the extern call site.
		return "i64"
	case KindPtr:
		// View type `&T`: a borrow is represented as a POINTER to the borrowed
		// value's LLVM type — `&json` -> `%json*`, `&[]i64` -> `%vec*`,
		// `&str` -> `%str-long*`, `&i64` -> `i64*`. Because aggregates are
		// already passed as `T*` in the MIR call ABI, a view can be handed
		// straight to a method as its `self` receiver with no conversion.
		//
		// NOTE: views never reach this case (see the `&` early return above).
		if ty.IsViewRaw(t.Raw) {
			return c.viewPtrType(t)
		}
		// FFI pointers (`*T`, `**T`, ...) are ptrtoint-encoded machine words
		// in Nolang storage. The C-side i8*/i8** types are introduced only by
		// emitExternCall, matching the documented FFI representation.
		return "i64"
	case KindFunc:
		// A function-pointer type renders to the by-reference LLVM signature:
		// every parameter and result is passed as a pointer (matching Nolang's
		// call ABI), so the pointer type is
		//   void (Param0*, ..., ParamN-1*, Result0*, ..., ResultM-1*)*
		if t.Func != nil {
			var parts []string
			for _, p := range t.Func.Params {
				if pt := c.mod.Type(p); pt != nil {
					parts = append(parts, c.llvmTypeOf(pt)+"*")
				}
			}
			for _, r := range t.Func.Results {
				if rt := c.mod.Type(r); rt != nil {
					parts = append(parts, c.llvmTypeOf(rt)+"*")
				}
			}
			return "void (" + strings.Join(parts, ", ") + ")*"
		}
		return "void ()*"
	default:
		if t.Raw != "" {
			// Only emit a named struct reference for types that are *real*
			// structs (a KStructDef was collected into StructFields). Qualified
			// names like `fs.fd` may be primitive type aliases (e.g. fd = i64),
			// in which case emitting `%fs_fd` would reference an undefined type.
			if _, ok := c.mod.StructFields[t.Raw]; ok {
				return "%" + sanitize(t.Raw)
			}
			// std structs are registered module-qualified (e.g. `os.utsname` ->
			// `%os_utsname`); a bare reference like `utsname` won't hit the
			// exact-key check above. Resolve it via suffix so the result slot is
			// allocated with the real struct type instead of i64 (allocating the
			// wrong type made `getelementptr %os_utsname, i64* slot` UB ->
			// trace/BPT trap on every `os.uname` return).
			if s := c.structLLVMType(t.Raw); s != "" {
				return s
			}
			return "i64"
		}
		return "i64"
	}
}

func sanitize(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

// intWidth returns the bit width of an integer-like LLVM type, used to decide
// how to coerce operands of mismatched widths (e.g. an i8 str byte against an
// i64 literal in `c - 32` / `c >= 97`). Returns ok=false for non-integer types.
func intWidth(t string) (int, bool) {
	switch t {
	case "i1":
		return 1, true
	case "i8":
		return 8, true
	case "i16":
		return 16, true
	case "i32":
		return 32, true
	case "i64":
		return 64, true
	case "i128":
		return 128, true
	}
	return 0, false
}

// intSlotCastOp 選擇「以槽位寬度載入後」轉到目標整數型別的 LLVM 轉換指令。
// 目標比來源**窄**時只能用 trunc（zext/sext 只允許放大，LLVM 會報
// "invalid cast opcode"）；目標較寬或等寬時依來源的 nolang 原始型別的
// 符號性選 zext 或 sext。符號性由 ty 的結構給出（byte/u8/char/bool 一律
// 無號），不再靠拼寫白名單。
func intSlotCastOp(slt, dstLT, raw string) string {
	if w1, ok1 := intWidth(slt); ok1 {
		if w2, ok2 := intWidth(dstLT); ok2 && w2 < w1 {
			return "trunc"
		}
	}
	if raw != "" {
		if t := syntaxPool.Parse(raw); t.IsInteger() && !t.IsUnsigned() {
			return "sext"
		}
	}
	return "zext"
}

// coerceInt inserts a truncation/extension so that value v (typed fromT) can be
// used where toT is expected. Wider->narrower truncates low bits; narrower->
// wider sign-extends (preserving signed byte/char semantics). If the types are
// already equal (or either is non-integer) it returns v unchanged.
func (c *codegen) coerceInt(v, fromT, toT string) string {
	if fromT == toT || toT == "" {
		return v
	}
	// float <-> double: mixed-width arithmetic (f32 op f64) must agree on an
	// LLVM operand width. Widen with fpext, narrow with fptrunc. The result
	// TYPE is decided upstream (ty.Promote: the wider float wins); this only
	// materialises the value in that type. Without it `fadd double %d, %f`
	// fails LLVM verification ("defined with type 'float' but expected 'double'").
	if (fromT == "float" || fromT == "double") && (toT == "float" || toT == "double") {
		c.loadSeq++
		r := fmt.Sprintf("%%cv.%d", c.loadSeq)
		op := "fpext"
		if toT == "float" {
			op = "fptrunc"
		}
		fmt.Fprintf(c.sb, "  %s = %s %s %s to %s\n", r, op, fromT, v, toT)
		return r
	}
	// Integer -> double: when a mixed-type arithmetic (e.g. i64 + f64)
	// feeds an i64 operand into a double result, LLVM requires an explicit
	// sitofp conversion. Without it, `fadd double %d, %i64_val` fails opt
	// verification ("defined with type 'i64' but expected 'double'").
	// This covers the JSON parse test family where `x = i + f` produces an
	// i64-typed MIR value used in a double fadd.
	if (toT == "double" || toT == "float") && fromT != "double" && fromT != "float" {
		fw, fok := intWidth(fromT)
		if fok {
			c.loadSeq++
			r := fmt.Sprintf("%%cv.%d", c.loadSeq)
			if fw == 64 {
				fmt.Fprintf(c.sb, "  %s = sitofp i64 %s to %s\n", r, v, toT)
			} else {
				fmt.Fprintf(c.sb, "  %s = sitofp %s %s to %s\n", r, fromT, v, toT)
			}
			return r
		}
	}
	// double/float -> integer: the reverse direction, via the SATURATING
	// intrinsic — a bare fptosi on NaN/Inf/out-of-range input is poison and
	// opt deletes (or corrupts) everything downstream of it.
	if (fromT == "double" || fromT == "float") && toT != "double" && toT != "float" {
		if r := c.emitFptSatReg(fromT, v, toT, false); r != "" {
			return r
		}
		c.loadSeq++
		r := fmt.Sprintf("%%cv.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = fptosi %s %s to %s\n", r, fromT, v, toT)
		return r
	}
	fw, fok := intWidth(fromT)
	tw, tok := intWidth(toT)
	if !fok || !tok {
		return v
	}
	if fw == tw {
		return v
	}
	c.loadSeq++
	r := fmt.Sprintf("%%cv.%d", c.loadSeq)
	if fw > tw {
		fmt.Fprintf(c.sb, "  %s = trunc %s %s to %s\n", r, fromT, v, toT)
	} else if fromT == "i8" || fromT == "i1" {
		// Narrowing->widening an i8 must ZERO-extend: nolang's `byte`/`u8` are
		// UNSIGNED and are by far the dominant user of the i8 LLVM type (MIR
		// maps byte/u8/i8 all to i8), and the legacy backend zexts i8 to i64.
		// Sign-extending made a byte >= 0x80 poison every wider expression it
		// took part in — `padded[i] = 0x80` then
		// `(padded[i+0]<<24)|...|padded[i+3]` yielded a negative word, which is
		// why std/crypto/sha1 produced a wrong (but exit-0) digest under MIR.
		// The same holds for i1 (bool): MIR maps bool to i1, where true is 1, so
		// `sext i1 true to i64` would give -1, not 1. A bool widened into an i64
		// field (`b.flag = true` on `flag i64`, std regexp.no's bool fields) must
		// read back as 1/0. coerceIndex already zexts i1 for the same reason.
		fmt.Fprintf(c.sb, "  %s = zext %s %s to %s\n", r, fromT, v, toT)
	} else {
		fmt.Fprintf(c.sb, "  %s = sext %s %s to %s\n", r, fromT, v, toT)
	}
	return r
}

// emitFptSatReg is the coerceInt-side wrapper around emitFptSat (defined in
// builtin_call.go): mints a fresh register, emits the saturating float->int
// call, and returns it. Returns "" when toLT is not a concrete integer width
// (the caller keeps its own bare-fptosi fallback).
func (c *codegen) emitFptSatReg(srcTy, srcVal, toLT string, unsig bool) string {
	if _, ok := intWidth(toLT); !ok {
		return ""
	}
	c.loadSeq++
	r := fmt.Sprintf("%%cv.%d", c.loadSeq)
	if err := c.emitFptSat(r, srcTy, srcVal, toLT, unsig); err != nil {
		return ""
	}
	return r
}

// coerceIndexElem converts a loaded container element into its destination type.
//
// It exists because a container element's LLVM type loses the signedness that
// decides the extension: `[]i8` and `[]byte` both load as i8, but -9 read out of
// a `[]i8` must reach the i64 register as -9 (sext) while 0x80 read out of a
// `[]byte` must reach it as 128 (zext). The element's provenance (Value.Origin,
// recorded by hir2mir when it promoted the read) is the authority; when there is
// none, the historical zero-extension of i8/i1 is kept, which is what the whole
// byte-oriented std corpus relies on.
func (c *codegen) coerceIndexElem(dst ValueID, fromT, v, toT string) string {
	if fromT == toT || fromT == "" || toT == "" {
		return v
	}
	fw, fok := intWidth(fromT)
	tw, tok := intWidth(toT)
	if !fok || !tok {
		return c.coerce(fromT, v, toT)
	}
	if fw >= tw {
		// Same width or narrowing: coerceInt's trunc path is the only legal one.
		return c.coerceIntSigned(dst, v, fromT, toT)
	}
	// Widening: ask the element's source type for the extension direction.
	if src := c.sourceType(dst); src != nil {
		if ct := c.tyOf(src.Raw); ct != nil {
			if conv := ty.Convert(ct, c.tyOf(toT)); conv == ty.ConvSExt || conv == ty.ConvZExt {
				c.loadSeq++
				r := fmt.Sprintf("%%cv.%d", c.loadSeq)
				op := "zext"
				if conv == ty.ConvSExt {
					op = "sext"
				}
				fmt.Fprintf(c.sb, "  %s = %s %s %s to %s\n", r, op, fromT, v, toT)
				return r
			}
		}
	}
	return c.coerceIntSigned(dst, v, fromT, toT)
}

// tyOf parses a raw spelling through this codegen's structural pool.
func (c *codegen) tyOf(raw string) *ty.Type {
	return c.mod.tyOf(raw)
}

// coerceIntSigned is coerceInt plus declared-type sign awareness: an i8 operand
// whose NOLANG type is signed `i8` (not `byte`/`u8` — they share the LLVM i8
// representation) must SIGN-extend when widened. coerceInt blanket-zero-extends
// every i8 because unsigned bytes dominate the corpus (the sha1 `padded[i] >=
// 0x80` lesson), but that made a signed `h i8 = -9; h < 0` compare 247 and answer
// false — the guard every i8 integer algorithm depends on. The print path
// already splits sext/zext on rawTypeOf; this gives the compare/arithmetic
// coercion the same rule.
func (c *codegen) coerceIntSigned(src ValueID, v, fromT, toT string) string {
	raw := c.rawTypeOfValue(src)
	if fromT == "i8" && toT != "i8" && raw == "i8" && toT != "double" && toT != "float" {
		tw, tok := intWidth(toT)
		if tok && tw > 8 {
			c.loadSeq++
			r := fmt.Sprintf("%%cv.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = sext i8 %s to %s\n", r, v, toT)
			return r
		}
	}
	// Integer -> float must pick the conversion by the SOURCE's declared
	// signedness: `byte`/`u8`/`u16`/`u32`/`u64`/`char`/`bool` zero-extend
	// (uitofp), only genuinely signed ints sign-extend (sitofp, the coerceInt
	// default). Without this `f64 * byte` with 200 converted as i8 -56 and
	// produced -112 instead of 400 (same for `byte < f64`).
	if (toT == "double" || toT == "float") && fromT != "double" && fromT != "float" {
		if _, ok := intWidth(fromT); ok {
			// An absent provenance on an i8/i1 slot keeps the historical
			// zero-extension rule of coerceInt; it is only overridden to signed
			// when the value is declared `i8`.
			unsig := isUnsignedRaw(raw) || (raw == "" && (fromT == "i8" || fromT == "i1"))
			if unsig {
				c.loadSeq++
				r := fmt.Sprintf("%%cv.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = uitofp %s %s to %s\n", r, fromT, v, toT)
				return r
			}
		}
	}
	return c.coerceInt(v, fromT, toT)
}

// wrapIntToStorage truncates an i64 computation result to the DECLARED width of
// a narrow integer type (u8/u16/u32/i8/i16/i32) and re-extends it to i64, so
// two's-complement overflow wraps at the correct boundary even though nolang
// stores every integer in a 64-bit LLVM slot (c.typ maps all ints to i64 for
// ABI simplicity). For i64/u64/i128 the value is returned unchanged.
//
// Why this exists: a bare `add i64` never wraps, so `u32 x = 4294967295; x+1`
// would yield 4294967296 instead of 0 — breaking every unsigned algorithm
// (crypto digests, checksums, bit-rotation) that relies on 32-bit overflow.
// Keeping the storage wide (i64) means calls, assignments, returns and struct
// fields need NO width coercion; only the arithmetic/shift result is narrowed
// here. Signedness comes from the nolang RAW type: unsigned widens with zext
// (high bits zero), signed with sext (so a wrapped -2147483648 stays negative).
func (c *codegen) wrapIntToStorage(raw, v string) string {
	if raw == "" {
		return v
	}
	var w int
	switch raw {
	case "u8", "byte", "i8":
		w = 8
	case "u16", "i16":
		w = 16
	case "u32", "i32":
		w = 32
	default:
		return v
	}
	c.loadSeq++
	t := fmt.Sprintf("%%cw.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i%d\n", t, v, w)
	c.loadSeq++
	e := fmt.Sprintf("%%cw.%d", c.loadSeq)
	if isUnsignedRaw(raw) {
		fmt.Fprintf(c.sb, "  %s = zext i%d %s to i64\n", e, w, t)
	} else {
		fmt.Fprintf(c.sb, "  %s = sext i%d %s to i64\n", e, w, t)
	}
	return e
}

// wrapIntForStore is wrapIntToStorage for the plain (non-option) arithmetic /
// bitwise store path, where the just-computed result `v` already has the
// destination's LLVM slot type `lt`. It exists because `byte`/`u8`/`i8` is the
// one integer kind whose SLOT is a genuine i8 (llvmTypeOf: KindInt + byte/u8/i8
// → i8), not the i64 the wrap's trunc/zext assumes. emitArith/emitBitwise/
// emitNeg coerce the operands to that i8 slot width and compute `add/xor/...`
// in i8, so the result is ALREADY wrapped mod 2^8 and must be stored verbatim;
// running it through wrapIntToStorage would emit `trunc i64 <i8 val> to i8` and
// then `store i8 <i64 val>` — both rejected by opt-verify (cookie.no: a byte xor
// in @cookie_verify). For every other integer the slot is i64 (u16/u32/i16/i32
// live widened, so the wrap's narrowing is still required and correct), so the
// call falls through to wrapIntToStorage unchanged.
func (c *codegen) wrapIntForStore(lt, raw, v string) string {
	switch raw {
	case "u8", "byte", "i8":
		if lt == "i8" {
			return v
		}
	}
	return c.wrapIntToStorage(raw, v)
}

// overflowStorageRaw picks the declared raw type whose width must normalize an
// `#{overflow=...}` result before it is written into an option payload.
//
// Option payloads are ALL i64 (optionPayloadLLVMType), so on the option path it
// is the option's ELEMENT declaration — `?i8` → elemRaw "i8" — and not the
// destination's raw type that carries the declared width. Passing dstRaw here
// used to leave narrow option results un-normalized: `i8 -120 - 20` stored -140
// in the i64 payload, while the plain `u8` path wrapped mod 2^8 via `add i8`.
// That made wrap (and every mode's un-clamped direction) disagree with the
// documented "2's-complement wraparound" and with the plain path.
//
// Only annotated option results take the element width: an unannotated result
// has already been checked by `*.with.overflow` + the narrow range check, so its
// value is in range and the historical IR must stay byte-identical. byte/char/
// i128/u128 are excluded to preserve their documented special cases.
func overflowStorageRaw(annotated bool, elemRaw, dstRaw string, wrapResult bool) string {
	if annotated && wrapResult {
		switch elemRaw {
		case "i8", "u8", "i16", "u16", "i32", "u32":
			return elemRaw
		}
	}
	return dstRaw
}

// coerceIndex widens an array/slice index operand to i64. Indices are always
// non-negative, so unsigned integer types (i8/i16/i32/i1) are ZERO-extended —
// not sign-extended — so a byte index like 200 stays 200 instead of wrapping to a
// huge i64 (which would read past the array). i64 indices are returned unchanged.
func (c *codegen) coerceIndex(idxSrc ValueID, idxT, idxV string) string {
	// An option-typed index (`a[res]` where `res ?i64 = ...`) must be unwrapped
	// to its payload before it can address memory: `%option` is a struct and opt
	// rejects it as a GEP index ("defined with type '%option' but expected
	// 'i64'"). Legacy stores/reads the scalar payload for an option index, so do
	// the same (tests/option-index.no).
	//
	// The peel goes through optionPayloadOf, NOT `extractvalue %v, 1`: the
	// payload field is a whole `[K x i64]` array (and the struct's name varies
	// per payload), so a raw extractvalue would hand the GEP an array where it
	// wants an i64.
	if isOptionType(idxT) {
		pv, pt := c.optionPayloadOf(idxSrc, idxV, idxT)
		if pv != "" {
			idxT, idxV = pt, pv
		}
	}
	switch idxT {
	case "i8", "i1", "i16", "i32":
		c.loadSeq++
		r := fmt.Sprintf("%%izx.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = zext %s %s to i64\n", r, idxT, idxV)
		return r
	}
	return idxV
}

// isOptionType reports whether lt is the option LLVM type. Every `?T` lowers to
// a per-payload `%option_<key>` (layout.go), so two options are the same LLVM
// type exactly when their PAYLOADS are; the element type is recovered from the
// MIR type when a caller needs it (see optElemRawOf / optPayloadLTOf).
func isOptionType(lt string) bool {
	return strings.HasPrefix(lt, "%option_")
}

// isScalarCondLT reports whether lt is an LLVM type that `icmp ne <lt> %v, 0`
// accepts — i.e. an integer scalar or a pointer. A struct / array / float there
// makes clang reject the module with "integer constant must have integer type".
// That is exactly what a non-bool source condition lowers to (e.g. `if 'text'`,
// `while someStr`, or a value-match whose arm condition is a string literal
// because the subject was omitted), so emitTerm diagnoses it instead of emitting
// invalid IR. `?T` is handled separately (tag extract) before this is consulted.
func isScalarCondLT(lt string) bool {
	switch lt {
	case "i1", "i8", "i16", "i32", "i64", "i128", "ptr":
		return true
	}
	return strings.HasSuffix(lt, "*")
}

// condDiagInst returns the MIR instruction that defined v, for attaching the
// source span of a bad branch condition. Nil when v has no single producer
// (e.g. a parameter or a multiply-rebound value).
func (c *codegen) condDiagInst(v ValueID) *Inst {
	if iid, ok := c.defInst[v]; ok {
		return c.mod.Inst(iid)
	}
	return nil
}

// peelOptionValue unwraps a by-value option into its payload field: it reads
// the payload out of the payload area at byte offset 8 (dereferencing it first
// when the payload is BOXED) and returns the payload's LLVM type plus the fresh
// register. Returns ("", "") when lt is not an option type, when the
// payload type is unknown (nothing is emitted in that case), so callers can
// apply it unconditionally and fall back to the original operand.
//
// This is the sink half of the option-unwrap contract (§13.1): an `?T` flows
// into a position that wants a bare `T`. The canonical case is std/str.no
// `str.to-f32`, which does `f ?f64 = .to-f64()`, returns early on nil/err, and
// then calls `number.f64-to-f32(f)` — the surviving value is ok(payload), so
// the payload must be peeled before the conversion. Without this the option
// struct itself is handed to the converter and opt rejects the module:
// "builtin number.f64-to-f32: cannot coerce %option_f64 to double".
func (c *codegen) peelOptionValue(src ValueID) (string, string) {
	if src <= NoVal {
		return "", ""
	}
	lt, _ := c.ptype(src)
	if !isOptionType(lt) {
		return "", ""
	}
	v, t := c.optionPayloadOf(src, "", lt)
	return t, v
}

// optionPayloadLLVMType returns the LLVM type of an option's payload field for
// element raw type elemRaw. Scalar elements stay i64 (stored inline in the flat
// %option); non-scalars (str/vec/user-struct/fixed-array) get their real type
// so the payload can be stored by-value in a per-payload inline option type.
func (c *codegen) optionPayloadLLVMType(elemRaw string) string {
	switch elemRaw {
	case "str":
		return "%str-long"
	case "txt":
		// `txt` is the 256-byte inline buffer `{ [255 x i8], i8 }`, NOT a
		// %str-long. Without this case it fell through to the final `return
		// "i64"`, so `?txt`'s payload looked like a scalar: the comparison
		// against a plain `txt` then failed optionPayloadComparable and
		// degraded to the DISCRIMINANT — `?txt == txt` compared the tag
		// (rendered as "0" by the int->str promotion) against the text, i.e.
		// always false — and every other payload read of a `?txt` interpreted
		// the first 8 bytes of the buffer as an i64. It is INLINE now (a
		// 256-byte payload fits the default 264-byte option), which the
		// option machinery handles either way.
		return "%txt"
	case "vec":
		return "%vec"
	// 浮點 payload 寬度跟隨 raw spelling：f32 是真正的 binary32（float），
	// 其餘（f64 / float / double）是 binary64（double）。漏掉 f32 會掉到
	// 最後的 `return "i64"` ⇒ 裝箱時浮點被當整數存、剝殼時以 i64 讀回，
	// `print(v)` 印出的是 IEEE-754 位元模式（3.5 → 4615063718147915776）。
	case "double", "f64", "f32", "float":
		return floatLLVMType(elemRaw)
	case "i64", "i8", "i1", "byte", "u8", "char", "bool", "":
		return "i64"
	// `?no` — an option whose payload type is UNINHABITED. The ok variant can
	// never be constructed (only `nil` / `err(...)` are assignable), so the
	// payload word is dead storage; it is still given the standard i64 shape so
	// the option is an ordinary two-field inline struct and every read / clone /
	// drop path works unchanged. Nothing ever loads this word as a `no`: the
	// only values that exist are tags 1 (nil) and 2 (err).
	case "no":
		return "i64"
	// 128-bit integers keep their own LLVM width (see the "i128" cases in
	// emitInst / llvmScalarWidth), so `?i128`'s payload must be `i128` too.
	// Without this case the payload fell through to the final `return "i64"`,
	// giving a 16-byte option with an 8-byte payload: `int.div` on an i128
	// receiver stored the low word only, and `(2^127-1).div(1)` reported
	// 4301233392 instead of the value itself.
	case "i128", "u128":
		return "i128"
	// `code` is std's plain error-code enum: it is inlined as an integer
	// everywhere else (errCodeValue emits its discriminant as an i64/code
	// scalar), so `?code`'s payload must be i64 too. Without this case it fell
	// through to structLLVMType("code"), which does a SUFFIX match over
	// StructFields (builtin_call.go) and can therefore pick an unrelated struct
	// whose name merely ends in "code" — a wrong payload layout, i.e. the same
	// class of bug the `?txt` case above documents.
	case "code":
		return "i64"
	}
	if strings.HasPrefix(elemRaw, "[]") {
		return "%vec"
	}
	if ty.IsViewRaw(elemRaw) {
		// `?&T` — an optional view. The payload is the view pointer itself
		// (`%T*`), so the option stays a two-field inline struct and no
		// ownership is implied (ClassifyOwnership reports `&T` as not owned).
		if t := c.mod.internType(elemRaw); t != NoType {
			if ty := c.mod.Type(t); ty != nil {
				return c.llvmTypeOf(ty)
			}
		}
		return "i8*"
	}
	if ty.IsContainerRaw(elemRaw) {
		if t := c.mod.internType(elemRaw); t != NoType {
			if ty := c.mod.Type(t); ty != nil {
				if lt := c.llvmTypeOf(ty); strings.HasPrefix(lt, "[") {
					return lt
				}
			}
		}
		return "i64"
	}
	// Tagged enums are aggregate payloads just like user structs. Resolve
	// through internType so imported enums use their canonical qualified name;
	// falling through to i64 made an option wrap discard the discriminant and
	// every payload field when the raw-byte copy could not size the enum.
	if c.mod != nil {
		if t := c.mod.internType(elemRaw); t != NoType {
			if et := c.mod.Type(t); et != nil && et.Kind == KindEnum {
				return c.llvmTypeOf(et)
			}
		}
	}
	// user struct
	if lt := c.structLLVMType(elemRaw); lt != "" {
		return lt
	}
	if _, ok := c.mod.StructFields[elemRaw]; ok {
		return "%" + sanitize(elemRaw)
	}
	return "i64"
}

// ---- per-payload option layout ---------------------------------------------
//
// A `?T` used to lower to ONE module-wide type,
//
//	%option = type { i64 tag, [24-byte slot] }        ; 32 bytes for every T
//
// which is why `?i64` cost 32 bytes for an 8-byte payload, and why `?txt` (a
// 256-byte inline buffer) had to be heap-boxed even though it would have fitted
// an inline area. Each `?T` now gets its OWN type sized from its payload:
//
//	%option_<key> = type { i8 tag, [K x i64] payload }
//
//	?i64      1 tag + 7 pad +   8 payload  =  16 bytes
//	?str      1 tag + 7 pad +  16 payload  =  24 bytes
//	?txt      1 tag + 7 pad + 256 payload  = 264 bytes
//	?Big      1 tag + 7 pad + box pointer  =  16 bytes
//
// The tag is ONE BYTE because an option has exactly three variants; the width
// follows the variant count (see tagWidth in layout.go), so a tagged enum with
// more than 256 variants gets i16 while an option never does.
//
// Two storage classes, decided per payload type by optionPayloadInline:
//
//   - INLINE (sizeof(payload) fits `option-payload-inline-threshold`): the payload's
//     bytes live in the struct, reached by bit-casting the payload address to
//     `<payload>*`.
//   - BOXED (too large, over-aligned, unknown size, or recursive): the payload
//     is copied into a heap block and word 0 of the payload area holds that
//     pointer (as i64).
//
// The ERR payload is ALWAYS boxed: std's structured err.err is ~72 bytes and
// inlining it would push every `?i64` from 16 to ~88 bytes for a variant that
// is off the hot path.
//
// Every read of a payload that *may* be boxed goes through optPayloadAddrAs,
// which selects between the box and a payload-sized zero constant. It must NOT
// select the payload area as the non-ok side: a boxed payload is LARGER than
// the inline area, so that is an out-of-bounds `getelementptr inbounds`, i.e.
// UB that LLVM resolves by hoisting the load above the branch and dereferencing
// the err message as a pointer (SIGSEGV only in the optimized build).

// optionType returns the (LLVM option type, payload LLVM type) for an option
// whose element raw type is elemRaw. The option type is per-payload now:
// `?i64` -> ("%option_i64", "i64"), `?str` -> ("%option__x25_str__x2d_long",
// "%str-long").
func (c *codegen) optionType(elemRaw string) (string, string) {
	lay := c.optLayoutOfElem(elemRaw)
	return lay.LLVM, lay.PayloadLT
}

// optLayOfElem is optionType's layout form, for callers that need K/Size too.
func (c *codegen) optLayOfElem(elemRaw string) *OptionLayout {
	return c.optLayoutOfElem(elemRaw)
}

// ---- the option's err payload ---------------------------------------------
//
// The builtin option is `option { ok(v t), nil, err(e <errPayloadRaw>) }`. The
// err payload used to be a `str` — a 16-byte %str-long, exactly the width of
// the default payload slot, which is WHY the slot is 24 bytes (see the
// "unified option layout" comment above) and why every err path in this file
// used to be able to assume "the err payload is inline, and it is a %str-long".
//
// It is now std's structured `err.err` (code / msg / file / line / col), far
// larger than the slot, so a tag-2 option stores it in a heap BOX and keeps
// the pointer in slot[0]. That makes the err payload's identity a question the
// read side, the drop side and the clone side must all answer the SAME way:
// "does tag 2 hold a box pointer, or the payload itself, and of what type?".
// These three accessors are the single answer; nothing below may hardcode
// %str-long for the err payload any more.
func (c *codegen) errPayloadRaw() string {
	if c.mod.OptionErrRaw != "" {
		return c.mod.OptionErrRaw
	}
	return "str"
}

// errPayloadLT is errPayloadRaw as an LLVM type ("" when it cannot be resolved,
// in which case every err path below keeps its historical inline behaviour).
func (c *codegen) errPayloadLT() string {
	return c.optionPayloadLLVMType(c.errPayloadRaw())
}

// errPayloadBoxed reports whether a tag-2 payload goes through a heap box with
// its pointer in word 0 of the payload area rather than sitting inline.
//
// True for every real err payload, i.e. whenever std's structured err.err
// resolves. Two reasons, and the second is the one that forces it:
//
//   - err.err is ~72 bytes, and inlining it would push every `?i64` from 16 to
//     ~80 bytes for a variant that is off the hot path.
//   - the WRITE side already boxes unconditionally (emitArithErrBox ->
//     optStoreBoxedPayload). A drop/clone/rebox that believed the payload was
//     inline would read the box POINTER as a payload header, so "always boxed"
//     is also the only answer that keeps the three sides in step.
//
// FALSE for the historical `%str-long` fallback, which errPayloadRaw returns
// when std's err module is not resolvable (unit fixtures without std): there is
// no `err()` constructor to call in that world, and the 16-byte message stays
// inline in the payload area — the pre-existing layout, bit for bit.
func (c *codegen) errPayloadBoxed() bool {
	lt := c.errPayloadLT()
	return lt != "" && lt != "%str-long"
}

// errPayloadKey is the StructFields key of the err payload when it is a user
// struct, else "".
func (c *codegen) errPayloadKey() string {
	return c.structKeyOf(c.errPayloadRaw())
}

// errPayloadOwnsHeap reports whether dropping an option that holds an err must
// free heap. Since the err payload is now always boxed, that is the same
// question as errPayloadBoxed — the box itself is always freed.
//
// A `str` err payload (std's err module not linked) deliberately answers FALSE
// so the historical inline layout stays bit-for-bit unchanged.
func (c *codegen) errPayloadOwnsHeap() bool {
	return c.errPayloadBoxed()
}

// emitErrContentFree emits, into b, the instructions that free the heap the err
// payload at `ptr` (a `<errLT>*`) owns. It does NOT free the payload's own
// storage — inline in the slot it belongs to the option, boxed it is freed
// separately by the caller — which is exactly the contract
// emitOptionPayloadContentFree has for the ok payload.
//
// Register names are prefixed so the ok branch and the err branch of the same
// helper function cannot collide.
func (c *codegen) emitErrContentFree(b *strings.Builder, ptr string) {
	errLT := c.errPayloadLT()
	switch {
	case errLT == "%str-long":
		// Historical err payload: an inline %str-long message.
		b.WriteString(fmt.Sprintf("  %%efv = load %%str-long, %%str-long* %s\n", ptr))
		b.WriteString("  call void @str_free(%str-long %efv)\n")
	default:
		if k := c.errPayloadKey(); k != "" && (c.mod.StructHasPtrFields(k) || c.mod.StructHasOwnedLeafFields(k)) {
			c.emitStructDropHelper(errLT, k)
			b.WriteString(fmt.Sprintf("  call void @%s(%s* %s)\n", structDropName(errLT), errLT, ptr))
		}
	}
}

// emitErrContentClone is emitErrContentFree read backwards: it gives the err
// payload at dstPtr its own heap, copying what srcPtr points at. Both are
// `<errLT>*`. A clone that stopped short here would leave two options freeing
// one message buffer; one that went further would leak.
func (c *codegen) emitErrContentClone(b *strings.Builder, dstPtr, srcPtr string) {
	errLT := c.errPayloadLT()
	switch {
	case errLT == "%str-long":
		b.WriteString(fmt.Sprintf("  %%ecv = load %%str-long, %%str-long* %s\n", srcPtr))
		b.WriteString("  %ecc = call %str-long @str_clone(%str-long %ecv)\n")
		b.WriteString(fmt.Sprintf("  store %%str-long %%ecc, %%str-long* %s\n", dstPtr))
	default:
		if k := c.errPayloadKey(); k != "" && (c.mod.StructHasPtrFields(k) || c.mod.StructHasOwnedLeafFields(k)) {
			c.emitStructCloneHelper(errLT, k)
			b.WriteString(fmt.Sprintf("  call void @%s(%s* %s, %s* %s)\n", structCloneName(errLT), errLT, dstPtr, errLT, srcPtr))
		}
	}
}

// emitErrMsgGlobal lazily emits (once per module) a `%str-long` constant holding
// text and returns its LLVM global name. cap is 0, so the structured-error drop
// and clone helpers treat it as a read-only constant — str_free skips it and
// str_clone either shares it or makes a private copy, never double-frees it.
// That is exactly right for a diagnostic baked into the binary.
func (c *codegen) emitErrMsgGlobal(name, text string) string {
	if c.errMsgGlobals[name] {
		return "@" + name
	}
	var lit strings.Builder
	for i := 0; i < len(text); i++ {
		fmt.Fprintf(&lit, "\\%02X", text[i])
	}
	bytesName := name + "_b"
	c.extraGlobals = append(c.extraGlobals,
		fmt.Sprintf("@%s = private unnamed_addr constant [%d x i8] c\"%s\"\n", bytesName, len(text), lit.String()),
		fmt.Sprintf("@%s = private unnamed_addr constant %%str-long { i32 %d, i32 0, ptr @%s }\n", name, len(text), bytesName))
	c.errMsgGlobals[name] = true
	return "@" + name
}

// emitArithErrBox stores a freshly-built structured err.err as a tag-2 option
// payload in optSlot. It is the codegen side of the recoverable-arithmetic
// error: integer division/remainder by zero and signed overflow both surface as
// an err option, and since the err payload is now std's structured err.err (not
// a bare string), the recoverable path must build one — the same value
// `err('msg')` would have produced, minus the file/line/col the compiler cannot
// recover here (those are only known at a `err(...)` call site, not inside the
// generated guard).
//
// msgConst is the `%str-long` global for the diagnostic, codeVal the `code`
// discriminant (must stay in sync with src/std/err.no's `code` enum: ok=0,
// not-found=1, permission=2, io=3, timeout=4, parse=5, invalid=6, overflow=7,
// unknown=8). file/line/col are left empty because the error is synthetic.
func (c *codegen) emitArithErrBox(optSlot, declLT, msgConst string, codeVal int64) {
	errLT := c.errPayloadLT()
	if errLT == "" || errLT == "%str-long" {
		// No structured err payload in this compilation (std's err module not
		// linked): errPayloadRaw() falls back to "str", so errLT is %str-long.
		// Keep the historical inline behaviour — a tag-2 option whose payload
		// is whatever the ok-side computation produced — for BOTH the
		// unresolvable and the %str-long case. Writing the 5-field err.err
		// layout (i64 code / 3x str-long / i64 line/col) into a 16-byte
		// %str-long would clobber len+cap with an i64 code and overflow past
		// the struct on fields 3/4; errPayloadBoxed() already says this world
		// is inline, so the box path must agree. R6's descriptor lint caught
		// the old missing branch as a real header write, not a false positive.
		c.optStoreTag(optSlot, declLT, 2)
		return
	}
	c.loadSeq++
	sa := fmt.Sprintf("%%erbx.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", sa, errLT)
	c.loadSeq++
	cg := fmt.Sprintf("%%ercg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", cg, errLT, errLT, sa)
	fmt.Fprintf(c.sb, "  store i64 %d, i64* %s\n", codeVal, cg)
	c.loadSeq++
	mg := fmt.Sprintf("%%ermg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 1\n", mg, errLT, errLT, sa)
	c.loadSeq++
	mv := fmt.Sprintf("%%ermv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %%str-long, %%str-long* %s\n", mv, msgConst)
	fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", mv, mg)
	c.loadSeq++
	fg := fmt.Sprintf("%%erfg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 2\n", fg, errLT, errLT, sa)
	c.loadSeq++
	fv := fmt.Sprintf("%%erfv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %%str-long, %%str-long* %s\n", fv, msgConst)
	fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", fv, fg)
	c.loadSeq++
	lg := fmt.Sprintf("%%erlg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 3\n", lg, errLT, errLT, sa)
	fmt.Fprintf(c.sb, "  store i64 0, i64* %s\n", lg)
	c.loadSeq++
	clg := fmt.Sprintf("%%erclg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 4\n", clg, errLT, errLT, sa)
	fmt.Fprintf(c.sb, "  store i64 0, i64* %s\n", clg)
	// Heap-box the struct — the err payload is ALWAYS boxed (errPayloadBoxed),
	// because "always" is the only answer the write side, the drop side and the
	// clone side can share — and record the box pointer in word 0 of the payload
	// area under tag 2. The box is freed by
	// emitOptionDropHelper's err branch and deep-copied by the clone helper; the
	// message constant (cap=0) is shared, not owned.
	c.optStoreBoxedPayload(optSlot, declLT, 2, errLT, sa)
}

// llvmTypeSizeUpper returns a value >= sizeof(lt), or (0, false) when the size
// cannot be determined. It is an UPPER BOUND on purpose: struct fields are
// rounded up to 8 bytes each, so alignment padding can never make the real
// size exceed the answer. Under-estimating here would be the dangerous
// direction — it would let a payload be stored inline past the end of the slot.
func (c *codegen) llvmTypeSizeUpper(lt string, visited map[string]bool) (int64, bool) {
	if n, ok := mirScalarByteSize[lt]; ok {
		return n, true
	}
	if strings.HasSuffix(lt, "*") {
		return 8, true
	}
	switch lt {
	case "%str-long":
		return 16, true // { i32 len, i32 cap, i8* data }
	case "%vec":
		return 16, true // { i32 len, i32 cap, i64 data(ptrtoint) }
	case "%txt":
		return 256, true
	}
	// Fixed array: [N x T] -> N * sizeof(T).
	if strings.HasPrefix(lt, "[") {
		inner := lt[1:strings.LastIndex(lt, "]")]
		xIdx := strings.Index(inner, " x ")
		if xIdx < 0 {
			return 0, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(inner[:xIdx]), 10, 64)
		if err != nil {
			return 0, false
		}
		esz, ok := c.llvmTypeSizeUpper(inner[xIdx+3:], visited)
		if !ok {
			return 0, false
		}
		return n * esz, true
	}
	if strings.HasPrefix(lt, "%") {
		name := lt[1:]
		if visited[name] {
			return 0, false // recursive struct — size unknown, so BOX it
		}
		visited[name] = true
		structKey := c.structKeyOf(unsanitize(name))
		if structKey == "" {
			structKey = unsanitize(name)
		}
		fields, ok := c.mod.StructFields[structKey]
		if !ok {
			fields, ok = c.mod.StructFields[name]
		}
		if !ok {
			if k := c.sanitizedStructKey(name); k != "" {
				fields, ok = c.mod.StructFields[k]
			}
		}
		if !ok {
			return 0, false
		}
		var total int64
		for _, f := range fields {
			if c.fieldIsPointer(f) {
				total += 8
				continue
			}
			fsz, ok := c.llvmTypeSizeUpper(c.nolangTypeToLLVM(f.TypeRaw), visited)
			if !ok {
				return 0, false
			}
			total += (fsz + 7) &^ 7 // round up: an over-estimate is safe
		}
		return total, true
	}
	return 0, false
}

// optBaseI8 returns an i8* register pointing at the option struct stored at
// optSlot (a `%option_<key>*`). Every option access below is expressed as a
// byte offset from here, because the struct's field offsets are fixed
// (0 = tag, 8 = payload) while its type name is per-payload.
func (c *codegen) optBaseI8(optSlot, declLT string) string {
	c.loadSeq++
	r := fmt.Sprintf("%%osb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", r, c.optLayoutOfPayload(declLT).LLVM, optSlot)
	return r
}

// optPayloadI8 returns an i8* register pointing at the payload area of the
// option stored at optSlot — byte offset 8, past the one-byte tag and its
// padding.
func (c *codegen) optPayloadI8(optSlot, declLT string) string {
	c.loadSeq++
	r := fmt.Sprintf("%%osl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds i8, i8* %s, i64 %d\n", r, c.optBaseI8(optSlot, declLT), optionPayloadOffset)
	return r
}

// optLoadTag loads the option's discriminant out of optSlot as an i64 (the tag
// is one byte on disk; every comparison in this file is against an i64, so the
// widening happens here once).
func (c *codegen) optLoadTag(optSlot, declLT string) string {
	c.loadSeq++
	raw := fmt.Sprintf("%%otp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", raw, c.optBaseI8(optSlot, declLT))
	c.loadSeq++
	t := fmt.Sprintf("%%otg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", t, raw)
	return t
}

// optStoreTag stores `tag` with a fully zeroed payload area into optSlot. Every
// payload store must be preceded by this: it clears the bytes of any previous,
// longer payload so a later read of a shorter type cannot see stale data.
func (c *codegen) optStoreTag(optSlot, declLT string, tag int64) {
	lay := c.optLayoutOfPayload(declLT)
	fmt.Fprintf(c.sb, "  store %s { i8 %d, %s zeroinitializer }, %s* %s\n", lay.LLVM, tag, lay.SlotLT, lay.LLVM, optSlot)
}

// optStoreTagValue overwrites only the discriminant of an option already
// initialized by optStoreTag. It is used by recoverable arithmetic whose tag is
// selected at runtime (for example division by zero -> err).
func (c *codegen) optStoreTagValue(optSlot, declLT, tagValue string) {
	c.loadSeq++
	tv := fmt.Sprintf("%%ots.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", tv, tagValue)
	fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", tv, c.optBaseI8(optSlot, declLT))
}

// optSpill materialises a by-value option register into a fresh stack slot and
// returns the slot. Needed wherever an option arrives as an SSA value (a call
// result, a load) but the payload must be addressed by pointer.
func (c *codegen) optSpill(val, declLT string) string {
	lt := c.optLayoutOfPayload(declLT).LLVM
	c.loadSeq++
	s := fmt.Sprintf("%%ospi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", s, lt)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, val, lt, s)
	return s
}

// optSlotOfValue returns the `%option_<key>*` slot for an option held by MIR
// value v, spilling when v has no slot of its own. The option's payload type —
// and therefore its slot type — comes from the value's own MIR type, which is
// what makes this call site need no extra argument.
func (c *codegen) optSlotOfValue(v ValueID) string {
	if s := c.valSlot[v]; s != "" {
		return s
	}
	declLT := c.optDeclLTOfValue(v)
	_, val := c.loadVal(v)
	if val == "" {
		return ""
	}
	return c.optSpill(val, declLT)
}

// optDeclLTOfLLVM maps an emitted `%option_<key>` type name back to the payload
// LLVM type it wraps.
func (c *codegen) optDeclLTOfLLVM(lt string) string {
	if lay := c.optLayoutOfLLVM(lt); lay != nil {
		return lay.PayloadLT
	}
	return "i64"
}

// optDeclLTOfValue returns the payload LLVM type of an option-typed MIR value,
// falling back to the least-surprising word type when it cannot be resolved.
func (c *codegen) optDeclLTOfValue(v ValueID) string {
	if t := c.mod.Value(v); t != nil {
		if ty := c.mod.Type(t.Type); ty != nil && ty.Kind == KindOption && ty.T != nil && ty.T.IsOption() && ty.T.Elem != nil {
			if lay := c.optLayoutOfElem(ty.T.ElemRaw()); lay != nil {
				return lay.PayloadLT
			}
		}
	}
	return "i64"
}

// optPayloadAddr returns an i8* register holding the address of the option's
// payload bytes for a payload being read as `payloadLT`.
//
// STORAGE CLASS IS A PROPERTY OF THE PAYLOAD TYPE, NOT OF THE TAG
// ---------------------------------------------------------------
// A payload is inline when sizeof(payloadLT) <= the slot, and boxed otherwise.
// That is a compile-time fact here: `payloadLT` is the type the caller wants to
// read, and it is exactly the type that was stored, so the size test decides
// the storage class with no tag check. This matters because err payloads are
// NOT always inline any more: an err message is a 16-byte %str-long, so once
// the slot is configured below 16 ("option-payload-inline-threshold < 16") err uses a
// pointer too.
//
// WHAT THE RUNTIME `select` IS FOR
// --------------------------------
// Only "was a box actually allocated?" is a runtime question. Nothing is boxed
// for nil, nor for a bare `err()` with no message, and in both cases the slot
// is zero — so `slot[0] == 0` selects the zero constant. Testing `tag == 0`
// instead would be wrong twice over: it would miss a boxed err message, and it
// would hand back an inline err message's first 8 bytes as a pointer.
//
// WHY THE NON-BOXED SIDE IS A GLOBAL AND NOT THE SLOT
// ---------------------------------------------------
// A boxed payload is by definition LARGER THAN THE SLOT, so reading it from the
// slot is an out-of-bounds `getelementptr inbounds` — undefined behaviour on
// exactly the branch where the box pointer is garbage. LLVM exploits it: SROA
// turns the `select` into a branch, concludes the out-of-bounds side cannot
// happen, and HOISTS THE LOAD above the branch. At -O0 the program is fine;
// after `opt` it dereferences the err message's length field as a pointer and
// dies (tests/fs-error-simple.no, tests/sse.no — both SEGFAULT only
// in the optimized build). A zero-filled global of the payload's own type keeps
// both sides of the select valid and in-bounds, so there is nothing to
// speculate.
// optPayloadAddr treats the declared payload and the type being read as the
// same thing — the common case. See optPayloadAddrAs.
func (c *codegen) optPayloadAddr(optSlot, readLT string) string {
	return c.optPayloadAddrAs(optSlot, readLT, readLT)
}

// optPayloadAddrAs is the general form: `declaredLT` is the option's declared
// element as lowered to LLVM, `readLT` is the type the CALLER wants to read out
// of the slot. They differ for the err-message type pun (readLT = %str-long out
// of an option declared `?i64`, say).
// vecCloneMaxDepth bounds the recursion in vecDeepClone for a slice of slices.
// The element's own element type is only knowable one level at a time, so a
// self-referential type would otherwise recurse forever. Past the limit the
// innermost level degrades to a plain memcpy of its backing store, which is
// what the pre-existing code did anyway.
const vecCloneMaxDepth = 4

// optSliceElemType returns the MIR type ID of the ELEMENT of the option's
// declared slice element — `?[]str` -> `str`, `?[][]i64` -> `[]i64` — or NoType
// when the option does not wrap a slice/array.
func (c *codegen) optSliceElemType(v ValueID) TypeID {
	val := c.mod.Value(v)
	if val == nil {
		return NoType
	}
	t := c.mod.Type(val.Type)
	if t == nil || t.Kind != KindOption || t.Elem == NoType {
		return NoType
	}
	inner := c.mod.Type(t.Elem)
	if inner == nil || inner.Elem == NoType {
		return NoType
	}
	return inner.Elem
}

// sliceElemTypeOfRaw resolves the ELEMENT TypeID of a slice RAW type — "[]i64"
// -> i64, "[][]str" -> []str. Returns NoType when elemRaw is not an interned
// slice.
//
// It exists because vecDeepClone / vecDeepFree are specialised on the ELEMENT
// type, while the option clone/drop helpers hold only the option's element RAW
// string. Passing that raw string's OWN TypeID instead (the slice type) is the
// tempting mistake: vecDeepClone would then clone a `[]([]T)` — 24 bytes per
// element plus a recursive per-element clone — and walk off the end of a real
// `[]T` buffer.
func (c *codegen) sliceElemTypeOfRaw(elemRaw string) TypeID {
	if sid := c.mod.TypeMap[elemRaw]; sid != NoType {
		if st := c.mod.Type(sid); st != nil {
			return st.Elem
		}
	}
	return NoType
}

// ownedLeafCloneFunc is the single type-dispatch point for cloning an owned
// leaf stored inline in a struct/option/container. Keep clone and drop dispatch
// paired: a %str-long uses the scalar helpers, while a %vec field must be
// specialised on its element type so nested owned elements are copied too.
func (c *codegen) ownedLeafCloneFunc(ty *Type) string {
	return c.ownedLeafCloneFuncAtDepth(ty, 0)
}

func (c *codegen) ownedLeafCloneFuncAtDepth(ty *Type, depth int) string {
	if ty == nil || !ty.Owned {
		return ""
	}
	switch ty.Kind {
	case KindStr:
		return "@str_clone"
	case KindSlice:
		if ty.Elem != NoType {
			return c.vecDeepClone(ty.Elem, depth)
		}
	}
	return ""
}

// ownedLeafFreeFunc is the exact free-side mirror of ownedLeafCloneFunc.
func (c *codegen) ownedLeafFreeFunc(ty *Type) string {
	return c.ownedLeafFreeFuncAtDepth(ty, 0)
}

func (c *codegen) ownedLeafFreeFuncAtDepth(ty *Type, depth int) string {
	if ty == nil || !ty.Owned {
		return ""
	}
	switch ty.Kind {
	case KindStr:
		return "@str_free"
	case KindSlice:
		if ty.Elem != NoType {
			return c.vecDeepFree(ty.Elem, depth)
		}
	}
	return ""
}

// vecElemStructKey returns the StructFields key when a slice's element type is a
// USER struct that owns heap leaves (inline `str`/`%vec` fields), else "". Such
// an element cannot be cloned by the flat memcpy alone: the copy's leaf fields
// ALIAS the source's blocks, so `b = a` followed by a field write through b (or a
// later drop of either side) frees a block the other side still reads — the
// trace/BPT trap seen in tests/mem-safety/nested-container-clone.no's []person
// case. vecDeepClone therefore deep-copies each such element through the
// pointer-ABI @__nolang_struct_clone_<T> (emitStructCloneHelper), which mirrors
// @__nolang_drop_<T>. ownedLeafCloneFuncAtDepth is value-ABI (str and %vec only)
// and stays "" for a struct, so this decision is made on the container side.
func (c *codegen) vecElemStructKey(t *Type, elemLT string) string {
	if t == nil || t.Kind != KindStruct || elemLT == "" || isBuiltinContainerLT(elemLT) {
		return ""
	}
	if k := c.structKeyOfLLVM(elemLT); k != "" && c.mod.StructHasOwnedLeafFields(k) {
		return k
	}
	return ""
}

func (c *codegen) ownedLeafCloneCall(result, source string, ty *Type) string {
	fn := c.ownedLeafCloneFunc(ty)
	if fn == "" {
		return ""
	}
	lt := c.llvmTypeOf(ty)
	return fmt.Sprintf("  %s = call %s %s(%s %s)\n", result, lt, fn, lt, source)
}

func (c *codegen) ownedLeafDropCall(source string, ty *Type) string {
	fn := c.ownedLeafFreeFunc(ty)
	if fn == "" {
		return ""
	}
	lt := c.llvmTypeOf(ty)
	return fmt.Sprintf("call void %s(%s %s)", fn, lt, source)
}

// ownedLeafStoreCloneCall is the clone used when STORING an owned leaf into a
// struct field. For a slice it must preserve capacity: the RHS may be a
// caller-supplied buffer whose cap (not len) is what the receiver later reads
// into — bufio.reader.init's `r.buf = buf` receives `with-cap(64)` at len 0,
// and reader.fill does `fs.read(fd, buf, buf.cap)`. The value-list clone
// (vecDeepClone) clamps cap to len and returns {0,0,0} for an empty buffer,
// which turned every fill() into a 0-byte read and broke bufio correctness.
// This is the same cap-preserving helper cloneIfBorrowedParamSlice uses on the
// non-owned-leaf store path, so both paths agree on slice store semantics.
// Non-slice leaves (str) keep the ordinary owned-leaf clone.
func (c *codegen) ownedLeafStoreCloneCall(result, source string, ty *Type) string {
	if ty != nil && ty.Owned && ty.Kind == KindSlice && ty.Elem != NoType {
		fn := c.vecBufClone(ty.Elem, 0)
		if fn == "" {
			return ""
		}
		lt := c.llvmTypeOf(ty)
		return fmt.Sprintf("  %s = call %s %s(%s %s)\n", result, lt, fn, lt, source)
	}
	return c.ownedLeafCloneCall(result, source, ty)
}

// emitOwnedLeafFieldStore clones an owned leaf before replacing the existing
// field value, then frees the old leaf with the matching type-dispatched helper.
// The caller must pass the declared field LLVM type; an RHS-derived type alone
// is insufficient because all slices share the same LLVM descriptor type.
func (c *codegen) emitOwnedLeafFieldStore(structKey string, idx int, fieldLT, valLT, valV, fieldAddr string) bool {
	if fieldLT != valLT || !c.mod.StructFieldIsOwnedLeaf(structKey, idx) {
		return false
	}
	field, ok := c.fieldAt(structKey, idx)
	if !ok {
		return false
	}
	ty := c.mod.Type(c.mod.internType(field.TypeRaw))
	cloneFn := c.ownedLeafCloneFunc(ty)
	freeFn := c.ownedLeafFreeFunc(ty)
	if cloneFn == "" || freeFn == "" {
		return false
	}
	old := c.treg("olf")
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", old, fieldLT, fieldLT, fieldAddr)
	cloned := c.treg("olc")
	call := c.ownedLeafStoreCloneCall(cloned, valV, ty)
	if call == "" {
		return false
	}
	c.sb.WriteString(call)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, cloned, fieldLT, fieldAddr)
	if drop := c.ownedLeafDropCall(old, ty); drop != "" {
		c.sb.WriteString("  " + drop + "\n")
	}
	return true
}

// vecDeepClone emits (once per element type and depth) a helper that deep-copies
// a %vec, and returns its @name. It returns "" when the element type is unknown,
// in which case the caller keeps its old behaviour rather than emitting a call
// to something half-typed.
//
// A %vec is type-erased ({i64 len, i64 cap, i64 data}), so `len * sizeof(elem)`
// and "does an element own heap memory?" are both answerable only from the MIR
// element type. That is what the helper is specialised on, and why it is one
// function per element type rather than a single generic one.
//
// The copy is:
//   - a fresh malloc of len*sizeof(elem) plus a memcpy of the backing store, so
//     the destination never aliases the source's buffer; and
//   - for element types that themselves own heap memory, a per-element fix-up
//     of the freshly memcpy'd copy: @str_clone for a `str` element, a recursive
//     call for a nested slice. Without it the copy's elements would still point
//     at the source's per-element buffers and the same double free would happen
//     one level down.
//
// cap is set to len: the copy holds exactly the elements it was given, and the
// next push grows it.
func (c *codegen) vecDeepClone(elemType TypeID, depth int) string {
	t := c.mod.Type(elemType)
	if t == nil {
		return ""
	}
	elemLT := c.llvmTypeOf(t)
	if elemLT == "" {
		return ""
	}
	fn := fmt.Sprintf("__nolang_vec_clone_%d_%d", elemType, depth)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	// What has to happen to each element AFTER the memcpy, decided once here.
	// "" means the memcpy was the whole copy (scalars, POD structs).
	perElem := ""
	if depth < vecCloneMaxDepth {
		perElem = c.ownedLeafCloneFuncAtDepth(t, depth+1)
	}
	// A struct element that owns heap leaves needs a per-element pointer-ABI deep
	// copy (the flat memcpy would alias its leaves — see vecElemStructKey).
	structKey := ""
	if depth < vecCloneMaxDepth {
		if k := c.vecElemStructKey(t, elemLT); k != "" {
			structKey = k
			c.emitStructCloneHelper(elemLT, k)
		}
	}
	// Tagged enums use a pointer-ABI, tag-switched cloner. The value-ABI
	// ownedLeafCloneFuncAtDepth path cannot express it, so traverse the freshly
	// copied elements explicitly and clone each live variant's owned fields.
	enumClone := ""
	if depth < vecCloneMaxDepth && t.Kind == KindEnum && c.mod.enumPayloadCloneable(t) {
		c.emitEnumCloneHelper(c.mod.TaggedEnums[t.Raw], elemLT)
		enumClone = enumCloneName(elemLT)
	}

	b := &strings.Builder{}
	fmt.Fprintf(b, "define %%vec @%s(%%vec %%v) {\n", fn)
	b.WriteString("entry:\n")
	b.WriteString("  %len32 = extractvalue %vec %v, 0\n")
	b.WriteString("  %len = zext i32 %len32 to i64\n")
	b.WriteString("  %data = extractvalue %vec %v, 2\n")
	// A slice that was never pushed to has data == 0; cloning it must not
	// malloc(0) and must not hand back the source's (null) pointer.
	b.WriteString("  %hasdata = icmp ne ptr %data, null\n")
	b.WriteString("  %nonempty = icmp ugt i64 %len, 0\n")
	b.WriteString("  %do = and i1 %hasdata, %nonempty\n")
	b.WriteString("  br i1 %do, label %cp, label %none\n")
	b.WriteString("none:\n")
	b.WriteString("  ret %vec { i32 0, i32 0, i8* null }\n")
	b.WriteString("cp:\n")
	fmt.Fprintf(b, "  %%es = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", elemLT)
	b.WriteString("  %bytes = mul i64 %len, %es\n")
	b.WriteString("  %newp = call i8* @nolang_rc_alloc(i64 %bytes)\n")
	b.WriteString("  call void @llvm.memcpy.p0.p0.i64(ptr %newp, ptr %data, i64 %bytes, i1 false)\n")
	if enumClone != "" {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cp ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%nep = getelementptr inbounds %s, ptr %%newp, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%oep = getelementptr inbounds %s, ptr %%data, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  call void @%s(%s* %%nep, %s* %%oep)\n", enumClone, elemLT, elemLT)
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
	} else if structKey != "" {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cp ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%nep = getelementptr inbounds %s, ptr %%newp, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%oep = getelementptr inbounds %s, ptr %%data, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  call void @%s(%s* %%nep, %s* %%oep)\n", structCloneName(elemLT), elemLT, elemLT)
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
	} else if perElem == "" {
		b.WriteString("  br label %fin\n")
	} else {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cp ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%ep = getelementptr inbounds %s, ptr %%newp, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%ev = load %s, ptr %%ep\n", elemLT)
		fmt.Fprintf(b, "  %%cv = call %s %s(%s %%ev)\n", elemLT, perElem, elemLT)
		fmt.Fprintf(b, "  store %s %%cv, ptr %%ep\n", elemLT)
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
	}
	b.WriteString("fin:\n")
	b.WriteString("  %r0 = insertvalue %vec undef, i32 %len32, 0\n")
	b.WriteString("  %r1 = insertvalue %vec %r0, i32 %len32, 1\n")
	b.WriteString("  %r2 = insertvalue %vec %r1, i8* %newp, 2\n")
	b.WriteString("  ret %vec %r2\n}\n")
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// vecDeepEq emits (once per element type and depth) a helper that compares two
// %vec values STRUCTURALLY, and returns its @name ("" when the element type is
// unknown, in which case the caller keeps its old behaviour).
//
// `a == b` on two slices used to fall through emitCmp's generic integer path,
// which LLVM rejects outright — "icmp requires integer operands" — because a
// %vec is the aggregate {i64 len, i64 cap, i64 data}. So `a == b` on `[]i64` did
// not compile at all, and the same comparison reached through an element read
// (`aa[i] == bb[i]` on `[][]i64`) failed identically. Both now go through this
// helper.
//
// The comparison is: equal lengths AND equal elements. An element that itself
// owns heap memory (`str`, a nested slice) is compared by CONTENT — @str_eq for
// a string, a recursive call for a slice. A flat memcmp would compare their
// data POINTERS and report two equal strings as different, which is exactly the
// silent-wrong-answer failure mode this codebase keeps hitting. Everything else
// (i64, f64, char, byte, POD structs) has value semantics under memcmp.
//
// The empty-slice case needs no special handling: two zero-length slices are
// equal regardless of their (possibly null) data pointers, and memcmp with a
// zero byte count never dereferences them.
func (c *codegen) vecDeepEq(elemType TypeID, depth int) string {
	t := c.mod.Type(elemType)
	if t == nil {
		return ""
	}
	elemLT := c.llvmTypeOf(t)
	if elemLT == "" {
		return ""
	}
	fn := fmt.Sprintf("__nolang_vec_eq_%d_%d", elemType, depth)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	// Per-element comparison, "" when memcmp over the whole buffer is the
	// answer (every element type with plain value semantics).
	elemEq := ""
	if depth < vecCloneMaxDepth {
		switch {
		case elemLT == "%str-long":
			c.decl("declare i1 @str_eq(%str-long, %str-long)")
			elemEq = "@str_eq"
		case t.Kind == KindSlice:
			elemEq = c.vecDeepEq(t.Elem, depth+1)
		}
	}
	if elemEq == "" {
		c.decl(memcmpDecl())
	}

	b := &strings.Builder{}
	fmt.Fprintf(b, "define i1 @%s(%%vec %%a, %%vec %%b) {\n", fn)
	b.WriteString("entry:\n")
	b.WriteString("  %la32 = extractvalue %vec %a, 0\n")
	b.WriteString("  %la = zext i32 %la32 to i64\n")
	b.WriteString("  %lb32 = extractvalue %vec %b, 0\n")
	b.WriteString("  %lb = zext i32 %lb32 to i64\n")
	b.WriteString("  %leneq = icmp eq i64 %la, %lb\n")
	b.WriteString("  br i1 %leneq, label %cmp, label %no\n")
	b.WriteString("cmp:\n")
	b.WriteString("  %pa = extractvalue %vec %a, 2\n")
	b.WriteString("  %pb = extractvalue %vec %b, 2\n")
	if elemEq == "" {
		fmt.Fprintf(b, "  %%es = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", elemLT)
		b.WriteString("  %bytes = mul i64 %la, %es\n")
		fmt.Fprintf(b, "  %%mr = call i32 @%s(ptr %%pa, ptr %%pb, i64 %%bytes)\n", libcSizedName("memcmp"))
		b.WriteString("  %same = icmp eq i32 %mr, 0\n")
		b.WriteString("  ret i1 %same\n")
	} else {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cmp ], [ %inext, %next ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %la\n")
		b.WriteString("  br i1 %more, label %body, label %yes\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%eap = getelementptr inbounds %s, ptr %%pa, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%ea = load %s, ptr %%eap\n", elemLT)
		fmt.Fprintf(b, "  %%ebp = getelementptr inbounds %s, ptr %%pb, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%eb = load %s, ptr %%ebp\n", elemLT)
		fmt.Fprintf(b, "  %%eeq = call i1 %s(%s %%ea, %s %%eb)\n", elemEq, elemLT, elemLT)
		b.WriteString("  br i1 %eeq, label %next, label %no\n")
		b.WriteString("next:\n")
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
		b.WriteString("yes:\n")
		b.WriteString("  ret i1 true\n")
	}
	b.WriteString("no:\n")
	b.WriteString("  ret i1 false\n}\n")
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// vecBufClone is vecDeepClone's BUFFER twin, used for Inst.BufClone clones:
// it allocates cap*elem bytes (not len*), copies the len live elements, and
// returns {len, cap, newdata} with both counters intact. A capacity-backed
// slice handed across a frame boundary (bufio.reader.init's `with-cap(64)`
// buffer) must stay a cap-64 buffer the receiver can read into; the
// value-list clone clamps cap to len and — for an empty buffer — takes the
// `none` arm entirely and returns {0,0,0}, which turned every later
// fs.read(fd, buf, buf.cap) into a 0-byte read.
//
// The `do` test keys on data alone: a buffer with len==0 but a live backing
// store still has to be copied (allocating cap bytes), whereas the value-list
// helper could throw the empty case away.
func (c *codegen) vecBufClone(elemType TypeID, depth int) string {
	t := c.mod.Type(elemType)
	if t == nil {
		return ""
	}
	elemLT := c.llvmTypeOf(t)
	if elemLT == "" {
		return ""
	}
	fn := fmt.Sprintf("__nolang_vec_bufclone_%d_%d", elemType, depth)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	perElem := ""
	if depth < vecCloneMaxDepth {
		perElem = c.ownedLeafCloneFuncAtDepth(t, depth+1)
	}
	// A struct element that owns heap leaves needs the same per-element
	// pointer-ABI deep copy as vecDeepClone: the flat memcpy alone leaves the
	// copy's str/%vec fields aliasing the source's blocks. The cap-preserving
	// store path switched owned %vec leaf fields from vecDeepClone to
	// vecBufClone; without this branch a field like parser's `tokens []token`
	// became a shallow copy and the source's drop freed the shared leaves out
	// from under the receiver (double free / trace trap on v0.4.83+).
	structKey := ""
	if depth < vecCloneMaxDepth {
		if k := c.vecElemStructKey(t, elemLT); k != "" {
			structKey = k
			c.emitStructCloneHelper(elemLT, k)
		}
	}
	enumClone := ""
	if depth < vecCloneMaxDepth && t.Kind == KindEnum && c.mod.enumPayloadCloneable(t) {
		c.emitEnumCloneHelper(c.mod.TaggedEnums[t.Raw], elemLT)
		enumClone = enumCloneName(elemLT)
	}

	b := &strings.Builder{}
	fmt.Fprintf(b, "define %%vec @%s(%%vec %%v) {\n", fn)
	b.WriteString("entry:\n")
	b.WriteString("  %len32 = extractvalue %vec %v, 0\n")
	b.WriteString("  %len = zext i32 %len32 to i64\n")
	b.WriteString("  %cap32 = extractvalue %vec %v, 1\n")
	b.WriteString("  %cap = zext i32 %cap32 to i64\n")
	b.WriteString("  %data = extractvalue %vec %v, 2\n")
	// An ARRAY-BACKED VIEW (`buf [128]i64` passed as `[]t`, set.init's buffer)
	// carries cap == 0 with all 128 elements live behind data. Allocating on
	// cap alone would malloc 0 bytes and then memcpy len*es into it — a silent
	// heap overflow (measured: set.no spun and the runner killed the test).
	// The store therefore holds max(cap, len) element slots.
	b.WriteString("  %gt = icmp ugt i64 %cap, %len\n")
	b.WriteString("  %sz = select i1 %gt, i64 %cap, i64 %len\n")
	b.WriteString("  %hasdata = icmp ne ptr %data, null\n")
	b.WriteString("  br i1 %hasdata, label %cp, label %none\n")
	b.WriteString("none:\n")
	b.WriteString("  ret %vec %v\n")
	b.WriteString("cp:\n")
	fmt.Fprintf(b, "  %%es = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", elemLT)
	b.WriteString("  %bytes = mul i64 %sz, %es\n")
	b.WriteString("  %copy = mul i64 %len, %es\n")
	b.WriteString("  %newp = call i8* @nolang_rc_alloc(i64 %bytes)\n")
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	b.WriteString("  call void @llvm.memset.p0i8.i64(i8* %newp, i8 0, i64 %bytes, i1 false)\n")
	b.WriteString("  call void @llvm.memcpy.p0.p0.i64(ptr %newp, ptr %data, i64 %copy, i1 false)\n")
	if enumClone != "" {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cp ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%ep = getelementptr inbounds %s, ptr %%newp, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%op = getelementptr inbounds %s, ptr %%data, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  call void @%s(%s* %%ep, %s* %%op)\n", enumClone, elemLT, elemLT)
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
	} else if structKey != "" {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cp ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%ep = getelementptr inbounds %s, ptr %%newp, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%op = getelementptr inbounds %s, ptr %%data, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  call void @%s(%s* %%ep, %s* %%op)\n", structCloneName(elemLT), elemLT, elemLT)
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
	} else if perElem == "" {
		b.WriteString("  br label %fin\n")
	} else {
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %cp ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%ep = getelementptr inbounds %s, ptr %%newp, i64 %%i\n", elemLT)
		fmt.Fprintf(b, "  %%ev = load %s, ptr %%ep\n", elemLT)
		fmt.Fprintf(b, "  %%cv = call %s %s(%s %%ev)\n", elemLT, perElem, elemLT)
		fmt.Fprintf(b, "  store %s %%cv, ptr %%ep\n", elemLT)
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
	}
	b.WriteString("fin:\n")
	b.WriteString("  %r0 = insertvalue %vec undef, i32 %len32, 0\n")
	b.WriteString("  %r1 = insertvalue %vec %r0, i32 %cap32, 1\n")
	b.WriteString("  %r2 = insertvalue %vec %r1, i8* %newp, 2\n")
	b.WriteString("  ret %vec %r2\n}\n")
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// vecElemNeedsDeepFree reports whether a slice's element type owns heap memory
// that the CONTAINER is responsible for releasing.
//
// It answers exactly the question vecDeepClone answers when it decides whether
// an element needs a per-element fix-up after the memcpy: `%str-long` (cloned
// with @str_clone) and `%vec` (recursively cloned) are the two element types a
// container is given its OWN copy of. Everything else (scalars, POD structs) is
// memcpy'd wholesale and owns nothing, so a shallow free is already complete.
//
// Keeping the two predicates in lockstep is what makes the pair sound: a
// container that was handed its own copy of an element must free that copy, and
// one that was not must not. If vecDeepClone ever learns a third element type,
// this must learn it too — a clone without a matching free leaks, and a free
// without a matching clone double-frees.
func (c *codegen) vecElemNeedsDeepFree(elemType TypeID) bool {
	t := c.mod.Type(elemType)
	if t == nil {
		return false
	}
	if t.Kind == KindEnum {
		return c.mod.enumPayloadFreeable(t)
	}
	// A user struct with owned str/%vec leaves is cloned element-by-element
	// by vecDeepClone (vecElemStructKey) and deep-freed by vecDeepFree's
	// structDrop branch. ownedLeafFreeFunc deliberately returns "" for
	// structs (it is the VALUE-ABI leaf dispatcher), so relying on it alone
	// made emitDrop take the shallow @vec_free path for []token / []sql-node
	// and leaked every cloned element leaf. Mirror the clone side here.
	if t.Kind == KindStruct && c.vecElemStructKey(t, c.llvmTypeOf(t)) != "" {
		return true
	}
	return c.ownedLeafFreeFunc(t) != ""
}

// vecDeepFree emits (once per element type and depth) a helper that deep-frees a
// %vec, and returns its @name. It is the exact counterpart of vecDeepClone: the
// clone gives a container its own copy of every owned element, so the drop has
// to release those copies, one level down at a time. A shallow @vec_free frees
// only the outer buffer and leaks one block per element.
//
// Measured before this existed (allocator accounting via malloc_zone_statistics,
// -O0 so no LICM, N = 100000):
//
//	a [][]i64 push loop     47 live blocks -> 100047  (+1 block, 32 B, per iter)
//	a []str  push loop  100047 live blocks -> 100047  (already leaked pre-header-ABI)
//
// The `[]str` column is the tell: the same mismatch was already there for
// `%str-long` elements, because emitBuiltinVecPush has always @str_clone'd them.
// The `%vec` element clone added by the header-ABI round simply extended an
// existing leak class to nested slices. Fixing it here fixes both.
//
// The guards mirror @vec_free EXACTLY and for the same reason: a borrowed VIEW
// (cap == 0) aliases storage the container does not own — a stack array, a
// string constant, another container's buffer — and must be skipped wholesale,
// elements included. Freeing a view's elements would free the owner's buffers.
func (c *codegen) vecDeepFree(elemType TypeID, depth int) string {
	t := c.mod.Type(elemType)
	if t == nil {
		return ""
	}
	elemLT := c.llvmTypeOf(t)
	if elemLT == "" {
		return ""
	}
	fn := fmt.Sprintf("__nolang_vec_free_%d_%d", elemType, depth)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	// What has to happen to each element BEFORE the outer buffer goes away,
	// decided once here. "" means the outer free is the whole drop.
	perElem := ""
	if depth < vecCloneMaxDepth {
		perElem = c.ownedLeafFreeFuncAtDepth(t, depth+1)
	}
	enumDrop := ""
	if depth < vecCloneMaxDepth && t.Kind == KindEnum && c.mod.enumPayloadFreeable(t) {
		c.emitEnumDropHelper(c.mod.TaggedEnums[t.Raw], elemLT)
		enumDrop = enumDropName(elemLT)
	}
	// STRUCT ELEMENTS: mirror vecDeepClone's vecElemStructKey branch. A[]struct
	// whose elements own inline str/%vec leaves is deep-copied element by element
	// with @__nolang_struct_clone_<T>; freeing only the outer buffer left every
	// cloned leaf behind (measured on nodb's []ast.sql-node: ~58 MB per 5000
	// DB.query calls after the vec-leaf opt-in). The struct destructor is the
	// exact twin of that clone helper, so call it on each element before the
	// outer buffer goes away.
	structDrop := ""
	if depth < vecCloneMaxDepth && t.Kind == KindStruct && c.vecElemStructKey(t, elemLT) != "" {
		key := c.vecElemStructKey(t, elemLT)
		c.emitStructDropHelper(elemLT, key)
		structDrop = structDropName(elemLT)
	}

	b := &strings.Builder{}
	fmt.Fprintf(b, "define void @%s(%%vec %%v) {\n", fn)
	b.WriteString("entry:\n")
	b.WriteString("  %cap32 = extractvalue %vec %v, 1\n")
	b.WriteString("  %cap = zext i32 %cap32 to i64\n")
	b.WriteString("  %cap0 = icmp eq i64 %cap, 0\n")
	b.WriteString("  br i1 %cap0, label %done, label %check\n")
	b.WriteString("check:\n")
	b.WriteString("  %ptr = extractvalue %vec %v, 2\n")
	b.WriteString("  %null = icmp eq ptr %ptr, null\n")
	b.WriteString("  br i1 %null, label %done, label %freeit\n")
	b.WriteString("freeit:\n")
	if enumDrop == "" && structDrop == "" && perElem == "" {
		b.WriteString("  call void @nolang_free(ptr %ptr)\n")
		b.WriteString("  br label %done\n")
	} else {
		// REFCOUNT-AWARE, and this is the whole point of the branch. Freeing
		// this buffer's CONTENTS is only sound when this drop is the LAST
		// reference to it. A borrow read (`a[0]` on a `[][]str`) retains the
		// element it hands out (§2.2), so the element buffer can be shared:
		// the container's drop and the borrow's drop both reach it. The
		// container's drop used to free the contents unconditionally and the
		// borrow's drop freed them again — measured as SIGTRAP / "pointer
		// being freed was not allocated" on tests/mem-safety/
		// nested-container-clone.no the moment an inline `?[]T` option started
		// freeing its payload. So: if rc > 1, release and STOP; the drop that
		// reaches rc == 0 frees the contents. rc == 1 (every unshared buffer,
		// i.e. the entire pre-existing corpus) is unchanged — it falls through
		// to `deep` and frees exactly what it freed before.
		//
		// The magic test mirrors @nolang_free / @nolang_rc_retain, and here it
		// is a SAFETY guard as well as a probe: a block with no header is not
		// one this compiler allocated (every owned buffer comes from
		// @nolang_rc_alloc — @str_clone and the vec clone/alloc paths all use
		// it), so it is either foreign or ALREADY FREED. Freeing it would
		// violate I6 ("never free memory this compiler did not allocate") and,
		// for an already-freed block, is a double free: the exact failure this
		// whole branch exists to prevent, reached through an alias whose
		// reference was never counted (a map value, whose `put` stores the
		// descriptor without retaining it — a known, documented, out-of-scope
		// gap; see §4.2(a)). Skip it instead of raw-freeing.
		fmt.Fprintf(b, "  %%shbase = getelementptr inbounds i8, ptr %%ptr, i64 %d\n", -nolangHeaderBytes())
		b.WriteString("  %shfp = getelementptr inbounds i8, ptr %shbase, i64 8\n")
		b.WriteString("  %shflags = load i64, ptr %shfp\n")
		fmt.Fprintf(b, "  %%shours = icmp eq i64 %%shflags, %d\n", nolangHdrMagic)
		b.WriteString("  br i1 %shours, label %shchk, label %done\n")
		b.WriteString("shchk:\n")
		b.WriteString("  %shrc = load i64, ptr %shbase\n")
		b.WriteString("  %shgt1 = icmp ugt i64 %shrc, 1\n")
		b.WriteString("  br i1 %shgt1, label %rel, label %deep\n")
		b.WriteString("rel:\n")
		b.WriteString("  call void @nolang_free(ptr %ptr)\n")
		b.WriteString("  br label %done\n")
		b.WriteString("deep:\n")
		b.WriteString("  %len32 = extractvalue %vec %v, 0\n")
		b.WriteString("  %len = zext i32 %len32 to i64\n")
		b.WriteString("  br label %lp\n")
		b.WriteString("lp:\n")
		b.WriteString("  %i = phi i64 [ 0, %deep ], [ %inext, %body ]\n")
		b.WriteString("  %more = icmp ult i64 %i, %len\n")
		b.WriteString("  br i1 %more, label %body, label %fin\n")
		b.WriteString("body:\n")
		fmt.Fprintf(b, "  %%ep = getelementptr inbounds %s, ptr %%ptr, i64 %%i\n", elemLT)
		if enumDrop != "" {
			fmt.Fprintf(b, "  call void @%s(%s* %%ep)\n", enumDrop, elemLT)
		} else if structDrop != "" {
			fmt.Fprintf(b, "  call void @%s(%s* %%ep)\n", structDrop, elemLT)
		} else {
			fmt.Fprintf(b, "  %%ev = load %s, ptr %%ep\n", elemLT)
			fmt.Fprintf(b, "  call void %s(%s %%ev)\n", perElem, elemLT)
		}
		b.WriteString("  %inext = add i64 %i, 1\n")
		b.WriteString("  br label %lp\n")
		b.WriteString("fin:\n")
		b.WriteString("  call void @nolang_free(ptr %ptr)\n")
		b.WriteString("  br label %done\n")
	}
	b.WriteString("done:\n")
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// chanDeepFree emits (once per channel element type) a helper that releases
// every element still queued in the ring before freeing the ring buffer and the
// control block. It is the channel counterpart of vecDeepFree: emitChanSend
// deep-clones owned payloads into the ring, so the channel owns those copies
// and its drop must free them. The generic @nolang_chan_free deliberately walks
// neither the elements nor the waiters; this helper keeps the same waiters
// check but adds the element walk.
//
// The ring traversal is exactly the inverse of @nolang_chan_send: len counts
// the queued elements, head is the read cursor, and (head + i) wraps at cap.
// Elements already taken by @nolang_chan_recv are no longer in [head, head+len),
// so they are not touched here — the receiver owns them now.
//
// Returns "" when the element owns no heap (scalar chan, POD struct): the
// caller then uses the generic @nolang_chan_free, which frees only the ring.
func (c *codegen) chanDeepFree(elemType TypeID) string {
	t := c.mod.Type(elemType)
	if t == nil {
		return ""
	}
	elemLT := c.llvmTypeOf(t)
	if elemLT == "" || elemLT == "void" {
		return ""
	}

	// One destructor per element, decided here: value-ABI for str / nested
	// owned leaves, pointer-ABI for enums with a freeable payload. Nothing
	// here retains the ring's clones, so no refcount guard is needed (unlike
	// vecDeepFree, which must skip borrowed views whose elements are shared).
	perElemFree := ""
	enumFree := ""
	if t.Kind == KindEnum && c.mod.enumPayloadFreeable(t) {
		c.emitEnumDropHelper(c.mod.TaggedEnums[t.Raw], elemLT)
		enumFree = enumDropName(elemLT)
	} else {
		perElemFree = c.ownedLeafFreeFunc(t)
	}
	if perElemFree == "" && enumFree == "" {
		return ""
	}

	fn := fmt.Sprintf("__nolang_chan_free_%d", elemType)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	b := &strings.Builder{}
	fmt.Fprintf(b, "define void @%s(i8* %%raw) {\n", fn)
	b.WriteString("entry:\n")
	b.WriteString("  %isnull = icmp eq i8* %raw, null\n")
	b.WriteString("  br i1 %isnull, label %done, label %waiters\n")
	b.WriteString("waiters:\n")
	b.WriteString("  %cbw = bitcast i8* %raw to %chancb*\n")
	b.WriteString("  %pww = getelementptr inbounds %chancb, %chancb* %cbw, i32 0, i32 6\n")
	b.WriteString("  %wh = load i8*, i8** %pww\n")
	b.WriteString("  %wnull = icmp eq i8* %wh, null\n")
	b.WriteString("  br i1 %wnull, label %freebuf, label %bad\n")
	b.WriteString("bad:\n")
	b.WriteString("  call void @nolang_deadlock_abort()\n")
	b.WriteString("  unreachable\n")
	b.WriteString("freebuf:\n")
	b.WriteString("  %cb = bitcast i8* %raw to %chancb*\n")
	b.WriteString("  %pb = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 4\n")
	b.WriteString("  %buf = load i8*, i8** %pb\n")
	b.WriteString("  %bufnull = icmp eq i8* %buf, null\n")
	b.WriteString("  br i1 %bufnull, label %freeraw, label %init\n")
	b.WriteString("init:\n")
	b.WriteString("  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0\n")
	b.WriteString("  %len = load i64, i64* %pl\n")
	b.WriteString("  %pcap = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1\n")
	b.WriteString("  %cap = load i64, i64* %pcap\n")
	b.WriteString("  %ph = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 2\n")
	b.WriteString("  %head = load i64, i64* %ph\n")
	b.WriteString("  %pesz = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 3\n")
	b.WriteString("  %esz = load i64, i64* %pesz\n")
	b.WriteString("  br label %loop\n")
	b.WriteString("loop:\n")
	b.WriteString("  %i = phi i64 [ 0, %init ], [ %inext, %body ]\n")
	b.WriteString("  %more = icmp slt i64 %i, %len\n")
	b.WriteString("  br i1 %more, label %body, label %freeit\n")
	b.WriteString("body:\n")
	b.WriteString("  %idx0 = add i64 %head, %i\n")
	b.WriteString("  %wrap = icmp sge i64 %idx0, %cap\n")
	b.WriteString("  %idx = select i1 %wrap, i64 0, i64 %idx0\n")
	b.WriteString("  %off = mul i64 %idx, %esz\n")
	b.WriteString("  %ep = getelementptr i8, i8* %buf, i64 %off\n")
	fmt.Fprintf(b, "  %%ept = bitcast i8* %%ep to %s*\n", elemLT)
	if enumFree != "" {
		fmt.Fprintf(b, "  call void @%s(%s* %%ept)\n", enumFree, elemLT)
	} else {
		fmt.Fprintf(b, "  %%ev = load %s, %s* %%ept\n", elemLT, elemLT)
		fmt.Fprintf(b, "  call void %s(%s %%ev)\n", perElemFree, elemLT)
	}
	b.WriteString("  %inext = add i64 %i, 1\n")
	b.WriteString("  br label %loop\n")
	b.WriteString("freeit:\n")
	b.WriteString("  call void @nolang_free(i8* %buf)\n")
	b.WriteString("  br label %freeraw\n")
	b.WriteString("freeraw:\n")
	b.WriteString("  call void @nolang_free(i8* %raw)\n")
	b.WriteString("  br label %done\n")
	b.WriteString("done:\n")
	b.WriteString("  ret void\n}\n")
	// %chancb is declared in the channel runtime, which lives in extraGlobals
	// and is emitted AFTER extraFuncsBody. Putting this helper in extraFuncsBody
	// would make the verifier reject its %chancb GEPs as unsized.
	c.extraGlobals = append(c.extraGlobals, b.String())
	return "@" + fn
}

func (c *codegen) optPayloadAddrAs(optSlot, declaredLT, readLT string) string {
	payAddr := c.optPayloadI8(optSlot, declaredLT)
	// The inline fast path is answered by optionInlineRead, the shared
	// layout fact. It rejects the err payload whenever errPayloadBoxed says the
	// tag-2 value is a box pointer: `err('bad')` into a `?i64` stores a POINTER
	// in word 0, and reading %err_err straight out of the 8-byte area would
	// load the pointer bits as the struct's first field.
	if c.optionInlineRead(readLT) {
		c.loadSeq++
		r := fmt.Sprintf("%%opa.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i8*\n", r, payAddr)
		return r
	}
	// The discriminant is read FIRST, before the payload word: it decides
	// whether word 0 is a pointer at all, and emitting the payload load after a
	// `{ i8, ... }` tag read keeps the two loads in the order they are reasoned
	// about (and keeps a bare `load i64` from looking like a tag load).
	tg := c.optLoadTag(optSlot, declaredLT)
	c.loadSeq++
	hasTag := fmt.Sprintf("%%opk.%d", c.loadSeq)
	// Word 0 of the payload area holds the box pointer — as an i64, because
	// the payload area is typed [K x i64] so that K can follow the payload's
	// actual size.
	c.loadSeq++
	p0 := fmt.Sprintf("%%opp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i64*\n", p0, payAddr)
	c.loadSeq++
	bx := fmt.Sprintf("%%opb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", bx, p0)
	// Which tag means "there is a box of THIS type in word 0". It is not one
	// rule for every option: a box is allocated with sizeof(whatever was
	// stored), so a tag whose stored type differs from readLT must NOT be
	// dereferenced as readLT.
	//
	//   readLT == errLT != declared -> only tag 2: the err payload, read out of
	//       an option declared as something else. (Historically errLT was
	//       %str-long and this was "the err message pun".)
	//   readLT == declared == errLT -> tag 0 and tag 2 both hold a readLT, so
	//       tag 1 (nil) is the only one that does not.
	//   readLT == declared != errLT -> only tag 0 (ok) boxes the declared
	//       payload. An err under a structured err payload sits in word 0 as a
	//       POINTER TO AN err.err; handing that to a caller that wants an
	//       824-byte %sse_client is a heap over-read followed by a free() of
	//       garbage — "pointer being freed was not allocated" on an option that
	//       matched into its catch-all arm while holding an err.
	//
	// On top of that word 0 must be non-zero: nil stores nothing, and so does
	// a bare `err()` with no message.
	// errLT (declared above) is ALWAYS boxed, so an err box belongs to tag 2
	// and nothing else.
	okBox, errBox := c.optionReadBoxTags(declaredLT, readLT)
	switch {
	case errBox && !okBox:
		// Reading the err payload out of an option declared as something else
		// (?i64 / ?json / ...). Only tag 2 can hold it.
		fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 2\n", hasTag, tg)
	case okBox && errBox:
		// The declared element IS the err payload: both tags carry readLT.
		fmt.Fprintf(c.sb, "  %s = icmp ne i64 %s, 1\n", hasTag, tg)
	default:
		// readLT is the declared element (or an unrelated type): only tag 0
		// boxes it. A tag-2 slot under a structured err payload holds an err
		// box, which must NOT be dereferenced as the declared element.
		fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 0\n", hasTag, tg)
	}
	c.loadSeq++
	nz := fmt.Sprintf("%%opn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp ne i64 %s, 0\n", nz, bx)
	c.loadSeq++
	has := fmt.Sprintf("%%oph.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", has, hasTag, nz)
	c.loadSeq++
	bp := fmt.Sprintf("%%opq.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", bp, bx)
	// Zero stand-in for "nothing was boxed". It is registered unconditionally
	// for every payload type that can be read out of ANY option, including one
	// whose declared element is a scalar.
	zero := c.optBoxZero[readLT]
	c.loadSeq++
	zg := fmt.Sprintf("%%opz.%d", c.loadSeq)
	if zero == "" {
		c.diag(nil, codegenTraceID, "internal: no zero-initializer global for boxed option payload %s", readLT)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i8*\n", zg, payAddr)
	} else {
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, ptr %s, i64 0\n", zg, readLT, zero)
	}
	c.loadSeq++
	sel := fmt.Sprintf("%%opr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i8* %s, i8* %s\n", sel, has, bp, zg)
	return sel
}

// optStoreInlinePayload stores a by-value payload of type payloadLT into the
// option's payload area. The area must already have been cleared by
// optStoreTag.
//
// The option type is derived from payloadLT: a payload that reaches here is
// INLINE, and an inline payload can only be stored into an option whose
// declared element is that same type (the err pun always boxes). So one
// argument serves as both.
func (c *codegen) optStoreInlinePayload(optSlot, declLT, payloadLT, val string) {
	payAddr := c.optPayloadI8(optSlot, declLT)
	c.loadSeq++
	p := fmt.Sprintf("%%oip.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", p, payAddr, payloadLT)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", payloadLT, val, payloadLT, p)
}

// optStoreValuePayload stores an already-computed ok payload VALUE into the
// option's payload area, in whichever storage class the layout table assigns
// to payloadLT. It is the value-form counterpart of optStoreRawBytes (which
// stores from an ADDRESS) and the single entry point every producer of an ok
// payload must use, so that the inline/boxed decision is never re-made locally.
//
// Why it must exist: the arithmetic / neg / shift paths used to call
// optStoreInlinePayload unconditionally. That is only correct for payloads that
// the layout keeps inline. An over-aligned payload (i128 / u128, align 16) is
// BOXED by layout.go — its payload area stays ONE word — so `store i128` into
// it wrote 8 bytes past the payload area, clobbering whatever slot followed,
// while the read side (optPayloadAddrAs, obeying the same layout table)
// dereferenced word 0 as a box pointer. `int.div` on an i128 therefore returned
// garbage or 0 instead of the quotient. The tag is NOT touched here: callers
// have already stored it (and may have made it conditional on an err flag).
func (c *codegen) optStoreValuePayload(optSlot, declLT, payloadLT, val string) {
	if c.optionPayloadInline(payloadLT) {
		c.optStoreInlinePayload(optSlot, declLT, payloadLT, val)
		return
	}
	// Boxing copies from an address, so spill the computed value first. The
	// alloca is what optStoreBoxedPayload's memcpy reads; it is bounded by the
	// payload type, which is already known to exceed the inline area.
	c.loadSeq++
	tmp := fmt.Sprintf("%%osv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", tmp, payloadLT)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", payloadLT, val, payloadLT, tmp)
	c.optStoreBoxedPayloadNoTag(optSlot, declLT, payloadLT, tmp)
}

// optCloneInlinePayloadInto gives the INLINE payload area of optSlot its own
// heap-owned leaves and pointees, in place. It is the inline counterpart of the
// deep copy that optStoreBoxedPayload performs inside the box, and it must run
// at every site that stores a struct payload by value into an inline slot.
//
// Why it is mandatory: optStoreInlinePayload stores the struct BYTES, so the
// option's payload aliases whatever the source pointed at (str buffers, vec
// blocks, nested pointees). Both sides are then dropped — the option when its
// scope ends, the source when its own does — and the second drop walks freed
// memory. The canonical failure is a `?T` produced by a safe index: `x ?node =
// pool.nodes[i]` inlines the 136-byte node, the option's drop frees the node's
// text / key strs that the pool's own nodes still reference, and the next walk
// of the pool reads freed buffers (heap-use-after-free in str_clone).
//
// payloadLT must be the option's declared element type: the inline payload can
// only ever hold that type (a mismatched source is a type pun and is boxed).
func (c *codegen) optCloneInlinePayloadInto(optSlot, payloadLT string) {
	// Only real struct payloads own anything. The builtin descriptor types are
	// aggregates too, but their "fields" are not a StructFields entry and their
	// buffers are handled by their own {len,cap,data} clone (a `?vec` / `?str`
	// wrap already clones through the leaf/pun paths), so `structKeyOfLLVM` must
	// not be allowed to reverse-map `%vec` / `%str-long` onto a same-named key.
	switch payloadLT {
	case "%str-long", "%vec", "%txt":
		return
	}
	key := c.structKeyOfLLVM(payloadLT)
	if key == "" || len(c.mod.StructFields[key]) == 0 {
		return
	}
	hasPtr := c.mod.StructHasPtrFields(key)
	hasLeaf := c.mod.StructHasOwnedLeafFields(key)
	if !hasPtr && !hasLeaf {
		return
	}
	addr := c.optPayloadI8(optSlot, payloadLT)
	c.loadSeq++
	typed := fmt.Sprintf("%%oic.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", typed, addr, payloadLT)
	if hasPtr {
		// `emitPtrFieldsClone(dst, src)` must NOT be handed the same slot twice:
		// it writes the fresh pointee into dst's field and THEN reads src's
		// pointer through @__nolang_get, which for dst == src would return the
		// just-installed pointee — a self-memcpy that leaves the new allocation
		// uninitialised (the field's data silently becomes zeros). Snapshot the
		// stored bytes into a temp so the two sides stay distinct; the extra
		// memcpy is bounded by the inline payload budget.
		c.loadSeq++
		tmp := fmt.Sprintf("%%oit.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = alloca %s\n", tmp, payloadLT)
		c.emitMemcpy(tmp, addr, c.typeSizeOperand(payloadLT))
		c.emitPtrFieldsClone(typed, tmp, payloadLT, key, map[string]bool{})
	}
	if hasLeaf {
		c.emitLeafFieldsClone(typed, payloadLT, key)
	}
}

// optStoreBoxedPayload heap-allocates a box big enough for payloadLT, copies
// srcAddr's bytes into it, and records the pointer in word 0 of the payload
// area. declLT names the option's DECLARED payload type — it differs from
// payloadLT only for the err pun, where an err box is stored into a `?i64`.
func (c *codegen) optStoreBoxedPayload(optSlot, declLT string, tag int64, payloadLT, srcAddr string) {
	c.optStoreTag(optSlot, declLT, tag)
	c.optStoreBoxedPayloadNoTag(optSlot, declLT, payloadLT, srcAddr)
}

// optStoreBoxedPayloadNoTag is optStoreBoxedPayload for a caller that has
// ALREADY written the tag and must not have it rewritten: the arithmetic paths
// store tag 0 first and then replace it with `select(errCond, 2, 0)` before
// the payload lands, so re-storing the tag here would drop a conditional err
// back to ok. Also needed because optStoreTag clears the payload area, which
// must happen before the box pointer is written, not after.
func (c *codegen) optStoreBoxedPayloadNoTag(optSlot, declLT, payloadLT, srcAddr string) {
	sz := c.typeSizeOperand(payloadLT)
	c.loadSeq++
	m := fmt.Sprintf("%%obm.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", m, sz)
	c.emitMemcpy(m, srcAddr, sz)
	// A bitwise memcpy shares the source's heap-owned leaves (str buffers,
	// pointee blocks) with the freshly-allocated box. Without deep-copying them
	// into the box, the box aliases the source's buffers; when the source is
	// dropped (a value-returned local, a temporary, or a still-live binding
	// that was cloned) the box's descriptors point at freed memory and its own
	// drop double-frees. `outer { p inner{ name str } }` boxed into `?outer`
	// is the canonical case. The walk mirrors emitLeafStructClone /
	// emitPtrStructClone: clone inline owned leaves and give every pointer
	// field its own pointee, recursing into nested structs.
	//
	// This is the single boxing site, so doing it here covers BOTH the move
	// path (emitMove -> optStoreBoxedPayload) and the clone path (emitClone ->
	// emitOptionWrap -> optStoreBoxedPayload); the now-redundant leaf/ptr clone
	// block in emitClone's option-destination branch was removed to avoid
	// cloning twice (which would leak the first clone).
	if key := c.structKeyOfLLVM(payloadLT); key != "" {
		c.loadSeq++
		boxAddr := fmt.Sprintf("%%obx.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", boxAddr, m, payloadLT)
		c.loadSeq++
		srcTyped := fmt.Sprintf("%%obs.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", srcTyped, srcAddr, payloadLT)
		if c.mod.StructHasPtrFields(key) {
			c.emitPtrFieldsClone(boxAddr, srcTyped, payloadLT, key, map[string]bool{})
		}
		if c.mod.StructHasOwnedLeafFields(key) {
			c.emitLeafFieldsClone(boxAddr, payloadLT, key)
		}
	}
	c.loadSeq++
	pi := fmt.Sprintf("%%obn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", pi, m)
	c.loadSeq++
	p0 := fmt.Sprintf("%%obo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i64*\n", p0, c.optPayloadI8(optSlot, declLT))
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", pi, p0)
}

// cloneEnumOptionWrapPayload gives a clone-promoted (or borrowed-parameter)
// tagged-enum wrap an independent payload. Normal dead-source wraps are genuine
// transfers and must stay shallow; safe-index reads already emit an explicit
// enum clone before their transfer wrap. Keeping the decision here avoids
// changing optStoreBoxedPayload, which is shared with err and option-move paths.
func (c *codegen) cloneEnumOptionWrapPayload(optSlot, payloadLT string, src ValueID, srcLT, srcVal string, boxed bool) {
	et := c.taggedEnumTypeByLLVM(payloadLT)
	if et == nil || !c.mod.enumPayloadCloneable(et) {
		return
	}
	srcAddr := c.addrOfValue(src, srcLT, srcVal)
	if srcAddr == "" {
		return
	}
	var dstAddr string
	if boxed {
		c.loadSeq++
		p0 := fmt.Sprintf("%%oecp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i64*\n", p0, c.optPayloadI8(optSlot, payloadLT))
		c.loadSeq++
		raw := fmt.Sprintf("%%oecr.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", raw, p0)
		c.loadSeq++
		dstAddr = fmt.Sprintf("%%oecdp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", dstAddr, raw)
	} else {
		dstAddr = c.optPayloadI8(optSlot, payloadLT)
	}
	c.loadSeq++
	sp := fmt.Sprintf("%%oecs.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", sp, srcAddr, payloadLT)
	c.loadSeq++
	dp := fmt.Sprintf("%%oecdp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", dp, dstAddr, payloadLT)
	c.emitEnumCloneHelper(c.taggedEnumByLLVM(payloadLT), payloadLT)
	fmt.Fprintf(c.sb, "  call void @%s(%s* %s, %s* %s)\n", enumCloneName(payloadLT), payloadLT, dp, payloadLT, sp)
}

// addrOfValue returns an i8* register pointing at the storage of MIR value v,
// spilling to a temporary alloca when v has no slot of its own (a transient
// call result or a literal).
func (c *codegen) addrOfValue(v ValueID, lt, val string) string {
	if lt == "" || lt == "void" {
		return ""
	}
	if s := c.valSlot[v]; s != "" {
		c.loadSeq++
		r := fmt.Sprintf("%%adv.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", r, lt, s)
		return r
	}
	c.loadSeq++
	s := fmt.Sprintf("%%ads.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", s, lt)
	if val != "" {
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, val, lt, s)
	}
	c.loadSeq++
	r := fmt.Sprintf("%%adv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", r, lt, s)
	return r
}

// optStoreRawBytes stores a value whose type DIFFERS from the option's declared
// payload — the type-pun case, on the OK side only: the err side (tag 2) is
// intercepted and always boxed before it can reach here, because the read and
// drop helpers unbox unconditionally under tag 2.
//
//   - fits the payload area  -> copied verbatim into it and read back verbatim.
//     Only min(sizeof(src), available bytes) bytes are moved; the slot was
//     zeroed first, so a shorter source leaves zero padding (which is what made
//     a bare `err()` read back as an empty string).
//   - does NOT fit          -> heap-boxed, exactly like an oversized ok payload.
//
// A source of UNKNOWN size still goes through the inline path with a
// zero-length copy rather than a bitcast+load pun — that pun read past the
// source's alloca and SIGSEGV'd when the payload was much larger
// (%str-long 16 B -> %json_json 36 KB).
func (c *codegen) optStoreRawBytes(optSlot, declLT string, tag int64, srcLT string, src ValueID, sv string) {
	srcAddr := c.addrOfValue(src, srcLT, sv)
	if srcAddr == "" {
		c.optStoreTag(optSlot, declLT, tag)
		return
	}
	if !c.optionPayloadInline(srcLT) {
		c.optStoreBoxedPayload(optSlot, declLT, tag, srcLT, srcAddr)
		return
	}
	c.optStoreTag(optSlot, declLT, tag)
	srcUpper, ok := c.llvmTypeSizeUpper(srcLT, map[string]bool{})
	if !ok {
		return
	}
	// Never write past the option's own payload area.
	n := srcUpper
	if avail := c.optLayoutOfPayload(declLT).Size - optionPayloadOffset; n > avail {
		n = avail
	}
	c.loadSeq++
	dst := fmt.Sprintf("%%orb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i8*\n", dst, c.optPayloadI8(optSlot, declLT))
	c.emitMemcpy(dst, srcAddr, fmt.Sprintf("%d", n))
}

// optPayloadTypedAddr returns a `<wantLT>*` register for the option's payload.
//
// The storage class follows wantLT, the type being READ, because that is the
// type that was stored: an err message read out of a scalar option is a
// %str-long, so its storage class follows %str-long, not the option's declared
// element. (The err payload is always boxed, so in practice this selects the
// heap block; keeping the parameter is what lets the ok-side read stay typed.)
func (c *codegen) optPayloadTypedAddr(optSlot, payloadLT, wantLT string) string {
	lt := wantLT
	if lt == "" {
		lt = payloadLT
	}
	raw := c.optPayloadAddrAs(optSlot, payloadLT, lt)
	if wantLT == "" {
		return raw
	}
	c.loadSeq++
	r := fmt.Sprintf("%%opt.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", r, raw, wantLT)
	return r
}

// optReadPayloadInto copies the option's payload out of optSlot into dstSlot as
// type dstLT. It is the single peel implementation shared by OpMove and the
// option-aware helpers.
func (c *codegen) optReadPayloadInto(optSlot, payloadLT, dstLT, dstSlot string) bool {
	if dstLT == "" || dstSlot == "" {
		return false
	}
	addr := c.optPayloadTypedAddr(optSlot, payloadLT, dstLT)
	if dstLT == payloadLT && c.shouldUseMemcpy(dstLT) {
		c.loadSeq++
		d := fmt.Sprintf("%%opd.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", d, dstLT, dstSlot)
		c.emitMemcpy(d, addr, c.typeSizeOperand(dstLT))
		return true
	}
	c.loadSeq++
	v := fmt.Sprintf("%%opv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", v, dstLT, dstLT, addr)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot)
	return true
}

// cloneOptionPayloadInto gives the payload just peeled out of the option at
// optSlot its own copy of every owned leaf / pointee it still shares with the
// option's payload. It is the struct counterpart of the `?str` / `?[]T` clone
// branches in emitMove: a peel COPIES, and the option keeps its own payload to
// free, so a shared buffer would be freed twice.
func (c *codegen) cloneOptionPayloadInto(optSlot, payloadLT, dstSlot string) {
	if isBuiltinContainerLT(payloadLT) {
		return // %str-long / %vec have their own, earlier branches
	}
	key := c.structKeyOfLLVM(payloadLT)
	if key == "" {
		return
	}
	hasPtr := c.mod.StructHasPtrFields(key)
	hasLeaf := c.mod.StructHasOwnedLeafFields(key)
	if !hasPtr && !hasLeaf {
		return
	}
	if hasPtr {
		src := c.optPayloadTypedAddr(optSlot, payloadLT, payloadLT)
		c.emitPtrFieldsClone(dstSlot, src, payloadLT, key, map[string]bool{})
	}
	if hasLeaf {
		c.emitLeafFieldsClone(dstSlot, payloadLT, key)
	}
}

// optBoxClone copies the option at srcSlot to dstSlot and then gives the copy
// its OWN heap. A boxed option is 16 bytes of {tag, pointer}, so a bitwise copy
// would share the payload, and code that mutates through one binding must not
// see the change through the other.
//
// The re-box is a helper call rather than inline branches because emitMove runs
// mid-block: emitting new basic blocks there breaks LLVM verification.
func (c *codegen) optBoxClone(srcSlot, dstSlot, payloadLT string) {
	lt := c.optLayoutOfPayload(payloadLT).LLVM
	c.loadSeq++
	v := fmt.Sprintf("%%obc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", v, lt, lt, srcSlot)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, v, lt, dstSlot)
	name, ok := c.optBoxRebox[payloadLT]
	if !ok {
		return
	}
	fmt.Fprintf(c.sb, "  call void %s(%s* %s)\n", name, lt, dstSlot)
}

// emitOptionZeroGlobal emits `@__nolang_opt_zero_<key>`: the zero-filled,
// payload-sized object optPayloadAddrAs returns for a slot that holds no box.
// It must be a real in-bounds object of the payload's own type — pointing at
// the option instead would be an out-of-bounds GEP on exactly the branch where
// the box pointer is garbage. See optPayloadAddrAs.
func (c *codegen) emitOptionZeroGlobal(payloadLT string) {
	if _, seen := c.optBoxZero[payloadLT]; seen {
		return
	}
	zg := "@__nolang_opt_zero_" + optTypeKey(payloadLT)
	c.optBoxZero[payloadLT] = zg
	fmt.Fprintf(c.sb, "%s = private unnamed_addr constant %s zeroinitializer\n", zg, payloadLT)
}

// emitOptionReboxHelper emits `@__nolang_opt_rebox_<key>` for one option type:
// after a bitwise copy of the option it replaces word 0 of the payload area
// with a freshly malloc'd copy of the box, but only when a box is really there.
//
// Two tags can own a box, and they own boxes of DIFFERENT types:
//
//	tag 0 (ok)  -> a box, but only when the declared payload is itself boxed
//	               (too large / over-aligned / recursive). Otherwise word 0
//	               holds the inline payload's first bytes and must be left
//	               alone.
//	tag 2 (err) -> ALWAYS a box, because the err payload is always boxed.
//
// Both need their own block: copying sizeof(declLT) (824 for ?sse_client) out
// of an err box is a heap over-read that aborts under malloc's guard pages, and
// cloning the err box as if it were the declared element frees a buffer that
// was never allocated.
func (c *codegen) emitOptionReboxHelper(declLT string) {
	lay := c.optLayoutOfPayload(declLT)
	if _, seen := c.optBoxRebox[declLT]; seen {
		return
	}
	name := "@__nolang_opt_rebox_" + lay.Key
	c.optBoxRebox[declLT] = name
	c.emitOptionZeroGlobal(declLT)
	// Which tags can own a box: the ok tag only when the declared payload is
	// itself boxed, the err tag only when the err payload is boxed (it is not
	// for the historical inline %str-long fallback).
	errLT := c.errPayloadLT()
	hasOk, hasErr := c.optionBoxTags(declLT)

	var b strings.Builder
	fmt.Fprintf(&b, "define void %s(%s* %%o) {\n", name, lay.LLVM)
	b.WriteString("entry:\n")
	fmt.Fprintf(&b, "  %%b = bitcast %s* %%o to i8*\n", lay.LLVM)
	b.WriteString("  %t8 = load i8, i8* %b\n")
	fmt.Fprintf(&b, "  %%p = getelementptr inbounds i8, i8* %%b, i64 %d\n", optionPayloadOffset)
	b.WriteString("  %p0 = bitcast i8* %p to i64*\n")
	b.WriteString("  %old = load i64, i64* %p0\n")
	b.WriteString("  %nonzero = icmp ne i64 %old, 0\n")
	switch {
	case hasOk && hasErr:
		b.WriteString("  %isok = icmp eq i8 %t8, 0\n")
		b.WriteString("  %iserr = icmp eq i8 %t8, 2\n")
		b.WriteString("  %hastag = or i1 %isok, %iserr\n")
	case hasErr:
		b.WriteString("  %hastag = icmp eq i8 %t8, 2\n")
	case hasOk:
		b.WriteString("  %hastag = icmp eq i8 %t8, 0\n")
	default:
		// Nothing is ever boxed: the helper has no work to do but must still
		// exist, because optBoxClone calls it unconditionally for a type the
		// analysis may have judged copy-owning.
		b.WriteString("  ret void\n}\n")
		c.extraFuncsBody.WriteString(b.String())
		return
	}
	b.WriteString("  %has = and i1 %hastag, %nonzero\n")
	b.WriteString("  br i1 %has, label %rb, label %done\n")
	b.WriteString("rb:\n")
	b.WriteString("  %oldp = inttoptr i64 %old to i8*\n")

	switch {
	case hasOk && hasErr:
		b.WriteString("  %isokb = icmp eq i8 %t8, 0\n")
		b.WriteString("  br i1 %isokb, label %rbok, label %rberr\n")
		b.WriteString("rbok:\n")
		c.emitOptionReboxBody(&b, declLT)
		b.WriteString("  br label %rbdone\n")
		b.WriteString("rberr:\n")
		c.emitErrReboxBody(&b, errLT)
		b.WriteString("  br label %rbdone\n")
		b.WriteString("rbdone:\n")
		b.WriteString("  %mm = phi i8* [ %m, %rbok ], [ %me, %rberr ]\n")
		b.WriteString("  %nm = ptrtoint i8* %mm to i64\n")
		b.WriteString("  store i64 %nm, i64* %p0\n")
		b.WriteString("  ret void\n")
	default:
		if hasOk {
			c.emitOptionReboxBody(&b, declLT)
			fmt.Fprintf(&b, "  %%nm = ptrtoint i8* %%m to i64\n")
		} else {
			c.emitErrReboxBody(&b, errLT)
			fmt.Fprintf(&b, "  %%nm = ptrtoint i8* %%me to i64\n")
		}
		b.WriteString("  store i64 %nm, i64* %p0\n")
		b.WriteString("  ret void\n")
	}
	b.WriteString("done:\n")
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
}

// emitOptionReboxBody appends the ok-payload re-box into b, leaving the fresh
// box in %m. It duplicates the box's owned contents as well as its bytes: the
// option owns what is inside its box — emitOptionDropHelper frees it — so a
// shared buffer would be freed once per option.
func (c *codegen) emitOptionReboxBody(b *strings.Builder, payloadLT string) {
	fmt.Fprintf(b, "  %%n = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", payloadLT)
	b.WriteString("  %m = call i8* @nolang_rc_alloc(i64 %n)\n")
	b.WriteString("  call void @llvm.memcpy.p0.p0.i64(ptr %m, ptr %oldp, i64 %n, i1 false)\n")
	// Built-in container descriptors are excluded: `%vec` IS in StructFields and
	// its `data` field is registered as an owned `str`, so an unguarded lookup
	// would "deep clone" a vec's data pointer as if it were a string.
	if !isBuiltinContainerLT(payloadLT) {
		if key := c.structKeyOfLLVM(payloadLT); key != "" && (c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)) {
			fmt.Fprintf(b, "  %%bkp = bitcast i8* %%m to %s*\n", payloadLT)
			fmt.Fprintf(b, "  %%bks = bitcast i8* %%oldp to %s*\n", payloadLT)
			c.emitStructCloneHelper(payloadLT, key)
			fmt.Fprintf(b, "  call void @%s(%s* %%bkp, %s* %%bks)\n", structCloneName(payloadLT), payloadLT, payloadLT)
		}
	}
	if et := c.taggedEnumTypeByLLVM(payloadLT); et != nil && c.mod.enumPayloadCloneable(et) {
		fmt.Fprintf(b, "  %%bekp = bitcast i8* %%m to %s*\n", payloadLT)
		fmt.Fprintf(b, "  %%beks = bitcast i8* %%oldp to %s*\n", payloadLT)
		c.emitEnumCloneHelper(c.taggedEnumByLLVM(payloadLT), payloadLT)
		fmt.Fprintf(b, "  call void @%s(%s* %%bekp, %s* %%beks)\n", enumCloneName(payloadLT), payloadLT, payloadLT)
	}
	if payloadLT == "%str-long" {
		b.WriteString("  %bkp = bitcast i8* %m to %str-long*\n")
		b.WriteString("  %bkl = load %str-long, %str-long* %bkp\n")
		b.WriteString("  %bkc = call %str-long @str_clone(%str-long %bkl)\n")
		b.WriteString("  store %str-long %bkc, %str-long* %bkp\n")
	}
}

// emitErrReboxBody appends the err-payload re-box into b, leaving the fresh box
// in %me.
func (c *codegen) emitErrReboxBody(b *strings.Builder, errLT string) {
	fmt.Fprintf(b, "  %%ne = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", errLT)
	b.WriteString("  %me = call i8* @nolang_rc_alloc(i64 %ne)\n")
	b.WriteString("  call void @llvm.memcpy.p0.p0.i64(ptr %me, ptr %oldp, i64 %ne, i1 false)\n")
	fmt.Fprintf(b, "  %%bep = bitcast i8* %%me to %s*\n", errLT)
	fmt.Fprintf(b, "  %%bes = bitcast i8* %%oldp to %s*\n", errLT)
	c.emitErrContentClone(b, "%bep", "%bes")
}

// optPayloadLTOf returns the payload LLVM type of the option-typed MIR value v,
// read from its nolang type. With a single `%option` for every element the LLVM
// type no longer carries the element, so this is the only reliable source.
func (c *codegen) optPayloadLTOf(v ValueID) string {
	_, elem := c.optElemRawOf(v)
	return c.optionPayloadLLVMType(elem)
}

// optPayloadLTFor resolves the payload's LLVM type for an option-typed value
// more robustly than optPayloadLTOf. optPayloadLTOf reads Value.Type, which for
// a re-wrapped value can already hold the INNER element type (`[]i64`) rather
// than the option — exactly the trap emitGetField documents — and then returns
// "". Here that silently degraded the index to a bare
// `getelementptr i64, i64* %p, i64 0, i64 %i`, which opt rejects with "invalid
// getelementptr indices": `v[i].to-str()` on a `?[]i64` failed to compile even
// though the plain `v[i]` in the same loop was fine, because the method call
// makes the compiler read the receiver out into a temp.
//
// Fall back to the function-local type (authoritative after lowering, the same
// source emitGetField prefers), and finally to the inner container's own kind.
func (c *codegen) optPayloadLTFor(v ValueID) string {
	if lt := c.optPayloadLTOf(v); lt != "" {
		return lt
	}
	if f := c.mod.Func(c.cf); f != nil {
		if tid, ok := f.LocalTypes[v]; ok {
			if t := c.mod.Type(tid); t != nil {
				if t.Kind == KindOption {
					if ot := t.T; ot != nil && ot.IsOption() && ot.Elem != nil {
						e := ot.ElemRaw()
						if pl := c.optionPayloadLLVMType(e); pl != "" {
							return pl
						}
					}
				}
				// Already the inner container: map its kind directly.
				switch t.Kind {
				case KindSlice:
					return "%vec"
				case KindStr:
					return "%str-long"
				}
			}
		}
	}
	return ""
}

// optElemRawOf returns the element raw type (?T -> T) of the option-typed MIR
// value v, and whether v really is an option.
func (c *codegen) optElemRawOf(v ValueID) (bool, string) {
	if val := c.mod.Value(v); val != nil {
		if t := c.mod.Type(val.Type); t != nil && t.Kind == KindOption {
			if ot := t.T; ot != nil && ot.IsOption() && ot.Elem != nil {
				e := ot.ElemRaw()
				return true, e
			}
		}
	}
	return false, ""
}

// optionElemRaw extracts the element raw type (?Elem) from an option raw type
// (?fs.file -> fs.file). Returns "" when t.Raw is not an option.
func optionElemRaw(t *Type) string {
	if t == nil || t.Kind != KindOption {
		return ""
	}
	if ot := t.T; ot != nil && ot.IsOption() && ot.Elem != nil {
		e := ot.ElemRaw()
		return e
	}
	return ""
}

// intMinLiteral returns the LLVM literal for the minimum value of an integer
// LLVM type. It is needed because `sdiv`/`srem` with (MIN, -1) is *undefined
// behaviour* in LLVM, exactly like a zero divisor: the result cannot be
// represented. Returns ("", false) for any width we do not guard, in which
// case the caller must fall back to the plain (unguarded) arithmetic.
func intMinLiteral(lt string) (string, bool) {
	switch lt {
	case "i8":
		return "-128", true
	case "i16":
		return "-32768", true
	case "i32":
		return "-2147483648", true
	case "i64":
		return "-9223372036854775808", true
	}
	return "", false
}

// overflowCheckable reports whether LLVM provides a `*.with.overflow`
// intrinsic for this integer LLVM type. Scalar option payloads are widened to
// i64, but the check is written against the real result type so a future
// narrower payload does not silently emit a non-existent intrinsic.
func overflowCheckable(lt string) bool {
	switch lt {
	case "i8", "i16", "i32", "i64":
		return true
	}
	return false
}

// narrowIntBits reports the semantic bit width and signedness of a declared
// integer element type used as an option payload. The option struct stores
// every integer payload as an i64 word, so the overflow intrinsic for a
// ?byte/?i8/... destination runs in the i64 domain — where a byte sum like
// 250+10 can never overflow. Overflow for such elements must ALSO be judged
// in the element's own width: the result is out of the element's range iff
// storing it would truncate (i.e. wrap). Returns ok=false for 64-bit types
// (the i64-domain intrinsic already covers them) and for anything unknown —
// notably `char`, whose arithmetic keeps its pre-existing behaviour.
func narrowIntBits(elemRaw string) (bits int, signed bool, ok bool) {
	switch elemRaw {
	case "byte", "u8":
		return 8, false, true
	case "i8":
		return 8, true, true
	case "u16":
		return 16, false, true
	case "i16":
		return 16, true, true
	case "u32":
		return 32, false, true
	case "i32":
		return 32, true, true
	}
	return 0, false, false
}

// emitOverflowIntrinsic emits `@llvm.<s|u><add|sub|mul>.with.overflow.<lt>`
// and returns (computedValue, overflowFlag) SSA operand strings. The flag is
// i1 and is meant to be folded into the option's err tag by the caller.
func (c *codegen) emitOverflowIntrinsic(unsigned bool, kind, lt, aV, bV string) (string, string) {
	prefix := "s"
	if unsigned {
		prefix = "u"
	}
	tuple := fmt.Sprintf("{ %s, i1 }", lt)
	c.loadSeq++
	res := fmt.Sprintf("%%ovr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call %s @llvm.%s%s.with.overflow.%s(%s %s, %s %s)\n",
		res, tuple, prefix, kind, lt, lt, aV, lt, bV)
	c.loadSeq++
	val := fmt.Sprintf("%%ovv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 0\n", val, tuple, res)
	c.loadSeq++
	ovf := fmt.Sprintf("%%ovf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 1\n", ovf, tuple, res)
	return val, ovf
}

// overflowIntBounds returns the inclusive [lo, hi] decimal bounds of the
// integer type an `#{overflow=...}` annotation applies to, plus whether its
// operands must be ZERO-extended into the wide domain (unsigned types).
//
// elemRaw is the option's declared element (the payload is stored as an i64,
// so the declared width — not resLT — is what decides overflow). dstRaw is the
// destination's declared type on the plain-int path. resLT is only a fallback
// for destinations that declare no width (e.g. `?i64` spelled with a prefix).
// `byte` and `char` are deliberately excluded: their arithmetic is a documented
// special case that the overflow annotation does not govern.
func overflowIntBounds(elemRaw, dstRaw, resLT string) (lo, hi string, unsigned, ok bool) {
	raw := elemRaw
	if raw == "" {
		raw = dstRaw
	}
	bits := 0
	switch raw {
	case "u8":
		bits, unsigned = 8, true
	case "i8":
		bits = 8
	case "u16":
		bits, unsigned = 16, true
	case "i16":
		bits = 16
	case "u32":
		bits, unsigned = 32, true
	case "i32":
		bits = 32
	case "u64":
		bits, unsigned = 64, true
	case "i64":
		bits = 64
	case "byte", "char", "bool", "usize", "i128", "u128":
		return "", "", false, false
	}
	if bits == 0 {
		switch resLT {
		case "i8":
			bits = 8
		case "i16":
			bits = 16
		case "i32":
			bits = 32
		case "i64":
			bits = 64
		}
	}
	if bits == 0 {
		return "", "", false, false
	}
	one := big.NewInt(1)
	if unsigned {
		hiBig := new(big.Int).Lsh(one, uint(bits))
		hiBig.Sub(hiBig, one)
		return "0", hiBig.String(), true, true
	}
	half := new(big.Int).Lsh(one, uint(bits-1))
	hiBig := new(big.Int).Sub(half, one)
	loBig := new(big.Int).Neg(half)
	return loBig.String(), hiBig.String(), false, true
}

// emitAnnotatedOverflowValue implements the value-taking half of
// `#{overflow=...}` for add/sub/mul. Before this, OvfAnnotated only skipped
// the runtime check, so every mode produced the bare two's-complement result.
//
// The true result is computed in an i256 domain: the widest product we can see
// here is (2^64-1)^2 < 2^128, so an i256 add/sub/mul never wraps and signed
// comparisons against the declared bounds are exact for BOTH signed and
// unsigned operands (a negative i256 bit pattern is interpreted as negative by
// icmp slt, which is what unsigned underflow looks like). Truncating the
// selected value back to resLT then yields the wrapped value on the direction
// the mode does not clamp.
//
// Modes follow the per-mode LSP hover contract and the unified nolang-overflow
// hint wording (checker `xmicjezl` / `8t1jaj02`). The hint no longer branches by
// syntactic site: every integer arithmetic site advertises the same six modes.
//
//	wrap      - no clamping at all (historical bare add, handled by the caller)
//	clamp0    - underflow -> 0
//	min       - underflow -> type minimum
//	max       - overflow  -> type maximum
//	saturate  - overflow -> max, underflow -> min
//
// The result stays a `?T` with tag ok: the annotation declares that this value
// is acceptable, it does not unwrap the option (docs/docs/lang/syntax.md,
// "註解不解包").
func (c *codegen) emitAnnotatedOverflowValue(mode string, op Op, resLT, elemRaw, dstRaw, aV, bV string) (string, bool) {
	kind := ""
	switch op {
	case OpAdd:
		kind = "add"
	case OpSub:
		kind = "sub"
	case OpMul:
		kind = "mul"
	}
	if kind == "" {
		return "", false
	}
	switch mode {
	case "clamp0", "min", "max", "saturate":
	default:
		return "", false
	}
	loLit, hiLit, unsigned, ok := overflowIntBounds(elemRaw, dstRaw, resLT)
	if !ok {
		return "", false
	}
	ext := "sext"
	if unsigned {
		ext = "zext"
	}
	c.loadSeq++
	wa := fmt.Sprintf("%%owa.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = %s %s %s to i256\n", wa, ext, resLT, aV)
	c.loadSeq++
	wb := fmt.Sprintf("%%owb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = %s %s %s to i256\n", wb, ext, resLT, bV)
	c.loadSeq++
	tv := fmt.Sprintf("%%owt.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = %s i256 %s, %s\n", tv, kind, wa, wb)
	c.loadSeq++
	hiF := fmt.Sprintf("%%owh.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i256 %s, %s\n", hiF, tv, hiLit)
	c.loadSeq++
	loF := fmt.Sprintf("%%owl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp slt i256 %s, %s\n", loF, tv, loLit)
	// sel builds outward from the true value. Each select is a pure SSA value,
	// so the un-clamped direction keeps the two's-complement low bits.
	sel := tv
	switch mode {
	case "clamp0":
		c.loadSeq++
		s := fmt.Sprintf("%%ows.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i256 0, i256 %s\n", s, loF, sel)
		sel = s
	case "min":
		c.loadSeq++
		s := fmt.Sprintf("%%ows.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i256 %s, i256 %s\n", s, loF, loLit, sel)
		sel = s
	case "max":
		c.loadSeq++
		s := fmt.Sprintf("%%ows.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i256 %s, i256 %s\n", s, hiF, hiLit, sel)
		sel = s
	case "saturate":
		c.loadSeq++
		loSel := fmt.Sprintf("%%ows.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i256 %s, i256 %s\n", loSel, loF, loLit, sel)
		sel = loSel
		c.loadSeq++
		hiSel := fmt.Sprintf("%%ows.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i256 %s, i256 %s\n", hiSel, hiF, hiLit, sel)
		sel = hiSel
	}
	c.loadSeq++
	r := fmt.Sprintf("%%owr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = trunc i256 %s to %s\n", r, sel, resLT)
	return r, true
}

// ---- prelude / runtime ----

// emitPrelude writes `target triple = "<canonical>"` when the build driver
// (or the Go-side fallback in emitTargetTripleValue) can name the exact
// spelling clang will install on the parsed module. This is what keeps
// clang's `-Woverride-module` diagnostic quiet:
//
//   - builder hands the .ll to clang with `--target=<linkTarget>`, and clang
//     compares the driver triple against whatever the IR already declared.
//     Mismatch (or an IR with no triple at all — clang counts empty as a
//     mismatch against a non-empty driver value) fires one warning per .no
//     file, i.e. ~90× per `no test test-std/src` on CI.
//   - For linux / windows / wasi the canonical spelling has no OS version
//     component, so emitTargetTripleValue's Go table matches clang's output
//     byte-for-byte.
//   - For darwin DarwinToolChain appends the SDK version to the driver
//     triple at init time (`arm64-apple-macosx27.0.0`), which MIR cannot
//     observe from Go. Builder therefore probes clang once
//     (queryEmitTargetTriple) and pushes the result through
//     SetEmitTargetTriple; when builder didn't run the probe (standalone
//     MIR tests, LSP, playground) we deliberately emit nothing rather than
//     guess wrong. In those cases clang still installs its own triple — the
//     override warning may still surface, but only for host tools that
//     don't drive a build.
//
// `target datalayout` is intentionally omitted. Clang fills it in from the
// driver's target without warning when the module has none (a well-formed
// empty→populated transition isn't an "override"), and hard-coding a
// datalayout string is risky across LLVM releases (LLVM 20 expanded
// x86_64-linux to `e-m:e-p270:32:32-p271:32:32-p272:64:64-...` while
// earlier releases used the short `e-m:e-i64:64-f80:128-n8:16:32:64-S128`).
// ---- u32 container headers (%str-long / %vec) -----------------------------
//
// %str-long is `{ i32 len, i32 cap, i8* data }` and %vec is
// `{ i32 len, i32 cap, i64 data }` (data stays a ptrtoint-encoded i64). Both
// headers are u32 in storage (16-byte descriptors) while EVERY Nolang-facing
// API stays i64. These helpers are the single narrowing/widening boundary;
// call sites keep passing and receiving i64 and never spell the storage width
// themselves.
//
// Do NOT emit `load i64, i64* <gep to field 0/1>` or `store i64 ...` directly:
// with u32 fields and opaque pointers the verifier stays silent and the load
// silently reads 8 bytes (len+cap packed). Use the *HeaderLoadI64 /
// *HeaderStoreI64 helpers for GEP access, the *LenI64 / *CapI64 pair for
// aggregate values, and *FromParts to assemble a descriptor.

// hdrTrunc narrows an i64 SSA value to the u32 field width shared by the
// %str-long and %vec headers. Numeric literals pass through unchanged so
// constants stay `i32 0` instead of a trunc on a constant.
func (c *codegen) hdrTrunc(v string) string {
	if _, err := strconv.ParseInt(v, 10, 64); err == nil {
		return v
	}
	r := c.treg("su32")
	fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i32\n", r, v)
	return r
}

// hdrWiden widens a u32 header field value to the i64 Nolang API type.
func (c *codegen) hdrWiden(v string) string {
	r := c.treg("su64")
	fmt.Fprintf(c.sb, "  %s = zext i32 %s to i64\n", r, v)
	return r
}

// strLongFromParts assembles a %str-long from i64 len/cap and an i8* data ptr.
// dataV must already be an owned buffer (or a borrowed cap=0 view pointer).
func (c *codegen) strLongFromParts(lenV, capV, dataV string) string {
	l := c.hdrTrunc(lenV)
	cp := c.hdrTrunc(capV)
	s0 := c.treg("slh0")
	fmt.Fprintf(c.sb, "  %s = insertvalue %%str-long { i32 0, i32 0, i8* null }, i32 %s, 0\n", s0, l)
	s1 := c.treg("slh1")
	fmt.Fprintf(c.sb, "  %s = insertvalue %%str-long %s, i32 %s, 1\n", s1, s0, cp)
	s2 := c.treg("slh2")
	fmt.Fprintf(c.sb, "  %s = insertvalue %%str-long %s, i8* %s, 2\n", s2, s1, dataV)
	return s2
}

// hdrFieldI64 reads a u32 header field (0 = len, 1 = cap) out of a %str-long OR
// %vec aggregate VALUE and widens it to the i64 Nolang API type.
func (c *codegen) hdrFieldI64(lt, v string, idx int) string {
	raw := c.treg("hln")
	fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, %d\n", raw, lt, v, idx)
	return c.hdrWiden(raw)
}

// strLenI64 / strCapI64 read the u32 header fields of a %str-long VALUE as i64.
func (c *codegen) strLenI64(v string) string { return c.hdrFieldI64("%str-long", v, 0) }
func (c *codegen) strCapI64(v string) string { return c.hdrFieldI64("%str-long", v, 1) }

// strHeaderLoadI64 / strHeaderStoreI64 access a u32 header field through a GEP
// to field 0 (len) or 1 (cap), widening/narrowing at the storage boundary.
func (c *codegen) strHeaderLoadI64(gep string) string {
	raw := c.treg("shl")
	fmt.Fprintf(c.sb, "  %s = load i32, i32* %s\n", raw, gep)
	return c.hdrWiden(raw)
}

func (c *codegen) strHeaderStoreI64(gep, v string) {
	n := c.hdrTrunc(v)
	fmt.Fprintf(c.sb, "  store i32 %s, i32* %s\n", n, gep)
}

// vecFromParts assembles a %vec from i64 len/cap and a REAL i8* data pointer.
// The data field is a pointer, not a ptrtoint-encoded integer: keeping it
// opaque is what lets LLVM prove the element buffer never aliases the vec
// header, so `len`/`data` survive across stores (LICM / mem2reg).
func (c *codegen) vecFromParts(lenV, capV, dataV string) string {
	l := c.hdrTrunc(lenV)
	cp := c.hdrTrunc(capV)
	s0 := c.treg("vlh0")
	fmt.Fprintf(c.sb, "  %s = insertvalue %%vec { i32 0, i32 0, i8* null }, i32 %s, 0\n", s0, l)
	s1 := c.treg("vlh1")
	fmt.Fprintf(c.sb, "  %s = insertvalue %%vec %s, i32 %s, 1\n", s1, s0, cp)
	s2 := c.treg("vlh2")
	fmt.Fprintf(c.sb, "  %s = insertvalue %%vec %s, i8* %s, 2\n", s2, s1, dataV)
	return s2
}

// vecDataGEP / vecLoadData / vecStoreData are the ONLY places that touch field 2
// of a %vec. Centralised so the field type can change in one place, and so a
// new call site cannot reintroduce a ptrtoint/inttoptr round-trip.
func (c *codegen) vecDataGEP(slot string) string {
	g := c.treg("vdg")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 2\n", g, slot)
	return g
}

func (c *codegen) vecLoadData(slot string) string {
	d := c.treg("vdp")
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s, !alias.scope !3\n", d, c.vecDataGEP(slot))
	return d
}

func (c *codegen) vecStoreData(slot, ptr string) {
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s, !alias.scope !3\n", ptr, c.vecDataGEP(slot))
}

// vecLenI64 / vecCapI64 read the u32 header fields of a %vec VALUE as i64.
func (c *codegen) vecLenI64(v string) string { return c.hdrFieldI64("%vec", v, 0) }
func (c *codegen) vecCapI64(v string) string { return c.hdrFieldI64("%vec", v, 1) }

// vecHeaderLoadI64 / vecHeaderStoreI64 access a u32 header field through a GEP
// to field 0 (len) or 1 (cap), widening/narrowing at the storage boundary.
func (c *codegen) vecHeaderLoadI64(gep string) string {
	raw := c.treg("vhl")
	fmt.Fprintf(c.sb, "  %s = load i32, i32* %s, !alias.scope !3\n", raw, gep)
	return c.hdrWiden(raw)
}

func (c *codegen) vecHeaderStoreI64(gep, v string) {
	n := c.hdrTrunc(v)
	fmt.Fprintf(c.sb, "  store i32 %s, i32* %s, !alias.scope !3\n", n, gep)
}

func (c *codegen) emitPrelude() {
	if t := emitTargetTripleValue(); t != "" {
		fmt.Fprintf(c.sb, "target triple = %q\n\n", t)
	}
	c.sb.WriteString(`%str-long = type { i32, i32, i8* }   ; u32 len, u32 cap, data (16B); external API stays i64
%vec = type { i32, i32, i8* }   ; u32 len, u32 cap, data (REAL pointer, 16B); external API stays i64
%pollfd = type { i32, i16, i16 }   ; struct pollfd: fd, events, revents (8B, matches libc on darwin+linux)
`)
	// One option type per payload. `%option_<key> = { i8 tag, [K x i64] }`:
	// LLVM pads the one-byte tag out to the array's 8-byte alignment, so the
	// payload always starts at byte 8 and the total is 8 + 8K. Sorted by name
	// because optByLLVM is a map and its iteration order is randomised.
	for _, lay := range c.sortedOptionLayouts() {
		c.sb.WriteString(optionTypeDeclLine(lay))
	}
	c.sb.WriteString(`

; async task runtime (mirrors legacy build/llvm cooperative scheduler).
; %task = { resume_fn, data(i64 ptr), done, cancelled, waiters, frame, next,
;           waitnext, depth, pad, join_top, deadline_ms };
; 88 bytes (field 12 = borrowed self for async methods). deadline_ms = absolute ms (0 = none), set by __set-timeout for co
; and read by cancelled(); pr uses @nolang_process_deadline_ms instead because
; a forked child has no task handle. Both are cooperative, check-point timeouts.
;
; field 4 (waiters) is the HEAD of the chain of tasks blocked on THIS task (set
; by @nolang_async_wait, drained by @nolang_async_done); field 7 (waitnext)
; threads that chain. It lives in the task itself so the lookup is exact. The
; scheduler used to keep a separate "@nolang_waiters [256 x i8*]" table indexed
; by "ptrtoint(task) & 255", but malloc returns 16-byte-aligned blocks, so only
; the low 4 bits of a task pointer ever varied: the 256 slots collapsed to 16
; and any two tasks whose addresses shared those bits aliased each other's
; waiter. See the note on emitAsyncScheduler.
;
; A single slot was wrong too, only less loudly: two coroutines awaiting the
; same handle overwrote each other, the first one was never woken, and the run
; ended in the drain loop's deadlock abort. The chain is per-WAITER, not per
; await: a parked task is blocked on exactly one thing, so one link suffices.
;
; field 5 (frame) is the coroutine frame (%frame.N) of a transformed function,
; null for a plain run-to-completion task. field 6 (next) chains tasks waiting
; on the SAME CHANNEL — deliberately a different link from waitnext, so the two
; chain kinds cannot be confused if a task ever parks on a channel while
; registered as someone's waiter.
;
; field 8 (depth) is the logical nesting depth inherited from the spawning
; task. It is NOT a native stack depth: coroutine frames are heap blocks, so a
; recursively spawning coroutine has no hardware stack to overflow. The limit
; is imposed at spawn time (emitSpawnDepthCheck) to turn that runaway frame
; chain into a diagnostic instead of an OOM. field 9 pads the struct to 64B.
; field 10 (join_top) is the head of THIS task's join-set frame chain. Keeping
; it per-task is what makes a cooperative suspend inside an awy group safe:
; another task entering a group must not pop this task's frame. A plain top-level
; main has no %task, so the root frames still live in the globals below.
; With threads (th), field 13 (owner_sched) points to the %sched descriptor of the OS
; thread that spawned this task, so a wake-up from another thread can enqueue
; it onto its OWN ready queue instead of stealing the waker's thread.
`)
	// 15 fields (0..14), 104 bytes in both builds: field 13 is owner_sched
	// (used only with `th`, null otherwise) and field 14 is chan_next, the
	// channel waiter-chain link separate from the ready-queue link (field 6).
	c.sb.WriteString("%task = type { void (i8*)*, i64, i1, i1, i8*, i8*, i8*, i8*, i32, i32, i8*, i64, i8*, i8*, i8* }\n")
	if c.usesThreads {
		c.sb.WriteString("%sched = type { i8***, i32*, i32*, i32* }\n")
	}
	c.sb.WriteString(`

; One join-set frame: prev link, handle count, nesting depth, handle array.
; 16 + joinMaxHandles*8 bytes, allocated with @nolang_rc_alloc and freed with
; @nolang_free. The fixed array preserves the old per-group spawn cap.
%joinframe = type { i8*, i32, i32, [1024 x i64] }

; R-tier block header (NOLANG-OWNERSHIP-MODEL.md §3.4).
;
; Since P4 "full" EVERY compiler-owned heap buffer carries one: allocation goes
; through @nolang_rc_alloc, which is why raw @malloc/@free survive in the emitted
; module ONLY inside the three helpers below. For those blocks data = base +
; 16 in normal builds, or base + 64 with NOLANG_DEBUG_RC.
;
;   field 0  rc     live reference count, >= 1 for an owned block
;   field 1  flags  the tag nolangHdrMagic, written by @nolang_rc_alloc and
;                   verified by @nolang_free before it touches the header
;   fields 2..7    DEBUG_RC only: alloc caller chain, first release chain,
;                  second release chain (two return addresses each)
;
; The TAG, not rc, is what tells @nolang_free whether a pointer is one of our
; blocks: a pointer that is not (impossible by construction, but the P4 swap
; spans ~90 sites across four files) degrades to a plain @free instead of
; decrementing a foreign malloc chunk header.
;
; rc == 0 is the BORROWED sentinel for the R-tier helpers (@nolang_rc_retain /
; @nolang_rc_release): a block the compiler did not allocate (an FFI return, a
; string constant, the cap==0 str -> []byte view). retain and release no-op on
; it, so a borrowed pointer can never reach @free. This is not optional — the
; same hazard as the historical ensureVecBuffer bug that freed a borrowed view
; and produced a trace/BPT trap.
`)
	// NOLANG_DEBUG_RC widens the header with caller chains; normal builds keep
	// the original two-word ABI byte-for-byte.
	c.sb.WriteString(nolangHeaderType() + "\n\n")
	c.sb.WriteString(`
; getaddrinfo result struct (POSIX). Layout is identical on darwin/linux
; x86_64/arm64: { ai_flags, ai_family, ai_socktype, ai_protocol (i32 x4),
; ai_addrlen (i32), ai_addr (i8*), ai_canonname (i8*), ai_next (i8*) }.
; Used by emitBuiltinNetDial for hostname DNS resolution.
%struct.addrinfo = type { i32, i32, i32, i32, i32, i8*, i8*, i8* }
`)
	// size_t-sized declarations follow the TARGET pointer width (see
	// mallocDecl / sizeTyText): wasi-libc's are i32, and a mismatch makes
	// wasm-ld swap the import for an `unreachable` stub.
	c.sb.WriteString(mallocDecl() + "\n")
	c.sb.WriteString("declare void @free(i8*)\n")
	c.sb.WriteString(writeDecl() + "\n")
	c.sb.WriteString("declare void @llvm.memcpy.p0i8.p0i8.i64(i8*, i8*, i64, i1)\n")
	c.sb.WriteString("declare void @llvm.memmove.p0i8.p0i8.i64(i8*, i8*, i64, i1)\n")
	c.sb.WriteString(memcmpDecl() + "\n")
	c.sb.WriteString(writeWrapperPrelude())
	if ptr32Target() {
		c.sb.WriteString(w32LibcShimPrelude)
	}
	c.sb.WriteString(`
define void @str_free(%str-long %s) {
entry:
  ; Borrowed slice VIEWS carry cap=0: their data pointer aliases another
  ; string's buffer and must NOT be freed. Only real heap strings (cap>0) own
  ; their buffer. Mirrors the @vec_free cap==0 skip below.
  %scap.i32 = extractvalue %str-long %s, 1
  %scap = zext i32 %scap.i32 to i64
  %scap0 = icmp eq i64 %scap, 0
  br i1 %scap0, label %done, label %check
check:
  %data = extractvalue %str-long %s, 2
  %null = icmp eq i8* %data, null
  br i1 %null, label %done, label %freeit
freeit:
  call void @nolang_free(i8* %data)
  br label %done
done:
  ret void
}

; str_eq: structural string equality on %str-long. Two strings are equal iff
; their lengths match AND their bytes match (memcmp == 0). Never emits an icmp
; on the struct itself (that is illegal); the MIR OpStrEq op lowers to this call.
define i1 @str_eq(%str-long %a, %str-long %b) {
entry:
  %la.i32 = extractvalue %str-long %a, 0
  %la = zext i32 %la.i32 to i64
  %lb.i32 = extractvalue %str-long %b, 0
  %lb = zext i32 %lb.i32 to i64
  %lenEq = icmp eq i64 %la, %lb
  br i1 %lenEq, label %cmpto, label %noteq
cmpto:
  %da = extractvalue %str-long %a, 2
  %db = extractvalue %str-long %b, 2
`)
	fmt.Fprintf(c.sb, "  %%cmp = call i32 @%s(i8* %%da, i8* %%db, i64 %%la)\n", libcSizedName("memcmp"))
	c.sb.WriteString(`  %same = icmp eq i32 %cmp, 0
  br label %done
noteq:
  br label %done
done:
  %res = phi i1 [ 0, %noteq ], [ %same, %cmpto ]
  ret i1 %res
}

; NOTE: there is deliberately no @txt_eq runtime helper here. %txt is declared
; in the type section, which is emitted AFTER this prelude, so a helper taking
; %txt by value would reference a type that is still unresolved at this point
; (opt-verify: "invalid type for function argument"). txt equality is therefore
; lowered INLINE at the comparison site -- see txtEqInline.

; vec_free: free a %vec's backing store. %vec = { i32 len, i32 cap, i8* data }
; (field 2 is a REAL pointer -- 16 bytes total, no ptrtoint encoding). The 3rd
; field is the malloc'd buffer; free it unless null. The %vec struct itself is
; by-value (stack/inline) and needs no free.
define void @vec_free(%vec %v) {
entry:
  ; Borrowed slice views (over string constants or stack arrays) carry cap=0 and
  ; must NOT be freed: their backing store is not heap-owned. Only real heap vecs
  ; (cap>0) own their buffer. Mirrors the legacy @vec_free cap==0 skip.
  %cap32 = extractvalue %vec %v, 1
  %cap = zext i32 %cap32 to i64
  %cap0 = icmp eq i64 %cap, 0
  br i1 %cap0, label %done, label %check
check:
  %ptr = extractvalue %vec %v, 2
  %null = icmp eq i8* %ptr, null
  br i1 %null, label %done, label %freeit
freeit:
  call void @nolang_free(i8* %ptr)
  br label %done
done:
  ret void
}

; str_retain / vec_retain: bump the refcount of an ALIASED buffer.
;
; A container element or field read hands out a bitwise copy of the owner's
; descriptor, so two values name the SAME buffer. Under the header ABI that is
; only safe if the copy is refcounted: the grow path releases the old buffer,
; and releasing a buffer the owner still points at is a use-after-free.
; insertDrops emits one OpRetain per borrow read and, when that reference dies,
; the matching OpRelease — which lowers to @vec_free / @str_free below, i.e.
; exactly this helper's inverse. @nolang_free decrements the header refcount and
; frees only at zero, so a retain with no release pins the buffer forever (a
; leak measured at one block per borrow read in a loop), and a release with no
; retain frees a buffer the owner still points at.
;
; The guards mirror @str_free / @vec_free EXACTLY, and for the same reason: a
; borrowed VIEW carries cap==0 and aliases storage that is not heap at all (a
; string constant or a stack array). Such a pointer has no header, so retaining
; it would read and increment rc in arbitrary memory. Only real heap buffers
; (cap>0, data!=null) are retained.
define void @str_retain(%str-long %s) {
entry:
  %scap.i32 = extractvalue %str-long %s, 1
  %scap = zext i32 %scap.i32 to i64
  %scap0 = icmp eq i64 %scap, 0
  br i1 %scap0, label %done, label %check
check:
  %data = extractvalue %str-long %s, 2
  %null = icmp eq i8* %data, null
  br i1 %null, label %done, label %do
do:
  call void @nolang_rc_retain(i8* %data)
  br label %done
done:
  ret void
}

define void @vec_retain(%vec %v) {
entry:
  %cap32 = extractvalue %vec %v, 1
  %cap = zext i32 %cap32 to i64
  %cap0 = icmp eq i64 %cap, 0
  br i1 %cap0, label %done, label %check
check:
  %ptr = extractvalue %vec %v, 2
  %null = icmp eq i8* %ptr, null
  br i1 %null, label %done, label %do
do:
  call void @nolang_rc_retain(i8* %ptr)
  br label %done
done:
  ret void
}

; str_from_const: materialise a string LITERAL as a heap %str-long.
;
; An EMPTY literal (len == 0) must return the all-zero descriptor rather than
; allocate. @str_free skips a value whose cap == 0 — that guard exists because
; a borrowed VIEW carries cap == 0 while aliasing storage it does not own — so a
; heap block handed back with cap == 0 can never be released. Allocating
; @nolang_rc_alloc(0) for '' produced exactly that: a 16-byte block (32-byte
; malloc class) that leaked once per evaluation, in EVERY program that mentions
; an empty string literal. The all-zero descriptor is already the runtime's own
; spelling of "empty string": @str_clone returns it for a null data pointer, and
; @str_retain / @str_free both no-op on it.
define %str-long @str_from_const(i8* %ptr, i64 %len) {
entry:
  %zero = icmp eq i64 %len, 0
  br i1 %zero, label %none, label %alloc
none:
  ret %str-long { i32 0, i32 0, i8* null }
alloc:
  %buf = call i8* @nolang_rc_alloc(i64 %len)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %buf, i8* %ptr, i64 %len, i1 0)
  %r0.i32 = trunc i64 %len to i32
  %r0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %r0.i32, 0
  %r1.i32 = trunc i64 %len to i32
  %r1 = insertvalue %str-long %r0, i32 %r1.i32, 1
  %r2 = insertvalue %str-long %r1, i8* %buf, 2
  ret %str-long %r2
}

define %str-long @str_concat(%str-long %a, %str-long %b) {
entry:
  %la.i32 = extractvalue %str-long %a, 0
  %la = zext i32 %la.i32 to i64
  %lb.i32 = extractvalue %str-long %b, 0
  %lb = zext i32 %lb.i32 to i64
  %total = add i64 %la, %lb
  %buf = call i8* @nolang_rc_alloc(i64 %total)
  %da = extractvalue %str-long %a, 2
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %buf, i8* %da, i64 %la, i1 0)
  %db = extractvalue %str-long %b, 2
  %dst2 = getelementptr i8, i8* %buf, i64 %la
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %dst2, i8* %db, i64 %lb, i1 0)
  %r0.i32 = trunc i64 %total to i32
  %r0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %r0.i32, 0
  %r1.i32 = trunc i64 %total to i32
  %r1 = insertvalue %str-long %r0, i32 %r1.i32, 1
  %r2 = insertvalue %str-long %r1, i8* %buf, 2
  ret %str-long %r2
}

; _mir_str_repeat: duplicate a string COUNT times (Nolang S * N). Mirrors the
; legacy generator's generateStrRepeat loop with a memcpy per iteration.
; Named with a _mir_ prefix so it does NOT collide with the MIR-lowered std
; function str.repeat (which lowers to the void result-param form
; "define void @str_repeat(...)"). Emitting both under the same LLVM name
; trips LLVM verification ("invalid redefinition of function 'str_repeat'").
define %str-long @_mir_str_repeat(%str-long %s, i64 %count) {
entry:
  %len.i32 = extractvalue %str-long %s, 0
  %len = zext i32 %len.i32 to i64
  %total = mul i64 %len, %count
  %buf = call i8* @nolang_rc_alloc(i64 %total)
  %data = extractvalue %str-long %s, 2
  br label %loop
loop:
  %i = phi i64 [ 0, %entry ], [ %i.next, %loop ]
  %off = mul i64 %i, %len
  %dst = getelementptr i8, i8* %buf, i64 %off
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %dst, i8* %data, i64 %len, i1 0)
  %i.next = add i64 %i, 1
  %cont = icmp slt i64 %i.next, %count
  br i1 %cont, label %loop, label %end
end:
  %r0.i32 = trunc i64 %total to i32
  %r0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %r0.i32, 0
  %r1.i32 = trunc i64 %total to i32
  %r1 = insertvalue %str-long %r0, i32 %r1.i32, 1
  %r2 = insertvalue %str-long %r1, i8* %buf, 2
  ret %str-long %r2
}

; _mir_str_from_chars: build a %str-long from a []char buffer in ONE pass. Backs
; the str.new(cs) builtin (ForwardFunc chars-new). Each char is the i32 Unicode
; scalar in the slice data; it is written as ONE raw byte (trunc i32->i8) with
; len == cap == n — NO UTF-8 re-encode, NO per-byte std loop.
define %str-long @_mir_str_from_chars(i8* %cdata, i64 %n) {
entry:
  %buf = call i8* @nolang_rc_alloc(i64 %n)
  %c32 = bitcast i8* %cdata to i32*
  %iszero = icmp eq i64 %n, 0
  br i1 %iszero, label %end, label %loop
loop:
  %i = phi i64 [ 0, %entry ], [ %i.next, %loop ]
  %pi = getelementptr i32, i32* %c32, i64 %i
  %cp = load i32, i32* %pi
  %b = trunc i32 %cp to i8
  %pd = getelementptr i8, i8* %buf, i64 %i
  store i8 %b, i8* %pd
  %i.next = add i64 %i, 1
  %cont = icmp slt i64 %i.next, %n
  br i1 %cont, label %loop, label %end
end:
  %r0.i32 = trunc i64 %n to i32
  %r0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %r0.i32, 0
  %r1.i32 = trunc i64 %n to i32
  %r1 = insertvalue %str-long %r0, i32 %r1.i32, 1
  %r2 = insertvalue %str-long %r1, i8* %buf, 2
  ret %str-long %r2
}

; _mir_txt_from_chars: fill a %txt from a []char buffer in ONE pass. Backs the
; txt.new(cs) builtin (ForwardFunc chars-new). %txt is NOT referenced here
; (its type is declared AFTER the prelude), so the caller passes the two raw
; field pointers: %tdata = the inline [255 x i8] buffer (bitcast to i8*) and
; %tlenp = the i8 length field. Each char (i32 code point) becomes ONE raw byte
; via trunc; the length byte is the element count clamped to 255 (overflow
; discarded), set once. No UTF-8 re-encode.
define void @_mir_txt_from_chars(i8* %tdata, i8* %tlenp, i8* %cdata, i64 %n) {
entry:
  %c32 = bitcast i8* %cdata to i32*
  %big = icmp ugt i64 %n, 255
  %cnt = select i1 %big, i64 255, i64 %n
  %cnt8 = trunc i64 %cnt to i8
  store i8 %cnt8, i8* %tlenp
  %iszero = icmp eq i64 %cnt, 0
  br i1 %iszero, label %end, label %loop
loop:
  %i = phi i64 [ 0, %entry ], [ %i.next, %loop ]
  %pi = getelementptr i32, i32* %c32, i64 %i
  %cp = load i32, i32* %pi
  %b = trunc i32 %cp to i8
  %pd = getelementptr i8, i8* %tdata, i64 %i
  store i8 %b, i8* %pd
  %i.next = add i64 %i, 1
  %cont = icmp slt i64 %i.next, %cnt
  br i1 %cont, label %loop, label %end
end:
  ret void
}

define i8* @digits(i64 %abs, i8* %end) {
entry:
  br label %loop
loop:
  %p = phi i8* [ %end, %entry ], [ %pleft, %loop ]
  %n = phi i64 [ %abs, %entry ], [ %n2, %loop ]
  %digit = urem i64 %n, 10
  %ch = add i64 %digit, 48
  %ch8 = trunc i64 %ch to i8
  %pleft = getelementptr i8, i8* %p, i64 -1
  store i8 %ch8, i8* %pleft
  %n2 = udiv i64 %n, 10
  %last = icmp eq i64 %n2, 0
  br i1 %last, label %done, label %loop
done:
  ret i8* %pleft
}

; print_* helpers write ONLY the value (no trailing newline). The print
; emitter writes a single trailing newline after all args, matching the legacy
; print(a, b, c) -> "a b\n" semantics (space-separated, one newline).
define void @print_str(%str-long %s) {
entry:
  %len.i32 = extractvalue %str-long %s, 0
  %len = zext i32 %len.i32 to i64
  %data = extractvalue %str-long %s, 2
  call i64 @nolang_write(i32 1, i8* %data, i64 %len)
  ret void
}

define void @print_i64(i64 %v) {
entry:
  %buf = alloca [24 x i8]
  %neg = icmp slt i64 %v, 0
  ; Magnitude without signed-overflow poison: sub i64 0, %v is undefined
  ; (poison) for i64.MIN (-9223372036854775808) and InstCombine folds it to
  ; garbage at runtime. Guard the subtraction with a select keyed on an
  ; explicit isMin check: the poison sub result is only chosen when isMin is
  ; true, so InstCombine cannot fold it unconditionally. For MIN the select
  ; returns its (unsigned) magnitude 2^63 directly.
  %isMin = icmp eq i64 %v, -9223372036854775808
  %negv = sub i64 0, %v
  %absNeg = select i1 %isMin, i64 9223372036854775808, i64 %negv
  %abs = select i1 %neg, i64 %absNeg, i64 %v
  %end = getelementptr [24 x i8], [24 x i8]* %buf, i64 0, i64 23
  store i8 0, i8* %end
  %sp = call i8* @digits(i64 %abs, i8* %end)
  br i1 %neg, label %negw, label %emit
negw:
  %sn = getelementptr i8, i8* %sp, i64 -1
  store i8 45, i8* %sn
  br label %emit
emit:
  %start = phi i8* [ %sn, %negw ], [ %sp, %entry ]
  %ep = getelementptr [24 x i8], [24 x i8]* %buf, i64 0, i64 23
  %epp = ptrtoint i8* %ep to i64
  %startp = ptrtoint i8* %start to i64
  %len = sub i64 %epp, %startp
  call i64 @nolang_write(i32 1, i8* %start, i64 %len)
  ret void
}

; print_i128 renders a 128-bit integer as decimal. LLVM has no native i128->
; decimal and @digits is i64-only, so the digit loop runs on i128 udiv/urem (the
; target lowers these to libcalls). Signed: MIN is guarded by an isMin select so
; the magnitude negate never produces poison. The buffer is 41 bytes: the NUL
; terminator sits at %end = &buf[40], the 39 digits of 2^127 occupy %end-1 .. %end-39,
; and the leading '-' goes one byte below that, at &buf[0]. Sizing this at 40 (as
; it was) pushed the '-' to &buf[-1] -- a one-byte stack UNDERFLOW that ASan
; reports as "stack-buffer-underflow ... 'buf' [32,72)" whenever i128.MIN is
; printed. Same defect and same arithmetic as @str_from_i128 below.
define void @print_i128(i128 %v) {
entry:
  %buf = alloca [41 x i8]
  %neg = icmp slt i128 %v, 0
  %isMin = icmp eq i128 %v, -170141183460469231731687303715884105728
  %negv = sub i128 0, %v
  %absNeg = select i1 %isMin, i128 170141183460469231731687303715884105728, i128 %negv
  %abs = select i1 %neg, i128 %absNeg, i128 %v
  %end = getelementptr [41 x i8], [41 x i8]* %buf, i64 0, i64 40
  store i8 0, i8* %end
  br label %loop
loop:
  %n = phi i128 [ %abs, %entry ], [ %next, %loop ]
  %p = phi i8* [ %end, %entry ], [ %pp, %loop ]
  %d = urem i128 %n, 10
  %next = udiv i128 %n, 10
  %d8 = trunc i128 %d to i8
  %ch = add i8 %d8, 48
  %pp = getelementptr i8, i8* %p, i64 -1
  store i8 %ch, i8* %pp
  %more = icmp ne i128 %next, 0
  br i1 %more, label %loop, label %done
done:
  br i1 %neg, label %negw, label %emit
negw:
  %sn = getelementptr i8, i8* %pp, i64 -1
  store i8 45, i8* %sn
  br label %emit
emit:
  %start = phi i8* [ %sn, %negw ], [ %pp, %done ]
  %epp = ptrtoint i8* %end to i64
  %startp = ptrtoint i8* %start to i64
  %len = sub i64 %epp, %startp
  call i64 @nolang_write(i32 1, i8* %start, i64 %len)
  ret void
}

; print_u128 renders an UNSIGNED 128-bit integer. It must NOT share print_i128's
; signed path: a u128 value >= 2^127 is bit-pattern negative in two's-complement
; i128, so the signed printer would emit a sp'-'. The digit loop is the same
; i128 urem/udiv but with no negate/sign branch.
define void @print_u128(i128 %v) {
entry:
  %buf = alloca [40 x i8]
  %end = getelementptr [40 x i8], [40 x i8]* %buf, i64 0, i64 39
  store i8 0, i8* %end
  br label %loop
loop:
  %n = phi i128 [ %v, %entry ], [ %next, %loop ]
  %p = phi i8* [ %end, %entry ], [ %pp, %loop ]
  %d = urem i128 %n, 10
  %next = udiv i128 %n, 10
  %d8 = trunc i128 %d to i8
  %ch = add i8 %d8, 48
  %pp = getelementptr i8, i8* %p, i64 -1
  store i8 %ch, i8* %pp
  %more = icmp ne i128 %next, 0
  br i1 %more, label %loop, label %emit
emit:
  %epp = ptrtoint i8* %end to i64
  %startp = ptrtoint i8* %pp to i64
  %len = sub i64 %epp, %startp
  call i64 @nolang_write(i32 1, i8* %pp, i64 %len)
  ret void
}
@.dot = private constant [2 x i8] c".\00"
; @f64_render is the SINGLE double->decimal formatter shared by print_double,
; eprint_double and str_from_double (they were two hand-rolled copies that
; drifted apart). We implement it BY HAND instead of calling libc snprintf,
; because the variadic snprintf call is mis-lowered by the opaque-pointer
; rewrite / opt on this toolchain (the double argument arrives corrupted).
; Contract: render v into the caller's %out buffer and return the byte length.
; Grammar mirrors the legacy %g convention: NaN -> "nan", +Inf -> "inf",
; -Inf -> "-inf", zero -> "0"; a finite value prints its integer part, then
; up to 6 fraction digits with trailing zeros trimmed (1500 -> "1500",
; 3.14 -> "3.14", -2.5 -> "-2.5"). A magnitude that would overflow the i64
; digit buffer (>= 9e18) is normalised into a [1,10) mantissa and printed in
; scientific form ("1.23457e+20"): the OLD bare fptosi turned those values
; (and NaN/Inf) into poison, so opt silently deleted every statement after
; them (exit 0, nothing printed). Float->int uses llvm.fptosi.sat throughout
; so no input is ever poison. NOTE: @digits expects a NON-NEGATIVE i64.
define i64 @f64_render(double %v, i8* %out) {
entry:
  %isna = fcmp une double %v, %v
  br i1 %isna, label %rna, label %chkzero
chkzero:
  %isz0 = fcmp oeq double %v, 0.0
  br i1 %isz0, label %rzero, label %chkinf
chkinf:
  %d2 = fadd double %v, %v
  %isinf = fcmp oeq double %d2, %v
  br i1 %isinf, label %pinf, label %sign
pinf:
  %vlt = fcmp olt double %v, 0.0
  br i1 %vlt, label %rminf, label %rinf
rna:
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %out, i8* getelementptr inbounds ([3 x i8], [3 x i8]* @.knan, i64 0, i64 0), i64 3, i1 0)
  ret i64 3
rzero:
  store i8 48, i8* %out
  ret i64 1
rinf:
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %out, i8* getelementptr inbounds ([3 x i8], [3 x i8]* @.kinf, i64 0, i64 0), i64 3, i1 0)
  ret i64 3
rminf:
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %out, i8* getelementptr inbounds ([4 x i8], [4 x i8]* @.kminf, i64 0, i64 0), i64 4, i1 0)
  ret i64 4
sign:
  %isneg = fcmp olt double %v, 0.0
  %negv = fneg double %v
  %abs0 = select i1 %isneg, double %negv, double %v
  %big = fcmp oge double %abs0, 9000000000000000000.0
  br i1 %big, label %norm0, label %userval
norm0:
  %x0 = fdiv double %abs0, 10.0
  br label %norm
norm:
  %xs = phi double [ %x0, %norm0 ], [ %xd, %norm ]
  %es = phi i64 [ 1, %norm0 ], [ %ed, %norm ]
  %ge10 = fcmp oge double %xs, 10.0
  %xd = fdiv double %xs, 10.0
  %ed = add i64 %es, 1
  br i1 %ge10, label %norm, label %uservaln
uservaln:
  br label %userval
userval:
  %mv = phi double [ %abs0, %sign ], [ %xs, %uservaln ]
  %ev = phi i64 [ 0, %sign ], [ %es, %uservaln ]
  %sci = phi i1 [ false, %sign ], [ true, %uservaln ]
  %ipart = call i64 @llvm.fptosi.sat.i64.f64(double %mv)
  %ipartd = sitofp i64 %ipart to double
  %fpart = fsub double %mv, %ipartd
  %tb = alloca [24 x i8]
  %tend = getelementptr [24 x i8], [24 x i8]* %tb, i64 0, i64 23
  store i8 0, i8* %tend
  %sp = call i8* @digits(i64 %ipart, i8* %tend)
  %eptr = getelementptr [24 x i8], [24 x i8]* %tb, i64 0, i64 23
  %epp = ptrtoint i8* %eptr to i64
  %spp = ptrtoint i8* %sp to i64
  %ilen = sub i64 %epp, %spp
  br i1 %isneg, label %negw, label %intw
negw:
  store i8 45, i8* %out
  %onext = getelementptr i8, i8* %out, i64 1
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %onext, i8* %sp, i64 %ilen, i1 0)
  %tlen_neg = add i64 %ilen, 1
  br label %frac
intw:
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %out, i8* %sp, i64 %ilen, i1 0)
  %tlen_int = add i64 %ilen, 0
  br label %frac
frac:
  %tlen = phi i64 [ %tlen_neg, %negw ], [ %tlen_int, %intw ]
  %isz = fcmp oeq double %fpart, 0.0
  br i1 %isz, label %maybeexp, label %fracbuild
fracbuild:
  %dotpos = getelementptr i8, i8* %out, i64 %tlen
  store i8 46, i8* %dotpos
  %tlen2 = add i64 %tlen, 1
  %scaled = fmul double %fpart, 1.0e6
  %fi = call i64 @llvm.fptosi.sat.i64.f64(double %scaled)
  %q1 = sdiv i64 %fi, 10
  %d0 = srem i64 %fi, 10
  %q2 = sdiv i64 %q1, 10
  %d1 = srem i64 %q1, 10
  %q3 = sdiv i64 %q2, 10
  %d2v = srem i64 %q2, 10
  %q4 = sdiv i64 %q3, 10
  %d3 = srem i64 %q3, 10
  %q5 = sdiv i64 %q4, 10
  %d4 = srem i64 %q4, 10
  %nz0 = icmp ne i64 %d0, 0
  %nz1 = icmp ne i64 %d1, 0
  %nz2 = icmp ne i64 %d2v, 0
  %nz3 = icmp ne i64 %d3, 0
  %nz4 = icmp ne i64 %d4, 0
  %nz5 = icmp ne i64 %q5, 0
  %tz5 = select i1 %nz5, i64 5, i64 6
  %tz4 = select i1 %nz4, i64 4, i64 %tz5
  %tz3 = select i1 %nz3, i64 3, i64 %tz4
  %tz2 = select i1 %nz2, i64 2, i64 %tz3
  %tz1 = select i1 %nz1, i64 1, i64 %tz2
  %tz = select i1 %nz0, i64 0, i64 %tz1
  %p5 = icmp sge i64 5, %tz
  %p4 = icmp sge i64 4, %tz
  %p3 = icmp sge i64 3, %tz
  %p2 = icmp sge i64 2, %tz
  %p1 = icmp sge i64 1, %tz
  br i1 %p5, label %w5, label %c4
w5:
  %c5 = trunc i64 %q5 to i8
  %cc5 = add i8 %c5, 48
  %wp5 = getelementptr i8, i8* %out, i64 %tlen2
  store i8 %cc5, i8* %wp5
  %tlen3 = add i64 %tlen2, 1
  br label %c4
c4:
  %tlen4 = phi i64 [ %tlen3, %w5 ], [ %tlen2, %fracbuild ]
  br i1 %p4, label %w4, label %c3
w4:
  %c4v = trunc i64 %d4 to i8
  %cc4 = add i8 %c4v, 48
  %wp4 = getelementptr i8, i8* %out, i64 %tlen4
  store i8 %cc4, i8* %wp4
  %tlen5 = add i64 %tlen4, 1
  br label %c3
c3:
  %tlen6 = phi i64 [ %tlen5, %w4 ], [ %tlen4, %c4 ]
  br i1 %p3, label %w3, label %c2
w3:
  %c3v = trunc i64 %d3 to i8
  %cc3 = add i8 %c3v, 48
  %wp3 = getelementptr i8, i8* %out, i64 %tlen6
  store i8 %cc3, i8* %wp3
  %tlen7 = add i64 %tlen6, 1
  br label %c2
c2:
  %tlen8 = phi i64 [ %tlen7, %w3 ], [ %tlen6, %c3 ]
  br i1 %p2, label %w2, label %c1
w2:
  %c2v = trunc i64 %d2v to i8
  %cc2 = add i8 %c2v, 48
  %wp2 = getelementptr i8, i8* %out, i64 %tlen8
  store i8 %cc2, i8* %wp2
  %tlen9 = add i64 %tlen8, 1
  br label %c1
c1:
  %tlen10 = phi i64 [ %tlen9, %w2 ], [ %tlen8, %c2 ]
  br i1 %p1, label %w1, label %c0
w1:
  %c1v = trunc i64 %d1 to i8
  %cc1 = add i8 %c1v, 48
  %wp1 = getelementptr i8, i8* %out, i64 %tlen10
  store i8 %cc1, i8* %wp1
  %tlen11 = add i64 %tlen10, 1
  br label %c0
c0:
  %tlen12 = phi i64 [ %tlen11, %w1 ], [ %tlen10, %c1 ]
  %p0 = icmp eq i64 %tz, 0
  br i1 %p0, label %w0, label %maybeexp
w0:
  %c0v = trunc i64 %d0 to i8
  %cc0 = add i8 %c0v, 48
  %wp0 = getelementptr i8, i8* %out, i64 %tlen12
  store i8 %cc0, i8* %wp0
  %tlen13 = add i64 %tlen12, 1
  br label %maybeexp
maybeexp:
  %flen0 = phi i64 [ %tlen, %frac ], [ %tlen12, %c0 ], [ %tlen13, %w0 ]
  br i1 %sci, label %expw, label %fin
expw:
  %epos = getelementptr i8, i8* %out, i64 %flen0
  store i8 101, i8* %epos
  %flen1 = add i64 %flen0, 1
  %epos2 = getelementptr i8, i8* %out, i64 %flen1
  store i8 43, i8* %epos2
  %flen2 = add i64 %flen1, 1
  %eb = alloca [8 x i8]
  %ee = getelementptr [8 x i8], [8 x i8]* %eb, i64 0, i64 7
  store i8 0, i8* %ee
  %esp = call i8* @digits(i64 %ev, i8* %ee)
  %see = ptrtoint i8* %ee to i64
  %ses = ptrtoint i8* %esp to i64
  %elen = sub i64 %see, %ses
  %edst = getelementptr i8, i8* %out, i64 %flen2
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %edst, i8* %esp, i64 %elen, i1 0)
  %flen3 = add i64 %flen2, %elen
  br label %fin
fin:
  %flen = phi i64 [ %flen0, %maybeexp ], [ %flen3, %expw ]
  ret i64 %flen
}

@.knan = private constant [3 x i8] c"nan"
@.kinf = private constant [3 x i8] c"inf"
@.kminf = private constant [4 x i8] c"-inf"

; print_double: render v and stream it to stdout (fd 1). The trailing newline
; is emitted by @print_nl at the call site (never inside), matching the other
; print_* helpers.
define void @print_double(double %v) {
entry:
  %buf = alloca [48 x i8]
  %p = getelementptr [48 x i8], [48 x i8]* %buf, i64 0, i64 0
  %len = call i64 @f64_render(double %v, i8* %p)
  %w = call i64 @nolang_write(i32 1, i8* %p, i64 %len)
  ret void
}

; eprint_double mirrors print_double but writes to stderr (fd 2) and appends no
; newline, so the variadic eprint can lay out one space-separated line.
define void @eprint_double(double %v) {
entry:
  %buf = alloca [48 x i8]
  %p = getelementptr [48 x i8], [48 x i8]* %buf, i64 0, i64 0
  %len = call i64 @f64_render(double %v, i8* %p)
  %w = call i64 @nolang_write(i32 2, i8* %p, i64 %len)
  ret void
}

; bool always renders "true"/"false" — the same spelling bool.to-str produces,
; so print(b), a "{b}" format field and "'b=' - b" all agree. This deliberately
; departs from legacy's bare-bool "1"/"0": the integer spelling leaked the i1
; representation into user-visible output and disagreed with b.to-str().
; @.otrue/@.ofalse are shared with @print_option_bool, which has always used
; this spelling.
define void @print_bool(i1 %v) {
entry:
  br i1 %v, label %t, label %f
t:
  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([5 x i8], [5 x i8]* @.otrue, i64 0, i64 0), i64 4)
  ret void
f:
  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([6 x i8], [6 x i8]* @.ofalse, i64 0, i64 0), i64 5)
  ret void
}
@.nl = private constant [2 x i8] c"\0A\00"
@.sp = private constant [2 x i8] c" \00"

; Emit a trailing newline after every MIR print, matching legacy print.
define void @print_nl() {
entry:
  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([2 x i8], [2 x i8]* @.nl, i64 0, i64 0), i64 1)
  ret void
}

; Space separator between print arguments (legacy print(a, b) -> "a b\n").
define void @print_space() {
entry:
  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([2 x i8], [2 x i8]* @.sp, i64 0, i64 0), i64 1)
  ret void
}

; A ?T printer is emitted per payload type by emitOptionPrintHelper, so the
; prelude no longer defines one module-wide @print_option: with per-payload
; option structs there is no single %option type for it to take.
; The two variant words every option printer writes, and the ?bool literals for
; the _bool printer variant. Legacy print(?bool) of ok(true)/ok(false) emits
; "true"/"false" (distinct from bare-bool print's "1"/"0"). A trailing NUL keeps
; the inbounds GEP in-bounds; the write length is the visible char count.
@.nilstr = private constant [3 x i8] c"nil"
@.errstr = private constant [3 x i8] c"err"
@.otrue = private constant [5 x i8] c"true\00"
@.ofalse = private constant [6 x i8] c"false\00"

; eprint_* mirror print_* but write to stderr (fd 2). They write ONLY their own
; bytes — no trailing newline — so that the variadic eprint (emitBuiltinEprint)
; can write one space-separated line and append exactly ONE newline at the end,
; and so the named-format lowering can emit each format segment separately
; (mirroring legacy callNamedFormat's io.err-per-segment behavior). Reuse
; @digits for itoa.
define void @eprint_i64(i64 %v) {
entry:
  %buf = alloca [24 x i8]
  %neg = icmp slt i64 %v, 0
  %isMin = icmp eq i64 %v, -9223372036854775808
  %negv = sub i64 0, %v
  %absNeg = select i1 %isMin, i64 9223372036854775808, i64 %negv
  %abs = select i1 %neg, i64 %absNeg, i64 %v
  %end = getelementptr [24 x i8], [24 x i8]* %buf, i64 0, i64 23
  store i8 0, i8* %end
  %sp = call i8* @digits(i64 %abs, i8* %end)
  br i1 %neg, label %negw, label %emit
negw:
  %sn = getelementptr i8, i8* %sp, i64 -1
  store i8 45, i8* %sn
  br label %emit
emit:
  %start = phi i8* [ %sn, %negw ], [ %sp, %entry ]
  %ep = getelementptr [24 x i8], [24 x i8]* %buf, i64 0, i64 23
  %epp = ptrtoint i8* %ep to i64
  %startp = ptrtoint i8* %start to i64
  %len = sub i64 %epp, %startp
  call i64 @nolang_write(i32 2, i8* %start, i64 %len)
  ret void
}

define void @eprint_byte(i8 %b) {
entry:
  %buf = alloca [1 x i8]
  store i8 %b, i8* %buf
  call i64 @nolang_write(i32 2, i8* %buf, i64 1)
  ret void
}

; stderr twin of @print_bool: "true"/"false" to fd 2. Widening to i64 and
; reusing @eprint_i64 would print "1"/"0", diverging from print(b).
define void @eprint_bool(i1 %v) {
entry:
  br i1 %v, label %t, label %f
t:
  call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([5 x i8], [5 x i8]* @.otrue, i64 0, i64 0), i64 4)
  ret void
f:
  call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([6 x i8], [6 x i8]* @.ofalse, i64 0, i64 0), i64 5)
  ret void
}

define void @eprint_nl() {
entry:
  call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([2 x i8], [2 x i8]* @.nl, i64 0, i64 0), i64 1)
  ret void
}

; Space separator between variadic eprint arguments (eprint(a, b) -> "a b\n"),
; the stderr twin of @print_space.
define void @eprint_space() {
entry:
  call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([2 x i8], [2 x i8]* @.sp, i64 0, i64 0), i64 1)
  ret void
}

; eprint_str writes ONLY the string (no trailing newline) so the named-format
; lowering can emit each format segment separately and append a single newline
; at the end — mirroring legacy callNamedFormat's io.err-per-segment behavior.
define void @eprint_str(%str-long %s) {
entry:
  %len.i32 = extractvalue %str-long %s, 0
  %len = zext i32 %len.i32 to i64
  %data = extractvalue %str-long %s, 2
  call i64 @nolang_write(i32 2, i8* %data, i64 %len)
  ret void
}

; _mir_str_concat: heap-concatenate two strings into a fresh %str-long. Used by
; the named-format lowering to build the str RESULT of format()/sprintf(), which
; legacy produces with concatStrLongPtrs. Named with a _mir_ prefix for the same
; reason as _mir_str_repeat: "str_concat" is already a runtimeFns entry and a
; same-named definition would trip LLVM verification ("invalid redefinition").
define %str-long @_mir_str_concat(%str-long %a, %str-long %b) {
entry:
  %alen.i32 = extractvalue %str-long %a, 0
  %alen = zext i32 %alen.i32 to i64
  %blen.i32 = extractvalue %str-long %b, 0
  %blen = zext i32 %blen.i32 to i64
  %total = add i64 %alen, %blen
  %size = add i64 %total, 1
  %buf = call i8* @nolang_rc_alloc(i64 %size)
  %adata = extractvalue %str-long %a, 2
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %buf, i8* %adata, i64 %alen, i1 false)
  %bdst = getelementptr i8, i8* %buf, i64 %alen
  %bdata = extractvalue %str-long %b, 2
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %bdst, i8* %bdata, i64 %blen, i1 false)
  %nul = getelementptr i8, i8* %buf, i64 %total
  store i8 0, i8* %nul
  %r0.i32 = trunc i64 %total to i32
  %r0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %r0.i32, 0
  %r1.i32 = trunc i64 %total to i32
  %r1 = insertvalue %str-long %r0, i32 %r1.i32, 1
  %r2 = insertvalue %str-long %r1, i8* %buf, 2
  ret %str-long %r2
}

; --- C string bridge (CLibCall builtins) -------------------------------------
; Nolang strings are (len, cap, data) triples with NO NUL terminator, and libc
; static buffers must never be adopted by a %str-long (it would be freed). These
; two helpers are the only places where the two worlds meet.
`)
	// On wasm32 the width shim (w32LibcShimPrelude, emitted above) already
	// declares the 32-bit strlen; declaring the 64-bit form as well would be a
	// second, conflicting definition of the same symbol.
	if !ptr32Target() {
		c.sb.WriteString(strlenDecl() + "\n")
	}
	c.sb.WriteString(`
; str_cstr: NUL-terminated heap copy of a container's bytes, for C functions
; that take a char*. The caller frees the result.
define i8* @str_cstr(%str-long %s) {
entry:
  %len.i32 = extractvalue %str-long %s, 0
  %len = zext i32 %len.i32 to i64
  %data = extractvalue %str-long %s, 2
  %sz = add i64 %len, 1
  %buf = call i8* @nolang_rc_alloc(i64 %sz)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %buf, i8* %data, i64 %len, i1 0)
  %np = getelementptr inbounds i8, i8* %buf, i64 %len
  store i8 0, i8* %np
  ret i8* %buf
}

; str_from_cstr: adopt a C string into a %str-long by copying it onto the heap.
; NULL maps to the empty string, so an unset get-env keeps its nil semantics.
define %str-long @str_from_cstr(i8* %p) {
entry:
  %isnull = icmp eq i8* %p, null
  br i1 %isnull, label %nil, label %copy
nil:
  %z = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 0, 0
  ret %str-long %z
copy:
`)
	fmt.Fprintf(c.sb, "  %%len = call i64 @%s(i8* %%p)\n", libcSizedName("strlen"))
	c.sb.WriteString(`  %sz = add i64 %len, 1
  %buf = call i8* @nolang_rc_alloc(i64 %sz)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %buf, i8* %p, i64 %len, i1 0)
  %s0.i32 = trunc i64 %len to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %len to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %buf, 2
  ret %str-long %s2
}

; str_clone: deep-copy a %str-long onto the heap. Used when an owned string
; field is READ out of a struct (emitGetField): the read is a by-value copy of
; the {len,cap,data} triple that shares the underlying heap buffer with the
; field. Without an independent copy, the read temp and the struct field would
; both be freed by the drop pass -> double free. Cloning gives the read its own
; buffer, matching nolang copy-on-read string semantics and keeping the field's
; drop independent.
; str_clone: give the reader its OWN copy of a string's buffer.
;
; The nil arm must catch the EMPTY string as well as the null one. It used to
; test only data == null, then allocate len + 1 bytes and hand the copy back
; with cap = len — so cloning '' produced a fresh block carrying cap 0. cap 0
; is precisely the marker @str_free / @vec_free use for "a borrowed view, owns
; nothing, skip me", which makes such a clone unreleasable: one leaked block per
; clone, for the lifetime of the process.
;
; Measured on the §4.3 tier-2 rollout, where it became the dominant cost: every
; read of an owned []str leaf deep-clones the vec, so every element goes
; through @str_clone, and json-pool.strs holds nothing but '' values. With the
; gate open json parse went 130.9 MB -> 170.2 MB @50k iterations; with this arm
; the same run is 8.6 MB @50k / 14.7 MB @100k (leaks(1) on the 400k-iteration
; loop reported 25.9M leaked blocks, all of them 32-byte mallocs — i.e.
; @nolang_rc_alloc(0) and @nolang_rc_alloc(1)).
define %str-long @str_clone(%str-long %s) {
entry:
  %len.i32 = extractvalue %str-long %s, 0
  %len = zext i32 %len.i32 to i64
  %data = extractvalue %str-long %s, 2
  %isnull = icmp eq i8* %data, null
  %isempty = icmp eq i64 %len, 0
  %skip = or i1 %isnull, %isempty
  br i1 %skip, label %nil, label %copy
nil:
  %z = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 0, 0
  ret %str-long %z
copy:
  %sz = add i64 %len, 1
  %buf = call i8* @nolang_rc_alloc(i64 %sz)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %buf, i8* %data, i64 %len, i1 0)
  %s0.i32 = trunc i64 %len to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %len to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %buf, 2
  ret %str-long %s2
}

; str_from_i64: render an i64 as a freshly-allocated %str-long (decimal, signed).
; Used by emitCmp when an integer is compared against a string, and reusable for
; string interpolation (str<-int) later. Mirrors print_i64's digit emission.
define %str-long @str_from_i64(i64 %v) {
entry:
  %buf = alloca [24 x i8]
  %neg = icmp slt i64 %v, 0
  %negv = sub i64 0, %v
  %abs = select i1 %neg, i64 %negv, i64 %v
  %end = getelementptr [24 x i8], [24 x i8]* %buf, i64 0, i64 23
  store i8 0, i8* %end
  %sp = call i8* @digits(i64 %abs, i8* %end)
  br i1 %neg, label %negw, label %emit
negw:
  %sn = getelementptr i8, i8* %sp, i64 -1
  store i8 45, i8* %sn
  br label %emit
emit:
  %start = phi i8* [ %sn, %negw ], [ %sp, %entry ]
  %ep = getelementptr [24 x i8], [24 x i8]* %buf, i64 0, i64 23
  %epp = ptrtoint i8* %ep to i64
  %startp = ptrtoint i8* %start to i64
  %len = sub i64 %epp, %startp
  %nbuf = call i8* @nolang_rc_alloc(i64 %len)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %nbuf, i8* %start, i64 %len, i1 0)
  %s0.i32 = trunc i64 %len to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %len to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %nbuf, 2
  ret %str-long %s2
}

; str_from_i128 renders a SIGNED 128-bit integer as a freshly-allocated
; %str-long (decimal). LLVM has no native i128->decimal and @digits is i64-only,
; so the digit loop runs on i128 udiv/urem, mirroring print_i128. MIN is guarded
; by an isMin select so the negate never poisons; the buffer is 41 bytes (max 39
; digits of 2^127, a leading '-', and the NUL terminator). Used by i128-to-str
; for interpolation.
;
; The buffer must hold the sign INSIDE the alloca. Sizing it at exactly 40
; (39 digits + NUL) left no slot for '-', so the sign was written one byte
; BEFORE %buf (%pp - 1 == &buf[-1]) and the emit memcpy read 40 bytes starting
; there: a stack-buffer-underflow (ASan: "stack-buffer-underflow ... 'buf'
; [32,72)"). It only triggers for i128 values in [-2^127, -10^38], i.e. 39-digit
; negatives such as i128.MIN, and whether the stray byte survived depended on
; the toolchain/stack layout -- i128.MIN.to-str() intermittently rendered
; without its leading '-' (test-std/src/number.no "str-eq - i128.MIN"). One extra
; byte keeps the sign at &buf[0] and every access in bounds.
define %str-long @str_from_i128(i128 %v) {
entry:
  %buf = alloca [41 x i8]
  %neg = icmp slt i128 %v, 0
  %isMin = icmp eq i128 %v, -170141183460469231731687303715884105728
  %negv = sub i128 0, %v
  %absNeg = select i1 %isMin, i128 170141183460469231731687303715884105728, i128 %negv
  %abs = select i1 %neg, i128 %absNeg, i128 %v
  %end = getelementptr [41 x i8], [41 x i8]* %buf, i64 0, i64 40
  store i8 0, i8* %end
  br label %loop
loop:
  %n = phi i128 [ %abs, %entry ], [ %next, %loop ]
  %p = phi i8* [ %end, %entry ], [ %pp, %loop ]
  %d = urem i128 %n, 10
  %next = udiv i128 %n, 10
  %d8 = trunc i128 %d to i8
  %ch = add i8 %d8, 48
  %pp = getelementptr i8, i8* %p, i64 -1
  store i8 %ch, i8* %pp
  %more = icmp ne i128 %next, 0
  br i1 %more, label %loop, label %done
done:
  br i1 %neg, label %negw, label %emit
negw:
  %sn = getelementptr i8, i8* %pp, i64 -1
  store i8 45, i8* %sn
  br label %emit
emit:
  %start = phi i8* [ %sn, %negw ], [ %pp, %done ]
  %epp = ptrtoint i8* %end to i64
  %startp = ptrtoint i8* %start to i64
  %len = sub i64 %epp, %startp
  %nbuf = call i8* @nolang_rc_alloc(i64 %len)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %nbuf, i8* %start, i64 %len, i1 0)
  %s0.i32 = trunc i64 %len to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %len to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %nbuf, 2
  ret %str-long %s2
}

; str_from_u128 renders an UNSIGNED 128-bit integer as a %str-long. It must NOT
; share str_from_i128's signed path: a u128 value >= 2^127 is bit-pattern
; negative in two's-complement i128, so the signed renderer would emit a spurious
; '-'. Same i128 urem/udiv digit loop, no sign branch.
define %str-long @str_from_u128(i128 %v) {
entry:
  %buf = alloca [40 x i8]
  %end = getelementptr [40 x i8], [40 x i8]* %buf, i64 0, i64 39
  store i8 0, i8* %end
  br label %loop
loop:
  %n = phi i128 [ %v, %entry ], [ %next, %loop ]
  %p = phi i8* [ %end, %entry ], [ %pp, %loop ]
  %d = urem i128 %n, 10
  %next = udiv i128 %n, 10
  %d8 = trunc i128 %d to i8
  %ch = add i8 %d8, 48
  %pp = getelementptr i8, i8* %p, i64 -1
  store i8 %ch, i8* %pp
  %more = icmp ne i128 %next, 0
  br i1 %more, label %loop, label %emit
emit:
  %epp = ptrtoint i8* %end to i64
  %startp = ptrtoint i8* %pp to i64
  %len = sub i64 %epp, %startp
  %nbuf = call i8* @nolang_rc_alloc(i64 %len)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %nbuf, i8* %pp, i64 %len, i1 0)
  %s0.i32 = trunc i64 %len to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %len to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %nbuf, 2
  ret %str-long %s2
}

; str_from_char: render a single i8 (char/byte) as a 1-character %str-long. Used
; by emitCmp for char/byte == str comparisons so the operands share the
; %str-long type and go through @str_eq instead of an illegal icmp i8, %str-long.
define %str-long @str_from_char(i8 %c) {
entry:
  %nbuf = call i8* @nolang_rc_alloc(i64 1)
  store i8 %c, i8* %nbuf
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 1, 0
  %s1 = insertvalue %str-long %s0, i32 1, 1
  %s2 = insertvalue %str-long %s1, i8* %nbuf, 2
  ret %str-long %s2
}

; ─────────────────────────────────────────────────────────────────────────────
; UTF-8 code-point runtime for the code-point indexed string syntax.
;
; str[i] (read), str[a..b] and for c <- str are all defined in terms of
; CODEPOINTS, not bytes — see docs/docs/lang/str.md. char is i32 (a single
; Unicode scalar value); these helpers compute the code point as i64 and the
; caller truncates it into the i32 char slot. These four helpers are the single
; implementation of that contract;
; std/str.no carries the equivalent nolang-level primitives (str.byte-index /
; str.cp-index / str.decode-cp) for source-level use.
;
;   @nolang.utf8_off     cp index   -> byte offset   (clamped to len)
;   @nolang.utf8_cp_at   cp index   -> code point    (-1 when out of range)
;   @nolang.utf8_at      byte offset-> code point    (-1 when out of range)
;   @nolang.utf8_width   code point -> 1..4 bytes
;   @nolang.utf8_cp_put  code point WRITE at cp index onto a TXT buffer
;                        (re-encode + shift, 255-byte cap) — see below
;
; The "is this byte a code point LEADER" test is b >= 0xC0, identical to
; std/str.no's str.cp-index (b >= 0x80 && (b & 0xc0) == 0xc0), so the code
; point COUNT reported by str.len() and the offsets produced here agree even on
; malformed input (a stray continuation byte counts as one code point and
; advances one byte in both).
;
; The two decoders clamp every continuation byte read to len-1: buffers are
; malloc'd at exactly len bytes (no NUL terminator, see @str_from_const), so
; sniffing b1..b3 past a truncated trailing sequence would read off the
; allocation. Clamping keeps the read in-bounds and the garbage byte is masked
; to 6 bits anyway.
define internal i64 @nolang.utf8_width(i64 %cp) {
entry:
  %w2 = icmp uge i64 %cp, 128
  %w3 = icmp uge i64 %cp, 2048
  %w4 = icmp uge i64 %cp, 65536
  %i2 = zext i1 %w2 to i64
  %i3 = zext i1 %w3 to i64
  %i4 = zext i1 %w4 to i64
  %s1 = add i64 1, %i2
  %s2 = add i64 %s1, %i3
  %w = add i64 %s2, %i4
  ret i64 %w
}

; @nolang.utf8_lead: width of the sequence starting with byte %b (1 for a
; non-leader byte). Kept separate so utf8_off can advance without decoding.
define internal i64 @nolang.utf8_lead(i8 %b) {
entry:
  %bu = zext i8 %b to i64
  %w2 = icmp uge i64 %bu, 192
  %w3 = icmp uge i64 %bu, 224
  %w4 = icmp uge i64 %bu, 240
  %i2 = zext i1 %w2 to i64
  %i3 = zext i1 %w3 to i64
  %i4 = zext i1 %w4 to i64
  %s1 = add i64 1, %i2
  %s2 = add i64 %s1, %i3
  %w = add i64 %s2, %i4
  ret i64 %w
}

define internal i64 @nolang.utf8_off(i8* %data, i64 %len, i64 %idx) {
entry:
  %neg = icmp slt i64 %idx, 0
  br i1 %neg, label %out0, label %scan
out0:
  ret i64 0
scan:
  %off = phi i64 [ 0, %entry ], [ %noff, %adv ]
  %k = phi i64 [ 0, %entry ], [ %nk, %adv ]
  %hit = icmp sge i64 %k, %idx
  br i1 %hit, label %done, label %cont
cont:
  %end = icmp sge i64 %off, %len
  br i1 %end, label %done, label %adv
adv:
  %bp = getelementptr inbounds i8, i8* %data, i64 %off
  %b = load i8, i8* %bp
  %w = call i64 @nolang.utf8_lead(i8 %b)
  %noff = add i64 %off, %w
  %nk = add i64 %k, 1
  br label %scan
done:
  ret i64 %off
}

; @nolang.utf8_dec: decode the sequence that STARTS at %off. Precondition:
; 0 <= %off < %len (the two callers below establish it).
define internal i64 @nolang.utf8_dec(i8* %data, i64 %len, i64 %off) {
entry:
  %last = sub i64 %len, 1
  %p0 = getelementptr inbounds i8, i8* %data, i64 %off
  %b0 = load i8, i8* %p0
  %b0u = zext i8 %b0 to i64
  %ascii = icmp ult i64 %b0u, 128
  br i1 %ascii, label %one, label %multi
one:
  ret i64 %b0u
multi:
  %o1 = add i64 %off, 1
  %c1 = icmp sle i64 %o1, %last
  %o1c = select i1 %c1, i64 %o1, i64 %last
  %p1 = getelementptr inbounds i8, i8* %data, i64 %o1c
  %b1 = load i8, i8* %p1
  %b1m = and i8 %b1, 63
  %b1z = zext i8 %b1m to i64
  %two_byte = icmp ult i64 %b0u, 224
  br i1 %two_byte, label %w2, label %t3
w2:
  %lo2 = and i64 %b0u, 31
  %sh2 = shl i64 %lo2, 6
  %cp2 = or i64 %sh2, %b1z
  ret i64 %cp2
t3:
  %o2 = add i64 %off, 2
  %c2 = icmp sle i64 %o2, %last
  %o2c = select i1 %c2, i64 %o2, i64 %last
  %p2 = getelementptr inbounds i8, i8* %data, i64 %o2c
  %b2 = load i8, i8* %p2
  %b2m = and i8 %b2, 63
  %b2z = zext i8 %b2m to i64
  %three_byte = icmp ult i64 %b0u, 240
  br i1 %three_byte, label %w3, label %w4
w3:
  %lo3 = and i64 %b0u, 15
  %sh3a = shl i64 %lo3, 12
  %sh3b = shl i64 %b1z, 6
  %or3a = or i64 %sh3a, %sh3b
  %cp3 = or i64 %or3a, %b2z
  ret i64 %cp3
w4:
  %o3 = add i64 %off, 3
  %c3 = icmp sle i64 %o3, %last
  %o3c = select i1 %c3, i64 %o3, i64 %last
  %p3 = getelementptr inbounds i8, i8* %data, i64 %o3c
  %b3 = load i8, i8* %p3
  %b3m = and i8 %b3, 63
  %b3z = zext i8 %b3m to i64
  %lo4 = and i64 %b0u, 7
  %sh4a = shl i64 %lo4, 18
  %sh4b = shl i64 %b1z, 12
  %sh4c = shl i64 %b2z, 6
  %or4a = or i64 %sh4a, %sh4b
  %or4b = or i64 %or4a, %sh4c
  %cp4 = or i64 %or4b, %b3z
  ret i64 %cp4
}

; nolang.utf8_cp_at: the code point at CODE POINT index %idx (= s[i]).
; -1 when %idx is negative or past the last code point.
define internal i64 @nolang.utf8_cp_at(i8* %data, i64 %len, i64 %idx) {
entry:
  %neg = icmp slt i64 %idx, 0
  br i1 %neg, label %err, label %ok
ok:
  %off = call i64 @nolang.utf8_off(i8* %data, i64 %len, i64 %idx)
  %oob = icmp sge i64 %off, %len
  br i1 %oob, label %err, label %dec
dec:
  %cp = call i64 @nolang.utf8_dec(i8* %data, i64 %len, i64 %off)
  ret i64 %cp
err:
  ret i64 -1
}

; nolang.utf8_at: the code point that STARTS at byte offset %off. Used by the
; for c <- str loop, which walks a byte cursor and advances by the decoded
; width. -1 when %off is past the end.
define internal i64 @nolang.utf8_at(i8* %data, i64 %len, i64 %off) {
entry:
  %neg = icmp slt i64 %off, 0
  br i1 %neg, label %err, label %ok
ok:
  %oob = icmp sge i64 %off, %len
  br i1 %oob, label %err, label %dec
dec:
  %cp = call i64 @nolang.utf8_dec(i8* %data, i64 %len, i64 %off)
  ret i64 %cp
err:
  ret i64 -1
}

; nolang.utf8_cp_put: the WRITE counterpart of utf8_cp_at, used by txt[i] = v
; (code-point indexed, unlike str[i] = v, which stays byte addressed). Writes
; the UTF-8 encoding of code point %cp at CODE POINT index %cpIdx of an inline
; txt buffer (%data = the [255 x i8] array, %lenP = pointer to its byte-length
; i8 field): the replaced sequence's tail shifts by the width delta, and the
; total length is capped at 255 — bytes pushed past the cap are dropped, and a
; write whose encoding alone does not fit is dropped entirely (buffer kept
; intact so no dangling continuation bytes are left behind). An append
; (cpIdx == the code point count) behaves like replacing an empty sequence.
; A negative %cpIdx is ignored.
define internal void @nolang.utf8_cp_put(i8* %data, i8* %lenP, i64 %cpIdx, i64 %cp) {
entry:
  %neg = icmp slt i64 %cpIdx, 0
  br i1 %neg, label %ret, label %load
load:
  %len8 = load i8, i8* %lenP
  %len = zext i8 %len8 to i64
  %off = call i64 @nolang.utf8_off(i8* %data, i64 %len, i64 %cpIdx)
  %inrange = icmp ult i64 %off, %len
  br i1 %inrange, label %have, label %gt
have:
  %lp = getelementptr inbounds i8, i8* %data, i64 %off
  %lb = load i8, i8* %lp
  %oldw = call i64 @nolang.utf8_lead(i8 %lb)
  br label %gt
;
; %oldw0 merges the replaced width: 0 when %off sits at/past the end (append).
;
; The byte constants below are SIGNED i8 — -64=0xC0, -128=0x80, -32=0xE0,
; -16=0xF0 — identical to @str_from_cp.
gt:
  %oldw0 = phi i64 [ 0, %load ], [ %oldw, %have ]
  %neww = call i64 @nolang.utf8_width(i64 %cp)
  %end = add i64 %off, %neww
  %fits = icmp ule i64 %end, 255
  br i1 %fits, label %shift, label %ret
shift:
  %tail = sub i64 %len, %off
  %ts = sub i64 %tail, %oldw0
  %sp = getelementptr inbounds i8, i8* %data, i64 %off
  %src = getelementptr i8, i8* %sp, i64 %oldw0
  %dp = getelementptr i8, i8* %data, i64 %end
  %room = sub i64 255, %end
  %mfit = icmp ult i64 %ts, %room
  %moved = select i1 %mfit, i64 %ts, i64 %room
  br label %mloop
mloop:
  %k = phi i64 [ 0, %shift ], [ %k1, %mbody ]
  %kd = icmp ult i64 %k, %moved
  br i1 %kd, label %mbody, label %enc
mbody:
  %soff = add i64 %k, %off
  %sop = add i64 %soff, %oldw0
  %s1 = getelementptr inbounds i8, i8* %data, i64 %sop
  %b1 = load i8, i8* %s1
  %dop = add i64 %k, %end
  %d1 = getelementptr inbounds i8, i8* %data, i64 %dop
  store i8 %b1, i8* %d1
  %k1 = add i64 %k, 1
  br label %mloop
enc:
  %lt80 = icmp ult i64 %cp, 128
  br i1 %lt80, label %e1, label %t2
e1:
  %c1 = trunc i64 %cp to i8
  store i8 %c1, i8* %sp
  br label %fin
t2:
  %lt800 = icmp ult i64 %cp, 2048
  br i1 %lt800, label %e2, label %t3
e2:
  %hi2 = lshr i64 %cp, 6
  %hi2b = trunc i64 %hi2 to i8
  %hi2c = or i8 %hi2b, -64
  store i8 %hi2c, i8* %sp
  %lo2 = trunc i64 %cp to i8
  %lo2b = and i8 %lo2, 63
  %lo2c = or i8 %lo2b, -128
  %p2 = getelementptr inbounds i8, i8* %sp, i64 1
  store i8 %lo2c, i8* %p2
  br label %fin
t3:
  %lt10000 = icmp ult i64 %cp, 65536
  br i1 %lt10000, label %e3, label %e4
e3:
  %hi3 = lshr i64 %cp, 12
  %hi3b = trunc i64 %hi3 to i8
  %hi3c = or i8 %hi3b, -32
  store i8 %hi3c, i8* %sp
  %mid3 = lshr i64 %cp, 6
  %mid3b = trunc i64 %mid3 to i8
  %mid3c = and i8 %mid3b, 63
  %mid3d = or i8 %mid3c, -128
  %p3a = getelementptr inbounds i8, i8* %sp, i64 1
  store i8 %mid3d, i8* %p3a
  %lo3 = trunc i64 %cp to i8
  %lo3b = and i8 %lo3, 63
  %lo3c = or i8 %lo3b, -128
  %p3b = getelementptr inbounds i8, i8* %sp, i64 2
  store i8 %lo3c, i8* %p3b
  br label %fin
e4:
  %hi4 = lshr i64 %cp, 18
  %hi4b = trunc i64 %hi4 to i8
  %hi4c = or i8 %hi4b, -16
  store i8 %hi4c, i8* %sp
  %q2 = lshr i64 %cp, 12
  %q2b = trunc i64 %q2 to i8
  %q2c = and i8 %q2b, 63
  %q2d = or i8 %q2c, -128
  %p4a = getelementptr inbounds i8, i8* %sp, i64 1
  store i8 %q2d, i8* %p4a
  %q3 = lshr i64 %cp, 6
  %q3b = trunc i64 %q3 to i8
  %q3c = and i8 %q3b, 63
  %q3d = or i8 %q3c, -128
  %p4b = getelementptr inbounds i8, i8* %sp, i64 2
  store i8 %q3d, i8* %p4b
  %q4 = trunc i64 %cp to i8
  %q4b = and i8 %q4, 63
  %q4c = or i8 %q4b, -128
  %p4c = getelementptr inbounds i8, i8* %sp, i64 3
  store i8 %q4c, i8* %p4c
  br label %fin
fin:
  %nlen = add i64 %end, %moved
  %nlen8 = trunc i64 %nlen to i8
  store i8 %nlen8, i8* %lenP
  ret void
ret:
  ret void
}

; str_from_cp: UTF-8 ENCODE an i64 code point into a fresh %str-long. This is
; the char -> str implicit conversion (a str = s[0], f(str) with a char
; argument). Distinct from @str_from_char, which takes an already-encoded
; single BYTE (the byte -> str case used for []byte element rendering).
;
; The i64 parameter is this runtime helper's ABI, NOT char's storage width:
; nolang char is i32 (a Unicode scalar value, 0..=0x10FFFF). Every caller
; zero-extends its i32 char argument to i64 here at the CALL BOUNDARY
; (codegen.zextCharToI64) -- the same shape as C: char c='a'; f((long)c);
define %str-long @str_from_cp(i64 %cp) {
entry:
  %buf = alloca [4 x i8]
  %lt80 = icmp ult i64 %cp, 128
  br i1 %lt80, label %w1, label %t2
w1:
  %c1 = trunc i64 %cp to i8
  store i8 %c1, i8* %buf
  br label %alloc
t2:
  %lt800 = icmp ult i64 %cp, 2048
  br i1 %lt800, label %w2, label %t3
w2:
  %hi2 = lshr i64 %cp, 6
  %hi2b = trunc i64 %hi2 to i8
  %hi2c = or i8 %hi2b, -64
  store i8 %hi2c, i8* %buf
  %lo2 = trunc i64 %cp to i8
  %lo2b = and i8 %lo2, 63
  %lo2c = or i8 %lo2b, -128
  %p2 = getelementptr i8, i8* %buf, i64 1
  store i8 %lo2c, i8* %p2
  br label %alloc
t3:
  %lt10000 = icmp ult i64 %cp, 65536
  br i1 %lt10000, label %w3, label %w4
w3:
  %hi3 = lshr i64 %cp, 12
  %hi3b = trunc i64 %hi3 to i8
  %hi3c = or i8 %hi3b, -32
  store i8 %hi3c, i8* %buf
  %mid3 = lshr i64 %cp, 6
  %mid3b = trunc i64 %mid3 to i8
  %mid3c = and i8 %mid3b, 63
  %mid3d = or i8 %mid3c, -128
  %p3a = getelementptr i8, i8* %buf, i64 1
  store i8 %mid3d, i8* %p3a
  %lo3 = trunc i64 %cp to i8
  %lo3b = and i8 %lo3, 63
  %lo3c = or i8 %lo3b, -128
  %p3b = getelementptr i8, i8* %buf, i64 2
  store i8 %lo3c, i8* %p3b
  br label %alloc
w4:
  %hi4 = lshr i64 %cp, 18
  %hi4b = trunc i64 %hi4 to i8
  %hi4c = or i8 %hi4b, -16
  store i8 %hi4c, i8* %buf
  %q2 = lshr i64 %cp, 12
  %q2b = trunc i64 %q2 to i8
  %q2c = and i8 %q2b, 63
  %q2d = or i8 %q2c, -128
  %p4a = getelementptr i8, i8* %buf, i64 1
  store i8 %q2d, i8* %p4a
  %q3 = lshr i64 %cp, 6
  %q3b = trunc i64 %q3 to i8
  %q3c = and i8 %q3b, 63
  %q3d = or i8 %q3c, -128
  %p4b = getelementptr i8, i8* %buf, i64 2
  store i8 %q3d, i8* %p4b
  %q4 = trunc i64 %cp to i8
  %q4b = and i8 %q4, 63
  %q4c = or i8 %q4b, -128
  %p4c = getelementptr i8, i8* %buf, i64 3
  store i8 %q4c, i8* %p4c
  br label %alloc
alloc:
  %n = phi i64 [ 1, %w1 ], [ 2, %w2 ], [ 3, %w3 ], [ 4, %w4 ]
  %nbuf = call i8* @nolang_rc_alloc(i64 %n)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %nbuf, i8* %buf, i64 %n, i1 false)
  %s0.i32 = trunc i64 %n to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %n to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %nbuf, 2
  ret %str-long %s2
}

; str_from_double: render a double as a freshly-allocated %str-long, delegating
; the formatting to @f64_render (identical grammar to print_double). Used by
; emitCall's i64/double -> str auto-coercion when a double value is passed to a
; str parameter (e.g. io.out(3.14)).
define %str-long @str_from_double(double %v) {
entry:
  %buf = alloca [48 x i8]
  %p = getelementptr [48 x i8], [48 x i8]* %buf, i64 0, i64 0
  %len = call i64 @f64_render(double %v, i8* %p)
  %nbuf = call i8* @nolang_rc_alloc(i64 %len)
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %nbuf, i8* %p, i64 %len, i1 0)
  %s0.i32 = trunc i64 %len to i32
  %s0 = insertvalue %str-long { i32 0, i32 0, i8* null }, i32 %s0.i32, 0
  %s1.i32 = trunc i64 %len to i32
  %s1 = insertvalue %str-long %s0, i32 %s1.i32, 1
  %s2 = insertvalue %str-long %s1, i8* %nbuf, 2
  ret %str-long %s2
}

; --- nolang.* runtime helpers ------------------------------------------------
; The builtin table refers to these names as if they were plain libc symbols
; (CLibCall{FuncName: "nolang.now_ms"}), but libc has never provided them: the
; legacy backend defines them in its prelude (build/llvm/decl.go). MIR used to
; only *declare* them, so every program touching the clock or sleeping linked
; against symbols nobody defined -> "Undefined symbols for architecture arm64".
; Defining them here (matching the rest of this prelude) makes the CLibCall
; path work unchanged.

declare i32 @gettimeofday(i8*, i8*)
declare i32 @clock_gettime(i32, i8*)
declare i32 @usleep(i32)
declare i32 @nanosleep(i8*, i8*)

define i64 @nolang.now_s() {
entry:
  %tv = alloca [16 x i8]
  %tv.ptr = bitcast [16 x i8]* %tv to i8*
  call i32 @gettimeofday(i8* %tv.ptr, i8* null)
  %sec.ptr = bitcast [16 x i8]* %tv to i64*
  %sec = load i64, i64* %sec.ptr
  ret i64 %sec
}

define i64 @nolang.now_ms() {
entry:
  %tv = alloca [16 x i8]
  %tv.ptr = bitcast [16 x i8]* %tv to i8*
  call i32 @gettimeofday(i8* %tv.ptr, i8* null)
  %sec.ptr = bitcast [16 x i8]* %tv to i64*
  %sec = load i64, i64* %sec.ptr
  ; struct timeval.tv_usec is suseconds_t: 32-bit on Darwin, 64-bit on Linux.
  ; Loading the low 32 bits is correct on both (tv_usec < 1000000), while a
  ; 64-bit load at offset 8 swallows the 4 bytes of tail padding on Darwin and
  ; returns stack garbage in the high half (now-ms / now-us were ~1e6x too big).
  %tv32 = bitcast [16 x i8]* %tv to i32*
  %usec.ptr = getelementptr i32, i32* %tv32, i64 2
  %usec.raw = load i32, i32* %usec.ptr
  %usec = zext i32 %usec.raw to i64
  %sec.ms = mul i64 %sec, 1000
  %usec.ms = sdiv i64 %usec, 1000
  %result = add i64 %sec.ms, %usec.ms
  ret i64 %result
}

define i64 @nolang.now_us() {
entry:
  %tv = alloca [16 x i8]
  %tv.ptr = bitcast [16 x i8]* %tv to i8*
  call i32 @gettimeofday(i8* %tv.ptr, i8* null)
  %sec.ptr = bitcast [16 x i8]* %tv to i64*
  %sec = load i64, i64* %sec.ptr
  %tv32 = bitcast [16 x i8]* %tv to i32*
  %usec.ptr = getelementptr i32, i32* %tv32, i64 2
  %usec.raw = load i32, i32* %usec.ptr
  %usec = zext i32 %usec.raw to i64
  %sec.us = mul i64 %sec, 1000000
  %result = add i64 %sec.us, %usec
  ret i64 %result
}

define i64 @nolang.now_ns() {
entry:
  %ts = alloca [16 x i8]
  %ts.ptr = bitcast [16 x i8]* %ts to i8*
  call i32 @clock_gettime(i32 0, i8* %ts.ptr)
  %sec.ptr = bitcast [16 x i8]* %ts to i64*
  %sec = load i64, i64* %sec.ptr
  %nsec.ptr = getelementptr i64, i64* %sec.ptr, i64 1
  %nsec = load i64, i64* %nsec.ptr
  %sec.ns = mul i64 %sec, 1000000000
  %result = add i64 %sec.ns, %nsec
  ret i64 %result
}

define void @nolang.sleep_us(i64 %us) {
entry:
  %us.trunc = trunc i64 %us to i32
  call i32 @usleep(i32 %us.trunc)
  ret void
}

define i64 @nolang.sleep_s(i64 %sec) {
entry:
  %req = alloca [16 x i8]
  %sec.ptr = bitcast [16 x i8]* %req to i64*
  store i64 %sec, i64* %sec.ptr
  %nsec.ptr = getelementptr i64, i64* %sec.ptr, i64 1
  store i64 0, i64* %nsec.ptr
  %req.ptr = bitcast [16 x i8]* %req to i8*
  call i32 @nanosleep(i8* %req.ptr, i8* null)
  ret i64 0
}

define void @nolang.sleep_ns(i64 %ns) {
entry:
  %req = alloca [16 x i8]
  %sec = sdiv i64 %ns, 1000000000
  %nsec = srem i64 %ns, 1000000000
  %sec.ptr = bitcast [16 x i8]* %req to i64*
  store i64 %sec, i64* %sec.ptr
  %nsec.ptr = getelementptr i64, i64* %sec.ptr, i64 1
  store i64 %nsec, i64* %nsec.ptr
  %req.ptr = bitcast [16 x i8]* %req to i8*
  call i32 @nanosleep(i8* %req.ptr, i8* null)
  ret void
}
`)
	// POSIX entry points the Windows CRT never exports (mkfifo, kill, uname,
	// ...) are routed to nolang.win_* by the registry's AltFuncs — but the
	// definitions were left behind with the deleted legacy backend, so a
	// -target windows build linked against symbols nobody provided. Append them
	// for the TARGET, not the host (see builtin_win_shims.go).
	if targetGOOS() == "windows" {
		// The shims memset unconditionally (uname/hostid/flock buffers); unlike
		// memcpy (declared above), memset has no prelude declaration, so route
		// one through extDecls (deduped with the on-demand c.decl calls).
		c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
		shims := windowsShimsIR()
		// The shim block hard-codes the Win32 declarations it calls. Record them
		// as emitted: the trailing extDeclOrder pass would otherwise repeat the
		// identical line (LLVM rejects a duplicated declare with "invalid
		// redefinition of function 'CloseHandle'", hit by readlink's own
		// c.decl("declare i32 @CloseHandle(i64)").
		for _, ln := range strings.Split(shims, "\n") {
			if strings.HasPrefix(ln, "declare ") {
				c.extDecls[strings.TrimSpace(ln)] = true
			}
		}
		c.sb.WriteString(shims)
	}
}

func (c *codegen) emitGlobals() {
	// Module-level constant bindings (SBOX, TLS-FINISHED-SIZE, perm-600, ...).
	for i, g := range c.mod.Globals {
		// The emitted symbol may differ from g.Name when the name collides with
		// a function (see the globalName reservation in EmitLLVM, keyed by
		// INDEX). References (globalSlots/valSlot) go through the same slice,
		// so use it here too. The `#{embed}` symbol below deliberately KEEPS the
		// raw g.Name: it is baked into the global's ConstText as
		// `@.embed.<g.Name>`, so renaming it would break that initializer.
		gname := ""
		if i < len(c.globalName) {
			gname = c.globalName[i]
		}
		if gname == "" {
			gname = g.Name
		}
		// `#{embed='file'}` binding: emit the embedded bytes as a private
		// constant byte array. The `%vec` global below references it through a
		// `ptrtoint([N x i8]* @.embed.<name> to i64)` initializer, so the
		// slice's data pointer targets constant memory (never freed).
		if g.EmbedBytes != nil {
			fmt.Fprintf(c.sb, "@.embed.%s = private constant [%d x i8] c\"%s\"\n",
				g.Name, len(g.EmbedBytes), dataStr(string(g.EmbedBytes)))
		}
		if g.ConstText == "" {
			// Uninitialized module-level variable (e.g. `ga-priv [32]byte`
			// declared at top level outside an explicit `fn main`, then
			// written inside `main`). nolang zero-initializes such bindings and
			// they are mutable, so emit a DEFINED mutable global
			// (`private global <T> zeroinitializer`) — NOT an `external
			// constant` declaration, which leaves an undefined symbol that
			// fails to link under NOLANG_MIR=3 (test-x25519-keypair-diff:
			// `_ga-priv` / `_gb-priv` undefined). The old `external constant`
			// form was only safe under NOLANG_MIR=2 (strangler-fig fallback);
			// with fallback disabled it must be a real definition.
			lt, _ := c.ptype(g.Init)
			if lt == "" || lt == "void" {
				// Type not resolvable: keep the (benign) external form rather
				// than emit malformed IR.
				fmt.Fprintf(c.sb, "@%s = external constant %s\n", gname, lt)
				continue
			}
			fmt.Fprintf(c.sb, "@%s = private global %s zeroinitializer\n", gname, lt)
			continue
		}
		// Module-level bindings (SBOX, data, ...) are mutable in nolang — a
		// top-level `data [4]i64 = [...]` can be reassigned or zeroed
		// (`data.zero()`), which writes through the global's address. Emitting
		// it as `constant` makes that store/llvm.memset a no-op (writing to a
		// constant global is dropped), so the mutation silently disappears.
		// Emit mutable `global` instead; only the string-literal globals
		// (strGlobals) stay `constant`, and those are never written.
		fmt.Fprintf(c.sb, "@%s = private global %s\n", gname, g.ConstText)
	}
	var vids []ValueID
	for vid := range c.strGlobals {
		vids = append(vids, vid)
	}
	sort.Slice(vids, func(i, j int) bool { return vids[i] < vids[j] })
	for _, vid := range vids {
		g := c.strGlobals[vid]
		fmt.Fprintf(c.sb, "%s = private constant [%d x i8] c\"%s\"\n", g.name, g.n, dataStr(g.str))
	}
}

// dataStr converts a go string to an LLVM char-array initializer where every
// byte is a \XX hex escape (always safe, no interpretation surprises).
//
// IMPORTANT: it must iterate over BYTES, not runes. A Nolang string holds raw
// UTF-8 bytes (e.g. the DES test vector '\x01\x23\x45\x67\x89\xab\xcd\xef', or
// arbitrary Chinese text). If we ranged over runes, each byte ≥0x80 that is not
// valid UTF-8 would be decoded to U+FFFD, and `dataStr` would emit a 4-hex-digit
// \FFFD escape that LLVM stores as THREE bytes — while the surrounding constant
// array is sized by len(s) (the raw byte count). The dimension (byte count)
// would then disagree with the emitted content (runes expanded to bytes), and
// `opt` rejects the module ("constant expression type mismatch"). Ranging over
// bytes keeps the escape count equal to len(s), so the array size and content
// always agree.
func dataStr(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteString(fmt.Sprintf(`\%02X`, s[i]))
	}
	return b.String()
}

// signalIgnoreDecl is the module-level declaration of libc `signal(2)` used by
// emitEntry to ignore SIGPIPE. It lives next to the actor design because the
// whole point is `actor-send.cast` to a dead peer: without the ignore the
// default disposition KILLS the sender instead of returning EPIPE.
//
// 🔴 The text must be byte-identical to what the `os.signal` builtin emits
// (src/builtin/os.go: CLibCall{FuncName:"signal", ArgTypes:[i32 i64],
// RetType:i64}), because c.decl dedupes by the WHOLE LINE. Two declarations of
// the same symbol with different signatures (the earlier version here used
// `void (i32)* @signal(i32, void (i32)*)`) make LLVM/clang reject the module
// with `invalid redefinition of function 'signal'` — test-std/src/os.no is
// exactly the module that both calls os.signal and gets entry injection, and
// it failed to link for that reason. See
// TestSignalIgnoreDeclCollapsesWithOSSignalBuiltin.
const signalIgnoreDecl = "declare i64 @signal(i32, i64)"

// emitEntryGlobals declares the process-wide state that the C entry fills in.
// It is emitted for EVERY module, including shared libraries that suppress the
// entry itself: os.args / os.arg read @nolang_argc and @nolang_argv directly
// from codegen (src/mir/builtin_call.go), so omitting the definitions would
// leave dangling references that only the LLVM verifier would catch.
func (c *codegen) emitEntryGlobals() {
	// Capture the C entry's argc/argv into module globals so the os.args /
	// os.arg builtins (ForwardFunc args-list / args-get) can read them. The
	// MIR backend otherwise discards them after the entry prologue.
	c.sb.WriteString("@nolang_argc = global i32 0\n")
	c.sb.WriteString("@nolang_argv = global i8** null\n")
	// Windows sockets require WSAStartup before any Winsock API. Bug A
	// (synthesizeMainForTopLevel drops non-main top-level statements) means
	// the `#{win-*} os.win-wsa-startup()` in std/net can never reach the
	// binary, so bootstrap Winsock directly in the C entry prologue instead.
	// The result is intentionally ignored: failed init surfaces on the first
	// socket call. MAKEWORD(2,2)==0x0202==514; WSADATA needs >=512 bytes.
	if targetGOOS() == "windows" {
		c.sb.WriteString("@nolang_wsa_data = global [512 x i8] zeroinitializer\n")
		c.sb.WriteString("declare i32 @WSAStartup(i16, i8*)\n")
	} else if !ptr32Target() {
		// SIGPIPE 的忽略（见 emitEntry）需要 libc 的 signal(2)。声明放在
		// 模块级、与 @main 分开：声明本身没有副作用，未被引用的声明 LLVM
		// 也不报错，所以不需要判断本模块是否真的发出入口。
		//
		// 🔴 这一行必须与 `os.signal` 内建发射的声明**逐字一致**
		// （`i64 @signal(i32, i64)`，见 src/builtin/os.go 的 CLibCall），
		// 并且走 c.decl 的去重表。内建那条也走 c.decl，但去重键是整行文本，
		// 所以签名不同就折不掉 —— LLVM 对同名函数的两份声明报
		// `invalid redefinition of function 'signal'`，clang 直接拒绝整份
		// .ll。test-std/src/os.no 恰好同时「调用 os.signal」+「进过入口注入」，
		// 整档链接失败（2026-12-08 全量套件唯一一片红）。
		// 第二参数在 C 里是函数指针，这里按标量 i64 传（见 emitEntry）：
		// libc 的 ABI 里整型与指针同寄存器，两版内建也一直这么用。
		c.decl(signalIgnoreDecl)
	}
}

func (c *codegen) emitEntry(main *Function) {
	// The nolang `main` may declare an out parameter, which is its process exit
	// code: `main = () (out i64) { ... out = 2 }`. `_nolang_main` is emitted with
	// that result as a leading out-pointer (see the by-reference ABI), so the C
	// entry MUST allocate the slot, pass its address, and return the value as the
	// i32 status. Emitting `call void @_nolang_main()` with no argument dropped
	// the out pointer: the callee's `store ... , i64* %p0` then targets a
	// garbage/null pointer, which -O3 folds to `unreachable` (SIGTRAP) and the
	// epilogue (globals free + ret) is deleted — the crash behind
	// tests/mem-safety/cross-fn-str-return-dfree.no.
	if ptr32Target() {
		// wasm32 (wasi): clang's CodeGen renames a C `main` to
		// `__main_argc_argv` because wasi-libc's crt1 reaches the program entry
		// through a WEAK reference to that name (__main_void → weak
		// __main_argc_argv). IR handed straight to the backend never passes
		// through the front end, so the rename has to happen here: defining
		// `@main` leaves that weak reference unresolved and wasm-ld replaces it
		// with `undefined_weak:main`, a stub whose only instruction is
		// `unreachable` — which is what every wasm program was trapping on,
		// before the first byte of user code ran.
		c.sb.WriteString("define i32 @__main_argc_argv(i32 %0, i8** %1) {\nentry:\n")
	} else {
		c.sb.WriteString("define i32 @main(i32 %0, i8** %1) {\nentry:\n")
	}
	c.sb.WriteString("  store i32 %0, i32* @nolang_argc\n")
	c.sb.WriteString("  store i8** %1, i8*** @nolang_argv\n")
	// 🔴 SIGPIPE 必须忽略。默认处置是**终止进程**，而 socketpair 的对端退出
	// 之后任何一次 write 都会触发它 —— 于是「往一个已经死掉的 Actor 发一条
	// cast」不再是「投递失败」，而是把发送方也杀掉。actor-send.cast 的契约
	// 是「投递即遗忘，失败通过监督传播」（设计 §2.6），这条默认处置直接
	// 把它变成「一起死」。
	//
	// 忽略之后 write 返回 EPIPE，actor-wire.write-all 已经把它当失败
	// （`w <= 0 -> return`），契约就成立。这也是 Go / Rust / Erlang 的做法。
	// SIGPIPE == 13 在 Linux 与 macOS 上一致；SIG_IGN 是 `(void (*)(int))1`，
	// 这里按 i64 传（与声明一致：整型与指针在 libc ABI 里同寄存器）。
	// Windows 没有 SIGPIPE，走不到这里。
	// Windows 没有 SIGPIPE，走不到这里。wasm32 也没有：wasi 不提供进程信号，
	// 且 wasi-libc 的 signal 把 handler 当 32 位指针，按 i64 传会让 wasm 校验器
	// 拒绝整份模块（"call[1] expected type i32, found i64.const"）。写失败在
	// wasi 上返回 EPIPE，正是 ignore 之后想要的结果，无需注册。
	if targetGOOS() != "windows" && !ptr32Target() {
		c.sb.WriteString("  call i64 @signal(i32 13, i64 1)\n")
	}
	if targetGOOS() == "windows" {
		c.sb.WriteString("  call i32 @WSAStartup(i16 514, i8* bitcast ([512 x i8]* @nolang_wsa_data to i8*))\n")
	}
	if main != nil && len(main.ResultParams) > 0 {
		rt, _ := c.ptype(main.ResultParams[0])
		if rt == "" {
			rt = "i64"
		}
		fmt.Fprintf(c.sb, "  %%rc = alloca %s\n", rt)
		fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %%rc\n", rt, rt)
		fmt.Fprintf(c.sb, "  call void @_nolang_main(%s* %%rc)\n", rt)
		switch rt {
		case "i32":
			c.sb.WriteString("  %rv = load i32, i32* %rc\n")
			c.sb.WriteString("  ret i32 %rv\n")
		case "i64":
			c.sb.WriteString("  %rv = load i64, i64* %rc\n")
			c.sb.WriteString("  %rs = trunc i64 %rv to i32\n")
			c.sb.WriteString("  ret i32 %rs\n")
		default:
			c.sb.WriteString("  ret i32 0\n")
		}
		c.sb.WriteString("}\n")
		return
	}
	c.sb.WriteString("  call void @_nolang_main()\n")
	c.sb.WriteString("  ret i32 0\n}\n")
}

// ---- function emission ----

// emitSlotZeroInit zero-initialises a freshly allocated local slot.
//
// Zero-initialising heap-owning slots makes a value that is never written (most
// notably an OUT-parameter left untouched by an empty function body, e.g. the
// macOS `net.ifconfig-list` stub that returns an empty list) a valid, free-able
// "empty" value rather than uninitialized garbage. A %vec/%str-long/%option left
// as garbage and later freed by emitDrop/@vec_free/@str_free would free a random
// pointer and abort (trace/BPT trap). Legacy zero-initializes locals, so this is
// required for parity. Written Dst/params overwrite the zero below, so this is
// safe.
//
// An option slot is the ONE type whose default is not its zero value: every
// `%option_<key>` is `{ i8 tag, payload }` with tag 0 = ok, 2 = err and 1 = nil,
// so `zeroinitializer` reads back as `ok(0)` — a non-nil some(zero). Store the
// nil discriminant instead. This matters most for a named OUT-parameter that the
// body returns without assigning (e.g. `hashmap.get` on a miss, which just falls
// out of its probe loop): the write-back then published either uninitialized
// garbage or a stale `ok` from a previously reused slot, so a removed key still
// came back "found" carrying the previous call's payload
// (tests/mem-safety/map-tombstone.no, tests/map-generics.no). Written Dst/params
// overwrite this, so the extra store is dead for every value that is actually
// assigned.
//
// OUT-PARAMETERS are always zeroed as well, and the predicate is deliberately
// WIDER than the drop predicate above. An out-param slot is write-only from the
// caller's point of view, so the callee may read it BEFORE writing —
// `out.push(x)` reads {len, cap, data} to decide whether to grow, `out[i] = v`
// drops the previous element, `out += ...` reads the old buffer. Leaving that
// slot as stack garbage hands those reads a random %vec/%str-long: push's grow
// path then calls `nolang_free(<random pointer>)` ("pointer being freed was not
// allocated", abort) or, when the garbage looks like a plausible {len, cap},
// allocates/deep-frees whatever len/cap say — measured with
// `fill(n) (b box) { b.data.push(65) }` (a []byte INSIDE an out-param struct,
// where `structSlotNeedsZero` says false because the analysis does not treat a
// `[]byte` field as an owned leaf): abort trap on the first push, and the same
// shape with a garbage len grows without bound. Zeroing costs one store per
// out-param per call and makes "an untouched out-param reads as the zero value"
// a hard invariant instead of luck.
func (c *codegen) emitBorrowSafeZero(lt, s string) {
	if lt == "void" {
		return
	}
	if isOptionType(lt) {
		// zeroinitializer would be ok(0), not nil.
		c.optStoreTag(s, c.optDeclLTOfLLVM(lt), 1)
		return
	}
	fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, s)
}

func (c *codegen) emitSlotZeroInit(lt string, owned bool, v ValueID, s string) {
	if isOptionType(lt) {
		c.optStoreTag(s, c.optDeclLTOfLLVM(lt), 1)
		return
	}
	// A tagged enum can own heap at the VALUE level while Type.Owned stays false
	// (see Module.enumOwnsPayload). Its slot therefore needs the same safe zero
	// state as str/vec/struct slots: drop placement also cleans up loop locals on
	// exits reached before their defining instruction ran.
	if !owned && !c.mod.enumOwnsPayload[v] && !c.structSlotNeedsZero(lt) && !c.resultParam[v] {
		return
	}
	// A STRUCT THAT GETS A DROP must start zeroed even though it is not `owned`
	// (Type.Owned is false for a struct — it is only true for str/vec/[]T/map/
	// ?owned). Before structs with inline owned `str` leaves had a destructor
	// this was harmless: an uninitialized slot was simply never read. With the
	// destructor, a struct local that every branch leaves unwritten (a loop that
	// only assigns it in one arm) frees stack garbage — `free(0xffffffffffffffff)`,
	// "pointer being freed was not allocated", abort. Verified:
	// tests/diff-debug.no. Guarded by the SAME predicate as the drop, so a struct
	// that is never dropped pays nothing.
	fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, s)
}

func (c *codegen) emitFunc(f *Function) error {
	// Call temporaries (`%cargN`, `%cresN`, `%icrN`, ...) are discovered only
	// while the block that contains the call is being emitted — which may be a
	// loop body — but they have to end up in the ENTRY block (hoistEntryAllocas).
	// Emit into a scratch builder and splice the fixed-up text into the module
	// when the function is done, so the rewrite never has to scan the module.
	outer := c.sb
	var fn strings.Builder
	c.sb = &fn
	defer func() {
		c.sb = outer
		outer.WriteString(hoistEntryAllocas(fn.String()))
	}()
	c.cf = f.ID
	c.curFn = f
	c.resultParam = map[ValueID]bool{}
	c.resultParamAlias = map[ValueID]bool{}
	c.borrowTargets = map[ValueID]bool{}
	resultParamIndex := map[ValueID]int{}
	for i, rp := range f.ResultParams {
		c.resultParam[rp] = true
		resultParamIndex[rp] = i
	}
	// Writable output parameters ARE the caller's storage, by default and
	// without exception: no annotation, no per-function whitelist, no
	// module-wide "is this callee borrowed anywhere" scan. Call sites that
	// cannot lend a slot (fresh binding, aliased read argument) pass a zeroed
	// %cres temporary instead, which is exactly the old copy-back contract —
	// so the callee does not need to know which kind of site called it.

	// Reject unsupported types (struct/vec/option/ptr) for a clean fallback.
	for _, p := range f.Params {
		// Function-pointer parameters are supported via the by-reference ABI
		// (see the param-declaration branch below); their void(...)* type is
		// not in supportedLLVM's scalar/aggregate list, so exempt them here.
		if pv := c.mod.Value(p); pv != nil {
			if ty := c.mod.Type(pv.Type); ty != nil && ty.Kind == KindFunc {
				continue
			}
		}
		lt, _ := c.ptype(p)
		if !supportedLLVM(lt) {
			return c.failAbort(nil, codegenTraceID, "unsupported param type %s in func %s", lt, f.Name)
		}
	}
	for _, bid := range f.Blocks {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil {
				continue
			}
			// Slots lent to a writable group must be re-usable after a drop
			// (see clearDroppedSlot). Collect them before any instruction is
			// emitted, because a drop may precede the lending call.
			if inst.BorrowOutSlots {
				for _, rv := range inst.Results {
					if rv > NoVal {
						c.borrowTargets[rv] = true
					}
				}
			}
			// Build the defInst map: record which instruction produced each
			// value, so emitCallBody can detect a method-call receiver that is
			// the result of OpGetField and pass the struct field's GEP address
			// directly (so mutations propagate back to the struct, e.g.
			// `m.rows.push(x)`).
			//
			// A value id here is a VARIABLE, not an SSA name: `line = lines[0]`
			// defines `line` with the OpIndex, and a later `line = line.trim()`
			// re-defines the SAME id with a move-like instruction. The
			// projection describes where the FIRST definition's storage lives;
			// after a rebinding the value is back in its own slot, so a second
			// definition must RETRACT the entry. Keeping it made every read of
			// the rebound variable project to the stale container element:
			//   lines = ['  a  ']
			//   line  = lines[0]
			//   line  = line.trim()
			//   line.len()      ; read &lines[0].len (= 5), not line's (= 1)
			// The content was right and only the length was stale, because the
			// trim result was written to line's own slot (which nobody read)
			// while the length was read back through the container element.
			if d := definedValue(inst); d > NoVal {
				c.defCount[d]++
				if c.defCount[d] > 1 {
					delete(c.defInst, d)
				} else {
					c.defInst[d] = iid
				}
			}
			if inst.Dst > NoVal {
				// Function-pointer constants (a fn name passed as a callback)
				// have a void(...)* MIR type that supportedLLVM does not list;
				// they are referenced by @name directly (loadVal) and need no
				// special handling, so skip the gate for them.
				if dv := c.mod.Value(inst.Dst); dv != nil {
					if ty := c.mod.Type(dv.Type); ty != nil && ty.Kind == KindFunc {
						continue
					}
				}
				lt, _ := c.ptype(inst.Dst)
				if !supportedLLVM(lt) {
					return c.failAbort(inst, codegenTraceID, "unsupported value type %s in func %s", lt, f.Name)
				}
			}
		}
	}

	// Build LLVM parameter declarations (f.Params order). Owned -> pointer param.
	// Result (out-) parameters are ALWAYS passed as pointers regardless of
	// ownership: the caller provides an out-pointer that emitReturn writes back
	// into, so declaring them by-value (as the non-owned branch would) clashes
	// with the `store ...* %pp` in emitReturn.
	//
	// A COROUTINE takes no user parameters at all: its LLVM signature is the
	// scheduler's `void (i8* task)`, the arguments arrive in the frame the
	// spawn site filled, and the result pointer is recovered from the task (see
	// the coro prologue after the entry label).
	coro := f.IsCoro && f.Coro != nil
	var decls []string
	c.paramPtr = map[ValueID]string{}
	if coro {
		decls = []string{"i8* %task_ptr"}
	} else {
		idx := 0
		for _, p := range f.Params {
			lt, owned := c.ptype(p)
			pk := KindUnknown
			if v := c.mod.Value(p); v != nil {
				if ty := c.mod.Type(v.Type); ty != nil {
					pk = ty.Kind
				}
			}
			pn := fmt.Sprintf("%%p%d", idx)
			if c.resultParam[p] {
				decls = append(decls, lt+"* "+pn)
			} else if pk == KindFunc {
				// Function-pointer parameters are passed BY REFERENCE: the caller
				// hands a `void(...)**` (address of the slot holding the fn ptr),
				// so the callee receives a pointer and loads the fn ptr from it —
				// identical to how the by-ref argument ABI passes every other
				// parameter. Declaring it by-value (`void()* %pN`) would clash with
				// the caller's `void()**` argument and reject at opt/link time.
				decls = append(decls, lt+"* "+pn)
			} else if byPointerLLVM(lt, owned) {
				decls = append(decls, lt+"* "+pn)
			} else {
				decls = append(decls, lt+" "+pn)
			}
			c.paramPtr[p] = pn
			idx++
		}
	}
	name := c.fname[f.ID]
	fmt.Fprintf(c.sb, "define void @%s(%s) {\n", name, strings.Join(decls, ", "))

	// Pre-create alloca slots for all values (params + Dst) in the entry block.
	// Start from a fresh map but re-seed module-global slots (@name) so that
	// references to module constants (e.g. crypto/aes.SBOX) inside any function
	// resolve to their @global address (emitIndex/emitGetField GEP from it).
	c.valSlot = map[ValueID]string{}
	c.aliasSlotIdx = map[ValueID]int{}
	c.aliasSlotsPtr = ""
	// Out-buffer aliases live in an entry-block alloca indexed by ValueID.
	// Pre-scan this function's slice results and move endpoints so every
	// producer/consumer has a slot, without paying for unused values.
	for _, bid := range f.Blocks {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpSliceOp:
				c.addAliasSlot(inst.Dst)
			case OpMove:
				c.addAliasSlot(inst.Args[0])
				if dst := moveDst(inst); dst != NoVal {
					c.addAliasSlot(dst)
				}
			}
		}
	}
	for gid, gslot := range c.globalSlots {
		c.valSlot[gid] = gslot
	}
	entry := f.Blocks[0]
	fmt.Fprintf(c.sb, "%s.bb0:\n", name)
	// Must come AFTER the entry label: instructions emitted before any label
	// are invalid LLVM (clang: "expected instruction opcode").
	if n := len(c.aliasSlotIdx); n > 0 {
		c.aliasSlotsPtr = c.treg("alias")
		fmt.Fprintf(c.sb, "  %s = alloca [%d x i8*], align 8\n", c.aliasSlotsPtr, n)
		fmt.Fprintf(c.sb, "  store [%d x i8*] zeroinitializer, [%d x i8*]* %s, align 8\n", n, n, c.aliasSlotsPtr)
	}
	c.coroFrameReg = ""
	if coro {
		c.emitCoroPrologue(f)
	}
	// Coroutine input parameters live in frame slots that the spawn site fills
	// before enqueueing; allocaFor must not zero them again (see the coro
	// branch below). Result params are excluded: they alias the spawn-provided
	// result buffer and are never in f.Params.
	isInputParam := map[ValueID]bool{}
	for _, p := range f.Params {
		if !c.resultParam[p] {
			isInputParam[p] = true
		}
	}
	slotIdx := 0
	allocaFor := func(v ValueID) string {
		if s, ok := c.valSlot[v]; ok {
			return s
		}
		lt, owned := c.ptype(v)
		if lt == "void" {
			// Void values carry no data; never allocate a slot (LLVM rejects
			// `alloca void`). They are dead bindings such as `let x = voidFn()`
			// and are skipped by consumers — loadVal returns ("void","undef").
			return ""
		}
		if coro {
			// FRAME SLOT: the value must survive a suspension, so it lives in
			// the heap frame instead of the stack. The address is a plain
			// `getelementptr` — everything downstream keeps emitting
			// load/store against it unchanged.
			ord, ok := f.Coro.SlotIdx[v]
			if !ok {
				return ""
			}
			s := fmt.Sprintf("%%cs.%d", ord)
			fmt.Fprintf(c.sb, "  %s = getelementptr %%%s, %%%s* %s, i32 0, i32 %d\n",
				s, f.Coro.FrameName, f.Coro.FrameName, c.coroFrameReg, ord+CoroFrameHeader)
			c.valSlot[v] = s
			if c.valSlotLT == nil {
				c.valSlotLT = map[ValueID]string{}
			}
			c.valSlotLT[v] = lt
			// The zero-initialisation is emitted into the state-0-only block:
			// it must run once, when the frame is fresh, and never again.
			//
			// INPUT PARAMETERS ARE SEEDED BY THE SPAWN SITE, NOT ZEROED HERE.
			// emitCoroutineRun writes every argument into its frame slot right
			// when the frame is allocated (sorted before enqueue). Running
			// emitSlotZeroInit for those same slots on the fresh-task path
			// overwrites the seeded value — for an owned parameter (str/vec/…)
			// that meant the body started with an empty string: measured
			// `f-async = (s str) (n i64) { n = s.len-bytes() }` returned 0,
			// and the same happened after any await inside a function that took
			// a str parameter. Scalars escaped it only because emitSlotZeroInit
			// skips non-owned types. Result params are not in f.Params (self is
			// the first ResultParam), so this check cannot disturb them.
			if !isInputParam[v] {
				saved := c.sb
				c.sb = &c.coroInit
				c.emitSlotZeroInit(lt, owned, v, s)
				c.sb = saved
			}
			return s
		}
		s := fmt.Sprintf("%%v%d.s", slotIdx)
		slotIdx++
		fmt.Fprintf(c.sb, "  %s = alloca %s\n", s, lt)
		c.emitSlotZeroInit(lt, owned, v, s)
		// Callee side of writable-group borrowing: a result param that still
		// gets a private slot (coroutine frame / method self) is seeded from
		// the caller's storage so reads see the caller's current value. The
		// ordinary path never reaches here — the aliasing branch below runs
		// first and sets valSlot to the incoming pointer, so allocaFor returns
		// early for every non-coroutine out-param.
		if c.resultParam[v] && !(f.IsMethod && resultParamIndex[v] == 0) {
			if pin := c.paramPtr[v]; pin != "" {
				c.loadSeq++
				tmp := fmt.Sprintf("%%brp.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", tmp, lt, lt, pin)
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, tmp, lt, s)
			}
		}
		c.valSlot[v] = s
		if c.valSlotLT == nil {
			c.valSlotLT = map[ValueID]string{}
		}
		c.valSlotLT[v] = lt
		return s
	}
	// By-pointer parameters (owned values, aggregates `[N x T]`, structs /
	// %vec / %option, and already-pointer types) are passed by reference. Alias
	// their slot directly to the incoming param pointer so the body reads AND
	// writes THROUGH the caller's storage — matching the legacy codegen and
	// Nolang's reference semantics for arrays/structs. This is essential for
	// mutation propagation: `inner-write(s [32]byte) { s[i] = ... }` must modify
	// the caller's array, and `self.field = ...` inside a method must update the
	// caller's receiver. Copying the param into a fresh local alloca (the old
	// behaviour) silently discards those writes — the test-arr-param "first 8
	// bytes zero" bug, and the by-value-vs-by-reference bug that broke mutating
	// std methods (vec.insert / vec.remove / vec.reverse …).
	//
	// Only by-pointer params are aliased. Scalar (non-owned, non-pointer) params
	// are declared by value (`i64 %p0`); their `paramPtr` is a by-value name, so
	// aliasing valSlot to it and then `load i64, i64* %p0` would be a type error
	// opt rejects ("%p0 defined with type 'i64' but expected 'ptr'"). Scalars are
	// copied into a normal slot below. The receiver is just a (usually
	// by-pointer) param, so it is covered by this same loop — no special case.
	if !coro {
		for _, p := range f.Params {
			if c.resultParam[p] {
				// self (the first result param of a method) IS aliased to the
				// caller's pointer so in-body mutations propagate directly.
				// Other result params are written back by emitReturn.
				if f.IsMethod {
					isSelf := false
					if len(f.ResultParams) > 0 && f.ResultParams[0] == p {
						isSelf = true
					}
					if isSelf {
						c.valSlot[p] = c.paramPtr[p]
						continue
					}
				}
				// A result param IS the caller's storage — always. No alloca, no
				// zero init, no load/copy-back: the body reads the caller's
				// current value and every write lands in the caller's storage.
				// Ordinary (non-borrowing) call sites zero their %cres temporary
				// before the call, so an untouched result still reads as the
				// zero value there, while a lending site sees its own old value.
				if c.paramPtr[p] != "" {
					c.valSlot[p] = c.paramPtr[p]
					c.resultParamAlias[p] = true
					continue
				}
				continue // out-param without an incoming pointer (coroutine frame)
			}
			plt, powned := c.ptype(p)
			if powned || byPointerLLVM(plt, powned) || strings.HasSuffix(plt, "*") {
				c.valSlot[p] = c.paramPtr[p]
			}
		}
	}
	// params
	for _, p := range f.Params {
		allocaFor(p)
	}
	// all dst across blocks
	for _, bid := range f.Blocks {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil {
				continue
			}
			if inst.Dst > NoVal {
				allocaFor(inst.Dst)
			}
			// Multi-result calls (x, y = f()) carry additional result values
			// in Results[1:]; each needs its own alloca slot or loadVal of the
			// second+ target returns "void" and the consumer (e.g. print(b))
			// fails.
			for _, rv := range inst.Results {
				if rv > NoVal {
					allocaFor(rv)
				}
			}
		}
	}
	// store incoming params into slots (skip out-params and by-pointer params).
	// A coroutine takes none: its parameters were written straight into the
	// frame by the spawn site (emitCoroRun), which is what makes them survive a
	// suspension.
	if !coro {
		for _, p := range f.Params {
			if c.resultParam[p] {
				continue // out-param: written back by emitReturn
			}
			lt, owned := c.ptype(p)
			slot := c.valSlot[p]
			if lt == "void" || slot == "" {
				continue
			}
			// By-pointer params were aliased to the caller's pointer above, so
			// their slot IS that pointer; the body reads/writes through it. Do NOT
			// copy into a local slot (that would discard the caller's writes).
			// Scalar (by-value) params are aliased to nothing, so their slot is a
			// fresh alloca; store the incoming value into it here.
			if owned || byPointerLLVM(lt, owned) || strings.HasSuffix(lt, "*") {
				continue
			}
			pin := c.paramPtr[p]
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, pin, lt, slot)
		}
	}

	// Assign LLVM labels for EVERY block BEFORE emitting any of them. LLVM text
	// allows forward references, but our emitTerm reads labelFor[target] at the
	// moment the terminator is written; if labels are populated lazily during the
	// emission loop, a block that terminates to a later block sees an empty label
	// (producing the malformed `br label %`). Pre-populating fixes that.
	c.labelFor = map[BlockID]string{}
	c.labelFor[entry] = fmt.Sprintf("%s.bb0", name)
	for bi := 1; bi < len(f.Blocks); bi++ {
		bid := f.Blocks[bi]
		c.labelFor[bid] = fmt.Sprintf("%s.bb%d", name, bi)
	}

	// emit entry block insts + term
	if coro && entry == f.Coro.Dispatch {
		// The synthetic entry holds no instructions of its own: bb0 is the
		// frame pointer + the slot GEPs, and the dispatch is the state chain.
		if err := c.emitCoroDispatch(f); err != nil {
			return err
		}
	} else if err := c.emitBlock(f, entry, allocaFor); err != nil {
		return err
	}
	// remaining blocks
	for bi := 1; bi < len(f.Blocks); bi++ {
		bid := f.Blocks[bi]
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		fmt.Fprintf(c.sb, "%s.bb%d:\n", name, bi)
		if err := c.emitBlock(f, bid, allocaFor); err != nil {
			return err
		}
	}
	c.sb.WriteString("}\n")
	c.cf = NoFunc
	return nil
}

// hoistEntryAllocas rewrites one emitted LLVM function so that every STATIC
// `alloca` lives in the function's entry block.
//
// WHY THIS IS NECESSARY: in LLVM an `alloca` is not a declaration — it is an
// instruction that reserves stack space *each time it executes*, and that space
// is reclaimed only when the function returns. A call temporary is emitted at
// the call site, so a call inside a loop grows the stack once per iteration,
// without bound. Measured on darwin/arm64 (8 MB default stack):
//
//	m [str]i64 = {}
//	i <- [0..200000) { m.put('key', 1) }
//
// segfaulted (rc=139) after ~180k iterations with peak RSS still only 15.6 MB —
// a stack overflow, not a heap exhaustion. The optimized IR still contained
// `%carg12 = alloca %str-long` and `%cres14 = alloca i1` inside the loop body;
// LLVM's LICM does not hoist them, and mem2reg/SROA cannot promote an alloca
// that is not in the entry block. The same shape is harmless when the callee is
// inlined (a 300k-iteration loop calling a tiny local function keeps every
// alloca out of the body), which is why the bug only shows up on calls to
// non-inlined functions.
//
// Moving the alloca into the entry block is dominance-safe (the entry block
// dominates every block) and semantics-preserving for these temporaries: each
// is written before every read — the call argument is stored into it
// immediately, and the out-param is written by the callee — so reusing one
// slot across iterations is not observable. Recursion is unaffected: every
// invocation still gets its own frame.
//
// DYNAMIC allocas (`%s = alloca i8, i64 %n`) are deliberately left in place:
// their element count may be an SSA register defined by a later block, which
// the entry block does not dominate. Moving one would produce invalid IR.
func hoistEntryAllocas(fnIR string) string {
	lines := strings.Split(fnIR, "\n")
	// The entry block is the first basic-block label in the function. Block
	// labels are the only lines that end with ':' (instructions, `define`, and
	// `= type` lines all end otherwise), so the first such line IS the entry —
	// regardless of indentation. Indentation must NOT be used to find it: a
	// function whose entry label is indented (e.g. `_nolang_main.bb0:`) would
	// otherwise be skipped, and the scanner would mis-pick a later col-0 label
	// (such as a codegen-injected error-handling block) as the entry, mangling
	// the function (see emitArith's recoverable-error branch).
	entry := -1
	for i, ln := range lines {
		if ln == "" {
			continue
		}
		if strings.HasSuffix(strings.TrimRight(ln, " \t"), ":") {
			entry = i
			break
		}
	}
	if entry < 0 {
		return fnIR
	}
	var hoisted []string
	kept := make([]string, 0, len(lines))
	for i, ln := range lines {
		if i > entry && isHoistableAlloca(ln) {
			hoisted = append(hoisted, ln)
			continue
		}
		kept = append(kept, ln)
	}
	if len(hoisted) == 0 {
		return fnIR
	}
	out := make([]string, 0, len(kept)+len(hoisted))
	out = append(out, kept[:entry+1]...)
	out = append(out, hoisted...)
	out = append(out, kept[entry+1:]...)
	return strings.Join(out, "\n")
}

// isHoistableAlloca reports whether ln is a static `alloca` that can be moved
// into the entry block: `  %name = alloca <type>[, <const count>][, align N]`
// with no register operands.
func isHoistableAlloca(ln string) bool {
	t := strings.TrimSpace(ln)
	if !strings.HasPrefix(t, "%") {
		return false
	}
	const marker = " = alloca "
	eq := strings.Index(t, marker)
	if eq < 0 {
		return false
	}
	rest := t[eq+len(marker):]
	if strings.Contains(rest, "addrspace") {
		return false // unknown form: leave it exactly where it is
	}
	// parts[0] is the allocated type (a named struct like `%str-long` may
	// legitimately start with '%'); every later part is an operand.
	for _, p := range strings.Split(rest, ",")[1:] {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "align ") {
			continue
		}
		if strings.Contains(p, "%") {
			return false // register operand, e.g. `alloca i8, i64 %n`
		}
	}
	return true
}

func (c *codegen) emitBlock(f *Function, bid BlockID, allocaFor func(ValueID) string) error {
	blk := c.mod.Block(bid)
	if blk == nil {
		return nil
	}
	for _, iid := range blk.Insts {
		inst := c.mod.Inst(iid)
		if inst == nil {
			continue
		}
		if err := c.emitInst(f, inst, allocaFor); err != nil {
			if errors.Is(err, errCodegenDeferred) {
				// Already recorded with a source span: skip this instruction
				// and keep scanning the block for other bad sites.
				continue
			}
			return err
		}
	}
	if f.IsCoro && f.Coro != nil {
		if p, ok := f.Coro.Parks[bid]; ok {
			// A parking block's terminator is the suspension itself, so the
			// MIR terminator (a plain OpReturn, kept so the pre-existing
			// analyses still see a sink) must NOT be emitted.
			return c.emitCoroPark(f, p)
		}
	}
	if blk.Term != nil {
		if err := c.emitTerm(f, blk.Term); err != nil {
			return err
		}
	}
	return nil
}

// loadVal returns the LLVM type and a register name holding the value of v. Unlike
// a bare `load ...` expression (which is illegal as a call/arith operand in LLVM
// IR), it materializes the load into a uniquely-named register so the result can be
// used anywhere a value is expected. A single value may be loaded multiple times;
// each call emits a fresh register to avoid name collisions.
func (c *codegen) loadVal(v ValueID) (string, string) {
	if val := c.mod.Value(v); val != nil {
		if t := c.mod.Type(val.Type); t != nil && t.Kind == KindFunc {
			fnLT := c.llvmTypeOf(t) // void (Param*, ...)*
			// A function-pointer constant is referenced directly by its @name;
			// there is no storage to load from. Return (type, value) consistently
			// with the local branch below so callers can use the second result as
			// the value token.
			if val.Name != "" {
				// Resolve the raw function name through FuncByName -> c.fname
				// so the referenced symbol matches the (sanitized) definition
				// emitted by EmitLLVM. Function definitions are sanitized
				// (e.g. `my-setup` -> `@my_setup`), but the constant's Name
				// carries the RAW HIR name (`my-setup`); emitting `@my-setup`
				// directly would dangle ("use of undefined value '@my-setup'").
				if cid, ok := c.mod.FuncByName[val.Name]; ok {
					if sym, ok := c.fname[cid]; ok {
						return fnLT, "@" + sym
					}
				}
				return fnLT, "@" + val.Name
			}
			// A fn-typed local/parameter: the function pointer is stored in its
			// slot. Load it (the slot holds a `void(...)*`); callers store it
			// into a fresh alloca and pass that address (see emitCallBody's
			// KindFunc-argument branch), matching the by-reference fn param ABI.
			if slot := c.valSlot[v]; slot != "" {
				c.loadSeq++
				reg := fmt.Sprintf("%%fnlv.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", reg, fnLT, fnLT, slot)
				return fnLT, reg
			}
		}
	}
	lt, _ := c.ptype(v)
	slot := c.valSlot[v]
	if lt == "void" {
		// A genuinely void value has no storage, so there is nothing to load.
		// This is the common, legitimate case (a unit/() result, or a call to a
		// void function used for its side effects): callers test for `"void"`
		// and skip the value — see emitCall's print loop (`argT == "void"` ->
		// continue). Measured on the full corpus: 51 of the 55
		// NOLANG_MIR_DEBUG_UNDEF hits are this branch and every one of them is
		// correct; making it fail would break legitimate code en masse.
		return "void", "undef"
	}
	if slot == "" {
		// THE SILENT-UNDEF HOLE (bug #85, docs/MIR_DESIGN.md §12 #85).
		//
		// A value with a real (non-void) LLVM type but no alloca slot is a
		// *lowering failure*: the consumer is asking for a value that no
		// instruction ever produced. Handing back `undef` compiles cleanly,
		// runs, and exits 0 — LLVM folds `undef` into any value it needs — so
		// the failure is invisible:
		//
		//   i <- [0..3): { print('item' + i.to-str()) }   (tests/mem-safety/
		//   str-concat-leak.no, and /tmp/fz/c1.no)
		//
		// lowers to `call dst=0 args=[3]` (the `i.to-str()` call never gets a
		// result value: Dst = NoVal) followed by `add dst=12:str args=[11 0]`,
		// i.e. the concat's second operand IS NoVal. This function then
		// returned `undef`, the IR became
		// `@str_concat(%str-long %lv13, %str-long undef)`, and the program
		// printed 0..775 MB of stack bytes with rc=0.
		//
		// The legacy backend carried a guard of exactly this shape — its
		// emitArgAsStrLong hard-errored with "expression produced empty value"
		// — so both backends recognised the condition and only one reported
		// it. Ringing here restores that parity: the only two corpus files that
		// reach this branch (tests/mem-safety/str-concat-leak.no and
		// tests/std-hash.no) both carry legacy-baseline rc=1, and after
		// the guard their fingerprints are BYTE-IDENTICAL to that frozen
		// semantic oracle (`1 e3b0c442…`, empty stdout). So this is the
		// oracle's own verdict, not a regression — see docs/MIR_DESIGN.md
		// §13.3.17 ③ for why `no build` rc and `no run` rc must not be
		// confused when checking that claim.
		//
		// The `else` arm has never been observed on real input: every
		// non-NoVal hit in the corpus is a legitimate void value (the branch
		// above). It is kept so that the other half of the class cannot
		// silently return `undef` again.
		//
		// c.diag(nil, codegenTraceID, ) accumulates instead of aborting, so ONE build reports every
		// offending site in the function — which is why this replaces the
		// NOLANG_MIR_DEBUG_UNDEF measurement pass (kept below for log greps).
		if v == NoVal {
			c.diag(nil, codegenTraceID, "func %s: consumer reads value 0 (NoVal), which no instruction produced — "+
				"a lowering failure previously emitted as `undef` (bug #85); "+
				"the instruction feeding this operand has no Dst", c.fname[c.cf])
		} else {
			c.diag(nil, codegenTraceID, "func %s: value %d has LLVM type %s but no storage slot — "+
				"nothing produced it, and the `undef` fallback would silently "+
				"miscompile (bug #85)", c.fname[c.cf], v, lt)
		}
		if os.Getenv("NOLANG_MIR_DEBUG_UNDEF") != "" {
			fmt.Fprintf(os.Stderr, "[mir-undef] func=%s value=%d llvm=%q slot=%q\n",
				c.fname[c.cf], v, lt, slot)
		}
		return lt, "undef"
	}
	// #83 SROA guard: for large aggregate types, do NOT emit a `load T` —
	// loading a 22KB struct into an SSA value triggers SROA to scalarize
	// every nested field, causing compile-time explosion. Return the slot
	// pointer directly; callers that need to copy the value should use
	// memcpy (see emitMove/emitGetField/emitSetField/emitReturn, all of
	// which have shouldUseMemcpy guards). Callers that use the returned
	// value for arithmetic/comparison/store will get the slot pointer,
	// which is fine for aggregate types because they are never used in
	// scalar operations — they are only stored/loaded/copied/fielded.
	if c.shouldUseMemcpy(lt) {
		return lt, slot
	}
	// 窄槽護欄：槽位可能比值的 LLVM 型別**窄**（byte/u8/i8 分配 1 位元組槽，而
	// MIR 把整數拉平為 i64）。直接發 `load i64, i64* %slot` 在 opaque pointer 下
	// LLVM 不報錯，卻靜默讀走相鄰棧的 7 個位元組——option 寫入 ok 臂取到的索引
	// 因此帶高位垃圾，crypto/aes 的 SBOX 查表越界 SIGSEGV（2026-10-30 aes 回歸
	// 根因）。以槽位寬度載入、再零/符號擴展到值的型別。
	if slt := c.valSlotLT[v]; slt != "" && slt != lt && isIntType(slt) && isIntType(lt) {
		c.loadSeq++
		nr := fmt.Sprintf("%%lvn.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", nr, slt, slt, slot)
		c.loadSeq++
		reg := fmt.Sprintf("%%lv.%d", c.loadSeq)
		op := intSlotCastOp(slt, lt, c.rawTypeOfValue(v))
		fmt.Fprintf(c.sb, "  %s = %s %s %s to %s\n", reg, op, slt, nr, lt)
		return lt, reg
	}
	c.loadSeq++
	reg := fmt.Sprintf("%%lv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", reg, lt, lt, slot)
	return lt, reg
}

// optionTag returns an i64 register holding the option's discriminant (tag,
// field 0). nolang `opt == nil` / `opt == err` always compares the tag, not the
// whole struct, so callers (e.g. emitCmp) extract it before an integer icmp.
// isEnumLLVMType reports whether lt is a tagged-enum layout (%tenum_<name>).
func isEnumLLVMType(lt string) bool {
	return strings.HasPrefix(lt, "%tenum_")
}

// enumTagOf extracts an enum value's discriminant (field 0) and returns an i64
// register holding it. The tag is stored at a width chosen from the variant
// count (layout.go tagWidth), so the read is a load/extractvalue at THAT width
// followed by a zext: every caller compares it as an i64.
func (c *codegen) enumTagOf(v, enumLT string) string {
	ei := c.taggedEnumByLLVM(enumLT)
	tagLT := c.enumTagLT(ei)
	var raw string
	if c.shouldUseMemcpy(enumLT) {
		// Large enums: loadVal hands back a slot pointer rather than a loaded
		// value, so extractvalue is not applicable — GEP field 0 and load.
		c.loadSeq++
		gp := fmt.Sprintf("%%etg.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", gp, enumLT, enumLT, v)
		c.loadSeq++
		raw = fmt.Sprintf("%%et.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", raw, tagLT, tagLT, gp)
	} else {
		c.loadSeq++
		raw = fmt.Sprintf("%%et.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 0\n", raw, enumLT, v)
	}
	var b strings.Builder
	w := c.enumWidenTag(&b, raw, ei)
	c.sb.WriteString(b.String())
	return w
}

func (c *codegen) optionTag(v, optLT string) string {
	// #83 SROA guard: for large option types, loadVal returns a slot pointer
	// (not a loaded value), so extractvalue cannot be used. GEP field 0 (the
	// tag) and load the ONE-BYTE discriminant, then widen.
	if c.shouldUseMemcpy(optLT) {
		c.loadSeq++
		gp := fmt.Sprintf("%%otg.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", gp, optLT, optLT, v)
		c.loadSeq++
		raw := fmt.Sprintf("%%otr.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", raw, gp)
		c.loadSeq++
		r := fmt.Sprintf("%%ot.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", r, raw)
		return r
	}
	c.loadSeq++
	raw := fmt.Sprintf("%%otr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 0\n", raw, optLT, v)
	c.loadSeq++
	r := fmt.Sprintf("%%ot.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", r, raw)
	return r
}

// optionPayloadOf extracts an option's payload and returns it together with its
// LLVM type. Used when an option is compared against a plain value, or handed to
// a builtin that wants the bare element.
//
// With one `%option` for every element the payload type is no longer part of the
// LLVM type, so `src` (the MIR value) is what identifies it. A BOXED payload is
// returned as its ADDRESS rather than a loaded value — the same convention
// loadVal uses for large aggregates, and it keeps a 36 KB `load %json_json`
// away from SROA.
func (c *codegen) optionPayloadOf(src ValueID, val, optLT string) (string, string) {
	payload := c.optPayloadLTOf(src)
	if payload == "" {
		payload = "i64"
	}
	slot := c.optSlotOfValue(src)
	if slot == "" {
		return "", ""
	}
	addr := c.optPayloadTypedAddr(slot, payload, payload)
	if c.shouldUseMemcpy(payload) {
		return addr, payload
	}
	c.loadSeq++
	r := fmt.Sprintf("%%op.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", r, payload, payload, addr)
	return r, payload
}

func (c *codegen) emitInst(f *Function, inst *Inst, allocaFor func(ValueID) string) error {
	// A redefinition invalidates any stale out-buffer alias on the destination
	// slot (MIR values are reusable non-SSA slots). The producers below set the
	// alias again when the new value actually carries one; moves also clear via
	// moveDst, which is the destination for the `EmitMoveInto` shape.
	if inst.Dst != NoVal {
		c.setAlias(inst.Dst, "")
	}
	if inst.Op == OpMove {
		if dst := moveDst(inst); dst != NoVal {
			c.setAlias(dst, "")
		}
	}
	switch inst.Op {
	case OpConst:
		return c.emitConst(inst, allocaFor)
	case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpUDiv, OpUMod:
		return c.emitArith(f, inst)
	case OpNeg:
		return c.emitNeg(inst)
	case OpNot:
		return c.emitNot(inst)
	case OpCast:
		return c.emitCast(inst)
	case OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpULt, OpULe, OpUGt, OpUGe:
		return c.emitCmp(inst)
	case OpStrEq:
		return c.emitStrEq(inst)
	case OpAnd, OpOr:
		return c.emitLogic(inst)
	case OpBitAnd, OpBitOr, OpXor, OpShl, OpShr:
		return c.emitBitwise(inst)
	case OpDrop:
		return c.emitDrop(inst)
	case OpMove:
		return c.emitMove(inst)
	case OpBorrow:
		return c.emitBorrow(inst)
	case OpRetain:
		return c.emitRetain(inst)
	case OpRelease:
		return c.emitRelease(inst)
	case OpClone:
		return c.emitClone(inst)
	case OpEnumNew:
		return c.emitEnumNew(inst)
	case OpEnumTag:
		return c.emitEnumTag(inst)
	case OpEnumField:
		return c.emitEnumField(inst)
	case OpIndex:
		return c.emitIndex(inst)
	case OpUtf8At:
		return c.emitUtf8At(inst)
	case OpIndexStore:
		return c.emitIndexStore(inst)
	case OpGetField:
		return c.emitGetField(inst)
	case OpSetField:
		return c.emitSetField(inst)
	case OpStructLit:
		// The struct slot is pre-allocated by the prologue (allocaFor runs over
		// every Dst value); field initializers are stored by the separate
		// OpSetField instructions. However, the prologue only zero-initializes
		// OWNED slots; a struct (e.g. hashmap-str-i64) is typically not owned,
		// so its alloca is left uninitialized. Without zeroing, fields not
		// touched by the initializer (or by init()) contain stack garbage —
		// free() on a random pointer -> trace/BPT trap. Legacy always stores
		// zeroinitializer for struct allocas; mirror that here.
		slot := c.valSlot[inst.Dst]
		if slot != "" {
			lt, _ := c.ptype(inst.Dst)
			if lt != "" && lt != "i64" && lt != "void" {
				fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, slot)
			}
		}
		return nil
	case OpFuncRef:
		// A function-reference value (OpFuncRef) carries a KindFunc type and
		// a Name; loadVal resolves it to `@funcname` directly. No IR needs to
		// be emitted here — the value is materialized at its use site.
		return nil
	case OpOptionWrap:
		return c.emitOptionWrap(inst)
	case OpTxtFromStr:
		return c.emitTxtFromStr(inst)
	case OpStrFromVec:
		return c.emitStrFromVec(inst)
	case OpSliceOp:
		return c.emitSliceOp(inst)
	case OpLen, OpCap:
		return c.emitLenCap(inst)
	case OpCall:
		return c.emitCall(f, inst)
	case OpRun:
		return c.emitAsyncRun(f, inst)
	case OpAwait:
		return c.emitAsyncAwait(f, inst)
	case OpThreadRun:
		return c.emitThreadRun(f, inst)
	case OpThreadJoin:
		return c.emitThreadJoin(f, inst)
	case OpTaskRetain:
		return c.emitTaskRetain(f, inst)
	case OpChanMake:
		return c.emitChanMake(inst)
	case OpChanSend:
		return c.emitChanSend(inst)
	case OpChanRecv:
		return c.emitChanRecv(f, inst, allocaFor)
	case OpChanSelectRecv:
		return c.emitChanSelectRecv(f, inst, allocaFor)
	case OpChanClose:
		return c.emitChanClose(inst)
	case OpYield:
		// Inside a coroutine the yield is the park terminator's job (coro.go
		// split the block at it), so the marker itself emits nothing. Outside
		// one there is no state machine to park, and the historical
		// "re-enqueue the current task and carry on" call is the only sensible
		// reading — it still gives the scheduler a chance to run others.
		if f.IsCoro && f.Coro != nil {
			return nil
		}
		c.sb.WriteString("  call void @nolang_async_yield()\n")
		return nil
	case OpReturn:
		c.sb.WriteString("  ret void\n")
		return nil
	default:
		return c.failDeferred(inst, codegenOpTraceID, "unsupported op %s in func %s", inst.Op, f.Name)
	}
}

func (c *codegen) emitConst(inst *Inst, allocaFor func(ValueID) string) error {
	if t := c.mod.Type(inst.Type); t != nil && t.Kind == KindFunc {
		// A function-pointer constant is referenced by its @name directly (see
		// loadVal); it carries no storage to materialize. Skip emission so we
		// never emit a (type-rejected) `store void()* @name, void()** %slot`.
		return nil
	}
	lt, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	// A void-typed constant (e.g. a unit/()` value) has no storage and cannot
	// be stored (LLVM rejects `store void zeroinitializer, void*`). Treat it as
	// a no-op — there is nothing to materialize.
	if lt == "void" || slot == "" {
		return nil
	}
	if inst.Type != NoType {
		t := c.mod.Type(inst.Type)
		if t != nil && t.Kind == KindStr {
			g := c.strGlobals[inst.Dst]
			fmt.Fprintf(c.sb, "  %%c%d = call %s @str_from_const(i8* getelementptr inbounds ([%d x i8], [%d x i8]* %s, i64 0, i64 0), i64 %d)\n", inst.Dst, lt, g.n, g.n, g.name, g.n)
			fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
			return nil
		}
	}
	if isOptionType(lt) {
		// `nil` is the only option constant the MIR subset emits. It is the
		// option's "none" discriminant: tag=1, payload=zero. A bare
		// zeroinitializer would be misread as some(0) by the option
		// load/store codegen, turning a `nil` into a non-nil some(0). The
		// payload type is derived from the option's own LLVM type so every
		// per-payload layout (`%option_<key>` = { i8 tag, [K x i64] })
		// initializes correctly.
		c.optStoreTag(slot, c.optDeclLTOfLLVM(lt), 1)
		return nil
	}
	switch lt {
	case "i64":
		fmt.Fprintf(c.sb, "  store i64 %d, i64* %s\n", inst.Int, slot)
	case "i8":
		// `byte`/`u8`/`i8` scalar constant. Missing this case sent every i8-typed
		// const into the zeroinitializer default, so a comptime-folded byte
		// arithmetic result (`hx[0][0] + ws[0][1]`, both operands comptime vec
		// elements) materialized as 0 — the value was computed correctly by
		// evalInfix and then thrown away at emission. Wider scalars never hit
		// this: every other KindInt raw lowers to i64 (llvmTypeOf), i128 has its
		// own case, char is i32, bool is i1. The fold-side range guard
		// (comptimeFold) guarantees the value fits, so the immediate is emitted
		// verbatim; an out-of-range value would be an LLVM verifier error (loud,
		// never silently wrong).
		fmt.Fprintf(c.sb, "  store i8 %d, i8* %s\n", inst.Int, slot)
	case "i128":
		// A 128-bit integer constant. IntBig carries the full decimal text for
		// values beyond int64 (so 2^63 / 2^64-1 / the i128 range do not truncate);
		// otherwise the int64 payload is widened into the i128 immediate.
		imm := inst.IntBig
		if imm == "" {
			imm = fmt.Sprintf("%d", inst.Int)
		}
		fmt.Fprintf(c.sb, "  store i128 %s, i128* %s\n", imm, slot)
	case "i32":
		// `char` is the i32 scalar (lowerCharLit emits OpConst with type char).
		// Without this case a char constant fell into the zeroinitializer
		// default and every char literal materialized as 0.
		fmt.Fprintf(c.sb, "  store i32 %d, i32* %s\n", inst.Int, slot)
	case "i1":
		fmt.Fprintf(c.sb, "  store i1 %d, i1* %s\n", inst.Int, slot)
	case "double":
		bits := math.Float64bits(inst.Flt)
		fmt.Fprintf(c.sb, "  store double 0x%016X, double* %s\n", bits, slot)
	case "float":
		// LLVM's hex FP literal is a 64-bit IEEE pattern even for `float`; the
		// emitter rounds to binary32 first and formatFloat32 writes that value
		// as a 16-digit literal. A raw Float32bits spelling is rejected by
		// llvm-as ("floating point constant invalid for type").
		fmt.Fprintf(c.sb, "  store float %s, float* %s\n", formatFloat32(inst.Flt), slot)
	default:
		// A struct constant is normally all-zero, but all-zero makes every
		// OPTION field some(zeroed payload) instead of nil — and for
		// `?actor[T]` the zeroed payload is handle 0, i.e. the root process.
		// Spell the struct out with nil discriminants when (and only when) it
		// actually contains an option field; otherwise keep the compact form.
		if ct := c.structZeroConstText(lt); ct != "" {
			fmt.Fprintf(c.sb, "  store %s, %s* %s\n", ct, lt, slot)
			return nil
		}
		fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, slot)
	}
	return nil
}

// structZeroConstText spells a struct-typed constant initializer in which every
// option field carries the NIL discriminant (tag 1) instead of tag 0 (= some).
// It returns "" when lt is not a known struct, when no field (at any nesting
// depth) is an option, or when a field cannot be spelled — the caller then
// keeps `zeroinitializer`, which is always well-formed.
//
// It exists because struct zeroing is the one place where the language's
// "an option's zero value is nil" rule (see nilOptionConstText) has to reach
// through a layout instead of a single value: `x T` declared without an
// initialiser, and any all-zero struct constant, would otherwise hand back
// some(zero) for every option field.
func (c *codegen) structZeroConstText(lt string) string {
	return c.structZeroConstTextAt(lt, nil)
}

// structZeroConstTextAt is structZeroConstText with the recursion stack of
// enclosing struct types. A struct that (transitively) contains ITSELF as a
// non-option field cannot be spelled with a finite constant, so the cycle
// simply reports "not spellable" and the caller keeps `zeroinitializer`.
func (c *codegen) structZeroConstTextAt(lt string, seen []string) string {
	for _, s := range seen {
		if s == lt {
			return ""
		}
	}
	key := c.structKeyOfLLVMType(lt)
	if key == "" {
		return ""
	}
	// Builtin LAYOUTs (vec / str / txt) are described by hand in MIR, not by
	// their source declaration: `vec`'s own fields mention a slice, whose LLVM
	// type IS `%vec`. Their zero value means "empty container", not "every
	// field zeroed", so rewriting them would be both pointless and recursive.
	if isBuiltinLayoutStruct(key) {
		return ""
	}
	fields := c.mod.StructFields[key]
	if len(fields) == 0 {
		return ""
	}
	seen = append(seen, lt)
	parts := make([]string, 0, len(fields))
	touched := false
	for _, f := range fields {
		if ty.IsOptionRaw(f.TypeRaw) {
			nc := c.nilOptionConstText(f.TypeRaw)
			if nc == "" {
				return ""
			}
			parts = append(parts, nc)
			touched = true
			continue
		}
		ft := c.mod.Type(c.mod.internType(f.TypeRaw))
		if ft == nil {
			return ""
		}
		flt := c.llvmTypeOf(ft)
		if flt == "" || flt == "void" {
			return ""
		}
		if sub := c.structZeroConstTextAt(flt, seen); sub != "" {
			parts = append(parts, sub)
			touched = true
			continue
		}
		parts = append(parts, flt+" zeroinitializer")
	}
	if !touched {
		return ""
	}
	return fmt.Sprintf("%s { %s }", lt, strings.Join(parts, ", "))
}

// structKeyOfLLVMType reverses the `"%"+sanitize(key)` naming used when a
// struct's LLVM type is declared, so a layout can be looked up from the type
// name alone.
func (c *codegen) structKeyOfLLVMType(lt string) string {
	if !strings.HasPrefix(lt, "%") {
		return ""
	}
	want := lt[1:]
	if _, ok := c.mod.StructFields[want]; ok {
		return want
	}
	for k := range c.mod.StructFields {
		if sanitize(k) == want {
			return k
		}
	}
	return ""
}

// nilOptionConstText spells an option-typed constant with the NIL discriminant
// (tag 1) and a zeroed payload, e.g. `%option_i64 { i8 1, [1 x i64] zero }`.
// It returns "" when the option's layout is unavailable, in which case the
// caller falls back to zeroinitializer (tag 0 = some).
//
// Why it exists: `zeroinitializer` on an option is tag 0, i.e. some(zero). A
// field the source never mentioned must read back as nil, and for `?actor[T]`
// the difference is "no handle" vs "handle pointing at the root process".
func (c *codegen) nilOptionConstText(optRaw string) string {
	elemRaw := ty.StripOptionRaw(optRaw)
	if elemRaw == "" {
		return ""
	}
	lay := c.optLayoutOfElem(elemRaw)
	if lay == nil || lay.LLVM == "" {
		return ""
	}
	slot := lay.SlotLT
	if slot == "" {
		slot = "[1 x i64]"
	}
	return fmt.Sprintf("%s { i8 1, %s zeroinitializer }", lay.LLVM, slot)
}

// emitOptionWrap builds a ?T option value (`%option_<key>`: `{ i8 tag, [K x i64] }`) from a
// single payload argument. It backs the nolang ?T constructors val/ok/some (tag
// 0) and err (tag 2). The discriminant comes from inst.Int (the tag set by the
// lowerer); inst.Args[0] is the payload value, whose ownership has already been
// transferred into the option by the move analysis (so it is exempt from
// dropping, and this store is the only free site). The payload's LLVM type is
// derived from the option type's element raw type and decides whether the
// payload goes inline into the option's own payload area or into a heap box.
func (c *codegen) emitOptionWrap(inst *Inst) error {
	// OpOptionWrap itself always defines a fresh value (Dst set). The
	// EmitMoveInto shape (Dst == NoVal, destination in Args[1]) reaches here
	// when insertDrops promotes a WRAP to OpClone: `o = c` into an
	// already-bound `o` lowers to EmitMoveInto, which carries neither
	// inst.Type nor a payload tag, so both are resolved from the destination
	// value instead. The tag defaults to 0 (val/ok/some), which is what a wrap
	// assignment means.
	dstVal := moveDst(inst)
	if dstVal <= NoVal {
		return c.failAbort(inst, codegenTraceID, "option-wrap has no destination in func %d", c.cf)
	}
	dstT, _ := c.ptype(dstVal)
	if dstT == "void" || dstT == "" {
		return nil
	}
	slot := c.valSlot[dstVal]
	if slot == "" {
		return c.failAbort(inst, codegenTraceID, "option-wrap destination has no slot in func %d", c.cf)
	}
	payloadLT := c.optPayloadLTOf(dstVal)
	if payloadLT == "" {
		_, payloadLT = c.optionType(optionElemRaw(c.mod.Type(inst.Type)))
	}
	tag := inst.Int
	if len(inst.Args) == 0 || inst.Args[0] == NoVal {
		// No payload (bare err / val / ok / some constructor, or a zero-arg
		// call): emit the discriminant with the requested tag and a zero
		// payload. tag 0 = val/ok/some, tag 2 = err (NOT the "none" tag 1,
		// which is reserved for nil / KNilLit).
		c.optStoreTag(slot, payloadLT, tag)
		return nil
	}
	src := inst.Args[0]
	svType, sv := c.loadVal(src)
	// `?str = <txt>`: the option's payload is a %str-long, but the value is the
	// 256-byte %txt stack buffer. Storing the buffer raw handed a %str-long
	// reader 24 bytes of TEXT (the ok arm printed the empty string, since the
	// first field of `{ [255 x i8], i8 }` is not a length). Materialise a real
	// str from the buffer's bytes and its length byte.
	if payloadLT == "%str-long" && svType == "%txt" {
		sv = c.strFromTxtValue(sv)
		svType = "%str-long"
	}
	// A fixed-array literal into a `?[]T` option must become a real slice
	// first: its bytes are the ELEMENTS, so storing them raw would make the
	// payload read back as {len=first-elem, cap=second-elem, ...}.
	if payloadLT == "%vec" && ty.IsContainerRaw(svType) {
		arrSlot := c.valSlot[src]
		if arrSlot == "" {
			c.loadSeq++
			arrSlot = fmt.Sprintf("%%owa.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca %s\n", arrSlot, svType)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", svType, sv, svType, arrSlot)
		}
		sv = c.vecFromArraySink(svType, arrSlot, c.arrayElemTypeID(src))
		svType = "%vec"
	}
	// An err payload is ALWAYS boxed — whatever its own size, whatever the
	// option's declared ok payload is, and whether or not the two types happen
	// to match. The read / drop / clone sides enter the unbox path
	// unconditionally under tag 2 (see errPayloadBoxed), so a write that left
	// the err payload inline would be mistaken for a box POINTER there.
	//
	// This used to be gated on `!optionPayloadInline(svType)`, i.e. on whether
	// the err payload would fit a *fresh default* option. Under the
	// per-payload layout that question is unrelated to the destination: a
	// 16-byte %err_err "fits" 264, so `cked ?i64 = err('bad')` was punned
	// inline into an 8-byte payload word, truncated to the str-long data
	// pointer, and then handed to nolang_free as if it were a box — SIGSEGV.
	//
	// The box is sized for WHAT IS BEING STORED (the err payload), not for the
	// declared ok payload: `err(...)` into a `?i64` boxes a whole err.err while
	// the declared payload is 8 bytes, and sizing the box by the latter would
	// copy only the first word and leave the box's msg/file descriptors as
	// garbage. svType is the err variant's own LLVM type, i.e. errPayloadLT().
	if tag == 2 && svType != "" && c.errPayloadBoxed() {
		if srcAddr := c.addrOfValue(src, svType, sv); srcAddr != "" {
			c.optStoreBoxedPayload(slot, payloadLT, tag, svType, srcAddr)
			return nil
		}
	}
	// Type-pun: the wrapped value's type differs from the declared payload and
	// the tag is 0 (the ok side, `x ?T = v` where v's class differs). Copy the
	// source's raw bytes into the payload area when they fit, else box them.
	if svType != "" && svType != payloadLT {
		c.optStoreRawBytes(slot, payloadLT, tag, svType, src, sv)
		return nil
	}
	if sv == "" {
		c.optStoreTag(slot, payloadLT, tag)
		return nil
	}
	if c.optionPayloadInline(payloadLT) {
		// Scalars, str, vec, small structs / arrays: store by value into the
		// (already zeroed) slot, then give the payload its own heap-owned
		// leaves / pointees — the inline analogue of what the box path below
		// does inside the box. Skipping it makes the option and its source
		// drop the same buffers.
		c.optStoreTag(slot, payloadLT, tag)
		c.optStoreInlinePayload(slot, payloadLT, payloadLT, sv)
		c.optCloneInlinePayloadInto(slot, payloadLT)
		if inst.Op == OpClone || c.mod.isParamValue(c.mod.Func(c.cf), src) {
			c.cloneEnumOptionWrapPayload(slot, payloadLT, src, svType, sv, false)
		}
		return nil
	}
	// Payload too big for the slot (or of unprovable size): heap-box it and
	// record the pointer. This also removes the old #83 SROA hazard — the
	// option is now a fixed 32 bytes regardless of how large the payload is,
	// so no `load %json_json` ever reaches SROA.
	srcAddr := c.addrOfValue(src, svType, sv)
	if srcAddr == "" {
		c.optStoreTag(slot, payloadLT, tag)
		return nil
	}
	c.optStoreBoxedPayload(slot, payloadLT, tag, payloadLT, srcAddr)
	if inst.Op == OpClone || c.mod.isParamValue(c.mod.Func(c.cf), src) {
		c.cloneEnumOptionWrapPayload(slot, payloadLT, src, svType, sv, true)
	}
	return nil
}

// unwrapOptionOperand extracts the ok-payload of an %option operand when the
// arithmetic/comparison destination is a plain scalar. The overflow-default
// integration makes integer arithmetic yield ?T, so a variable that holds such
// a result is typed %option; when it is reused as an operand of a scalar op
// (`%c = mul i64 %x, %y` where %y is %option) opt rejects the IR as "defined
// with type %option but expected i64". Mirroring legacy, the variable
// contributes its scalar payload (tag 0 = ok), never the {tag,payload} struct.
func (c *codegen) unwrapOptionOperand(src ValueID, t, v, dstLT string) (string, string) {
	if isOptionType(t) && !isOptionType(dstLT) && dstLT != "" {
		pv, pt := c.optionPayloadOf(src, v, t)
		if pv == "" {
			return t, v
		}
		if cv := c.coerce(pt, pv, dstLT); cv != "" {
			return dstLT, cv
		}
		return pt, pv
	}
	return t, v
}

func (c *codegen) emitArith(f *Function, inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	dstRaw := c.rawTypeOfValue(inst.Dst)
	slot := c.valSlot[inst.Dst]
	// The option type this arithmetic result is wrapped into; the payload is
	// stored through it, so its LLVM name comes from the destination's own type.
	declLT := c.optDeclLTOfValue(inst.Dst)
	aT, aV := c.loadVal(inst.Args[0])
	bT, bV := c.loadVal(inst.Args[1])
	// string concat: both operands should be %str-long. A mixed %str-long vs
	// integer operand (`s + n`) treats the integer as a single/decimal string,
	// so promote it to %str-long first (reuse @str_from_i64/@str_from_char). A
	// bare `call @str_concat(%str-long, i64)` is illegal and opt rejects it.
	if lt == "%str-long" {
		// `str * int` is string repeat (Nolang `s * n`), not concatenation.
		if inst.Op == OpMul {
			fmt.Fprintf(c.sb, "  %%c%d = call %s @_mir_str_repeat(%s %s, %s %s)\n", inst.Dst, lt, aT, aV, bT, bV)
			fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
			return nil
		}
		// strFromScalar, not emitIntToStr: a `char` operand must be UTF-8
		// ENCODED (so `'hi ' - s[0]` is "hi h"), while every other integer still
		// renders as decimal text. Both are an i64 at the LLVM level, so only the
		// value's source raw type can tell them apart — emitIntToStr rendered the
		// code point, giving "hi 104" for a plain `'hi ' - s[0]`.
		if aT != "%str-long" && isIntType(aT) {
			aV = c.strFromScalar(inst.Args[0], aV, aT)
		}
		if bT != "%str-long" && isIntType(bT) {
			bV = c.strFromScalar(inst.Args[1], bV, bT)
		}
		// A %txt operand must be widened to %str-long before @str_concat: the
		// result of the concat is a str (bounded txts cannot grow), and passing
		// the %txt value straight through emitted
		// `call %str-long @str_concat(%str-long %txt_value, ...)`, which
		// opt-verify rejects. strValueFromTxtValue gives the callee an owned
		// buffer, so the txt's inline storage is untouched.
		if aT == "%txt" {
			aV = c.strValueFromTxtValue(aV)
			aT = "%str-long"
		}
		if bT == "%txt" {
			bV = c.strValueFromTxtValue(bV)
			bT = "%str-long"
		}
		fmt.Fprintf(c.sb, "  %%c%d = call %s @str_concat(%s %s, %s %s)\n", inst.Dst, lt, lt, aV, lt, bV)
		fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
		return nil
	}
	// Overflow-default arithmetic: integer/float ops yield ?T. Unwrap any
	// %option operands to their scalar payload, compute in the scalar element
	// type, then wrap the result back into the option (tag 0 = ok) for storage.
	resLT := lt
	// elemRaw keeps the option's DECLARED element (`i64` vs `u64`) around: the
	// payload is widened to i64 for storage, so signedness can only be recovered
	// from the declaration, and it decides s* vs u* overflow intrinsics.
	elemRaw := ""
	wrapResult := false
	if strings.HasPrefix(lt, "%option") {
		if val := c.mod.Value(inst.Dst); val != nil {
			if t := c.mod.Type(val.Type); t != nil && t.Kind == KindOption {
				if elem := optionElemRaw(t); elem != "" {
					_, payloadLT := c.optionType(elem)
					resLT = payloadLT
					elemRaw = elem
					wrapResult = true
					aT, aV = c.unwrapOptionOperand(inst.Args[0], aT, aV, resLT)
					bT, bV = c.unwrapOptionOperand(inst.Args[1], bT, bV, resLT)
				}
			}
		}
	} else {
		aT, aV = c.unwrapOptionOperand(inst.Args[0], aT, aV, lt)
		bT, bV = c.unwrapOptionOperand(inst.Args[1], bT, bV, lt)
	}
	// Coerce both operands to the (possibly unwrapped) result type: a str-byte
	// (i8) arithmetic like `c - 32` feeds an i8 literal (i64) into an i8 op;
	// mismatched widths are a hard LLVM type error. Truncate/extend so the
	// operation type matches. (coerceInt is a no-op for floating-point types.)
	// Signed `i8` operands sign-extend (coerceIntSigned); byte/u8 keep zext.
	aV = c.coerceIntSigned(inst.Args[0], aV, aT, resLT)
	bV = c.coerceIntSigned(inst.Args[1], bV, bT, resLT)
	// Integer ops (add/sub/mul/sdiv/srem) are ILLEGAL on floating-point values;
	// f64 arithmetic must use the float-family opcodes or opt rejects the IR with
	// "invalid operand type for instruction" (the f64↔str type-width bug).
	isFloat := resLT == "double" || resLT == "float"
	var op string
	switch inst.Op {
	case OpAdd:
		if isFloat {
			op = "fadd"
		} else {
			op = "add"
		}
	case OpSub:
		if isFloat {
			op = "fsub"
		} else {
			op = "sub"
		}
	case OpMul:
		if isFloat {
			op = "fmul"
		} else {
			op = "mul"
		}
	case OpDiv:
		if isFloat {
			op = "fdiv"
		} else {
			op = "sdiv"
		}
	case OpMod:
		if isFloat {
			op = "frem"
		} else {
			op = "srem"
		}
	case OpUDiv:
		// Unsigned division (nolang u64 family). MIR routes a `/` here when an
		// operand's DECLARED type is unsigned (e.g. a []byte element), but the
		// result may still be float when the LEFT operand (which decides the
		// result type) is f64 — e.g. `dct[i] / qt[i]` with qt []byte. When the
		// coerced result type is float, emit fdiv, not udiv (udiv on doubles is
		// invalid IR).
		if isFloat {
			op = "fdiv"
		} else {
			op = "udiv"
		}
	case OpUMod:
		// Unsigned remainder (nolang u64 family). Same float guard as OpUDiv:
		// `f64 % <unsigned int>` must lower to frem, not urem.
		if isFloat {
			op = "frem"
		} else {
			op = "urem"
		}
	}
	// Integer / and % must never be emitted as a bare sdiv/srem/udiv/urem with a
	// dangerous divisor: LLVM defines division by zero — and signed sdiv/srem
	// with (MIN, -1) — as UB, so the optimizer is licensed to assume the divisor
	// is never 0 (it folds X/X to 1, and folds `a / 0` into whatever it likes).
	//
	// The guard therefore runs on EVERY integer / and %, NOT only on the option
	// path. `#{overflow=wrap}` changes the RESULT TYPE (plain int instead of
	// ?int); it does not make a zero divisor safe. Before this, the annotation
	// silently deleted the whole guard and left a raw `sdiv` behind — the worst
	// of both worlds: undefined behaviour AND no diagnostic. The two paths now
	// differ only in how the danger is REPORTED:
	//
	//	option path (wrapResult): a harmless divisor is selected and the tag is
	//	    made conditional — tag=2 (err) when dangerous, tag=0 (ok) otherwise.
	//	    The payload is the harmless-divisor result (a/1 = a), deliberately NOT
	//	    zeroed: ?int has no owned payload to drop, and the tag is authoritative,
	//	    so a caller that inspects it never reads the value. (A bare
	//	    `print(opt)` still prints that payload — pre-existing behaviour, not
	//	    changed here.)
	//	plain path (!wrapResult): the program has no option to inspect, so the
	//	    result is made DEFINED — divisor 0 -> 0, and MIN/-1 -> the
	//	    2's-complement wrap value (which the safe divisor 1 yields for both
	//	    / and %) — and the site reports itself on stderr once per execution
	//	    (divZeroReport). Silence is exactly what this guard exists to prevent.
	//
	// errCond is the single i1 "this operation produced an err" flag for the
	// whole instruction (divisor guard OR arithmetic overflow).
	errCond := ""
	// errMsg / errCode carry the diagnostic chosen by whichever guard fired
	// (division by zero vs overflow have distinct codes and messages). They feed
	// emitArithErrBox on the option path.
	errMsg := ""
	errCode := int64(0)
	badDiv := ""
	zeroDiv := ""
	if !isFloat && (inst.Op == OpDiv || inst.Op == OpMod || inst.Op == OpUDiv || inst.Op == OpUMod) {
		c.loadSeq++
		zeroDiv = fmt.Sprintf("%%dz.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp eq %s %s, 0\n", zeroDiv, resLT, bV)
		badDiv = zeroDiv
		// `sdiv`/`srem` with (MIN, -1) is UB for the same reason (the result is
		// not representable), so it joins the same "dangerous divisor" set. It is
		// deliberately NOT gated on the overflow annotation: skipping the guard
		// there hands the optimizer the same license (and traps with SIGFPE on
		// x86-64, where `idiv` raises #DE for this exact pair).
		if inst.Op == OpDiv || inst.Op == OpMod {
			if minLit, ok := intMinLiteral(resLT); ok {
				c.loadSeq++
				isMin := fmt.Sprintf("%%dmn.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = icmp eq %s %s, %s\n", isMin, resLT, aV, minLit)
				c.loadSeq++
				isNeg1 := fmt.Sprintf("%%dn1.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = icmp eq %s %s, -1\n", isNeg1, resLT, bV)
				c.loadSeq++
				both := fmt.Sprintf("%%db.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", both, isMin, isNeg1)
				c.loadSeq++
				badDiv = fmt.Sprintf("%%dall.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = or i1 %s, %s\n", badDiv, zeroDiv, both)
			}
		}
		c.loadSeq++
		safeDivisor := fmt.Sprintf("%%ds.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, %s 1, %s %s\n", safeDivisor, badDiv, resLT, resLT, bV)
		bV = safeDivisor
		if wrapResult {
			errCond = badDiv
			// code.invalid (src/std/err.no: ok=0, not-found=1, permission=2,
			// io=3, timeout=4, parse=5, invalid=6, overflow=7, unknown=8).
			errCode = 6
			errMsg = c.emitErrMsgGlobal("nolang_errmsg_divzero",
				"integer division or remainder by zero")
		}
	}
	// add/sub/mul: signed/unsigned overflow becomes err, but ONLY on the option
	// path (wrapResult) and only when the statement did not opt out with an
	// overflow annotation. Plain arithmetic keeps emitting a bare add/sub/mul
	// so every existing (annotated or non-option) program is bit-identical.
	resVal := fmt.Sprintf("%%c%d", inst.Dst)
	useIntrinsic := false
	// An explicit non-wrap `#{overflow=...}` must actually PICK the value
	// taken on overflow. OvfAnnotated alone only suppresses the check below,
	// which used to leave a bare add/sub/mul and made clamp0/min/max/saturate
	// indistinguishable from wrap. Decode the mode from MIR and emit the
	// wide-domain clamp; the option tag stays ok (annotations do not unwrap).
	ovfMode := inst.OvfMode
	if inst.OvfAnnotated && ovfMode == "" {
		ovfMode = "wrap" // hand-built Insts / legacy lowering paths
	}
	if !isFloat && inst.OvfAnnotated && ovfMode != "wrap" && overflowCheckable(resLT) {
		if v, ok := c.emitAnnotatedOverflowValue(ovfMode, inst.Op, resLT, elemRaw, dstRaw, aV, bV); ok {
			resVal = v
			useIntrinsic = true
		}
	}
	if wrapResult && !isFloat && !inst.OvfAnnotated && overflowCheckable(resLT) {
		var kind string
		switch inst.Op {
		case OpAdd:
			kind = "add"
		case OpSub:
			kind = "sub"
		case OpMul:
			kind = "mul"
		}
		if kind != "" {
			unsigned := strings.HasPrefix(elemRaw, "u") || elemRaw == "byte"
			val, ovf := c.emitOverflowIntrinsic(unsigned, kind, resLT, aV, bV)
			resVal = val
			errCond = ovf
			// code.overflow (see emitErrMsgGlobal for the full enum mapping).
			errCode = 7
			errMsg = c.emitErrMsgGlobal("nolang_errmsg_overflow",
				"integer overflow")
			useIntrinsic = true
			// The intrinsic above runs in the i64 payload domain, where a
			// byte/u8/i8/... sum can never overflow. If the DECLARED element
			// is narrower, the i64-domain result must additionally stay inside
			// the element's representable range — otherwise storing the
			// payload below would silently truncate (wrap), which is exactly
			// what the default overflow-becomes-err semantics must prevent.
			// (A wrap result is only reachable via #{overflow=wrap}, which
			// routes here as a plain non-option destination instead.)
			if bits, signed, ok := narrowIntBits(elemRaw); ok && bits < 64 {
				var rng string
				if signed {
					max := (int64(1) << uint(bits-1)) - 1
					min := -(int64(1) << uint(bits-1))
					c.loadSeq++
					hi := fmt.Sprintf("%%rh%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = icmp sgt %s %s, %d\n", hi, resLT, resVal, max)
					c.loadSeq++
					lo := fmt.Sprintf("%%rl%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = icmp slt %s %s, %d\n", lo, resLT, resVal, min)
					c.loadSeq++
					rng = fmt.Sprintf("%%rr%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = or i1 %s, %s\n", rng, hi, lo)
				} else {
					c.loadSeq++
					rng = fmt.Sprintf("%%ru%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = icmp ugt %s %s, %d\n", rng, resLT, resVal, uint64(1)<<uint(bits)-1)
				}
				c.loadSeq++
				both := fmt.Sprintf("%%rb%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = or i1 %s, %s\n", both, errCond, rng)
				errCond = both
			}
		}
	}
	if !useIntrinsic {
		fmt.Fprintf(c.sb, "  %%c%d = %s %s %s, %s\n", inst.Dst, op, resLT, aV, bV)
	}
	// char 是 0..0x10FFFF 的碼點，不是有符號整數：char 算術結果越界（尤其
	// `a - b` 在 a < b 時為負）在 option 路徑上必須是 err，而不是像 byte
	// 那樣回繞或鉗成 -1。與溢位 / 除零條件合併，讓 `?=` 上拋結構化 err.err。
	if wrapResult && !isFloat && (elemRaw == "char" || dstRaw == "char") {
		rng := c.emitCharOutOfRangeCheck(resVal, resLT)
		if errCond != "" {
			c.loadSeq++
			both := fmt.Sprintf("%%chcb.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = or i1 %s, %s\n", both, errCond, rng)
			errCond = both
		} else {
			errCond = rng
		}
		errCode = 6 // code.invalid
		errMsg = c.emitErrMsgGlobal("nolang_errmsg_char_range",
			"char arithmetic result outside valid code point range (0..0x10FFFF); char cannot be negative")
	}
	// 浮點 option 路徑：目的地是 `?f64` / `?f32` 只可能來自
	// `#{overflow=error}`（或作者直接把目標標成 option）。浮點算術預設是
	// IEEE——inf / NaN 是「值」不是「錯誤」；一旦要求 option，含義就是
	// 「非有限結果要能被呼叫方檢查」，故在此補上非有限判定：
	//
	//	x - x 在 x 為 inf 或 NaN 時得 NaN，有限時得 0
	//	⇒ fcmp uno (x - x), 0.0  為真 ⇔ 結果非有限
	//
	// 用這種不變式判定而不呼叫 isfinite，是為了不引入 libm 依賴、也不依賴
	// LLVM 版本是否提供 llvm.is.fpclass 的摺疊。
	if wrapResult && isFloat {
		c.loadSeq++
		nn := fmt.Sprintf("%%fnn.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = fsub %s %s, %s\n", nn, resLT, resVal, resVal)
		c.loadSeq++
		nf := fmt.Sprintf("%%fnf.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = fcmp uno %s %s, 0.0\n", nf, resLT, nn)
		errCond = nf
		// code.overflow（見 emitErrMsgGlobal 的完整碼表）。
		errCode = 7
		errMsg = c.emitErrMsgGlobal("nolang_errmsg_float_overflow",
			"float overflow (non-finite result)")
	}
	storageRaw := overflowStorageRaw(inst.OvfAnnotated, elemRaw, dstRaw, wrapResult)
	if wrapResult {
		if errCond != "" {
			// Conditional error: on the danger flag build a real structured
			// err.err (boxed, with the diagnostic message + code chosen above)
			// and store it under tag 2; otherwise store the ok result under tag 0.
			// The two write DIFFERENT slot layouts (a box pointer vs the inline
			// scalar), so they must be separate basic blocks, not a select.
			c.loadSeq++
			ebb := fmt.Sprintf("arerr.%d", c.loadSeq)
			c.loadSeq++
			aok := fmt.Sprintf("arok.%d", c.loadSeq)
			c.loadSeq++
			adone := fmt.Sprintf("ardone.%d", c.loadSeq)
			// The ok-store (tag 0 + inline result) belongs to the NON-error
			// branch ONLY. The merge block (adone) must NOT touch the slot,
			// otherwise it unconditionally overwrites the err (tag 2) payload
			// that arerr just stored — making 10/0 land in the ok arm.
			// `!prof !5` (cold target FIRST): the arithmetic guard branches to
			// the error block on the true edge, so without weights LLVM puts
			// the malloc+str_clone error box in the fall-through slot and the
			// hot store has to jump over it.
			fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s%s\n", errCond, ebb, aok, c.coldProfFirst(!branchWeightsOff))
			fmt.Fprintf(c.sb, "%s:\n", ebb)
			c.emitArithErrBox(slot, declLT, errMsg, errCode)
			fmt.Fprintf(c.sb, "  br label %%%s\n", adone)
			fmt.Fprintf(c.sb, "%s:\n", aok)
			c.optStoreTag(slot, declLT, 0)
			c.optStoreValuePayload(slot, declLT, resLT, c.wrapIntToStorage(storageRaw, resVal))
			fmt.Fprintf(c.sb, "  br label %%%s\n", adone)
			fmt.Fprintf(c.sb, "%s:\n", adone)
		} else {
			c.optStoreTag(slot, declLT, 0)
			c.optStoreValuePayload(slot, declLT, resLT, c.wrapIntToStorage(storageRaw, resVal))
		}
	} else {
		// Plain-int path (the statement carries an #{overflow=...} annotation, or
		// the destination is an explicit plain int): there is no option for the
		// caller to inspect, so a zero divisor must still not become LLVM poison.
		// Force a defined result (0, matching the option path's zero-like err
		// payload) and report the site on stderr. See the guard above for why the
		// report is unconditional w.r.t. the annotation.
		outV := resVal
		if zeroDiv != "" {
			c.loadSeq++
			zr := fmt.Sprintf("%%dzr.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = select i1 %s, %s 0, %s %s\n", zr, zeroDiv, resLT, resLT, outV)
			outV = zr
			c.sb.WriteString("  " + c.divZeroReport(zeroDiv) + "\n")
		}
		// char cannot be negative: a plain char arithmetic result outside
		// [0, 0x10FFFF] is a runtime error, not a -1 sentinel or a wrap.
		if dstRaw == "char" {
			c.emitCharRangePanic(c.emitCharOutOfRangeCheck(outV, resLT))
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, c.wrapIntForStore(lt, dstRaw, outV), lt, slot)
	}
	return nil
}

func (c *codegen) emitNeg(inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	dstRaw := c.rawTypeOfValue(inst.Dst)
	slot := c.valSlot[inst.Dst]
	// The option type this arithmetic result is wrapped into; the payload is
	// stored through it, so its LLVM name comes from the destination's own type.
	declLT := c.optDeclLTOfValue(inst.Dst)
	vT, v := c.loadVal(inst.Args[0])
	resLT := lt
	elemRaw := ""
	wrapResult := false
	if strings.HasPrefix(lt, "%option") {
		if val := c.mod.Value(inst.Dst); val != nil {
			if t := c.mod.Type(val.Type); t != nil && t.Kind == KindOption {
				if elem := optionElemRaw(t); elem != "" {
					_, payloadLT := c.optionType(elem)
					resLT = payloadLT
					elemRaw = elem
					wrapResult = true
					vT, v = c.unwrapOptionOperand(inst.Args[0], vT, v, resLT)
				}
			}
		}
	} else {
		vT, v = c.unwrapOptionOperand(inst.Args[0], vT, v, lt)
	}
	v = c.coerceInt(v, vT, resLT)
	// `-x` is `0 - x`, so it overflows for exactly one input: MIN. Emit it as a
	// checked subtraction on the option path (same gate as emitArith) instead of
	// a bare `sub`, which would silently produce MIN again.
	resVal := fmt.Sprintf("%%c%d", inst.Dst)
	errCond := ""
	// `-MIN` is the one overflowing negation. An annotated non-wrap mode must
	// pick its value there too, via the same wide-domain 0 - x clamp used by
	// emitArith; otherwise `-x` would be the sole arithmetic site where
	// clamp0/min/max/saturate still degenerate to wrap.
	ovfMode := inst.OvfMode
	if inst.OvfAnnotated && ovfMode == "" {
		ovfMode = "wrap"
	}
	negHandled := false
	if inst.OvfAnnotated && ovfMode != "wrap" && !isFloatLLVM(resLT) && overflowCheckable(resLT) {
		if val, ok := c.emitAnnotatedOverflowValue(ovfMode, OpSub, resLT, elemRaw, dstRaw, "0", v); ok {
			resVal = val
			negHandled = true
		}
	}
	if !negHandled && wrapResult && !isFloatLLVM(resLT) && !inst.OvfAnnotated && overflowCheckable(resLT) {
		val, ovf := c.emitOverflowIntrinsic(false, "sub", resLT, "0", v)
		resVal = val
		errCond = ovf
	} else if !negHandled && isFloatLLVM(resLT) {
		fmt.Fprintf(c.sb, "  %%c%d = fneg %s %s\n", inst.Dst, resLT, v)
	} else if !negHandled {
		fmt.Fprintf(c.sb, "  %%c%d = sub %s 0, %s\n", inst.Dst, resLT, v)
	}
	storageRaw := overflowStorageRaw(inst.OvfAnnotated, elemRaw, dstRaw, wrapResult)
	if wrapResult {
		c.optStoreTag(slot, declLT, 0)
		if errCond != "" {
			c.loadSeq++
			errTag := fmt.Sprintf("%%de.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 2, i64 0\n", errTag, errCond)
			c.optStoreTagValue(slot, declLT, errTag)
		}
		c.optStoreValuePayload(slot, declLT, resLT, c.wrapIntToStorage(storageRaw, resVal))
	} else {
		outV := resVal
		// Negating a non-zero char always yields a negative (out-of-range)
		// result, which is a runtime error — char cannot be negative.
		if dstRaw == "char" {
			c.emitCharRangePanic(c.emitCharOutOfRangeCheck(outV, resLT))
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, c.wrapIntForStore(lt, dstRaw, outV), lt, slot)
	}
	return nil
}

// emitCharOutOfRangeCheck emits an i1 flag that is true when val (of LLVM
// integer type lt) is outside a Unicode code point's range [0, 0x10FFFF].
func (c *codegen) emitCharOutOfRangeCheck(val, lt string) string {
	c.loadSeq++
	lo := fmt.Sprintf("%%clo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp slt %s %s, 0\n", lo, lt, val)
	c.loadSeq++
	hi := fmt.Sprintf("%%chi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt %s %s, 1114111\n", hi, lt, val)
	c.loadSeq++
	rng := fmt.Sprintf("%%crn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = or i1 %s, %s\n", rng, lo, hi)
	return rng
}

// emitCharRangePanic branches to @nolang_char_panic() when cond holds, and
// falls through to the next instruction otherwise. Used by plain char
// arithmetic, which has no option error channel to report into.
func (c *codegen) emitCharRangePanic(cond string) {
	if cond == "" {
		return
	}
	c.loadSeq++
	panicBB := fmt.Sprintf("charpanic.%d", c.loadSeq)
	c.loadSeq++
	okBB := fmt.Sprintf("charok.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s%s\n", cond, panicBB, okBB, c.coldProfFirst(!branchWeightsOff))
	fmt.Fprintf(c.sb, "%s:\n", panicBB)
	c.sb.WriteString("  call void @nolang_char_panic()\n  unreachable\n")
	fmt.Fprintf(c.sb, "%s:\n", okBB)
}

// emitCharClamp clamps a scalar value into valid char range [0, 0x10FFFF].
// When the destination raw type is "char" and the value is out of range,
// it returns the sentinel -1. Otherwise returns the input unchanged (no-op).
// The LLVM type lt is the value's LLVM type (i32 for char).
func (c *codegen) emitCharClamp(dstVal ValueID, val, lt string) string {
	if c.rawTypeOfValue(dstVal) != "char" {
		return val
	}
	c.loadSeq++
	loCk := fmt.Sprintf("%%cclo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp slt %s %s, 0\n", loCk, lt, val)
	c.loadSeq++
	hiCk := fmt.Sprintf("%%cchi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt %s %s, 1114111\n", hiCk, lt, val)
	c.loadSeq++
	outRng := fmt.Sprintf("%%ccrn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = or i1 %s, %s\n", outRng, loCk, hiCk)
	c.loadSeq++
	sentinel := fmt.Sprintf("%%ccse.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, %s -1, %s %s\n", sentinel, outRng, lt, lt, val)
	return sentinel
}

func (c *codegen) emitNot(inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	vT, v := c.loadVal(inst.Args[0])
	v = c.coerceInt(v, vT, lt)
	fmt.Fprintf(c.sb, "  %%c%d = xor %s 1, %s\n", inst.Dst, lt, v)
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
	return nil
}

// emitCast lowers an integer-width conversion (MIR's only width-conversion op,
// used e.g. by string-interpolation lowering to promote byte/u8/u16/u32/i8/i16/
// i32 to i64/u64 before calling fmt-int/fmt-uint, and bool (i1) to i64 so it
// formats as "1"/"0"). LLVM types are width-only (i8 covers both signed and
// unsigned), so signedness is taken from the nolang RAW type: signed i8/i16/i32
// sign-extend, i1 and all unsigned (u*/byte) zero-extend.
func (c *codegen) emitCast(inst *Inst) error {
	dstLT, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	var srcT, srcV string
	if inst.AddrOf {
		// `&x` takes the address of x's storage; loading x's value first
		// would be wasted work (and could read an uninitialized slot).
		srcT, _ = c.ptype(inst.Args[0])
	} else {
		srcT, srcV = c.loadVal(inst.Args[0])
	}
	dstRaw := ""
	if typ := c.mod.Type(inst.Type); typ != nil {
		dstRaw = typ.Raw
	}
	if ty.IsPtrRaw(dstRaw) {
		// `as *T` yields the address represented by the source. Slices and
		// strings contribute their backing-buffer pointer; fixed arrays and
		// structs contribute the address of their storage; scalar handles are
		// already ptrtoint-encoded values. The result stays i64 until the FFI
		// marshaller converts it to the requested C pointer depth.
		addr := ""
		if inst.AddrOf {
			srcSlot := c.valSlot[inst.Args[0]]
			if srcSlot == "" {
				return c.failAbort(inst, codegenTraceID, "address-of: source %d has no slot in func %d", inst.Args[0], c.cf)
			}
			p := srcSlot
			if strings.HasPrefix(srcT, "[") && strings.HasSuffix(srcT, "]") {
				c.loadSeq++
				p = fmt.Sprintf("%%castp.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", p, srcT, srcT, srcSlot)
			}
			c.loadSeq++
			addr = fmt.Sprintf("%%castp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = ptrtoint %s* %s to i64\n", addr, srcT, p)
		} else {
		switch srcT {
		case "%vec":
			// The vec header's third field is a real pointer after the heap/
			// memory merge (`%vec = type { i32, i32, ptr }`), so the extracted
			// address must be ptrtoint-ed before it can land in the i64 slot —
			// same as the %str-long branch below. Without it LLVM rejects the
			// store ("'%castp.N' defined with type 'ptr' but expected 'i64'").
			c.loadSeq++
			p := fmt.Sprintf("%%castp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = extractvalue %%vec %s, 2\n", p, srcV)
			c.loadSeq++
			addr = fmt.Sprintf("%%castp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = ptrtoint ptr %s to i64\n", addr, p)
		case "%str-long":
			c.loadSeq++
			p := fmt.Sprintf("%%castp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", p, srcV)
			c.loadSeq++
			addr = fmt.Sprintf("%%castp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", addr, p)
		default:
			if isScalarLLVM(srcT) {
				addr = c.coerceInt(srcV, srcT, "i64")
			} else if srcSlot := c.valSlot[inst.Args[0]]; srcSlot != "" {
				p := srcSlot
				if strings.HasPrefix(srcT, "[") && strings.HasSuffix(srcT, "]") {
					c.loadSeq++
					p = fmt.Sprintf("%%castp.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", p, srcT, srcT, srcSlot)
				}
				c.loadSeq++
				addr = fmt.Sprintf("%%castp.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = ptrtoint %s* %s to i64\n", addr, srcT, p)
			} else {
				return c.failAbort(inst, codegenTraceID, "cannot cast %s to FFI pointer %s", srcT, dstRaw)
			}
		}
		}
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", addr, slot)
		return nil
	}
	if srcT == dstLT {
		v := c.coerceInt(srcV, srcT, dstLT)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstLT, v, dstLT, slot)
		return nil
	}
	srcRaw := ""
	if val := c.mod.Value(inst.Args[0]); val != nil {
		if t := c.mod.Type(val.Type); t != nil {
			srcRaw = t.Raw
		}
	}
	// `byte`/`u8` zero-extend (see coerceInt); only genuinely signed widths
	// sign-extend. Note `i8` is zero-extended too — MIR maps byte/u8/i8 onto
	// the same LLVM i8, and unsigned bytes dominate the corpus.
	// signed := ... (below)
	//
	// NARROWING must be `trunc`, and it used NOT TO BE HANDLED AT ALL: emitCast
	// only ever emitted sext/zext, which LLVM rejects outright for i64 -> i32
	// ("invalid cast opcode"). No existing producer could reach it, because
	// every cast the language emitted was widening; D6's option-wrapped code
	// point read is the first narrowing one — it reads at i64 to keep the
	// @nolang.utf8_cp_at sentinel (-1) intact and then narrows to `char` (i32).
	// See lowerSafeUTF8Index.
	if fw, fok := intWidth(srcT); fok {
		if tw, tok := intWidth(dstLT); tok && fw > tw {
			fmt.Fprintf(c.sb, "  %%c%d = trunc %s %s to %s\n", inst.Dst, srcT, srcV, dstLT)
			fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", dstLT, inst.Dst, dstLT, slot)
			return nil
		}
	}
	if wideningIsSigned(srcRaw) {
		fmt.Fprintf(c.sb, "  %%c%d = sext %s %s to %s\n", inst.Dst, srcT, srcV, dstLT)
	} else {
		fmt.Fprintf(c.sb, "  %%c%d = zext %s %s to %s\n", inst.Dst, srcT, srcV, dstLT)
	}
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", dstLT, inst.Dst, dstLT, slot)
	return nil
}

// wideningIsSigned reports whether a widening integer cast from a value whose
// static nolang type is `raw` must SIGN-extend (sext) rather than zero-extend
// (zext).
//
// `i16`/`i32`/`i64` are signed by spelling. `i8` is deliberately NOT: MIR maps
// byte/u8/i8 onto the same LLVM i8 and unsigned bytes dominate the corpus, so
// the static nolang type decides (see the print path's `case "i8"`, which does
// the same split). `i1` is a bool, which renders "1"/"0".
//
// `char` is the exception this function exists for. It is an i32 and char
// arithmetic is signed (`"x" - "y"` is -1), but its raw name does not start
// with `i`, so the old spelling test classified it as unsigned and zero-
// extended. That made one value render two ways: `print(c)` printed -1 (the
// print path sign-extends explicitly) while `print('{c}')` printed 4294967295
// (interpolation widens through this cast to fmt-int). Every VALID code point
// is 0..=0x10FFFF, where bit 31 is clear and sext == zext, so this only changes
// the out-of-range results of char arithmetic — exactly the case that was
// wrong.
func wideningIsSigned(raw string) bool {
	if raw == "char" {
		return true
	}
	return strings.HasPrefix(raw, "i") && raw != "i1" && raw != "i8"
}

// emitOptionValueEq emits a STRUCTURAL comparison of two option VALUES —
// `tagA == tagB && payloadA == payloadB` — into inst.Dst, and reports whether it
// did. It returns false (having emitted NOTHING) when the payload type has no
// structural equality, leaving the caller to fall back to the discriminant.
//
// Why the tag alone is wrong: `ok(1) == ok(2)` and `ok(1) == ok(1)` both hold
// tag 0, so a tag-only comparison answered TRUE for every pair of ok values, and
// `err('a') != err('b')` answered FALSE for every pair of errors — `==` on two
// options had degenerated into "are both ok". The payload was never read.
//
// No nil guard is needed around the payload read: the tags are compared as part
// of the same result, and two `nil` operands carry a ZEROED payload anyway
// (optStoreTag clears the slot), so `nil == nil` stays true.
//
// `!=` is emitted as the negation of the whole conjunction, not as a
// tag-inequality OR payload-inequality: the two are equivalent, and the
// negation keeps the operand loads on one path.
func (c *codegen) emitOptionValueEq(inst *Inst, aV, aT, bV, bT, lt, slot string) bool {
	if inst.Op != OpEq && inst.Op != OpNe {
		// Ordering is handled by emitOptionValueOrder.
		return false
	}
	pA, pTA := c.optionPayloadOf(inst.Args[0], aV, aT)
	pB, pTB := c.optionPayloadOf(inst.Args[1], bV, bT)
	if pA == "" || pB == "" || pTA != pTB || c.shouldUseMemcpy(pTA) {
		return false
	}
	// Every payload type accepted below is INLINE (optionPayloadOf returned a
	// loaded value), so the payload comparison needs no control flow.
	peq := fmt.Sprintf("%%c%dpq", inst.Dst)
	switch pTA {
	case "i64", "i32", "i16", "i8", "i1":
		fmt.Fprintf(c.sb, "  %s = icmp eq %s %s, %s\n", peq, pTA, pA, pB)
	case "double":
		fmt.Fprintf(c.sb, "  %s = fcmp oeq %s %s, %s\n", peq, pTA, pA, pB)
	case "%str-long":
		fmt.Fprintf(c.sb, "  %s = call i1 @str_eq(%s %s, %s %s)\n", peq, pTA, pA, pTA, pB)
	case "%txt":
		c.txtEqInline(pA, pB, peq)
	default:
		return false
	}
	teq := fmt.Sprintf("%%c%dtq", inst.Dst)
	fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, %s\n", teq, c.optionTag(aV, aT), c.optionTag(bV, bT))
	eqR := fmt.Sprintf("%%c%d", inst.Dst)
	if inst.Op == OpNe {
		eqR = fmt.Sprintf("%%c%deq", inst.Dst)
	}
	fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", eqR, teq, peq)
	if inst.Op == OpNe {
		fmt.Fprintf(c.sb, "  %%c%d = xor i1 %s, true\n", inst.Dst, eqR)
	}
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
	return true
}

// emitOptionValueOrder lowers `a < b` / `<=` / `>` / `>=` on two option VALUES by
// comparing their PAYLOADS. Option-vs-scalar ordering already unwraps the payload
// (the checker documents `?i64 < 100` as a value comparison), so option-vs-option
// ordering must do the same instead of comparing the two discriminants.
//
// Returns false when the payload has no inline ordered representation (an
// aggregate, a string, or mismatched payload widths); the caller then keeps the
// discriminant comparison.
func (c *codegen) emitOptionValueOrder(inst *Inst, aV, aT, bV, bT, lt, slot string) bool {
	signed := ""
	unsigned := ""
	fpred := ""
	switch inst.Op {
	case OpLt:
		signed, fpred = "slt", "olt"
	case OpLe:
		signed, fpred = "sle", "ole"
	case OpGt:
		signed, fpred = "sgt", "ogt"
	case OpGe:
		signed, fpred = "sge", "oge"
	case OpULt:
		unsigned = "ult"
	case OpULe:
		unsigned = "ule"
	case OpUGt:
		unsigned = "ugt"
	case OpUGe:
		unsigned = "uge"
	default:
		return false
	}
	pA, pTA := c.optionPayloadOf(inst.Args[0], aV, aT)
	pB, pTB := c.optionPayloadOf(inst.Args[1], bV, bT)
	if pA == "" || pB == "" || pTA != pTB || c.shouldUseMemcpy(pTA) {
		return false
	}
	if pTA == "double" {
		fmt.Fprintf(c.sb, "  %%c%d = fcmp %s %s %s, %s\n", inst.Dst, fpred, pTA, pA, pB)
	} else if isIntType(pTA) {
		pred := signed
		if unsigned != "" {
			pred = unsigned
		}
		fmt.Fprintf(c.sb, "  %%c%d = icmp %s %s %s, %s\n", inst.Dst, pred, pTA, pA, pB)
	} else {
		return false
	}
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
	return true
}

// optionPayloadComparable reports whether the ok-payload of an option
// (LLVM type payloadT, as returned by optPayloadLTOf) may be compared against a
// PLAIN operand of LLVM type otherT.
//
// It is the single predicate deciding "payload comparison vs discriminant
// comparison" for `?T == scalar`, and every widening it accepts is one the
// later coercion passes in emitCmp can actually perform. Falling back to the
// discriminant is the safe default: it is always well-defined, and it is what
// every such comparison did before the payload path existed.
func optionPayloadComparable(payloadT, otherT string) bool {
	if payloadT == "" || otherT == "" {
		return false
	}
	// Same representation (i64/i64, %str-long/%str-long, %vec/%vec, ...).
	if payloadT == otherT {
		return true
	}
	// Integer payload vs an integer operand: emitCmp compares both at their own
	// widths only when they agree, so accept the pair only when the widths are
	// interchangeable through coerceInt (i8/i32 -> i64, i1 for bools).
	if (isIntType(otherT) || otherT == "i1") &&
		(payloadT == "i64" || payloadT == "i32" || payloadT == "i8" || payloadT == "i1") {
		return true
	}
	// char/byte payload vs a one-character STRING literal (`?char == 'a'`).
	// nolang's `char == str` implicitly encodes the code point as a string, so
	// the payload is the meaningful side — but without this case the payload was
	// never extracted and the comparison fell back to the DISCRIMINANT, i.e.
	// `?char == 'a'` answered false for every ok value. The actual conversion is
	// done by the int -> %str-long promotion below (strFromScalar), which is
	// SOURCE-type aware and encodes a char as UTF-8 rather than as "97".
	if otherT == "%str-long" && isIntType(payloadT) {
		return true
	}
	// `?txt` vs a `str` operand (and `?str` vs a `txt` operand): the two are
	// different layouts for the same value, and emitCmp already promotes the
	// %str-long side to %txt (txtValueFromStr) once both operands are unwrapped.
	// Without this case `?txt == <str>` fell back to the DISCRIMINANT and
	// compared the tag, rendered as the decimal string "0", against the text.
	if (payloadT == "%txt" && otherT == "%str-long") || (payloadT == "%str-long" && otherT == "%txt") {
		return true
	}
	return false
}

func (c *codegen) emitCmp(inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	aT, aV := c.loadVal(inst.Args[0])
	bT, bV := c.loadVal(inst.Args[1])
	// Option operands. Which half of the `{ tag, payload }` struct is compared
	// depends on the OTHER side:
	//
	//   - option vs a bare variant keyword (`opt == nil`, `opt == err`,
	//     `opt == ok`) is nolang's null/error TEST, so compare the TAG
	//     (discriminant, field 0). A direct `icmp` on %option is illegal.
	//   - option vs option (`a == b` on two optionals) is a VALUE comparison:
	//     the tags must match AND the payloads must be equal. It used to take
	//     the tag-only path above as well, which made `ok(1) == ok(2)` true.
	//   - option vs a plain value (`content == 'Hello World'` on a `?str`) uses
	//     the PAYLOAD — that is the legacy behaviour, and it is the only reading
	//     that makes the expression mean anything.
	//
	// Extracting the tag unconditionally (the previous behaviour) made the
	// second case compare the discriminant's DECIMAL TEXT against the literal:
	// `?str` became the string "0", so `content == 'Hello World'` was never
	// true, and the follow-up `x != v -> ...` arm was equally false, leaving
	// both arms of the guard silently skipped
	// (tests/process-run.no: `out.trim()`-style checks on `?str` values
	// coming out of `[]byte.to-str`).
	// Tagged-enum operands. A match arm compiles to
	// `subject == <variant constructor>` (the parser desugars
	// `s: { circle(r) -> ... }` into an equality test against the variant),
	// and an enum is `{ tag, payload }`, so a whole-struct `icmp` is illegal.
	// The comparison that the source means is the DISCRIMINANT: an arm matches
	// when the subject holds that variant, regardless of the payload — and the
	// constructor side carries no payload anyway (its fields are the arm's
	// binding names, lowered separately).
	aEnum, bEnum := isEnumLLVMType(aT), isEnumLLVMType(bT)
	if aEnum && bEnum {
		aV = c.enumTagOf(aV, aT)
		aT = "i64"
		bV = c.enumTagOf(bV, bT)
		bT = "i64"
	}
	aOpt, bOpt := isOptionType(aT), isOptionType(bT)
	switch {
	case aOpt && bOpt:
		// TWO different meanings share this shape, and conflating them was the
		// bug this branch now separates:
		//
		//   - a VARIANT TEST — `o == nil`, `o == err`, `o == ok`, and EVERY
		//     match arm (the parser desugars `o: { ok -> ... }` into
		//     `o == ok`). The right-hand side is a bare keyword carrying no
		//     payload, so the comparison that the source means is the
		//     DISCRIMINANT. Inst.TagOnly records this (hir2mir sets it from
		//     lowerer.bareVariant).
		//   - a comparison of two option VALUES (`a == b` on two ?T). This used
		//     to compare tags only as well, so `ok(1) == ok(2)` was TRUE and
		//     `err('a') != err('b')` was FALSE — the payload was never looked
		//     at, and the operator degenerated into "are both ok".
		if !inst.TagOnly {
			if c.emitOptionValueEq(inst, aV, aT, bV, bT, lt, slot) {
				return nil
			}
			// Ordered comparison of two option VALUES (`a < b` on two ?T) is a
			// PAYLOAD comparison too. Comparing tags answered `false` for every
			// pair of present options, which silently made str.compare /
			// txt.compare report "equal" for any two same-length strings once
			// `.byte(i)` began returning `?byte`.
			if c.emitOptionValueOrder(inst, aV, aT, bV, bT, lt, slot) {
				return nil
			}
			// The payload has no structural equality (a slice, a struct, a
			// fixed array, or a boxed payload). Comparing its BYTES would
			// compare heap pointers, which is not what `==` on two options
			// means, so fall back to the discriminant — well-defined, and the
			// behaviour every such comparison had before this fix.
		}
		aV = c.optionTag(aV, aT)
		aT = "i64"
		bV = c.optionTag(bV, bT)
		bT = "i64"
	case aOpt:
		// Only extract the payload when the comparison is meaningful:
		// - option vs scalar (int) with scalar payload → payload compare
		// - option vs str/vec with matching payload → payload compare
		// When the payload is an aggregate but the other side is a scalar
		// (e.g. ?[]str vs bool), comparing the payload is meaningless and
		// produces a type mismatch. Fall back to comparing the TAG.
		//
		// `i1` MUST count as an integer operand here. A bool literal's LLVM
		// type is i1, which isIntType deliberately excludes (isIntType is
		// about the i8/i16/i32/i64 family used by integer arithmetic).
		// Without it, `v == false` on a `?i64`/`?bool` fell through to the
		// TAG branch and compared the discriminant against false: every
		// PRESENT option answered `true`, so `valid == false` fired on a
		// true `valid` and std/toml's normalize-key rejected every bare
		// key (parse said "toml parse error at line 1").
		payloadT := c.optPayloadLTOf(inst.Args[0])
		if optionPayloadComparable(payloadT, bT) {
			aV, aT = c.optionPayloadOf(inst.Args[0], aV, aT)
		} else {
			aV = c.optionTag(aV, aT)
			aT = "i64"
		}
	case bOpt:
		payloadT := c.optPayloadLTOf(inst.Args[1])
		if optionPayloadComparable(payloadT, aT) {
			bV, bT = c.optionPayloadOf(inst.Args[1], bV, bT)
		} else {
			bV = c.optionTag(bV, bT)
			bT = "i64"
		}
	}
	// Mixed %str-long vs integer (char/byte/i64) comparison: nolang `char/byte
	// == str` treats the integer as a string, so promote it to %str-long and
	// compare through @str_eq. A bare `icmp i8, %str-long` is illegal (opt
	// rejects it). This is the test-path_char class of bug. The promotion is
	// SOURCE-type aware (see strFromScalar): a `char` becomes its UTF-8
	// encoding (`'a'[0] == 'a'`), not the decimal text of its code point.
	if aT == "%str-long" && isIntType(bT) {
		bV = c.strFromScalar(inst.Args[1], bV, bT)
		bT = "%str-long"
	}
	if bT == "%str-long" && isIntType(aT) {
		aV = c.strFromScalar(inst.Args[0], aV, aT)
		aT = "%str-long"
	}
	// Mixed %txt vs %str-long: promote the string side to the inline layout. The
	// txt side cannot be narrowed to a %str-long without copying, and without
	// this both operands would be compared with an `icmp` on a %txt aggregate
	// (illegal — opt-verify rejects it). Mirrors the int -> %str-long promotion
	// above.
	if aT == "%txt" && bT == "%str-long" {
		bV = c.txtValueFromStr(bV)
		bT = "%txt"
	}
	if bT == "%txt" && aT == "%str-long" {
		aV = c.txtValueFromStr(aV)
		aT = "%txt"
	}
	// Ordering comparisons (<, <=, >, >=) have NO string semantics: @str_eq only
	// implements equality, so a %str-long operand here would silently answer
	// `false` for every pair of unequal strings. checker.ValidateStrOrdering
	// rejects multi-character strings before codegen (only one-character string
	// literals are allowed, and hir2mir folds those to their code point above);
	// reaching this point with a string operand means one escaped that check, so
	// fail loudly instead of emitting the wrong answer. %txt is in the same
	// boat: it is an aggregate, so an ordering icmp on it is not even legal IR.
	if (aT == "%str-long" || bT == "%str-long" || aT == "%txt" || bT == "%txt") &&
		(inst.Op == OpLt || inst.Op == OpLe || inst.Op == OpGt || inst.Op == OpGe ||
			inst.Op == OpULt || inst.Op == OpULe || inst.Op == OpUGt || inst.Op == OpUGe) {
		c.diag(nil, codegenTraceID, "ordering comparison %s with a string operand: nolang only implements string "+
			"equality (@str_eq / @txt_eq), so the result would always be false; compare one-character "+
			"strings ('a', implicitly a char), chars (\"a\") or numbers, or use == / !=", inst.Op)
	}
	// %txt == %txt must be compared structurally, for exactly the reason
	// @str_eq exists: `icmp eq %txt` on a { [255 x i8], i8 } aggregate is
	// rejected by opt ("icmp requires integer operands"). `!=` inverts it.
	if aT == "%txt" && bT == "%txt" {
		if inst.Op == OpNe {
			// `!=` is the negation of ==; a bare OpNe(eq, false) would be
			// `eq != false`, which is just `eq` -- not a negation.
			eqR := fmt.Sprintf("%%c%de", inst.Dst)
			c.txtEqInline(aV, bV, eqR)
			fmt.Fprintf(c.sb, "  %%c%d = xor i1 %s, true\n", inst.Dst, eqR)
		} else {
			c.txtEqInline(aV, bV, fmt.Sprintf("%%c%d", inst.Dst))
		}
		fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
		return nil
	}
	if aT == "%str-long" && bT == "%str-long" {
		// The comparison is always performed as EQUALITY (that is what the
		// runtime @str_eq helper provides); `!=` must explicitly invert it.
		// Emitting @str_eq for both operators made `a != b` behave exactly like
		// `a == b` whenever an operand reached this branch through the int->str
		// promotion below (e.g. `?str != 'lit'`), so the "not equal" arm fired on
		// equal strings.
		if inst.Op == OpNe {
			eqR := fmt.Sprintf("%%c%de", inst.Dst)
			fmt.Fprintf(c.sb, "  %s = call i1 @str_eq(%s %s, %s %s)\n", eqR, aT, aV, bT, bV)
			fmt.Fprintf(c.sb, "  %%c%d = xor i1 %s, true\n", inst.Dst, eqR)
		} else {
			fmt.Fprintf(c.sb, "  %%c%d = call i1 @str_eq(%s %s, %s %s)\n", inst.Dst, aT, aV, bT, bV)
		}
		fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
		return nil
	}
	var op string
	switch inst.Op {
	case OpEq:
		op = "eq"
	case OpNe:
		op = "ne"
	case OpLt:
		op = "slt"
	case OpLe:
		op = "sle"
	case OpGt:
		op = "sgt"
	case OpGe:
		op = "sge"
	case OpULt:
		op = "ult"
	case OpULe:
		op = "ule"
	case OpUGt:
		op = "ugt"
	case OpUGe:
		op = "uge"
	}
	// Fixed-array comparison ([N x T] == [N x T]): LLVM's icmp does NOT support
	// aggregate types. For equality (== / !=) use memcmp on the raw byte
	// representation, which is the structural comparison nolang semantics call
	// for. Ordering comparisons (<, <=, >, >=) on arrays are not meaningful in
	// nolang and are not expected in the corpus; if one appears we let it fall
	// through to the icmp path, which will fail LLVM verification (an honest
	// signal rather than silently wrong output).
	if strings.HasPrefix(aT, "[") && strings.HasPrefix(bT, "[") && (inst.Op == OpEq || inst.Op == OpNe) {
		c.decl(memcmpDecl())
		// Compute the byte size of the array type via a one-element GEP trick
		// (end - start), avoiding manual N*sizeof(E) arithmetic.
		aSlot := c.valSlot[inst.Args[0]]
		bSlot := c.valSlot[inst.Args[1]]
		// bitcast both array slots to i8*
		c.loadSeq++
		bcA := fmt.Sprintf("%%ac.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", bcA, aT, aSlot)
		c.loadSeq++
		bcB := fmt.Sprintf("%%bc.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", bcB, bT, bSlot)
		// size = sizeof(aT) via GEP
		c.loadSeq++
		endPtr := fmt.Sprintf("%%ae.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr %s, %s* null, i64 1\n", endPtr, aT, aT)
		c.loadSeq++
		szInt := fmt.Sprintf("%%as.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = ptrtoint %s* %s to i64\n", szInt, aT, endPtr)
		// memcmp(a, b, size) == 0 means equal
		c.loadSeq++
		mr := fmt.Sprintf("%%am.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call i32 @%s(i8* %s, i8* %s, i64 %s)\n", mr, libcSizedName("memcmp"), bcA, bcB, szInt)
		c.loadSeq++
		eqR := fmt.Sprintf("%%aq.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp eq i32 %s, 0\n", eqR, mr)
		if inst.Op == OpNe {
			fmt.Fprintf(c.sb, "  %%c%d = xor i1 %s, true\n", inst.Dst, eqR)
		} else {
			fmt.Fprintf(c.sb, "  %%c%d = select i1 %s, i1 true, i1 false\n", inst.Dst, eqR)
		}
		fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
		return nil
	}
	// Slice comparison (`[]T == []T`): a %vec is the aggregate
	// {i64 len, i64 cap, i64 data}, so the generic `icmp eq %vec` below is not
	// even legal IR. Compare structurally through a specialised helper (see
	// vecDeepEq). This is the path `a == b` on `[]i64` takes, and the one
	// `aa[i] == bb[i]` on `[][]i64` takes through an element read.
	if aT == "%vec" && bT == "%vec" && (inst.Op == OpEq || inst.Op == OpNe) {
		et := c.vecElemTypeID(inst.Args[0])
		if et == NoType {
			et = c.vecElemTypeID(inst.Args[1])
		}
		if helper := c.vecDeepEq(et, 0); helper != "" {
			eqR := fmt.Sprintf("%%c%d", inst.Dst)
			if inst.Op == OpNe {
				// `!=` is the exact negation of `==`, not a second helper.
				eqR = fmt.Sprintf("%%c%de", inst.Dst)
				fmt.Fprintf(c.sb, "  %s = call i1 %s(%%vec %s, %%vec %s)\n", eqR, helper, aV, bV)
				fmt.Fprintf(c.sb, "  %%c%d = xor i1 %s, true\n", inst.Dst, eqR)
			} else {
				fmt.Fprintf(c.sb, "  %s = call i1 %s(%%vec %s, %%vec %s)\n", eqR, helper, aV, bV)
			}
			fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
			return nil
		}
	}
	if isFloatLLVM(aT) || isFloatLLVM(bT) {
		// Integer predicates (slt/sle/...) are ILLEGAL in fcmp; map to the
		// ordered float predicates (olt/ole/ogt/oge). The bare "o"+op form only
		// works for eq/ne (oeq/one) and produces invalid "oslt"/"osle"/... for
		// the signed comparisons (the f64↔str type-width bug).
		// Mixed f32/f64 compares widen to f64, matching arithmetic promotion;
		// f32/f32 also widens here (fpext is exact) so one printer/compare lane
		// is enough and no fcmp float is ever emitted.
		var fop string
		switch inst.Op {
		case OpEq:
			fop = "oeq"
		case OpNe:
			// `!=` is the UNORDERED predicate (une), not `one`. With `one`,
			// `NaN != NaN` evaluated to false — which is wrong under IEEE-754
			// and made `x != x` useless as the NaN test that `f64-to-str` and
			// friends rely on (they printed NaN as "0"). `==` stays ordered
			// (oeq), so `NaN == NaN` is still false and `!=` remains its
			// exact negation.
			fop = "une"
		case OpLt, OpULt:
			fop = "olt"
		case OpLe, OpULe:
			fop = "ole"
		case OpGt, OpUGt:
			fop = "ogt"
		case OpGe, OpUGe:
			fop = "oge"
		}
		aV = c.coerceIntSigned(inst.Args[0], aV, aT, "double")
		bV = c.coerceIntSigned(inst.Args[1], bV, bT, "double")
		fmt.Fprintf(c.sb, "  %%c%d = fcmp %s double %s, %s\n", inst.Dst, fop, aV, bV)
	} else {
		// Coerce both operands to a common integer width so the icmp is
		// well-typed (e.g. i8 str byte vs i64 literal). Use the wider operand's
		// width; narrow operands are sign-extended (preserving signed char/byte
		// semantics).
		ct := aT
		aw, _ := intWidth(aT)
		bw, _ := intWidth(bT)
		if bw > aw {
			ct = bT
		}
		aV = c.coerceIntSigned(inst.Args[0], aV, aT, ct)
		bV = c.coerceIntSigned(inst.Args[1], bV, bT, ct)
		fmt.Fprintf(c.sb, "  %%c%d = icmp %s %s %s, %s\n", inst.Dst, op, ct, aV, bV)
	}
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
	return nil
}

// emitStrEq lowers OpStrEq (a == b on %str-long operands) to a call to the
// runtime @str_eq helper. A direct `icmp` on the struct would be illegal, so the
// comparison always goes through the helper (defined in the prelude).
func (c *codegen) emitStrEq(inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	aT, aV := c.loadVal(inst.Args[0])
	bT, bV := c.loadVal(inst.Args[1])
	// Mixed %str-long vs integer operand (e.g. a `str == char` where the char
	// sits on the right, or any `nil` that for some reason lowered to a scalar):
	// promote the integer to a %str-long through the same runtime helpers
	// emitCmp uses, so the @str_eq call is type-correct and semantically right
	// (char -> one-char string). `nil` against a str is already lowered to an
	// empty %str-long by lowerNilLit, so this path only sees genuine integers.
	//
	// strFromScalar (not emitIntToStr) so a `char` becomes its UTF-8 encoding —
	// `s[0] == 'h'` must compare "h" with "h", not "104" with "h". Same
	// LLVM-type-vs-source-type distinction as emitArith's concat path.
	if aT == "%str-long" && bT != "%str-long" && isIntType(bT) {
		bV = c.strFromScalar(inst.Args[1], bV, bT)
		bT = "%str-long"
	}
	if bT == "%str-long" && aT != "%str-long" && isIntType(aT) {
		aV = c.strFromScalar(inst.Args[0], aV, aT)
		aT = "%str-long"
	}
	// Mixed %str-long vs %txt (`s == t` with the str on the LEFT). hir2mir routes
	// a comparison to OpStrEq whenever the LEFT operand's raw type is `str`, so a
	// txt on the right lands here even though @str_eq knows nothing about it:
	// `call i1 @str_eq(%str-long %a, %txt %b)` is a type mismatch that silently
	// answers false (`'hello' == 'hello'` -> 0). Compare in the %txt layout
	// instead, exactly as emitCmp does for the txt-on-the-left spelling.
	if aT == "%txt" && bT == "%str-long" {
		bV = c.txtValueFromStr(bV)
		bT = "%txt"
	}
	if bT == "%txt" && aT == "%str-long" {
		aV = c.txtValueFromStr(aV)
		aT = "%txt"
	}
	if aT == "%txt" && bT == "%txt" {
		c.txtEqInline(aV, bV, fmt.Sprintf("%%c%d", inst.Dst))
		fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
		return nil
	}
	fmt.Fprintf(c.sb, "  %%c%d = call i1 @str_eq(%s %s, %s %s)\n", inst.Dst, aT, aV, bT, bV)
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
	return nil
}

// isIntType reports whether an LLVM type is an integer width that may be
// compared against a string (char/byte/i64/...). Floating points are excluded —
// they lower to fcmp, not string promotion.
// isIntType reports whether lt is one of MIR's INTEGER LLVM types.
//
// The argument is always an LLVM type ("i8", "i64", ...): the nolang spellings
// ("u64", "u32", ...) that used to be listed here could never match, which is
// why they are gone. Ask ty for nolang spellings.
func isIntType(lt string) bool {
	switch lt {
	case "i8", "i16", "i32", "i64":
		return true
	}
	return false
}

// isUnsignedRaw reports whether a nolang RAW integer type is unsigned
// (u64/u32/u16/u8/byte). MIR flattens every integer to the LLVM i64 width, so
// signed vs unsigned is NOT recoverable from the LLVM type alone — it must be
// read from the source type. Division/remainder on an unsigned operand must
// use `udiv`/`urem` (otherwise the i64.MIN magnitude 2^63 corrupts the digit
// loop of i64-to-str / u64-to-str).
func isUnsignedRaw(raw string) bool {
	t := syntaxPool.Parse(raw)
	if !t.IsInteger() {
		return false
	}
	return t.IsUnsigned()
}

// emitIntToStr materializes an integer value as a %str-long (1-char for i8/byte,
// decimal for wider ints) and returns the result register. Used by emitCmp to
// bring a string/int comparison onto a common %str-long type.
func (c *codegen) emitIntToStr(v, t string) string {
	c.loadSeq++
	r := fmt.Sprintf("%%cis.%d", c.loadSeq)
	if t == "i8" || t == "u8" {
		fmt.Fprintf(c.sb, "  %s = call %s @str_from_char(i8 %s)\n", r, "%str-long", v)
		return r
	}
	av := c.coerceInt(v, t, "i64")
	fmt.Fprintf(c.sb, "  %s = call %s @str_from_i64(i64 %s)\n", r, "%str-long", av)
	return r
}

// rawTypeOfValue answers "what did the SOURCE declare" for a value: the
// pre-promotion provenance when there is one, otherwise the value's own type.
// Conversions that must tell `char` apart from an ordinary integer branch on
// it, because char is i32 and the LLVM width alone does not reveal a code
// point. It is the single place provenance is read in this file; prefer it (or
// sourceType) over reaching for Type.Raw directly.
// sourceType returns the type a value's SOURCE had before MIR widened it.
//
// MIR flattens integers to i64 and floats to double, so Type alone cannot
// distinguish `i8` from `byte` or `u64` from `i64`. Value.Origin records the
// pre-promotion spelling at the one place a widening really happens — the
// narrow (`byte`/`u8`/`i8`) container element read in hir2mir — and everything
// else keeps its own Type.
func (c *codegen) sourceType(v ValueID) *Type {
	if o := c.mod.ValueOrigin(v); o != nil {
		return o
	}
	return c.mirTypeOfValue(v)
}

// rawTypeOfValue is sourceType in raw-string form, for the callers that only
// need the spelling (diagnostics, char-vs-int rendering, 128-bit detection).
func (c *codegen) rawTypeOfValue(v ValueID) string {
	if ty := c.sourceType(v); ty != nil {
		return ty.Raw
	}
	return ""
}

// strFromTxtValue materialises a %str-long from a %txt value. The 256-byte
// `%txt = { [255 x i8], i8 }` buffer holds its bytes inline and its length in
// the trailing i8; @str_from_const copies those bytes into a fresh heap buffer,
// so the result is an ordinary OWNED str that the option can free.
//
// Needed by emitOptionWrap for `?str = <txt>`: without it the buffer was
// stored raw into a %str-long payload slot, so the ok arm read the first 16
// bytes of the TEXT as {len, cap, data} and printed the empty string.
func (c *codegen) strFromTxtValue(txtV string) string {
	c.loadSeq++
	slot := fmt.Sprintf("%%txs.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", slot)
	fmt.Fprintf(c.sb, "  store %%txt %s, %%txt* %s\n", txtV, slot)
	c.loadSeq++
	dp := fmt.Sprintf("%%txd.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dp, slot)
	c.loadSeq++
	lp := fmt.Sprintf("%%txl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lp, slot)
	c.loadSeq++
	l8 := fmt.Sprintf("%%txv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", l8, lp)
	c.loadSeq++
	l64 := fmt.Sprintf("%%txw.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", l64, l8)
	c.loadSeq++
	r := fmt.Sprintf("%%txr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_const(i8* %s, i64 %s)\n", r, dp, l64)
	return r
}

// scalarRawOf is rawTypeOfValue for a value that may be an OPTION whose payload
// is the scalar being rendered. `optionPayloadOf` hands the caller the payload
// register while the MIR value keeps the option's type, so a `?char` payload
// reached strFromScalar as "?char" and fell through to the decimal renderer:
// `?char == 'a'` produced "97" instead of "a". Looking THROUGH one option
// marker restores the source identity (char vs i32 vs u128) that the renderer
// keys on. Non-option values are unchanged.
func (c *codegen) scalarRawOf(vID ValueID) string {
	raw := c.rawTypeOfValue(vID)
	if ty.IsOptionRaw(raw) {
		return ty.StripOptionRaw(raw)
	}
	return raw
}

// strFromScalar renders a scalar value as a %str-long, choosing the encoding
// from the value's SOURCE type rather than its LLVM width:
//
//	char  -> UTF-8 encoding of the code point ("A" -> "A", U+4E2D -> 3 bytes).
//	         This is the char -> str implicit conversion, e.g. `a str = s[0]`
//	         or `s[0] == '日'`. Without it the i64 payload went through
//	         @str_from_i64 and produced the DECIMAL TEXT of the code point
//	         ("20320" for 中).
//	byte/u8/i8 -> a single raw byte (already-encoded), via @str_from_char.
//	anything else -> decimal text, via @str_from_i64.
//
// vT is the value's LLVM type; vID is used to look the source type up.
func (c *codegen) strFromScalar(vID ValueID, v, vT string) string {
	if c.scalarRawOf(vID) == "char" {
		// char is i32; @str_from_cp's IR signature takes i64. Zero-extend at
		// the CALL BOUNDARY only — the code point is non-negative (< 2^21), so
		// the extension is exact and the char's own type stays i32. This is the
		// same shape as C's `char c='A'; f((long)c);`: the argument is promoted
		// for the call, the variable is not reinterpreted.
		av := c.zextCharToI64(v, vT)
		c.loadSeq++
		r := fmt.Sprintf("%%ccp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_cp(i64 %s)\n", r, av)
		return r
	}
	// A 128-bit value must NOT be coerced down to i64 by emitIntToStr (that would
	// truncate to the low 64 bits). Render it with the native str_from_i128 /
	// str_from_u128 helpers, splitting signedness on the SOURCE raw type.
	if vT == "i128" {
		fn := "@str_from_i128"
		if c.scalarRawOf(vID) == "u128" {
			fn = "@str_from_u128"
		}
		c.loadSeq++
		r := fmt.Sprintf("%%ci128.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long %s(i128 %s)\n", r, fn, v)
		return r
	}
	return c.emitIntToStr(v, vT)
}

// zextCharToI64 widens a `char` to the i64 that the @str_from_cp IR ABI
// requires. A code point is always in 0 ..= 0x10FFFF, so this is a
// ZERO-extension — deliberately not the sign-extension coerceInt picks for a
// generic signed i32 (a wrapped negative i32 would print/encode as garbage).
// This is a call-argument conversion, NOT a change to char's storage width.
func (c *codegen) zextCharToI64(v, vT string) string {
	if vT == "i32" {
		c.loadSeq++
		r := fmt.Sprintf("%%czx.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = zext i32 %s to i64\n", r, v)
		return r
	}
	return c.coerceInt(v, vT, "i64")
}

func (c *codegen) emitLogic(inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	aT, aV := c.loadVal(inst.Args[0])
	bT, bV := c.loadVal(inst.Args[1])
	aV = c.coerceInt(aV, aT, lt)
	bV = c.coerceInt(bV, bT, lt)
	op := "and"
	if inst.Op == OpOr {
		op = "or"
	}
	fmt.Fprintf(c.sb, "  %%c%d = %s %s %s, %s\n", inst.Dst, op, lt, aV, bV)
	fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", lt, inst.Dst, lt, slot)
	return nil
}

// emitBitwise lowers the bitwise AND/OR/XOR and shift-left/right operators.
// Mirrors emitArith's width coercion: both operands are coerced to the result
// integer type, and the shift amount is coerced to the value type as well
// (LLVM requires the shift amount to share the value's type). nolang `>>` is a
// logical shift (lshr), matching the legacy backend (expr.go:6384).
func (c *codegen) emitBitwise(inst *Inst) error {
	lt, _ := c.ptype(inst.Dst)
	dstRaw := c.rawTypeOfValue(inst.Dst)
	slot := c.valSlot[inst.Dst]
	// The option type this arithmetic result is wrapped into; the payload is
	// stored through it, so its LLVM name comes from the destination's own type.
	declLT := c.optDeclLTOfValue(inst.Dst)
	aT, aV := c.loadVal(inst.Args[0])
	bT, bV := c.loadVal(inst.Args[1])
	// Overflow-default arithmetic yields ?T, so a bitwise operand (and/or/xor/
	// shl/shr) may carry an %option value. Unwrap %option operands to their
	// scalar payload, compute in the scalar element type, then wrap the result
	// back into the option (tag 0 = ok) for storage — mirroring emitArith.
	// Without this, `lshr %option %lv, %lv` where the shift amount is a plain
	// i64 fails LLVM verification ("defined with type 'i64' but expected
	// '%option'") (test-vec-assign).
	resLT := lt
	wrapResult := false
	if strings.HasPrefix(lt, "%option") {
		if val := c.mod.Value(inst.Dst); val != nil {
			if t := c.mod.Type(val.Type); t != nil && t.Kind == KindOption {
				if elem := optionElemRaw(t); elem != "" {
					_, payloadLT := c.optionType(elem)
					resLT = payloadLT
					wrapResult = true
					aT, aV = c.unwrapOptionOperand(inst.Args[0], aT, aV, resLT)
					bT, bV = c.unwrapOptionOperand(inst.Args[1], bT, bV, resLT)
				}
			}
		}
	} else {
		aT, aV = c.unwrapOptionOperand(inst.Args[0], aT, aV, lt)
		bT, bV = c.unwrapOptionOperand(inst.Args[1], bT, bV, lt)
	}
	aV = c.coerceIntSigned(inst.Args[0], aV, aT, resLT)
	bV = c.coerceIntSigned(inst.Args[1], bV, bT, resLT)
	var op string
	switch inst.Op {
	case OpBitAnd:
		op = "and"
	case OpBitOr:
		op = "or"
	case OpXor:
		op = "xor"
	case OpShl:
		op = "shl"
	case OpShr:
		op = "lshr"
	}
	// A left shift is DEFINED to wrap modulo 2^W: the shifted-out high bits are
	// simply discarded, exactly like every mainstream language and like the
	// hardware `shl`. It is NOT arithmetic overflow in the `add`/`sub`/`mul`
	// sense, so it must not raise a recoverable `err`. This matters because
	// rotate-by-shift — `(x >> k) | (x << (W-k))` — is pervasive in the crypto
	// standard library (sha1/224/256/384/512, chacha20, etc.); there `x << n`
	// "loses" high bits on purpose and by construction, so a bit-loss-based err
	// flag would fire on almost every round.
	//
	// The old recoverable-shl path set `tag = select(errCond, 2, 0)` via
	// optStoreTagValue while storing the raw shifted scalar INLINE in slot[0].
	// But drop_i64's err branch treats a tag-2 slot[0] as a heap BOX pointer and
	// frees it, so any big rotate whose option-typed result loses bits
	// `inttoptr`ed the scalar and SIGSEGVed (ed25519 / ecdsa). Consumers of the
	// shift already read slot[0] ignoring the tag, so nulling the payload (to
	// dodge the drop) instead produced silently-wrong digests — the one outcome
	// worse than the crash. Emitting a plain wrapping shl instead leaves errCond
	// empty, so the option path stores it under tag 0 with the (correct) wrapped
	// scalar: value-identical for every previously-working program, and the drop
	// never enters its boxed-err branch.
	resVal := fmt.Sprintf("%%c%d", inst.Dst)
	errCond := ""
	fmt.Fprintf(c.sb, "  %%c%d = %s %s %s, %s\n", inst.Dst, op, resLT, aV, bV)
	if wrapResult {
		c.optStoreTag(slot, declLT, 0)
		if errCond != "" {
			c.loadSeq++
			errTag := fmt.Sprintf("%%de.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 2, i64 0\n", errTag, errCond)
			c.optStoreTagValue(slot, declLT, errTag)
		}
		c.optStoreValuePayload(slot, declLT, resLT, c.wrapIntToStorage(dstRaw, resVal))
	} else {
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, c.wrapIntForStore(lt, dstRaw, resVal), lt, slot)
	}
	return nil
}

func (c *codegen) emitDrop(inst *Inst) error {
	if inst == nil || len(inst.Args) == 0 || inst.Args[0] <= NoVal {
		return nil
	}
	v := inst.Args[0]
	if err := c.emitDropInner(inst); err != nil {
		return err
	}
	c.clearDroppedSlot(v)
	return nil
}

// clearDroppedSlot returns a dropped slot to its moved-out (zero/nil) state.
//
// A slot's ValueID is the VARIABLE, not a single SSA definition: the same id is
// re-bound by later assignments and re-used across loop iterations. Freeing the
// payload but leaving the old {len,cap,data} triple in the slot makes the NEXT
// owner of that slot read a dangling pointer. That used to be merely a
// moved-value bug; with the writable-borrow ABI it is a double free, because a
// callee lent the slot reads the stale triple and frees it again:
//
//	tmp = ec-point-double(r)   ; tmp owns buffer A
//	... copy tmp into r ...
//	<tmp's last use: drop tmp> ; frees A, slot still says A
//	tmp = ec-point-add(r, p)   ; callee lent tmp reads A and frees it again
//
// (measured: test-std/src/ecdsa.no, ASan heap-use-after-free in nolang_free).
// Clearing the slot makes the next borrow observe the moved-out value instead.
func (c *codegen) clearDroppedSlot(v ValueID) {
	if !c.borrowTargets[v] {
		return
	}
	slot := c.valSlot[v]
	if slot == "" {
		return
	}
	lt, _ := c.ptype(v)
	if lt == "" || lt == "void" {
		return
	}
	if isOptionType(lt) {
		// zeroinitializer would be ok(0), not nil.
		c.optStoreTag(slot, c.optDeclLTOfLLVM(lt), 1)
		return
	}
	fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, slot)
}

func (c *codegen) emitDropInner(inst *Inst) error {
	lt, _ := c.ptype(inst.Args[0])
	// OWNING TAGGED ENUM: the value is matched two or more times, so no single
	// extraction could take the payload. Free the live variant's payload through
	// a tag-switched helper (see Module.enumOwnsPayload). Checked BEFORE loadVal
	// so the early return emits nothing but the call.
	if c.mod.enumOwnsPayload[inst.Args[0]] {
		if val := c.mod.Value(inst.Args[0]); val != nil {
			if ei := c.taggedEnumOf(enumRawOfType(c.mod, val.Type)); ei != nil {
				if slot := c.valSlot[inst.Args[0]]; slot != "" {
					c.emitEnumDropHelper(ei, lt)
					fmt.Fprintf(c.sb, "  call void @%s(%s* %s)\n", enumDropName(lt), lt, slot)
					return nil
				}
			}
		}
	}
	_, v := c.loadVal(inst.Args[0])
	if isOptionType(lt) {
		// Real drop for an option that owns a heap element. Per-payload inline
		// options store the payload by-value; free it according to the element
		// type. Scalar options (?i64, ?bool, ...) own nothing and stay a
		// no-op (correct); struct/str/vec payloads are freed by emitOptionDrop.
		c.emitOptionDrop(inst, v, lt)
		return nil
	}
	// CHANNEL HANDLE: release the ring and its control block. A channel is an
	// owned value like str/vec, but every channel lowers to the same i64 word,
	// so the decision must come from the MIR type, not from lt. The inttoptr
	// mirrors chanHandle: the handle is an integer at MIR level.
	if t := c.mirTypeOfValue(inst.Args[0]); t != nil && t.Kind == KindChan {
		c.loadSeq++
		h := fmt.Sprintf("%%chdrop.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", h, v)
		// An owned payload was deep-cloned into the ring by emitChanSend, so
		// dropping a non-empty channel must release those queued copies too.
		// Scalar payloads own nothing: the generic helper (ring + control
		// block only) is sufficient.
		if t.Elem != NoType {
			if fn := c.chanDeepFree(t.Elem); fn != "" {
				fmt.Fprintf(c.sb, "  call void %s(i8* %s)\n", fn, h)
				return nil
			}
		}
		fmt.Fprintf(c.sb, "  call void @nolang_chan_free(i8* %s)\n", h)
		return nil
	}
	switch lt {
	case "%str-long":
		fmt.Fprintf(c.sb, "  call void @str_free(%s %s)\n", lt, v)
	case "%vec":
		// Real drop: free the backing store (data pointer at field 2). The %vec
		// struct is by-value and needs no free. When the elements themselves own
		// heap memory the container was given its own copy of (see
		// vecElemNeedsDeepFree), the free must be DEEP — a shallow @vec_free
		// releases only the outer buffer and leaks every element, one block per
		// push. The two helpers must stay in lockstep with vecDeepClone: clone
		// without free leaks, free without clone double-frees.
		if et := c.vecElemTypeID(inst.Args[0]); et != NoType && c.vecElemNeedsDeepFree(et) {
			if fn := c.vecDeepFree(et, 0); fn != "" {
				fmt.Fprintf(c.sb, "  call void %s(%s %s)\n", fn, lt, v)
				break
			}
		}
		fmt.Fprintf(c.sb, "  call void @vec_free(%s %s)\n", lt, v)
	default:
		// STRUCT WITH POINTER FIELDS: free the pointees, recursively. Pass the
		// SLOT address, not the loaded value — the destructor mutates nothing but
		// needs the struct's address to GEP its fields.
		if key := c.structKeyOfLLVM(lt); key != "" && (c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)) {
			if slot := c.valSlot[inst.Args[0]]; slot != "" {
				c.emitStructDropHelper(lt, key)
				fmt.Fprintf(c.sb, "  call void @%s(%s* %s)\n", structDropName(lt), lt, slot)
			}
			return nil
		}
		// scalar: nothing to free
	}
	return nil
}

// emitRetain bumps the refcount of the heap buffer behind an ALIASED value.
//
// A container element/field read hands out a bitwise copy of the owner's
// descriptor, so two values name the same buffer; the copy must be refcounted
// or the grow path's release frees a buffer the owner still points at.
//
// The "is this really a heap buffer" guard lives in the @str_retain /
// @vec_retain helpers, not here: a borrowed view carries cap==0 and aliases
// storage that has no header at all, so retaining it would increment rc in
// arbitrary memory. That is exactly the guard @str_free / @vec_free use.
func (c *codegen) emitRetain(inst *Inst) error {
	if inst.DemotedBorrow {
		// The read site was promoted to an owned deep copy: there is no
		// shared buffer to protect, so a retain would pin it forever.
		return nil
	}
	if len(inst.Args) < 1 {
		return i18n.Errorf("td32do0k", "retain: needs a value")
	}
	lt, _ := c.ptype(inst.Args[0])
	_, v := c.loadVal(inst.Args[0])
	switch lt {
	case "%str-long":
		fmt.Fprintf(c.sb, "  call void @str_retain(%s %s)\n", lt, v)
	case "%vec":
		fmt.Fprintf(c.sb, "  call void @vec_retain(%s %s)\n", lt, v)
	}
	// Scalars own nothing. Structs and options are deliberately NOT retained
	// here: their owned leaves are reached by the clone/drop helpers, and a
	// partial (shallow) retain would unbalance the count.
	return nil
}

// emitRelease gives back the reference an OpRetain took — the dual of
// emitRetain, and deliberately NOT a reuse of emitDrop.
//
// It is ALWAYS shallow, and that is the whole point of the op. A borrow's
// buffer belongs to the container the borrow was read from (`x = a[0]` names a
// buffer owned by `a`'s element), so releasing x must not free that element's
// contents. emitDrop cannot express that: its %vec branch dispatches on the
// ELEMENT TYPE and selects the deep free (@__nolang_vec_free_<T>_<d>) whenever
// the element owns heap, which is correct for a value that owns its elements
// and a double free for one that merely aliases them. @vec_free / @str_free are
// exactly the shallow release we want: each calls @nolang_free, which
// decrements the header refcount and frees the block only when it reaches zero.
//
// The guards live in the helpers and mirror @vec_retain's line for line
// (cap == 0 -> a borrowed VIEW aliasing non-heap storage; data == null -> an
// empty container), so a retain that no-oped is paired with a release that
// no-ops. That symmetry is what keeps the count balanced on every path.
func (c *codegen) emitRelease(inst *Inst) error {
	if inst.DemotedBorrow {
		// The value is now an owned deep copy, not a borrowed reference.
		// A shallow @vec_free would leave its elements undestroyed; emitDrop
		// selects the deep helper and also runs the struct/vec leaf walkers.
		return c.emitDrop(inst)
	}
	if len(inst.Args) < 1 {
		return i18n.Errorf("y23ty9w4", "release: needs a value")
	}
	lt, _ := c.ptype(inst.Args[0])
	_, v := c.loadVal(inst.Args[0])
	switch lt {
	case "%str-long":
		fmt.Fprintf(c.sb, "  call void @str_free(%s %s)\n", lt, v)
	case "%vec":
		fmt.Fprintf(c.sb, "  call void @vec_free(%s %s)\n", lt, v)
	}
	// Scalars own nothing, so there is nothing to give back. Structs and
	// options are never retained (see emitRetain), so they are never released.
	return nil
}

// emitOptionDrop frees an option's owned heap. The element type is read from
// the option value's nolang raw type (?str / ?vec / ?T) so we free with the
// right helper; an element that owns nothing is left alone (safe no-op).
// optLT is the option's single LLVM type (%option).
//
// An option owns two things, and both are freed here:
//
//   - the PAYLOAD's heap, when the payload type owns any (`?str`, `?vec`,
//     `?[]T`, `?S` for a struct S with owned leaves / pointees); and
//   - the BOX, when the payload does not fit the inline slot and the codegen
//     therefore malloc'd one (see §4.1). The box is per-option, so it is
//     exactly as owned as the option itself.
//
// The free is TAG-GUARDED and lives in a helper function, because for `?T` the
// err message (tag 2) is a %str-long stored in the payload slot whatever T is.
// Freeing the payload "as a T" on tag 2 would read the message's LENGTH as a
// box pointer, or call a struct destructor on a string — a wild free. The
// guard cannot be an inline branch here: emitDrop runs mid-block, and opening
// new basic blocks there breaks LLVM verification (the same reason
// emitOptionBoxHelpers and emitStructDropHelper are functions).
func (c *codegen) emitOptionDrop(inst *Inst, v, optLT string) {
	// A PAYLOAD-LESS OPTION LITERAL OWNS NOTHING — its drop is a provable no-op.
	//
	// emitOptionWrap's no-payload branch calls optStoreTag, which writes
	// `{ i8 tag, <slot> zeroinitializer }`: no payload, no box. Every arm of the
	// drop helper keys off the payload (the tag==2 arm frees an err box; the
	// inline arms free a %str-long / %vec / struct payload), and a zeroed
	// payload makes all of them do nothing.
	//
	// Why this matters enough to special-case: the `?=` protocol materialises
	// exactly this literal at EVERY site. `x ?= e` desugars to a match whose
	// first arm is `nil || err`, and the bare-variant pattern lowers to a
	// payload-less option literal that is stored, tag-compared, then DROPPED.
	// So each `?=` paid the whole two-sentinel sequence (store tag, store
	// payload, load payload, compare, branch, extra block) to discover that
	// there was nothing to free. In a loop body with seven `?=` sites — bubble
	// sort's inner loop — that is ~40 instructions per iteration spent proving
	// a constant is constant.
	//
	// Soundness rests on defInst: it holds an entry only while the value has a
	// SINGLE definition (the map is retracted the moment a value is rebound;
	// see the recording loop in emitFunc). So "defined once, by a payload-less
	// OpOptionWrap" means the slot still holds that zeroed literal when the drop
	// runs — no other instruction can have written it. A literal that is
	// redefined, or built by OpConst / OpMove / a payload-carrying wrap, keeps
	// the full drop path.
	if defIID, ok := c.defInst[inst.Args[0]]; ok {
		if def := c.mod.Inst(defIID); def != nil && def.Op == OpOptionWrap &&
			(len(def.Args) == 0 || def.Args[0] == NoVal) {
			return
		}
	}
	elemRaw := ""
	if val := c.mod.Value(inst.Args[0]); val != nil {
		if t := c.mod.Type(val.Type); t != nil && t.Raw != "" {
			if ot := t.T; ot != nil && ot.IsOption() && ot.Elem != nil {
				elemRaw = ot.ElemRaw()
			}
		}
	}
	slot := c.optSlotOfValue(inst.Args[0])
	if slot == "" {
		fmt.Fprintf(c.sb, "  ; drop %s (option element %q has no slot)\n", v, elemRaw)
		return
	}
	_, payloadLT := c.optionType(elemRaw)
	// Two independent reasons to route through the tag-guarded helper rather
	// than the inline switch below:
	//   - the OK payload is boxed, so there is a malloc'd block to free;
	//   - the ERR payload owns heap. That one is a property of the option, not
	//     of its element: a `?i64` has an inline i64 ok payload and still owns
	//     a heap box the moment it holds a structured err.err. The inline
	//     switch below keys off the OK payload only, so without this an err
	//     box leaks on every `?i64` / `?bool` / POD-struct option.
	// SPLIT HELPER, GUARD FULLY INLINE.
	//
	// When the OK payload owns nothing, the helper's only work is the tag==2 arm
	// (freeing std's err.err box). optionHelperSplit already inlines the TAG
	// test, but its `.slow` twin stays a real call — and the tag==2 arm is
	// reached whenever the slot holds an `err` value, which is exactly what the
	// `?=` protocol materialises: it stores a bare `err` literal into a slot,
	// compares that slot's tag against the result, and then DROPS the literal.
	// So every `?=` in an inner loop paid one call to free a box that is always
	// null (measured on the noleetcode bench: 4 such calls per iteration of
	// insertion sort's shift loop, ~12 of its ~39 instructions).
	//
	// The `.slow` body's own first two tests are `tag == 2` and `payload != 0`
	// (see emitOptionDropHelper). Hoisting BOTH into the inlined guard makes the
	// constant `err`/null literal fold to "no work": the call disappears, and
	// SROA then deletes the literal's store too, because nothing reads it.
	if c.optionHelperSplit(elemRaw, payloadLT) && c.errPayloadOwnsHeap() {
		fn := c.emitOptionDropHelper(elemRaw, payloadLT)
		base := c.optBaseI8(slot, payloadLT)
		c.loadSeq++
		raw := fmt.Sprintf("%%odt.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", raw, base)
		c.loadSeq++
		ise := fmt.Sprintf("%%ode.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp eq i8 %s, 2\n", ise, raw)
		c.loadSeq++
		chk := fmt.Sprintf("odc.%d", c.loadSeq)
		done := fmt.Sprintf("odd.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", ise, chk, done)
		fmt.Fprintf(c.sb, "%s:\n", chk)
		// The err arm always stores an i64 box pointer at the payload offset
		// (emitArithErrBox), whatever the payload's own type is — the same word
		// `.slow` reads first, so the null test is uniform.
		c.loadSeq++
		p64 := fmt.Sprintf("%%odq.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i64*\n", p64, c.optPayloadI8(slot, payloadLT))
		c.loadSeq++
		pw := fmt.Sprintf("%%odp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", pw, p64)
		c.loadSeq++
		nz := fmt.Sprintf("%%odn.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp ne i64 %s, 0\n", nz, pw)
		c.loadSeq++
		slow := fmt.Sprintf("ods.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", nz, slow, done)
		fmt.Fprintf(c.sb, "%s:\n", slow)
		// `!noalias !3`: the drop helper touches only the option slot and its
		// payload box, never a %vec header — so it must not block LICM from
		// hoisting a loop-invariant `len` across it.
		//
		// The box pointer goes in BY VALUE. Passing `%option*` here is what made
		// the alloca escape — and an escaping option slot cannot be promoted by
		// mem2reg, so every read paid a tag store + a payload store + this call
		// for a box that is null on the fast path. Measured on a 2000-element
		// bubble probe: 8 slot stores + 2 loads + 2 calls per iteration, 8.9 ms
		// against 4.9 ms with the drop deleted outright (3.7 ms with no checks
		// at all). The guard above has already loaded the word and proven it
		// non-null, so `.slow` needs nothing else.
		fmt.Fprintf(c.sb, "  call void %s.slow(i64 %s), !noalias !3\n", fn, pw)
		fmt.Fprintf(c.sb, "  br label %%%s\n", done)
		fmt.Fprintf(c.sb, "%s:\n", done)
		return
	}
	if !c.optionPayloadInline(payloadLT) || c.errPayloadOwnsHeap() {
		// BOXED payload: free what is inside the box, then the box itself.
		// This is the leak boxing introduces — the payload
		// is copied into a fresh malloc on every wrap (optStoreBoxedPayload)
		// and re-malloc'd on every option copy (optBoxClone), and nothing ever
		// freed either.
		fn := c.emitOptionDropHelper(elemRaw, payloadLT)
		fmt.Fprintf(c.sb, "  call void %s(%s* %s), !noalias !3\n", fn, c.optLayoutOfPayload(payloadLT).LLVM, slot)
		return
	}
	// Switch on the PAYLOAD LLVM TYPE, not on the element raw. The element raw
	// for a slice is "[]i64" / "[]str" / ..., never the literal "vec", so the
	// `case "vec"` this replaced could only ever fire for a type literally
	// named `vec` — every inline `?[]T` payload fell through to `default` and
	// LEAKED. The payload type is also the more faithful key: it is what
	// emitOptionDropHelper and emitOptionPayloadContentFree already switch on,
	// and it follows a type alias (`MyStr = str`) to the same case as the
	// underlying type.
	switch payloadLT {
	case "%str-long":
		// Inline %str-long payload: free its heap data buffer (field 2).
		c.loadSeq++
		pl := fmt.Sprintf("%%optpl.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %%str-long*\n", pl, c.optPayloadAddr(slot, "%str-long"))
		c.loadSeq++
		pv := fmt.Sprintf("%%optpv.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %%str-long, %%str-long* %s\n", pv, pl)
		c.loadSeq++
		pd := fmt.Sprintf("%%optpd.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", pd, pv)
		fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", pd)
	case "%vec":
		// Inline %vec payload: free its backing store — DEEPLY when the element
		// owns heap the option was given its own copy of, exactly as emitDrop's
		// %vec branch does. This is the counterpart of emitOptionCloneHelper,
		// which deep-clones the payload (and of the peel path, which deep-clones
		// via vecDeepClone): a shallow free here would leak every cloned element,
		// and a shallow clone there would double-free them.
		//
		// BOTH arms must go through the GUARDED releases (@vec_free /
		// @__nolang_vec_free_<T>), never a raw @nolang_free of field 2. An inline
		// `?[]T` is not always an OWNED slice: the bounds-checked index read
		// (`a[0]` on a `[][]str`) materialises the element as a RETAINED BORROW
		// (paired with @vec_retain) and wraps it in an option. Its descriptor is
		// a real sub-vec with cap > 0 — NOT a cap==0 view — so the guard that
		// saves us is not @vec_free's cap test but vecDeepFree's REFCOUNT test
		// (rc > 1 ⇒ release, do not free the contents): the container's own drop
		// and this one both reach the element, and only the last may free.
		// Measured: freeing the element unconditionally SIGTRAP'd
		// `tests/mem-safety/nested-container-clone.no`; see vecDeepFree.
		c.loadSeq++
		pl := fmt.Sprintf("%%optpl.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %%vec*\n", pl, c.optPayloadAddr(slot, "%vec"))
		c.loadSeq++
		pv := fmt.Sprintf("%%optpv.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %%vec, %%vec* %s\n", pv, pl)
		if et := c.sliceElemTypeOfRaw(elemRaw); et != NoType && c.vecElemNeedsDeepFree(et) {
			if fn := c.vecDeepFree(et, 0); fn != "" {
				fmt.Fprintf(c.sb, "  call void %s(%%vec %s)\n", fn, pv)
				break
			}
		}
		fmt.Fprintf(c.sb, "  call void @vec_free(%%vec %s)\n", pv)
	default:
		// A tagged enum owns heap through its live variant. Its destructor is
		// tag-switched, so route the inline payload through the same guarded option
		// helper used for a boxed enum rather than treating it as a POD aggregate.
		if et := c.taggedEnumTypeByLLVM(payloadLT); et != nil && c.mod.enumPayloadFreeable(et) {
			fn := c.emitOptionDropHelper(elemRaw, payloadLT)
			fmt.Fprintf(c.sb, "  call void %s(%s* %s), !noalias !3\n", fn, c.optLayoutOfPayload(payloadLT).LLVM, slot)
			return
		}
		// INLINE payload that still owns heap: a small struct whose owned `str`
		// leaves live inside the payload slot (e.g. `?person` with
		// `person { name str }`, 16 bytes) or whose POINTEES do (e.g. `?json`,
		// 16 bytes with `pool json-pool #{inline=false}`). Its destructor is the
		// same recursive one a plain struct local gets, called on the payload
		// address — but tag-guarded, so a nil (tag 1) or an err message
		// (tag 2, a %str-long in the same slot) is not mistaken for a struct.
		//
		// The guard is Module.inlineStructPayloadOwnsHeap, the SAME predicate
		// OptionOwnsHeap and optionCopyOwnsPayload use — it must include
		// StructHasPtrFields, or a `?json` would get a drop (the analysis says
		// it owns heap) that then frees nothing (this branch says it owns
		// nothing), which is the leak this change removes.
		if key := c.structKeyOf(elemRaw); key != "" && (c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)) {
			fn := c.emitOptionDropHelper(elemRaw, payloadLT)
			fmt.Fprintf(c.sb, "  call void %s(%s* %s), !noalias !3\n", fn, c.optLayoutOfPayload(payloadLT).LLVM, slot)
			return
		}
		// ?i64 / ?bool / a POD struct payload: nothing heap-owned to free.
		fmt.Fprintf(c.sb, "  ; drop %s (option element %q owns nothing)\n", v, elemRaw)
	}
}

// optDropName is the LLVM name of the tag-guarded destructor for one option
// payload type. Keyed by the PAYLOAD type, not the element: `?[]i64` and
// `?[]str` share one `%vec` payload and free it identically.
func optDropName(payloadLT string) string {
	return "__nolang_opt_drop_" + sanitize(strings.TrimPrefix(payloadLT, "%"))
}

// optionPayloadOwnsNothing reports whether an option whose OK payload is
// payloadLT owns no heap through that payload at all: an i1/i8/i16/i32/i64/
// i128/f32/f64 scalar, or a POD struct/array with no pointer or owned-leaf
// fields. It is the "ok arm frees nothing" half of emitOptionDrop's switch,
// factored out so the drop/clone helpers can consult it.
//
// It says nothing about the ERR arm. A `?i64` still owns a heap box the moment
// it holds a structured err.err (see errPayloadOwnsHeap), which is why such an
// option gets a drop helper at all.
func (c *codegen) optionPayloadOwnsNothing(elemRaw, payloadLT string) bool {
	if !c.optionPayloadInline(payloadLT) {
		return false
	}
	switch payloadLT {
	case "%str-long", "%vec":
		return false
	}
	if et := c.taggedEnumTypeByLLVM(payloadLT); et != nil {
		return !c.mod.enumPayloadFreeable(et)
	}
	if key := c.structKeyOf(elemRaw); key != "" {
		return !(c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key))
	}
	return true
}

// optionHelperSplit reports whether an option drop/clone helper should be
// emitted as a two-part pair: a tiny `alwaysinline` tag test that forwards to
// an out-of-line `.slow` twin holding the real body.
//
// When the OK payload owns nothing, the helper's ONLY work is the tag==2 arm —
// freeing (drop) or re-boxing (clone) std's err.err; the tag==0 and tag==1 arms
// are empty. Forcing such a helper inline lets LLVM see the tag test at the
// call site, so a `%option` alloca written with a constant tag is SROA'd, the
// branch constant-folds, and the call, the tag load and the empty arms all
// disappear.
//
// This is not a micro-optimisation. Passing `%option*` to an OUT-OF-LINE helper
// makes the alloca escape, which is exactly what stops mem2reg/SROA from
// proving the tag constant — so every `?i64` temporary paid a real function
// call on every drop, and the compiler-generated index-out machinery emits
// three of them per byte store.
//
// Measured on `test-std/src/ecdsa.no` (6588 drop/clone sites):
//
//	variant                     build    binary   ecdsa run
//	before                      96.5s    882 KB   5.7s
//	full body inlined          217.0s    122 KB   0.19s
//	split (this)                46.4s    172 KB   1.07s
//
// The full-body variant removes the most runtime but duplicates a ~17-instruction
// body 6588 times, which pushes `opt -O2` past 120s (68s on the raw IR alone).
// Splitting so only a 6-instruction wrapper is inlined keeps the elimination and
// makes every axis better than the status quo, including compile time — the
// optimized module is 5x smaller, so the backend does less work than before.
// The remaining 1.07s vs 0.19s gap is the tag test on values whose tag genuinely
// cannot be folded (options that really can hold an err).
//
// Payloads that DO own heap keep the single out-of-line helper: their ok arm
// reaches the allocator and keeps the alloca live, so inlining buys no folding
// and would only duplicate the free/box code at every drop site.
func (c *codegen) optionHelperSplit(elemRaw, payloadLT string) bool {
	return c.optionPayloadOwnsNothing(elemRaw, payloadLT)
}

// emitOptionDropHelper emits (once per payload type) and returns the name of
// `@__nolang_opt_drop_<payload>`, which frees everything an `%option*` owns:
//
//	tag 0 (ok)  : the payload's owned heap at its storage address, then the box
//	              when the payload is boxed;
//	tag 2 (err) : the err-variant payload — std's err.err, ALWAYS boxed (see
//	              errPayloadBoxed: the write side boxes unconditionally, so the
//	              read and drop sides must agree), or the historical %str-long
//	              message, also boxed (16 bytes does not fit a `?i64` payload);
//	tag 1 (nil) : nothing (the slot is fully zeroed).
//
// See emitOptionDrop for why the tag test must exist and why this is a
// function rather than inline code.
func (c *codegen) emitOptionDropHelper(elemRaw, payloadLT string) string {
	fn := optDropName(payloadLT)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true
	c.decl("declare void @free(i8*)")

	key := c.structKeyOf(elemRaw)
	lay := c.optLayoutOfPayload(payloadLT)
	// Which tags own a box is a single layout fact shared with the read and
	// rebox paths. The err payload's boxiness is a property of the option
	// itself, not of its element, so it cannot be inferred from `boxed`.
	boxed, errBoxed := c.optionBoxTags(payloadLT)
	// See optionHelperSplit: a POD ok payload means the body is all err arm, so
	// it is emitted as `<fn>.slow` behind a 6-instruction inline tag test.
	split := c.optionHelperSplit(elemRaw, payloadLT)
	bodyName := fn
	if split {
		bodyName = fn + ".slow"
	}

	var b strings.Builder
	// valueSlow: the OK payload owns nothing AND the err payload is boxed, so
	// the ONLY thing this helper can free is the err box — and its pointer is
	// payload word 0. Taking that pointer BY VALUE (i64) instead of taking
	// `%option*` is what keeps the caller's option alloca from escaping, and
	// that escape is the whole cost of the drop: measured on a 2000-element
	// bubble probe, `%option*` kept 8 slot stores + 2 loads + the call alive per
	// loop iteration (8.9 ms vs 4.9 ms with the drop removed entirely; the
	// no-check-at-all build is 3.7 ms). See optionHelperSplit for why the
	// wrapper is alwaysinline but that alone was not enough: the slow branch
	// still passed `%o`, so the alloca escaped through it.
	valueSlow := split && !boxed && errBoxed
	if valueSlow {
		errLT := c.errPayloadLT()
		fmt.Fprintf(&b, "define void @%s(i64 %%raw) {\n", bodyName)
		b.WriteString("entry:\n")
		b.WriteString("  %noebox = icmp eq i64 %raw, 0\n")
		b.WriteString("  br i1 %noebox, label %done, label %errfree\n")
		b.WriteString("errfree:\n")
		b.WriteString("  %ebox = inttoptr i64 %raw to i8*\n")
		fmt.Fprintf(&b, "  %%eop = bitcast i8* %%ebox to %s*\n", errLT)
		c.emitErrContentFree(&b, "%eop")
		b.WriteString("  call void @nolang_free(i8* %ebox)\n")
		b.WriteString("  br label %done\n")
		b.WriteString("done:\n")
		b.WriteString("  ret void\n}\n")
	}
	if !valueSlow {
		fmt.Fprintf(&b, "define void @%s(%s* %%o) {\n", bodyName, lay.LLVM)
		b.WriteString("entry:\n")
		fmt.Fprintf(&b, "  %%ob = bitcast %s* %%o to i8*\n", lay.LLVM)
		b.WriteString("  %t8 = load i8, i8* %ob\n")
		b.WriteString("  %t = zext i8 %t8 to i64\n")
		// The payload pointer is computed in ENTRY: both the ok and the err branch
		// use it, and a value defined inside `ok` would not dominate its use in
		// `err`.
		fmt.Fprintf(&b, "  %%sp = getelementptr inbounds i8, i8* %%ob, i64 %d\n", optionPayloadOffset)
		b.WriteString("  %isok = icmp eq i64 %t, 0\n")
		b.WriteString("  br i1 %isok, label %ok, label %notok\n")
		b.WriteString("notok:\n")
		b.WriteString("  %iserr = icmp eq i64 %t, 2\n")
		b.WriteString("  br i1 %iserr, label %err, label %done\n")

		// ---- tag 0: the ok payload -------------------------------------------
		b.WriteString("ok:\n")
		if boxed {
			b.WriteString("  %okp0 = bitcast i8* %sp to i64*\n")
			b.WriteString("  %raw = load i64, i64* %okp0\n")
			// A nil/err slot is zeroed, so slot[0] is 0 and there is no box. Check
			// it rather than dereferencing: the payload read below goes through the
			// pointer.
			b.WriteString("  %nobox = icmp eq i64 %raw, 0\n")
			b.WriteString("  br i1 %nobox, label %done, label %okfree\n")
			b.WriteString("okfree:\n")
			b.WriteString("  %box = inttoptr i64 %raw to i8*\n")
			b.WriteString(fmt.Sprintf("  %%op = bitcast i8* %%box to %s*\n", payloadLT))
		} else {
			b.WriteString(fmt.Sprintf("  %%op = bitcast i8* %%sp to %s*\n", payloadLT))
		}
		c.emitOptionPayloadContentFree(&b, elemRaw, payloadLT, key)
		if boxed {
			b.WriteString("  call void @nolang_free(i8* %box)\n")
		}
		b.WriteString("  br label %done\n")

		// ---- tag 2: the err payload -------------------------------------------
		b.WriteString("err:\n")
		if errBoxed {
			// slot[0] is the box pointer. A bare `err()` stores nothing, so the
			// pointer must be checked before it is dereferenced.
			b.WriteString("  %erp0 = bitcast i8* %sp to i64*\n")
			b.WriteString("  %eraw = load i64, i64* %erp0\n")
			b.WriteString("  %noebox = icmp eq i64 %eraw, 0\n")
			b.WriteString("  br i1 %noebox, label %done, label %errfree\n")
			b.WriteString("errfree:\n")
			b.WriteString("  %ebox = inttoptr i64 %eraw to i8*\n")
			errLT := c.errPayloadLT()
			b.WriteString(fmt.Sprintf("  %%eop = bitcast i8* %%ebox to %s*\n", errLT))
			c.emitErrContentFree(&b, "%eop")
			b.WriteString("  call void @nolang_free(i8* %ebox)\n")
		} else {
			// The payload occupies the payload area itself. Unreachable while
			// errPayloadBoxed is true, but kept as the honest counterpart of the
			// branch above: an err payload small enough to fit would live here.
			b.WriteString(fmt.Sprintf("  %%eop = bitcast i8* %%sp to %s*\n", c.errPayloadLT()))
			c.emitErrContentFree(&b, "%eop")
		}
		b.WriteString("  br label %done\n")
		b.WriteString("done:\n")
		b.WriteString("  ret void\n}\n")
	}
	if split {
		// The wrapper is what every call site names; the body above is reached
		// only from its `slow` block, i.e. only for a tag==2 slot.
		var w strings.Builder
		fmt.Fprintf(&w, "define void @%s(%s* %%o) alwaysinline {\n", fn, lay.LLVM)
		w.WriteString("entry:\n")
		fmt.Fprintf(&w, "  %%stb = bitcast %s* %%o to i8*\n", lay.LLVM)
		w.WriteString("  %st8 = load i8, i8* %stb\n")
		w.WriteString("  %siserr = icmp eq i8 %st8, 2\n")
		w.WriteString("  br i1 %siserr, label %slow, label %ret\n")
		w.WriteString("slow:\n")
		if valueSlow {
			// Hand the box pointer over by value; see valueSlow above.
			fmt.Fprintf(&w, "  %%sp = getelementptr inbounds i8, i8* %%stb, i64 %d\n", optionPayloadOffset)
			w.WriteString("  %sp64 = bitcast i8* %sp to i64*\n")
			w.WriteString("  %raw = load i64, i64* %sp64\n")
			fmt.Fprintf(&w, "  call void @%s(i64 %%raw)\n", bodyName)
		} else {
			fmt.Fprintf(&w, "  call void @%s(%s* %%o)\n", bodyName, lay.LLVM)
		}
		w.WriteString("  br label %ret\n")
		w.WriteString("ret:\n")
		w.WriteString("  ret void\n}\n")
		w.WriteString(b.String())
		b = w
	}
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// emitOptionPayloadContentFree appends the "free what the ok payload owns"
// instructions, given `%op`, a `<payloadLT>*` pointing at the payload (inside
// its box, or at the payload slot itself for an inline payload).
//
// It is the option's mirror of emitDrop's switch, and it must free exactly what
// emitStructDropHelper / the payload's own drop would: the struct destructor
// covers a struct's pointees AND its inline owned leaves, and it deliberately
// does NOT free the struct itself (the caller owns that storage) — which is why
// the box is freed separately by emitOptionDropHelper.
func (c *codegen) emitOptionPayloadContentFree(b *strings.Builder, elemRaw, payloadLT, key string) {
	enumT := c.taggedEnumTypeByLLVM(payloadLT)
	switch {
	case payloadLT == "%str-long":
		b.WriteString("  %cv = load %str-long, %str-long* %op\n")
		b.WriteString("  call void @str_free(%str-long %cv)\n")
	case payloadLT == "%vec":
		b.WriteString("  %cv = load %vec, %vec* %op\n")
		// DEEP when the element owns heap, exactly as emitDrop's %vec branch and
		// the inline path in emitOptionDrop do — this is the counterpart of
		// emitOptionPayloadContentClone, which deep-clones the payload. A
		// shallow @nolang_free here would leak every cloned element.
		if et := c.sliceElemTypeOfRaw(elemRaw); et != NoType && c.vecElemNeedsDeepFree(et) {
			if fn := c.vecDeepFree(et, 0); fn != "" {
				b.WriteString(fmt.Sprintf("  call void %s(%%vec %%cv)\n", fn))
				break
			}
		}
		// The guarded shallow release, for the same reason as the inline path in
		// emitOptionDrop: an inline `?[]T` may hold a RETAINED BORROW, and
		// @vec_free is the release half of @vec_retain.
		b.WriteString("  call void @vec_free(%vec %cv)\n")
	case enumT != nil && c.mod.enumPayloadFreeable(enumT):
		c.emitEnumDropHelper(c.taggedEnumByLLVM(payloadLT), payloadLT)
		b.WriteString(fmt.Sprintf("  call void @%s(%s* %%op)\n", enumDropName(payloadLT), payloadLT))
	case key != "" && (c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)):
		c.emitStructDropHelper(payloadLT, key)
		b.WriteString(fmt.Sprintf("  call void @%s(%s* %%op)\n", structDropName(payloadLT), payloadLT))
	default:
		// POD payload: the box itself is the only thing to free.
	}
}

// optCloneName is the LLVM name of the deep-copy helper for one option payload
// type — the clone-side twin of optDropName.
//
// It is keyed by the ELEMENT RAW, where optDropName is keyed by the payload
// LLVM type, and the difference is forced: freeing a `%vec` is element-
// independent (@nolang_free of the backing store), but CLONING one is not —
// `?[]i64` and `?[]str` share the payload type `%vec` yet need different
// element fix-ups. Keying this by payloadLT would emit ONE helper for both and
// silently give the second element type the first one's clone.
func optCloneName(elemRaw string) string {
	return "__nolang_opt_clone_" + sanitize(elemRaw)
}

// emitOptionCloneHelper emits (once per payload type) and returns the name of
// `@__nolang_opt_clone_<payload>(%option* dst, %option* src)`: it copies the
// option and then gives the DESTINATION its own heap.
//
// It is the exact inverse of emitOptionDropHelper, and the two must be written
// as a pair. emitOptionPayloadContentFree is the single statement of what an
// option's drop frees; this clones precisely that and nothing else. A clone
// that stopped short would leave the copy sharing a block the destination's
// drop frees — a double free; a clone that went further would leak.
//
// The tag test is mandatory for the same reason it is in the drop helper: a nil
// slot is fully zeroed and an err slot holds a %str-long, and neither may be
// interpreted as the declared payload type. For `?[]i64` that distinction is
// load-bearing — reading an err message as a %vec and "cloning" it would treat
// the string's length as a slice length and its data pointer as the backing
// store.
//
// Only an INLINE OK payload reaches here. A boxed one is re-boxed by
// optBoxClone, and the caller (emitClone) checks inline-ness first. The
// predicate behind that check, Module.optionCopyOwnsPayload, is this
// function's analysis-side half — it must answer "yes" for exactly the shapes
// handled below.
//
// The ERR payload is sized independently of the ok payload, so it can be boxed
// while the ok payload is inline (a `?i64` holding an err.err). The err branch
// below therefore re-boxes too, and optionCopyOwnsPayload has to claim those
// options as well — see Module.ErrPayloadOwnsHeap.
func (c *codegen) emitOptionCloneHelper(elemRaw, payloadLT string) string {
	fn := optCloneName(elemRaw)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	key := c.structKeyOf(elemRaw)
	lay := c.optLayoutOfPayload(payloadLT)
	// See optionHelperSplit: a POD ok payload means the body is all err arm, so
	// it is emitted as `<fn>.slow` behind a small inline wrapper.
	split := c.optionHelperSplit(elemRaw, payloadLT)
	bodyName := fn
	if split {
		bodyName = fn + ".slow"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "define void @%s(%s* %%dst, %s* %%src) {\n", bodyName, lay.LLVM, lay.LLVM)
	b.WriteString("entry:\n")
	// The bitwise copy first: it carries the tag and the payload bytes across,
	// and the ok/err branches below then replace the SHARED heap with fresh
	// copies. Nothing here reads the source afterwards, so the copy is only
	// ever read back through the destination.
	b.WriteString(fmt.Sprintf("  %%v = load %s, %s* %%src\n", lay.LLVM, lay.LLVM))
	b.WriteString(fmt.Sprintf("  store %s %%v, %s* %%dst\n", lay.LLVM, lay.LLVM))
	b.WriteString(fmt.Sprintf("  %%db = bitcast %s* %%dst to i8*\n", lay.LLVM))
	b.WriteString("  %t8 = load i8, i8* %db\n")
	b.WriteString("  %t = zext i8 %t8 to i64\n")
	fmt.Fprintf(&b, "  %%sp = getelementptr inbounds i8, i8* %%db, i64 %d\n", optionPayloadOffset)
	b.WriteString("  %isok = icmp eq i64 %t, 0\n")
	b.WriteString("  br i1 %isok, label %ok, label %notok\n")
	b.WriteString("notok:\n")
	b.WriteString("  %iserr = icmp eq i64 %t, 2\n")
	b.WriteString("  br i1 %iserr, label %err, label %done\n")

	// ---- tag 0: the ok payload -------------------------------------------
	b.WriteString("ok:\n")
	b.WriteString(fmt.Sprintf("  %%op = bitcast i8* %%sp to %s*\n", payloadLT))
	c.emitOptionPayloadContentClone(&b, elemRaw, payloadLT, key, "%src")
	b.WriteString("  br label %done\n")

	// ---- tag 2: the err payload -------------------------------------------
	//
	// emitOptionDropHelper's err branch frees this payload, so the copy must
	// own its own. Two layouts, and the err payload's own size decides which:
	//   inline  -> the bitwise option copy above already carried the bytes
	//              across, so only the owned CONTENTS (the message buffer, the
	//              file name) have to be replaced in place;
	//   boxed   -> the bitwise copy carried the POINTER, so the box itself has
	//              to be duplicated too. Skipping that would leave both options
	//              dropping one block, exactly the double free optBoxClone
	//              exists to prevent on the ok side.
	b.WriteString("err:\n")
	if c.errPayloadBoxed() {
		errLT := c.errPayloadLT()
		b.WriteString("  %erp0 = bitcast i8* %sp to i64*\n")
		b.WriteString("  %eraw = load i64, i64* %erp0\n")
		b.WriteString("  %noebox = icmp eq i64 %eraw, 0\n")
		b.WriteString("  br i1 %noebox, label %done, label %errbox\n")
		b.WriteString("errbox:\n")
		b.WriteString("  %eold = inttoptr i64 %eraw to i8*\n")
		b.WriteString(fmt.Sprintf("  %%en = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", errLT))
		b.WriteString("  %em = call i8* @nolang_rc_alloc(i64 %en)\n")
		c.decl("declare void @llvm.memcpy.p0.p0.i64(ptr noalias nocapture writeonly, ptr noalias nocapture readonly, i64, i1 immarg)")
		b.WriteString("  call void @llvm.memcpy.p0.p0.i64(ptr %em, ptr %eold, i64 %en, i1 false)\n")
		b.WriteString(fmt.Sprintf("  %%eop = bitcast i8* %%em to %s*\n", errLT))
		b.WriteString(fmt.Sprintf("  %%eops = bitcast i8* %%eold to %s*\n", errLT))
		c.emitErrContentClone(&b, "%eop", "%eops")
		b.WriteString("  %enm = ptrtoint i8* %em to i64\n")
		b.WriteString("  store i64 %enm, i64* %erp0\n")
		b.WriteString("  br label %done\n")
	} else {
		b.WriteString(fmt.Sprintf("  %%eop = bitcast i8* %%sp to %s*\n", c.errPayloadLT()))
		b.WriteString(fmt.Sprintf("  %%sb = bitcast %s* %%src to i8*\n", lay.LLVM))
		fmt.Fprintf(&b, "  %%sps = getelementptr inbounds i8, i8* %%sb, i64 %d\n", optionPayloadOffset)
		b.WriteString(fmt.Sprintf("  %%eops = bitcast i8* %%sps to %s*\n", c.errPayloadLT()))
		c.emitErrContentClone(&b, "%eop", "%eops")
		b.WriteString("  br label %done\n")
	}

	b.WriteString("done:\n")
	b.WriteString("  ret void\n}\n")
	if split {
		// The wrapper keeps the bitwise copy (it is what gives the destination
		// its tag and payload for the tag!=2 cases, and the body below repeats
		// it harmlessly on the cold path), then forwards only a tag==2 slot.
		var w strings.Builder
		fmt.Fprintf(&w, "define void @%s(%s* %%dst, %s* %%src) alwaysinline {\n", fn, lay.LLVM, lay.LLVM)
		w.WriteString("entry:\n")
		w.WriteString(fmt.Sprintf("  %%wv = load %s, %s* %%src\n", lay.LLVM, lay.LLVM))
		w.WriteString(fmt.Sprintf("  store %s %%wv, %s* %%dst\n", lay.LLVM, lay.LLVM))
		w.WriteString(fmt.Sprintf("  %%wdb = bitcast %s* %%dst to i8*\n", lay.LLVM))
		w.WriteString("  %wt8 = load i8, i8* %wdb\n")
		w.WriteString("  %wiserr = icmp eq i8 %wt8, 2\n")
		w.WriteString("  br i1 %wiserr, label %slow, label %ret\n")
		w.WriteString("slow:\n")
		fmt.Fprintf(&w, "  call void @%s(%s* %%dst, %s* %%src)\n", bodyName, lay.LLVM, lay.LLVM)
		w.WriteString("  br label %ret\n")
		w.WriteString("ret:\n")
		w.WriteString("  ret void\n}\n")
		w.WriteString(b.String())
		b = w
	}
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// optPropagateName is the LLVM name of the cross-payload `?=` propagation
// helper for one (destination payload, source payload) pair.
func optPropagateName(dstKey, srcKey string) string {
	return "__nolang_opt_prop_" + dstKey + "__" + srcKey
}

// optPropagateState emits (once per pair) and returns `@__nolang_opt_prop_*`,
// the cross-payload twin of emitOptionCloneHelper. It copies an option into an
// option of a DIFFERENT payload type, and returns "" when it cannot (the caller
// then keeps the old bitwise copy).
//
// WHO NEEDS IT. `?=` seeds the function's option result slot with the option at
// the ROOT of the RHS chain:
//
//	pick = (p pool) (out ?i64) { out ?= p.nodes[0].kind }   ; ?node -> ?i64
//	read = () (content ?[]byte) { size ?= .fd.stat-size() } ; ?i64  -> ?[]byte
//
// Under the pre-2026-11 uniform `%option = { i64 tag, [3 x i64] }` layout that
// seed was a plain bit copy, and LetStatement.IsPropagation documents why it was
// considered sound: "every option is {i64 tag, i64 data} regardless of the inner
// type, so the copy is representation-compatible even when the source and target
// inner types differ". Both halves of that sentence are now false — options are
// SIZED per payload (`?i64` 16 bytes, `?node` 112) and a payload byte image is
// type-specific. The old copy therefore wrote 112 bytes into a 16-byte slot:
// tests/yaml.no took SEGV at pc=0 with the frame's return address zeroed.
//
// WHAT SURVIVES. Only two things mean anything once the payload types differ:
//
//	tag — byte 0 of every option, always.
//	err — the err VARIANT is a property of the option, not of its payload, and
//	      it is always heap-boxed (errPayloadBoxed), so both sides keep an
//	      8-byte box pointer in word 0 of the payload area.
//
// So the helper writes the tag, and for tag==2 a CLONE of the err box into word
// 0 (cloned, not stolen: the same temp may seed more than one slot, and a null
// box is only safe on the drop side). The ok payload is deliberately NOT
// carried: a cross-payload seed is always overwritten by the ok arm it belongs
// to — that is exactly why the checker exempts these compiler-generated
// assignments from the type check (see LetStatement.IsPropagation). The
// destination payload is zeroed up front so that a seed which somehow stayed
// tag==0 reads back as ok(zeroed) instead of as stack bytes the drop helper
// would chase as pointers.
func (c *codegen) optPropagateState(dstPayloadLT, srcPayloadLT string) string {
	if !c.errPayloadBoxed() {
		// Without std's err.err the err payload is a %str-long stored INLINE,
		// so it does not fit in word 0 and this helper cannot carry it. That
		// shape only exists in codegen unit fixtures (no std linked); real
		// modules always box the err payload.
		return ""
	}
	dstLay := c.optLayoutOfPayload(dstPayloadLT)
	srcLay := c.optLayoutOfPayload(srcPayloadLT)
	fn := optPropagateName(dstLay.Key, srcLay.Key)
	if c.extraFuncs[fn] {
		return "@" + fn
	}
	c.extraFuncs[fn] = true

	errLT := c.errPayloadLT()
	var b strings.Builder
	fmt.Fprintf(&b, "define void @%s(%s* %%dst, %s* %%src) {\n", fn, dstLay.LLVM, srcLay.LLVM)
	b.WriteString("entry:\n")
	fmt.Fprintf(&b, "  store %s zeroinitializer, %s* %%dst\n", dstLay.LLVM, dstLay.LLVM)
	fmt.Fprintf(&b, "  %%psb = bitcast %s* %%src to i8*\n", srcLay.LLVM)
	b.WriteString("  %pst8 = load i8, i8* %psb\n")
	fmt.Fprintf(&b, "  %%pdb = bitcast %s* %%dst to i8*\n", dstLay.LLVM)
	b.WriteString("  store i8 %pst8, i8* %pdb\n")
	b.WriteString("  %pst = zext i8 %pst8 to i64\n")
	b.WriteString("  %psiserr = icmp eq i64 %pst, 2\n")
	b.WriteString("  br i1 %psiserr, label %perr, label %pdone\n")
	b.WriteString("perr:\n")
	fmt.Fprintf(&b, "  %%psp = getelementptr inbounds i8, i8* %%psb, i64 %d\n", optionPayloadOffset)
	b.WriteString("  %pspw = bitcast i8* %psp to i64*\n")
	b.WriteString("  %praw = load i64, i64* %pspw\n")
	// A bare `err()` stores no box; the drop helpers guard this same null, and
	// so must the clone.
	b.WriteString("  %pnoebox = icmp eq i64 %praw, 0\n")
	b.WriteString("  br i1 %pnoebox, label %pdone, label %pclone\n")
	b.WriteString("pclone:\n")
	b.WriteString("  %pold = inttoptr i64 %praw to i8*\n")
	fmt.Fprintf(&b, "  %%pen = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", errLT)
	b.WriteString("  %pem = call i8* @nolang_rc_alloc(i64 %pen)\n")
	c.decl("declare void @llvm.memcpy.p0.p0.i64(ptr noalias nocapture writeonly, ptr noalias nocapture readonly, i64, i1 immarg)")
	b.WriteString("  call void @llvm.memcpy.p0.p0.i64(ptr %pem, ptr %pold, i64 %pen, i1 false)\n")
	fmt.Fprintf(&b, "  %%peop = bitcast i8* %%pem to %s*\n", errLT)
	fmt.Fprintf(&b, "  %%peops = bitcast i8* %%pold to %s*\n", errLT)
	c.emitErrContentClone(&b, "%peop", "%peops")
	b.WriteString("  %penm = ptrtoint i8* %pem to i64\n")
	fmt.Fprintf(&b, "  %%pdp = getelementptr inbounds i8, i8* %%pdb, i64 %d\n", optionPayloadOffset)
	b.WriteString("  %pdpw = bitcast i8* %pdp to i64*\n")
	b.WriteString("  store i64 %penm, i64* %pdpw\n")
	b.WriteString("  br label %pdone\n")
	b.WriteString("pdone:\n")
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
	return "@" + fn
}

// emitOptionPayloadContentClone appends the "give the ok payload its own heap"
// instructions, given `%op`, a `<payloadLT>*` pointing at the payload — which
// for this helper is always the INLINE payload slot, since the bitwise option
// copy already ran.
//
// It is emitOptionPayloadContentFree read backwards, and must stay that way:
// same cases, same order, same conditions. The `%cv` / `%cc` register names are
// distinct from the free side's on purpose, so a diff between the pair reads as
// a diff.
func (c *codegen) emitOptionPayloadContentClone(b *strings.Builder, elemRaw, payloadLT, key, srcOpt string) {
	lay := c.optLayoutOfPayload(payloadLT)
	enumT := c.taggedEnumTypeByLLVM(payloadLT)
	switch {
	case payloadLT == "%str-long":
		b.WriteString("  %cv = load %str-long, %str-long* %op\n")
		b.WriteString("  %cc = call %str-long @str_clone(%str-long %cv)\n")
		b.WriteString("  store %str-long %cc, %str-long* %op\n")
	case payloadLT == "%vec":
		// The backing store is what the drop frees, so it is what must be
		// duplicated — element by element, because an owned element (%str-long
		// or a nested %vec) would otherwise still be shared.
		//
		// vecDeepClone is specialised on the ELEMENT type, NOT the slice's —
		// see sliceElemTypeOfRaw for what passing the slice type does instead.
		elemType := c.sliceElemTypeOfRaw(elemRaw)
		fn := ""
		if elemType != NoType {
			fn = c.vecDeepClone(elemType, 0)
		}
		if fn == "" {
			// Cannot deep-clone the elements. Emitting the bitwise copy would
			// leave the buffer shared while BOTH options free it, so this is a
			// hard failure rather than a silent double free. Unreachable for a
			// well-formed `?[]T`: vecDeepClone only declines an unresolvable
			// element type, which the option's own interning has already
			// resolved.
			c.diag(nil, codegenTraceID, "cannot deep-clone the elements of %s for an option copy", elemRaw)
			return
		}
		// The vec clone helper reads the (already bitwise-copied) payload through
		// %op, exactly like the %str-long case above and the free side below.
		// Without this load, LLVM sees `%cv` undefined in the emitted clone call.
		b.WriteString("  %cv = load %vec, %vec* %op\n")
		b.WriteString(fmt.Sprintf("  %%cc = call %%vec %s(%%vec %%cv)\n", fn))
		b.WriteString("  store %vec %cc, %vec* %op\n")
	case enumT != nil && c.mod.enumPayloadCloneable(enumT):
		c.emitEnumCloneHelper(c.taggedEnumByLLVM(payloadLT), payloadLT)
		fmt.Fprintf(b, "  %%esb = bitcast %s* %s to i8*\n", lay.LLVM, srcOpt)
		fmt.Fprintf(b, "  %%esp = getelementptr inbounds i8, i8* %%esb, i64 %d\n", optionPayloadOffset)
		fmt.Fprintf(b, "  %%eop = bitcast i8* %%esp to %s*\n", payloadLT)
		fmt.Fprintf(b, "  call void @%s(%s* %%op, %s* %%eop)\n", enumCloneName(payloadLT), payloadLT, payloadLT)
	case key != "" && (c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)):
		// INLINE struct payload that owns heap — `?json` (pointee to a pool),
		// `?person` (owned `str` leaf). The bitwise option copy at the top of
		// emitOptionCloneHelper carried the source's payload BYTES across, so
		// `%op` currently holds the SOURCE's pointers and descriptors; replace
		// them with fresh copies.
		//
		// It needs the SOURCE payload address as well as the destination's, and
		// that is why this function takes srcOpt: the destination payload comes
		// from `%sp` (already `%op`), but the source's lives in a DIFFERENT
		// option slot, and emitStructCloneHelper must read one while writing the
		// other (see its doc — passing `%op` twice would zero the copy).
		c.emitStructCloneHelper(payloadLT, key)
		fmt.Fprintf(b, "  %%sb2 = bitcast %s* %s to i8*\n", lay.LLVM, srcOpt)
		fmt.Fprintf(b, "  %%sps = getelementptr inbounds i8, i8* %%sb2, i64 %d\n", optionPayloadOffset)
		b.WriteString(fmt.Sprintf("  %%ops = bitcast i8* %%sps to %s*\n", payloadLT))
		b.WriteString(fmt.Sprintf("  call void @%s(%s* %%op, %s* %%ops)\n", structCloneName(payloadLT), payloadLT, payloadLT))
	default:
		// Nothing to duplicate. Reaching this for an owning payload would be a
		// silent double free, so the caller's predicate (Module.
		// optionCopyOwnsPayload) claims ONLY the three shapes above; it is not a
		// type taxonomy, it is this switch's guard. Both it and this switch now
		// ask Module.inlineStructPayloadOwnsHeap for the struct case, so the
		// analysis and the emitter cannot disagree about which payloads own heap.
		_ = key
	}
}

// emitBorrow lowers OpBorrow: take the ADDRESS of a value's storage and store
// that pointer into the destination — no ownership transfer, no copy.
//
// This is the primitive behind a VIEW (`&T`). A view is `T*` at the LLVM level,
// so `&json` is `%json*`. Every MIR value lives in a slot (`%vN.s`, or the
// caller's pointer `%pN` for an aliased by-ref parameter), and that slot name IS
// the address of the value's storage — so borrowing is a single store of the
// slot pointer, with no load of the value itself.
//
//	&self  ->  store %json* %p0,        %json** %dst.s
//	&local ->  store %json* %v3.s,      %json** %dst.s
func (c *codegen) emitBorrow(inst *Inst) error {
	if len(inst.Args) < 1 || inst.Args[0] <= NoVal {
		return c.failAbort(inst, codegenTraceID, "borrow: missing source in func %d", c.cf)
	}
	src := inst.Args[0]
	srcSlot := c.valSlot[src]
	if srcSlot == "" {
		return c.failAbort(inst, codegenTraceID, "borrow: source %d has no slot in func %d", src, c.cf)
	}
	srcLT, _ := c.ptype(src)
	if srcLT == "" {
		srcLT = "i64"
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "borrow: destination %d has no slot in func %d", inst.Dst, c.cf)
	}
	ptrLT := srcLT + "*"
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", ptrLT, srcSlot, ptrLT, dstSlot)
	return nil
}

func (c *codegen) emitMove(inst *Inst) error {
	// OpMove has two shapes:
	//   b.Emit(OpMove, typ, [src])  -> Dst is a NEW value; src moves into it.
	//   EmitMoveInto(dst, src)      -> Dst is NoVal, Args=[src, dst]; src moves
	//                                  into the EXISTING dst slot (no new value).
	dstVal := moveDst(inst)
	if dstVal == NoVal {
		return c.failAbort(inst, codegenTraceID, "move with no destination in func %d", c.cf)
	}
	dstT, _ := c.ptype(dstVal)
	if dstT == "void" {
		// Moving into a void binding is a no-op (the value carries nothing).
		return nil
	}
	dstSlot := c.valSlot[dstVal]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "move destination has no slot in func %d", c.cf)
	}
	srcSlot := c.valSlot[inst.Args[0]]
	if srcSlot == "" {
		// A void source carries no data (e.g. a match/cond exprSink seed const
		// the lowerer emitted as void because valueTypeOf(exprSink) resolved to
		// void). ptype() collapses void to the "i64" fallback spelling, so detect
		// void via the nolang type table. The destination keeps its own
		// zero-initialised slot (nil option / empty struct / 0), so skipping the
		// move is sound and avoids a crash on the missing source slot.
		if sv := c.mod.Value(inst.Args[0]); sv != nil {
			if sty := c.mod.Type(sv.Type); sty != nil && sty.Kind == KindVoid {
				return nil
			}
		}
		return c.failAbort(inst, codegenTraceID, "move source has no slot in func %d", c.cf)
	}
	srcT, _ := c.ptype(inst.Args[0])
	// A void source carries no data (e.g. a match/cond exprSink seed const the
	// lowerer emitted as void because valueTypeOf(exprSink) resolved to void).
	// ptype() collapses void to the "i64" fallback spelling, so detect void via
	// the nolang type table directly. The destination keeps its own
	// zero-initialised slot (a nil option / empty struct / 0), so skipping the
	// move is sound and avoids a crash on the missing source slot.
	if sv := c.mod.Value(inst.Args[0]); sv != nil {
		if sty := c.mod.Type(sv.Type); sty != nil && sty.Kind == KindVoid {
			return nil
		}
	}
	// Explicit alias marker: emitClone is the deep-copy half of OpMove. In the
	// normal pipeline insertDrops has already rewritten the instruction, but
	// emitMove is also called directly (option peels, hand-built tests), so read
	// the SAME fact here rather than re-deriving it from type shapes. Option
	// SOURCES keep their own peel path in emitMove/emitClone; routing them here
	// would recurse.
	if inst.Transfer == TransferAlias && c.cf != NoFunc {
		if f := c.mod.Func(c.cf); f != nil && c.mod.aliasMoveSharesHeap(f, inst) {
			return c.emitClone(inst)
		}
	}
	// Ownership-correctness guard: moving a BORROWED input parameter into an owned
	// heap slot must CLONE the heap, never bitwise-copy the {len,cap,data} triple.
	// A bitwise copy shares the data pointer; the caller still owns the parameter
	// (Nolang passes owned arguments by reference and drops them at the caller's
	// scope), so BOTH the caller's parameter and the move destination would free
	// the same buffer -> double-free. The classic repro is `fn foo(a str) str = a`
	// (move2 / test-it-probe / test-call-heavy ...): foo returns its input param,
	// the caller stores the result into a fresh local AND still owns the argument,
	// then drops both. The callee does NOT own the parameter's heap, so it cannot
	// transfer ownership; it must hand the destination an independent copy.
	// %str-long clones via @str_clone; %vec / heap-option have no clone helper yet,
	// so we reject (clean fallback to the proven legacy path) rather than emit a
	// binary that would double-free at runtime.
	// `srcT != "%txt"` is load-bearing: a %txt owns NO heap, so this clone path
	// must not claim it. It used to fire for `f = (v txt) (out str) { out = v }`,
	// handing a %txt to `call %str-long @str_clone(%str-long %v)` — a mismatched
	// argument opt-verify rejects. txt -> str is handled further down by
	// strValueFromTxt, which already produces an independent (malloc'd) buffer,
	// so skipping the clone costs nothing.
	//
	// 🔴 2026-11-16: STRUCT WITH OWNED FIELDS was missing from this guard.
	// A borrowed struct parameter (e.g. `bpctx { r str }` passed by value to
	// drv.bp-walk) re-bound into the result/out-param (`r = ctx`) was copied
	// bitwise: the owned `str` field's {len,cap,data} triple was shared with
	// the caller's buffer. The callee's scope-exit drop of `r` then freed the
	// caller's buffer -> SIGTRAP double-free (cov-measure.no crashed at
	// drv_bp_walk). This is the struct counterpart of the %str-long / %vec
	// cases below: the callee does NOT own a parameter's heap. Deep-copy the
	// owned fields into the destination, reusing the very same clone emitters
	// emitClone uses for `b = a`. clone{,Ptr,Leaf}StructKey only match struct
	// values that actually own heap, so scalars / str / vec fall through to
	// their existing paths unchanged.
	//
	// 🔴 2026-11-17: OPTIONS MUST NOT ENTER THIS BRANCH. clone{,Ptr,Leaf}StructKey
	// inspect BOTH the destination and the source and return true when EITHER is
	// an owned struct — but an option's payload slot is a %option_<key>
	// { i8 tag, [K x i64] }, NOT the payload struct itself. When a borrowed
	// parameter move had an option on either side, this branch memcpy'd the
	// option's {tag,data} header as if it were the struct (source pointer came
	// back as the box header, e.g. `0x6e6f6c616e670001` = "nolang\x00\x01"),
	// producing SIGSEGV/SIGBUS in every option-heavy test (json/sse/client/
	// http/server/unix) — reproduced under ASAN as a memcpy SEGV in the
	// clone path. emitClone's main path already excludes options here (see the
	// OPTION SOURCE/DESTINATION comments near its own clone calls); fall
	// through to the option-aware wrap/peel paths below instead.
	if c.curFn != nil && isFuncParam(c.curFn, inst.Args[0]) &&
		!isOptionType(srcT) && !isOptionType(dstT) {
		if key, ok := c.clonePtrStructKey(inst); ok {
			return c.emitPtrStructClone(inst, key)
		}
		if key, ok := c.cloneLeafStructKey(inst); ok {
			return c.emitLeafStructClone(inst, key)
		}
	}
	if c.curFn != nil && isFuncParam(c.curFn, inst.Args[0]) && srcT != "%txt" && !isOptionType(srcT) &&
		(dstT == "%str-long" || (dstT == "%vec" && srcT == "%vec")) {
		if dstT == "%str-long" {
			_, sv := c.loadVal(inst.Args[0])
			tmp := fmt.Sprintf("%%cl%d", inst.ID)
			fmt.Fprintf(c.sb, "  %s = call %s @str_clone(%s %s)\n", tmp, dstT, dstT, sv)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, tmp, dstT, dstSlot)
			return nil
		}
		// dstT == "%vec": the callee does NOT own the borrowed parameter's
		// backing store (the caller passes owned args by reference and drops
		// them at its own scope), so a bitwise {len,cap,data} copy would alias
		// the caller's buffer and double-free. Hand the destination an
		// independent deep copy via vecDeepClone — the same clone the
		// non-parameter %vec move branch below uses. Only when the element type
		// cannot be resolved do we keep the old hard failure (never emit an
		// aliasing copy). Fixes tests/uninit-output.no (`?[]i64` output params).
		elemType := NoType
		if t := c.mod.Type(inst.Type); t != nil && t.Kind == KindSlice && t.Elem != NoType {
			elemType = t.Elem
		}
		if elemType == NoType {
			if t := c.mod.Type(c.localTypeOf(inst.Args[0])); t != nil && t.Kind == KindSlice && t.Elem != NoType {
				elemType = t.Elem
			}
		}
		if elemType != NoType {
			if fn := c.vecDeepClone(elemType, 0); fn != "" {
				_, sv := c.loadVal(inst.Args[0])
				tmp := fmt.Sprintf("%%cl%d", inst.ID)
				fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", tmp, fn, sv)
				fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", tmp, dstSlot)
				return nil
			}
		}
		return c.failAbort(inst, codegenTraceID, "moving a borrowed %s parameter transfers ownership the callee does not hold (double-free risk); unsupported in MIR backend", dstT)
	}
	// char -> str implicit conversion: `a str = s[0]`. The source is a char
	// (i32) CODE POINT and the destination is a %str-long, so a bit-copy would
	// write the code point's value into the {len, cap, data} header and hand
	// back a garbage string. Encode instead (@str_from_cp uses UTF-8 and takes
	// the code point zero-extended to i64 at the call boundary; a byte/u8/i8
	// source keeps its single already-encoded byte). Without this branch the
	// move emitted `store %str-long %lv, %str-long* %dst` with an integer
	// operand and opt-verify rejected the module.
	if dstT == "%str-long" && isIntType(srcT) {
		switch c.rawTypeOfValue(inst.Args[0]) {
		case "char", "byte", "u8", "i8":
			_, sv := c.loadVal(inst.Args[0])
			conv := c.strFromScalar(inst.Args[0], sv, srcT)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, conv, dstT, dstSlot)
			return nil
		}
	}
	// Option-aware move. nolang `x ?t = y` wraps y into some(y) and `x = opt`
	// peels the payload back out. Both directions go through the per-payload
	// `%option_<key> = { i8 tag, [K x i64] slot }`: a plain
	// `store %option_<key> %loaded, ...* dst` on the WRAP side would write y's
	// bytes into the tag field and turn some(v) into nil (and, worse, copy a
	// payload that no longer fits the slot).
	if isOptionType(dstT) && !isOptionType(srcT) {
		payloadLT := c.optPayloadLTOf(dstVal)
		src := inst.Args[0]
		_, sv := c.loadVal(src)
		// `out ?[]i64 = [10, 20, 30]`: the literal's bytes are the ELEMENTS, so
		// it must become a real slice before it can be a %vec payload.
		if payloadLT == "%vec" && strings.HasPrefix(srcT, "[") {
			arrSlot := c.valSlot[src]
			if arrSlot == "" {
				c.loadSeq++
				arrSlot = fmt.Sprintf("%%mva.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = alloca %s\n", arrSlot, srcT)
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", srcT, sv, srcT, arrSlot)
			}
			sv = c.vecFromArraySink(srcT, arrSlot, c.arrayElemTypeID(src))
			srcT = "%vec"
		}
		// Type-pun (`x ?i64 = msg`): store the source's raw bytes. This is the
		// err-message path and it is exactly what makes `err('msg')` survive in
		// a narrow option — the old code str_clone'd and stored only the heap
		// pointer, so len/cap were lost and the clone leaked.
		if srcT != "" && srcT != payloadLT {
			c.optStoreRawBytes(dstSlot, payloadLT, 0, srcT, src, sv)
			return nil
		}
		if sv == "" {
			c.optStoreTag(dstSlot, payloadLT, 0)
			return nil
		}
		if c.optionPayloadInline(payloadLT) {
			// Plain move into an inline slot: the option TAKES OVER whatever the
			// source owned (the source is exempt from drop), so no clone — a
			// clone here would leak the source's buffers once the source is
			// never freed. The copy sites are different: emitOptionWrap /
			// emitClone must deep-copy (optCloneInlinePayloadInto), because
			// there both sides stay live and both are dropped.
			c.optStoreTag(dstSlot, payloadLT, 0)
			c.optStoreInlinePayload(dstSlot, payloadLT, payloadLT, sv)
			return nil
		}
		srcAddr := c.addrOfValue(src, srcT, sv)
		if srcAddr == "" {
			c.optStoreTag(dstSlot, payloadLT, 0)
			return nil
		}
		c.optStoreBoxedPayload(dstSlot, payloadLT, 0, payloadLT, srcAddr)
		return nil
	}
	if !isOptionType(dstT) && isOptionType(srcT) {
		// Lowering now records peels as TransferPeel. An Alias marker here is
		// contradictory: the peel already clones its payload, so insertDrops
		// must not also try to deep-copy the option container. Auto is kept for
		// hand-built MIR in tests, where the shape is the only available fact.
		if inst.Transfer == TransferAlias {
			return c.failAbort(inst, codegenTraceID, "option peel carries TransferAlias; expected TransferPeel or TransferAuto")
		}
		payloadLT := c.optPayloadLTOf(inst.Args[0])
		optSlot := c.optSlotOfValue(inst.Args[0])
		if optSlot == "" || dstSlot == "" {
			return c.failAbort(inst, codegenTraceID, "option peel has no slot in func %d", c.cf)
		}
		// Owned-string payload: extracting the payload copies the
		// {len,cap,data} triple by value, so the destination would SHARE the
		// option's heap buffer. nolang `x = opt` does NOT transfer ownership
		// (the option may be unwrapped again later — str.replace-n unwraps the
		// same `?str` twice), so both would drop the SAME buffer -> double
		// free. Clone so the destination owns an independent buffer; the option
		// keeps its own and frees it exactly once on its own drop.
		if payloadLT == "%str-long" && dstT == "%str-long" {
			addr := c.optPayloadTypedAddr(optSlot, payloadLT, "%str-long")
			c.loadSeq++
			u1 := fmt.Sprintf("%%mvu.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = load %%str-long, %%str-long* %s\n", u1, addr)
			c.loadSeq++
			cl := fmt.Sprintf("%%mvucl.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = call %%str-long @str_clone(%%str-long %s)\n", cl, u1)
			fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", cl, dstSlot)
			return nil
		}
		// Owned-slice payload: exactly the same hazard as the `?str` case
		// above, one level down. A %vec is a 24-byte header {len,cap,data}, so
		// a bitwise peel hands the destination a data pointer into the
		// ORIGINAL backing store. The destination is owned, so its drop frees
		// that store while the container the option came from (a map entry, a
		// struct field) still points into it — and freeing it a second time is
		// a `trace/BPT trap`.
		//
		//   m1 [str][]str ; m1.put('items', list1)
		//   v = m1.get('items')      ; ?[]str
		//   v: { ok -> { v.push('z') } }   ; or even just `v.len()`
		//
		// `?str` dodges this with @str_clone; `?[]T` had no equivalent because
		// a %vec is type-erased and the element width is only recoverable from
		// the MIR type. vecDeepClone is specialised on exactly that.
		if payloadLT == "%vec" && dstT == "%vec" {
			// The clone decision is an instruction fact recorded by lowering;
			// analysis reads the same field, so the two sides cannot disagree
			// about whether this destination owns a private buffer.
			if elem := c.mod.optionPeelCloneElem(c.mod.Func(c.cf), inst); elem != NoType {
				if fn := c.vecDeepClone(elem, 0); fn != "" {
					addr := c.optPayloadTypedAddr(optSlot, payloadLT, "%vec")
					c.loadSeq++
					u1 := fmt.Sprintf("%%mvv.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = load %%vec, %%vec* %s\n", u1, addr)
					c.loadSeq++
					cl := fmt.Sprintf("%%mvvc.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", cl, fn, u1)
					fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", cl, dstSlot)
					return nil
				}
			}
		}
		// `err` arm: `it` is the err-variant payload but the option's declared
		// payload is the OK payload's type, so the read has to name the err
		// payload's own LLVM type. Historically that was a %str-long message
		// stored as raw bytes in the 24-byte slot (always in bounds — that
		// width is the invariant the layout was built on); it is std's
		// structured err.err now, which is boxed, so the read goes through
		// optPayloadAddrAs' `tag == 2` box branch.
		errLT := c.errPayloadLT()
		if dstT == "%str-long" || dstT == payloadLT || (errLT != "" && dstT == errLT) {
			if c.optReadPayloadInto(optSlot, payloadLT, dstT, dstSlot) {
				// The read above is a BY-VALUE bit copy, so the destination
				// SHARES whatever heap the option holds — and a peel does not
				// consume the option (it is not exempt from dropping; see
				// isOptionPeelMove), so both would free the same buffer. Give
				// the copy its own memory.
				switch {
				case errLT != "" && dstT == errLT && dstT != payloadLT:
					// STRUCTURED-ERR peel: the bytes just copied out of the
					// option's err box share the box's message / file buffers,
					// and the option still owns that box. Clone in place —
					// emitStructCloneHelper reads each owned leaf before it
					// writes it, so passing the same address as both sides is
					// the same trick emitLeafFieldsClone uses for an inline
					// struct payload.
					c.loadSeq++
					ep := fmt.Sprintf("%%mvep.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to %s*\n", ep, dstT, dstSlot, dstT)
					c.emitErrContentClone(c.sb, ep, ep)
				case dstT == payloadLT:
					// STRUCT payload copied by value, so the destination now
					// shares the option's owned leaves / pointees: the struct
					// counterpart of the @str_clone and vecDeepClone branches
					// above.
					c.cloneOptionPayloadInto(optSlot, payloadLT, dstSlot)
				case dstT == "%str-long":
					// ERR-MESSAGE peel: the option's declared payload is the OK
					// type (e.g. `?json`), but the slot holds the err message, a
					// %str-long. Exactly the `?str` hazard one branch up, and it
					// needs the same cure: without this clone the option and the
					// peeled `it` share ONE buffer, so `drop it` frees it and the
					// option's own drop frees it again -> trace/BPT trap. Seen on
					// `json.parse('')` + a match with an `err` arm; the same shape
					// makes every std call that returns `err(...)` fatal once
					// options own their payload.
					c.loadSeq++
					u1 := fmt.Sprintf("%%mve.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = load %%str-long, %%str-long* %s\n", u1, dstSlot)
					c.loadSeq++
					cl := fmt.Sprintf("%%mvec.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_clone(%%str-long %s)\n", cl, u1)
					fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", cl, dstSlot)
				}
				return nil
			}
		}
		// Mismatched scalar widths: load the declared payload and coerce
		// (`?byte` yields an i64 payload that must be truncated to i8 — storing
		// the raw payload is rejected by opt and killed the whole `str[i]` ->
		// `?byte` family).
		addr := c.optPayloadTypedAddr(optSlot, payloadLT, payloadLT)
		c.loadSeq++
		u1 := fmt.Sprintf("%%mvu.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", u1, payloadLT, payloadLT, addr)
		if cv := c.coerce(payloadLT, u1, dstT); cv != "" {
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, cv, dstT, dstSlot)
			return nil
		}
		// Structurally incompatible payload/destination (a type-punned
		// option): store through a bitcast pointer. Only the tag is ever read
		// at runtime.
		c.loadSeq++
		bc := fmt.Sprintf("%%mvub.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to %s*\n", bc, dstT, dstSlot, payloadLT)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", payloadLT, u1, payloadLT, bc)
		return nil
	}
	// An option→option assignment is deliberately NOT handled here. Under
	// OpMove it is a genuine bitwise TRANSFER of the 32 bytes: the destination
	// shares the source's box and becomes its owner (insertDrops exempts the
	// source, so the destination's drop is the single free site — see
	// optionCopySharesHeap). The DEEP copy lives in emitClone, which
	// insertDrops selects exactly when the source is still live. Re-boxing
	// here instead would deep-copy in both cases and orphan the source's box
	// whenever the copy was really a transfer.
	// Fixed-array source into a slice (%vec) destination: `a = x` where x is a
	// locally-materialized array literal. A plain `load %vec, [N x T]* src` would
	// reinterpret the array's first three elements as {len,cap,data} (len=first
	// element) — e.g. get-pair's `x=[1,2,3]; a=x` read len=1. Build a real slice
	// view instead. Mirrors the call-site / emitSetField array->vec coercion.
	if dstT == "%vec" && strings.HasPrefix(srcT, "[") {
		v := c.vecFromArraySink(srcT, srcSlot, c.arrayElemTypeID(inst.Args[0]))
		fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", v, dstSlot)
		return nil
	}
	// %txt <-> %str-long move. The tail of this function types the copy by the
	// DESTINATION (`load %T, %T* srcSlot`), which is harmless while both sides
	// share a layout but reads out of bounds the moment one side is a %txt:
	//   - str -> txt: `load %txt, %txt* <16-byte str slot>` reads 256 bytes off
	//     the stack and bit-copies them, so the txt's i8 len byte keeps its STALE
	//     value while the buffer holds a {len,cap,data} triple -> the value
	//     prints empty and reports the previous length.
	//   - txt -> str: `load %str-long, %str-long* <256-byte txt slot>` makes
	//     len/cap out of TEXT bytes and "data" out of the rest, so the result is
	//     garbage and dropping it frees a wild pointer -> `trace/BPT trap`.
	// The two layouts have no coerce() between them, so each direction has to
	// materialize the other one explicitly.
	if dstT == "%txt" && srcT == "%str-long" {
		_, sv := c.loadVal(inst.Args[0])
		conv := c.txtValueFromStr(sv)
		fmt.Fprintf(c.sb, "  store %%txt %s, %%txt* %s\n", conv, dstSlot)
		return nil
	}
	if dstT == "%str-long" && srcT == "%txt" {
		conv := c.strValueFromTxt(srcSlot)
		fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", conv, dstSlot)
		return nil
	}
	// Integer move into a 128-BIT slot from a narrower source. `r i128 = a` (an
	// i64 `a`), or a 128-bit destination receiving a value the lowerer left at
	// its default i64 width (`r = 0` in i128.sqrt's `n < 0` arm, because the
	// re-assignment's hint comes from the checker's inferred RHS type rather
	// than the target's declared type), must CONVERT the value. The generic tail
	// below loads by the DESTINATION type, so it emitted
	// `load i128, i128* <8-byte i64 slot>`: a 16-byte read whose upper half is
	// whatever the stack happened to hold next. That is the whole `-O0` defect —
	// `i128.MIN.sqrt` returned stack garbage (masked at -O2, which folds the
	// alloca away and happens to leave zeros), and `0 - d` printed
	// 18446744073709551609 instead of -7.
	//
	// Gated on a 128-bit destination on purpose. MIR flattens every narrower
	// integer to i64, so i64 -> i64 is already width-correct, and every other
	// narrower pair is pre-existing behaviour this change must not disturb:
	// only the 128-bit lane is wide enough for the destination's `load` to read
	// past the source's own slot. coerceInt picks truncation vs extension, so
	// the value is converted instead of type-punned.
	if dstT == "i128" && srcT != dstT && srcT != "" {
		if _, sok := intWidth(srcT); sok {
			_, sv := c.loadVal(inst.Args[0])
			if cv := c.coerce(srcT, sv, dstT); cv != "" && cv != sv {
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, cv, dstT, dstSlot)
				return nil
			}
		}
	}
	// 窄來源槽（byte/u8/i8）：上面的 i128 分支只擋住「目標比來源寬到 128 位」，
	// 但同一類讀越界在「來源是 1 位元組槽、目標拉平為 i64」時一樣發生——通用尾聲
	// 按 dstT 發 `load i64, i64* <i8 slot>`，opaque pointer 下 LLVM 不報錯，靜默
	// 讀走相鄰棧 7 位元組。option 寫入 ok 臂 `it = T[b]` 的 b 即由此帶高位垃圾，
	// crypto/aes 的 SBOX 查表越界 SIGSEGV（2026-10-30 aes 回歸根因）。以槽寬 load
	// 再零/符號擴展到 dstT。
	if slt := c.valSlotLT[inst.Args[0]]; slt != "" && slt != dstT && isIntType(slt) && isIntType(dstT) {
		c.loadSeq++
		nr := fmt.Sprintf("%%mvn.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", nr, slt, slt, srcSlot)
		op := intSlotCastOp(slt, dstT, c.rawTypeOfValue(inst.Args[0]))
		c.loadSeq++
		tmp := fmt.Sprintf("%%mv%d", inst.ID)
		fmt.Fprintf(c.sb, "  %s = %s %s %s to %s\n", tmp, op, slt, nr, dstT)
		tmp = c.emitCharClamp(dstVal, tmp, dstT)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, tmp, dstT, dstSlot)
		return nil
	}
	// #83 SROA guard: for large aggregate types (user structs like %json_json
	// at ~22KB, or their containing option/struct types), a `load T, T* src`
	// + `store T, T* dst` pair exposes the entire struct's internal layout to
	// LLVM's SROA pass, which tries to scalarize every field — 22KB of nested
	// arrays explodes into tens of thousands of SSA values and stalls opt
	// for 25+ seconds. Using `llvm.memcpy` instead hides the struct internals
	// from SROA (memcpy of an opaque byte blob is not scalarizable), reducing
	// compile time from 43s to under 1s for the json test case.
	if c.shouldUseMemcpy(dstT) {
		sz := c.typeSizeOperand(dstT)
		c.emitMemcpy(dstSlot, srcSlot, sz)
		return nil
	}
	// Free the OLD owned buffer the destination slot currently holds BEFORE
	// overwriting it. insertDrops exempts RESULT PARAMETERS from dropping (its
	// wouldDrop predicate requires !isParam), so a reassignment of a result
	// parameter leaks the previous value each time it is overwritten — e.g.
	// `out = out - tmp` inside a loop (tests/mem-safety/loop-temp-leak.no)
	// leaked N-1 buffers. The previous value is not a distinct SSA value that
	// liveness/drop can track (MIR reuses value ids across loop iterations),
	// so the only correct place to free it is here, at the store site, where
	// the slot still names the live buffer. emitDrop is null/empty-safe
	// (@str_free / @vec_free no-op on an empty container), and freeing the
	// slot's current contents (≠ the value being stored) cannot clash with
	// insertDrops' own drops — those target independent values (e.g. the
	// per-iteration `tmp`), never this slot's prior binding.
	// Plain locals are deliberately NOT handled here: insertDrops drops their
	// old value independently, so freeing here would double-free. The result
	// param gate is exactly the set insertDrops leaves un-dropped.
	if c.curFn != nil && srcSlot != dstSlot {
		isRP := false
		for _, rp := range c.curFn.ResultParams {
			if rp == dstVal {
				isRP = true
				break
			}
		}
		if isRP && c.mod.dropOwnsHeap(c.curFn, dstVal) {
			if err := c.emitDrop(&Inst{Op: OpDrop, Args: []ValueID{dstVal}}); err != nil {
				return err
			}
		}
	}
	// Float width change on move: `a f32 = <f64 expr>` (or the reverse). The
	// generic tail below loads by dstT, which reads an `a f32` slot as `float`
	// even when the source slot holds a `double` — reinterpreting the IEEE bits
	// and printing garbage. Load by the SOURCE slot's real width and convert
	// with fpext/fptrunc, mirroring the i8 branch above.
	if slt := c.valSlotLT[inst.Args[0]]; slt != "" && slt != dstT && isFloatLLVM(slt) && isFloatLLVM(dstT) {
		c.loadSeq++
		nr := fmt.Sprintf("%%mvn.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", nr, slt, slt, srcSlot)
		tmp := fmt.Sprintf("%%mv%d", inst.ID)
		op := "fpext"
		if dstT == "float" {
			op = "fptrunc"
		}
		fmt.Fprintf(c.sb, "  %s = %s %s %s to %s\n", tmp, op, slt, nr, dstT)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, tmp, dstT, dstSlot)
		c.setAlias(dstVal, c.aliasOf(inst.Args[0]))
		return nil
	}
	// Use a unique temp name (%mv<instID>) because Dst is an existing variable
	// slot already defined by its original binding, so reusing %c<Dst> would
	// collide.
	tmp := fmt.Sprintf("%%mv%d", inst.ID)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", tmp, dstT, dstT, srcSlot)
	tmp = c.emitCharClamp(dstVal, tmp, dstT)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, tmp, dstT, dstSlot)
	// R19 hardening: a COPY-path slice result carries an alias to the SOURCE
	// buffer in the per-function alias array (the fresh malloc copy is a
	// transient). A move transfers that alias to the destination slot; without
	// it, a later OutDataArg call (read(fd, t, n)) falls back to the copy's data
	// pointer and silently drops the C write. Both shapes reach here: `t = s`
	// (fresh dst ValueID) and `s = b[i..]` into a predeclared slot (MoveInto).
	// A move from a value WITHOUT an alias clears any stale alias on the
	// destination slot, since MIR slots are reused (non-SSA).
	c.setAlias(dstVal, c.aliasOf(inst.Args[0]))
	return nil
}

// clonePtrStructKey returns the struct key of an OpClone/OpMove payload that is
// a struct owning separately-allocated pointees. A bitwise copy of such a value
// would leave the source and destination SHARING those pointees.
//
// The destination's type wins when it has one (emitMove types the copy by the
// destination), falling back to the source.
func (c *codegen) clonePtrStructKey(inst *Inst) (string, bool) {
	// NOT gated on FieldPtrLayout: `#{inline=false}` makes a field a pointer in
	// the default state too, and the struct key test below asks FieldIsPointer,
	// not the switch. Gating here would skip the deep copy for exactly that
	// struct.
	if len(inst.Args) == 0 {
		return "", false
	}
	dstVal := moveDst(inst)
	for _, v := range []ValueID{dstVal, inst.Args[0]} {
		if v <= NoVal {
			continue
		}
		t := c.mod.Type(c.localTypeOf(v))
		if t == nil || t.Kind != KindStruct {
			continue
		}
		if key := c.mod.StructKeyOf(t.Raw); key != "" && c.mod.StructHasPtrFields(key) {
			return key, true
		}
	}
	return "", false
}

// emitPtrStructClone lowers a deep copy of a struct with pointer fields:
// a bitwise copy of the struct, then a fresh pointee for every pointer field
// (recursively), so the destination shares no heap with the source.
//
// This is the CLONE half of the plan's clone-vs-move decision; the MOVE half is
// the unchanged bitwise copy in emitMove, chosen by the analysis when the source
// is provably dead afterwards.
func (c *codegen) emitPtrStructClone(inst *Inst, key string) error {
	dstVal := moveDst(inst)
	dstSlot := c.valSlot[dstVal]
	srcSlot := c.valSlot[inst.Args[0]]
	if dstSlot == "" || srcSlot == "" {
		return c.failAbort(inst, codegenTraceID, "clone: missing slot in func %d", c.cf)
	}
	structLT := "%" + sanitize(key)
	if t := c.mod.Type(c.localTypeOf(dstVal)); t != nil {
		if lt := c.llvmTypeOf(t); lt != "" {
			structLT = lt
		}
	}
	// 1. Bitwise copy: scalars, inline members, and the pointer VALUES.
	c.emitMemcpy(dstSlot, srcSlot, c.typeSizeOperand(structLT))
	// 2. Give every pointer field its own pointee, recursively.
	c.emitPtrFieldsClone(dstSlot, srcSlot, structLT, key, map[string]bool{})
	// 3. Give every inline owned `str` leaf its own buffer too. A struct can
	//    have BOTH (pointees and leaves); without this the leaves stay shared.
	c.emitLeafFieldsClone(dstSlot, structLT, key)
	return nil
}

// cloneLeafStructKey returns the struct key of an OpClone payload that has no
// pointer fields but DOES carry inline owned `str` leaves — the case
// clonePtrStructKey rejects, and the common one (`person { name str }`).
func (c *codegen) cloneLeafStructKey(inst *Inst) (string, bool) {
	if len(inst.Args) == 0 {
		return "", false
	}
	dstVal := moveDst(inst)
	for _, v := range []ValueID{dstVal, inst.Args[0]} {
		if v <= NoVal {
			continue
		}
		t := c.mod.Type(c.localTypeOf(v))
		if t == nil || t.Kind != KindStruct {
			continue
		}
		if key := c.mod.StructKeyOf(t.Raw); key != "" && c.mod.StructHasOwnedLeafFields(key) {
			return key, true
		}
	}
	return "", false
}

// emitLeafStructClone lowers a deep copy of a struct with inline owned leaves:
// a bitwise copy followed by a type-dispatched clone for each leaf selected by
// StructOwnedLeafFieldIdxs (currently str everywhere, vec only for explicitly
// opted-in struct keys). Without it, `b = a` shares those field buffers and a
// later field write/drop can invalidate the other struct.
func (c *codegen) emitLeafStructClone(inst *Inst, key string) error {
	dstVal := moveDst(inst)
	dstSlot := c.valSlot[dstVal]
	srcSlot := c.valSlot[inst.Args[0]]
	if dstSlot == "" || srcSlot == "" {
		return c.failAbort(inst, codegenTraceID, "clone: missing slot in func %d", c.cf)
	}
	structLT := "%" + sanitize(key)
	if t := c.mod.Type(c.localTypeOf(dstVal)); t != nil {
		if lt := c.llvmTypeOf(t); lt != "" {
			structLT = lt
		}
	}
	c.emitMemcpy(dstSlot, srcSlot, c.typeSizeOperand(structLT))
	c.emitLeafFieldsClone(dstSlot, structLT, key)
	return nil
}

// emitLeafFieldsClone replaces each classified inline owned leaf of the struct
// at dstSlot with a fresh, type-appropriate clone. Discarding the descriptor that
// the preceding bitwise copy installed is NOT a leak: that buffer is the SOURCE's,
// and the source still owns and drops it.
func (c *codegen) emitLeafFieldsClone(dstSlot, structLT, key string) {
	c.emitLeafFieldsCloneR(dstSlot, structLT, key, 0)
}

// emitLeafFieldsCloneR is the recursive form. The recursion through inline
// nested structs is NOT optional: emitStructDropHelper frees those nested
// leaves too, so a clone that stopped at the top level would leave them shared
// while both copies are dropped — a double free. Drop and clone must walk the
// same shape.
//
// depth caps the walk. A by-value inline cycle is rejected by
// ValidateFieldTags, so the cap is belt-and-braces against a StructFields
// entry that resolves to itself.
func (c *codegen) emitLeafFieldsCloneR(dstSlot, structLT, key string, depth int) {
	if depth > 8 {
		return
	}
	fields := c.mod.StructFields[key]
	for _, i := range c.mod.StructOwnedLeafFieldIdxs(key) {
		ft := c.mod.Type(c.mod.internType(fields[i].TypeRaw))
		fLT := c.llvmTypeOf(ft)
		g := c.treg("lfc")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", g, structLT, structLT, dstSlot, i)
		v := c.treg("lfv")
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", v, fLT, fLT, g)
		// A %vec leaf on a WHOLE-AGGREGATE copy is RETAINED, not cloned: every
		// caller of this walk is a bitwise copy site (struct assignment
		// `d = c`, boxing a struct into an option, a container element store),
		// and bitwise copy semantics for these fields is documented SHARE —
		// bigint's `d = c; d.limbs[0] = 9; c.to-str() == '9'` contract
		// (test-std/src/bigint.no: 「賦值與 copy 不同：共用 limbs」) depends on
		// the mutation staying visible through the source. Deep-cloning here
		// broke exactly that (measured: bigint str-eq failed once the universal
		// borrow-read tier classified bigint's limbs field as an owned leaf).
		// The retain keeps the share AND makes the two drops safe: the deep
		// free helpers release the contents only at rc == 1, so the last owner
		// frees and the earlier ones just decrement — the pre-tier behaviour
		// of the same program was share + LEAK (no destructor at all).
		//
		// The FIELD-STORE path is deliberately NOT this walk: emitSetField goes
		// through emitOwnedLeafFieldStore, which deep-clones — matching the
		// owned-`str`-field store semantics.
		//
		// @vec_retain is a no-op on cap == 0 / null data (borrowed views), so a
		// struct carrying a view needs no guard here.
		if ft != nil && ft.Kind == KindSlice && fLT == "%vec" {
			fmt.Fprintf(c.sb, "  call void @vec_retain(%s %s)\n", fLT, v)
			continue
		}
		cl := c.treg("lfl")
		if call := c.ownedLeafCloneCall(cl, v, ft); call != "" {
			c.sb.WriteString(call)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fLT, cl, fLT, g)
		}
	}
	for i := range fields {
		if c.mod.FieldIsPointer(fields[i]) || !c.mod.IsStructType(fields[i].TypeRaw) {
			continue
		}
		subKey := c.mod.StructKeyOf(fields[i].TypeRaw)
		subLT := c.llvmTypeOf(c.mod.Type(c.mod.internType(fields[i].TypeRaw)))
		if subKey == "" || isBuiltinContainerLT(subLT) {
			continue
		}
		if !c.inlineSubOwnsLeavesOnly(subKey) {
			continue
		}
		g := c.treg("lfs")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", g, structLT, structLT, dstSlot, i)
		c.emitLeafFieldsCloneR(g, subLT, subKey, depth+1)
	}
}

// cloneStructElemLeaves deep-copies the inline owned `str` leaves of the struct
// element that was just stored BY VALUE at `eptr`.
//
// Container element writes (vec.push / vec.insert / v[i] = x) store the whole
// struct by value, so without this the element keeps sharing the source local's
// buffer. That sharing is invisible today only because nothing frees a struct's
// leaves at scope exit; the moment a drop does, the source local's drop pulls
// the buffer out from under the container (tests/diff-debug.no aborts with
// trace/BPT trap: `op = diff-op {}`; `op.line = ...`; `ops.push(op)` inside a
// loop, where `op` dies at the bottom of every iteration).
//
// Non-struct element types (scalars, %str-long, %vec) are left to their own
// already-correct paths — structKeyOfLLVM returns "" for them and this is a
// no-op.
func (c *codegen) cloneStructElemLeaves(eptr, elemLL string) {
	if !strings.HasPrefix(elemLL, "%") {
		return
	}
	// Built-in container descriptors are NOT user structs, but they ARE in
	// StructFields and %vec's `data` field is registered as an owned `str`.
	// Letting the lookup below see them "deep clones" a vec element's data
	// pointer as if it were a string: `store %str-long` (16 bytes) into an
	// 8-byte field. Verified: tests/mem-safety/nested-container-clone.no
	// aborts with trace/BPT trap before printing its first line, because
	// `a.push(make-vec3(1,2,3))` on a `[][]i64` hits exactly this.
	if isBuiltinContainerLT(elemLL) {
		return
	}
	key := c.structKeyOfLLVM(elemLL)
	if key == "" || !c.mod.StructHasOwnedLeafFields(key) {
		return
	}
	c.emitLeafFieldsClone(eptr, elemLL, key)
}

// emitPtrFieldsClone replaces each pointer field of the struct at dstSlot with a
// fresh allocation holding a copy of the corresponding source pointee, and
// recurses into the copies so the two structs share nothing at any depth.
//
// `onPath` breaks recursion on a self-referential struct (a linked list or
// tree). Walking the chain IS the correct value semantics, but it is unbounded —
// and a CYCLE would never terminate. A cycle can only be built through a pointer
// field, which ValidateFieldTags cannot reject statically (it only catches
// by-value inline cycles), so the deeper levels are left SHARED and this is
// recorded as a known limitation rather than allowed to hang.
func (c *codegen) emitPtrFieldsClone(dstSlot, srcSlot, structLT, key string, onPath map[string]bool) {
	if onPath[key] {
		return
	}
	onPath[key] = true
	defer delete(onPath, key)
	fields := c.mod.StructFields[key]
	for _, i := range c.mod.StructPtrFieldIdxs(key) {
		pointeeLT := c.llvmTypeOf(c.mod.Type(c.mod.internType(fields[i].TypeRaw)))
		if pointeeLT == "" {
			continue
		}
		// The DESTINATION gets a FRESH allocation, never @__nolang_get_<T>.
		// The bitwise copy at the top of emitPtrStructClone already copied the
		// source's pointer into this field, so `get` would see it non-NULL and
		// hand back that very pointer — making the two structs share one pointee
		// and the "deep copy" a no-op (which is exactly what it did before this
		// was split out). Discarding the copied pointer is not a leak: it is the
		// SOURCE's pointer, and the source still owns it.
		df := c.treg("pcd")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", df, structLT, structLT, dstSlot, i)
		dp := c.emitAllocPointee(pointeeLT)
		fmt.Fprintf(c.sb, "  store %s* %s, %s** %s\n", pointeeLT, dp, pointeeLT, df)
		// The SOURCE goes through @__nolang_get_<T>: its pointee may be NULL (a
		// freshly declared struct), and a memcpy from NULL would fault.
		// Allocating into the source is a benign side effect — it makes the
		// source's own field valid, and the source still owns and drops it.
		sf := c.treg("pcs")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", sf, structLT, structLT, srcSlot, i)
		sp := c.ptrFieldAddr(pointeeLT, sf)
		c.emitMemcpy(dp, sp, c.typeSizeOperand(pointeeLT))
		if sub := c.mod.StructKeyOf(fields[i].TypeRaw); sub != "" {
			// The pointee's OWN inline leaves must be cloned too. The memcpy
			// above copied the {len,cap,data} triples, so without this the two
			// pointees share one buffer — and since emitStructDropHelper now
			// frees a pointee's leaves, both sides would free it: a double
			// free. This is the pointer-field mirror of the inline recursion
			// in emitLeafFieldsCloneR.
			if c.mod.StructHasOwnedLeafFields(sub) {
				c.emitLeafFieldsClone(dp, pointeeLT, sub)
			}
			if c.mod.StructHasPtrFields(sub) {
				c.emitPtrFieldsClone(dp, sp, pointeeLT, sub, onPath)
			}
		}
	}
}

// structDropName is the LLVM name of the recursive destructor for a struct type.
func structDropName(lt string) string {
	return "__nolang_drop_" + sanitize(strings.TrimPrefix(lt, "%"))
}

// structKeyOfLLVM resolves an LLVM struct type name (`%os_utsname`) back to the
// StructFields key (`os.utsname`). The sanitized form is tried first so a name
// that legitimately contains an underscore is not mangled into a dotted one.
func (c *codegen) structKeyOfLLVM(lt string) string {
	name := strings.TrimPrefix(lt, "%")
	if k := c.mod.StructKeyOf(name); k != "" {
		return k
	}
	if k := c.mod.StructKeyOf(unsanitize(name)); k != "" {
		return k
	}
	// Last resort: invert sanitize() using the real keys. unsanitize() only
	// re-inserts '.', so a key containing any OTHER separator is unreachable
	// through it — `my-thing` becomes `%my_thing`, and neither StructKeyOf
	// ("my_thing") nor StructKeyOf("my.thing") matches the key `my-thing`.
	//
	// This is not cosmetic: the caller (emitDrop) uses the result to decide
	// whether a struct owns pointees and therefore needs a recursive drop. A
	// failed lookup returned "" -> StructHasPtrFields("") is false -> the drop
	// was silently SKIPPED, leaking every pointee of any dashed-name struct.
	// Verified: `my-thing { p inner }` emitted no @__nolang_drop_my_thing at all,
	// while the identical undashed `mything` emitted one.
	return c.sanitizedStructKey(name)
}

// emitStructDropHelper emits the destructor for one struct type: it frees the
// pointee of every pointer field (recursing into it first) and frees exactly the
// inline leaves selected by StructOwnedLeafFieldIdxs. For each selected leaf the
// clone/read/write paths must have given every live value its own buffer; the
// clone and drop walkers share that classifier so an un-cloned alias is never
// freed here. Non-opted-in vector fields remain outside this destructor and keep
// their prior behavior until their ownership contract is established.
//
// Each pointer field is null-checked before being recursed into and freed: a
// freshly declared struct has NULL pointees, and `free` on NULL is legal but a
// recursive `load` through NULL is not.
func (c *codegen) emitStructDropHelper(lt, key string) {
	fn := structDropName(lt)
	if c.extraFuncs[fn] {
		return
	}
	c.extraFuncs[fn] = true
	fields := c.mod.StructFields[key]
	idx := c.mod.StructPtrFieldIdxs(key)
	c.decl("declare void @free(i8*)")
	var b strings.Builder
	b.WriteString(fmt.Sprintf("define void @%s(%s* %%p) {\n", fn, lt))
	b.WriteString("entry:\n")
	b.WriteString("  br label %b0\n")
	for n, i := range idx {
		pointeeLT := c.llvmTypeOf(c.mod.Type(c.mod.internType(fields[i].TypeRaw)))
		next := fmt.Sprintf("b%d", n+1)
		b.WriteString(fmt.Sprintf("b%d:\n", n))
		b.WriteString(fmt.Sprintf("  %%f%d = getelementptr inbounds %s, %s* %%p, i32 0, i32 %d\n", n, lt, lt, i))
		b.WriteString(fmt.Sprintf("  %%q%d = load %s*, %s** %%f%d\n", n, pointeeLT, pointeeLT, n))
		b.WriteString(fmt.Sprintf("  %%z%d = icmp eq %s* %%q%d, null\n", n, pointeeLT, n))
		b.WriteString(fmt.Sprintf("  br i1 %%z%d, label %%%s, label %%r%d\n", n, next, n))
		b.WriteString(fmt.Sprintf("r%d:\n", n))
		// Recurse into the pointee when it OWNS anything: pointees of its own
		// (pointer fields) or inline owned leaves. The predicate must be exactly
		// the one emitPtrFieldsClone uses to decide what it deep-copies
		// (StructHasOwnedLeafFields -> emitLeafFieldsClone at its step 2,
		// StructHasPtrFields -> its own recursion) — and the one
		// structSlotNeedsZero already uses. Gating on POINTEES alone left a
		// pointee's owned leaves cloned but never freed: a leak that is
		// invisible in stdout.
		//
		// Measured: json.parse's `pool json-pool #{inline=false}`. The pool owns
		// five %vec buffers and has no pointer fields, so no
		// @__nolang_drop_json_json_pool was emitted at all and the destructor
		// only freed the pool BLOCK. `r = json.parse('{"a":1}')` in a loop leaked
		// ~0.68 KB/iter (linear to 200k); scalars leaked ~0.26 KB/iter.
		if sub := c.mod.StructKeyOf(fields[i].TypeRaw); sub != "" && (c.mod.StructHasPtrFields(sub) || c.mod.StructHasOwnedLeafFields(sub)) {
			c.emitStructDropHelper(pointeeLT, sub)
			b.WriteString(fmt.Sprintf("  call void @%s(%s* %%q%d)\n", structDropName(pointeeLT), pointeeLT, n))
		}
		b.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %%q%d)\n", n))
		b.WriteString(fmt.Sprintf("  br label %%%s\n", next))
	}
	b.WriteString(fmt.Sprintf("b%d:\n", len(idx)))
	// Inline owned leaves: @str_free per `str` field. @str_free already skips
	// cap==0 / null data, so a zero-initialised struct is a no-op and no
	// null check is needed here.
	for n, i := range c.mod.StructOwnedLeafFieldIdxs(key) {
		ft := c.mod.Type(c.mod.internType(fields[i].TypeRaw))
		fLT := c.llvmTypeOf(ft)
		b.WriteString(fmt.Sprintf("  %%lf%d = getelementptr inbounds %s, %s* %%p, i32 0, i32 %d\n", n, lt, lt, i))
		b.WriteString(fmt.Sprintf("  %%lv%d = load %s, %s* %%lf%d\n", n, fLT, fLT, n))
		if call := c.ownedLeafDropCall(fmt.Sprintf("%%lv%d", n), ft); call != "" {
			b.WriteString("  " + call + "\n")
		}
	}
	// Inline nested structs: their leaves are part of THIS struct's storage,
	// so they must be freed by this destructor — and, symmetrically, cloned
	// by emitLeafFieldsClone. A nested struct whose leaves are freed here
	// while the clone left them shared is a double free, which is why the
	// two walks must be the same traversal.
	sub := 0
	for i := range fields {
		if c.mod.FieldIsPointer(fields[i]) || !c.mod.IsStructType(fields[i].TypeRaw) {
			continue // pointees are handled above; non-structs own nothing
		}
		subKey := c.mod.StructKeyOf(fields[i].TypeRaw)
		subLT := c.llvmTypeOf(c.mod.Type(c.mod.internType(fields[i].TypeRaw)))
		if subKey == "" || isBuiltinContainerLT(subLT) {
			continue
		}
		if !c.inlineSubOwnsLeavesOnly(subKey) {
			continue
		}
		c.emitStructDropHelper(subLT, subKey)
		b.WriteString(fmt.Sprintf("  %%ls%d = getelementptr inbounds %s, %s* %%p, i32 0, i32 %d\n", sub, lt, lt, i))
		b.WriteString(fmt.Sprintf("  call void @%s(%s* %%ls%d)\n", structDropName(subLT), subLT, sub))
		sub++
	}
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
}

// structCloneName is the LLVM name of the deep-copy helper for a struct type —
// the clone-side twin of structDropName.
func structCloneName(lt string) string {
	return "__nolang_struct_clone_" + sanitize(strings.TrimPrefix(lt, "%"))
}

// emitStructCloneHelper emits (once per struct type)
// `@__nolang_struct_clone_<T>(%T* dst, %T* src)`: it gives dst its own pointees
// and inline owned leaves, deep-copying the whole chain that
// `@__nolang_drop_<T>` later frees. The pair MUST walk the same shape — a clone
// that stopped short leaves the two structs sharing a block both sides free.
//
// WHY A GENERATED FUNCTION AND NOT INLINE CODE: its only caller so far is the
// option-copy helper (emitOptionCloneHelper), which is itself a generated
// function — and emitPtrFieldsClone / emitLeafFieldsClone write into whatever
// buffer `c.sb` currently points at, i.e. the ENCLOSING function's body. Rather
// than reimplement "give this struct its own heap" (which is exactly how the
// clone and drop walks would drift apart), the body below temporarily redirects
// `c.sb` at this helper's own builder while those two walkers run. Nothing they
// call reaches back into `c.sb` for anything but the current body — the other
// emitters (vecDeepClone, emitStructDropHelper, emitPtrFieldGetHelper) build
// their own strings.Builder and append to c.extraFuncsBody.
//
// `dst` and `src` MUST be DIFFERENT addresses. emitPtrFieldsClone stores the
// freshly allocated pointee into the destination field and only THEN reads the
// source field, so passing one pointer for both would read back the new
// pointer, memcpy it onto itself, and silently leave the copy zeroed.
func (c *codegen) emitStructCloneHelper(lt, key string) {
	fn := structCloneName(lt)
	if c.extraFuncs[fn] {
		return
	}
	c.extraFuncs[fn] = true
	var b strings.Builder
	fmt.Fprintf(&b, "define void @%s(%s* %%dst, %s* %%src) {\n", fn, lt, lt)
	b.WriteString("entry:\n")
	saved := c.sb
	c.sb = &b
	c.emitPtrFieldsClone("%dst", "%src", lt, key, map[string]bool{})
	c.emitLeafFieldsClone("%dst", lt, key)
	c.sb = saved
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
}

// inlineSubOwnsLeavesOnly decides whether the drop/clone walk may recurse into
// an INLINE nested struct. It requires owned leaves and NO pointer fields.
//
// Pointer fields are the disqualifier: emitLeafFieldsCloneR can only deep-copy
// `str` leaves. If it recursed into a nested struct that owns pointees, the
// drop would free those pointees while the clone left them shared — a double
// free. Emitting nothing is the safe side to err on (it leaks, it does not
// corrupt), and it is what emitPtrStructClone already does for self-reference.
func (c *codegen) inlineSubOwnsLeavesOnly(subKey string) bool {
	return c.mod.StructHasOwnedLeafFields(subKey) && !c.mod.StructHasPtrFields(subKey)
}

// structSlotNeedsZero reports whether a local of LLVM type lt will get a
// destructor (emitDrop) and therefore must never be left uninitialized. It is
// deliberately the same predicate as the drop: pointer fields OR inline owned
// leaves, with containers excluded (see isBuiltinContainerLT).
func (c *codegen) structSlotNeedsZero(lt string) bool {
	if isBuiltinContainerLT(lt) {
		return false
	}
	key := c.structKeyOfLLVM(lt)
	if key == "" {
		return false
	}
	return c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)
}

// isBuiltinContainerLT reports whether an LLVM type name is a runtime container
// descriptor. Those ARE in StructFields (%vec's `data` is an owned `str`), so
// any "does this type own leaves" test must reject them first — see
// cloneStructElemLeaves.
func isBuiltinContainerLT(lt string) bool {
	return lt == "%vec" || lt == "%str-long" || strings.HasPrefix(lt, "%option")
}

func (c *codegen) emitClone(inst *Inst) error {
	// Resolve the destination the way emitMove does: OpClone shares OpMove's
	// two shapes, and the EmitMoveInto one (Dst == NoVal, destination in
	// Args[1]) is exactly what a RE-assignment lowers to — which is the shape
	// insertDrops rewrites to OpClone when the source is still live. Reading
	// inst.Dst there yields NoVal, so ptype/valSlot fell back to i64/"".
	dstVal := moveDst(inst)
	dstT, _ := c.ptype(dstVal)
	if lt, _ := c.ptype(inst.Args[0]); lt == "%str-long" && dstT == "%str-long" {
		// 🔴 BOTH sides must be %str-long. @str_clone has the fixed signature
		// `%str-long @str_clone(%str-long)`, and this emitter types the call with
		// dstT. When the destination is an OPTION (a wrap-to-option clone, e.g.
		// the `-> ''` fallback arm of `x = opt: { ok -> it  -> '' }` inside
		// http3.decode-header), using dstT emitted
		//   `call %option @str_clone(%option <str-long value>)`
		// which LLVM's verifier rejects ("defined with type %str-long but
		// expected %option"). Such a clone is a WRAP and belongs to the
		// option-destination branch at the bottom of this function
		// (emitOptionWrap), so fall through instead of stealing it here.
		dstSlot := c.valSlot[dstVal]
		_, srcV := c.loadVal(inst.Args[0])
		// A true deep copy: @str_clone duplicates the buffer at the SAME length.
		// The previous code used @str_concat(s, s), which concatenates the
		// string with ITSELF and doubles the length — so every byte copied out
		// of a cloned string (e.g. the `?str` receiver unwrap in
		// str.replace-n's `s = parts[i]` inner loop) was emitted twice,
		// producing `aa_bb-cc` instead of `a_b-c`.
		tmp := fmt.Sprintf("%%cl%d", inst.ID)
		fmt.Fprintf(c.sb, "  %s = call %s @str_clone(%s %s)\n", tmp, dstT, dstT, srcV)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, tmp, dstT, dstSlot)
		return nil
	}
	// Plain slice (heap %vec) clone. A bitwise OpMove of a %vec copies the
	// {len, cap, data} triple and SHARES the backing store, which is only safe
	// when the source is provably dead (an ownership transfer). A fresh binding
	// has no pre-existing slot to move INTO, so it must always receive an
	// independent copy: a later reassignment or move of the source must not
	// rewrite the binding's buffer. Concretely, `b = a` followed by `a = [..]`
	// must leave `b` holding a's ORIGINAL elements, not the reassigned ones
	// (tests/mem-safety/move-eligibility-improved.no: `b = a` then `a = [4,5,6]`
	// used to leave `out = b` returning [4,5,6] with r1[0] == 4 instead of 1).
	// vecDeepClone mallocs a fresh buffer and memcpy's the elements, so the clone
	// owns its own data and is dropped independently of the source.
	if srcLT, _ := c.ptype(inst.Args[0]); srcLT == "%vec" {
		elemType := NoType
		if t := c.mod.Type(inst.Type); t != nil && t.Kind == KindSlice && t.Elem != NoType {
			elemType = t.Elem
		}
		if elemType == NoType {
			if t := c.mod.Type(c.localTypeOf(inst.Args[0])); t != nil && t.Kind == KindSlice && t.Elem != NoType {
				elemType = t.Elem
			}
		}
		if elemType != NoType {
			fn := ""
			if inst.BufClone {
				fn = c.vecBufClone(elemType, 0)
			} else {
				fn = c.vecDeepClone(elemType, 0)
			}
			if fn != "" {
				dstVal := moveDst(inst)
				dstSlot := c.valSlot[dstVal]
				if dstSlot != "" {
					_, srcV := c.loadVal(inst.Args[0])
					tmp := fmt.Sprintf("%%cl%d", inst.ID)
					fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", tmp, fn, srcV)
					fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", tmp, dstSlot)
					return nil
				}
			}
		}
	}
	// A TAGGED ENUM: its payload lives INLINE in the enum, so the bitwise
	// OpMove that `r e-res = q` lowers to aliases the payload buffer. insertDrops
	// rewrites exactly the aliasing moves whose alias is still read to OpClone
	// (see moveEnumSharesHeap), and this is what gives each side its own heap.
	// Must come before the option branch below: that one keys off the
	// destination's Kind and would otherwise not be reached — and an enum
	// destination is never an option anyway.
	if st := c.mod.Type(c.localTypeOf(inst.Args[0])); st != nil && st.Kind == KindEnum {
		// An enum source can also be a clone-promoted WRAP into an option. That
		// destination needs emitOptionWrap so the tag and payload layout are
		// initialized; calling the enum helper directly would overwrite the option
		// bytes with a bare enum and bypass its destructor contract.
		if dt := c.mod.Type(c.localTypeOf(moveDst(inst))); dt != nil && dt.Kind == KindEnum {
			if ei := c.mod.TaggedEnums[st.Raw]; ei != nil {
				dstVal := moveDst(inst)
				dstSlot := c.valSlot[dstVal]
				srcSlot := c.valSlot[inst.Args[0]]
				if dstSlot != "" && srcSlot != "" {
					if lt := c.llvmTypeOf(st); lt != "" && lt != "void" {
						c.emitEnumCloneHelper(ei, lt)
						fmt.Fprintf(c.sb, "  call void @%s(%s* %s, %s* %s)\n",
							enumCloneName(lt), lt, dstSlot, lt, srcSlot)
						return nil
					}
				}
			}
		}
	}
	// An OPTION SOURCE with a NON-option destination is a PEEL — `x = opt`,
	// and (far more commonly) the `x = it` binding inside an option match arm.
	// The struct deep-copy branches below resolve the DESTINATION's struct key
	// and then memcpy that struct's bytes out of `c.valSlot[src]`, which for a
	// boxed payload is the %option_<key> SLOT rather than the payload: the
	// copy reads the option's {tag, data} header instead of the boxed value, so
	// every field comes back zeroed (`range-ver.major` == the ok tag, 0). Seen
	// as nonpm/src/semver.no's satisfies() silently failing every `^`/`~`
	// range once `parse` returned `?semver` and insertDrops rewrote the arm's
	// move to OpClone (the option is still live — it is dropped after the arm).
	// emitMove owns the peel path (it goes through optPayloadTypedAddr and so
	// dereferences the box), so hand the instruction back to it.
	if st := c.mod.Type(c.localTypeOf(inst.Args[0])); st != nil && st.Kind == KindOption {
		if dt := c.mod.Type(c.localTypeOf(moveDst(inst))); dt == nil || dt.Kind != KindOption {
			return c.emitMove(inst)
		}
	}
	// An OPTION destination is never a struct deep copy. clonePtrStructKey /
	// cloneLeafStructKey resolve the SOURCE's struct key and then emit a
	// memcpy of that struct's bytes into the destination — which for an
	// %option_<key> writes the struct straight over the option's tag and payload
	// slot, so the option reads back EMPTY (observed on HEAD: `o = c` with
	// `o ?conn` printed a blank line instead of the string). Any option copy is
	// emitMove's job.
	//
	// option -> option IS a real clone, though: emitMove's bitwise transfer
	// leaves the two sides sharing a boxed payload, and insertDrops picks
	// OpClone precisely when the source is still live — i.e. when both sides
	// will be dropped and must therefore own a block each. Copy, then re-box
	// the copy (optBoxClone mallocs a fresh block and deep-copies the payload's
	// owned contents into it).
	dstVal = moveDst(inst)
	if t := c.mod.Type(c.localTypeOf(dstVal)); t != nil && t.Kind == KindOption {
		dstSlot := c.valSlot[dstVal]
		if st := c.mod.Type(c.localTypeOf(inst.Args[0])); st != nil && st.Kind == KindOption {
			// option -> option: emitMove's bitwise transfer leaves both sides
			// sharing one payload, so copy and then give the copy its own heap.
			if ok, elem := c.optElemRawOf(inst.Args[0]); ok {
				lay := c.optLayoutOfElem(elem)
				payloadLT := lay.PayloadLT
				srcSlot := c.optSlotOfValue(inst.Args[0])
				// CROSS-PAYLOAD propagation (`?=`'s seed): the destination's
				// payload type is not the source's. There is no meaningful byte
				// image to carry across — only the tag and the (always boxed)
				// err variant survive — and the sizes differ, so the typed
				// clone below would write the SOURCE's option width into the
				// DESTINATION's slot. See optPropagateState.
				if srcSlot != "" && dstSlot != "" {
					if dstPayloadLT := c.optPayloadLTFor(dstVal); dstPayloadLT != "" && dstPayloadLT != payloadLT {
						if fn := c.optPropagateState(dstPayloadLT, payloadLT); fn != "" {
							dstLay := c.optLayoutOfPayload(dstPayloadLT)
							fmt.Fprintf(c.sb, "  call void %s(%s* %s, %s* %s)\n", fn, dstLay.LLVM, dstSlot, lay.LLVM, srcSlot)
							return nil
						}
					}
				}
				if !c.optionPayloadInline(payloadLT) {
					if srcSlot != "" && dstSlot != "" {
						c.optBoxClone(srcSlot, dstSlot, payloadLT)
						return nil
					}
				} else if srcSlot != "" && dstSlot != "" && c.mod.optionCopyOwnsPayload(elem) {
					// An INLINE payload that the option's own drop FREES — a
					// `?str` or `?[]T`. RULE 1 (NOLANG-OWNERSHIP-MODEL.md §1.1)
					// is what makes this reachable: `p ?T = o` used to bind both
					// names to one value, and now that a live `o` produces an
					// OpClone here, the two options would otherwise free one
					// buffer. @__nolang_opt_clone_<payload> is
					// emitOptionDropHelper's exact inverse; see
					// emitOptionCloneHelper for why the pair must stay in step.
					fmt.Fprintf(c.sb, "  call void %s(%s* %s, %s* %s)\n",
						c.emitOptionCloneHelper(elem, payloadLT), lay.LLVM, dstSlot, lay.LLVM, srcSlot)
					return nil
				}
			}
			// An inline payload the drop does NOT free — a POD struct, a `?i64`:
			// a bitwise copy is the whole story.
			return c.emitMove(inst)
		}
		// A WRAP promoted to a clone: `o ?T = y` with y still live. emitOptionWrap
		// has already stored the payload, but that store is SHALLOW — memcpy'd
		// into the box (or straight into the inline slot) — so the option's
		// payload aliases y's owned leaves and pointees while BOTH sides are
		// dropped. Give the payload its own memory: the option-destination
		// counterpart of emitLeafStructClone / emitPtrStructClone. No re-box is
		// needed (emitOptionWrap mallocs a box sized for this payload); only the
		// deep copy of what it points at.
		if err := c.emitOptionWrap(inst); err != nil {
			return err
		}
		// Nothing more to do here: BOTH payload shapes already deep-copy what
		// the shallow store aliased — the boxed one inside optStoreBoxedPayload,
		// the inline one via optCloneInlinePayloadInto (called at the end of
		// emitOptionWrap's inline branch). Cloning again here would leak the
		// first clone.
		return nil
	}
	// STRUCT WITH POINTER FIELDS: a bitwise copy (what emitMove would do) leaves
	// the two values sharing their pointees, so the clone must deep-copy them.
	if key, ok := c.clonePtrStructKey(inst); ok {
		return c.emitPtrStructClone(inst, key)
	}
	if key, ok := c.cloneLeafStructKey(inst); ok {
		return c.emitLeafStructClone(inst, key)
	}
	return c.emitMove(inst)
}

// elemAddr computes the address of element `idx` of a container value held in
// arrSlot. The container layout depends on arrT:
//   - %str-long {i32, i32, i8*} : data is field 2 (i8*); index a byte.
//   - %vec      {i64, i64, i64} : data is field 2 (pointer stored as i64);
//     inttoptr to the element-type pointer, then index.
//   - fixed array [N x T]      : the array type is its own element type; a
//     single-level GEP does the right thing.
//
// Returns the element pointer register (typed `<elemT>*`).
func (c *codegen) elemAddr(src ValueID, arrSlot, idxV, arrT, elemT string) string {
	// An option whose payload is a container is indexed through the payload
	// (mirrors lowerer.elemTypeOfType): a match arm binds `it` to the option,
	// so `it[0]` on `?[]byte` GEPs through the option payload slot (%vec)
	// first. Doing the GEP on the option struct directly is rejected by opt
	// with "invalid getelementptr indices".
	if isOptionType(arrT) {
		// The unified option is 32 bytes of {tag, slot}, and the payload is
		// reached the same way everywhere else — through optPayloadAddr, so a
		// BOXED payload is dereferenced rather than read out of the slot.
		payloadLT := c.optPayloadLTFor(src)
		if payloadLT == "" {
			payloadLT = "i64"
		}
		addr := c.optPayloadTypedAddr(arrSlot, payloadLT, payloadLT)
		return c.elemAddrRaw(addr, idxV, payloadLT, elemT)
	}
	return c.elemAddrRaw(arrSlot, idxV, arrT, elemT)
}

// elemAddrRaw is the pre-option-peel body of elemAddr: it computes the address
// of element `idxV` inside a container of LLVM type arrT held at arrSlot.
func (c *codegen) elemAddrRaw(arrSlot, idxV, arrT, elemT string) string {
	switch arrT {
	case "%str-long":
		g := c.treg("eg")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", g, arrSlot)
		d := c.treg("ed")
		fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", d, g)
		p := c.treg("ep")
		fmt.Fprintf(c.sb, "  %s = getelementptr i8, i8* %s, i64 %s\n", p, d, idxV)
		return p
	case "%vec":
		// The data field is a real pointer, so the element address is one GEP
		// off it — no load-i64 + inttoptr round trip (and, more importantly, no
		// integer in the middle for alias analysis to give up on).
		dp := c.vecLoadData(arrSlot)
		p := c.treg("ep")
		fmt.Fprintf(c.sb, "  %s = getelementptr %s, %s* %s, i64 %s\n", p, elemT, elemT, dp, idxV)
		return p
	case "%txt":
		// %txt = type { [255 x i8], i8 }. Element i lives in the field-0 data
		// buffer, so GEP to field 0 then index into the [255 x i8] array. The
		// GEP element type must be the array type [255 x i8] (matching the
		// base pointer's pointee), NOT the element i8 — using i8 produced
		// "invalid getelementptr indices".
		g := c.treg("eg")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0\n", g, arrSlot)
		p := c.treg("ep")
		fmt.Fprintf(c.sb, "  %s = getelementptr [255 x i8], [255 x i8]* %s, i64 0, i64 %s\n", p, g, idxV)
		return p
	default:
		p := c.treg("ep")
		fmt.Fprintf(c.sb, "  %s = getelementptr %s, %s* %s, i64 0, i64 %s\n", p, arrT, arrT, arrSlot, idxV)
		return p
	}
}

// mirScalarByteSize maps the LLVM-level scalar MIR types to their byte sizes.
var mirScalarByteSize = map[string]int64{
	"i1": 1, "i8": 1, "i16": 2, "i32": 4, "i64": 8, "i128": 16,
	"double": 8, "float": 4,
}

// mirStaticTypeSize returns sizeof(lt) when it is known at code-emission time.
// It covers the scalars plus the three fixed MIR aggregates; every other type
// (user struct, boxed option payload, nested fixed array) is sized by the
// opt-foldable `getelementptr` trick in typeSizeOperand instead of duplicating
// LLVM's layout rules here.
// c.mirStaticTypeSize is the codegen-aware form: %option's size depends on the
// module's payload-slot width, which is only known after initOptionSlot.
//
// The package-level mirStaticTypeSize below keeps the old signature for the
// call sites that genuinely cannot see a codegen (none today) and defaults
// %option to the DEFAULT slot size — correct for any module that did not
// configure a threshold, and only ever used where an approximation is fine.
func (c *codegen) mirStaticTypeSize(lt string) (int64, bool) {
	if lay := c.optLayoutOfLLVM(lt); lay != nil {
		return lay.Size, true
	}
	if strings.HasPrefix(lt, "%option_") {
		return 0, false
	}
	return mirStaticTypeSize(lt)
}

func mirStaticTypeSize(lt string) (int64, bool) {
	if n, ok := mirScalarByteSize[lt]; ok {
		return n, true
	}
	switch lt {
	case "%str-long":
		return 16, true // {i32 len, i32 cap, i8* data} — u32 header + 8-byte-aligned pointer
	case "%vec":
		return 16, true // {i32 len, i32 cap, i64 data(ptrtoint)}
	}
	return 0, false
}

// typeSizeOperand returns an i64 LLVM operand equal to sizeof(lt): an inline
// literal for the well-known types, otherwise a freshly emitted (and by opt
// constant-folded) `ptrtoint (getelementptr (T, ptr null, i64 1))`.
func (c *codegen) typeSizeOperand(lt string) string {
	if n, ok := c.mirStaticTypeSize(lt); ok {
		return fmt.Sprintf("%d", n)
	}
	c.loadSeq++
	r := fmt.Sprintf("%%tsz.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", r, lt)
	return r
}

// shouldUseMemcpy reports whether a load+store of LLVM type `lt` should be
// replaced by an equivalent `llvm.memcpy` to avoid SROA scalar-replacement
// explosion on large aggregate types.
//
// SROA decomposes every alloca that participates in a `load T` / `store T`
// into individual scalar fields. For a large struct like %json_json (~22KB,
// containing [64]json_value each holding [16]str + [16]i64), this produces
// thousands of SSA values and stalls opt for tens of seconds. Using memcpy
// instead hides the struct layout from SROA (the pass treats memcpy as an
// opaque byte copy and does not scalarize through it), bringing compile time
// from ~43s down to under 1s.
//
// The threshold of 4096 bytes is chosen so that medium-sized structs with
// flat arrays of small elements (e.g. %http_response at ~1.6KB, containing
// [32 x %str-long]) still use normal load+store — SROA handles these fine —
// while truly large nested structs like %json_json (~22KB, with [64]json_value
// each holding [16]str + [16]i64) use memcpy to avoid the SROA explosion.
//
// Unlike the previous name-based heuristic, this method recursively computes
// the actual type size using c.mod.StructFields, so small user-defined structs
// (e.g. %MyType { %str-long, %vec } = 48B) correctly use normal load+store.
func (c *codegen) shouldUseMemcpy(lt string) bool {
	// Only aggregate types (named structs, options wrapping structs, fixed
	// arrays of aggregates) can be large enough to matter; scalars and the
	// small MIR builtins (%str-long, %vec, %option) are always fine.
	if lt == "" || lt == "void" || lt == "i64" || lt == "double" || lt == "i1" || lt == "i8" {
		return false
	}
	if lt == "%str-long" || lt == "%vec" || isOptionType(lt) || lt == "%txt" {
		return false
	}
	// Compute the actual type size; only use memcpy for types above the
	// SROA explosion threshold. If we cannot determine the size (unknown
	// type), default to false (normal load+store) — this is safe because
	// SROA only explodes on *known* large structs with nested arrays.
	size, ok := c.computeTypeSize(lt, map[string]bool{})
	if !ok {
		return false
	}
	return size > 4096
}

// sanitizedStructKey resolves a sanitized LLVM struct name (`json_json_pool`)
// back to its StructFields key (`json.json-pool`), returning "" when the name is
// unknown or ambiguous.
//
// This is the missing inverse of sanitize(). sanitize() replaces every
// non-alphanumeric rune with '_', so '.' and '-' are indistinguishable
// afterwards, and unsanitize() only reconstructs the dotted form — a key like
// `json.json-pool` therefore cannot be recovered by it. The index is built once
// from the actual StructFields keys, which is the only place the original
// spelling still exists.
//
// Ambiguous names (two keys sanitizing identically) are DROPPED rather than
// resolved arbitrarily: the build iterates a Go map, so keeping "the first one"
// would make the result depend on map iteration order — and a golden baseline
// must not drift. Dropping them keeps the previous conservative behaviour.
func (c *codegen) sanitizedStructKey(san string) string {
	if c.sanIdx == nil {
		idx := make(map[string]string, len(c.mod.StructFields))
		ambiguous := map[string]bool{}
		for k := range c.mod.StructFields {
			s := sanitize(k)
			if _, dup := idx[s]; dup {
				ambiguous[s] = true
				continue
			}
			idx[s] = k
		}
		for s := range ambiguous {
			delete(idx, s)
		}
		c.sanIdx = idx
	}
	return c.sanIdx[san]
}

// computeTypeSize recursively computes the byte size of an LLVM type string.
// Returns (size, true) when the size is known, or (0, false) for unknown types.
// The visited map prevents infinite recursion on self-referential struct types.
func (c *codegen) computeTypeSize(lt string, visited map[string]bool) (int64, bool) {
	// Scalars and known-small builtins.
	if n, ok := c.mirStaticTypeSize(lt); ok {
		return n, true
	}
	if lt == "%txt" {
		return 256, true // { [255 x i8] data, i8 len } ≈ 256B
	}
	// Fixed arrays: [N x elem] -> N * sizeof(elem).
	if len(lt) > 0 && lt[0] == '[' {
		// Parse "[N x T]" — extract N and T.
		inner := lt[1:strings.LastIndex(lt, "]")]
		xIdx := strings.Index(inner, " x ")
		if xIdx < 0 {
			return 0, false
		}
		nStr := inner[:xIdx]
		elemLT := inner[xIdx+3:]
		var n int64
		for _, ch := range nStr {
			if ch < '0' || ch > '9' {
				return 0, false
			}
			n = n*10 + int64(ch-'0')
		}
		elemSz, ok := c.computeTypeSize(elemLT, visited)
		if !ok {
			return 0, false
		}
		return n * elemSz, true
	}
	// Named struct types (%foo): resolve via StructFields and sum field sizes.
	if len(lt) > 1 && lt[0] == '%' {
		name := lt[1:] // strip leading '%'
		if visited[name] {
			return 0, false // recursive struct — can't compute statically
		}
		visited[name] = true
		// There is only one option type now (`%option`), and it is answered by
		// mirStaticTypeSize above; %option_<T> no longer exists.
		// Look up struct fields by the sanitized name (StructFields keys are
		// raw nolang names; the LLVM type name has dots replaced with _).
		structKey := c.structKeyOf(unsanitize(name))
		if structKey == "" {
			structKey = unsanitize(name)
		}
		fields, ok := c.mod.StructFields[structKey]
		if !ok {
			// Try the sanitized name directly (some structs are registered
			// under their sanitized name).
			fields, ok = c.mod.StructFields[name]
		}
		if !ok {
			// Last resort: invert sanitize() using the real keys. Needed for any
			// struct whose name contains a separator OTHER than '.' (e.g.
			// `json.json-pool` -> `%json_json_pool`), which unsanitize() above
			// cannot reconstruct because it only re-inserts '.'.
			if k := c.sanitizedStructKey(name); k != "" {
				fields, ok = c.mod.StructFields[k]
			}
		}
		if !ok {
			return 0, false // unknown struct — can't compute size
		}
		var total int64
		for _, f := range fields {
			// POINTER FIELD (Phase 1 layout flip): the slot holds a `%T*`, so it
			// contributes 8 bytes — NOT the pointee's inline size. Without this
			// the size is over-reported, which both mis-sizes the lazy-pointee
			// allocation and can keep a shrunk struct above shouldUseMemcpy's
			// SROA threshold.
			if c.fieldIsPointer(f) {
				total += 8
				continue
			}
			fieldLT := c.nolangTypeToLLVM(f.TypeRaw)
			fsz, ok := c.computeTypeSize(fieldLT, visited)
			if !ok {
				return 0, false
			}
			total += fsz
		}
		return total, true
	}
	return 0, false
}

// nolangTypeToLLVM converts a nolang type string (e.g. "str", "i64", "[]byte",
// "foo", "?bar") to its LLVM type string. This is a simplified version of
// llvmTypeOf that works from the raw type string instead of a Type pointer.
func (c *codegen) nolangTypeToLLVM(raw string) string {
	switch raw {
	case "str":
		return "%str-long"
	case "vec":
		return "%vec"
	case "i64", "int", "uint", "usize", "isize":
		return "i64"
	case "byte", "u8", "i8":
		return "i8"
	case "u16", "i16":
		return "i16"
	case "u32", "i32":
		return "i32"
	case "bool":
		return "i1"
	case "double", "f64", "f32", "float":
		return floatLLVMType(raw)
	}
	// Option type: ?T
	if ty.IsOptionRaw(raw) {
		elem := raw[1:]
		if lt, _ := c.optionType(elem); lt != "" {
			return lt
		}
		return c.optLayoutOfPayload("i64").LLVM
	}
	// Slice type: []T
	if strings.HasPrefix(raw, "[]") {
		return "%vec"
	}
	// Fixed array: [N]T
	if ty.IsContainerRaw(raw) {
		// Try to resolve via the type system.
		if tID := c.mod.internType(raw); tID != NoType {
			if ty := c.mod.Type(tID); ty != nil {
				return c.llvmTypeOf(ty)
			}
		}
		return "i64"
	}
	// Map type: [K]V
	if mt := c.mod.tyOf(raw); mt.IsMap() && mt.Key != nil && mt.Elem != nil {
		k, v := mt.Key.Raw(), mt.Elem.Raw()
		vSan := strings.ReplaceAll(v, "[]", "slice_")
		hmName := "hashmap-" + k + "-" + vSan
		if _, ok := c.mod.StructFields[hmName]; ok {
			return "%" + sanitize(hmName)
		}
		if s := c.structLLVMType(hmName); s != "" {
			return s
		}
		return "i64"
	}
	// User struct: try StructFields lookup.
	if lt := c.structLLVMType(raw); lt != "" {
		return lt
	}
	if _, ok := c.mod.StructFields[raw]; ok {
		return "%" + sanitize(raw)
	}
	return "i64"
}

// unsanitize reverses the sanitize() transformation: replaces '_' with '.'
// when the result matches a known struct name in StructFields. This is needed
// because LLVM type names use '_' as a separator (e.g. %fs_file) while
// StructFields keys use the original nolang names (e.g. "fs.file").
func unsanitize(s string) string {
	if strings.Contains(s, "_") {
		candidate := strings.ReplaceAll(s, "_", ".")
		// We can't check StructFields here (this is a package-level function),
		// so just return the dot-version; the caller will look it up.
		return candidate
	}
	return s
}

// emitMemcpy emits a `call void @llvm.memcpy.p0.p0.i64(dst, src, size, false)`
// that copies `size` bytes from src to dst. This is semantically equivalent to
// `load T; store T` but does not expose the struct layout to SROA, avoiding
// the scalar-replacement explosion on large aggregates (#83).
// emitAllocPointee mallocs a zeroed block large enough for one `lt` and returns
// the register holding the pointer to it.
//
// The block is ZEROED on purpose: the pointee's members are owned, and the first
// store into an owned member drops the previous value first. A garbage member
// there would free() an arbitrary pointer -- the same hazard emitBuiltinAlloc
// guards against for slices.
//
// With opaque pointers the returned `i8*` IS the `%lt*` as far as LLVM is
// concerned, so callers use it directly as a typed pointer.
func (c *codegen) emitAllocPointee(lt string) string {
	c.decl(mallocDecl())
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	sz := c.typeSizeOperand(lt)
	c.loadSeq++
	buf := fmt.Sprintf("%%pa.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, sz)
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", buf, sz)
	return buf
}

// ptrFieldGetName is the LLVM name of the lazy-pointee accessor for a pointee
// type. The name is derived from the pointee's LLVM type (not from a struct key)
// so it is always non-empty and stable even when a type has no StructFields
// entry.
func ptrFieldGetName(pointeeLT string) string {
	return "__nolang_get_" + sanitize(strings.TrimPrefix(pointeeLT, "%"))
}

// emitPtrFieldGetHelper emits the lazy-pointee accessor for one pointee type:
//
//	define %T* @__nolang_get_T(%T** %slot) {
//	entry:
//	  %p = load %T*, %T** %slot
//	  %isnull = icmp eq %T* %p, null
//	  br i1 %isnull, label %alloc, label %done
//	alloc:
//	  %n = call i8* @malloc(sizeof(T))
//	  call void @llvm.memset.p0i8.i64(i8* %n, i8 0, i64 sizeof(T), i1 false)
//	  store %T* %n, %T** %slot
//	  br label %done
//	done:
//	  %r = phi %T* [ %p, %entry ], [ %n, %alloc ]
//	  ret %T* %r
//	}
//
// WHY A FUNCTION AND NOT INLINE CODE: `e1 employee` zero-initialises the struct,
// so every pointer field starts NULL, and `e1.addr.street = 'x'` — or even a
// plain read of `e1.addr.street` — would dereference it. Allocating on demand
// needs a conditional, and a conditional needs basic blocks, which codegen
// cannot safely introduce in the middle of an existing function body (blocks are
// emitted by iterating f.Blocks; the option-print helper documents the same
// constraint). A separate function has its own entry block and may branch freely.
//
// The call is a single instruction at the use site and the helper is small
// enough that LLVM inlines it, so the steady-state cost is one predictable
// compare plus the load that was already there.
//
// Semantics note: this makes an untouched pointer field read as ZEROS rather
// than faulting, which matches the pre-flip inline layout where the field was
// part of a zero-initialised struct.
func (c *codegen) emitPtrFieldGetHelper(pointeeLT string) {
	fn := ptrFieldGetName(pointeeLT)
	if c.extraFuncs[fn] {
		return
	}
	c.extraFuncs[fn] = true
	c.decl(mallocDecl())
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(&c.extraFuncsBody, "define %s* @%s(%s** %%slot) {\n", pointeeLT, fn, pointeeLT)
	c.extraFuncsBody.WriteString("entry:\n")
	fmt.Fprintf(&c.extraFuncsBody, "  %%p = load %s*, %s** %%slot\n", pointeeLT, pointeeLT)
	fmt.Fprintf(&c.extraFuncsBody, "  %%isnull = icmp eq %s* %%p, null\n", pointeeLT)
	c.extraFuncsBody.WriteString("  br i1 %isnull, label %alloc, label %done\n")
	c.extraFuncsBody.WriteString("alloc:\n")
	// sizeof(T) is obtained from LLVM itself, via the same
	// `ptrtoint (getelementptr (T, ptr null, i64 1))` idiom typeSizeOperand uses.
	//
	// This deliberately does NOT call computeTypeSize. That sizer resolves a
	// pointee LLVM type name back to a StructFields key, and sanitize() collapses
	// BOTH '.' and '-' to '_' — so the key `json.json-pool` becomes
	// `%json_json_pool`, which unsanitize() (which only tries '.') cannot map
	// back. `?json` therefore failed to compile with
	// "lazy pointee accessor: cannot size %json_json_pool".
	//
	// Deriving the size from LLVM also means the malloc is guaranteed to match
	// the layout LLVM actually assigns, rather than trusting a second, divergent
	// size calculator — the class of disagreement opaque pointers cannot catch.
	// The instruction is a constant expression and is folded away by opt.
	fmt.Fprintf(&c.extraFuncsBody, "  %%sz = ptrtoint ptr getelementptr (%s, ptr null, i64 1) to i64\n", pointeeLT)
	c.extraFuncsBody.WriteString("  %n = call i8* @nolang_rc_alloc(i64 %sz)\n")
	c.extraFuncsBody.WriteString("  call void @llvm.memset.p0i8.i64(i8* %n, i8 0, i64 %sz, i1 false)\n")
	fmt.Fprintf(&c.extraFuncsBody, "  store %s* %%n, %s** %%slot\n", pointeeLT, pointeeLT)
	c.extraFuncsBody.WriteString("  br label %done\n")
	c.extraFuncsBody.WriteString("done:\n")
	fmt.Fprintf(&c.extraFuncsBody, "  %%r = phi %s* [ %%p, %%entry ], [ %%n, %%alloc ]\n", pointeeLT)
	c.extraFuncsBody.WriteString("  ret " + pointeeLT + "* %r\n}\n")
}

// ptrFieldAddr returns a `%T*` operand for the pointee of the pointer field
// whose slot address is `fieldSlotAddr` (`%T**`), allocating it on demand.
func (c *codegen) ptrFieldAddr(pointeeLT, fieldSlotAddr string) string {
	c.emitPtrFieldGetHelper(pointeeLT)
	p := c.treg("pfg")
	fmt.Fprintf(c.sb, "  %s = call %s* @%s(%s** %s)\n", p, pointeeLT, ptrFieldGetName(pointeeLT), pointeeLT, fieldSlotAddr)
	return p
}

func (c *codegen) emitMemcpy(dst, src, size string) {
	c.decl("declare void @llvm.memcpy.p0.p0.i64(ptr noalias nocapture writeonly, ptr noalias nocapture readonly, i64, i1 immarg)")
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0.p0.i64(ptr %s, ptr %s, i64 %s, i1 false)\n", dst, src, size)
}

// allocBytesOperand returns an i64 operand holding cap * sizeof(elemLT), the
// byte count of a slice/string backing store with `cap` slots.
//
// A slice's backing store holds ELEMENT-sized slots: []str is an array of
// 16-byte %str-long, []?i64 of 32-byte %option. Sizing it with a constant 8
// under-allocates, and a later `a[i] = v` then loads a whole element out of the
// end of the block, so the element's `data` field is heap garbage and
// @str_free aborts with "pointer being freed was not allocated"
// (SIGABRT at -O0, the same UB turning into SIGTRAP at -O3).
func (c *codegen) allocBytesOperand(capV, elemLT string) string {
	n, ok := c.mirStaticTypeSize(elemLT)
	if ok && n == 1 {
		return capV // str / []byte: one byte per slot
	}
	sz := c.typeSizeOperand(elemLT)
	c.loadSeq++
	r := fmt.Sprintf("%%basz.%d", c.loadSeq)
	if ok {
		fmt.Fprintf(c.sb, "  %s = mul i64 %s, %d\n", r, capV, n)
	} else {
		fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", r, capV, sz)
	}
	return r
}

// ensureVecBuffer makes a `buf[i] = x` store safe for the %vec at arrSlot: it
// guarantees the backing buffer has room for element idxV, so the store can
// never write through a null pointer NOR past the end of the buffer. The MIR
// %vec layout is {i64 len, i64 cap, i64 data} where data is stored as an i64
// (inttoptr'd at use).
//
// TWO CASES, and the second one is why this function is not merely an allocator:
//
//  1. data == 0 (a slice declared with no capacity). Mirrors the legacy backend,
//     which materializes a real buffer (default cap 1024) at declaration time.
//     We allocate lazily, on the first write, so a slice that is only ever grown
//     via push is not over-allocated. Guarded by the data==0 test, so it happens
//     at most once per slot (no leak).
//
//  2. data != 0 AND cap > 0 AND idxV >= cap. This is a REAL GROW: allocate, copy
//     the live elements, free the old buffer. It is not an optimisation, it is
//     the fix for a heap overflow. The `cap > 0` conjunct is what excludes
//     borrowed views (see the check block below); without it the grow frees
//     memory this code does not own.
//
// WHY CASE 2 EXISTS. The capacity a %vec ends up with is decided by whoever grew
// it last, and the two growers disagree:
//
//   - the builtin push (`emitBuiltinVecPush`) grows to max(1, cap*2), so after
//     the first push cap is 1 and len == cap;
//   - std `[]t.insert` / `[]t.remove` are ordinary std METHOD BODIES (they do NOT
//     route to the vec-insert/vec-remove builtins — the std definition shadows
//     the registry entry), and they write through `.[i] = v` at index == len
//     WITHOUT growing capacity. Their own comment says so: "調用方需確保容量足夠"
//     (the caller must ensure capacity is sufficient).
//
// So `v.push(a); v.insert(0, b)` stores at index 1 into a buffer sized for 1
// element. That is a genuine out-of-bounds write; it only *looks* harmless for
// small elements because malloc's size-class slack absorbs the overrun. With a
// 24-byte struct element it corrupts the heap: verified by
// tests/mem-safety/nested-container-clone.no-adjacent probe `[]person` +
// push + insert, which segfaults before the fix and prints correctly after it.
// The same shape is reachable without push, because `.[i] = v` on a slice whose
// cap was reached extends len (emitExtendLen) without touching cap.
//
// A borrowed view (string->[]byte coercion: cap==0 with a non-null data pointing
// at the source string's storage) is deliberately left ALONE, exactly as before —
// case 2 does not apply to it. Writing through such a view is a separate,
// pre-existing question; silently re-homing it here would free a buffer the
// string still owns.
func (c *codegen) ensureVecBuffer(arrSlot string, v ValueID, idxV, elemT string, trusted bool) {
	const vecDefaultCap = int64(1024)
	// Minimum capacity to allocate when growing. Matches the documented vec growth
	// strategy in src/std/vec.no ("cap == 0 → new-cap = 4") and keeps insert's
	// one-spare-slot requirement satisfiable without a second grow per element.
	const vecMinCap = int64(4)
	elemSz := c.typeSizeOperand(elemT)

	// The store needs room for element idxV, i.e. idxV+1 elements.
	c.loadSeq++
	needReg := fmt.Sprintf("%%vbneed.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = add i64 %s, 1\n", needReg, idxV)

	// Fresh-allocation size (case 1): the legacy default capacity, but never
	// smaller than what this write needs — a far-index write into an unallocated
	// vec must land INSIDE the fresh buffer, and the cap stored in the alloc
	// block below must cover it (case 2 grows further on subsequent writes).
	c.loadSeq++
	needGtCap := fmt.Sprintf("%%vbngc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %d\n", needGtCap, needReg, vecDefaultCap)
	c.loadSeq++
	allocElems := fmt.Sprintf("%%vbae.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %d\n", allocElems, needGtCap, needReg, vecDefaultCap)
	c.loadSeq++
	sizeReg := fmt.Sprintf("%%vbsz.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", sizeReg, elemSz, allocElems)

	// Load data (field 2) and cap (field 1) once, in the entry block, so both
	// dominate every branch below.
	dg := c.vecDataGEP(arrSlot)
	di := c.treg("vbdi")
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", di, dg)
	c.loadSeq++
	cg := fmt.Sprintf("%%vbcg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 1\n", cg, arrSlot)
	ci := c.vecHeaderLoadI64(cg)

	c.loadSeq++
	isnull := fmt.Sprintf("%%vbnull.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i8* %s, null\n", isnull, di)

	c.loadSeq++
	lAlloc := fmt.Sprintf("vbA.%d", c.loadSeq)
	lCheck := fmt.Sprintf("vbC.%d", c.loadSeq)
	lGrow := fmt.Sprintf("vbG.%d", c.loadSeq)
	lDone := fmt.Sprintf("vbD.%d", c.loadSeq)
	// trusted (`-unsafe`): the caller has declared the index in range, so the
	// capacity test and the grow block are dead weight — the null check jumps
	// straight to done. The null branch itself is KEPT: data == 0 means there is
	// no storage at all, and the store that follows would fault on a missing
	// allocation rather than on a missing bounds check. `-unsafe` removes range
	// comparisons, it does not remove allocation.
	if trusted {
		fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isnull, lAlloc, lDone)
	} else {
		fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isnull, lAlloc, lCheck)
	}

	// alloc block (case 1): malloc the default buffer, store data + cap.
	fmt.Fprintf(c.sb, "%s:\n", lAlloc)
	c.loadSeq++
	buf := fmt.Sprintf("%%vbbuf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, sizeReg)
	// Zero it for the same reason as emitBuiltinAlloc: the elements are owned
	// (e.g. []str), so the first `a[i] = v` drops the previous element and a
	// garbage %str-long there would free() an arbitrary pointer.
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", buf, sizeReg)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", buf, dg)
	c.vecHeaderStoreI64(cg, allocElems)
	// Make the freshly-allocated buffer's written element READABLE: a vec declared
	// with no capacity (nil data) has len=0, so an index write would store into the
	// new buffer but every subsequent read would still see len=0 → out of bounds →
	// the write is silently lost (the "未分配 vec option 写丢失" class). Lift len to
	// at least idxV+1 (needReg) so the slot the caller just wrote is in range.
	c.loadSeq++
	llg := fmt.Sprintf("%%vbllg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", llg, arrSlot)
	cl := c.vecHeaderLoadI64(llg)
	c.loadSeq++
	lge := fmt.Sprintf("%%vblge.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", lge, needReg, cl)
	c.loadSeq++
	lmx := fmt.Sprintf("%%vblmx.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", lmx, lge, needReg, cl)
	c.vecHeaderStoreI64(llg, lmx)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)

	// check block (case 2): a buffer exists — is there room for element idxV?
	//
	// Skipped entirely under `-unsafe` (trusted): that is the range test the
	// switch exists to remove, and the grow block it guards only exists to make
	// an out-of-range write land inside the allocation.
	// `cap > 0` is a LOAD-BEARING guard, not a sanity check. A borrowed view
	// (string -> []byte coercion) is exactly `cap == 0` with a NON-NULL data
	// pointer that aliases someone else's storage — the string's buffer. Such a
	// view must be left alone, as it always was. Growing it would malloc a fresh
	// buffer, memcpy min(len, 0) == 0 bytes, and then `free` a pointer this code
	// does not own: the source string's buffer. That is a use-after-free, and it
	// is not hypothetical — tests/tls-partial.no (`buf str` passed to
	// `tls.put-u16(buf, ...)`) traps with SIGTRAP on the very first write when
	// this guard is missing. A real vec with a non-null data pointer always has
	// cap >= 1 (push grows 1,2,4…; the fresh path allocates 1024), so cap > 0
	// separates the two cases exactly.
	//
	// Signed compare on purpose: a negative idxV must not wrap to a huge u64 and
	// request a petabyte from malloc.
	if trusted {
		// `-unsafe`: no capacity test, no grow block, no length extension. The
		// null branch above already ran, so the caller's store has real storage
		// to land in — it just may be out of range, which is the caller's claim.
		fmt.Fprintf(c.sb, "%s:\n", lDone)
		_ = v
		return
	}
	fmt.Fprintf(c.sb, "%s:\n", lCheck)
	c.loadSeq++
	posCap := fmt.Sprintf("%%vbpc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, 0\n", posCap, ci)
	c.loadSeq++
	full0 := fmt.Sprintf("%%vbfull.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", full0, needReg, ci)
	c.loadSeq++
	full := fmt.Sprintf("%%vbfull.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", full, posCap, full0)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", full, lGrow, lDone)

	// grow block (case 2): newCap = max(cap*2, need, 4); copy the live elements,
	// then free the old buffer. Freeing is safe: the elements are MOVED (a
	// shallow copy of the descriptors), not duplicated — the new array takes over
	// ownership of the same element payloads, and the vec's own drop later frees
	// only the current (new) data pointer.
	fmt.Fprintf(c.sb, "%s:\n", lGrow)
	c.loadSeq++
	dbl := fmt.Sprintf("%%vbdbl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, 2\n", dbl, ci)
	c.loadSeq++
	over := fmt.Sprintf("%%vbov.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", over, dbl, needReg)
	c.loadSeq++
	n1 := fmt.Sprintf("%%vbn1.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", n1, over, dbl, needReg)
	c.loadSeq++
	small := fmt.Sprintf("%%vbsm.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp slt i64 %s, %d\n", small, n1, vecMinCap)
	c.loadSeq++
	newCap := fmt.Sprintf("%%vbnc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %d, i64 %s\n", newCap, small, vecMinCap, n1)
	c.loadSeq++
	gsz := fmt.Sprintf("%%vbgsz.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", gsz, newCap, elemSz)
	c.loadSeq++
	gbuf := fmt.Sprintf("%%vbgbuf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", gbuf, gsz)
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", gbuf, gsz)
	// Copy min(len, cap) elements — never more than the old buffer holds.
	c.loadSeq++
	lg := fmt.Sprintf("%%vblg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lg, arrSlot)
	li := c.vecHeaderLoadI64(lg)
	c.loadSeq++
	lenOver := fmt.Sprintf("%%vblo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", lenOver, li, ci)
	c.loadSeq++
	copyN := fmt.Sprintf("%%vbcn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", copyN, lenOver, ci, li)
	c.loadSeq++
	cbytes := fmt.Sprintf("%%vbcb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", cbytes, copyN, elemSz)
	oldp := di
	c.decl("declare void @llvm.memcpy.p0i8.p0i8.i64(i8*, i8*, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", gbuf, oldp, cbytes)
	c.decl("declare void @free(i8*)")
	// Release the old buffer. Unconditional, like the other three grow sites:
	// the buffer may be an alias of a container element's storage (`x = a[0]`,
	// a field read, a map-get peel), so freeing it outright is a use-after-free
	// that the header ABI turns fatal. insertBorrowRetains retains every borrow
	// read, which is what makes this call a safe release. See emitBuiltinVecPush.
	fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", oldp)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", gbuf, dg)
	c.vecHeaderStoreI64(cg, newCap)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)

	// done block: merge point; the caller's subsequent store lands here.
	fmt.Fprintf(c.sb, "%s:\n", lDone)
	_ = v
}

// ensureStrLongBuffer makes a `s[i] = x` store safe for the %str-long at arrSlot.
// There are two cases, mirroring ensureVecBuffer:
//
//   - null data (case 1): a string declared with no capacity, or a moved-from /
//     dropped buffer — malloc a default-capacity buffer so the store never writes
//     through a null i8*.
//
//   - non-null data (case 2, the growth guard): the buffer exists but is too
//     small for element idxV — i.e. idxV+1 > cap. A write at that index would
//     land PAST the allocated buffer: a heap-buffer-overflow / use-after-free of
//     adjacent heap memory. This is the "%str-long 下標寫無增長護欄" memory-safety
//     gap. We realloc to max(cap*2, idxV+1), copy the live bytes, and free the
//     old buffer — exactly like ensureVecBuffer's grow block.
//
// Both cases size the buffer to at least idxV+1 bytes, so the subsequent
// `getelementptr i8, i8* d, i64 idxV` (see elemAddrRaw) is always in range.
//
// Borrowed views (cap == 0, non-null data aliasing someone else's storage, e.g.
// a string -> []byte coercion) are LEFT ALONE: we must not grow or free a buffer
// the source string still owns. The `cap > 0` guard in the check block makes the
// grow apply only to owned buffers; cap == 0 falls straight through to done.
func (c *codegen) ensureStrLongBuffer(arrSlot string, v ValueID, idxV, elemT string) {
	const strDefaultCap = int64(1024)
	const strMinCap = int64(4)
	_ = elemT
	_ = v

	// need = idxV + 1 bytes at minimum.
	c.loadSeq++
	needReg := fmt.Sprintf("%%slbn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = add i64 %s, 1\n", needReg, idxV)

	// Load data (field 2) and cap (field 1) once so they dominate every branch
	// below.
	c.loadSeq++
	dg := fmt.Sprintf("%%slbdg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", dg, arrSlot)
	c.loadSeq++
	di := fmt.Sprintf("%%slbdi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", di, dg)
	c.loadSeq++
	cg := fmt.Sprintf("%%slbcg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 1\n", cg, arrSlot)
	ci := c.strHeaderLoadI64(cg)

	// null data -> allocate (case 1); non-null -> check for growth (case 2).
	c.loadSeq++
	isnull := fmt.Sprintf("%%slbnl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i8* %s, null\n", isnull, di)
	c.loadSeq++
	lAlloc := fmt.Sprintf("slbA.%d", c.loadSeq)
	lCheck := fmt.Sprintf("slbC.%d", c.loadSeq)
	lGrow := fmt.Sprintf("slbG.%d", c.loadSeq)
	lDone := fmt.Sprintf("slbD.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isnull, lAlloc, lCheck)

	// alloc block (case 1): malloc max(default, need), store data + cap.
	fmt.Fprintf(c.sb, "%s:\n", lAlloc)
	c.loadSeq++
	overDefault := fmt.Sprintf("%%slbo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %d\n", overDefault, needReg, strDefaultCap)
	c.loadSeq++
	sizeReg := fmt.Sprintf("%%slbs.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %d\n", sizeReg, overDefault, needReg, strDefaultCap)
	c.loadSeq++
	buf := fmt.Sprintf("%%slbbuf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, sizeReg)
	// Zero it: the bytes are owned, so a fresh buffer starts clean exactly like
	// the vec path (a %str-long element that aliases a garbage pointer would
	// free() an arbitrary address on drop).
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", buf, sizeReg)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", buf, dg)
	c.strHeaderStoreI64(cg, sizeReg)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)

	// check block (case 2): an owned buffer (cap > 0) that is too small for
	// element idxV must grow. A borrowed view (cap == 0) or an in-range write is
	// left alone — growing a borrowed view would free a buffer the source still
	// owns (UAF).
	fmt.Fprintf(c.sb, "%s:\n", lCheck)
	c.loadSeq++
	posCap := fmt.Sprintf("%%slbpc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, 0\n", posCap, ci)
	c.loadSeq++
	full0 := fmt.Sprintf("%%slbf0.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", full0, needReg, ci)
	c.loadSeq++
	full := fmt.Sprintf("%%slbf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", full, posCap, full0)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", full, lGrow, lDone)

	// grow block (case 2): newCap = max(cap*2, need, strMinCap); copy the live
	// bytes, then free the old buffer. Freeing is safe: the bytes are MOVED (a
	// shallow copy of the payload), not duplicated — the new buffer takes over
	// ownership of the same character data, and the %str-long's own drop later
	// frees only the current (new) data pointer. This is the %str-long sibling of
	// ensureVecBuffer's grow block.
	fmt.Fprintf(c.sb, "%s:\n", lGrow)
	c.loadSeq++
	dbl := fmt.Sprintf("%%slbdl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, 2\n", dbl, ci)
	c.loadSeq++
	ovr := fmt.Sprintf("%%slbov.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", ovr, dbl, needReg)
	c.loadSeq++
	// NOTE: prefix must NOT be a digit-extension of another `slb*` name.
	// `slbn1` would collide with `slbn`+`1...` (e.g. `slbn`+`1963` ==
	// `slbn1`+`963` == "slbn1963"), which is exactly the base32.no
	// "multiple definition of local value" regression. Use `slbw` ("w" for
	// the new width) so the textual boundary is unambiguous.
	n1 := fmt.Sprintf("%%slbw.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", n1, ovr, dbl, needReg)
	c.loadSeq++
	sm := fmt.Sprintf("%%slbsm.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp slt i64 %s, %d\n", sm, n1, strMinCap)
	c.loadSeq++
	newCap := fmt.Sprintf("%%slbnc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %d, i64 %s\n", newCap, sm, strMinCap, n1)
	c.loadSeq++
	gbuf := fmt.Sprintf("%%slbgb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", gbuf, newCap)
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", gbuf, newCap)
	// Copy min(len, cap) live bytes — never more than the old buffer holds.
	c.loadSeq++
	lg := fmt.Sprintf("%%slblg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 0\n", lg, arrSlot)
	li := c.strHeaderLoadI64(lg)
	c.loadSeq++
	lenOver := fmt.Sprintf("%%slblo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", lenOver, li, ci)
	c.loadSeq++
	copyN := fmt.Sprintf("%%slbcn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", copyN, lenOver, ci, li)
	c.decl("declare void @llvm.memcpy.p0i8.p0i8.i64(i8*, i8*, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", gbuf, di, copyN)
	c.decl("declare void @free(i8*)")
	// Release the old buffer. It is an @nolang_rc_alloc block (string literal,
	// with-cap, concat, clone all allocate through it), so @nolang_free's
	// refcount check passes; a borrowed view (cap==0) never reaches here.
	fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", di)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", gbuf, dg)
	c.strHeaderStoreI64(cg, newCap)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)

	// done block: merge point; the caller's subsequent store lands here.
	fmt.Fprintf(c.sb, "%s:\n", lDone)
}

// elemTypeOfReceiver returns the LLVM *element* type for indexing/store into a
// slice/array/str receiver. The byte-addressed backing store of a %vec (slice)
// or %str-long means the element type is the slice's declared element — i8 for
// []byte, i64 for []i64 — and NEVER the value being stored or the destination
// variable's type. Writing d0:i64 into a []byte must store ONE byte (truncating
// to i8) at offset i; using the value's i64 type would instead store 8 bytes at
// offset i*8 and overrun the array (the AES stack-corruption crash).

// vecElemTypeID returns the MIR TypeID of the ELEMENT of a slice-typed value —
// the `T` of a `[]T`. vecDeepClone needs it to pick (and emit) the right
// deep-copy helper. NoType means "unknown"; callers must then keep their
// previous behaviour rather than guess, because guessing produces IR that
// compiles and runs but walks a buffer at the wrong stride.
func (c *codegen) vecElemTypeID(v ValueID) TypeID {
	ty := c.mirTypeOfValue(v)
	if ty == nil || ty.Kind != KindSlice || ty.Elem == NoType {
		return NoType
	}
	return ty.Elem
}

// arrayElemTypeID extracts the element TypeID from a fixed-array MIR value.
// Returns NoType when the value is nil or its type is not KindArray.
func (c *codegen) arrayElemTypeID(v ValueID) TypeID {
	val := c.mod.Value(v)
	if val == nil {
		return NoType
	}
	t := c.mod.Type(val.Type)
	if t == nil || t.Kind != KindArray {
		return NoType
	}
	return t.Elem
}

func (c *codegen) elemTypeOfReceiver(recv ValueID) string {
	if val := c.mod.Value(recv); val != nil {
		if t := c.mod.Type(val.Type); t != nil {
			return c.elemLTOfType(t)
		}
	}
	return "i8"
}

// optionElemRawOfContainer returns the payload spelling (`T` of `?T`) of a
// container whose elements are options — `str` for `[]?str` — or "" when the
// container is not a `[]?T` / `[N]?T`.
//
// It exists because the LLVM element type of every option is the untyped
// `%option`, so emitIndexStore cannot tell `?str` from `?[]i64` from it, while
// the tag-guarded drop/clone helpers it must call are keyed by the payload
// spelling (see optDropName / optCloneName). The MIR element type is the only
// place that still knows.
func (c *codegen) optionElemRawOfContainer(recv ValueID) string {
	et := NoType
	if t := c.mirTypeOfValue(recv); t != nil {
		switch t.Kind {
		case KindSlice, KindArray:
			et = t.Elem
		}
	}
	if et == NoType {
		return ""
	}
	return optionElemRaw(c.mod.Type(et))
}

// mirTypeOfValue resolves a value's MIR type through the same two channels
// c.ptype uses (the current function's LocalTypes table first, then the value's
// own recorded Type). elemTypeOfReceiver only consults the latter, which is not
// enough to decide whether a receiver is a `str`: LocalTypes is where the
// declared type of a local lives, and a receiver whose Value.Type is the
// element type of a container would otherwise be misclassified.
func (c *codegen) mirTypeOfValue(v ValueID) *Type {
	if v == NoVal {
		return nil
	}
	if c.cf != NoFunc {
		if f := c.mod.Func(c.cf); f != nil {
			if t, ok := f.LocalTypes[v]; ok {
				if ty := c.mod.Type(t); ty != nil {
					return ty
				}
			}
		}
	}
	if val := c.mod.Value(v); val != nil {
		return c.mod.Type(val.Type)
	}
	return nil
}

// isStrReceiver reports whether v is a `str` (the code-point indexed string).
// `txt` has its own receiver test (isTxtReceiver): reads are code-point
// indexed the same way, but WRITES diverge — str[i]=v stays byte addressed
// while txt[i]=v re-encodes UTF-8 in place (see emitTxtCpPut).
func (c *codegen) isStrReceiver(v ValueID) bool {
	ty := c.mirTypeOfValue(v)
	return ty != nil && ty.Raw == "str"
}

// isTxtReceiver reports whether v is a `txt` (the fixed 256-byte inline
// string: { [255 x i8] data, i8 len }). txt[i] reads decode the code point at
// CODE POINT index i, like str.
func (c *codegen) isTxtReceiver(v ValueID) bool {
	ty := c.mirTypeOfValue(v)
	return ty != nil && ty.Raw == "txt"
}

// strHeaderOf materializes the (data, len) pair of a `str` receiver: `len` is
// the BYTE length (field 0 of %str-long), which is what @nolang.utf8_* expect.
// Returns ("", "") when the receiver has no slot.
func (c *codegen) strHeaderOf(v ValueID) (data, byteLen string) {
	slot := c.valSlot[v]
	if slot == "" {
		return "", ""
	}
	rv := c.treg("srx")
	fmt.Fprintf(c.sb, "  %s = load %%str-long, %%str-long* %s\n", rv, slot)
	l := c.strLenI64(rv)
	d := c.treg("srd")
	fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", d, rv)
	return d, l
}

// txtHeaderOf materializes the (data, lenPtr, byteLen) triple of a `txt`
// receiver: field 0 of %txt is the inline [255 x i8] buffer (its address IS
// the data pointer — no bitcast needed), field 1 is the BYTE length stored as
// an i8. The len POINTER is returned alongside so writes (utf8_cp_put) can
// update the length in place.
func (c *codegen) txtHeaderOf(v ValueID) (data, lenPtr, byteLen string) {
	slot := c.valSlot[v]
	if slot == "" {
		return "", "", ""
	}
	return c.txtHeaderOfSlot(slot)
}

// txtHeaderOfSlot is txtHeaderOf over an already-resolved %txt* slot, so the
// index-store path (which may have projected arrSlot to the real container
// address) can share the same addressing sequence.
func (c *codegen) txtHeaderOfSlot(slot string) (data, lenPtr, byteLen string) {
	data = c.treg("txd")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", data, slot)
	lenPtr = c.treg("txlp")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lenPtr, slot)
	l8 := c.treg("txl8")
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", l8, lenPtr)
	byteLen = c.treg("txl")
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", byteLen, l8)
	return data, lenPtr, byteLen
}

// elemLTOfType is the type-driven half of elemTypeOfReceiver, split out so an
// option can recurse into its own element (see the KindOption case).
func (c *codegen) elemLTOfType(t *Type) string {
	switch t.Kind {
	case KindChan:
		// chan[T] as an ELEMENT (e.g. `?chan[i64]`, `[]chan[i64]`): the stored
		// word is the handle itself, so the stride is one machine word. The
		// ring's payload stride is a RUNTIME property (the control block's
		// elemsize field), never a compile-time one.
		return "i64"
	case KindOption:
		// `?[]T` / `?str` — an option wrapping a container. The element width
		// is that of the INNER container, not of the option header: falling
		// through to the "i8" default made `v[i]` on a `?[]i64` load a single
		// BYTE of the backing store, so `v[0]` happened to read 10 (the low
		// byte of element 0) while `v[1]` read 0 (byte 1 of element 0) instead
		// of 20. Indexing goes through elemAddr's option peel, so only the
		// element width was missing.
		if t.Elem != NoType {
			if et := c.mod.Type(t.Elem); et != nil {
				return c.elemLTOfType(et)
			}
		}
	case KindSlice, KindArray:
		if t.Elem != NoType {
			if et := c.mod.Type(t.Elem); et != nil {
				return c.llvmTypeOf(et)
			}
		}
		// Fallback: derive the element type from the raw string when Elem
		// is missing (some array types in the table lack it). Mirrors
		// elementTypeOf's defensive path so the backing-store element width
		// is correct (i64 for [128]i64, i8 for [512]byte) instead of the
		// default i8, which would overrun non-byte arrays.
		if at := t.T; at != nil && at.Elem != nil {
			if et := c.mod.Type(c.mod.internType(at.ElemRaw())); et != nil {
				return c.llvmTypeOf(et)
			}
		}
		return "i8"
	case KindStr:
		return "i8"
	}
	return "i8"
}

func (c *codegen) emitIndex(inst *Inst) error {
	arrT, _ := c.ptype(inst.Args[0])
	// `str[i]` reads the i-th CODE POINT (docs/docs/lang/str.md), not the i-th
	// byte. A str is {len(bytes), cap, i8* data}, so a byte load would hand back
	// a UTF-8 fragment: `'héllo'[1]` returned 195 (0xC3, the lead byte of `é`)
	// instead of 233 (U+00E9). Route str receivers through @nolang.utf8_cp_at,
	// which walks whole sequences. Out-of-range reads yield -1 rather than
	// reading past the malloc'd buffer (the old byte load produced garbage).
	//
	// `s[i] = v` (emitIndexStore) stays BYTE addressed on purpose: std builds
	// strings byte by byte (`s[1] = 0x80 | …` in str.replace-char /
	// char.to-str), and a code-point write would have to re-encode and possibly
	// grow the string. See docs/docs/lang/str.md, "寫入仍為位元組級".
	//
	// `txt[i]` reads the same contract — the code point at CODE POINT index i,
	// -1 out of range — via @nolang.utf8_cp_at over the inline buffer. Unlike
	// str, `txt[i] = v` is ALSO code-point indexed (emitTxtCpPut re-encodes and
	// shifts within the 255-byte cap); builders that need raw byte access use
	// the .byte / set-byte pair.
	if c.isStrReceiver(inst.Args[0]) {
		return c.emitStrCpIndex(inst)
	}
	if c.isTxtReceiver(inst.Args[0]) {
		return c.emitTxtCpIndex(inst)
	}
	elemT := c.elemTypeOfReceiver(inst.Args[0])
	dstT, _ := c.ptype(inst.Dst)
	arrSlot := c.valSlot[inst.Args[0]]
	if arrSlot == "" {
		return i18n.Errorf("163t4p8g", "index slot: value id %d (type %s) has no slot in func %d; elemT=%s", inst.Args[0], arrT, c.cf, elemT)
	}
	_, idxV := c.loadVal(inst.Args[1])
	idxVT, _ := c.ptype(inst.Args[1])
	idxV = c.coerceIndex(inst.Args[1], idxVT, idxV)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		dt, _ := c.ptype(inst.Dst)
		return c.failAbort(inst, codegenTraceID, "index result has no slot in func %s (dst=%d type=%s) arrT=%s elemT=%s", c.fname[c.cf], inst.Dst, dt, arrT, elemT)
	}
	ep := c.elemAddr(inst.Args[0], arrSlot, idxV, arrT, elemT)
	// A tagged enum is stored inline, but a live variant may own a str or vec.
	// Safe indexing wraps the loaded enum in an owning ?T; a shallow load would
	// make the option destructor free payload storage still owned by the
	// container. Clone the live variant directly into the result slot, just as
	// vecDeepClone does for a copied vector of enums.
	if dstT == elemT {
		if ei := c.taggedEnumByLLVM(elemT); ei != nil && c.mod.enumPayloadCloneable(c.taggedEnumTypeByLLVM(elemT)) {
			c.emitEnumCloneHelper(ei, elemT)
			fmt.Fprintf(c.sb, "  call void @%s(%s* %s, %s* %s)\n",
				enumCloneName(elemT), elemT, dstSlot, elemT, ep)
			return nil
		}
	}
	c.loadSeq++
	lv := fmt.Sprintf("%%lx.%d", c.loadSeq)
	// `!noalias !1`: the element buffer never overlaps the %vec header, so
	// this load cannot observe a `len`/`cap`/`data` write. Paired with the
	// `!alias.scope !1` on vecHeaderLoadI64 / vecLoadData, it is what lets
	// LICM hoist a loop-invariant `len` out of a loop that only READS elements.
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s, !noalias !3\n", lv, elemT, elemT, ep)
	// Owned element types (%str-long) must be DEEP CLONED on read, not just
	// shallow-copied: `s = arr[i]` loads the {len,cap,data} triple, which
	// SHARES the heap buffer with arr[i]. When `s` goes out of scope it is
	// dropped (@str_free frees the data pointer), leaving arr[i] with a
	// dangling pointer. The next read of arr[i] passes garbage to @str_cmp /
	// @str_eq, producing wrong results or crashes. This mirrors the write
	// side (emitIndexStore) which already calls @str_clone on assignment.
	//
	// diff-debug.no was the canonical victim: `s = lines2[i]` inside an
	// eprint('{s}') loop shared the buffer, the drop freed it, and the
	// subsequent diff-engine-lcs compared against dangling strings → every
	// `compare == 0` was false → the DP table stayed all zeros → segfault
	// on backtracking.
	if elemT == "%str-long" && dstT == "%str-long" {
		c.loadSeq++
		cl := fmt.Sprintf("%%ixc.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %s @str_clone(%s %s)\n", cl, elemT, elemT, lv)
		lv = cl
	}
	// Coerce the loaded element to the destination variable's type (e.g. i8 ->
	// i64 for `x = slice[i]` where x is i64). The EXTENSION DIRECTION comes from
	// the element's provenance, not from its LLVM width: `[]i8` sign-extends
	// (-9 stays -9) while `[]byte`/`[]u8` zero-extend (0x80 is 128). Before
	// provenance existed both were forced through an unconditional i8 zext, so
	// reading -9 out of a `[]i8` produced 247.
	if cv := c.coerceIndexElem(inst.Dst, elemT, lv, dstT); cv != "" {
		lv = cv
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, lv, dstT, dstSlot)
	return nil
}

// emitUtf8At lowers OpUtf8At: the code point that starts at the BYTE offset in
// Args[1] of the str in Args[0]. The `for c <- s` lowering keeps a byte cursor
// and advances it by the decoded code point's width, so this is the one O(1)
// step of an O(n) traversal — unlike `s[i]`, which has to scan from the start
// of the buffer to reach code point i.
func (c *codegen) emitUtf8At(inst *Inst) error {
	dstT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "utf8-at result has no slot in func %d (dst=%d)", c.cf, inst.Dst)
	}
	data, byteLen := c.strHeaderOf(inst.Args[0])
	if data == "" {
		return c.failAbort(inst, codegenTraceID, "utf8-at receiver has no slot in func %d", c.cf)
	}
	offT, offV := c.loadVal(inst.Args[1])
	offV = c.coerceInt(offV, offT, "i64")
	cp := c.treg("uac")
	fmt.Fprintf(c.sb, "  %s = call i64 @nolang.utf8_at(i8* %s, i64 %s, i64 %s)\n", cp, data, byteLen, offV)
	if cv := c.coerce("i64", cp, dstT); cv != "" {
		cp = cv
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, cp, dstT, dstSlot)
	return nil
}

// emitStrCpIndex lowers the READ form `s[i]` on a str receiver: the code point
// at CODE POINT index i, as an i64 (nolang `char`). -1 for an out-of-range
// index. The receiver's index operand is already i64 (coerceIndex has run at
// every call site, and the lowerer types the index slot i64), so the value is
// passed straight through.
//
// Cost: O(i) — the helper scans forward from the start of the buffer. For a
// string proven ASCII that scan is one byte per code point; for a multi-byte
// string it is one sequence per code point. `for c <- s` (OpUtf8At over a byte
// cursor) is the O(n) traversal and should be preferred inside loops — the same
// guidance docs/docs/lang/str.md gives, and what `no vet` warns about.
func (c *codegen) emitStrCpIndex(inst *Inst) error {
	dstT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		dt, _ := c.ptype(inst.Dst)
		return c.failAbort(inst, codegenTraceID, "str index result has no slot in func %s (dst=%d type=%s)", c.fname[c.cf], inst.Dst, dt)
	}
	data, byteLen := c.strHeaderOf(inst.Args[0])
	if data == "" {
		return c.failAbort(inst, codegenTraceID, "str index receiver has no slot in func %d", c.cf)
	}
	_, idxV := c.loadVal(inst.Args[1])
	idxVT, _ := c.ptype(inst.Args[1])
	idxV = c.coerceIndex(inst.Args[1], idxVT, idxV)
	cp := c.treg("scp")
	fmt.Fprintf(c.sb, "  %s = call i64 @nolang.utf8_cp_at(i8* %s, i64 %s, i64 %s)\n", cp, data, byteLen, idxV)
	if cv := c.coerce("i64", cp, dstT); cv != "" {
		cp = cv
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, cp, dstT, dstSlot)
	return nil
}

// emitTxtCpIndex lowers the READ form `t[i]` on a txt receiver: the code point
// at CODE POINT index i (same contract as str, see emitStrCpIndex), decoded
// over the inline [255 x i8] buffer. -1 for an out-of-range index.
func (c *codegen) emitTxtCpIndex(inst *Inst) error {
	dstT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		dt, _ := c.ptype(inst.Dst)
		return c.failAbort(inst, codegenTraceID, "txt index result has no slot in func %s (dst=%d type=%s)", c.fname[c.cf], inst.Dst, dt)
	}
	data, _, byteLen := c.txtHeaderOf(inst.Args[0])
	if data == "" {
		return c.failAbort(inst, codegenTraceID, "txt index receiver has no slot in func %d", c.cf)
	}
	_, idxV := c.loadVal(inst.Args[1])
	idxVT, _ := c.ptype(inst.Args[1])
	idxV = c.coerceIndex(inst.Args[1], idxVT, idxV)
	cp := c.treg("tcp")
	fmt.Fprintf(c.sb, "  %s = call i64 @nolang.utf8_cp_at(i8* %s, i64 %s, i64 %s)\n", cp, data, byteLen, idxV)
	if cv := c.coerce("i64", cp, dstT); cv != "" {
		cp = cv
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstT, cp, dstT, dstSlot)
	return nil
}

// emitTxtCpPut lowers the WRITE form `t[i] = v` on a txt receiver: encode the
// code point v at CODE POINT index i, shifting the trailing bytes by the width
// delta inside the 255-byte buffer (bytes that no longer fit are dropped, a
// write whose own encoding cannot fit is dropped entirely). DIVERGES from
// str[i] = v, which stays byte addressed — txt is a fixed-size builder whose
// length field utf8_cp_put maintains, so builders that need raw byte access
// go through the set-byte builtin instead of this path.
func (c *codegen) emitTxtCpPut(arrSlot, idxV, valT, valV string) error {
	data, lenPtr, _ := c.txtHeaderOfSlot(arrSlot)
	cpV := valV
	if valT != "i64" {
		if cv := c.coerce(valT, valV, "i64"); cv != "" {
			cpV = cv
		} else if valT != "" && !isScalarLLVM(valT) {
			msg := fmt.Sprintf("index-store of a '%s' value into a 'txt' code-point slot — no conversion exists", valT)
			return c.failAbort(nil, codegenTraceID, "%s", msg)
		}
	}
	fmt.Fprintf(c.sb, "  call void @nolang.utf8_cp_put(i8* %s, i8* %s, i64 %s, i64 %s)\n", data, lenPtr, idxV, cpV)
	return nil
}

// emitIndexStore lowers `a[i] = v`: compute the element address via GEP and store
// v there. For owned element types the previous element is dropped first, then
// the incoming value is deep-cloned so the source retains independent ownership.
func (c *codegen) emitIndexStore(inst *Inst) error {
	arrT, _ := c.ptype(inst.Args[0])
	// The element type is the receiver's declared element (i8 for []byte), NOT the
	// value's type — writing a wider value into a byte slice must truncate to one
	// byte (see elemTypeOfReceiver). Using the value's type here stores 8 bytes
	// per index and overruns the array.
	elemT := c.elemTypeOfReceiver(inst.Args[0])
	// For a container OF OPTIONS (`[]?T` / `[N]?T`) the LLVM element type is the
	// payload-keyed `%option_<key>`, so the tag-guarded drop/clone helpers —
	// which are keyed by the PAYLOAD spelling — cannot be resolved from the
	// element spelling alone. Recover the payload (`str` for `?str`) from the
	// container's MIR element type.
	optElemRaw := ""
	if isOptionType(elemT) {
		optElemRaw = c.optionElemRawOfContainer(inst.Args[0])
	}
	valT, valV := c.loadVal(inst.Args[2])
	// `[]txt` / `[N]txt` element written from a str: materialize a real %txt.
	// coerce() has no %str-long -> %txt case (different layouts), so the store
	// below emitted `store %txt %str-long_value` and opt-verify rejected the
	// module:
	//   r []txt ; r.push('aaaa') ; r[0] = 'cccc'
	//   -> "'%lvN' defined with type '%str-long' but expected '%txt'"
	if elemT == "%txt" && valT == "%str-long" {
		valV = c.txtValueFromStr(valV)
		valT = "%txt"
	}
	// The mirror: a `[]str` / `[N]str` element written from a `txt` VALUE. The
	// store below is typed by `elemT`, so it emitted
	//   store %str-long %txt_value, %str-long* %ep
	// -> opt-verify: "'%lv31' defined with type '%txt' but expected '%str-long'".
	// Convert to an OWNED %str-long (@str_from_const mallocs, so the element does
	// not borrow the txt's inline buffer, which dies with the txt).
	if elemT == "%str-long" && valT == "%txt" {
		valV = c.strValueFromTxtValue(valV)
		valT = "%str-long"
	}
	// Fixed-array RHS written into a SLICE ELEMENT (`ss[0] = b` with
	// `ss [][]i64` and `b [2]i64`): the same [N x T] -> %vec coercion the
	// struct-field store applies (see emitSetField). Every slice is the same
	// 24-byte %vec header, so the raw array value would be written straight into
	// the element slot and opt-verify rejects it: "'[2 x i64]' defined with type
	// ... but expected '%vec = type { i32, i32, ptr }'" (measured). Coerce with
	// the same sink — a heap-owned copy for trivially-copyable elements, a
	// deep-clone otherwise — so the element really owns its buffer.
	if elemT == "%vec" && strings.HasPrefix(valT, "[") {
		if rs := c.valSlot[inst.Args[2]]; rs != "" {
			valV = c.vecFromArraySink(valT, rs, c.arrayElemTypeID(inst.Args[2]))
			valT = "%vec"
		}
	}
	// Refuse any other element/value pair that no conversion can bridge. `coerce`
	// handles integer/float conversions only and returns "" otherwise, while the
	// store is typed by `elemT` — so a `str` or `txt` written into an i64 element
	// emitted `store i64 %str-long_value`:
	//   a []i64 = [1,2,3] ; a[0] = 'abc'
	//   -> "'%lv10' defined with type '%str-long' but expected 'i64'"
	//   a[0] = t          ; t is a txt
	//   -> "'%lv18' defined with type '%txt' but expected 'i64'"
	// Same family as the argument-marshalling guards: `no vet` reports 0 errors
	// (element assignment types are not checked) and only `no run` fails, with an
	// internal opt-verify dump. `%vec`/`%str-long` are excluded on both sides —
	// they USED to be layout-identical 24-byte triples, but %str-long is now
	// 16 bytes, so any GEP-based reinterpretation between the two is invalid — and
	// `%option` is excluded because a store into a `[]?T` element is auto-wrapped
	// during lowering.
	// The ONE legitimate cross-type pair is a `str` value written into a BYTE
	// element — the `valT == "%str-long" && elemT == "i8"` branch below takes its
	// first byte (`b[0] = 'a'` -> 97). Everything else that reaches the store
	// with a type `coerce` cannot bridge is a genuine mismatch.
	strIntoByteElem := valT == "%str-long" && elemT == "i8"
	// A `[]str` / `[N]str` element written from a SCALAR — `ss[0] = 42`, or an
	// array literal of ints landing in a `[]str` field (`box { v []str }` ;
	// `b.v = [1,2,3]`, whose literal is typed `[3]i64`). `coerce` cannot bridge
	// i64 -> %str-long, so the store went out as `store %str-long <i64>` and
	// opt-verify rejected the module:
	//   '%lv19' defined with type 'i64' but expected '%str-long = type { i64, i64, ptr }'
	// The general check below deliberately keeps `%str-long` elements out of its
	// exclusions (a `%txt` source is converted just above), so scalars need this
	// clause of their own.
	if elemT == "%str-long" && valT != "" && valT != "%str-long" && valT != "%txt" &&
		!isOptionType(valT) && isScalarLLVM(valT) {
		msg := fmt.Sprintf("index-store of a '%s' value into a '%s' element — no conversion exists", valT, elemT)
		return c.failAbort(inst, codegenTraceID, "%s", msg)
	}
	if valT != "" && elemT != "" && valT != elemT && !strIntoByteElem &&
		!isOptionType(valT) && !isOptionType(elemT) &&
		valT != "%vec" && elemT != "%vec" && elemT != "%str-long" &&
		(isAggregateLLVM(valT) || isAggregateLLVM(elemT)) {
		msg := fmt.Sprintf("index-store of a '%s' value into a '%s' element — no conversion exists", valT, elemT)
		return c.failAbort(inst, codegenTraceID, "%s", msg)
	}
	// Ownership of the OVERWRITTEN slot is determined by the ELEMENT type we are
	// writing INTO, not the value's type. A char/byte buffer (i8) is not owned,
	// so storing into it must NOT emit @str_free on an i8 as if it were a
	// %str-long — that previously both freed an i8 and fed a %str-long value
	// straight into a `store i8` (opt rejected it: "defined with type
	// '%str-long' but expected 'i8'"). Strings, vectors, options, and tagged
	// enums with heap-owning variants get a drop of the previous content.
	elemEnumType := c.taggedEnumTypeByLLVM(elemT)
	elemEnumOwned := elemEnumType != nil && c.mod.enumPayloadFreeable(elemEnumType)
	elemOwned := elemT == "%str-long" || elemT == "%vec" || isOptionType(elemT) || elemEnumOwned
	// STRUCT ELEMENT with inline owned leaves: cloneStructElemLeaves deep-copies
	// the incoming value's leaves AFTER the store, so the overwritten element's
	// leaves must be released BEFORE it — clone and drop must walk the same
	// shape, exactly like vecDeepFree / emitStructDropHelper do for container
	// drops. Without this `local[1]: { ok -> it = alt }` overwrote the old
	// element's cloned str leaf and leaked it on every run (LSan 20 B after the
	// rebind drop fix; the same shape is a heap-use-after-free on official
	// v0.4.84). Gated on StructHasOwnedLeafFields — cloneStructElemLeaves'
	// exact gate; pointer-field structs have their own clone walk.
	// NOLANG_FIX_INDEXSTORE_STRUCT_DROP=0 restores the old shape for A/B.
	elemStructKey := ""
	elemStructOwned := false
	if !elemOwned && indexStoreStructDropFix && elemT != "" {
		if key := c.structKeyOfLLVM(elemT); key != "" && !isBuiltinContainerLT(elemT) &&
			c.mod.StructHasOwnedLeafFields(key) {
			elemStructKey = key
			elemStructOwned = true
		}
	}
	arrSlot := c.valSlot[inst.Args[0]]
	if arrSlot == "" {
		return c.failAbort(inst, codegenTraceID, "index-store of value with no slot in func %d", c.cf)
	}
	// Lvalue projection: `a[i] = v` where `a` is itself a field read
	// (`self.pool.nodes[i] = x`) or an element read — the alloca holds a COPY of
	// the container, so storing through it would be lost. Write through the
	// real container address instead.
	if p, ptid, projected := c.lvalueAddrOf(inst.Args[0], inst); projected && p != "" && os.Getenv("NOLANG_LV_INDEX") == "" {
		if pt := c.mod.Type(ptid); pt != nil {
			arrSlot = p
			arrT = c.llvmTypeOf(pt)
		}
	}
	_, idxV := c.loadVal(inst.Args[1])
	idxVT, _ := c.ptype(inst.Args[1])
	idxV = c.coerceIndex(inst.Args[1], idxVT, idxV)
	// An empty slice (declared with no capacity) is zero-initialized to
	// {len=0,cap=0,data=0}; a direct `buf[i] = x` would store through a null data
	// pointer and crash. Legacy allocates a real backing buffer for an empty []byte,
	// so we do the same lazily here: if the buffer is null, malloc a default one
	// (only when actually written, to avoid wasting memory / leaking on slices that
	// are only ever grown via push).
	//
	// CRITICAL ORDERING: this MUST run before elemAddr (below), because elemAddr
	// captures the current (possibly null) data pointer into the element address.
	// Allocating the buffer afterwards would leave the captured address pointing at
	// the old null location, and the store would still segfault.
	// ── Fast path: in-bounds store into a %vec of non-owning elements ────────
	//
	// ensureVecBuffer exists to make an OUT-OF-BOUNDS `v[i] = x` safe (it is the
	// fix for the push+insert heap overflow documented above), but it runs on
	// EVERY store: ~12 instructions across five basic blocks plus two malloc
	// paths, followed by emitExtendLen's len = max(len, idx+1).
	//
	// MEASURED, AND SMALLER THAN IT LOOKS: hoisting this off the hot path moved
	// the noleetcode bench by ~0 (insertion sort 27.1 -> 26.8 ms). LLVM already
	// amortises the capacity test, so the win here is structural rather than
	// wall-clock: the growth code becomes cold, and the `idx < len` proof this
	// establishes is what P3's range analysis will later consume. The change is
	// kept because it costs one predictable branch and removes the last reason
	// `len` has to be re-read after every store.
	//
	// The guard below sends the common case straight to the store: `idx` inside
	// the CURRENT length. Everything else — append at len, extension past len, a
	// fresh/null buffer — takes exactly the old path, so no semantics change.
	//
	// 🔴 THE GUARD USED TO BE `idx < len && len <= cap`. The second half is gone
	// ON PURPOSE, and the reason is a rule, not a measurement: **`len <= cap` is
	// an invariant of every `len` assignment, not a per-store test.**
	//
	// It used to be load-bearing because `[]t.insert` wrote `.len = cur + 1`
	// BEFORE `.[cur] = val` to spare the caller from reserving capacity. At that
	// moment `len == cap + 1` while the buffer held only `cap` elements: `idx <
	// len` was true and the element did NOT exist. Dropping the test then took
	// `tests/mem-safety/vec-insert-capacity.no` from green to a bus error.
	//
	// That spelling is gone. `[]t.insert` now writes the element FIRST and lets
	// the store raise `len` (idx == len takes the slow path below, which grows the
	// buffer and extends the length in one step — see src/std/vec.no), and
	// `ensureContainerStorageForLen` refuses to publish a `len` that the buffer
	// cannot hold. So a store that observes `idx < len` is looking at an element
	// that really exists, and paying a second compare against `cap` on every
	// element write buys nothing but a load of field 1.
	//
	// The same rule covers borrowed views (string -> []byte coercion: cap == 0
	// with a non-null data pointer aliasing someone else's storage): their `len`
	// never exceeds the source string's, so `idx < len` is inside the real
	// buffer. They used to be routed to the slow path by `len <= cap`; now they
	// store directly, which is what the view is for.
	vecFast := false
	if arrT == "%vec" && inst.InBounds {
		// PROVEN in range (`hir.FlagInBounds`): emit nothing. Not a range test,
		// not a capacity test, not a grow block, not a len extension, and not
		// even the null-data allocation — because a proven subscript is inside
		// the CURRENT length, and a vec whose length is greater than a
		// non-negative index necessarily HAS a buffer. This is precisely the
		// bargain a proven READ already gets: `v[i]` with `i < len` compiles to a
		// bare load with no null check, no test, nothing. Making the write pay
		// for a check the read does not is the asymmetry this branch removes.
		vecFast = true
	} else if arrT == "%vec" && NoBoundsCheck() {
		// `-unsafe`: the index is TRUSTED but not proven, so `i < len` is not a
		// fact we hold — an index beyond len on a never-allocated vec is
		// reachable, and storing through it would fault. Keep the null-data
		// allocation (see ensureVecBuffer); drop the capacity test, the grow
		// block and the len extension.
		//
		// Deliberately a DIFFERENT branch from `inst.InBounds`: the distinction
		// is "proven" vs "assumed", not "read" vs "write".
		c.ensureVecBuffer(arrSlot, inst.Args[0], idxV, elemT, true)
		vecFast = true
	} else if arrT == "%vec" && !elemOwned && !elemStructOwned && optElemRaw == "" {
		c.loadSeq++
		lg := fmt.Sprintf("%%vflg.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lg, arrSlot)
		ln := c.vecHeaderLoadI64(lg)
		c.loadSeq++
		inb := fmt.Sprintf("%%vfin.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, %s\n", inb, idxV, ln)
		grow := fmt.Sprintf("vfg.%d", c.loadSeq)
		ok := fmt.Sprintf("vfo.%d", c.loadSeq)
		// `!prof !4` (hot first): the write is inside len far more often than
		// not, and the grow block is emitted RIGHT HERE — malloc + bzero +
		// memcpy + free, ~50 instructions. Without weights LLVM keeps creation
		// order, so the hot block lands after the grow block and every write
		// has to JUMP OVER it. Measured on noleetcode's bubble sort, whose swap
		// body is exactly `v[j] ?= b` / `v[j1] ?= a`: the swap path was split by
		// this block and cost two extra branches on ~half of all iterations.
		fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s%s\n", inb, ok, grow, c.coldProf(!branchWeightsOff))
		fmt.Fprintf(c.sb, "%s:\n", grow)
		c.ensureVecBuffer(arrSlot, inst.Args[0], idxV, elemT, false)
		// len extension happens HERE (the only branch that can extend it), so the
		// trailing emitExtendLen below is skipped for this shape.
		c.emitExtendLen("%vec", arrSlot, idxV, elemT, false)
		fmt.Fprintf(c.sb, "  br label %%%s\n", ok)
		fmt.Fprintf(c.sb, "%s:\n", ok)
		vecFast = true
	} else if arrT == "%vec" {
		c.ensureVecBuffer(arrSlot, inst.Args[0], idxV, elemT, false)
	}
	// Symmetric null-buffer guard for %str-long: a direct `s[i] = c` on a string
	// whose backing buffer is null would store through a null i8*. Legacy
	// allocates a real backing buffer for an empty string; we do the same lazily
	// on the first write (see ensureStrLongBuffer).
	if arrT == "%str-long" {
		c.ensureStrLongBuffer(arrSlot, inst.Args[0], idxV, elemT)
	}
	// `txt[i] = v` writes a CODE POINT at code-point index i (re-encode + shift
	// inside the 255-byte cap, length field maintained) — see emitTxtCpPut.
	// arrT is the RECEIVER's LLVM type, so a `[]txt` container (arrT=%vec,
	// elemT=%txt) still takes the generic element-store path below.
	if arrT == "%txt" {
		return c.emitTxtCpPut(arrSlot, idxV, valT, valV)
	}
	ep := c.elemAddr(inst.Args[0], arrSlot, idxV, arrT, elemT)
	if elemOwned {
		// Drop ONLY a slot that is LIVE (idx < len). `elemOwned` means the previous
		// element owns heap, so the store has to release it first — but a slot in
		// [len, cap) is not part of the container, and since emitBuiltinAlloc now
		// zeroes just [0, len) that slot holds whatever malloc left there: dropping
		// it would hand free() a wild pointer. Liveness is `idx < len`, which a
		// proven subscript already establishes (inst.InBounds), so the test is
		// emitted only where the proof is missing — and only for a %vec, because a
		// %str-long's elements are bytes and never own anything.
		//
		// The write that opens the gap is the one that raises len, so a store
		// BEYOND len takes the `not live` edge here and lands in emitExtendLen,
		// which zeroes [oldLen, idx) — the slots that become live without ever
		// being written. Together the two keep every live slot a defined value
		// without touching [len, cap) up front.
		dropEnd := ""
		if !inst.InBounds && arrT == "%vec" {
			c.loadSeq++
			lg := fmt.Sprintf("%%dlg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lg, arrSlot)
			curLen := c.vecHeaderLoadI64(lg)
			c.loadSeq++
			live := fmt.Sprintf("%%dlv.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, %s\n", live, idxV, curLen)
			c.loadSeq++
			dropBody := fmt.Sprintf("dld.%d", c.loadSeq)
			dropEnd = fmt.Sprintf("dle.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", live, dropBody, dropEnd)
			fmt.Fprintf(c.sb, "%s:\n", dropBody)
		}
		c.loadSeq++
		old := fmt.Sprintf("%%old.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", old, elemT, elemT, ep)
		if elemT == "%vec" {
			if elemType := c.mod.Type(c.vecElemTypeID(inst.Args[0])); elemType != nil {
				if freeFn := c.ownedLeafFreeFunc(elemType); freeFn != "" {
					fmt.Fprintf(c.sb, "  call void %s(%s %s)\n", freeFn, elemT, old)
				}
			}
		} else if isOptionType(elemT) {
			// The overwritten element owns whatever its PAYLOAD owns, so it has to
			// go through the option's own tag-guarded destructor. The generic
			// `@str_free(%option ...)` branch below is not merely wrong here — it
			// does not typecheck at all (a per-payload option is an aggregate,
			// %str-long is {i32, i32, i8*}), so the old code could never have run
			// on a `[]?T` element that held an owned payload.
			if optElemRaw != "" {
				lay := c.optLayoutOfElem(optElemRaw)
				fmt.Fprintf(c.sb, "  call void %s(%s* %s)\n",
					c.emitOptionDropHelper(optElemRaw, lay.PayloadLT), lay.LLVM, c.optSpill(old, lay.PayloadLT))
			}
		} else if elemEnumOwned {
			// A tagged enum's live variant may own a str, vec, or nested value.
			// Drop through the same tag-switched helper used by scope cleanup.
			c.emitEnumDropHelper(c.taggedEnumByLLVM(elemT), elemT)
			fmt.Fprintf(c.sb, "  call void @%s(%s* %s)\n", enumDropName(elemT), elemT, ep)
		} else {
			fmt.Fprintf(c.sb, "  call void @str_free(%s %s)\n", elemT, old)
		}
		if dropEnd != "" {
			fmt.Fprintf(c.sb, "  br label %%%s\n", dropEnd)
			fmt.Fprintf(c.sb, "%s:\n", dropEnd)
		}
	} else if elemStructOwned {
		// Release the overwritten element's owned leaves (the symmetric half
		// of cloneStructElemLeaves below). Only a LIVE slot (idx < len) may be
		// dropped: [len, cap) is uninitialised capacity, and dropping a
		// garbage %str-long / %vec leaf there hands free() a wild pointer.
		// inst.InBounds proves idx < len; otherwise test it (a %vec only — a
		// fixed array has every slot live). elemStructOwned elements bypass
		// the in-bounds fast path above, so len here is still the OLD length
		// (not yet extended by this write), which makes the test meaningful.
		dropEnd := ""
		if !inst.InBounds && arrT == "%vec" {
			c.loadSeq++
			lg := fmt.Sprintf("%%dlg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lg, arrSlot)
			curLen := c.vecHeaderLoadI64(lg)
			c.loadSeq++
			live := fmt.Sprintf("%%dlv.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, %s\n", live, idxV, curLen)
			c.loadSeq++
			dropBody := fmt.Sprintf("dld.%d", c.loadSeq)
			dropEnd = fmt.Sprintf("dle.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", live, dropBody, dropEnd)
			fmt.Fprintf(c.sb, "%s:\n", dropBody)
		}
		c.emitStructDropHelper(elemT, elemStructKey)
		fmt.Fprintf(c.sb, "  call void @%s(%s* %s)\n", structDropName(elemT), elemT, ep)
		if dropEnd != "" {
			fmt.Fprintf(c.sb, "  br label %%%s\n", dropEnd)
			fmt.Fprintf(c.sb, "%s:\n", dropEnd)
		}
	}
	// Truncate/extend the stored value to the element type (e.g. i64 -> i8 for a
	// []byte, which keeps the store to a single byte at offset i).
	if cv := c.coerce(valT, valV, elemT); cv != "" {
		valV = cv
	} else if strings.HasPrefix(valT, "%option") && !strings.HasPrefix(elemT, "%option") && elemT != "%str-long" && elemT != "%vec" {
		// Overflow-default integer arithmetic yields ?i64 (an %option). Assigning
		// it to a plain scalar element (`a[i] = a[j]+a[k]` with a:[N]i64) unwraps
		// the ok payload, matching the legacy codegen (which stores the scalar
		// payload, not the whole {tag,payload} struct). Without this, opt rejects
		// the store as "defined with type '%option' but expected 'i64'" and the
		// build fails under NOLANG_MIR=3 (regression of arr-test.no).
		// optionPayloadOf, not `extractvalue %option_<key> %v, 1`: field 1 is the
		// whole `[K x i64]` payload array, so a bare extractvalue yields an array
		// where an i64 is wanted (and misses the box deref for a boxed payload).
		pl, plt := c.optionPayloadOf(inst.Args[2], valV, valT)
		if pl == "" {
			pl, plt = valV, valT
		}
		if cv2 := c.coerce(plt, pl, elemT); cv2 != "" {
			valV = cv2
		} else {
			valV = pl
		}
	} else if valT == "%str-long" && elemT == "i8" {
		// Storing a (single-char) string value into a char slot: take its first
		// byte. `s[i] = c` where c is a one-char string stores byte 0 of c's
		// data; loading the data pointer and reading byte 0 yields the char.
		dp := c.dataPtrOf(inst.Args[2])
		if dp != "" {
			c.loadSeq++
			by := fmt.Sprintf("%%sby.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", by, dp)
			valV = by
		}
	}
	// Owned element assignment must DEEP CLONE the incoming value: `s[0] = a`
	// stores a by-value copy of the {len,cap,data} triple that still SHARES a's
	// heap buffer. A later `a = 'changed'` drops a's old buffer, leaving s[0]
	// dangling, and s[0]'s own drop then double-frees it. Legacy deep-clones on
	// the write side to mirror the already-cloned read side (`x = s[0]`), which
	// is exactly what tests/mem-safety/element-assign-clone.no asserts.
	if elemT == "%str-long" && valT == "%str-long" {
		c.loadSeq++
		cl := fmt.Sprintf("%%icl.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %s @str_clone(%s %s)\n", cl, elemT, elemT, valV)
		valV = cl
	}
	// The same fix for a `%vec` element, and the reason is identical: a bitwise
	// store of the {len,cap,data} triple shares the source's buffer. Measured:
	//
	//	outer [][]i64 = with-len(1) ; inner []i64 = [1,2,3]
	//	outer[0] = inner ; inner = [9,9,9] ; print(outer[0][0])
	//
	// used to print 0 and then die with `signal: trace/BPT trap` — the rebind
	// freed the shared buffer and the container's own drop double-freed it.
	//
	// This comment used to read "there is no vec clone helper", which stopped
	// being true when vecDeepClone was written for `?[]T`. The push path
	// (builtin_call.go, the `elemTy == "%vec"` branch) was already fixed with it;
	// THIS store was the sibling that got missed, which is why `outer.push(x)`
	// and `outer[0] = x` disagreed about who owns the element. Both now go
	// through the same helper (vecElemTypeID) so they cannot drift apart again.
	//
	// This is also what makes a map own its values. `map.no` stores with
	// `.vals[idx] = val`, so for a `[K][]T` map the store below IS hashmap.put's
	// only write; with it shallow, the map's reference did not count, and a
	// caller rebinding the value it had put left the map dangling (probe:
	// `m.put('k', list1) ; list1 = [9,9,9] ; m.get('k')` printed 107, not 1).
	//
	// vecElemTypeID answers "the T of this []T" from the VALUE being stored, and
	// vecDeepClone is specialised on that T, never on the slice type itself: it
	// builds a helper that copies a %vec WHOSE ELEMENTS ARE T, so handing it
	// `[]i64` would clone a `[][]i64` and walk 24 bytes per element out of an
	// 8-byte buffer (SIGSEGV).
	if elemT == "%vec" && valT == "%vec" {
		if et := c.vecElemTypeID(inst.Args[2]); et != NoType {
			if fn := c.vecDeepClone(et, 0); fn != "" {
				c.loadSeq++
				cl := fmt.Sprintf("%%icl.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", cl, fn, valV)
				valV = cl
			}
		}
	}
	// The same by-value-sharing rule for an option element (`[]?T` /
	// `[N]?T`), and it is the reason `a []?str = [ok('x')]` used to read back an
	// EMPTY string: the store copies the whole {tag, payload} struct, so an
	// owned payload stays shared with the value being written. That value is a
	// temporary the caller drops right after the element store, so the element
	// was left pointing at a freed buffer (and the subscript place-write
	// SIGSEGV'd on it). Give the element its own heap with the option's clone
	// helper — the exact inverse of the drop helper used above.
	stored := false
	if elemEnumType != nil && valT == elemT && c.mod.enumPayloadCloneable(elemEnumType) {
		// Vector literals and explicit element writes both reach this sink.
		// A shallow aggregate store would make the source temporary and the
		// container free the same live-variant payload. Clone into the slot.
		c.emitEnumCloneHelper(c.taggedEnumByLLVM(elemT), elemT)
		if srcAddr := c.addrOfValue(inst.Args[2], valT, valV); srcAddr != "" {
			c.loadSeq++
			src := fmt.Sprintf("%%ics.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", src, srcAddr, elemT)
			fmt.Fprintf(c.sb, "  call void @%s(%s* %s, %s* %s)\n",
				enumCloneName(elemT), elemT, ep, elemT, src)
			stored = true
		}
	}
	if isOptionType(elemT) && optElemRaw != "" && isOptionType(valT) {
		if lay := c.optLayoutOfElem(optElemRaw); lay.PayloadLT != "" {
			// The source slot: a value with its own slot is used directly,
			// otherwise the already-loaded value is spilled into a fresh one.
			// `vec.push(ok(v))` reaches here with a value that has NO slot (the
			// wrap is a bare temporary), and skipping the clone for it left the
			// pushed element aliasing a buffer the temporary's drop freed — the
			// element then read back as leftover heap (`first=firs`).
			srcSlot := c.optSlotOfValue(inst.Args[2])
			if srcSlot == "" && valV != "" {
				srcSlot = c.optSpill(valV, lay.PayloadLT)
			}
			if srcSlot != "" {
				if lay.Boxed {
					// A boxed payload: the bitwise copy shares the box itself.
					c.optBoxClone(srcSlot, ep, lay.PayloadLT)
					stored = true
				} else if c.mod.optionCopyOwnsPayload(optElemRaw) {
					// An INLINE payload the option's drop FREES (`?str`, `?[]T`).
					fmt.Fprintf(c.sb, "  call void %s(%s* %s, %s* %s)\n",
						c.emitOptionCloneHelper(optElemRaw, lay.PayloadLT), lay.LLVM, ep, lay.LLVM, srcSlot)
					stored = true
				}
			}
		}
	}
	if !stored {
		// `!noalias !1` (see emitIndex): storing an element does not write the
		// header, so a `len` loaded before the loop stays valid across it.
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s, !noalias !3\n", elemT, valV, elemT, ep)
	}
	// Same by-value sharing as vec.push — see cloneStructElemLeaves. Only
	// reached for struct element types (str/vec elements have their own
	// clone path above, scalars own nothing).
	c.cloneStructElemLeaves(ep, elemT)
	if (arrT == "%str-long" || arrT == "%vec") && !vecFast && !inst.InBounds {
		// Writing an element may extend the logical length. Two cases matter and
		// both match the legacy codegen:
		//   - a freshly with-cap'd str has len=0 but a cap-sized buffer;
		//     without this `val[i] = c` in a loop (str.to-upper) leaves len=0
		//     and prints nothing;
		//   - a slice declared with no capacity (`padded []byte`) is
		//     {len=0,cap=0,data=0}; legacy grows it on the first OOB write
		//     (len = max(len, idx+1)) so `padded[i] = 0` inside a loop
		//     materializes it. MIR used to store the bytes (ensureVecBuffer
		//     mallocs a buffer) but leave len=0, so every later `.len()` /
		//     iteration over the slice saw an EMPTY container — the root cause
		//     of a wrong (but exit-0) SHA-1 digest, since std/crypto/sha1
		//     builds its padding buffer exactly this way.
		//
		// `!inst.InBounds` (a PROVEN `0 <= idx < len`) skips all of it: len is
		// already > idx, so max(len, idx+1) == len and the whole sequence is a
		// load, a select and a store that writes back what it read.
		c.emitExtendLen(arrT, arrSlot, idxV, elemT, elemOwned || elemStructOwned)
	}
	return nil
}

// emitExtendLen stores len = max(len, idx+1) into field 0 of a %str-long /
// %vec slot, so a write past the current logical length becomes visible, and
// zeroes the slots that the extension brings into existence.
func (c *codegen) emitExtendLen(arrT, arrSlot, idxV, elemT string, zeroGap bool) {
	c.loadSeq++
	lenGep := fmt.Sprintf("%%slg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", lenGep, arrT, arrT, arrSlot)
	// Both headers store field 0 as u32; an opaque-pointer `load i64` would
	// silently read len+cap as one word. Widen/narrow at the storage boundary.
	curLen := ""
	if arrT == "%str-long" {
		curLen = c.strHeaderLoadI64(lenGep)
	} else {
		curLen = c.vecHeaderLoadI64(lenGep)
	}
	c.loadSeq++
	idx1 := fmt.Sprintf("%%sli.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = add i64 %s, 1\n", idx1, idxV)
	c.loadSeq++
	cmp := fmt.Sprintf("%%slm.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", cmp, idx1, curLen)
	c.loadSeq++
	newLen := fmt.Sprintf("%%sln.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", newLen, cmp, idx1, curLen)
	if arrT == "%str-long" {
		c.strHeaderStoreI64(lenGep, newLen)
	} else {
		c.vecHeaderStoreI64(lenGep, newLen)
	}
	// Zero the slots this extension brought into existence: [curLen, idx). The
	// store that triggered the extension lands on idx itself, so the gap is every
	// slot BELOW it that was never written.
	//
	// ONLY for an element type that OWNS HEAP (`zeroGap`). Those slots are live
	// the moment len covers them, so a garbage %str-long / %vec / %option there
	// is handed to a destructor -> free(<random pointer>). A scalar element has
	// no destructor, so a garbage hole is only a garbage VALUE — and reading a
	// slot you never wrote is already a bug. Zeroing it would be free of charge
	// only if the test cost nothing, but it does: `icmp` + `br` on EVERY
	// subscript write. Measured on the noleetcode bench (5000-element bubble
	// sort, ~25M in-range writes, gap never taken): 17.8 ms -> 19.6 ms, i.e. 10%
	// for a memset that never runs. Scalar containers therefore follow the same
	// rule as `with-cap` itself — [len, cap) is NOT initialised; write before
	// you read.
	//
	// A DENSE fill — `buf[i] = b` for i = 0,1,2… , the shape every buffer builder
	// uses — has idx == curLen, so the gap is empty and the branch skips the
	// memset even for owned elements. Nothing is paid on the hot path.
	if !zeroGap {
		return
	}
	c.loadSeq++
	gapN := fmt.Sprintf("%%slgp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp ugt i64 %s, %s\n", gapN, idxV, curLen)
	c.loadSeq++
	lGap := fmt.Sprintf("slG.%d", c.loadSeq)
	lGapEnd := fmt.Sprintf("slE.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", gapN, lGap, lGapEnd)
	fmt.Fprintf(c.sb, "%s:\n", lGap)
	// The base is field 2 (data). Both call sites ran ensureVecBuffer /
	// ensureStrLongBuffer first, so it is non-null here.
	c.loadSeq++
	dg := fmt.Sprintf("%%slgd.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 2\n", dg, arrT, arrT, arrSlot)
	stride := "1"
	if arrT != "%str-long" {
		stride = c.typeSizeOperand(elemT)
	}
	c.loadSeq++
	base := fmt.Sprintf("%%slgb.%d", c.loadSeq)
	// Both %str-long and %vec keep a real i8* in field 2, so one load serves
	// both layouts (no ptrtoint-encoded scalar to convert back).
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", base, dg)
	c.loadSeq++
	gapOff := curLen
	if stride != "1" {
		gapOff = fmt.Sprintf("%%slgo.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", gapOff, curLen, stride)
	}
	c.loadSeq++
	gapPtr := fmt.Sprintf("%%slga.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr i8, i8* %s, i64 %s\n", gapPtr, base, gapOff)
	c.loadSeq++
	gapCnt := fmt.Sprintf("%%slgn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = sub i64 %s, %s\n", gapCnt, idxV, curLen)
	c.loadSeq++
	gapBytes := gapCnt
	if stride != "1" {
		gapBytes = fmt.Sprintf("%%slgs.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", gapBytes, gapCnt, stride)
	}
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", gapPtr, gapBytes)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lGapEnd)
	fmt.Fprintf(c.sb, "%s:\n", lGapEnd)
}

// localTypeOf resolves the MIR type of a value, preferring the enclosing
// function's LocalTypes table (authoritative after lowering — e.g. a `?T`
// option wrap is recorded there) over the value's own declared type.
func (c *codegen) localTypeOf(v ValueID) TypeID {
	return c.localTypeOfIn(c.cf, v)
}

// localTypeOfIn is localTypeOf resolved against an EXPLICIT function instead of
// the one currently being emitted. ValueIDs are only unique inside a single
// function, so any lookup of another function's param/result value must go
// through here: reading it as a caller-local ID silently picks up whatever the
// CALLER happens to have at that slot (a void-typed value, for one) and turns a
// perfectly normal i64 parameter into `void*` at the spawn boundary.
func (c *codegen) localTypeOfIn(fid FuncID, v ValueID) TypeID {
	if fid != NoFunc {
		if f := c.mod.Func(fid); f != nil {
			if tid, ok := f.LocalTypes[v]; ok {
				return tid
			}
		}
	}
	if val := c.mod.Value(v); val != nil {
		return val.Type
	}
	return NoType
}

// lvalueAddrOf computes the LLVM address of the storage a MIR value was READ
// OUT OF, for values that are *projections* of an addressable base — i.e. the
// value is defined by a chain of OpGetField (struct field read) and/or
// OpIndex (container element read) instructions rooted at an alloca or a
// by-reference parameter.
//
// Why this exists: `self.pool.nodes[i].kind = x` lowers to a chain of reads
// that each copy their operand into a fresh alloca (for `.nodes` that is a
// whole [64 x json_value] array). OpSetField then writes into that COPY and
// the mutation is silently lost — the reason every mutating std method
// (json.set / json-pool.alloc / vec.insert / …) was a no-op under the MIR
// backend. Emitting the GEP chain instead makes the write land in the real
// storage, and it also removes the redundant copies.
//
// Returns (ptr, tid, true) when an address was computed — ptr may then be used
// wherever the value's slot would have been used — or (slot, tid, false) when
// the value is not a projection, in which case callers keep their existing
// slot-based handling unchanged.
//
// A read that produced an INDEPENDENT COPY is never a projection — see
// projectionWasCloned, and the two invalidation guards (sourceAlreadyDropped /
// sourceWrittenBetween) that narrow it further.
func (c *codegen) lvalueAddrOf(v ValueID, use *Inst) (string, TypeID, bool) {
	slot := c.valSlot[v]
	tid := c.localTypeOf(v)
	if slot == "" || tid == NoType {
		return slot, tid, false
	}
	defIID, ok := c.defInst[v]
	if !ok {
		return slot, tid, false
	}
	di := c.mod.Inst(defIID)
	if di == nil {
		return slot, tid, false
	}
	switch di.Op {
	case OpGetField:
		if len(di.Args) < 1 {
			return slot, tid, false
		}
		// The field was read BY VALUE (emitGetField cloned it), so the slot
		// holds an independent copy — NOT an alias of the field's storage.
		// Forwarding here would hand callers `&struct.field`, i.e. the address
		// of the SOURCE copy, and the drop of the source struct typically
		// happens before the use: a use-after-free. This is std/markdown's
		// nondeterministic table rendering — `line.body.contains('|')` read a
		// freed buffer and the row fell through to the paragraph branch, so the
		// same source printed a <tr> or a <p>| Alice | 30 |</p> depending on
		// heap layout (see tests/repro notes).
		//
		// Staying on the clone is also the coherent choice: the clone's buffer
		// is private to this value, so a mutation through the forwarded address
		// would land in the field while this value keeps its own buffer and the
		// two silently diverge.
		if c.projectionWasCloned(v) && (c.sourceAlreadyDropped(di, use) || c.sourceWrittenBetween(di, use)) {
			return slot, tid, false
		}
		bptr, btid, _ := c.lvalueAddrOf(di.Args[0], use)
		if bptr == "" || btid == NoType {
			return slot, tid, false
		}
		bt := c.mod.Type(btid)
		if bt == nil {
			return slot, tid, false
		}
		basePtr := bptr
		baseLT := c.llvmTypeOf(bt)
		baseRaw := bt.Raw
		// `?T.field`: the payload lives in field 1 of the option.
		if isOptionType(baseLT) {
			ot := c.mod.tyOf(baseRaw)
			if !ot.IsOption() || ot.Elem == nil {
				return slot, tid, false
			}
			elem := ot.ElemRaw()
			_, payloadLT := c.optionType(elem)
			// optPayloadTypedAddr, not a raw GEP to field 1: field 1 is the
			// `[K x i64]` payload array, and a payload too large for it is BOXED,
			// so the struct lives
			// behind the pointer in slot[0], not in the slot itself.
			basePtr = c.optPayloadTypedAddr(basePtr, payloadLT, payloadLT)
			baseLT = payloadLT
			baseRaw = elem
		}
		structKey := c.structKeyOf(baseRaw)
		if structKey == "" {
			structKey = baseRaw
		}
		idx, ok := c.mod.FieldIndex(structKey, di.Str)
		if !ok {
			return slot, tid, false
		}
		// `#{cstruct}` narrow field: C ABI storage is i8/i16/i32/float/i1 while
		// the Nolang value slot is i64/double/i1. emitGetField already loaded
		// the narrow field and widened it into `slot`; projecting the GEP back
		// as an alias would hand callers an `i32*` typed as `i64*` — exactly
		// like the widening OpIndex guard below — so `s.a.to-str()` (self
		// out-param `i64*`) loaded 8 bytes out of a 4-byte field and printed
		// garbage (tmp/probe-cstruct.no). Stay on the widened copy instead.
		if _, isCStruct := c.mod.CStructs[structKey]; isCStruct {
			if f, ok := c.fieldAt(structKey, idx); ok {
				if clt, ok := c.cFieldLLVMType(f.TypeRaw); ok {
					if nlt := c.llvmTypeOf(c.mod.Type(tid)); nlt != "" && clt != nlt {
						return slot, tid, false
					}
				}
			}
		}
		g := c.treg("lvg")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", g, baseLT, baseLT, basePtr, idx)
		// POINTER FIELD (Phase 1 layout flip): the field slot holds a `%T*`, so
		// the GEP above yields the address OF THE POINTER, not of the value.
		// Load the pointer to reach the storage the projection actually
		// addresses. Skipping this makes `h.p.x = 42` overwrite the pointer
		// bits themselves (the store below writes an i64 into the first 8 bytes
		// of the `%T*` slot) and the next `h.p.x` read segfaults — see
		// tmp/field-mut.no. Opaque pointers give no safety net: `%T*` and `%T**`
		// are both `ptr`, so the bad IR VERIFIES.
		if f, ok := c.fieldAt(structKey, idx); ok && c.fieldIsPointer(f) {
			if pointeeLT := c.llvmTypeOf(c.mod.Type(tid)); pointeeLT != "" {
				// LAZY allocation, not a plain load: a freshly declared struct is
				// zero-initialised, so the pointer starts NULL and `e1.addr.street
				// = 'x'` would write through it. @__nolang_get_<T> allocates the
				// pointee on first touch.
				return c.ptrFieldAddr(pointeeLT, g), tid, true
			}
		}
		return g, tid, true
	case OpEnumField:
		if len(di.Args) < 1 {
			return slot, tid, false
		}
		// Match-arm extraction moves a payload, but a source-level enum field
		// projection may also be cloned when the enum remains an owner. Forwarding
		// is valid only while the source storage is still live and unchanged.
		if c.projectionWasCloned(v) && (c.sourceAlreadyDropped(di, use) || c.sourceWrittenBetween(di, use)) {
			return slot, tid, false
		}
		src := di.Args[0]
		srcPtr, srcTid, projected := c.lvalueAddrOf(src, use)
		if !projected || srcPtr == "" {
			// Parameters, result parameters and ordinary locals have addressable
			// slots even when no projection defines them.
			srcPtr = c.valSlot[src]
			srcTid = c.localTypeOf(src)
		}
		if srcPtr == "" || srcTid == NoType {
			return slot, tid, false
		}
		srcTy := c.mod.Type(srcTid)
		if srcTy == nil {
			return slot, tid, false
		}
		enumLT := c.llvmTypeOf(srcTy)
		fieldLT, _ := c.ptype(v)
		if enumLT == "" || fieldLT == "" {
			return slot, tid, false
		}
		var b strings.Builder
		gp := c.enumPayloadFieldPtr(&b, enumLT, srcPtr, di.Int, fieldLT)
		c.sb.WriteString(b.String())
		return gp, tid, true
	case OpIndex:
		if len(di.Args) < 2 {
			return slot, tid, false
		}
		// Same invalidation rule as the field branch above, one level out: the
		// projection addresses `&container[i]`, so rebinding the CONTAINER — or
		// storing a new element — leaves it pointing at a different string.
		// `lines = ['bb']` after `line = lines[0]` made `line.len()` report 2
		// for content 'aaaa'.
		if c.projectionWasCloned(v) && (c.sourceAlreadyDropped(di, use) || c.sourceWrittenBetween(di, use)) {
			return slot, tid, false
		}
		bptr, btid, _ := c.lvalueAddrOf(di.Args[0], use)
		if bptr == "" || btid == NoType {
			return slot, tid, false
		}
		bt := c.mod.Type(btid)
		if bt == nil {
			return slot, tid, false
		}
		elemT := c.localTypeOf(v)
		if elemT == NoType || c.mod.Type(elemT) == nil {
			return slot, tid, false
		}
		elemLT := c.llvmTypeOf(c.mod.Type(elemT))
		// A projection is only sound when the container's ELEMENT type is the
		// same type as the value that was read out of it. `z = ba[0]` on a
		// `[N]byte` / `[]byte` / `str` widens i8 -> i64: emitIndex zero-extends
		// the byte into the value's own i64 slot, so the value is a COPY and not
		// an alias of the element. Projecting it back to `&ba[0]` hands callers
		// an `i8*` typed as `i64*` — `z.to-str()` (which takes `i64*`) then
		// loads 8 bytes from a 1-byte element and prints garbage. Same class of
		// type confusion for any other widening read.
		if recElemLT := c.elemTypeOfReceiver(di.Args[0]); recElemLT != "" && recElemLT != elemLT {
			return slot, tid, false
		}
		_, idxV := c.loadVal(di.Args[1])
		idxVT, _ := c.ptype(di.Args[1])
		idxV = c.coerceIndex(di.Args[1], idxVT, idxV)
		// The CONTAINER (di.Args[0]) is the value elemAddr must resolve the
		// option payload from, not `v` — `v` is the element that was read out
		// (i64 here), so passing it made elemAddr treat the option's payload as
		// an i64 and emit `getelementptr i64, ptr %payload, i64 0, i64 %i`,
		// which opt rejects ("invalid getelementptr indices"). This only
		// surfaced on `v[i].method()`, where the element is projected back to
		// its address to serve as the callee's `self` out-param.
		ep := c.elemAddr(di.Args[0], bptr, idxV, c.llvmTypeOf(bt), elemLT)
		return ep, tid, true
	}
	return slot, tid, false
}

// valueStoredAsWhole reports whether `v` is consumed as a COMPLETE aggregate
// anywhere in the current function — i.e. it is the VALUE operand of an
// OpIndexStore (`container[i] = v`) or an OpSetField (`o.f = v`).
//
// A value read out of a container by OpIndex/OpGetField is otherwise treated as
// a VIEW: emitSetField redirects a field write through lvalueAddrOf to the real
// storage and never touches the value's own alloca. That is sound only while the
// value is used solely as a view. The moment the whole aggregate is stored
// somewhere (`node = nodes[i]; node.keys = nk; nodes[i] = node`), the projection
// makes `node.keys = nk` land in nodes[i] while `node`'s alloca keeps the stale
// keys, and the write-back then re-overwrites nodes[i] with that stale copy —
// the mutation is silently lost. Detecting the whole-value store lets the caller
// disable the projection so the field write lands in `node`'s own alloca and the
// write-back carries it. (tests/vec-struct-writeback-field.no)
func (c *codegen) valueStoredAsWhole(v ValueID) bool {
	if v <= NoVal {
		return false
	}
	f := c.mod.Func(c.cf)
	if f == nil {
		return false
	}
	for _, bid := range f.Blocks {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpIndexStore:
				// Args = [container, index, value]
				if len(inst.Args) >= 3 && inst.Args[2] == v {
					return true
				}
			case OpSetField:
				// Args = [receiver, value]
				if len(inst.Args) >= 2 && inst.Args[1] == v {
					return true
				}
			}
		}
	}
	return false
}

// projectionWasCloned reports whether the value v — which must be defined by a
// projection (OpGetField or OpIndex) — was read BY VALUE, i.e. the emitter
// handed it an independent copy of the field / element instead of an alias of
// that storage.
//
// It must mirror the emitter's decision EXACTLY: that is the only place that
// knows whether a clone was emitted, and a mismatch in either direction is a
// memory bug. Say "no clone" when there was one and callers get the address of
// the source copy (use-after-free once the source is dropped); say "clone" when
// there was none and every read of a field becomes a redundant non-projection,
// silently breaking `pool.nodes[i].kind = x`.
//
// The emitter clones an OWNED `str` field/element, and a classified owned `%vec`
// field. The latter is keyed by the field's declaring struct and element type;
// it must not be inferred from the result type alone because ordinary `%vec`
// element reads are still borrowed. This is the precondition for BOTH
// invalidation guards below: if a cloned field read's owner dies or is rewritten,
// keep using the private slot instead of projecting back into stale storage.
func (c *codegen) projectionWasCloned(v ValueID) bool {
	def, ok := c.defInst[v]
	if !ok {
		return false
	}
	inst := c.mod.Inst(def)
	if inst == nil || len(inst.Args) == 0 {
		return false
	}
	fieldLT, owned := c.ptype(v)
	if inst.Op == OpEnumField {
		// Mirror emitEnumField exactly: a non-owning enum moves its payload; an
		// owning enum clones direct owned strings and resolvable owned slices.
		if !c.mod.enumOwnsPayload[inst.Args[0]] {
			return false
		}
		if owned && fieldLT == "%str-long" {
			return true
		}
		if owned && fieldLT == "%vec" {
			dt := c.mirTypeOfValue(inst.Dst)
			return dt != nil && dt.Elem != NoType && c.vecDeepClone(dt.Elem, 0) != ""
		}
		return false
	}
	if inst.Op != OpGetField {
		return false
	}
	if owned && fieldLT == "%str-long" {
		return true
	}
	if !owned || fieldLT != "%vec" {
		return false
	}
	recvTy := c.mod.Type(c.localTypeOf(inst.Args[0]))
	if recvTy == nil {
		return false
	}
	raw := recvTy.Raw
	if recvTy.Kind == KindOption {
		if ot := c.mod.tyOf(raw); ot.IsOption() && ot.Elem != nil {
			raw = ot.ElemRaw()
		}
	}
	key := c.structKeyOf(raw)
	if key == "" {
		return false
	}
	idx, ok := c.mod.FieldIndex(key, inst.Str)
	if !ok || !c.mod.StructFieldIsOwnedLeaf(key, idx) {
		return false
	}
	field, ok := c.fieldAt(key, idx)
	if !ok {
		return false
	}
	return c.ownedLeafCloneFunc(c.mod.Type(c.mod.internType(field.TypeRaw))) != ""
}

// projectionChain returns every value the address a projection hands out is
// derived from: the source the read projected out of, plus each of ITS
// projection roots. `l = ls[0]; b = l.body` projects to `&ls[0].body`, so the
// chain is {ls[0]-read, ls} — it is `ls`, not the local `l`, that owns the bytes.
//
// The walk STOPS at the first non-projection instruction rather than abandoning
// the check: the values collected so far are still the ones the address derives
// from. Returning early there is what once let std/markdown's
// `line.body.contains('|')` read a freed buffer.
func (c *codegen) projectionChain(read *Inst) map[ValueID]bool {
	srcs := map[ValueID]bool{}
	if read == nil || len(read.Args) == 0 {
		return srcs
	}
	cur := read.Args[0]
	for guard := 0; cur > NoVal && guard < 64; guard++ {
		if srcs[cur] {
			break
		}
		srcs[cur] = true
		iid, ok := c.defInst[cur]
		if !ok {
			break
		}
		d := c.mod.Inst(iid)
		if d == nil || len(d.Args) == 0 {
			break
		}
		switch d.Op {
		case OpGetField, OpIndex, OpEnumField:
			cur = d.Args[0]
		case OpMove:
			// Both encodings: Dst = fresh (Args=[src]), or Dst = NoVal with
			// Args=[src, dst] for an assignment to an existing binding.
			cur = d.Args[0]
		case OpCast:
			cur = d.Args[0]
		default:
			cur = NoVal
		}
	}
	return srcs
}

// reachableBlocks lists the blocks forward-reachable from `from`, itself
// included, in f.Blocks order. A write (or drop) on an unrelated branch cannot
// invalidate a projection, so both guards below restrict their scan to this set.
func (c *codegen) reachableBlocks(f *Function, from BlockID) []BlockID {
	reach := map[BlockID]bool{}
	var visit func(BlockID)
	visit = func(bid BlockID) {
		if reach[bid] {
			return
		}
		reach[bid] = true
		blk := c.mod.Block(bid)
		if blk == nil || blk.Term == nil {
			return
		}
		for _, t := range blk.Term.Targets {
			visit(t)
		}
	}
	visit(from)
	out := make([]BlockID, 0, len(reach))
	for _, bid := range f.Blocks {
		if reach[bid] {
			out = append(out, bid)
		}
	}
	return out
}

// sourceWrittenBetween reports whether anything WROTE to the storage a
// projection addresses, strictly between the read that produced the projected
// value and `use`.
//
// WHY THIS EXISTS (the bug it closes)
// -----------------------------------
// A projection hands out `&root.field...`, and that address keeps denoting the
// same value only while nothing writes through that path. Rebinding the FIELD
// leaves the address pointing at a different string than the one that was read:
//
//	h = hold { f: '  hi  ' }
//	g = h.f              ; cloned read → g owns '  hi  '
//	h.f = 'zzzz'         ; the FIELD is rebound
//	g.len()              ; projected to &h.f → 4, for content '  hi  ' (6)
//
// Rebinding the CONTAINER is the same hazard one level out:
//
//	lines = ['aaaa']
//	line  = lines[0]
//	lines = ['bb']       ; the CONTAINER is rebound
//	line.len()           ; projected to &lines[0] → 2, for content 'aaaa' (4)
//
// Both are "content correct, length stale", the same shape as the value-level
// rebinding that defInst's retraction handles — this is the level below it.
//
// Only writes landing STRICTLY between the read and the use count. A write that
// IS the use is precisely the write-through the projection exists for
// (`b.s.len = 3`, `b.s[0] = 97`, `b.s.set-byte(0, 72)`), and a write before the
// read is already reflected in what was read.
func (c *codegen) sourceWrittenBetween(read, use *Inst) bool {
	f := c.mod.Func(c.cf)
	if f == nil || read == nil || use == nil || len(read.Args) == 0 {
		return false // unknown: keep today's behaviour (forward)
	}
	readPos, okR := c.emitPos(f, read)
	usePos, okU := c.emitPos(f, use)
	if !okR || !okU {
		return false
	}
	srcs := c.projectionChain(read)
	if len(srcs) == 0 {
		return false
	}
	for _, bid := range c.reachableBlocks(f, read.Block) {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil {
				continue
			}
			var w ValueID = NoVal
			switch inst.Op {
			case OpSetField:
				// Args = [receiver, value]: writes the struct's storage.
				if len(inst.Args) >= 1 {
					w = inst.Args[0]
				}
			case OpIndexStore:
				// Args = [container, index, value]: writes the element.
				if len(inst.Args) >= 1 {
					w = inst.Args[0]
				}
			default:
				// A rebinding of the value itself (both move encodings).
				w = moveDst(inst)
			}
			if w <= NoVal || !srcs[w] {
				continue
			}
			wp, ok := c.emitPos(f, inst)
			if !ok {
				continue
			}
			// Strictly after the read ...
			if wp.block < readPos.block || (wp.block == readPos.block && wp.idx <= readPos.idx) {
				continue
			}
			// ... and strictly before the use.
			if wp.block > usePos.block || (wp.block == usePos.block && wp.idx >= usePos.idx) {
				continue
			}
			return true
		}
	}
	return false
}

// sourceAlreadyDropped reports whether the storage a projection addresses has
// ALREADY been released at the point `use` is being emitted.
//
// A projection hands out `&root.field...`. That address is only meaningful while
// every struct along the chain still owns its buffers: dropping any of them
// frees the very bytes the caller is about to read or write. So this walks the
// WHOLE chain, not just the immediate receiver — `l = ls[0]; b = l.body` projects
// to `&ls[0].body`, and it is `ls` (or the element temp) that gets freed, not the
// local `l`.
//
// If nothing has been dropped yet, forwarding is what makes
// `b.s.set-byte(0, 72)` write the field rather than a temp —
// tests/set-byte-receiver-writeback.no exists for exactly that, and a blanket
// "never forward a cloned field" turns it (and len-assign-grow /
// std-byte-indexing / path-char2 / path-clean-dotdot) into silent lost writes.
//
// "Dead" is NOT the same as "dropped": in `w.b.s.set-byte(1, 88)` the
// intermediate `w.b` copy has no further use after the getfield, yet its drop is
// emitted at the end of the function — long after the call — so the address is
// fine. insertDrops is free to place a drop later than the last use; only its
// ACTUAL position decides when the buffer is freed.
//
// Emission order is block order in f.Blocks, then instruction order — the order
// codegen emits in. A drop only counts when its block is forward-reachable from
// the read, so a drop on an unrelated branch cannot suppress a projection.
func (c *codegen) sourceAlreadyDropped(read, use *Inst) bool {
	f := c.mod.Func(c.cf)
	if f == nil || read == nil || use == nil || len(read.Args) == 0 {
		return false // unknown: keep today's behaviour (forward)
	}
	usePos, okU := c.emitPos(f, use)
	if !okU {
		return false
	}
	srcs := c.projectionChain(read)
	for _, bid := range c.reachableBlocks(f, read.Block) {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil || inst.Op != OpDrop || len(inst.Args) == 0 {
				continue
			}
			if !srcs[inst.Args[0]] {
				continue
			}
			dp, ok := c.emitPos(f, inst)
			if !ok {
				continue
			}
			// At or before the use: a drop emitted at this very instruction has
			// already run by the time the projected address is read.
			if dp.block < usePos.block || (dp.block == usePos.block && dp.idx <= usePos.idx) {
				return true
			}
		}
	}
	return false
}

// emitPosition is an instruction's position in emission order.
type emitPosition struct {
	block int
	idx   int
}

func (c *codegen) emitPos(f *Function, inst *Inst) (emitPosition, bool) {
	if inst == nil {
		return emitPosition{}, false
	}
	for bi, bid := range f.Blocks {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for i, iid := range blk.Insts {
			if iid == inst.ID {
				return emitPosition{bi, i}, true
			}
		}
	}
	return emitPosition{}, false
}

// emitGetField lowers `recv.field`: compute the field address via GEP into the
// receiver's struct slot, load the field, and store it in the result slot. The
// field index comes from the module's StructFields layout (keyed by the
// receiver's struct raw name); the field name lives in inst.Str.
func (c *codegen) emitGetField(inst *Inst) error {
	recvSlot := c.valSlot[inst.Args[0]]
	if recvSlot == "" {
		return c.failAbort(inst, codegenTraceID, "getfield receiver has no slot in func %d", c.cf)
	}
	recvRaw := ""
	recvLT := ""
	// Prefer the function-local type (f.LocalTypes) for the receiver: it is the
	// AUTHORITATIVE type after lowering (e.g. a `?T` option wrap is recorded
	// there), whereas the bare Value.Type field can hold the INNER element type
	// (e.g. `conn` instead of `?conn`) for a call result whose payload was
	// re-wrapped. Using Value.Type here mis-classified `?conn.path` as a plain
	// `conn` getfield and emitted a GEP that skipped the option peel, producing
	// `getelementptr inbounds %net_conn, ...` against an %option_conn slot
	// (invalid getelementptr indices, opt-verify) — tests/opt-struct-field.no.
	if f := c.mod.Func(c.cf); f != nil {
		if tid, ok := f.LocalTypes[inst.Args[0]]; ok {
			if t := c.mod.Type(tid); t != nil {
				recvRaw = t.Raw
				recvLT = c.llvmTypeOf(t)
			}
		}
	}
	if recvLT == "" {
		if val := c.mod.Value(inst.Args[0]); val != nil {
			if t := c.mod.Type(val.Type); t != nil {
				recvRaw = t.Raw
				recvLT = c.llvmTypeOf(t)
			}
		}
	}
	if recvLT == "" {
		recvLT = "%" + sanitize(recvRaw)
	}
	// VIEW auto-deref: a `&T` view is `T*` at the LLVM level, so a field read
	// through a view must load the pointer first and then GEP into the pointee.
	// Without this the GEP indexes into the POINTER slot and opt rejects it.
	if ty.IsViewRaw(recvRaw) && strings.HasSuffix(recvLT, "*") {
		// recvLT is `%T*`; the slot is `%T**`, so load the POINTER (not the
		// pointee) and GEP through it.
		c.loadSeq++
		pv := fmt.Sprintf("%%vld.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", pv, recvLT, recvLT, recvSlot)
		recvLT = strings.TrimSuffix(recvLT, "*")
		recvRaw = ty.StripViewRaw(recvRaw)
		recvSlot = pv
	}
	// %str-long and %vec keep len/cap as u32 in storage but expose i64 through
	// the Nolang API. The generic path derives the load type from the
	// destination (i64), which would read 8 bytes out of a 4-byte field; with
	// opaque pointers LLVM accepts that silently and returns len|cap<<32, so
	// widen at the boundary instead.
	if (recvLT == "%str-long" || recvLT == "%vec") && (inst.Str == "len" || inst.Str == "cap") {
		idx := 0
		if inst.Str == "cap" {
			idx = 1
		}
		gep := c.treg("sfh")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, recvLT, recvLT, recvSlot, idx)
		var v string
		if recvLT == "%vec" {
			v = c.vecHeaderLoadI64(gep)
		} else {
			v = c.strHeaderLoadI64(gep)
		}
		dstLT, _ := c.ptype(inst.Dst)
		if dstLT == "" {
			dstLT = "i64"
		}
		if cv := c.coerce("i64", v, dstLT); cv != "" {
			v = cv
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstLT, v, dstLT, c.valSlot[inst.Dst])
		return nil
	}
	if isOptionType(recvLT) {
		// `?T.field`: peel the option (field 1 holds the inline payload of type
		// payloadLT), then GEP into the inner struct's field.
		elem := ""
		if ot := c.mod.tyOf(recvRaw); ot.IsOption() {
			elem = ot.ElemRaw()
		}
		_, payloadLT := c.optionType(elem)
		innerRaw := elem
		// `?&T` — an optional VIEW: the option's payload IS the view pointer
		// (`%T*`), so the field GEP must peel that pointer first.
		viewElem := ty.IsViewRaw(innerRaw)
		if viewElem {
			innerRaw = ty.StripViewRaw(innerRaw)
		}
		structKey := c.structKeyOf(innerRaw)
		if structKey == "" {
			structKey = innerRaw
		}
		idx, ok := c.mod.FieldIndex(structKey, inst.Str)
		if !ok {
			return c.failAbort(inst, codegenTraceID, "getfield: field %q not found on %q (option %q) in func %d", inst.Str, innerRaw, recvRaw, c.cf)
		}
		fieldLT, owned := c.ptype(inst.Dst)
		if fieldLT == "" {
			fieldLT = "i64"
		}
		// optPayloadTypedAddr, not `getelementptr %option_<key> ... , 1`: a payload
		// larger than the payload area is BOXED, and word 0 then holds the box
		// POINTER rather than the struct (tests/opt-struct-field.no).
		pg := c.optPayloadTypedAddr(recvSlot, payloadLT, payloadLT)
		payloadBase := payloadLT
		if viewElem && strings.HasSuffix(payloadLT, "*") {
			// Load the view pointer out of the payload field (`%T**` -> `%T*`).
			payloadBase = strings.TrimSuffix(payloadLT, "*")
			c.loadSeq++
			pv := fmt.Sprintf("%%vld.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", pv, payloadBase, payloadLT, pg)
			pg = pv
		}
		c.loadSeq++
		gp := fmt.Sprintf("%%gp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gp, payloadBase, payloadBase, pg, idx)
		// #83 SROA guard: for large aggregate field types, use memcpy.
		if c.shouldUseMemcpy(fieldLT) {
			sz := c.typeSizeOperand(fieldLT)
			c.emitMemcpy(c.valSlot[inst.Dst], gp, sz)
			return nil
		}
		c.loadSeq++
		lv := fmt.Sprintf("%%lx.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", lv, fieldLT, fieldLT, gp)
		// Clone exactly the owned leaf types opted in by the declaring struct.
		// Keep this gate synchronized with isBorrowRead and projectionWasCloned:
		// otherwise the analysis either drops an alias of the field (double free)
		// or suppresses the drop of this private copy (leak).
		if owned && (inst.DemotedBorrow || (c.mod.StructFieldIsOwnedLeaf(structKey, idx) && !c.mod.ownedVecBorrowReadField(structKey, idx))) {
			if f, ok := c.fieldAt(structKey, idx); ok {
				ft := c.mod.Type(c.mod.internType(f.TypeRaw))
				c.loadSeq++
				cl := fmt.Sprintf("%%lc.%d", c.loadSeq)
				if call := c.ownedLeafCloneCall(cl, lv, ft); call != "" {
					c.sb.WriteString(call)
					lv = cl
				}
			}
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, lv, fieldLT, c.valSlot[inst.Dst])
		return nil
	}
	structKey := c.structKeyOf(recvRaw)
	if structKey == "" {
		structKey = recvRaw
	}
	idx, ok := c.mod.FieldIndex(structKey, inst.Str)
	if !ok {
		return c.failAbort(inst, codegenTraceID, "getfield: field %q not found on %q in func %d", inst.Str, recvRaw, c.cf)
	}
	structLT := recvLT
	fieldLT, owned := c.ptype(inst.Dst)
	if fieldLT == "" {
		fieldLT = "i64"
	}
	c.loadSeq++
	gep := fmt.Sprintf("%%gp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, structLT, structLT, recvSlot, idx)
	// `#{cstruct}` fields use C ABI storage widths (i32/u32 -> i32, f32 ->
	// float, bool -> i8). Load with the narrow type and widen into Nolang's
	// i64/double/i1 result slot, honouring unsignedness.
	if _, isCStruct := c.mod.CStructs[structKey]; isCStruct {
		if fi, ok := c.fieldAt(structKey, idx); ok {
			if flt, ok := c.cFieldLLVMType(fi.TypeRaw); ok {
				dstLT := fieldLT
				c.loadSeq++
				lv := fmt.Sprintf("%%clf.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", lv, flt, flt, gep)
				wide := c.cFieldToNolang(fi.TypeRaw, flt, lv, dstLT)
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstLT, wide, dstLT, c.valSlot[inst.Dst])
				return nil
			}
		}
	}
	// POINTER FIELD (Phase 1 layout flip): the slot holds a `%T*`, not the `%T`
	// itself. Load the pointer, then read the pointee THROUGH it, so the value
	// this op yields is still the plain `%T` that every downstream consumer
	// already expects. Only fields whose tag says so are affected; `#{inline}`
	// fields and owned leaves (str/vec/[]T/map) keep the old by-value read.
	//
	// The pointee is fetched through @__nolang_get_<T> rather than a bare load
	// so that reading an UNASSIGNED field yields zeros instead of dereferencing
	// NULL — matching the pre-flip inline layout, where the field was simply
	// part of a zero-initialised struct.
	//
	// There is NO LLVM-level safety net for this. With opaque pointers `%T*` and
	// `%T**` are both `ptr`, so getting it wrong yields IR that VERIFIES but
	// reads the wrong bytes -- see the `store %pt %lv, %pt* %gp` bug that
	// produced `7 -7` instead of `7 8` in tests/field-tag.no.
	if f, ok := c.fieldAt(structKey, idx); ok && c.fieldIsPointer(f) {
		gep = c.ptrFieldAddr(fieldLT, gep)
	}
	// #83 SROA guard: for large aggregate field types, use memcpy from the
	// GEP'd field address to the destination slot instead of load+store.
	if c.shouldUseMemcpy(fieldLT) {
		sz := c.typeSizeOperand(fieldLT)
		c.emitMemcpy(c.valSlot[inst.Dst], gep, sz)
		return nil
	}
	c.loadSeq++
	lv := fmt.Sprintf("%%lx.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", lv, fieldLT, fieldLT, gep)
	// Owned leaves are read by value, so the clone dispatcher gives the result
	// an independent allocation before insertDrops releases it. A site marked
	// DemotedBorrow is an owned copy even when its struct tier normally reads
	// as a borrow: its owner was dropped while the reference was outstanding.
	if owned && (inst.DemotedBorrow || (c.mod.StructFieldIsOwnedLeaf(structKey, idx) && !c.mod.ownedVecBorrowReadField(structKey, idx))) {
		if f, ok := c.fieldAt(structKey, idx); ok {
			ft := c.mod.Type(c.mod.internType(f.TypeRaw))
			c.loadSeq++
			cl := fmt.Sprintf("%%lc.%d", c.loadSeq)
			if call := c.ownedLeafCloneCall(cl, lv, ft); call != "" {
				c.sb.WriteString(call)
				lv = cl
			}
		}
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, lv, fieldLT, c.valSlot[inst.Dst])
	return nil
}

// containerFieldIndex maps a container pseudo-field name (len/cap/data) to its
// GEP index within the slice/str aggregate. These are layout-derived, not
// StructFields entries, so emitSetField handles them directly (mirroring
// emitLenCap's read path). The aggregate layout is { len:i64, cap:i64, data:ptr }.
func containerFieldIndex(name string) (int, bool) {
	switch name {
	case "len":
		return 0, true
	case "cap":
		return 1, true
	case "data":
		return 2, true
	}
	return 0, false
}

// ensureContainerStorageForLen backs a `X.len = n` write on a slice/str whose
// backing buffer is still NULL by allocating n elements' worth of storage and
// publishing it through the container's data/cap fields, so the length that is
// about to be stored is actually addressable.
//
// Deliberately NARROW: it only fires when data == NULL. When the container
// already owns a buffer the emitted code is byte-for-byte what it was before,
// which keeps the documented std contract intact — `src/std/vec.no` grows with
// an inline `.len = cur + 1` and its comment says "調用方需確保容量足夠", i.e.
// std relies on `.len = n` being a plain field write inside an already
// allocated buffer. Growing (or realloc-ing) there too would change ownership
// of every std slice/string write at once; this only removes the null-buffer
// crash, which no correct program can depend on.
//
// 🔴 A raise also must NOT initialise the slots it exposes. `bufio.reader.fill`
// is the canonical counter-example: it fills the buffer through a RAW POINTER
// (`fs.read(.fd, .buf, .buf.cap)`) and only then publishes the byte count with
// `.buf.len = n`. Zeroing [oldLen, n) there would erase the bytes just read —
// measured: `read-byte` returned nothing and every bufio test failed. So
// "raising len" means exactly that and nothing more; whoever raises it owns the
// contents. `[]t.insert` / `[]t.extend` comply by writing the element BEFORE
// raising (see src/std/vec.no), which is also what keeps the drop in
// emitIndexStore from tripping over an uninitialised slot.
//
// Layouts: %str-long = { u32 len, u32 cap, i8* data } (a real pointer);
// %vec = { i64 len, i64 cap, i64 data } (ptrtoint-encoded).
// ensureContainerStorageForLen makes `recv.len = n` safe, and it is the ONLY
// place that maintains the invariant the store fast path depends on:
//
//	len <= cap   (a published length always fits the buffer)
//
// Why the invariant matters: `emitIndexStore`'s fast path trusts `idx < len`
// alone to mean "the element exists" (see the comment there). A length raised
// past the buffer would make that inference false and turn every in-range store
// into a heap overflow. `.len` is directly assignable from std (~60 sites:
// bufio.fill, tls.hs-buf, http2 frame payloads, bigint, ...), so the invariant
// has to be enforced where the length is published, not re-tested on every
// element write.
//
// Two cases:
//
//   - data == NULL: no storage at all — malloc exactly n elements, cap = n.
//   - data != NULL and n > cap: the buffer is too small for the length being
//     published. Grow to max(n, cap*2), copy the live elements, free the old
//     buffer. This is the shape that used to be a silent OOB: `vec.insert` did
//     `.len = cur + 1` before writing, and `tests/mem-safety/vec-insert-capacity.no`
//     caught it as a bus error. std no longer writes that way (it writes the
//     element first and lets the store grow), so this branch is a backstop for
//     any future raiser — not the mechanism insert relies on.
//
// 🔴 The raise must NOT initialise the slots it exposes. `bufio.reader.fill` is
// the canonical counter-example: it fills the buffer through a RAW POINTER
// (`fs.read(.fd, .buf, .buf.cap)`) and only then publishes the byte count with
// `.buf.len = n`. Zeroing [oldLen, n) there would erase the bytes just read —
// measured: `read-byte` returned nothing and every bufio test failed. The raiser
// owns the content; the compiler only guarantees the memory exists.
//
// 🔴 `cap == 0` with non-NULL data is a BORROWED view (string -> []byte
// coercion) that aliases someone else's storage. Such a view is never grown and
// never freed — growing it would malloc a fresh buffer and free a pointer this
// code does not own (the source string's), a use-after-free. Its `len` stays
// within the source string's length, so the store invariant holds without help.
func (c *codegen) ensureContainerStorageForLen(slot, recvLT string, ty *Type, nV string) {
	// Element size: a str's backing store is bytes; a slice's is its element.
	elemSz := "1"
	if ty.Kind == KindSlice && ty.Elem != NoType {
		if et := c.mod.Type(ty.Elem); et != nil {
			elemSz = c.typeSizeOperand(c.llvmTypeOf(et))
		}
	}
	// Both container layouts store data as a REAL pointer (%str-long and %vec
	// alike), so there is no ptrtoint/inttoptr at this boundary any more.
	const dataLT = "i8*"
	// Header field readers, picked by layout so the register names in the dump
	// say which container is being touched (both are `load i32` + zext).
	hdrLoad := c.vecHeaderLoadI64
	if recvLT == "%str-long" {
		hdrLoad = c.strHeaderLoadI64
	}
	// Field 2 is data, field 1 is cap.
	c.loadSeq++
	dg := fmt.Sprintf("%%lsg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 2\n", dg, recvLT, recvLT, slot)
	c.loadSeq++
	dv := fmt.Sprintf("%%lsv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", dv, dg)
	c.loadSeq++
	cg := fmt.Sprintf("%%lcg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 1\n", cg, recvLT, recvLT, slot)

	// is-null test: %str-long holds a pointer, %vec an integer.
	c.loadSeq++
	isnull := fmt.Sprintf("%%lsn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i8* %s, null\n", isnull, dv)
	c.loadSeq++
	lAlloc := fmt.Sprintf("lsA.%d", c.loadSeq)
	lCheck := fmt.Sprintf("lsC.%d", c.loadSeq)
	lGrow := fmt.Sprintf("lsG.%d", c.loadSeq)
	lDone := fmt.Sprintf("lsD.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isnull, lAlloc, lCheck)

	// check block: a buffer exists — does it hold n elements?
	fmt.Fprintf(c.sb, "%s:\n", lCheck)
	ci := hdrLoad(cg)
	c.loadSeq++
	posCap := fmt.Sprintf("%%lspc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, 0\n", posCap, ci)
	c.loadSeq++
	need := fmt.Sprintf("%%lsnd.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", need, nV, ci)
	c.loadSeq++
	tooSmall := fmt.Sprintf("%%lsts.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", tooSmall, posCap, need)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", tooSmall, lGrow, lDone)

	fmt.Fprintf(c.sb, "%s:\n", lAlloc)
	c.loadSeq++
	sizeReg := fmt.Sprintf("%%lssz.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", sizeReg, nV, elemSz)
	c.loadSeq++
	buf := fmt.Sprintf("%%lsbuf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, sizeReg)
	// Zero it: for owned element types (e.g. []str) the first `a[i] = v` drops
	// the previous element, and garbage there would free() a wild pointer.
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", buf, sizeReg)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", buf, dg)
	// cap = n: the buffer is exactly big enough for the length being written,
	// and cap > 0 marks the container as owning its buffer (cap == 0 means
	// "borrowed view" and must never be freed).
	if recvLT == "%str-long" {
		c.strHeaderStoreI64(cg, nV)
	} else {
		c.vecHeaderStoreI64(cg, nV)
	}
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)

	// grow block: the buffer exists but is too small for the published length.
	// newCap = max(n, cap*2); copy the live elements (a shallow copy of the
	// descriptors — ownership moves to the new array, exactly like
	// ensureVecBuffer's grow), then free the old buffer.
	fmt.Fprintf(c.sb, "%s:\n", lGrow)
	c.loadSeq++
	dbl := fmt.Sprintf("%%lsdb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, 2\n", dbl, ci)
	c.loadSeq++
	over := fmt.Sprintf("%%lsov.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", over, dbl, nV)
	c.loadSeq++
	newCap := fmt.Sprintf("%%lsnc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", newCap, over, dbl, nV)
	c.loadSeq++
	gsz := fmt.Sprintf("%%lsgs.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", gsz, newCap, elemSz)
	c.loadSeq++
	gbuf := fmt.Sprintf("%%lsgb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", gbuf, gsz)
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", gbuf, gsz)
	// Copy min(len, cap) elements — never more than the old buffer holds.
	c.loadSeq++
	lg := fmt.Sprintf("%%lslg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", lg, recvLT, recvLT, slot)
	li := hdrLoad(lg)
	c.loadSeq++
	lenOver := fmt.Sprintf("%%lslo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", lenOver, li, ci)
	c.loadSeq++
	copyN := fmt.Sprintf("%%lscn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", copyN, lenOver, ci, li)
	c.loadSeq++
	cbytes := fmt.Sprintf("%%lscb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", cbytes, copyN, elemSz)
	oldp := dv
	c.decl("declare void @llvm.memcpy.p0i8.p0i8.i64(i8*, i8*, i64, i1)")
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", gbuf, oldp, cbytes)
	c.decl("declare void @free(i8*)")
	fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", oldp)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", gbuf, dg)
	if recvLT == "%str-long" {
		c.strHeaderStoreI64(cg, newCap)
	} else {
		c.vecHeaderStoreI64(cg, newCap)
	}
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)

	fmt.Fprintf(c.sb, "%s:\n", lDone)
}

// emitSetField lowers `recv.field = v`: compute the field address via GEP into
// the receiver's struct slot and store v there.
func (c *codegen) emitSetField(inst *Inst) error {
	recvSlot := c.valSlot[inst.Args[0]]
	if recvSlot == "" {
		return c.failAbort(inst, codegenTraceID, "setfield receiver has no slot in func %d", c.cf)
	}
	recvRaw := ""
	recvLT := ""
	var recvTy *Type
	if val := c.mod.Value(inst.Args[0]); val != nil {
		if t := c.mod.Type(val.Type); t != nil {
			recvRaw = t.Raw
			recvLT = c.llvmTypeOf(t)
			recvTy = t
		}
	}
	if recvLT == "" {
		recvLT = "%" + sanitize(recvRaw)
	}
	// Lvalue projection: when the receiver was read out of a struct field or a
	// container element (`self.pool.nodes[i].kind = x`, `o.i.v = n`), its alloca
	// holds a COPY and the store below would be lost. Redirect the write at the
	// real storage (GEP chain from the addressable base) instead.
	if p, ptid, projected := c.lvalueAddrOf(inst.Args[0], inst); projected && p != "" && os.Getenv("NOLANG_LV_FIELD") == "" && !c.valueStoredAsWhole(inst.Args[0]) {
		if pt := c.mod.Type(ptid); pt != nil {
			recvSlot = p
			recvTy = pt
			recvRaw = pt.Raw
			recvLT = c.llvmTypeOf(pt)
		}
	}
	// VIEW auto-deref: a `&T` view is `T*`; writing a field through it must
	// load the stored pointer first so the GEP lands on the borrowed struct
	// (otherwise the store writes into the view's own slot and is lost).
	if c.isViewValue(inst.Args[0]) && strings.HasSuffix(recvLT, "*") {
		c.loadSeq++
		pv := fmt.Sprintf("%%vld.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", pv, recvLT, recvLT, recvSlot)
		recvLT = strings.TrimSuffix(recvLT, "*")
		recvRaw = ty.StripViewRaw(recvRaw)
		recvSlot = pv
		if id := c.mod.internType(recvRaw); id != NoType {
			recvTy = c.mod.Type(id)
		}
	}
	// `%txt` length write. %txt = { [255 x i8] buf, i8 len } -- the length is an
	// **i8 at field 1**, not the i64 field 0 that %str-long/%vec use. The generic
	// path below takes the store type from the RHS (an i64), so it emitted
	//   store i64 %n, i64* <gep to %txt field 1>
	// an 8-byte write starting one byte before the end of the 256-byte struct:
	// out of bounds, i.e. UB, and the length byte then reads back as garbage
	// (observed: 0). Every txt method that publishes its result via `out.len = n`
	// (txt.slice / txt.split / txt.replace-n / ...) therefore returned an EMPTY
	// value, which is also why txt.split produced the right number of empty
	// parts. Truncate to i8 and clamp into 0..255 so the write stays in bounds.
	// NOTE: do NOT short-circuit `%str-long` len/cap writes here. The generic
	// container pseudo-field path below calls ensureContainerStorageForLen
	// first (`X.len = n` on a zero-initialised str must back the length with a
	// real buffer), and derives the store type from StructFields["str"], which
	// is now u32/i32 — so it already emits the correct 4-byte store. An early
	// return here silently skipped the allocation and made `path.dir()` on an
	// empty path lose its length (measured: 1 -> 0).
	if recvLT == "%txt" && inst.Str == "len" {
		_, valV := c.loadVal(inst.Args[1])
		valLT, _ := c.ptype(inst.Args[1])
		if valLT == "" {
			valLT = "i64"
		}
		v := valV
		switch {
		case valLT == "i8":
			// already byte-sized
		case valLT == "i32":
			c.loadSeq++
			t := fmt.Sprintf("%%tlx.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = trunc i32 %s to i8\n", t, v)
			v = t
		default:
			// i64 (and any other integral): clamp into [0, 255] first.
			c.loadSeq++
			lt0 := fmt.Sprintf("%%tln.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = icmp slt i64 %s, 0\n", lt0, v)
			c.loadSeq++
			cl0 := fmt.Sprintf("%%tlz.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 0, i64 %s\n", cl0, lt0, v)
			c.loadSeq++
			gt := fmt.Sprintf("%%tlg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = icmp ugt i64 %s, 255\n", gt, cl0)
			c.loadSeq++
			cl := fmt.Sprintf("%%tlc.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 255, i64 %s\n", cl, gt, cl0)
			c.loadSeq++
			t := fmt.Sprintf("%%tlt.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", t, cl)
			v = t
		}
		c.loadSeq++
		gep := fmt.Sprintf("%%tlp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", gep, recvSlot)
		fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", v, gep)
		return nil
	}
	if isOptionType(recvLT) {
		// `?T.field = v`: peel the option (field 1 holds the inline payload),
		// then GEP into the inner struct's field and store v there.
		elem := ""
		if ot := c.mod.tyOf(recvRaw); ot.IsOption() {
			elem = ot.ElemRaw()
		}
		_, payloadLT := c.optionType(elem)
		innerRaw := elem
		structKey := c.structKeyOf(innerRaw)
		if structKey == "" {
			structKey = innerRaw
		}
		idx, ok := c.mod.FieldIndex(structKey, inst.Str)
		if !ok {
			return c.failAbort(inst, codegenTraceID, "setfield: field %q not found on %q (option %q) in func %d", inst.Str, innerRaw, recvRaw, c.cf)
		}
		valLT, valV := c.loadVal(inst.Args[1])
		fieldLT := valLT
		if fieldLT == "" {
			fieldLT = "i64"
		}
		// Overflow-default: if the RHS is ?T (an %option) but the field is a
		// scalar, unwrap the ok payload before storing — mirror legacy, which
		// stores the scalar payload, not the whole {tag,payload} struct. Without
		// this, opt rejects the store as "defined with type '%option' but
		// expected 'i64'" and the build fails under NOLANG_MIR=3.
		if strings.HasPrefix(recvLT, "%option") && !strings.HasPrefix(fieldLT, "%option") && fieldLT != "%str-long" && fieldLT != "%vec" {
			pl, plt := c.optionPayloadOf(inst.Args[1], valV, recvLT)
			if pl == "" {
				pl, plt = valV, recvLT
			}
			if cv2 := c.coerce(plt, pl, fieldLT); cv2 != "" {
				valV = cv2
			} else {
				valV = pl
			}
		}
		// Fixed-array RHS into a slice-typed (option-wrapped) field: same
		// [N x T] -> %vec coercion as the plain setfield path below, and the
		// same caveat — the test must be on the RHS's own type (`valLT`), not on
		// `fieldLT`, which here merely mirrors it but is overwritten by the
		// coercion. It also uses vecFromArraySink (heap-owned copy / deep clone)
		// rather than a cap==0 borrow view over the stack array: the option
		// payload lives inside a field that can escape this frame, where a
		// borrow view would dangle.
		if strings.HasPrefix(valLT, "[") {
			if fi := c.mod.StructFields[structKey]; idx < len(fi) && strings.HasPrefix(fi[idx].TypeRaw, "[]") {
				if rs := c.valSlot[inst.Args[1]]; rs != "" {
					valV = c.vecFromArraySink(valLT, rs, c.arrayElemTypeID(inst.Args[1]))
					fieldLT = "%vec"
					valLT = "%vec"
				}
			}
		}
		pg := c.optPayloadTypedAddr(recvSlot, payloadLT, payloadLT)
		c.loadSeq++
		gp := fmt.Sprintf("%%gp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gp, payloadLT, payloadLT, pg, idx)
		if c.emitOwnedLeafFieldStore(structKey, idx, fieldLT, valLT, valV, gp) {
			return nil
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, valV, fieldLT, gp)
		return nil
	}
	valLT, valV := c.loadVal(inst.Args[1])
	fieldLT, _ := c.ptype(inst.Args[1])
	if fieldLT == "" {
		fieldLT = "i64"
	}
	// `ptype` answers with the RHS's OWN type, so for an option-valued RHS it
	// returns %option, and the unwrap test below (`!HasPrefix(fieldLT,
	// "%option")`) could never fire: emitSetField stored the whole
	// {tag, payload} aggregate through the 8-byte field pointer, so the tag
	// landed in the target field and the payload bled into the NEXT one
	// (`v.major = it` silently assigning v.minor). The field's DECLARED type is
	// what the store must satisfy, so re-derive it here (non-struct receivers
	// have no StructFields entry and keep the RHS-derived type).
	if dft := c.declaredFieldLT(recvRaw, inst.Str); dft != "" {
		fieldLT = dft
	}
	// Overflow-default: if the RHS is ?T (an %option) but the field is a scalar,
	// unwrap the ok payload before storing — mirror legacy, which stores the
	// scalar payload, not the whole {tag,payload} struct. Without this, opt
	// rejects the store as "defined with type '%option' but expected 'i64'" and
	// the build fails under NOLANG_MIR=3. Mirrors emitIndexStore's unwrap.
	if strings.HasPrefix(valLT, "%option") && !strings.HasPrefix(fieldLT, "%option") && fieldLT != "%str-long" && fieldLT != "%vec" {
		pl, plt := c.optionPayloadOf(inst.Args[1], valV, valLT)
		if pl == "" {
			pl, plt = valV, valLT
		}
		if cv2 := c.coerce(plt, pl, fieldLT); cv2 != "" {
			valV = cv2
		} else {
			valV = pl
		}
	}
	// Scalar integer width mismatch: fieldLT was re-derived from the field
	// DECLARATION above, but valV still carries the RHS's own integer width. A
	// char/bool RHS is LLVM i32 while an i64 field needs i64 (and a []byte/i8
	// field needs i8), so the generic `store fieldLT valV` at the end of this
	// function emitted `store i64 %lv` with %lv defined as i32 -> opt-verify
	// "defined with type 'i32' but expected 'i64'" and the build failed. The
	// existing branches below all handle aggregates (%str-long/%txt/%vec/option/
	// [N x T]/pointer) but let a bare int->int width gap slip through. Widen or
	// truncate to the field's width via coerceInt (char/bool are non-negative, so
	// its sext is equivalent to the intended zext). std regexp.no's
	// `.tmp-atom-char = c` (char -> i64 field) hit exactly this.
	if vw, vwOK := intWidth(valLT); vwOK {
		if fw, fwOK := intWidth(fieldLT); fwOK && vw != fw {
			valV = c.coerceInt(valV, valLT, fieldLT)
			valLT = fieldLT
		} else if fieldLT == "double" || fieldLT == "float" {
			// Integer -> floating-point FIELD. fieldLT was re-derived from the
			// field DECLARATION above, so `r.x = 10` on `rect{ x f64 }` reaches
			// the generic `store double %lv, double* %gp` at the end of this
			// function with %lv still defined as i64 -> opt-verify fails with
			// "'%lv' defined with type 'i64' but expected 'double'" and clang
			// only reports it at LINK time. The arithmetic path (coerceInt) and
			// emitIndexStore both already convert; the field store did not, which
			// forced every f64 literal in noui to be written with a `.0`.
			valV = c.coerceIntSigned(inst.Args[1], valV, valLT, fieldLT)
			valLT = fieldLT
		}
	}
	// Container pseudo-fields (len/cap/data) for slice/str are layout-derived
	// and have no StructFields entry. Handle them via GEP into the aggregate,
	// exactly mirroring emitLenCap's read path. This is what lets std methods
	// like vec.push write `self.len = self.len + 1` under pure MIR.
	if recvTy != nil && (recvTy.Kind == KindSlice || recvTy.Kind == KindStr) {
		if idx, ok := containerFieldIndex(inst.Str); ok {
			// `X.len = n` on a container that has NO buffer yet (a freshly
			// zero-initialised str field, e.g. `p.nodes[i].str-val.len = 3`)
			// used to write the length while leaving data NULL, so the very
			// next `X[0] = b` / `X.len()` dereferenced null and SIGSEGV'd.
			// Back the length write with an allocation so the container really
			// has n elements' worth of storage.
			if inst.Str == "len" {
				// n has to be i64 for the allocation / gap arithmetic inside;
				// the store below narrows it to the u32 header field itself.
				if valLT != "i64" {
					if cv := c.coerce(valLT, valV, "i64"); cv != "" {
						valV = cv
						valLT = "i64"
					}
				}
				c.ensureContainerStorageForLen(recvSlot, recvLT, recvTy, valV)
			}
			c.loadSeq++
			gep := fmt.Sprintf("%%gp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, recvLT, recvLT, recvSlot, idx)
			if (recvLT == "%str-long" || recvLT == "%vec") && idx <= 1 {
				// len/cap are u32 fields in BOTH headers. The generic
				// `store i64` would write 8 bytes through an opaque pointer and
				// clobber the adjacent header field (a len write zeroing cap
				// turns the container into a "borrowed view" and leaks its
				// buffer). Narrow at the boundary.
				v := valV
				if valLT != "i64" {
					if cv := c.coerce(valLT, v, "i64"); cv != "" {
						v = cv
					}
				}
				if recvLT == "%str-long" {
					c.strHeaderStoreI64(gep, v)
				} else {
					c.vecHeaderStoreI64(gep, v)
				}
			} else {
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, valV, fieldLT, gep)
			}
			return nil
		}
	}
	structKey := c.structKeyOf(recvRaw)
	if structKey == "" {
		structKey = recvRaw
	}
	idx, ok := c.mod.FieldIndex(structKey, inst.Str)
	if !ok {
		return c.failAbort(inst, codegenTraceID, "setfield: field %q not found on %q in func %d", inst.Str, recvRaw, c.cf)
	}
	// The field's DECLARED type is authoritative — `fieldLT` above is derived
	// from the RHS (`c.ptype(inst.Args[1])`), which is the same value only when
	// the assignment is well-typed. Two cases where it is not:
	//
	// 1. A `str` field receiving a `txt` VALUE (the mirror of the `txt` field
	//    case handled further down). `fieldLT` was `%txt` while the field is a
	//    `%str-long`, and because an owned `str` field is a POINTER field the
	//    store took the pointer-field branch: it wrote through `ptrFieldAddr`
	//    and then ran the owned-leaf clone walk with `%txt` as the STRUCT type
	//    while indexing the DECLARED struct's field list, emitting
	//      getelementptr inbounds %txt, ptr %gp14, i32 0, i32 2
	//    — field 2 of a 2-field struct -> "invalid getelementptr indices".
	//    Repro: `point { s str }` ; `p.s = t` where t is a txt.
	//    Convert to an OWNED %str-long: @str_from_const mallocs, so the field
	//    must not borrow the txt's inline buffer (it dies with the txt).
	//
	// 2. Any other aggregate whose layout differs from the declared field's
	//    (e.g. an array assigned to a `txt` field). `no vet` reports 0 errors
	//    for this — struct field assignment types are not checked — and the
	//    old behaviour wrote the RHS's bytes into the field, leaving the `%txt`
	//    length byte at 0 so every read came back empty. Refuse instead.
	//    `%vec`/`%str-long` are excluded on both sides: historically they were
	//    layout-identical 24-byte triples, but %str-long is 16 bytes now, so the
	//    exclusion is type-based only (a fixed-array RHS
	//    reaching a slice field is converted just below, and a slice RHS
	//    reaching a fixed-array field is accepted).
	//
	// 3. A SLICE field (`%vec`) is handled separately, before the generic case:
	//    all slices share the same `%vec` LLVM type whatever their element, so
	//    an element-type mismatch is invisible to the store and only shows up
	//    later when the DECLARED element stride is used to read the buffer.
	//    See sliceFieldStoreMismatch for the measured symptoms.
	if f, ok := c.fieldAt(structKey, idx); ok {
		if ft := c.mod.Type(c.mod.internType(f.TypeRaw)); ft != nil {
			declaredLT := c.llvmTypeOf(ft)
			switch {
			case declaredLT == "%str-long" && valLT == "%txt":
				valV = c.strValueFromTxtValue(valV)
				valLT = "%str-long"
				fieldLT = "%str-long"
			case declaredLT == "%vec":
				if reason := c.sliceFieldStoreMismatch(ft, inst.Args[1], valLT); reason != "" {
					// Include the detail in the returned error too: returning
					// from here short-circuits before EmitLLVM aggregates
					// c.errs, so a bare `fmt.Errorf("setfield ...")` would hide
					// it from the user.
					msg := fmt.Sprintf("field %q of %q is declared '%s' but the assigned value is '%s': %s",
						inst.Str, recvRaw, ft.Raw, c.rawTypeOfValue(inst.Args[1]), reason)
					return c.failAbort(inst, codegenTraceID, "setfield: %s", msg)
				}
			case declaredLT == "%txt" && valLT == "%vec":
				// A slice VALUE into a `txt` field. The generic case below
				// excludes `%vec`, so this used to slip through and store a
				// 24-byte {len,cap,data} header into the 256-byte txt buffer:
				// the i8 length byte (offset 255) kept its 0, so the field read
				// back empty while `.len()` reported the vec's length.
				msg := fmt.Sprintf("field %q of %q is declared '%s' but the assigned value is '%s' — a slice cannot back a fixed 256-byte txt buffer",
					inst.Str, recvRaw, ft.Raw, c.rawTypeOfValue(inst.Args[1]))
				return c.failAbort(inst, codegenTraceID, "setfield: %s", msg)
			case declaredLT != fieldLT && isAggregateLLVM(declaredLT) && isAggregateLLVM(fieldLT) &&
				declaredLT != "%vec" && declaredLT != "%str-long" &&
				fieldLT != "%vec" && fieldLT != "%str-long":
				// Include the detail in the returned error too: returning from
				// here short-circuits before EmitLLVM aggregates c.errs, so a
				// bare `fmt.Errorf("setfield ...")` would hide it from the user.
				msg := fmt.Sprintf("field %q of %q is declared '%s' but the assigned value is '%s' — different aggregate layouts cannot be stored",
					inst.Str, recvRaw, declaredLT, fieldLT)
				return c.failAbort(inst, codegenTraceID, "setfield: %s", msg)
			}
		}
	}
	// Fixed-array RHS stored into a slice-typed field (`c.data = [1,2,3]` where
	// `data []i64`): coerce [N x T] -> %vec (an owned heap copy, see
	// vecFromArraySink) so the field holds a real slice header. Legacy treats
	// [N]T as []T pointing at the array's storage; without this the raw array
	// bytes are written into the 24-byte %vec slot, so `.len()` reads the first
	// element and `.[i]` derefs the (misread) data pointer -> SIGSEGV.
	//
	// The test is on `valLT` (the RHS's OWN type), NOT on `fieldLT`: fieldLT is
	// re-derived from the field DECLARATION a few lines above (declaredFieldLT),
	// so for a `[]T` field it is already `%vec` before this point and the old
	// `HasPrefix(fieldLT, "[")` test could never fire. The array therefore fell
	// through to the generic `store %vec %arr, %vec*` with `%arr` really an
	// `[N x T]` -> opt-verify "'[2 x i64]' defined with type ... but expected
	// '%vec'" (measured: a `box{ buf []i64 }` literal built inside a function,
	// `b [2]i64` a parameter; the same literal at top level took a different
	// path and happened to build). `vecFromArraySink` needs the array's own LLVM
	// type for its GEP, so pass `valLT` for that too.
	if strings.HasPrefix(valLT, "[") {
		if fi := c.mod.StructFields[structKey]; idx < len(fi) && strings.HasPrefix(fi[idx].TypeRaw, "[]") {
			if rs := c.valSlot[inst.Args[1]]; rs != "" {
				// The sink that follows decides WHO owns the buffer, and the two
				// cases need opposite inputs:
				//
				//  * an owned-`%vec`-leaf field (the hashmap_*/static_hashmap_*
				//    allowlist) is written by emitOwnedLeafFieldStore, which
				//    DEEP-CLONES the incoming %vec. Hand it a cheap cap==0 borrow
				//    view over the array: the clone is the only heap copy. Handing
				//    it an owned copy instead would leave that copy's buffer
				//    unreachable (nothing drops the temporary) — one leaked
				//    buffer per literal field.
				//  * every other slice field is stored as-is, so it must receive
				//    an OWNED copy (vecFromArraySink: heap memcpy / deep clone);
				//    a borrow view would dangle as soon as this frame pops.
				if ft := c.mod.Type(c.mod.internType(fi[idx].TypeRaw)); ft != nil &&
					c.mod.StructFieldIsOwnedLeaf(structKey, idx) &&
					c.ownedLeafCloneFunc(ft) != "" && c.ownedLeafFreeFunc(ft) != "" {
					valV = c.vecViewValue(valLT, rs)
				} else {
					valV = c.vecFromArraySink(valLT, rs, c.arrayElemTypeID(inst.Args[1]))
				}
				fieldLT = "%vec"
				valLT = "%vec"
			}
		}
	}
	// %vec RHS stored into a FIXED-ARRAY field (`id [3]byte` initialized by the
	// array literal `[1,2,3]`): the frontend lowers that literal to a heap-backed
	// slice, so the RHS value is `%vec` while the field's DECLARED type is
	// [N x T]. The generic store below takes the store type from the declared
	// field, so it emitted `store [3 x i8] %lv, [3 x i8]* %gp` with `%lv` really
	// defined as `%vec` -> opt-verify "'%lv' defined with type '%vec' but
	// expected '[3 x i8]'". Mirror vecFromArraySink on the store side: copy the
	// slice's contiguous element buffer into the inline field (N*sizeof(T)
	// bytes). Sound for trivially-copyable elements, the same limitation the
	// reverse array<->slice coercion already accepts.
	if strings.HasPrefix(fieldLT, "[") && valLT == "%vec" {
		if vecSlot := c.valSlot[inst.Args[1]]; vecSlot != "" {
			dp := c.vecLoadData(vecSlot)
			c.loadSeq++
			gp := fmt.Sprintf("%%vaf.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gp, recvLT, recvLT, recvSlot, idx)
			c.emitMemcpy(gp, dp, c.typeSizeOperand(fieldLT))
			c.cloneStructFieldLeaves(structKey, idx, gp, fieldLT)
			return nil
		}
	}
	structLT := recvLT
	c.loadSeq++
	gep := fmt.Sprintf("%%gp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, structLT, structLT, recvSlot, idx)
	// POINTER FIELD (Phase 1 layout flip): the slot holds a `%T*`, so the value
	// must be written into the POINTEE -- never into the slot itself (that
	// overruns the 8-byte slot) and never as the source's own pointer.
	//
	// The pointee is reused when it already exists rather than reallocated. Two
	// reasons: an in-place overwrite is what value assignment means, and
	// reallocating leaks the previous pointee on every store (a loop that
	// assigns the field would leak one pointee per iteration).
	//
	// Copying rather than sharing the source's pointer is deliberate for Phase
	// 1. Sharing would be a DOUBLE FREE: the source is still live (its owner
	// drops it later) and nothing yet records that this field merely borrows.
	// Sharing is what Phase 1.5 introduces, and only for a field PROVEN to
	// borrow from a parameter. So Phase 1 accepts the copy cost; the json pool
	// keeps being copied until the borrow mechanism lands.
	if f, ok := c.fieldAt(structKey, idx); ok && c.fieldIsPointer(f) {
		p := c.ptrFieldAddr(fieldLT, gep)
		// memcpy only when valV is exactly the source slot's own value; if the
		// value was coerced above (option unwrap), copying the raw slot would
		// copy the wrong bytes.
		if srcSlot := c.valSlot[inst.Args[1]]; srcSlot != "" && valLT == fieldLT && c.shouldUseMemcpy(fieldLT) {
			c.emitMemcpy(p, srcSlot, c.typeSizeOperand(fieldLT))
		} else {
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, valV, fieldLT, p)
		}
		c.cloneStructFieldLeaves(structKey, idx, p, fieldLT)
		return nil
	}
	// #83 SROA guard: for large aggregate field types, use memcpy from the
	// source slot to the GEP'd field address instead of load+store.
	if c.shouldUseMemcpy(fieldLT) {
		if srcSlot := c.valSlot[inst.Args[1]]; srcSlot != "" {
			sz := c.typeSizeOperand(fieldLT)
			oldSlot, oldKey := c.snapshotOldStructField(structKey, idx, gep, fieldLT)
			c.emitMemcpy(gep, srcSlot, sz)
			c.cloneStructFieldLeaves(structKey, idx, gep, fieldLT)
			if !c.structFieldMayEscapeIntoContainer(structKey, oldKey) {
				c.freeSnapshotStructField(oldSlot, fieldLT, oldKey)
			}
			return nil
		}
	}
	// OWNED `str` FIELD: deep-clone the incoming value. A plain
	// `store %str-long` copies only the {len,cap,data} descriptor, so the field
	// ends up SHARING the source's heap buffer; when the source is reassigned or
	// dropped, @str_free runs on it and the field dangles. Verified before this
	// fix:
	//   `s = 'C'; p.name = s; s = 'D'; print(p.name)`  ->  printed ""
	//   `mk = (n str) (out ?person) { p.name = n; out = p }` -> the caller freed
	//   the argument and `it.name` was lost entirely.
	//
	// The PREVIOUS occupant is freed, which is only sound because struct copies
	// now deep-copy their owned leaves (emitLeafStructClone + the
	// moveStructSharesHeap promotion). Before that, `b = a` shared the leaf
	// buffer, so freeing the old occupant on `b.name = 'B'` freed a buffer
	// `a.name` still read — verified, it turned `leafshare.no` from `A/A/B`
	// into `A//B`. That is why the first version of this clone had to leak:
	// measured at 206 MB vs 2.7 MB for 200 assignments of a 1 MiB string.
	//
	// Order matters: load the old descriptor, clone the incoming value, store
	// the clone, then free. Cloning BEFORE the free keeps `p.name = p.name`
	// correct (the clone is independent of the buffer being released).
	// A `txt` FIELD written from a str value.
	//
	// fieldLT above is derived from the RHS (`c.ptype(inst.Args[1])`), not from
	// the field's declaration, so a `txt` field was handed `%str-long`. The
	// clone block below then loaded/cloned/stored a 16-byte %str-long descriptor
	// into a 256-byte %txt field: the i8 length byte (field 1, offset 255) kept
	// its zeroinitializer value 0, so EVERY read of the field came back empty.
	//   point { s txt }
	//   p = point { s: 'a-b-c' }
	//   print(p.s)            ; printed "" and p.s.len() == 0
	// (a `str` field is unaffected: there fieldLT == the real field type.)
	if valLT == "%str-long" {
		if f, ok := c.fieldAt(structKey, idx); ok {
			if ft := c.mod.Type(c.mod.internType(f.TypeRaw)); ft != nil && c.llvmTypeOf(ft) == "%txt" {
				valV = c.txtValueFromStr(valV)
				valLT = "%txt"
				fieldLT = "%txt"
			}
		}
	}
	if c.emitOwnedLeafFieldStore(structKey, idx, fieldLT, valLT, valV, gep) {
		return nil
	}
	oldSlot, oldKey := c.snapshotOldStructField(structKey, idx, gep, fieldLT)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, valV, fieldLT, gep)
	c.cloneStructFieldLeaves(structKey, idx, gep, fieldLT)
	if !c.structFieldMayEscapeIntoContainer(structKey, oldKey) {
		c.freeSnapshotStructField(oldSlot, fieldLT, oldKey)
	}
	return nil
}

// sliceFieldStoreMismatch reports why a slice-typed struct field may not accept
// the value at `val`, or "" when the store is legal.
//
// Every slice is `%vec` — a 24-byte {len, cap, data} header — whatever its
// element type, so a slice-to-slice store never fails at the LLVM level: the
// header shape is identical, and under opaque pointers even `%str-long*` and
// `%vec*` are the same `ptr`. The damage appears later, when the DECLARED
// element stride is used to read the buffer. Measured before this guard, all
// with `no vet` reporting 0 errors:
//
//	[]i64 -> []str field : trace/BPT trap (element 1 read at offset 8 as a
//	                       {len,cap,data}, then freed as a heap pointer)
//	[]str -> []i64 field : printed 4 — element 1 read at offset 8, the len
//	                       field of element 0, instead of at offset 24
//	[]txt -> []str field : empty string — offset 24 instead of 256
//	txt   -> []i64 field : len printed 478560413032
//	txt   -> []byte field: len printed 478560413032
//	str   -> []i64 field : len 2 (a BYTE count) read as i64 elements
//	str   -> []str field : len 2, elements are byte fragments
//
// The element LLVM type must therefore match. The documented puns stay legal
// and are deliberately let through:
//
//   - `[N]T -> []T`: the array->slice conversion below copies with the ARRAY's
//     element width while every later read uses the FIELD's stride. A fixed
//     array reaching a slice field is what std relies on, so this direction is
//     not rejected wholesale: only the unsafe element pairs are (see the array
//     branch in the body).
//   - `str -> []byte`: both sides are the same {len,cap,data} header AND the
//     element is i8, so the byte view is exactly what std relies on.
func (c *codegen) sliceFieldStoreMismatch(declared *Type, val ValueID, valLT string) string {
	de := c.elemLTOfType(declared)
	valRaw := c.rawTypeOfValue(val)
	switch {
	case valLT == "%vec":
		// Slice to slice: every later read uses the FIELD's element stride, so
		// the element types must match exactly.
		vt := c.mirTypeOfValue(val)
		if vt == nil {
			return ""
		}
		if ve := c.elemLTOfType(vt); ve != de {
			return fmt.Sprintf("a slice read uses the field's element stride, so storing '%s' (element LLVM %s) into a '%s' field (element LLVM %s) would misread every element",
				valRaw, ve, declared.Raw, de)
		}
	case strings.HasPrefix(valLT, "["):
		// Fixed array decaying to the slice. The conversion below
		// (vecFromArraySink) copies with the ARRAY's element width while every
		// later read uses the FIELD's stride, so only the UNSAFE directions are
		// refused:
		//   - an AGGREGATE field element — a %str-long/%txt read at a 16/256
		//     byte stride over a buffer sized for the array's element. This is
		//     the `[3]i64 -> []str` trace/BPT trap.
		//   - a field element WIDER than the array's — an 8-byte read at
		//     offset 0 of a narrower buffer.
		// A NARROWER scalar field element stays allowed: `[3]i64 -> []byte` is
		// what an anonymous struct literal produces when its field type is not
		// propagated to the array literal, and every read stays inside the
		// buffer, so it is the pre-existing wrong-VALUE behaviour (elements read
		// at the wrong width) rather than a memory error.
		// tests/uninit-output.no depends on this staying rc=0; making it
		// correct needs the lowering to infer `[3]byte` from the field type.
		vt := c.mirTypeOfValue(val)
		if vt == nil {
			return ""
		}
		ve := c.elemLTOfType(vt)
		if ve == de {
			return ""
		}
		if isAggregateLLVM(de) {
			return fmt.Sprintf("the field's element '%s' is an aggregate read over a buffer sized for '%s' elements, so storing '%s' into a '%s' field would read out of bounds",
				de, ve, valRaw, declared.Raw)
		}
		if dSz, dOk := mirStaticTypeSize(de); dOk {
			if vSz, vOk := mirStaticTypeSize(ve); vOk && dSz > vSz {
				return fmt.Sprintf("the field's element '%s' is wider than the array's '%s' element, so storing '%s' into a '%s' field would read past the buffer",
					de, ve, valRaw, declared.Raw)
			}
		}
	case valLT == "%txt":
		return fmt.Sprintf("a txt is a fixed 256-byte inline buffer, not a slice header, so it cannot back a '%s' field", declared.Raw)
	case valLT == "%str-long" && de != "i8":
		return fmt.Sprintf("a str is a byte sequence, so it can only fill a []byte field, not a '%s' one", declared.Raw)
	}
	return ""
}

// cloneStructFieldLeaves deep-copies the inline owned `str` leaves of the
// STRUCT-TYPED value that was just written into `recv.field` (at `dst`).
//
// A struct-typed field write is a bitwise copy — memcpy or a plain `store` —
// which duplicates the `{len,cap,data}` descriptor of every inline `str` inside
// WITHOUT duplicating the buffer. The field and the source then share one
// buffer while both are eventually dropped, so whichever side is released first
// pulls the memory out from under the other:
//
//	outer { p inner }        inner { name str }
//	c = outer { p: obj.p }   ; obj borrowed -> caller still owns the buffer
//	... drop the child ...   ; parent's `p.name` now reads freed memory
//
// Verified before this fix (`o10.no`): the child printed `alice`, then dropping
// it turned the parent's `p.name` into an empty string; with an option-held
// parent the child was already blank on the first read.
//
// This is the struct-field mirror of the `%str-long` clone a few lines above
// (same reasoning, one level of indirection deeper). It is deliberately
// unconditional: deciding "is the source still live?" needs liveness the
// codegen does not carry, and an unnecessary clone only costs a copy, whereas a
// missed clone is a use-after-free.
//
// Scope, both deliberate:
//   - Built-in container types are skipped: `%vec`/`%str-long`/`%option` ARE in
//     StructFields, and cloning them as user structs would store 24 bytes into
//     an 8-byte slot.
//   - Fixed arrays of structs are skipped: `emitLeafFieldsCloneR` walks struct
//     fields, not array elements, so it would clone nothing while
//     `emitStructDropHelper` (which does not walk arrays either) frees nothing —
//     the two stay consistent and the array case keeps its current behaviour.
//
// structFieldMayEscapeIntoContainer reports whether a sibling field of key can
// still reach a value of type elemKey. This is a deliberately conservative alias
// guard for snapshot-free: freeing the old value of `recv.field` is only sound
// when no other part of recv holds an alias to it. A container (slice/array)
// field whose element type is elemKey is the common escape shape:
//
//	editor { current buffer  tabs []buffer }
//
// `push-current` copies `current` into `tabs` before `load-path` overwrites
// `current`. The copy deep-clones its owned leaves, so the program is correct,
// but the snapshot-free added for reassignment leaks no longer knows the old
// buffer is still reachable through `tabs` and frees it, corrupting the tab.
//
// Full escape analysis is interprocedural and out of scope here; the structural
// check is cheap and deliberately over-approximates. Fields without a matching
// container keep snapshot-free, so the nodb `.result = ok-result()` leak fix is
// preserved.
func (c *codegen) structFieldMayEscapeIntoContainer(key, elemKey string) bool {
	if key == "" || elemKey == "" {
		return false
	}
	for _, f := range c.mod.StructFields[key] {
		raw := f.TypeRaw
		if !strings.HasPrefix(raw, "[]") && !strings.HasPrefix(raw, "[?]") {
			continue
		}
		tid := c.mod.internType(raw)
		t := c.mod.Type(tid)
		if t == nil || (t.Kind != KindSlice && t.Kind != KindArray) || t.Elem == NoType {
			continue
		}
		et := c.mod.Type(t.Elem)
		if et == nil {
			continue
		}
		elem := c.mod.StructKeyOf(et.Raw)
		if elem == "" {
			elem = et.Raw
		}
		if elem == elemKey {
			return true
		}
	}
	return false
}

// snapshotOldStructField saves the current value of a struct-typed field into a
// temporary slot before the field is overwritten. cloneStructFieldLeaves gives
// the NEW value its own leaves but deliberately does not free the descriptor it
// replaces, because for a fresh move that descriptor belongs to the source and
// the source will drop it. A REASSIGNMENT has no such second owner: `.result =
// ok-result()` in a loop leaked one message buffer per call. Snapshot here, then
// freeSnapshotStructField after the new leaves have been cloned (cloning first
// keeps `p.child = p.child` from cloning a freed buffer).
//
// Callers consult structFieldMayEscapeIntoContainer before freeing the snapshot:
// a sibling container may still hold the old value.
func (c *codegen) snapshotOldStructField(structKey string, idx int, fieldAddr, fieldLT string) (string, string) {
	fields := c.mod.StructFields[structKey]
	if idx < 0 || idx >= len(fields) {
		return "", ""
	}
	subKey := c.mod.StructKeyOf(fields[idx].TypeRaw)
	if subKey == "" || !c.mod.StructHasOwnedLeafFields(subKey) {
		return "", ""
	}
	slot := c.treg("osv")
	val := c.treg("osvv")
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, fieldLT)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", val, fieldLT, fieldLT, fieldAddr)
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, val, fieldLT, slot)
	return slot, subKey
}

func (c *codegen) freeSnapshotStructField(slot, fieldLT, subKey string) {
	if slot == "" || subKey == "" {
		return
	}
	c.emitStructDropHelper(fieldLT, subKey)
	fmt.Fprintf(c.sb, "  call void @%s(%s* %s)\n", structDropName(fieldLT), fieldLT, slot)
}

func (c *codegen) cloneStructFieldLeaves(structKey string, idx int, dst, fieldLT string) {
	if fieldLT == "" || strings.HasPrefix(fieldLT, "[") || isBuiltinContainerLT(fieldLT) {
		return
	}
	fields := c.mod.StructFields[structKey]
	if idx < 0 || idx >= len(fields) {
		return
	}
	subKey := c.mod.StructKeyOf(fields[idx].TypeRaw)
	if subKey == "" {
		return
	}
	if !c.mod.StructHasOwnedLeafFields(subKey) {
		return
	}
	c.emitLeafFieldsClone(dst, fieldLT, subKey)
}

// emitLenCap lowers a container length/capacity read (OpLen / OpCap).
//
// These are properties of the container, not struct fields: the layout is
// derived from the type kind, so it works for every element type instead of
// needing a StructFields entry per slice/array type.
//
//	%str-long { len, cap, data } -> len = field 0, cap = field 1
//	%vec      { len, cap, ...  } -> len = field 0, cap = field 1
//	[N x T]   fixed array       -> len = cap = N (compile-time constant)
func (c *codegen) emitLenCap(inst *Inst) error {
	recvT := NoType
	if c.cf != NoFunc {
		if f := c.mod.Func(c.cf); f != nil {
			recvT = f.LocalTypes[inst.Args[0]]
		}
	}
	if recvT == NoType {
		if val := c.mod.Value(inst.Args[0]); val != nil {
			recvT = val.Type
		}
	}
	ty := c.mod.Type(recvT)
	if ty == nil {
		return c.failAbort(inst, codegenTraceID, "len/cap on untyped value in func %d", c.cf)
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "len/cap result has no slot in func %d", c.cf)
	}
	switch ty.Kind {
	case KindArray:
		n := int64(0)
		if len(ty.Sizes) > 0 {
			n = ty.Sizes[0]
		}
		fmt.Fprintf(c.sb, "  store i64 %d, i64* %s\n", n, dstSlot)
		return nil
	case KindStr, KindSlice:
		fieldIdx := 0
		if inst.Op == OpCap {
			fieldIdx = 1
		}
		recvLT := c.llvmTypeOf(ty)
		recvSlot := c.valSlot[inst.Args[0]]
		if recvSlot == "" {
			return c.failAbort(inst, codegenTraceID, "len/cap receiver has no slot in func %d", c.cf)
		}
		// A %vec header is only reachable through a borrow, and the ONE u32
		// field is all `.len()` / `.cap()` needs. Load the field, not the whole
		// 16-byte aggregate:
		//
		//   (a) the aggregate load drags `data` in too, so the hot path paid
		//       two loads (ldr len / ldr data) where one i32 load suffices, and
		//   (b) an aggregate load carries no alias scope, so an element store
		//       into the buffer looked like it might rewrite the header — every
		//       later `.len()` had to reload, and the reload also blocked the
		//       data-pointer loads from being CSE'd.
		//
		// Measured on the 2000-element bubble probe: `inner_swap` calls
		// `v.len()` four times per inner iteration, and each one emitted
		// `load %vec` -> 4x (ldr len + ldr data) in a 41-instruction loop.
		// vecHeaderLoadI64 already carries `!alias.scope !3`, which is what
		// pairs with the `!noalias !3` on the element stores.
		if recvLT == "%vec" {
			g := c.treg("vhg")
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 %d\n", g, recvSlot, fieldIdx)
			ev := c.vecHeaderLoadI64(g)
			fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", ev, dstSlot)
			return nil
		}
		c.loadSeq++
		lv := fmt.Sprintf("%%lc.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", lv, recvLT, recvLT, recvSlot)
		// Both headers keep len/cap as u32; the Nolang-facing `.len()` /
		// `.cap()` results are i64, so widen at the aggregate boundary.
		ev := c.hdrFieldI64(recvLT, lv, fieldIdx)
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", ev, dstSlot)
		return nil
	case KindStruct:
		if ty.Raw == "txt" {
			// txt.len reads the i8 len byte (field 1) and zero-extends to i64.
			recvSlot := c.valSlot[inst.Args[0]]
			if recvSlot == "" {
				return c.failAbort(inst, codegenTraceID, "len/cap receiver has no slot in func %d", c.cf)
			}
			c.loadSeq++
			lGEP := fmt.Sprintf("%%tlg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lGEP, recvSlot)
			c.loadSeq++
			lLd := fmt.Sprintf("%%tll.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", lLd, lGEP)
			c.loadSeq++
			lZx := fmt.Sprintf("%%tlz.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", lZx, lLd)
			fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", lZx, dstSlot)
			return nil
		}
		return c.failAbort(inst, codegenTraceID, "len/cap unsupported on struct %s in func %d", ty.Raw, c.cf)
	default:
		return c.failAbort(inst, codegenTraceID, "len/cap unsupported on %s (%s) in func %d", ty.Raw, ty.Kind, c.cf)
	}
}

// emitSliceOp lowers `a[lo:hi]` (OpSliceOp) for %vec (vec/slice) and %str-long
// (str) receivers. It allocates a fresh backing buffer and copies the [lo, hi)
// byte range out of the receiver. The copied-out sub-slice does NOT alias the
// original, which keeps the MIR ownership model simple: each backing buffer is
// freed exactly once by its own vec_free/str_free. newLen = hi - lo; the element
// stride comes from the slice element type (inst.Type.Elem); for strings the
// stride is always 1 byte. The receiver is always read through its slot, so
// by-reference containers (a %vec passed by alloca) are handled uniformly with a
// value held in a local.
func (c *codegen) emitSliceOp(inst *Inst) error {
	if len(inst.Args) < 1 {
		return c.failAbort(inst, codegenTraceID, "slice op: missing receiver in func %d", c.cf)
	}
	recvLT, _ := c.ptype(inst.Args[0])
	recvSlot := c.valSlot[inst.Args[0]]
	if recvSlot == "" {
		return c.failAbort(inst, codegenTraceID, "slice op receiver has no slot in func %d", c.cf)
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "slice op result has no slot in func %d", c.cf)
	}

	// Determine the source data pointer (i8*), the logical length (i64) and the
	// element stride (bytes) from the receiver shape:
	//   %vec        : data stored as i64 intptr in field 2; len = field 0
	//   %str-long   : data is i8* in field 2; len = field 0; stride = 1
	//   [N x E]     : fixed array; data = &arr[0]; len = N; stride = sizeof(E)
	var srcPtr, rlen string
	// Element size, carried as an i64 OPERAND so that both the statically known
	// cases (a literal) and the unknown ones (an LLVM-derived operand) work.
	//
	// WHY NOT elemStride: it falls back to 8 for every type it does not know
	// (user structs, boxed option payloads, fixed arrays). The sub-range START is then
	// computed as a manual `lo * stride`, while the element ADDRESSES inside the
	// buffer are typed GEPs that LLVM scales by the REAL size — so the two
	// disagree and the slice reads from the wrong offset. Measured on
	// `[]person` (`tmp/wslice.no`, `people[1..3]`): reported len 3 instead of 2
	// and then aborted — segfault with the corrected element size, `trace/BPT
	// trap` with the old under-sized buffer, i.e. broken either way.
	//
	// For a statically known size the operand is the SAME decimal literal the
	// old code emitted, so every previously-correct case keeps byte-identical
	// IR; only the types elemStride guessed wrong change.
	stride := int64(0) // statically known size; 0 => use strideOp
	strideOp := "8"    // conservative default = elemStride's old fallback
	setElemStride := func(elemLT string) {
		if n, ok := c.mirStaticTypeSize(elemLT); ok {
			stride, strideOp = n, fmt.Sprintf("%d", n)
			return
		}
		strideOp = c.typeSizeOperand(elemLT)
	}
	isFixedArray := strings.HasPrefix(recvLT, "[")
	switch {
	case recvLT == "%vec":
		rv := c.treg("sor")
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", rv, recvLT, recvLT, recvSlot)
		rlen = c.treg("sol")
		fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 0\n", rlen, recvLT, rv)
		// Field 2 is the i8* itself (16-byte %vec layout): no inttoptr.
		srcPtr = c.treg("sod")
		fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 2\n", srcPtr, recvLT, rv)
		if st := c.mod.Type(inst.Type); st != nil && st.Elem != NoType {
			if et := c.mod.Type(st.Elem); et != nil {
				setElemStride(c.llvmTypeOf(et))
			}
		}
	case recvLT == "%str-long":
		rv := c.treg("sor")
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", rv, recvLT, recvLT, recvSlot)
		// field 0 is u32 now: widen it to the i64 used by the slice arithmetic.
		rlen = c.strLenI64(rv)
		rdata := c.treg("sod")
		fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 2\n", rdata, recvLT, rv)
		srcPtr = rdata
		stride, strideOp = 1, "1"
	case recvLT == "%txt":
		// txt is the fixed inline { [255 x i8] data, i8 len } buffer: its data
		// pointer is field 0's address and its length is the i8 len field widened
		// to i64; stride is 1 byte. Like str, slicing a txt is CODE-POINT
		// indexed, handled by the utf8_off conversion below.
		srcPtr, _, rlen = c.txtHeaderOfSlot(recvSlot)
		stride, strideOp = 1, "1"
	case isFixedArray:
		// Fixed array [N x E]: length is the compile-time size N; the data
		// pointer is the address of element 0.
		var n int64
		if t := c.mod.Value(inst.Args[0]); t != nil {
			if mt := c.mod.Type(t.Type); mt != nil && len(mt.Sizes) > 0 {
				n = mt.Sizes[0]
			}
		}
		rlen = c.treg("sol")
		fmt.Fprintf(c.sb, "  %s = add i64 %d, 0\n", rlen, n)
		dataPtr := c.treg("sod")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", dataPtr, recvLT, recvLT, recvSlot)
		srcPtr = dataPtr
		if t := c.mod.Value(inst.Args[0]); t != nil {
			if mt := c.mod.Type(t.Type); mt != nil && mt.Elem != NoType {
				if et := c.mod.Type(mt.Elem); et != nil {
					setElemStride(c.llvmTypeOf(et))
				}
			}
		}
	default:
		return c.failAbort(inst, codegenTraceID, "slice op on unsupported receiver type %s in func %d", recvLT, c.cf)
	}

	// lo / hi are always i64 slice indices; default [lo=0 : hi=len].
	loV := "0"
	if len(inst.Args) > 1 {
		loT, loR := c.loadVal(inst.Args[1])
		if r := c.coerce(loT, loR, "i64"); r != "" {
			loV = r
		} else {
			loV = loR
		}
	}
	hiV := rlen
	if len(inst.Args) > 2 {
		hiT, hiR := c.loadVal(inst.Args[2])
		if r := c.coerce(hiT, hiR, "i64"); r != "" {
			hiV = r
		} else {
			hiV = hiR
		}
	}

	// `str[a..b]` selects CODE POINTS, like `str[i]` — see docs/docs/lang/str.md
	// and std/str.no's str.slice (which is documented as "下標為「字符（碼點）位置」").
	// The rest of this function is byte arithmetic (stride 1, `off = lo`), so both
	// bounds are converted to BYTE OFFSETS here and the inclusive-upper-bound flag
	// is consumed by the conversion rather than by the caller: the +1 belongs on
	// the INDEX (`[a..b]` ends at the start of code point b+1), not on the byte
	// length — `off(b) - off(a) + 1` would be one byte short for a multi-byte
	// trailing character.
	//
	// After the conversion the value in loV/hiV is a byte offset, so `off = loV`
	// and `bytes = |hiV - loV|` are already correct byte quantities and `rightInc`
	// must NOT be applied a second time.
	//
	// Out-of-range bounds clamp to the byte length (that is precisely what
	// @nolang.utf8_off does, and what str.slice does), so `s[1..999]` yields the
	// tail and `s[9..]` on a short string yields ''.
	//
	// Known limit: a REVERSE str slice (`s[5..2]`, start > end) keeps working but
	// its byte span is `|off(hi+inc) - off(lo)|`, i.e. exact only for single-byte
	// characters. Reverse slicing is not part of the documented str surface
	// (`str.slice` clamps start>=end to the empty string); it is supported for the
	// array/vec case, where the conversion below does not run.
	rightIncEff := inst.Int&SliceFlagRightInc != 0
	if recvLT == "%str-long" || recvLT == "%txt" {
		if rightIncEff {
			hiIdx := c.treg("sohx")
			fmt.Fprintf(c.sb, "  %s = add i64 %s, 1\n", hiIdx, hiV)
			hiV = hiIdx
		}
		loB := c.treg("sobc")
		fmt.Fprintf(c.sb, "  %s = call i64 @nolang.utf8_off(i8* %s, i64 %s, i64 %s)\n", loB, srcPtr, rlen, loV)
		hiB := c.treg("soec")
		fmt.Fprintf(c.sb, "  %s = call i64 @nolang.utf8_off(i8* %s, i64 %s, i64 %s)\n", hiB, srcPtr, rlen, hiV)
		loV, hiV = loB, hiB
		rightIncEff = false
	}

	// rightInc: the SliceFlagRightInc bit of inst.Int means the upper bound is
	// inclusive (']'). Test the BIT, not `inst.Int == 1`: SliceFlagView shares
	// the same word, so a forward view slice carries 0b11 and an exact compare
	// against 1 would silently drop the +1 (tests/str-slice.no regressed).
	// Compute abs(hi - lo) first, then add 1 for rightInc — matching
	// legacy's computeReversibleLen which does:
	//   forward:  len = end - start + (1 if rightInc)
	//   reverse:  len = start - end + (1 if rightInc)
	// We must NOT pre-adjust hi before the abs, because
	//   abs(lo - (hi+1)) != abs(lo - hi) + 1  (off by one for reverse).

	// Detect reverse slice (lo > hi) at runtime and compute abs(hi - lo).
	// Forward: len = hi - lo.  Reverse: len = lo - hi.
	revCmp := c.treg("sorv")
	fmt.Fprintf(c.sb, "  %s = icmp sgt i64 %s, %s\n", revCmp, loV, hiV)
	fwdLen := c.treg("sofl")
	fmt.Fprintf(c.sb, "  %s = sub i64 %s, %s\n", fwdLen, hiV, loV)
	revLen := c.treg("sorl")
	fmt.Fprintf(c.sb, "  %s = sub i64 %s, %s\n", revLen, loV, hiV)
	absLen := c.treg("sonl")
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", absLen, revCmp, revLen, fwdLen)

	// Add 1 for inclusive upper bound (']'). A str receiver has already folded
	// the +1 into its index (see the code-point -> byte-offset conversion above
	// the revCmp block), so rightIncEff is false there.
	newLen := absLen
	if rightIncEff {
		newLen = c.treg("sohi")
		fmt.Fprintf(c.sb, "  %s = add i64 %s, 1\n", newLen, absLen)
	}

	// Byte offset of the sub-range start inside the backing buffer.
	// For forward slices this is lo*stride; for reverse slices it's also lo
	// (the high index), because the copy starts from there.
	var off string
	if stride == 1 {
		off = loV
	} else {
		loBytes := c.treg("solb")
		fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", loBytes, loV, strideOp)
		off = loBytes
	}
	// Total byte count to copy.
	var bytes string
	if stride == 1 {
		bytes = newLen
	} else {
		nlBytes := c.treg("sonb")
		fmt.Fprintf(c.sb, "  %s = mul i64 %s, %s\n", nlBytes, newLen, strideOp)
		bytes = nlBytes
	}

	srcBase := c.treg("sosb")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", srcBase, srcPtr, off)

	// A `txt` result is a fresh inline %txt slot: copy the sub-range bytes
	// straight into field 0's buffer and store the new byte length in the i8 len
	// field. dstSlot is a distinct %txt* alloca (never the receiver), so a
	// self-slice `t = t[a..b]` writes disjoint memory and the copy is safe. txt
	// owns no heap, so there is no backing malloc / view / cap path here.
	// newLen is already a BYTE count (the code-point -> byte conversion above
	// folded the inclusive-upper +1 and set rightIncEff off), stride is 1.
	if dstLT == "%txt" {
		c.ensureMirSliceCopy()
		dstData := c.treg("txdd")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dstData, dstSlot)
		fmt.Fprintf(c.sb, "  call void @mir_slice_copy(i8* %s, i8* %s, i64 %s, i64 1, i1 %s)\n", dstData, srcBase, newLen, revCmp)
		dstLenP := c.treg("txdl")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", dstLenP, dstSlot)
		dstLen8 := c.treg("txdn")
		fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", dstLen8, newLen)
		fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", dstLen8, dstLenP)
		return nil
	}

	// SLICE VIEW: when the sub-range is statically FORWARD and does not escape,
	// the result ALIASES the receiver's buffer instead of copying it.
	//
	// Non-ownership is encoded as cap == 0 — exactly the convention @vec_free
	// already uses to skip freeing borrowed slice views, so the existing drop
	// insertion stays correct without any analysis change: the value is still
	// "owned" to the analysis, but freeing it is a no-op.
	//
	// Only `%vec` / `%str-long` destinations can carry a cap; a fixed-array
	// destination has no header, so it keeps the copy path.
	// A fixed array is NOT heap-backed: aliasing its inline stack storage would
	// (a) hand out a pointer that dies with the enclosing scope rather than with
	// the frame, and (b) change what an out-of-range sub-range reads (the copy
	// path lands in fresh malloc'd memory, the view reads neighbouring stack
	// slots — tests/slice-heavy.no prints `a[2..5]` of a `[5]i64`).
	// Heap containers (str / vec / slice) keep the zero-copy view.
	isView := inst.Int&SliceFlagView != 0 && !isFixedArray &&
		(dstLT == "%vec" || dstLT == "%str-long")
	var newBuf string
	capV := newLen
	if isView {
		newBuf = srcBase
		capV = "0"
	} else {
		// COPY path: the result owns a fresh buffer that does NOT alias the
		// source. Store the source+offset i8* in the alias slot so an
		// OutDataArg marshaller (e.g. read(fd, buf[lo..], n)) can hand C the
		// aliased base instead — otherwise the C write lands in this discarded
		// copy and is lost. VIEW results stay null: their data field already
		// equals srcBase, so reusing it would apply the offset twice.
		c.setAlias(inst.Dst, srcBase)
		// Fresh backing buffer: the sub-slice gets its own copy and never
		// aliases the source.
		newBuf = c.treg("snbuf")
		fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", newBuf, bytes)

		// Delegate the copy to @mir_slice_copy, a runtime helper that handles
		// both forward (memcpy) and reverse (per-element backward copy) cases
		// without introducing basic-block branches in the emitted code.
		c.ensureMirSliceCopy()
		fmt.Fprintf(c.sb, "  call void @mir_slice_copy(i8* %s, i8* %s, i64 %s, i64 %s, i1 %s)\n", newBuf, srcBase, newLen, strideOp, revCmp)
	}

	if dstLT == "%str-long" {
		s2 := c.strLongFromParts(newLen, capV, newBuf)
		fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", s2, dstSlot)
	} else if strings.HasPrefix(dstLT, "[") {
		// Fixed-array destination [M x E]: dstSlot is already a pointer to a
		// stack slot of type [M x E]; copy the sub-range bytes straight into it
		// (no alloca, no store — a fixed array is stored inline by value).
		dstData := c.treg("sodd")
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", dstData, dstLT, dstLT, dstSlot)
		fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dstData, newBuf, bytes)
	} else {
		// %vec (default): data stored as i64 intptr.
		s2 := c.vecFromParts(newLen, capV, newBuf)
		fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", s2, dstSlot)
	}
	return nil
}

// ensureMirSliceCopy emits the @mir_slice_copy runtime helper if it hasn't
// been emitted yet. The helper copies `count` elements of `stride` bytes each
// from `src` to `dst`. When `reversed` is true, it walks `src` backward (from
// the high index toward the low index) and writes them forward into `dst`,
// producing a reversed copy. When false, it's a plain memcpy.
//
// Encapsulating the branch and loop inside a function avoids emitting basic-
// block branches in the MIR codegen's linear instruction stream, which would
// break the alloca-slot model (non-entry-block allocas interact badly with
// llc -O0's register spilling).
func (c *codegen) ensureMirSliceCopy() {
	if c.mirSliceCopyEmitted {
		return
	}
	c.mirSliceCopyEmitted = true
	c.global(`define void @mir_slice_copy(i8* %dst, i8* %src, i64 %count, i64 %stride, i1 %reversed) {
entry:
  br i1 %reversed, label %rev, label %fwd
fwd:
  %fwd_bytes = mul i64 %count, %stride
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %dst, i8* %src, i64 %fwd_bytes, i1 false)
  ret void
rev:
  %i_ptr = alloca i64
  store i64 0, i64* %i_ptr
  br label %rev_cond
rev_cond:
  %i = load i64, i64* %i_ptr
  %cmp = icmp slt i64 %i, %count
  br i1 %cmp, label %rev_body, label %rev_end
rev_body:
  %src_off = mul i64 %i, %stride
  %neg_off = sub i64 0, %src_off
  %src_p = getelementptr i8, i8* %src, i64 %neg_off
  %dst_p = getelementptr i8, i8* %dst, i64 %src_off
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %dst_p, i8* %src_p, i64 %stride, i1 false)
  %next = add i64 %i, 1
  store i64 %next, i64* %i_ptr
  br label %rev_cond
rev_end:
  ret void
}`)
}

// elemStride returns the byte size of an LLVM element type, used to scale slice
// index arithmetic for non-byte element types.
func elemStride(lt string) int64 {
	switch lt {
	case "i8", "i1":
		return 1
	case "i64", "double":
		return 8
	case "%str-long", "%vec":
		return 16
	default:
		return 8
	}
}

// arraySizeOf parses the leading "[N x E]" (LLVM) or "[N]E" (compact) of a
// fixed-array type string and returns N (the element count). It is used to
// derive the length of a slice view built over a fixed array (fixed-array ->
// vec coercion at call sites and in buildVecViewFromArray).
//
// The previous implementation only accepted a space-less "[N…]" prefix and
// bailed at the space in the standard LLVM "[N x E]" form, so it returned 0 for
// every real array type. That made every fixed-array -> vec view carry len=0 —
// e.g. `['a','b','c']` (a [3 x %str-long] coerced to %vec) built `%vec{0,0,..}`
// and `[1,2,3].len()` was 0 under MIR=3 while the legacy backend returns 3.
func arraySizeOf(lt string) (int64, bool) {
	if len(lt) < 3 || lt[0] != '[' {
		return 0, false
	}
	rest := lt[1:]
	// N is the integer immediately inside the leading "["; it ends at " x "
	// (LLVM separator) or "]" (compact form), whichever comes first.
	limit := -1
	if i := strings.Index(rest, " x "); i >= 0 {
		limit = i
	}
	if j := strings.IndexByte(rest, ']'); j >= 0 && (limit < 0 || j < limit) {
		limit = j
	}
	if limit <= 0 {
		return 0, false
	}
	var n int64
	for i := 0; i < limit; i++ {
		c := rest[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if n == 0 {
		return 0, false
	}
	return n, true
}

// emitStructTypes emits LLVM struct type declarations for every user/std struct
// encountered (builtins %str-long/%vec/%option are declared in the prelude). The
// field layout comes from the module's StructFields so GEP indices stay
// consistent with the declared type.
//
// Only concrete definitions are emitted — NOT an opaque forward declaration
// followed by a concrete one. Modern LLVM (opaque-pointer era, LLVM 15+) treats
// `type opaque` as a full definition, so a later `type { ... }` redefinition is
// rejected by `opt` ("redefinition of type"). Named struct types in LLVM IR may
// be forward-referenced freely (a struct may reference another named struct that
// is declared later in the module), so a single concrete pass is both sufficient
// and correct regardless of field-dependency order.
func (c *codegen) emitStructTypes() {
	// DETERMINISTIC DECLARATION ORDER. StructFields is a Go map, so ranging it
	// directly emitted the `%name = type { ... }` lines in a per-run random
	// order: two compiles of the SAME source produced byte-different modules
	// whose line SETS were identical (measured on test-std/src/aes-ctr.no: 3
	// compiles, 3 hashes, `%err_error`/`%txt`/`%fs_file_opts` permuted). That
	// breaks reproducible builds and every golden-IR comparison. Sort the keys
	// — the same hazard is already documented and handled at sanitizedStructKey
	// and in DumpAnnotated. Declaring a struct BEFORE the structs it references
	// is legal LLVM (named types may be forward-referenced), so the sort is
	// order-independent as well as deterministic.
	structKeys := make([]string, 0, len(c.mod.StructFields))
	for raw := range c.mod.StructFields {
		structKeys = append(structKeys, raw)
	}
	sort.Strings(structKeys)
	for _, raw := range structKeys {
		fields := c.mod.StructFields[raw]
		if raw == "str" || raw == "vec" {
			continue // declared in the prelude
		}
		if raw == "txt" {
			// Fixed 256-byte stack buffer: { [255 x i8] data, i8 len }. The
			// FieldInfo can't express the [255 x i8] array width, so emit it
			// explicitly to match the GEP indices used by print/.len/txt-from-str.
			c.sb.WriteString("%txt = type { [255 x i8], i8 }\n")
			continue
		}
		lt := "%" + sanitize(raw)
		_, isCStruct := c.mod.CStructs[raw]
		parts := make([]string, 0, len(fields))
		for _, f := range fields {
			if isCStruct {
				// C ABI field widths and mandatory inline layout for nested
				// cstructs; never apply the Nolang pointer-field override.
				flt, ok := c.cFieldLLVMType(f.TypeRaw)
				if !ok {
					flt = "i64"
				}
				parts = append(parts, flt)
				continue
			}
			tid := c.mod.internType(f.TypeRaw)
			flt := c.llvmTypeOf(c.mod.Type(tid))
			if c.fieldIsPointer(f) {
				flt += "*"
			}
			parts = append(parts, flt)
		}
		fmt.Fprintf(c.sb, "%s = type { %s }\n", lt, strings.Join(parts, ", "))
	}
	// Tagged enums: %tenum_<name> = type { iN, [K x i64] } (or `{ iN }` when
	// every variant is payload-less). The tag is as wide as the variant count
	// needs and K is the widest VARIANT, not the sum of all of them — see
	// layout.go's header comment. Sorted for the same reason as structKeys
	// above: TaggedEnums is a map and its iteration order is randomized per run.
	// Declare these before option helpers: a ?tagged-enum re-box helper emits a
	// zero-filled global of the enum type, and LLVM requires that type to be
	// defined before the global that names it.
	enumKeys := make([]string, 0, len(c.mod.TaggedEnums))
	for raw := range c.mod.TaggedEnums {
		enumKeys = append(enumKeys, raw)
	}
	sort.Strings(enumKeys)
	for _, raw := range enumKeys {
		ei := c.mod.TaggedEnums[raw]
		fmt.Fprintf(c.sb, "%%tenum_%s = type %s\n", sanitize(raw), c.enumStructBody(ei))
	}
	// The err message is a %str-long and can be read out of ANY option, whatever
	// its declared element is, so its zero stand-in must exist even in a module
	// that never mentions `?str` — and it must be declared before the helpers
	// that reference it. Without it a boxed err read would fall through to the
	// (UB) slot-pointer fallback.
	// One re-box helper and one zero stand-in per option type, ALWAYS.
	//
	// Neither is conditional any more: the err payload is always heap-boxed, so
	// every `?T` — even `?i64` — can hold a box at tag 2 that a copy must
	// duplicate. The zero stand-in is what optPayloadAddrAs returns for "no box
	// here", and an err can be read out of ANY option, so it must exist even in
	// a module whose declared elements never mention the err type.
	for _, lay := range c.sortedOptionLayouts() {
		c.emitOptionReboxHelper(lay.PayloadLT)
	}
	if errLT := c.errPayloadLT(); errLT != "" {
		c.emitOptionZeroGlobal(errLT)
	}
	// Emit a print helper per distinct option PAYLOAD type. The helper is keyed
	// (and named) by the payload because the LLVM type name now encodes it.
	seenOpt := map[string]bool{}
	seenBool := map[string]bool{}
	for _, t := range c.mod.Types {
		if t.Kind != KindOption {
			continue
		}
		ot := t.T
		if ot == nil || !ot.IsOption() || ot.Elem == nil {
			continue
		}
		elem := ot.ElemRaw()
		_, payloadLT := c.optionType(elem)
		// The `?bool` variant is keyed by the same payload type as `?i64`, so
		// its emission must NOT sit behind the `seenOpt` guard: whichever of
		// `?i64` / `?bool` the type table yields first would otherwise claim
		// the payload type and silently drop the bool helper, making
		// `print(ok(true))` fall back to the i64 printer and print "1".
		if (elem == "bool" || elem == "i1") && !seenBool[payloadLT] {
			seenBool[payloadLT] = true
			c.emitOptionPrintHelper(payloadLT, true)
		}
		if seenOpt[payloadLT] {
			continue
		}
		seenOpt[payloadLT] = true
		// The helper does the nil-tag branch INSIDE its own function so
		// emitCall can route the print through a plain `call` without emitting
		// new basic blocks mid-function (which breaks LLVM verification).
		// Non-printable payloads (%vec / user-struct / fixed-array) are
		// skipped; emitCall c.diag(nil, codegenTraceID, )s.
		c.emitOptionPrintHelper(payloadLT, false)
	}
}

// fieldIsPointer reports whether a field's slot holds a `%T*` rather than an
// inlined `%T`. The definition lives on Module (see Module.FieldIsPointer) so
// the analysis passes and codegen share it; this is the codegen-side alias.
//
// EVERY Phase 1 behaviour change is gated on this predicate, which returns
// false when the switch is off — that is what makes the switch-off path
// provably byte-identical to the pre-Phase-1 backend.
func (c *codegen) fieldIsPointer(f FieldInfo) bool {
	return c.mod.FieldIsPointer(f)
}

// fieldAt returns the FieldInfo at index idx of the struct registered under
// structKey. `structKey` must be the same key FieldIndex resolved with, so the
// index is guaranteed to line up. Returns false for container pseudo-fields
// (len/cap/data) and unknown structs, which have no tag and are never pointers.
func (c *codegen) fieldAt(structKey string, idx int) (FieldInfo, bool) {
	fields := c.mod.StructFields[structKey]
	if idx < 0 || idx >= len(fields) {
		return FieldInfo{}, false
	}
	return fields[idx], true
}

// declaredFieldLT returns the LLVM type of a struct's DECLARED field, or ""
// when the receiver is not a known struct / the field does not exist. Used by
// emitSetField, where the RHS-derived ptype cannot be trusted for the store
// type (an option RHS reports %option no matter what the field is declared as).
func (c *codegen) declaredFieldLT(recvRaw, field string) string {
	key := c.structKeyOf(recvRaw)
	if key == "" {
		key = recvRaw
	}
	idx, ok := c.mod.FieldIndex(key, field)
	if !ok {
		return ""
	}
	f, ok := c.fieldAt(key, idx)
	if !ok {
		return ""
	}
	if _, isCStruct := c.mod.CStructs[key]; isCStruct {
		if flt, ok := c.cFieldLLVMType(f.TypeRaw); ok {
			return flt
		}
	}
	ft := c.mod.Type(c.mod.internType(f.TypeRaw))
	if ft == nil {
		return ""
	}
	return c.llvmTypeOf(ft)
}

// taggedEnumOf looks up an enum's variant table by raw type name.
func (c *codegen) taggedEnumOf(raw string) *TaggedEnumInfo {
	return c.mod.TaggedEnums[raw]
}

// enumVariantByTag returns the variant whose discriminant is tag.
func enumVariantByTag(ei *TaggedEnumInfo, tag int64) *VariantInfo {
	if ei == nil {
		return nil
	}
	for i := range ei.Variants {
		if ei.Variants[i].Tag == tag {
			return &ei.Variants[i]
		}
	}
	return nil
}

// emitEnumNew builds a tagged-enum variant value `{ tag, payload }`.
//
// The whole value is stored with a zeroed payload first, then each field is
// written at its natural-aligned BYTE offset (enumPayloadFieldPtr). The zeroing
// matters: the payload is a union, so bytes not written by this variant would
// otherwise hold whatever was in the alloca, and a later read of a wider field
// (a %str-long) would hand a garbage data pointer to @str_free.
func (c *codegen) emitEnumNew(inst *Inst) error {
	dstLT, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	if slot == "" || dstLT == "void" || dstLT == "" {
		return nil
	}
	ei := c.taggedEnumOf(enumRawOfType(c.mod, inst.Type))
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n",
		dstLT, c.enumZeroValue(ei, inst.Int), dstLT, slot)
	if len(inst.Args) == 0 || !enumHasPayload(ei) {
		return nil
	}
	v := enumVariantByTag(ei, inst.Int)
	if v == nil {
		return nil
	}
	for i, a := range inst.Args {
		if a <= NoVal {
			continue
		}
		valT, valV := c.loadVal(a)
		fieldLT := valT
		if i < len(v.Fields) {
			if ft := c.mod.Type(c.mod.internType(v.Fields[i])); ft != nil {
				fieldLT = c.llvmTypeOf(ft)
			}
		}
		if fieldLT == "" {
			fieldLT = "i64"
		}
		var b strings.Builder
		ptr := c.enumPayloadFieldPtr(&b, dstLT, slot, c.enumFieldOffset(v, i), fieldLT)
		c.sb.WriteString(b.String())
		storeV := valV
		if cv := c.coerce(fieldLT, valV, valT); cv != "" {
			storeV = cv
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, storeV, fieldLT, ptr)
	}
	return nil
}

// enumZeroValue spells a zeroed aggregate of the enum's type, with the
// discriminant set to tag. Used to build a variant value before its fields are
// written, and it is also what a payload-less variant IS.
func (c *codegen) enumZeroValue(ei *TaggedEnumInfo, tag int64) string {
	if !enumHasPayload(ei) {
		return fmt.Sprintf("{ %s }", c.enumTagLit(ei, tag))
	}
	return fmt.Sprintf("{ %s, %s zeroinitializer }", c.enumTagLit(ei, tag), enumPayloadLT(enumWords(ei)))
}

// emitEnumTag reads an enum value's discriminant (field 0) and yields it as an
// i64, the width every MIR-level tag comparison is written against.
func (c *codegen) emitEnumTag(inst *Inst) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return nil
	}
	srcT, srcV := c.loadVal(inst.Args[0])
	valT := srcT
	if t := c.mod.Type(c.mod.Value(inst.Args[0]).Type); t != nil {
		valT = c.llvmTypeOf(t)
	}
	if valT == "" || valT == "void" {
		valT = srcT
	}
	ei := c.taggedEnumOf(enumRawOfType(c.mod, c.mod.Value(inst.Args[0]).Type))
	c.loadSeq++
	tv := fmt.Sprintf("%%et.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 0\n", tv, valT, srcV)
	var b strings.Builder
	w := c.enumWidenTag(&b, tv, ei)
	c.sb.WriteString(b.String())
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", w, dstSlot)
	return nil
}

// emitEnumField reads payload field `inst.Int` of an enum value, typed by
// inst.Type. `inst.Int` is the field's BYTE offset inside the payload union
// (hir2mir fills it from enumFieldOffset), so the read is a byte-displacement
// off the union base plus a bitcast to the field's real type.
func (c *codegen) emitEnumField(inst *Inst) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return nil
	}
	srcSlot := c.valSlot[inst.Args[0]]
	srcT, srcV := c.loadVal(inst.Args[0])
	valT := ""
	if t := c.mod.Type(c.mod.Value(inst.Args[0]).Type); t != nil {
		valT = c.llvmTypeOf(t)
	}
	if valT == "" || valT == "void" {
		valT = srcT
	}
	fieldLT, fieldOwned := c.ptype(inst.Dst)
	if fieldLT == "" || fieldLT == "void" {
		fieldLT = "i64"
	}
	if srcSlot == "" {
		// Value (not address) form: the projection needs an address, so spill
		// the aggregate to a temporary first. Extracting by index would be
		// wrong — field 0 is the tag, and the payload is a single union field.
		c.loadSeq++
		tmp := fmt.Sprintf("%%efs.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = alloca %s\n", tmp, valT)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", valT, srcV, valT, tmp)
		srcSlot = tmp
	}
	var b strings.Builder
	gp := c.enumPayloadFieldPtr(&b, valT, srcSlot, inst.Int, fieldLT)
	c.sb.WriteString(b.String())
	c.loadSeq++
	lv := fmt.Sprintf("%%ef.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", lv, fieldLT, fieldLT, gp)
	// OWNING ENUM: the enum frees this payload itself, so the extraction must
	// not hand out a second reference to the same buffer. Clone owned `str`
	// payloads exactly as emitGetField does for an owned struct field. Owned
	// slices use vecDeepClone whenever their element type resolves; this is not
	// limited to the struct-owned-leaf allowlist ([]byte is the common counter
	// example). isBorrowRead's OpEnumField branch mirrors these conditions so
	// the cloned read is dropped rather than retained as a borrow.
	if c.mod.enumOwnsPayload[inst.Args[0]] && fieldOwned && fieldLT == "%str-long" {
		c.loadSeq++
		cl := fmt.Sprintf("%%ef.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %s @str_clone(%s %s)\n", cl, fieldLT, fieldLT, lv)
		lv = cl
	} else if c.mod.enumOwnsPayload[inst.Args[0]] && fieldOwned && fieldLT == "%vec" {
		if dt := c.mirTypeOfValue(inst.Dst); dt != nil && dt.Elem != NoType {
			if fn := c.vecDeepClone(dt.Elem, 0); fn != "" {
				c.loadSeq++
				cl := fmt.Sprintf("%%ef.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %s %s(%s %s)\n", cl, fieldLT, fn, fieldLT, lv)
				lv = cl
			}
		}
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fieldLT, lv, fieldLT, dstSlot)
	return nil
}

// enumRawOfType returns the raw nolang type string of a MIR type id.
func enumRawOfType(m *Module, t TypeID) string {
	if ty := m.Type(t); ty != nil {
		return ty.Raw
	}
	return ""
}

// enumDropName is the LLVM name of the tag-guarded destructor for one tagged
// enum type.
func enumDropName(lt string) string {
	return "__nolang_enum_drop_" + sanitize(strings.TrimPrefix(lt, "%"))
}

// emitEnumDropHelper emits the tag-switched destructor for one tagged enum
// type: it reads the discriminant and frees the payload of whichever variant is
// actually live.
//
// Only OWNING enums get one (Module.enumOwnsPayload). A single-use enum's
// payload was MOVED OUT by its extraction, which then owns it, so freeing it
// here as well would double-free; that is why the decision is value-level and
// why the whole helper is opt-in. See
// docs/design/tagged-enum-payload-ownership.md.
//
// The tag test must live in a FUNCTION rather than inline at the drop site:
// emitDrop runs mid-block, and opening new basic blocks there breaks LLVM
// verification. Same constraint and same shape as emitOptionDropHelper and
// emitStructDropHelper.
//
// One branch per variant, and within a branch every owned field is freed at its
// natural-aligned byte offset (enumFieldOffset) through a bitcast to the field's
// real type. The switch is what makes the union layout safe to free: a `str`
// payload and an `i64` payload may start at the same byte, so a field's offset
// is only meaningful under its own tag.
func (c *codegen) emitEnumDropHelper(ei *TaggedEnumInfo, lt string) {
	fn := enumDropName(lt)
	if c.extraFuncs[fn] {
		return
	}
	c.extraFuncs[fn] = true
	c.decl("declare void @free(i8*)")

	tagLT := c.enumTagLT(ei)

	var b strings.Builder
	fmt.Fprintf(&b, "define void @%s(%s* %%p) {\n", fn, lt)
	b.WriteString("entry:\n")
	fmt.Fprintf(&b, "  %%tp = getelementptr inbounds %s, %s* %%p, i32 0, i32 0\n", lt, lt)
	fmt.Fprintf(&b, "  %%t = load %s, %s* %%tp\n", tagLT, tagLT)
	if len(ei.Variants) == 0 || !enumHasPayload(ei) {
		// No variant can be live, but entry still needs a terminator.
		b.WriteString("  br label %done\n")
	}

	for vi := range ei.Variants {
		v := &ei.Variants[vi]
		// The LAST variant's false edge goes straight to `done`. Giving it its
		// own `nvN` label instead would leave that block without a terminator
		// (it would fall through to `done:`), which LLVM rejects with
		// "expected instruction opcode".
		last := vi == len(ei.Variants)-1
		next := fmt.Sprintf("nv%d", vi)
		if last {
			next = "done"
		}
		b.WriteString(fmt.Sprintf("  %%c%d = icmp eq %s %%t, %d\n", vi, tagLT, v.Tag))
		b.WriteString(fmt.Sprintf("  br i1 %%c%d, label %%vv%d, label %%%s\n", vi, vi, next))
		b.WriteString(fmt.Sprintf("vv%d:\n", vi))
		for fi := range v.Fields {
			raw := v.Fields[fi]
			ft := c.mod.Type(c.mod.internType(raw))
			if ft == nil || !c.mod.typeOwnsHeap(ft) {
				continue // owns nothing: nothing to free (mirrors enumFieldFreeable)
			}
			fieldLT := c.llvmTypeOf(ft)
			if fieldLT == "" || fieldLT == "void" {
				continue
			}
			ptr := c.enumPayloadFieldPtr(&b, lt, "%p", c.enumFieldOffset(v, fi), fieldLT)
			c.emitEnumPayloadFieldFree(&b, ft, fieldLT, ptr, vi, fi)
		}
		b.WriteString("  br label %done\n")
		if !last {
			b.WriteString(next + ":\n")
		}
	}
	b.WriteString("done:\n")
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
}

// emitEnumPayloadFieldFree appends the free for one owned tagged-enum payload
// field, given `ptr`, a `<fieldLT>*` at the field's slot inside the payload
// union. It must stay in lockstep with Module.enumFieldFreeable — the analysis
// gate promises every owned field is one of these shapes.
//
// SSA names carry a variant/field suffix because every variant's branch lives
// in the SAME function and LLVM requires local value names to be unique per
// function (unlike the option helper, which frees a single payload).
func (c *codegen) emitEnumPayloadFieldFree(b *strings.Builder, ft *Type, fieldLT, ptr string, vi, fi int) {
	sfx := fmt.Sprintf("%d_%d", vi, fi)
	switch {
	case fieldLT == "%str-long":
		// @str_free already skips cap==0 / null data, so a zero-initialised
		// slot is a harmless no-op and needs no null check.
		b.WriteString(fmt.Sprintf("  %%ev%s = load %s, %s* %s\n", sfx, fieldLT, fieldLT, ptr))
		b.WriteString(fmt.Sprintf("  call void @str_free(%s %%ev%s)\n", fieldLT, sfx))
	case fieldLT == "%vec":
		b.WriteString(fmt.Sprintf("  %%ev%s = load %s, %s* %s\n", sfx, fieldLT, fieldLT, ptr))
		if ft != nil && ft.Elem != NoType && c.vecElemNeedsDeepFree(ft.Elem) {
			if fn := c.vecDeepFree(ft.Elem, 0); fn != "" {
				b.WriteString(fmt.Sprintf("  call void %s(%%vec %%ev%s)\n", fn, sfx))
				break
			}
		}
		b.WriteString(fmt.Sprintf("  call void @vec_free(%%vec %%ev%s)\n", sfx))
	default:
		// Inline struct with pointees and/or owned leaves: recurse into the
		// same destructor a plain struct local gets. Anything else owns nothing
		// reachable through this field, so there is nothing to free.
		if key := c.structKeyOfLLVM(fieldLT); key != "" &&
			(c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)) {
			c.emitStructDropHelper(fieldLT, key)
			b.WriteString(fmt.Sprintf("  call void @%s(%s* %s)\n", structDropName(fieldLT), fieldLT, ptr))
		}
	}
}

// enumCloneName is the LLVM name of the tag-guarded deep copy for one tagged
// enum type.
func enumCloneName(lt string) string {
	return "__nolang_enum_clone_" + sanitize(strings.TrimPrefix(lt, "%"))
}

// emitEnumCloneHelper emits the tag-switched deep copy for one tagged enum type:
// it copies the value, then replaces every owned payload field with a clone of
// its own, so the source and the destination end up with INDEPENDENT heap.
//
// Needed because a tagged enum's payload lives INLINE in the enum, so the
// bitwise OpMove that `r e-res = q` lowers to leaves both slots pointing at one
// buffer. insertDrops rewrites exactly those aliasing moves to OpClone when the
// alias is still read afterwards; without a real copy here both sides would be
// dropped and free the same buffer.
//
// Same tag-switch shape, and the same reason, as emitEnumDropHelper: the branch
// has to live in a function (opening basic blocks at an arbitrary emit site
// breaks LLVM verification), and a field's byte offset is only meaningful under
// its own tag — a `str` payload and an `i64` payload may start at the same byte.
func (c *codegen) emitEnumCloneHelper(ei *TaggedEnumInfo, lt string) {
	fn := enumCloneName(lt)
	if c.extraFuncs[fn] {
		return
	}
	c.extraFuncs[fn] = true

	tagLT := c.enumTagLT(ei)

	var b strings.Builder
	fmt.Fprintf(&b, "define void @%s(%s* %%dst, %s* %%src) {\n", fn, lt, lt)
	b.WriteString("entry:\n")
	// Copy the whole value first: that covers the tag and every field owning
	// nothing (the majority), so only the owned fields need the second pass.
	// Same aggregate load/store shape emitMove's generic fallback uses.
	fmt.Fprintf(&b, "  %%ecv = load %s, %s* %%src\n", lt, lt)
	fmt.Fprintf(&b, "  store %s %%ecv, %s* %%dst\n", lt, lt)
	fmt.Fprintf(&b, "  %%ectp = getelementptr inbounds %s, %s* %%src, i32 0, i32 0\n", lt, lt)
	fmt.Fprintf(&b, "  %%ect = load %s, %s* %%ectp\n", tagLT, tagLT)
	if len(ei.Variants) == 0 || !enumHasPayload(ei) {
		// No variant can be live, but entry still needs a terminator.
		b.WriteString("  br label %done\n")
	}

	for vi := range ei.Variants {
		v := &ei.Variants[vi]
		// The LAST variant's false edge goes straight to `done`; giving it its
		// own label would leave that block without a terminator (it would fall
		// through to `done:`), which LLVM rejects with
		// "expected instruction opcode". Same trap as emitEnumDropHelper.
		last := vi == len(ei.Variants)-1
		next := fmt.Sprintf("nv%d", vi)
		if last {
			next = "done"
		}
		fmt.Fprintf(&b, "  %%cc%d = icmp eq %s %%ect, %d\n", vi, tagLT, v.Tag)
		fmt.Fprintf(&b, "  br i1 %%cc%d, label %%vv%d, label %%%s\n", vi, vi, next)
		fmt.Fprintf(&b, "vv%d:\n", vi)
		for fi := range v.Fields {
			raw := v.Fields[fi]
			ft := c.mod.Type(c.mod.internType(raw))
			if ft == nil || !c.mod.typeOwnsHeap(ft) {
				continue // owns nothing: the copy above already handled it
			}
			fieldLT := c.llvmTypeOf(ft)
			if fieldLT == "" || fieldLT == "void" {
				continue
			}
			off := c.enumFieldOffset(v, fi)
			sp := c.enumPayloadFieldPtr(&b, lt, "%src", off, fieldLT)
			dp := c.enumPayloadFieldPtr(&b, lt, "%dst", off, fieldLT)
			c.emitEnumPayloadFieldClone(&b, ft, fieldLT, sp, dp, vi, fi)
		}
		b.WriteString("  br label %done\n")
		if !last {
			b.WriteString(next + ":\n")
		}
	}
	b.WriteString("done:\n")
	b.WriteString("  ret void\n}\n")
	c.extraFuncsBody.WriteString(b.String())
}

// emitEnumPayloadFieldClone appends the deep copy of one owned tagged-enum
// payload field, from `srcPtr` to `dstPtr` (each a `<fieldLT>*` at the field's
// slot inside its own payload union). It must stay in lockstep with
// Module.enumPayloadCloneable — the analysis gate promises every owned field is
// one of these shapes, so the default arm is unreachable for a gated enum.
//
// SSA names carry a variant/field suffix because every variant's branch lives in
// the SAME function and LLVM requires local value names to be unique per
// function.
func (c *codegen) emitEnumPayloadFieldClone(b *strings.Builder, ft *Type, fieldLT, srcPtr, dstPtr string, vi, fi int) {
	sfx := fmt.Sprintf("%d_%d", vi, fi)
	switch fieldLT {
	case "%str-long":
		// @str_clone duplicates the buffer at the same length, so the clone owns
		// its own bytes and is freed independently of the source's.
		b.WriteString(fmt.Sprintf("  %%ec%s = load %s, %s* %s\n", sfx, fieldLT, fieldLT, srcPtr))
		b.WriteString(fmt.Sprintf("  %%en%s = call %s @str_clone(%s %%ec%s)\n", sfx, fieldLT, fieldLT, sfx))
		b.WriteString(fmt.Sprintf("  store %s %%en%s, %s* %s\n", fieldLT, sfx, fieldLT, dstPtr))
	case "%vec":
		fn := ""
		if ft != nil && ft.Elem != NoType {
			fn = c.vecDeepClone(ft.Elem, 0)
		}
		if fn == "" {
			return
		}
		b.WriteString(fmt.Sprintf("  %%ec%s = load %s, %s* %s\n", sfx, fieldLT, fieldLT, srcPtr))
		b.WriteString(fmt.Sprintf("  %%en%s = call %s %s(%s %%ec%s)\n", sfx, fieldLT, fn, fieldLT, sfx))
		b.WriteString(fmt.Sprintf("  store %s %%en%s, %s* %s\n", fieldLT, sfx, fieldLT, dstPtr))
	}
}

// emitOptionPrintHelper emits a dedicated `define void @print_option_<key>`
// helper for one option payload type. The helper spills the by-value option,
// reads the tag (byte 0), branches on nil (tag == 1) to print the literal "nil"
// and on err (tag == 2) to print the literal "err" (the structured err.err
// payload is not a scalar; printing its box pointer is worse than useless), and
// otherwise reads the payload and routes it to the matching scalar printer.
//
// Keeping the branch inside its own function lets emitCall route the print
// through a plain `call` instead of synthesizing new basic blocks mid-function
// (which breaks LLVM verification). Only payload types with a scalar printer
// (str/i64/i8/float/double/txt) produce a helper; the rest are skipped and left
// to emitCall's c.diag(nil, codegenTraceID, ). The helper name is stored in
// c.optPrintHelper[payloadLT].
//
// asBool selects the `?bool` rendering: `ok(true)` prints "true", not "1".
// `?bool` and `?i64` share the payload type i64 and therefore the same
// `%option_i64` struct, so the distinction cannot live in the type — it is a
// second helper over the same struct, chosen by the call site's element kind.
func (c *codegen) emitOptionPrintHelper(payloadLT string, asBool bool) {
	var body string
	suffix := ""
	if asBool {
		suffix = "_bool"
		// ok(true)/ok(false) print "true"/"false" (distinct from bare-bool
		// print's "1"/"0"). The payload word still holds an i64.
		body = "  %ib = trunc i64 %p to i1\n" +
			"  br i1 %ib, label %otb, label %ofb\n" +
			"otb:\n" +
			"  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([5 x i8], [5 x i8]* @.otrue, i64 0, i64 0), i64 4)\n" +
			"  ret void\n" +
			"ofb:\n" +
			"  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([6 x i8], [6 x i8]* @.ofalse, i64 0, i64 0), i64 5)\n" +
			"  ret void\n"
	} else {
		switch payloadLT {
		case "%str-long":
			body = "  call void @print_str(%str-long %p)\n"
		case "float":
			// The runtime printer is f64-only. Widen the binary32 payload first;
			// fpext is exact, so the decimal rendering still reflects the f32
			// value (0.1f32 -> 0.10000000149011612), not f64 recomputation.
			body = "  %pf = fpext float %p to double\n" +
				"  call void @print_double(double %pf)\n"
		case "double":
			body = "  call void @print_double(double %p)\n"
		case "i64":
			body = "  call void @print_i64(i64 %p)\n"
		case "i8":
			body = "  %pz = zext i8 %p to i64\n  call void @print_i64(i64 %pz)\n"
		case "i1":
			body = "  call void @print_bool(i1 %p)\n"
		case "%txt":
			// The 256-byte inline buffer has no printer of its own: `print(t)`
			// on a txt goes through a %str-long, so do the same here —
			// materialise the str from the buffer's bytes and length byte,
			// print it, free it.
			body = "  %tb = alloca %txt\n" +
				"  store %txt %p, %txt* %tb\n" +
				"  %tdata = getelementptr inbounds %txt, %txt* %tb, i32 0, i32 0, i64 0\n" +
				"  %tlenp = getelementptr inbounds %txt, %txt* %tb, i32 0, i32 1\n" +
				"  %tlen8 = load i8, i8* %tlenp\n" +
				"  %tlen = zext i8 %tlen8 to i64\n" +
				"  %tstr = call %str-long @str_from_const(i8* %tdata, i64 %tlen)\n" +
				"  call void @print_str(%str-long %tstr)\n" +
				"  call void @str_free(%str-long %tstr)\n"
		default:
			// %vec / user-struct / fixed-array: no scalar printer — skip.
			return
		}
	}
	lay := c.optLayoutOfPayload(payloadLT)
	name := "@print_option" + suffix + "_" + lay.Key
	if asBool {
		c.optPrintHelperBool[payloadLT] = name
	} else {
		c.optPrintHelper[payloadLT] = name
	}
	fmt.Fprintf(c.sb, "define void %s(%s %%o) {\n", name, lay.LLVM)
	c.sb.WriteString("entry:\n")
	fmt.Fprintf(c.sb, "  %%os = alloca %s\n", lay.LLVM)
	fmt.Fprintf(c.sb, "  store %s %%o, %s* %%os\n", lay.LLVM, lay.LLVM)
	fmt.Fprintf(c.sb, "%%osb = bitcast %s* %%os to i8*\n", lay.LLVM)
	c.sb.WriteString("  %otag8 = load i8, i8* %osb\n")
	c.sb.WriteString("  %otag = zext i8 %otag8 to i64\n")
	c.sb.WriteString("  %oisnil = icmp eq i64 %otag, 1\n")
	c.sb.WriteString("  %oiserr = icmp eq i64 %otag, 2\n")
	c.sb.WriteString("  br i1 %oisnil, label %onil, label %ochk\n")
	c.sb.WriteString("ochk:\n")
	c.sb.WriteString("  br i1 %oiserr, label %oerr, label %osome\n")
	c.sb.WriteString("onil:\n")
	c.sb.WriteString("  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([3 x i8], [3 x i8]* @.nilstr, i64 0, i64 0), i64 3)\n")
	c.sb.WriteString("  ret void\n")
	c.sb.WriteString("oerr:\n")
	c.sb.WriteString("  call i64 @nolang_write(i32 1, i8* getelementptr inbounds ([3 x i8], [3 x i8]* @.errstr, i64 0, i64 0), i64 3)\n")
	c.sb.WriteString("  ret void\n")
	c.sb.WriteString("osome:\n")
	// optPayloadAddr, not a raw GEP to field 1: a BOXED payload (the err
	// variant always, an oversized ok payload sometimes) sits behind a heap
	// pointer in word 0 rather than inline.
	raw := c.optPayloadAddr("%os", payloadLT)
	fmt.Fprintf(c.sb, "  %%pp = bitcast i8* %s to %s*\n", raw, payloadLT)
	fmt.Fprintf(c.sb, "  %%p = load %s, %s* %%pp\n", payloadLT, payloadLT)
	c.sb.WriteString(body)
	c.sb.WriteString("  ret void\n}\n")
}

// emitTxtFromStr lowers `OpTxtFromStr`: copy a %str-long's bytes into the
// fixed 256-byte %txt buffer (data[0..min(len,255)]) and store the length as
// an i8. The destination %txt slot is pre-allocated by the prologue. This is
// the MIR analogue of the legacy str->txt conversion in build/llvm/stmt.go.
// emitStrFromVec lowers `OpStrFromVec`: reinterpret a []byte (%vec) as a str
// (%str-long). %vec = { i64 len, i64 cap, i64 data }, while the destination
// %str-long = { i32 len, i32 cap, i8* data }: len/cap must be truncated to u32
// (strLongFromParts) and the data integer inttoptr'd. The result is still a
// zero-copy alias of the slice's buffer. Legacy stored the read-file %vec into the
// %str-long slot, so nolang sees the file's bytes as text — `data str =
// fs.read-file(path)` (tests/mem-safety/bug12-builtin-slice-to-str.no).
//
// The result ALIASES the slice's buffer (no copy), exactly like legacy. The
// caller must not drop both.
func (c *codegen) emitStrFromVec(inst *Inst) error {
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "str-from-vec dst has no slot in func %d", c.cf)
	}
	srcT, srcV := c.loadVal(inst.Args[0])
	if srcT == dstLT {
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstLT, srcV, dstLT, dstSlot)
		return nil
	}
	if srcT != "%vec" || dstLT != "%str-long" {
		return c.failAbort(inst, codegenTraceID, "str-from-vec: cannot convert %s to %s in func %d", srcT, dstLT, c.cf)
	}
	lv := c.hdrFieldI64("%vec", srcV, 0)
	cv := c.hdrFieldI64("%vec", srcV, 1)
	c.loadSeq++
	pv := fmt.Sprintf("%%svp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = extractvalue %%vec %s, 2\n", pv, srcV)
	c.loadSeq++
	s2 := c.strLongFromParts(lv, cv, pv)
	fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", s2, dstSlot)
	return nil
}

func (c *codegen) emitTxtFromStr(inst *Inst) error {
	dstSlot := c.valSlot[inst.Dst] // %txt*
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "txt-from-str dst has no slot in func %d", c.cf)
	}
	srcT, srcV := c.loadVal(inst.Args[0]) // %str-long -- but see below
	// ⚠️ The source is NOT always %str-long despite the op name.
	// Lowering also emits OpTxtFromStr for a txt -> txt copy, e.g.
	//   t txt = 'a-b-c'
	//   r = t.replace-n('-', '+', 2)      ; replace-n returns txt
	// %txt = { [255 x i8] buf, i8 len } has only two fields and field 0 is the
	// *buffer*, not the length, so the %str-long indices used below (0=len,
	// 2=data) emit `extractvalue %txt %v, 0` typed `[255 x i8]` and
	// `extractvalue %txt %v, 2` out of range -> opt-verify:
	//   "'%tlsN' defined with type '[255 x i8]' but expected 'i64'"
	if srcT == "%txt" {
		return c.emitTxtFromTxt(inst.Args[0], srcV, dstSlot)
	}
	// %str-long.len is u32; widen before the i64 clamp/select/memcpy below.
	sl := c.strLenI64(srcV)
	// clamp to 255 (txt is bounded at 255 bytes)
	c.loadSeq++
	tgt := fmt.Sprintf("%%tgt.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp ugt i64 %s, 255\n", tgt, sl)
	c.loadSeq++
	cl := fmt.Sprintf("%%tlc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 255, i64 %s\n", cl, tgt, sl)
	// source data pointer (field 2 of %str-long)
	c.loadSeq++
	dp := fmt.Sprintf("%%tdp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 2\n", dp, srcT, srcV)
	// GEP to txt.data[0]
	c.loadSeq++
	dx := fmt.Sprintf("%%txd.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dx, dstSlot)
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dx, dp, cl)
	// store len byte (i8)
	c.loadSeq++
	l8 := fmt.Sprintf("%%tl8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", l8, cl)
	c.loadSeq++
	lx := fmt.Sprintf("%%txl.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lx, dstSlot)
	fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", l8, lx)
	return nil
}

// emitTxtFromTxt copies an existing %txt value into a %txt slot: the inline
// byte buffer plus the i8 length byte. It backs OpTxtFromStr when the source
// is already a %txt (see the comment in emitTxtFromStr).
//
// %txt = { [255 x i8] buf, i8 len } -- note len is field 1 and is i8, so it
// can never exceed the 255-byte buffer and needs no clamping.
func (c *codegen) emitTxtFromTxt(a ValueID, srcV, dstSlot string) error {
	slot := c.valSlot[a]
	if slot == "" {
		// No memory home for the value yet: spill it so we can GEP the buffer.
		// (Inline alloca matches what the rest of this backend emits, e.g.
		// `%cresN = alloca %txt` for call results.)
		c.loadSeq++
		slot = fmt.Sprintf("%%ttsl.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", slot)
		fmt.Fprintf(c.sb, "  store %%txt %s, %%txt* %s\n", srcV, slot)
	}
	// length -> i64
	c.loadSeq++
	lg := fmt.Sprintf("%%ttlg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lg, slot)
	c.loadSeq++
	ll := fmt.Sprintf("%%ttll.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", ll, lg)
	c.loadSeq++
	ln := fmt.Sprintf("%%ttl6.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", ln, ll)
	// source buffer -> i8*
	c.loadSeq++
	dg := fmt.Sprintf("%%ttdg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dg, slot)
	c.loadSeq++
	dp := fmt.Sprintf("%%ttdp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast [255 x i8]* %s to i8*\n", dp, dg)
	// dst buffer -> i8*, memcpy, then the length byte
	c.loadSeq++
	dx := fmt.Sprintf("%%ttdx.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dx, dstSlot)
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dx, dp, ln)
	c.loadSeq++
	l8 := fmt.Sprintf("%%ttl8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", l8, ln)
	c.loadSeq++
	lx := fmt.Sprintf("%%ttlx.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lx, dstSlot)
	fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", l8, lx)
	return nil
}

// txtValueFromStr materializes a %str-long VALUE as a %txt value.
//
// %txt = { [255 x i8] buf, i8 len } is not layout-compatible with
// %str-long = { u32 len, u32 cap, i8* data }, and there is no coerce() between
// them, so every site that must put a str into a `txt` slot has to build the
// inline representation explicitly. Returns the register holding the %txt.
//
// The value is staged through a fresh stack slot because a 255-byte inline
// buffer cannot be assembled as an SSA aggregate in practice.
func (c *codegen) txtValueFromStr(strV string) string {
	sl := c.strLenI64(strV)
	gt := c.treg("tfsg")
	fmt.Fprintf(c.sb, "  %s = icmp ugt i64 %s, 255\n", gt, sl)
	cl := c.treg("tfsc")
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 255, i64 %s\n", cl, gt, sl)
	dp := c.treg("tfsd")
	fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", dp, strV)
	slot := c.treg("tfss")
	fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", slot)
	dx := c.treg("tfsb")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dx, slot)
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dx, dp, cl)
	l8 := c.treg("tfs8")
	fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", l8, cl)
	lx := c.treg("tfsn")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lx, slot)
	fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", l8, lx)
	v := c.treg("tfsv")
	fmt.Fprintf(c.sb, "  %s = load %%txt, %%txt* %s\n", v, slot)
	return v
}

// strValueFromTxt materializes a %txt SLOT as an OWNED %str-long value.
//
// This is the mirror of txtValueFromStr, and the reason it cannot just borrow
// the txt's inline buffer: %str-long = { u32 len, u32 cap, i8* data } is owned,
// so its drop frees `data`. Handing out a pointer into the txt's own storage
// would make the string's lifetime the txt's lifetime — and for a txt living on
// the stack the string would outlive it. @str_from_const mallocs and memcpy's,
// so the result owns an independent buffer.
func (c *codegen) strValueFromTxt(txtSlot string) string {
	lx := c.treg("tsfl")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lx, txtSlot)
	l8 := c.treg("tsfb")
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", l8, lx)
	ln := c.treg("tsfn")
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", ln, l8)
	bp := c.treg("tsfp")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", bp, txtSlot)
	v := c.treg("tsfv")
	fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_const(i8* %s, i64 %s)\n", v, bp, ln)
	return v
}

// strValueFromTxtValue is strValueFromTxt for a %txt that is only available as
// an SSA VALUE rather than a slot (a call argument, say). It spills to a fresh
// alloca first, because the buffer has to be addressed with a GEP.
func (c *codegen) strValueFromTxtValue(txtV string) string {
	slot := c.treg("tsxs")
	fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", slot)
	fmt.Fprintf(c.sb, "  store %%txt %s, %%txt* %s\n", txtV, slot)
	return c.strValueFromTxt(slot)
}

// txtEqInline lowers `a == b` for two %txt VALUES and returns the i1 register
// holding "equal".
//
// There is no @txt_eq runtime helper (see the note in the prelude: %txt is
// declared after it), and there cannot be an `icmp eq %txt` either -- %txt is
// an aggregate, so opt rejects it. The comparison is BRANCHLESS on purpose: it
// is emitted in the middle of an expression, where introducing basic blocks is
// not an option.
//
//	equal  iff  len(a) == len(b)  AND  memcmp(buf(a), buf(b), min(len)) == 0
//
// Comparing min(len) bytes is always in bounds (<= 255) and is sufficient:
// when the lengths differ the answer is false whatever memcmp says, so the
// length test alone decides those cases. Only len bytes are ever compared --
// the tail of the buffer is stale from whatever the slot previously held, so a
// 255-byte memcmp would report two equal txts with different histories as
// unequal.
func (c *codegen) txtEqInline(aV, bV, dst string) {
	sa := c.treg("txqa")
	fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", sa)
	fmt.Fprintf(c.sb, "  store %%txt %s, %%txt* %s\n", aV, sa)
	sb := c.treg("txqb")
	fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", sb)
	fmt.Fprintf(c.sb, "  store %%txt %s, %%txt* %s\n", bV, sb)
	lap := c.treg("txqla")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lap, sa)
	lbp := c.treg("txqlb")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lbp, sb)
	la8 := c.treg("txq8a")
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", la8, lap)
	lb8 := c.treg("txq8b")
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", lb8, lbp)
	leq := c.treg("txqle")
	fmt.Fprintf(c.sb, "  %s = icmp eq i8 %s, %s\n", leq, la8, lb8)
	lan := c.treg("txqna")
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", lan, la8)
	lbn := c.treg("txqnb")
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", lbn, lb8)
	lt := c.treg("txqsl")
	fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, %s\n", lt, lan, lbn)
	n := c.treg("txqmn")
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", n, lt, lan, lbn)
	ap := c.treg("txqpa")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", ap, sa)
	bp := c.treg("txqpb")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", bp, sb)
	d := c.treg("txqd")
	fmt.Fprintf(c.sb, "  %s = call i32 @%s(i8* %s, i8* %s, i64 %s)\n", d, libcSizedName("memcmp"), ap, bp, n)
	beq := c.treg("txqbe")
	fmt.Fprintf(c.sb, "  %s = icmp eq i32 %s, 0\n", beq, d)
	fmt.Fprintf(c.sb, "  %s = and i1 %s, %s\n", dst, leq, beq)
}

func (c *codegen) emitCall(f *Function, inst *Inst) error {
	callee := inst.Sym
	// Some lowering paths build a call with Builder.Emit (e.g. lookupFormatValue
	// for `{x.to-str()}`), which sets only Dst and leaves Results empty.
	// emitCallBody already falls back to Dst, but the callee special cases below
	// (i64-to-str / i128-to-str) read Results directly and would report
	// "no result slot" for an otherwise well-formed call. Normalise once here so
	// every branch sees the same single-result form.
	if len(inst.Results) == 0 && inst.Dst > NoVal {
		if v := c.mod.Value(inst.Dst); v != nil {
			if t := c.mod.Type(v.Type); t != nil && t.Kind != KindVoid {
				inst.Results = []ValueID{inst.Dst}
			}
		}
	}
	if os.Getenv("NOLANG_MIR_DEBUG") != "" && (callee == "i64-to-str" || callee == "number.i64-to-str") {
		argT := ""
		if len(inst.Args) > 0 {
			argT, _ = c.loadVal(inst.Args[0])
		}
		fmt.Fprintf(os.Stderr, "[mir-dbg] emitCall callee=%q argT=%q nargs=%d\n", callee, argT, len(inst.Args))
	}
	// Indirect call through a fn-typed local/param (e.g. `setup()` where
	// `setup` has type `test-cb`). The callee is a value holding a function
	// pointer; load it and call through it, reusing the shared by-reference
	// argument/result emission (emitCallBody). Handled before every other
	// branch — including the `callee == ""` guard, since an indirect call
	// legitimately has an empty Sym (the callee is a value, not a name).
	if inst.Callee != NoVal {
		return c.emitIndirectCall(f, inst)
	}
	if callee == "" {
		return c.failAbort(inst, codegenTraceID, "call without callee in func %s", f.Name)
	}
	// `print` is special-cased (not a regular builtin dispatch) and must be
	// checked BEFORE lookupBuiltin, because `print` is also registered in the
	// builtin table and would otherwise be mis-routed to emitBuiltin.
	if callee == "print" || callee == "println" {
		// Variadic print, matching legacy print(a, b, c) -> "a b c\n": each
		// arg is written space-separated, with a single trailing newline. Void
		// (void-call) arguments are skipped (call for side effects only).
		for i, a := range inst.Args {
			argT, argV := c.loadVal(a)
			if argV == "" || argT == "void" {
				continue
			}
			if i > 0 {
				c.sb.WriteString("  call void @print_space()\n")
			}
			if isOptionType(argT) {
				// Option print: emit the inner value (or "nil"), matching the
				// legacy backend, NOT the discriminant tag. The dedicated
				// print_option helper handles the flat scalar %option = { i64
				// tag, i64 data } by reading the inner field; for per-payload
				// inline option payloads the bytes are by-value, so we
				// peel field 1 and print it with the matching scalar printer —
				// the payload is NOT always i64 (a ?str option carries a
				// %str-long payload, a ?User option a %User struct payload), so
				// routing to print_i64 unconditionally is wrong and trips the
				// LLVM verifier (e.g. `%optpl19` defined as %str-long but
				// expected i64 at `call @print_i64`).
				// The element type is not part of `%option` any more, so it is
				// recovered from the nolang type table and the print is routed to
				// the helper generated for that payload type. A `?bool` must
				// print "true"/"false" (@print_option_bool); every other
				// printable payload goes through @print_option_<payload>, which
				// performs the nil-tag check and prints "nil" or the payload
				// inside its OWN function body — emitting the branch inline here
				// (mid-function, inside emitCall) breaks LLVM verification.
				plt := c.optPayloadLTOf(a)
				if c.optionElemKind(a) == KindBool {
					if helper, ok := c.optPrintHelperBool[plt]; ok {
						fmt.Fprintf(c.sb, "  call void %s(%s %s)\n", helper, c.optLayoutOfPayload(plt).LLVM, argV)
						continue
					}
				}
				if helper, ok := c.optPrintHelper[plt]; ok {
					fmt.Fprintf(c.sb, "  call void %s(%s %s)\n", helper, c.optLayoutOfPayload(plt).LLVM, argV)
					continue
				}
				// Payload type (%vec / user-struct / fixed-array / boxed) has no
				// scalar printer in MIR yet; legacy prints via to-str. Skip
				// rather than crash the verifier.
				c.diag(nil, codegenTraceID, "print of option payload type %s unsupported in func %s", plt, f.Name)
				continue
			}
			switch argT {
			case "%str-long":
				fmt.Fprintf(c.sb, "  call void @print_str(%s %s)\n", argT, argV)
			case "%txt":
				// Build a transient %str-long { len, cap=len, data=&txt.data[0] }.
				slot := c.valSlot[a]
				if slot == "" {
					c.diag(nil, codegenTraceID, "print(txt) receiver has no slot in func %s", f.Name)
					continue
				}
				c.loadSeq++
				lGEP := fmt.Sprintf("%%ptlg.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lGEP, slot)
				c.loadSeq++
				lLd := fmt.Sprintf("%%ptll.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", lLd, lGEP)
				c.loadSeq++
				l64 := fmt.Sprintf("%%ptl6.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", l64, lLd)
				c.loadSeq++
				dGEP := fmt.Sprintf("%%ptdg.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dGEP, slot)
				c.loadSeq++
				dPtr := fmt.Sprintf("%%ptdp.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = bitcast [255 x i8]* %s to i8*\n", dPtr, dGEP)
				c.loadSeq++
				r2 := c.strLongFromParts(l64, l64, dPtr)
				fmt.Fprintf(c.sb, "  call void @print_str(%%str-long %s)\n", r2)
			case "i64":
				fmt.Fprintf(c.sb, "  call void @print_i64(%s %s)\n", argT, argV)
			case "i128":
				// Signed i128 vs unsigned u128 share the LLVM i128 lane; the nolang
				// raw picks the printer (u128 >= 2^127 must not print as negative).
				fn := "@print_i128"
				if c.rawTypeOf(a) == "u128" {
					fn = "@print_u128"
				}
				fmt.Fprintf(c.sb, "  call void %s(%s %s)\n", fn, argT, argV)
			case "i8":
				// byte/u8 and i8 share the LLVM i8 representation, so the
				// static nolang type decides the extension: unsigned byte/u8
				// zero-extends (0xFF prints 255), signed i8 sign-extends (0xFF
				// prints -1). Without this split every i8 slot printed unsigned,
				// so a module-level `s i8 = -1` came out as 255.
				ext := "zext"
				if c.rawTypeOf(a) == "i8" {
					ext = "sext"
				}
				c.loadSeq++
				z := fmt.Sprintf("%%ptz.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = %s i8 %s to i64\n", z, ext, argV)
				fmt.Fprintf(c.sb, "  call void @print_i64(i64 %s)\n", z)
			case "i32":
				// char is the i32 scalar, printed as the DECIMAL value of the
				// code point (Go-like `fmt.Println('A')` -> 65).
				//
				// SIGN-extend, not zero-extend. Every valid code point is
				// 0..=0x10FFFF, so bit 31 is never set and the two extensions
				// agree for any real char. They differ only for a char slot
				// holding a NEGATIVE result of char arithmetic — `"x" - "y"` is
				// -1 in i32, and zero-extending printed 4294967295 while
				// sign-extending prints -1. char arithmetic is signed (see
				// docs/docs/lang/str.md), so -1 is the correct rendering.
				c.loadSeq++
				z := fmt.Sprintf("%%pz3.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = sext i32 %s to i64\n", z, argV)
				fmt.Fprintf(c.sb, "  call void @print_i64(i64 %s)\n", z)
			case "float":
				// Reuse the f64 printer after an exact widening conversion; the
				// runtime has no binary32 formatter yet.
				c.loadSeq++
				fv := fmt.Sprintf("%%pf.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = fpext float %s to double\n", fv, argV)
				fmt.Fprintf(c.sb, "  call void @print_double(double %s)\n", fv)
			case "double":
				fmt.Fprintf(c.sb, "  call void @print_double(%s %s)\n", argT, argV)
			case "i1":
				fmt.Fprintf(c.sb, "  call void @print_bool(%s %s)\n", argT, argV)
			default:
				// Unknown scalar type: skip rather than fail the build (matches
				// legacy's graceful handling of print of exotic values).
				c.diag(nil, codegenTraceID, "print unsupported arg type %s in func %s", argT, f.Name)
			}
		}
		c.sb.WriteString("  call void @print_nl()\n")
		return nil
	}
	// Synthetic raw-write callees, emitted ONLY by the named-format lowering
	// (lowerNamedFormat in hir2mir.go). They write ONE value with no separator
	// and no trailing newline — which is exactly what a format segment needs
	// and what `print` above cannot do (it joins its variadic arguments with
	// spaces and appends a newline). The leading `$` is not a legal nolang
	// identifier character, so these names can never collide with a real
	// function or shadow `lookupBuiltin`.
	if rw, ok := rawWriteFns[callee]; ok {
		if rw == "" {
			c.sb.WriteString("  call void @" + callee[1:] + "()\n")
			return nil
		}
		if len(inst.Args) == 0 || inst.Args[0] == NoVal {
			return c.failAbort(inst, codegenTraceID, "%s without argument in func %s", callee, f.Name)
		}
		argT, argV := c.loadVal(inst.Args[0])
		if argV == "" || argT == "void" {
			return nil
		}
		if argT != rw {
			return c.failAbort(inst, codegenTraceID, "%s expects %s, got %s in func %s", callee, rw, argT, f.Name)
		}
		fmt.Fprintf(c.sb, "  call void @%s(%s %s)\n", callee[1:], rw, argV)
		return nil
	}
	// Synthetic str concat, emitted only by the named-format lowering to build
	// the returned string of format()/sprintf() (legacy: concatStrLongPtrs).
	if callee == "$str_concat" {
		if len(inst.Args) < 2 {
			return c.failAbort(inst, codegenTraceID, "$str_concat needs 2 arguments in func %s", f.Name)
		}
		aT, aV := c.loadVal(inst.Args[0])
		bT, bV := c.loadVal(inst.Args[1])
		if aT != "%str-long" || bT != "%str-long" {
			return c.failAbort(inst, codegenTraceID, "$str_concat got %s/%s in func %s", aT, bT, f.Name)
		}
		c.loadSeq++
		r := fmt.Sprintf("%%cat.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long @_mir_str_concat(%%str-long %s, %%str-long %s)\n", r, aV, bV)
		if len(inst.Results) > 0 && inst.Results[0] > NoVal {
			if slot := c.valSlot[inst.Results[0]]; slot != "" {
				fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", r, slot)
			}
		}
		return nil
	}
	// `str.byte` / `txt.byte` are raw-byte accessors (`s.byte(i)` in source):
	// they are NOT real functions and have no body in the HIR package. Legacy
	// codegen expands them inline via generateRawByteAt (GEP+load+zext on the
	// underlying byte buffer). The MIR lowering keeps the qualified callee name
	// because `byte` carries no builtin-table entry (ForwardFunc), so we must
	// special-case it here — exactly like `print` above — instead of letting it
	// fall through to lookupBuiltin (which would raise "unknown callee str.byte").
	if callee == "str.byte" || callee == "txt.byte" {
		return c.emitBuiltinRawByteAt(f, inst)
	}
	// _set-byte is the raw-byte WRITER paired with the .byte reader above —
	// same interception shape (qualified callee kept by the lowerer, expanded
	// inline as GEP+store), so it is dispatched right beside it.
	// 2026-11-11: renamed from the public `set-byte` to the module-private
	// `_set-byte`; user code is steered to `str.from-chars` instead, and
	// `s[i] = v` (emitIndexStore on %str-long) is being retired entirely.
	if callee == "str._set-byte" || callee == "txt._set-byte" {
		return c.emitBuiltinRawBytePut(f, inst)
	}
	// `.zero()` is a receiver-mutating method (`data.zero()` / `buf.zero()`)
	// with NO body in the HIR package — the legacy backend rewrites it to
	// `<recvType>.zero(recv)` and intercepts the suffix to emit llvm.memset on
	// the receiver's backing buffer. MIR mirrors that here: any callee ending
	// in `.zero` that is not a real Nolang function is lowered to a memset of
	// the receiver (inst.Args[0]) — a fixed [N x E] array zeroes its whole
	// by-value slot, a []E slice zeroes len*stride bytes of its heap buffer.
	if strings.HasSuffix(callee, ".zero") && !c.mod.KnownFuncs[callee] {
		return c.emitBuiltinArrZero(inst)
	}
	// `i64.to-str` is the std method form of the i64-to-str conversion helper
	// (defined in number.no as `i64.to-str = () (out str) { out = i64-to-str(.) }`).
	// The body delegates to `i64-to-str`, which the codegen already handles below.
	// When the HIR package's `i64.to-str` wrapper is not reachable (e.g. a
	// standalone script that does not pull in the number module's to-str method),
	// the callee falls through here as "unknown callee i64.to-str". Rewrite it to
	// the underlying `i64-to-str` so the conversion is emitted inline, matching
	// legacy (which resolves i64.to-str → i64-to-str through its method table).
	// The same applies to u64.to-str → u64-to-str, i32.to-str → i32-to-str, etc.
	if strings.HasSuffix(callee, ".to-str") {
		base := strings.TrimSuffix(callee, ".to-str")
		if isIntegerMIRType(base) || base == "u64" || base == "u32" || base == "u16" || base == "u8" {
			// Only rewrite to the bare-name form (e.g. `i64.to-str` →
			// `i64-to-str`) when the method form is NOT a real function in
			// the module. When the method IS in the module (e.g.
			// `char.to-str` defined in std/char.no, or `i64.to-str` defined
			// in std/number.no), rewriting would lose the link to the
			// lowered function and report "unknown callee".
			rewritten := base + "-to-str"
			_, hasMethod := c.mod.FuncByName[callee]
			_, hasBare := c.mod.FuncByName[rewritten]
			if !hasMethod && !hasBare {
				callee = rewritten
			} else if hasBare && !hasMethod {
				callee = rewritten
			}
			// else: keep callee as-is (the method form is in the module)
		}
	}
	// `bool-to-str` is the ForwardFunc of the builtin `bool.to-str`. Lowering
	// (hir2mir) emits the callee as `bm.ForwardFunc` ("bool-to-str") rather
	// than the MethodName ("bool.to-str"), so lookupBuiltin — which matches
	// by MethodName — cannot find it. Rewrite back to the MethodName form so
	// the builtin dispatch below resolves it to emitBuiltinBoolToStr.
	if callee == "bool-to-str" {
		callee = "bool.to-str"
	}
	// std/int's generic `int.to-str` instantiates per receiver type, so
	// `x.to-str()` on an i128/u128 lowers to `int.int.to-str__i128` /
	// `int.int.to-str__u128`. That generic body divides signed (sdiv/srem), so a
	// u128 whose top bit is set (>= 2^127) is treated as negative and renders as
	// a spurious '-N'. Redirect both to the native unsigned/signed helpers, which
	// read the receiver's own raw type. The MIR callee keeps the __<type> suffix
	// the checker attached to the instantiation.
	switch {
	case strings.HasSuffix(callee, "to-str__i128"):
		callee = "i128-to-str"
	case strings.HasSuffix(callee, "to-str__u128"):
		callee = "u128-to-str"
		// A value whose inferred type is the CONCRETE i128/u128 (e.g. an untyped
		// top-level `b = i128.MAX`) resolves `.to-str()` against the raw type name
		// as `i128.to-str` / `u128.to-str` instead of the `int` union instantiation
		// (`int.int.to-str__i128`), which carries no `__<type>` suffix for the
		// branches above to match. Route these directly to the native helpers too.
	case callee == "i128.to-str":
		callee = "i128-to-str"
	case callee == "u128.to-str":
		callee = "u128-to-str"
	}
	// `i128-to-str` / `u128-to-str` render a 128-bit integer as a %str-long via
	// the native @str_from_i128/@str_from_u128 helpers. The generic integer
	// formatter fmt-int is i64-only, so routing an i128 through it truncates to
	// the low 64 bits; these callees bypass fmt-int entirely. Used by string
	// interpolation and .to-str on an i128/u128 value.
	if callee == "i128-to-str" || callee == "u128-to-str" {
		if len(inst.Args) > 0 && len(inst.Results) > 0 && inst.Results[0] > NoVal {
			fn := "@str_from_i128"
			if callee == "u128-to-str" {
				fn = "@str_from_u128"
			}
			argT, argV := c.loadVal(inst.Args[0])
			argV = c.coerceInt(argV, argT, "i128")
			if rlt, _ := c.ptype(inst.Results[0]); rlt != "void" && c.valSlot[inst.Results[0]] != "" {
				c.loadSeq++
				tmp := fmt.Sprintf("%%i128s.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %%str-long %s(i128 %s)\n", tmp, fn, argV)
				fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", tmp, c.valSlot[inst.Results[0]])
			}
			if len(inst.Results) == 0 || inst.Results[0] <= NoVal {
				c.diag(inst, codegenTraceID, "%s: no result slot (lowering failure in func %s)", callee, f.Name)
			}
			return nil
		}
	}
	// `number.i64-to-str` / `i64-to-str` are hardcoded inside the generic
	// `[]t.to-str` / `[n]t.to-str` std templates (`number.i64-to-str(.[i])`).
	// For a non-i64 element type (txt, u64, ...) that call is a type mismatch
	// (i64_to_str expects i64). The MIR value is typed generically as `t`, so
	// the concrete element type is only recoverable here at codegen, where the
	// argument's real LLVM type is known. Redirect to the element's own
	// `.to-str` method (e.g. %txt -> txt.to-str) so the conversion is correct.
	// The target method is enqueued by hir2mir whenever it sees this callee.
	if callee == "i64-to-str" || callee == "number.i64-to-str" || callee == "math.i64-to-str" {
		if len(inst.Args) > 0 {
			if argT, argV := c.loadVal(inst.Args[0]); argT != "" && argT != "i64" {
				// A `str` element inside the generic `[]t.to-str` / `[n]t.to-str`
				// template (`number.i64-to-str(.[i])`) is a string, not an
				// integer. Legacy codegen formats it by its LENGTH — the first
				// i64 field of %str-long — so `['a','b','c'].str-to-str()`
				// yields "[1, 1, 1]". Extract field 0 and feed it to @i64_to_str
				// to match that legacy behavior exactly; otherwise the whole
				// %str-long struct is passed to @i64_to_str (which expects a bare
				// i64) -> opt-verify type mismatch -> MIR build failure (bug #2b).
				if argT == "%str-long" {
					// field 0 is u32; @i64_to_str takes an i64 length.
					lenR := c.strLenI64(argV)
					c.loadSeq++
					cres := fmt.Sprintf("%%icr.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = alloca %%str-long\n", cres)
					fmt.Fprintf(c.sb, "  call void @i64_to_str(i64 %s, %%str-long* %s)\n", lenR, cres)
					if len(inst.Results) > 0 && inst.Results[0] > NoVal {
						if rlt, _ := c.ptype(inst.Results[0]); rlt != "void" && c.valSlot[inst.Results[0]] != "" {
							c.loadSeq++
							ld := fmt.Sprintf("%%icl.%d", c.loadSeq)
							fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", ld, rlt, rlt, cres)
							fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", rlt, ld, rlt, c.valSlot[inst.Results[0]])
						}
					}
					return nil
				}
				if method := c.elemToStrMethod(argT); method != "" {
					// Guard against self-redirection (mirrors hir2mir.go). When
					// a `X.to-str` method (X = i8/i16/i32) delegates to
					// `i64-to-str(.)` in its body, rewriting to `X.to-str` would
					// recurse infinitely. Skip the rewrite so the call resolves
					// to the real `i64-to-str` helper (i64_to_str_1).
					if method != f.Name {
						if _, ok := c.mod.FuncByName[method]; ok {
							inst.Sym = method
							return c.emitCall(f, inst)
						}
					}
				}
			}
		}
		// When the argument is already i64 (the common case: `i.to-str()`
		// where i is a loop counter), emit @str_from_i64 directly instead of
		// falling through to "unknown callee i64-to-str" (the function is
		// defined in std/number.no but may not be reachable from a script
		// that does not import the number module's method table).
		if len(inst.Args) > 0 {
			if argT, argV := c.loadVal(inst.Args[0]); argT == "i64" {
				if len(inst.Results) > 0 && inst.Results[0] > NoVal {
					if rlt, _ := c.ptype(inst.Results[0]); rlt != "void" && c.valSlot[inst.Results[0]] != "" {
						c.loadSeq++
						tmp := fmt.Sprintf("%%its.%d", c.loadSeq)
						fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_i64(i64 %s)\n", tmp, argV)
						fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", tmp, c.valSlot[inst.Results[0]])
					}
				}
				// #85 guard: if Results is empty the lowering failed to
				// allocate a destination — the call would silently vanish.
				// Report it instead of returning nil (which hides the bug).
				if len(inst.Results) == 0 || inst.Results[0] <= NoVal {
					c.diag(inst, codegenTraceID, "i64-to-str: no result slot (lowering failure in func %s)", f.Name)
				}
				return nil
			}
		}
	}
	// Builtin dispatch: any callee registered in the builtin table (and not the
	// special-cased `print` above) is emitted directly here — allocation
	// builtins, LLVM intrinsics, FFI-free forwards — rather than as a regular
	// module function call. This clears the whole `callee:<name>` gap class
	// (with-cap / with-len / eprint / sqrt / ...).
	bm, _, ok := lookupBuiltin(callee)
	if ok {
		// A builtin match must not shadow a real Nolang function that merely
		// shares its name. The FALLBACK form is the documented case: `fs.read-dir`
		// is a module function while the global builtin `read-dir` is a
		// different thing, so `lookupBuiltin` reports the bare-name match and
		// the function wins.
		//
		// The EXACT form needs the same guard, and for the same reason. A
		// module whose entry function is named like the module itself
		// (`printf.no` defines `printf`) reaches the HIR as the UNQUALIFIED
		// function name `printf`, which is exactly the name of the deprecated
		// global `printf` builtin — so `printf.printf()` in the caller lowered
		// to callee `printf`, matched the builtin exactly, and died in
		// emitBuiltin with "unsupported builtin printf" (notools cmd printf).
		// The HIR function is the intended callee: the frontend only includes
		// a module function some call site actually referenced, so a same-named
		// known function is never an accident.
		//
		// `print` is unaffected — it is special-cased above this block. The
		// colliding names are rare in practice (printf / degrees / radians in
		// the notools corpus, the latter two never called).
		if !c.mod.KnownFuncs[callee] {
			if err := c.emitBuiltin(f, inst, bm); err != nil {
				return err
			}
			return nil
		}
	}
	cid, ok := c.mod.FuncByName[callee]
	if !ok {
		return c.failAbort(inst, codegenTraceID, "unknown callee %s in func %s", callee, f.Name)
	}
	cf := c.mod.Func(cid)
	if cf == nil {
		return c.failAbort(inst, codegenTraceID, "callee %s unresolved in func %s", callee, f.Name)
	}
	// User-declared FFI extern (`#{c} name = (...) (...)`) uses the C ABI,
	// NOT the Nolang by-reference ABI. Route it to the FFI marshaller.
	if cf.IsExtern {
		return c.emitExternCall(f, inst, cf)
	}
	return c.emitCallBody(f, cf, inst, "@"+c.fname[cid])
}

// mirFFITypeToLLVM maps a Nolang FFI type name to its C-side LLVM type for the
// `declare` signature (mirrors build/llvm ffiTypeToLLVM). The Nolang *storage*
// type differs (str stores as %str-long, ptr as i64), so the marshalling in
// emitExternCall consults the raw Nolang type, not this mapping.
func mirFFITypeToLLVM(t string) string {
	// Normalized keys produced by ffiTypeInfo (ptr/pptr/ppptr) are already
	// C-side spellings; ffiTypeInfo only accepts raw Nolang types like *byte.
	switch t {
	case "ptr":
		return "i8*"
	case "pptr":
		return "i8**"
	case "ppptr":
		return "i8***"
	}
	if info, ok := ffiTypeInfo(t); ok {
		return info.LLVM
	}
	return "i64"
}

// normFFIRaw 把 `#{c}` 宣告裡的 Nolang 指標寫法歸一到 mirFFITypeToLLVM 與
// emitExternCall 參數搬運 switch 使用的 C 側詞彙（"ptr" / "pptr" / "ppptr"）。
//
// 使用者在 FFI 宣告裡寫的是 Nolang 型別語法（見
// example/sqlite-driver/src/sqlite.no 的 `db **byte`、`callback *byte`），而
// 上述兩張表認的是 "ptr"/"pptr"/"ppptr"。不歸一的話 `*byte`/`**byte` 會雙雙
// 落到 default 分支被當成 i64：
//
//   - declare 把 `sqlite3**` 寫成 i64：`declare i32 @sqlite3_open(ptr, i64)`
//   - 呼叫點傳的是 handle 的**值**（0）而不是它的位址：
//     `call i32 @sqlite3_open(ptr %cs48, i64 %lv49)`
//     sqlite3 收到 NULL 的 ppDb，直接回 SQLITE_MISUSE(21)，handle 永遠取不回來。
//
// 歸一後走 "pptr" 分支：alloca 一個 i8* 槽、傳槽的位址給 C、呼叫後把 C 寫入的
// 指標讀回來存進呼叫方的變數。這正是 driver 的 `_sqlite3-open(dsn, handle)`
// 這種「傳變數、由 C 回填」寫法所期望的語義。
func normFFIRaw(raw string) string {
	if info, ok := ffiTypeInfo(raw); ok {
		return info.Norm
	}
	return raw
}

// emitExternCall lowers a call to a user-declared FFI extern function
// (`#{c} name = (...) (...)`) using the C calling convention, replicating the
// legacy build/llvm callExtern ABI exactly so output matches byte-for-byte:
//
//   - inputs:  str -> NUL-terminated i8* (@str_cstr); i64 -> i64; i32/bool ->
//     trunc to i32; f64 -> double; ptr -> inttoptr i64 to i8*; pptr/ppptr ->
//     alloca i8*/i8** passed by pointer (written back after the call).
//   - outputs: i64 -> i64; i32 -> sext to i64; f64 -> double; str -> build an
//     owned %str-long via @str_from_cstr (strlen + malloc copy, so a static
//     C string is not freed as heap); ptr/pptr/ppptr -> ptrtoint to i64;
//     bool -> icmp ne 0 then zext to i64; void -> nothing.
//
// The C symbol name maps '-' to '_' and drops a leading '_' (private marker),
// matching externSymbolRef.
func (c *codegen) emitExternCall(f *Function, inst *Inst, cf *Function) error {
	cName := cf.Name
	if cf.CSymbol != "" {
		cName = cf.CSymbol
	} else {
		if strings.HasPrefix(cName, "_") {
			cName = cName[1:]
		}
		cName = strings.ReplaceAll(cName, "-", "_")
	}
	sym := "@" + cName

	// Emit the `declare` once (MIR has no separate declaration pass). Function.
	// Params holds ValueIDs; the Nolang FFI type name lives on each param's type.
	// cf.Params 也包含出參：hir2mir 把 KResult 的 value 一併 append 進 params
	// （hir2mir.go:1783 的註解：「the caller-passed out-pointer, so it must appear
	// in params as well as ResultParams」）。但出參在 C ABI 裡是**回傳值**、
	// 不是入參，照抄進 declare 就會多出一個參數：
	//   declare i32 @sqlite3_open(ptr, i64, i32)   ← 末尾 i32 其實是 rc 的型別
	// 而呼叫點只傳兩個實參（下方 argIdx 迴圈在 i >= len(inst.Args) 時 break，
	// 剛好只取到入參），call 與 declare 簽名不一致。
	isOutParam := make(map[ValueID]bool, len(cf.ResultParams))
	for _, p := range cf.ResultParams {
		isOutParam[p] = true
	}
	declParams := make([]string, 0, len(cf.Params))
	for _, p := range cf.Params {
		if isOutParam[p] {
			continue
		}
		raw := ""
		if val := c.mod.Value(p); val != nil {
			if t := c.mod.Type(val.Type); t != nil {
				raw = t.Raw
			}
		}
		info, ok := ffiTypeInfo(raw)
		if !ok {
			return c.failAbort(inst, codegenTraceID, "extern %s: unsupported C ABI param type %q", cf.Name, raw)
		}
		declParams = append(declParams, info.LLVM)
	}
	retRaw := ""
	if len(cf.Results) > 0 {
		if t := c.mod.Type(cf.Results[0]); t != nil {
			retRaw = t.Raw
		}
	}
	retLLVM := "void"
	optInner := ""
	if retRaw != "" {
		inner := retRaw
		if ty.IsOptionRaw(inner) {
			// 声明处定成败（2026-12-31 语义）：extern 回傳宣告 `?T` 表示 C 的
			// 0/NULL 返回值是失败（None），其余为 Some(payload)；裸 `T` 声明
			// 回傳裸值，`??`/match 由 checker 以 c0nlc003 拒绝。仅支持以 0 为
			// 哨兵的标量/指针；f32/f64/str 无可靠哨兵，维持报错。
			optInner = ty.StripOptionRaw(inner)
			inner = optInner
		}
		info, ok := ffiTypeInfo(inner)
		if !ok {
			return c.failAbort(inst, codegenTraceID, "extern %s: unsupported C ABI result type %q", cf.Name, retRaw)
		}
		if optInner != "" {
			switch info.Norm {
			case "i64", "i32", "i16", "i8", "bool", "ptr", "pptr", "ppptr":
			default:
				return c.failAbort(inst, codegenTraceID,
					"extern %s: option result %q needs a 0-sentinel scalar/pointer (i8/i16/i32/i64/bool/ptr)",
					cf.Name, retRaw)
			}
		}
		retRaw = info.Norm
		retLLVM = info.LLVM
	}
	c.decl(fmt.Sprintf("declare %s %s(%s)", retLLVM, sym, strings.Join(declParams, ", ")))

	// Marshal arguments (Nolang storage -> C ABI).
	var callArgs []string
	var toFree []string
	type pptrSlot struct {
		slotReg string
		argVal  ValueID
		levels  int // 1 = pptr (i8**), 2 = ppptr (i8***)
	}
	var pptrs []pptrSlot
	for i, p := range cf.Params {
		if i >= len(inst.Args) {
			break
		}
		raw := ""
		if val := c.mod.Value(p); val != nil {
			if t := c.mod.Type(val.Type); t != nil {
				raw = t.Raw
			}
		}
		info, ok := ffiTypeInfo(raw)
		if !ok {
			return c.failAbort(inst, codegenTraceID, "extern %s: unsupported C ABI param type %q", cf.Name, raw)
		}
		raw = info.Norm
		if strings.HasPrefix(raw, "c-fn") {
			cbVal, err := c.emitCFuncThunk(cf.Name, raw, inst.Args[i])
			if err != nil {
				return err
			}
			callArgs = append(callArgs, cbVal)
			continue
		}
		av, avV := c.loadVal(inst.Args[i])
		switch raw {
		case "str":
			cs := c.cstrOf(inst.Args[i])
			if cs == "" {
				return c.failAbort(inst, codegenTraceID, "extern %s: cannot marshal str arg %d", cf.Name, i)
			}
			callArgs = append(callArgs, "i8* "+cs)
			toFree = append(toFree, cs)
		case "i64":
			callArgs = append(callArgs, "i64 "+avV)
		case "i32", "bool", "i16", "i8":
			c.loadSeq++
			reg := fmt.Sprintf("%%exti.%d", c.loadSeq)
			// LLVM 要求操作数类型与源类型一致：Nolang 的 bool 值是 i1，
			// 传给 C ABI 的 i32/bool 参数必须 zext；i1 上做 trunc 是非法指令。
			if av == "i1" {
				fmt.Fprintf(c.sb, "  %s = zext i1 %s to %s\n", reg, avV, info.LLVM)
			} else {
				fmt.Fprintf(c.sb, "  %s = trunc %s %s to %s\n", reg, av, avV, info.LLVM)
			}
			callArgs = append(callArgs, info.LLVM+" "+reg)
		case "f32":
			callArgs = append(callArgs, "float "+avV)
		case "f64":
			callArgs = append(callArgs, "double "+avV)
		case "ptr":
			c.loadSeq++
			reg := fmt.Sprintf("%%extp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", reg, avV)
			callArgs = append(callArgs, "i8* "+reg)
		case "pptr":
			// inttoptr 必須是獨立指令：LLVM 禁止在 store 的運算元裡內聯
			// `inttoptr (i64 %lv to i8*)` 這種「常量表達式引用函式內局部值」
			// （opt -verify: invalid use of function-local name）。
			c.loadSeq++
			pv := fmt.Sprintf("%%extpv.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", pv, avV)
			c.loadSeq++
			slot := fmt.Sprintf("%%extpp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca i8*\n", slot)
			fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", pv, slot)
			callArgs = append(callArgs, "i8** "+slot)
			pptrs = append(pptrs, pptrSlot{slotReg: slot, argVal: inst.Args[i], levels: 1})
		case "ppptr":
			c.loadSeq++
			pv := fmt.Sprintf("%%extpv.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8**\n", pv, avV)
			c.loadSeq++
			slot := fmt.Sprintf("%%extpp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca i8**\n", slot)
			fmt.Fprintf(c.sb, "  store i8** %s, i8*** %s\n", pv, slot)
			callArgs = append(callArgs, "i8*** "+slot)
			pptrs = append(pptrs, pptrSlot{slotReg: slot, argVal: inst.Args[i], levels: 2})
		default:
			callArgs = append(callArgs, "i64 "+avV)
		}
	}

	// Emit the C call. Known variadic libc functions (fcntl, open, ...) must
	// spell the variadic function type at the call site as well as in the
	// declaration; otherwise AAPCS64 passes the variadic tail in registers
	// while libc reads it from the stack.
	argTypes := make([]string, len(callArgs))
	for i, arg := range callArgs {
		if fields := strings.Fields(arg); len(fields) > 0 {
			argTypes[i] = fields[0]
		}
	}
	callType := variadicCallType(cName, retLLVM, argTypes)
	var callReg string
	if retLLVM == "void" {
		if callType != "" {
			fmt.Fprintf(c.sb, "  call %s %s(%s)\n", callType, sym, strings.Join(callArgs, ", "))
		} else {
			fmt.Fprintf(c.sb, "  call void %s(%s)\n", sym, strings.Join(callArgs, ", "))
		}
	} else {
		c.loadSeq++
		callReg = fmt.Sprintf("%%extr.%d", c.loadSeq)
		if callType != "" {
			fmt.Fprintf(c.sb, "  %s = call %s %s(%s)\n", callReg, callType, sym, strings.Join(callArgs, ", "))
		} else {
			fmt.Fprintf(c.sb, "  %s = call %s %s(%s)\n", callReg, retLLVM, sym, strings.Join(callArgs, ", "))
		}
	}

	// Write back pptr/ppptr outputs (load the i8*/i8** and store the i64 back
	// into the caller's slot, mirroring legacy's ptrtoint store-back).
	for _, ps := range pptrs {
		elemLT := "i8*"
		if ps.levels == 2 {
			elemLT = "i8**"
		}
		c.loadSeq++
		ld := fmt.Sprintf("%%extpl.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", ld, elemLT, elemLT, ps.slotReg)
		c.loadSeq++
		pi := fmt.Sprintf("%%extpi.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = ptrtoint %s %s to i64\n", pi, elemLT, ld)
		if aslot := c.valSlot[ps.argVal]; aslot != "" {
			fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", pi, aslot)
		}
	}

	// Convert the C return value into Nolang storage.
	if retLLVM == "void" || len(inst.Results) == 0 {
		// No return to convert; the NUL-terminated copies are no longer needed.
		for _, cs := range toFree {
			fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", cs)
		}
		return nil
	}
	rv := inst.Results[0]
	if rv <= NoVal {
		for _, cs := range toFree {
			fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", cs)
		}
		return nil
	}
	rslot := c.valSlot[rv]
	if rslot == "" {
		for _, cs := range toFree {
			fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", cs)
		}
		return nil
	}
	// 声明为 `?T` 的 extern 回傳：C 的 0/NULL → tag 1 (nil)，否则 tag 0 (Some)
	// 并把返回值写进 payload（option 槽 = { i8 tag, [K x i64] payload }，
	// payload 恒在偏移 8）。
	if optInner != "" {
		lay := c.optLayoutOfElem(optInner)
		c.loadSeq++
		nz := fmt.Sprintf("%%extnz.%d", c.loadSeq)
		if strings.HasPrefix(retLLVM, "ptr") {
			fmt.Fprintf(c.sb, "  %s = icmp ne ptr %s, null\n", nz, callReg)
		} else {
			fmt.Fprintf(c.sb, "  %s = icmp ne %s %s, 0\n", nz, retLLVM, callReg)
		}
		c.loadSeq++
		tag := fmt.Sprintf("%%extot.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i8 0, i8 1\n", tag, nz)
		c.loadSeq++
		ob := fmt.Sprintf("%%extob.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", ob, lay.LLVM, rslot)
		fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", tag, ob)
		c.loadSeq++
		op := fmt.Sprintf("%%extop.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds i8, i8* %s, i64 8\n", op, ob)
		pl := lay.PayloadLT
		switch retRaw {
		case "ptr", "pptr", "ppptr":
			c.loadSeq++
			pi := fmt.Sprintf("%%extpi.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = ptrtoint ptr %s to %s\n", pi, callReg, pl)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", pl, pi, pl, op)
		case "i32", "i16", "i8":
			c.loadSeq++
			se := fmt.Sprintf("%%extse.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = sext %s %s to %s\n", se, retLLVM, callReg, pl)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", pl, se, pl, op)
		case "bool":
			c.loadSeq++
			ze := fmt.Sprintf("%%extze.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = zext i1 %s to %s\n", ze, callReg, pl)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", pl, ze, pl, op)
		default:
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", pl, callReg, pl, op)
		}
		// The NUL-terminated argument copies are only safe to free once the
		// return has been converted (same ordering as the plain paths below).
		for _, cs := range toFree {
			fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", cs)
		}
		return nil
	}
	switch retRaw {
	case "str":
		c.loadSeq++
		strReg := fmt.Sprintf("%%extrs.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_cstr(i8* %s)\n", strReg, callReg)
		fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", strReg, rslot)
	case "i64":
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", callReg, rslot)
	case "i32", "i16", "i8":
		c.loadSeq++
		sext := fmt.Sprintf("%%extrs.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = sext %s %s to i64\n", sext, retLLVM, callReg)
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", sext, rslot)
	case "f32":
		fmt.Fprintf(c.sb, "  store float %s, float* %s\n", callReg, rslot)
	case "f64":
		fmt.Fprintf(c.sb, "  store double %s, double* %s\n", callReg, rslot)
	case "ptr", "pptr", "ppptr":
		c.loadSeq++
		pi := fmt.Sprintf("%%extrp.%d", c.loadSeq)
		llvmRet := mirFFITypeToLLVM(retRaw)
		fmt.Fprintf(c.sb, "  %s = ptrtoint %s %s to i64\n", pi, llvmRet, callReg)
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", pi, rslot)
	case "bool":
		c.loadSeq++
		cmp := fmt.Sprintf("%%extrb.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp ne %s %s, 0\n", cmp, retLLVM, callReg)
		c.loadSeq++
		ze := fmt.Sprintf("%%extrz.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = zext i1 %s to i64\n", ze, cmp)
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", ze, rslot)
	default:
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", callReg, rslot)
	}
	// The NUL-terminated argument copies are only safe to free once the return
	// (if any) has been converted: a str return points into the copy's buffer,
	// so freeing first would read freed memory in @str_from_cstr.
	for _, cs := range toFree {
		fmt.Fprintf(c.sb, "  call void @nolang_free(i8* %s)\n", cs)
	}
	return nil
}

// buildVecViewFromArray emits a borrow slice view over a fixed stack array and
// returns the argument string ("%vec* %slot") to pass. The view is
// %vec{ len=N, cap=0, data=&arr[0] }: cap==0 marks it as non-owning so
// @vec_free skips it (the backing store is stack memory, not a heap alloc).
// N comes from arraySizeOf(argT) (argT like "[4 x i64]"). Used when a fixed
// array is passed where a %vec (slice) is expected — both for ordinary
// arguments (emitCallBody's owned branch) and for the method receiver (so
// `[1,2,3,4].to-str()` hands the array to []i64.to-str as a real slice view
// instead of reinterpreting the array bytes as a %vec, which crashes).
func (c *codegen) buildVecViewFromArray(argT, arrSlot string) string {
	s2 := c.vecViewValue(argT, arrSlot)
	c.loadSeq++
	slot := fmt.Sprintf("%%cav.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %%vec\n", slot)
	fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", s2, slot)
	return "%vec* " + slot
}

// vecViewValue emits a borrow slice view over a fixed stack array and returns
// the %vec{ len=N, cap=0, data=&arr[0] } SSA register name (cap==0 marks the
// view as non-owning so @vec_free skips the stack backing store). It is the
// value-producing counterpart of buildVecViewFromArray (which additionally
// spills the view to a temporary slot for pass-by-pointer call arguments): use
// this when the %vec must be stored inline (e.g. a struct field of slice type
// assigned a fixed-array literal `c.data = [1,2,3]`, where storing the raw
// array bytes into the %vec slot would make len/data read garbage).
func (c *codegen) vecViewValue(argT, arrSlot string) string {
	n := int64(0)
	if m, ok := arraySizeOf(argT); ok {
		n = m
	}
	c.loadSeq++
	dataPtr := fmt.Sprintf("%%cav.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", dataPtr, argT, argT, arrSlot)
	c.loadSeq++
	s2 := c.vecFromParts(fmt.Sprintf("%d", n), "0", dataPtr)
	return s2
}

// vecOwnedFromArray heap-allocates a %vec holding a memcpy'd copy of the N
// elements of the fixed stack array arrSlot (LLVM type argT = "[N x T]") and
// returns the %vec{len=N, cap=N, data=heap} SSA value. cap==len marks the vec
// OWNED: @vec_free releases the heap buffer when the owning binding is dropped.
// Unlike the cap=0 borrow view (vecViewValue) this is valid when the resulting
// slice OUTLIVES the current frame — stored into a struct field that is
// returned/moved out — where a borrow over stack memory would dangle once the
// frame is popped (garbage reads / SIGSEGV). Only safe for trivially-copyable
// elements (memcpy would alias a nested heap for owned element types).
func (c *codegen) vecOwnedFromArray(argT, arrSlot string) string {
	n := int64(0)
	if m, ok := arraySizeOf(argT); ok {
		n = m
	}
	elemT := ""
	if i := strings.Index(argT, " x "); i >= 0 {
		elemT = strings.TrimSuffix(argT[i+3:], "]")
	}
	// Element size for the malloc and the memcpy. Do NOT use elemStride: it
	// falls back to 8 for any type it does not know, so coercing `[N x struct]`
	// (or `[N x %option]`, or a nested fixed array) to a slice allocated
	// and copied only 8 bytes per element — a heap overflow, and the copy
	// truncated every element. typeSizeOperand asks LLVM, which is the same
	// authority the element GEPs below use.
	//
	// The statically known cases keep emitting the SAME decimal literal as
	// before, so their IR stays byte-identical.
	var total string
	switch {
	case elemT == "":
		total = fmt.Sprintf("%d", n*8) // no element type parsed — old fallback
	default:
		if sz, ok := c.mirStaticTypeSize(elemT); ok {
			total = fmt.Sprintf("%d", n*sz)
		} else {
			tt := c.treg("bva")
			fmt.Fprintf(c.sb, "  %s = mul i64 %d, %s\n", tt, n, c.typeSizeOperand(elemT))
			total = tt
		}
	}
	buf := c.treg("bva")
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, total)
	src := c.treg("bva")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", src, argT, argT, arrSlot)
	fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", buf, src, total)
	s2 := c.vecFromParts(fmt.Sprintf("%d", n), fmt.Sprintf("%d", n), buf)
	return s2
}

// vecFromArraySink selects the array -> slice coercion for a sink that may
// escape the frame: a heap-owned copy for trivially-copyable elements, or a
// deep-clone for element types that own nested heap. Falls back to the cap==0
// borrow view only when the element TypeID is unresolvable (shouldn't happen
// for well-formed MIR arrays).
func (c *codegen) vecFromArraySink(argT, arrSlot string, elemID TypeID) string {
	elemT := ""
	if i := strings.Index(argT, " x "); i >= 0 {
		elemT = strings.TrimSuffix(argT[i+3:], "]")
	}
	switch elemT {
	case "i8", "i1", "i64", "double":
		return c.vecOwnedFromArray(argT, arrSlot)
	default:
		// §3.2 fix: build a temporary borrow view, then deep-clone it to produce
		// a heap-owned %vec. Previously this returned the raw view (cap=0,
		// pointing to the stack array), causing dangling pointers when the
		// array's frame exited.
		s := c.vecViewValue(argT, arrSlot)
		if elemID != NoType {
			if fn := c.vecDeepClone(elemID, 0); fn != "" {
				c.loadSeq++
				cl := fmt.Sprintf("%%vfa.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", cl, fn, s)
				return cl
			}
		}
		// Fallback (only reached when the element TypeID is unresolvable and
		// vecDeepClone therefore cannot be built): NEVER return the cap==0
		// borrow view `s` — that points at the source array's STACK storage and
		// dangles the instant the owning frame pops (the "vecFromArraySink 悬垂"
		// memory-safety item). Instead produce a heap-owned copy via
		// vecOwnedFromArray: it memcpy's the array into fresh heap storage, so at
		// worst it aliases the element's owned leaves (a bounded leak on drop,
		// never a use-after-free). The caller's arrayElemTypeID lookup should
		// resolve in every well-formed emit context, so this branch is the
		// safety net that guarantees no dangling view can escape this function.
		return c.vecOwnedFromArray(argT, arrSlot)
	}
}

// buildVecViewFromValues emits a borrow slice view over a freshly-allocated
// stack array holding the given element values, and returns the "%vec* slot"
// argument string to pass. This is the call-site counterpart of
// buildVecViewFromArray: where that one wraps an EXISTING fixed array, this
// one collects a list of scalar call arguments (the spread elements of a
// variadic generic call like `number.max(10, 20)`) into a real %vec so the
// callee (whose variadic parameter is `[]T`) indexes them correctly. cap==0
// marks the view as non-owning so @vec_free skips the stack backing store.
func (c *codegen) buildVecViewFromValues(elemLLT string, argLLVMs []string) string {
	n := int64(len(argLLVMs))
	arrType := fmt.Sprintf("[%d x %s]", n, elemLLT)
	c.loadSeq++
	arr := fmt.Sprintf("%%cav.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", arr, arrType)
	for i, av := range argLLVMs {
		c.loadSeq++
		elp := fmt.Sprintf("%%cav.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 %d\n", elp, arrType, arrType, arr, i)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", elemLLT, av, elemLLT, elp)
	}
	c.loadSeq++
	dataPtr := fmt.Sprintf("%%cav.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", dataPtr, arrType, arrType, arr)
	c.loadSeq++
	s2 := c.vecFromParts(fmt.Sprintf("%d", n), "0", dataPtr)
	c.loadSeq++
	slot := fmt.Sprintf("%%cav.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %%vec\n", slot)
	fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", s2, slot)
	return "%vec* " + slot
}

// emitCallBody emits a call to calleeName using the by-reference ABI: every
// input parameter is passed as a pointer to the caller's slot, every result is
// passed as an out-pointer, and results are loaded back into inst.Results.
// Shared by direct calls (calleeName = "@funcname") and indirect calls through
// a fn-typed local (calleeName = the loaded function-pointer register). The
// signature cf supplies the by-value parameter/result MIR type IDs used to
// derive each argument's LLVM pointer type.
func (c *codegen) emitCallBody(f *Function, cf *Function, inst *Inst, calleeName string) error {
	var inParams, outParams []ValueID
	rpSet := map[ValueID]bool{}
	for _, rp := range cf.ResultParams {
		rpSet[rp] = true
	}
	for _, p := range cf.Params {
		if rpSet[p] {
			outParams = append(outParams, p)
		} else {
			inParams = append(inParams, p)
		}
	}
	var callArgs []string
	// Variadic call detection: a nolang variadic function (e.g. `max (a ..num)`)
	// is monomorphized with its spread parameter as a single []T slice (the
	// receiver). A call that supplies MORE scalar arguments than the function
	// has in-parameters collects those trailing arguments into a %vec and
	// passes it as the (last) variadic parameter. Without this, the trailing
	// args are dropped and the slice parameter receives the first arg's storage
	// as its %vec header -> the callee dereferences a garbage data pointer ->
	// SIGTRAP at runtime (test-number-generic). Only trigger when the last
	// in-param is actually a slice, so ordinary fixed-arity functions are
	// unaffected.
	//
	// Out-param actuals are NOT variadic spread elements. A caller may write a
	// named out-parameter explicitly as a trailing argument (`lcs(a, b, ops)`
	// for `lcs = (a []str, b []str) (ops []diff-op)`), in which case inst.Args
	// has exactly len(inParams)+len(outParams) entries. Counting those as spread
	// elements packs the INPUT arguments into a bogus %vec — and because the
	// freshly-lowered slice literal is still a fixed array (`[3 x %str-long]`)
	// while the packer stores into a `%cav` slot typed for its first element,
	// the emitted IR mixes `%vec` and `[3 x %str-long]` and LLVM's verifier
	// rejects the whole module (opt: "'%lv39' defined with type '%vec' but
	// expected '[3 x %str-long]'"). When the element type happens to agree the
	// IR is accepted and instead silently corrupts the slice. (lowerCallArgs
	// strips the same trailing args, but only for VARIADIC callees; a
	// non-variadic callee keeps them, which is why this has to be handled here
	// too.)
	//
	// The count is only ambiguous for a variadic callee, where n spread
	// elements look exactly like n out-param actuals (`number.max(10, 20)` has
	// 2 args, 1 spread in-param and 1 result param). cf.Variadic resolves it:
	// subtract the trailing args only for a non-variadic callee, where there is
	// no other way to have extras.
	// For a method, the first out-param is `self` (the receiver out-param).
	// It is passed as inst.Args[0]'s slot address — NOT as a freshly
	// allocated %cres — so that mutations propagate to the caller.  The
	// remaining out-params (if any) are real return values and use %cres.
	selfOut := 0
	if cf.IsMethod && len(outParams) > 0 {
		selfOut = 1 // the first out-param is self
	}
	nOut := len(outParams) - selfOut    // real out-params (excluding self)
	effArgs := len(inst.Args) - selfOut // inst.Args[0] is the receiver
	if !cf.Variadic && nOut > 0 && effArgs == len(inParams)+nOut {
		effArgs -= nOut
	}
	variadicLast := false
	if nIn := len(inParams); nIn >= 1 && effArgs > nIn {
		lastP := inParams[nIn-1]
		if pv := c.mod.Value(lastP); pv != nil {
			if pt := c.mod.Type(pv.Type); pt != nil && pt.Kind == KindSlice {
				variadicLast = true
			}
		}
	}
	// For a method, pass the receiver's slot address as the self out-param.
	if selfOut > 0 && len(inst.Args) > 0 {
		selfP := outParams[0]
		selfLT, _ := c.ptype(selfP)
		if selfLT == "" || selfLT == "void" {
			selfLT = "i64"
		}
		recvT, _ := c.ptype(inst.Args[0])
		// Lvalue projection: `j.pool.parse(s, 0)` — the receiver was READ OUT
		// of a struct field (or a container element), so its alloca holds a
		// COPY and every mutation the callee makes to `self` would be lost
		// (this is why json.parse / json.set-str silently did nothing). Pass
		// the address of the REAL field instead so `self` aliases it.
		rs := ""
		if p, _, projected := c.lvalueAddrOf(inst.Args[0], inst); projected && p != "" && os.Getenv("NOLANG_LV_RECV") == "" {
			rs = p
		} else if s, ok := c.valSlot[inst.Args[0]]; ok && s != "" {
			rs = s
		}
		// Only a genuine VIEW takes this path: the check is deliberately
		// narrow (exact `T*` receiver against a `T` self) so no existing
		// receiver shape can fall into it by accident.
		if recvT == selfLT+"*" && c.isViewValue(inst.Args[0]) {
			// VIEW receiver (`&T`): the value IS a `T*`, so its slot is a
			// `T**`. Passing the slot address would hand the callee a pointer
			// TO THE VIEW rather than to the borrowed value (a method called
			// through a view then read garbage). Load the stored pointer and
			// pass that — it is exactly the `%T*` the callee's `self` expects.
			if _, lv := c.loadVal(inst.Args[0]); lv != "" {
				callArgs = append(callArgs, selfLT+"* "+lv)
			}
		} else if rs != "" {
			// A fixed stack array ([N x T]) passed as the self out-param of a
			// %vec (slice) method (e.g. `arr.to-str()` where arr is [3]i64 and
			// the callee is []t.to-str) must NOT be passed raw: the callee
			// would reinterpret the array's element bytes as a
			// %vec{len,cap,data} and dereference a tiny integer as a pointer
			// -> SIGSEGV. Build a borrow slice view (len=N, cap=0,
			// data=&arr[0]) so the callee indexes correctly. This mirrors the
			// same coercion already done for ordinary in-param arguments
			// (see the plt=="%vec" && HasPrefix(argT,"[") branch below).
			if isOptionType(recvT) && selfLT != "" && !isOptionType(selfLT) {
				// `?T.method()` — an OPTION receiver against a method whose
				// `self` out-param is the INNER type. Passing the option's own
				// slot hands the callee an `%inner*` that actually points at
				// the option header, so its first field read lands on the TAG
				// instead of on the payload: with `?[]i64` out = [10,20,30],
				// `out.len()` returned 0 (the ok tag) rather than 3, because
				// %vec's field 0 is `len` while %option's field 0 is `tag`.
				// Peel to the payload address — optPayloadTypedAddr covers
				// both the inline and the boxed layout, exactly as
				// emitGetField already does for a `?T.field` read.
				callArgs = append(callArgs, selfLT+"* "+c.optPayloadTypedAddr(rs, selfLT, selfLT))
			} else if selfLT == "%vec" && strings.HasPrefix(recvT, "[") {
				callArgs = append(callArgs, c.buildVecViewFromArray(recvT, rs))
			} else {
				callArgs = append(callArgs, selfLT+"* "+rs)
			}
		} else {
			c.loadSeq++
			slot := fmt.Sprintf("%%cself.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, selfLT)
			fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", selfLT, selfLT, slot)
			callArgs = append(callArgs, selfLT+"* "+slot)
		}
	}
	for i, p := range inParams {
		// For a method, inst.Args[0] is the receiver (passed as self out-param
		// above).  Real arguments start at inst.Args[selfOut].
		//
		// argIdx is the ONLY correct index into inst.Args for the i-th input
		// parameter; `i` alone is off by one whenever selfOut > 0. Every branch
		// below that reaches for the argument's own slot must use argIdx —
		// reaching for inst.Args[i] there silently picks up the receiver
		// instead, which is exactly how `tls.conn.append-hs` came to be called
		// as append-hs(self, self): the []byte parameter received the receiver
		// pointer, the callee read it as a %vec header, and the process
		// segfaulted on a null data pointer (tests/tls.no).
		argIdx := i + selfOut
		if variadicLast && i == len(inParams)-1 {
			// Collect every remaining call argument into a borrow %vec view and
			// pass it as the variadic (slice) parameter. The element LLVM type
			// is taken from the first collected argument's loaded type.
			var argLLVMs []string
			elemLLT := "i64"
			for j := i; j < effArgs; j++ {
				at, av := c.loadVal(inst.Args[j+selfOut])
				if j == i && at != "" {
					elemLLT = at
				}
				argLLVMs = append(argLLVMs, av)
			}
			callArgs = append(callArgs, c.buildVecViewFromValues(elemLLT, argLLVMs))
			continue
		}
		plt, owned := c.ptype(p)
		if argIdx >= len(inst.Args) {
			// The HIR sometimes drops a trailing literal argument (e.g.
			// `.emit(RE-OP-ANY, 0, 0)` lowers with the second `0` missing because
			// the parser/semantic pass collapses identical consecutive literals).
			// Legacy codegen tolerates this by treating absent tail arguments as
			// their zero value, so mirror that to keep parity: pad with the
			// parameter's zero initializer (the dropped argument is always a
			// literal 0). This also covers the method-receiver edge cases without
			// killing the build under NOLANG_MIR=3.
			callArgs = append(callArgs, plt+" zeroinitializer")
			continue
		}
		argT, av := c.loadVal(inst.Args[argIdx])
		// Function-pointer argument to a fn-typed parameter. The callee declares
		// such a parameter BY REFERENCE as a `<sig>**` slot (see emitFunc's
		// fn-type param gate). We must therefore pass the *address* of a slot
		// holding the function pointer — not the pointer by value — otherwise the
		// call type-checks against `void(...)*` but the callee expects
		// `void(...)**` (yielding a malformed `void ()* void ()*` argument). Store
		// the loaded function pointer into a fresh `<sig>*` alloca and pass that
		// alloca's address, exactly like the owned-aggregate argument path.
		if pt := c.mod.Type(c.mod.Value(p).Type); pt != nil && pt.Kind == KindFunc {
			fnLT := c.llvmTypeOf(pt) // void (Param*, ...)*
			c.loadSeq++
			slot := fmt.Sprintf("%%fnarg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, fnLT)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", fnLT, av, fnLT, slot)
			callArgs = append(callArgs, fnLT+"* "+slot)
			continue
		}
		// Method receiver special handling is NOT needed here when self is
		// an out-param: the receiver is already passed as the self out-param
		// above.  For extern methods that still have self as a KParam, the
		// receiver is inst.Args[0] (argIdx == 0 when selfOut == 0).
		if cf.IsMethod && i == 0 && selfOut == 0 {
			if rs, ok := c.valSlot[inst.Args[0]]; ok && rs != "" {
				recvLT, recvOwned := c.ptype(inst.Args[0])
				if isOptionType(recvLT) {
					// The method is on the inner type T (resolveCallee strips
					// the leading '?' from the receiver type to form the callee),
					// but the receiver slot holds the whole ?T option. Pass the
					// payload, not the option: GEP into field 1 (the inline
					// payload) to obtain the inner T. Mirrors the legacy backend
					// for `it.method()` inside a match SOME-arm, where the
					// synthetic `it` is bound to the whole ?T option but typed
					// as the inner T. Without this the whole option struct is
					// passed where the callee expects the inner type — reading
					// the option's {tag, vec} as a %vec yields a bogus length
					// and crashes (trace/BPT trap).
					// optPayloadTypedAddr, not a raw GEP to field 1: a payload
					// larger than the slot is boxed, and field 1 then holds the
					// box POINTER rather than the inner value.
					pg := c.optPayloadTypedAddr(rs, plt, plt)
					if owned || byPointerLLVM(plt, owned) || recvOwned {
						callArgs = append(callArgs, plt+"* "+pg)
					} else {
						c.loadSeq++
						pv := fmt.Sprintf("%%optrcvv.%d", c.loadSeq)
						fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", pv, plt, plt, pg)
						callArgs = append(callArgs, plt+" "+pv)
					}
					continue
				}
			}
		}
		if cf.IsMethod && i == 0 && selfOut == 0 && (owned || byPointerLLVM(plt, owned)) {
			// The receiver slot (c.valSlot[receiver]) is the address of the
			// caller's container/aggregate (a pointer to the alloca). Pass it
			// directly — `plt` is the value type and the "*" makes the argument a
			// pointer matching the callee's by-reference receiver param — so the
			// method writes through to the caller's value (self mutations
			// propagate). This is exactly the normal owned-param call form
			// (`%vec* %slot`) except we reuse the existing caller slot instead of
			// copying into a fresh %carg alloca (which would discard self
			// mutations). Covers non-owned aggregate receivers (fixed arrays,
			// non-owned structs) that are now also passed by pointer.
			//
			// EXCEPTION: when the receiver is the result of OpGetField (e.g.
			// `m.rows.push(x)` — receiver is `m.rows`), the temporary alloca slot
			// holds a *copy* of the field value. Passing that slot's pointer makes
			// the callee mutate the copy, and the struct field stays unchanged
			// (observed: `rows len: 0` after `push`). Instead, compute the GEP
			// address of the struct field directly and pass THAT, so mutations
			// propagate back into the struct.
			if defIID, ok := c.defInst[inst.Args[0]]; ok {
				if defInst := c.mod.Inst(defIID); defInst != nil && defInst.Op == OpGetField {
					// The getfield's receiver (the struct value) and field name.
					gfRecv := defInst.Args[0]
					gfFieldName := defInst.Str
					if gfRecvSlot, ok2 := c.valSlot[gfRecv]; ok2 && gfRecvSlot != "" {
						// Resolve the struct type and field index, mirroring
						// emitGetField's lookup but only the GEP part.
						gfRecvRaw := ""
						gfRecvLT := ""
						if fl := c.mod.Func(c.cf); fl != nil {
							if tid, ok3 := fl.LocalTypes[gfRecv]; ok3 {
								if t := c.mod.Type(tid); t != nil {
									gfRecvRaw = t.Raw
									gfRecvLT = c.llvmTypeOf(t)
								}
							}
						}
						if gfRecvLT == "" {
							if v := c.mod.Value(gfRecv); v != nil {
								if t := c.mod.Type(v.Type); t != nil {
									gfRecvRaw = t.Raw
									gfRecvLT = c.llvmTypeOf(t)
								}
							}
						}
						if gfRecvLT == "" {
							gfRecvLT = "%" + sanitize(gfRecvRaw)
						}
						// Strip option wrapper if needed (mirrors emitGetField).
						gfRecvRaw = ty.StripOptionRaw(gfRecvRaw)
						structKey := c.structKeyOf(gfRecvRaw)
						if structKey == "" {
							structKey = gfRecvRaw
						}
						// Try container pseudo-fields first (len/cap/data).
						if idx, ok3 := containerFieldIndex(gfFieldName); ok3 {
							if t := c.mod.Type(c.mod.Value(gfRecv).Type); t != nil &&
								(t.Kind == KindSlice || t.Kind == KindStr) {
								c.loadSeq++
								gep := fmt.Sprintf("%%gfrcv.%d", c.loadSeq)
								fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, gfRecvLT, gfRecvLT, gfRecvSlot, idx)
								callArgs = append(callArgs, plt+"* "+gep)
								continue
							}
						}
						// Regular struct field.
						if idx, ok3 := c.mod.FieldIndex(structKey, gfFieldName); ok3 {
							c.loadSeq++
							gep := fmt.Sprintf("%%gfrcv.%d", c.loadSeq)
							fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, gfRecvLT, gfRecvLT, gfRecvSlot, idx)
							callArgs = append(callArgs, plt+"* "+gep)
							continue
						}
						// Field lookup failed: fall through to the normal path.
					}
				}
			}
			//
			// Exception: a fixed stack array ([N x T]) passed as the receiver of
			// a %vec (slice) method (e.g. `[1,2,3,4].to-str()` → []i64.to-str)
			// must NOT be passed raw: the callee would reinterpret the array's
			// element bytes as a %vec{len,cap,data} and dereference a tiny
			// integer as a pointer -> SIGSEGV. Build a borrow slice view
			// (len=N, cap=0, data=&arr[0]) so the callee indexes correctly.
			if plt == "%vec" && strings.HasPrefix(argT, "[") {
				if rs, ok := c.valSlot[inst.Args[0]]; ok && rs != "" {
					callArgs = append(callArgs, c.buildVecViewFromArray(argT, rs))
					continue
				}
			}
			if rs, ok := c.valSlot[inst.Args[0]]; ok && rs != "" {
				callArgs = append(callArgs, plt+"* "+rs)
				continue
			}
		}
		if owned {
			if plt == "%vec" && strings.HasPrefix(argT, "[") {
				// Fixed array argument passed to a slice (vec) parameter: build a
				// %vec{len=N, cap=0, ptr=&arr[0]} so the callee sees a slice view
				// of the array in place (writes through the slice mutate the
				// array, matching nolang [N]T -> []T coercion). cap is 0 because the
				// backing store is stack memory, not a heap allocation: its drop must
				// NOT free the borrowed buffer (legacy @vec_free skips cap==0). N
				// comes from the array type; the data pointer is the address of
				// element 0.
				arrSlot := c.valSlot[inst.Args[argIdx]]
				var n int64
				if at := c.mod.Value(inst.Args[argIdx]); at != nil {
					if mtt := c.mod.Type(at.Type); mtt != nil && len(mtt.Sizes) > 0 {
						n = mtt.Sizes[0]
					}
				}
				if n == 0 {
					if m, ok := arraySizeOf(argT); ok {
						n = m
					}
				}
				c.loadSeq++
				dataPtr := fmt.Sprintf("%%cav.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", dataPtr, argT, argT, arrSlot)
				c.loadSeq++
				s2 := c.vecFromParts(fmt.Sprintf("%d", n), "0", dataPtr)
				c.loadSeq++
				slot := fmt.Sprintf("%%carg.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = alloca %%vec\n", slot)
				fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", s2, slot)
				callArgs = append(callArgs, "%vec* "+slot)
				continue
			}
			if plt == "%vec" && argT == "%str-long" {
				// string -> []byte view: a %str-long passed to a []byte parameter
				// becomes a %vec{ len, len, data-as-intptr } so the callee reads
				// the string's bytes. len is field 0; data (i8*) is field 2 and
				// must be cast to the %vec's i64 intptr. Mirrors the legacy
				// str->vec coercion in genForwardFunc / call args.
				strLen := c.strLenI64(av)
				strData := c.treg("csv.d")
				fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", strData, av)
				// cap is 0: this is a borrowed view over the string constant's data,
				// not a heap allocation. Its drop must NOT free the constant memory
				// (legacy @vec_free skips cap==0). len is still correct for reads.
				s2 := c.vecFromParts(strLen, "0", strData)
				slot := c.treg("carg")
				fmt.Fprintf(c.sb, "  %s = alloca %%vec\n", slot)
				fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", s2, slot)
				callArgs = append(callArgs, "%vec* "+slot)
				continue
			}
			if plt == "%vec" {
				// Slices are passed BY REFERENCE (pointer to the caller's slot),
				// matching legacy and Nolang's reference semantics for aggregates.
				// This lets a callee mutate the caller's slice in place (e.g.
				// tls.put-u16 writing into a []byte buffer) — the previous
				// copy-by-value stored into a throwaway copy and, for an empty
				// []byte whose data pointer is null, wrote through a null pointer
				// (trace/BPT trap). Only the slice receiver (i==0) was passed by
				// reference before; regular slice arguments were copied, silently
				// discarding self-mutations. %str-long/%option keep the safe
				// copy-by-value path (they are not mutated in place by callees).
				if argSlot := c.valSlot[inst.Args[argIdx]]; argSlot != "" {
					callArgs = append(callArgs, plt+"* "+argSlot)
				} else {
					c.loadSeq++
					slot := fmt.Sprintf("%%carg.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, plt)
					fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", plt, av, plt, slot)
					callArgs = append(callArgs, plt+"* "+slot)
				}
			} else {
				// i64/double -> %str-long auto-coercion: nolang allows
				// passing a scalar where a string parameter is expected
				// (e.g. io.out(x) where x: i64 or x: f64). Legacy silently
				// reinterprets the bits (which passes opt but aborts at
				// runtime); MIR must emit an explicit conversion to produce
				// a valid %str-long. Without this, `store %str-long %lv,
				// %str-long* %carg` has a type mismatch and opt-verify
				// rejects the module (tls-prf-only.no,
				// iout-autoconvert.no, ...).
				if plt == "%str-long" && (argT == "i32" || argT == "i64") && c.rawTypeOfValue(inst.Args[argIdx]) == "char" {
					// char -> str: UTF-8 encode the code point (the char -> str
					// implicit conversion). MUST precede the i64 branch below,
					// which would render the code point as decimal text — the
					// value's SOURCE type is the only thing that distinguishes
					// the two. char is i32, so widen (zext) to the i64 that
					// @str_from_cp's IR ABI expects.
					av = c.zextCharToI64(av, argT)
					c.loadSeq++
					conv := fmt.Sprintf("%%cp.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_cp(i64 %s)\n", conv, av)
					av = conv
					argT = "%str-long"
				} else if plt == "%str-long" && argT == "i64" {
					c.loadSeq++
					conv := fmt.Sprintf("%%ic.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_i64(i64 %s)\n", conv, av)
					av = conv
					argT = "%str-long"
				} else if plt == "%str-long" && argT == "i8" {
					// char/byte -> str: render as a single-character string
					c.loadSeq++
					conv := fmt.Sprintf("%%cc.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_char(i8 %s)\n", conv, av)
					av = conv
					argT = "%str-long"
				} else if plt == "%str-long" && argT == "double" {
					c.loadSeq++
					conv := fmt.Sprintf("%%dc.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_double(double %s)\n", conv, av)
					av = conv
					argT = "%str-long"
				} else if plt == "%str-long" && argT == "i1" {
					// bool -> str: "true" or "false"
					c.decl("@.mir.true = private constant [4 x i8] c\"true\"")
					c.decl("@.mir.false = private constant [5 x i8] c\"false\"")
					c.loadSeq++
					treg := fmt.Sprintf("%%bt.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_const(ptr getelementptr inbounds ([4 x i8], ptr @.mir.true, i64 0, i64 0), i64 4)\n", treg)
					c.loadSeq++
					freg := fmt.Sprintf("%%bf.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = call %%str-long @str_from_const(ptr getelementptr inbounds ([5 x i8], ptr @.mir.false, i64 0, i64 0), i64 5)\n", freg)
					c.loadSeq++
					conv := fmt.Sprintf("%%bc.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = select i1 %s, %%str-long %s, %%str-long %s\n", conv, av, treg, freg)
					av = conv
					argT = "%str-long"
				} else if plt == "%str-long" && argT == "%txt" {
					// txt -> str argument coercion, the mirror of the %txt branch
					// further down. `show(t)` with `show = (s str)` used to fall
					// through to `store %str-long %txt_value, %str-long* %carg`,
					// which opt-verify rejects. @str_from_const mallocs an
					// independent buffer, so the callee's str owns its own heap and
					// the caller's txt keeps its inline storage.
					av = c.strValueFromTxtValue(av)
					argT = "%str-long"
				}
				c.loadSeq++
				slot := fmt.Sprintf("%%carg.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, plt)
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", plt, av, plt, slot)
				callArgs = append(callArgs, plt+"* "+slot)
			}
		} else if plt == "%txt" && argT == "%str-long" {
			// str -> txt argument coercion.
			//
			// `txt` is a BOUNDED INLINE string: %txt = { [255 x i8] buf, i8 len }.
			// It is NOT layout-compatible with %str-long
			// ({ u32 len, u32 cap, i8* data }), and this backend had no
			// conversion for it, so the caller handed its %str-long slot
			// straight to a `%txt*` parameter (the byPointerLLVM branch below).
			// The callee then read a 255-byte buffer out of a 16-byte object:
			// `txt.replace-n` saw a garbage separator length and returned an
			// empty string. Repro:
			//   t txt = 'a-b-c'
			//   print(t.replace-n('-', '+', 2))   ; was "" instead of "a+b+c"
			//
			// Build a fresh %txt: memcpy at most 255 bytes of the string's data
			// into the inline buffer, then store the (clamped) length as i8.
			c.loadSeq++
			sl := c.strLenI64(av)
			c.loadSeq++
			gt := fmt.Sprintf("%%atxg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = icmp ugt i64 %s, 255\n", gt, sl)
			c.loadSeq++
			cl := fmt.Sprintf("%%atxc.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 255, i64 %s\n", cl, gt, sl)
			c.loadSeq++
			dp := fmt.Sprintf("%%atxd.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", dp, av)
			c.loadSeq++
			slot := fmt.Sprintf("%%carg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca %%txt\n", slot)
			c.loadSeq++
			dx := fmt.Sprintf("%%atxb.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dx, slot)
			fmt.Fprintf(c.sb, "  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dx, dp, cl)
			c.loadSeq++
			l8 := fmt.Sprintf("%%atx8.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", l8, cl)
			c.loadSeq++
			lx := fmt.Sprintf("%%atxn.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lx, slot)
			fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", l8, lx)
			callArgs = append(callArgs, "%txt* "+slot)
		} else if byPointerLLVM(plt, owned) {
			// Refuse an aggregate actual whose layout differs from the
			// parameter's. This branch passes the ARGUMENT'S slot address as a
			// `plt*` — with opaque pointers LLVM accepts the type pun, so the
			// callee reads the parameter's layout out of an object of a
			// different size. Repro (a std method call, so the checker never
			// validates it — see the method-argument gap):
			//   t txt = 'hello'
			//   b = t.eq([1, 2, 3])
			// emitted `call void @txt_eq(%txt* %v1.s, %txt* %v2.s, i1* %cres)`
			// where %v2.s is `alloca [3 x i64]` (24 B): the callee read 256 B
			// out of it (the `%txt` len byte at offset 255 happened to be 0, so
			// it returned a stable-but-wrong `false` — a silent stack OOB read).
			//
			// `%vec` and `%str-long` are deliberately EXCLUDED on both sides:
			// they used to be layout-identical 24-byte triples and the exclusion
			// is kept for type-based reasons (e.g. a `[]byte` parameter receiving a `str`, and a
			// fixed array argument reaching a slice parameter).
			//
			// The exclusion is only safe BETWEEN the two triples, though. A
			// slice literal used to lower to a stack `[N x elem]` and now
			// lowers to a real `%vec` (see lowerArrayElems), so the `argT !=
			// "%vec"` escape hatch started swallowing `take-txt([1, 2, 3])`:
			// a 24-byte %vec reaching a 256-byte %txt parameter, which read
			// 232 bytes past the end of the argument. Same-family puns stay
			// allowed; a triple reaching any OTHER aggregate is rejected.
			if argT != plt && isAggregateLLVM(argT) && isAggregateLLVM(plt) &&
				plt != "%vec" && plt != "%str-long" &&
				argT != "%vec" && argT != "%str-long" {
				c.diag(nil, codegenTraceID, "func %s: argument %d of '%s': parameter '%s' expects '%s' but the argument is '%s' — different aggregate layouts cannot be passed by pointer",
					c.fname[c.cf], i+1, calleeName, c.rawTypeOfValue(p), plt, argT)
				continue
			}
			if argT != plt && isAggregateLLVM(plt) && (argT == "%vec" || argT == "%str-long") &&
				plt != "%vec" && plt != "%str-long" && !strings.HasPrefix(plt, "[") {
				c.diag(nil, codegenTraceID, "func %s: argument %d of '%s': parameter '%s' expects '%s' but the argument is '%s' — different aggregate layouts cannot be passed by pointer",
					c.fname[c.cf], i+1, calleeName, c.rawTypeOfValue(p), plt, argT)
				continue
			}
			// A %vec argument reaching a FIXED-ARRAY parameter. A slice literal
			// used to lower to a stack `[N x elem]`, so handing its slot address
			// to a `[5 x i64]` parameter let the callee read the elements
			// straight out of it; now that it lowers to a real `%vec` the slot
			// holds the {len, cap, data} TRIPLE and the callee would read len
			// and cap as if they were elements — `get-at(a, 1)` on
			// `a = [10,20,30,40,50]` returned the cap field, so
			// tests/index-heavy.no printed 5/-5/-5/-5 instead of 20/40/60/60.
			// Marshal to the vec's DATA pointer instead: the buffer holds
			// exactly the elements the parameter's shape describes.
			if argT == "%vec" && plt != argT && strings.HasPrefix(plt, "[") && strings.HasSuffix(plt, "]") {
				if dp := c.dataPtrOf(inst.Args[argIdx]); dp != "" {
					bc := c.treg("vab")
					fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", bc, dp, plt)
					callArgs = append(callArgs, plt+"* "+bc)
					continue
				}
			}
			// Non-owned aggregate parameter (fixed array / non-owned struct):
			// pass the address of the argument's local slot so the callee's
			// by-pointer param is satisfied. The argument is copied by value
			// (call-by-value semantics), matching the prologue's load-into-slot.
			argSlot := c.valSlot[inst.Args[argIdx]]
			if argSlot == "" {
				// The argument has no alloca slot of its own (e.g. a struct /
				// fixed-array literal passed directly at the call site, or a
				// module-global aggregate). Materialize it into a fresh stack
				// slot and pass that address — mirroring the owned-aggregate
				// branch just above. Without this, valid programs that pass an
				// aggregate literal to a function hit "aggregate arg has no
				// slot" and silently fall back to the legacy backend.
				c.loadSeq++
				slot := fmt.Sprintf("%%carg.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, plt)
				fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", plt, av, plt, slot)
				callArgs = append(callArgs, plt+"* "+slot)
			} else {
				callArgs = append(callArgs, plt+"* "+argSlot)
			}
		} else {
			// Coerce the actual argument to the callee's parameter type. nolang
			// ints are i64 by default but byte/i8 values may be passed to an i64
			// parameter (e.g. byte.to-str calling u64-to-str); without the sext
			// LLVM rejects `i64 %reg` where %reg is defined as i8.
			//
			// Refuse an AGGREGATE actual where a SCALAR parameter is expected.
			// coerceInt knows only integer/float conversions and returns the value
			// UNCHANGED for anything else, so this branch used to emit
			// `store i32 %str-long_val, i32* %carg` and LLVM rejected the whole
			// module in opt-verify:
			//   call void @str_replace_char(%str-long* %v0.s, i32 %lv1, ...)
			//   opt: '%lv1' defined with type '%str-long' but expected 'i32'
			// The user-visible symptom was bad: `no vet` reported 0 errors — std
			// method signatures used to carry only RETURN types (the old
			// embeddedStdFuncSigs was map[string][]string), so method arguments
			// were never type-checked. They now live as one merged table of
			// checker.StdSigEntry{Params, Results} (embeddedStdFuncSigs /
			// embeddedStdMethodSigs), and the guard below reads the Params half —
			// and only `no run` failed, with an internal opt-verify dump pointing
			// at a temp .ll file. Repro:
			//   s str = 'hello'
			//   r str = s.replace-char('-', '*')   ; '-' is a STR, not a char
			// (the correct spelling uses char literals: "-", "*").
			// Failing here converts that into a located compiler diagnostic.
			if isScalarLLVM(plt) && argT != plt &&
				(strings.HasPrefix(argT, "%") || strings.HasPrefix(argT, "[") || strings.HasPrefix(argT, "{")) {
				c.diag(nil, codegenTraceID, "func %s: argument %d of '%s': parameter '%s' expects a scalar (LLVM %s) but the argument has aggregate type '%s' (LLVM %s) — an aggregate cannot be passed where a scalar is expected",
					c.fname[c.cf], i+1, calleeName, c.rawTypeOfValue(p), plt, c.rawTypeOfValue(inst.Args[argIdx]), argT)
				continue
			}
			av = c.coerceIntSigned(inst.Args[argIdx], av, argT, plt)
			callArgs = append(callArgs, plt+" "+av)
		}
	}
	var resSlots []string
	borrowed := make([]bool, len(outParams))
	for idx, p := range outParams {
		if idx == 0 && selfOut > 0 {
			// The first out-param (self) was already passed as the receiver's
			// slot address above; no %cres alloca needed.
			continue
		}
		plt, _ := c.ptype(p)
		resIdx := idx - selfOut
		// Nolang's writable parameter group is a borrow of the caller's
		// storage. For assignment binding (`z = f(...)`) lowering records z's
		// slot in inst.Results and sets BorrowOutSlots. Pass that slot straight
		// to the callee so it reads the old value and writes the caller's
		// variable; no %cres temporary / copy-back.
		if inst.BorrowOutSlots && resIdx >= 0 && resIdx < len(inst.Results) {
			if rv := inst.Results[resIdx]; rv > NoVal {
				if slot := c.valSlot[rv]; slot != "" {
					borrowed[resIdx] = true
					callArgs = append(callArgs, plt+"* "+slot)
					resSlots = append(resSlots, slot)
					continue
				}
			}
		}
		c.loadSeq++
		slot := fmt.Sprintf("%%cres.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, plt)
		// A callee reads its out-pointer on entry (writable-group borrow), so
		// every result slot handed over must be initialized: give ordinary
		// call sites a deterministic nil/zero slot instead of stack garbage.
		c.emitBorrowSafeZero(plt, slot)
		callArgs = append(callArgs, plt+"* "+slot)
		resSlots = append(resSlots, slot)
	}
	fmt.Fprintf(c.sb, "  call void %s(%s)\n", calleeName, strings.Join(callArgs, ", "))
	// Store every result value back into its slot. A multi-value return
	// (x, y = f()) lowers to one call with N out-params; inst.Results holds all
	// N result values, so each resSlot[i] must be loaded and stored into
	// inst.Results[i]'s slot — not just the first (inst.Dst).
	// A call whose result lands in inst.Dst instead of inst.Results — an
	// indirect call through a fn-typed parameter (emitIndirectCall) — has no
	// Results entry, so the loop below breaks on the first iteration and the
	// destination slot is left UNINITIALIZED: the callee writes into %cres but
	// nothing ever copies it back out, so `out = cb()` returned stack garbage.
	// Verified in IR (tests/fn-type-return.no, @apply_ret):
	//     %cres30 = alloca i64
	//     call void %fnptr29(ptr %cres30)   ; cb() writes here ...
	//     %mv31 = load i64, ptr %v2.s       ; ... but %v2.s was never stored
	//     store i64 %mv31, ptr %v0.s
	//     store i64 %lv31, ptr %p1          ; so the out-param gets garbage
	// The three fn-type tests passed only because the garbage happened to match
	// the expected value. The read is undef, so LLVM may exploit it: with an
	// unrelated change perturbing stack layout, InstCombine deleted the entire
	// print path and the tests went silent.
	results := inst.Results
	if len(results) == 0 && inst.Dst > NoVal && len(resSlots) == 1 && c.valSlot[inst.Dst] != "" {
		results = []ValueID{inst.Dst}
	}
	for i, rs := range resSlots {
		if i < len(borrowed) && borrowed[i] {
			// The callee already wrote the caller's slot; copying %cres back
			// would be a second owner write and would also reintroduce the
			// old "callee sees zero/nil" behavior through a temporary.
			continue
		}
		if i >= len(results) {
			break
		}
		rv := results[i]
		if rv <= NoVal {
			continue
		}
		rlt, _ := c.ptype(rv)
		// #83 SROA guard: same as emitMove, use memcpy for large aggregates.
		if c.shouldUseMemcpy(rlt) {
			sz := c.typeSizeOperand(rlt)
			c.emitMemcpy(c.valSlot[rv], rs, sz)
			continue
		}
		fmt.Fprintf(c.sb, "  %%c%d = load %s, %s* %s\n", rv, rlt, rlt, rs)
		fmt.Fprintf(c.sb, "  store %s %%c%d, %s* %s\n", rlt, rv, rlt, c.valSlot[rv])
	}
	return nil
}

// ---------------------------------------------------------------------------
// Async task runtime (OpRun / OpAwait + cooperative scheduler)
// ---------------------------------------------------------------------------
//
// An `-async` call is lowered to OpRun, which builds a heap %task (resume_fn =
// a generated async_wrapper.N, data = an args struct whose field 0 is the
// result pointer, done/cancelled = false) and enqueues it. OpAwait drives the
// task to completion: if not yet done it synchronously calls resume_fn(task);
// then it reads the result from the args struct's field 0. This mirrors the
// legacy build/llvm model; for flat (top-level) await trees — the only shape
// tests/async.no uses — the synchronous drive yields byte-identical
// output to the legacy event loop without ever entering nolang_async_run.

// mallocBytesFor returns a heap size (bytes) large enough to hold an LLVM value
// of type lt. Scalars get their natural width; aggregates get their header size.
// This is used only to size the per-arg and per-result buffers the wrapper
// reads through, so the value is copied in/out intact.
func (c *codegen) mallocBytesFor(lt string) int64 {
	switch lt {
	case "i64", "double":
		return 8
	case "i1", "i8":
		return 1
	case "%str-long", "%vec":
		return 16
	}
	if lay := c.optLayoutOfLLVM(lt); lay != nil {
		return lay.Size
	}
	if strings.HasPrefix(lt, "%") {
		// named user struct: approximate with its emitted layout size.
		if sz := c.structLLVMSize(lt); sz > 0 {
			return sz
		}
		return 24
	}
	if strings.HasPrefix(lt, "[") {
		// fixed array: best-effort element size * length.
		if n, elem := parseArrayType(lt); n > 0 {
			return n * c.mallocBytesFor(elem)
		}
		return 8
	}
	return 8
}

// structLLVMSize returns the byte size of a named struct type %name from the
// emitted struct layout (StructFields). Returns 0 when unknown. The StructFields
// key is the raw type; the sanitized %name is reconstructed back to raw by
// turning underscores into dots.
func (c *codegen) structLLVMSize(name string) int64 {
	raw := strings.TrimPrefix(name, "%")
	raw = strings.ReplaceAll(raw, "_", ".")
	if fields, ok := c.mod.StructFields[raw]; ok {
		var sz int64
		for _, fld := range fields {
			// A pointer field occupies one pointer, NOT the pointee's size.
			if c.fieldIsPointer(fld) {
				sz += 8
				continue
			}
			if tid := c.mod.internType(fld.TypeRaw); tid != NoType {
				if ty := c.mod.Type(tid); ty != nil {
					sz += c.mallocBytesFor(c.llvmTypeOf(ty))
					continue
				}
			}
			sz += 8
		}
		return sz
	}
	return 0
}

// parseArrayType parses a fixed-array LLVM type "[N x elem]" into (N, elem).
func parseArrayType(lt string) (int64, string) {
	if !strings.HasPrefix(lt, "[") {
		return 0, ""
	}
	// [N x elem]
	inner := lt[1 : len(lt)-1]
	sp := strings.Index(inner, " x ")
	if sp < 0 {
		return 0, ""
	}
	var n int64
	if _, err := fmt.Sscanf(inner[:sp], "%d", &n); err != nil {
		return 0, ""
	}
	return n, inner[sp+3:]
}

// emitAsyncScheduler emits the cooperative-scheduler globals and functions
// (nolang_async_enqueue / _yield / _wait / _done / _run) into the module tail.
// These are ported verbatim from the legacy build/llvm emitter (decl.go); the
// %task type they reference is declared in the prelude.
// maxTaskDepth is the logical nesting limit for spawned tasks. A coroutine's
// frame is a heap block, so recursion cannot overflow a native stack; what it
// can do is build an unbounded chain of live tasks (each holding a frame, an
// args buffer and a result buffer). The limit turns that into a diagnostic.
const maxTaskDepth = 1024

const depthMsg = "nolang: coroutine nesting limit exceeded (recursive spawn?)"

// nolangHdrMagic is written into the %nolang_hdr `flags` field of every block
// that @nolang_rc_alloc hands out, and checked by @nolang_free.
//
// P4 (NOLANG-OWNERSHIP-MODEL.md §3.4, the "full" header ABI) routes EVERY
// compiler-owned heap buffer through the RC allocator, not just the %task. That
// widens @free's reach enormously (≈90 sites across codegen.go, builtin_call.go,
// forward_call.go), so @nolang_free verifies the tag before touching the header:
//
//	tag == MAGIC  -> our block: decrement rc, free base at zero
//	tag != MAGIC  -> NOT ours (a raw libc pointer reaching this by mistake):
//	                 fall back to a plain @free(p)
//
// The fallback turns a whole class of ABI-mismatch bug (freeing base+16 of a
// non-header block, or decrementing a malloc chunk header) from silent heap
// corruption into, at worst, a leak. It reads p-8, which for a malloc'd pointer
// is the allocator's own chunk metadata and therefore mapped — no fault.
//
// The value spells "nolang" followed by a version byte pair, chosen so it is
// not a plausible rc/size/flag value.
const nolangHdrMagic int64 = 0x6E6F6C616E670001 // "nolang\0\1"

// The production header is two words ({ rc, flags }); DEBUG_RC widens it to
// carry an allocation caller chain and two release caller chains. Two frames
// per chain are enough to answer "who allocated / who released first / who
// released twice" without turning every heap allocation into a 100-byte
// object. The debug ABI deliberately never returns a block to malloc after its
// final release: keeping the header mapped is what makes a later release a
// REPORTED double free instead of a heap-layout-dependent crash.
const (
	nolangDebugRCEnv      = "NOLANG_DEBUG_RC"
	nolangHdrBytes        = int64(16)
	nolangDebugHdrStack   = 2
	nolangDebugHdrWords   = 2 + 3*nolangDebugHdrStack
	nolangDebugHdrBytes   = int64(nolangDebugHdrWords * 8)
	nolangDebugAllocField = 2
	nolangDebugRel1Field  = nolangDebugAllocField + nolangDebugHdrStack
	nolangDebugRel2Field  = nolangDebugRel1Field + nolangDebugHdrStack
)

func nolangDebugRCEnabled() bool {
	return os.Getenv(nolangDebugRCEnv) != ""
}

func nolangHeaderBytes() int64 {
	if nolangDebugRCEnabled() {
		return nolangDebugHdrBytes
	}
	return nolangHdrBytes
}

func nolangHeaderType() string {
	if !nolangDebugRCEnabled() {
		return "%nolang_hdr = type { i64, i64 }"
	}
	fields := make([]string, nolangDebugHdrWords)
	for i := range fields {
		fields[i] = "i64"
	}
	return "%nolang_hdr = type { " + strings.Join(fields, ", ") + " } ; rc, flags, alloc[2], rel1[2], rel2[2]"
}

func emitDebugStackStore(b *strings.Builder, stack, hdr, tag string, field int) {
	for i := 0; i < nolangDebugHdrStack; i++ {
		fmt.Fprintf(b, "\t%%sv%s%d = getelementptr inbounds [%d x i64], [%d x i64]* %s, i64 0, i64 %d\n",
			tag, i, nolangDebugHdrStack, nolangDebugHdrStack, stack, i)
		fmt.Fprintf(b, "\t%%svv%s%d = load i64, i64* %%sv%s%d\n", tag, i, tag, i)
		fmt.Fprintf(b, "\t%%sf%s%d = getelementptr inbounds %%nolang_hdr, %%nolang_hdr* %s, i32 0, i32 %d\n",
			tag, i, hdr, field+i)
		fmt.Fprintf(b, "\tstore i64 %%svv%s%d, i64* %%sf%s%d\n", tag, i, tag, i)
	}
}

func emitDoubleFreeReport(b *strings.Builder, data, base string, symbolize bool) {
	b.WriteString("\t%dfp = ptrtoint ptr " + data + " to i64\n")
	b.WriteString("\t%dfh = bitcast ptr " + base + " to %nolang_hdr*\n")
	for i, field := range []int{
		nolangDebugAllocField,
		nolangDebugAllocField + 1,
		nolangDebugRel1Field,
		nolangDebugRel1Field + 1,
		nolangDebugRel2Field,
		nolangDebugRel2Field + 1,
	} {
		fmt.Fprintf(b, "\t%%dfg%d = getelementptr inbounds %%nolang_hdr, %%nolang_hdr* %%dfh, i32 0, i32 %d\n", i, field)
		fmt.Fprintf(b, "\t%%dfv%d = load i64, i64* %%dfg%d\n", i, i)
	}
	b.WriteString("\tcall void @nolang_debug_double_free(i64 %dfp" +
		", i64 %dfv0, i64 %dfv1, i64 %dfv2, i64 %dfv3, i64 %dfv4, i64 %dfv5)\n")
	if symbolize {
		for i, field := range []int{nolangDebugAllocField, nolangDebugRel1Field, nolangDebugRel2Field} {
			fmt.Fprintf(b, "\t%%dfs%d = getelementptr inbounds %%nolang_hdr, %%nolang_hdr* %%dfh, i32 0, i32 %d\n", i, field)
			fmt.Fprintf(b, "\t%%dfsp%d = bitcast i64* %%dfs%d to ptr\n", i, i)
			fmt.Fprintf(b, "\tcall void @backtrace_symbols_fd(ptr %%dfsp%d, i32 %d, i32 2)\n", i, nolangDebugHdrStack)
		}
	}
}

func (c *codegen) emitDebugRCRuntime(b *strings.Builder) {
	debugMsg := func(name, text string) int {
		fmt.Fprintf(b, "@%s = private unnamed_addr constant [%d x i8] c\"%s\\00\"\n",
			name, len(text)+1, text)
		return len(text)
	}
	b.WriteString("declare i8* @llvm.returnaddress(i32)\n")
	b.WriteString("declare i32 @backtrace(ptr, i32)\n")
	b.WriteString("declare void @backtrace_symbols_fd(ptr, i32, i32)\n")
	b.WriteString("@nolang_debug_hexdigits = private unnamed_addr constant [16 x i8] c\"0123456789abcdef\"\n")
	b.WriteString("@nolang_df_nl = private unnamed_addr constant [2 x i8] c\"\\0A\\00\"\n")
	headLen := debugMsg("nolang_df_head", "nolang: double free detected at data=0x")
	alloc0Len := debugMsg("nolang_df_alloc0", "  alloc caller 0: 0x")
	alloc1Len := debugMsg("nolang_df_alloc1", "  alloc caller 1: 0x")
	rel10Len := debugMsg("nolang_df_rel10", "  release #1 caller 0: 0x")
	rel11Len := debugMsg("nolang_df_rel11", "  release #1 caller 1: 0x")
	rel20Len := debugMsg("nolang_df_rel20", "  release #2 caller 0: 0x")
	rel21Len := debugMsg("nolang_df_rel21", "  release #2 caller 1: 0x")

	b.WriteString("define void @nolang_debug_msg(i8* %s, i64 %n) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%w = call i64 @nolang_write(i32 2, i8* %s, i64 %n)\n")
	b.WriteString("\tret void\n}\n")

	b.WriteString("define void @nolang_debug_hex(i64 %v) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%buf = alloca [16 x i8]\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("loop:\n")
	b.WriteString("\t%i = phi i64 [ 0, %entry ], [ %next, %body ]\n")
	b.WriteString("\t%done = icmp eq i64 %i, 16\n")
	b.WriteString("\tbr i1 %done, label %emit, label %body\n")
	b.WriteString("body:\n")
	b.WriteString("\t%sh = mul i64 %i, 4\n")
	b.WriteString("\t%rev = sub i64 60, %sh\n")
	b.WriteString("\t%nib = lshr i64 %v, %rev\n")
	b.WriteString("\t%m = and i64 %nib, 15\n")
	b.WriteString("\t%dp = getelementptr inbounds [16 x i8], [16 x i8]* @nolang_debug_hexdigits, i64 0, i64 %m\n")
	b.WriteString("\t%d = load i8, i8* %dp\n")
	b.WriteString("\t%bp = getelementptr inbounds [16 x i8], [16 x i8]* %buf, i64 0, i64 %i\n")
	b.WriteString("\tstore i8 %d, i8* %bp\n")
	b.WriteString("\t%next = add i64 %i, 1\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("emit:\n")
	b.WriteString("\t%out = getelementptr inbounds [16 x i8], [16 x i8]* %buf, i64 0, i64 0\n")
	b.WriteString("\tcall void @nolang_debug_msg(i8* %out, i64 16)\n")
	b.WriteString("\tret void\n}\n")

	b.WriteString("define void @nolang_debug_stack(i64* %dst) {\n")
	b.WriteString("entry:\n")
	captureCount := nolangDebugHdrStack + 6 // frame 0 is this helper; a few extra frames help unwinding
	b.WriteString(fmt.Sprintf("\t%%buf = alloca [%d x ptr]\n", captureCount))
	b.WriteString(fmt.Sprintf("\tstore [%d x ptr] zeroinitializer, [%d x ptr]* %%buf\n", captureCount, captureCount))
	b.WriteString("\t%n = call i32 @backtrace(ptr %buf, i32 " + strconv.Itoa(captureCount) + ")\n")
	for i := 0; i < nolangDebugHdrStack; i++ {
		fmt.Fprintf(b, "\t%%r%d = getelementptr inbounds [%d x ptr], [%d x ptr]* %%buf, i64 0, i64 %d\n", i, captureCount, captureCount, i+1)
		fmt.Fprintf(b, "\t%%rv%d = load ptr, ptr %%r%d\n", i, i)
		fmt.Fprintf(b, "\t%%v%d = ptrtoint ptr %%rv%d to i64\n", i, i)
		fmt.Fprintf(b, "\t%%p%d = getelementptr inbounds i64, i64* %%dst, i64 %d\n", i, i)
		fmt.Fprintf(b, "\tstore i64 %%v%d, i64* %%p%d\n", i, i)
	}
	b.WriteString("\tret void\n}\n")

	b.WriteString("define void @nolang_debug_double_free(i64 %data, i64 %a0, i64 %a1, i64 %r10, i64 %r11, i64 %r20, i64 %r21) {\n")
	b.WriteString("entry:\n")
	report := func(name, val string, n int) {
		fmt.Fprintf(b, "\t%%%sm = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0\n",
			name, n+1, n+1, name)
		fmt.Fprintf(b, "\tcall void @nolang_debug_msg(i8* %%%sm, i64 %d)\n", name, n)
		fmt.Fprintf(b, "\tcall void @nolang_debug_hex(i64 %s)\n", val)
		fmt.Fprintf(b, "\t%%nlm%s = getelementptr inbounds [2 x i8], [2 x i8]* @nolang_df_nl, i64 0, i64 0\n", name)
		fmt.Fprintf(b, "\tcall void @nolang_debug_msg(i8* %%nlm%s, i64 1)\n", name)
	}
	report("nolang_df_head", "%data", headLen)
	report("nolang_df_alloc0", "%a0", alloc0Len)
	report("nolang_df_alloc1", "%a1", alloc1Len)
	report("nolang_df_rel10", "%r10", rel10Len)
	report("nolang_df_rel11", "%r11", rel11Len)
	report("nolang_df_rel20", "%r20", rel20Len)
	report("nolang_df_rel21", "%r21", rel21Len)
	b.WriteString("\tret void\n}\n")
}

// scanJoinSetUse reports whether any function in the module calls one of the
// compiler-internal join-set builtins. The `awy` desugarer inserts these calls
// only for a `co` in a control-flow arm (loop / if / match / chan-iter); a
// program with no such spawn has no reason to carry the join runtime. The scan
// is over MIR OpCall instructions, before LLVM emission, so it sees the full
// module regardless of function emission order.
func (m *Module) scanJoinSetUse() bool {
	for i := range m.Funcs {
		for _, bid := range m.Funcs[i].Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil || inst.Op != OpCall {
					continue
				}
				switch inst.Sym {
				case "__join-enter", "__join-push", "__join-leave", "__thread-join-push":
					return true
				}
			}
		}
	}
	return false
}

// scanThreadUse reports whether any function in the module contains OpThreadRun
// or OpThreadJoin. It runs before emitAsyncScheduler so the whole runtime can
// switch to its thread-safe variant (TLS globals, atomic RC, locked queues and
// channels). Programs without `th` emit byte-identical IR to before.
func (m *Module) scanThreadUse() bool {
	for i := range m.Funcs {
		// A non-signal-safe C callback may be invoked from an arbitrary C
		// thread, so the runtime must be thread-safe even without `th`:
		// atomic RC and TLS scheduler state.
		if m.Funcs[i].IsExtern {
			for _, p := range m.Funcs[i].Params {
				if pv := m.Value(p); pv != nil {
					if pt := m.Type(pv.Type); pt != nil && pt.Kind == KindCFunc {
						if _, signalSafe, ok := cFuncSigOf(pt.Raw); ok && !signalSafe {
							return true
						}
					}
				}
			}
		}
		for _, bid := range m.Funcs[i].Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst != nil && (inst.Op == OpThreadRun || inst.Op == OpThreadJoin) {
					return true
				}
			}
		}
	}
	return false
}

func (m *Module) scanChanSelectUse() bool {
	for i := range m.Funcs {
		for _, bid := range m.Funcs[i].Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				if inst := m.Inst(iid); inst != nil && inst.Op == OpChanSelectRecv {
					return true
				}
			}
		}
	}
	return false
}

func (m *Module) scanChanAsyncSendUse() bool {
	for i := range m.Funcs {
		for _, bid := range m.Funcs[i].Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				if inst := m.Inst(iid); inst != nil && inst.Op == OpCall && inst.Sym == "chan-send" {
					return true
				}
			}
		}
	}
	return false
}

func (c *codegen) emitAsyncScheduler() {
	if c.needsActiveThreads {
		c.decl("declare i32 @sched_yield()")
	}
	var b strings.Builder
	debugRC := nolangDebugRCEnabled()
	captureStack := debugRC && os.Getenv("NOLANG_DEBUG_RC_STACK") != "0"
	if debugRC {
		c.emitDebugRCRuntime(&b)
	}
	// READY QUEUE: heap-allocated and GROWABLE, not a fixed 256-slot ring.
	//
	// It used to be `@nolang_ready_q = global [256 x i8*]` with head/tail
	// wrapping mod 256 and NO overflow check, so the 257th outstanding enqueue
	// silently overwrote the slot at head and the queue stopped being a queue.
	// Every `run` enqueues its task and `async-yield()` re-enqueues the running
	// one, so any program with more than 256 outstanding enqueues corrupted the
	// queue silently. (Measured: a 300-spawn program ran with rc=0 and correct
	// output — because the MIR backend never calls @nolang_async_run, so
	// nothing ever drained it. The corruption was latent, not absent.)
	//
	// Capacity now doubles on demand. @nolang_ready_grow compacts the live
	// window [head, tail) down to index 0 while doubling, so the ring can never
	// lap itself and no entry is ever overwritten.
	// With `th`, every OS thread owns its own ready queue. The four globals are
	// TLS so a `co` nested in a `th` stays on that thread's scheduler; a wake-up
	// from another OS thread reads the waiter's owner_sched (%task field 13) and
	// enqueues onto the WAITER's queue, never the waker's.
	tls := ""
	if c.usesThreads {
		tls = "thread_local "
	}
	b.WriteString("@nolang_ready_q = " + tls + "global i8** null\n")
	b.WriteString("@nolang_ready_cap = " + tls + "global i32 0\n")
	b.WriteString("@nolang_ready_head = " + tls + "global i32 0\n")
	b.WriteString("@nolang_ready_tail = " + tls + "global i32 0\n")
	if c.needsActiveThreads {
		b.WriteString("@nolang_active_threads = global i64 0\n")
	}
	if c.usesThreads {
		b.WriteString("@nolang_sched_lock = global i32 0\n")
		b.WriteString("@nolang_in_th_thread = thread_local global i1 false\n")
		// %sched holds the addresses of THIS thread's TLS queue globals. A task
		// stores its spawner's %sched* in field 13, so any thread waking it can
		// push onto the waiter's own queue without stealing the waker's thread.
		b.WriteString("@nolang_sched_tls = thread_local global %sched zeroinitializer\n")
		b.WriteString("@nolang_sched_ready = thread_local global i1 false\n")
	}
	// With `th`, each OS thread has its own current task and deadline. fork()
	// inherits the calling thread's TLS, so pr's child deadline semantics are
	// unchanged.
	b.WriteString("@nolang_current_task = " + tls + "global i8* null\n")
	// Process-level deadline for `pr` / `th` tasks. fork() gives each child a
	// private copy, so __set-current-timeout in a child is invisible to its
	// parent and siblings. cancelled() reads it even when current_task is null,
	// which is the normal state inside a forked pr child or a `th` thread.
	b.WriteString("@nolang_process_deadline_ms = " + tls + "global i64 0\n")
	// join-set runtime (compiler-internal, used by the `awy` group pass for
	// `co` spawns in control-flow arms). A fixed stack of frames; each frame is
	// a fixed array of task handles. sp is the current depth; nsp[i] is how many
	// handles frame i holds. Overflow aborts rather than corrupting memory —
	// the same discipline as the %task depth guard.
	//
	// Gated on scanJoinSetUse: a program with no control-flow-arm `co` calls
	// none of the join functions, so the 128 KiB @nolang_join_h table and its
	// siblings are pure dead BSS. Both the declarations here and the 5 defines
	// below are emitted together (or not at all).
	var joinMsg string
	if c.usesJoinSet {
		b.WriteString("@nolang_join_sp = " + tls + "global i32 0\n")
		b.WriteString(fmt.Sprintf("@nolang_join_n = "+tls+"global [%d x i32] zeroinitializer\n", joinMaxFrames))
		b.WriteString(fmt.Sprintf("@nolang_join_h = "+tls+"global [%d x [%d x i64]] zeroinitializer\n", joinMaxFrames, joinMaxHandles))
		joinMsg = "join-set overflow: too many nested groups or spawns"
		b.WriteString(fmt.Sprintf("@nolang_join_msg = private unnamed_addr constant [%d x i8] c\"%s\\0A\\00\"\n", len(joinMsg)+2, joinMsg))
	}
	// (No separate waiter table: the waiter lives in %task field 4 — see
	// @nolang_async_wait / @nolang_async_done below.)
	if c.usesThreads {
		c.emitThreadedSchedulerQueues(&b)
	} else {
		// nolang_ready_grow(): double the capacity, compacting [head, tail) to 0.
		// With cap == 0 (first use) it allocates the initial capacity and the
		// compaction loop copies nothing (head == tail == 0).
		b.WriteString("define void @nolang_ready_grow() {\n")
		b.WriteString("entry:\n")
		b.WriteString("\t%cap = load i32, i32* @nolang_ready_cap\n")
		b.WriteString("\t%is0 = icmp eq i32 %cap, 0\n")
		b.WriteString("\t%dbl = mul i32 %cap, 2\n")
		b.WriteString("\t%newcap = select i1 %is0, i32 256, i32 %dbl\n")
		b.WriteString("\t%nc64 = zext i32 %newcap to i64\n")
		b.WriteString("\t%nbytes = mul i64 %nc64, 8\n")
		b.WriteString("\t%newraw = call i8* @nolang_rc_alloc(i64 %nbytes)\n")
		b.WriteString("\t%newq = bitcast i8* %newraw to i8**\n")
		b.WriteString("\t%head = load i32, i32* @nolang_ready_head\n")
		b.WriteString("\t%tail = load i32, i32* @nolang_ready_tail\n")
		b.WriteString("\t%oldq = load i8**, i8*** @nolang_ready_q\n")
		b.WriteString("\tbr label %loop\n")
		b.WriteString("loop:\n")
		b.WriteString("\t%i = phi i32 [ 0, %entry ], [ %i1, %body ]\n")
		b.WriteString("\t%j = phi i32 [ %head, %entry ], [ %j1m, %body ]\n")
		b.WriteString("\t%more = icmp ne i32 %j, %tail\n")
		b.WriteString("\tbr i1 %more, label %body, label %done\n")
		b.WriteString("body:\n")
		b.WriteString("\t%src = getelementptr i8*, i8** %oldq, i32 %j\n")
		b.WriteString("\t%v = load i8*, i8** %src\n")
		b.WriteString("\t%dst = getelementptr i8*, i8** %newq, i32 %i\n")
		b.WriteString("\tstore i8* %v, i8** %dst\n")
		b.WriteString("\t%i1 = add i32 %i, 1\n")
		b.WriteString("\t%j1 = add i32 %j, 1\n")
		b.WriteString("\t%j1m = urem i32 %j1, %cap\n")
		b.WriteString("\tbr label %loop\n")
		b.WriteString("done:\n")
		b.WriteString("\t%oldraw = bitcast i8** %oldq to i8*\n")
		b.WriteString("\tstore i8** %newq, i8*** @nolang_ready_q\n")
		b.WriteString("\tstore i32 %newcap, i32* @nolang_ready_cap\n")
		b.WriteString("\tstore i32 0, i32* @nolang_ready_head\n")
		b.WriteString("\tstore i32 %i, i32* @nolang_ready_tail\n")
		b.WriteString("\tcall void @nolang_free(i8* %oldraw)\n")
		b.WriteString("\tret void\n}\n")
		// nolang_async_enqueue(task): append to the ready queue, growing if the
		// next tail would collide with head (i.e. the buffer is full).
		b.WriteString("define void @nolang_async_enqueue(i8* %task) {\n")
		b.WriteString("entry:\n")
		// A null task is a no-op. `async-yield()` called OUTSIDE a task (an ordinary
		// function, or the top level) reads a null @nolang_current_task and hands it
		// here; enqueueing it put a null entry in the ready queue, and the drain
		// loop dereferenced it the first time it popped one (measured SIGSEGV right
		// after a top-level `async-yield()`).
		b.WriteString("\t%nulltask = icmp eq i8* %task, null\n")
		b.WriteString("\tbr i1 %nulltask, label %out, label %live\n")
		b.WriteString("live:\n")
		if c.usesThreads {
			b.WriteString("\tcall void @nolang_sched_lock_acquire()\n")
		}
		b.WriteString("\tcall void @nolang_timer_cancel(i8* %task)\n")
		// The queue holds its own REFERENCE. A task stays queued across the
		// awaiter's own `retire` (the awaiter releases the handle reference as soon
		// as the result is read), and a stale pointer in the queue is a
		// use-after-free the first time the drain loop pops it. The matching
		// release is in @nolang_async_drain_until's `rel` block, so the counts come
		// back to zero exactly once per enqueue.
		b.WriteString("\tcall void @nolang_rc_retain(i8* %task)\n")
		b.WriteString("\t%cap0 = load i32, i32* @nolang_ready_cap\n")
		b.WriteString("\t%uninit = icmp eq i32 %cap0, 0\n")
		b.WriteString("\tbr i1 %uninit, label %init, label %chk\n")
		b.WriteString("init:\n")
		b.WriteString("\tcall void @nolang_ready_grow()\n")
		b.WriteString("\tbr label %chk\n")
		b.WriteString("chk:\n")
		b.WriteString("\t%cap = load i32, i32* @nolang_ready_cap\n")
		b.WriteString("\t%tail = load i32, i32* @nolang_ready_tail\n")
		b.WriteString("\t%next = add i32 %tail, 1\n")
		b.WriteString("\t%nextmod = urem i32 %next, %cap\n")
		b.WriteString("\t%head = load i32, i32* @nolang_ready_head\n")
		b.WriteString("\t%full = icmp eq i32 %nextmod, %head\n")
		b.WriteString("\tbr i1 %full, label %grow, label %store\n")
		b.WriteString("grow:\n")
		b.WriteString("\tcall void @nolang_ready_grow()\n")
		b.WriteString("\tbr label %store\n")
		b.WriteString("store:\n")
		b.WriteString("\t%cap2 = load i32, i32* @nolang_ready_cap\n")
		b.WriteString("\t%tail2 = load i32, i32* @nolang_ready_tail\n")
		b.WriteString("\t%q = load i8**, i8*** @nolang_ready_q\n")
		b.WriteString("\t%gep = getelementptr i8*, i8** %q, i32 %tail2\n")
		b.WriteString("\tstore i8* %task, i8** %gep\n")
		b.WriteString("\t%next2 = add i32 %tail2, 1\n")
		b.WriteString("\t%mod = urem i32 %next2, %cap2\n")
		b.WriteString("\tstore i32 %mod, i32* @nolang_ready_tail\n")
		if c.usesThreads {
			b.WriteString("\tbr label %unlock\n")
			b.WriteString("unlock:\n")
			b.WriteString("\tcall void @nolang_sched_lock_release()\n")
		}
		b.WriteString("\tbr label %out\n")
		b.WriteString("out:\n")
		b.WriteString("\tret void\n}\n")
	} // !c.usesThreads
	c.emitTimerParkRuntime(&b)
	// nolang_async_yield(): re-enqueue the current task.
	b.WriteString("define void @nolang_async_yield() {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%cur = load i8*, i8** @nolang_current_task\n")
	b.WriteString("\tcall void @nolang_async_enqueue(i8* %cur)\n")
	b.WriteString("\tret void\n}\n")
	// nolang_async_wait(waited): push the current task onto `waited`'s waiter
	// chain. The chain head is the WAITED task's own `waiters` field (%task
	// field 4) and the links are the waiters' `waitnext` (field 7), so the
	// association is exact — no hashing, and no lost wake-up when several
	// coroutines await the same handle (a single slot kept only the last one
	// registered; the earlier waiters never ran again and the drain loop
	// declared a deadlock).
	//
	// Prepending makes the wake order LIFO (the most recent waiter resumes
	// first). That is deterministic, which is all the test corpus relies on.
	//
	// A null `waited` (never awaited / consumed handle) or a null current task
	// (a non-coroutine caller) is a no-op: neither can ever be woken, and
	// dereferencing the null would be worse.
	if c.usesThreads {
		b.WriteString(`define i1 @nolang_async_wait(i8* %waited) {
entry:
	%isnull = icmp eq i8* %waited, null
	br i1 %isnull, label %ret_true, label %chk
chk:
	%cur = load i8*, i8** @nolang_current_task
	%cnull = icmp eq i8* %cur, null
	br i1 %cnull, label %ret_true, label %lock
lock:
	call void @nolang_sched_lock_acquire()
	%wt = bitcast i8* %waited to %task*
	%dgep = getelementptr inbounds %task, %task* %wt, i32 0, i32 2
	%di8 = bitcast i1* %dgep to i8*
	%dv = load atomic i8, i8* %di8 seq_cst, align 1
	%done = icmp ne i8 %dv, 0
	br i1 %done, label %unlock_true, label %push
unlock_true:
	call void @nolang_sched_lock_release()
	br label %ret_true
push:
	%wgep = getelementptr inbounds %task, %task* %wt, i32 0, i32 4
	%old = load i8*, i8** %wgep
	%ct = bitcast i8* %cur to %task*
	%ngep = getelementptr inbounds %task, %task* %ct, i32 0, i32 7
	store i8* %old, i8** %ngep
	store i8* %cur, i8** %wgep
	call void @nolang_sched_lock_release()
	br label %ret_false
ret_true:
	ret i1 true
ret_false:
	ret i1 false
}
`)
	} else {
		b.WriteString(`define i1 @nolang_async_wait(i8* %waited) {
entry:
	%isnull = icmp eq i8* %waited, null
	br i1 %isnull, label %ret_true, label %chk
chk:
	%cur = load i8*, i8** @nolang_current_task
	%cnull = icmp eq i8* %cur, null
	br i1 %cnull, label %ret_true, label %push
push:
	%wt = bitcast i8* %waited to %task*
	%dgep = getelementptr inbounds %task, %task* %wt, i32 0, i32 2
	%di8 = bitcast i1* %dgep to i8*
	%dv = load atomic i8, i8* %di8 seq_cst, align 1
	%done = icmp ne i8 %dv, 0
	br i1 %done, label %ret_true, label %link
link:
	%wgep = getelementptr inbounds %task, %task* %wt, i32 0, i32 4
	%old = load i8*, i8** %wgep
	%ct = bitcast i8* %cur to %task*
	%ngep = getelementptr inbounds %task, %task* %ct, i32 0, i32 7
	store i8* %old, i8** %ngep
	store i8* %cur, i8** %wgep
	br label %ret_false
ret_true:
	ret i1 true
ret_false:
	ret i1 false
}
`)
	}
	// nolang_async_done(task): detach the whole waiter chain and enqueue every
	// task in it.
	//
	// Wake ALL of them, not just the head: the waited task's result is ready for
	// each of them, and a woken waiter re-checks `done` in its park block before
	// reading — so over-waking is harmless, while under-waking loses a task
	// forever (there is no second completion event to retry on).
	b.WriteString("define void @nolang_async_done(i8* %task) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%isnull = icmp eq i8* %task, null\n")
	b.WriteString("\tbr i1 %isnull, label %out, label %detach\n")
	b.WriteString("detach:\n")
	if c.usesThreads {
		b.WriteString("\tcall void @nolang_sched_lock_acquire()\n")
	}
	b.WriteString("\t%dt = bitcast i8* %task to %task*\n")
	b.WriteString("\t%dgep = getelementptr inbounds %task, %task* %dt, i32 0, i32 4\n")
	b.WriteString("\t%head = load i8*, i8** %dgep\n")
	b.WriteString("\tstore i8* null, i8** %dgep\n")
	if c.usesThreads {
		b.WriteString("\tcall void @nolang_sched_lock_release()\n")
	}
	b.WriteString("\t%hempty = icmp eq i8* %head, null\n")
	b.WriteString("\tbr i1 %hempty, label %out, label %loop\n")
	b.WriteString("loop:\n")
	b.WriteString("\t%cur = phi i8* [ %head, %detach ], [ %nx, %body ]\n")
	b.WriteString("\t%ct = bitcast i8* %cur to %task*\n")
	b.WriteString("\t%ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 7\n")
	b.WriteString("\t%nx = load i8*, i8** %ng\n")
	b.WriteString("\tstore i8* null, i8** %ng\n")
	b.WriteString("\tcall void @nolang_async_enqueue(i8* %cur)\n")
	b.WriteString("\tbr label %body\n")
	b.WriteString("body:\n")
	b.WriteString("\t%more = icmp ne i8* %nx, null\n")
	b.WriteString("\tbr i1 %more, label %loop, label %out\n")
	b.WriteString("out:\n")
	b.WriteString("\tret void\n}\n")
	// nolang_deadline_expired(): true when the running context has been
	// cancelled or its (task or process) deadline has passed. Used by
	// blocking waits that cannot park (a `th` OS thread or the main thread
	// polling for a peer thread) so a timeout turns into a nil receive
	// instead of spinning forever.
	b.WriteString(`define i1 @nolang_deadline_expired() {
entry:
	%pdl = load i64, i64* @nolang_process_deadline_ms
	%phas = icmp ne i64 %pdl, 0
	%cur = load i8*, i8** @nolang_current_task
	%cnull = icmp eq i8* %cur, null
	br i1 %cnull, label %nullarm, label %taskarm
nullarm:
	br i1 %phas, label %pnow, label %retfalse
pnow:
	%n1 = call i64 @nolang.now_ms()
	%e1 = icmp sge i64 %n1, %pdl
	ret i1 %e1
taskarm:
	%ct = bitcast i8* %cur to %task*
	%cgep = getelementptr inbounds %task, %task* %ct, i32 0, i32 3
	%canc = load i1, i1* %cgep
	%dgep = getelementptr inbounds %task, %task* %ct, i32 0, i32 11
	%dl = load i64, i64* %dgep
	%dhas = icmp ne i64 %dl, 0
	%any = or i1 %phas, %dhas
	br i1 %any, label %tnow, label %tret
tnow:
	%n2 = call i64 @nolang.now_ms()
	%pexp = icmp sge i64 %n2, %pdl
	%ptime = and i1 %phas, %pexp
	%dexp = icmp sge i64 %n2, %dl
	%dtime = and i1 %dhas, %dexp
	%timed = or i1 %ptime, %dtime
	%res = or i1 %canc, %timed
	ret i1 %res
tret:
	ret i1 %canc
retfalse:
	ret i1 false
}
`)
	// nolang_async_run(main_task): the event loop. Drives every enqueued task to
	// completion, waking waiters when a task finishes. Only needed for nested
	// async (await inside an -async fn); flat top-level awaits drive inline.
	b.WriteString("define void @nolang_async_run(i8* %main_task) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\tcall void @nolang_async_enqueue(i8* %main_task)\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("loop:\n")
	b.WriteString("\t%head = load i32, i32* @nolang_ready_head\n")
	b.WriteString("\t%tail = load i32, i32* @nolang_ready_tail\n")
	b.WriteString("\t%eq = icmp eq i32 %head, %tail\n")
	b.WriteString("\tbr i1 %eq, label %exit, label %run_one\n")
	b.WriteString("run_one:\n")
	b.WriteString("\t%cap = load i32, i32* @nolang_ready_cap\n")
	b.WriteString("\t%q = load i8**, i8*** @nolang_ready_q\n")
	b.WriteString("\t%gep = getelementptr i8*, i8** %q, i32 %head\n")
	b.WriteString("\t%task = load i8*, i8** %gep\n")
	b.WriteString("\tstore i8* %task, i8** @nolang_current_task\n")
	b.WriteString("\t%next = add i32 %head, 1\n")
	b.WriteString("\t%mod = urem i32 %next, %cap\n")
	b.WriteString("\tstore i32 %mod, i32* @nolang_ready_head\n")
	b.WriteString("\t%task_typed = bitcast i8* %task to %task*\n")
	b.WriteString("\t%fn_gep = getelementptr inbounds %task, %task* %task_typed, i32 0, i32 0\n")
	b.WriteString("\t%resume_fn = load void (i8*)*, void (i8*)** %fn_gep\n")
	b.WriteString("\tcall void %resume_fn(i8* %task)\n")
	b.WriteString("\t%done_gep = getelementptr inbounds %task, %task* %task_typed, i32 0, i32 2\n")
	b.WriteString("\t%done_i8 = bitcast i1* %done_gep to i8*\n")
	b.WriteString("\t%done_v8 = load atomic i8, i8* %done_i8 seq_cst, align 1\n")
	b.WriteString("\t%done_val = icmp ne i8 %done_v8, 0\n")
	b.WriteString("\tbr i1 %done_val, label %done_handler, label %loop\n")
	b.WriteString("done_handler:\n")
	b.WriteString("\tcall void @nolang_async_done(i8* %task)\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("exit:\n")
	b.WriteString("\tret void\n}\n")

	// nolang_async_drain_until(target): run the ready queue until `target` is
	// done (or until the queue runs dry when target is null).
	//
	// This is the blocking bridge between ordinary code and the coroutine
	// scheduler. A non-coroutine caller cannot park, so `awy` on it must BLOCK:
	// pop a task, publish it as @nolang_current_task for the duration of the
	// resume (so `cancelled()` and channel waits inside it see the right task),
	// hand the queue's reference back, and repeat. `target` itself is normally
	// in the queue — the spawn site enqueued it — so no special case is needed
	// for it.
	b.WriteString("define void @nolang_async_drain_until(i8* %target) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%prev = load i8*, i8** @nolang_current_task\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("loop:\n")
	b.WriteString("\t; %steps bounds the null-target DRAIN mode. A task that yields\n")
	b.WriteString("\t; forever re-enqueues itself, so the ready queue never drains and\n")
	b.WriteString("\t; the old loop spun forever (no exit, hence no deadlock check).\n")
	b.WriteString("\t; LIMIT is large enough that no finite drain hits it; only a\n")
	b.WriteString("\t; livelock does. Non-null targets (the normal `awy` bridge) are\n")
	b.WriteString("\t; unaffected: their bound is target.done, not this counter.\n")
	if c.usesThreads {
		b.WriteString("\t%steps = phi i32 [ 0, %entry ], [ %steps1, %rel ], [ 0, %yield ], [ 0, %yieldd ], [ 0, %sleepback ]\n")
	} else {
		b.WriteString("\t%steps = phi i32 [ 0, %entry ], [ %steps1, %rel ], [ 0, %sleepback ]\n")
	}
	b.WriteString("\t%isnull = icmp eq i8* %target, null\n")
	b.WriteString("\t%over = icmp sge i32 %steps, 1000000\n")
	b.WriteString("\t%spin = and i1 %isnull, %over\n")
	b.WriteString("\tbr i1 %spin, label %dead, label %next\n")
	b.WriteString("next:\n")
	// Fire expired recv-timeout parks before checking the queue or declaring a
	// deadlock: a coroutine parked on both a channel and a timer is runnable
	// once its deadline passes, even if nobody ever sends.
	b.WriteString("\t%fired = call i1 @nolang_timer_pump()\n")
	b.WriteString("\tbr i1 %fired, label %checkq, label %targetchk\n")
	b.WriteString("targetchk:\n")
	b.WriteString("\tbr i1 %isnull, label %checkq, label %tchk\n")
	b.WriteString("tchk:\n")
	b.WriteString("\t%tt = bitcast i8* %target to %task*\n")
	b.WriteString("\t%tg = getelementptr inbounds %task, %task* %tt, i32 0, i32 2\n")
	b.WriteString("\t%tgi = bitcast i1* %tg to i8*\n")
	b.WriteString("\t%td8 = load atomic i8, i8* %tgi seq_cst, align 1\n")
	b.WriteString("\t%td = icmp ne i8 %td8, 0\n")
	b.WriteString("\tbr i1 %td, label %exit, label %checkq\n")
	b.WriteString("checkq:\n")
	if c.usesThreads {
		b.WriteString("\tcall void @nolang_sched_lock_acquire()\n")
	}
	b.WriteString("\t%head = load i32, i32* @nolang_ready_head\n")
	b.WriteString("\t%tail = load i32, i32* @nolang_ready_tail\n")
	b.WriteString("\t%empty = icmp eq i32 %head, %tail\n")
	// When the ready queue is empty but timer parks are pending, sleep to the
	// next deadline (bounded to 1ms on threaded builds so a peer thread's wake
	// is never delayed by a long timer) and re-drain instead of exiting into a
	// false deadlock report.
	capMS := "0"
	if c.usesThreads {
		capMS = "1"
	}
	b.WriteString("\tbr i1 %empty, label %emptyexit, label %runone\n")
	b.WriteString("emptyexit:\n")
	if c.usesThreads {
		b.WriteString("\tcall void @nolang_sched_lock_release()\n")
	}
	fmt.Fprintf(&b, "\t%%slept = call i1 @nolang_timer_sleep_until_next(i64 %s)\n", capMS)
	b.WriteString("\tbr i1 %slept, label %sleepback, label %exit\n")
	b.WriteString("sleepback:\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("runone:\n")
	b.WriteString("\t%cap = load i32, i32* @nolang_ready_cap\n")
	b.WriteString("\t%q = load i8**, i8*** @nolang_ready_q\n")
	b.WriteString("\t%qg = getelementptr i8*, i8** %q, i32 %head\n")
	b.WriteString("\t%task = load i8*, i8** %qg\n")
	b.WriteString("\t%h1 = add i32 %head, 1\n")
	b.WriteString("\t%hm = urem i32 %h1, %cap\n")
	b.WriteString("\tstore i32 %hm, i32* @nolang_ready_head\n")
	if c.usesThreads {
		b.WriteString("\tcall void @nolang_sched_lock_release()\n")
	}
	b.WriteString("\tstore i8* %task, i8** @nolang_current_task\n")
	b.WriteString("\t%rt = bitcast i8* %task to %task*\n")
	b.WriteString("\t%fng = getelementptr inbounds %task, %task* %rt, i32 0, i32 0\n")
	b.WriteString("\t%fn = load void (i8*)*, void (i8*)** %fng\n")
	b.WriteString("\tcall void %fn(i8* %task)\n")
	b.WriteString("\t%dg = getelementptr inbounds %task, %task* %rt, i32 0, i32 2\n")
	b.WriteString("\t%dgi = bitcast i1* %dg to i8*\n")
	b.WriteString("\t%dv8 = load atomic i8, i8* %dgi seq_cst, align 1\n")
	b.WriteString("\t%dv = icmp ne i8 %dv8, 0\n")
	b.WriteString("\tbr i1 %dv, label %fin, label %rel\n")
	b.WriteString("fin:\n")
	b.WriteString("\tcall void @nolang_async_done(i8* %task)\n")
	b.WriteString("\tbr label %rel\n")
	b.WriteString("rel:\n")
	b.WriteString("\tstore i8* %prev, i8** @nolang_current_task\n")
	b.WriteString("\tcall void @nolang_rc_release(i8* %task)\n")
	b.WriteString("\t%steps1 = add i32 %steps, 1\n")
	b.WriteString("\tbr label %loop\n")
	b.WriteString("exit:\n")
	b.WriteString("\tstore i8* %prev, i8** @nolang_current_task\n")
	// DEADLOCK CHECK. Falling out of the loop with a target that is still not
	// done means nothing is runnable and nothing can become runnable: every
	// remaining task is parked on a channel nobody will send to, on a task
	// nobody will finish, or on a waiter registration that can never fire. The
	// alternative is to return and let the caller read a result buffer that was
	// never written — a silent zero. Abort with a diagnostic instead.
	b.WriteString("\t%tn = icmp eq i8* %target, null\n")
	b.WriteString("\tbr i1 %tn, label %out, label %exchk\n")
	b.WriteString("exchk:\n")
	b.WriteString("\t%xt = bitcast i8* %target to %task*\n")
	b.WriteString("\t%xg = getelementptr inbounds %task, %task* %xt, i32 0, i32 2\n")
	b.WriteString("\t%xgi = bitcast i1* %xg to i8*\n")
	b.WriteString("\t%xv8 = load atomic i8, i8* %xgi seq_cst, align 1\n")
	b.WriteString("\t%xv = icmp ne i8 %xv8, 0\n")
	if c.usesThreads {
		// @nolang_active_threads counts live `th` threads; the main thread is
		// always alive too. On the main thread there are `act` peer threads; on
		// a `th` thread there are (act - 1) other `th` threads plus the main
		// thread = `act` peers. So `act > 0` is the right check on BOTH, now
		// that a `th` thread also drives its own TLS scheduler and may wait for
		// another thread to wake its parked coroutines.
		b.WriteString("\tbr i1 %xv, label %out, label %waitth\n")
		b.WriteString("waitth:\n")
		b.WriteString("\t%act = load atomic i64, i64* @nolang_active_threads seq_cst, align 8\n")
		b.WriteString("\t%more = icmp sgt i64 %act, 0\n")
		b.WriteString("\tbr i1 %more, label %yield, label %dead\n")
		b.WriteString("yield:\n")
		b.WriteString("\tcall i32 @sched_yield()\n")
		b.WriteString("\tbr label %loop\n")
	} else {
		b.WriteString("\tbr i1 %xv, label %out, label %dead\n")
	}
	b.WriteString("dead:\n")
	if c.usesThreads {
		// Same peer accounting as waitth: never declare a deadlock while any
		// `th` thread is alive, since it may wake a task on this thread.
		b.WriteString("\t%actd = load atomic i64, i64* @nolang_active_threads seq_cst, align 8\n")
		b.WriteString("\t%mored = icmp sgt i64 %actd, 0\n")
		b.WriteString("\tbr i1 %mored, label %yieldd, label %abort\n")
		b.WriteString("yieldd:\n")
		b.WriteString("\tcall i32 @sched_yield()\n")
		b.WriteString("\tbr label %loop\n")
		b.WriteString("abort:\n")
	}
	b.WriteString("\tcall void @nolang_deadlock_abort()\n")
	b.WriteString("\tunreachable\n")
	b.WriteString("out:\n")
	b.WriteString("\tret void\n}\n")

	// nolang_task_retire(task): give back one handle reference, and — when that
	// was the LAST one — free everything the task owns: the coroutine frame
	// first (it holds pointers into the argument payloads that the return path
	// already released), then the args struct and the result buffer.
	//
	// The frame is freed even when the count did not reach zero: a done task's
	// frame is dead weight, and leaving it would keep the (already freed)
	// argument payloads reachable through a dangling pointer. Nulling the field
	// is what stops a second retire from freeing it twice.
	b.WriteString("define void @nolang_task_retire(i8* %task) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%t = bitcast i8* %task to %task*\n")
	b.WriteString("\t%fg = getelementptr inbounds %task, %task* %t, i32 0, i32 5\n")
	b.WriteString("\t%frame = load i8*, i8** %fg\n")
	// Read the args pointer BEFORE the release: @nolang_rc_release frees the
	// %task block itself when the count reaches zero, so every field has to be
	// read up front. Reading %dg after the release dereferenced freed memory
	// (measured SIGSEGV on the very first `awy` of a program).
	b.WriteString("\t%dg = getelementptr inbounds %task, %task* %t, i32 0, i32 1\n")
	b.WriteString("\t%di = load i64, i64* %dg\n")
	b.WriteString("\t%dp = inttoptr i64 %di to i8*\n")
	// An early return/break out of an `awy` group skips __join-leave, so a
	// task may be retired with join frames still chained on it. Free those
	// frames here (the handles they record are still leaked by design — see
	// docs/design/nolang-coro.md §9.5), before rc_release frees the task.
	b.WriteString("\t%jg = getelementptr inbounds %task, %task* %t, i32 0, i32 10\n")
	b.WriteString("\t%jtop = load i8*, i8** %jg\n")
	b.WriteString("\tbr label %jloop\n")
	b.WriteString("jloop:\n")
	b.WriteString("\t%jf = phi i8* [ %jtop, %entry ], [ %jprev, %jbody ]\n")
	b.WriteString("\t%jnull = icmp eq i8* %jf, null\n")
	b.WriteString("\tbr i1 %jnull, label %afterj, label %jbody\n")
	b.WriteString("jbody:\n")
	b.WriteString("\t%jfr = bitcast i8* %jf to %joinframe*\n")
	b.WriteString("\t%jpp = getelementptr inbounds %joinframe, %joinframe* %jfr, i32 0, i32 0\n")
	b.WriteString("\t%jprev = load i8*, i8** %jpp\n")
	b.WriteString("\tcall void @nolang_free(i8* %jf)\n")
	b.WriteString("\tbr label %jloop\n")
	b.WriteString("afterj:\n")
	b.WriteString("\t%fnull = icmp eq i8* %frame, null\n")
	b.WriteString("\tbr i1 %fnull, label %rel, label %freeframe\n")
	b.WriteString("freeframe:\n")
	b.WriteString("\tcall void @nolang_free(i8* %frame)\n")
	b.WriteString("\tstore i8* null, i8** %fg\n")
	b.WriteString("\tbr label %rel\n")
	b.WriteString("rel:\n")
	b.WriteString("\t%freed = call i1 @nolang_rc_release(i8* %task)\n")
	b.WriteString("\tbr i1 %freed, label %free, label %out\n")
	b.WriteString("free:\n")
	b.WriteString("\t%a = bitcast i8* %dp to { i8* }*\n")
	b.WriteString("\t%rg = getelementptr inbounds { i8* }, { i8* }* %a, i32 0, i32 0\n")
	b.WriteString("\t%rp = load i8*, i8** %rg\n")
	b.WriteString("\tcall void @nolang_free(i8* %rp)\n")
	b.WriteString("\tcall void @nolang_free(i8* %dp)\n")
	b.WriteString("\tbr label %out\n")
	b.WriteString("out:\n")
	b.WriteString("\tret void\n}\n")

	// ---------------------------------------------------------------------
	// R-tier reference counting (correction B, NOLANG-OWNERSHIP-MODEL.md §1.3)
	//
	// Correction B's claim is that RC's scope is EXACTLY the coroutine-spawn
	// edge: every other candidate escape boundary (function return, module
	// global, container, slice view) already has a statically determined order,
	// and closures / real threads do not exist in this backend. So the only
	// refcounted object in the language today is the %task that `run` produces
	// — the canonical "OpRun result -> R" constraint of §4.1.
	//
	// Ownership discipline, one count per REFERENCE:
	//   run                 -> rc = 1   (the handle it returns)
	//   copy of a handle    -> retain   (OpTaskRetain; h2 = h)
	//   awy h               -> release  (emitAsyncAwait)
	// so the task's three containers are freed by whichever await is LAST.
	//
	// The layout is data = base + nolangHeaderBytes(), and rc is the FIRST
	// field, i.e. exactly at data - nolangHeaderBytes() — which is why
	// retain/release index backwards off the data pointer instead of naming the
	// header struct.
	//
	// These are emitted unconditionally (like the rest of the scheduler) and
	// are dead code in a program that never spawns; LLVM drops them.
	//
	// BORROWED SENTINEL: rc == 0 means "not allocated by @nolang_rc_alloc", and
	// both retain and release return immediately for it. A handle is the only
	// value that ever reaches these helpers, and every handle comes from `run`
	// (which always allocates), so today the sentinel is unreachable from
	// generated code. It exists so the helpers stay safe when P5 is extended to
	// user values — a borrowed string constant or FFI pointer must never be
	// freed, and that hazard has already bitten this codebase once (the
	// ensureVecBuffer borrowed-view free).
	hdrBytes := nolangHeaderBytes()
	b.WriteString("define i8* @nolang_rc_alloc(i64 %n) {\n")
	b.WriteString("entry:\n")
	fmt.Fprintf(&b, "\t%%tot = add i64 %%n, %d\n", hdrBytes)
	fmt.Fprintf(&b, "\t%%base = call i8* @%s(i64 %%tot)\n", libcSizedName("malloc"))
	b.WriteString("\t%hdr = bitcast i8* %base to %nolang_hdr*\n")
	b.WriteString("\t%rcp = getelementptr inbounds %nolang_hdr, %nolang_hdr* %hdr, i32 0, i32 0\n")
	b.WriteString("\tstore i64 1, i64* %rcp\n")
	b.WriteString("\t%fp = getelementptr inbounds %nolang_hdr, %nolang_hdr* %hdr, i32 0, i32 1\n")
	b.WriteString(fmt.Sprintf("\tstore i64 %d, i64* %%fp\n", nolangHdrMagic))
	if debugRC {
		b.WriteString(fmt.Sprintf("\t%%ast = alloca [%d x i64]\n", nolangDebugHdrStack))
		fmt.Fprintf(&b, "\tstore [%d x i64] zeroinitializer, [%d x i64]* %%ast\n", nolangDebugHdrStack, nolangDebugHdrStack)
		if captureStack {
			b.WriteString("\tcall void @nolang_debug_stack(i64* %ast)\n")
		}
		emitDebugStackStore(&b, "%ast", "%hdr", "a", nolangDebugAllocField)
		if captureStack {
			b.WriteString("\t%aret = call i8* @llvm.returnaddress(i32 0)\n")
			b.WriteString("\t%arv = ptrtoint i8* %aret to i64\n")
			fmt.Fprintf(&b, "\t%%af0 = getelementptr inbounds %%nolang_hdr, %%nolang_hdr* %%hdr, i32 0, i32 %d\n", nolangDebugAllocField)
			b.WriteString("\tstore i64 %arv, i64* %af0\n")
		}
	}
	fmt.Fprintf(&b, "\t%%data = getelementptr inbounds i8, i8* %%base, i64 %d\n", hdrBytes)
	b.WriteString("\tret i8* %data\n}\n")

	// nolang_rc_retain: bump the count of a block WE allocated. The header-tag
	// check is not optional, and it is the same check @nolang_free makes below.
	//
	// Without it, retaining a pointer that is not one of our header blocks reads
	// the two words in front of it and increments whatever is there. That is not
	// hypothetical: a borrow read can alias a raw-@malloc'd clone
	// (__nolang_vec_clone_* / @str_clone allocate with @malloc, not
	// @nolang_rc_alloc), and `p - 16` of such a block is the TAIL OF THE
	// PREVIOUS LIVE ALLOCATION. Incrementing it silently corrupts an unrelated
	// object — measured as a hard crash on tests/mem-safety/
	// nested-container-clone.no the moment the retain pass was switched on,
	// while the identical pass with the tag check below passed the same file.
	//
	// The rc == 0 BORROWED sentinel is kept as well (it is the documented R-tier
	// convention, see the %nolang_hdr comment); the tag check is strictly
	// stronger and subsumes it for every pointer the compiler hands out.
	b.WriteString("define void @nolang_rc_retain(i8* %p) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%isnull = icmp eq i8* %p, null\n")
	b.WriteString("\tbr i1 %isnull, label %out, label %go\n")
	b.WriteString("go:\n")
	fmt.Fprintf(&b, "\t%%base = getelementptr inbounds i8, i8* %%p, i64 %d\n", -hdrBytes)
	b.WriteString("\t%fp = getelementptr inbounds i8, i8* %base, i64 8\n")
	b.WriteString("\t%fpi = bitcast i8* %fp to i64*\n")
	b.WriteString("\t%flags = load i64, i64* %fpi\n")
	b.WriteString(fmt.Sprintf("\t%%ours = icmp eq i64 %%flags, %d\n", nolangHdrMagic))
	b.WriteString("\tbr i1 %ours, label %chk, label %out\n")
	b.WriteString("chk:\n")
	b.WriteString("\t%rcp = bitcast i8* %base to i64*\n")
	if c.usesThreads {
		b.WriteString("\t%rc1 = atomicrmw add i64* %rcp, i64 1 seq_cst\n")
		b.WriteString("\tbr label %out\n")
	} else {
		b.WriteString("\t%rc = load i64, i64* %rcp\n")
		b.WriteString("\t%borrowed = icmp eq i64 %rc, 0\n")
		b.WriteString("\tbr i1 %borrowed, label %out, label %inc\n")
		b.WriteString("inc:\n")
		b.WriteString("\t%rc1 = add i64 %rc, 1\n")
		b.WriteString("\tstore i64 %rc1, i64* %rcp\n")
		b.WriteString("\tbr label %out\n")
	}
	b.WriteString("out:\n")
	b.WriteString("\tret void\n}\n")

	// nolang_rc_release returns TRUE when the decrement reached zero and the
	// block was freed. emitAsyncAwait branches on it to free the task's two
	// borrowed containers (the args struct and the result buffer) at the same
	// moment, and only then.
	b.WriteString("define i1 @nolang_rc_release(i8* %p) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%isnull = icmp eq i8* %p, null\n")
	b.WriteString("\tbr i1 %isnull, label %no, label %go\n")
	b.WriteString("go:\n")
	fmt.Fprintf(&b, "\t%%base = getelementptr inbounds i8, i8* %%p, i64 %d\n", -hdrBytes)
	if debugRC {
		b.WriteString("\t%rh = bitcast i8* %base to %nolang_hdr*\n")
		b.WriteString("\t%rcp = getelementptr inbounds %nolang_hdr, %nolang_hdr* %rh, i32 0, i32 0\n")
		b.WriteString("\t%rc = load i64, i64* %rcp\n")
		b.WriteString("\t%dead = icmp eq i64 %rc, 0\n")
		b.WriteString("\tbr i1 %dead, label %dup, label %dec\n")
		b.WriteString("dup:\n")
		b.WriteString(fmt.Sprintf("\t%%dsp = alloca [%d x i64]\n", nolangDebugHdrStack))
		fmt.Fprintf(&b, "\tstore [%d x i64] zeroinitializer, [%d x i64]* %%dsp\n", nolangDebugHdrStack, nolangDebugHdrStack)
		if captureStack {
			b.WriteString("\tcall void @nolang_debug_stack(i64* %dsp)\n")
		}
		emitDebugStackStore(&b, "%dsp", "%rh", "d", nolangDebugRel2Field)
		emitDoubleFreeReport(&b, "%p", "%base", captureStack)
		b.WriteString("\tbr label %no\n")
		b.WriteString("dec:\n")
		b.WriteString("\t%rc1 = sub i64 %rc, 1\n")
		b.WriteString("\tstore i64 %rc1, i64* %rcp\n")
		b.WriteString("\t%zero = icmp eq i64 %rc1, 0\n")
		b.WriteString("\tbr i1 %zero, label %zerob, label %no\n")
		b.WriteString("zerob:\n")
		b.WriteString(fmt.Sprintf("\t%%zsp = alloca [%d x i64]\n", nolangDebugHdrStack))
		fmt.Fprintf(&b, "\tstore [%d x i64] zeroinitializer, [%d x i64]* %%zsp\n", nolangDebugHdrStack, nolangDebugHdrStack)
		if captureStack {
			b.WriteString("\tcall void @nolang_debug_stack(i64* %zsp)\n")
		}
		emitDebugStackStore(&b, "%zsp", "%rh", "z", nolangDebugRel1Field)
		b.WriteString("\tbr label %no\n")
		b.WriteString("no:\n")
		b.WriteString("\t%r = phi i1 [ false, %entry ], [ false, %dup ], [ false, %dec ], [ true, %zerob ]\n")
	} else if c.usesThreads {
		// Atomic release: the header-tag guard must precede the decrement,
		// otherwise a borrowed (rc == 0) block would wrap to -1.
		b.WriteString("\t%fp = getelementptr inbounds i8, i8* %base, i64 8\n")
		b.WriteString("\t%fpi = bitcast i8* %fp to i64*\n")
		b.WriteString("\t%flags = load i64, i64* %fpi\n")
		b.WriteString(fmt.Sprintf("\t%%ours = icmp eq i64 %%flags, %d\n", nolangHdrMagic))
		b.WriteString("\tbr i1 %ours, label %dec, label %no\n")
		b.WriteString("dec:\n")
		b.WriteString("\t%old = atomicrmw sub i64* %base, i64 1 seq_cst\n")
		b.WriteString("\t%zero = icmp eq i64 %old, 1\n")
		b.WriteString("\tbr i1 %zero, label %free, label %no\n")
		b.WriteString("free:\n")
		b.WriteString("\tcall void @free(i8* %base)\n")
		b.WriteString("\tbr label %no\n")
		b.WriteString("no:\n")
		b.WriteString("\t%r = phi i1 [ false, %entry ], [ false, %go ], [ false, %dec ], [ true, %free ]\n")
	} else {
		b.WriteString("\t%rc = load i64, i64* %base\n")
		b.WriteString("\t%borrowed = icmp eq i64 %rc, 0\n")
		b.WriteString("\tbr i1 %borrowed, label %no, label %dec\n")
		b.WriteString("dec:\n")
		b.WriteString("\t%rc1 = sub i64 %rc, 1\n")
		b.WriteString("\tstore i64 %rc1, i64* %base\n")
		b.WriteString("\t%zero = icmp eq i64 %rc1, 0\n")
		b.WriteString("\tbr i1 %zero, label %free, label %no\n")
		b.WriteString("free:\n")
		b.WriteString("\tcall void @free(i8* %base)\n")
		b.WriteString("\tbr label %no\n")
		b.WriteString("no:\n")
		b.WriteString("\t%r = phi i1 [ false, %entry ], [ false, %go ], [ false, %dec ], [ true, %free ]\n")
	}
	b.WriteString("\tret i1 %r\n}\n")

	// nolang_free: the SINGLE free entry point for every compiler-owned heap
	// buffer (P4 "full", §3.4). @nolang_rc_release above is the R-tier release
	// used by the task handle; this one adds the header-tag check so a pointer
	// that is NOT one of our header blocks degrades to a plain @free instead of
	// decrementing an unrelated malloc chunk header. See nolangHdrMagic.
	b.WriteString("define void @nolang_free(i8* %p) {\n")
	b.WriteString("entry:\n")
	b.WriteString("\t%isnull = icmp eq i8* %p, null\n")
	b.WriteString("\tbr i1 %isnull, label %out, label %go\n")
	b.WriteString("go:\n")
	fmt.Fprintf(&b, "\t%%base = getelementptr inbounds i8, i8* %%p, i64 %d\n", -hdrBytes)
	b.WriteString("\t%fp = getelementptr inbounds i8, i8* %base, i64 8\n")
	b.WriteString("\t%fpi = bitcast i8* %fp to i64*\n")
	b.WriteString("\t%flags = load i64, i64* %fpi\n")
	b.WriteString(fmt.Sprintf("\t%%ours = icmp eq i64 %%flags, %d\n", nolangHdrMagic))
	b.WriteString("\tbr i1 %ours, label %rel, label %raw\n")
	b.WriteString("raw:\n")
	b.WriteString("\tcall void @free(i8* %p)\n")
	b.WriteString("\tbr label %out\n")
	b.WriteString("rel:\n")
	if debugRC {
		b.WriteString("\t%fh = bitcast i8* %base to %nolang_hdr*\n")
		b.WriteString("\t%rcp = getelementptr inbounds %nolang_hdr, %nolang_hdr* %fh, i32 0, i32 0\n")
		b.WriteString("\t%rc = load i64, i64* %rcp\n")
		b.WriteString("\t%dead = icmp eq i64 %rc, 0\n")
		b.WriteString("\tbr i1 %dead, label %dup, label %dec\n")
		b.WriteString("dup:\n")
		b.WriteString(fmt.Sprintf("\t%%dsp = alloca [%d x i64]\n", nolangDebugHdrStack))
		fmt.Fprintf(&b, "\tstore [%d x i64] zeroinitializer, [%d x i64]* %%dsp\n", nolangDebugHdrStack, nolangDebugHdrStack)
		if captureStack {
			b.WriteString("\tcall void @nolang_debug_stack(i64* %dsp)\n")
		}
		emitDebugStackStore(&b, "%dsp", "%fh", "d", nolangDebugRel2Field)
		emitDoubleFreeReport(&b, "%p", "%base", captureStack)
		b.WriteString("\tbr label %out\n")
		b.WriteString("dec:\n")
		b.WriteString("\t%rc1 = sub i64 %rc, 1\n")
		b.WriteString("\tstore i64 %rc1, i64* %rcp\n")
		b.WriteString("\t%zero = icmp eq i64 %rc1, 0\n")
		b.WriteString("\tbr i1 %zero, label %zerob, label %out\n")
		b.WriteString("zerob:\n")
		b.WriteString(fmt.Sprintf("\t%%zsp = alloca [%d x i64]\n", nolangDebugHdrStack))
		fmt.Fprintf(&b, "\tstore [%d x i64] zeroinitializer, [%d x i64]* %%zsp\n", nolangDebugHdrStack, nolangDebugHdrStack)
		if captureStack {
			b.WriteString("\tcall void @nolang_debug_stack(i64* %zsp)\n")
		}
		emitDebugStackStore(&b, "%zsp", "%fh", "z", nolangDebugRel1Field)
		b.WriteString("\tbr label %out\n")
	} else if c.usesThreads {
		b.WriteString("\t%rcp = bitcast i8* %base to i64*\n")
		b.WriteString("\t%old = atomicrmw sub i64* %rcp, i64 1 seq_cst\n")
		b.WriteString("\t%zero = icmp eq i64 %old, 1\n")
		b.WriteString("\tbr i1 %zero, label %freeit, label %out\n")
		b.WriteString("freeit:\n")
		b.WriteString("\tcall void @free(i8* %base)\n")
		b.WriteString("\tbr label %out\n")
	} else {
		b.WriteString("\t%rcp = bitcast i8* %base to i64*\n")
		b.WriteString("\t%rc = load i64, i64* %rcp\n")
		b.WriteString("\t%rc1 = sub i64 %rc, 1\n")
		b.WriteString("\tstore i64 %rc1, i64* %rcp\n")
		b.WriteString("\t%zero = icmp eq i64 %rc1, 0\n")
		b.WriteString("\tbr i1 %zero, label %freeit, label %out\n")
		b.WriteString("freeit:\n")
		b.WriteString("\tcall void @free(i8* %base)\n")
		b.WriteString("\tbr label %out\n")
	}
	b.WriteString("out:\n")
	b.WriteString("\tret void\n}\n")

	// The deadlock abort used by @nolang_async_drain_until and by the channel
	// runtime's blocking receive. It lives in this section rather than with the
	// channel runtime so the scheduler never depends on a part a later change
	// might make conditional. The array size and the write count come from Go,
	// so they cannot drift; `\0A\00` is the newline plus NUL.
	deadlockArr := len(deadlockMsg) + 2
	b.WriteString(fmt.Sprintf("@nolang_deadlock_msg = private unnamed_addr constant [%d x i8] c\"%s\\0A\\00\"\n",
		deadlockArr, deadlockMsg))
	b.WriteString("define void @nolang_deadlock_abort() {\n")
	b.WriteString("entry:\n")
	b.WriteString(fmt.Sprintf("\t%%p = getelementptr inbounds [%[1]d x i8], [%[1]d x i8]* @nolang_deadlock_msg, i64 0, i64 0\n", deadlockArr))
	b.WriteString(fmt.Sprintf("\t%%n = call i64 @nolang_write(i32 2, i8* %%p, i64 %d)\n", len(deadlockMsg)+1))
	b.WriteString("\tcall void @llvm.trap()\n")
	b.WriteString("\tunreachable\n}\n")

	// The nesting-limit abort. Coroutine frames live on the heap, so there is
	// no hardware stack to overflow; what can grow without bound is the CHAIN
	// of tasks a recursively spawning coroutine creates. emitSpawnDepthCheck
	// calls this before allocating the child task.
	depthArr := len(depthMsg) + 2
	b.WriteString(fmt.Sprintf("@nolang_depth_msg = private unnamed_addr constant [%d x i8] c\"%s\\0A\\00\"\n",
		depthArr, depthMsg))
	b.WriteString("define void @nolang_depth_abort() {\n")
	b.WriteString("entry:\n")
	b.WriteString(fmt.Sprintf("\t%%p = getelementptr inbounds [%[1]d x i8], [%[1]d x i8]* @nolang_depth_msg, i64 0, i64 0\n", depthArr))
	b.WriteString(fmt.Sprintf("\t%%n = call i64 @nolang_write(i32 2, i8* %%p, i64 %d)\n", len(depthMsg)+1))
	b.WriteString("\tcall void @llvm.trap()\n")
	b.WriteString("\tunreachable\n}\n")

	if c.usesJoinSet {
		// ---- join-set runtime ---------------------------------------------------
		// Root frames (plain top-level main — no @nolang_current_task) live in the
		// fixed globals below. A running TASK gets its own heap frame chained off
		// %task.join_top: a cooperative suspend inside an `awy` group must not let
		// another task pop this task's frame. Both paths share @nolang_join_reap.
		b.WriteString("define void @nolang_join_reap(i32 %n, i64* %slots) {\n")
		b.WriteString("entry:\n")
		b.WriteString("\tbr label %loop\n")
		b.WriteString("loop:\n")
		b.WriteString("\t%i = phi i32 [ 0, %entry ], [ %i1, %body ]\n")
		b.WriteString("\t%more = icmp slt i32 %i, %n\n")
		b.WriteString("\tbr i1 %more, label %body, label %end\n")
		b.WriteString("body:\n")
		b.WriteString("\t%slot = getelementptr inbounds i64, i64* %slots, i32 %i\n")
		b.WriteString("\t%h = load i64, i64* %slot\n")
		b.WriteString("\t%hp = inttoptr i64 %h to i8*\n")
		b.WriteString("\tcall void @nolang_async_drain_until(i8* %hp)\n")
		b.WriteString("\tcall void @nolang_task_retire(i8* %hp)\n")
		b.WriteString("\t%i1 = add i32 %i, 1\n")
		b.WriteString("\tbr label %loop\n")
		b.WriteString("end:\n")
		b.WriteString("\tret void\n}\n")

		b.WriteString("define void @nolang_join_enter() {\n")
		b.WriteString("entry:\n")
		b.WriteString("\t%t = load i8*, i8** @nolang_current_task\n")
		b.WriteString("\t%isnull = icmp eq i8* %t, null\n")
		b.WriteString("\tbr i1 %isnull, label %root, label %task\n")
		b.WriteString("root:\n")
		b.WriteString("\t%rsp = load i32, i32* @nolang_join_sp\n")
		b.WriteString(fmt.Sprintf("\t%%rfull = icmp sge i32 %%rsp, %d\n", joinMaxFrames))
		b.WriteString("\tbr i1 %rfull, label %rbad, label %rok\n")
		b.WriteString("rbad:\n")
		b.WriteString("\tcall void @nolang_join_abort()\n")
		b.WriteString("\tunreachable\n")
		b.WriteString("rok:\n")
		b.WriteString("\t%rnp = getelementptr inbounds [" + itoaI(joinMaxFrames) + " x i32], [" + itoaI(joinMaxFrames) + " x i32]* @nolang_join_n, i32 0, i32 %rsp\n")
		b.WriteString("\tstore i32 0, i32* %rnp\n")
		b.WriteString("\t%rsp1 = add i32 %rsp, 1\n")
		b.WriteString("\tstore i32 %rsp1, i32* @nolang_join_sp\n")
		b.WriteString("\tret void\n")
		b.WriteString("task:\n")
		b.WriteString("\t%tt = bitcast i8* %t to %task*\n")
		b.WriteString("\t%tp = getelementptr inbounds %task, %task* %tt, i32 0, i32 10\n")
		b.WriteString("\t%prev = load i8*, i8** %tp\n")
		b.WriteString("\t%pnull = icmp eq i8* %prev, null\n")
		b.WriteString("\tbr i1 %pnull, label %d0, label %dp\n")
		b.WriteString("d0:\n")
		b.WriteString("\tbr label %alloc\n")
		b.WriteString("dp:\n")
		b.WriteString("\t%pf = bitcast i8* %prev to %joinframe*\n")
		b.WriteString("\t%dg = getelementptr inbounds %joinframe, %joinframe* %pf, i32 0, i32 2\n")
		b.WriteString("\t%pd = load i32, i32* %dg\n")
		b.WriteString("\t%dp1 = add i32 %pd, 1\n")
		b.WriteString("\tbr label %alloc\n")
		b.WriteString("alloc:\n")
		b.WriteString("\t%d = phi i32 [ 0, %d0 ], [ %dp1, %dp ]\n")
		b.WriteString(fmt.Sprintf("\t%%dfull = icmp sge i32 %%d, %d\n", joinMaxFrames))
		b.WriteString("\tbr i1 %dfull, label %rbad, label %mk\n")
		b.WriteString("mk:\n")
		b.WriteString(fmt.Sprintf("\t%%raw = call i8* @nolang_rc_alloc(i64 %d)\n", joinFrameBytes))
		b.WriteString("\t%fr = bitcast i8* %raw to %joinframe*\n")
		b.WriteString("\t%fp0 = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 0\n")
		b.WriteString("\tstore i8* %prev, i8** %fp0\n")
		b.WriteString("\t%fp1 = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 1\n")
		b.WriteString("\tstore i32 0, i32* %fp1\n")
		b.WriteString("\t%fp2 = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 2\n")
		b.WriteString("\t%d1 = add i32 %d, 1\n")
		b.WriteString("\tstore i32 %d1, i32* %fp2\n")
		b.WriteString("\tstore i8* %raw, i8** %tp\n")
		b.WriteString("\tret void\n")
		b.WriteString("}\n")

		b.WriteString("define void @nolang_join_push(i64 %h) {\n")
		b.WriteString("entry:\n")
		b.WriteString("\t%t = load i8*, i8** @nolang_current_task\n")
		b.WriteString("\t%isnull = icmp eq i8* %t, null\n")
		b.WriteString("\tbr i1 %isnull, label %root, label %task\n")
		b.WriteString("root:\n")
		b.WriteString("\t%rsp = load i32, i32* @nolang_join_sp\n")
		b.WriteString("\t%rtop = sub i32 %rsp, 1\n")
		b.WriteString("\t%rneg = icmp slt i32 %rtop, 0\n")
		b.WriteString("\tbr i1 %rneg, label %rbad, label %rcnt\n")
		b.WriteString("rbad:\n")
		b.WriteString("\tcall void @nolang_join_abort()\n")
		b.WriteString("\tunreachable\n")
		b.WriteString("rcnt:\n")
		b.WriteString("\t%rnp = getelementptr inbounds [" + itoaI(joinMaxFrames) + " x i32], [" + itoaI(joinMaxFrames) + " x i32]* @nolang_join_n, i32 0, i32 %rtop\n")
		b.WriteString("\t%rn = load i32, i32* %rnp\n")
		b.WriteString(fmt.Sprintf("\t%%rfull = icmp sge i32 %%rn, %d\n", joinMaxHandles))
		b.WriteString("\tbr i1 %rfull, label %rbad, label %rstore\n")
		b.WriteString("rstore:\n")
		b.WriteString("\t%rrow = getelementptr inbounds [" + itoaI(joinMaxFrames) + " x [" + itoaI(joinMaxHandles) + " x i64]], [" + itoaI(joinMaxFrames) + " x [" + itoaI(joinMaxHandles) + " x i64]]* @nolang_join_h, i32 0, i32 %rtop\n")
		b.WriteString("\t%rslot = getelementptr inbounds [" + itoaI(joinMaxHandles) + " x i64], [" + itoaI(joinMaxHandles) + " x i64]* %rrow, i32 0, i32 %rn\n")
		b.WriteString("\tstore i64 %h, i64* %rslot\n")
		b.WriteString("\t%rn1 = add i32 %rn, 1\n")
		b.WriteString("\tstore i32 %rn1, i32* %rnp\n")
		b.WriteString("\tret void\n")
		b.WriteString("task:\n")
		b.WriteString("\t%tt = bitcast i8* %t to %task*\n")
		b.WriteString("\t%tp = getelementptr inbounds %task, %task* %tt, i32 0, i32 10\n")
		b.WriteString("\t%frraw = load i8*, i8** %tp\n")
		b.WriteString("\t%fnull = icmp eq i8* %frraw, null\n")
		b.WriteString("\tbr i1 %fnull, label %tbad, label %tcnt\n")
		b.WriteString("tbad:\n")
		b.WriteString("\tcall void @nolang_join_abort()\n")
		b.WriteString("\tunreachable\n")
		b.WriteString("tcnt:\n")
		b.WriteString("\t%fr = bitcast i8* %frraw to %joinframe*\n")
		b.WriteString("\t%np = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 1\n")
		b.WriteString("\t%n = load i32, i32* %np\n")
		b.WriteString(fmt.Sprintf("\t%%tfull = icmp sge i32 %%n, %d\n", joinMaxHandles))
		b.WriteString("\tbr i1 %tfull, label %tbad, label %tstore\n")
		b.WriteString("tstore:\n")
		b.WriteString("\t%tslots = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 3, i32 0\n")
		b.WriteString("\t%tslot = getelementptr inbounds i64, i64* %tslots, i32 %n\n")
		b.WriteString("\tstore i64 %h, i64* %tslot\n")
		b.WriteString("\t%n1 = add i32 %n, 1\n")
		b.WriteString("\tstore i32 %n1, i32* %np\n")
		b.WriteString("\tret void\n")
		b.WriteString("}\n")

		// @nolang_join_leave: reap BY TARGET (deadlock check), then pop. The root
		// path still uses the globals; a task pops its own chained frame and frees
		// it. A null frame in a task is a no-op (nothing to join).
		thReap := ""
		if c.usesThreads {
			thReap = "\tcall void @nolang_thjoin_reap()\n"
		}
		b.WriteString("define void @nolang_join_leave() {\n")
		b.WriteString("entry:\n")
		b.WriteString("\t%t = load i8*, i8** @nolang_current_task\n")
		b.WriteString("\t%isnull = icmp eq i8* %t, null\n")
		b.WriteString("\tbr i1 %isnull, label %root, label %task\n")
		b.WriteString("root:\n")
		b.WriteString("\t%rsp = load i32, i32* @nolang_join_sp\n")
		b.WriteString("\t%rtop = sub i32 %rsp, 1\n")
		b.WriteString("\t%rneg = icmp slt i32 %rtop, 0\n")
		b.WriteString("\tbr i1 %rneg, label %rdone, label %rcnt\n")
		b.WriteString("rdone:\n")
		b.WriteString(thReap)
		b.WriteString("\tret void\n")
		b.WriteString("rcnt:\n")
		b.WriteString("\t%rnp = getelementptr inbounds [" + itoaI(joinMaxFrames) + " x i32], [" + itoaI(joinMaxFrames) + " x i32]* @nolang_join_n, i32 0, i32 %rtop\n")
		b.WriteString("\t%rn = load i32, i32* %rnp\n")
		b.WriteString("\t%rrow = getelementptr inbounds [" + itoaI(joinMaxFrames) + " x [" + itoaI(joinMaxHandles) + " x i64]], [" + itoaI(joinMaxFrames) + " x [" + itoaI(joinMaxHandles) + " x i64]]* @nolang_join_h, i32 0, i32 %rtop\n")
		b.WriteString("\t%rslots = getelementptr inbounds [" + itoaI(joinMaxHandles) + " x i64], [" + itoaI(joinMaxHandles) + " x i64]* %rrow, i32 0, i32 0\n")
		b.WriteString("\tcall void @nolang_join_reap(i32 %rn, i64* %rslots)\n")
		b.WriteString("\tstore i32 %rtop, i32* @nolang_join_sp\n")
		b.WriteString(thReap)
		b.WriteString("\tret void\n")
		b.WriteString("task:\n")
		b.WriteString("\t%tt = bitcast i8* %t to %task*\n")
		b.WriteString("\t%tp = getelementptr inbounds %task, %task* %tt, i32 0, i32 10\n")
		b.WriteString("\t%frraw = load i8*, i8** %tp\n")
		b.WriteString("\t%fnull = icmp eq i8* %frraw, null\n")
		b.WriteString("\tbr i1 %fnull, label %tdone, label %tcnt\n")
		b.WriteString("tdone:\n")
		b.WriteString(thReap)
		b.WriteString("\tret void\n")
		b.WriteString("tcnt:\n")
		b.WriteString("\t%fr = bitcast i8* %frraw to %joinframe*\n")
		b.WriteString("\t%np = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 1\n")
		b.WriteString("\t%n = load i32, i32* %np\n")
		b.WriteString("\t%tslots = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 3, i32 0\n")
		b.WriteString("\tcall void @nolang_join_reap(i32 %n, i64* %tslots)\n")
		b.WriteString("\t%jpp = getelementptr inbounds %joinframe, %joinframe* %fr, i32 0, i32 0\n")
		b.WriteString("\t%jprev = load i8*, i8** %jpp\n")
		b.WriteString("\tstore i8* %jprev, i8** %tp\n")
		b.WriteString("\tcall void @nolang_free(i8* %frraw)\n")
		b.WriteString(thReap)
		b.WriteString("\tret void\n")
		b.WriteString("}\n")

		// Overflow diagnostic (shared by root and task paths).
		b.WriteString("define void @nolang_join_abort() {\n")
		b.WriteString("entry:\n")
		b.WriteString(fmt.Sprintf("\t%%p = getelementptr inbounds [%[1]d x i8], [%[1]d x i8]* @nolang_join_msg, i64 0, i64 0\n", len(joinMsg)+2))
		b.WriteString(fmt.Sprintf("\t%%n = call i64 @nolang_write(i32 2, i8* %%p, i64 %d)\n", len(joinMsg)+1))
		b.WriteString("\tcall void @llvm.trap()\n")
		b.WriteString("\tunreachable\n}\n")
	}

	c.extraGlobals = append(c.extraGlobals, b.String())
}

// itoaI is a small int-to-decimal helper for LLVM array type sizes emitted by
// the join-set runtime. It lives here (not hir's itoa, which is unexported).
func itoaI(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// emitSpawnDepthCheck inherits the logical task depth from @nolang_current_task
// and aborts when a recursive spawn would exceed maxTaskDepth. It must be
// emitted immediately BEFORE a task is allocated: the returned i32 SSA name is
// stored into %task field 8, and the trailing `sd.ok.N` label is where the
// caller's allocation code continues.
//
// Why a branch and not a `select`: selecting between a null and a non-null task
// pointer and then loading through the result is undefined even on the branch
// that was not taken. Both arms must be real blocks so the load is dominated by
// the null check.
// emitThreadRuntime declares the pthread API used by `th` and defines the
// scheduler spinlock plus a thread-creation failure reporter. Only called when
// c.usesThreads is true; modules without `th` never mention pthread at all.
//
// pthread_t is i64 on both LP64 Linux (unsigned long) and Darwin (a pointer to
// an opaque struct): both are 8 bytes passed in one integer register, so the
// same declaration works on both platforms.
func (c *codegen) emitThreadRuntime() {
	if !c.usesThreads {
		return
	}
	c.decl("declare i32 @pthread_create(i64*, i8*, i8* (i8*)*, i8*)")
	c.decl("declare i32 @pthread_join(i64, i8**)")
	c.decl("declare i32 @sched_yield()")
	c.decl("declare i8* @realloc(i8*, i64)")

	var b strings.Builder
	b.WriteString(`
define void @nolang_sched_lock_acquire() {
entry:
  br label %spin
spin:
  %cas = cmpxchg i32* @nolang_sched_lock, i32 0, i32 1 seq_cst seq_cst
  %won = extractvalue { i32, i1 } %cas, 1
  br i1 %won, label %done, label %wait
wait:
  call i32 @sched_yield()
  br label %spin
done:
  ret void
}

define void @nolang_sched_lock_release() {
  store atomic i32 0, i32* @nolang_sched_lock seq_cst, align 4
  ret void
}

define i64 @nolang_active_threads_inc() {
  %old = atomicrmw add i64* @nolang_active_threads, i64 1 seq_cst
  ret i64 %old
}

define i64 @nolang_active_threads_dec() {
  %old = atomicrmw sub i64* @nolang_active_threads, i64 1 seq_cst
  ret i64 %old
}

@nolang_msg_thread_create = private unnamed_addr constant [49 x i8] c"nolang: pthread_create failed (OS thread limit)\0A\00"

define void @nolang_thread_abort() {
  call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([49 x i8], [49 x i8]* @nolang_msg_thread_create, i64 0, i64 0), i64 48)
  call void @nolang_deadlock_abort()
  unreachable
}

@nolang_msg_thread_join = private unnamed_addr constant [29 x i8] c"nolang: pthread_join failed\0A\00"

define void @nolang_thread_join_abort() {
  call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([29 x i8], [29 x i8]* @nolang_msg_thread_join, i64 0, i64 0), i64 28)
  call void @llvm.trap()
  unreachable
}
`)
	// Dedicated overflow reporter: @nolang_join_abort is gated on
	// c.usesJoinSet (control-flow-arm `co` spawns), which is false for a
	// program with only static `th` spawns. Calling it here used to leave an
	// undefined @nolang_join_abort symbol at link time.
	thJoinMsg := "nolang: thread join-set overflow"
	fmt.Fprintf(&b, `
@nolang_thjoin_msg = private unnamed_addr constant [%d x i8] c"%s\0A\00"
define void @nolang_thjoin_abort() {
entry:
  %%p = getelementptr inbounds [%[1]d x i8], [%[1]d x i8]* @nolang_thjoin_msg, i64 0, i64 0
  %%n = call i64 @nolang_write(i32 2, i8* %%p, i64 %[3]d)
  call void @llvm.trap()
  unreachable
}
`, len(thJoinMsg)+2, thJoinMsg, len(thJoinMsg)+1)
	// TLS join-set for `th` spawns inside control-flow arms (loops/if/match),
	// where a static per-spawn handle binding cannot survive cross-iteration
	// rebinding. pthread_t values are NOT coroutine task handles, so they must
	// never enter @nolang_join_h (which @nolang_join_leave drains as tasks).
	// `__join-leave` calls @nolang_thjoin_reap to pthread_join every recorded
	// thread at the group tail.
	//
	// The handle buffer grows on demand (initial 64, then doubling) via
	// @realloc, so a group may spawn more than a fixed 1024 threads without
	// tripping the old static-table overflow trap. The buffer is thread-local
	// and kept across groups (reap only resets the stack pointer).
	fmt.Fprintf(&b, `
@nolang_thjoin_sp = thread_local global i32 0
@nolang_thjoin_cap = thread_local global i32 0
@nolang_thjoin_h = thread_local global i64* null

define void @nolang_thjoin_push(i64 %%h) {
entry:
  %%sp = load i32, i32* @nolang_thjoin_sp
  %%cap = load i32, i32* @nolang_thjoin_cap
  %%need = icmp sge i32 %%sp, %%cap
  br i1 %%need, label %%grow, label %%store
grow:
  %%cap0 = icmp eq i32 %%cap, 0
  %%doubled = mul i32 %%cap, 2
  %%ncap = select i1 %%cap0, i32 64, i32 %%doubled
  %%ncap64 = zext i32 %%ncap to i64
  %%bytes = mul i64 %%ncap64, 8
  %%old = load i64*, i64** @nolang_thjoin_h
  %%old8 = bitcast i64* %%old to i8*
  %%new8 = call i8* @realloc(i8* %%old8, i64 %%bytes)
  %%oom = icmp eq i8* %%new8, null
  br i1 %%oom, label %%bad, label %%grown
grown:
  %%new = bitcast i8* %%new8 to i64*
  store i64* %%new, i64** @nolang_thjoin_h
  store i32 %%ncap, i32* @nolang_thjoin_cap
  br label %%store
bad:
  call void @nolang_thjoin_abort()
  unreachable
store:
  %%arr = load i64*, i64** @nolang_thjoin_h
  %%p = getelementptr inbounds i64, i64* %%arr, i32 %%sp
  store i64 %%h, i64* %%p
  %%sp1 = add i32 %%sp, 1
  store i32 %%sp1, i32* @nolang_thjoin_sp
  ret void
}

define void @nolang_thjoin_reap() {
entry:
  br label %%loop
loop:
  %%i = phi i32 [ 0, %%entry ], [ %%i1, %%next ]
  %%sp = load i32, i32* @nolang_thjoin_sp
  %%more = icmp slt i32 %%i, %%sp
  br i1 %%more, label %%body, label %%done
body:
  %%arr = load i64*, i64** @nolang_thjoin_h
  %%p = getelementptr inbounds i64, i64* %%arr, i32 %%i
  %%h = load i64, i64* %%p
  %%rc = call i32 @pthread_join(i64 %%h, i8** null)
  %%bad = icmp ne i32 %%rc, 0
  br i1 %%bad, label %%fail, label %%next
fail:
  call void @nolang_thread_join_abort()
  unreachable
next:
  %%i1 = add i32 %%i, 1
  br label %%loop
done:
  store i32 0, i32* @nolang_thjoin_sp
  ret void
}
`)
	c.extraGlobals = append(c.extraGlobals, b.String())
}

// threadWrapperFor returns (generating if necessary) the LLVM name of the
// thread_wrapper.N entry point passed to pthread_create. Its single argument is
// a heap `{ i8* args_struct, i64 deadline_ms }` pair, where args_struct is
// `{ self_or_null, arg0_ptr, ... }` produced by packAsyncArgs(..., true). The
// wrapper publishes the thread-local deadline, calls the plain (non-`-async`)
// target with the exact MIR call ABI (borrowed receiver first, scalars by value,
// aggregates by pointer, NO result pointer), frees the spawn-boundary copies,
// decrements @nolang_active_threads, and returns null.
func (c *codegen) threadWrapperFor(calleeName, targetName string, argTypes []string, argKinds []string, isMethod bool, selfLT string) string {
	if w, ok := c.threadWrappers[calleeName]; ok {
		return w
	}
	c.threadWrapperSeq++
	wname := fmt.Sprintf("thread_wrapper.%d", c.threadWrapperSeq)
	numFields := len(argTypes) + 1
	argsTypeStr := "{ "
	for i := 0; i < numFields; i++ {
		if i > 0 {
			argsTypeStr += ", "
		}
		argsTypeStr += "i8*"
	}
	argsTypeStr += " }"

	var b strings.Builder
	fmt.Fprintf(&b, "define i8* @%s(i8* %%ta_ptr) {\n", wname)
	b.WriteString("entry:\n")
	b.WriteString("\tstore i1 true, i1* @nolang_in_th_thread\n")
	b.WriteString("\t%ta.typed = bitcast i8* %ta_ptr to { i8*, i64 }*\n")
	b.WriteString("\t%to.gep = getelementptr inbounds { i8*, i64 }, { i8*, i64 }* %ta.typed, i32 0, i32 1\n")
	b.WriteString("\t%to.dl = load i64, i64* %to.gep\n")
	b.WriteString("\tstore i64 %to.dl, i64* @nolang_process_deadline_ms\n")
	b.WriteString("\t%args.ptr.gep = getelementptr inbounds { i8*, i64 }, { i8*, i64 }* %ta.typed, i32 0, i32 0\n")
	b.WriteString("\t%args.i8 = load i8*, i8** %args.ptr.gep\n")
	fmt.Fprintf(&b, "\t%%args.typed = bitcast i8* %%args.i8 to %s*\n", argsTypeStr)
	var callArgs []string
	if isMethod {
		fmt.Fprintf(&b, "\t%%self.gep = getelementptr inbounds %s, %s* %%args.typed, i32 0, i32 0\n", argsTypeStr, argsTypeStr)
		b.WriteString("\t%self.ptr = load i8*, i8** %self.gep\n")
		fmt.Fprintf(&b, "\t%%self.typed = bitcast i8* %%self.ptr to %s*\n", selfLT)
		callArgs = append(callArgs, fmt.Sprintf("%s* %%self.typed", selfLT))
	}
	for i, at := range argTypes {
		fmt.Fprintf(&b, "\t%%warg.%d.gep = getelementptr inbounds %s, %s* %%args.typed, i32 0, i32 %d\n", i, argsTypeStr, argsTypeStr, i+1)
		fmt.Fprintf(&b, "\t%%warg.%d.ptr = load i8*, i8** %%warg.%d.gep\n", i, i)
		fmt.Fprintf(&b, "\t%%warg.%d.typed = bitcast i8* %%warg.%d.ptr to %s*\n", i, i, at)
		if isScalarLLVM(at) {
			fmt.Fprintf(&b, "\t%%warg.%d.val = load %s, %s* %%warg.%d.typed\n", i, at, at, i)
			callArgs = append(callArgs, fmt.Sprintf("%s %%warg.%d.val", at, i))
		} else {
			callArgs = append(callArgs, fmt.Sprintf("%s* %%warg.%d.typed", at, i))
		}
	}
	fmt.Fprintf(&b, "\tcall void @%s(%s)\n", targetName, strings.Join(callArgs, ", "))
	// Mirror of asyncWrapperFor's w_free: release the spawn-boundary payload
	// and container for every argument, then the args struct and the pair.
	// Field 0 (the borrowed receiver / null) is never freed here.
	for i, at := range argTypes {
		fmt.Fprintf(&b, "\t%%f.%d.gep = getelementptr inbounds %s, %s* %%args.typed, i32 0, i32 %d\n", i, argsTypeStr, argsTypeStr, i+1)
		fmt.Fprintf(&b, "\t%%f.%d.ptr = load i8*, i8** %%f.%d.gep\n", i, i)
		kind := ""
		if i < len(argKinds) {
			kind = argKinds[i]
		}
		if (kind == "str" && at == "%str-long") || (kind == "vec" && at == "%vec") {
			fmt.Fprintf(&b, "\t%%f.%d.typed = bitcast i8* %%f.%d.ptr to %s*\n", i, i, at)
			fmt.Fprintf(&b, "\t%%f.%d.desc = load %s, %s* %%f.%d.typed\n", i, at, at, i)
			fmt.Fprintf(&b, "\tcall void @%s_free(%s %%f.%d.desc)\n", kind, at, i)
		}
		if kind == "struct" {
			if key := c.structKeyOfLLVM(at); key != "" &&
				(c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)) {
				fmt.Fprintf(&b, "\t%%f.%d.typed = bitcast i8* %%f.%d.ptr to %s*\n", i, i, at)
				c.emitStructDropHelper(at, key)
				fmt.Fprintf(&b, "\tcall void @%s(%s* %%f.%d.typed)\n", structDropName(at), at, i)
			}
		}
		fmt.Fprintf(&b, "\tcall void @nolang_free(i8* %%f.%d.ptr)\n", i)
	}
	b.WriteString("\tcall void @nolang_free(i8* %args.i8)\n")
	b.WriteString("\tcall void @nolang_free(i8* %ta_ptr)\n")
	b.WriteString("\tcall i64 @nolang_active_threads_dec()\n")
	b.WriteString("\tstore i1 false, i1* @nolang_in_th_thread\n")
	b.WriteString("\tret i8* null\n}\n\n")
	c.extraGlobals = append(c.extraGlobals, b.String())
	c.threadWrappers[calleeName] = wname
	return wname
}

// emitThreadRun emits caller code for OpThreadRun: pack the spawn-boundary
// arguments with packAsyncArgs, wrap them with the timeout, publish a thread
// entry, and create a real OS thread via pthread_create. The resulting i64
// pthread_t handle is consumed by OpThreadJoin at the group tail.
func (c *codegen) emitThreadRun(f *Function, inst *Inst) error {
	calleeName := inst.Sym
	if calleeName == "" {
		return c.failAbort(inst, codegenTraceID, "OpThreadRun: missing callee")
	}
	cid, ok := c.mod.FuncByName[calleeName]
	if !ok {
		return c.failAbort(inst, codegenTraceID, "OpThreadRun: unknown callee %q", calleeName)
	}
	cf := c.mod.Func(cid)
	targetName := c.fname[cid]
	// An `-async` clone that is a real coroutine runs on this OS thread's own
	// TLS scheduler: hand a %task to the child thread, which publishes its
	// %sched as owner_sched, enqueues the task and drains its local queue until
	// the root task completes. Plain targets keep the direct-call ABI.
	if cf.Coro != nil {
		taskI8, err := c.emitBuildCoroTask(f, inst, cid, cf, calleeName, false)
		if err != nil {
			return err
		}
		return c.emitThreadCreate(f, inst, taskI8, c.threadWrapperForCoro(calleeName))
	}
	argsI8, argTypes, argKinds, _, resLTs, err := c.packAsyncArgs(f, inst, cid, cf, targetName, true)
	if err != nil {
		return err
	}
	if len(resLTs) > 0 {
		return c.failAbort(inst, codegenTraceID, "th target %s returns a value, which is not supported", cf.Name)
	}
	isMethod := cf.IsMethod && len(cf.ResultParams) > 0
	selfLT := ""
	if isMethod {
		selfLT, _ = c.ptypeIn(cid, cf.ResultParams[0])
		if selfLT == "" || selfLT == "void" {
			return c.failAbort(inst, codegenTraceID, "th method %s: cannot resolve receiver type", cf.Name)
		}
	}
	wrapperName := c.threadWrapperFor(calleeName, targetName, argTypes, argKinds, isMethod, selfLT)
	return c.emitThreadCreate(f, inst, argsI8, wrapperName)
}

// emitThreadCreate packs the payload (plain args struct or coroutine %task)
// with the per-spawn timeout and calls pthread_create on the wrapper.
func (c *codegen) emitThreadCreate(f *Function, inst *Inst, payloadI8, wrapperName string) error {
	c.loadSeq++
	taBuf := fmt.Sprintf("%%thrun.ta.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 16)\n", taBuf)
	c.loadSeq++
	taT := fmt.Sprintf("%%thrun.ta.t.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to { i8*, i64 }*\n", taT, taBuf)
	c.loadSeq++
	f0 := fmt.Sprintf("%%thrun.f0.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds { i8*, i64 }, { i8*, i64 }* %s, i32 0, i32 0\n", f0, taT)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", payloadI8, f0)
	c.loadSeq++
	f1 := fmt.Sprintf("%%thrun.f1.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds { i8*, i64 }, { i8*, i64 }* %s, i32 0, i32 1\n", f1, taT)
	if inst.Int > 0 {
		c.loadSeq++
		now := fmt.Sprintf("%%thrun.now.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call i64 @nolang.now_ms()\n", now)
		c.loadSeq++
		dl := fmt.Sprintf("%%thrun.dl.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = add i64 %s, %d\n", dl, now, inst.Int)
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", dl, f1)
	} else {
		fmt.Fprintf(c.sb, "  store i64 0, i64* %s\n", f1)
	}

	// Count the thread BEFORE pthread_create so the scheduler's deadlock check
	// sees a live peer even before the OS has scheduled the new thread.
	c.sb.WriteString("  call i64 @nolang_active_threads_inc()\n")
	c.loadSeq++
	tidSlot := fmt.Sprintf("%%thrun.tid.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca i64\n", tidSlot)
	c.loadSeq++
	rc := fmt.Sprintf("%%thrun.rc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i32 @pthread_create(i64* %s, i8* null, i8* (i8*)* @%s, i8* %s)\n", rc, tidSlot, wrapperName, taBuf)
	c.loadSeq++
	bad := fmt.Sprintf("%%thrun.bad.%d", c.loadSeq)
	failBlk := fmt.Sprintf("thrun.fail.%d", c.loadSeq)
	okBlk := fmt.Sprintf("thrun.ok.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp ne i32 %s, 0\n", bad, rc)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", bad, failBlk, okBlk)
	fmt.Fprintf(c.sb, "%s:\n", failBlk)
	c.sb.WriteString("  call i64 @nolang_active_threads_dec()\n")
	c.sb.WriteString("  call void @nolang_thread_abort()\n")
	c.sb.WriteString("  unreachable\n")
	fmt.Fprintf(c.sb, "%s:\n", okBlk)
	c.loadSeq++
	tid := fmt.Sprintf("%%thrun.tidv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", tid, tidSlot)
	slot := c.valSlot[inst.Dst]
	if slot == "" {
		return c.failAbort(inst, codegenTraceID, "OpThreadRun: no slot for destination")
	}
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", tid, slot)
	return nil
}

// emitThreadJoin blocks until the OS thread named by inst.Args[0] exits. The
// thread wrapper has already released its arg frame and decremented
// @nolang_active_threads by the time pthread_join returns.
func (c *codegen) emitThreadJoin(f *Function, inst *Inst) error {
	if len(inst.Args) == 0 {
		return c.failAbort(inst, codegenTraceID, "OpThreadJoin: missing handle")
	}
	lt, hreg := c.loadVal(inst.Args[0])
	if lt != "i64" {
		return c.failAbort(inst, codegenTraceID, "OpThreadJoin: handle is %s, want i64", lt)
	}
	c.loadSeq++
	rc := fmt.Sprintf("%%thjoin.rc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i32 @pthread_join(i64 %s, i8** null)\n", rc, hreg)
	c.loadSeq++
	bad := fmt.Sprintf("%%thjoin.bad.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp ne i32 %s, 0\n", bad, rc)
	ok := fmt.Sprintf("thjoin.ok.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", bad, "thjoin.fail."+strconv.Itoa(c.loadSeq), ok)
	fmt.Fprintf(c.sb, "thjoin.fail.%d:\n", c.loadSeq)
	c.sb.WriteString("  call void @nolang_thread_join_abort()\n")
	c.sb.WriteString("  unreachable\n")
	fmt.Fprintf(c.sb, "%s:\n", ok)
	if slot := c.valSlot[inst.Dst]; slot != "" {
		fmt.Fprintf(c.sb, "  store i64 0, i64* %s\n", slot)
	}
	return nil
}

func (c *codegen) emitSpawnDepthCheck() string {
	n := c.loadSeq
	cur := fmt.Sprintf("%%sd.cur.%d", n)
	null := fmt.Sprintf("%%sd.null.%d", n)
	root := fmt.Sprintf("sd.root.%d", n)
	nest := fmt.Sprintf("sd.nest.%d", n)
	join := fmt.Sprintf("sd.join.%d", n)
	depth := fmt.Sprintf("%%sd.depth.%d", n)
	over := fmt.Sprintf("%%sd.over.%d", n)
	bad := fmt.Sprintf("sd.bad.%d", n)
	ok := fmt.Sprintf("sd.ok.%d", n)

	fmt.Fprintf(c.sb, "  %s = load i8*, i8** @nolang_current_task\n", cur)
	fmt.Fprintf(c.sb, "  %s = icmp eq i8* %s, null\n", null, cur)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", null, root, nest)
	fmt.Fprintf(c.sb, "%s:\n", root)
	fmt.Fprintf(c.sb, "  br label %%%s\n", join)
	fmt.Fprintf(c.sb, "%s:\n", nest)
	c.loadSeq++
	pt := fmt.Sprintf("%%sd.t.%d", c.loadSeq)
	c.loadSeq++
	pg := fmt.Sprintf("%%sd.g.%d", c.loadSeq)
	c.loadSeq++
	pd := fmt.Sprintf("%%sd.p.%d", c.loadSeq)
	c.loadSeq++
	p1 := fmt.Sprintf("%%sd.d.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %%task*\n", pt, cur)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 8\n", pg, pt)
	fmt.Fprintf(c.sb, "  %s = load i32, i32* %s\n", pd, pg)
	fmt.Fprintf(c.sb, "  %s = add i32 %s, 1\n", p1, pd)
	fmt.Fprintf(c.sb, "  br label %%%s\n", join)
	fmt.Fprintf(c.sb, "%s:\n", join)
	fmt.Fprintf(c.sb, "  %s = phi i32 [ 1, %%%s ], [ %s, %%%s ]\n", depth, root, p1, nest)
	fmt.Fprintf(c.sb, "  %s = icmp sgt i32 %s, %d\n", over, depth, maxTaskDepth)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", over, bad, ok)
	fmt.Fprintf(c.sb, "%s:\n", bad)
	c.sb.WriteString("  call void @nolang_depth_abort()\n")
	c.sb.WriteString("  unreachable\n")
	fmt.Fprintf(c.sb, "%s:\n", ok)
	c.loadSeq++
	return depth
}

// asyncWrapperFor returns (generating if necessary) the LLVM name of the
// async_wrapper.N define that resumes an `-async` callee. The wrapper calls the
// target MIR function with the arg/result pointers packed in the args struct,
// then marks the task done. argTypes are the callee's non-result (input)
// parameter LLVM types in order; resLT is the single result type.
func (c *codegen) asyncWrapperFor(calleeName, targetName string, argTypes []string, argKinds []string, resLT string, resLTs []string, isMethod bool, selfLT string, hasResult bool) string {
	if w, ok := c.asyncWrappers[calleeName]; ok {
		return w
	}
	c.asyncWrapperSeq++
	n := c.asyncWrapperSeq
	wname := fmt.Sprintf("async_wrapper.%d", n)

	numFields := len(argTypes) + 1
	argsTypeStr := "{ "
	for i := 0; i < numFields; i++ {
		if i > 0 {
			argsTypeStr += ", "
		}
		argsTypeStr += "i8*"
	}
	argsTypeStr += " }"

	var b strings.Builder
	fmt.Fprintf(&b, "define void @%s(i8* %%task_ptr) {\n", wname)
	b.WriteString("entry:\n")
	b.WriteString("\t%t = bitcast i8* %task_ptr to %task*\n")
	// Guard: already done -> skip (event loop may re-schedule a finished task).
	b.WriteString("\t%done.gep = getelementptr inbounds %task, %task* %t, i32 0, i32 2\n")
	b.WriteString("\t%done.i8p = bitcast i1* %done.gep to i8*\n")
	b.WriteString("\t%done.v8 = load atomic i8, i8* %done.i8p seq_cst, align 1\n")
	b.WriteString("\t%done.val = icmp ne i8 %done.v8, 0\n")
	b.WriteString("\tbr i1 %done.val, label %w_exit, label %w_can\n")
	// Cancelled -> mark done and skip (graceful abort).
	b.WriteString("w_can:\n")
	b.WriteString("\t%can.gep = getelementptr inbounds %task, %task* %t, i32 0, i32 3\n")
	b.WriteString("\t%can.val = load i1, i1* %can.gep\n")
	b.WriteString("\tbr i1 %can.val, label %w_skip, label %w_exec\n")
	b.WriteString("w_skip:\n")
	b.WriteString("\tstore atomic i8 1, i8* %done.i8p seq_cst, align 1\n")
	b.WriteString("\tbr label %w_free\n")
	// Execute: read args struct from data field, call target, set done.
	b.WriteString("w_exec:\n")
	b.WriteString("\t%data.gep = getelementptr inbounds %task, %task* %t, i32 0, i32 1\n")
	b.WriteString("\t%data.i64 = load i64, i64* %data.gep\n")
	b.WriteString("\t%data.i8 = inttoptr i64 %data.i64 to i8*\n")
	fmt.Fprintf(&b, "\t%%args.typed = bitcast i8* %%data.i8 to %s*\n", argsTypeStr)
	// result ptr (args field 0); a method with no explicit result has no
	// result pointer and the wrapper passes none.
	if hasResult {
		fmt.Fprintf(&b, "\t%%result.ptr.gep = getelementptr inbounds %s, %s* %%args.typed, i32 0, i32 0\n", argsTypeStr, argsTypeStr)
		b.WriteString("\t%result.ptr = load i8*, i8** %result.ptr.gep\n")
		if len(resLTs) <= 1 {
			fmt.Fprintf(&b, "\t%%result.typed = bitcast i8* %%result.ptr to %s*\n", resLT)
		}
	}
	var callArgs []string
	// Method self: a borrowed out-pointer carried in task.self_ptr (field 12).
	// It is the caller's storage, so mutations are in place and the wrapper
	// must never free it.
	if isMethod {
		b.WriteString("\t%self.gep = getelementptr inbounds %task, %task* %t, i32 0, i32 12\n")
		b.WriteString("\t%self.ptr = load i8*, i8** %self.gep\n")
		fmt.Fprintf(&b, "\t%%self.typed = bitcast i8* %%self.ptr to %s*\n", selfLT)
		callArgs = append(callArgs, fmt.Sprintf("%s* %%self.typed", selfLT))
	}
	for i, at := range argTypes {
		fmt.Fprintf(&b, "\t%%warg.%d.gep = getelementptr inbounds %s, %s* %%args.typed, i32 0, i32 %d\n", i, argsTypeStr, argsTypeStr, i+1)
		fmt.Fprintf(&b, "\t%%warg.%d.ptr = load i8*, i8** %%warg.%d.gep\n", i, i)
		fmt.Fprintf(&b, "\t%%warg.%d.typed = bitcast i8* %%warg.%d.ptr to %s*\n", i, i, at)
		// Honor the MIR call ABI: scalar (non-pointer) parameters are passed BY
		// VALUE, every aggregate/owned parameter is passed BY POINTER. The args
		// struct stores an i8* to a heap copy; for scalars we load the value and
		// pass it directly, matching how emitCallBody lowers a normal call.
		if isScalarLLVM(at) {
			fmt.Fprintf(&b, "\t%%warg.%d.val = load %s, %s* %%warg.%d.typed\n", i, at, at, i)
			callArgs = append(callArgs, fmt.Sprintf("%s %%warg.%d.val", at, i))
		} else {
			callArgs = append(callArgs, fmt.Sprintf("%s* %%warg.%d.typed", at, i))
		}
	}
	if hasResult {
		if len(resLTs) > 1 {
			offs, _ := c.asyncResLayout(resLTs)
			for i, lt := range resLTs {
				fmt.Fprintf(&b, "\t%%result.rp.%d = getelementptr i8, i8* %%result.ptr, i64 %d\n", i, offs[i])
				fmt.Fprintf(&b, "\t%%result.rt.%d = bitcast i8* %%result.rp.%d to %s*\n", i, i, lt)
				callArgs = append(callArgs, fmt.Sprintf("%s* %%result.rt.%d", lt, i))
			}
		} else {
			callArgs = append(callArgs, fmt.Sprintf("%s* %%result.typed", resLT))
		}
	}
	fmt.Fprintf(&b, "\tcall void @%s(%s)\n", targetName, strings.Join(callArgs, ", "))
	b.WriteString("\tstore atomic i8 1, i8* %done.i8p seq_cst, align 1\n")
	b.WriteString("\tbr label %w_free\n")
	// w_free: release the per-argument heap buffers. Reached from BOTH w_exec
	// and w_skip, so a cancelled task no longer leaks its argbufs (the skip
	// path used to branch straight to w_exit, stranding every buffer that
	// emitAsyncRun had malloc'd). The args struct is re-read from %t here
	// because a value defined in w_exec does not dominate w_skip.
	//
	// Two frees per argument:
	//
	//  1. the PAYLOAD — the spawn-boundary deep copy emitAsyncRun made for the
	//     arguments asyncArgKinds classified as "str"/"vec". The target never
	//     takes ownership of a parameter's payload (emitMove clones on a
	//     param -> result move, and vec.push deep-copies), so after the call
	//     the copy is dead and must be released here or it leaks. @str_free and
	//     @vec_free both skip cap == 0, which is what makes this safe for a
	//     copy that came out empty.
	//  2. the CONTAINER — the malloc'd per-arg buffer itself.
	//
	// Arguments with no kind ("") are copied by value into their container and
	// own nothing, so only the container is freed — exactly the old behaviour.
	b.WriteString("w_free:\n")
	b.WriteString("\t%f.dgep = getelementptr inbounds %task, %task* %t, i32 0, i32 1\n")
	b.WriteString("\t%f.di64 = load i64, i64* %f.dgep\n")
	b.WriteString("\t%f.di8 = inttoptr i64 %f.di64 to i8*\n")
	fmt.Fprintf(&b, "\t%%f.args = bitcast i8* %%f.di8 to %s*\n", argsTypeStr)
	for i, at := range argTypes {
		fmt.Fprintf(&b, "\t%%f.%d.gep = getelementptr inbounds %s, %s* %%f.args, i32 0, i32 %d\n", i, argsTypeStr, argsTypeStr, i+1)
		fmt.Fprintf(&b, "\t%%f.%d.ptr = load i8*, i8** %%f.%d.gep\n", i, i)
		kind := ""
		if i < len(argKinds) {
			kind = argKinds[i]
		}
		// The payload free is emitted only when the container really holds the
		// descriptor the helper takes — the same guard the clone side applies,
		// so the two can never disagree and the IR stays well-typed.
		if (kind == "str" && at == "%str-long") || (kind == "vec" && at == "%vec") {
			fmt.Fprintf(&b, "\t%%f.%d.typed = bitcast i8* %%f.%d.ptr to %s*\n", i, i, at)
			fmt.Fprintf(&b, "\t%%f.%d.desc = load %s, %s* %%f.%d.typed\n", i, at, at, i)
			fmt.Fprintf(&b, "\tcall void @%s_free(%s %%f.%d.desc)\n", kind, at, i)
		}
		if kind == "struct" {
			// A heap-owning struct argbuf: free the fields with the RECURSIVE
			// destructor, then the container. This is the exact mirror of the
			// clone walk emitAsyncRun ran over the same argbuf (ptr fields
			// first, then inline leaves), so the two can never disagree about
			// which fields are owned. The guard re-resolves the key from the
			// LLVM type, the same way emitDrop does, and falls back to freeing
			// only the container if the key is unreachable.
			if key := c.structKeyOfLLVM(at); key != "" &&
				(c.mod.StructHasPtrFields(key) || c.mod.StructHasOwnedLeafFields(key)) {
				fmt.Fprintf(&b, "\t%%f.%d.typed = bitcast i8* %%f.%d.ptr to %s*\n", i, i, at)
				c.emitStructDropHelper(at, key)
				fmt.Fprintf(&b, "\tcall void @%s(%s* %%f.%d.typed)\n", structDropName(at), at, i)
			}
		}
		fmt.Fprintf(&b, "\tcall void @nolang_free(i8* %%f.%d.ptr)\n", i)
	}
	b.WriteString("\tbr label %w_exit\n")
	b.WriteString("w_exit:\n")
	b.WriteString("\tret void\n}\n\n")
	w := b.String()
	c.extraGlobals = append(c.extraGlobals, w)
	c.asyncWrappers[calleeName] = wname
	return wname
}

// coerceAsyncArg loads an async-launch argument and coerces it to the target
// parameter's declared LLVM type `plt`, returning the (type, register) pair to
// store into the args struct. The wrapper reinterprets the stored bytes as
// `plt`, so a mismatch would make the callee read garbage: notably a fixed
// stack array `[N x T]` bound to a `[]T` (%vec) parameter. The array->slice
// cases reuse the exact coercions emitCallBody applies for ordinary calls
// (heap-owned copy for trivially-copyable elements, borrow view otherwise;
// string byte view for %str-long -> []byte).
//
// The third result, `owned`, reports whether the returned descriptor already
// owns its heap block outright (cap > 0, no sharing with the caller). It is
// false for a borrowed view — cap == 0, the backing store belongs to someone
// else — and for the plain `alt == plt` passthrough, where the descriptor
// still aliases the CALLER's buffer. emitAsyncRun must deep-copy exactly the
// not-owned cases before the value escapes into a task (see asyncArgOwnedCopy).
func (c *codegen) coerceAsyncArg(av ValueID, plt string) (string, string, bool) {
	alt, areg := c.loadVal(av)
	if alt == plt {
		return alt, areg, false
	}
	if plt == "%vec" && strings.HasPrefix(alt, "[") {
		slot := c.valSlot[av]
		if slot == "" {
			// Value has no addressable slot (a pure SSA constant): spill it so
			// the coercion can take &arr[0].
			c.loadSeq++
			slot = fmt.Sprintf("%%arun.spill.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = alloca %s\n", slot, alt)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", alt, areg, alt, slot)
		}
		// vecFromArraySink now heap-copies trivially-copyable elements AND
		// deep-clones non-trivial ones (producing owned %vec). The `owned`
		// result is true whenever the clone was performed — that is, for
		// trivial types or when the element TypeID is resolvable.
		eid := c.arrayElemTypeID(av)
		return "%vec", c.vecFromArraySink(alt, slot, eid), arrayElemIsTrivial(alt) || eid != NoType
	}
	if plt == "%vec" && alt == "%str-long" {
		// string -> []byte view: %vec{ len, 0, data-as-intptr }. cap is 0 so the
		// borrowed constant data is never freed.
		l := c.strLenI64(areg)
		d := c.treg("asv.d")
		fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", d, areg)
		s2 := c.vecFromParts(l, "0", d)
		return "%vec", s2, false
	}
	return alt, areg, false
}

// arrayElemIsTrivial reports whether a fixed-array LLVM type `[N x T]` has an
// element type that vecFromArraySink copies to the heap. It MUST agree with the
// element switch in vecFromArraySink: that function returns an OWNED %vec for
// exactly these element types and a cap==0 borrow view for every other one.
func arrayElemIsTrivial(arrLT string) bool {
	i := strings.Index(arrLT, " x ")
	if i < 0 {
		return false
	}
	switch strings.TrimSuffix(arrLT[i+3:], "]") {
	case "i8", "i1", "i64", "double":
		return true
	}
	return false
}

// emitSpawnArgRetain takes the SECOND reference that makes a shared spawn
// argument safe (NOLANG-OWNERSHIP-MODEL.md §4.2 b) — the exact dual of the deep
// copy asyncArgOwnedCopy would have made. Instead of duplicating the buffer it
// bumps its refcount, so the caller's own drop and the wrapper's w_free each
// give one reference back and @nolang_free frees the block only at zero.
//
// It is emitted only when the register really carries the descriptor type the
// helper takes, mirroring the same guard on the clone side (asyncArgOwnedCopy's
// caller) so the retain and the wrapper's free can never disagree about which
// argument was shared.
//
// A borrowed VIEW (cap == 0) is deliberately not special-cased here: @str_retain
// / @vec_retain already no-op on it, and the matching @str_free / @vec_free no-op
// too, so a view that reaches this point stays balanced. In practice the gate
// never admits one — wouldDrop excludes borrow reads and slice views — but the
// helper's own guard is what keeps that from mattering.
func (c *codegen) emitSpawnArgRetain(kind, lt, areg string) {
	switch {
	case kind == "str" && lt == "%str-long":
		fmt.Fprintf(c.sb, "  call void @str_retain(%s %s)\n", lt, areg)
	case kind == "vec" && lt == "%vec":
		fmt.Fprintf(c.sb, "  call void @vec_retain(%s %s)\n", lt, areg)
	}
}

// asyncArgOwnedCopy returns an owned deep copy of an async-launch argument so
// that the spawned task never aliases the caller's binding.
//
// WHY THIS EXISTS (measured UAF). emitAsyncRun copies each argument into its
// own heap buffer as a BITWISE copy of the descriptor. For a heap-owning type
// (%str-long's {len,cap,data}, %vec's {len,cap,data-as-intptr}) that shares the
// underlying block with the caller. The target function only clones the
// argument when it RUNS — which is at `awy`, potentially long after the caller
// reassigned or went out of scope and dropped it. The task then clones from
// freed memory:
//
//	s str = 'AAAA…'
//	h = run echo-async(s)     ; argbuf shares s's block
//	s = 'BBBB…'               ; frees s's OLD block
//	v = awy h                 ; task runs, @str_clone reads freed bytes
//	print(v)                  ; prints 40 NUL instead of 40 'A'  (rc=0!)
//
// Measured on HEAD: the str form prints 40 NULs, the []i64 form prints 0, both
// with rc=0 and no diagnostic. The control (no reassignment) prints correctly,
// so the difference is exactly the early free.
//
// The copy is made AT SPAWN, before the caller can invalidate anything, which
// is what makes the argbuf safe to hand to a task that outlives the frame.
//
// `kind` is decided from the CALLEE's parameter type (see asyncArgKinds) so
// that the matching free in asyncWrapperFor is uniform across every call site
// of the same callee — the wrapper is generated once and cached.
func (c *codegen) asyncArgOwnedCopy(kind, areg string, elem TypeID) string {
	switch kind {
	case "str":
		c.loadSeq++
		tmp := fmt.Sprintf("%%arun.argcopy.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long @str_clone(%%str-long %s)\n", tmp, areg)
		return tmp
	case "vec":
		if elem != NoType {
			if fn := c.vecDeepClone(elem, 0); fn != "" {
				c.loadSeq++
				tmp := fmt.Sprintf("%%arun.argcopy.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", tmp, fn, areg)
				return tmp
			}
		}
	}
	return ""
}

// asyncArgKinds classifies a callee's parameters for the spawn-boundary
// ownership protocol. The results are indexed by argument position:
//
//	kinds[i] == "str"  the parameter is a `str`; the argbuf always holds an
//	                   owned @str_clone, and the wrapper always frees it with
//	                   @str_free
//	kinds[i] == "vec"  the parameter is a `[]T` whose element type has a
//	                   vecDeepClone helper; the argbuf always holds an owned
//	                   %vec (cap > 0), and the wrapper always frees it with
//	                   @vec_free. elems[i] is that T, used to pick the helper.
//	kinds[i] == "struct"
//	                   the parameter is a user struct that OWNS heap through
//	                   inline `str` leaves or pointer-laid-out fields; the
//	                   argbuf holds a deep copy and the wrapper frees it with
//	                   the struct destructor. keys[i] is its StructFields key,
//	                   used to pick the clone walk. A struct that owns nothing
//	                   stays "" — for it a bitwise copy IS a value copy.
//	kinds[i] == ""     anything else — nothing is cloned and nothing is freed,
//	                   exactly as before
//
// Keying on the CALLEE (not on the argument expression) is what keeps the
// clone in emitAsyncRun and the free in asyncWrapperFor in agreement: the
// wrapper is emitted once per callee and reused by every call site, so a
// per-call-site decision would let one call site clone what another did not.
// `fid` is the callee's own function ID. It is REQUIRED, not redundant with
// `cf`: every parameter type below must be resolved inside the callee (see
// localTypeOfIn), and a Function does not carry its own ID.
func (c *codegen) asyncArgKinds(fid FuncID, cf *Function) ([]string, []TypeID, []string) {
	isResult := map[ValueID]bool{}
	for _, rp := range cf.ResultParams {
		isResult[rp] = true
	}
	var kinds []string
	var elems []TypeID
	var keys []string
	for _, p := range cf.Params {
		if isResult[p] {
			continue
		}
		kind := ""
		elem := NoType
		key := ""
		if t := c.mod.Type(c.localTypeOfIn(fid, p)); t != nil {
			switch {
			case t.Kind == KindStr:
				kind = "str"
			case t.Kind == KindSlice && t.Elem != NoType && c.vecDeepClone(t.Elem, 0) != "":
				kind = "vec"
				elem = t.Elem
			case t.Kind == KindStruct:
				// Same hazard as str/vec, one level down: the argbuf is a
				// BITWISE copy of the struct, so every heap-owning field (an
				// inline `str` leaf, or a pointee) ends up shared with the
				// caller. A struct that owns nothing is a true value copy and
				// needs neither clone nor free.
				if k := c.mod.StructKeyOf(t.Raw); k != "" &&
					(c.mod.StructHasOwnedLeafFields(k) || c.mod.StructHasPtrFields(k)) {
					kind = "struct"
					key = k
				}
			}
		}
		kinds = append(kinds, kind)
		elems = append(elems, elem)
		keys = append(keys, key)
	}
	return kinds, elems, keys
}

// emitInheritDeadline stores the SPAWNER's deadline (absolute ms, 0 = none)
// into a fresh task's field 11. `#{timeout}` is set on the co statement, but
// the colorless rewrite turns every suspendable call inside that task into its
// own spawned task (run + await); without inheritance `cancelled()` inside the
// nested task reads 0 and the timeout never fires. Both task emitters
// (non-coroutine and coroutine) call this, then `__set-timeout` takes the MIN
// of inherited and requested when the spawn itself carries a timeout.
func (c *codegen) emitInheritDeadline(taskT, dlSlot string) {
	c.loadSeq++
	cur := fmt.Sprintf("%%arun.dlcur.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** @nolang_current_task\n", cur)
	c.loadSeq++
	isNull := fmt.Sprintf("%%arun.dlnull.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i8* %s, null\n", isNull, cur)
	copyL := c.label("arun.dlcopy")
	zeroL := c.label("arun.dlzero")
	joinL := c.label("arun.dljoin")
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isNull, zeroL, copyL)
	fmt.Fprintf(c.sb, "%s:\n", copyL)
	c.loadSeq++
	cast := fmt.Sprintf("%%arun.dlcast.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %%task*\n", cast, cur)
	c.loadSeq++
	gep := fmt.Sprintf("%%arun.dlgep.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 11\n", gep, cast)
	c.loadSeq++
	val := fmt.Sprintf("%%arun.dlval.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", val, gep)
	fmt.Fprintf(c.sb, "  br label %%%s\n", joinL)
	fmt.Fprintf(c.sb, "%s:\n", zeroL)
	fmt.Fprintf(c.sb, "  br label %%%s\n", joinL)
	fmt.Fprintf(c.sb, "%s:\n", joinL)
	c.loadSeq++
	final := fmt.Sprintf("%%arun.dlfinal.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = phi i64 [ %s, %%%s ], [ 0, %%%s ]\n", final, val, copyL, zeroL)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", final, dlSlot)
}

// packAsyncArgs builds the heap args struct shared by OpRun (co) and OpThreadRun
// (th): { result_ptr, arg0_ptr, ... }, with each argument deep-copied into its
// own heap buffer at the spawn boundary. Both wrappers consume this exact layout,
// so the ownership protocol (moved / retained / copied) lives in ONE place.
// asyncResLTs returns the LLVM types of a callee's EXPLICIT results (a
// method's implicit `self` is excluded: it is written through self_ptr).
func (c *codegen) asyncResLTs(cid FuncID, cf *Function) []string {
	isMethod := cf.IsMethod && len(cf.ResultParams) > 0
	skip := 0
	if isMethod {
		skip = 1
	}
	var out []string
	for i, rp := range cf.ResultParams {
		if i < skip {
			continue
		}
		lt, _ := c.ptypeIn(cid, rp)
		out = append(out, lt)
	}
	return out
}

// asyncResLayout places each multi-result value at a 16-byte aligned offset in
// one heap block. The same layout is used by the wrapper (writes), the
// synchronous await and the coroutine await (reads).
func (c *codegen) asyncResLayout(lts []string) ([]int64, int64) {
	offs := make([]int64, 0, len(lts))
	var off int64
	for _, lt := range lts {
		off = (off + 15) &^ 15
		offs = append(offs, off)
		sz := c.mallocBytesFor(lt)
		if sz < 8 {
			sz = 8
		}
		off += sz
	}
	return offs, (off + 15) &^ 15
}

func (c *codegen) packAsyncArgs(f *Function, inst *Inst, cid FuncID, cf *Function, targetName string, forThread bool) (string, []string, []string, string, []string, error) {
	isResult := map[ValueID]bool{}
	for _, rp := range cf.ResultParams {
		isResult[rp] = true
	}
	var argTypes []string
	for _, p := range cf.Params {
		if isResult[p] {
			continue
		}
		// CALLEE-SCOPED lookup (ptypeIn, not ptype): `p` is a param value of
		// `cf`, and value IDs are per-function. Resolving it against the
		// caller's LocalTypes reads an unrelated slot — in practice a
		// void-typed one — and emits `bitcast i8* ... to void*`.
		lt, _ := c.ptypeIn(cid, p)
		argTypes = append(argTypes, lt)
	}
	// Spawn-boundary ownership protocol, decided from the CALLEE so that the
	// deep copy emitted below and the free emitted inside the wrapper agree on
	// every call site (the wrapper is generated once and cached).
	argKinds, argElems, argKeys := c.asyncArgKinds(cid, cf)
	// For a METHOD the receiver is not an argument: it travels separately as a
	// borrowed out-pointer (task.self_ptr) and is mutated in place. The async
	// call's result is the first EXPLICIT result (ResultParams[1]); self is not
	// returned. resultTypeOfCallee already skips self for the same reason.
	isMethod := cf.IsMethod && len(cf.ResultParams) > 0
	resLTs := c.asyncResLTs(cid, cf)
	resLT := "i64"
	switch len(resLTs) {
	case 0:
		// no explicit result: the wrapper still needs a pointer; i64 is the
		// historical placeholder and nothing reads it.
	case 1:
		resLT = resLTs[0]
	default:
		// MULTI-RESULT: one heap block, each result at a 16-byte aligned
		// offset (asyncResLayout). resLT stays empty to mark the layout mode.
		resLT = ""
	}
	// wrapperName is chosen by the caller (co: async_wrapper, th: thread_wrapper).

	numFields := len(argTypes) + 1
	argsTypeStr := "{ "
	for i := 0; i < numFields; i++ {
		if i > 0 {
			argsTypeStr += ", "
		}
		argsTypeStr += "i8*"
	}
	argsTypeStr += " }"

	// 1. result buffer (heap), zero-initialized so an owned payload slot is valid.
	// A `th` target has no explicit result (emitThreadRun rejects one), so no
	// result buffer is allocated: field 0 carries the borrowed method receiver
	// (or null for a free function).
	resI8 := "null"
	if !forThread {
		c.loadSeq++
		resBuf := fmt.Sprintf("%%arun.resbuf.%d", c.loadSeq)
		if len(resLTs) > 1 {
			offs, total := c.asyncResLayout(resLTs)
			fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %d)\n", resBuf, total)
			for i, lt := range resLTs {
				c.loadSeq++
				rp := fmt.Sprintf("%%arun.resp.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = getelementptr i8, i8* %s, i64 %d\n", rp, resBuf, offs[i])
				c.loadSeq++
				rt := fmt.Sprintf("%%arun.rest.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", rt, rp, lt)
				fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, rt)
			}
			resI8 = resBuf
		} else {
			fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %d)\n", resBuf, c.mallocBytesFor(resLT))
			c.loadSeq++
			resBufT := fmt.Sprintf("%%arun.resbuf.t.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", resBufT, resBuf, resLT)
			fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", resLT, resLT, resBufT)
			c.loadSeq++
			resI8 = fmt.Sprintf("%%arun.resi8.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", resI8, resLT, resBufT)
		}
	}

	// 2. args struct (heap): { i8*, i8*, ... }
	c.loadSeq++
	argsStruct := fmt.Sprintf("%%arun.args.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %d)\n", argsStruct, int64(numFields)*8)
	c.loadSeq++
	argsStructT := fmt.Sprintf("%%arun.args.t.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", argsStructT, argsStruct, argsTypeStr)

	// field 0: result buffer (co), or the borrowed receiver / null (th)
	if forThread && isMethod {
		selfLT, _ := c.ptypeIn(cid, cf.ResultParams[0])
		if selfLT == "" || selfLT == "void" {
			return "", nil, nil, "", nil, c.failAbort(inst, codegenTraceID, "th method %s: cannot resolve receiver type", cf.Name)
		}
		if len(inst.Args) == 0 {
			return "", nil, nil, "", nil, c.failAbort(inst, codegenTraceID, "th method %s: missing receiver", cf.Name)
		}
		recvSlot := c.valSlot[inst.Args[0]]
		if recvSlot == "" {
			return "", nil, nil, "", nil, c.failAbort(inst, codegenTraceID,
				"th method %s: receiver must be a writable local (variable), not a temporary/projection", cf.Name)
		}
		c.loadSeq++
		selfPtr := fmt.Sprintf("%%arun.self.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", selfPtr, selfLT, recvSlot)
		resI8 = selfPtr
	}
	c.loadSeq++
	f0 := fmt.Sprintf("%%arun.f0.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", f0, argsTypeStr, argsTypeStr, argsStructT)
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", resI8, f0)

	// each arg: coerce to the PARAMETER's declared LLVM type, then copy into a
	// heap buffer and store its i8* into field i+1. The wrapper passes each
	// buffer's ADDRESS straight to the target, so the buffer's layout must
	// equal the declared parameter type. Binding the buffer to the argument
	// VALUE's type instead (a raw fixed array `[N x i64]` for a `[]i64`
	// parameter) makes the callee reinterpret the element bytes as a
	// %vec{len,cap,data} header and dereference an integer as a data pointer ->
	// SIGSEGV (async-shared-race / test-slot-rebind-unsafe family). Mirrors
	// emitCallBody's array->slice coercion.
	recvSkip := 0
	if isMethod {
		recvSkip = 1
	}
	for ai, av := range inst.Args {
		if ai < recvSkip {
			continue
		}
		i := ai - recvSkip
		plt := "i64"
		if i < len(argTypes) {
			plt = argTypes[i]
		}
		alt, areg, owned := c.coerceAsyncArg(av, plt)
		// A void argument is a LOWERING GAP, not a value: MIR cannot store a
		// void into an argbuf (LLVM has no `void*`), so emitting it produces
		// `bitcast i8* ... to void*` and clang rejects the whole module with
		// "pointers to void are invalid". Ring it here, with the callee and the
		// argument index, instead of letting a templated LLVM diagnostic be the
		// only trace. The known producer is a spawn argument whose identifier
		// bound to nothing (see parser.parseChanLoopBody's bare-arm note).
		if alt == "void" {
			return "", nil, nil, "", nil, c.failAbort(inst, codegenTraceID, "OpRun: argument %d of %s lowered to void in func %s", i, targetName, f.Name)
		}
		// SPAWN-BOUNDARY DEEP COPY. The argbuf below is a bitwise copy of the
		// descriptor, so an argument that still aliases the caller's binding
		// (or a borrow view over it) would leave the task reading a block the
		// caller is free to drop before `awy` runs — the measured UAF in
		// asyncArgOwnedCopy's comment. Copy now, while the caller is provably
		// alive, and let the wrapper free the copy (asyncWrapperFor).
		kind := ""
		if i < len(argKinds) {
			kind = argKinds[i]
		}
		// MOVED ARGUMENT (NOLANG-OWNERSHIP-MODEL.md §1.3.1). When the source is
		// provably dead at this spawn, insertDrops transfers its ownership into
		// the task instead of copying: it suppressed the source's drop and
		// recorded the value in mod.spawnArgMoves. The argbuf then holds the
		// source descriptor VERBATIM and the wrapper's existing free path
		// releases it exactly once — so the deep copy below must be skipped, or
		// the payload is leaked (drop suppressed AND a copy still made).
		//
		// The decision is READ, never recomputed: a second implementation here
		// is precisely how the clone and the suppressed drop would drift apart.
		//
		// `alt == plt` restricts the move to arguments needing no coercion
		// (coerceAsyncArg's plain passthrough). A coerced argument's descriptor
		// is not the source's, so there is nothing to transfer, and `kind != ""`
		// re-asserts the precondition insertDrops checked — the wrapper only
		// frees the payload for a classified kind.
		moved := c.mod.spawnArgMoves[av] && alt == plt && kind != ""
		// SHARED ARGUMENT (NOLANG-OWNERSHIP-MODEL.md §4.2 b). The caller keeps
		// its binding AND its drop; the spawn boundary takes a SECOND reference
		// (@str_retain / @vec_retain) that the wrapper's w_free gives back, and
		// @nolang_free frees the buffer only when both are released. This is
		// sound only because insertDrops proved the caller never writes the
		// buffer after the spawn (spawnArgWritesAfter), so the task still sees
		// the value AS OF SPAWN. Read back, never recomputed — the same
		// discipline `moved` follows, and the reason both are recorded in
		// analysis rather than derived here.
		retained := c.mod.spawnArgRetains[av] && alt == plt && kind != ""
		// Either way the argbuf holds the caller's descriptor VERBATIM and the
		// deep copy below must be skipped; a shared argument only adds the
		// retain that its second owner (the task) will release.
		share := moved || retained
		if retained {
			c.emitSpawnArgRetain(kind, alt, areg)
		}
		// structKey is non-empty only for kind == "struct". A struct is handled
		// AFTER the argbuf store (below) rather than by pre-cloning the value:
		// the field walks operate on memory, and the argbuf is already the
		// destination slot they need.
		structKey := ""
		if i < len(argKeys) {
			structKey = argKeys[i]
		}
		if !share && kind != "" && kind != "struct" && !owned {
			// Only copy when the register really carries the descriptor type
			// the helper expects. `alt` is the COERCED type; a `str` parameter
			// fed something that coerceAsyncArg did not convert (so alt is
			// still the argument's own type) must not be cloned as a %str-long,
			// or the call would be ill-typed.
			wantLT := "%str-long"
			if kind == "vec" {
				wantLT = "%vec"
			}
			if alt == wantLT {
				elem := NoType
				if i < len(argElems) {
					elem = argElems[i]
				}
				if cp := c.asyncArgOwnedCopy(kind, areg, elem); cp != "" {
					areg = cp
				}
			}
		}
		// A struct needs its SOURCE addressable: emitPtrFieldsClone resolves
		// each pointee through the source pointer (allocating one if the field
		// is NULL, exactly as emitPtrStructClone does for `b = a`). Spill the
		// value into a private slot so the walk has a stable pointer to read,
		// whatever shape the argument expression had. Only the clone walk needs
		// it, so a moved struct skips the spill too.
		srcSlot := ""
		if !share && structKey != "" && alt == plt {
			c.loadSeq++
			srcSlot = fmt.Sprintf("%%arun.srcslot.%d_%d", c.loadSeq, i)
			fmt.Fprintf(c.sb, "  %s = alloca %s\n", srcSlot, alt)
			fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", alt, areg, alt, srcSlot)
		}
		c.loadSeq++
		abuf := fmt.Sprintf("%%arun.argbuf.%d_%d", c.loadSeq, i)
		fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %d)\n", abuf, c.mallocBytesFor(alt))
		c.loadSeq++
		abufT := fmt.Sprintf("%%arun.argbuf.t.%d_%d", c.loadSeq, i)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", abufT, abuf, alt)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", alt, areg, alt, abufT)
		// STRUCT: the store above is a BITWISE copy, so every heap-owning field
		// (inline `str` leaves, pointees) still aliases the caller's. Give the
		// argbuf its own deep copy, walking the SAME shape the wrapper's
		// destructor frees — emitStructDropHelper frees ptr fields (recursively)
		// and inline leaves, so clone and free can never disagree. A MOVED
		// struct keeps the bitwise copy on purpose: those fields ARE the
		// transferred ownership, and the same destructor frees them.
		if srcSlot != "" {
			if c.mod.StructHasPtrFields(structKey) {
				c.emitPtrFieldsClone(abufT, srcSlot, alt, structKey, map[string]bool{})
			}
			if c.mod.StructHasOwnedLeafFields(structKey) {
				c.emitLeafFieldsClone(abufT, alt, structKey)
			}
		}
		c.loadSeq++
		ai8 := fmt.Sprintf("%%arun.argi8.%d_%d", c.loadSeq, i)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", ai8, alt, abufT)
		c.loadSeq++
		fi := fmt.Sprintf("%%arun.fi.%d_%d", c.loadSeq, i)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", fi, argsTypeStr, argsTypeStr, argsStructT, i+1)
		fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", ai8, fi)
	}

	// bitcast args struct to i8*, then to i64 for the task's data field.
	c.loadSeq++
	argsI8 := fmt.Sprintf("%%arun.argsi8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", argsI8, argsTypeStr, argsStructT)
	c.loadSeq++
	argsI64 := fmt.Sprintf("%%arun.argsi64.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", argsI64, argsI8)
	return argsI8, argTypes, argKinds, resLT, resLTs, nil
}

// emitAsyncRun emits caller code for OpRun: it resolves the `-async` callee,
// builds a heap %task (resume_fn = a generated wrapper, data = an args struct
// {result_ptr, arg0_ptr, ...}, done/cancelled = false), enqueues it, and stores
// the opaque task handle (i8* bitcast to i64) into inst.Dst. Each argument is
// copied into its own heap buffer so the value survives until the wrapper runs.
func (c *codegen) emitAsyncRun(f *Function, inst *Inst) error {
	calleeName := inst.Sym
	if calleeName == "" {
		// run <handle-var>: the operand is already a handle; forward it.
		hlt, hreg := c.loadVal(inst.Args[0])
		slot := c.valSlot[inst.Dst]
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", hlt, hreg, hlt, slot)
		return nil
	}
	cid, ok := c.mod.FuncByName[calleeName]
	if !ok {
		return c.failAbort(inst, codegenTraceID, "OpRun: unknown async callee %q", calleeName)
	}
	cf := c.mod.Func(cid)
	targetName := c.fname[cid]
	if cf.IsCoro && cf.Coro != nil {
		return c.emitCoroRun(f, inst, cid, cf)
	}

	argsI8, argTypes, argKinds, resLT, resLTs, err := c.packAsyncArgs(f, inst, cid, cf, targetName, false)
	if err != nil {
		return err
	}
	// Async METHOD: borrow the receiver lvalue as self_ptr. It must be an
	// addressable local (alloca / frame slot); mutations land in the caller.
	isMethod := cf.IsMethod && len(cf.ResultParams) > 0
	hasResult := true
	selfLT := ""
	selfPtr := ""
	if isMethod {
		hasResult = len(cf.ResultParams) > 1
		selfLT, _ = c.ptypeIn(cid, cf.ResultParams[0])
		if len(inst.Args) == 0 {
			return c.failAbort(inst, codegenTraceID, "async method %s: missing receiver", cf.Name)
		}
		recvSlot := c.valSlot[inst.Args[0]]
		if recvSlot == "" {
			return c.failAbort(inst, codegenTraceID,
				"async method %s: receiver must be a writable local (variable), not a temporary/projection", cf.Name)
		}
		c.loadSeq++
		selfPtr = fmt.Sprintf("%%arun.self.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", selfPtr, selfLT, recvSlot)
	}
	c.loadSeq++
	argsI64 := fmt.Sprintf("%%arun.argsi64.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", argsI64, argsI8)
	wrapperName := c.asyncWrapperFor(calleeName, targetName, argTypes, argKinds, resLT, resLTs, isMethod, selfLT, hasResult)

	// 3. task struct (heap). 88 bytes: %task = { resume_fn, data, done,
	// cancelled, waiters, frame, next, waitnext, depth, pad, join_top, deadline_ms }. Must stay
	// in sync with the `%task` type in the prelude — a short malloc would leave the
	// trailing fields pointing past the block.
	//
	// depth is inherited from the task that is CURRENTLY running, which the
	// scheduler published in @nolang_current_task before it called resume_fn.
	// A plain function called by a coroutine therefore counts as nesting too.
	//
	// Allocated as an R-tier block (correction B): @nolang_rc_alloc puts a
	// 16-byte header in front and starts the count at 1, which is the reference
	// the returned handle owns. The `data` pointer it returns is the %task
	// itself, so every field access below is unchanged.
	c.loadSeq++
	depthVal := c.emitSpawnDepthCheck()
	c.loadSeq++
	taskBuf := fmt.Sprintf("%%arun.task.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %d)\n", taskBuf, c.taskAllocSize())
	c.loadSeq++
	taskT := fmt.Sprintf("%%arun.task.t.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %%task*\n", taskT, taskBuf)
	c.emitTaskOwnerSched(taskT, true)
	c.loadSeq++
	tf0 := fmt.Sprintf("%%arun.tf0.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 0\n", tf0, taskT)
	fmt.Fprintf(c.sb, "  store void (i8*)* @%s, void (i8*)** %s\n", wrapperName, tf0)
	c.loadSeq++
	tf1 := fmt.Sprintf("%%arun.tf1.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 1\n", tf1, taskT)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", argsI64, tf1)
	c.loadSeq++
	tf2 := fmt.Sprintf("%%arun.tf2.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 2\n", tf2, taskT)
	c.loadSeq++
	tf2i := fmt.Sprintf("%%arun.tf2i.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i1* %s to i8*\n", tf2i, tf2)
	fmt.Fprintf(c.sb, "  store atomic i8 0, i8* %s seq_cst, align 1\n", tf2i)
	c.loadSeq++
	tf3 := fmt.Sprintf("%%arun.tf3.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 3\n", tf3, taskT)
	fmt.Fprintf(c.sb, "  store i1 false, i1* %s\n", tf3)
	// field 4 = waiters: no task is blocked on this one yet.
	c.loadSeq++
	tf4 := fmt.Sprintf("%%arun.tf4.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 4\n", tf4, taskT)
	fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf4)
	// field 5 = frame: no coroutine frame yet (the coroutine launcher sets it
	// when the callee is a transformed function; see emitAsyncRun's coro path).
	c.loadSeq++
	tf5 := fmt.Sprintf("%%arun.tf5.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 5\n", tf5, taskT)
	fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf5)
	// field 6 = next: not queued behind a channel wait.
	c.loadSeq++
	tf6 := fmt.Sprintf("%%arun.tf6.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 6\n", tf6, taskT)
	fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf6)
	// field 7 = waitnext: not in anybody's waiter chain. @nolang_rc_alloc does
	// not zero, and @nolang_async_done walks this link, so a stale value here
	// would enqueue a garbage pointer the first time this task is awaited.
	c.loadSeq++
	tf7 := fmt.Sprintf("%%arun.tf7.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 7\n", tf7, taskT)
	fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf7)
	// fields 8/9 = depth + pad. @nolang_rc_alloc does not zero, so the pad
	// must be written explicitly even though nothing reads it yet.
	c.loadSeq++
	tf8 := fmt.Sprintf("%%arun.tf8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 8\n", tf8, taskT)
	fmt.Fprintf(c.sb, "  store i32 %s, i32* %s\n", depthVal, tf8)
	c.loadSeq++
	tf9 := fmt.Sprintf("%%arun.tf9.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 9\n", tf9, taskT)
	fmt.Fprintf(c.sb, "  store i32 0, i32* %s\n", tf9)
	// field 10 = join_top: no join-set frame is active at spawn time.
	c.loadSeq++
	tf10 := fmt.Sprintf("%%arun.tf10.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 10\n", tf10, taskT)
	fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf10)
	// field 11 = deadline_ms: 0 = no deadline. rc_alloc is a plain malloc, so
	// every field MUST be stored here — an uninitialised deadline would make
	// `cancelled()` compare the clock against stack garbage and report a
	// cancellation that nobody requested. `__set-timeout` overwrites it right
	// after the spawn when the `co <name>` policy asked for a timeout.
	c.loadSeq++
	tf11 := fmt.Sprintf("%%arun.tf11.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 11\n", tf11, taskT)
	c.emitInheritDeadline(taskT, tf11)
	// field 12 = self_ptr: the borrowed receiver of an async METHOD call.
	// Owned by the caller's frame; task_retire never frees it. Null for free
	// functions.
	c.loadSeq++
	tf12 := fmt.Sprintf("%%arun.tf12.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 12\n", tf12, taskT)
	if isMethod {
		fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", selfPtr, tf12)
	} else {
		fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf12)
	}
	// field 14 = chan_next: independent channel waiter-chain link, separate
	// from field 6 (ready-queue next). rc_alloc does not zero.
	c.loadSeq++
	tf14 := fmt.Sprintf("%%arun.tf14.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 14\n", tf14, taskT)
	fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", tf14)

	// ENQUEUE. The ready queue is the ONLY thing that ever runs a task: an
	// awaiter drives it through @nolang_async_drain_until, which pops whatever
	// is ready — this task included. @nolang_async_enqueue takes its own
	// reference on the way in, so a queued task cannot be freed by an awaiter
	// that reaches `retire` before the queue is drained, and the drain loop
	// gives that reference back after the resume.
	c.loadSeq++
	taskI8 := fmt.Sprintf("%%arun.taski8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %%task* %s to i8*\n", taskI8, taskT)
	fmt.Fprintf(c.sb, "  call void @nolang_async_enqueue(i8* %s)\n", taskI8)

	// return handle (i8* -> i64) into inst.Dst.
	slot := c.valSlot[inst.Dst]
	c.loadSeq++
	handleI64 := fmt.Sprintf("%%arun.handle.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", handleI64, taskI8)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", handleI64, slot)
	return nil
}

// awaitConsumedMsg emits (once per module) the diagnostic string constant used
// by emitAsyncAwait's consumed-handle guard and returns the LLVM call that
// writes it to stderr.
//
// It is emitted LAZILY — only a program that actually reaches the guard (i.e.
// awaits one handle twice, or awaits a never-assigned handle) gets the
// constant, so no correct program's IR changes.
func (c *codegen) awaitConsumedMsg() string {
	const msg = "nolang: await on a null task handle (already awaited, or never assigned)\n"
	if !c.awaitConsumedMsgEmitted {
		c.awaitConsumedMsgEmitted = true
		var lit strings.Builder
		for i := 0; i < len(msg); i++ {
			fmt.Fprintf(&lit, "\\%02X", msg[i])
		}
		c.extraGlobals = append(c.extraGlobals, fmt.Sprintf(
			"@nolang_msg_await_consumed = private unnamed_addr constant [%d x i8] c\"%s\"\n",
			len(msg), lit.String()))
	}
	return fmt.Sprintf("call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([%d x i8], [%d x i8]* @nolang_msg_await_consumed, i64 0, i64 0), i64 %d)",
		len(msg), len(msg), len(msg))
}

// divZeroMsgText is the diagnostic written by divZeroReport. It names the SITE
// semantics rather than the annotation, because the same message is emitted for
// any integer / or % whose result is a plain int (i.e. the statement carries an
// #{overflow=...} annotation) and whose divisor is 0 at run time.
const divZeroMsgText = "nolang: integer division or remainder by zero (the divisor is 0; result forced to 0)\n"

// divZeroMsgCall emits (once per module) the diagnostic string constant and
// returns the LLVM call that writes it to stderr. Same lazy rule as
// awaitConsumedMsg: only a module that divides on the plain-int path gets it.
func (c *codegen) divZeroMsgCall() string {
	if !c.divZeroMsgEmitted {
		c.divZeroMsgEmitted = true
		var lit strings.Builder
		for i := 0; i < len(divZeroMsgText); i++ {
			fmt.Fprintf(&lit, "\\%02X", divZeroMsgText[i])
		}
		c.extraGlobals = append(c.extraGlobals, fmt.Sprintf(
			"@nolang_msg_div_zero = private unnamed_addr constant [%d x i8] c\"%s\"\n",
			len(divZeroMsgText), lit.String()))
	}
	return fmt.Sprintf("call i64 @nolang_write(i32 2, i8* getelementptr inbounds ([%d x i8], [%d x i8]* @nolang_msg_div_zero, i64 0, i64 0), i64 %d)",
		len(divZeroMsgText), len(divZeroMsgText), len(divZeroMsgText))
}

// divZeroReport emits (once per module) a helper that writes the division-by-zero
// diagnostic to stderr when its argument is true, and returns the call
// instruction that invokes it with `cond`.
//
// WHY A GENERATED HELPER AND NOT AN INLINE BRANCH: emitArith writes into the
// MIDDLE of the enclosing basic block, so a conditional write would require
// terminating that block and opening new ones under the caller's feet. A call is
// a single instruction and leaves the block structure untouched. (Same reason
// the option-print helpers exist.)
//
// The helper is only reachable from the plain-int path: on the option path the
// danger is reported through the err tag, so a correct program never gets the
// constant, the function, or the call.
func (c *codegen) divZeroReport(cond string) string {
	const fn = "__nolang_div_zero_report"
	if !c.extraFuncs[fn] {
		c.extraFuncs[fn] = true
		var b strings.Builder
		fmt.Fprintf(&b, "define void @%s(i1 %%bad) {\n", fn)
		b.WriteString("entry:\n")
		b.WriteString("  br i1 %bad, label %report, label %done\n")
		b.WriteString("report:\n")
		b.WriteString("  " + c.divZeroMsgCall() + "\n")
		b.WriteString("  br label %done\n")
		b.WriteString("done:\n")
		b.WriteString("  ret void\n}\n")
		c.extraFuncsBody.WriteString(b.String())
	}
	return fmt.Sprintf("call void @%s(i1 %s)", fn, cond)
}

// emitTaskRetain emits the R-tier retain for a handle copy (OpTaskRetain).
//
// The handle is an i64 whose bits ARE the %task pointer (`ptrtoint i8*` at the
// spawn), so the retain is `inttoptr` back and a call. A zero handle is left
// alone: @nolang_rc_retain already no-ops on null, but skipping the inttoptr
// keeps the IR honest about "there is no task here".
//
// No result: the instruction only bumps a count, so a failure to emit would be
// a silent ownership bug rather than a crash — hence the explicit slot check
// instead of a best-effort store.
func (c *codegen) emitTaskRetain(f *Function, inst *Inst) error {
	if len(inst.Args) == 0 {
		return nil
	}
	lt, hreg := c.loadVal(inst.Args[0])
	c.loadSeq++
	ptr := fmt.Sprintf("%%tr.ptr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = inttoptr %s %s to i8*\n", ptr, lt, hreg)
	fmt.Fprintf(c.sb, "  call void @nolang_rc_retain(i8* %s)\n", ptr)
	return nil
}

// emitAsyncAwait emits caller code for OpAwait: it loads the task handle,
// synchronously drives the task to completion if not already done, then reads
// the result from the args struct's field 0 and stores it into inst.Dst. The
// result/args/task heap containers are freed afterwards (their inner owned data
// is now owned by the result slot, so only the containers are freed).
//
// The handle slot is then ZEROED, which makes this operation consume-once: a
// second `awy h` sees 0 and takes the guarded no-op path instead of freeing
// three already-dead pointers (the measured SIGSEGV).
func (c *codegen) emitAsyncAwait(f *Function, inst *Inst) error {
	if f.IsCoro && f.Coro != nil {
		return c.emitCoroAwaitRead(f, inst)
	}
	resLT, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	if slot == "" {
		return c.failAbort(inst, codegenTraceID, "OpAwait: no slot for destination")
	}
	multi := len(inst.Results) > 1
	var mLTs, mSlots []string
	if multi {
		for _, rv := range inst.Results {
			lt, _ := c.ptype(rv)
			mLTs = append(mLTs, lt)
			mSlots = append(mSlots, c.valSlot[rv])
		}
	}
	zeroAll := func() {
		if multi {
			for i, lt := range mLTs {
				if i < len(mSlots) && mSlots[i] != "" {
					fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", lt, lt, mSlots[i])
				}
			}
			return
		}
		fmt.Fprintf(c.sb, "  store %s zeroinitializer, %s* %s\n", resLT, resLT, slot)
	}
	// load handle (i64) -> %task*
	_, hreg := c.loadVal(inst.Args[0])

	// CONSUMED-HANDLE GUARD (measured SIGSEGV). `run` always mallocs a %task,
	// so a zero handle means either "this task was already awaited" (the first
	// await freed the task, the args struct and the result buffer, and then
	// zeroed the slot — see the tail of this function) or "the handle was
	// never assigned". Continuing would inttoptr(0) and free three pointers
	// that are already dead. Report once and yield a zero value instead, so a
	// double await is a defined no-op rather than a crash.
	//
	// The message goes to fd 2 and is only ever emitted for a program that
	// actually awaits twice, so no correct program's output changes.
	finDef := fmt.Sprintf("aawy.fin.%d", c.loadSeq)
	finRef := "%" + finDef
	nullDef := fmt.Sprintf("aawy.invalid.%d", c.loadSeq)
	nullRef := "%" + nullDef
	okDef := fmt.Sprintf("aawy.ok.%d", c.loadSeq)
	okRef := "%" + okDef

	c.loadSeq++
	isNull := fmt.Sprintf("%%aawy.isnull.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 0\n", isNull, hreg)
	fmt.Fprintf(c.sb, "  br i1 %s, label %s, label %s\n", isNull, nullRef, okRef)
	c.sb.WriteString(nullDef + ":\n")
	c.sb.WriteString("  " + c.awaitConsumedMsg() + "\n")
	zeroAll()
	fmt.Fprintf(c.sb, "  br label %s\n", finRef)
	c.sb.WriteString(okDef + ":\n")

	c.loadSeq++
	taskI8 := fmt.Sprintf("%%aawy.ti8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", taskI8, hreg)
	c.loadSeq++
	taskT := fmt.Sprintf("%%aawy.tt.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %%task*\n", taskT, taskI8)

	// check done (field 2)
	c.loadSeq++
	doneGep := fmt.Sprintf("%%aawy.dg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 2\n", doneGep, taskT)
	c.loadSeq++
	doneI8 := fmt.Sprintf("%%aawy.dgi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i1* %s to i8*\n", doneI8, doneGep)
	c.loadSeq++
	doneV8 := fmt.Sprintf("%%aawy.dv8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load atomic i8, i8* %s seq_cst, align 1\n", doneV8, doneI8)
	c.loadSeq++
	doneVal := fmt.Sprintf("%%aawy.dv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp ne i8 %s, 0\n", doneVal, doneV8)

	notDoneDef := fmt.Sprintf("aawy.notdone.%d", c.loadSeq)
	notDoneRef := "%" + notDoneDef
	doneDef := fmt.Sprintf("aawy.done.%d", c.loadSeq)
	doneRef := "%" + doneDef
	fmt.Fprintf(c.sb, "  br i1 %s, label %s, label %s\n", doneVal, doneRef, notDoneRef)

	// not done: BLOCK this (non-coroutine) caller until the task is done.
	//
	// It used to invoke resume_fn(task) once inline, which only worked while a
	// spawned task ran to completion in a single shot. Now that a clone is a
	// state machine that returns as soon as it parks, one call is no longer
	// enough — a coroutine that awaits a grandchild would come back unfinished
	// and the result buffer would still be the zero initializer.
	//
	// @nolang_async_drain_until drives the ready queue until TARGET is done:
	// it pops other tasks, resumes them (setting @nolang_current_task for the
	// duration, so `cancelled()` and channel waits inside them read the right
	// task), releases the queue's reference and loops. A target that is queued
	// is simply run by the same loop.
	c.sb.WriteString(notDoneDef + ":\n")
	fmt.Fprintf(c.sb, "  call void @nolang_async_drain_until(i8* %s)\n", taskI8)
	fmt.Fprintf(c.sb, "  br label %s\n", doneRef)

	// done: read result from args struct field 0.
	c.sb.WriteString(doneDef + ":\n")
	c.loadSeq++
	dataGep := fmt.Sprintf("%%aawy.dataGep.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 1\n", dataGep, taskT)
	c.loadSeq++
	dataI64 := fmt.Sprintf("%%aawy.dataI64.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", dataI64, dataGep)
	c.loadSeq++
	dataI8 := fmt.Sprintf("%%aawy.dataI8.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", dataI8, dataI64)
	c.loadSeq++
	argsTyped := fmt.Sprintf("%%aawy.argsT.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to { i8* }*\n", argsTyped, dataI8)
	c.loadSeq++
	resPtrGep := fmt.Sprintf("%%aawy.rpGep.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds { i8* }, { i8* }* %s, i32 0, i32 0\n", resPtrGep, argsTyped)
	c.loadSeq++
	resPtr := fmt.Sprintf("%%aawy.rp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", resPtr, resPtrGep)
	if multi {
		c.emitAwaitResultSlots(resPtr, mLTs, mSlots)
	} else {
		c.loadSeq++
		resTyped := fmt.Sprintf("%%aawy.resT.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", resTyped, resPtr, resLT)
		c.loadSeq++
		resVal := fmt.Sprintf("%%aawy.res.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", resVal, resLT, resLT, resTyped)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", resLT, resVal, resLT, slot)
	}

	// RELEASE the handle's reference (correction B, NOLANG-OWNERSHIP-MODEL.md
	// §1.3/§4.4). The %task is an R-tier block: `run` created it with rc = 1 for
	// the returned handle, and every COPY of that handle retained it
	// (OpTaskRetain), so this decrement frees the three containers only when the
	// LAST reference is awaited.
	//
	// That is what makes an aliased handle well-defined:
	//
	//	h = run dbl(21)
	//	h2 = h          ; rc 1 -> 2
	//	print(awy h)    ; rc 2 -> 1, nothing freed
	//	print(awy h2)   ; rc 1 -> 0, containers freed
	//
	// The previous scheme freed unconditionally and merely zeroed the awaited
	// SLOT, so `h2` still held a dangling pointer and the second await ran on
	// freed memory (measured SIGSEGV after printing 42). The slot zeroing is
	// kept: it is still what makes `awy h; awy h` — the same slot twice —
	// a defined no-op rather than a second release of a dead block.
	//
	// The containers themselves are released by @nolang_task_retire, which is
	// also what frees a coroutine's frame: the order inside it (frame first,
	// then the count, then the args/result wrappers only when the count really
	// reached zero) is what keeps an aliased handle's second await valid.
	fmt.Fprintf(c.sb, "  call void @nolang_task_retire(i8* %s)\n", taskI8)

	// CONSUME THE HANDLE. The task may still be alive (an aliased handle holds
	// another reference), but THIS slot's reference has now been released, so it
	// must not be released again. The handle is a bare i64 with no "already
	// released" state, so zeroing the slot is what makes a second `awy h` take
	// the guarded no-op path at the top of this function.
	if hslot := c.valSlot[inst.Args[0]]; hslot != "" {
		fmt.Fprintf(c.sb, "  store i64 0, i64* %s\n", hslot)
	}
	fmt.Fprintf(c.sb, "  br label %s\n", finRef)
	c.sb.WriteString(finDef + ":\n")
	return nil
}

// emitIndirectCall emits a call through a function-pointer local/param. The
// inst.Callee value holds a `void(...)*` (or precisely-typed) function pointer
// in its slot; we load it and call through the register, reusing emitCallBody
// with a synthetic signature built from the callee's KindFunc MIR type. The
// synthetic cf's Params carry the fn type's input types, and its ResultParams
// carry the fn type's result types (also appended to Params so emitCallBody's
// inParams/outParams split separates them). Synthetic param ValueIDs exist only
// to carry a MIR type for ptype(); they have no slot and are never referenced.
func (c *codegen) emitIndirectCall(f *Function, inst *Inst) error {
	ct := c.mod.Type(c.mod.Value(inst.Callee).Type)
	if ct == nil || ct.Kind != KindFunc || ct.Func == nil {
		return c.failAbort(inst, codegenTraceID, "indirect call target is not a function type in func %s", f.Name)
	}
	slot := c.valSlot[inst.Callee]
	if slot == "" {
		return c.failAbort(inst, codegenTraceID, "indirect call target has no slot in func %s", f.Name)
	}
	fnPtrLT := c.llvmTypeOf(ct) // void (...)*
	c.loadSeq++
	fnReg := fmt.Sprintf("%%fnptr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", fnReg, fnPtrLT, fnPtrLT, slot)

	cf := &Function{}
	for _, pt := range ct.Func.Params {
		cf.Params = append(cf.Params, c.syntheticVal(pt))
	}
	for _, rt := range ct.Func.Results {
		v := c.syntheticVal(rt)
		cf.Params = append(cf.Params, v)
		cf.ResultParams = append(cf.ResultParams, v)
	}
	return c.emitCallBody(f, cf, inst, fnReg)
}

// syntheticVal mints a Value whose only role is to carry a MIR type for ptype()
// during synthetic-signature call emission (indirect calls). It has no slot and
// is never referenced by name.
func (c *codegen) syntheticVal(tid TypeID) ValueID {
	v := ValueID(len(c.mod.Values))
	c.mod.Values = append(c.mod.Values, Value{ID: v, Type: tid})
	return v
}

// emitBuiltinRawByteAt lowers `str.byte(i)` / `txt.byte(i)`: the raw-byte
// accessor `s.byte(i)` in source. It returns the byte at BYTE index i of the
// receiver's underlying buffer as a `?byte` OPTION:
//
//	tag = ok  (0), payload = zext(byte)   when 0 <= i < len
//	tag = nil (1), payload = 0            otherwise
//
// The accessor is PUBLIC (user code calls `s.byte(i)`), so out-of-range
// indices must fail like `arr[i]` instead of reading past the buffer. Two
// details make the load itself safe:
//
//   - the GEP index is the ORIGINAL index (used only when in bounds), and the
//     POINTER is selected between the real data pointer and a fallback that is
//     always mapped (the destination option slot itself). An empty str has
//     data == NULL, so clamping the index alone would still dereference NULL
//     on the nil path.
//   - the tag/payload are runtime `select`s, so no branch is emitted and the
//     surrounding block stays intact.
//
// Mirrors legacy build/llvm strchar_at.go generateRawByteAt (the unchecked
// reader); the bounds check is the 2026-10-21 addition that made `byte` a
// fallible accessor.
func (c *codegen) emitBuiltinRawByteAt(f *Function, inst *Inst) error {
	if len(inst.Args) < 2 {
		return c.failAbort(inst, codegenTraceID, "builtin %s: missing receiver or index", inst.Sym)
	}
	if inst.Dst <= NoVal {
		return nil
	}
	rt, _ := c.ptype(inst.Args[0])
	rslot := c.valSlot[inst.Args[0]]
	if rslot == "" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: receiver has no slot", inst.Sym)
	}
	_, idxV := c.loadVal(inst.Args[1])
	idxVT, _ := c.ptype(inst.Args[1])
	// Mirror emitBuiltinRawBytePut (set-byte) and emitStrCpIndex ([i]): the
	// index may be an option (a bare `j = <expr> #{overflow=wrap}` lowers to
	// ?i64), which opt rejects as a GEP index. coerceIndex unwraps the payload
	// and normalises integer width. Without it `s.byte(j)` failed opt-verify
	// where `s[j]` and `s.set-byte(j, b)` both worked.
	idxV = c.coerceIndex(inst.Args[1], idxVT, idxV)

	// --- length of the receiver, for the bounds check ---
	// %str-long = { u32 len, u32 cap, i8* data } — field 0.
	// %txt       = { [255 x i8] buf, i8 len }    — field 1, an i8.
	c.loadSeq++
	lenGEP := fmt.Sprintf("%%rblg.%d", c.loadSeq)
	var lenLoad, lenVal string
	if rt == "%txt" {
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lenGEP, rslot)
		c.loadSeq++
		lenLoad = fmt.Sprintf("%%rbll.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", lenLoad, lenGEP)
		c.loadSeq++
		lenVal = fmt.Sprintf("%%rblz.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", lenVal, lenLoad)
	} else {
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 0\n", lenGEP, rslot)
		lenVal = c.strHeaderLoadI64(lenGEP)
	}
	c.loadSeq++
	inb := fmt.Sprintf("%%rbi.%d", c.loadSeq)
	// unsigned compare covers the negative-index case: a negative i64 is a
	// huge unsigned value, so `ult` rejects it.
	fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, %s\n", inb, idxV, lenVal)

	// --- data pointer ---
	var dataPtr string
	c.loadSeq++
	dGEP := fmt.Sprintf("%%rbdg.%d", c.loadSeq)
	if rt == "%txt" {
		// %txt = [255 x i8] at field 0; bitcast to i8*.
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dGEP, rslot)
		c.loadSeq++
		dataPtr = fmt.Sprintf("%%rbdp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast [255 x i8]* %s to i8*\n", dataPtr, dGEP)
	} else {
		// %str-long = { u32 len, u32 cap, i8* data } — field 2 is the data ptr.
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", dGEP, rslot)
		c.loadSeq++
		dataPtr = fmt.Sprintf("%%rbdp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", dataPtr, dGEP)
	}

	// --- destination: the result is a ?byte option ---
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: no result slot", inst.Sym)
	}
	if !isOptionType(dstLT) {
		// `byte` returns ?byte; a non-option destination means a caller that
		// never handled the option slipped past the checker (MIR-only tests
		// lower without it). Refuse rather than store an option into a scalar
		// slot — that is a silent type-pun, not a coercion.
		return c.failAbort(inst, codegenTraceID, "builtin %s: ?byte result into %s destination; handle the option (match / ?=)", inst.Sym, dstLT)
	}

	// --- safe load: select the pointer so the nil path never dereferences ---
	// The fallback is the destination slot itself — always mapped stack
	// memory, whose bytes are overwritten by optStoreTag below anyway.
	c.loadSeq++
	fbPtr := fmt.Sprintf("%%rbf.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", fbPtr, dstLT, dstSlot)
	c.loadSeq++
	safePtr := fmt.Sprintf("%%rbs.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i8* %s, i8* %s\n", safePtr, inb, dataPtr, fbPtr)
	c.loadSeq++
	gep := fmt.Sprintf("%%rbg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr i8, i8* %s, i64 %s\n", gep, safePtr, idxV)
	c.loadSeq++
	val := fmt.Sprintf("%%rbv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", val, gep)
	c.loadSeq++
	zext := fmt.Sprintf("%%rbz.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", zext, val)

	// --- assemble the option: { tag, payload } both runtime-selected ---
	c.loadSeq++
	tagSel := fmt.Sprintf("%%rbt.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 0, i64 1\n", tagSel, inb)
	c.loadSeq++
	paySel := fmt.Sprintf("%%rbp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 0\n", paySel, inb, zext)
	// optStoreTag zeroes the payload slot (clearing any stale longer payload);
	// optStoreTagValue then installs the runtime tag, and
	// optStoreInlinePayload writes the byte.
	c.optStoreTag(dstSlot, "i64", 0)
	c.optStoreTagValue(dstSlot, "i64", tagSel)
	c.optStoreInlinePayload(dstSlot, "i64", "i64", paySel)
	return nil
}

// emitBuiltinRawBytePut lowers `txt._set-byte(i, b)` / `str._set-byte(i, b)`
// (std-private since 2026-11-11; the public spelling used to be `set-byte`):
// the raw-byte WRITER paired with emitBuiltinRawByteAt's reader. Stores the
// low byte of b at BYTE index i of the receiver's underlying buffer, leaving
// the length untouched. It exists because txt indexing became code-point
// based: `t[i] = v` now re-encodes UTF-8 via utf8_cp_put, so std byte-fill
// builders (from-bytes, to-upper, the []byte/str -> txt copiers) must write
// raw bytes through this builtin to stay byte-addressed. Mirrors the reader's
// addressing (GEP on the inline %txt buffer / the %str-long data pointer).
//
// The result is `?no` and the write is BOUNDS-CHECKED against the receiver's
// PHYSICAL CAPACITY — a %txt buffer is a fixed 255 bytes, a %str-long uses its
// `cap` field — NOT the logical length, so the fill-then-set-len builders that
// write past the current length keep working. Out of range (i >= capacity, or
// a negative i, which `icmp ult` rejects as a huge unsigned value) returns err
// and SKIPS the store: the store address is selected to a hoisted 1-byte
// scratch with a clamped index so no wild write ever happens. In range returns
// nil. When the caller discards the result (Dst <= NoVal) only the conditional
// store runs.
func (c *codegen) emitBuiltinRawBytePut(f *Function, inst *Inst) error {
	if len(inst.Args) < 3 {
		return c.failAbort(inst, codegenTraceID, "builtin %s: missing receiver, index, or value", inst.Sym)
	}
	rt, _ := c.ptype(inst.Args[0])
	rslot := c.valSlot[inst.Args[0]]
	if rslot == "" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: receiver has no slot", inst.Sym)
	}
	// Receiver WRITE-BACK: `b.s.set-byte(i, b)` / `arr[0].set-byte(i, b)` read
	// the receiver OUT of a struct field or a container element, so its slot
	// holds a COPY of the %str-long / %txt header and every byte written
	// through it is discarded. The mutation has to reach the REAL field /
	// element storage, exactly as emitCallBody does for method receivers
	// (lvalueAddrOf) and resolveReceiverSlot for the vec builtins. Without
	// this, `set-byte` silently did nothing for any receiver that is not a
	// plain local.
	//
	// GUARD (%str-long): `%str-long` and `%txt` are DIFFERENT aggregates with
	// the same conceptual role ({len,cap,data} heap pointer vs an inline
	// 255-byte buffer with an i8 length), and lvalueAddrOf also serves
	// projections that WIDEN (an i8 element read out as i64). Taking such an
	// address here would GEP it as a %str-long and write past the real object.
	// Only accept the projection when it preserves the receiver's OWN storage
	// layout, and fall back to the copy slot on any mismatch.
	if p, ptid, projected := c.lvalueAddrOf(inst.Args[0], inst); projected && p != "" && rt != "" {
		if pt := c.mod.Type(ptid); pt != nil && c.llvmTypeOf(pt) == rt {
			rslot = p
		}
	}
	_, idxV := c.loadVal(inst.Args[1])
	idxVT, _ := c.ptype(inst.Args[1])
	idxV = c.coerceIndex(inst.Args[1], idxVT, idxV)
	_, valV := c.loadVal(inst.Args[2])
	valT, _ := c.ptype(inst.Args[2])
	// An OPTION value written into the raw-byte slot stores its ok PAYLOAD, the
	// same rule emitIndexStore applies to `a[i] = <option>` (see the
	// "Overflow-default integer arithmetic yields ?i64" branch there): option
	// values are how integer arithmetic and the raw accessors are typed, and
	// every byte-slot writer in the language unwraps them the same way.
	//
	// This matters because `s.byte(i)` is now `?byte` (2026-10-21, see
	// src/builtin/str.go). The byte-copy idiom that std is built out of —
	// `out.set-byte(i, s.byte(i))` in txt.from-str / txt.to-hex / str.to-txt,
	// `val.set-byte(pos, .byte(i + k))` in the UTF-8 re-encoders — hands the
	// option straight to the writer, exactly as `out[i] = s.byte(i)` does on
	// the direct-index path. Without this branch those calls died at codegen
	// with `builtin str.set-byte: bad value type %option` (measured on
	// tests/set-byte-receiver-writeback.no case 3, which reaches
	// txt.to-str through the `{t}` interpolation desugar).
	//
	// The checker deliberately does NOT reject an option argument for a
	// builtin (see the `ty.IsOptionRaw(argType)` skip in
	// stdMethodParamTypes), so this branch is the only place that can define
	// the semantics. A nil option contributes its zero payload — the same
	// value the direct-index path stores — never a whole %option struct.
	if strings.HasPrefix(valT, "%option") {
		if pl, plt := c.optionPayloadOf(inst.Args[2], valV, valT); pl != "" {
			valV, valT = pl, plt
		}
	}
	b8 := valV
	if valT != "i8" {
		if cv := c.coerce(valT, valV, "i8"); cv != "" {
			b8 = cv
		} else {
			return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce %s to i8", inst.Sym, valT)
		}
	}
	var dataPtr string
	c.loadSeq++
	dGEP := fmt.Sprintf("%%bpg.%d", c.loadSeq)
	if rt == "%txt" {
		// %txt = [255 x i8] at field 0; the field address IS the data pointer.
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dGEP, rslot)
		dataPtr = dGEP
	} else {
		// %str-long = { u32 len, u32 cap, i8* data } — field 2 is the data ptr.
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", dGEP, rslot)
		c.loadSeq++
		dataPtr = fmt.Sprintf("%%bpd.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", dataPtr, dGEP)
	}
	// --- capacity, for the bounds check (PHYSICAL capacity, NOT the logical ---
	// --- len, so fill-then-set-len builders keep writing past the current len). ---
	// %txt buffer is a fixed 255 bytes; %str-long capacity is field 1 (`cap`).
	c.loadSeq++
	inb := fmt.Sprintf("%%bpb.%d", c.loadSeq)
	if rt == "%txt" {
		fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, 255\n", inb, idxV)
	} else {
		c.loadSeq++
		capGEP := fmt.Sprintf("%%bpkg.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 1\n", capGEP, rslot)
		capVal := c.strHeaderLoadI64(capGEP)
		// unsigned compare covers the negative-index case: a negative i64 is a
		// huge unsigned value, so `ult` rejects it.
		fmt.Fprintf(c.sb, "  %s = icmp ult i64 %s, %s\n", inb, idxV, capVal)
	}

	// --- conditional store ---
	// OOB routes the write to a hoisted 1-byte scratch with the index clamped to
	// 0, so an out-of-range (or negative) index never wild-writes; the store
	// always executes but lands somewhere harmless when the check fails.
	c.loadSeq++
	scratch := fmt.Sprintf("%%bps.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca i8\n", scratch)
	c.loadSeq++
	safePtr := fmt.Sprintf("%%bpbp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i8* %s, i8* %s\n", safePtr, inb, dataPtr, scratch)
	c.loadSeq++
	safeIdx := fmt.Sprintf("%%bpsi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 0\n", safeIdx, inb, idxV)
	c.loadSeq++
	gep := fmt.Sprintf("%%bpv.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr i8, i8* %s, i64 %s\n", gep, safePtr, safeIdx)
	fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", b8, gep)

	// --- assemble the ?no result (err when out of range, nil when ok) ---
	// Unlike the reader we do NOT early-return on Dst <= NoVal: the conditional
	// store above is the side effect and must still run. Only the option result
	// is emitted when a real destination exists.
	if inst.Dst > NoVal {
		dstLT, _ := c.ptype(inst.Dst)
		dstSlot := c.valSlot[inst.Dst]
		if dstSlot == "" {
			return c.failAbort(inst, codegenTraceID, "builtin %s: no result slot", inst.Sym)
		}
		if !isOptionType(dstLT) {
			return c.failAbort(inst, codegenTraceID, "builtin %s: ?no result into %s destination; handle the option (match / ?= / _ =)", inst.Sym, dstLT)
		}
		declLT := c.optDeclLTOfValue(inst.Dst)
		c.loadSeq++
		okBlk := fmt.Sprintf("bno.ok.%d", c.loadSeq)
		c.loadSeq++
		errBlk := fmt.Sprintf("bno.err.%d", c.loadSeq)
		c.loadSeq++
		doneBlk := fmt.Sprintf("bno.done.%d", c.loadSeq)
		// in range -> nil (success); out of range -> err (failure). The err
		// block is cold, so the common path stays a single tag store.
		fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s%s\n", inb, okBlk, errBlk, c.coldProfFirst(false))
		fmt.Fprintf(c.sb, "%s:\n", okBlk)
		c.optStoreTag(dstSlot, declLT, 1)
		fmt.Fprintf(c.sb, "  br label %%%s\n", doneBlk)
		fmt.Fprintf(c.sb, "%s:\n", errBlk)
		msg := c.emitErrMsgGlobal("nolang_errmsg_byte_put_oob", "byte index out of capacity")
		c.emitArithErrBox(dstSlot, declLT, msg, 8) // code.index-out
		fmt.Fprintf(c.sb, "  br label %%%s\n", doneBlk)
		fmt.Fprintf(c.sb, "%s:\n", doneBlk)
	}
	return nil
}

// emitBuiltinPrivateField lowers the str/txt PRIVATE field accessors/mutators
// (str._len / str._cap / str._data / str._set-len / str._set-cap /
// str._set-data / txt._len / txt._data / txt._set-len). These are compiler
// builtins that read or write the INTERNAL layout fields of %str-long / %txt
// directly; they are callable ONLY from within the owning std module (enforced
// at the checker by checkPrivateBuiltinMethodCall). ff is the ForwardFunc
// ("str-_len", "txt-_set-len", ...). Mirrors emitBuiltinRawByteAt / Put.
//
// Layouts:
//
//	%str-long = { u32 len, u32 cap, i8* data }   field 0/1/2
//	%txt       = { [255 x i8] data, i8 len }      field 0/1
func (c *codegen) emitBuiltinPrivateField(inst *Inst, ff string) error {
	if len(inst.Args) < 1 {
		return c.failAbort(inst, codegenTraceID, "builtin %s: missing receiver", ff)
	}
	rt, _ := c.ptype(inst.Args[0])
	rslot := c.valSlot[inst.Args[0]]
	if rslot == "" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: receiver has no slot", ff)
	}
	isTxt := rt == "%txt"
	recvName := "%str-long"
	if isTxt {
		recvName = "%txt"
	}

	// Decode the operation from the ForwardFunc suffix ("str-_len" -> "_len").
	kind := ff[strings.Index(ff, "-")+1:]
	isWrite := strings.HasPrefix(kind, "set-")
	isDataPtr := kind == "_data" || kind == "set-data"

	var fieldIdx int
	switch kind {
	case "_len", "set-len":
		fieldIdx = 0
		if isTxt {
			fieldIdx = 1
		}
	case "_cap", "set-cap":
		fieldIdx = 1
	case "_data", "set-data":
		fieldIdx = 2
		if isTxt {
			fieldIdx = 0
		}
	default:
		return c.failAbort(inst, codegenTraceID, "unknown private field builtin %s", ff)
	}

	// Writes: honour receiver write-back (lvalueAddrOf) so that
	// `b.s._set-len(n)` mutates the REAL field, not a copy. Mirror
	// emitBuiltinRawBytePut.
	if isWrite {
		if p, ptid, projected := c.lvalueAddrOf(inst.Args[0], inst); projected && p != "" && rt != "" {
			if pt := c.mod.Type(ptid); pt != nil && c.llvmTypeOf(pt) == rt {
				rslot = p
			}
		}
	}

	if isWrite {
		if len(inst.Args) < 2 {
			return c.failAbort(inst, codegenTraceID, "builtin %s: missing value argument", ff)
		}
		_, valV := c.loadVal(inst.Args[1])
		valT, _ := c.ptype(inst.Args[1])
		c.loadSeq++
		g := fmt.Sprintf("%%pfg.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", g, recvName, recvName, rslot, fieldIdx)
		if isDataPtr {
			// Store an i8* data pointer. txt has no data-pointer field
			// (txt._set-data is not registered), so this only runs for str.
			pv := valV
			if valT != "i8*" {
				if cv := c.coerce(valT, valV, "i8*"); cv != "" {
					pv = cv
				} else {
					return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce %s to i8*", ff, valT)
				}
			}
			fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", pv, g)
		} else {
			// Store an i64 (len/cap); for txt the field is i8, so trunc.
			v := valV
			if valT != "i64" {
				if cv := c.coerce(valT, valV, "i64"); cv != "" {
					v = cv
				} else {
					return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce %s to i64", ff, valT)
				}
			}
			if isTxt {
				c.loadSeq++
				tr := fmt.Sprintf("%%pft.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = trunc i64 %s to i8\n", tr, v)
				fmt.Fprintf(c.sb, "  store i8 %s, i8* %s\n", tr, g)
			} else {
				c.strHeaderStoreI64(g, v)
			}
		}
		return nil
	}

	// Reads.
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: no result slot", ff)
	}
	if isDataPtr {
		c.loadSeq++
		d := fmt.Sprintf("%%pfd.%d", c.loadSeq)
		if isTxt {
			// field 0 is [255 x i8]; bitcast to i8*.
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0, i64 0\n", d, recvName, recvName, rslot)
			c.loadSeq++
			bc := fmt.Sprintf("%%pfbc.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = bitcast [255 x i8]* %s to i8*\n", bc, d)
			fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", bc, dstSlot)
		} else {
			// field 2 is i8*; load it.
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", d, recvName, recvName, rslot, fieldIdx)
			c.loadSeq++
			ld := fmt.Sprintf("%%pfld.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", ld, d)
			fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", ld, dstSlot)
		}
		return nil
	}
	// Integer field (len/cap).
	c.loadSeq++
	g := fmt.Sprintf("%%pfg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", g, recvName, recvName, rslot, fieldIdx)
	c.loadSeq++
	l := fmt.Sprintf("%%pfl.%d", c.loadSeq)
	if isTxt {
		fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", l, g)
		c.loadSeq++
		z := fmt.Sprintf("%%pfz.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", z, l)
		v := c.coerce("i64", z, dstLT)
		if v == "" {
			return i18n.Errorf("4ccv952m", "builtin %s: cannot store i64 into %s", ff, dstLT)
		}
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot)
	} else {
		fmt.Fprintf(c.sb, "  %s = load i32, i32* %s\n", l, g)
		wide := c.hdrWiden(l)
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", wide, dstSlot)
	}
	return nil
}

func (c *codegen) emitReturn(f *Function) error {
	for idx, rp := range f.ResultParams {
		// For a method, the first result param is `self` (the out-param
		// receiver).  Its value is modified in-place through the caller's
		// pointer during the method body, so there is nothing to write back
		// at return — writing back would be a no-op self-store.
		if f.IsMethod && idx == 0 {
			continue
		}
		// The default writable-borrow ABI aliases the result param straight
		// onto the caller's storage; there is no private slot to copy back.
		// (memcpy(ptr, ptr) would also be an overlap violation.)
		if c.resultParamAlias[rp] {
			continue
		}
		plt, _ := c.ptype(rp)
		// #83 SROA guard: use memcpy for large aggregates.
		if c.shouldUseMemcpy(plt) {
			sz := c.typeSizeOperand(plt)
			c.emitMemcpy(c.paramPtr[rp], c.valSlot[rp], sz)
			continue
		}
		_, v := c.loadVal(rp)
		pp := c.paramPtr[rp]
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", plt, v, plt, pp)
	}
	if f.IsCoro && f.Coro != nil {
		return c.emitCoroReturn(f)
	}
	c.sb.WriteString("  ret void\n")
	return nil
}

// emitBuiltin emits a call to a builtin (registered in the builtin table) that
// has no real Nolang body in the MIR module. It mirrors the legacy call.go
// builtin dispatch and clears the `callee:<name>` gap class.
//
// Dispatch order matters and follows the shape of the table itself:
//
//	CLibCall      -> generic C call (largest family: os/fs/process/net)
//	LLVMIntrinsic -> scalar LLVM intrinsic (sqrt/fabs/...)
//	LLVMConv      -> scalar conversion
//	ForwardFunc   -> hand-written inline IR, by name
//
// CLibCall is checked first because a builtin may carry several annotations and
// the C-call ABI is the one flavour that a single generic implementation covers
// completely; everything else needs a name-specific lowering.
//
// removedMathIntrinsic lists the LLVM intrinsics that were REMOVED in LLVM 21
// (the transcendental math intrinsics, deprecated in LLVM 20 with no intrinsic
// replacement). The value is the libm function LLVM used to lower them to.
//
// 🔴 DO NOT LOWER THESE TO THE libm CALL. This table is a TRIPWIRE, not a
// lowering. The entire point of the pure-Nolang rewrite (src/std/number.no,
// src/std/math.no — commit "refactor(math): remove libm dependency") is that the
// toolchain links NO math library at all. Emitting `declare double @sin(...)`
// here puts `-lm` back on the link line and resurrects the cross-platform
// failure this refactor exists to remove (`undefined reference to
// log10/floor/exp` when linking on Linux x86_64).
//
// So a builtin registration that still names one of these intrinsics is a hard
// compile error (see emitBuiltin) that tells the author to implement it in std
// instead. The only LLVMIntrinsic left in the registry is `llvm.sqrt.f64`, which
// is a HARDWARE instruction (llvm.sqrt.f64 → fsqrt) and is deliberately absent
// from this table.
var removedMathIntrinsic = map[string]string{
	"llvm.sin.f64":   "sin",
	"llvm.cos.f64":   "cos",
	"llvm.tan.f64":   "tan",
	"llvm.asin.f64":  "asin",
	"llvm.acos.f64":  "acos",
	"llvm.atan.f64":  "atan",
	"llvm.atan2.f64": "atan2",
	"llvm.sinh.f64":  "sinh",
	"llvm.cosh.f64":  "cosh",
	"llvm.tanh.f64":  "tanh",
	"llvm.exp.f64":   "exp",
	"llvm.exp2.f64":  "exp2",
	"llvm.exp10.f64": "exp10",
	"llvm.log.f64":   "log",
	"llvm.log2.f64":  "log2",
	"llvm.log10.f64": "log10",
	"llvm.pow.f64":   "pow",
}

func (c *codegen) emitBuiltin(f *Function, inst *Inst, bm *builtin.BuiltinMethod) error {
	switch {
	case bm.CLibCall != nil:
		return c.emitBuiltinCLib(f, inst, bm)
	case bm.LLVMIntrinsic != "":
		// Scalar LLVM intrinsic (sqrt/...): double args -> double result.
		//
		// 🔴 LLVM 21 removed the transcendental intrinsics (sin/cos/tan/asin/
		// acos/atan/atan2/sinh/cosh/tanh/exp/exp2/exp10/log/log2/log10/pow) and
		// left no intrinsic replacement. Do NOT paper over that by calling the
		// libm function of the same name: it re-adds `-lm` to the link line and
		// breaks cross-platform builds (see removedMathIntrinsic). These
		// functions live in pure Nolang now (src/std/number.no, src/std/math.no)
		// and must be reached as ordinary calls, not as intrinsics.
		if libm, gone := removedMathIntrinsic[bm.LLVMIntrinsic]; gone {
			return c.failAbort(inst, codegenTraceID, "builtin %s is registered with the LLVM intrinsic %s, which LLVM 21 removed; lowering it to @%s would reintroduce the libm link dependency (-lm). Implement it in pure Nolang (src/std/number.no / src/std/math.no) and drop the LLVMIntrinsic registration instead.", inst.Sym, bm.LLVMIntrinsic, libm)
		}
		var argTys, argRegs []string
		for _, a := range inst.Args {
			lt, v := c.loadVal(a)
			argTys = append(argTys, lt)
			argRegs = append(argRegs, v)
		}
		callee := bm.LLVMIntrinsic
		argStr := ""
		for i, t := range argTys {
			v := argRegs[i]
			if i > 0 {
				argStr += ", "
			}
			argStr += t + " " + v
		}
		resSlot := c.valSlot[inst.Dst]
		if resSlot == "" {
			fmt.Fprintf(c.sb, "  call double @%s(%s)\n", callee, argStr)
			return nil
		}
		rl, _ := c.ptype(inst.Dst)
		if rl == "" {
			rl = "double"
		}
		r := fmt.Sprintf("%%bi.%d", c.loadSeq)
		c.loadSeq++
		fmt.Fprintf(c.sb, "  %s = call %s @%s(%s)\n", r, rl, callee, argStr)
		fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", rl, r, rl, resSlot)
		return nil
	case bm.LLVMConv != nil:
		return c.emitBuiltinConv(f, inst, bm)
	case bm.ForwardFunc != "":
		return c.emitBuiltinForward(f, inst, bm)
	default:
		return c.failAbort(inst, codegenTraceID, "unsupported builtin %s (no CLibCall/LLVMIntrinsic/LLVMConv/ForwardFunc) in func %s", inst.Sym, f.Name)
	}
}

// emitAllocSizeGuard emits an inline runtime check: if the i64 size operand is
// negative, trap. Used by the allocation builtins to reject negative cap/len
// that could not be folded at compile time (a variable, an option payload, ...).
// @llvm.trap() is declared unconditionally in the runtime prelude. Branching to
// a dedicated block (rather than a select) keeps the common path a single icmp.
func (c *codegen) emitAllocSizeGuard(size string) {
	c.loadSeq++
	neg := fmt.Sprintf("%%wcln.%d", c.loadSeq)
	c.loadSeq++
	okL := fmt.Sprintf("wclok.%d", c.loadSeq)
	c.loadSeq++
	badL := fmt.Sprintf("wclbad.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp slt i64 %s, 0\n", neg, size)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", neg, badL, okL)
	fmt.Fprintf(c.sb, "%s:\n", badL)
	c.sb.WriteString("  call void @llvm.trap()\n")
	c.sb.WriteString("  unreachable\n")
	fmt.Fprintf(c.sb, "%s:\n", okL)
}

// emitBuiltinAlloc lowers with-cap/with-len/with-len-cap: heap allocation builtins
// that build a %vec or %str-long by-value (data = malloc(cap*stride)). The result
// type (inst.Dst) selects the element stride: 8 for %vec, 1 for %str-long.
//
// Argument order is decided by the forward spelling:
//
//	with-cap(n)         -> cap=n,            len=0
//	with-len(n)         -> cap=n,            len=n
//	with-len-cap(l, c)  -> cap=c (Args[1]),  len=l (Args[0])  [global bare builtin and vec method form]
//
// Both the global `with-len-cap` and the vec method `vec.with-len-cap` share the
// (len, cap) order — there is no longer a reversed legacy forward spelling.
func (c *codegen) emitBuiltinAlloc(inst *Inst, ff string) error {
	lt, _ := c.ptype(inst.Dst)
	slot := c.valSlot[inst.Dst]
	if slot == "" {
		return i18n.Errorf("beppq99h", "builtin %s: no result slot", ff)
	}
	if len(inst.Args) == 0 {
		return c.failAbort(inst, codegenTraceID, "builtin %s expects an argument", ff)
	}
	// Overflow-default arithmetic yields ?T, and parse-time inference now types
	// such a binding `?i64` at the declaration — so a size expression like
	// `n * 2` reaches here as an %option value. The alloc size, memset size and
	// the %vec {len,cap} fields are i64 while %str-long uses u32; passing the %option
	// struct through emitted `call i8* @nolang_rc_alloc(i64 %lvN)` with %lvN
	// defined as `%option`, which opt-verify rejects ("defined with type
	// '%option' but expected 'i64'"). Peel the scalar payload first, mirroring
	// emitArith's operand unwrap.
	// with-len-cap takes (len, cap): cap is the SECOND argument. The other two
	// spellings (with-cap / with-len) are single-arg, so cap stays in Args[0].
	capIdx := 0
	if ff == "with-len-cap" {
		capIdx = 1
		if len(inst.Args) < 2 {
			return c.failAbort(inst, codegenTraceID, "builtin %s expects (len, cap)", ff)
		}
	}
	capT, capRaw := c.loadVal(inst.Args[capIdx])
	_, capV := c.unwrapOptionOperand(inst.Args[capIdx], capT, capRaw, "i64")
	// `ch chan[i64] = with-cap(8)`: the destination is a CHANNEL handle, not a
	// str/vec header, so the capacity argument means "ring slots" — not bytes.
	// Only with-cap makes sense (with-len would promise elements that do not
	// exist yet, and there is no way to fill them), so the other two spellings
	// are refused rather than silently ignored.
	if t := c.mirTypeOfValue(inst.Dst); t != nil && t.Kind == KindChan {
		if ff != "with-cap" && ff != "with-bound" {
			return c.failAbort(inst, codegenTraceID, "builtin %s cannot initialise a chan; use with-cap(n) or with-bound(n)", ff)
		}
		return c.emitChanMakeCap(inst, capV, ff == "with-bound")
	}
	var lenV string
	switch ff {
	case "with-cap":
		lenV = "0"
	case "with-len":
		lenV = capV
	case "with-len-cap":
		// (len, cap): len is the FIRST argument, cap was taken from Args[1].
		lenT, lenRaw := c.loadVal(inst.Args[0])
		_, lenV = c.unwrapOptionOperand(inst.Args[0], lenT, lenRaw, "i64")
	}
	// Reject negative cap/len at runtime. A negative size reaching here either
	// comes from a variable the compiler could not fold (compile-time diagnostics
	// cover literal/constant args), or from option unwrapping. Without this guard
	// the negative i64 is stored into a u32 header field and later zero-extended,
	// turning `with-len-cap(-1, 8)` into len=4294967295 — a heap-overrun hazard.
	// Emit an explicit branch to @llvm.trap() (declared unconditionally in the
	// runtime prelude) so the failure is loud rather than silent corruption.
	c.emitAllocSizeGuard(capV)
	if lenV != "0" && lenV != capV {
		c.emitAllocSizeGuard(lenV)
	}
	// The backing store holds ELEMENT-sized slots, so the stride comes from the
	// destination's own element type ([]str -> 16-byte %str-long, []?i64 ->
	// its own %option_<key>), not from a constant 8. elemTypeOfReceiver returns "i8"
	// for a str destination, which is exactly the 1-byte-per-slot string case.
	var szStr string
	if lt == "%str-long" {
		szStr = capV
	} else {
		szStr = c.allocBytesOperand(capV, c.elemTypeOfReceiver(inst.Dst))
	}
	// A zero-sized allocation must keep the canonical empty descriptor
	// {len=0, cap=0, data=null}. nolang_rc_alloc(0) returns a non-null 16-byte
	// allocator header; pairing that pointer with cap=0 violates the runtime
	// invariant that non-null cap=0 vectors are borrowed views. ensureVecBuffer
	// then refuses to grow them, and the first typed element access runs past the
	// header. The same descriptor also avoids an unreleasable empty-string leak.
	c.loadSeq++
	isEmpty := fmt.Sprintf("%%baz.%d", c.loadSeq)
	c.loadSeq++
	lAlloc := fmt.Sprintf("baA.%d", c.loadSeq)
	c.loadSeq++
	lEmpty := fmt.Sprintf("baE.%d", c.loadSeq)
	c.loadSeq++
	lDone := fmt.Sprintf("baD.%d", c.loadSeq)
	c.loadSeq++
	buf := fmt.Sprintf("%%bab.%d", c.loadSeq)
	c.loadSeq++
	mp := fmt.Sprintf("%%ba.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 0\n", isEmpty, szStr)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isEmpty, lEmpty, lAlloc)
	fmt.Fprintf(c.sb, "%s:\n", lAlloc)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, szStr)
	// Zero-init exactly the LIVE elements: [0, len). Slots in [len, cap) are not
	// part of the value, so they keep whatever malloc handed back — a buffer whose
	// capacity is asked for ahead of time exists precisely to be filled, and it
	// should not pay to zero slots it is about to overwrite.
	//
	// ONE RULE, three spellings (no special cases):
	//   with-len(n)        -> len = n, zero [0, n)
	//   with-len-cap(l, c) -> len = l, zero [0, l)
	//   with-cap(n)        -> len = 0, zero nothing at all
	//
	// WHY [0, len) AND NOT [0, cap): a slot has to be a defined empty value when
	// something READS it as live — `a[i] = v` drops the element it overwrites, and
	// a garbage %str-long there goes to @str_free -> free(<random pointer>).
	// Liveness is `i < len`, so zeroing [0, len) is exactly the set of slots that
	// can be read or dropped. Slots that become live LATER are the business of
	// whoever raises `len`, never of this allocation:
	//   - a subscript write past the end zeroes the gap it opens (emitExtendLen),
	//     but only for an element type that owns heap — a scalar hole is garbage,
	//     which is the same rule as [len, cap) itself;
	//   - a `.len = n` raise initialises NOTHING on purpose — see
	//     ensureContainerStorageForLen for the bufio.reader.fill counter-example;
	//   - so that a slot nobody initialised can still not be dropped, the drop in
	//     emitIndexStore is guarded on the slot being live.
	//
	// The clamp against the allocation size keeps `with-len-cap(100, 2)` — a
	// len > cap misuse — from turning into a heap overwrite. It folds away
	// whenever lenV == capV, which is every with-len and every with-len-cap(n, n).
	if lenV != "0" {
		zStr := lenV
		if lt != "%str-long" {
			// %str-long slots are 1 byte, so the byte count IS the length; a %vec
			// holds ELEMENT slots and needs the stride (see szStr above).
			zStr = c.allocBytesOperand(lenV, c.elemTypeOfReceiver(inst.Dst))
		}
		c.loadSeq++
		zOver := fmt.Sprintf("%%bzo.%d", c.loadSeq)
		c.loadSeq++
		zClamp := fmt.Sprintf("%%bzc.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = icmp ugt i64 %s, %s\n", zOver, zStr, szStr)
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", zClamp, zOver, szStr, zStr)
		c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
		fmt.Fprintf(c.sb, "  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", buf, zClamp)
	}
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)
	fmt.Fprintf(c.sb, "%s:\n", lEmpty)
	fmt.Fprintf(c.sb, "  br label %%%s\n", lDone)
	fmt.Fprintf(c.sb, "%s:\n", lDone)
	fmt.Fprintf(c.sb, "  %s = phi i8* [ null, %%%s ], [ %s, %%%s ]\n", mp, lEmpty, buf, lAlloc)
	c.loadSeq++
	if lt == "%vec" {
		s2 := c.vecFromParts(lenV, capV, mp)
		fmt.Fprintf(c.sb, "  store %%vec %s, %%vec* %s\n", s2, slot)
	} else {
		s2 := c.strLongFromParts(lenV, capV, mp)
		fmt.Fprintf(c.sb, "  store %%str-long %s, %%str-long* %s\n", s2, slot)
	}
	return nil
}

// emitBuiltinEprint lowers the variadic eprint(a, b, c): every non-void
// argument is written to stderr (fd 2) space-separated, with ONE trailing
// newline — the stderr twin of print's stdout behaviour (legacy io.errln).
//
// The accepted value types are the ones @eprint_* has runtime helpers for:
// %str-long, %txt, i64, i8 (byte), i32 (char) and i1 (bool, printed as 1/0
// exactly like print). Anything else (a float, a container, an option) is
// REPORTED rather than silently skipped: an argument that produces no output at
// all is the one failure mode that is invisible from the outside.
func (c *codegen) emitBuiltinEprint(inst *Inst) error {
	if len(inst.Args) == 0 {
		// `eprint()` writes nothing at all (while `print()` writes a bare
		// newline) — unchanged historical behaviour.
		return nil
	}
	for i, a := range inst.Args {
		lt, v := c.loadVal(a)
		if v == "" || lt == "void" {
			// Void operands (e.g. a unit/() expression or a void-returning
			// call) have no value to print; skip them, mirroring print's void
			// handling. Nothing was written, so no separator either.
			continue
		}
		if i > 0 {
			c.sb.WriteString("  call void @eprint_space()\n")
		}
		switch lt {
		case "%str-long":
			lReg := c.strLenI64(v)
			dReg := fmt.Sprintf("%%be.%d", c.loadSeq)
			c.loadSeq++
			fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", dReg, v)
			fmt.Fprintf(c.sb, "  call i64 @nolang_write(i32 2, i8* %s, i64 %s)\n", dReg, lReg)
		case "i64":
			fmt.Fprintf(c.sb, "  call void @eprint_i64(i64 %s)\n", v)
		case "i8":
			fmt.Fprintf(c.sb, "  call void @eprint_byte(i8 %s)\n", v)
		case "i32":
			// char is the i32 scalar; printed as the DECIMAL value of the code
			// point, matching print(c). SIGN-extended for the same reason as
			// print: valid code points are non-negative (so sext == zext), but
			// a negative char-arithmetic result like `"x" - "y"` is -1 and
			// must not come out as 4294967295.
			c.loadSeq++
			z := fmt.Sprintf("%%pez.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = sext i32 %s to i64\n", z, v)
			fmt.Fprintf(c.sb, "  call void @eprint_i64(i64 %s)\n", z)
		case "i1":
			// Same spelling as print(b): "true"/"false", never 1/0. Widening to
			// i64 and reusing eprint_i64 would print the i1 representation.
			fmt.Fprintf(c.sb, "  call void @eprint_bool(i1 %s)\n", v)
		case "%txt":
			// Build a transient %str-long { len, cap=len, data=&txt.data[0] }
			// and write it to fd 2 (mirrors the print(txt) path but to stderr).
			slot := c.valSlot[a]
			if slot == "" {
				return c.failAbort(inst, codegenTraceID, "eprint(txt) receiver has no slot in func %d", c.cf)
			}
			c.loadSeq++
			lGEP := fmt.Sprintf("%%etlg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lGEP, slot)
			c.loadSeq++
			lLd := fmt.Sprintf("%%etll.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = load i8, i8* %s\n", lLd, lGEP)
			c.loadSeq++
			l64 := fmt.Sprintf("%%etl6.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = zext i8 %s to i64\n", l64, lLd)
			c.loadSeq++
			dGEP := fmt.Sprintf("%%etdg.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dGEP, slot)
			c.loadSeq++
			dPtr := fmt.Sprintf("%%etdp.%d", c.loadSeq)
			fmt.Fprintf(c.sb, "  %s = bitcast [255 x i8]* %s to i8*\n", dPtr, dGEP)
			c.loadSeq++
			r2 := c.strLongFromParts(l64, l64, dPtr)
			lReg := c.strLenI64(r2)
			dReg := fmt.Sprintf("%%be.%d", c.loadSeq)
			c.loadSeq++
			fmt.Fprintf(c.sb, "  %s = extractvalue %%str-long %s, 2\n", dReg, r2)
			fmt.Fprintf(c.sb, "  call i64 @nolang_write(i32 2, i8* %s, i64 %s)\n", dReg, lReg)
		default:
			// Source span comes from the MIR call instruction (stamped by
			// HIR->MIR lowering); the function name stays in the message for
			// diagnostics that reach codegen from a std helper.
			return c.failDeferred(inst, codegenArgTraceID, "eprint expects str/i64/byte/char/bool arg, got %s in func %s", lt, c.fname[c.cf])
		}
	}
	c.sb.WriteString("  call void @eprint_nl()\n")
	return nil
}

func (c *codegen) emitTerm(f *Function, t *Term) error {
	switch t.Op {
	case OpReturn:
		// Write result-parameter values back to the caller-provided out-pointers,
		// then return. (Result params are owned by the caller, so the callee must
		// not drop them.)
		if err := c.emitReturn(f); err != nil {
			return err
		}
		return nil
	case OpBr:
		if len(t.Targets) >= 1 {
			fmt.Fprintf(c.sb, "  br label %%%s\n", c.labelFor[t.Targets[0]])
			return nil
		}
	case OpCondBr:
		if len(t.Args) >= 1 && len(t.Targets) >= 2 {
			vT, v := c.loadVal(t.Args[0])
			// A `?T` used as a branch condition — the short-circuit pipeline's
			// "did that node succeed?" test — means "the option HOLDS A VALUE",
			// i.e. tag 0. That is a load of the tag, never a comparison of the
			// option struct itself: an `%option` is a struct, so `icmp ne
			// %option %v, 0` is not valid IR at all (opt-verify rejects it),
			// which used to make any pipeline with a `?T` node in it fail to
			// compile.
			if isOptionType(vT) {
				// loadVal hands back a LOADED struct here (not a slot pointer),
				// so the tag comes from extractvalue rather than optLoadTag.
				// The tag is one byte: an option has three variants and the
				// width follows the variant count (layout.go tagWidth).
				c.loadSeq++
				tg := fmt.Sprintf("%%otg.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = extractvalue %s %s, 0\n", tg, vT, v)
				c.loadSeq++
				nb := fmt.Sprintf("%%cb.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = icmp eq i8 %s, 0\n", nb, tg)
				vT, v = "i1", nb
			}
			// A void condition has no producing instruction. The usual cause is
			// a legacy `(T, ok bool)` multi-target destructure against a `?T`
			// callee: lowerMultiAssign drops the extra target, so reading that
			// unbound name yields KindVoid / "undef". `icmp ne void undef, 0` is
			// invalid LLVM IR, so accumulate a diagnostic and stop emitting this
			// terminator instead; EmitLLVM surfaces c.errs as zodppsnm.
			if vT == "void" {
				c.diag(nil, codegenTraceID, "func %s: branch condition is void (no value produced); a multi-target assignment has more targets than the callee returns - consume the option with `x: { ok -> ... }` or `?=` instead of the legacy `(T, ok bool)` pair", c.fname[c.cf])
				return nil
			}
			// A non-scalar condition (str / vec / struct / array / float) is a
			// user source error, most often a value-match whose arm conditions
			// are string literals because the subject was omitted:
			//
			//   out = { 'std' -> ... }   ; wrong: no subject
			//   out = mode: { 'std' -> ... }  ; right
			//
			// Without a subject the parser lowers each arm's `'std'` literal to
			// an `if` condition, so vT is %str-long. Emitting `icmp ne %str-long
			// %v, 0` used to fail much later inside clang with the opaque
			// "integer constant must have integer type" and no source span.
			// Diagnose it here instead, at the condition's own source location.
			// Only scalars can be `icmp`-tested against 0, so this never fires
			// on valid code; `?T` was already reduced to i1 above.
			if !isScalarCondLT(vT) {
				c.diag(c.condDiagInst(t.Args[0]), codegenArgTraceID, "condition must be a bool or integer, got %s; a string/struct/array cannot be used as a condition - for a value match, give it a subject (`mode: { 'a' -> ... }`), otherwise compare explicitly (`s.len() > 0`)", vT)
				return nil
			}
			// Nolang booleans ride on i64 (the HIR `bool` type), but LLVM `br`
			// requires a strict i1. Coerce any non-i1 condition to i1 by testing
			// non-zero: `&&`/`||` results arrive as i64, comparison results as
			// i1, and both must land as i1 here.
			if vT != "i1" {
				c.loadSeq++
				nb := fmt.Sprintf("%%cb.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = icmp ne %s %s, 0\n", nb, vT, v)
				v = nb
			}
			// `Term.Sym == "cold"` marks a guard whose FALSE edge is the
			// error path (bounds check / overflow check). Attaching
			// branch_weights is what lets MachineBlockPlacement move the
			// cold "build the error value" block out of the fall-through
			// position; see the !4 metadata for the measurement.
			fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s%s\n", v, c.labelFor[t.Targets[0]], c.labelFor[t.Targets[1]], c.coldProf(t.Sym == "cold" && !branchWeightsOff))
			return nil
		}
	}
	return c.failAbort(nil, codegenTraceID, "malformed terminator %s", t.Op)
}
