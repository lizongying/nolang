// Package mir defines the Nolang mid-level intermediate representation.
//
// MIR sits between HIR (a de-pointered structural clone of the surface AST) and
// the LLVM backend. Unlike HIR it is explicitly control-flow-aware and
// memory-aware: every value carries an ownership tag (Owned/Borrowed), every
// function is a graph of basic blocks, and memory operations (Move/Clone/Drop/
// Borrow) are first-class instructions. This lets the compiler reason about and
// verify memory safety (no double-free, no use-after-move, exactly-one-drop)
// in one place instead of scattering the logic across a 450KB emitter.
//
// Design contract (mirrored from src/hir): the module is a set of flat slices
// indexed by typed IDs (FuncID, BlockID, InstID, ValueID, TypeID). There are no
// Go pointers between nodes, so the GC cost is proportional to the handful of
// slices the module owns. ID 0 of every slice is a reserved nil element.
//
// Dependency direction: mir depends on parser/hir only (hir -> mir). It does NOT
// import build/llvm, so it can be tested in isolation.
package mir

import (
	"os"
	"strings"

	"github.com/lizongying/nolang/ty"
)

// FieldPtrLayout enables the Phase 1 layout flip: a struct-typed field whose
// semantic tag is Owned/Borrow is laid out as a POINTER to its pointee (%T*)
// instead of inlining the pointee by value.
//
// It is behind a switch purely for ATTRIBUTION. The workspace carries other
// people's uncommitted changes, so the frozen golden baseline is not a valid
// "before" reference; the only reliable way to attribute a moved test is to
// compare the SAME binary with this on and off. Enable with NOLANG_FIELD_PTR=1.
//
// Default OFF until the flip is complete, because a half-applied flip is worse
// than none: with the layout changed but the borrow mechanism not yet in place,
// `child = T { p: src.p }` shares a pointer that drop then frees twice.
var FieldPtrLayout = os.Getenv("NOLANG_FIELD_PTR") != ""

// IsStructType reports whether raw names a struct whose layout this module
// knows: a struct declared in this package (including one declared later — see
// StructNames), an already-registered qualified std struct, or a bare name that
// resolves to exactly one qualified struct.
//
// The builtin inline descriptors str/vec/txt are deliberately NOT structs here:
// their ownership is decided by ClassifyOwnership, and `txt` is a plain 256-byte
// stack buffer that owns nothing — tagging it Owned would have made Phase 1
// emit a drop for it.
//
// Lives on Module (not on the lowerer) so the analysis passes and codegen ask
// the SAME question. It reads only StructNames / StructFields / the qualified
// suffix scan, so unlike internType it has no interning side effect and is safe
// to call at any point in the pipeline.
func (m *Module) IsStructType(raw string) bool {
	switch raw {
	case "", "str", "vec", "txt":
		return false
	}
	if m.StructNames[raw] {
		return true
	}
	if _, ok := m.StructFields[raw]; ok {
		return true
	}
	if strings.Contains(raw, ".") {
		return false
	}
	return m.uniqueQualifiedStruct(raw) != ""
}

// FieldIsPointer reports whether a field's slot holds a `%T*` rather than an
// inlined `%T`.
//
// Three guards, all deliberate:
//
//  0. An explicit `#{inline=...}` wins outright, and it wins in BOTH states of
//     NOLANG_FIELD_PTR. That is the whole point of the annotation: it is how a
//     field opts into the layout the module-wide default does not give it.
//     `#{inline=false}` is therefore NOT a synonym for "no annotation" — it
//     forces a pointer even when the default is by-value.
//
//  1. `FieldTagInline` short-circuits. Inline is the ZERO value of FieldTag, so
//     any FieldInfo that never went through tag analysis keeps the pre-existing
//     by-value layout. That is what makes this flip safe to land incrementally:
//     an untagged field can never silently become a pointer.
//
//  2. The field's type must be a STRUCT. Owned leaves (str / vec / []T / map)
//     are tagged Owned too, but they are already-owned inline descriptors whose
//     layout must not change — `str.data` in particular is the descriptor's own
//     raw buffer, and pointerizing it would add a hop and break the drop walk.
//     `?T` (T a struct) is Owned as well, but its payload stays inline; giving
//     it a pointer is a separate step (see the plan's L1 item 5). The checker
//     rejects `#{inline}` on any of these, so guard 0 can only ever be reached
//     for a struct — the IsStructType below keeps that true even for a
//     FieldInfo built without the checker having run.
//
// Note the test is on the field's WHOLE type, not its element: `[N]T` and `[]T`
// are not structs, so their elements stay inline by design (the
// container-element decision). That falls out of this check rather than being a
// separate special case.
func (m *Module) FieldIsPointer(f FieldInfo) bool {
	switch f.Layout {
	case FieldLayoutInline:
		return false
	case FieldLayoutPointer:
		return m.IsStructType(f.TypeRaw)
	}
	if !FieldPtrLayout {
		return false
	}
	if f.Tag == FieldTagInline {
		return false
	}
	return m.IsStructType(f.TypeRaw)
}

// StructKeyOf resolves a raw struct name to the key StructFields is registered
// under. A bare name may live under its module-qualified key (`utsname` ->
// `os.utsname`), so an exact miss falls back to a suffix scan.
func (m *Module) StructKeyOf(raw string) string {
	if raw == "" {
		return ""
	}
	if _, ok := m.StructFields[raw]; ok {
		return raw
	}
	for k := range m.StructFields {
		if k == raw || strings.HasSuffix(k, "."+raw) {
			return k
		}
	}
	return ""
}

// StructPtrFieldIdxs returns the indices of key's fields whose slot is a `%T*`,
// in declaration order. Returns nil for an unknown key.
func (m *Module) StructPtrFieldIdxs(key string) []int {
	fields := m.StructFields[key]
	var out []int
	for i := range fields {
		if m.FieldIsPointer(fields[i]) {
			out = append(out, i)
		}
	}
	return out
}

// StructHasPtrFields reports whether any of key's fields is pointer-laid-out,
// i.e. whether a value of this struct owns separately-allocated pointees that a
// bitwise copy would SHARE and that a drop must therefore free.
func (m *Module) StructHasPtrFields(key string) bool {
	return len(m.StructPtrFieldIdxs(key)) > 0
}

// StructOwnedLeafFieldIdxs returns the indices of key's fields whose descriptor
// is inline in the struct yet owns a separately allocated buffer: owned strings
// generally, and owned slices only for struct keys explicitly approved by
// ownedVecLeafAllowed after clone/drop coverage and corpus validation.
//
// These share EXACTLY like pointees do: a bitwise struct copy copies the
// {len,cap,data} triple and both structs end up freeing the same buffer. The
// only difference from a pointer field is that the descriptor is inline instead
// of a `%T*`, which is why StructPtrFieldIdxs (and therefore every "does this
// struct need a deep copy / a recursive drop" decision) never saw them.
//
// Deliberately restricted to types this backend can actually deep-copy: widening
// it to every Owned leaf would make the analysis promise a copy that emitClone
// cannot perform, which is worse than sharing (the destination would look
// independent while still aliasing).
func (m *Module) StructOwnedLeafFieldIdxs(key string) []int {
	fields := m.StructFields[key]
	var out []int
	for i := range fields {
		if m.IsStructType(fields[i].TypeRaw) {
			continue // structs are handled by the pointee walk
		}
		ty := m.Type(m.internType(fields[i].TypeRaw))
		if ty == nil || !ty.Owned {
			continue
		}
		switch ty.Kind {
		case KindStr:
			out = append(out, i)
		case KindSlice:
			// A `%vec` (slice) leaf owns its backing buffer. It is only opted in
			// for the container structs of the §4.3 map-storage ownership landing
			// (see ownedVecLeafAllowed): opting in makes the clone and drop walks
			// deep-copy / deep-free this leaf, so a struct whose `%vec` field is
			// actually a borrowed view must stay OUT, or the drop walk frees a
			// buffer the struct does not own.
			if m.ownedVecLeafAllowed(key) || m.ownedVecBorrowRead(key) {
				out = append(out, i)
			}
		}
	}
	return out
}

// StructFieldIsOwnedLeaf reports whether field idx of struct key is one of the
// owned leaves StructOwnedLeafFieldIdxs enumerates — i.e. it owns heap that the
// clone and drop walks must deep-copy / deep-free. Read clones (emitGetField /
// emitSetField) and isBorrowRead consult this so a cloned %vec read is dropped
// exactly when its field's buffer is, and never before the classifier opts the
// struct in (which is what keeps the clone and the drop in lockstep).
func (m *Module) StructFieldIsOwnedLeaf(key string, idx int) bool {
	for _, j := range m.StructOwnedLeafFieldIdxs(key) {
		if j == idx {
			return true
		}
	}
	return false
}

// ownedVecLeafAllowed gates the widening of StructOwnedLeafFieldIdxs to include
// owned %vec (slice) leaves. It is the per-tier allowlist for the map-storage
// ownership landing (NOLANG-OWNERSHIP-MODEL.md §4.3): only container struct
// types whose %vec leaves are genuinely owned-by-the-struct buffers are opted
// in, rolled out one tier at a time with a full corpus sweep between tiers.
//
// Rollout contract: only types proven to own their backing buffers may be opted
// in, and each tier needs a full corpus compile+run sweep before the gate opens.
// hashmap_* / static_hashmap_* is tier 1. set_* / heap_* are deliberately NOT
// tier 2 as written: their init(data) API accepts fixed-array views and callers
// use the supplied array after init (tests/set.no passes bbuf to union after
// bset.init(bbuf)). Treating those fields as owned copies breaks that contract.
// Revisit only if the API ownership semantics are intentionally changed.
//
// Ownership: the list is the GATE, so an empty list means "no struct opts in"
// and StructOwnedLeafFieldIdxs keeps seeing owned %vec leaves exactly as it did
// before this landing. Landing a tier is appending one prefix; un-landing it is
// deleting one. Nothing else in the compiler has to change, because the clone
// walk, the drop walk and isBorrowRead all read the same classifier — which is
// what keeps them in lockstep by construction rather than by convention.
//
// TIERS
//
//	tier 1  hashmap_ / static_hashmap_ — LANDED, on the back of the exact
//	        matched 692-file compile+run A/B sweep (build rc, run rc and stdout
//	        sha identical on every file; the single intentional difference is
//	        tests/map-more.no (deep-copy section), which is the Rule 1 fix itself).
//	        Measured on the same probe the doc uses: `m [str]i64 = {}` + put
//	        went from 164 MB @ 200k / 651 MB @ 800k (linear, unbounded) to
//	        1.88 MB @ 200k / 1.80 MB @ 800k (flat), with the never-puts
//	        negative control flat on both sides.
//
//	        The first activation crashed in hashmap_i64_i64_put because
//	        isBorrowRead inserted a drop for ordinary %vec field reads that
//	        emitGetField had not cloned (only the option path cloned). Fixed by
//	        cloning ordinary owned leaves too; guarded by
//	        TestOwnedVecLeafFieldReadIsCloned, which was verified to fail with
//	        the clone short-circuited.
//	tier 2  json_ (json.json-pool) — LANDED, on the back of the same 692-file
//	        compile+run A/B sweep discipline (build rc, run rc and stdout sha
//	        identical on every file; the four lines that differed were all
//	        reproduced as non-attributable by serial re-runs: two tests/*-os.no
//	        that print mkstemp names, an async test that prints a heap address,
//	        and https-server.no which only timed out under -P load).
//	        json-pool.init writes .nodes/.strs/.ec/.ek/.en = with-len(0), i.e.
//	        it OWNS its buffers — unlike set_/heap_, which adopt caller arrays —
//	        so the %vec leaves can be cloned and freed. This is the largest win
//	        of the rollout: the doc probe (p = json-pool {} + init + parse) went
//	        from 130.9 MB @ 50k / 260.0 MB @ 100k (slope 2.58 KB/iter) to
//	        8.6 / 14.7 MB (slope 0.12 KB/iter).
//	        Landing it REQUIRED fixing @str_clone / @str_from_const first: both
//	        handed back a cap == 0 block for the empty string, and cap == 0 is
//	        exactly what @str_free/@vec_free read as "borrowed view, owns
//	        nothing, skip me" — so every clone/materialisation of '' leaked. A
//	        read of an owned []str leaf deep-clones the whole vec, and
//	        json-pool.strs holds nothing but '' values, so the tier turned a
//	        fixed per-value leak into one proportional to the node count. See
//	        the empty-string arms in codegen.go and str_empty_clone_test.go.
//	tier 3+ set_ / heap_ are deliberately NOT queued: their init(data) API
//	        accepts fixed-array views and callers keep using the array they
//	        passed (tests/set.no hands bbuf to union after bset.init(bbuf)).
//	        Classifying that field as an owned copy would free a buffer the
//	        caller still owns — an API ownership change, not a bug fix.
//
// Structs outside this list stay OUT until their actual buffer ownership is
// established: StructHasOwnedLeafFields fans out to ~25 call sites, so a
// blanket opt-in flips every %vec-bearing struct at once.
var ownedVecLeafTiers = []string{"hashmap_", "static_hashmap_", "json_"}

// ownedVecBorrowReadTiers opts a struct's %vec leaves into the clone/drop walks
// while keeping FIELD READS as borrows (retain/release), the way every non-opted
// -in %vec field already behaves. The difference from ownedVecLeafTiers is the
// read side: cloning on every read of e.g. `sql-parser.tokens` created a private
// deep copy of the whole token vector (and of every token) on each `.peek()`,
// which the drop analysis could not always release, turning a 5.5 MB leak into
// 13 MB. Struct copies and field stores still deep-copy, so an alias never
// outlives its owner; a read that only borrows stays cheap and refcounted.
var ownedVecBorrowReadTiers = func() []string {
	tiers := []string{
		"ast_sql_program", "ast_sql_node", "parser_sql_parser", "token_tokenizer", "token_token",
		"db_memory_db", "db_db_execution", "db_db_row",
		"schema_db_row", "schema_db_table", "schema_db_catalog",
		"analyzer_analysis_scope", "analyzer_bound_source", "analyzer_sql_analyzer",
		"expr_exec_source", "expr_exec_context",
		"select_exec_group", "select_exec_sort_row",
		// bufio.reader owns the caller-supplied buffer it deep-copies in
		// reader.init (`r.buf = buf`). Without this tier the %vec leaf is
		// neither cloned on the drop walk nor freed by the struct destructor:
		// the struct is classified owned=false, gets no drop, so the deep copy
		// made at init leaks (measured 4112 B/call with a 4096-byte buffer,
		// LSan stack in _nolang_main). Opting into the BORROW-READ tier (not
		// ownedVecLeafTiers) keeps field reads cheap retain/release — cloning
		// the whole 4 KB buffer on every `.buf` read in fill()/read-line() would
		// be a large regression — while making the drop walk free the field.
		// NOLANG_FIX_BUFIO_READER_OWNED=0 restores the pre-fix behaviour for A/B.
		"bufio_reader",
	}
	if os.Getenv("NOLANG_FIX_BUFIO_READER_OWNED") == "0" {
		tiers = tiers[:len(tiers)-1]
	}
	return tiers
}()

