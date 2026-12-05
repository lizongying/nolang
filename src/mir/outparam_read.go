package mir

// Out-parameter reads and the borrow contract.
//
// Nolang's writable-parameter model is "`z = f()` lends z to f": when lowering
// can borrow, the callee's out-parameter slot IS the caller's storage, so a
// callee that inspects its out-parameter before assigning it (`n = r.len()`)
// sees the caller's CURRENT value. That is the whole point of the model — see
// EmitCallMultiBorrowed.
//
// When the borrow is impossible lowering falls back to EmitCallMulti: a fresh
// zeroed %cres is passed and copied back afterwards. For a callee that reads
// its out-parameter before writing any part of it, that fallback silently
// changes the meaning of the program — it reads a blank slot and then
// overwrites the caller's value with the no-op result. Measured before this
// gate existed:
//
//	g = () (r []byte) { n = r.len(); r = with-cap-len(n, n) }
//	src []byte = [1,2,3,4]
//	src = g()                       -> len 4   (borrowed: r sees src)
//	o ?[]byte = nil; o = g()        -> len 0   (fallback: r sees a zeroed temp)
//
// The gate refuses that second call site instead of emitting a silently-wrong
// one. A NEW binding (`o ?[]byte = g()`, no destination slot yet) is not
// refused: there is no caller value to lose, so "the callee got an empty slot"
// is exactly what the code says.
//
// The analysis is a definite-assignment walk over the callee's HIR: a read only
// counts while the callee has written NOTHING yet (`!defined[i]` and no field /
// element store). Once it starts building the value — `out = with-len(2)` then
// `out.truncate(2)` (der-enc-null), `q.len = n` then `q.normalize()` (div-mod),
// `out.pool.init()` (json clone-tree) — everything it reads came from its own
// writes, so the zeroed temp is equivalent and the callee stays legal. That is
// what keeps the gate from rejecting working std code.

import (
	"strings"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/ty"
)

// outReadFlags reports, for each declared result parameter of callee in
// declaration order, whether the body may READ it before assigning it on at
// least one path. Result names are returned alongside so diagnostics can name
// the offending parameter. Both slices are nil when callee has no source-level
// result group (builtin / helper / extern / unknown symbol).
func (l *lowerer) outReadFlags(callee string) (flags []bool, names []string, at []int32) {
	if v, ok := l.outReadCache[callee]; ok {
		return v.flags, v.names, v.at
	}
	fid, ok := l.funcNames[callee]
	if !ok {
		l.cacheOutRead(callee, nil, nil, nil)
		return nil, nil, nil
	}
	fn := l.pkg.Node(fid)
	if fn == nil || fn.Kind != hir.KFuncDef {
		l.cacheOutRead(callee, nil, nil, nil)
		return nil, nil, nil
	}
	var raws []string
	for _, c := range l.pkg.Children(fid) {
		if cn := l.pkg.Node(c); cn != nil && cn.Kind == hir.KResult {
			names = append(names, l.pkg.Str(cn.S))
			raws = append(raws, l.pkg.Str(cn.Type))
		}
	}
	if len(names) == 0 {
		l.cacheOutRead(callee, nil, nil, nil)
		return nil, nil, nil
	}
	w := &outReader{pkg: l.pkg, names: names, fixed: make([]bool, len(names))}
	for i, raw := range raws {
		// A fixed-size array (`[64]byte`) lives entirely inside the slot, so an
		// element read on a zeroed temp yields a zero byte rather than touching
		// a null buffer. Element stores alone therefore do not make the callee
		// depend on the caller's value (blake2.b writes hash[i] this way, and the
		// place-match sugar reads the element before storing it).
		if t := ty.Parse(raw); t != nil {
			w.fixed[i] = t.Kind == ty.Array
		}
	}
	w.defined = make([]bool, len(names))
	w.flags = make([]bool, len(names))
	w.fields = make([]map[string]bool, len(names))
	w.at = make([]int32, len(names))
	for i := range w.fields {
		w.fields[i] = map[string]bool{}
	}
	// A method's first result is the receiver slot; the caller always supplies
	// it, so it is defined on entry and can never be "read before written".
	if strings.Contains(callee, ".") {
		w.defined[0] = true
	}
	w.walk(l.slot(fid, "body"))
	l.cacheOutRead(callee, w.flags, names, w.at)
	return w.flags, names, w.at
}

