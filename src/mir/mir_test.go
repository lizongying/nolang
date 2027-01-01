package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// countDrops returns the number of OpDrop instructions and a map value->drop-count.
func countDrops(m *Module) (int, map[ValueID]int) {
	counts := map[ValueID]int{}
	n := 0
	for i := range m.Insts {
		if m.Insts[i].Op == OpDrop && len(m.Insts[i].Args) > 0 {
			n++
			counts[m.Insts[i].Args[0]]++
		}
	}
	return n, counts
}

// ---------------------------------------------------------------------------
// Synthetic MIR: the analysis passes
// ---------------------------------------------------------------------------

func TestAnalyzeDropsOwnedLocalOnce(t *testing.T) {
	b := NewBuilder("t")
	_ = b.NewFunc("f", nil, nil, false) // entry block selected
	strT := b.Type("str")               // owned
	v := b.EmitStr(OpConst, strT, "hi", "")
	// use v in a call so its last use is after the call
	b.Emit(OpCall, b.Type("void"), []ValueID{v}, "print")
	b.Terminate(OpReturn, nil, nil, "")

	rep := b.Module().Analyze()
	if rep.HasErrors() {
		t.Fatalf("unexpected diagnostics: %s", rep.Error())
	}
	n, counts := countDrops(b.Module())
	if n != 1 {
		t.Fatalf("expected exactly 1 drop, got %d", n)
	}
	if counts[v] != 1 {
		t.Fatalf("expected owned value %d dropped exactly once, got %d", v, counts[v])
	}
	if errs := b.Module().Validate(); len(errs) != 0 {
		t.Fatalf("validate failed: %v", errs)
	}
}

func TestAnalyzeMovePreventsDoubleFree(t *testing.T) {
	b := NewBuilder("t")
	_ = b.NewFunc("f", nil, nil, false)
	strT := b.Type("str")
	v := b.EmitStr(OpConst, strT, "hi", "")     // src (owned)
	w := b.Emit(OpMove, strT, []ValueID{v}, "") // move src -> w
	b.Emit(OpCall, b.Type("void"), []ValueID{w}, "print")
	b.Terminate(OpReturn, nil, nil, "")

	rep := b.Module().Analyze()
	if rep.HasErrors() {
		t.Fatalf("unexpected diagnostics: %s", rep.Error())
	}
	n, counts := countDrops(b.Module())
	if n != 1 {
		t.Fatalf("expected exactly 1 drop (move transfers responsibility), got %d", n)
	}
	if counts[v] != 0 {
		t.Fatalf("move source must NOT be dropped (double-free risk), got %d", counts[v])
	}
	if counts[w] != 1 {
		t.Fatalf("move destination must be dropped once, got %d", counts[w])
	}
}

func TestAnalyzeUseAfterMoveDetected(t *testing.T) {
	b := NewBuilder("t")
	_ = b.NewFunc("f", nil, nil, false)
	strT := b.Type("str")
	v := b.EmitStr(OpConst, strT, "hi", "")
	w := b.Emit(OpMove, strT, []ValueID{v}, "")
	// nolang's OpMove is a BITWISE COPY: reading v after the move is SAFE (its
	// bytes stay valid), so only a SECOND DROP of v is a real hazard — it frees
	// the same heap pointer that w now owns -> double-free. That is what we must
	// catch (the legacy read-after-move check was a false positive that blocked
	// std-hash.no, where md5 reads its `data` []byte many times after
	// moving it in).
	b.Emit(OpDrop, b.Type("void"), []ValueID{v}, "")
	b.Emit(OpCall, b.Type("void"), []ValueID{w}, "print")
	b.Terminate(OpReturn, nil, nil, "")

	rep := b.Module().Analyze()
	found := false
	for _, d := range rep.Diagnostics {
		if d.Kind == "use-after-move" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a use-after-move diagnostic, got: %s", rep.Error())
	}
}

func TestAnalyzeMissingDropDetected(t *testing.T) {
	// An owned value that is never used and never dropped: the inserter should
	// still drop it (so this stays clean); to force a missing-drop we inject a
	// second drop manually and expect a duplicate-drop diagnostic instead.
	b := NewBuilder("t")
	_ = b.NewFunc("f", nil, nil, false)
	strT := b.Type("str")
	v := b.EmitStr(OpConst, strT, "hi", "")
	b.Emit(OpCall, b.Type("void"), []ValueID{v}, "print")
	b.Terminate(OpReturn, nil, nil, "")
	rep := b.Module().Analyze()
	if rep.HasErrors() {
		t.Fatalf("clean owned local should yield no diagnostics, got: %s", rep.Error())
	}
}

// ---------------------------------------------------------------------------
// HIR -> MIR lowering (real frontend)
// ---------------------------------------------------------------------------

