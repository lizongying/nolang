package mir

import (
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/lizongying/nolang/hir"
	nopkg "github.com/lizongying/nolang/package"
)

// mirPlatform is a (goos, goarch) pair set by the driver to declare the
// compilation target. Fields mirror the runtime.GOOS/GOARCH vocabulary so the
// same string comparisons work for host and target alike.
type mirPlatform struct{ goos, goarch string }

// mirTarget holds the -target platform. nil = not set → lower for the host.
var mirTarget atomic.Pointer[mirPlatform]

// emitTriple is the string MIR writes into `target triple = "..."` at the top
// of every module. The build driver sets it to whatever the target clang
// installs on the parsed module (see build/builder.go queryEmitTargetTriple),
// so clang's -Woverride-module check finds the two strings byte-equal and
// stays silent. An empty value makes emitPrelude omit the directive entirely —
// which is the correct behaviour for the LLVM C-API backend and the WASI
// llc-only path, and the pre-existing default for tools that don't consult
// it (standalone MIR tests, LSP, playground).
var emitTriple atomic.Pointer[string]

// SetEmitTargetTriple overrides the exact triple written into the IR
// prelude. Passing "" resets to the Go-canonical fallback in
// emitTargetTripleValue (linux / windows / wasi produce the right string
// without needing a driver hint; darwin falls through to "" so the prelude
// stays silent and clang installs its SDK-versioned triple). Builder calls
// this once per build after probing clang for the canonical spelling of the
// current -target — see build/transpiler.go SetTargetPlatform.
func SetEmitTargetTriple(t string) {
	trimmed := strings.TrimSpace(t)
	if trimmed == "" {
		emitTriple.Store(nil)
		return
	}
	emitTriple.Store(&trimmed)
}

// emitTargetTripleValue returns the currently-configured IR prelude triple,
// or a Go-derived canonical fallback when the driver didn't set one.
//
// The fallback only claims to know the answer for triples WITHOUT an OS
// version suffix (linux/windows/wasi). Apple targets deliberately return
// "" so the prelude stays silent — DarwinToolChain appends the macOS SDK
// version to the driver triple at init time (`arm64-apple-macosx27.0.0`),
// which MIR cannot observe from Go without shelling out to clang. Better
// to omit than to guess wrong and reintroduce the -Woverride-module warning.
func emitTargetTripleValue() string {
	if p := emitTriple.Load(); p != nil {
		return *p
	}
	goos, goarch := mirTargetPlatform()
	switch goos {
	case "linux":
		switch goarch {
		case "amd64":
			return "x86_64-unknown-linux-gnu"
		case "arm64":
			return "aarch64-unknown-linux-gnu"
		}
	case "windows":
		switch goarch {
		case "amd64":
			return "x86_64-w64-windows-gnu"
		case "arm64":
			return "aarch64-w64-windows-gnu"
		}
	case "wasi":
		if goarch == "wasm32" {
			return "wasm32-unknown-wasi"
		}
	}
	return ""
}

// SetTargetPlatform declares the (GOOS, GOARCH) pair the MIR backend compiles
// for. The build driver calls it from Transpiler.SetTargetPlatform with the
// values parsed from `-target <triple>`. Empty strings reset it to the host
// fallback (native builds, and any target the triple parser could not fully
// resolve), which is also what an unset target means.
//
// Before this existed the MIR backend lowered EVERYTHING for the host:
// nodeMatchesPlatform picked platform annotation variants by runtime.GOOS, and
// the C shims in builtin_call.go / forward_call.go hardcoded host symbols
// (glibc's __errno_location, Linux's stdin). Cross-compiling from a Linux
// runner to darwin then linked a macOS binary against ___errno_location and
// _stdin — symbols that only exist in glibc — and the link died on undefined
// symbols even though the #{mac-*}/#{linux-*} annotations were ALSO filtered
// by the wrong platform.
func SetTargetPlatform(goos, goarch string) {
	if goos == "" || goarch == "" {
		mirTarget.Store(nil)
		return
	}
	mirTarget.Store(&mirPlatform{goos: goos, goarch: goarch})
}

// mirTargetPlatform returns the (goos, goarch) pair the MIR backend lowers
// for: the -target platform when SetTargetPlatform declared one, the host
// otherwise.
func mirTargetPlatform() (string, string) {
	if p := mirTarget.Load(); p != nil {
		return p.goos, p.goarch
	}
	return runtime.GOOS, runtime.GOARCH
}