func (l *lowerer) cacheOutRead(callee string, flags []bool, names []string, at []int32) {
	if l.outReadCache == nil {
		l.outReadCache = map[string]outReadInfo{}
	}
	l.outReadCache[callee] = outReadInfo{flags: flags, names: names, at: at}
}

// outReadInfo memoises outReadFlags per callee symbol.
type outReadInfo struct {
	flags []bool
	names []string
	at    []int32
}

// outReader performs the definite-assignment walk. `defined[i]` is true only
// when result parameter i has been assigned as a WHOLE on every path reaching
// the current point, so merging branches intersects and leaving a loop body
// restores the pre-loop state (the body may run zero times).
//
// `fields[i]` records whether ANY part of parameter i has been stored to (a
// struct field, or a field / element reached through one). It is the "the
// callee has already started building this value" marker: while it is empty a
// read really does depend on the caller's stored value.
type outReader struct {
	pkg     *hir.Package
	names   []string
	defined []bool
	fields  []map[string]bool
	flags   []bool
	// fixed marks result parameters whose declared type is a FIXED-SIZE array.
	// Their storage lives inside the slot, so reading an element of a zeroed
	// temp yields a plain zero rather than dereferencing a null buffer.
	fixed []bool
	// at records the line of the FIRST offending read per parameter, so the
	// diagnostic can point at it (the callee's body line, not the call site).
	at []int32
}

func (w *outReader) idx(name string) int {
	for i, n := range w.names {
		if n == name {
			return i
		}
	}
	return -1
}

// walk visits a node and reports whether control never falls through past it
// (a `return` on this path), so the caller can stop scanning the block.
func (w *outReader) walk(id int32) bool {
	n := w.pkg.Node(id)
	if n == nil {
		return false
	}
	switch n.Kind {
	case hir.KBlock:
		for _, c := range w.pkg.Children(id) {
			if w.walk(c) {
				return true
			}
		}
		return false

	case hir.KLet:
		// Value first: `v = r.len()` reads r before v becomes assigned.
		for _, c := range w.pkg.Children(id) {
			if w.walk(c) {
				return true
			}
		}
		if i := w.idx(w.pkg.Str(n.S)); i >= 0 {
			w.defined[i] = true
		}
		return false

	case hir.KAssign:
		kids := w.pkg.Children(id)
		if len(kids) >= 2 {
			// assign <target> <value>
			if w.walk(kids[1]) {
				return true
			}
			w.walkTarget(kids[0])
			return false
		}
		for _, c := range kids {
			if w.walk(c) {
				return true
			}
		}
		return false

	case hir.KMultiAssign:
		// multi-assign slot=value, slot=target...
		for _, c := range w.pkg.Children(id) {
			if cn := w.pkg.Node(c); cn != nil && cn.Kind == hir.KSlot && w.pkg.Str(cn.S) == "value" {
				if w.walk(cn.First) {
					return true
				}
			}
		}
		for _, c := range w.pkg.Children(id) {
			if cn := w.pkg.Node(c); cn != nil && cn.Kind == hir.KSlot && w.pkg.Str(cn.S) == "target" {
				w.walkTarget(cn.First)
			}
		}
		return false

	case hir.KIf, hir.KCond:
		return w.walkBranch(n)

	case hir.KFor:
		// Range bounds are read on the caller's current state; the body may run
		// zero times, so whatever it assigns cannot be assumed afterwards.
		for _, c := range w.pkg.Children(id) {
			if cn := w.pkg.Node(c); cn != nil && cn.Kind == hir.KSlot && w.pkg.Str(cn.S) == "iter" {
				w.walk(cn.First)
			}
		}
		savedDefined := append([]bool(nil), w.defined...)
		savedFields := w.snapshotFields()
		for _, c := range w.pkg.Children(id) {
			if cn := w.pkg.Node(c); cn != nil && cn.Kind == hir.KSlot && w.pkg.Str(cn.S) == "body" {
				w.walk(cn.First)
			}
		}
		copy(w.defined, savedDefined)
		w.restoreFields(savedFields)
		return false

	case hir.KReturn:
		for _, c := range w.pkg.Children(id) {
			w.walk(c)
		}
		return true

	case hir.KIdent:
		if i := w.idx(w.pkg.Str(n.S)); i >= 0 {
			w.touch(i, n)
		}
		return false

	case hir.KCall:
		// A self-mutating method on the parameter builds it instead of reading
		// it (`out.pool.init()`, `q.normalize()`): mark the slot as started and
		// only walk the arguments.
		if w.markFieldReceiver(n) {
			for _, c := range w.pkg.Children(id) {
				cn := w.pkg.Node(c)
				if cn == nil || cn.Kind != hir.KSlot || w.pkg.Str(cn.S) == "fn" {
					continue
				}
				if w.walk(cn.First) {
					return true
				}
			}
			return false
		}

	case hir.KDot:
		// `q.field` reads only if that field was never stored (see outReader).
		if w.useField(n) {
			return false
		}

	case hir.KIndex:
		// `q[i]` / `q.limbs[i]`: reading an element needs the container value.
		if kids := w.pkg.Children(id); len(kids) > 0 {
			if w.useContainer(kids[0]) {
				for _, c := range kids[min(1, len(kids)):] {
					w.walk(c)
				}
				return false
			}
		}
	}
	for _, c := range w.pkg.Children(id) {
		if w.walk(c) {
			return true
		}
	}
	return false
}

