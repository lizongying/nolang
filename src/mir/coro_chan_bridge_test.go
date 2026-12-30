package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// No caller of a suspending channel API should ever fall back to the polling
// `_block` bridge. Ordinary functions are colored into `-async` clones by
// hir.MonomorphizeGo, and top-level statements are wrapped into a synthetic
// `-async` root task by synthesizeMainForTopLevel. Both paths must land in a
// real coroutine with the matching channel park state.
const chanBridgeSrc = `CH chan[i64] = with-cap(1)

get = () (r ?i64) {
    r = CH.recv()
}
put = (x i64) (r ?bool) {
    r = CH.send(x)
}
wait = () (r ?i64) {
    r = CH.recv-timeout(20)
}

v ?i64 = get()
_ = put(7)
w ?i64 = wait()
top ?i64 = CH.recv()
_ = v
_ = w
_ = top
`

func lowerChanBridgeForTest(t *testing.T, src string) *Module {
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
	hir.MonomorphizeGo(pkg)
	mod, _, diags := LowerHIR(pkg, nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil module; diags=%v", diags)
	}
	return mod
}

func TestSuspendingChanAPINeverUsesBlockBridge(t *testing.T) {
	mod := lowerChanBridgeForTest(t, chanBridgeSrc)
	want := map[string]CoroParkKind{
		"chan.recv":         CoroParkChan,
		"chan.send":         CoroParkChanSend,
		"chan.recv-timeout": CoroParkChanTimeout,
	}
	seen := map[string]bool{}
	checked := 0
	for i := range mod.Funcs {
		f := &mod.Funcs[i]
		if f.ID == NoFunc || f.IsExtern {
			continue
		}
		for _, bid := range f.Blocks {
			for _, iid := range mod.Blocks[bid].Insts {
				inst := mod.Inst(iid)
				if inst == nil || inst.Op != OpCall {
					continue
				}
				kind, ok := want[inst.Sym]
				if !ok {
					continue
				}
				checked++
				seen[inst.Sym] = true
				if f.Name == "main" || f.Name == "_nolang_main" {
					t.Errorf("entry function %s directly calls %s (top-level statements were not wrapped in a coroutine root)", f.Name, inst.Sym)
				}
				if !f.IsCoro || f.Coro == nil {
					t.Errorf("func %s contains %s but was not state-machine planned", f.Name, inst.Sym)
					continue
				}
				found := false
				for _, p := range f.Coro.States {
					if p.Kind == kind {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("func %s contains %s but has no %v park state", f.Name, inst.Sym, kind)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no suspending channel calls found in lowered MIR")
	}
	for sym := range want {
		if !seen[sym] {
			t.Errorf("expected %s call in lowered MIR", sym)
		}
	}
	if _, ok := mod.FuncByName["__nolang_top-async"]; !ok {
		t.Error("missing synthetic __nolang_top-async root task for top-level channel calls")
	}
}

// A user-defined method named `recv` or `send` on a non-channel receiver must
// not be mistaken for a suspending channel builtin and colored into -async.
const nonChanRecvSrc = `sock struct {
    v i64
}
recv = (s sock) (r i64) {
    r = s.v
}
s sock = sock { v: 9 }
x = s.recv()
_ = x
`

func TestSuspendingChanColoringIsTypeDirected(t *testing.T) {
	mod := lowerChanBridgeForTest(t, nonChanRecvSrc)
	for name := range mod.FuncByName {
		if strings.Contains(name, "-async") || strings.Contains(name, "_async") {
			t.Errorf("non-channel recv() was colored into async clone %q", name)
		}
	}
}
