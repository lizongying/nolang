package mir

import (
	"regexp"
	"strings"
	"testing"
)

// Extract the body of a named `define` function from emitted LLVM IR.
func extractDefineIR(t *testing.T, ir, namePrefix string) string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^define [^\n]*@` + regexp.QuoteMeta(namePrefix) + `[^\n]*\{`)
	loc := re.FindStringIndex(ir)
	if loc == nil {
		t.Fatalf("define %s* not found in IR", namePrefix)
	}
	rest := ir[loc[1]:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("define %s* has no closing brace", namePrefix)
	}
	return rest[:end]
}

func TestThreadMethodTargetPassesSelfAndExactArgs(t *testing.T) {
	const src = `
box {
    n i64
}

box.work = (ch chan[i64]) (self) {
    ch <- .n
}

b box = { n: 10 }
ch chan[i64] = with-cap(2)
awy {
    th b.work(ch)
}
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("emit method th IR: %v", err)
	}
	m := regexp.MustCompile(`call void @box_work\(([^\n]*)\)`).FindStringSubmatch(ir)
	if m == nil {
		t.Fatal("expected a direct call to @box_work from thread wrapper")
	}
	args := strings.Split(m[1], ", ")
	if len(args) != 2 {
		t.Fatalf("@box_work call has %d args (%q), want exactly 2 (self, ch)", len(args), m[1])
	}
	if !strings.HasPrefix(args[0], "%box* ") {
		t.Errorf("arg0 = %q, want %%box* receiver pointer", args[0])
	}
	if strings.Contains(m[1], "result.") {
		t.Errorf("void method call must not pass result pointer: %q", m[1])
	}
}

func TestThreadVoidTargetNoResBufAndExactCall(t *testing.T) {
	const src = `
nop = () {
}

awy {
    th nop()
}
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("emit void th IR: %v", err)
	}
	if !strings.Contains(ir, "call void @nop()") {
		t.Error("thread wrapper must call void @nop() with zero arguments (no dummy result ptr)")
	}
	if strings.Contains(ir, "%arun.resbuf.") {
		t.Error("th spawn must not allocate a heap result buffer (arun.resbuf)")
	}
	for _, line := range strings.Split(ir, "\n") {
		if strings.HasPrefix(line, "define i8* @thread_wrapper") {
			continue
		}
	}
	// No timeout => wrapper must not call now_ms().
	re := regexp.MustCompile(`(?s)define i8\* @thread_wrapper[^\n]*\{\n.*?\n\}`)
	for _, blk := range re.FindAllString(ir, -1) {
		if strings.Contains(blk, "now_ms") {
			t.Error("no-timeout thread wrapper must not call now_ms()")
		}
	}
}

func TestThreadClosureInLoopCapturesIterVar(t *testing.T) {
	const src = `
ch chan[i64] = with-cap(8)
awy {
    i <- [0..4): {
        th { ch <- i }
    }
}
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("emit loop-closure th IR (loop variable capture lost?): %v", err)
	}
	if !strings.Contains(ir, "@pthread_create(") {
		t.Error("loop body th closure must lower to OS thread creation")
	}
}

func TestThreadRuntimeHasAtomicParkAndThreadAwareRecv(t *testing.T) {
	ir, err := lowerSourceForTest(t, threadRunSrc).EmitLLVM()
	if err != nil {
		t.Fatalf("emit thread run: %v", err)
	}
	if !strings.Contains(ir, "define i1 @nolang_chan_try_park(") {
		t.Error("expected atomic nolang_chan_try_park helper")
	}
	if !strings.Contains(ir, "define i1 @nolang_async_wait(") {
		t.Error("expected nolang_async_wait returning i1 (already-done vs linked)")
	}
	if !strings.Contains(ir, "@nolang_in_th_thread = thread_local global i1 false") {
		t.Error("expected TLS @nolang_in_th_thread marker")
	}
	body := extractDefineIR(t, ir, "nolang_chan_recv_block")
	for _, want := range []string{"@nolang_in_th_thread", "@nolang_deadline_expired"} {
		if !strings.Contains(body, want) {
			t.Errorf("nolang_chan_recv_block must reference %s", want)
		}
	}
	deadline := extractDefineIR(t, ir, "nolang_deadline_expired")
	for _, want := range []string{"@nolang_process_deadline_ms", "@nolang_current_task"} {
		if !strings.Contains(deadline, want) {
			t.Errorf("nolang_deadline_expired must reference %s", want)
		}
	}
	// On an OS thread blocked on a channel, it must NOT pump the coroutine queue
	// inside its thread-wait loop. Find the thread-wait loop block via label
	// `thwait` emitted by nolang_chan_recv_block.
	if !strings.Contains(body, "thwait:") {
		t.Fatal("nolang_chan_recv_block missing dedicated thwait: loop")
	}
}

func TestChanLockIsPerChannel(t *testing.T) {
	ir, err := lowerSourceForTest(t, threadRunSrc).EmitLLVM()
	if err != nil {
		t.Fatalf("emit thread run: %v", err)
	}
	if !strings.Contains(ir, "%chancb = type { i64, i64, i64, i64, i8*, i64, i8*, i32, i64, i8* }") {
		t.Error("chancb must carry the per-channel i32 lock field and bounded flag")
	}
	if strings.Contains(ir, "@nolang_chan_lock = global") {
		t.Error("single global @nolang_chan_lock must be gone")
	}
	acq := extractDefineIR(t, ir, "nolang_chan_lock_acquire")
	if !strings.Contains(acq, "i32 7") {
		t.Error("chan lock acquire must spin on control-block field 7")
	}
	if !strings.Contains(acq, "i8* %raw") {
		t.Error("chan lock acquire must take the channel handle")
	}
	// Bounded backpressure changed send's return type to i1 (0 = full); the
	// lock wrapper must still install acquire/release around both return arms.
	if !strings.Contains(ir, "define i1 @nolang_chan_send(") {
		t.Error("nolang_chan_send must return i1 for bounded backpressure")
	}
	send := extractDefineIR(t, ir, "nolang_chan_send(")
	if !strings.Contains(send, "call void @nolang_chan_lock_acquire(i8* %raw)") {
		t.Error("nolang_chan_send must lock its own channel")
	}
	sendBlock := extractDefineIR(t, ir, "nolang_chan_send_block")
	if !strings.Contains(sendBlock, "@nolang_chan_send_timeout_panic()") {
		t.Error("nolang_chan_send_block must fail loudly when a th deadline expires while full")
	}
	// free releases the control block itself, so it must not unlock after free
	free := extractDefineIR(t, ir, "nolang_chan_free")
	if strings.Contains(free, "nolang_chan_lock_acquire") {
		t.Error("nolang_chan_free must not lock (unlock-after-free would write freed memory)")
	}
	// Every %chancb field read by wake_send / free must be initialised by
	// nolang_chan_new; an uninitialised send_waiters (field 9) is poison at -O2
	// and makes clang fold the whole caller to unreachable (SIGTRAP).
	newcb := extractDefineIR(t, ir, "nolang_chan_new(")
	if !strings.Contains(newcb, "getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 9") ||
		!strings.Contains(newcb, "store i8* null, i8** %f9") {
		t.Error("nolang_chan_new must initialise send_waiters (field 9) to null")
	}
}
