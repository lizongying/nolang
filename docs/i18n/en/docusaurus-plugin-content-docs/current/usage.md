---
sidebar_position: 2
---

# Installation & Usage

## Installation

### Install CLI

One-line install (macOS / Linux / Windows Git Bash) downloads the latest `no` to `$HOME/.local/bin`:

```bash
curl -fsSL https://lizongying.github.io/nolang/install.sh | sh
```

By default this installs the embedded-LLVM build (no separate LLVM / opt / llc needed). For the smaller pure-Go build, use `NO_FLAVOR=plain` together with `no build -cc zig`:

```bash
curl -fsSL https://lizongying.github.io/nolang/install.sh | NO_FLAVOR=plain sh
```

To pin a version or a custom install directory (env vars must reach `sh`, so save the script first):

```bash
curl -fsSL https://lizongying.github.io/nolang/install.sh -o install.sh
NO_VERSION=0.4.28 NO_INSTALL_DIR="$HOME/bin" sh install.sh
```

You can also download the executable manually from [GitHub Releases](https://github.com/lizongying/nolang/releases/latest).

### Install VS Code Extension

Install the Nolang extension from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=lizongying.vscode-nolang) for syntax highlighting, LSP diagnostics, go-to-definition, auto-completion, and more.

## CLI Commands

| Command                                                      | Description             |
| ------------------------------------------------------------ | ----------------------- |
| `no version`                                                 | Print version info      |
| `no init`                                                    | Define the workspace (creates workspace.noml, no package.noml) |
| `no new <name>`                                              | Create a new package under the workspace (subdir + package.noml, registered in workspace.noml) |
| `no fmt [-w] [-d] <file\|dir>`                               | Format source code (dedups/sorts imports, drops unaliased std module imports) |
| `no build [-o <file>] [-cc <s>] [-target <s>] [<file\|dir>]` | Build (output executable) |
| `no run [-cc <s>] [-target <s>] [<package\|dir\|file>]`        | Build and run (package/dir/file) |
| `no test [-cc <s>] [-target <s>] [<file>]`                   | Run tests               |
| `no add <pkg>`                                               | Add dependency          |
| `no remove <pkg>`                                            | Remove dependency       |
| `no update <pkg>`                                            | Update dependency       |
| `no update-all`                                              | Update all dependencies |
| `no list`                                                    | List dependencies       |
| `no sync`                                                    | Sync dependencies       |
| `no install [-u] [<pkg>@<version>]`                          | Install binary          |
| `no uninstall <name>`                                        | Remove binary           |
| `no pack [-o <file>] [<dir\|file.no>]`                       | Package the AST (`<tool>-ast.zip`) |
| `no pub [-o <file>]`                                         | Same as `no pack` (registry upload not implemented) |

## Quick Start

Nolang uses a **single-repo (project), multi-package** layout: the repo root is the workspace (it only has `workspace.noml`), and each package is a subdirectory with its own `package.noml`. `no init` and `no new` are two separate steps:

- `no init` —— defines the workspace in the current directory (creates `workspace.noml` only).
- `no new <name>` —— creates a new package under the current workspace (generates the subdirectory `./<name>/` with its `package.noml`) and registers it in `workspace.noml`.

### Initialize the Workspace and Create a Package

```bash
# 1) Define the workspace at the repo root
no init

# 2) Create a package inside the workspace (auto-registered in workspace.noml)
no new foo

# 3) Enter the package directory
cd foo

# Run directly (auto-build and execute main.no)
no run
```

Add more packages with repeated `no new`:

```bash
no new bar
no new baz
```

`workspace.noml` then looks like:

```noml
{
  foo: '/foo'
  bar: '/bar'
  baz: '/baz'
}
```

> **Path format**: Mapping values in `workspace.noml` use `/` prefix for workspace-relative paths (e.g. `/foo` → `workspaceRoot/foo`). `./`, `../` relative jumps and OS absolute paths (e.g. `/home/user/code/fork`) are also supported for pointing to directories outside the workspace.

