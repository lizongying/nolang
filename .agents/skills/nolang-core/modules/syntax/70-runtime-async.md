# Async, coroutine groups, JS backend

> 视图切分自原 `nolang-syntax/SKILL.md`，正文未改写；索引与加载判据见 [`../m10-syntax.md`](../m10-syntax.md)。

### Concurrency groups: `awy { ... }` + anonymous `co` / `pr` / `th`

`awy { ... }` is the only construct that opens a concurrency group. Inside it,
three anonymous spawn shapes are available, each with **two forms** (call / block):

```no
co worker(ch, 1)     ; same-process cooperative coroutine (-async clone)
co { ch <- 7 }       ; inline coroutine
pr worker(ep, 1)     ; separate OS process (fork + ipc)
pr { ... }           ; inline child process
th worker(ch, 1)     ; real OS thread (pthread, shared memory, native stack)
th { ch <- 7 }       ; inline OS thread
```

`co` / `pr` / `th` have **no result value** and **no user-visible name**. Tasks
exchange results or control through channels (`chan[T]` / `ipc` for cross-process):

```no
worker = (out chan[i64], n i64) {
    out <- n + 1
}

t = () {
    ch chan[i64] = with-cap(2)
    awy {
        co worker(ch, 1)
        co { ch <- 7 }
    }
    ; read both values from ch here
}
```

- 🔴 `co <name> ...` / `th <name> ...` are **disabled** (`c0nm1a1a` / `thfrm1aa`).
  Do not bind a task to a config by name; pass the result through a channel. The
  `coroutine(...)` config struct was **deleted** (the old spelling is now an
  undefined identifier). `th f(...)` targeting a function that declares a return
  value is `thretval`; `co` uses `c0retval`.
- **`th` is a real OS thread** (pthread): same address space, native stack,
  group-tail `pthread_join`. It runs the unified async execution model: each OS
  thread drives its own TLS ready queue, and a `th` target that suspends is
  monomorphized into `-async` with a coroutine state machine, just like `co`.
  Cross-thread wakes route via `%task.owner_sched` back to the waiter's own
  scheduler, so a `co` nested inside `th` stays on that thread (required for
  macOS UI / affine APIs). `chan[T]` is spinlock-protected when a module uses
  `th`, so `co` and `th` can share a channel. `th` is a contextual keyword
  (statement-start only), so existing `th` identifiers keep working; outside
  `awy` it is `thgrp1aa`, non-call/non-block is `thnotcal`.
  End-to-end coverage: `tests/thread-basic.no`, `tests/thread-channel-regressions.no`.
- 🔴 **`th` external variables must be thread-safe or read-only**: allowed
  shared types are `atomic.word`, `sync.mutex`, `sync.rwlock`, `sync.cond`,
  `chan[T]` (a copy still points at the same synchronized state). Captured
  locals of any other type are deep-copied at the spawn boundary and may only be
  read inside `th { ... }`; writing / mutating them (assignment, field/index
  write, mutable method call) is `thcapw01`. Writable module-level globals of
  non-thread-safe types referenced by a `th` block or by a `th f(...)` target
  body or transitively called from a `th` spawn are `thcapg01` (OS threads
  share module storage); read-only module constants pass. Both `th f(...)`
  targets and calls inside `th { ... }` are checked over the transitive
  call-graph closure, so wrapper functions cannot bypass the rule.
- **Per-task timeout**: `#{timeout = <ms>}` is a line annotation placed directly
  above a `co`, `pr` or `th` statement. It writes a deadline at that spawn only;
  the task observes expiry at its own `it.cancelled()` check point (`it` is the
  in-group task context, same layer as `it.id()`; equivalent to
  `async.cancelled()`). Cooperative, not preemptive — the compiler never
  force-cancels or wakes a parked task. Omitting it (or `0`) means no deadline.
  `co` stores the deadline on the task handle; `pr` forks a process and stores it
  in the child's process-local global (the parent only has a pid); `th` stores it
  in the thread's TLS process-deadline slot. Same surface semantics, different
  storage. `it.id()` numbers `co` / `pr` / `th` tasks with one shared counter.