// targetGOOS / targetGOARCH are the single source of truth for every
// platform-dependent decision in lowering and codegen: annotation filtering,
// libc symbol names (__errno_location vs __error, stdin vs __stdinp),
// struct layouts, errno/fcntl constants. They must be used INSTEAD OF
// runtime.GOOS/GOARCH so a -target build emits code for the TARGET, not the
// machine running the compiler.
func targetGOOS() string {
	goos, _ := mirTargetPlatform()
	return goos
}

func targetGOARCH() string {
	_, goarch := mirTargetPlatform()
	return goarch
}

// ptr32Target reports whether the emit target uses 32-bit pointers. wasm32 is
// the only such target we support today (the host and every other -target are
// LP64/LLP64).
func ptr32Target() bool {
	return targetGOARCH() == "wasm32"
}

// sizeTyText is the LLVM integer type of C `size_t` — and, on the targets that
// spell them the same, `ssize_t` / `long`-sized counts — at the emit target.
//
// It MUST follow the pointer width. On wasm32 wasi-libc declares
// `malloc(size_t)` as (i32) -> i32; declaring it here as (i64) made wasm-ld
// print
//
//	function signature mismatch: malloc
//	>>> defined as (i64) -> i32 in hello.o
//	>>> defined as (i32) -> i32 in libc.a
//
// and replace the import with a stub whose body is `unreachable` — so EVERY
// wasm program trapped on its first allocation, before any I/O. The same
// applies to memcmp/strlen/write, whose third argument / result is size_t.
func sizeTyText() string {
	if ptr32Target() {
		return "i32"
	}
	return "i64"
}

// mallocDecl is the one spelling of the @malloc declaration. The prelude, the
// alloc-pointee helper and the lazy-pointee accessor all emit it, so they must
// agree — two declarations with different signatures in one module is a hard
// LLVM error, and on wasm32 the wrong width is a silent `unreachable` stub.
func mallocDecl() string {
	return "declare i8* @malloc(" + sizeTyText() + ")"
}

// libcSizedName returns the symbol a size_t-carrying libc function is CALLED by.
//
// On 64-bit targets that is the libc name itself. On wasm32 it is a
// compiler-emitted shim of the same 64-bit shape as every other call site:
//
//	define i8* @nolang_malloc(i64 %n) { %n32 = trunc …; call i8* @malloc(i32 %n32) }
//
// The shim exists because wasi-libc declares these at 32 bits, and calling the
// libc symbol with a 64-bit size makes wasm-ld print "function signature
// mismatch" and replace the import with an `unreachable` stub — the trap every
// wasm program hit on its first allocation. Keeping the shim (rather than
// widening every call site) leaves the prelude and generated bodies byte- and
// type-identical across targets: only the symbol name changes.
func libcSizedName(name string) string {
	if ptr32Target() {
		return "nolang_" + name
	}
	return name
}

// memcmpDecl / strlenDecl are the single spellings of those declarations; like
// mallocDecl they must match the target width or wasm-ld stubs the symbol.
func memcmpDecl() string {
	return "declare i32 @memcmp(i8*, i8*, " + sizeTyText() + ")"
}

func strlenDecl() string {
	if ptr32Target() {
		return "declare i32 @strlen(i8*)"
	}
	return "declare i64 @strlen(i8*)"
}

// writeDecl is the single spelling of the libc write(2) declaration.
func writeDecl() string {
	if ptr32Target() {
		return "declare i32 @write(i32, i8*, i32)"
	}
	return "declare i64 @write(i32, i8*, i64)"
}

// writeWrapperPrelude defines @nolang_write, the ONE name the print side of the
// prelude (and the diagnostic writers in codegen_chan.go / builtin_call.go)
// calls. Keeping the call sites on a fixed symbol is what lets the same IR body
// serve both pointer widths: only this wrapper differs per target.
//
// On wasm32 the size is narrowed to wasi-libc's 32-bit size_t and the ssize_t
// result is sign-extended back, so `write` returning -1 (EPIPE) still compares
// as -1 in the i64 world the rest of the module uses. Without it, wasm
// validation rejects the module outright:
//
//	Compiling function #19:"main" failed: call[2] expected type i32,
//	found i64.const of type i64
//
// — an error the host toolchain cannot see, because on LP64 the sizes agree.
func writeWrapperPrelude() string {
	if ptr32Target() {
		return `
; wasm32: wasi-libc's write takes a 32-bit size_t and returns a 32-bit ssize_t.
define i64 @nolang_write(i32 %fd, i8* %p, i64 %n) {
entry:
  %n32 = trunc i64 %n to i32
  %r = call i32 @write(i32 %fd, i8* %p, i32 %n32)
  %z = sext i32 %r to i64
  ret i64 %z
}
`
	}
	return `
define i64 @nolang_write(i32 %fd, i8* %p, i64 %n) {
entry:
  %r = call i64 @write(i32 %fd, i8* %p, i64 %n)
  ret i64 %r
}
`
}

