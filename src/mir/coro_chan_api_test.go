package mir

import "testing"

// coro_chan_api_test.go pins the suspension-point names of the async channel
// API. The builtin survives lowering as an OpCall whose Sym is the DOTTED
// builtin method name (`chan.recv`, `chan.send`, `chan.recv-timeout`), while
// codegen's ForwardFunc uses the hyphenated spelling (`chan-recv`, ...).
// Planning coroutines against the hyphenated spelling silently disabled every
// true wait-chain / timer park and left all channel calls on the polling
// `_block` bridge. This test fails if that name mismatch ever returns.
const coroChanAPISrc = `CH chan[i64] = with-cap(1)
awy {
    co {
        v ?i64 = CH.recv()
        _ = v
    }
    co {
        s ?bool = CH.send(7)
        _ = s
    }
    co {
        v ?i64 = CH.recv-timeout(20)
        _ = v
    }
}
`

func TestChanAPIBuiltinsAreSuspensionPoints(t *testing.T) {
	mod := lowerForTest(t, coroChanAPISrc)
	want := map[string]CoroParkKind{
		"chan.recv":         CoroParkChan,
		"chan.send":         CoroParkChanSend,
		"chan.recv-timeout": CoroParkChanTimeout,
	}
	seen := map[string]bool{}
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
				seen[inst.Sym] = true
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
	for sym := range want {
		if !seen[sym] {
			t.Errorf("expected %s call in lowered MIR", sym)
		}
	}
}