// walkBranch handles the source-level `cond -> { ... } else { ... }` shapes.
// Only the cond/then/else slots are visited: the place-match sugar duplicates
// the then-block into `dot-val`/`eq` slots, and re-walking it would apply the
// arm's assignments twice.
func (w *outReader) walkBranch(n *hir.Node) bool {
	var cond, thenID, elseID int32 = hir.NoID, hir.NoID, hir.NoID
	for _, c := range w.pkg.Children(n.Id) {
		cn := w.pkg.Node(c)
		if cn == nil || cn.Kind != hir.KSlot {
			continue
		}
		switch w.pkg.Str(cn.S) {
		case "cond":
			cond = cn.First
		case "then":
			thenID = cn.First
		case "else":
			elseID = cn.First
		}
	}
	if cond != hir.NoID {
		w.walk(cond)
	}
	if thenID == hir.NoID {
		return false
	}
	// A constant condition is not a branch. The parser marks a catch-all arm
	// (`{ a -> A; -> B }`, an `ok(cond)` wrapper, a wildcard match subject) by
	// desugaring it to `if 1 { }` — parser/lowering.go builds
	// `IntegerLiteral{Value: 1}` for exactly that. Merging such an arm like a
	// real two-way branch intersected its assignment with the dead path and
	// dropped it, so `{ c -> r = x; -> r = y }` looked like "defined on only
	// one path" and the following read was refused as read-before-write.
	if v, known := w.constCond(cond); known {
		if !v {
			// `if 0`: only the else path can run.
			if elseID == hir.NoID {
				return false
			}
			return w.walk(elseID)
		}
		// Always taken: the else arm is dead, so nothing merges into it.
		return w.walk(thenID)
	}
	entryDefined := append([]bool(nil), w.defined...)
	entryFields := w.snapshotFields()
	thenTerm := w.walk(thenID)
	afterThenDefined := append([]bool(nil), w.defined...)
	afterThenFields := w.snapshotFields()

	copy(w.defined, entryDefined)
	w.restoreFields(entryFields)
	elseTerm := false
	if elseID != hir.NoID {
		elseTerm = w.walk(elseID)
	}
	afterElseDefined := append([]bool(nil), w.defined...)
	afterElseFields := w.snapshotFields()

	// Merge: a parameter counts as defined only if both surviving paths define
	// it. A path that returned (or that does not exist) simply drops out.
	errs := func(a, b []bool) {
		for i := range w.defined {
			w.defined[i] = a[i] && b[i]
		}
	}
	switch {
	case thenTerm && elseTerm:
		errs(afterThenDefined, afterElseDefined)
		w.andFields(afterThenFields, afterElseFields)
		return true
	case thenTerm:
		copy(w.defined, afterElseDefined)
		w.restoreFields(afterElseFields)
	case elseTerm:
		copy(w.defined, afterThenDefined)
		w.restoreFields(afterThenFields)
	default:
		errs(afterThenDefined, afterElseDefined)
		w.andFields(afterThenFields, afterElseFields)
	}
	return false
}