// vecFieldOwnUniversal gates the universal borrow-read tier (see
// ownedVecBorrowRead). Default ON; NOLANG_FIX_VEC_FIELD_OWN=0 restores the
// pre-fix bare field store for A/B benchmarking.
var vecFieldOwnUniversal = os.Getenv("NOLANG_FIX_VEC_FIELD_OWN") != "0"

// outBorrowEscapeFix gates the out-param branch of borrowReleaseValues
// (analysis.go): a borrow reference moved into a RESULT PARAMETER escapes to
// the caller, so the callee must not spend the retain's +1 at scope exit.
// Default ON; NOLANG_FIX_OUT_BORROW_ESCAPE=0 restores the pre-fix
// release-on-out-param for A/B benchmarking.
var outBorrowEscapeFix = os.Getenv("NOLANG_FIX_OUT_BORROW_ESCAPE") != "0"

// ownedVecBorrowReadField narrows ownedVecBorrowRead to ONE field: only a
// %vec leaf keeps the borrow-on-read behaviour. An owned `str` field read is
// still deep-cloned (isBorrowRead returns false for it), and suppressing that
// clone would hand out the receiver's buffer as an owned value — the double
// free this whole gate exists to avoid.
func (m *Module) ownedVecBorrowReadField(key string, idx int) bool {
	if !m.ownedVecBorrowRead(key) {
		return false
	}
	fields := m.StructFields[key]
	if idx < 0 || idx >= len(fields) {
		return false
	}
	ty := m.Type(m.internType(fields[idx].TypeRaw))
	return ty != nil && ty.Kind == KindSlice
}

func (m *Module) ownedVecBorrowRead(key string) bool {
	nk := strings.NewReplacer("-", "_", ".", "_").Replace(key)
	for _, prefix := range ownedVecBorrowReadTiers {
		if strings.HasPrefix(nk, prefix) {
			return true
		}
	}
	// UNIVERSAL BORROW-READ TIER (2026-12-20): every remaining struct's %vec
	// leaf joins the clone/drop/store walks with FIELD READS kept as borrows.
	//
	// The gap this closes is the bare field store: for a struct outside every
	// tier, `o.items = src` emitted a plain `store %vec` — the field ALIASED
	// the source's backing buffer while the source kept its own drop. The
	// source's reassignment (or any drop) then freed a buffer the field still
	// read: `o.items = local; local = []inner; o.items[3]` SIGTRAP'd inside
	// vec_retain's rc-header magic check, on v0.4.82, official v0.4.84 and the
	// fixed tree alike (tests/mem-safety/vec-field-store-own.no).
	//
	// Joining the walks makes every path agree by construction, the same
	// lockstep the tiered rollout relies on:
	//   - field store  -> emitOwnedLeafFieldStore deep-clones (cap-preserving
	//     @__nolang_vec_bufclone) and frees the old occupant;
	//   - struct copy  -> emitLeafFieldsClone / emitStructCloneHelper clone the
	//     leaf, so a bitwise share never reaches the drop walk;
	//   - struct drop  -> emitStructDropHelper frees the leaf (the struct now
	//     exclusively owns a buffer it was handed a copy of);
	//   - field read   -> UNCHANGED: emitGetField's clone condition and
	//     isBorrowRead both consult ownedVecBorrowRead(Field), so reads stay
	//     retain/release borrows with zero read-path cost. This is exactly the
	//     property the bufio_reader tier was landed for, applied everywhere.
	//
	// ownedVecLeafAllowed keys (hashmap_/static_hashmap_/json_) are EXCLUDED:
	// they keep the FULL contract whose field reads deep-clone
	// (TestOwnedVecLeafFieldReadIsCloned); flipping them to borrow-read here
	// would silently change their read semantics.
	//
	// The BUILTIN container descriptor keys ("vec"/"str"/"txt" — they ARE in
	// StructFields as layout metadata) are excluded for a harder reason: their
	// `data` field registers with the container's own type (`vec.data` is a
	// `vec`), so under the tier StructOwnedLeafFieldIdxs would report field 2
	// as an owned %vec leaf — and optStoreBoxedPayloadNoTag's leaf walk would
	// then GEP field 2 of a BOXED %vec payload (the data-POINTER slot), load a
	// whole %vec descriptor from it (8 bytes past a 16-byte box) and
	// vec_clone the garbage: measured SIGSEGV, deterministic, in
	// tests/mem-safety/async-str-result.no under
	// NOLANG_OPTION_PAYLOAD_INLINE_THRESHOLD=8. A user struct's vec FIELD and
	// the vec descriptor ITSELF are different things; the tier is only about
	// the former.
	if key == "vec" || key == "str" || key == "txt" {
		return false
	}
	if vecFieldOwnUniversal && !m.ownedVecLeafAllowed(key) {
		return true
	}
	return false
}

func (m *Module) ownedVecLeafAllowed(key string) bool {
	if len(ownedVecLeafTiers) == 0 {
		return false
	}
	// MIR struct keys use dashes (`hashmap-str-i64`) AND, for a struct declared
	// inside a module, a dot as the module separator (`json.json-pool`,
	// `bigint.bigint`); the tier list is written the way the emitted LLVM type
	// reads (`%hashmap_str_i64`, `%json_json_pool`). Normalise both here rather
	// than at every call site — normalising only the dash makes a dotted tier a
	// SILENT no-op (measured: `json_` matched nothing until the dot was handled).
	nk := strings.NewReplacer("-", "_", ".", "_").Replace(key)
	for _, prefix := range ownedVecLeafTiers {
		if strings.HasPrefix(nk, prefix) {
			return true
		}
	}
	return false
}

// StructHasOwnedLeafFields reports whether a bitwise copy of this struct would
// share an inline owned buffer with the source.
//
// It looks THROUGH inline nested structs, because their storage is part of this
// struct's own bytes — `outer { sub inner }` with `inner { name str }` shares
// inner's buffer exactly as if `name` were declared on outer. Without the
// recursion, outer is classified as owning no heap, so it gets neither a drop
// nor a deep copy; the leaves then leak (measured: 206 MB vs 4.7 MB for the
// equivalent single-level struct).
//
// The recursion is bounded and skips built-in containers: `%vec` and friends
// ARE in StructFields (see the blocklist note in the plan), so an unguarded
// walk would classify any struct holding a `[]str` field as owning a `str`.
func (m *Module) StructHasOwnedLeafFields(key string) bool {
	return m.structHasOwnedLeafFields(key, 0)
}

func (m *Module) structHasOwnedLeafFields(key string, depth int) bool {
	if depth > 8 {
		return false
	}
	if len(m.StructOwnedLeafFieldIdxs(key)) > 0 {
		return true
	}
	for i := range m.StructFields[key] {
		f := m.StructFields[key][i]
		if m.FieldIsPointer(f) || !m.IsStructType(f.TypeRaw) {
			continue // pointees are a separate allocation, not inline bytes
		}
		sub := m.StructKeyOf(f.TypeRaw)
		if sub == "" || sub == "vec" || sub == "str" || sub == "txt" {
			continue
		}
		if m.structHasOwnedLeafFields(sub, depth+1) {
			return true
		}
	}
	return false
}

// SetFieldConsumesRHS reports whether `recv.field = v` genuinely TRANSFERS
// ownership of an owned RHS into the field — i.e. whether the codegen stores
// the RHS's OWN buffer into the field instead of an independent copy.
//
// It exists because OpSetField.MovesArg is what tells insertDrops to suppress
// the RHS temporary's drop, and that is only sound when the codegen MOVES.
// emitSetField's decision, mirrored here exactly:
//
//   - an owned leaf field (a `str` always; a `%vec` leaf opted in by
//     ownedVecLeafAllowed) is CLONED by emitOwnedLeafFieldStore, and a
//     struct-typed or pointer field is DEEP-COPIED by cloneStructFieldLeaves.
//     The field then owns its own buffer, so the RHS temporary is NOT consumed
//     and must still be dropped. Claiming otherwise leaked one buffer per
//     assignment — measured 32 B/iter for a `str` field and 32 B/iter for a
//     struct field over 600k iterations, and the same shape inside a struct
//     literal (lowerStructLit's own MovesArg).
//   - a container field the codegen merely BITWISE-STORES (`%vec` outside the
//     tier allowlist, a map, an `%option`) SHARES the RHS's buffer, so the
//     field really does take ownership and the RHS temporary must not be
//     freed. That is the original reason MovesArg exists: without it
//     `.keys = with-len(n)` inside hashmap.rehash drops the freshly allocated
//     slice right after the store and every later read crashes (tests/map.no).
//
// Anything the predicate cannot resolve (unknown receiver type, an option
// receiver that does not peel, a projection) keeps the historical "consumes"
// answer. The asymmetry is deliberate: a missed fix is a leak, a wrong fix is
// a use-after-free.
func (m *Module) SetFieldConsumesRHS(recv ValueID, fieldName string) bool {
	key, idx, ok := m.setFieldTarget(recv, fieldName)
	if !ok {
		return true
	}
	if m.StructFieldIsOwnedLeaf(key, idx) {
		return false
	}
	f := m.StructFields[key][idx]
	if m.FieldIsPointer(f) {
		return false
	}
	if m.IsStructType(f.TypeRaw) {
		if sub := m.StructKeyOf(f.TypeRaw); sub != "" && m.StructHasOwnedLeafFields(sub) {
			return false
		}
	}
	return true
}

// setFieldTarget resolves the (structKey, fieldIndex) that emitSetField will
// write for `recv.field = v`, or ok=false when it cannot be determined.
// `?T.field = v` peels the option first, exactly as emitSetField does.
func (m *Module) setFieldTarget(recv ValueID, fieldName string) (string, int, bool) {
	if recv <= NoVal || fieldName == "" {
		return "", 0, false
	}
	v := m.Value(recv)
	if v == nil {
		return "", 0, false
	}
	t := m.Type(v.Type)
	if t == nil {
		return "", 0, false
	}
	raw := t.Raw
	if t.Kind == KindOption {
		if t.T == nil || t.T.Kind != ty.Option || t.T.Elem == nil {
			return "", 0, false
		}
		raw = t.T.Elem.Raw()
	}
	key := m.StructKeyOf(raw)
	if key == "" {
		return "", 0, false
	}
	idx, ok := m.FieldIndex(key, fieldName)
	if !ok {
		return "", 0, false
	}
	return key, idx, true
}

// typeOwnsHeap is the drop machinery's ownership test: the pre-existing owner
// set (`Type.Owned`: str / vec / []T / map / ?owned) OR a struct whose pointer
// layout gives it separately-allocated pointees.
//
// Deliberately SEPARATE from Type.Owned. Type.Owned is stamped into TypeMap at
// intern time and also drives the calling convention and clone decisions, so
// widening it there would change the ABI for every struct. This predicate is
// consulted only by insertDrops / checkDropCount / isBorrowRead.
func (m *Module) typeOwnsHeap(ty *Type) bool {
	if ty == nil {
		return false
	}
	if ty.Owned {
		return true
	}
	// An OPTION owns heap through its PAYLOAD — see OptionOwnsHeap. `?i64`
	// owns nothing and keeps its (correct) no-op drop; `?big` owns the box the
	// codegen had to malloc because `big` does not fit the payload slot.
	if ty.Kind == KindOption {
		return m.OptionOwnsHeap(ty.Raw)
	}
	if ty.Kind == KindChan {
		// A channel handle is an opaque i8* to a heap %chancb (plus its ring
		// and any owned payload clones). It needs a drop, but must NOT be made
		// Type.Owned: that flag also drives binding aliasing and the calling
		// convention, and a chan PARAMETER is the caller's handle (dropping it
		// in the callee frees a channel the caller still uses).
		return true
	}
	if ty.Kind != KindStruct {
		return false
	}
	// Inline owned leaves share exactly like pointees: a bitwise struct copy
	// copies the {len,cap,data} triple, so without a deep copy BOTH copies
	// would free one buffer. Now that every by-value write path deep-copies
	// them — struct assignment (emitLeafStructClone), field set (emitSetField),
	// and container element writes (cloneStructElemLeaves) — the drop can
	// finally own them. Deliberately NOT gated on FieldPtrLayout: sharing an
	// inline str buffer is a property of the bitwise copy, identical in both
	// switch states, while the frees that make it observable run in both.
	if m.StructHasOwnedLeafFields(m.StructKeyOf(ty.Raw)) {
		return true
	}
	// NOT gated on FieldPtrLayout. A field can be a pointer WITHOUT the flag,
	// via `#{inline=false}`: StructHasPtrFields already asks the real question
	// (it goes through FieldIsPointer), so gating here on the global switch
	// would under-report for exactly the field the annotation asked to
	// pointerize — and an under-reported owner is a leaked pointee.
	if ty.Kind != KindStruct {
		return false
	}
	return m.StructHasPtrFields(m.StructKeyOf(ty.Raw))
}