- `run` is no longer a keyword; `awy <handle>` is gone; a bare `{ ... }` block is
  not a group. `co` / `th` outside an `awy { ... }` group is `c0grp1aa` /
  `thgrp1aa`.
- **Colorless.** Write `worker`; the compiler synthesizes `worker-async` and
  retargets the spawn. No `go` keyword, no `-async` suffix in application code.
- **Transitivity.** If a function itself spawns (e.g. `worker` contains
  `awy { co child(...) }`), it is monomorphized into `worker-async` too.
- **Barriers.** Any statement in the group that is not a `co` (plain assignment,
  `print`, loop, `if`, …) awaits all in-flight tasks before it runs.
- **A function body is NOT a group.** Only `awy { ... }` introduces one.
- **Every `co` / `th` is awaited** at group end, including discarded spawns, so no
  task outlives the group. Under the hood this is `KRun`/`KAwait` →
  `OpRun`/`OpAwait` (`co`) or `OpThreadRun`/`OpThreadJoin` (`th`); those are
  lowering artifacts and must not appear in source.
- 🔴 **Spawn hierarchy:** the three shapes are peers inside one `awy { ... }`
  group, but a spawn body cannot derive a heavier execution boundary:
  `co` cannot spawn `th` or `pr` (`c0thnest` / `c0prnest`), and `th` cannot
  spawn `pr` (`thprnest`). Group-tail `pthread_join` / `task-group.wait-all`
  would block the cooperative scheduler that runs a `co`, and `fork` from a
  multithreaded `th` process leaves only the calling thread alive in the child.
  This applies both to nested blocks (`co { ... th ... }`) and to the
  transitively reachable call graph of a call-form target (`co f()` where `f`
  calls `g` which opens its own `awy { ... }` group). Put `th` / `pr` directly
  in the `awy { ... }` group alongside `co` instead.

Cancellation: `cancelled()` remains usable **inside** a coroutine body as a
cooperative self-check. The old `cancel-on-leave` config inserted `cancel` before
the group-tail await and could silently drop tasks that had not been scheduled
yet; it was removed. The group tail now only awaits. `cancel(h)` was removed as
well: with no surface handle there is nothing to cancel, and `cancelled()` is
read-only.

### Suspending channel API (recommended)

Use the suspending `recv()` / `send(v)` pair for channel I/O inside `co` and `th`,
instead of mixing blocking channel operations into an async call graph. Async is
colorless (inferred by the compiler, no `async` keyword): ordinary functions and
straight-line top-level calls that directly invoke these APIs are also inferred
into `-async` clones / a synthetic `__nolang_top-async` root task and run the same
real waiter-chain / timer park, never a polling `_block` bridge:

```no
ch chan[i64] = with-bound(1)
awy {
    th {
        i <- [1..6): {
            s ?bool = ch.send(i)
            s: {
                ok -> { }
                -> { }          ; nil = closed, err = cancelled / uninitialised
            }
        }
        ch.close()
    }
    co {
        !! {
            v ?i64 = ch.recv()
            v: {
                ok -> print('got {it}')
                -> { break }    ; nil = closed and drained
            }
        }
    }
}
```

- `ch.recv()` → `?T` (`ok` = element, `nil` = closed and drained, `err` =
  cancelled / uninitialised); parks the coroutine on `CoroParkChan` when empty.
- `ch.send(v)` → `?bool` (`ok` = enqueued, `nil` = closed, `err` = cancelled);
  parks on `CoroParkChanSend` when a bounded channel is full, woken by `recv`
  / `close` via `%chancb.send_waiters`.
- `ch.recv-timeout(ms)` → `?T` uses a scheduler timer park (`CoroParkChanTimeout`,
  `@nolang_timer_pump`) inside coroutines, so no 1ms polling is needed; a
  channel wake cancels the pending timer node.
