package mir

import (
	"strings"
	"testing"
)

// chanDeepFreeStrSrc sends an owned str into a channel and lets the channel go
// out of scope. emitChanSend deep-clones the payload into the ring, so dropping
// a non-empty channel must release every queued clone. Before C1 the generic
// @nolang_chan_free freed only the ring buffer and leaked each clone (LSan:
// 660 bytes for 4 sends).
const chanDeepFreeStrSrc = `
fill = () {
    c chan[str] = with-cap(4)
    c <- 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
    c <- 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
    print(c.len())
}

fill()
`

// chanDeepFreeScalarSrc is the control: a chan[i64] ring owns no per-element
// heap, so its drop must stay the generic @nolang_chan_free. Without this half
// the deep-free test would pass even if every channel were routed through it.
const chanDeepFreeScalarSrc = `
fill = () {
    c chan[i64] = with-cap(4)
    c <- 1
    c <- 2
    print(c.len())
}

fill()
`

// TestTypeOwnsHeapIncludesChan pins the DROP-side ownership decision. A channel
// local owns its %chancb and ring, so insertDrops must give it a scope-exit
// drop; without this LSan saw the 56-byte control block leak on every exit.
// It deliberately does NOT go through ClassifyOwnership (Type.Owned), which
// would also change binding aliasing and make borrowed chan PARAMETERS free the
// caller's handle.
func TestTypeOwnsHeapIncludesChan(t *testing.T) {
	m := &Module{}
	if got := m.typeOwnsHeap(&Type{Raw: "chan[str]", Kind: KindChan}); !got {
		t.Fatalf("typeOwnsHeap(chan[str]) = false, want true")
	}
}

func TestChanDropOfStrFreesQueuedElements(t *testing.T) {
	ir := mustEmit(t, chanDeepFreeStrSrc)

	if !strings.Contains(ir, "define void @__nolang_chan_free_") {
		t.Fatalf("no channel element-free helper was emitted for chan[str]")
	}
	if !strings.Contains(ir, "call void @__nolang_chan_free_") {
		t.Fatalf("the chan[str] drop does not call the element-free helper")
	}
	// The helper must walk the ring (head + i, with wrap) and release each
	// str descriptor, then free the ring buffer itself.
	for _, want := range []string{
		"call void @str_free(%str-long", // per-element destructor
		"call void @nolang_free(i8*",    // then the ring buffer
	} {
		if !strings.Contains(ir, want) {
			t.Errorf("channel element-free helper is missing %q", want)
		}
	}
}

// TestChanDropFailsLoudWithWaiters pins R5's chosen trade-off. A parked task
// keeps a RAW i64 channel handle in its frame and, on resume, re-enters
// @nolang_chan_ready on that handle (codegen_coro.go:189). Detaching the waiter
// chain before freeing the control block would therefore hand the task a
// dangling handle; keeping the block alive until every waiter resumes needs a
// refcounted ABI, which is well beyond a local drop fix. The safe behaviour is
// to detect a non-empty waiter chain and abort loudly (never a silent UAF).
// This must hold for BOTH the generic free and the C1 element-free helper.
func TestChanDropFailsLoudWithWaiters(t *testing.T) {
	for _, src := range []string{chanDeepFreeStrSrc, chanDeepFreeScalarSrc} {
		ir := mustEmit(t, src)
		start := strings.Index(ir, "define void @nolang_chan_free(")
		if start < 0 {
			t.Fatal("no @nolang_chan_free definition")
		}
		fn := ir[start:]
		if end := strings.Index(fn, "\n}"); end >= 0 {
			fn = fn[:end]
		}
		if !strings.Contains(fn, "call void @nolang_deadlock_abort()") {
			t.Error("the channel free no longer fails loudly on a non-empty waiter chain")
		}
		if !strings.Contains(fn, "i32 0, i32 6") {
			t.Error("the channel free no longer reads the waiters field")
		}
	}

	// The str helper must carry the same guard.
	ir := mustEmit(t, chanDeepFreeStrSrc)
	start := strings.Index(ir, "define void @__nolang_chan_free_")
	if start < 0 {
		t.Fatal("no channel element-free helper")
	}
	fn := ir[start:]
	if end := strings.Index(fn, "\n}"); end >= 0 {
		fn = fn[:end]
	}
	if !strings.Contains(fn, "call void @nolang_deadlock_abort()") {
		t.Error("the channel element-free helper dropped the waiter fail-loud guard")
	}
}

func TestChanDropOfScalarStaysShallow(t *testing.T) {
	ir := mustEmit(t, chanDeepFreeScalarSrc)
	if strings.Contains(ir, "@__nolang_chan_free_") {
		t.Errorf("a scalar channel drop was routed through the element-free helper")
	}
	if !strings.Contains(ir, "call void @nolang_chan_free(") {
		t.Errorf("a scalar channel drop no longer uses @nolang_chan_free")
	}
}