// w32LibcShimPrelude is emitted only on wasm32, right after the libc
// declarations it adapts.
//
// WHY A SHIM AND NOT WIDENED CALL SITES: the rest of the prelude (and every
// generated body) computes lengths as i64 — the struct fields are u32, so a
// str's len is `zext i32 … to i64`, and pointer differences are i64. Threading
// the target width through ~30 call sites would mean two spellings of code that
// has nothing to do with the target. Instead the 64-bit shape stays, and the
// width changes exactly once, at the libc boundary. The names come from
// libcSizedName, so a call site is target-independent text.
//
// The declarations these shims call are emitted by mallocDecl / memcmpDecl /
// strlenDecl, which already use sizeTyText()'s i32 on this target — a second
// declaration with another signature would be an LLVM error, not a warning.
const w32LibcShimPrelude = `
; ---- wasm32 libc width shims ------------------------------------------------
; wasi-libc declares size_t/ssize_t as i32. Calling those symbols with the
; 64-bit sizes this module uses made wasm-ld report
;   function signature mismatch: malloc / memcmp / strlen
; and replace each import with a stub whose body is an unreachable — every wasm
; program trapped on its first allocation, before a single byte of output.
; Each shim below keeps the 64-bit shape and narrows at the boundary.
; strlen is declared here because the 64-bit declaration further down the
; prelude is skipped on this target (two conflicting declarations of one symbol
; is a hard LLVM error, not a warning).
declare i32 @strlen(i8*)

define i8* @nolang_malloc(i64 %n) {
entry:
  %n32 = trunc i64 %n to i32
  %r = call i8* @malloc(i32 %n32)
  ret i8* %r
}

define i32 @nolang_memcmp(i8* %a, i8* %b, i64 %n) {
entry:
  %n32 = trunc i64 %n to i32
  %r = call i32 @memcmp(i8* %a, i8* %b, i32 %n32)
  ret i32 %r
}

define i64 @nolang_strlen(i8* %p) {
entry:
  %r = call i32 @strlen(i8* %p)
  %z = zext i32 %r to i64
  ret i64 %z
}
`

// nodeMatchesPlatform reports whether a HIR node carrying platform annotations
// (#{mac-arm64}, #{win-amd64}, ...) participates in the current compilation.
//
// Why the MIR backend needs its own copy of this check: the platform filter
// (build/llvm.filterByPlatformG) runs at LLVM-emission time over the
// RECONSTRUCTED AST. The HIR handed to LowerHIR still contains EVERY platform
// variant of a declaration, and the name tables keep whichever variant is
// visited last.
//
// `process.cmd` is the case that made this visible: it has a POSIX definition
// (#{mac-*, linux-*, wasi-wasm32}) and a Win32 definition (#{win-*}) with the
// SAME parameter list. build.mangleOverloads must therefore leave these
// platform alternatives under their source name; LowerHIR filters the HIR
// nodes before registering the target body. Otherwise the alternatives either
// collapse onto one symbol or bare calls lose the qualified module name.
//
// A node with no platform annotation is always kept, mirroring
// build/llvm.matchesPlatform.
func nodeMatchesPlatform(pk *hir.Package, id int32) bool {
	if pk == nil || id == hir.NoID {
		return true
	}
	goos, goarch := mirTargetPlatform()
	keys, hasValue := pk.AnnotationKeys(id)
	hasPlatform := false
	for i, k := range keys {
		// Only a bare boolean entry can be a platform annotation.
		if hasValue[i] {
			continue
		}
		matcher, ok := nopkg.PlatformKeys[k]
		if !ok {
			continue
		}
		hasPlatform = true
		if matcher.GOOS == goos && matcher.GOARCH == goarch {
			return true
		}
	}
	return !hasPlatform
}
