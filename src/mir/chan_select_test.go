package mir

import (
	"strings"
	"testing"
)

// The select loop variable is the SELECTED CHANNEL handle, borrowed from the
// channel arguments. There must be exactly one channel drop per owned channel
// binding — the selected handle must not be dropped as a second owner.
const chanSelectSrc = `main = () {
    c1 chan[str] = with-cap(4)
    c2 chan[str] = with-cap(4)
    c1 <- 'a'
    c2 <- 'b'
    c1.close()
    c2.close()
    i <- c1 | c2: {
        c1 -> {
            v ?str = it.try-recv()
            v: {
                ok -> print(it)

                -> _
            }
        }

        c2 -> {
            v ?str = it.try-recv()
            v: {
                ok -> print(it)

                -> _
            }
        }

        -> _
    }
}
`

func TestChanSelectLoweringAndOwnership(t *testing.T) {
	mod := lowerForTest(t, chanSelectSrc)
	f := mustFunc(t, mod, "main")

	sels := 0
	for _, bid := range f.Blocks {
		for _, iid := range mod.Block(bid).Insts {
			inst := mod.Inst(iid)
			if inst.Op == OpChanSelectRecv {
				sels++
				if len(inst.Args) != 2 {
					t.Errorf("OpChanSelectRecv has %d args, want 2", len(inst.Args))
				}
			}
		}
	}
	if sels != 1 {
		t.Fatalf("want one OpChanSelectRecv, got %d", sels)
	}

	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	for _, want := range []string{
		"define i64 @nolang_chan_select_ready(",
		"define i1 @nolang_chan_select_try_park(",
		"define void @nolang_chan_wake_select(",
		"define i64 @nolang_chan_select_block(",
	} {
		if !strings.Contains(ir, want) {
			t.Errorf("missing runtime definition %q", want)
		}
	}
	// Only the two owning channel locals (c1, c2) may be freed. A drop of the
	// borrowed selected handle would double-free the control block.
	start := strings.Index(ir, "define void @_nolang_main()")
	if start < 0 {
		t.Fatal("define void @_nolang_main() not found")
	}
	end := strings.Index(ir[start:], "\n}")
	if end < 0 {
		t.Fatal("unterminated main")
	}
	body := ir[start : start+end]
	if got := strings.Count(body, "call void @__nolang_chan_free_"); got != 2 {
		t.Errorf("_nolang_main has %d channel drops, want 2 (one per owning local)", got)
	}
	if !strings.Contains(body, "shl i64 %chselr.") {
		t.Error("select handle indexing must scale the selected index by 8 bytes")
	}
}

const chanSelectCoroSrc = `_C1 chan[i64]
_C2 chan[i64]

consume = () {
    total = 0
    i <- _C1 | _C2: {
        _C1 -> {
            v ?i64 = it.try-recv()
            v: {
                ok -> {
                    total = it
                }
                -> _
            }
        }
        _C2 -> {
            v ?i64 = it.try-recv()
            v: {
                ok -> {
                    total = it
                }
                -> _
            }
        }
        -> _
    }
    total = total
}

produce = () {
    _C1 <- 1
    _C2 <- 2
    _C1.close()
    _C2.close()
}

group = () {
    c1 chan[i64] = with-cap(0)
    c2 chan[i64] = with-cap(0)
    _C1 = c1
    _C2 = c2
    awy {
        co consume()
        co produce()
    }
}

group()
`

func TestChanSelectCoroutinePark(t *testing.T) {
	mod := lowerForTest(t, chanSelectCoroSrc)
	f := mustFunc(t, mod, "consume-async")
	if !f.IsCoro || f.Coro == nil {
		t.Fatalf("select consumer must be a coroutine; IsCoro=%v", f.IsCoro)
	}
	parks := 0
	for _, p := range f.Coro.Parks {
		if p.Kind == CoroParkChanSelect {
			parks++
			if len(p.Handles) != 2 {
				t.Errorf("CoroParkChanSelect has %d handles, want 2", len(p.Handles))
			}
			if p.Resume == p.Cont {
				t.Errorf("select park resume must be the park block, not the continuation")
			}
		}
	}
	if parks == 0 {
		t.Fatal("no CoroParkChanSelect park generated")
	}
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	if !strings.Contains(ir, "call i1 @nolang_chan_select_try_park(") {
		t.Error("coroutine select park did not emit try_park")
	}
	if !strings.Contains(ir, "call void @nolang_chan_wake_select(i8* %raw)") {
		t.Error("chan_wake did not wake select parks")
	}
}
