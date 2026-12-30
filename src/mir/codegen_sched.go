package mir

import (
	"fmt"
	"strings"
)

// taskAllocSize is sizeof(%task): 88 bytes normally, 96 with `th` where the
// extra field 13 (owner_sched) carries the spawning thread's %sched*.
func (c *codegen) taskAllocSize() int {
	if c.usesThreads {
		return 96
	}
	return 88
}

// emitTaskOwnerSched writes %task field 13 immediately after task allocation,
// while @nolang_current_task is still the spawning context. Nulling is not an
// option: @nolang_rc_alloc does not zero memory, and @nolang_async_enqueue
// reads this field to route cross-thread wake-ups.
func (c *codegen) emitTaskOwnerSched(taskT string, current bool) {
	if !c.usesThreads {
		return
	}
	c.loadSeq++
	og := fmt.Sprintf("%%task.owner.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 13\n", og, taskT)
	owner := "null"
	if current {
		c.loadSeq++
		sc := fmt.Sprintf("%%task.sched.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%sched* @nolang_sched_current()\n", sc)
		c.loadSeq++
		s8 := fmt.Sprintf("%%task.sched8.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast %%sched* %s to i8*\n", s8, sc)
		owner = s8
	}
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", owner, og)
}

// emitThreadedSchedulerQueues emits the ready-queue helpers for modules that
// contain `th` (c.usesThreads). Unlike the plain module, where the ready queue
// is a single process-global ring, every OS thread here owns its own queue in
// TLS globals (@nolang_ready_q / _cap / _head / _tail).
//
// @nolang_sched_tls caches the ADDRESSES of that thread's four TLS globals in
// a %sched descriptor. A freshly spawned task stores its spawner's %sched* in
// %task field 13 (owner_sched), so when another OS thread wakes it (channel
// send / close, task completion), @nolang_async_enqueue routes the task onto
// the WAITER's own queue instead of stealing the waker's thread. This keeps
// `co` coroutines spawned inside a `th` on that `th`'s OS thread, which is
// required for macOS UI / affine runtime APIs.
//
// @nolang_sched_lock stays a single global spinlock serialising every queue
// and waiter-chain mutation. Lock order is chan_lock -> sched_lock; nothing
// holding sched_lock ever acquires chan_lock.
func (c *codegen) emitThreadedSchedulerQueues(b *strings.Builder) {
	b.WriteString(`define %sched* @nolang_sched_current() {
entry:
  %r = load i1, i1* @nolang_sched_ready
  br i1 %r, label %out, label %init
init:
  %f0 = getelementptr inbounds %sched, %sched* @nolang_sched_tls, i32 0, i32 0
  store i8*** @nolang_ready_q, i8**** %f0
  %f1 = getelementptr inbounds %sched, %sched* @nolang_sched_tls, i32 0, i32 1
  store i32* @nolang_ready_cap, i32** %f1
  %f2 = getelementptr inbounds %sched, %sched* @nolang_sched_tls, i32 0, i32 2
  store i32* @nolang_ready_head, i32** %f2
  %f3 = getelementptr inbounds %sched, %sched* @nolang_sched_tls, i32 0, i32 3
  store i32* @nolang_ready_tail, i32** %f3
  store i1 true, i1* @nolang_sched_ready
  br label %out
out:
  ret %sched* @nolang_sched_tls
}

; @nolang_ready_grow(%sched* %s): double the target thread's queue capacity,
; compacting [head, tail) down to index 0. %s holds pointers to the target's
; TLS globals, so this is safe to call from a different OS thread while holding
; @nolang_sched_lock.
define void @nolang_ready_grow(%sched* %s) {
entry:
  %qpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 0
  %qp = load i8***, i8**** %qpp
  %cpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 1
  %cp = load i32*, i32** %cpp
  %hpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 2
  %hp = load i32*, i32** %hpp
  %tpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 3
  %tp = load i32*, i32** %tpp
  %cap = load i32, i32* %cp
  %is0 = icmp eq i32 %cap, 0
  %dbl = mul i32 %cap, 2
  %newcap = select i1 %is0, i32 256, i32 %dbl
  %nc64 = zext i32 %newcap to i64
  %nbytes = mul i64 %nc64, 8
  %newraw = call i8* @nolang_rc_alloc(i64 %nbytes)
  %newq = bitcast i8* %newraw to i8**
  %head = load i32, i32* %hp
  %tail = load i32, i32* %tp
  %oldq = load i8**, i8*** %qp
  br label %loop
loop:
  %i = phi i32 [ 0, %entry ], [ %i1, %body ]
  %j = phi i32 [ %head, %entry ], [ %j1m, %body ]
  %more = icmp ne i32 %j, %tail
  br i1 %more, label %body, label %done
body:
  %src = getelementptr i8*, i8** %oldq, i32 %j
  %v = load i8*, i8** %src
  %dst = getelementptr i8*, i8** %newq, i32 %i
  store i8* %v, i8** %dst
  %i1 = add i32 %i, 1
  %j1 = add i32 %j, 1
  %j1m = urem i32 %j1, %cap
  br label %loop
done:
  %oldraw = bitcast i8** %oldq to i8*
  store i8** %newq, i8*** %qp
  store i32 %newcap, i32* %cp
  store i32 0, i32* %hp
  store i32 %i, i32* %tp
  call void @nolang_free(i8* %oldraw)
  ret void
}

; @nolang_async_enqueue_to(%sched* %s, i8* %task): append to the queue of %s.
; The queue holds its own reference, released by @nolang_async_drain_until.
define void @nolang_async_enqueue_to(%sched* %s, i8* %task) {
entry:
  %nulltask = icmp eq i8* %task, null
  br i1 %nulltask, label %out, label %live
live:
  call void @nolang_sched_lock_acquire()
  call void @nolang_rc_retain(i8* %task)
  %qpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 0
  %qp = load i8***, i8**** %qpp
  %cpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 1
  %cp = load i32*, i32** %cpp
  %hpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 2
  %hp = load i32*, i32** %hpp
  %tpp = getelementptr inbounds %sched, %sched* %s, i32 0, i32 3
  %tp = load i32*, i32** %tpp
  %cap0 = load i32, i32* %cp
  %uninit = icmp eq i32 %cap0, 0
  br i1 %uninit, label %init, label %chk
init:
  call void @nolang_ready_grow(%sched* %s)
  br label %chk
chk:
  %cap = load i32, i32* %cp
  %tail = load i32, i32* %tp
  %next = add i32 %tail, 1
  %nextmod = urem i32 %next, %cap
  %head = load i32, i32* %hp
  %full = icmp eq i32 %nextmod, %head
  br i1 %full, label %grow, label %store
grow:
  call void @nolang_ready_grow(%sched* %s)
  br label %store
store:
  %cap2 = load i32, i32* %cp
  %tail2 = load i32, i32* %tp
  %q = load i8**, i8*** %qp
  %gep = getelementptr i8*, i8** %q, i32 %tail2
  store i8* %task, i8** %gep
  %next2 = add i32 %tail2, 1
  %mod = urem i32 %next2, %cap2
  store i32 %mod, i32* %tp
  call void @nolang_sched_lock_release()
  br label %out
out:
  ret void
}

; @nolang_async_enqueue(i8* %task): route to the task's owning scheduler.
; A null owner (e.g. a task constructed before its owner is known) uses the
; calling thread's scheduler.
define void @nolang_async_enqueue(i8* %task) {
entry:
  %nulltask = icmp eq i8* %task, null
  br i1 %nulltask, label %out, label %chk
chk:
  %t = bitcast i8* %task to %task*
  %og = getelementptr inbounds %task, %task* %t, i32 0, i32 13
  %owner = load i8*, i8** %og
  %onull = icmp eq i8* %owner, null
  br i1 %onull, label %current, label %useowner
current:
  %s = call %sched* @nolang_sched_current()
  br label %go
useowner:
  %so = bitcast i8* %owner to %sched*
  br label %go
go:
  %sp = phi %sched* [ %s, %current ], [ %so, %useowner ]
	call void @nolang_async_enqueue_to(%sched* %sp, i8* %task)
  br label %out
out:
  ret void
}
`)
}