// constCond reports the truth value of a literal condition. Only literals are
// folded: anything else (a call, a comparison, a name) may differ per run.
func (w *outReader) constCond(id int32) (val bool, known bool) {
	n := w.pkg.Node(id)
	if n == nil {
		return false, false
	}
	switch n.Kind {
	case hir.KIntLit, hir.KBoolLit:
		return n.Val != 0, true
	}
	return false, false
}

// snapshotFields deep-copies the per-parameter field sets, so a branch can be
// analysed and merged without mutating the entry state.
func (w *outReader) snapshotFields() []map[string]bool {
	out := make([]map[string]bool, len(w.fields))
	for i, m := range w.fields {
		cp := make(map[string]bool, len(m))
		for k, v := range m {
			cp[k] = v
		}
		out[i] = cp
	}
	return out
}

func (w *outReader) restoreFields(snap []map[string]bool) {
	for i := range w.fields {
		w.fields[i] = snap[i]
	}
}

// andFields keeps only the fields written on BOTH branches.
func (w *outReader) andFields(a, b []map[string]bool) {
	for i := range w.fields {
		merged := map[string]bool{}
		if i < len(a) && i < len(b) {
			for k := range a[i] {
				if b[i][k] {
					merged[k] = true
				}
			}
		}
		w.fields[i] = merged
	}
}

// useField handles a value-position `q.field` access whose base is a tracked
// result parameter. It records a read only when that field was never stored,
// and reports whether it consumed the access (so the caller stops recursing).
func (w *outReader) useField(n *hir.Node) bool {
	kids := w.pkg.Children(n.Id)
	if len(kids) == 0 {
		return false
	}
	base := w.pkg.Node(kids[0])
	if base == nil || base.Kind != hir.KIdent {
		return false
	}
	i := w.idx(w.pkg.Str(base.S))
	if i < 0 {
		return false
	}
	w.touch(i, n)
	return true
}

// useContainer handles the base of a value-position subscript (`q[i]`).
func (w *outReader) useContainer(id int32) bool {
	n := w.pkg.Node(id)
	if n == nil {
		return false
	}
	switch n.Kind {
	case hir.KIdent:
		i := w.idx(w.pkg.Str(n.S))
		if i < 0 {
			return false
		}
		if i < len(w.fixed) && w.fixed[i] {
			return true
		}
		w.touch(i, n)
		return true
	case hir.KDot:
		kids := w.pkg.Children(id)
		if len(kids) == 0 {
			return false
		}
		base := w.pkg.Node(kids[0])
		if base == nil || base.Kind != hir.KIdent {
			return false
		}
		i := w.idx(w.pkg.Str(base.S))
		if i < 0 {
			return false
		}
		w.touch(i, n)
		return true
	}
	return false
}

// markFieldReceiver reports whether the call mutates the parameter THROUGH a
// field (`out.pool.init()`): the receiver is a chain of at least one field, so
// the callee is building that nested value rather than consuming the incoming
// one. A bare-parameter receiver (`q.normalize()`, `state.len()`) is left to
// the ordinary read path, because that one really does consume the value.
func (w *outReader) markFieldReceiver(call *hir.Node) bool {
	var fnID int32 = hir.NoID
	for _, c := range w.pkg.Children(call.Id) {
		cn := w.pkg.Node(c)
		if cn != nil && cn.Kind == hir.KSlot && w.pkg.Str(cn.S) == "fn" {
			fnID = cn.First
			break
		}
	}
	if fnID == hir.NoID {
		return false
	}
	fn := w.pkg.Node(fnID)
	if fn == nil || fn.Kind != hir.KDot {
		return false
	}
	kids := w.pkg.Children(fnID)
	if len(kids) == 0 {
		return false
	}
	i, field, ok := w.receiverParam(kids[0])
	if !ok || field == "" || i >= len(w.fields) {
		return false
	}
	w.fields[i][field] = true
	return true
}