// OptionOwnsHeap reports whether a `?T` value owns heap memory and therefore
// needs a real drop (emitOptionDrop) rather than the no-op a scalar option
// gets.
//
// An option owns heap in exactly three ways:
//
//   - the PAYLOAD owns heap — `?str`, `?vec`, `?[]T`, `?map`. This is the same
//     question ClassifyOwnership already answers for a plain value.
//
//   - the payload is heap-BOXED, i.e. it does not fit the inline payload slot
//     (§4.1: anything above `option-payload-inline-threshold` bytes, default 256). The
//     BOX is a malloc the codegen made for this option, so it is the option's
//     to free — even when the payload is a POD struct that owns nothing itself
//     (`big { pad [32]i64 }`).
//
//   - the payload is an INLINE struct that owns heap through its own fields —
//     `?json` (a pointer field to a pool), `?person` (an owned `str` leaf).
//     The option's drop frees those through emitOptionPayloadContentFree's
//     struct arm, and every path that PRODUCES such an option gives it its own
//     copy of them: the wrap (`o ?T = y`) goes through optionCopySharesHeap's
//     OpOptionWrap case, so a live source becomes an OpClone that deep-copies
//     the payload (emitClone's option-destination branch), and a dead one is a
//     genuine transfer. That is what makes the option a real owner here rather
//     than the aliasing hazard it would be without the clone half.
//
// The third case is the one the model doc recorded as a deliberate gap
// (§4.2(a)) and it was the sole cause of the `json.parse` loop leak: a `?json`
// local is re-bound every iteration, and with no drop emitted for the option
// each iteration leaked its whole json pool.
func (m *Module) OptionOwnsHeap(raw string) bool {
	ot := m.tyOf(raw)
	if ot.Kind != ty.Option || ot.Elem == nil {
		return false
	}
	elem := ot.Elem.Raw()
	if ClassifyOwnership(elem) {
		return true
	}
	if m.OptionPayloadBoxed(elem) {
		return true
	}
	// The err variant's payload is a property of the OPTION, not of its element:
	// a `?i64` whose ok payload is a plain inline i64 still owns a heap box when
	// it holds a structured err, and dropping it is the only thing that frees
	// that box.
	if m.ErrPayloadOwnsHeap() {
		return true
	}
	// A tagged enum stores its payload inline, but that payload can own heap
	// (for example `sql-value.text(str)`). The enum destructor is tag-switched,
	// so the option must use it exactly as it uses a struct destructor.
	if et := m.Type(m.internType(elem)); et != nil && et.Kind == KindEnum && m.enumPayloadFreeable(et) {
		return true
	}
	return m.inlineStructPayloadOwnsHeap(elem)
}

// inlineStructPayloadOwnsHeap reports whether an option payload named elemRaw is
// a struct the option's drop would free heap through: pointer-laid-out fields
// (pointees) or inline owned leaves.
//
// It is deliberately the EXACT predicate emitOptionPayloadContentFree switches
// on, and it is shared by the three places that must agree about it:
// OptionOwnsHeap (does the option need a drop at all),
// optionCopyOwnsPayload (does an option→option copy have to clone), and
// emitOptionDrop's inline default branch (route to the struct destructor).
// Spelling it out at each site is how those three drift apart, and the failure
// mode of a drift is a double free, not a leak.
func (m *Module) inlineStructPayloadOwnsHeap(elemRaw string) bool {
	key := m.StructKeyOf(elemRaw)
	if key == "" {
		return false
	}
	return m.StructHasPtrFields(key) || m.StructHasOwnedLeafFields(key)
}

// OptionPayloadBoxed reports whether a payload of raw type elemRaw is heap-
// boxed, i.e. does not fit the inline payload slot.
//
// The measurement goes through the EMITTER's own code — a throwaway codegen
// with only `mod` set, then optionPayloadLLVMType + llvmTypeSizeUpper, which
// are pure functions of the Module (they reach it through c.mod). That matters:
// this answer decides whether the analysis exempts an option→option copy's
// source from dropping, and the emitter decides whether it re-boxes it. If the
// two ever disagreed, one side would free a box the other shared.
// Reimplementing the size rules here instead is precisely how they would drift.
//
// An unsizable payload counts as boxed: the emitter boxes what it cannot prove
// fits (see optionPayloadInline), and over-reporting here only costs a drop
// that emitOptionDrop turns into a no-op.
func (m *Module) OptionPayloadBoxed(elemRaw string) bool {
	if v, ok := m.optBoxed[elemRaw]; ok {
		return v
	}
	c := newLayoutCodegen(m)
	boxed := true
	if lt := c.optionPayloadLLVMType(elemRaw); lt != "" {
		boxed = c.optLayoutOfPayload(lt).Boxed
	}
	if m.optBoxed == nil {
		m.optBoxed = map[string]bool{}
	}
	m.optBoxed[elemRaw] = boxed
	return boxed
}

// ErrPayloadOwnsHeap reports whether dropping an option that currently holds an
// ERR must free heap — i.e. whether the option's err-variant payload is boxed
// (a pointer in slot[0]) or is a struct owning heap.
//
// It is the err-variant counterpart of OptionPayloadBoxed and feeds the same
// two decisions: OptionOwnsHeap (does `?T` need a drop at all) and
// optionCopyOwnsPayload (must an option→option copy clone). A `?i64` is the
// case that flips: its ok payload is a plain inline i64, but once the err
// payload is a ~72-byte err.err it is boxed, so the option DOES own heap and a
// bitwise copy would leave both sides freeing one box.
func (m *Module) ErrPayloadOwnsHeap() bool {
	if m.OptionErrRaw == "" || m.OptionErrRaw == "str" {
		return false
	}
	return newLayoutCodegen(m).errPayloadOwnsHeap()
}

// ---------------------------------------------------------------------------
// IDs
// ---------------------------------------------------------------------------

type (
	FuncID  int32
	BlockID int32
	InstID  int32
	ValueID int32
	TypeID  int32
	ConstID int32
)

const (
	NoFunc  FuncID  = 0
	NoBlock BlockID = 0
	NoInst  InstID  = 0
	NoVal   ValueID = 0
	NoType  TypeID  = 0
	NoConst ConstID = 0
)

// ---------------------------------------------------------------------------
// Ops
// ---------------------------------------------------------------------------

type Op uint16

const (
	OpInvalid Op = iota

	// terminators
	OpReturn
	OpBr
	OpCondBr
	OpSwitch

	// memory
	OpAlloc // stack/heap slot (carries Owned flag via its type)
	OpLoad  // load from a slot
	OpStore // store into a slot
	OpMove  // transfer ownership: source becomes invalid, drop follows dest
	// ⚠️ OpMove has TWO encodings (fresh value vs EmitMoveInto assignment) and
	// every consumer must read both — see moveSrc/moveDst in analysis.go.
	OpClone  // deep copy (heap duplicated); both source and dest stay owned
	OpDrop   // destructor + @free (owned, exactly once)
	OpBorrow // take a reference (no ownership transfer)
	// OpRetain bumps the refcount of the heap buffer behind an ALIASED value.
	//
	// A container element/field read (OpIndex / OpGetField / OpEnumField / the
	// option->slice peel) hands out a bitwise copy of the owner's descriptor,
	// so two values name the SAME buffer. Under the header ABI (P4) that is
	// only safe if the copy is refcounted: the grow path releases the old
	// buffer, and a release of a still-referenced buffer is a use-after-free.
	// insertDrops emits one OpRetain per borrow read, and the matching
	// OpRelease when that reference dies.
	OpRetain
	// OpRelease gives back the reference an OpRetain took. It is the SHALLOW
	// dual of OpDrop, and it must be a separate op rather than an OpDrop
	// because the two differ in exactly the case that matters: a borrow's
	// buffer is OWNED BY THE CONTAINER it was read from (`x = a[0]` names a
	// buffer belonging to `a`'s element), so disposing of x must not free that
	// element's contents. OpDrop dispatches on the element type and would free
	// them (emitDrop's %vec branch selects the DEEP free for a %str-long/%vec
	// element); OpRelease always lowers to the shallow release — @vec_free,
	// which is precisely the dual of @vec_retain, since @nolang_free
	// decrements the header refcount and frees only at zero.
	//
	// insertDrops places exactly one OpRelease per OpRetain, on every path the
	// borrow's value can die on. See releaseVals in analysis.go.
	OpRelease

	// data
	OpConst     // integer/float/bool/string literal
	OpGetField  // struct field read
	OpSetField  // struct field write
	OpStructLit // struct literal: allocate the struct; fields stored by OpSetField
	// OpOptionWrap builds an inline ?T option value (a per-payload
	// `%option_<key>`: `{ i8 tag, [K x i64] payload }`) from a single payload
	// value. It is the codegen primitive behind the nolang ?T
	// constructors val/ok/some (tag 0) and err (tag 2). Routing those
	// constructors through the generic call path mis-resolves `err` to the std
	// io.err stderr-writer (returns i64) and corrupts the option's payload slot;
	// OpOptionWrap emits the inline option directly with the correct
	// discriminant. inst.Int carries the tag; inst.Args[0] is the payload value
	// (ownership transferred into the option, so it is exempt from dropping).
	OpOptionWrap // build inline option {tag, payload} for val/ok/some/err
	OpIndex      // array/slice element read
	OpIndexStore // array/slice element write
	OpSliceOp    // slice sub-range
	OpLen        // container length (str/vec/slice/array/map) — see lowerDotRead
	OpCap        // container capacity (str/vec/slice/array)

	// OpUtf8At: decode the UTF-8 code point that STARTS at a BYTE offset.
	// Args = [strValue, byteOffset], Dst = char (i64 code point), -1 past the
	// end. This is the `for c <- s` traversal primitive: the loop keeps a byte
	// cursor and advances it by @nolang.utf8_width(cp), so the whole walk is a
	// single O(n) pass. `s[i]` (OpIndex on a str receiver) is the code-point
	// INDEXED form and is O(i) per read, which is why a loop must not use it.
	// See docs/docs/lang/str.md.
	OpUtf8At

	// Tagged-enum primitives (§13.3.18). An enum value is
	// `{ iN tag, [K x i64] payload }` — see layout.go — where iN follows the
	// variant count (i8 for <= 256 variants) and K is the widest VARIANT rather
	// than the sum of all of them. The payload is a union shared by every
	// variant, so field access is a bitcast at a BYTE offset off the union base
	// rather than a struct GEP.
	OpEnumNew   // build a variant value: args = payload fields, Int = tag, Name = enum raw
	OpEnumTag   // read the discriminant and widen it to i64
	OpEnumField // read payload field at BYTE offset Int, typed by inst.Type

	// arithmetic / logic
	OpAdd
	OpSub
	OpMul
	OpDiv
	OpMod
	// OpUDiv / OpUMod: UNSIGNED integer division/remainder. Nolang u64/u32/u16/
	// u8/byte use unsigned semantics, but MIR flattens every integer to the LLVM
	// i64 width and registers u64 locals as i64, so the signedness is NOT
	// recoverable from the lowered value type. It is read from the HIR infix
	// node's inferred (u64) type at hir2mir time and routed through these ops,
	// which emit `udiv`/`urem` (otherwise i64.MIN's 2^63 magnitude, which has
	// the i64.MIN bit pattern, signed-divides to garbage in i64-to-str /
	// u64-to-str).
	OpUDiv
	OpUMod
	// OpULt / OpULe / OpUGt / OpUGe: UNSIGNED comparison variants, the ordering
	// counterpart of OpUDiv/OpUMod. hir2mir routes `< <= > >=` here when an
	// operand's DECLARED raw type is unsigned (u64/u32/u16/u8/byte); codegen
	// emits `icmp ult/ule/ugt/uge` instead of the signed predicates. Without
	// this, a u64 binary search above i64.MAX compared negative-under-signed
	// operands and converged to garbage (u64.MAX.sqrt() returned the MAX).
	OpULt
	OpULe
	OpUGt
	OpUGe
	OpNeg
	OpNot
	OpAnd
	OpOr
	OpBitAnd // bitwise AND  (&)
	OpBitOr  // bitwise OR   (|)
	OpXor
	OpShl
	OpShr

	// comparison
	OpEq
	OpNe
	OpLt
	OpLe
	OpGt
	OpGe
	OpStrEq // string equality: `a == b` on %str-long operands -> i1 (routes
	//   through @str_eq; emits an `icmp` directly would be illegal since str is
	//   a struct, not an integer)

	// control value
	OpPhi

	// calls
	OpCall
	OpCallExtern
	OpCallFFI

	// conversion
	OpCast
	OpTxtFromStr // str -> txt: copy string bytes into the fixed 256-byte txt buffer, set len (<=255)
	// OpStrFromVec reinterprets a []byte (%vec) as a str (%str-long). The two
	// layouts are already byte-identical except that %vec keeps its data pointer
	// as i64 while %str-long keeps it as i8*, so this is a field-wise copy with
	// an inttoptr. Legacy does exactly this: `data str = fs.read-file(path)`
	// (tests/mem-safety/bug12-builtin-slice-to-str.no) stores the read-file
	// %vec straight into the %str-long slot, and nolang treats the bytes as text.
	OpStrFromVec

	// OpFuncRef takes the address of a named function (Sym carries the raw
	// HIR function name) and yields a function-pointer value of KindFunc type.
	// Used when a function name is passed as an argument to another function
	// (e.g. `run-suite(my-setup, my-teardown)`), so the callee receives a
	// callable function pointer. codegen's loadVal already handles KindFunc
	// values with a Name by emitting `@funcname` directly.
	OpFuncRef

	// async task runtime (cooperative scheduler; mirrors legacy build/llvm)
	// OpRun builds a lazily-enqueued %task for an `-async` function call and
	// returns its opaque i8* handle. Sym carries the async callee's LLVM name;
	// Args are the already-lowered argument values. When Sym is empty the
	// operand is already a handle (run <future-var>) and OpRun just returns it.
	OpRun
	// OpAwait drives a %task handle to completion (synchronously invokes its
	// resume_fn if not yet done) and loads the result. Dst is the result value;
	// its LLVM type is the async function's result type. Args[0] is the handle.
	OpAwait
	// OpTaskRetain increments the reference count of the R-tier task object that
	// a handle points at. Emitted at every COPY of a handle: `run` owns the
	// first reference and each OpAwait releases one, so an aliased handle
	// (`h2 = h`) must retain or the first await would free the task out from
	// under the second. Args[0] is the handle (an i64 whose bits are the %task
	// pointer). See NOLANG-OWNERSHIP-MODEL.md §1.3 (correction B) and §4.4.
	OpTaskRetain

	// channel runtime (`chan[T]`). The handle is an opaque i8* to a heap
	// control block; these four ops are the only way user code touches it.
	//
	// OpChanMake allocates a channel: Args[0] = initial capacity (i64, grown on
	// demand — a send NEVER blocks and NEVER fails), Dst = the chan value.
	OpChanMake
	// OpChanSend enqueues a copy of Args[1] into the channel Args[0]. The value
	// is deep-copied when it owns heap memory, so the sender keeps its own.
	OpChanSend
	// OpChanRecv dequeues one element into the storage behind Args[1] (a local
	// slot) and yields a status in Dst: 0 = ok, 1 = closed and drained,
	// 2 = open but empty (an uninitialized handle also reports 2). Lowering
	// turns that status into a `?T`.
	//
	// A receive is a SUSPENSION POINT: PlanCoroutines splits the enclosing
	// block in front of it and makes the preceding block a CoroParkChan, so a
	// coroutine that reads an empty channel parks until a send wakes it. In a
	// function that is not a coroutine there is nothing to park, so codegen
	// calls @nolang_chan_recv_block instead, which drives the ready queue
	// until a value arrives.
	OpChanRecv
	// OpChanClose marks the channel closed (idempotent). Args[0] = chan.
	OpChanClose

	// OpYield marks a VOLUNTARY suspension point (`async-yield()`). It is a
	// marker for the coroutine planning pass and produces no IR of its own:
	// PlanCoroutines turns the enclosing block into a park block (see
	// OpCoroPark) and the instruction itself stays at the head of the
	// continuation block, where codegen emits nothing for it.
	//
	// In a function that is NOT a coroutine the marker is left in place and
	// emitInst falls back to the historical direct call to
	// @nolang_async_yield, so an `async-yield()` outside an `-async` clone
	// keeps its old (enqueue-and-continue) behaviour.
	OpYield

	// OpCoroPark terminates a coroutine block at a suspension point, i.e. it is
	// the CFG edge "park here, continue at Targets[0] on resume". It is NOT a
	// sink: the continuation block is reachable, which is what keeps the values
	// live across the park visible to the analyses that ran before this
	// terminator was introduced (PlanCoroutines runs after Analyze).
	//
	// Int = the state number stored into the frame's __state field,
	// Sym = "await" | "yield" | "chan" (CoroParkAwait / CoroParkYield /
	// CoroParkChan), Args[0] = the awaited handle or the channel.
	OpCoroPark

	// OpThreadRun spawns a real OS thread (pthread) for a plain Nolang function.
	// Sym carries the callee's LLVM name, Args are the already-lowered arguments,
	// and TimeoutMs is the `#{timeout = <ms>}` deadline (0 = none) to install in
	// the new thread's TLS before it calls the entry. Dst is an opaque i64 pthread
	// handle, consumed by OpThreadJoin. Unlike OpRun, the callee is NOT an
	// `-async` coroutine clone and shares the parent's memory.
	OpThreadRun
	// OpThreadJoin joins an OS thread handle produced by OpThreadRun. Args[0] is
	// that handle; it blocks until the thread returns and releases its arg frame.
	OpThreadJoin

	// OpChanSelectRecv is the multi-channel `select` dispatch:
	// `i <- c1 | c2 | ...: { ... }`. Args[0..n-1] are the channel handles,
	// Dst is the SELECTED CHANNEL handle (`chan[T]`, the subject `i`/`it`),
	// Results[1] is the status (0 = selected, 1 = all channels closed,
	// 2 = empty/retry after a coroutine wake race).
	// Like OpChanRecv it is a suspension point: PlanCoroutines splits the
	// enclosing block in front of it and emits a CoroParkChanSelect park.
	OpChanSelectRecv

	opCount
)