- `ch.try-recv()` is deprecated (`wysk312n` HINT → use `recv()`); a busy-wait
  loop with no suspension point reports `trypol01` WARNING. Blocking channel
  operations in an async context (`<- ch`, `ch <- v`) report `asychblk` ERROR,
  checked over the transitive call graph from `co` / `th` spawn roots so wrapper
  functions cannot bypass it. `ch.recv-timeout(ms)` is suspending and whitelisted.
- End-to-end coverage: `tests/async-chan-api.no`, `tests/async-chan-callers.no`.

### Multi-channel receive (`<- c1 | c2 | ...`, two-layer dispatch)

`i <- c1 | c2 | c3: { ... }` (and the receive-sugar form
`<- c1 | c2 | c3: { ... }`) waits for **any** of the listed channels to become
ready and loops until **all** of them are closed, drained, and have reported
their nil status once. There is no `select` keyword — `select` is a plain
identifier. Single-channel receive is one-layer only: `i <- ch: { ok / nil / err }`
(or the element form). Channel arms like `ch -> { ... }` are rejected with
`slctch01` when there is only one source channel.

Dispatch has **two layers**:

1. **Layer 1 — channel selection.** The subject is the selected channel itself
   (`chan[T]`); arms are channel names (`URLS -> { ... }`, `URLS2 -> { ... }`).
   Both the loop variable `i` and `it` are that channel handle. All source
   channels must share the same element type `T`.
2. **Layer 2 — receive status.** Inside a channel arm, bare
   `ok -> ...` / `nil -> ...` / `err -> ...` arms match the receive status
   `?T` of that channel. The compiler rewrites this body into a match on a
   synthetic `<selected channel>.try-recv()` call (no deprecation hint).

```no
i <- URLS | URLS2 | URLS3: {
    URLS -> {
        ok -> print('URLS: {i}')   ; i and it are the received element
        nil -> print('URLS closed') ; closed+drained channel: reported once
        err -> print('URLS error')  ; zero handle / timeout / cancelled
    }

    URLS2 -> {
        ok -> print('URLS2: {it}')
        nil -> _
        err -> _
    }

    -> _
}

; shorthand: explicit `i: { ... }` subject, or receive-sugar without `i`
<- URLS | URLS2: {
    URLS -> { ok -> print('{it}') }
    -> _
}
```

- In the `ok` arm `it` is the received element; if the outer loop binds a
  variable (`i <- ...`), `i` is also bound to that element inside the `ok`
  arm. In `nil` / `err` arms `i` still refers to the selected channel handle.
- A closed+drained channel is selected **once** to run its `nil` arm, then
  retired via a loop-local mask and never selected again; when every channel
  has retired the loop ends.
- Writing `ok ->` / `nil ->` / `err ->` directly at layer 1 is a parse error
  `slctarm1`: *"'ok ->' cannot be a first-level arm of a multi-channel receive:
  first select the source channel; use 'URLS -> { ... }' / 'URLS2 -> { ... }'
  branches, then match ok/nil/err inside the channel branch"*. This keeps the
  single-channel three-state loop (`i <- ch: { ok / nil / err }`, where `i` is
  `?T` and `it` is the element) unambiguous.
- Single-channel receive must not use channel arms: `i <- c1: { c1 -> { ... } }`
  (and `<- c1: { c1 -> ... }` / explicit `i: { c1 -> ... }`) is a parse error
  `slctch01`: *"single-channel receive does not support channel arms ('c1 ->'):
  there is no source-selection level; match ok/nil/err directly (or use the
  element form)"*.
- Runtime: `OpChanSelectRecv` / `CoroParkChanSelect`, backed by
  `nolang_chan_select_try_park` (coroutine park + wake via
  `nolang_chan_wake_select`) and `nolang_chan_select_block` (non-coroutine
  blocking). A global rotating counter (`@nolang_sel_rot`) spreads selection
  across ready channels; `@nolang_sel_lock` guards wait slots (lock order:
  channel → sel → sched). LLVM backend only; JS/WASM unsupported (`chbkn001`).