`no build` run from the root with no arguments builds all packages in the workspace in parallel.

### Just Initialize the Workspace (no package yet)

```bash
# Define the workspace in the current directory
no init
```

`no init` only creates `workspace.noml` (initially an empty `{}`); it does **not** generate a `package.noml` or `main.no`. If `workspace.noml` already exists, it is left untouched. Packages are created with `no new <name>`.

### Build & Run

```bash
# Build (looks for main.no by default)
no build                    # Build current directory
no build main.no            # Build specific file
no build -o output          # Specify output path
no build -cc zig            # Use Zig compiler
no build -target x86_64-linux-gnu  # Cross-compile (specify target platform)

# Run (build + execute)
no run                      # Build and execute main.no in the current directory
no run foo                  # Run package 'foo' from the workspace (resolves workspace.noml)
no run ./foo                # Run the ./foo directory's main.no
no run main.no              # Run a specific .no file
no run -cc zig
no run -target aarch64-macos-gnu
```

> `no build -v` also writes the raw LLVM IR next to the output path (`<output>.ll`). `no build --shared -o libdemo.dylib main.no` instead exports top-level functions marked `#{cabi='symbol'}` as stable C ABI symbols, links a dynamic library with `-shared -fPIC`, and generates a matching `.h` header next to it (override with `--header`). There is still no `-c` (compile-only) option. For C / C++ / Rust / Go / Java / Python / C# calling into Nolang, see [Calling Nolang From Host Languages](./lang/host-interop).

The `no run` argument is resolved in this order:

1. an existing `.no` file -> run that file directly
2. an existing directory -> run its `main.no`
3. a package name registered in the nearest `workspace.noml` -> run that package's `main.no`

With no argument, it runs `main.no` in the current directory. If the current directory is a workspace root (has `workspace.noml` but no `main.no`), it prompts you to pick a package with `no run <package>`.

### Cross-Compilation Targets

The `-target` parameter format is `<arch>-<os>-<abi>`, supporting the following targets:

| Target triple        | Description    |
| -------------------- | -------------- |
| `x86_64-linux-gnu`   | Linux x86_64   |
| `aarch64-linux-gnu`  | Linux ARM64    |
| `x86_64-macos-gnu`   | macOS x86_64   |
| `aarch64-macos-gnu`  | macOS ARM64    |
| `x86_64-windows-gnu` | Windows x86_64 |

**Automatic platform detection**: `no build`, `no run`, and `no test` automatically detect the current host platform and compile for the native target when `-target` is not specified. No manual target specification needed for daily development:

```bash
no run hello.no          # Run directly on host
no test                  # Run tests on host
no build -target aarch64-linux-gnu   # Only specify when cross-compiling
```

### Compiler Selection

The `-cc` parameter specifies the C compiler backend:

- `clang` (default) — requires LLVM installed
- `zig` — requires Zig installed, suitable for cross-compilation

### Built-in Type Layout (`?T` inline threshold)

A `?T` is laid out **per payload type**: each payload type `T` gets its own
`%option_<key> = { i8 tag, [K x i64] }` (one-byte tag, payload at byte offset 8,
`K = roundUp8(sizeof(T))/8`). A payload that does not fit the threshold is
heap-boxed and word 0 of the payload area holds the pointer.

`--option-payload-inline-threshold=N` sets that threshold, measured over the **whole
option struct** (`1 + 7 + sizeof(T)`):

```bash
no build --option-payload-inline-threshold=1032 main.no   # inline larger payloads
no build --option-payload-inline-threshold=16 main.no     # smallest configurable value
```

| Value | Effect |
| --- | --- |
| default **264** (= 1 + 7 + 256) | `?i64` 16 B, `?str` 24 B, `?txt` (256 B) 264 B inline; anything larger is boxed |
| minimum **16** | only `?i64`-sized payloads stay inline; `?str` (24 B) and up are boxed |
| < 16 | compile error |