// OpSliceOp flag bits (Inst.Int).
const (
	// SliceFlagRightInc: the range's upper bound is inclusive (`]`, not `)`),
	// so codegen adds 1 to hi before computing the length. Pre-existing.
	SliceFlagRightInc = 1
	// SliceFlagView: the sub-range ALIASES the receiver's backing buffer
	// instead of copying it (a slice VIEW). Non-ownership is encoded as
	// cap == 0, which @vec_free / @str_free already skip. Set by lowerSlice
	// only when the range is statically FORWARD (a reversed range cannot be
	// represented as a contiguous borrow, so it must keep copying), and
	// cleared again by the escape pass when the result outlives its source.
	SliceFlagView = 2
)

var opNames = [opCount]string{
	OpInvalid:    "invalid",
	OpReturn:     "return",
	OpBr:         "br",
	OpCondBr:     "cond-br",
	OpSwitch:     "switch",
	OpAlloc:      "alloc",
	OpLoad:       "load",
	OpStore:      "store",
	OpMove:       "move",
	OpClone:      "clone",
	OpDrop:       "drop",
	OpBorrow:     "borrow",
	OpRetain:     "retain",
	OpRelease:    "release",
	OpConst:      "const",
	OpGetField:   "getfield",
	OpSetField:   "setfield",
	OpStructLit:  "structlit",
	OpOptionWrap: "option-wrap",
	OpIndex:      "index",
	OpIndexStore: "indexstore",
	OpSliceOp:    "sliceop",
	OpLen:        "len",
	OpCap:        "cap",
	OpUtf8At:     "utf8-at",
	OpAdd:        "add", OpSub: "sub", OpMul: "mul", OpDiv: "div", OpMod: "mod",
	OpUDiv: "udiv", OpUMod: "umod",
	OpNeg: "neg", OpNot: "not", OpAnd: "and", OpOr: "or", OpBitAnd: "bitand", OpBitOr: "bitor", OpXor: "xor", OpShl: "shl", OpShr: "shr",
	OpEq: "eq", OpNe: "ne", OpLt: "lt", OpLe: "le", OpGt: "gt", OpGe: "ge", OpStrEq: "streq",
	OpULt: "ult", OpULe: "ule", OpUGt: "ugt", OpUGe: "uge",
	OpPhi:            "phi",
	OpCall:           "call",
	OpCallExtern:     "call-extern",
	OpCallFFI:        "call-ffi",
	OpCast:           "cast",
	OpTxtFromStr:     "txt-from-str",
	OpStrFromVec:     "str-from-vec",
	OpFuncRef:        "func-ref",
	OpRun:            "run",
	OpAwait:          "await",
	OpTaskRetain:     "task-retain",
	OpEnumNew:        "enum-new",
	OpEnumTag:        "enum-tag",
	OpEnumField:      "enum-field",
	OpChanMake:       "chan-make",
	OpChanSend:       "chan-send",
	OpChanRecv:       "chan-recv",
	OpChanClose:      "chan-close",
	OpYield:          "yield",
	OpCoroPark:       "coro-park",
	OpThreadRun:      "thread-run",
	OpThreadJoin:     "thread-join",
	OpChanSelectRecv: "chan-select-recv",
}

func (o Op) String() string {
	if o < 0 || o >= opCount {
		return "Op?"
	}
	return opNames[o]
}

// producesValue reports whether op yields a destination value. Terminators,
// pure side-effecting stores, and Drop/SetField do not.
func producesValue(op Op) bool {
	switch op {
	case OpReturn, OpBr, OpCondBr, OpSwitch, OpCoroPark, OpStore, OpDrop, OpSetField, OpIndexStore, OpRetain, OpRelease, OpChanSend, OpChanClose, OpYield:
		return false
	}
	return true
}