- `no fmt` preserves both the bare shorthand form and the sugar form without
  expanding bare arms into `i: { ... }`; nested status arms follow the normal
  match-arm spacing (one blank line between arms).
- End-to-end coverage: `tests/select.no`; unit coverage:
  `src/parser/chan_select_test.go`, `src/fmt/chan_select_test.go`,
  `src/mir/chan_select_test.go`.

### JS Backend

Nolang supports compiling `.no` source directly to JavaScript via the `--js` flag, bypassing the LLVM toolchain entirely. The JS backend uses **type erasure** — all Nolang type annotations (`int`/`str`/`bool`/`vec[T]`/`[N]T`/`?T`) are dropped in JS output; only runtime behavior is generated.

#### Build & Run

```bash
# Compile to JS (output: dist/<name>.js)
no build --js main.no

# Compile with explicit output path
no build --js -o app.js main.no

# Browser mode: generate JS + HTML wrapper
no build --js --browser main.no
# Output: dist/<name>.js and dist/<name>.html

# Run compiled JS with node
no run --js main.no

# Build browser JS + HTML and open in default browser
no run --js --browser main.no
```

#### Platform Annotations for JS

Two additional platform keys are available for the JS backend:

| Key | Matches |
| --- | --- |
| `#{js}` | JS backend only (both Node.js and browser) |
| `#{js-browser}` | Browser mode only (with `--browser`) |

```no
; JS-only declaration — excluded on native (LLVM) builds
#{js}
js-helper = () {
    print('JS only code')
}

; Browser-only code — excluded in Node.js and native builds
#{js-browser}
print('running in browser mode')

; Native-only code — excluded in JS builds
#{mac-arm64}
print('running on macOS ARM64')
```

#### JS Standard Library Modules

The `src/js/` directory provides JS-backend-specific modules. All carry the `#{js}` platform annotation and are only compiled under the JS backend:

| Module | Description |
| --- | --- |
| `js/dom` | DOM operations (create-element, query-selector, set-text, set-style, append-child, etc.) |
| `js/canvas` | Canvas 2D drawing (fill-rect, stroke, begin-path, move-to, line-to, fill, etc.) |
| `js/events` | Event handling (on-click, on-load) |
| `js/storage` | localStorage (set-item, get-item, remove-item, clear) |
| `js/fetch` | Fetch API async (fetch.async, fetch.json-async) |
| `js/console-log` | console.log wrapper |
| `js/fs-read-file` | Node.js fs.readFileSync wrapper |
| `js/fs-write-file` | Node.js fs.writeFileSync wrapper |
| `js/http-fetch` | fetch API wrapper (Node 18+ / browser) |
| `js/process-exit` | process.exit wrapper |
| `js/location` | Location API (href, search, path, host, redirect) |
| `js/history` | History API (back, forward, push, length) |
| `js/animation` | Animation frames (request-frame, cancel-frame) |

Usage:

```no
# js/canvas
# js/dom
# js/events
# js/storage

heading = dom.create-element('h2')
heading.set-text('Hello from Nolang!')
body = dom.body()
body.append-child(heading)

btn = dom.create-element('button')
btn.set-text('Click me')
body.append-child(btn)
events.on-click(btn, () {
    print('button was clicked!')
})

storage.set-item('greeting', 'Hello from localStorage')
g = storage.get-item('greeting')
print('stored:', g)
```

#### Builtin Function Mapping

| Nolang | JavaScript |
| --- | --- |
| `print(x)` | `console.log(x)` |
| `eprint(x)` | `console.error(x)` |
| `format(...)` | String concatenation |
| `len(x)` | `x.length` |
| `with-len(n)` | `new Array(n)` |

#### Browser Mode

When using `--browser`, the compiler generates an HTML wrapper that:
- References the JS file via `<script>` tag
- Provides a `#nolang-output` div where `print()` output is redirected
- Includes a simple styled page layout

The HTML template is defined in `src/build/js/html_wrapper.go`.