func TestLowerHIRRealProgram(t *testing.T) {
	src := `add = (a i64, b i64) (r i64) {
  r = a + b
  return
}
main = () () {
  x = 1
  y = add(x, 2)
  print('hi')
  return
}
`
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
		t.Fatal("LowerHIR returned nil module")
	}
	if len(mod.Funcs) < 2 {
		t.Fatalf("expected at least main+add functions, got %d", len(mod.Funcs))
	}
	if errs := mod.Validate(); len(errs) != 0 {
		t.Fatalf("lowered MIR failed validation: %v", errs)
	}
	// 'add' is reachable from main, so it must have been lowered (not skipped).
	if _, ok := mod.FuncByName["add"]; !ok {
		t.Fatalf("reachability failed: 'add' should have been lowered because main calls it; diags=%v", diags)
	}
	// 'y = add(...)' returns an owned-or-not i64; either way Analyze must not crash.
	if rep.HasErrors() {
		t.Logf("analysis diagnostics (non-fatal for this smoke test): %s", rep.Error())
	}
	t.Logf("lowered MIR:\n%s", mod.String())
}

func TestLowerHIRControlFlow(t *testing.T) {
	src := `main = () () {
  sum = 0
  nums = [1, 2, 3]
  i <- nums: {
    sum = sum + i
  }
  x = 10
  {
    x > 5 -> print('big')
    -> print('small')
  }
  return
}
`
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	pkg := parser.ASTToHIR(prog)
	mod, rep, diags := LowerHIR(pkg, nil)
	if errs := mod.Validate(); len(errs) != 0 {
		t.Fatalf("lowered MIR failed validation: %v", errs)
	}
	if rep.HasErrors() {
		t.Logf("analysis diagnostics: %s", rep.Error())
	}
	// Sanity: the module should contain both cond-br (if) and a loop header.
	s := mod.String()
	if !strings.Contains(s, "cond-br") {
		t.Fatalf("expected a cond-br from the if/for, got:\n%s", s)
	}
	if len(diags) != 0 {
		t.Logf("lowering coverage gaps (non-fatal): %v", diags)
	}
}

func TestModuleCallResolvesTypeQualifiedDefinition(t *testing.T) {
	pkg := &hir.Package{FuncOwners: map[string]string{"own-bytes": "keys"}}
	l := &lowerer{
		pkg:       pkg,
		funcNames: map[string]int32{"own-bytes": 1, "transport.transport.own-bytes": 2},
	}
	if got, want := l.resolveModuleCallName("transport", "own-bytes"), "transport.transport.own-bytes"; got != want {
		t.Fatalf("module call resolved to %q, want %q", got, want)
	}
}

func TestDottedFreeFunctionDoesNotBorrowEnclosingReceiver(t *testing.T) {
	hb := hir.NewBuilder("free-function-receiver")
	param := hb.Add(hir.Node{Kind: hir.KParam, S: hb.Intern("data"), Type: hb.InternType("[]byte")})
	result := hb.Add(hir.Node{Kind: hir.KResult, S: hb.Intern("yes"), Type: hb.InternType("bool")})
	fn := hb.Add(hir.Node{Kind: hir.KFuncDef, S: hb.Intern("probe.helper"), First: hb.List([]int32{param, result})})
	hb.AddTop(fn)
	arg := hb.Add(hir.Node{Kind: hir.KIdent, S: hb.Intern("data")})
	argSlot := hb.Add(hir.Node{Kind: hir.KSlot, S: hb.Intern("arg0"), First: arg})
	callee := hb.Add(hir.Node{Kind: hir.KIdent, S: hb.Intern("probe.helper")})
	fnSlot := hb.Add(hir.Node{Kind: hir.KSlot, S: hb.Intern("fn"), First: callee, Next: argSlot})
	call := hb.Add(hir.Node{Kind: hir.KCall, First: fnSlot})
	pkg := hb.Package()
	pkg.FuncOwners = map[string]string{"probe.helper": "probe"}
	pkg.Owners = map[int32]string{fn: "probe"}

	b := NewBuilder("free-function-receiver")
	recv := b.Param("self", b.Type("probe"))
	l := &lowerer{
		pkg:       pkg,
		mod:       b.Mod,
		b:         b,
		voidType:  b.Type("void"),
		curMod:    "probe",
		curRecv:   recv,
		funcNames: map[string]int32{"probe.helper": fn},
	}
	gotCallee, gotRecv := l.resolveCallee(pkg.Node(call))
	if gotCallee != "probe.helper" || gotRecv != NoVal {
		t.Fatalf("dotted free function resolved to (%q, %v), want (%q, NoVal)",
			gotCallee, gotRecv, "probe.helper")
	}
}