// receiverParam resolves a receiver expression to (parameter index, field name).
// `out` -> (i, ""), `out.pool` -> (i, "pool").
func (w *outReader) receiverParam(id int32) (int, string, bool) {
	n := w.pkg.Node(id)
	if n == nil {
		return 0, "", false
	}
	if n.Kind == hir.KIdent {
		if i := w.idx(w.pkg.Str(n.S)); i >= 0 {
			return i, "", true
		}
		return 0, "", false
	}
	if n.Kind == hir.KDot {
		kids := w.pkg.Children(id)
		if len(kids) == 0 {
			return 0, "", false
		}
		if i, _, ok := w.receiverParam(kids[0]); ok {
			return i, w.pkg.Str(n.S), true
		}
	}
	return 0, "", false
}

// touch records a read of parameter i. It only counts as a dependency on the
// caller's stored value while the callee has not written any part of the slot
// yet (see outReader.fields) and has not assigned it as a whole.
func (w *outReader) touch(i int, n *hir.Node) {
	if w.defined[i] || len(w.fields[i]) > 0 {
		return
	}
	w.flags[i] = true
	if w.at[i] == 0 {
		w.at[i] = n.Line
	}
}

// walkTarget visits an assignment target. A bare identifier target is a WRITE
// (it defines the name). A field or element target (`out.sign = -1`,
// `out.limbs = with-len(2)`, `buf[i] = x`) only uses the base for ADDRESSING:
// it neither reads the previous value nor defines it, so the base identifier is
// neutral here. That distinction is what keeps `from-i64` (`out.sign = -1` as
// its very first statement) from looking like a read-before-write.
func (w *outReader) walkTarget(id int32) {
	n := w.pkg.Node(id)
	if n == nil {
		return
	}
	switch n.Kind {
	case hir.KIdent:
		if i := w.idx(w.pkg.Str(n.S)); i >= 0 {
			w.defined[i] = true
		}
	case hir.KDot:
		// `.field = v`: the object is an address, and the stored field now
		// counts as written (a later `q.field` read is not a dependency).
		if kids := w.pkg.Children(id); len(kids) > 0 {
			if base := w.pkg.Node(kids[0]); base != nil && base.Kind == hir.KIdent {
				if i := w.idx(w.pkg.Str(base.S)); i >= 0 {
					w.fields[i][w.pkg.Str(n.S)] = true
					return
				}
			}
			w.walkTargetBase(kids[0])
		}
	case hir.KIndex:
		// `base[i] = v`: the subscript IS evaluated, so it is an ordinary read;
		// only the base is neutral.
		kids := w.pkg.Children(id)
		for _, c := range kids[min(1, len(kids)):] {
			w.walk(c)
		}
		if len(kids) > 0 {
			if base := w.pkg.Node(kids[0]); base != nil && base.Kind == hir.KDot {
				if gk := w.pkg.Children(kids[0]); len(gk) > 0 {
					if bi := w.pkg.Node(gk[0]); bi != nil && bi.Kind == hir.KIdent {
						if i := w.idx(w.pkg.Str(bi.S)); i >= 0 {
							w.fields[i][w.pkg.Str(base.S)] = true
							return
						}
					}
				}
			}
			w.walkTargetBase(kids[0])
		}
	default:
		w.walk(id)
	}
}

// walkTargetBase descends an addressing chain looking for the base identifier,
// which is neither read nor defined by the store.
func (w *outReader) walkTargetBase(id int32) {
	n := w.pkg.Node(id)
	if n == nil {
		return
	}
	switch n.Kind {
	case hir.KIdent, hir.KDot:
		if n.Kind == hir.KIdent {
			return // the addressed parameter itself: neutral
		}
		if kids := w.pkg.Children(id); len(kids) > 0 {
			w.walkTargetBase(kids[0])
		}
	case hir.KIndex:
		kids := w.pkg.Children(id)
		for _, c := range kids[min(1, len(kids)):] {
			w.walk(c)
		}
		if len(kids) > 0 {
			w.walkTargetBase(kids[0])
		}
	default:
		w.walk(id)
	}
}
