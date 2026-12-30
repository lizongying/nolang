package mir

import (
	"fmt"
	"strings"
)

// taskAllocSize is sizeof(%task): 104 bytes for both builds. Field 13
// (owner_sched) carries the spawning thread's %sched* under `th` and is null
// otherwise; field 14 (chan_next) is the channel waiter-chain link, kept
// separate from field 6 (next, the ready-queue link) so a timer wake cannot
// corrupt the ready queue through a channel waiter chain.
func (c *codegen) taskAllocSize() int {
	return 104
}

// emitTaskOwnerSched writes %task field 13 immediately after task allocation,
// while @nolang_current_task is still the spawning context. Nulling is not an
// option: @nolang_rc_alloc does not zero memory, and @nolang_async_enqueue
// reads this field to route cross-thread wake-ups.
func (c *codegen) emitTaskOwnerSched(taskT string, current bool) {
	c.loadSeq++
	og := fmt.Sprintf("%%task.owner.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 13\n", og, taskT)
	owner := "null"
	if current && c.usesThreads {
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

; @nolang_async_enqueue_to_locked(%sched* %s, i8* %task): append to the queue
; of %s with @nolang_sched_lock already held. The queue holds its own
; reference, released by @nolang_async_drain_until.
define void @nolang_async_enqueue_to_locked(%sched* %s, i8* %task) {
entry:
  %nulltask = icmp eq i8* %task, null
  br i1 %nulltask, label %out, label %live
live:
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
  br label %out
out:
  ret void
}

; @nolang_async_enqueue_locked(i8* %task): route and enqueue with the sched
; lock already held (used by @nolang_timer_pump).
define void @nolang_async_enqueue_locked(i8* %task) {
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
  call void @nolang_async_enqueue_to_locked(%sched* %sp, i8* %task)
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
  call void @nolang_sched_lock_acquire()
  call void @nolang_timer_cancel(i8* %task)
  call void @nolang_async_enqueue_locked(i8* %task)
  call void @nolang_sched_lock_release()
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

// emitTimerParkRuntime emits the scheduler's timer chain used by coroutines
// parked in `ch.recv-timeout(ms)`. Each node is { task*, deadline_ms, next* }
// linked off @nolang_timer_head. A channel wake-up goes through
// @nolang_async_enqueue, which cancels the task's timer node under
// @nolang_sched_lock; @nolang_timer_pump (called at the top of every
// @nolang_async_drain_until iteration) fires expired nodes and enqueues their
// tasks. Lock order stays chan_lock -> sched_lock.
func (c *codegen) emitTimerParkRuntime(b *strings.Builder) {
	c.decl("declare i8* @malloc(i64)")
	lockAcq, lockRel := "", ""
	if c.usesThreads {
		lockAcq = "  call void @nolang_sched_lock_acquire()\n"
		lockRel = "  call void @nolang_sched_lock_release()\n"
	}
	if !c.usesThreads {
		b.WriteString(`; Plain modules have no sched spinlock; the "locked" route is just the
; ordinary enqueue.
define void @nolang_async_enqueue_locked(i8* %task) {
entry:
  call void @nolang_async_enqueue(i8* %task)
  ret void
}

`)
	}
	fmt.Fprintf(b, `@nolang_timer_head = global i8* null

; @nolang_timer_cancel(task): unlink and free every timer node of task.
; Caller holds @nolang_sched_lock when threads are enabled.
define void @nolang_timer_cancel(i8* %%task) {
entry:
  %%tn = icmp eq i8* %%task, null
  br i1 %%tn, label %%out, label %%init
init:
  %%pp = alloca i8**
  store i8** @nolang_timer_head, i8*** %%pp
  br label %%loop
loop:
  %%ppv = load i8**, i8*** %%pp
  %%cur = load i8*, i8** %%ppv
  %%cn = icmp eq i8* %%cur, null
  br i1 %%cn, label %%out, label %%body
body:
  %%np = bitcast i8* %%cur to { i8*, i64, i8* }*
  %%tg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 0
  %%t = load i8*, i8** %%tg
  %%eq = icmp eq i8* %%t, %%task
  %%xg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 2
  %%nx = load i8*, i8** %%xg
  br i1 %%eq, label %%rm, label %%adv
rm:
  store i8* %%nx, i8** %%ppv
  call void @nolang_free(i8* %%cur)
  br label %%loop
adv:
  store i8** %%xg, i8*** %%pp
  br label %%loop
out:
  ret void
}

; @nolang_timer_register(ms): register an absolute deadline for the running
; task. Called from @nolang_chan_try_park_timeout while the channel lock is
; held, so the deadline is published before the task can be woken.
define void @nolang_timer_register(i64 %%ms) {
entry:
  %%task = load i8*, i8** @nolang_current_task
  %%tn = icmp eq i8* %%task, null
  br i1 %%tn, label %%out, label %%reg
reg:
  %%now = call i64 @nolang.now_ms()
  %%sum = add i64 %%now, %%ms
  %%pos = icmp sgt i64 %%ms, 0
  %%dl = select i1 %%pos, i64 %%sum, i64 %%now
  %%raw = call i8* @malloc(i64 24)
  %%np = bitcast i8* %%raw to { i8*, i64, i8* }*
  %%tg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 0
  store i8* %%task, i8** %%tg
  %%dg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 1
  store i64 %%dl, i64* %%dg
  ; Publish the absolute deadline on the task as well: @nolang_deadline_expired
  ; is what @nolang_chan_try_park_timeout consults when the timer fires and the
  ; coroutine re-runs its park block. Without this store, the timer wakes the
  ; task but the park re-registers a fresh deadline forever (deadlock).
  %%tt = bitcast i8* %%task to %%task*
  %%tdg = getelementptr inbounds %%task, %%task* %%tt, i32 0, i32 11
  store i64 %%dl, i64* %%tdg
%s  %%head = load i8*, i8** @nolang_timer_head
  %%xg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 2
  store i8* %%head, i8** %%xg
  store i8* %%raw, i8** @nolang_timer_head
%s  br label %%out
out:
  ret void
}

; @nolang_timer_pump() -> i1: enqueue every task whose timer expired.
; Returns true if at least one task was fired, so @nolang_async_drain_until
; re-checks the ready queue before declaring a deadlock.
define i1 @nolang_timer_pump() {
entry:
%s  %%now = call i64 @nolang.now_ms()
  %%pp = alloca i8**
  store i8** @nolang_timer_head, i8*** %%pp
  br label %%loop
loop:
  %%fired = phi i1 [ false, %%entry ], [ true, %%fire ], [ %%fired, %%adv ]
  %%ppv = load i8**, i8*** %%pp
  %%cur = load i8*, i8** %%ppv
  %%cn = icmp eq i8* %%cur, null
  br i1 %%cn, label %%done, label %%body
body:
  %%np = bitcast i8* %%cur to { i8*, i64, i8* }*
  %%dg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 1
  %%dl = load i64, i64* %%dg
  %%exp = icmp sle i64 %%dl, %%now
  %%tg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 0
  %%t = load i8*, i8** %%tg
  %%xg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %%np, i32 0, i32 2
  %%nx = load i8*, i8** %%xg
  br i1 %%exp, label %%fire, label %%adv
fire:
  store i8* %%nx, i8** %%ppv
  call void @nolang_free(i8* %%cur)
  call void @nolang_async_enqueue_locked(i8* %%t)
  br label %%loop
adv:
  store i8** %%xg, i8*** %%pp
  br label %%loop
done:
%s  ret i1 %%fired
}
`, lockAcq, lockRel, lockAcq, lockRel)

	// @nolang_timer_sleep_until_next() -> i1: when the ready queue is empty but
	// timer parks are pending, sleep until the earliest deadline instead of
	// declaring a deadlock. Without this, a coroutine parked on
	// recv-timeout(ms) with ms > 0 deadlocks on the very first drain iteration
	// (the deadline has not elapsed yet and the ready queue is empty).
	// Returns true if it slept / a timer is pending, false if no timer exists.
	b.WriteString(`
define i1 @nolang_timer_sleep_until_next(i64 %cap_ms) {
entry:
  %head = load i8*, i8** @nolang_timer_head
  %none = icmp eq i8* %head, null
  br i1 %none, label %false, label %init
init:
  %pp = alloca i8**
  store i8** @nolang_timer_head, i8*** %pp
  %minp = alloca i64
  store i64 9223372036854775807, i64* %minp
  br label %loop
loop:
  %ppv = load i8**, i8*** %pp
  %cur = load i8*, i8** %ppv
  %cn = icmp eq i8* %cur, null
  br i1 %cn, label %sleep, label %body
body:
  %np = bitcast i8* %cur to { i8*, i64, i8* }*
  %dg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %np, i32 0, i32 1
  %dl = load i64, i64* %dg
  %mv = load i64, i64* %minp
  %lt = icmp slt i64 %dl, %mv
  %nv = select i1 %lt, i64 %dl, i64 %mv
  store i64 %nv, i64* %minp
  %xg = getelementptr inbounds { i8*, i64, i8* }, { i8*, i64, i8* }* %np, i32 0, i32 2
  store i8** %xg, i8*** %pp
  br label %loop
sleep:
  %now = call i64 @nolang.now_ms()
  %dl2 = load i64, i64* %minp
  %delta = sub i64 %dl2, %now
  %capped = icmp sgt i64 %cap_ms, 0
  %cd = select i1 %capped, i64 %cap_ms, i64 %delta
  %md = select i1 %capped, i64 %cd, i64 %delta
  %small = icmp slt i64 %delta, %md
  %sleepms = select i1 %small, i64 %delta, i64 %md
  %pos = icmp sgt i64 %sleepms, 0
  br i1 %pos, label %nap, label %true
nap:
  %sec = sdiv i64 %sleepms, 1000
  %rem = srem i64 %sleepms, 1000
  %nsec = mul i64 %rem, 1000000
  %ts = alloca [16 x i8]
  %ts.ptr = bitcast [16 x i8]* %ts to i8*
  %ts.i64 = bitcast [16 x i8]* %ts to i64*
  store i64 %sec, i64* %ts.i64
  %ts.nsec = getelementptr i64, i64* %ts.i64, i64 1
  store i64 %nsec, i64* %ts.nsec
  %sl = call i32 @nanosleep(i8* %ts.ptr, i8* null)
  br label %true
true:
  ret i1 true
false:
  ret i1 false
}
`)
}
