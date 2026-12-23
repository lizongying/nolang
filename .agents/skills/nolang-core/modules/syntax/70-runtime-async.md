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
  group-tail `pthread_join`. Unlike `co`, its target is NOT monomorphized into
  `-async` and has no coroutine state machine. `chan[T]` is spinlock-protected
  when a module uses `th`, so `co` and `th` can share a channel. `th` is a
  contextual keyword (statement-start only), so existing `th` identifiers keep
  working; outside `awy` it is `thgrp1aa`, non-call/non-block is `thnotcal`.
  End-to-end coverage: `tests/thread-basic.no`.
- 🔴 **`th` external variables must be thread-safe or read-only**: allowed
  shared types are `atomic.word`, `sync.mutex`, `sync.rwlock`, `sync.cond`,
  `chan[T]` (a copy still points at the same synchronized state). Captured
  locals of any other type are deep-copied at the spawn boundary and may only be
  read inside `th { ... }`; writing / mutating them (assignment, field/index
  write, mutable method call) is `thcapw01`. Writable module-level globals of
  non-thread-safe types referenced by a `th` block or by a `th f(...)` target
  body are `thcapg01` (OS threads share module storage); read-only module
  constants pass. Direct target body only, no transitive closure (same scope as
  the spawn-hierarchy check).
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
  This applies both to nested blocks (`co { ... th ... }`) and to the body of a
  call-form target (`co f()` where `f` opens its own `awy { ... }` group). Put
  `th` / `pr` directly in the `awy { ... }` group alongside `co` instead.

Cancellation: `cancelled()` remains usable **inside** a coroutine body as a
cooperative self-check. The old `cancel-on-leave` config inserted `cancel` before
the group-tail await and could silently drop tasks that had not been scheduled
yet; it was removed. The group tail now only awaits. `cancel(h)` is a low-level
handle operation with no surface handle; application code does not use it.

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
