package mir

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ValidationError describes a structural defect in the MIR (independent of the
// memory-safety diagnostics produced by Analyze).
type ValidationError struct {
	Msg string
}

func (e ValidationError) Error() string { return e.Msg }

// Validate performs structural checks: every block has exactly one terminator,
// every operand references a valid value, every instruction belongs to a known
// block, and no value is defined twice. It returns a nil slice when the module
// is well formed.
func (m *Module) Validate() []ValidationError {
	var errs []ValidationError
	dstDef := map[ValueID]InstID{}

	for _, f := range m.Funcs {
		if f.IsExtern {
			continue
		}
		for _, bid := range f.Blocks {
			blk := m.Block(bid)
			if blk == nil {
				errs = append(errs, ValidationError{fmt.Sprintf("func %s: block %d missing", f.Name, bid)})
				continue
			}
			if blk.Term == nil {
				errs = append(errs, ValidationError{fmt.Sprintf("func %s: block %q has no terminator", f.Name, blk.Name)})
			}
			for _, iid := range blk.Insts {
				inst := m.Inst(iid)
				if inst == nil {
					errs = append(errs, ValidationError{fmt.Sprintf("func %s: block %q references missing inst %d", f.Name, blk.Name, iid)})
					continue
				}
				if inst.Block != bid {
					errs = append(errs, ValidationError{fmt.Sprintf("func %s: inst %d claims block %d but lives in %d", f.Name, iid, inst.Block, bid)})
				}
				for _, a := range inst.Args {
					if a < 0 || int(a) >= len(m.Values) {
						errs = append(errs, ValidationError{fmt.Sprintf("func %s: inst %d references invalid value %d", f.Name, iid, a)})
					}
				}
				if inst.Dst > NoVal {
					if prev, ok := dstDef[inst.Dst]; ok {
						errs = append(errs, ValidationError{fmt.Sprintf("func %s: value %d defined twice (inst %d and %d)", f.Name, inst.Dst, prev, iid)})
					}
					dstDef[inst.Dst] = iid
				}
			}
		}
	}
	return errs
}

// descriptorGepRE matches a GEP that takes field 0 or 1 of a %vec / %str-long
// value. Those two fields are u32 (len/cap); %vec's field 2 and %str-long's
// field 2 are the pointer-carrying data word. Under opaque pointers LLVM's
// verifier accepts an i64 load/store through the WRONG field type, so a typo
// here silently reads len+cap as one 64-bit word or overwrites both — a
// textbook silent memory-safety bug (R6).
var descriptorGepRE = regexp.MustCompile(`^%([A-Za-z0-9._]+) = getelementptr inbounds (%vec, %vec\*|%str-long, %str-long\*) [^,]+, i32 0, i32 ([01])$`)

// ValidateDescriptorIR scans emitted LLVM IR for 8-byte accesses to a u32
// descriptor header field. Every legitimate access goes through hdrTrunc /
// hdrWiden / vecLenI64 / vecHeaderLoadI64 / vecHeaderStoreI64 and is therefore
// an i32 load/store; an i64 one is always a bug. It returns one error per
// offending load/store, with the SSA name and field index.
//
// This is a TEXT lint, deliberately separate from Module.Validate (which
// checks MIR structure): the defect lives in the LLVM IR that MIR has no
// representation for.
func ValidateDescriptorIR(ir string) []ValidationError {
	var errs []ValidationError
	gepField := map[string]struct {
		ty    string
		field string
	}{}
	lines := strings.Split(ir, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		// SSA names are only unique WITHIN a function: %f0 in one define and
		// %f0 in another are unrelated. Carrying a GEP mapping across the
		// boundary produced false positives on ordinary i64 slots.
		if strings.HasPrefix(line, "define ") {
			gepField = map[string]struct {
				ty    string
				field string
			}{}
			continue
		}
		m := descriptorGepRE.FindStringSubmatch(line)
		if m != nil {
			ty := "%vec"
			if strings.HasPrefix(m[2], "%str-long") {
				ty = "%str-long"
			}
			gepField[m[1]] = struct {
				ty    string
				field string
			}{ty, m[3]}
			continue
		}
		// load i64, i64* %p — the poisoned form (with an SSA result prefix).
		if idx := strings.Index(line, "load i64, i64* %"); idx >= 0 {
			name := line[idx+len("load i64, i64* %"):]
			if g, ok := gepField[name]; ok {
				errs = append(errs, ValidationError{fmt.Sprintf(
					"descriptor %s field %s is read as i64 (must use hdrWiden/vecLenI64)", g.ty, g.field)})
			}
			continue
		}
		// store i64 %v, i64* %p — same on the write side.
		if rest, ok := strings.CutPrefix(line, "store i64 "); ok {
			if idx := strings.LastIndex(rest, ", i64* %"); idx >= 0 {
				name := rest[idx+len(", i64* %"):]
				if g, ok := gepField[name]; ok {
					errs = append(errs, ValidationError{fmt.Sprintf(
						"descriptor %s field %s is written as i64 (must use hdrTrunc)", g.ty, g.field)})
				}
			}
		}
	}
	return errs
}

// irHardGateDiagnostics is the shared decision core for the two IR-level
// memory-safety hard gates wired at the end of emitLLVM: R1 (double free) and
// R6 (raw i64 access to a u32 descriptor header). It is a pure function so the
// wiring contract — including the two escape hatches — can be unit-tested
// against hand-written offending IR without going through a full build. The
// env reads stay in emitLLVM; callers pass the already-evaluated booleans.
func irHardGateDiagnostics(ir string, noDF, noDesc bool) []CodegenDiag {
	var diags []CodegenDiag
	if !noDF {
		for _, e := range ValidateDoubleFreeIR(ir) {
			diags = append(diags, CodegenDiag{Message: e.Msg, ID: "r1-double-free"})
		}
	}
	if !noDesc {
		for _, e := range ValidateDescriptorIR(ir) {
			diags = append(diags, CodegenDiag{Message: e.Msg, ID: "r6-descriptor-header"})
		}
	}
	return diags
}

// --- R1 static guarantee: IR-level double-free lint -----------------------
//
// Why IR and not MIR: a MIR ValueID is a reusable stack slot, so the same slot
// disposed twice is often two DIFFERENT heap objects (option peel / tagged
// enum payload). B1's MIR probe produced 19 findings across the corpus, all
// proven false by ASan + IR inspection. In LLVM IR the operands of the
// by-value free helpers (str_free / vec_free / ...) are SSA values: one name
// = one value, so disposing the same name twice on one path is a real bug.
//
// Soundness rules (zero false positives is the priority):
//   - SSA names are scoped to a define: state resets on every `define`.
//   - ONLY by-value free calls are tracked. A call taking `T* %slot` (an
//     alloca slot, e.g. __nolang_opt_drop_str_long(%option* %v8.s)) is
//     BY-REFERENCE: the slot is rewritten between calls, so the same slot
//     name does NOT mean the same value. Tracking it recreates B1's 19 FPs.
//     An operand that was itself produced by `alloca` is skipped for the
//     same reason.
//   - must-freed = intersection at joins (TOP = all values); entry and loop
//     headers start empty. A finding is a disposal of v on a path where v
//     was ALREADY disposed of -> a genuine double-free on every reaching path.
//   - A free whose operand is undefined in this define (helper parameter)
//     is tracked too: runtime helpers are scanned as defines, so a helper
//     that frees its own parameter twice is caught.
//
// The lint is a pure function over IR text so it can be unit-tested with
// hand-written IR and run over the whole corpus before it is wired as a gate.

var irFreeCallRE = regexp.MustCompile(`^\s*call void @([A-Za-z_][A-Za-z0-9_.$]*)\(([^)]*)\)`)
var irLabelRE = regexp.MustCompile(`^([A-Za-z0-9_.$-]+):\s*$`)
var irSSAValueRE = regexp.MustCompile(`%([A-Za-z0-9_.$]+)`)
var irAllocaDefRE = regexp.MustCompile(`^\s*%([A-Za-z0-9_.$]+)\s*=\s*alloca\b`)

// These two used to be compiled inside per-line / per-function loops in
// ValidateDoubleFreeIR. regexp.MustCompile is not free; hoisting them to
// package scope keeps the regex identical while compiling it once per process.
var irLabelRefRE = regexp.MustCompile(`label\s+%([A-Za-z0-9_.$-]+)`)
var irCalleeRE = regexp.MustCompile(`@([A-Za-z0-9_.$]+)\(`)

// irFreeOf reports whether a call name is a disposal helper and returns the
// by-value SSA operand it disposes ("" when the operand is by-reference or
// absent). It returns (false, "") for non-free calls.
func irFreeOf(callName, args string, allocas map[string]bool) (bool, string) {
	isFree := strings.Contains(callName, "free") || strings.HasPrefix(callName, "__nolang_drop_")
	if !isFree {
		return false, ""
	}
	// The last %name in the argument list is the operand (the first is the
	// LLVM type, e.g. `%str-long %olf.19` -> operand `olf.19`).
	all := irSSAValueRE.FindAllStringSubmatch(args, -1)
	if len(all) == 0 {
		return false, ""
	}
	operand := all[len(all)-1][1]
	// by-reference: the operand names an alloca slot whose content can be
	// rewritten between calls. Track only by-value SSA operands.
	if allocas[operand] {
		return false, ""
	}
	// Detect `T* %operand`: if the char sequence right before the last %name
	// ends in `*`, the call takes a pointer-to-slot, i.e. by-reference.
	lastIdx := strings.LastIndex(args, "%"+operand)
	if lastIdx > 0 {
		prefix := strings.TrimSpace(args[:lastIdx])
		if strings.HasSuffix(prefix, "*") {
			return false, ""
		}
	}
	return true, operand
}

type irBlock struct {
	name  string
	insts []string
	succs []string
}

// IR SSA names are strings, distinct from MIR's ValueID-based valueSet.
type irNameSet map[string]bool

func irCloneSet(s irNameSet) irNameSet {
	out := make(irNameSet, len(s))
	for k := range s {
		out[k] = true
	}
	return out
}

func irIntersectSet(a, b irNameSet) irNameSet {
	out := irNameSet{}
	for k := range a {
		if b[k] {
			out[k] = true
		}
	}
	return out
}

func irEqualSet(a, b irNameSet) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// splitIRDefines returns the body of each `define ... { ... }` (from the
// opening line through the closing `}`). Everything else (prelude, globals,
// declarations) contains no disposal calls and is ignored.
func splitIRDefines(ir string) []string {
	var out []string
	var cur []string
	in := false
	for _, line := range strings.Split(ir, "\n") {
		if strings.HasPrefix(line, "define ") {
			in = true
			cur = []string{line}
			continue
		}
		if !in {
			continue
		}
		cur = append(cur, line)
		if line == "}" {
			out = append(out, strings.Join(cur, "\n"))
			cur = nil
			in = false
		}
	}
	return out
}

// ValidateDoubleFreeIR scans emitted IR for a by-value SSA value disposed of
// twice on the same control-flow path. Returns one error per offending call.
func ValidateDoubleFreeIR(ir string) []ValidationError {
	var errs []ValidationError
	for _, def := range splitIRDefines(ir) {
		lines := strings.Split(def, "\n")

		// Collect alloca slots: an operand naming one is by-reference.
		allocas := irNameSet{}
		for _, line := range lines {
			if m := irAllocaDefRE.FindStringSubmatch(line); m != nil {
				allocas[m[1]] = true
			}
		}

		// Build blocks in emission order.
		var blocks []*irBlock
		var cur *irBlock
		for _, line := range lines[1:] { // skip `define` header
			if m := irLabelRE.FindStringSubmatch(line); m != nil {
				cur = &irBlock{name: m[1]}
				blocks = append(blocks, cur)
				continue
			}
			if cur == nil { // instructions before the first label (rare)
				cur = &irBlock{name: "<entry>"}
				blocks = append(blocks, cur)
			}
			cur.insts = append(cur.insts, line)
		}
		if len(blocks) == 0 {
			continue
		}
		idx := map[string]int{}
		for i, b := range blocks {
			idx[b.name] = i
		}
		// Successors come from terminators. `label %x` occurrences in a
		// br/switch span every possible target; other terminators have none.
		for _, b := range blocks {
			for _, line := range b.insts {
				t := strings.TrimSpace(line)
				if !strings.HasPrefix(t, "br ") && !strings.HasPrefix(t, "switch ") && !strings.HasPrefix(t, "indirectbr ") {
					continue
				}
				// Re-scan specifically for `label %name`.
				for _, m := range irLabelRefRE.FindAllStringSubmatch(line, -1) {
					if _, ok := idx[m[1]]; ok {
						b.succs = append(b.succs, m[1])
					}
				}
			}
		}

		// must-freed lattice. TOP = every by-value operand freed anywhere in
		// this define; intersection at joins; entry + loop headers start empty.
		universe := irNameSet{}
		for _, b := range blocks {
			for _, line := range b.insts {
				t := strings.TrimSpace(line)
				m := irFreeCallRE.FindStringSubmatch(t)
				if m == nil {
					continue
				}
				if ok, v := irFreeOf(m[1], m[2], allocas); ok {
					universe[v] = true
				}
			}
		}
		freedOut := make([]irNameSet, len(blocks))
		freedIn := make([]irNameSet, len(blocks))
		for i := range blocks {
			freedOut[i] = irCloneSet(universe)
		}
		changed := true
		for changed {
			changed = false
			for i, b := range blocks {
				var in irNameSet
				preds := 0
				loopHeader := false
				for j, p := range blocks {
					for _, s := range p.succs {
						if s != b.name {
							continue
						}
						preds++
						if j >= i { // back edge (edge from later/equal block)
							loopHeader = true
						}
					}
				}
				if i == 0 || preds == 0 || loopHeader {
					in = irNameSet{}
				} else {
					// intersection over predecessors
					first := true
					for j, p := range blocks {
						for _, s := range p.succs {
							if s != b.name {
								continue
							}
							if first {
								in = irCloneSet(freedOut[j])
								first = false
							} else {
								in = irIntersectSet(in, freedOut[j])
							}
						}
					}
					if in == nil {
						in = irNameSet{}
					}
				}
				freedIn[i] = in
				curSet := irCloneSet(in)
				for _, line := range b.insts {
					t := strings.TrimSpace(line)
					m := irFreeCallRE.FindStringSubmatch(t)
					if m == nil {
						continue
					}
					if ok, v := irFreeOf(m[1], m[2], allocas); ok {
						curSet[v] = true
					}
				}
				if !irEqualSet(curSet, freedOut[i]) {
					freedOut[i] = curSet
					changed = true
				}
			}
		}

		// Report disposals of a value already must-freed at that point.
		defName := "?"
		if strings.HasPrefix(lines[0], "define ") {
			if m := irCalleeRE.FindStringSubmatch(lines[0]); m != nil {
				defName = m[1]
			}
		}
		for i, b := range blocks {
			curSet := irCloneSet(freedIn[i])
			for _, line := range b.insts {
				t := strings.TrimSpace(line)
				m := irFreeCallRE.FindStringSubmatch(t)
				if m == nil {
					continue
				}
				if ok, v := irFreeOf(m[1], m[2], allocas); ok {
					if curSet[v] {
						errs = append(errs, ValidationError{fmt.Sprintf(
							"double-free: %s disposes SSA %%%s twice on one path (block %s)",
							defName, v, b.name)})
					}
					curSet[v] = true
				}
			}
		}
	}
	sort.Slice(errs, func(i, j int) bool { return errs[i].Msg < errs[j].Msg })
	return errs
}