// isTerminator reports whether op may appear as a block terminator.
func (o Op) isTerminator() bool {
	switch o {
	case OpReturn, OpBr, OpCondBr, OpSwitch, OpCoroPark:
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Types & ownership
// ---------------------------------------------------------------------------

type TypeKind uint8

const (
	KindUnknown TypeKind = iota
	KindInt
	KindFloat
	KindBool
	KindChar
	KindStr
	KindSlice
	KindArray
	KindMap
	KindOption
	KindPtr
	KindStruct
	KindFunc
	KindVoid
	KindEnum
	// KindChan is `chan[T]`: an opaque 8-byte handle (i8*) to a heap control
	// block. The payload type only determines the element stride and the `?T`
	// shape a receive produces.
	KindChan
	// KindCFunc is an FFI-only C ABI function pointer (`c-fn:...` in a
	// `#{c}` extern parameter). Unlike KindFunc it uses the C calling
	// convention and is lowered to a C ABI thunk at the extern call site.
	KindCFunc
)

// String returns a readable name for a TypeKind, used by diagnostics, the MIR
// printer, and codegen error messages.
func (k TypeKind) String() string {
	switch k {
	case KindUnknown:
		return "unknown"
	case KindInt:
		return "int"
	case KindFloat:
		return "float"
	case KindBool:
		return "bool"
	case KindChar:
		return "char"
	case KindStr:
		return "str"
	case KindSlice:
		return "slice"
	case KindArray:
		return "array"
	case KindMap:
		return "map"
	case KindOption:
		return "option"
	case KindPtr:
		return "ptr"
	case KindStruct:
		return "struct"
	case KindFunc:
		return "func"
	case KindVoid:
		return "void"
	case KindEnum:
		return "enum"
	case KindChan:
		return "chan"
	case KindCFunc:
		return "cfunc"
	}
	return "TypeKind?"
}

// Type is an interned type. Raw is the nolang type string; Owned marks a type
// that owns heap memory and therefore needs exactly one Drop.
// FieldInfo describes one field of a struct type: its source name and nolang
// type string. The order within a struct's []FieldInfo is the GEP index order.
type FieldInfo struct {
	Name    string
	TypeRaw string
	// Tag is the field's compile-time semantic tag, fixed at the DEFINITION
	// site (see FieldTag). It is derived from the declared type plus the field's
	// own annotations — never from cross-statement dataflow.
	Tag FieldTag
	// Layout is the field's explicit `#{inline=...}` override, if any. It
	// decides the LAYOUT (bytes inside the host vs. a `%T*`); Tag decides the
	// OWNERSHIP. Keeping the two apart is what lets `#{inline=false}` mean
	// "pointer" without also meaning "does not own its pointee".
	Layout FieldLayout
}

// CStructInfo holds the compile-time C ABI layout contract for a struct
// declared with `#{cstruct}`.
type CStructInfo struct {
	Size   int64            // expected sizeof(T), 0 if not asserted
	Align  int64            // expected alignof(T), 0 if not asserted
	Offset map[string]int64 // expected field offsets from `#{offset=N}`
}

// FieldLayout is an explicit, per-field layout override written as
// `#{inline=true}` / `#{inline=false}`. FieldLayoutDefault means the field
// carries no such annotation, so the module-wide rule applies (the one
// NOLANG_FIELD_PTR flips). An override therefore lets a single field be laid
// out against the grain of the rest of the program.
type FieldLayout uint8

const (
	// FieldLayoutDefault: no `#{inline}` on this field.
	FieldLayoutDefault FieldLayout = iota
	// FieldLayoutInline: `#{inline}` / `#{inline=true}`. Store the value inside
	// the host even when the default is a pointer.
	FieldLayoutInline
	// FieldLayoutPointer: `#{inline=false}`. Store a `%T*` and heap-allocate
	// the pointee, even when the default is by-value.
	FieldLayoutPointer
)

// String renders the override using the spelling the language uses.
func (l FieldLayout) String() string {
	switch l {
	case FieldLayoutInline:
		return "inline"
	case FieldLayoutPointer:
		return "pointer"
	}
	return "default"
}

// FieldTag is the semantic tag nolang stamps on a struct field at its
// DEFINITION site. The tag is a DECLARATION: it says who owns the field's
// storage, and is therefore decided without any use-site analysis. (Deciding
// whether an assignment must CLONE or may MOVE is a separate, purely
// optimizing question — see analysis.go's field-assignment pass.)
//
// Layout consequence (see emitStructTypes): a struct-typed field is Owned by
// DEFAULT and stored as a pointer (`%T*`); `#{inline}` opts a struct-typed
// field into the by-value layout.
//
// Ownership is transitive and orthogonal to the tag: an Inline field whose type
// contains owned members (e.g. `#{inline} s holder` where holder has a str
// field) still needs a RECURSIVE drop. The tag decides layout and the field
// slot's own ownership; the drop walk is structural.
type FieldTag uint8

const (
	// FieldTagInline: the field's value lives inside the host struct and the
	// slot owns no separate heap object. Scalars are always Inline, and a
	// struct-typed field opts in with `#{inline}`.
	//
	// This is the ZERO value on purpose: it is the layout every field had
	// before field tags existed, so a FieldInfo built without tag analysis
	// keeps the previous by-value behaviour instead of silently turning into a
	// pointer.
	FieldTagInline FieldTag = iota
	// FieldTagOwned: the field slot owns heap storage. A struct-typed field is
	// Owned by default and stored as a pointer; owned leaves (str, vec, []T,
	// maps, option-of-owned) stay Owned and keep their inline descriptor, whose
	// pointer lives inside. Dropping the host drops the field, recursively.
	FieldTagOwned
	// FieldTagBorrow: the field aliases storage owned elsewhere. It is never
	// dropped, and it must not outlive its owner — a borrow escaping its
	// defining frame is a compile error, not a silent dangling read.
	//
	// NOTE: this is NOT the same concept as the `&T` view. `&T` is a LIFETIME
	// annotation ("this value's lifetime is bound to the method receiver") and
	// may only appear in a method's result list; Borrow is a field/variable
	// ownership tag. Keeping them distinct is deliberate.
	FieldTagBorrow
)

// String renders the tag using the names the language uses.
func (t FieldTag) String() string {
	switch t {
	case FieldTagOwned:
		return "Owned"
	case FieldTagBorrow:
		return "Borrow"
	}
	return "Inline"
}

// VariantInfo describes one variant (constructor) of a tagged enum: its source
// name, its discriminant (the declaration order within the enum body), and the
// raw nolang types of its payload fields in declaration order. A unit variant
// (`red`, `empty`) simply has no fields.
type VariantInfo struct {
	Name   string
	Tag    int64
	Fields []string
	// FieldNames holds the source name of each payload field, parallel to
	// Fields. A single-field payload declared on the variant itself
	// (`ok(v i64)` -> KVariant.Type) has no KStructField child and therefore
	// no name; such an entry is "" and matches any binding name by position.
	FieldNames []string

	// FieldOffsets is the BYTE offset of each payload field within the union
	// payload area, parallel to Fields (computed with natural alignment).
	// VariantSize / VariantAlign are the variant's own rounded size/alignment.
	// Rounded is true when some field's exact size could not be proven and an
	// 8-byte upper bound was used (conservative; never an underestimate).
	FieldOffsets []int64
	VariantSize  int64
	VariantAlign int64
	Rounded      bool
}

// TaggedEnumInfo is the variant table of one tagged enum, together with the
// byte-level layout facts every consumer reads.
//
// Layout: the enum is represented as `{ iN tag, [K x i64] payload }`, where iN
// follows the VARIANT COUNT (<=256 -> i8, <=65536 -> i16, <2^32 -> i32, else
// i64) and K is the widest VARIANT in 8-byte words — never the sum of all
// variants. The payload is a UNION: every variant writes its fields into the
// same storage, so a field read/write is a bitcast to the field's real type at
// that field's naturally-aligned BYTE offset inside the union, never a
// per-variant struct GEP. A `{ i8, [2 x i64] }` enum is 24 bytes; a
// payload-less one is `{ iN }` and as small as one byte.
//
// PayloadSlots is the K of `[K x i64]` (0 when UnitOnly). UnionBytes /
// UnionAlign are the tight union's size/alignment, and each VariantInfo carries
// its own FieldOffsets / VariantSize / VariantAlign. All of it is filled by
// hir2mir.fillEnumLayout from the same enumVariantLayout the emitter uses, so a
// field written at one offset cannot be read at another.
//
// Inline records the boolean value of the enum definition's `#{inline}`
// annotation (the enum-level annotation written on its own line above the whole
// enum). All three spellings are accepted, and the explicit ones are the
// preferred, self-documenting form:
//
//	#{inline}        -> true   (shorthand)
//	#{inline=true}   -> true
//	#{inline=false}  -> false  (explicitly not inline)
//
// The stack form above is a small object already: `{ iN }` when every variant is
// payload-less and growing only as far as the widest variant needs. The
// annotation is the opt-in marker for that form, so an enum declared with
// `#{inline=true}` is guaranteed to keep it. `#{inline=false}` spells out the
// default instead of leaving it implicit; today both values produce the same
// layout, because the stack form is what the default already is.
type TaggedEnumInfo struct {
	Name         string
	Variants     []VariantInfo
	PayloadSlots int64
	Inline       bool

	// TagBits / TagLT are the discriminant width chosen from len(Variants)
	// (i8 / i16 / i32 / i64). UnionBytes / UnionAlign describe the tight union
	// payload (max over variants of the natural-aligned variant size/align);
	// UnitOnly is true when every variant is payload-less, in which case the
	// payload field is omitted entirely and the enum is `{ iT }`.
	TagBits    int64
	TagLT      string
	UnionBytes int64
	UnionAlign int64
	UnitOnly   bool
}

type Type struct {
	ID   TypeID
	Raw  string
	Kind TypeKind
	// T is the STRUCTURAL view of Raw (ty.Parse of the same spelling). Kind is
	// the LAYOUT (a registry fact: tagged enums, owned structs, scalar newtypes);
	// T.Kind is the SYNTAX. A consumer that wants to know "is this an option /
	// a map / a slice" must ask T, not scan Raw — internType is the only place
	// the two are reconciled, and it always sets this field.
	T *ty.Type
	// Owned reports that the type owns heap memory and must be deep-freed.
	Owned bool
	Elem  TypeID
	Sizes []int64 // for KindArray: dimensions
	// Func is non-nil for KindFunc types. Params/Results are the by-VALUE
	// MIR type IDs of the function's inputs and outputs (NOT the by-reference
	// LLVM pointers). The by-ref LLVM signature of a function of this type is
	//   void (Params[0]*, ..., Params[N-1]*, Results[0]*, ..., Results[M-1]*)*
	// which is exactly the layout emitCall uses for a direct call, so an
	// indirect call through a value of this type reuses that machinery by
	// substituting the loaded function pointer for @funcname.
	Func *FuncType
}

// FuncType describes the signature of a KindFunc MIR type. Params and Results
// are by-value MIR type IDs (matching the nolang declaration `(p T)(r R)?`).
type FuncType struct {
	Params  []TypeID
	Results []TypeID
}

// syntaxPool is the shared pool used by the package-level classifiers
// (ClassifyOwnership and the ty.Parse-backed classifiers).
//
// It is deliberately RESOLVER-FREE: those classifiers answer purely syntactic
// questions, and the one place a stage registry could change the answer — the
// `[32]byte` array vs `[fd]i64` map ambiguity — is decided by IGNORING the
// registry too (a length is digits/`?`/a single generic letter; every other
// bracket content is a key). So sharing this cache cannot leak one compilation
// unit's registries into another, which is what the per-unit Module.tyPool is
// for. The pool is mutex-protected, so concurrent targets are safe.
var syntaxPool = ty.NewPool(nil)

// mirTypeResolver is this module's ty.Resolver: it teaches the pool the two
// registries MIR owns and the ty package cannot know — the value-type aliases
// this compilation unit declares (`fd = i64`, `code = i32`) and the struct names
// it registered.
//
// It NEVER changes a type's Kind: ty records the alias target in Under and keeps
// the spelling as the identity (Raw), which is what TypeMap and every diagnostic
// depend on. So installing this resolver cannot move a value's layout — `fd`
// stays the alias spelling and still interns as the integer its target is.
type mirTypeResolver struct{ m *Module }

// Alias reports the target spelling of a value-type alias. The registry is
// Module.ValueTypeAliases, filled by the lowerer's collectValueTypeAliases, so
// there is exactly one place an alias is recorded and exactly one place read.
// A module-qualified receiver (`fs.fd`) retries with the prefix stripped, since
// the lowerer registers both spellings.
func (r mirTypeResolver) Alias(name string) (string, bool) {
	if r.m == nil || name == "" || r.m.ValueTypeAliases == nil {
		return "", false
	}
	if t, ok := r.m.ValueTypeAliases[name]; ok && t != "" {
		return t, true
	}
	if i := strings.LastIndex(name, "."); i >= 0 {
		if t, ok := r.m.ValueTypeAliases[name[i+1:]]; ok && t != "" {
			return t, true
		}
	}
	return "", false
}

// IsTypeName reports whether name can name a type: an alias or a struct whose
// layout this module knows. It resolves the map/array bracket ambiguity, so it
// must not answer true for a bare length.
func (r mirTypeResolver) IsTypeName(name string) bool {
	if r.m == nil || name == "" {
		return false
	}
	if _, ok := r.Alias(name); ok {
		return true
	}
	return r.m.IsStructType(name)
}

// tyOf returns the structural type for a raw spelling from this module's own
// pool. Every MIR stage question about "what does this spelling mean" goes
// through here instead of sniffing string prefixes.
func (m *Module) tyOf(raw string) *ty.Type {
	if m.tyPool == nil {
		// Only reachable for a Module built outside NewModule (tests). The pool is
		// still per-module, so this cannot leak state between compilation units.
		m.tyPool = ty.NewPool(mirTypeResolver{m})
	}
	return m.tyPool.Parse(raw)
}

// kindOfTy maps a structural type onto MIR's LAYOUT kind.
//
// The two kinds are not the same thing and must not be conflated: ty.Kind is
// syntax (what the author wrote), mir.TypeKind is layout (how many bytes and in
// what shape the backend must allocate). `txt` is the clearest case — it is a
// distinct syntax type but its layout is the registered `txt` struct. Registry
// overrides (tagged enums, owned structs, qualified struct names) are applied
// afterwards in internType, which stays the single place they can win.
func kindOfTy(t *ty.Type) TypeKind {
	if t == nil {
		return KindUnknown
	}
	switch t.Kind {
	case ty.Invalid:
		if t.Raw() == "" {
			return KindUnknown
		}
		return KindStruct
	case ty.Void:
		return KindVoid
	case ty.Bool:
		return KindBool
	case ty.Int:
		return KindInt
	case ty.Float:
		return KindFloat
	case ty.Char:
		return KindChar
	case ty.Str:
		return KindStr
	case ty.Txt:
		// Lays out as the registered `txt` struct, not as %str-long.
		return KindStruct
	case ty.Slice:
		return KindSlice
	case ty.Array:
		return KindArray
	case ty.Map:
		return KindMap
	case ty.Option:
		return KindOption
	case ty.View:
		// `&T` is a lifetime annotation, not a distinct type: it keeps T's kind
		// so it inherits T's layout. Views are rendered as pointers by
		// codegen.viewPtrType.
		if t.Elem != nil {
			return kindOfTy(t.Elem)
		}
		return KindPtr
	case ty.Ptr:
		return KindPtr
	case ty.Func:
		return KindFunc
	case ty.Union:
		// `num`/`string` and friends are numeric aliases at the layout level.
		return KindInt
	case ty.Named:
		// A bare identifier is a struct/named layout; internType downgrades it to
		// KindInt when no layout is registered.
		return KindStruct
	case ty.Chan:
		return KindChan
	case ty.No:
		// `no` has no values, so it never carries a payload a program can
		// observe. The checker rejects a BARE `no` in every value position
		// (declaration / parameter / result / field), so this layout is only
		// reachable through a leaked spelling; i64 is the historical shape a
		// scalar newtype gets (see the KindInt fallback in internType) and is
		// deliberately chosen over KindVoid: a void-typed slot would emit
		// invalid IR, while an i64 slot merely goes unused. `?no` never uses
		// this — its payload type is fixed to i64 by optionPayloadLLVMType.
		return KindInt
	}
	return KindStruct
}

// ownedOfTy reports whether a structurally-known type owns heap memory.
func ownedOfTy(t *ty.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ty.Str, ty.Slice, ty.Map:
		return true
	case ty.Option:
		return ownedOfTy(t.Elem)
	}
	return false
}

// ClassifyOwnership derives whether a nolang type string owns heap memory.
// Scalars, pointers (borrows), and unannotated structs are not owned; str,
// slices (vec/[]T), maps, and options-of-owned are owned.
func ClassifyOwnership(raw string) bool {
	return ownedOfTy(syntaxPool.Parse(raw))
}

// ---------------------------------------------------------------------------
// Values, Instructions, Blocks, Functions, Module
// ---------------------------------------------------------------------------

type Value struct {
	ID   ValueID
	Name string
	Type TypeID
	// Origin records the ORIGINAL (pre-promotion) type of a value whose Type was
	// widened for the backend. MIR flattens every integer into an i64 slot and
	// every float into a double, so Type alone cannot tell a `i8` element read
	// from a `byte` one, or a `u64` operand from an `i64` one — and those
	// differences decide sext vs zext and div vs udiv.
	//
	// NoType means "not promoted": the value's own Type is its source type.
	// Codegen must ask sourceType(v) rather than reading Type.Raw directly.
	Origin TypeID
}

// SetValueOrigin records the pre-promotion source type of v. It is a no-op when
// the value already carries the same spelling, so callers can set it
// unconditionally at a promotion site.
func (m *Module) SetValueOrigin(v ValueID, raw string) {
	if v == NoVal || int(v) >= len(m.Values) || raw == "" {
		return
	}
	id := m.internType(raw)
	if m.Values[v].Origin == id {
		return
	}
	m.Values[v].Origin = id
}

// InternSourceFile maps a source file name to the 1-based id stored on MIR
// instructions. Empty names share id 0 ("unknown") so callers can skip the
// lookup for HIR nodes without a file attribution.
func (m *Module) InternSourceFile(file string) int32 {
	if file == "" {
		return 0
	}
	for i, f := range m.SourceFiles {
		if f == file {
			return int32(i + 1)
		}
	}
	m.SourceFiles = append(m.SourceFiles, file)
	return int32(len(m.SourceFiles))
}

// SourceFile returns the file name for a 1-based id from InternSourceFile,
// or "" for an unknown/out-of-range id.
func (m *Module) SourceFile(id int32) string {
	if id <= 0 || int(id) > len(m.SourceFiles) {
		return ""
	}
	return m.SourceFiles[id-1]
}

// ValueOrigin returns the pre-promotion type of v, or nil when v was not
// promoted (in which case its own Type is authoritative).
func (m *Module) ValueOrigin(v ValueID) *Type {
	if int(v) <= 0 || int(v) >= len(m.Values) {
		return nil
	}
	return m.Type(m.Values[v].Origin)
}

type Inst struct {
	ID  InstID
	Op  Op
	Dst ValueID // result; NoVal when op yields nothing
	// Results holds every result value of a multi-result call
	// (`x, y = f()`). Results[0] always equals Dst, so all single-result
	// consumers can keep reading Dst unchanged.
	Results []ValueID
	// BorrowOutSlots marks an OpCall whose result values name the CALLER's
	// destination slots, not fresh temporaries. Codegen must pass those slots
	// directly as the callee's out-pointers so the callee reads/writes the
	// caller's storage (Nolang's writable parameter group = borrow), instead
	// of allocating a %cres temporary and copying back.
	BorrowOutSlots bool
	Args           []ValueID
	Type           TypeID
	Block          BlockID
	Int            int64 // integer / bool / enum payload (OpConst/OpInt payloads)
	// IntBig carries the DECIMAL TEXT of a 128-bit integer literal whose value
	// does not fit an int64 (i128/u128 beyond [-2^63, 2^64)). Int alone would
	// silently truncate, which is exactly the bug that made `i128 x =
	// 18446744073709551615` store -1. When non-empty the codegen emits this text
	// as the i128 immediate instead of Int. Set only by hir2mir's KIntLit
	// lowering for i128/u128-typed bindings; every other int const leaves it "".
	IntBig string
	Flt    float64 // float payload
	Str    string  // literal text / label / field name
	Sym    string  // callee name / extern symbol / builtin
	// Callee is the indirect-call target value (a function-pointer local) for an
	// OpCall whose callee is NOT a named function but a fn-typed local/param
	// (e.g. `setup()` where `setup` has type `test-cb`). When Callee != NoVal,
	// emitCall loads the function pointer from Callee's slot and calls through it
	// instead of emitting `call void @Sym(...)`. Sym may carry the fn-type name
	// for diagnostics only.
	Callee ValueID
	Line   int32
	Col    int32
	// FileID indexes Module.SourceFiles (1-based; 0 = unknown). Filled by
	// HIR->MIR lowering so backend diagnostics can point at the source line
	// instead of only naming an internal MIR function/value.
	FileID int32
	// MovesArg marks an OpSetField whose value argument (Args[1]) is CONSUMED:
	// the codegen stores the value's OWN buffer into the field, so the value's
	// temporary heap must not be dropped separately (the field owns it now). The
	// drop pass treats it as a move source when it is dead after the store.
	//
	// Set by BOTH OpSetField emitters — lowerStructLit's field initializers and
	// the `obj.field = v` assignment — through Module.SetFieldConsumesRHS, which
	// mirrors emitSetField's copy/share decision. It is NOT unconditionally
	// true: emitSetField CLONES an owned leaf (a `str` always; a `%vec` leaf
	// opted in by ownedVecLeafAllowed) and DEEP-COPIES a struct/pointer field,
	// so for those the RHS still owns its buffer and must be dropped. Claiming
	// otherwise leaked one buffer per assignment.
	MovesArg bool
	// DemotedBorrow marks a borrow-read site whose borrow would OUTLIVE the
	// owner's drop. The site is demoted to an owned deep copy: emitGetField
	// clones instead of aliasing, emitRetain skips the now-meaningless +1,
	// and emitRelease lowers as a deep drop. Without this mark the owner's
	// drop sees rc>1 and skips element destruction, while the final shallow
	// release brings rc to 0 without freeing the elements (borrow-release /
	// deep-free contract gap; see docs/design/borrow-release-deepfree.md).
	//
	// Set by demoteOutlivingBorrowReleases after drop placement, so it is a
	// per-instruction fact rather than a global tier flip: hot read sites
	// that die before their owner keep the cheap borrow path.
	DemotedBorrow bool
	// BufClone marks an OpClone on a slice (%vec) to be lowered as a CAPACITY
	// clone rather than the value-list clone: the helper allocates cap*elem
	// bytes, copies len of them, and keeps {len, cap} intact. vecDeepClone
	// clamps cap to len and returns {0,0,0} for an empty slice — correct for
	// copying a VALUE LIST, fatal for a pre-allocated BUFFER (bufio's
	// `with-cap(64)` handed to a reader would arrive with cap 0 and every
	// fill() would read 0 bytes). Set by hir2mir's cloneIfBorrowedParamSlice,
	// the only producer today.
	BufClone bool
	// OvfAnnotated marks an arithmetic/bitwise instruction whose enclosing
	// statement/function carries an explicit `#{overflow=...}` annotation. When
	// set, codegen suppresses the runtime overflow check it would otherwise
	// emit on the option-wrapping path (a plain `a = x + y` with `a: ?i64`
	// captures overflow as err; an annotated `a = #{overflow=wrap} x + y`
	// wraps instead of erroring, per the annotation's chosen semantics).
	OvfAnnotated bool
	// OvfMode is the normalized `#{overflow=...}` mode in scope for this
	// instruction: wrap / clamp0 / min / max / saturate. It is the string
	// counterpart of OvfAnnotated: the bool tells codegen to skip the default
	// err-on-overflow check, this field tells it WHICH value to take instead.
	// Empty with OvfAnnotated=true means the historical behaviour (wrap), which
	// is also what hand-built Insts in tests get. HIR carries the mode as five
	// mutually exclusive flag bits (hir.FlagOverflow*); hir2mir decodes them
	// back into this field so the choice survives HIR rebuilds.
	OvfMode string
	// TagOnly marks an OpEq/OpNe whose two operands are OPTIONS and whose
	// meaning is a VARIANT TEST (`o == nil`, `o == err`, `o == ok`) rather than
	// a comparison of two option VALUES. Set by hir2mir when either operand is
	// a BARE option-variant keyword — i.e. a discriminant PATTERN, not a value
	// being built (`ok(1)` / `err('msg')` carry a payload and are NOT bare).
	//
	// It exists because a match desugars to `subject == <variant>` at the HIR
	// level, so the arm test and a user-written `a == b` on two options are the
	// same OpEq. Without this flag the structural comparison (tag AND payload)
	// would compare the keyword's zero payload against the subject's real one:
	// `o: { ok -> ... }` on `ok(1)` would test `1 == 0` and the arm would never
	// fire — every match on a ?T in std.
	TagOnly bool
	// InBounds marks an OpIndex / OpIndexStore whose subscript has been PROVEN
	// in range at compile time (`hir.FlagInBounds`, the bounds analyzer in
	// parser/bounds.go). It is a property of the ACCESS, not of reading or
	// writing: one proof, consumed identically by both.
	//
	// This exists because the proof used to die in hir2mir. The READ side
	// consumed FlagInBounds by branching to a different lowering
	// (lowerSafeIndexAt's inBounds arm), so the conclusion never reached
	// codegen; the WRITE side never looked at the flag at all. The result was
	// two cost curves for one language feature:
	//
	//	read  `v[i]`     cost = 0 (proven) | 4 instructions (unproven)
	//	write `v[i] = x` cost = 5 instructions + 2 malloc paths, ALWAYS
	//
	// The second line is why selection sort (read-only inner loop) reached
	// cpp parity at 1.01x while bubble sort (two writes per iteration) sat at
	// 2.55x. Carrying the proof on the instruction lets codegen make the same
	// decision for a store that it already makes for a load: proven means no
	// range test, no capacity test, no grow block and no len extension.
	//
	// It is purely additive: InBounds=false reproduces the previous behaviour
	// byte for byte, so an unproven access is never made less safe.
	InBounds bool
	// Transfer records the ownership fact of an OpMove (or an OpClone rewritten
	// from one) at the point where the move is emitted. Codegen and the ownership
	// analysis must read THIS, rather than re-derive "fresh vs alias" from type
	// shapes and liveness in two different places.
	//
	//   - TransferAuto: legacy path; existing predicates infer the behaviour.
	//     Kept as the zero value so hand-built MIR in tests stays valid.
	//   - TransferTransferred: the source uniquely owns the heap it carries,
	//     so a bitwise move hands ownership to the destination and the source
	//     must NOT be dropped.
	//   - TransferAlias: the source is a borrow (a container element / a field
	//     read that codegen did not clone). A bitwise move would make source and
	//     destination share a buffer even when the borrow value itself dies, so
	//     the move MUST become a deep copy and the borrower must keep its drop.
	//   - TransferPeel: the source is an OPTION and the destination is its
	//     payload (`x = opt`). emitMove gives the destination its own copy while
	//     the option keeps its payload and its drop. This is neither an alias
	//     (the destination must own a clone) nor a transfer (the source option
	//     must NOT be exempted from its drop).
	Transfer TransferKind
	// PeelCloneElem is the MIR element type whose vecDeepClone helper the
	// option→slice peel in this move uses to give the destination its own
	// buffer. NoType means the peel is a plain %vec bit copy and the option
	// remains the buffer's owner. Lowering records this fact once; analysis
	// (drop placement) and codegen (which clone helper to call) both read it,
	// so the two sides cannot drift into "one thinks clone, other thinks alias".
	PeelCloneElem TypeID
	// BorrowSrc records the heap-owning value whose storage a raw `*T` pointer
	// (OpCast) aliases. `as *byte` used to lower to a bare ptrtoint that threw
	// away the link to its source, so insertDrops dropped the source at its own
	// last use (the cast) while the raw pointer was still handed to C:
	//
	//     a = [7, 8, 9]
	//     p = a as *byte
	//     _memcpy(b1 as *byte, p, 24)   ; ok
	//     c = [100, 200, 300]           ; reuses a's freed block
	//     _memcpy(b2 as *byte, p, 24)   ; UAF -> reads 0
	//
	// Set only for casts from an owned heap buffer (%vec / %str-long) to a
	// pointer type; cstruct stack values and scalars have no drop and need no
	// pin. buildRawPtrSrc resolves this edge transitively into rawPtrSrc, which
	// defUse consults so the owner stays live until the pointer's last use.
	BorrowSrc ValueID
	// AddrOf marks an OpCast produced by `&x` (native modules only): unlike a
	// plain `as *T` cast, it MUST take the address of the operand's storage
	// slot even for scalar values, instead of treating the scalar's value as
	// the pointer integer.
	AddrOf bool
}

// TransferKind is the explicit ownership marker carried by OpMove-family
// instructions. See Inst.Transfer.
type TransferKind uint8

const (
	TransferAuto TransferKind = iota
	TransferAlias
	TransferPeel
	TransferTransferred
)

// TransferFresh is the former name of TransferTransferred. New code should
// spell the ownership fact explicitly; the alias keeps hand-built MIR sources
// and older tests compiling unchanged.
const TransferFresh = TransferTransferred

// optionPeelCloneElem is the single source of truth for "does this option→slice
// peel hand the destination a private deep-cloned buffer?". Lowering caches the
// answer in Inst.PeelCloneElem; hand-built MIR and older callers can still ask
// before the cache exists, in which case the same type-shape rule computes it.
//
// It deliberately answers with the ELEMENT TypeID (not a bool) because codegen
// needs exactly that type to select/emit the vecDeepClone helper.
func (m *Module) optionPeelCloneElem(f *Function, inst *Inst) TypeID {
	if inst == nil {
		return NoType
	}
	if inst.PeelCloneElem != NoType {
		return inst.PeelCloneElem
	}
	// An Alias/Transferred marker is a different ownership fact; a peel marked
	// with either is malformed and must not be silently treated as a clone.
	if inst.Transfer == TransferAlias || inst.Transfer == TransferTransferred {
		return NoType
	}
	if f == nil || !moveLike(inst) {
		return NoType
	}
	src, dst := moveSrc(inst), moveDst(inst)
	if src <= NoVal || dst <= NoVal {
		return NoType
	}
	st := m.valueTypeOf(f, src)
	if st == nil || st.Kind != KindOption || st.Elem == NoType {
		return NoType
	}
	dt := m.valueTypeOf(f, dst)
	if dt == nil || dt.Kind != KindSlice {
		return NoType
	}
	inner := m.Type(st.Elem)
	if inner == nil || inner.Kind != KindSlice || inner.Elem == NoType {
		return NoType
	}
	if m.Type(inner.Elem) == nil {
		return NoType
	}
	return inner.Elem
}

// markPeelCloneFacts records the option→slice clone fact on every move-like
// instruction. It runs after lowering (and before Analyze) so both the drop
// pass and codegen consume the cached instruction field instead of maintaining
// mirror predicates.
func (m *Module) markPeelCloneFacts() {
	for fi := range m.Funcs {
		f := &m.Funcs[fi]
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				continue
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst != nil {
					inst.PeelCloneElem = m.optionPeelCloneElem(f, inst)
				}
			}
		}
	}
}