Precedence: command line > `NOLANG_OPTION_PAYLOAD_INLINE_THRESHOLD` > `package.noml`'s
`compiler.option-payload-inline-threshold` > the default. The layout's single source of
truth is `src/mir/layout.go`; semantics (which values count as `ok` / `nil` /
`err`) never change — only size and whether the payload is boxed.

## JavaScript Backend

The JS backend (`no build --js` / `no run --js`) compiles `.no` source to
JavaScript (type erasure) for both Node.js and browser targets, supports the
`#{js}` / `#{js-browser}` platform annotations, and can import third-party ESM
packages (`# npm/<pkg>`).

All JS-specific documentation (CLI flags, builtin mappings, the `js/*` standard
library, browser import maps) lives in the dedicated
[JS backend](./lang/js-backend) page; it is not duplicated here.

## Entry Point Rules

- **main.no** — Program entry point
- **lib.no** — Library entry point, exports functions (see [Export documentation](lang/export))
- **All .no files under tests/ directory** — Contains test assertions

## Testing

```bash
# Test all .no files in the tests/ directory
no test

# Run a single test file
no test my-test.no

# Use a specific compiler or target
no test -cc zig
no test -target x86_64-windows-gnu
```

Test notes:

- Test files are placed in the tests/ directory
- Each test file is built independently
- If any test fails, a non-zero exit code is returned

## Install & Uninstall Binaries

### Install

```bash
# Install the package in the current directory
no install

# Force rebuild (update)
no install -u

# Install a specific version from a remote registry
no install pkg-name@1.0

# Update an installed package
no install -u pkg-name@1.0
```

Installation process:

1. Download package source (remote packages) or use current directory (local packages)
2. Auto-execute build
3. Copy binary to `~/no/bin/`
4. Create a symlink in `/usr/local/bin/`

### Uninstall

```bash
no uninstall pkg-name
```

Uninstalling removes the symlink from `/usr/local/bin/` and the binary from `~/no/bin/`.

## Project Configuration

### The noml configuration format

All Nolang configuration files (`package.noml`, `workspace.noml`, `.workspace.noml`, `nolang.lock.noml`, `sum.noml`) use the in-house **noml** (Nolang Markup Language) format, replacing the former JSONC. The rules align with the Nolang language itself:

| Rule | Description |
| --- | --- |
| Top-level object | An object: `{` and `}` each on their own line, one member per line, **no comma separators** (newline separates members) |
| Keys | Bare identifiers by default, following Nolang variable-name rules: start with lowercase letter/digit/underscore, hyphens allowed in the middle, cannot start with a digit (e.g. `link-libs`, `anonymous-fn-type`, `dev-dependencies`); keys that break the rules (paths, URLs, `@scope/pkg`) are written as single-quoted string keys |
| String values | Single-quoted, `\` escapes: `\' \\ \n \t` |
| Booleans | `true` / `false` (all lowercase, like Nolang bool literals) |
| Numbers | Bare literals (kept for lock files, etc.) |
| Arrays | `[`, elements, `,`, `]` may span lines; elements are comma-separated, **trailing commas supported**; empty arrays written `[]` |
| Comments | `;` to end of line (except inside strings) |
| Indentation | Meaningless (readability only; no formatting guarantee) |

`dependencies` / `dev-dependencies` are **string arrays** whose elements are `'key:version'` (version optional, defaults to `*`), for example:

```noml
{
  dependencies: [
    '/example/test2',                          ; local package, any version by default
    'github.com/lizongying/nolang/test1:v0.1.0', ; remote package, pinned version,
  ]
}
```

The `package.noml` file in the project root directory describes project information:

```noml
{
  name: 'my-project'
  version: 'v0.1.0'
  description: 'A new Nolang project'
  keywords: []
  author: ''
  email: ''
  organization: ''
  repository: ''
  homepage: ''
  license: 'MIT'
  dependencies: [
    'fmt',,
  ]
  compiler: {
    version: 'v0.1.0'
  }
  ignore: []
}
```

