---
sidebar_position: 4.6
---

## Atomic Operations (Atomic)

`std/atomic` provides sequentially consistent (`seq_cst`) atomic-word primitives for memory
shared across `th` OS threads. Every primitive lowers directly to LLVM atomic instructions
(`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`) and does not depend on
any external C runtime library.

### atomic.word

```no
word {
    a []i64     ; backing buffer (lifetime anchor; never rewrite or reassign across threads)
    p i64       ; address of the i64 word (ptrtoint encoded, internal to the primitives)
}
```

A `word` can be passed by value to a `th` procedure or captured by `th { ... }`: `a` is
deep-copied, while `p` still points at the same atomic word, so every thread shares the same
64-bit storage cell — no `&x` address-of syntax and no manual `malloc/free` needed.

### API

```no
w = atomic.new(0)                 ; create a single-word atomic object (initial value 0)
v = atomic.load(w)                ; sequentially consistent load
atomic.store(w, 1)                ; sequentially consistent store
old = atomic.swap(w, 2)           ; atomic swap, returns the old value
ok = atomic.compare-exchange(w, expected, desired)  ; CAS: write if equal, return true on success
old = atomic.add(w, 1)            ; atomic add, returns the value before the add
old = atomic.sub(w, 1)            ; atomic subtract, returns the value before the subtract
old = atomic.and(w, mask)         ; atomic bitwise AND, returns the old value
old = atomic.or(w, mask)          ; atomic bitwise OR, returns the old value
old = atomic.xor(w, mask)         ; atomic bitwise XOR, returns the old value
atomic.fence()                    ; sequentially consistent memory fence
```

### Example

```no
# std/atomic

counter = atomic.new(0)

work = (c atomic.word) {
    1000 * {
        _ = atomic.add(c, 1)
    }
}

awy {
    8 * {
        th work(counter)
    }
}
print(atomic.load(counter))   ; => 8000
```

> Atomic words only provide single-word (`i64`) operations. Multi-field invariants or compound
> operations across several atomic words need the `mutex` / `rwlock` / `semaphore` from
> [Thread Synchronization](sync).

### See also

- Language-level `th` thread rules: [Syntax · Async programming](../lang/syntax.md)
- Synchronization primitives: [Thread Synchronization](sync)
- End-to-end tests: `tests/atomic.no`