type Term struct {
	Op      Op // OpReturn / OpBr / OpCondBr / OpSwitch / OpCoroPark
	Args    []ValueID
	Targets []BlockID
	Sym     string
	// Int carries the terminator's integer payload. Only OpCoroPark uses it
	// today: the state number the park stores into the frame's __state field.
	// Kept separate from Sym (a string) so the dispatch chain compares numbers,
	// not text.
	Int int64
}

type Block struct {
	ID    BlockID
	Name  string
	Insts []InstID
	Term  *Term
	Preds []BlockID
	Succs []BlockID
}

type Function struct {
	ID           FuncID
	Name         string
	Params       []ValueID
	Results      []TypeID
	ResultParams []ValueID // which Params are out-params (store back at return)
	Blocks       []BlockID
	Entry        BlockID
	LocalTypes   map[ValueID]TypeID // value -> type (carries ownership)
	IsExtern     bool
	// CSymbol overrides the emitted C symbol name for a `#{c, sym=...}`
	// extern declaration, allowing a Nolang name that differs from libc's
	// (or avoids colliding with a prelude declaration).
	CSymbol  string
	IsMethod bool
	// Variadic marks a `f (a ..T)` spread function (hir.FlagVariadic). The
	// call site must pack trailing scalar arguments into the []T spread
	// parameter; emitCallBody needs this flag because the "more actual args
	// than in-params" count heuristic cannot tell a spread element from an
	// explicitly written trailing out-param actual.
	Variadic   bool
	Receiver   TypeID
	SourceName string
	// IsCoro marks a function that has been transformed into a resumable state
	// machine by PlanCoroutines: its locals live in a heap frame hanging off
	// %task.frame, its body takes `i8* task` instead of the user ABI, and every
	// suspension point is a park terminator (OpCoroPark) that returns to the
	// scheduler. Nil-safe everywhere: IsCoro is only ever true together with a
	// non-nil Coro.
	IsCoro bool
	Coro   *CoroInfo
}

// CoroParkKind distinguishes the two ways a coroutine park block gives up the
// CPU.
type CoroParkKind uint8

const (
	// CoroParkAwait parks until the awaited task is done. The park block
	// registers itself as that task's waiter (@nolang_async_wait), so the
	// task's completion re-enqueues it.
	CoroParkAwait CoroParkKind = iota + 1
	// CoroParkYield parks after re-enqueuing itself (@nolang_async_yield),
	// which is what makes one coroutine interleave with its siblings.
	CoroParkYield
	// CoroParkChan parks until the channel is readable: the park block asks
	// @nolang_chan_ready and either falls through to the receive or links
	// itself into the channel's waiter chain (@nolang_chan_park) and returns.
	// A send or a close wakes every waiter, so the resume must RE-CHECK — the
	// value may already have been taken by a task that was woken first.
	CoroParkChan
	// CoroParkChanSelect parks until ANY of several channels is readable,
	// used by OpChanSelectRecv (`i <- c1 | c2 | ...`).
	CoroParkChanSelect
	// CoroParkChanSend parks until the channel has room for a send (or is
	// closed, so the sender can report nil instead of aborting).
	CoroParkChanSend
	// CoroParkChanTimeout parks until the channel is readable, closed, or the
	// recv-timeout(ms) deadline expires; the deadline is registered with the
	// scheduler's timer chain so no polling is needed.
	CoroParkChanTimeout
)

// CoroPark is one suspension site of a coroutine: the block that parks, the
// state number it records, and where execution continues on resume.
type CoroPark struct {
	State   int32
	Kind    CoroParkKind
	Handle  ValueID   // CoroParkAwait: the awaited task; CoroParkChan: the channel
	Handles []ValueID // CoroParkChanSelect: all select channels
	Mask    ValueID   // CoroParkChanSelect: per-loop retired-channel mask slot
	Timeout ValueID   // CoroParkChanTimeout: the timeout in ms
	Cont    BlockID   // the block that starts the work which follows the park
	// Resume is where the dispatch jumps after a resume. For an await it is
	// Cont (the awaited task is done by definition, so the continuation can
	// read the result straight away). For a channel park it is the PARK BLOCK
	// ITSELF: the readiness test has to run again, because being woken only
	// means "something changed", not "this task now owns a value".
	Resume BlockID
}