`compiler.lang` pins the project's message language (`'zh-tw'`, `'ja'`, … — the
same spelling `--lang` takes). It outranks the system locale but loses to
`--lang` and `NOLANG_LANG`; leave it out to follow the system.

### Dependency Management

```bash
# Add dependency (version number optional, not written in repo)
no add pkg-name

# Remove dependency
no remove pkg-name

# Update dependency
no update pkg-name

# Update all dependencies
no update-all

# List dependencies
no list

# Sync dependencies (download and generate lock file)
no sync
```

### Pre-built AST Dependencies

Dependencies added as `no add <tool>@<host>/<owner>/<repo>` ship **AST only, with no source code**: at compile time `no sync` fetches `<tool>-ast.zip` (a zip with one `.gob` entry per module) from the release, decodes it and injects it straight into the compile pipeline. Usage:

```nolang
#{fmt-skip}
# nogit                                    # package alias; modules are nogit.<module>
# nogit/remote                             # import module remote (also nogit.remote)
# nogit.fn                                  # nogit is only a package name; locate the module defining fn
# <host>/<owner>/<repo>/nogit/remote        # same, via the full repository path
```

One zip is one package, which may contain multiple modules, each stored as a `<modulePath>.gob` entry. There is no entry module: `# nogit` only creates a package alias (use `nogit.<module>` for a module, e.g. `nogit.remote.greet(...)`); `# nogit/remote` imports a module directly; `# nogit.fn` locates a module by function. `no fmt` removes unused `# nogit` / `# nogit/remote` imports. For a nested module path such as `deep/util`, call it by the last path segment: `nogit.util.greet(...)` under `# nogit`, or `util.greet(...)` under `# nogit/deep/util` — HIR resolves only `<module>.<symbol>` (two segments) at call sites. The version must be a concrete value (`no sync` and compilation both report an error when they see `""` or `"*"`). Zips are cached under `~/no/cache/ast/`, overridable with `$NOLANG_AST_CACHE_DIR`.

Produce the artifact with `no pack` (lexer + parser only — no LLVM toolchain needed, so it is CI-friendly):

```bash
no pack -o nogit-ast.zip nogit.no      # a single source file
no pack -o nogit-ast.zip ./nogit       # a package directory
```

### Dependency Types & Version Rules

Dependencies in `package.noml` are classified as **local packages** or **remote packages**. The compiler automatically determines the type using the following rules and emits a warning when a local package does not use `"*"` as its version.

#### Classification Rules

```
Dependency key → lookup in workspace.noml (short name or full key match)
  ├─ Found → local package (should use "*")
  └─ Not found → check path prefix (/ only)
      ├─ Yes → local package (should use "*")
      └─ No → remote package (use version number, no warning)
```

1. **Lookup `workspace.noml`**: First, search for the dependency key as a short name or full key in `workspace.noml`. If found, it is a local package.
2. **Check path prefix**: If not found in `workspace.noml`, and the key starts with `/` (workspace-relative path), it is also a local package.
3. **Otherwise → remote package**: Keys not matching the above conditions are treated as remote packages and should specify a version number.