// threadWrapperForCoro returns the pthread entry point for a `th` whose target
// is a coroutine. Its 16-byte argument pair is { i8* task, i64 deadline_ms }.
// The wrapper publishes this OS thread's %sched as the task's owner_sched,
// enqueues the root task onto its local queue, and drains that queue until the
// root task completes. All `co` tasks spawned by the `th` body stay on this
// thread; cross-thread wake-ups find the task's owner_sched in field 13.
func (c *codegen) threadWrapperForCoro(calleeName string) string {
	if w, ok := c.threadWrappers[calleeName]; ok {
		return w
	}
	c.threadWrapperSeq++
	wname := fmt.Sprintf("thread_wrapper.%d", c.threadWrapperSeq)
	var b strings.Builder
	fmt.Fprintf(&b, "define i8* @%s(i8* %%ta_ptr) {\n", wname)
	b.WriteString(`entry:
  store i1 true, i1* @nolang_in_th_thread
  %ta.typed = bitcast i8* %ta_ptr to { i8*, i64 }*
  %to.gep = getelementptr inbounds { i8*, i64 }, { i8*, i64 }* %ta.typed, i32 0, i32 1
  %to.dl = load i64, i64* %to.gep
  store i64 %to.dl, i64* @nolang_process_deadline_ms
  %args.ptr.gep = getelementptr inbounds { i8*, i64 }, { i8*, i64 }* %ta.typed, i32 0, i32 0
  %task = load i8*, i8** %args.ptr.gep
  %t = bitcast i8* %task to %task*
  %og = getelementptr inbounds %task, %task* %t, i32 0, i32 13
  %s = call %sched* @nolang_sched_current()
  %s8 = bitcast %sched* %s to i8*
  store i8* %s8, i8** %og
  call void @nolang_async_enqueue(i8* %task)
  call void @nolang_async_drain_until(i8* %task)
  call void @nolang_rc_release(i8* %task)
  call void @nolang_free(i8* %ta_ptr)
  call i64 @nolang_active_threads_dec()
  store i1 false, i1* @nolang_in_th_thread
  ret i8* null
}

`)
	c.extraGlobals = append(c.extraGlobals, b.String())
	c.threadWrappers[calleeName] = wname
	return wname
}