// CoroInfo is the plan PlanCoroutines produces for one coroutine function. It
// is the single source of truth for codegen: which values live in the frame
// (and in what order), which blocks park, and how a resuming dispatch maps a
// state number back to a block.
type CoroInfo struct {
	// FrameName is the LLVM identified type of the frame, without the leading
	// '%' (e.g. "frame.7"). Layout is
	//   { i32 __state, i32 __pad, <slot 0>, <slot 1>, ... }
	// so slot i is field index i+2.
	FrameName string
	// Slots lists the values that live in the frame, in field order. It covers
	// every value the ordinary backend would give a stack slot to (params, Dst
	// and Results of every instruction), minus the method receiver, which keeps
	// aliasing the caller-provided result buffer.
	Slots   []ValueID
	SlotIdx map[ValueID]int32 // value -> slot ordinal (add 2 for the field index)
	// Parks maps a parking block to its suspension site.
	Parks map[BlockID]CoroPark
	// States lists the park sites in state order (States[i] has State == i+1),
	// which fixes the order of the dispatch's comparison chain.
	States []CoroPark
	// Dispatch is the synthetic entry block: it loads the frame, reads __state
	// and branches to States[i].Resume (or Body for state 0).
	Dispatch BlockID
	// Body is the original entry block, i.e. where state 0 resumes.
	Body BlockID
}

type Const struct {
	ID   ConstID
	Str  string
	Type TypeID
}

type ExternDecl struct {
	Name    string
	Params  []TypeID
	Results []TypeID
	Lang    string
}

type GlobalDecl struct {
	Name string
	Type TypeID
	Init ValueID
	// ConstText is the LLVM constant initializer text (e.g. `[256 x i8] [..]`).
	// Empty means the initializer could not be constant-folded; the reference
	// then resolves to an undefined @Name, which the verifier rejects and the
	// caller falls back to the legacy codegen (never emits wrong data).
	ConstText string
	// EmbedBytes, when non-nil, is the compile-time payload of an
	// `#{embed='file'}` binding. Codegen emits it as a private constant byte
	// array `@.embed.<Name> = private constant [N x i8] c"..."`, which
	// ConstText references through a `ptrtoint([N x i8]* @.embed.<Name> to
	// i64)`. Mirrors the legacy backend's embed global (build/llvm/generator.go).
	EmbedBytes []byte
}

// errPayloadRawStd 是 std 结构化错误型别的原始名（模块 err 的 struct err）。
const errPayloadRawStd = "err.err"

type Module struct {
	Name string
	// OptionPayloadInlineThreshold 是 `?T` 载荷内联的字节阈值，只按载荷计（不含
	// 8 字节标签区）：`roundUp8(sizeof(T))` 小于等于它则内联进 option 的载荷区，
	// 大于它则堆装箱、载荷区首字存指针。默认 256（整个 option 即 8+256=264），
	// 最小 16；低于 16 会被夹到 16。
	//
	// 布局（含 K = roundUp8(sizeof(T))/8、tag 恒 1 字节）的唯一来源是
	// src/mir/layout.go；这里只存配置。由 build 从 package.noml 的
	// compiler.option-payload-inline-threshold（或 NOLANG_OPTION_PAYLOAD_INLINE_THRESHOLD）
	// 填入，0 表示取默认值。
	OptionPayloadInlineThreshold int

	// OptionErrRaw 是内建 option 的 err 变体载荷的原始型别名。
	//
	// `option { ok(v t), nil, err(e <OptionErrRaw>) }` 的 err 载荷曾经恒为
	// `str`（旧的结构化错误之前的形态）。改成 std 的 `err.err` 之后它是一颗
	// ~72 字节的 struct（code / msg / file / line / col），比任何逐载荷定位的
	// 载荷区都宽，因此 tag 2 一律走堆装箱、载荷区首字存指针；回落成 "str" 时
	// （std 的 err 模块没有参与编译）保留历史的内联布局。
	//
	// 读侧（optPayloadAddrAs 的 tag 判定）、释放侧（emitOptionDropHelper 的
	// err 分支）、拷贝侧（rebox / clone 的 err 分支）都必须用同一个答案来
	// 判断「tag 2 的槽里到底是指针还是值」，所以答案存在 Module 上，而不是
	// 各处各写一份。
	//
	// 由 LowerHIR 在 collectStructFields 之后填入：std 的 err 模块参与编译
	// 时为 "err.err"，否则回退 "str"（历史形态，所有旧路径仍然认得）。
	OptionErrRaw string

	// optBoxed memoizes OptionPayloadBoxed per element raw type. The answer is
	// a pure function of (element type, OptionPayloadInlineThreshold), but computing
	// it stands up a throwaway codegen, so it is cached. Not part of the
	// module's identity — purely a query cache.
	optBoxed map[string]bool

	// tyWarned dedupes reportKindConflict messages (raw + kind pair).
	tyWarned map[string]bool

	// tyPool is this compilation unit's structural type pool. There is one per
	// Module (never a package global) because build/builder.go lowers several
	// targets concurrently and each may register different aliases. It is
	// created eagerly so no lowering goroutine can race on a lazy init.
	tyPool *ty.Pool

	Funcs      []Function
	Blocks     []Block
	Insts      []Inst
	Values     []Value
	Types      []Type
	TypeMap    map[string]TypeID
	Consts     []Const
	Externs    []ExternDecl
	Globals    []GlobalDecl
	FuncByName map[string]FuncID
	// SourceFiles interns the source file names carried by HIR call nodes so
	// MIR instructions can carry a compact FileID instead of a string each.
	// IDs are 1-based; 0 means "unknown source file".
	SourceFiles []string

	// CABIExports is the ordered list of functions marked with #{cabi[='sym']}.
	// LowerHIR fills it from the merged HIR package and uses it as EXTRA
	// reachability roots (an exported function must survive even when no
	// Nolang code calls it). codegen emits one normal-return C ABI wrapper per
	// entry and CABIHeader emits the matching C declarations. Empty for every
	// build that has no exports, so executable builds are bit-identical.
	CABIExports []CABIExport

	// NoMainEntry tells codegen to omit the synthesized `define i32 @main`.
	// Set by `no build --shared`: a dynamic library has no process entry point,
	// and exporting `main` from a dylib is both meaningless and a symbol
	// interposition hazard for the host executable that loads it. The argc/argv
	// globals (read by os.args) are still emitted regardless of this flag.
	// Default false, so executable builds are unchanged.
	NoMainEntry bool

	// KnownFuncs is the set of every Nolang function name present in the HIR
	// package (populated during lowering from the HIR func table). emitCall
	// uses it to prefer a real function over a builtin that was only matched
	// via the bare-name fallback (e.g. module function `fs.read-dir` vs the
	// global builtin `read-dir`).
	KnownFuncs map[string]bool

	// Lowered records which function names have already been lowered during
	// reachability-driven HIR->MIR lowering (user functions pull in only the
	// std functions they reference).
	Lowered map[string]bool

	// OwnedStructs is a registry of struct raw-type strings that own heap
	// memory (contain an owned field). Lowering consults it; without an entry a
	// named/struct type is treated as non-owned for v1 (defer to emitter).
	OwnedStructs map[string]bool

	// StructFields maps a struct raw-type name to its ordered fields (name +
	// nolang type string), extracted from HIR struct definitions during
	// lowering. It drives OpGetField/OpSetField index resolution and the
	// emission of LLVM struct type declarations.
	StructFields map[string][]FieldInfo

	// CStructs registers structs declared with `#{cstruct, size=N, align=M}`.
	// Their LLVM layout uses C ABI field widths (i32/u32 -> i32, f32 -> float,
	// bool -> i8, pointers -> i64) and is verified against the declared size
	// and field offsets before code emission.
	CStructs map[string]*CStructInfo

	// StructNames is the set of struct names known to this module, populated by
	// a PRE-PASS before any field type is interned. internType's bare-identifier
	// fixup collapses a name it does not recognize to KindInt and CACHES that
	// result in TypeMap, so a struct whose field references a struct declared
	// LATER used to be permanently mis-typed as i64 — the field access then
	// emitted `getelementptr inbounds i64` and LLVM verification failed:
	//
	//	holder { p pt }   ; pt declared below
	//	pt { x i64  y i64 }
	//
	// Consulting this set keeps the field KindStruct regardless of declaration
	// order.
	StructNames map[string]bool

	// TaggedEnums maps a tagged-enum raw type name (e.g. "color", "box") to
	// its variant table, collected from HIR KTaggedEnumDef nodes during
	// lowering. It drives variant-constructor resolution, match dispatch on
	// the discriminant, and the emission of the enum's LLVM layout.
	//
	// Variants are NAME-SPACED BY ENUM: two enums may both define `ok` with
	// different tags and different payloads (see tests/tagged-enum.no).
	// Resolution therefore always goes through the target enum's own table,
	// never a global variant-name index.
	TaggedEnums map[string]*TaggedEnumInfo

	// enumOwnsPayload marks the individual tagged-enum VALUES that own their
	// payload, and therefore get a tag-switched destructor (plus a cloned
	// extraction). It is a VALUE-level set, not a type-level one, and that is
	// the whole point: a tagged enum is a `{ iN tag, [K x i64] payload }` union
	// whose payload is moved OUT by extraction (OpEnumField). For the common
	// single-use enum that move is the one and only owner, so also freeing the
	// payload from the enum would double-free. Only when the SAME value is
	// extracted two or more times is there no single owner to hand the payload
	// to, and the enum must own it instead.
	//
	// Populated per function by markEnumPayloadOwners (analysis.go) and read by
	// dropOwnsHeap / isBorrowRead / codegen. Keyed by ValueID, which is
	// module-global (Module.Values), so one map serves every function. See
	// docs/design/tagged-enum-payload-ownership.md.
	enumOwnsPayload map[ValueID]bool

	// enumExtractSites records, per function, the values whose payload that
	// function extracts (an OpEnumField reading it). It is the cross-function
	// half of the ownership decision (Phase 2): a CALLER has to know whether a
	// callee consumes the enum it passes, because a tagged enum crosses a call
	// boundary as a POINTER TO THE CALLER'S SLOT — the callee's parameter IS the
	// caller's storage, so the callee must never free that payload and the
	// caller must. Built by markEnumParamOwners before any per-function drop
	// analysis, since a callee may be analyzed after its caller.
	//
	// See docs/design/tagged-enum-payload-ownership.md §9.
	enumExtractSites map[FuncID]map[ValueID]bool

	// enumCtorMoveParams records function parameters consumed directly by an
	// OpEnumNew in a single-block constructor wrapper. The caller must transfer
	// that argument to the callee and suppress its own drop; the returned enum's
	// destructor is the payload's sole owner. Keyed by function and explicit
	// parameter index, so methods and ordinary calls share the same rule.
	enumCtorMoveParams map[FuncID]map[int]bool

	// TypeAliases maps a named function-type alias (e.g. `test-cb` from
	// `test-cb = ()`) to the KindFunc MIR type ID it denotes. Populated during
	// HIR lowering from KTypeAlias nodes flagged FlagFuncType. internType
	// consults it first so a param typed `test-cb` resolves to the function
	// pointer type rather than being misclassified as a struct.
	TypeAliases map[string]TypeID

	// ValueTypeAliases maps a nolang *value* type alias (e.g. `fd = i64`,
	// `code = i32`) to the bare nolang type name of its underlying type.
	// Populated during HIR lowering from KTypeAlias nodes whose target is a
	// concrete (non-func, non-union) type. It lets method-call dispatch expand
	// a newtype receiver (`fd.to-str`) to the method table key the legacy
	// backend actually emits (`i64.to-str`) — otherwise the bare alias name
	// forms a callee (`fd.to-str`) that no function matches
	// ("unknown callee fd.to-str", tests/errno-basic.no).
	ValueTypeAliases map[string]string

	// spawnArgMoves is the set of values that a `run` argument position
	// CONSUMES: the value's ownership transfers into the spawned task instead
	// of being deep-copied, so it must not be dropped by the caller.
	//
	// This is the cross-layer protocol §1.3.1 recorded as the cost of the
	// non-ABI "move the spawn argument" intermediate. The decision needs
	// liveness (analysis) and the callee's parameter classification (codegen),
	// so it is made ONCE — in insertDrops — and recorded here for emitAsyncRun
	// to read. Computing it independently on both sides is exactly how the
	// clone and the free would drift apart: emitAsyncRun must skip its deep
	// copy for precisely the values whose caller-side drop was suppressed, or
	// the payload is either leaked (drop suppressed AND copy still made) or
	// double-freed (drop kept AND ownership also moved).
	//
	// Populated per Analyze run and keyed by ValueID, which is module-global
	// (Module.Values), so one map serves every function. A nil map means
	// "Analyze has not run" and codegen falls back to the P0 deep copy, which
	// is the safe default.
	spawnArgMoves map[ValueID]bool

	// peelAliasSuppressed holds the whole-option alias copies produced by
	// binding a peeled match scrutinee as a whole on another arm (`let it =
	// matched` on the nil arm). They are bitwise aliases of the option, whose
	// drop is the single free site, so these copies must NOT be dropped.
	// Decided ONCE in insertDrops and read back by checkDropCount so the two
	// passes cannot drift (same discipline as spawnArgMoves). Nil means
	// "Analyze has not run" ⇒ no suppression, the conservative default.
	peelAliasSuppressed map[ValueID]bool

	// peelSourceDrops holds the peeled option sources whose drop insertDrops
	// deliberately KEPT despite a whole-option alias move. checkMoves must not
	// read that alias move as an ownership transfer, or it rejects the compiler's
	// own correct drop as a use-after-move. Nil means "Analyze has not run" ⇒
	// no exemption, the conservative default.
	peelSourceDrops map[ValueID]bool

	// spawnArgRetains is the set of values that a `run` argument position
	// SHARES with the spawned task instead of deep-copying it — the §4.2(b)
	// "static gate" (NOLANG-OWNERSHIP-MODEL.md §4.2 b). The caller keeps its
	// binding AND its drop; the spawn boundary takes a SECOND reference
	// (@str_retain / @vec_retain) that the task's wrapper releases from w_free.
	// Since @nolang_free is a release, the buffer is freed exactly once, when
	// both references are given back — whatever the order of the caller's drop
	// and the task's run.
	//
	// WHY THIS IS SOUND, and why it is NOT a plain "always retain". Today the
	// spawn boundary deep-copies every owned argument so the task sees the value
	// AS OF SPAWN (the §6.3 snapshot). Sharing instead would let the task observe
	// the caller's IN-PLACE WRITES between the spawn and the await (a[0] = 99),
	// which the language forbids ("no mutable heap data shared across
	// coroutines") and the corpus never tests — i.e. a silent semantic change.
	// So the share is taken ONLY when the caller provably never writes the
	// buffer after the spawn (spawnArgWritesAfter), and every other case keeps
	// the deep copy. That is what makes the gate a pure optimisation: it removes
	// a copy in the "live but not written" case and changes nothing else.
	//
	// Same cross-layer discipline as spawnArgMoves: decided ONCE in insertDrops
	// and READ back by emitAsyncRun, so the retain and the wrapper's free cannot
	// drift. A nil map means "Analyze has not run" ⇒ deep copy, the safe default.
	spawnArgRetains map[ValueID]bool

	// viewSrc maps a surviving slice VIEW (OpSliceOp with SliceFlagView) to the
	// value whose backing buffer it aliases, resolved transitively (a view of a
	// view points at the original owner).
	//
	// WHY IT EXISTS: a view shares its source's buffer, so the source must stay
	// ALIVE as long as the view is used. Liveness (defUse → Liveness →
	// insertDrops) used to see only the view value, never the source, so the
	// source's drop was placed at the source's own last use — BEFORE the view's.
	// The freed buffer was then read through the view:
	//
	//     a = [10, 20, 30, 40, 50]
	//     b = a[2..4]        ; b.cap == 0, b.data == a.data + 16 (a VIEW)
	//     print(b)           ; `a` was already freed → printed heap addresses
	//
	// defUse consults this map and counts a view's use as a use of its source,
	// which extends the source's live range to the view's last use and pushes
	// the drop after it.
	//
	// Rebuilt on every Analyze (a stale entry would keep a freed value live or,
	// worse, extend the range of a value that is no longer an alias). A nil map
	// means "no views", which is the pre-existing behaviour.
	viewSrc map[ValueID]ValueID

	// rawPtrSrc maps a raw `*T` pointer derived from an owned heap buffer
	// (via `as *byte`, plus transitive move/cast copies) to the owning value.
	// Mirrors viewSrc: defUse counts a use of the raw pointer as a use of its
	// owner, so insertDrops places the owner's drop after the last C call that
	// receives the pointer rather than at the cast itself.
	//
	// Rebuilt on every Analyze from Inst.BorrowSrc; nil means "no raw-pointer
	// borrows", which is the pre-existing behaviour.
	rawPtrSrc map[ValueID]ValueID
}