> **Workspace boundary constraint**: Local paths in `package.noml` must start with `/` (workspace-relative). `./`, `../`, and OS absolute paths are forbidden. The only escape hatch for referencing external directories is through `workspace.noml` / `.workspace.noml` mappings. See [Workspace Boundary Constraints](#workspace-boundary-constraints).

#### Local Package Reference Forms

Local packages support the following three reference forms, all of which should use `"*"` as the version:

```noml
dependencies: [
  ; 1. Short name: a key registered in workspace.noml
  'test2',
  ; 2. Workspace-relative path: starts with /, relative to workspace root
  '/example/test2',
  ; 3. Full URL: local if workspace.noml has a matching mapping
  'github.com/lizongying/nolang/test2',,
]
```

> **Note**:
> - Whether form 3 is a local or remote package depends on `workspace.noml`. If `workspace.noml` maps `github.com/lizongying/nolang/test2` to a local path, the dependency is local (should use `"*"`); otherwise it is remote (should use a version number).
> - `./` and `../` prefixes are no longer allowed in `package.noml`. All local paths must start with `/` (workspace-relative).

#### Advanced: Redirecting a Remote Package to Local

`workspace.noml` can map a remote package name to a local path, enabling a "remote-to-local" development workflow:

```noml
; workspace.noml
{
  test2: '/example/test2'
  'github.com/lizongying/nolang/test2': '/example/test2'
}
```

With this mapping, a dependency referenced as `github.com/lizongying/nolang/test2` in `package.noml` is resolved to the local path `/example/test2` and should use `"*"` as its version. This is extremely convenient for local development of remote packages — simply add a mapping in `workspace.noml` to switch a remote dependency to local source code for joint debugging.

#### Version Warnings

During compilation, if a local package is detected using a non-`"*"` version (e.g. `"v0.1.0"`), a warning is emitted suggesting `"*"`. Remote packages are not subject to this restriction.

#### Recursive Workspace Mapping (Cross-Package Mapping Chains)

Nolang supports **recursive workspace mapping**: a dependency package can carry its own `workspace.noml` with internal mapping rules, forming a natural cross-package resolution chain. This is a core differentiating capability — mainstream Go/Cargo `replace`/`patch` only applies to the current project and does not propagate into dependency packages.

**Use cases:**
- Unified internal aliases for base libraries
- Standardized import paths
- Multi-layer library compatibility migration

**How it works:**

When resolving a dependency key, the compiler:
1. Looks up the key in the current `workspace.noml`
2. If found, checks whether the target directory has its own `workspace.noml`
3. If so, continues looking up the same key, resolving layer by layer
4. Until no further mapping is found

**Example:**

```
workspace/                  ← top-level workspace
├── workspace.noml         ← {"testkey": "/pkgA"}
├── pkgA/
│   ├── workspace.noml     ← {"testkey": "/pkgB"}
│   └── pkgB/
│       ├── workspace.noml ← {"testkey": "/pkgC"}
│       └── pkgC/           ← final target (no workspace.noml)
```

Resolving `testkey`:
1. Top-level `workspace.noml` maps → `/pkgA` (workspace-relative)
2. `pkgA/workspace.noml` maps → `/pkgB` (relative to pkgA workspace)
3. `pkgB/workspace.noml` maps → `/pkgC` (relative to pkgB workspace)
4. `pkgC` has no `workspace.noml` → final resolution to `pkgC`

**Cycle detection:**

The compiler maintains a resolution visit stack tracking visited workspace root directories. If a circular mapping is detected (e.g. A→B, B→A), it immediately errors with the full chain:

```
Error: circular workspace mapping detected: /path/to/A → /path/to/B → /path/to/A
```

> **Note**: This capability only supports natural cross-package recursive mapping (dependency packages carrying their own `workspace.noml`). It does not support manual chain shorthand within a single file.

### Mirror Configuration

Configure mirror URLs in the `mirrors` array in `package.noml` to accelerate remote package downloads:

```noml
mirrors: [
  'https://mirror.example.com/',,
]
```

### Workspace Configuration (workspace.noml)

`workspace.noml` sits at the repo root and describes a **single-repo, multi-package** workspace as a map of `package name -> relative path`. When `no build` is run with no arguments and `workspace.noml` exists, all listed packages are built in parallel; `no run` executes a single workspace package by name (e.g. `no run foo`).

```noml
{
  foo: '/foo'
  bar: '/bar'
}
```

`no init` defines the workspace: if `workspace.noml` is missing it generates an empty object `{}` and **does not create any `package.noml`**; if it already exists, it is preserved and not overwritten. Each subsequent `no new <name>` automatically registers `"<name>": "/<name>"` into `workspace.noml`.

#### Private Local Configuration (.workspace.noml)

In addition to the shared `workspace.noml`, Nolang supports a private local configuration file `.workspace.noml` (note the leading `.`). This file should be added to `.gitignore` and is used for developer-specific temporary dependency overrides.

**Loading logic:**

1. Load the public config `workspace.noml` first
2. Then load the private config `.workspace.noml`
3. **Same keys**: private config overrides public config
4. **New keys**: merged together

```
workspace/
├── workspace.noml       ← shared project config (version-controlled)
├── .workspace.noml      ← private local config (add to .gitignore)
├── foo/
└── bar/
```

**Use cases:**

- Team-wide aliases and dependency forwarding rules go in `workspace.noml` (version-controlled)
- Developers needing to temporarily point a dependency to a local fork can override it in `.workspace.noml`
- Prevents temporary fork mappings from polluting the project's public config, balancing large-team collaboration with individual development flexibility

**Example:**

```noml
; workspace.noml (public, version-controlled)
{
  foo: '/foo'
  bar: '/bar'
}

; .workspace.noml (private, local debugging)
{
  ; Override public config: point foo to a local fork (within workspace)
  foo: '/my-fork-foo'
  ; Add a private mapping: point to an external fork (OS absolute path, the only escape hatch)
  'github.com/lizongying/nolang/core': '/home/lzy/code/fork/core'
  ; Add a private mapping (within workspace)
  experimental: '/experimental'
}
```

Effective mappings: `foo` → `/my-fork-foo` (private override), `bar` → `/bar` (from public), `github.com/lizongying/nolang/core` → `/home/lzy/code/fork/core` (private addition, escapes workspace), `experimental` → `/experimental` (private addition).

### Workspace Boundary Constraints

Nolang enforces strict workspace boundary controls on path references to ensure project portability and security.

#### Rule Summary

| Config layer | `/` workspace-relative | OS absolute path | `./` `../` relative jump |
| --- | --- | --- | --- |
| `package.noml` dependency key | ✅ Allowed | ❌ Forbidden | ❌ Forbidden |
| `workspace.noml` mapping value | ✅ Allowed | ✅ Allowed (escape hatch) | ✅ Allowed (escape hatch) |
| `.workspace.noml` mapping value | ✅ Allowed | ✅ Allowed (escape hatch) | ✅ Allowed (escape hatch) |
| Source code `#` import path | ✅ Allowed | ❌ Forbidden | ❌ Forbidden |

#### 1. package.noml (strictly constrained, no workspace escape)

`package.noml` is the standard baseline configuration for project publishing, CI, and team collaboration, committed to the repository.

```noml
dependencies: [
    ; ✅ Valid: starts with /, relative to workspace root
    '/vendor/test',
    ; ❌ Forbidden: OS absolute path /home/xxx/...
    ; ❌ Forbidden: ./ ../ relative jump
]
```

**Constraints:**
- Local paths must start with `/xxx`, base = workspace root
- OS absolute paths are not accepted
- `./` and `../` are not supported
- Cannot directly reference any directory outside the workspace

**Purpose:** If external paths were allowed, it would easily lead to "compiles on my machine but fails for others", and also poses security risks of accidentally loading unfamiliar external code.

#### 2. workspace.noml + .workspace.noml (the only escape hatch)

Mapping targets support three local path forms:
- `/xxx` → workspace-internal directory (same semantics as package.noml)
- `./xxx`, `../xxx` → resolved relative to workspace root, allowed to escape workspace boundary
- OS absolute path → allowed to point outside the workspace (forks, external components)

```noml
; .workspace.noml private config, for local development
{
  ; Within workspace
  foo: '/vendor/foo'
  ; Relative jump: point to an external fork
  'github.com/lizongying/nolang/core': '../fork/core'
  ; OS absolute path: point to any external directory
  'github.com/lizongying/nolang/utils': '/home/lzy/code/utils'
}
```

**Key logic:** `package.noml` has no ability to directly reference external code; to mount source code outside the repository, users must explicitly configure a mapping in the workspace config. This effectively adds a clear, visible switch for "cross-directory loading", with all external dependencies controlled in one place.

#### 3. Source Code Import Constraints

Source code cannot use OS absolute paths in imports; all external code references must go through workspace aliases or remote package identifiers. `./` and `../` relative jumps are also forbidden.

```no
; ✅ Valid: workspace-relative path
# mypkg/vendor/utils.helper
; ✅ Valid: remote package identifier
# github.com/lizongying/nolang/core.process
; ✅ Valid: standard library
# std/fs
```

```no
#{fmt-skip}
; ❌ Forbidden: relative jump
; # ./utils.helper
; # ../lib/helper.process

; ❌ Forbidden: OS absolute path
; # /home/user/code/core.process
```

#### Data Flow Demo

Scenario: A project with workspace root at `/code/project` wants to use external `/code/fork/core`

❌ This won't work (package.noml forbids it):

```noml
; package.noml
dependencies: [
  '/code/fork/core', ; invalid: cannot escape workspace,
]
```

✅ Standard approach (break through boundary via workspace mapping):

```noml
; .workspace.noml
{
  'github.com/lizongying/nolang/core': '/code/fork/core'
}
```

```no
; Source code imports normally
# github.com/lizongying/nolang/core
```

#### Workspace Flow

The compile/execute entry directory is always the **workspace directory** (where `workspace.noml` resides). The overall flow is:

1. User runs `no build` or `no run <package-name>` from the workspace directory
2. Compiler reads `workspace.noml` and looks up the package's subdirectory path by name
3. Loads the `package.noml` in that subdirectory (the package root) and builds/runs relative to it
4. All import paths (`use /path/to/module`) are **resolved relative to the workspace root** (see the path-resolution convention), i.e. the directory containing `workspace.noml` — no longer relative to the importing package.

```
workspace/               ← workspace directory (workspace.noml lives here)
├── workspace.noml      ← package name -> path mapping
├── foo/                 ← package foo
│   ├── package.noml        ← foo's package root
│   ├── main.no
│   └── lib.no
└── bar/                 ← package bar
    ├── package.noml        ← bar's package root
    └── main.no
```

> **Note**: Import paths are resolved relative to the **workspace root** (directory containing `workspace.noml`), not the package's `package.noml` directory. If a nested `package.noml` exists in a subdirectory within a package, `LoadPackage` searches upward and uses the nearest `package.noml` as the package root, but import resolution is uniformly based on the workspace root.

---

## nohub Listing and Automatic Version Updates

nohub is the community package index for Nolang. Once a repository is listed, `lizongying/nohub`'s `repos`
branch contains an entry in `repos/github.com/<owner>.noml`, with the current version in a trailing comment:

```noml
[
  'nolang',
  'norust',; v0.1.2
]
```

### Automatic PR After a Release

Each Nolang repository's release workflow calls the shared action
`lizongying/nolang/.github/actions/notify-nohub@main` after publishing a GitHub Release:

```yaml
      - name: Notify nohub
        uses: lizongying/nolang/.github/actions/notify-nohub@main
        with:
          token: ${{ secrets.NOHUB_DISPATCH }}
```

The action sends a `repository_dispatch` event to nohub (`event_type: release-published`,
payload `{repo, tag, host}`). nohub's `.github/workflows/release-dispatch.yml` verifies that the release
exists, updates only the trailing version comment of the matching line, pushes a branch and opens a PR
against the `repos` branch; it then goes through `validate → auto-merge → sync`, syncing only the
repository on that line.

- Credentials: the calling repository needs an Actions secret `NOHUB_DISPATCH` (a token with
  `Contents: write` on `lizongying/nohub`); the nohub repository itself also needs `Pull requests: write`
  on that token to open the PR.
- Other authors: reuse the same workflow on your own nohub fork and pass `target: <author>/nohub` to the
  action; the PR is submitted cross-repo by the author to the upstream `repos` branch.
- Manual rerun: run `release dispatch (repos)` from the nohub Actions page with `repo` and `tag` inputs.

---

## Projects

- [notools](https://github.com/lizongying/notools) — A collection of common Unix command-line tools implemented in Nolang, including cat, ls, grep, wc, head, tail, and more. Demonstrates Nolang's real-world system programming capabilities.
