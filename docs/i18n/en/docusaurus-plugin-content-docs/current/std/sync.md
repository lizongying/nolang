---
sidebar_position: 4.5
---

## Thread Synchronization (Sync)

`std/sync` provides synchronization primitives for memory shared across `th` OS threads:
mutexes (`mutex`), condition variables (`cond`), reader/writer locks (`rwlock`), counting
semaphores (`semaphore`) and one-shot initialization latches (`once`).

All state lives in heap-allocated `atomic.word` cells (see [Atomic Operations](atomic)); the
structs themselves only carry a `[]i64` lifetime anchor and an `i64` address. Passing them to
a `th` procedure or capturing them in `th { ... }` deep-copies the struct, but the address
stays the same, so every thread hits the same synchronization state.

> **Do not use across `pr` processes**: after `fork` only the calling thread survives, so the
> lock state is inconsistent.
>
> **Do not contend on these locks from `co` coroutines**: `co` is single-threaded cooperative
> scheduling; a spinning waiter starves the scheduler. Use `chan[T]` for coroutine cooperation.

### Quick example

```no
# std/sync
# std/atomic

m = sync.new-mutex()
counter = atomic.new(0)

bump = (m sync.mutex, c atomic.word, n i64) {
    i <- [0..n): {
        m.lock()
        v = atomic.load(c)
        nv = v + 1: {
            ok -> it

            -> v
        }
        atomic.store(c, nv)
        m.unlock()
    }
}

awy {
    8 * {
        th bump(m, counter, 1000)
    }
}
print(atomic.load(counter))   ; => 8000
```

### mutex — mutual exclusion lock

A non-reentrant mutex held by at most one thread at a time. Ownership is not checked; the
holder must unlock it.

```no
m = sync.new-mutex()
ok = m.try-lock()    ; try to acquire without waiting; true=acquired, false=held
m.lock()             ; block until acquired
m.unlock()           ; release
```

`lock` probes the state read-only before issuing the CAS (test-and-test-and-set), then backs
off with exponential sleeps after a short busy wait.

### cond — condition variable

Used together with a `mutex` (Mesa semantics: the caller must re-check its predicate in a
loop).

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; release m and wait; reacquires m before returning
}
; consume ready ...
m.unlock()

c.signal()           ; wake one earliest waiter
c.broadcast()        ; wake all current waiters
```

- `cond.wait(m)` first reserves a wait ticket, then releases `m`, waits for the ticket to be
  granted, and finally reacquires `m` before returning.
- `cond.signal()` grants only the earliest ungranted ticket (wakes one waiter);
  `cond.broadcast()` grants all reserved tickets.
- Call `signal` / `broadcast` while holding the same `mutex` to avoid racing with the ticket
  reservation in `wait`.

### rwlock — reader/writer lock

Multiple readers may hold the read lock at once; the write lock is exclusive. Writers are
prioritized: once a writer waits, new readers queue so writers cannot starve. The state word
keeps the reader count in its low 61 bits, bit 61 = writer waiting, bit 62 = writer holds.

```no
rw = sync.new-rwlock()
rw.read-lock()          ; acquire read lock (blocks until acquired)
rw.try-read-lock()      ; try read lock without waiting (returns bool)
rw.read-unlock()        ; release read lock
rw.write-lock()         ; acquire write lock (blocks until all readers leave)
rw.try-write-lock()     ; try write lock without waiting (returns bool)
rw.write-unlock()       ; release write lock
```

### semaphore — counting semaphore

Maintains the number of available permits: `acquire` takes one (blocking when none are
available), `release` returns one. Use it to cap how many threads access a resource at once.

```no
sem = sync.new-semaphore(2)   ; start with 2 permits (negative clamps to 0)
sem.acquire()                 ; take a permit (blocks until acquired)
ok = sem.try-acquire()        ; try to take one without waiting; true=acquired
sem.release()                 ; return a permit and wake waiters
n = sem.count()               ; current number of available permits
```

### once — one-shot initialization latch

When many threads call `do` concurrently, the init callback runs exactly once; the other
callers block until initialization completes. The callback type is the named function type
`once-cb = ()` (no parameters, no results); pass a plain function name.

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; initialization work ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; first call runs init and returns true; later calls return false
done = o.is-done()      ; true=initialization completed
```

- State word: `0` not run, `1` running, `2` done. The thread that wins CAS `0 → 1` runs the
  callback; the rest wait for `== 2`.
- The callback `f` must not recursively call `do` on the same `once` (it would wait on itself).

### See also

- Language-level syntax and `th` thread rules: [Syntax · Async programming](../lang/syntax.md)
- Underlying atomic primitives: [Atomic Operations](atomic)
- End-to-end tests: `tests/sync.no`, `test-std/src/sync.no`
