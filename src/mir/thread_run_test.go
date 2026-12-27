package mir

import (
	"regexp"
	"strings"
	"testing"
)

// `th` 是同进程 OS 线程：pthread_create + pthread_join，共享内存，组尾 join。
// 与 `co` 不同，它不生成 `-async` 克隆、不进协程状态机；pthread_t 也不是
// 协程 task handle，因此控制流臂里的 `th` 走独立的 TLS 线程 join-set
// （__thread-join-push / @nolang_thjoin_reap），绝不混入协程 join-set。
// 运行期行为（通道通信、共享内存、timeout、it.id()）另由
// tests/thread-basic.no 覆盖。

const threadRunSrc = `
put = (ch chan[i64], v i64) {
    ch <- v
}

g = () {
    ch chan[i64] = with-cap(4)
    awy {
        th put(ch, 7)
        i <- [0..3): {
            th put(ch, i)
        }
    }
    ch.close()
}
g()
`

func TestThreadRunEmitsPthreadRuntime(t *testing.T) {
	ir, err := lowerSourceForTest(t, threadRunSrc).EmitLLVM()
	if err != nil {
		t.Fatalf("emit thread run: %v", err)
	}
	for _, want := range []string{
		"declare i32 @pthread_create(",
		"declare i32 @pthread_join(",
		"declare i32 @sched_yield()",
		"@thread_wrapper.1(i8* %ta_ptr)",
		"call void @put(",
		"@nolang_active_threads_inc()",
		"@nolang_active_threads_dec()",
		"@nolang_process_deadline_ms = thread_local global i64 0",
		"@nolang_current_task = thread_local global",
		"@nolang_thjoin_push(i64 %h)",
		"@nolang_thjoin_reap()",
		"call void @nolang_thjoin_reap()",
		"@nolang_thjoin_h = thread_local global i64* null",
		"declare i8* @realloc(i8*, i64)",
		"@nolang_thjoin_cap = thread_local global i32 0",
	} {
		if !strings.Contains(ir, want) {
			t.Errorf("thread runtime must contain %q", want)
		}
	}
	// The thread join-set grows on demand; it must not fall back to a fixed
	// static table that traps once a group exceeds joinMaxHandles threads.
	if strings.Contains(ir, "@nolang_thjoin_h = thread_local global [") {
		t.Error("thread join-set must grow dynamically, not use a fixed array")
	}
	// 目标函数保持普通调用，不得被改写成 -async 克隆。
	if strings.Contains(ir, "@put-async") {
		t.Error("`th` target must not be monomorphized into a -async coroutine clone")
	}
	// 循环里的 th handle 走线程 join-set，不能 push 进协程 join-set。
	if strings.Contains(ir, "call void @nolang_join_push(") {
		t.Error("`th` handle must not enter the coroutine join-set (@nolang_join_push)")
	}
}

// Regression: the `th` TLS join-set overflow path used to call
// @nolang_join_abort, whose definition is gated on c.usesJoinSet (only set by
// control-flow-arm `co` spawns). A `th` program with no such spawn therefore
// produced an undefined @nolang_join_abort symbol and failed at link time.
func TestThreadRunCallsOnlyDefinedRuntimeHelpers(t *testing.T) {
	// Static `th` groups (no control-flow-arm spawns) set usesThreads but not
	// usesJoinSet; their IR must not reference join-set-only helpers.
	const src = `
ch chan[i64] = with-cap(2)
{
    awy {
        th { ch <- 22 }
    }
}
<- ch: {
    ok -> print(it)
}
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("emit thread run: %v", err)
	}
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^(?:define|declare) [^\n]*@([A-Za-z0-9_.]+)\(`).FindAllStringSubmatch(ir, -1) {
		defined[m[1]] = true
	}
	callRe := regexp.MustCompile(`\bcall\s+[^\n@]*@(nolang_[A-Za-z0-9_.]+)\(`)
	found := 0
	for _, m := range callRe.FindAllStringSubmatch(ir, -1) {
		found++
		if !defined[m[1]] {
			t.Errorf("thread IR calls undefined runtime helper @%s", m[1])
		}
	}
	if found == 0 {
		t.Error("expected thread runtime calls in IR")
	}
}

func TestNoThreadKeepsCoroutineOnlyIR(t *testing.T) {
	const src = `
put = (ch chan[i64], v i64) {
    ch <- v
}
g = () {
    ch chan[i64] = with-cap(2)
    awy {
        i <- [0..3): {
            co put(ch, i)
        }
    }
    ch.close()
}
g()
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("emit co only: %v", err)
	}
	for _, forbidden := range []string{
		"pthread_create", "pthread_join", "nolang_thjoin", "nolang_active_threads",
	} {
		if strings.Contains(ir, forbidden) {
			t.Errorf("program without `th` must not emit %q", forbidden)
		}
	}
	if !strings.Contains(ir, "call void @nolang_join_push(") {
		t.Error("`co` inside group should still use the coroutine join-set")
	}
}