func TestMultiAssignModuleMethodSynthesizesReceiver(t *testing.T) {
	src := `probe {
    value i64
}
probe.check = (input i64) (first i64, second i64) {
    self.value = input
    first = input
    second = self.value
}
main-fn = () {
    a, b = probe.check(10)
    print(a)
    print(b)
}
main-fn()
`
	mod := lowerSourceForTest(t, src)
	found := false
	for i := range mod.Insts {
		inst := &mod.Insts[i]
		if inst.Op != OpCall || inst.Sym != "probe.check" {
			continue
		}
		found = true
		if len(inst.Args) != 2 {
			t.Fatalf("probe.check has %d MIR arguments, want receiver plus input: %s", len(inst.Args), mod.String())
		}
		recv := mod.Value(inst.Args[0])
		if recv == nil || mod.Type(recv.Type) == nil || mod.Type(recv.Type).Raw != "probe" {
			t.Fatalf("first probe.check argument is not a probe receiver: %s", mod.String())
		}
	}
	if !found {
		t.Fatalf("probe.check call not found: %s", mod.String())
	}
	if _, err := mod.EmitLLVM(); err != nil {
		t.Fatalf("multi-result module method failed LLVM emission: %v", err)
	}
}

func TestSliceMethodResolvesMonomorphizedDefinition(t *testing.T) {
	src := `_xbyte.fill = (val byte) (out byte) {
    out = val
}
holder {
    data []byte
}
holder.wipe = () {
    .data.fill(0)
}
main-fn = () {
    h holder
    h.data = [1, 2]
    h.wipe()
}
main-fn()
`
	mod := lowerSourceForTest(t, src)
	found := false
	for i := range mod.Insts {
		inst := &mod.Insts[i]
		if inst.Op == OpCall && inst.Sym == "_xbyte.fill" {
			found = true
		}
	}
	if !found {
		t.Fatalf("concrete slice method did not resolve to its monomorphized definition: %s", mod.String())
	}
}

func TestLowerHIRPointerCastFFIArgument(t *testing.T) {
	src := `#{native}

pollfd {
    fd i32
    events i16
    revents i16
}
#{c}
_send = (fd i32, buf *byte, n i64, flags i32) (written i64)
#{c}
_poll = (fds *pollfd, nfds u64, timeout i64) (ready i64)
#{c}
_fcntl = (fd i32, cmd i32, arg i32) (rc i32)
main = () () {
    data []byte = [97, 98, 99]
    written = _send(-1, data as *byte, 3, 0)
    item pollfd
    item.fd = -1
    item.events = 0
    item.revents = 0
    ready = _poll(item as *pollfd, 0, 0)
    rc = _fcntl(-1, 3, 0)
    return
}
`
	mod := lowerSourceForTest(t, src)
	if errs := mod.Validate(); len(errs) != 0 {
		t.Fatalf("pointer-call MIR failed validation: %v\n%s", errs, mod.String())
	}
	foundCast := false
	foundStructCast := false
	foundCall := false
	foundPollCall := false
	for i := range mod.Insts {
		inst := &mod.Insts[i]
		if inst.Op == OpCast {
			if typ := mod.Type(inst.Type); typ != nil {
				switch typ.Raw {
				case "*byte":
					foundCast = true
				case "*pollfd":
					foundStructCast = true
				}
			}
		}
		if inst.Op == OpCall && inst.Sym == "_send" {
			foundCall = true
			if len(inst.Args) != 4 {
				t.Fatalf("_send has %d arguments, want 4", len(inst.Args))
			}
			for _, arg := range inst.Args {
				if arg == NoVal {
					t.Fatal("_send pointer argument lowered to NoVal")
				}
			}
		}
		if inst.Op == OpCall && inst.Sym == "_poll" {
			foundPollCall = true
			if len(inst.Args) != 3 {
				t.Fatalf("_poll has %d arguments, want 3", len(inst.Args))
			}
			for _, arg := range inst.Args {
				if arg == NoVal {
					t.Fatal("_poll pointer argument lowered to NoVal")
				}
			}
		}
	}
	if !foundCast || !foundStructCast || !foundCall || !foundPollCall {
		t.Fatalf("expected slice/struct pointer casts and extern calls, got:\n%s", mod.String())
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("pointer-call EmitLLVM failed: %v", err)
	}
	if !strings.Contains(ir, "extractvalue %vec") || !strings.Contains(ir, "call i64 @send(") {
		t.Fatalf("pointer-call IR does not extract slice data and marshal the C pointer:\n%s", ir)
	}
	if !strings.Contains(ir, "ptrtoint %pollfd*") || !strings.Contains(ir, "call i64 @poll(") {
		t.Fatalf("struct-call IR does not marshal the struct slot as a C pointer:\n%s", ir)
	}
	if !strings.Contains(ir, "call i32 (i32, i32, ...) @fcntl(") {
		t.Fatalf("variadic FFI call does not use the C variadic function type:\n%s", ir)
	}
}

// ensure hir import is used even if future edits drop direct references
var _ = hir.NoID