// blockEmpty reports whether b has no instructions and no terminator — i.e. it
// is a freshly-created merge/continuation block that no code has been lowered
// into yet. Such a block must be wired to its enclosing continuation (see
// lowerIf) rather than left for ensureReturn to terminate with `ret void`.
func (m *Module) blockEmpty(b BlockID) bool {
	blk := m.Block(b)
	return blk != nil && len(blk.Insts) == 0 && blk.Term == nil
}

// redirectTermTargets rewrites every terminator edge that targets `from` to
// instead target `to`. Used to splice an orphaned (empty) merge block out of the
// CFG by redirecting its predecessors to the enclosing continuation.
func (m *Module) redirectTermTargets(from, to BlockID) {
	for i := range m.Blocks {
		blk := &m.Blocks[i]
		if blk.Term == nil {
			continue
		}
		for j := range blk.Term.Targets {
			if blk.Term.Targets[j] == from {
				blk.Term.Targets[j] = to
			}
		}
	}
}

// NewModule allocates an empty module with reserved nil slots at index 0.
func NewModule(name string) *Module {
	m := &Module{
		Name:         name,
		tyPool:       ty.NewPool(nil),
		TypeMap:      map[string]TypeID{},
		FuncByName:   map[string]FuncID{},
		Lowered:      map[string]bool{},
		OwnedStructs: map[string]bool{},
		StructFields: map[string][]FieldInfo{},
		CStructs:     map[string]*CStructInfo{},
		StructNames:  map[string]bool{},
		TaggedEnums:  map[string]*TaggedEnumInfo{},

		// Kept out of the aligned run above so adding it does not re-indent
		// every pre-existing line (gofmt aligns contiguous key/value runs).
		enumOwnsPayload:    map[ValueID]bool{},
		enumExtractSites:   map[FuncID]map[ValueID]bool{},
		enumCtorMoveParams: map[FuncID]map[int]bool{},
	}
	// reserve index 0 of each slice as a nil element
	m.Funcs = append(m.Funcs, Function{})
	m.Blocks = append(m.Blocks, Block{})
	m.Insts = append(m.Insts, Inst{})
	m.Values = append(m.Values, Value{})
	m.Types = append(m.Types, Type{})
	return m
}

// MarkOwnedStruct records that a struct raw type owns heap memory.
func (m *Module) MarkOwnedStruct(raw string) {
	m.OwnedStructs[raw] = true
}

// internType interns a type by its raw nolang string, deriving Kind and
// Ownership, and parsing composite element types / array dimensions. It is the
// shared implementation behind both Builder.Type and codegen's on-the-fly
// interning (e.g. when emitting struct type declarations).
// uniqueQualifiedStruct resolves a bare struct type name to the single
// registered module-qualified key that owns it (e.g. "utsname" -> "os.utsname").
// Returns "" when there is no such key, or when more than one module defines
// the same bare name — in that case the caller keeps its previous (scalar)
// interpretation rather than guessing.
func (m *Module) uniqueQualifiedStruct(raw string) string {
	if raw == "" || strings.Contains(raw, ".") {
		return ""
	}
	suffix := "." + raw
	found := ""
	for k := range m.StructFields {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		if found != "" && found != k {
			return "" // ambiguous: two modules define the same struct name
		}
		found = k
	}
	return found
}

// uniqueQualifiedTaggedEnum resolves a bare enum type spelling left by imported
// payload/index lowering to its single module-qualified registration. Ambiguous
// names are left unresolved rather than selecting an arbitrary module's enum.
func (m *Module) uniqueQualifiedTaggedEnum(raw string) string {
	if raw == "" || strings.Contains(raw, ".") {
		return ""
	}
	suffix := "." + raw
	found := ""
	for k := range m.TaggedEnums {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		if found != "" && found != k {
			return ""
		}
		found = k
	}
	return found
}

func (m *Module) internType(raw string) TypeID {
	if id, ok := m.TypeMap[raw]; ok {
		return id
	}
	// A named function-type alias (e.g. `test-cb`) resolves to the KindFunc
	// type registered from its `test-cb = (...)` alias definition. This keeps
	// fn-typed params/results at the correct function-pointer type instead of
	// being misclassified as a struct by the bare-identifier fallback below.
	if m.TypeAliases != nil {
		if id, ok := m.TypeAliases[raw]; ok {
			return id
		}
	}
	// One structural parse drives everything below: the layout kind, the
	// ownership bit and the nested element/dimension/signature components.
	st := m.tyOf(raw)
	kind := kindOfTy(st)
	owned := ownedOfTy(st)
	cFuncSig, cFuncSignalSafe, isCFunc := cFuncSigOf(raw)
	if isCFunc {
		kind = KindCFunc
	}
	// A raw name that names a tagged enum definition is KindEnum, not the
	// KindStruct that the bare-identifier fallback would produce. Without this
	// an enum-typed local was materialized as a struct with no fields, and its
	// variant constructors resolved to nothing ("unknown callee full").
	isEnum := false
	if _, ok := m.TaggedEnums[raw]; ok {
		isEnum = true
		kind = KindEnum
	} else if q := m.uniqueQualifiedTaggedEnum(raw); q != "" {
		// Imported payload projection and safe-index unwrapping can retain the
		// enum's bare spelling after module merging qualified its definition.
		// Canonicalize before the scalar-newtype fallback below.
		return m.internType(q)
	}
	// A source-declared struct shadows builtin scalar/union aliases. `tyOf`
	// classifies `num` as ty.Union (`num = int | float` in std/num.no), so a
	// user struct named `num` used to be interned as KindInt: its slot became
	// `i64` while emitSetField still emitted a field GEP against it, producing
	// LLVM "invalid getelementptr indices". StructNames/OwnedStructs are
	// definition-site registries and are authoritative for layout here.
	if !isEnum {
		_, declared := m.StructNames[raw]
		if declared || m.OwnedStructs[raw] {
			kind = KindStruct
		}
	}
	if kind == KindStruct && m.OwnedStructs[raw] {
		owned = true
	}
	// A bare-identifier type that is neither a registered struct layout nor an
	// owned struct is a scalar newtype / enum (e.g. `fd`, `code`) — nolang models
	// these as integer aliases, and the MIR backend represents every integer as
	// i64, so lower them as KindInt. Without this, `fd`-typed locals resolved to
	// a bogus KindStruct type and `let bad-fd fd = -1` bound the variable to a
	// struct-typed const that codegen emitted as `undef` -> opt-inserted trap at
	// the first `bad-fd < 0` comparison (test-fd-newtype). Real user/std structs
	// ARE registered in StructFields (by collectStructFields), so they keep
	// KindStruct; namespaced types (contain ".") are left as struct too.
	if kind == KindStruct && !m.OwnedStructs[raw] && !strings.Contains(raw, ".") {
		if _, isStruct := m.StructFields[raw]; !isStruct && !m.StructNames[raw] {
			// std structs are registered under their module-qualified name
			// (e.g. `os.utsname`) while a builtin signature or a local decl may
			// only know the bare name (`utsname`). Resolve the bare name to its
			// qualified key so `uts = os.uname()` binds a real %os_utsname slot
			// instead of collapsing to i64 — which made `uts.sysname` emit a
			// getelementptr on i64 and fail LLVM verification. Mirrors the
			// suffix fallback already used for field reads (hir2mir KDot).
			if q := m.uniqueQualifiedStruct(raw); q != "" {
				return m.internType(q)
			}
			kind = KindInt
		}
	}
	tid := TypeID(len(m.Types))
	m.Types = append(m.Types, Type{ID: tid, Raw: raw, Kind: kind, Owned: owned, T: st})
	// The nested m.internType calls below APPEND to m.Types and can therefore
	// REALLOCATE its backing array. Holding `t := &m.Types[tid]` across such a
	// call — or writing `m.Types[tid].Elem = m.internType(...)`, whose left-hand
	// index is resolved before the call runs — stores through a stale pointer
	// and is silently dropped.
	//
	// The damage is partial, which is what made it hard to see: the first
	// component survives (`Sizes` is written before the nested call) while the
	// second is lost, so a type came out half-populated. It only bit when the
	// element type had not been interned earlier in the compilation, because the
	// TypeMap lookup at the top makes every later intern a no-append early
	// return. Concretely `[512]byte` (the `cls` field of std regexp) interned
	// with Elem == NoType, and llvmTypeOf's KindArray fallback then rendered it
	// as the ZERO-BYTE `[0 x i64]` — silently shrinking the struct by 512 bytes,
	// so every index-store through the field wrote past the allocation and
	// aborted with SIGBUS (tests/dump2.no, chain-copy.no, regexp.no
	// and the other regexp tests).
	//
	// So: resolve every nested type into a local first, and re-index m.Types
	// only afterwards.
	var arrSizes []int64
	var elemTID TypeID
	var fnT *FuncType
	switch st.Kind {
	case ty.Array:
		// A symbolic length (`[n]t`) has no literal dimension: the element is
		// still interned so the layout is not a zero-byte `[0 x i64]`.
		if st.Elem != nil {
			elemTID = m.internType(st.Elem.Raw())
		}
		if st.Len >= 0 {
			arrSizes = []int64{st.Len}
		}
	case ty.Slice, ty.Option, ty.View, ty.Chan:
		// A view `&T` records the borrowed element so codegen renders it as
		// `llvm(T)*` instead of a bare `i8*`.
		//
		// For `chan[T]` the element is the RING PAYLOAD type: codegen needs it to
		// size the control block's elemsize field and to decide whether the
		// option payload goes inline. Leaving it NoType made chanElemLTOf fall
		// back to `i64`, so a `chan[str]` allocated a ring with 8-byte slots
		// while send/recv memcpy'd 16-byte %str-long descriptors — the payload
		// came back as garbage (measured: `c2 <- 'a'` then `print(it)` printed a
		// replacement character).
		if st.Elem != nil {
			elemTID = m.internType(st.Elem.Raw())
		}
	case ty.Func:
		// Intern each parameter/result so emitCall can derive the by-reference
		// LLVM pointer type for the indirect call.
		ftt := FuncType{}
		for _, pr := range st.Params {
			ftt.Params = append(ftt.Params, m.internType(pr.Raw()))
		}
		for _, rr := range st.Results {
			ftt.Results = append(ftt.Results, m.internType(rr.Raw()))
		}
		fnT = &ftt
	}
	if isCFunc {
		if cst := ty.Parse(cFuncSig); cst != nil && cst.Kind == ty.Func {
			ftt := FuncType{}
			for _, pr := range cst.Params {
				ftt.Params = append(ftt.Params, m.internType(pr.Raw()))
			}
			for _, rr := range cst.Results {
				ftt.Results = append(ftt.Results, m.internType(rr.Raw()))
			}
			fnT = &ftt
		}
		_ = cFuncSignalSafe
	}
	res := &m.Types[tid]
	res.Sizes = arrSizes
	res.Elem = elemTID
	if fnT != nil {
		res.Func = fnT
	}
	m.TypeMap[raw] = tid
	return tid
}

// FieldIndex returns the GEP index of a named field within a struct type, and
// whether the field exists.
func (m *Module) FieldIndex(structRaw, fieldName string) (int, bool) {
	fields, ok := m.StructFields[structRaw]
	if !ok {
		return 0, false
	}
	for i, f := range fields {
		if f.Name == fieldName {
			return i, true
		}
	}
	return 0, false
}

// Type returns a pointer into the type slice.
func (m *Module) Type(id TypeID) *Type {
	if id <= NoType || int(id) >= len(m.Types) {
		return nil
	}
	return &m.Types[id]
}

// Func returns a pointer into the function slice.
func (m *Module) Func(id FuncID) *Function {
	if id <= NoFunc || int(id) >= len(m.Funcs) {
		return nil
	}
	return &m.Funcs[id]
}

// Block returns a pointer into the block slice.
func (m *Module) Block(id BlockID) *Block {
	if id <= NoBlock || int(id) >= len(m.Blocks) {
		return nil
	}
	return &m.Blocks[id]
}

// Inst returns a pointer into the instruction slice.
func (m *Module) Inst(id InstID) *Inst {
	if id <= NoInst || int(id) >= len(m.Insts) {
		return nil
	}
	return &m.Insts[id]
}

// Value returns a pointer into the value slice.
func (m *Module) Value(id ValueID) *Value {
	if id <= NoVal || int(id) >= len(m.Values) {
		return nil
	}
	return &m.Values[id]
}
