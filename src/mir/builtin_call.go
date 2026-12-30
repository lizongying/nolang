package mir

// builtin_call.go — MIR lowering for the builtin signature table (src/builtin).
//
// A Nolang call may target something that has NO body in the HIR package: a
// builtin. The builtin table describes four flavours, and this file emits all
// four:
//
//	CLibCall     — a genuine C library call (getenv / getpid / mkdir / ...).
//	               This is the generic path: the C symbol is *declared* on
//	               demand and called with the ABI the table prescribes
//	               (sret-ish owned return via a heap copy, pointer args,
//	               trunc/zext fixups, bool via icmp, ...).
//	LLVMIntrinsic— a scalar LLVM intrinsic (sqrt / fabs / ...).
//	LLVMConv     — a conversion (i64 <-> f64, f32 <-> f64).
//	ForwardFunc  — a named, hand-written lowering (with-cap / with-len /
//	               eprint / str-len / get-arch / ...).
//
// Dependency rule (see MIR_DESIGN §3.6): mir imports builtin (which only
// imports parser) and never build/llvm, so it stays independently testable.

import (
	"fmt"
	"os"
	"strings"

	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"

	"github.com/lizongying/nolang/i18n"
)

// clibLLVMType maps a builtin.LLVMArgType to its LLVM type spelling.
//
// Differences from the legacy table (build/llvm llvmLLVMType) are deliberate:
//   - LLVMI64Ptr is "i64*" (legacy falls through to "i64", which is wrong for
//     out-parameter style C functions);
//   - LLVMStrPtr is "i8*" (same as legacy).
func clibLLVMType(t builtin.LLVMArgType) string {
	switch t {
	case builtin.LLVMI64:
		return "i64"
	case builtin.LLVMF64:
		return "double"
	case builtin.LLVMI8Ptr, builtin.LLVMStrPtr:
		return "i8*"
	case builtin.LLVMI32:
		return "i32"
	case builtin.LLVMI64Ptr:
		return "i64*"
	}
	return "i64"
}

// clibZero is the LLVM literal used when a declared C argument has no
// corresponding Nolang argument (defensive: keeps the IR well-formed instead of
// silently dropping a parameter and shifting every later one).
func clibZero(t builtin.LLVMArgType) string {
	switch clibLLVMType(t) {
	case "double":
		return "0.0"
	case "i8*", "i64*":
		return "null"
	}
	return "0"
}

// rawWriteFns maps a synthetic raw-write callee (emitted only by the
// named-format lowering) to the LLVM type of its single argument; an empty
// string marks the no-argument newline helpers. See emitCall in codegen.go.
var rawWriteFns = map[string]string{
	"$print_str":  "%str-long",
	"$eprint_str": "%str-long",
	"$print_nl":   "",
	"$eprint_nl":  "",
}

// runtimeFns are declared in the MIR prelude (emitPrelude) and must NOT be
// re-declared by the generic C-forwarder (which would emit a conflicting
// signature, e.g. write with a different fd width, tripping opt's "invalid
// redefinition" error). Skip them in decl().
var runtimeFns = map[string]bool{
	"write":                     true,
	"malloc":                    true,
	"free":                      true,
	"memcmp":                    true,
	"llvm.memcpy.p0i8.p0i8.i64": true,
	"str_free":                  true,
	"str_eq":                    true,
	"vec_free":                  true,
	"str_from_const":            true,
	"str_concat":                true,
	"digits":                    true,
	"print_str":                 true,
	"print_i64":                 true,
	"print_i128":                true,
	"print_u128":                true,
	"str_from_i128":             true,
	"str_from_u128":             true,
	"print_double":              true,
	"f64_render":                true,
	"print_bool":                true,
	"print_space":               true,
	"print_option":              true,
	"eprint_str":                true,
	"eprint_i64":                true,
	"eprint_double":             true,
	"eprint_bool":               true,
	"eprint_space":              true,
	"eprint_nl":                 true,
	// nolang.* runtime helpers are DEFINED in the prelude (see emitPrelude).
	// The generic C-forwarder must not re-declare them or LLVM rejects the
	// module with "invalid redefinition of function 'nolang.now_ms'".
	"nolang.now_s":    true,
	"nolang.now_ms":   true,
	"nolang.now_us":   true,
	"nolang.now_ns":   true,
	"nolang.sleep_s":  true,
	"nolang.sleep_us": true,
	"nolang.sleep_ns": true,
	"gettimeofday":    true,
	"clock_gettime":   true,
	"usleep":          true,
	"nanosleep":       true,
}

// variadicFixedArgs lists C library functions that take `...` together with the
// number of FIXED (non-variadic) parameters. `open` is the one that actually
// bit: its mode argument is variadic.
var variadicFixedArgs = map[string]int{
	"open":     2, // open(const char*, int, ...)
	"_open":    2, // _open(const char*, int, ...) — the Windows AltFunc spelling
	"openat":   3, // openat(int, const char*, int, ...)
	"fcntl":    2, // fcntl(int, int, ...)
	"ioctl":    2, // ioctl(int, unsigned long, ...)
	"printf":   1,
	"fprintf":  2,
	"sprintf":  2,
	"snprintf": 3,
	"scanf":    1,
	"sscanf":   2,
	"execl":    2,
	"execlp":   2,
	"execle":   2,
	"syscall":  1,
}

// variadicCallType renders the callee function type a variadic C function must
// be called through, e.g. `i32 (i8*, i32, ...)`. Returns "" for non-variadic
// callees (or when the call passes no variadic argument), which keeps the plain
// `call <ret> @fn(...)` form. See the call-site note in emitClibCall for why
// spelling the type out is required.
func variadicCallType(fn, ret string, argTypes []string) string {
	nFixed, ok := variadicFixedArgs[fn]
	if !ok || len(argTypes) <= nFixed {
		return ""
	}
	fixed := append([]string{}, argTypes[:nFixed]...)
	fixed = append(fixed, "...")
	return ret + " (" + strings.Join(fixed, ", ") + ")"
}

// variadicDecl rewrites `declare <ret> @<name>(a, b, c)` into
// `declare <ret> @<name>(a, b, ...)` when <name> is a known variadic C
// function. Declarations that are already variadic, or that name something
// else, are returned unchanged.
func variadicDecl(line string) string {
	const marker = "@"
	if !strings.HasPrefix(line, "declare") {
		return line
	}
	at := strings.IndexByte(line, '@')
	op := strings.IndexByte(line, '(')
	if at < 0 || op < 0 || at > op {
		return line
	}
	name := line[at+1 : op]
	nFixed, ok := variadicFixedArgs[name]
	if !ok {
		return line
	}
	close := strings.LastIndexByte(line, ')')
	if close < op {
		return line
	}
	args := line[op+1 : close]
	if strings.Contains(args, "...") {
		return line
	}
	// Split top-level commas (types here are simple: no nested parens except
	// function pointers, which none of these signatures use).
	var parts []string
	depth := 0
	cur := ""
	for _, r := range args {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(cur))
				cur = ""
				continue
			}
		}
		cur += string(r)
	}
	if last := strings.TrimSpace(cur); last != "" {
		parts = append(parts, last)
	}
	if len(parts) <= nFixed {
		// Fewer args than the fixed arity: nothing to convert, keep as-is.
		return line
	}
	fixed := parts[:nFixed]
	if nFixed == 0 {
		return line[:op+1] + "..." + line[close:]
	}
	return line[:op+1] + strings.Join(fixed, ", ") + ", ..." + line[close:]
}

// declFuncName extracts the callee name from a `declare ... @name(...)` line.
func declFuncName(line string) string {
	at := strings.IndexByte(line, '@')
	if at < 0 {
		return ""
	}
	rest := line[at+1:]
	if p := strings.IndexByte(rest, '('); p >= 0 {
		return rest[:p]
	}
	return rest
}

// decl records an external declaration to be appended to the module. Duplicate
// symbols collapse: a module may call the same C function from many sites and
// LLVM rejects two identical declarations only in the sense of wasting text.
//
// Variadic C functions are rewritten to a variadic signature before recording:
// MIR derives declarations from the Nolang call site (one arg per argument),
// which yields a NON-variadic `declare i32 @open(i8*, i32, i32)`. The real
// libc `open` is variadic, and on AAPCS64 (Apple ARM64) variadic arguments are
// passed on the STACK while the first two go in registers — so a non-variadic
// declaration makes the callee read `mode` from the stack instead of x2 and the
// file is created with garbage permissions (test-open-read: 0140 instead of
// 0600, which then made the follow-up O_RDONLY open fail with EACCES).
// Legacy declares these as `declare i32 @open(ptr, i32, ...)`.
func (c *codegen) decl(line string) {
	line = variadicDecl(line)
	if c.extDecls == nil {
		c.extDecls = map[string]bool{}
	}
	if c.extDecls[line] {
		return
	}
	name := declFuncName(line)
	// Runtime-provided functions are already declared in the prelude. The generic
	// C-forwarder would re-declare them (possibly with a different signature), so
	// skip to avoid LLVM "invalid redefinition of function 'X'".
	// nolang.win_* is the family of Windows shim DEFINITIONS emitted from the
	// prelude (see emitWindowsShims): they are real defines, so a competing
	// declare is at best redundant and at worst signature-conflicting.
	if runtimeFns[name] || strings.HasPrefix(name, "nolang.win_") {
		c.extDecls[line] = true
		return
	}
	c.extDecls[line] = true
	c.extDeclOrder = append(c.extDeclOrder, line)
}

// structLLVMType resolves the LLVM type name of a Nolang struct definition by
// its (possibly module-qualified) name suffix. Structs from std dependencies
// are registered module-qualified (e.g. os.utsname), but builtin result types
// often carry only the bare name, so ptype cannot resolve them directly. The
// suffix match keeps the lookup robust to the module prefix.
func (c *codegen) structLLVMType(suffix string) string {
	// Exact match first: a bare struct name must resolve to ITS OWN definition,
	// not a module-qualified one that merely shares the suffix. Without this,
	// `structLLVMType("conn")` could return `%net_conn` (std's `net.conn`, a
	// single-field {i64}) instead of the user's `%conn` ({%str-long, i64})
	// depending on Go map iteration order — producing an option payload type
	// with the WRONG layout and a `getelementptr ... i32 0, i32 1` that indexes
	// a one-field struct (invalid getelementptr indices, opt-verify) for
	// `?conn.field` access — tests/opt-struct-field.no.
	if _, ok := c.mod.StructFields[suffix]; ok {
		return "%" + sanitize(suffix)
	}
	for raw := range c.mod.StructFields {
		// The suffix match must land on a NAME BOUNDARY, not any tail:
		// dropping the module prefix means removing "<module>.", so the
		// remainder has to end with a '.' (or be the whole name). Without this,
		// the union alias `int` matched `bigint.bigint` (a name that merely
		// ENDS with "int"), so `?int`'s payload resolved to the 32-byte
		// `%bigint_bigint` struct while the value stored into it was an
		// i64 — `icmp eq %bigint_bigint %lv.2686, 0` with %lv defined as i64,
		// rejected by the LLVM parser (test-std/src/int.no). A boundary check
		// keeps every real case working (`utsname` -> `os.utsname`,
		// `file-opts` -> `fs.file-opts`) while refusing a coincidental tail.
		if !strings.HasSuffix(raw, suffix) {
			continue
		}
		if head := strings.TrimSuffix(raw, suffix); head != "" && !strings.HasSuffix(head, ".") {
			continue
		}
		return "%" + sanitize(raw)
	}
	return ""
}

// structKeyOf resolves a (possibly unqualified) struct raw name to the key
// under which it is actually registered in StructFields. std structs are
// module-qualified (e.g. `os.utsname`), so a bare reference like `utsname`
// won't hit the exact key; this falls back to a suffix match. Used by
// emitGetField/emitSetField so `uts.sysname` resolves its field layout even
// though the receiver type is recorded as the bare `utsname`.
func (c *codegen) structKeyOf(raw string) string {
	return c.mod.StructKeyOf(raw)
}

// treg mints a unique virtual register with a readable prefix.
//
// ⚠️ 命名格式是 `%<前缀>.<序号>`，**分隔符不能省**。
//
// 這個前綴集合有 1000+ 項，其中 41 對是「一個前綴是另一個前綴 + 純數字後綴」的
// 關係（`vpc`/`vpc2`/`vpc3`、`c`/`c64`、`rmb`/`rmb1`、`rmd`/`rmd2`、`sc.len`/
// `sc.len2` …）。若名字是「前綴直接接序號」，這些前綴在序號跨到四位數時必然碰撞：
//
//	treg("vpc")  + 2949  →  %vpc2949
//	treg("vpc2") +  949  →  %vpc2949      ← 同一函式內重複定義
//
// 2026-11-01 實測：`tmp/probe-s35.no`（單一 `_nolang_main` 內約 60 次 vec.push）
// 觸發 `opt: multiple definition of local value named 'vpc2949'`。這與任何型別/
// 語意都無關，純粹是名字空間算術；函式越長越容易撞，是規模上去以後的定時炸彈。
//
// ⇒ 不變量：**所有**「前綴 + c.loadSeq」的臨時值/標籤名一律寫成 `<前綴>.<序號>`。
// 新增站點若用 `fmt.Sprintf("%%foo%d", c.loadSeq)` 就是引入同一類 bug；
// 請改用 treg / label，或照樣帶 `.`。
func (c *codegen) treg(prefix string) string {
	c.loadSeq++
	return fmt.Sprintf("%%%s.%d", prefix, c.loadSeq)
}

// global adds a module-level global definition, emitted after the prelude.
func (c *codegen) global(line string) {
	for _, g := range c.extraGlobals {
		if g == line {
			return
		}
	}
	c.extraGlobals = append(c.extraGlobals, line)
}

// coerce materializes srcVal (of LLVM type srcTy) as wantTy, emitting a
// conversion when the types differ. Returns "" when no conversion exists — the
// caller then reports a gap so the transpiler falls back to legacy rather than
// emitting a type-mismatched call that `opt` would reject.
func (c *codegen) coerce(srcTy, srcVal, wantTy string) string {
	if srcTy == wantTy || srcTy == "void" {
		return srcVal
	}
	r := c.treg("cv")
	switch {
	case (srcTy == "float" || srcTy == "double") && (wantTy == "float" || wantTy == "double"):
		// float <-> double width change. With native f32 (LLVM float) the two
		// float widths are no longer spelled alike, so conversions must emit a
		// real fpext/fptrunc instead of a no-op copy.
		op := "fpext"
		if wantTy == "float" {
			op = "fptrunc"
		}
		c.sb.WriteString(fmt.Sprintf("  %s = %s %s %s to %s\n", r, op, srcTy, srcVal, wantTy))
	case srcTy == "i64" && wantTy == "i32":
		c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i32\n", r, srcVal))
	case srcTy == "i64" && wantTy == "double":
		c.sb.WriteString(fmt.Sprintf("  %s = sitofp i64 %s to double\n", r, srcVal))
	case srcTy == "i64" && wantTy == "i8":
		c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i8\n", r, srcVal))
	case srcTy == "i64" && wantTy == "i1":
		// `?bool` payload: the option slot stores the bool as a 0/1 i64, so a
		// peel reads it back as i64 and must be truncated to i1 before landing
		// in the bound variable's i1 slot. Without this the i64 is stored
		// through a bitcast pointer into a 1-byte slot -> load i1 reads 0
		// (every `ok(b) -> print(b)` over a `?bool` reported false; see bug #2).
		c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i1\n", r, srcVal))
	case srcTy == "double" && wantTy == "i64":
		r2 := c.treg("cv")
		if err := c.emitFptSat(r2, srcTy, srcVal, wantTy, false); err != nil {
			return ""
		}
		return r2
	case srcTy == "i8" && wantTy == "i64":
		c.sb.WriteString(fmt.Sprintf("  %s = zext i8 %s to i64\n", r, srcVal))
	case srcTy == "i1" && wantTy == "i64":
		c.sb.WriteString(fmt.Sprintf("  %s = zext i1 %s to i64\n", r, srcVal))
	case srcTy == "i1" && wantTy == "i32":
		c.sb.WriteString(fmt.Sprintf("  %s = zext i1 %s to i32\n", r, srcVal))
	case srcTy == "i32" && wantTy == "i64":
		c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", r, srcVal))
	case srcTy == "i32" && wantTy == "i8":
		// char -> byte-sized slot: e.g. `s[i] = c` writing a char code point
		// into a str's i8 element. Without this trunc the store emitted
		// `store i8 <i32 val>` and opt rejected the module.
		c.sb.WriteString(fmt.Sprintf("  %s = trunc i32 %s to i8\n", r, srcVal))
	case srcTy == "i8" && wantTy == "i32":
		c.sb.WriteString(fmt.Sprintf("  %s = zext i8 %s to i32\n", r, srcVal))
	case srcTy == "i32" && wantTy == "double":
		c.sb.WriteString(fmt.Sprintf("  %s = sitofp i32 %s to double\n", r, srcVal))
	case srcTy == "double" && wantTy == "i32":
		r2 := c.treg("cv")
		if err := c.emitFptSat(r2, srcTy, srcVal, wantTy, false); err != nil {
			return ""
		}
		return r2
	case srcTy == "i8*" && wantTy == "i64":
		c.sb.WriteString(fmt.Sprintf("  %s = ptrtoint i8* %s to i64\n", r, srcVal))
	case srcTy == "i64" && wantTy == "i8*":
		c.sb.WriteString(fmt.Sprintf("  %s = inttoptr i64 %s to i8*\n", r, srcVal))
	default:
		// Integer<->integer pairs the explicit cases above do not enumerate
		// (notably the 128-bit lane: i128<->i8/i32/i64 in a `[]byte` digit
		// buffer written by std/int's generic `int.to-str__i128`). Defer to the
		// width-aware coerceInt so a wider value truncates and a narrower one
		// extends instead of falling through unconverted (which left an i128
		// register to be `store i8`'d, failing opt-verify with "defined with
		// type 'i128' but expected 'i8'"). Only fires when BOTH sides are
		// concrete integer widths, so non-integer mismatches still return "".
		if _, fok := intWidth(srcTy); fok {
			if _, tok := intWidth(wantTy); tok {
				return c.coerceInt(srcVal, srcTy, wantTy)
			}
		}
		return ""
	}
	return r
}

// addAliasSlot gives v an index in the current function's entry-block alias
// array. Only slice results and move endpoints are indexed, so the array stays
// small even in large modules.
func (c *codegen) addAliasSlot(v ValueID) {
	if v == NoVal {
		return
	}
	if _, ok := c.aliasSlotIdx[v]; ok {
		return
	}
	c.aliasSlotIdx[v] = len(c.aliasSlotIdx)
}

func (c *codegen) aliasSlotPtr(v ValueID) string {
	if c.aliasSlotsPtr == "" {
		return ""
	}
	idx, ok := c.aliasSlotIdx[v]
	if !ok {
		return ""
	}
	n := len(c.aliasSlotIdx)
	p := c.treg("alp")
	fmt.Fprintf(c.sb, "  %s = getelementptr inbounds [%d x i8*], [%d x i8*]* %s, i64 0, i64 %d\n", p, n, n, c.aliasSlotsPtr, idx)
	return p
}

// setAlias writes (or clears, with base == "") the out-buffer alias for v.
func (c *codegen) setAlias(v ValueID, base string) {
	p := c.aliasSlotPtr(v)
	if p == "" {
		return
	}
	if base == "" {
		fmt.Fprintf(c.sb, "  store i8* null, i8** %s\n", p)
		return
	}
	fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", base, p)
}

// aliasOf loads the out-buffer alias for v; "" means v has no alias slot.
func (c *codegen) aliasOf(v ValueID) string {
	p := c.aliasSlotPtr(v)
	if p == "" {
		return ""
	}
	r := c.treg("alv")
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", r, p)
	return r
}

// outDataPtrOf returns an i8* register for a buffer that the C callee WRITES
// into (e.g. read(fd, buf, n)). A COPY-path slice's normal data pointer targets
// a fresh malloc copy whose writes would be discarded; its source+lo alias is
// kept in a per-function alloca slot so it survives moves and cross-block
// control flow. A null alias (VIEW results, ordinary containers) falls back to
// dataPtrOf — their data field already aliases the intended storage.
func (c *codegen) outDataPtrOf(v ValueID) string {
	if alias := c.aliasOf(v); alias != "" {
		nn := c.treg("alnn")
		fmt.Fprintf(c.sb, "  %s = icmp ne i8* %s, null\n", nn, alias)
		plain := c.dataPtrOf(v)
		p := c.treg("alv")
		fmt.Fprintf(c.sb, "  %s = select i1 %s, i8* %s, i8* %s\n", p, nn, alias, plain)
		return p
	}
	return c.dataPtrOf(v)
}

// dataPtrOf returns an i8* register pointing at the backing bytes of an owned
// container (%str-long / %vec). It does NOT null-terminate: use cstrOf for C
// functions that expect a NUL-terminated string.
func (c *codegen) dataPtrOf(v ValueID) string {
	lt, _ := c.ptype(v)
	// An option-typed buffer (`?str` / `?[]byte`, LLVM `%option_str`) must be
	// peeled first: net-send / net-recv take the raw data pointer of the
	// PAYLOAD, and a `{tag, payload}` struct has no data field of its own.
	if strings.HasPrefix(lt, "%option") {
		_, sv := c.loadVal(v)
		pv, pt := c.optionPayloadOf(v, sv, lt)
		switch pt {
		case "%str-long":
			r := c.treg("dpl")
			c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%str-long %s, 2\n", r, pv))
			return r
		case "%vec":
			// Field 2 is already an i8* (real pointer since the 16-byte %vec
			// layout), so the extractvalue result IS the data pointer.
			l := c.treg("dpl")
			c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", l, pv))
			return l
		}
		return ""
	}
	slot := c.valSlot[v]
	if slot == "" {
		if os.Getenv("NOLANG_MIR_DEBUG_CSTR") != "" {
			fmt.Fprintf(os.Stderr, "[dptr] v=%d lt=%q (no slot)\n", v, lt)
		}
		return ""
	}
	switch lt {
	case "%str-long":
		g := c.treg("dpg")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", g, slot))
		r := c.treg("dpl")
		c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** %s\n", r, g))
		return r
	case "%vec":
		return c.vecLoadData(slot)
	}
	if os.Getenv("NOLANG_MIR_DEBUG_CSTR") != "" {
		fmt.Fprintf(os.Stderr, "[dptr] v=%d lt=%q slot=%q\n", v, lt, slot)
	}
	// Fixed-size array `[N x T]` (a byte-array buffer or a short string kept
	// inline): GEP to element 0 and bitcast to i8*. `net-send(fd, data, n)` on
	// a `[5 x i8]` constant reached here and failed with "cannot take data
	// pointer of arg 1" (test-tls / test-https-server).
	if strings.HasPrefix(lt, "[") && strings.HasSuffix(lt, "]") {
		parts := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(lt, "["), "]"))
		if len(parts) > 0 {
			elemT := parts[len(parts)-1]
			g := c.treg("dpg")
			c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 0, i64 0\n", g, lt, lt, slot))
			r := c.treg("dpp")
			c.sb.WriteString(fmt.Sprintf("  %s = bitcast %s* %s to i8*\n", r, elemT, g))
			return r
		}
	}
	return ""
}

// cstrOf materializes a NUL-terminated heap copy of a str/[]byte argument so it
// can be handed to a C function expecting a `char*`. The returned register MUST
// be freed by the caller once the C call has returned (Nolang strings are not
// NUL-terminated, so passing the raw data pointer would let libc read past the
// end of the buffer).
func (c *codegen) cstrOf(v ValueID) string {
	lt, _ := c.ptype(v)
	// An option-typed string argument (`?str`, LLVM `%option_str`) carries its
	// payload inline; C-library entry points such as net-dial / net-listen take
	// the plain string, so peel field 1 first. Without this every
	// `net.net-dial(host, port)` whose `host` came from an option-typed binding
	// failed with "cannot marshal host as C string" (test-tls / test-http-rest /
	// test-net-http / test-https-server). A nil option has a zero payload, so
	// inet_pton simply fails and the builtin returns -1 — the same "cannot
	// connect" outcome as a bad host string.
	if strings.HasPrefix(lt, "%option") {
		_, sv := c.loadVal(v)
		pv, pt := c.optionPayloadOf(v, sv, lt)
		if pt == "%str-long" || pt == "%vec" {
			r := c.treg("cs")
			c.sb.WriteString(fmt.Sprintf("  %s = call i8* @str_cstr(%s %s)\n", r, pt, pv))
			return r
		}
		return ""
	}
	if lt != "%str-long" && lt != "%vec" {
		if os.Getenv("NOLANG_MIR_DEBUG_CSTR") != "" {
			fmt.Fprintf(os.Stderr, "[cstr] v=%d lt=%q\n", v, lt)
		}
		return ""
	}
	_, sval := c.loadVal(v)
	r := c.treg("cs")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @str_cstr(%s %s)\n", r, lt, sval))
	return r
}

// ---------------------------------------------------------------------------
// CLibCall: the generic C call path
// ---------------------------------------------------------------------------

// clibResolve picks the C symbol name, parameter list and fixed-argument
// literals for the COMPILATION TARGET. The registry records the POSIX default
// plus per-GOOS overrides (CLibCall.AltFuncs / AltArgTypes / AltFixedArgs)
// because the choice of symbol is a property of the platform the binary will
// run on, not of the machine that builds it: a `-target x86_64-windows-gnu`
// cross build must call _getcwd/win_mkfifo, not getcwd/mkfifo. The Alt* maps
// REPLACE their default wholesale — a per-index merge would silently keep a
// host value (or a host arity) for a slot the target variant forgot to list.
func clibResolve(cl *builtin.CLibCall) (string, []builtin.LLVMArgType, map[int]string) {
	fn := cl.FuncName
	argTypes := cl.ArgTypes
	fixed := cl.FixedArgs
	goos := targetGOOS()
	if alt, ok := cl.AltFuncs[goos]; ok && alt != "" {
		fn = alt
	}
	if alt, ok := cl.AltArgTypes[goos]; ok {
		argTypes = alt
	}
	if alt, ok := cl.AltFixedArgs[goos]; ok {
		fixed = alt
	}
	return fn, argTypes, fixed
}

// emitBuiltinCLib lowers a call to a C library function described by a
// builtin.CLibCall. It is the single highest-leverage builtin path: one
// implementation covers every builtin that is "just a libc call with a type
// fixup", which is the majority of the os/fs/process/net tables.
//
// The argument walk deliberately does NOT consume an argument slot for entries
// that are supplied by the compiler itself (FixedArgs / FixedArgGlobals /
// RetBuf's scratch buffer): those are ABI padding, not Nolang values. Legacy
// (build/llvm genCLibCall) advances its argument cursor for them too, which
// silently misaligns any builtin that declares a fixed argument before a real
// one.
func (c *codegen) emitBuiltinCLib(f *Function, inst *Inst, bm *builtin.BuiltinMethod) error {
	cl := bm.CLibCall
	if cl == nil || cl.FuncName == "" {
		return i18n.Errorf("ge824so3", "builtin %s: no CLibCall", inst.Sym)
	}
	fn, clibArgs, fixedArgs := clibResolve(cl)

	// RetBuf builtins (get-wd / host-name) write into a static 1024-byte
	// scratch buffer owned by the module.
	if cl.RetBuf && cl.BufGlobal != "" {
		c.global("@.mir-os-buf = private global [1024 x i8] zeroinitializer")
	}

	cRet := clibLLVMType(cl.RetType)
	var declArgs []string
	var argStrs []string
	var frees []string // NUL-terminated temporaries to release after the call
	ev := 0
	for i, at := range clibArgs {
		lt := clibLLVMType(at)
		declArgs = append(declArgs, lt)
		switch {
		case cl.RetBuf && i == 0 && at == builtin.LLVMI8Ptr && cl.BufGlobal != "":
			argStrs = append(argStrs, "i8* getelementptr inbounds ([1024 x i8], [1024 x i8]* @.mir-os-buf, i64 0, i64 0)")
			continue
		}
		if fv, ok := fixedArgs[i]; ok {
			argStrs = append(argStrs, lt+" "+fv)
			continue
		}
		if fg, ok := cl.FixedArgGlobals[i]; ok {
			argStrs = append(argStrs, fg)
			continue
		}
		if ev >= len(inst.Args) {
			argStrs = append(argStrs, lt+" "+clibZero(at))
			continue
		}
		av := inst.Args[ev]
		ev++
		if _, truncated := cl.TruncArgs[i]; truncated {
			srcTy, srcVal := c.loadVal(av)
			// D6 unified option rule: signed-int arithmetic yields `?T` even under
			// `#{overflow=...}` (the annotation only suppresses the err arm), so a
			// truncated builtin arg can arrive as %option. Peel the scalar payload
			// before coercing — `coerce("%option", …, iN)` has no widening rule and
			// would fail the build. Mirrors emitArith's operand unwrap.
			if tl := clibLLVMType(cl.TruncArgs[i]); isOptionType(srcTy) && isIntType(tl) {
				srcTy, srcVal = c.unwrapOptionOperand(av, srcTy, srcVal, tl)
			}
			v := c.coerce(srcTy, srcVal, clibLLVMType(cl.TruncArgs[i]))
			if v == "" {
				return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce arg %d from %s to %s in func %s", inst.Sym, i, srcTy, lt, f.Name)
			}
			argStrs = append(argStrs, clibLLVMType(cl.TruncArgs[i])+" "+v)
			continue
		}
		if cl.StrDataArg != nil && cl.StrDataArg[i] {
			// A C callee that WRITES into the buffer (read) must receive the
			// aliased source address when the argument is a copy-path slice;
			// a read-only consumer (write) keeps the plain data pointer.
			var p string
			if cl.OutDataArg != nil && cl.OutDataArg[i] {
				p = c.outDataPtrOf(av)
			} else {
				p = c.dataPtrOf(av)
			}
			if p == "" {
				return c.failAbort(inst, codegenTraceID, "builtin %s: arg %d is not a byte container in func %s", inst.Sym, i, f.Name)
			}
			argStrs = append(argStrs, "i8* "+p)
			continue
		}
		if at == builtin.LLVMStrPtr {
			p := c.cstrOf(av)
			if p == "" {
				srcTy, srcVal := c.loadVal(av)
				p = c.coerce(srcTy, srcVal, "i8*")
			} else {
				frees = append(frees, p)
			}
			if p == "" {
				return c.failAbort(inst, codegenTraceID, "builtin %s: cannot pass arg %d as i8* in func %s", inst.Sym, i, f.Name)
			}
			argStrs = append(argStrs, "i8* "+p)
			continue
		}
		srcTy, srcVal := c.loadVal(av)
		// %option into a scalar C argument: peel the payload (see the TruncArgs
		// note above — same D6 unified-option-rule rationale).
		if isOptionType(srcTy) && isIntType(lt) {
			srcTy, srcVal = c.unwrapOptionOperand(av, srcTy, srcVal, lt)
		}
		v := c.coerce(srcTy, srcVal, lt)
		if v == "" {
			return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce arg %d from %s to %s in func %s", inst.Sym, i, srcTy, lt, f.Name)
		}
		argStrs = append(argStrs, lt+" "+v)
	}
	argList := strings.Join(argStrs, ", ")
	c.decl(fmt.Sprintf("declare %s @%s(%s)", cRet, fn, strings.Join(declArgs, ", ")))
	// A variadic C callee must ALSO be called through an explicit function
	// type: LLVM's textual parser builds a `call` from the printed return type
	// plus the argument list when no type is spelled out, so
	// `call i32 @open(i8*, i32, i32)` parses as NON-variadic even though @open
	// is declared with `...`. llc then passes the mode argument in x2 WITHOUT
	// setting up the AArch64 varargs register save area, and libc's va_arg
	// reads stack garbage as the file mode — every file was created with
	// garbage permissions (test-open-read: 0140 instead of 0600, which made
	// the follow-up O_RDONLY open fail with EACCES). Spelling the type out
	// (`call i32 (i8*, i32, ...) @open(...)`) restores the varargs ABI.
	cTy := cRet
	if vt := variadicCallType(fn, cRet, declArgs); vt != "" {
		cTy = vt
	}

	dstLT := ""
	dstSlot := ""
	if inst.Dst > NoVal {
		dstLT, _ = c.ptype(inst.Dst)
		dstSlot = c.valSlot[inst.Dst]
	}

	switch {
	case cl.RetBuf:
		// The C call's own return value is discarded: the interesting output is
		// what it wrote into the scratch buffer.
		c.sb.WriteString(fmt.Sprintf("  call %s @%s(%s)\n", cTy, fn, argList))
		if dstLT == "%str-long" {
			if dstSlot == "" {
				return i18n.Errorf("beppq99h", "builtin %s: no result slot", inst.Sym)
			}
			buf := "getelementptr inbounds ([1024 x i8], [1024 x i8]* @.mir-os-buf, i64 0, i64 0)"
			r := c.treg("rb")
			c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_cstr(i8* %s)\n", r, buf))
			c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", r, dstSlot))
		}
	case cl.RetCStrToStr:
		// C returns `char*`; copy it onto the heap so MIR's drop can free it.
		// (libc static storage must never end up inside a %str-long.)
		p := c.treg("cp")
		c.sb.WriteString(fmt.Sprintf("  %s = call i8* @%s(%s)\n", p, fn, argList))
		if isOptionType(dstLT) && dstSlot != "" {
			// std declares the builtin as `?str` (e.g. os.get-env): NULL (unset)
			// -> nil (tag 1), non-NULL -> ok(str) (tag 0). str_from_cstr maps NULL
			// to a zeroed, un-owned %str-long, so storing the payload unconditionally
			// is safe — the nil arm's slot holds {0,0,null} and emitOptionDrop only
			// frees it under tag 0.
			if !c.optionPayloadInline("%str-long") {
				return c.failAbort(inst, codegenTraceID, "builtin %s: ?str option result needs an inline option slot (option-payload-inline-threshold >= 16)", inst.Sym)
			}
			isNil := c.treg("c2n")
			c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8* %s, null\n", isNil, p))
			tag := c.treg("c2t")
			c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 1, i64 0\n", tag, isNil))
			sr := c.treg("c2s")
			c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_cstr(i8* %s)\n", sr, p))
			c.optStoreTag(dstSlot, "%str-long", 0)
			c.optStoreTagValue(dstSlot, "%str-long", tag)
			c.optStoreInlinePayload(dstSlot, "%str-long", "%str-long", sr)
		} else if dstLT == "%str-long" && dstSlot != "" {
			r := c.treg("c2s")
			c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_cstr(i8* %s)\n", r, p))
			c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", r, dstSlot))
		}
	case cl.RetExt != nil:
		r := c.treg("cr")
		c.sb.WriteString(fmt.Sprintf("  %s = call %s @%s(%s)\n", r, cTy, fn, argList))
		if dstLT != "" && dstSlot != "" {
			v := c.coerce(cRet, r, dstLT)
			if v == "" {
				return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce result %s to %s in func %s", inst.Sym, cRet, dstLT, f.Name)
			}
			c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		}
	case cl.CmpRet:
		// POSIX convention: 0 means success. Nolang models that as a bool.
		r := c.treg("cr")
		c.sb.WriteString(fmt.Sprintf("  %s = call %s @%s(%s)\n", r, cTy, fn, argList))
		if dstLT != "" && dstSlot != "" {
			cmp := c.treg("cc")
			c.sb.WriteString(fmt.Sprintf("  %s = icmp eq %s %s, 0\n", cmp, cRet, r))
			v := c.coerce("i1", cmp, dstLT)
			if v == "" {
				return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce bool result to %s in func %s", inst.Sym, dstLT, f.Name)
			}
			c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		}
	default:
		if cRet == "void" {
			c.sb.WriteString(fmt.Sprintf("  call void @%s(%s)\n", fn, argList))
		} else {
			r := c.treg("cr")
			c.sb.WriteString(fmt.Sprintf("  %s = call %s @%s(%s)\n", r, cTy, fn, argList))
			if dstLT != "" && dstSlot != "" {
				v := c.coerce(cRet, r, dstLT)
				if v == "" {
					return c.failAbort(inst, codegenTraceID, "builtin %s: cannot coerce result %s to %s in func %s", inst.Sym, cRet, dstLT, f.Name)
				}
				c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
			}
		}
	}
	for _, p := range frees {
		c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", p))
	}
	return nil
}

// ---------------------------------------------------------------------------
// LLVMConv: scalar conversions
// ---------------------------------------------------------------------------

// emitBuiltinConv lowers the LLVMConv flavour (i64<->f64, f32<->f64, and the
// unsigned / narrowing members of the conversion matrix). The MIR type system
// has no f32 — every float is spelled `double` — so the f32<->f64 pair cannot
// change storage width; instead F64ToF32 round-trips the value through a real
// `float` (fptrunc+fpext) to reproduce f32 precision loss, and F32ToF64 is a
// no-op copy. Float→int conversions use the saturating intrinsics (see
// emitFptSat) — a bare fptosi on an out-of-range/NaN operand is poison and
// lets opt delete or corrupt the following code.
func (c *codegen) emitBuiltinConv(f *Function, inst *Inst, bm *builtin.BuiltinMethod) error {
	if len(inst.Args) == 0 {
		return i18n.Errorf("06r4gtr3", "builtin %s: missing operand", inst.Sym)
	}
	srcTy, srcVal := c.loadVal(inst.Args[0])
	// An option flowing into a scalar conversion carries the value in its
	// payload field (the nil/err arms have already returned at this point), so
	// peel it before coercing. See peelOptionValue.
	if pt, pv := c.peelOptionValue(inst.Args[0]); pv != "" {
		srcTy, srcVal = pt, pv
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("beppq99h", "builtin %s: no result slot", inst.Sym)
	}
	// 參數型別攜帶 MIR 丟失的小數寬度（u64 攤平為 i64、f32 一律以 double
	// 承載）：I64ToFP/UIToFP 的源操作數寬度按 Params[0] 还原，Trunc/FPTo*
	// 的目標寬度按 Return[0] 判 i32/i16/i8，符號性另由 builtinIsUnsigned 现取。
	paramSrcLT := srcTy
	if len(bm.Params) > 0 {
		if lt := llvmLTOfParam(bm.Params[0]); lt != "" {
			paramSrcLT = lt
		}
	}
	r := c.treg("cnv")
	switch *bm.LLVMConv {
	case builtin.LLVMConvI64ToFP:
		c.sb.WriteString(fmt.Sprintf("  %s = sitofp %s %s to %s\n", r, paramSrcLT, srcVal, dstLT))
	case builtin.LLVMConvUIToFP:
		c.sb.WriteString(fmt.Sprintf("  %s = uitofp %s %s to %s\n", r, paramSrcLT, srcVal, dstLT))
	case builtin.LLVMConvFPToI64:
		// 饱和目标宽度取「语言型别」（Return[0]）：MIR 把 i32 摊平为 i64，
		// 若直接饱和到 i64 会漏掉 i32 上界。先 sat 到语言宽度，再按符号性
		// 拓宽回摊平的槽位宽度。
		dstUnsig := len(bm.Return) > 0 && builtinIsUnsigned(bm.Return[0])
		langLT := dstLT
		if len(bm.Return) > 0 {
			if lt := llvmLTOfParam(bm.Return[0]); lt != "" {
				langLT = lt
			}
		}
		if err := c.emitFptSat(r, srcTy, srcVal, langLT, dstUnsig); err != nil {
			return i18n.Errorf("wtg6ai3v", "builtin %s: %w", inst.Sym, err)
		}
		if w := c.widenToSlot(r, langLT, dstLT, dstUnsig); w != "" {
			r = w
		}
	case builtin.LLVMConvFPToUI:
		// 無號與否由「目標」型別決定（f64-to-u64 的 Params[0] 是 f64）。
		dstUnsig := len(bm.Return) > 0 && builtinIsUnsigned(bm.Return[0])
		langLT := dstLT
		if len(bm.Return) > 0 {
			if lt := llvmLTOfParam(bm.Return[0]); lt != "" {
				langLT = lt
			}
		}
		if err := c.emitFptSat(r, srcTy, srcVal, langLT, dstUnsig); err != nil {
			return i18n.Errorf("wtg6ai3v", "builtin %s: %w", inst.Sym, err)
		}
		if w := c.widenToSlot(r, langLT, dstLT, dstUnsig); w != "" {
			r = w
		}
	case builtin.LLVMConvTrunc:
		toLT := dstLT
		if len(bm.Return) > 0 {
			if lt := llvmLTOfParam(bm.Return[0]); lt != "" {
				toLT = lt
			}
		}
		c.sb.WriteString(fmt.Sprintf("  %s = trunc %s %s to %s\n", r, srcTy, srcVal, toLT))
		if w := c.widenToSlot(r, toLT, dstLT, false); w != "" {
			r = w
		}
	case builtin.LLVMConvF64ToF32:
		// Native f32: the destination slot is a real LLVM float, so narrowing
		// is a plain fptrunc double -> float (the precision loss is the value
		// itself, 0.1 -> 0.10000000149..., no round-trip needed).
		v := c.coerce(srcTy, srcVal, dstLT)
		if v == "" {
			return i18n.Errorf("16fmyjhh", "builtin %s: cannot coerce %s to %s", inst.Sym, srcTy, dstLT)
		}
		c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		return nil
	case builtin.LLVMConvF32ToF64:
		// Native f32: widening is a real fpext float -> double.
		v := c.coerce(srcTy, srcVal, dstLT)
		if v == "" {
			return i18n.Errorf("16fmyjhh", "builtin %s: cannot coerce %s to %s", inst.Sym, srcTy, dstLT)
		}
		c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		return nil
	case builtin.LLVMConvIntExtend:
		// 整數拓寬。MIR 把 i16/i32/i64 攤平到同一槽寬，所以大部分組合
		// （i32.to-i64 等）在 LLVM 層沒有寬度差，是純搬運；真正的 cast
		// 只發生在 i8 車道。
		//
		// 符號性取註冊表的 ReceiverType，不看 LLVM 型別：byte 與 i8 都是
		// i8 槽，byte 要 zext（200 → 200），i8 要 sext（-1 → -1）。這與
		// emitMove 的 intSlotCastOp 口徑一致，但刻意不調用 c.coerce
		// —— coerce 對 i8→i64 恆發 zext，會把 i8 的負值變成 255。
		if srcTy == dstLT {
			r = srcVal
			break
		}
		op := "sext"
		switch bm.ReceiverType {
		case builtin.ReceiverByte, builtin.ReceiverU8, builtin.ReceiverU16,
			builtin.ReceiverU32, builtin.ReceiverU64, builtin.ReceiverU128:
			op = "zext"
		}
		c.sb.WriteString(fmt.Sprintf("  %s = %s %s %s to %s\n", r, op, srcTy, srcVal, dstLT))
	default:
		return i18n.Errorf("y4yjmhz2", "builtin %s: unknown LLVMConv kind %d", inst.Sym, *bm.LLVMConv)
	}
	// 發射結果可能比槽位窄（如 Trunc 到 i32 而 MIR 槽位攤平為 i64），
	// 統一經 coerce 补齐到 dstLT 再入槽。
	out := c.coerce(dstLT, r, dstLT)
	if out == "" {
		return i18n.Errorf("16fmyjhh", "builtin %s: cannot coerce %s to %s", inst.Sym, r, dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, out, dstLT, dstSlot))
	return nil
}

// builtinIsUnsigned reports whether a registered parameter/return type is one
// of the unsigned integer kinds. MIR flattens u64 to i64, so conversion
// emitters must read signedness from the language-level type.
func builtinIsUnsigned(t parser.Type) bool {
	switch t {
	case parser.TypeU8, parser.TypeU16, parser.TypeU32, parser.TypeU64, parser.TypeU128, parser.TypeByte:
		return true
	}
	return false
}

// emitFptSat emits a SATURATING float→int conversion into register r.
// A bare `fptosi`/`fptoui` on NaN/±Inf/an out-of-range operand is poison in
// LLVM: opt is entitled to delete every instruction that consumes the result
// (observed: print statements after an overflowing conversion simply never
// executed, exit 0). The saturating intrinsics clamp to the target's min/max
// instead (NaN → 0), which matches the legacy backend's sprintf behavior of
// always producing a definite number. dstLT must be a concrete integer LLVM
// type (i8/i16/i32/i64); float sources go through llvm.fptosi.sat.f32 via the
// src type name embedded in the intrinsic id.
func (c *codegen) emitFptSat(r, srcTy, srcVal, dstLT string, unsig bool) error {
	if _, ok := intWidth(dstLT); !ok {
		return i18n.Errorf("r80hkipt", "saturating conversion: non-integer destination %q", dstLT)
	}
	fn := fmt.Sprintf("llvm.fptosi.sat.%s.%s", dstLT, srcTy)
	if unsig {
		fn = fmt.Sprintf("llvm.fptoui.sat.%s.%s", dstLT, srcTy)
	}
	c.sb.WriteString(fmt.Sprintf("  %s = call %s @%s(%s %s)\n", r, dstLT, fn, srcTy, srcVal))
	return nil
}

// widenToSlot widens a value emitted at the language width (fromLT, e.g. i32
// for an i32/u32 target) back up to the flattened MIR slot width (toLT, e.g.
// i64). MIR flattens every narrow integer to i64, so saturating/truncating only
// to the language width would leave an i32 that must be extended before it can
// be stored through the i64 slot. Signed targets use sext, unsigned use zext —
// using the wrong one sign-extends a u32 (0xFFFFFFFF → -1). Returns "" when no
// widening is needed (fromLT already equals or exceeds toLT).
func (c *codegen) widenToSlot(v, fromLT, toLT string, unsig bool) string {
	if fromLT == toLT {
		return ""
	}
	fw, fok := intWidth(fromLT)
	tw, tok := intWidth(toLT)
	if !fok || !tok || fw >= tw {
		return ""
	}
	op := "sext"
	if unsig {
		op = "zext"
	}
	r := c.treg("ws")
	c.sb.WriteString(fmt.Sprintf("  %s = %s %s %s to %s\n", r, op, fromLT, v, toLT))
	return r
}

// llvmLTOfParam maps a registered parser.Type to its LLVM scalar type, only for
// the integer/float scalars the conversion emitters enumerate (returns "" for
// composites so the caller keeps the value-derived type).
func llvmLTOfParam(t parser.Type) string {
	switch t {
	case parser.TypeI8, parser.TypeU8, parser.TypeByte:
		return "i8"
	case parser.TypeI16, parser.TypeU16:
		return "i16"
	case parser.TypeI32, parser.TypeU32:
		return "i32"
	case parser.TypeI64, parser.TypeU64:
		return "i64"
	case parser.TypeI128, parser.TypeU128:
		return "i128"
	case parser.TypeF32, parser.TypeF64:
		return "double"
	}
	return ""
}

// ---------------------------------------------------------------------------
// ForwardFunc: named, hand-written lowerings
// ---------------------------------------------------------------------------

// emitBuiltinForward lowers a ForwardFunc builtin. These have no uniform ABI —
// each is a small piece of inline IR — so they are handled by name. Unknown
// names report a gap (the caller's strangler-fig then falls back to legacy),
// which keeps MIR honest: it never emits a guess.
func (c *codegen) emitBuiltinForward(f *Function, inst *Inst, bm *builtin.BuiltinMethod) error {
	if isRawVFSBuiltin(bm.ForwardFunc) {
		return c.emitBuiltinRawVFS(inst, bm.ForwardFunc)
	}
	switch bm.ForwardFunc {
	case "with-cap", "with-len", "with-len-cap", "with-bound":
		return c.emitBuiltinAlloc(inst, bm.ForwardFunc)
	case "chan-len", "chan-cap", "chan-close", "chan-recv", "chan-send", "chan-try-recv", "chan-recv-timeout":
		return c.emitBuiltinChanMethod(f, inst, bm.ForwardFunc)
	case "chars-new":
		return c.emitBuiltinCharsNew(inst)
	case "eprint":
		return c.emitBuiltinEprint(inst)
	case "get-arch":
		return c.emitBuiltinArch(inst)
	case "str-len", "vec-len", "str-len-bytes":
		return c.emitBuiltinLen(inst, bm.ForwardFunc)
	case "str-bytes":
		return c.emitBuiltinStrBytes(inst)
	case "str-from-bytes":
		return c.emitBuiltinStrFromBytes(inst)
	case "str-from-bytes-copy":
		return c.emitBuiltinStrFromBytesCopy(inst)
	case "str-slice-bytes":
		return c.emitBuiltinStrSliceBytes(inst)
	case "str-_len", "str-_cap", "str-_data", "str-_set-len", "str-_set-cap", "str-_set-data", "txt-_len", "txt-_data", "txt-_set-len":
		return c.emitBuiltinPrivateField(inst, bm.ForwardFunc)
	case "str-clear":
		return c.emitBuiltinStrClear(inst)
	case "str-push-bytes":
		return c.emitBuiltinStrPushBytes(inst)
	case "math-clamp":
		return c.emitBuiltinMath(inst, bm.ForwardFunc)
	case "str-to-bool":
		return c.emitBuiltinStrToBool(inst)
	case "bool-to-str":
		return c.emitBuiltinBoolToStr(inst)
	case "vec-push":
		return c.emitBuiltinVecPush(inst)
	case "vec-clear":
		return c.emitBuiltinVecClear(inst)
	case "vec-pop":
		return c.emitBuiltinVecPop(inst)
	case "vec-reverse":
		return c.emitBuiltinVecReverse(inst)
	case "vec-insert":
		return c.emitBuiltinVecInsert(inst)
	case "vec-remove":
		return c.emitBuiltinVecRemove(inst)
	case "vec-sort-asc":
		return c.emitBuiltinVecSort(inst, true)
	case "vec-sort-desc":
		return c.emitBuiltinVecSort(inst, false)
	case "vec-truncate":
		return c.emitBuiltinVecTruncate(inst)
	case "uname":
		return c.emitBuiltinUname(inst)
	case "net-icmp-open":
		return c.emitBuiltinNetIcmpOpen(inst)
	case "unix-listen":
		return c.emitBuiltinUnixListen(inst)
	case "unix-dial":
		return c.emitBuiltinUnixDial(inst)
	case "win-wsa-startup":
		return c.emitBuiltinWinWsaStartup(inst)
	case "net-dial":
		return c.emitBuiltinNetDial(inst)
	case "net-listen":
		return c.emitBuiltinNetListen(inst)
	case "net-accept":
		return c.emitBuiltinNetAccept(inst)
	case "net-accept-nb":
		return c.emitBuiltinNetAcceptNb(inst)
	case "net-recv-nb":
		return c.emitBuiltinNetRecvNb(inst)
	case "net-udp-sendto":
		return c.emitBuiltinNetUdpSendTo(inst)
	case "net-udp-recvfrom":
		return c.emitBuiltinNetUdpRecvFrom(inst)
	case "net-udp-open":
		return c.emitBuiltinNetUdpOpen(inst)
	case "net-send":
		return c.emitBuiltinNetSend(inst)
	case "net-send-nb":
		return c.emitBuiltinNetSendNb(inst)
	case "net-recv":
		return c.emitBuiltinNetRecv(inst)
	case "net-socketpair":
		return c.emitBuiltinNetSocketPair(inst, 1)
	case "net-socketpair-dgram":
		return c.emitBuiltinNetSocketPair(inst, 2)
	case "net-poll":
		return c.emitBuiltinNetPoll(inst)
	case "net-set-recv-timeout":
		return c.emitBuiltinNetSetRecvTimeout(inst)
	case "read-file":
		return c.emitBuiltinReadFile(inst)
	case "utime":
		return c.emitBuiltinUtime(inst)
	case "get-priority":
		return c.emitBuiltinGetPriority(inst)
	case "get-errno":
		return c.emitBuiltinGetErrno(inst)
	case "read-stdin-line":
		return c.emitBuiltinGetLine(inst)
	case "sysctl":
		return c.emitBuiltinSysctl(inst)
	case "process-waitpid":
		return c.emitBuiltinWaitpid(inst)
	case "process-waitpid-nohang":
		return c.emitBuiltinWaitpidNohang(inst)
	case "process-pipe":
		return c.emitBuiltinPipe(inst)
	case "process-exec-shell":
		return c.emitBuiltinExecShell(inst)
	case "process-exec":
		return c.emitBuiltinProcessExec(inst)
	case "load-le-u16", "load-le-u32", "load-le-u64":
		return c.emitBuiltinLoadLE(f, inst, bm.ForwardFunc)
	case "store-le-u32":
		return c.emitBuiltinStoreLE(f, inst)
	case "eq-raw":
		return c.emitBuiltinEqRaw(inst)
	case "rotate-left", "rotate-right":
		return c.emitBuiltinRotate(f, inst, bm.ForwardFunc)
	case "f64-to-bits", "u64-from-bits":
		return c.emitBuiltinBits(inst, bm.ForwardFunc)
	case "cancel":
		return c.emitBuiltinAsyncCancel(inst)
	case "cancelled":
		return c.emitBuiltinAsyncCancelled(inst)
	case "set-timeout":
		return c.emitBuiltinAsyncSetTimeout(inst)
	case "set-current-timeout":
		return c.emitBuiltinAsyncSetCurrentTimeout(inst)
	case "async-yield":
		return c.emitBuiltinAsyncYield(inst)
	case "join-enter":
		return c.emitJoinEnter()
	case "join-push":
		return c.emitJoinPush(inst)
	case "thread-join-push":
		return c.emitThreadJoinPush(inst)
	case "join-leave":
		return c.emitJoinLeave()
	case "atomic-addr",
		"atomic-load", "atomic-store", "atomic-swap", "atomic-cas",
		"atomic-add", "atomic-sub", "atomic-and", "atomic-or", "atomic-xor",
		"atomic-fence":
		return c.emitBuiltinAtomic(inst, bm.ForwardFunc)
	case "write-file":
		return c.emitBuiltinWriteFile(inst)
	case "read-dir":
		return c.emitBuiltinReadDir(inst)
	case "str-truncate":
		return c.emitBuiltinStrTruncate(inst)
	case "args-list":
		return c.emitBuiltinArgsList(inst)
	case "args-get":
		return c.emitBuiltinArgsGet(inst)
	case "getgroups":
		return c.emitBuiltinGetGroups(inst)
	case "getgrouplist":
		return c.emitBuiltinGetGrouplist(inst)
	case "syslog":
		return c.emitBuiltinSyslog(inst)
	case "readlink":
		// Windows has no readlink(2): lower through the Win32 reparse-point
		// path. Elsewhere the C-call table (forward_call.go) handles it.
		if targetGOOS() == "windows" {
			return c.emitBuiltinReadlinkWindows(inst)
		}
		if spec := forwardCSpecOf("readlink"); spec != nil {
			return c.emitCCall(inst, spec)
		}
	case "win-find-first-file":
		// fs.list-dir's Win32 body only compiles for win-* targets; the trio has
		// no C-call-table shape (heap-threaded handle), so lower it bespoke.
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinFindFirstFile(inst)
		}
	case "win-find-next-file":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinFindNextFile(inst)
		}
	case "win-find-close":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinFindClose(inst)
		}
	case "win-create-pipe":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinCreatePipe(inst)
		}
	case "win-close-handle":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinCloseHandle(inst)
		}
	case "win-write-pipe":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinWritePipe(inst)
		}
	case "win-read-pipe":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinReadPipe(inst)
		}
	case "win-get-std-handle":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinGetStdHandle(inst)
		}
	case "win-wait-process":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinWaitProcess(inst)
		}
	case "win-get-exit-code":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinGetExitCode(inst)
		}
	case "win-terminate-process":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinTerminateProcess(inst)
		}
	case "win-create-process":
		if targetGOOS() == "windows" {
			return c.emitBuiltinWinCreateProcess(inst)
		}
	}
	// Generic C call: the whole point of forward_call.go. Consulted LAST so a
	// bespoke handler always wins, but it turns "add a POSIX builtin" from a new
	// emitter into a single table entry.
	if spec := forwardCSpecOf(bm.ForwardFunc); spec != nil {
		return c.emitCCall(inst, spec)
	}
	// The builtin has a plain-C shape, but the C runtime of the TARGET does not
	// provide the function. Report it here (nolang-level, with the builtin's
	// name) instead of letting it become an `undefined symbol` at link time.
	if why := forwardCSpecUnavailable(bm.ForwardFunc); why != "" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: %s in func %s", inst.Sym, why, c.curFuncNameForFail())
	}
	return c.failAbort(inst, codegenTraceID, "unsupported builtin %s (ForwardFunc=%q) in func %s", inst.Sym, bm.ForwardFunc, f.Name)
}

// emitBuiltinEqRaw lowers `a.eq(b, n)` (builtin `str.eq`, ForwardFunc
// "eq-raw"): compare the first n bytes of two strings with memcmp and return
// whether they are equal. Mirrors the legacy backend (build/llvm/call.go
// "eq-raw"), which emits memcmp(a_data, b_data, n) == 0 and zero-extends the
// i1 to the boolean result slot. Without it the generic dispatch fell through
// to "unsupported builtin str.eq" (tests/str-more.no (renamed from str-test.no)).
func (c *codegen) emitBuiltinEqRaw(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("mzxtskah", "eq-raw: needs (receiver, b, n)")
	}
	ap := c.dataPtrOf(inst.Args[0])
	if ap == "" {
		return i18n.Errorf("qadj6ck6", "eq-raw: cannot take data pointer of receiver")
	}
	bp := c.dataPtrOf(inst.Args[1])
	if bp == "" {
		return i18n.Errorf("cw348wnl", "eq-raw: cannot take data pointer of arg 1")
	}
	nT, nV := c.loadVal(inst.Args[2])
	n := c.coerce(nT, nV, "i64")
	if n == "" {
		n = nV
	}
	// An empty str literal is the zero value: len = 0, data = NULL. Calling
	// memcmp(NULL, …, n) with n > 0 reads NULL and crashes (trace/BPT trap).
	// Zero-length comparison is always equal; a NULL pointer with n > 0 is
	// unequal. Only the all-non-NULL, n > 0 case reaches memcmp.
	nZero := c.treg("eqz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, 0\n", nZero, n))
	apNull := c.treg("eqan")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8* %s, null\n", apNull, ap))
	bpNull := c.treg("eqbn")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8* %s, null\n", bpNull, bp))
	anyNull := c.treg("eqnn")
	c.sb.WriteString(fmt.Sprintf("  %s = or i1 %s, %s\n", anyNull, apNull, bpNull))
	skip := c.treg("eqsk")
	c.sb.WriteString(fmt.Sprintf("  %s = or i1 %s, %s\n", skip, nZero, anyNull))
	skipL := c.label("eq.skip")
	cmpL := c.label("eq.cmp")
	doneL := c.label("eq.done")
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", skip, skipL, cmpL))
	c.sb.WriteString(skipL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneL))
	c.sb.WriteString(cmpL + ":\n")
	c.decl("declare i32 @memcmp(i8*, i8*, i64)")
	cmp := c.treg("eqc")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @memcmp(i8* %s, i8* %s, i64 %s)\n", cmp, ap, bp, n))
	cmpeq := c.treg("eqr")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", cmpeq, cmp))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneL))
	c.sb.WriteString(doneL + ":\n")
	eq := c.treg("eqp")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i1 [ %s, %%%s ], [ %s, %%%s ]\n", eq, nZero, skipL, cmpeq, cmpL))
	if inst.Dst <= NoVal {
		return nil
	}
	dstT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("y2vkykls", "eq-raw: no result slot")
	}
	if dstT == "" {
		dstT = "i1"
	}
	v := c.coerce("i1", eq, dstT)
	if v == "" {
		return i18n.Errorf("04tb4mwj", "eq-raw: cannot store i1 into %s", dstT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstT, v, dstT, dstSlot))
	return nil
}

// emitBuiltinAsyncCancel lowers `cancel(h)`: set the task's cancelled flag
// (%task field 3 = true). `h` is MIR's opaque handle — the i64 that OpRun
// stored (ptrtoint of the heap %task i8*), so it is inttoptr'd back to %task*
// here. Mirrors legacy build/llvm/call_stdlib.go verbatim: the generated
// async_wrapper.N checks this flag on entry and, when set, marks the task done
// WITHOUT running the target (graceful abort), so a later `awy h` returns the
// zero value — exactly std/async.no's documented contract ("若已取消则立即返回，
// r 为 zero value").
func (c *codegen) emitBuiltinAsyncCancel(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("ruwo1dvw", "cancel: missing task handle")
	}
	lt, hreg := c.loadVal(inst.Args[0])
	taskT := hreg
	switch lt {
	case "i64":
		taskT = c.treg("acan.t")
		c.sb.WriteString(fmt.Sprintf("  %s = inttoptr i64 %s to %%task*\n", taskT, hreg))
	case "i8*":
		taskT = c.treg("acan.t")
		c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %%task*\n", taskT, hreg))
	}
	gep := c.treg("acan.gep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 3\n", gep, taskT))
	c.sb.WriteString(fmt.Sprintf("  store i1 true, i1* %s\n", gep))
	return nil
}

// emitBuiltinAsyncSetTimeout lowers `__set-timeout(h, ms)`, the compiler-internal
// hook DesugarAsyncGroups emits right after a `co` spawn whose statement carried
// `#{timeout = <ms>}`.
//
// It writes ONE field: %task.deadline_ms = now_ms + ms (0 when ms <= 0, i.e.
// "no deadline"). Absolute milliseconds rather than a duration, so every later
// check is a single compare and the deadline survives an arbitrary number of
// parks without accumulating rounding error.
//
// The timeout is COOPERATIVE by construction: nothing wakes a parked task, and
// no preemption exists. `cancelled()` compares the clock against this field, so
// a task observes the timeout at its next check point — the same contract as
// `cancel(h)`. A task that never checks, or that is parked forever on a channel,
// cannot be interrupted; that is the model's documented limit, not a bug here.
func (c *codegen) emitBuiltinAsyncSetTimeout(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("st1t0o0a", "set-timeout: missing task handle or milliseconds")
	}
	lt, hreg := c.loadVal(inst.Args[0])
	taskT := hreg
	switch lt {
	case "i64":
		taskT = c.treg("asto.t")
		c.sb.WriteString(fmt.Sprintf("  %s = inttoptr i64 %s to %%task*\n", taskT, hreg))
	case "i8*":
		taskT = c.treg("asto.t")
		c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %%task*\n", taskT, hreg))
	}
	msLT, msReg := c.loadVal(inst.Args[1])
	ms64 := c.coerce(msLT, msReg, "i64")
	if ms64 == "" {
		return i18n.Errorf("st1t0o0b", "set-timeout: milliseconds lowered to %s, want an integer", msLT)
	}
	now := c.treg("asto.now")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @nolang.now_ms()\n", now))
	sum := c.treg("asto.sum")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, %s\n", sum, now, ms64))
	pos := c.treg("asto.pos")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, 0\n", pos, ms64))
	dl := c.treg("asto.dl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", dl, pos, sum))
	gep := c.treg("asto.gep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 11\n", gep, taskT))
	// A spawn inherits its parent's deadline, so this must not EXTEND it:
	// keep the earlier of (inherited, now+ms). Zero means "none".
	oldDl := c.treg("asto.old")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", oldDl, gep))
	hasOld := c.treg("asto.hasold")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i64 %s, 0\n", hasOld, oldDl))
	hasNew := c.treg("asto.hasnew")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i64 %s, 0\n", hasNew, dl))
	both := c.treg("asto.both")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", both, hasOld, hasNew))
	earlier := c.treg("asto.earlier")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", earlier, oldDl, dl))
	minBoth := c.treg("asto.minboth")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", minBoth, earlier, oldDl, dl))
	noBoth := c.treg("asto.noboth")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", noBoth, hasOld, oldDl, dl))
	finalDl := c.treg("asto.final")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", finalDl, both, minBoth, noBoth))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", finalDl, gep))
	return nil
}

// emitBuiltinAsyncSetCurrentTimeout lowers `__set-current-timeout(ms)`, emitted
// inside the forked CHILD branch of an `pr` with `#{timeout = <ms>}`.
//
// There is no task handle on that side: `pr` returns a pid, and the inherited
// @nolang_current_task may be null. The deadline therefore lives in a global
// owned by this process image. fork gives the child a private copy, so the
// parent and sibling processes never see each other's deadline. cancelled()
// reads this global in both its null-task and live-task arms.
func (c *codegen) emitBuiltinAsyncSetCurrentTimeout(inst *Inst) error {
	if len(inst.Args) < 1 {
		return nil
	}
	lt, reg := c.loadVal(inst.Args[0])
	ms64 := c.coerce(lt, reg, "i64")
	if ms64 == "" {
		return nil
	}
	now := c.treg("asct.now")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @nolang.now_ms()\n", now))
	sum := c.treg("asct.sum")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, %s\n", sum, now, ms64))
	pos := c.treg("asct.pos")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, 0\n", pos, ms64))
	dl := c.treg("asct.dl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", dl, pos, sum))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* @nolang_process_deadline_ms\n", dl))
	return nil
}

// emitBuiltinAsyncCancelled lowers `cancelled()`: cooperative
// self-cancellation check. It reads @nolang_current_task (the task the
// scheduler is currently running) and returns its cancelled flag (field 3).
// When no task is current (e.g. a top-level `awy` sync drive, or a non-async
// context) current_task is null, so the null arm yields false — matching the
// legacy comment "若当前不在异步任务中...安全返回 false". The i1 result is
// materialized via phi across the null/load arms (never dereferencing null) and
// coerced into the destination slot's type (i1 or i64).
func (c *codegen) emitBuiltinAsyncCancelled(inst *Inst) error {
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("7t8ke5g1", "cancelled: no result slot")
	}
	// Deadline flags first: the common case (no timeout anywhere) must NOT call
	// now_ms() — this is a per-check-point primitive in every std receive loop,
	// and a clock call on each would-block iteration cost ~14% on HTTPS
	// keep-alive. The clock is fetched only inside the arms that have a deadline.
	pdl := c.treg("acur.pdl")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* @nolang_process_deadline_ms\n", pdl))
	phas := c.treg("acur.phas")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i64 %s, 0\n", phas, pdl))
	cur := c.treg("acur.cur")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** @nolang_current_task\n", cur))
	isNull := c.treg("acur.isnull")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8* %s, null\n", isNull, cur))

	nullL := c.label("acur.null")
	loadL := c.label("acur.load")
	nullNowL := c.label("acur.nullnow")
	nullFalseL := c.label("acur.nullfalse")
	loadNowL := c.label("acur.loadnow")
	loadNoClockL := c.label("acur.loadnoclk")
	doneL := c.label("acur.done")

	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", isNull, nullL, loadL))

	// NULL arm: only the process-level deadline can apply.
	c.sb.WriteString(nullL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", phas, nullNowL, nullFalseL))
	c.sb.WriteString(nullNowL + ":\n")
	pnow1 := c.treg("acur.pnow1")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @nolang.now_ms()\n", pnow1))
	pexp := c.treg("acur.pexp")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, %s\n", pexp, pnow1, pdl))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneL))
	c.sb.WriteString(nullFalseL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneL))

	// LIVE TASK arm: own cancelled flag plus both deadlines.
	c.sb.WriteString(loadL + ":\n")
	cast := c.treg("acur.cast")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %%task*\n", cast, cur))
	gep := c.treg("acur.gep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 3\n", gep, cast))
	flag := c.treg("acur.can")
	c.sb.WriteString(fmt.Sprintf("  %s = load i1, i1* %s\n", flag, gep))
	dgep := c.treg("acur.dgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%task, %%task* %s, i32 0, i32 11\n", dgep, cast))
	dl := c.treg("acur.dl")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", dl, dgep))
	dhas := c.treg("acur.hasdl")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i64 %s, 0\n", dhas, dl))
	anyDL := c.treg("acur.anydl")
	c.sb.WriteString(fmt.Sprintf("  %s = or i1 %s, %s\n", anyDL, phas, dhas))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", anyDL, loadNowL, loadNoClockL))
	c.sb.WriteString(loadNowL + ":\n")
	pnow2 := c.treg("acur.pnow2")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @nolang.now_ms()\n", pnow2))
	pexp2 := c.treg("acur.pexp2")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, %s\n", pexp2, pnow2, pdl))
	ptime := c.treg("acur.ptime")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", ptime, phas, pexp2))
	dexp := c.treg("acur.exp")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, %s\n", dexp, pnow2, dl))
	dtime := c.treg("acur.timed")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", dtime, dhas, dexp))
	timedAny := c.treg("acur.tany")
	c.sb.WriteString(fmt.Sprintf("  %s = or i1 %s, %s\n", timedAny, ptime, dtime))
	canNow := c.treg("acur.cannow")
	c.sb.WriteString(fmt.Sprintf("  %s = or i1 %s, %s\n", canNow, flag, timedAny))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneL))
	c.sb.WriteString(loadNoClockL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneL))

	c.sb.WriteString(doneL + ":\n")
	phi := c.treg("acur.phi")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i1 [ %s, %%%s ], [ false, %%%s ], [ %s, %%%s ], [ %s, %%%s ]\n",
		phi, pexp, nullNowL, nullFalseL, canNow, loadNowL, flag, loadNoClockL))
	v := c.coerce("i1", phi, dstLT)
	if v == "" {
		return i18n.Errorf("p215kqvl", "cancelled: cannot store i1 into %s", dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// emitBuiltinAsyncYield lowers `async-yield()`. In an `-async` function used as
// a top-level statement the legacy backend rewrites this into a coroutine
// suspend point (coro.go); MIR has no coroutine state transformation, so it
// always takes the degenerate path — call @nolang_async_yield, which re-enqueues
// the current task and returns. Returns void (no destination).
func (c *codegen) emitBuiltinAsyncYield(inst *Inst) error {
	c.sb.WriteString("  call void @nolang_async_yield()\n")
	return nil
}

// join-set runtime. DesugarAsyncGroups inserts __join-enter / __join-push /
// __join-leave around an `awy { ... }` group whose `co` statements live in a
// control-flow arm (loop/if/match), where a static per-spawn handle binding
// cannot survive cross-iteration rebinding. The set is a fixed-size global
// stack of handle arrays; a group records each OpRun handle, and at its tail
// drains the ready queue and retires exactly one reference per recorded handle.
// The declarations below are emitted once by emitAsyncScheduler.
const (
	joinMaxFrames  = 64   // max nested join sets
	joinMaxHandles = 1024 // max deferred spawns per group
	// %joinframe = { i8* prev, i32 n, i32 depth, [joinMaxHandles x i64] }:
	// 8 + 4 + 4 padding/fields, then the handle array.
	joinFrameBytes = 16 + joinMaxHandles*8
)

// netConnectTimeoutSeconds 是 net-dial 里 connect(2) 的超时（秒）。
//
// connect 本身没有超时参数，对端被黑洞掉时只能等内核的 SYN 重传预算
// （Linux 默认 tcp_syn_retries=6 ⇒ 约 127 秒）。而一次逻辑上的「连接一次」
// 在实际代码里会被放大成好几次 connect（dns.dial 的 IP 回退、TLS 1.2 回退
// 重新 dial），所以必须把单次 connect 压到几秒，否则一次 git ls-remote
// 就能把同步拖到十几分钟（2026-12-13 nohub CI 的实测故障）。
//
// darwin 直接用这个秒数（TCP_CONNECTIONTIMEOUT）；linux 的 TCP_SYNCNT 是
// 重传次数，换算关系约 2^(n+1)-1 秒，这里用 2 ⇒ 约 7 秒。
const netConnectTimeoutSeconds = 10

func (c *codegen) emitJoinEnter() error {
	c.sb.WriteString("  call void @nolang_join_enter()\n")
	return nil
}

func (c *codegen) emitJoinPush(inst *Inst) error {
	return c.emitJoinPushTo(inst, "nolang_join_push")
}

func (c *codegen) emitThreadJoinPush(inst *Inst) error {
	return c.emitJoinPushTo(inst, "nolang_thjoin_push")
}

func (c *codegen) emitJoinPushTo(inst *Inst, runtimeName string) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("k7m2q9xa", "__join-push: missing task handle")
	}
	lt, hreg := c.loadVal(inst.Args[0])
	var h64 string
	switch lt {
	case "i64":
		h64 = hreg
	case "i8*":
		r := c.treg("jp.ptr")
		c.sb.WriteString(fmt.Sprintf("  %s = ptrtoint i8* %s to i64\n", r, hreg))
		h64 = r
	default:
		// Handles are opaque i64 by construction. Anything else means a
		// mismatch between the HIR pass and the lowerer; fail loudly instead
		// of emitting `call void @<runtime>(i64 <i32 value>)`, which
		// LLVM would reject with an opaque diagnostic far from the cause.
		return c.failAbort(inst, codegenTraceID, "__join-push: unsupported handle type %s", lt)
	}
	c.sb.WriteString(fmt.Sprintf("  call void @%s(i64 %s)\n", runtimeName, h64))
	return nil
}

func (c *codegen) emitJoinLeave() error {
	c.sb.WriteString("  call void @nolang_join_leave()\n")
	return nil
}

// declareIntrinsic records a module-level `declare` for an LLVM intrinsic so it
// is emitted once (deduped by exact string) after the function bodies. MIR has
// no separate declaration pass, so builtins that need an intrinsic (e.g. the
// rotate-left/right fshl/fshr) register it lazily here.
func (c *codegen) declareIntrinsic(decl string) {
	if c.extDecls == nil {
		c.extDecls = map[string]bool{}
	}
	if !c.extDecls[decl] {
		c.extDecls[decl] = true
		c.extDeclOrder = append(c.extDeclOrder, decl)
	}
}

// rawTypeOf returns the nolang raw type string of a value (e.g. "u32", "i64",
// "[]byte", "[16]byte"), used to pick the correct integer width for operations
// whose LLVM representation (always i64 in MIR) does not carry the original
// width. Falls back to "" when the value/type is unavailable.
func (c *codegen) rawTypeOf(v ValueID) string {
	if val := c.mod.Value(v); val != nil {
		if t := c.mod.Type(val.Type); t != nil {
			return t.Raw
		}
	}
	return ""
}

// byteDataPtr returns an i8* register pointing at the backing bytes of a
// byte-array receiver, for the load-le-uXX / store-le-u32 builtins. The receiver
// may be a %vec ([]byte) — whose data pointer is field 2, stored as an i64
// intptr — or a fixed [N x i8] array — whose slot bitcasts directly to i8*. The
// legacy byteArrDataPtr handles both shapes identically.
func (c *codegen) byteDataPtr(v ValueID) (string, error) {
	slot := c.valSlot[v]
	if slot == "" {
		return "", i18n.Errorf("430ty5x5", "byte-array receiver has no slot")
	}
	lt, _ := c.ptype(v)
	switch {
	case lt == "%vec":
		return c.vecLoadData(slot), nil
	case strings.HasPrefix(lt, "["):
		r := c.treg("bd.p")
		c.sb.WriteString(fmt.Sprintf("  %s = bitcast %s* %s to i8*\n", r, lt, slot))
		return r, nil
	default:
		c.diag(nil, codegenTraceID, "load-le/store-le: unsupported receiver type %s", lt)
		return "", errCodegenAbort
	}
}

// emitBuiltinLoadLE lowers `arr.load-le-uXX(off)` / `load-le-uXX(arr, off)`:
// read a little-endian uXX integer from the byte array's data at offset and
// zero-extend it to i64 (MIR's representation of u16/u32/u64). Mirrors the
// legacy call.go load-le-uXX inliner exactly: GEP to the offset, bitcast to the
// narrow type, load, zext to i64. The receiver is always inst.Args[0] (the
// method receiver is prepended by lowerCall, matching vec.push).
func (c *codegen) emitBuiltinLoadLE(f *Function, inst *Inst, ff string) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("75f5l5xg", "load-le-%s: no dst slot", ff)
	}
	if len(inst.Args) < 2 {
		c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", dstSlot))
		return nil
	}
	dataPtr, err := c.byteDataPtr(inst.Args[0])
	if err != nil {
		return err
	}
	offT, offV := c.loadVal(inst.Args[1])
	off := offV
	if offT != "i64" {
		if r := c.coerce(offT, offV, "i64"); r != "" {
			off = r
		}
	}
	gep := c.treg("le.g")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", gep, dataPtr, off))
	lt := "i64"
	switch ff {
	case "load-le-u16":
		lt = "i16"
	case "load-le-u32":
		lt = "i32"
	default:
		lt = "i64"
	}
	typed := c.treg("le.t")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %s*\n", typed, gep, lt))
	val := c.treg("le.v")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", val, lt, lt, typed))
	if lt != "i64" {
		z := c.treg("le.z")
		c.sb.WriteString(fmt.Sprintf("  %s = zext %s %s to i64\n", z, lt, val))
		c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", z, dstSlot))
	} else {
		c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", val, dstSlot))
	}
	return nil
}

// emitBuiltinStoreLE lowers `arr.store-le-u32(off, val)`: store val as a
// little-endian u32 into the byte array's data at offset. Mirrors the legacy
// call.go store-le-u32 inliner: truncate val to i32, GEP to the offset, bitcast
// to i32*, store. The receiver is inst.Args[0]; the result slot is unused (the
// builtin returns nothing).
func (c *codegen) emitBuiltinStoreLE(f *Function, inst *Inst) error {
	if len(inst.Args) < 3 {
		return nil
	}
	dataPtr, err := c.byteDataPtr(inst.Args[0])
	if err != nil {
		return err
	}
	offT, offV := c.loadVal(inst.Args[1])
	off := offV
	if offT != "i64" {
		if r := c.coerce(offT, offV, "i64"); r != "" {
			off = r
		}
	}
	valT, valV := c.loadVal(inst.Args[2])
	valI32 := valV
	if valT != "i32" {
		if r := c.coerce(valT, valV, "i32"); r != "" {
			valI32 = r
		} else {
			tr := c.treg("ls.tr")
			c.sb.WriteString(fmt.Sprintf("  %s = trunc %s %s to i32\n", tr, valT, valV))
			valI32 = tr
		}
	}
	gep := c.treg("ls.g")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", gep, dataPtr, off))
	typed := c.treg("ls.t")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i32*\n", typed, gep))
	c.sb.WriteString(fmt.Sprintf("  store i32 %s, i32* %s\n", valI32, typed))
	return nil
}

// emitBuiltinRotate lowers `number.rotate-left(x, n)` / `number.rotate-right(x,
// n)` via the LLVM funnel-shift intrinsics llvm.fshl / llvm.fshr. The rotation
// width follows the FIRST argument's nolang raw type (u16→i16, u32→i32, else
// i64), matching the legacy call.go select of i32 vs i64. Because MIR stores
// every integer as i64, the operand is coerced to the narrow width before the
// intrinsic (discarding the garbage high bits that 64-bit arithmetic may have
// produced) and the narrow result is zero-extended back to i64 for the
// destination — exactly the legacy 32-bit-wrap semantics.
func (c *codegen) emitBuiltinRotate(f *Function, inst *Inst, ff string) error {
	if inst.Dst <= NoVal || len(inst.Args) < 2 {
		return nil
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("ch6tlrpx", "rotate: no dst slot")
	}
	xT, xV := c.loadVal(inst.Args[0])
	nT, nV := c.loadVal(inst.Args[1])
	raw := c.rawTypeOf(inst.Args[0])
	w := "i64"
	switch {
	case raw == "u8" || raw == "i8":
		w = "i8"
	case raw == "u16" || raw == "i16":
		w = "i16"
	case raw == "u32" || raw == "i32":
		w = "i32"
	default:
		w = "i64"
	}
	toW := func(fromT, fromV string) string {
		if fromT == w {
			return fromV
		}
		if r := c.coerce(fromT, fromV, w); r != "" {
			return r
		}
		tr := c.treg("rot.cv")
		if w == "i64" {
			c.sb.WriteString(fmt.Sprintf("  %s = zext %s %s to i64\n", tr, fromT, fromV))
		} else {
			c.sb.WriteString(fmt.Sprintf("  %s = trunc %s %s to %s\n", tr, fromT, fromV, w))
		}
		return tr
	}
	xw := toW(xT, xV)
	nw := toW(nT, nV)
	intrin := "llvm.fshl"
	if ff == "rotate-right" {
		intrin = "llvm.fshr"
	}
	c.declareIntrinsic(fmt.Sprintf("declare %s @%s.%s(%s, %s, %s)", w, intrin, w, w, w, w))
	res := c.treg("rot.r")
	c.sb.WriteString(fmt.Sprintf("  %s = call %s @%s.%s(%s %s, %s %s, %s %s)\n", res, w, intrin, w, w, xw, w, xw, w, nw))
	if w != "i64" {
		z := c.treg("rot.z")
		c.sb.WriteString(fmt.Sprintf("  %s = zext %s %s to i64\n", z, w, res))
		c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", z, dstSlot))
	} else {
		c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", res, dstSlot))
	}
	return nil
}

// emitBuiltinBits lowers `f64.to-bits()` (bitcast double->i64) and
// `u64.from-bits()` (bitcast i64->double). Both are pure reinterpret-casts:
// the receiver is inst.Args[0] and the result is stored into inst.Dst. There is
// no numerical meaning, so no rounding or LLVM intrinsic is involved — just a
// single `bitcast` instruction. f64 lives in MIR as `double` and u64 as `i64`
// (the flat ABI flattens unsigned 64-bit integers to i64), so the cast is
// always double<->i64.
func (c *codegen) emitBuiltinBits(inst *Inst, ff string) error {
	if len(inst.Args) == 0 {
		return i18n.Errorf("06r4gtr3", "builtin %s: missing operand", ff)
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("beppq99h", "builtin %s: no result slot", ff)
	}
	srcTy, srcVal := c.loadVal(inst.Args[0])
	var bitcastTy string
	switch ff {
	case "f64-to-bits":
		bitcastTy = "i64"
	case "u64-from-bits":
		bitcastTy = "double"
	default:
		return i18n.Errorf("aljknpjz", "builtin %s: unknown bit op", ff)
	}
	r := c.treg("bits")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast %s %s to %s\n", r, srcTy, srcVal, bitcastTy))
	v := c.coerce(bitcastTy, r, dstLT)
	if v == "" {
		return i18n.Errorf("m17ikt3w", "builtin %s: cannot store %s into %s", ff, bitcastTy, dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// emitBuiltinMath lowers the scalar math forward (math-clamp).
// The semantics mirror the legacy call.go inliners exactly: a handful of
// icmp/select/fp ops, no std dependency, result stored into the destination
// slot. The receiver (if any) is already the first argument in inst.Args,
// matching the legacy `args[]` layout.
//
// math-max / math-min were dropped (2026-10-05): max/min are ordinary variadic
// generic functions in src/std/number.no now, not builtins.
// math-degrees was dropped the same day: degrees/radians are pure f64 methods
// in src/std/math.no (f64.degrees / f64.radians), no builtin forward at all.
func (c *codegen) emitBuiltinMath(inst *Inst, ff string) error {
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("beppq99h", "builtin %s: no result slot", ff)
	}
	loadI64 := func(i int) string {
		if i >= len(inst.Args) {
			return "0"
		}
		ty, v := c.loadVal(inst.Args[i])
		if ty == "i64" {
			return v
		}
		if r := c.coerce(ty, v, "i64"); r != "" {
			return r
		}
		return "0"
	}
	var res string
	switch ff {
	case "math-clamp":
		val, lo, hi := loadI64(0), loadI64(1), loadI64(2)
		hiCmp := c.treg("ch")
		c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, %s\n", hiCmp, val, hi))
		hiSel := c.treg("hs")
		c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", hiSel, hiCmp, hi, val))
		loCmp := c.treg("cl")
		c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", loCmp, hiSel, lo))
		loSel := c.treg("ls")
		c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", loSel, loCmp, lo, hiSel))
		res = loSel
	}
	if res == "" {
		return i18n.Errorf("yjiapu40", "builtin %s: no result", ff)
	}
	v := c.coerce("i64", res, dstLT)
	if v == "" {
		return i18n.Errorf("4ccv952m", "builtin %s: cannot store i64 into %s", ff, dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// emitBuiltinArch lowers `get-arch()`: the CPU architecture as a compile-time
// constant string. Legacy derives it from the GOARCH vocabulary and heap-allocates it
// so emitHeapFree can release it; MIR does the same through @str_from_const
// (which mallocs), keeping ownership uniform with every other MIR string.
func (c *codegen) emitBuiltinArch(inst *Inst) error {
	if inst.Dst <= NoVal {
		return nil
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("d1xzecbk", "builtin get-arch: no result slot")
	}
	arch := targetGOARCH()
	c.global(fmt.Sprintf("@.mir.arch = private constant [%d x i8] c\"%s\"", len(arch), dataStr(arch)))
	r := c.treg("arch")
	c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_const(i8* getelementptr inbounds ([%d x i8], [%d x i8]* @.mir.arch, i64 0, i64 0), i64 %d)\n",
		r, len(arch), len(arch), len(arch)))
	c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", r, dstSlot))
	return nil
}

// emitBuiltinCharsNew lowers the `new` builtin (ForwardFunc "chars-new") that
// backs `txt.new(cs)` / `str.new(cs)`: build a str or txt directly from a []char
// in ONE pass — the []char is converted to raw bytes and the length is assigned
// together, with no per-byte loop in Nolang source. txt/str are built-in types
// whose bytes/length cannot be manipulated from user code, so the whole
// conversion lives here.
//
// The result type (inst.Dst) selects the path: a %str-long destination calls
// @_mir_str_from_chars and stores the returned struct; a %txt destination
// projects the inline [255 x i8] buffer (field 0) and the i8 length field
// (field 1) into raw pointers and calls @_mir_txt_from_chars to fill them.
// The argument is the []char %vec: field 0 is the element count, field 2 the
// data pointer (i64-held); each element is an i32 code point.
func (c *codegen) emitBuiltinCharsNew(inst *Inst) error {
	if len(inst.Args) == 0 {
		return i18n.Errorf("537ew54w", "builtin chars-new: missing char slice")
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("ygx2q6sp", "builtin chars-new: no result slot")
	}
	ct, cv := c.loadVal(inst.Args[0])
	if ct != "%vec" {
		return c.failAbort(inst, codegenTraceID, "builtin chars-new: expected []char slice, got %s", ct)
	}
	// n = vec field 0 (element count, u32 in storage); data = vec field 2
	// (a real i8* since the 16-byte layout).
	nReg := c.hdrFieldI64("%vec", cv, 0)
	dReg := c.treg("cd")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", dReg, cv))
	cReg := dReg
	switch dstLT {
	case "%str-long":
		r := c.treg("cns")
		c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @_mir_str_from_chars(i8* %s, i64 %s)\n", r, cReg, nReg))
		c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", r, dstSlot))
	case "%txt":
		// %txt = { [255 x i8] data, i8 len }. field 0 GEP at index 0 is the
		// inline buffer address (bitcast to i8*); field 1 GEP is the i8 length.
		dataGep := c.treg("tnd")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 0, i64 0\n", dataGep, dstSlot))
		dataPtr := c.treg("tnp")
		c.sb.WriteString(fmt.Sprintf("  %s = bitcast [255 x i8]* %s to i8*\n", dataPtr, dataGep))
		lenPtr := c.treg("tnl")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%txt, %%txt* %s, i32 0, i32 1\n", lenPtr, dstSlot))
		c.sb.WriteString(fmt.Sprintf("  call void @_mir_txt_from_chars(i8* %s, i8* %s, i8* %s, i64 %s)\n", dataPtr, lenPtr, cReg, nReg))
	default:
		return c.failAbort(inst, codegenTraceID, "builtin chars-new: unsupported result type %s", dstLT)
	}
	return nil
}

// emitBuiltinLen lowers `str-len` / `vec-len`: field 0 of the container is the
// element count. The receiver is args[0]; reading it through the slot avoids a
// by-value struct load.
func (c *codegen) emitBuiltinLen(inst *Inst, ff string) error {
	if len(inst.Args) == 0 {
		return i18n.Errorf("1u2vckag", "builtin %s: missing receiver", ff)
	}
	lt, _ := c.ptype(inst.Args[0])
	slot := c.valSlot[inst.Args[0]]
	if slot == "" {
		return i18n.Errorf("j8e31b1f", "builtin %s: receiver has no slot", ff)
	}
	if strings.HasPrefix(lt, "[") {
		// Fixed array [N x E]: the length is the compile-time element count N
		// (no runtime length field exists). Mirrors emitLenCap's KindArray path
		// and the legacy backend, which returns N for `len([...])`. Without this,
		// `len(fixedArray)` was dispatched to str-len and rejected with
		// "unsupported receiver type [N x E]" (e.g. tests/1.no: `len(["a","b","c"])`).
		n, ok := arraySizeOf(lt)
		if !ok {
			return c.failAbort(inst, codegenTraceID, "builtin %s: cannot compute size of fixed-array receiver %s", ff, lt)
		}
		if inst.Dst <= NoVal {
			return nil
		}
		dstLT, _ := c.ptype(inst.Dst)
		dstSlot := c.valSlot[inst.Dst]
		if dstSlot == "" {
			return i18n.Errorf("beppq99h", "builtin %s: no result slot", ff)
		}
		v := c.coerce("i64", fmt.Sprintf("%d", n), dstLT)
		if v == "" {
			return i18n.Errorf("4ccv952m", "builtin %s: cannot store i64 into %s", ff, dstLT)
		}
		c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		return nil
	}
	if lt == "%txt" {
		// %txt = type { [255 x i8], i8 }; field 1 is the i8 length byte.
		// str-len-bytes on a %txt returns its byte length, mirroring
		// emitLenCap's txt.len path and the legacy backend (which reads the
		// i8 len field). Without this, `s.str-len-bytes()` on a %txt receiver
		// was rejected with "unsupported receiver type %txt" under MIR=3.
		g := c.treg("lg")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 1\n", g, lt, lt, slot))
		l := c.treg("ll")
		c.sb.WriteString(fmt.Sprintf("  %s = load i8, i8* %s\n", l, g))
		z := c.treg("lz")
		c.sb.WriteString(fmt.Sprintf("  %s = zext i8 %s to i64\n", z, l))
		if inst.Dst <= NoVal {
			return nil
		}
		dstLT, _ := c.ptype(inst.Dst)
		dstSlot := c.valSlot[inst.Dst]
		if dstSlot == "" {
			return i18n.Errorf("beppq99h", "builtin %s: no result slot", ff)
		}
		v := c.coerce("i64", z, dstLT)
		if v == "" {
			return i18n.Errorf("4ccv952m", "builtin %s: cannot store i64 into %s", ff, dstLT)
		}
		c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		return nil
	}
	if lt != "%str-long" && lt != "%vec" {
		return c.failAbort(inst, codegenTraceID, "builtin %s: unsupported receiver type %s", ff, lt)
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("beppq99h", "builtin %s: no result slot", ff)
	}
	g := c.treg("lg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 0\n", g, lt, lt, slot))
	// field 0 is u32 in both headers; an opaque-pointer `load i64` would
	// silently read len+cap as one word. Widen the 4-byte field at the API
	// boundary.
	l := ""
	if lt == "%str-long" {
		l = c.strHeaderLoadI64(g)
	} else {
		l = c.vecHeaderLoadI64(g)
	}
	v := c.coerce("i64", l, dstLT)
	if v == "" {
		return i18n.Errorf("4ccv952m", "builtin %s: cannot store i64 into %s", ff, dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// strConstLeakFix gates the fix for the strConst-temporary leaks (see
// emitBuiltinBoolToStr and emitBuiltinStrToBool). @str_from_const heap-allocates
// EVERY materialization, so a register that is materialized but never stored to
// a slot nobody can reach later is a guaranteed leak:
//
//   - bool.to-str used to select between two materialized literals; the
//     unselected operand's copy was unreachable the moment the select executed,
//     and it cannot be freed without reintroducing a branch. ~16+len bytes leak
//     per call (measured: LSan 20B for `ok = false; print(ok)`, 21B when true).
//   - str.to-bool passed two fresh copies to @str_eq by value (borrowed — str_eq
//     does not free its args) and dropped the registers on the floor.
//
// Default ON; NOLANG_FIX_STR_CONST_SELECT=0 restores both old shapes for A/B.
var strConstLeakFix = os.Getenv("NOLANG_FIX_STR_CONST_SELECT") != "0"

// strConstGlobal returns the private global's name for a literal's bytes,
// registering it on first use. Emission of the (owning) heap copy is separate —
// @str_from_const mallocs on every call, so an emitter that needs the static
// address (e.g. to select BEFORE materializing) uses this, and one that needs
// an owned %str-long register uses strConst.
func (c *codegen) strConstGlobal(s string) string {
	if c.strConsts == nil {
		c.strConsts = map[string]string{}
	}
	name, ok := c.strConsts[s]
	if !ok {
		name = fmt.Sprintf("@.mir.cs.%d", len(c.strConsts))
		c.strConsts[s] = name
		c.global(fmt.Sprintf("%s = private constant [%d x i8] c\"%s\"", name, len(s), dataStr(s)))
	}
	return name
}

// strConst materializes a compile-time string literal as a heap %str-long via
// @str_from_const (which mallocs). The module-level global is deduped by content
// (a private constant may only be defined once), but the resulting VALUE register
// is always fresh: LLVM registers are function-scoped, so reusing one across
// functions would reference an undefined value in every function after the first.
//
// Because every call allocates, the returned register is an OWNED value: the
// caller must either store it into a slot the drop walker tracks or release it
// itself. Selecting between two strConst results leaks the loser (see
// strConstLeakFix).
func (c *codegen) strConst(s string) string {
	name := c.strConstGlobal(s)
	r := c.treg("csc")
	c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_const(i8* getelementptr inbounds ([%d x i8], [%d x i8]* %s, i64 0, i64 0), i64 %d)\n", r, len(s), len(s), name, len(s)))
	return r
}

// emitBuiltinStrToBool lowers `str.to-bool()`, replicating the nolang std body
// (src/std/str.no) inline:
//
//	""        -> nil      (tag=1)
//	"true"    -> ok(true) (tag=0, payload=1)
//	"false"   -> ok(false)(tag=0, payload=0)
//	anything else -> err  (tag=2)
//
// The option discriminant convention is tag 0 = some/ok, 1 = nil/none, 2 = err
// (see docs/MIR_DESIGN.md §runtime). The previous implementation emitted
// tag=1 for the `ok` case — turning every `ok(true)`/`ok(false)` into `nil`,
// which corrupted `== nil` / `== err` comparisons and `print` of `?bool`
// (the §16 bool-print DIVERGE family: test-bool-debug, test-bool-direct,
// test-min-u8-bool.minimal). It also only compared against "true", so "false"
// / empty / non-bool strings were misclassified. This version compares against
// both literals, inspects the receiver length for the empty case, and selects
// the correct tag/payload for all four outcomes.
func (c *codegen) emitBuiltinStrToBool(inst *Inst) error {
	if len(inst.Args) == 0 {
		return i18n.Errorf("82csl5ay", "str.to-bool: missing receiver")
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("sm0xomza", "str.to-bool: no result slot")
	}
	rcvTy, rcvV := c.loadVal(inst.Args[0])
	// Each strConst register is an OWNED heap copy (@str_from_const mallocs)
	// and @str_eq only borrows its args, so without the releases below every
	// comparison leaked its copy (strConstLeakFix;
	// NOLANG_FIX_STR_CONST_SELECT=0 restores the leaking shape for A/B).
	eqTrueSrc := c.strConst("true")
	eqTrue := c.treg("stbt")
	c.sb.WriteString(fmt.Sprintf("  %s = call i1 @str_eq(%s %s, %%str-long %s)\n", eqTrue, rcvTy, rcvV, eqTrueSrc))
	if strConstLeakFix {
		c.sb.WriteString(fmt.Sprintf("  call void @str_free(%%str-long %s)\n", eqTrueSrc))
	}
	eqFalseSrc := c.strConst("false")
	eqFalse := c.treg("stbf")
	c.sb.WriteString(fmt.Sprintf("  %s = call i1 @str_eq(%s %s, %%str-long %s)\n", eqFalse, rcvTy, rcvV, eqFalseSrc))
	if strConstLeakFix {
		c.sb.WriteString(fmt.Sprintf("  call void @str_free(%%str-long %s)\n", eqFalseSrc))
	}
	// Receiver length is the u32 len field of %str-long, widened to i64.
	rcvLen := c.strLenI64(rcvV)
	isEmpty := c.treg("stbe")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, 0\n", isEmpty, rcvLen))
	// tag: 0=some/ok, 1=nil/none, 2=err.
	tagElse := c.treg("stbtg0")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 1, i64 2\n", tagElse, isEmpty))
	tagNoTrue := c.treg("stbtg1")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", tagNoTrue, eqFalse, tagElse))
	tag := c.treg("stbtg")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", tag, eqTrue, tagNoTrue))
	// payload: 1 for "true", 0 otherwise (ok(false)/nil/err all use 0).
	payload := c.treg("stbp")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 1, i64 0\n", payload, eqTrue))
	// Per-payload `%option_<key> = { i8 tag, [K x i64] slot }`: write the discriminant
	// (a runtime value here, hence insertvalue on a zeroed literal rather than
	// the constant-tag optStoreTag) and then the i64 payload into slot[0].
	optStore := func(lt string) {
		c.optStoreTag(dstSlot, "i64", 0)
		c.optStoreTagValue(dstSlot, "i64", tag)
		c.optStoreInlinePayload(dstSlot, "i64", "i64", payload)
	}
	if isOptionType(dstLT) {
		optStore(dstLT)
		return nil
	}
	v := c.coerce("i1", eqTrue, dstLT)
	if v == "" {
		return i18n.Errorf("7o5ico3h", "str.to-bool: cannot coerce i1 to %s", dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// emitBuiltinBoolToStr lowers `bool.to-str()`: selects the "true"/"false"
// literal by the receiver's truth value.
func (c *codegen) emitBuiltinBoolToStr(inst *Inst) error {
	if len(inst.Args) == 0 {
		return i18n.Errorf("veqmroa3", "bool.to-str: missing receiver")
	}
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("8vlao0fn", "bool.to-str: no result slot")
	}
	rcvTy, rcvV := c.loadVal(inst.Args[0])
	var cond string
	if rcvTy == "i1" {
		cond = rcvV
	} else {
		cmp := c.treg("btsc")
		c.sb.WriteString(fmt.Sprintf("  %s = icmp ne %s %s, 0\n", cmp, rcvTy, rcvV))
		cond = cmp
	}
	var sel string
	if strConstLeakFix {
		// Select the STATIC literal (ptr, len) BEFORE materializing.
		// @str_from_const heap-allocates every call, so selecting between two
		// materialized consts left the unselected operand's copy unreachable —
		// a guaranteed ~16+len byte leak per call, unfixable after the fact
		// because freeing the loser needs a branch, which defeats the
		// branchless select. Selecting the static address and length first
		// materializes exactly ONE owned copy (the selected literal); the
		// normal drop path frees it. Also halves the allocs per call.
		tp := c.treg("btsp")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [4 x i8], [4 x i8]* %s, i64 0, i64 0\n", tp, c.strConstGlobal("true")))
		fp := c.treg("btsp")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [5 x i8], [5 x i8]* %s, i64 0, i64 0\n", fp, c.strConstGlobal("false")))
		sp := c.treg("btsp")
		c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8* %s, i8* %s\n", sp, cond, tp, fp))
		sl := c.treg("btsl")
		c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 4, i64 5\n", sl, cond))
		sel = c.treg("btss")
		c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_const(i8* %s, i64 %s)\n", sel, sp, sl))
	} else {
		trueV := c.strConst("true")
		falseV := c.strConst("false")
		sel = c.treg("btss")
		c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, %%str-long %s, %%str-long %s\n", sel, cond, trueV, falseV))
	}
	v := c.coerce("%str-long", sel, dstLT)
	if v == "" {
		return i18n.Errorf("wo778frg", "bool.to-str: cannot coerce %%str-long to %s", dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// resolveReceiverSlot returns the effective LLVM slot address for a builtin
// receiver value. In most cases this is simply c.valSlot[recv] — the alloca
// where the value lives. However, when the receiver is the result of an
// OpGetField (e.g. `m.rows.push(x)`), the alloca slot holds a *copy* of the
// field value; writing back to it silently discards the mutation (observed:
// `rows len: 0` after push). In that case we compute the GEP address of the
// struct field directly, so the builtin mutates the struct in place.
//
// Nested projections are resolved through lvalueAddrOf so a receiver such as
// `state.scope.sources` is rooted at the original struct parameter rather than
// at the temporary produced by the first field read. Returns the slot string
// (may be a GEP register) and whether a GEP was emitted.
func (c *codegen) resolveReceiverSlot(recv ValueID, use *Inst) (string, bool) {
	slot := c.valSlot[recv]
	if slot == "" {
		return "", false
	}
	// Check whether this value was produced by OpGetField.
	defIID, ok := c.defInst[recv]
	if !ok {
		return slot, false
	}
	defInst := c.mod.Inst(defIID)
	if defInst == nil || defInst.Op != OpGetField {
		return slot, false
	}
	gfRecv := defInst.Args[0]
	gfFieldName := defInst.Str
	gfRecvSlot := c.valSlot[gfRecv]
	if gfRecvSlot == "" {
		return slot, false
	}
	// Resolve the struct type and field index, mirroring emitGetField's lookup.
	gfRecvRaw := ""
	gfRecvLT := ""
	if fl := c.mod.Func(c.cf); fl != nil {
		if tid, ok3 := fl.LocalTypes[gfRecv]; ok3 {
			if t := c.mod.Type(tid); t != nil {
				gfRecvRaw = t.Raw
				gfRecvLT = c.llvmTypeOf(t)
			}
		}
	}
	if gfRecvLT == "" {
		if v := c.mod.Value(gfRecv); v != nil {
			if t := c.mod.Type(v.Type); t != nil {
				gfRecvRaw = t.Raw
				gfRecvLT = c.llvmTypeOf(t)
			}
		}
	}
	if gfRecvLT == "" {
		return slot, false
	}
	// The immediate receiver may itself be a field/index projection. Mutating
	// its alloca would only update a by-value temporary; follow the complete
	// lvalue chain when it preserves the receiver's storage layout.
	if p, ptid, projected := c.lvalueAddrOf(gfRecv, use); projected && p != "" {
		if pt := c.mod.Type(ptid); pt != nil && c.llvmTypeOf(pt) == gfRecvLT {
			gfRecvSlot = p
		}
	}
	// Strip option wrapper if needed (mirrors emitGetField).
	if isOptionType(gfRecvLT) {
		elem := ""
		if ot := c.mod.tyOf(gfRecvRaw); ot.Kind == ty.Option && ot.Elem != nil {
			elem = ot.Elem.Raw()
		}
		_, payloadLT := c.optionType(elem)
		innerRaw := elem
		structKey := c.structKeyOf(innerRaw)
		if structKey == "" {
			structKey = innerRaw
		}
		idx, ok3 := c.mod.FieldIndex(structKey, gfFieldName)
		if !ok3 {
			return slot, false
		}
		// optPayloadTypedAddr, not a raw GEP to field 1: a payload larger than
		// the slot is boxed, and field 1 then holds the box POINTER rather than
		// the payload struct.
		pg := c.optPayloadTypedAddr(gfRecvSlot, payloadLT, payloadLT)
		c.loadSeq++
		gep := fmt.Sprintf("%%brf.%d", c.loadSeq)
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, payloadLT, payloadLT, pg, idx))
		return gep, true
	}
	gfRecvRaw = ty.StripOptionRaw(gfRecvRaw)
	structKey := c.structKeyOf(gfRecvRaw)
	if structKey == "" {
		structKey = gfRecvRaw
	}
	// Try container pseudo-fields first (len/cap/data).
	if idx, ok3 := containerFieldIndex(gfFieldName); ok3 {
		if t := c.mod.Type(c.mod.Value(gfRecv).Type); t != nil &&
			(t.Kind == KindSlice || t.Kind == KindStr) {
			c.loadSeq++
			gep := fmt.Sprintf("%%brf.%d", c.loadSeq)
			c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, gfRecvLT, gfRecvLT, gfRecvSlot, idx))
			return gep, true
		}
	}
	// Regular struct field.
	if idx, ok3 := c.mod.FieldIndex(structKey, gfFieldName); ok3 {
		c.loadSeq++
		gep := fmt.Sprintf("%%brf.%d", c.loadSeq)
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", gep, gfRecvLT, gfRecvLT, gfRecvSlot, idx))
		return gep, true
	}
	// Field lookup failed: fall through to the normal slot.
	return slot, false
}

// emitBuiltinVecPush lowers `vec.push(x)`: append `x` to the receiver vector in
// place, growing the backing buffer (cap -> cap*2, or 1 when empty) when full.
//
// ⚠️ 摊还 O(1) 不变量（2026-10-21 修正）：重分配**只能**在 len==cap 时发生。
// 早期实作把 alloc+memcpy+release 写成直线程（每次 push 都做），即便缓冲区未满
// 也拷贝 len 个字节 ⇒ N 次 push 总拷贝 Σlen = N²/2 ⇒ **O(N²)**。这让所有经 `sb`
// 構建的字串退化，自舉 lexer 因此成为 O(N²)（单条 200K token 的 `tokens` ~3s）。
// 现在：满 → grow（cap×2）；未满 → 一律原地写（见下方「语义决定」）。
// The receiver is `inst.Args[0]` (a %vec passed by its alloca slot so the
// mutation is visible to the caller) and the element is `inst.Args[1]`.
//
// The grow path RELEASES the old buffer (see the call site). It used to be a
// plain `free`, which is a use-after-free whenever the receiver is an alias of
// a container element: `x = a[0]` shares a's buffer, so growing x freed the
// storage `a` still points at, and a's own drop freed it a second time.
//
// Under the flat ABI that double free was invisible — both calls were `free(B)`
// on the SAME pointer, which the allocator silently tolerates (which is why
// tests/vec-slice-more.no and tests/mem-safety/nested-container-clone.no
// passed before). Under the header ABI it is fatal: the first call frees base,
// and the second reads a freed header, misses the magic, falls to the raw
// branch and calls `free(B)` where B == base+16 — an interior pointer, which
// aborts with `trace/BPT trap`.
//
// The fix is refcounting, not a static "does the receiver own this?" test: such
// a predicate cannot see every alias shape (it was tried — gating the four grow
// sites on isBorrowRead fixed nested-vec-test but left nested-container-clone
// crashing, because the peel/map-get shapes reach the grow through variables
// that isBorrowRead classifies differently). insertBorrowRetains retains the
// buffer at every borrow read, so the release here only frees at count zero.
func (c *codegen) emitBuiltinVecPush(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("cgy953iu", "vec.push: needs receiver and element")
	}
	recv := inst.Args[0]
	elem := inst.Args[1]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("4m2w3mkd", "vec.push: no receiver slot")
	}
	elemTy, elemV := c.loadVal(elem)
	// 元素寬度與步長必須以**接收者宣告的元素型別**為準，不能以引數值的型別為準：
	// 整數字面量在 lowering 中一律降為 i64，若照引數型別推導，`[]byte.push(1)`
	// 會以 8 位元組步長 + `store i64` 寫入，而 []byte 的索引讀寫是 1 位元組步長
	// ——push 進去的資料整體錯位，只有第 0 個位元組看起來是對的（實測
	// `out.push(1); out.push(2); out.push(3)` → 01 00 00；全域與具名出參接收者
	// 皆然）。這正是「容器元素步長 = sizeof(元素型別)」不變量。
	//
	// 關鍵：這裡必須用**索引路徑的同一個解析函式** elemTypeOfReceiver
	// （emitIndex/emitIndexStore 用的就是它），而不是另寫一套映射。兩者不一致
	// 比「兩邊都錯」更糟：資料按 A 寬度寫、按 B 寬度讀，push 進去的元素會
	// 互相覆蓋。實測過的教訓：一度改用 elemInfoOfVec（它把 i16/i32 映射為
	// i16/i32），於是 []i16 變成 push 按 2 位元組、讀取按 8 位元組，w[0] 讀出
	// 0x02030102 這種「兩個相鄰元素拼在一起」的垃圾。MIR 後端的所有整數型別
	// 都是 i64（見 llvmTypeOf 的 KindInt 分支），elemTypeOfReceiver 正是這個
	// 事實的唯一出口，push 必須與它對齊。
	elemLL := c.elemTypeOfReceiver(recv)
	// `[]txt` element: the element is a 256-byte %txt ({ [255 x i8] buf, i8 len }),
	// but a str literal/value lowers to %str-long. There is NO coerce() between
	// those two layouts, so the fallback below (`elemLL = elemTy`) silently kept
	// the ARGUMENT's %str-long type: push wrote with a 16-byte stride and stored
	// a %str-long, while emitIndex reads with a 256-byte stride as %txt. Every
	// pushed element therefore read back empty:
	//   r []txt
	//   r.push('alpha')     ; r[0] printed "" and r[0].len() == 0
	// (note `x txt = 'hi'; r.push(x)` was fine — that argument was already %txt,
	// so elemTy == elemLL and no conversion was needed.)
	// Materialize a real %txt element instead of falling back.
	if elemLL == "%txt" && elemTy == "%str-long" {
		elemV = c.txtValueFromStr(elemV)
		elemTy = "%txt"
	}
	// `[]byte.push('a')` / `[]u8.push('x')`: the element is i8, but a single-char
	// str literal/value lowers to %str-long. This is the push mirror of
	// emitIndexStore's `strIntoByteElem` branch (`b[0] = 'a'` -> 97): take byte 0
	// of the str. Without it the fallback below kept the ARGUMENT's %str-long as
	// the element type, so push allocated a 16-byte stride for i8 elements and
	// stored a 16-byte %str-long into it — heap corruption, not merely a wrong
	// value. The guard further down then reported it as an error instead, but
	// `b.push('a')` is a natural operation and has to work.
	if elemLL == "i8" && elemTy == "%str-long" {
		if dp := c.dataPtrOf(elem); dp != "" {
			c.loadSeq++
			by := fmt.Sprintf("%%vby.%d", c.loadSeq)
			c.sb.WriteString(fmt.Sprintf("  %s = load i8, i8* %s\n", by, dp))
			elemV = by
			elemTy = "i8"
		}
	}
	if elemTy != elemLL {
		if conv := c.coerce(elemTy, elemV, elemLL); conv != "" {
			elemV = conv
		} else if elemLL != "" && !isOptionType(elemTy) && !isOptionType(elemLL) &&
			isScalarLLVM(elemLL) != isScalarLLVM(elemTy) {
			// 純量 <-> 聚合且無轉換路徑（例如 `[]i64.push('x')`：引數是
			// %str-long，元素是 i64）。此處**不能**沿用引數型別：那會讓 push
			// 以 16 位元組步長寫入 8 位元組的元素，而索引路徑
			// （emitIndex/emitIndexStore 用 elemTypeOfReceiver）仍以 8 位元組
			// 讀 —— 正是本函式開頭警告的「寫讀寬度不一致」，且是堆溢位：
			//   a []i64 = [1, 2, 3]
			//   a.push('x')        ; 16 位元組寫進 8 位元組的 slot
			// 實測 `signal: abort trap`（malloc 偵測到堆損壞）。舊行為下
			// `no vet` 也是 0 error（內建方法引數不做型別檢查），所以這是
			// 「vet 過、run 炸」的靜默記憶體錯誤。寧可在此明確拒絕。
			c.diag(inst, codegenTraceID, "vec.push: cannot push a value of type '%s' into '%s': the element type is '%s' but the argument is '%s', and no conversion exists between them",
				c.rawTypeOfValue(elem), c.rawTypeOfValue(recv), elemLL, elemTy)
			return nil
		} else if isOptionType(elemTy) != isOptionType(elemLL) {
			// 一邊是 option、另一邊不是 —— 兩邊都不會走到上面的純量/聚合分支
			// （那條明確排除 option），所以舊的 `else { elemLL = elemTy }` 會讓
			// push 以 option 的寬度（%option_<T>，16 或 24 位元組）寫進按 T
			// 的元素寬度（8 位元組）配置的緩衝區，而索引路徑仍按 T 讀：
			//   v = pick(hb + 0)   ; 實參是 ?i64 ⇒ 整條綁定被捕獲成 ?i64
			//   xs.push(v)         ; checker 以為 v 是 i64，放行
			// 讀回只拿到 tag 那 8 位元組，於是查表恆 miss（h2m-test s98 六條紅）。
			//
			// 這種分岔只剩「checker 認為 T、MIR 認為 ?T」一條路（真·型別錯誤在
			// checker 就被 5lycdtsz 擋掉了），所以在這裡明確拒絕，不要靜默寫垃圾。
			c.diag(inst, codegenTraceID, "vec.push [in %s]: cannot push an option value of type '%s' into '%s' (element type '%s'): unwrap it first (`v ?= …`, a match arm, or `k = <expr>` then `k: { ok -> … }`)",
				c.fname[c.cf], elemTy, c.rawTypeOfValue(recv), elemLL)
			return nil
		} else {
			// 無法轉換的元素（結構體等）：沿用引數值型別，
			// 保持與索引路徑相同的位元組寬度假設。
			elemLL = elemTy
		}
	}
	// 步長 = sizeof(elemLL)。**必須**用 LLVM 自己算出的尺寸，不能用估算值。
	//
	// 這裡原本是 `stride := 8; if sz, ok := mirStaticTypeSize(elemLL); ok { stride = sz }`，
	// 註解寫「其餘（使用者結構體）退回 8，與先前行為一致」。那個回退是錯的：
	// mirStaticTypeSize 只覆蓋純量 + %str-long + %vec，而緊接著的元素 store 走的是
	// **型別化 GEP**（`getelementptr %person, %person* %ebase, i64 %len`），LLVM 按
	// sizeof(%person) 縮放 —— 兩者用的是不同的「元素大小」。
	//
	// 後果是堆溢位，不只是數值錯：24 位元組的 %person 只 malloc 了 8 位元組，
	// 卻把整個 24 位元組 store 進去；grow 時的 memcpy 也只搬 len*8 位元組，
	// 既有元素被截斷。實測 tests/mem-safety/nested-container-clone.no：
	// `[]person` 推入第二個元素時寫到 offset 24，而緩衝區只有 8 位元組
	// → `signal: trace/BPT trap`（malloc 偵測到堆損壞）。
	//
	// 注意這與「元素步長 = sizeof(元素型別)」那條不變量並不矛盾 —— 不變量是對的，
	// 錯的是這裡用了一個*估算*去近似 sizeof。typeSizeOperand 對已知型別給常數，
	// 其餘給 `ptrtoint (getelementptr (T, ptr null, i64 1))`（由 opt 常數摺疊），
	// 所以它與上面那個型別化 GEP 必然一致 —— 兩者都問 LLVM。
	strideOp := c.typeSizeOperand(elemLL)
	elemTy = elemLL
	vv := c.treg("vpv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	capG := c.hdrFieldI64("%vec", vv, 1)
	dataG := c.treg("vpd")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", dataG, vv))
	// newCap = len==cap ? (cap==0 ? 1 : cap*2) : cap
	capZero := c.treg("vpcz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, 0\n", capZero, capG))
	capDouble := c.treg("vpcd")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 2\n", capDouble, capG))
	growCap := c.treg("vpgc")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 1, i64 %s\n", growCap, capZero, capDouble))
	needGrow := c.treg("vpng")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, %s\n", needGrow, lenG, capG))
	// bytes/srcPtr 在 **entry 块**里算出：entry 支配所有后继块，故三路都能安全引用。
	bytes := c.treg("vpby")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", bytes, lenG, strideOp))
	srcPtr := dataG
	//
	// ⚠️ O(N²) → O(N) 修正：重分配（alloc + memcpy + release）**必须只在缓冲区满时**执行。
	//
	// 原本这段是**直线程**：每次 push 都无条件 alloc + memcpy(len*stride) + release。
	// 于是即便 len<cap（缓冲区还有空位），也会把既有的 len 个字节整個拷一遍 ⇒
	// N 次 push 的总拷贝量 = Σlen = N²/2 ⇒ **O(N²)**。所有经 `sb` 構建的字串
	// （`lx-sub`/`lx-esc`/`lx-fmt`/`lx-dump`）都因此退化，自舉 lexer 遂成 O(N²)。
	//
	// ── 语义决定（使用者 2026-10-21 指示）────────────────────────────────
	// 「对 arr / vec / str 的元素操作应该原地写，包括字段是以上类型。」
	// ⇒ 容器元素（含**结构体字段**里的容器）的写入**一律原地**，
	//   不再为「借用别名」整块拷贝（COW）。故：
	//     满（len==cap）→ 重新分配（唯一还会拷贝的路径，×2 摊还 O(1)）；
	//     未满（len<cap）→ 直接在既有缓冲上写（O(1)，零分配零拷贝）。
	//
	// 内存安全性：未满时的原地写发生在**已分配容量内**（下标 len < cap），
	// 属界内写入；别名各方各自的 {len,cap,data} 描述符是**按值拷贝**的，
	// 故被别名容器的逻辑内容（下标 0..len-1）不受影响，不会损坏其可见状态。
	// 引用计数仍平衡：借用的 retain 由借用值死亡时的 OpRelease 归还，
	// 与 push 是否重分配无关（见 insertBorrowRetains / borrowReleaseValues）。
	lGrow := c.label("vpgrow")
	lFast := c.label("vpfast")
	lJoin := c.label("vpjoin")
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", needGrow, lGrow, lFast))

	// ── grow 路径：满 → 新容量 cap*2（空则 1）、搬 len*stride 字节、release 旧缓冲 ──
	c.sb.WriteString(fmt.Sprintf("%s:\n", lGrow))
	growSz := c.treg("vpgsz")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", growSz, growCap, strideOp))
	newBufG := c.treg("vpnbg")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", newBufG, growSz))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", newBufG, srcPtr, bytes))
	// Release the old buffer. Unconditional on purpose: the grow path used to
	// free it outright, which is a use-after-free whenever the receiver is an
	// alias of a container element (`x = a[0]` shares a's buffer) — under the
	// header ABI that free is an interior-pointer free and aborts. The fix is
	// NOT a static "does the receiver own it?" test (that predicate cannot see
	// every alias shape); it is refcounting: insertBorrowRetains retains the
	// buffer at the borrow, so this call is a RELEASE that only frees when the
	// count reaches zero. See emitRetain / @vec_retain.
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", srcPtr))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lJoin))

	// ── fast 路径：未满（len < cap）→ 原地写入，零分配、零拷贝 ──
	c.sb.WriteString(fmt.Sprintf("%s:\n", lFast))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lJoin))

	// ── join：汇聚「缓冲指针」与「新容量」，后续逻辑不变 ──
	c.sb.WriteString(fmt.Sprintf("%s:\n", lJoin))
	newBuf := c.treg("vpnb")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i8* [ %s, %%%s ], [ %s, %%%s ]\n",
		newBuf, newBufG, lGrow, srcPtr, lFast))
	newCap := c.treg("vpnc")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ %s, %%%s ], [ %s, %%%s ]\n",
		newCap, growCap, lGrow, capG, lFast))
	ebase := c.treg("vpeb")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %s*\n", ebase, newBuf, elemTy))
	// Owned-string element: the %str-long struct is stored by value into the
	// vec, so a plain `store` SHARES the temp's heap buffer. When the pushed
	// temp (e.g. a str.slice-bytes result) drops, the vec element dangles and
	// reads as garbage — the str.split -> parts[i] use-after-free corruption.
	// Deep-clone the data so the vec owns an independent buffer (mirrors the
	// legacy backend's vec.push, which takes ownership of a fresh copy).
	if elemTy == "%str-long" {
		cl := c.treg("vpc2")
		c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_clone(%%str-long %s)\n", cl, elemV))
		elemV = cl
	}
	// Owned `%vec` element: exactly the same bug as the `%str-long` case above,
	// one level of nesting deeper. A %vec is stored by value, so a plain `store`
	// hands the container the SOURCE slice's backing store; when the source's
	// own drop runs, the container's element dangles and the container's later
	// deep-free releases the same buffer a second time. Under the flat ABI that
	// second free was `free(B)` on the SAME pointer, which the allocator
	// tolerates (which is why this test passed before); under the header ABI the
	// block's tag is gone by then, so the second call falls to the raw branch
	// and calls `free(B)` where B == base+16 — an interior pointer, which
	// aborts. Measured: tests/mem-safety/nested-container-clone.no test 5
	// (`s.push(sub1)` with `s [][]str`); MallocScribble=1 makes it fire on every
	// build instead of only on the drop orders that happen to clobber the tag.
	if elemTy == "%vec" {
		// The ELEMENT's own element type, not the receiver's: vecDeepClone(T)
		// builds a helper that copies a %vec whose elements are T, and the value
		// copied here is the pushed slice (args[1]), whose elements are T. Using
		// the receiver's element type instead compiles cleanly and is silently
		// wrong — it walks the source at the wrong stride and hands @str_clone a
		// pointer into the middle of a string (measured: len = the first eight
		// bytes of "hello", data = 0x1).
		if et := c.vecElemTypeID(elem); et != NoType {
			if cl := c.vecDeepClone(et, 0); cl != "" {
				cv := c.treg("vpc3")
				c.sb.WriteString(fmt.Sprintf("  %s = call %%vec %s(%%vec %s)\n", cv, cl, elemV))
				elemV = cv
			}
		}
	}
	eptr := c.treg("vpep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", eptr, elemTy, elemTy, ebase, lenG))
	// Owned option element (`[]?T` / `[N]?T`): the third instance of the same
	// bug, and the reason `b []?str` built by push read back garbage. The
	// {tag, payload} aggregate is stored by value, so an owned payload
	// (`?str`, `?[]T`) stays SHARED with the pushed temporary — whose drop then
	// frees the container's element buffer (`first=firs`: the freed block had
	// been reused by the format string). Give the element its own heap with the
	// option clone helper, exactly as emitIndexStore now does.
	// A tagged enum is also stored by value. Its payload is a union of inline
	// fields, so a plain aggregate store would leave heap-owning variants
	// (`str`, `[]byte`, nested containers) shared with the source value. Give
	// the vector an independent, tag-guarded copy just like vecDeepClone does.
	enumStored := false
	if et := c.mirTypeOfValue(elem); et != nil && et.Kind == KindEnum && c.mod.enumPayloadCloneable(et) {
		if ei := c.mod.TaggedEnums[et.Raw]; ei != nil {
			c.emitEnumCloneHelper(ei, elemTy)
			srcAddr := c.addrOfValue(elem, elemTy, elemV)
			if srcAddr != "" {
				c.loadSeq++
				src := fmt.Sprintf("%%vpes.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", src, srcAddr, elemTy)
				fmt.Fprintf(c.sb, "  call void @%s(%s* %s, %s* %s)\n",
					enumCloneName(elemTy), elemTy, eptr, elemTy, src)
				enumStored = true
			}
		}
	}
	optStored := false
	if isOptionType(elemTy) {
		if raw := c.optionElemRawOfContainer(recv); raw != "" {
			if _, payloadLT := c.optionType(raw); payloadLT != "" {
				if !c.optionPayloadInline(payloadLT) {
					// A boxed payload: the copy would share the box itself.
					c.optBoxClone(c.optSpill(elemV, payloadLT), eptr, payloadLT)
					optStored = true
				} else if c.mod.optionCopyOwnsPayload(raw) {
					c.sb.WriteString(fmt.Sprintf("  call void %s(%s* %s, %s* %s)\n",
						c.emitOptionCloneHelper(raw, payloadLT), elemTy, eptr, elemTy, c.optSpill(elemV, payloadLT)))
					optStored = true
				}
			}
		}
	}
	if !optStored && !enumStored {
		c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemTy, elemV, elemTy, eptr))
	}
	// A struct element is stored by value, so its inline owned `str` leaves
	// would still point at the SOURCE local's buffers. Give the container its
	// own copies — otherwise the source's drop frees buffers the vec still
	// reads (see cloneStructElemLeaves).
	c.cloneStructElemLeaves(eptr, elemTy)
	newLen := c.treg("vpnl")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", newLen, lenG))
	s2 := c.vecFromParts(newLen, newCap, newBuf)
	c.sb.WriteString(fmt.Sprintf("  store %%vec %s, %%vec* %s\n", s2, slot))
	return nil
}

// label mints a fresh, %-free basic-block label name (labels are written
// without a leading %, unlike value registers).
func (c *codegen) label(prefix string) string {
	c.loadSeq++
	return fmt.Sprintf("%s.%d", prefix, c.loadSeq)
}

// elemInfoOfVec returns the LLVM element type and an i64 operand for its byte
// stride. Both come from the receiver's declared MIR type through the same
// resolver used by indexed reads and vec.push, so aggregate elements (tagged
// enums, structs, options, nested slices) cannot fall back to scalar i64.
func (c *codegen) elemInfoOfVec(recv ValueID) (elemLL, stride string) {
	elemLL = c.elemTypeOfReceiver(recv)
	if elemLL == "" {
		elemLL = "i8"
	}
	return elemLL, c.typeSizeOperand(elemLL)
}

// emitLessThan emits `a < b` for two values of element LLVM type elemLL and
// returns the i1 register. Signed/unsigned/float/str are handled per type.
func (c *codegen) emitLessThan(a, b, elemLL string) string {
	r := c.treg("lt")
	switch elemLL {
	case "i8", "i16", "i32", "i64", "i128":
		c.sb.WriteString(fmt.Sprintf("  %s = icmp slt %s %s, %s\n", r, elemLL, a, b))
	case "u8", "u16", "u32", "u64":
		c.sb.WriteString(fmt.Sprintf("  %s = icmp ult %s %s, %s\n", r, elemLL, a, b))
	case "float", "double":
		c.sb.WriteString(fmt.Sprintf("  %s = fcmp olt %s %s, %s\n", r, elemLL, a, b))
	case "%str-long":
		cmp := c.treg("slc")
		c.sb.WriteString(fmt.Sprintf("  %s = call i64 @str_cmp(%s %s, %s %s)\n", cmp, elemLL, a, elemLL, b))
		c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", r, cmp))
	default:
		c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", r, a, b))
	}
	return r
}

// emitBuiltinVecClear lowers `vec.clear()`: set len=0 in place. cap/data are
// left unchanged, so the backing buffer is reused; only the logical length is
// reset. The receiver is read/written through its alloca slot, so the caller
// observes the mutation (this is the by-reference contract the by-ref fix
// restored for method receivers).
func (c *codegen) emitBuiltinVecClear(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("krvc469y", "vec.clear: needs receiver")
	}
	slot, _ := c.resolveReceiverSlot(inst.Args[0], inst)
	if slot == "" {
		return i18n.Errorf("meket0n4", "vec.clear: no receiver slot")
	}
	vv := c.treg("clv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	z := c.treg("clz")
	c.sb.WriteString(fmt.Sprintf("  %s = insertvalue %%vec %s, i32 0, 0\n", z, vv))
	c.sb.WriteString(fmt.Sprintf("  store %%vec %s, %%vec* %s\n", z, slot))
	return nil
}

// emitBuiltinStrClear lowers `str.clear()`: set the receiver's logical length to
// 0 in place (field 0 of %str-long), keeping the existing data pointer/capacity
// (mirrors the builtin comment "no storage switch" — str.clear does not free or
// reallocate, it only hides the contents). The receiver is read/written through
// its alloca slot, so the caller observes the mutation (by-reference contract).
func (c *codegen) emitBuiltinStrClear(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("4uv9dunu", "str.clear: needs receiver")
	}
	slot, _ := c.resolveReceiverSlot(inst.Args[0], inst)
	if slot == "" {
		return i18n.Errorf("5bj5o9ci", "str.clear: no receiver slot")
	}
	vv := c.treg("clv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%str-long, %%str-long* %s\n", vv, slot))
	z := c.treg("clz")
	c.sb.WriteString(fmt.Sprintf("  %s = insertvalue %%str-long %s, i32 0, 0\n", z, vv))
	c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", z, slot))
	return nil
}

// emitBuiltinArrZero lowers `.zero()`: zero the receiver's backing memory.
//   - fixed array [N x E] (by-value): memset the whole slot (N*sizeof(E) bytes).
//   - slice []E (%vec): memset len*stride bytes of the heap data buffer.
//
// The receiver is inst.Args[0]; its alloca slot (c.valSlot) is the memory the
// caller observes, so mutating it in place matches the by-reference method
// contract (and the legacy genArrZero behaviour).
func (c *codegen) emitBuiltinArrZero(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("ihr1vm8m", "arr.zero: needs receiver")
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("bp7m5374", "arr.zero: no receiver slot")
	}
	raw := c.rawTypeOf(recv)
	if strings.HasPrefix(raw, "[]") {
		// Slice: zero len*stride bytes of the backing buffer (field 2), like
		// the legacy %vec branch of genArrZero.
		_, stride := c.elemInfoOfVec(recv)
		c.loadSeq++
		lg := fmt.Sprintf("%%azlg.%d", c.loadSeq)
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lg, slot))
		lv := c.vecHeaderLoadI64(lg)
		dp := c.vecLoadData(slot)
		c.loadSeq++
		tb := fmt.Sprintf("%%aztb.%d", c.loadSeq)
		c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", tb, lv, stride))
		c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", dp, tb))
		return nil
	}
	// Fixed array (by-value [N x E]): the LLVM type (e.g. "[4 x i64]") is the
	// slot's alloca element type. Compute its byte size with a one-element GEP
	// (slot+1 minus slot) so we never have to parse N/E by hand, then memset.
	ll, _ := c.ptype(recv)
	c.loadSeq++
	stI := fmt.Sprintf("%%azst.%d", c.loadSeq)
	c.sb.WriteString(fmt.Sprintf("  %s = ptrtoint %s* %s to i64\n", stI, ll, slot))
	c.loadSeq++
	endG := fmt.Sprintf("%%azeg.%d", c.loadSeq)
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr %s, %s* %s, i64 1\n", endG, ll, ll, slot))
	c.loadSeq++
	endI := fmt.Sprintf("%%azei.%d", c.loadSeq)
	c.sb.WriteString(fmt.Sprintf("  %s = ptrtoint %s* %s to i64\n", endI, ll, endG))
	c.loadSeq++
	nb := fmt.Sprintf("%%aznb.%d", c.loadSeq)
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, %s\n", nb, endI, stI))
	c.loadSeq++
	bc := fmt.Sprintf("%%azbc.%d", c.loadSeq)
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast %s* %s to i8*\n", bc, ll, slot))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", bc, nb))
	return nil
}

// emitBuiltinVecTruncate lowers `vec.truncate(n)`: len = min(len, n). The
// backing buffer (cap/data) is preserved.
func (c *codegen) emitBuiltinVecTruncate(inst *Inst) error {
	if len(inst.Args) < 2 {
		return nil
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("26rmtbup", "vec.truncate: no receiver slot")
	}
	nT, nV := c.loadVal(inst.Args[1])
	n := nV
	if r := c.coerce(nT, nV, "i64"); r != "" {
		n = r
	}
	vv := c.treg("tgv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	cmp := c.treg("tgc")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, %s\n", cmp, n, lenG))
	newLen := c.treg("tgn")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", newLen, cmp, n, lenG))
	s0 := c.treg("tgs")
	c.sb.WriteString(fmt.Sprintf("  %s = insertvalue %%vec %s, i32 %s, 0\n", s0, vv, c.hdrTrunc(newLen)))
	c.sb.WriteString(fmt.Sprintf("  store %%vec %s, %%vec* %s\n", s0, slot))
	return nil
}

// emitBuiltinVecPop lowers `vec.pop()`: remove and return the last element.
// On an empty slice the result is the element zero value and len stays 0.
func (c *codegen) emitBuiltinVecPop(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("mimqybn2", "vec.pop: needs receiver")
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("qew8n04j", "vec.pop: no receiver slot")
	}
	elemLL, _ := c.elemInfoOfVec(recv)
	vv := c.treg("ppv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	dataG := c.treg("ppd")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", dataG, vv))
	base := dataG
	last := c.treg("ppla")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", last, lenG))
	z := c.treg("ppz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, 0\n", z, lenG))
	maxIdx := c.treg("ppmi")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", maxIdx, z, last))
	eptr := c.treg("ppep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", eptr, elemLL, elemLL, base, maxIdx))
	elemV := c.treg("ppev")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", elemV, elemLL, elemLL, eptr))
	dstV := c.treg("ppdv")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, %s zeroinitializer, %s %s\n", dstV, z, elemLL, elemLL, elemV))
	if inst.Dst > NoVal {
		if ds := c.valSlot[inst.Dst]; ds != "" {
			c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, dstV, elemLL, ds))
		}
	}
	newLen := c.treg("ppnl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", newLen, z, last))
	s0 := c.treg("pps")
	c.sb.WriteString(fmt.Sprintf("  %s = insertvalue %%vec %s, i32 %s, 0\n", s0, vv, c.hdrTrunc(newLen)))
	c.sb.WriteString(fmt.Sprintf("  store %%vec %s, %%vec* %s\n", s0, slot))
	return nil
}

// emitBuiltinVecReverse lowers `vec.reverse()`: swap elements in place via a
// single forward loop (i from 0 while i < len-1-i). The backing buffer is
// mutated through its inttoptr'd element pointer; len/cap/data are unchanged.
func (c *codegen) emitBuiltinVecReverse(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("m5fpbrwd", "vec.reverse: needs receiver")
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("uwaizocg", "vec.reverse: no receiver slot")
	}
	elemLL, _ := c.elemInfoOfVec(recv)
	vv := c.treg("rvv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	dataG := c.treg("rvd")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", dataG, vv))
	base := dataG
	skip := c.treg("rvs")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, 2\n", skip, lenG))
	lDone := c.label("rvd")
	lBody := c.label("rvb")
	lHead := c.label("rvh")
	lSwap := c.label("rvs")
	lTail := c.label("rvt")
	iNext := c.treg("rvn")
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", skip, lDone, lBody))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lBody))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lHead))
	iR := c.treg("rvi")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ 0, %%%s ], [ %s, %%%s ]\n", iR, lBody, iNext, lTail))
	lenMinusOne := c.treg("rvl1")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", lenMinusOne, lenG))
	jR := c.treg("rvj")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, %s\n", jR, lenMinusOne, iR))
	cmpI := c.treg("rvci")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, %s\n", cmpI, iR, jR))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", cmpI, lSwap, lDone))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lSwap))
	pa := c.treg("rvpa")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", pa, elemLL, elemLL, base, iR))
	pb := c.treg("rvpb")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", pb, elemLL, elemLL, base, jR))
	va := c.treg("rvva")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", va, elemLL, elemLL, pa))
	vb := c.treg("rvvb")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", vb, elemLL, elemLL, pb))
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, vb, elemLL, pa))
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, va, elemLL, pb))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lTail))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lTail))
	iNext = c.treg("rvn")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", iNext, iR))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lDone))
	return nil
}

// emitBuiltinVecInsert lowers `vec.insert(idx, x)`: if the backing buffer is
// full, grow (mirroring push) and copy [0..idx) and [idx..len) around the new
// element via two memcpy's; otherwise shift the tail in place with a memmove
// and store the element. idx is clamped to [0, len].
//
// ⚠️ 摊还 O(1) 不变量（2026-10-21 修正，与 emitBuiltinVecPush 对齐）：
// 重分配（alloc + memcpy + release）**只能**在 len==cap 时发生。
// 早期实作把 alloc + 两次 memcpy + release 写成**直线程**（每次 insert 都做），
// 即便缓冲区未满也拷遍 len 个元素 ⇒ N 次 insert 总拷贝 Σlen = N²/2 ⇒ **O(N²)**。
// 现在：满 → grow（cap×2）；未满 → 原地后移 + 写入（零分配零释放）。
// fast 路径必须用 **memmove**（src/dst 同缓冲且相差一个步长，区域重叠）。
func (c *codegen) emitBuiltinVecInsert(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("al7nsvgl", "vec.insert: needs receiver, index, element")
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("rtopy0mf", "vec.insert: no receiver slot")
	}
	elemLL, stride := c.elemInfoOfVec(recv)
	idxT, idxV := c.loadVal(inst.Args[1])
	idx := idxV
	if r := c.coerce(idxT, idxV, "i64"); r != "" {
		idx = r
	}
	elemT, elemV := c.loadVal(inst.Args[2])
	vv := c.treg("ivv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	capG := c.hdrFieldI64("%vec", vv, 1)
	dataG := c.treg("ivd")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", dataG, vv))
	capZero := c.treg("ivcz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, 0\n", capZero, capG))
	capDouble := c.treg("ivcd")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 2\n", capDouble, capG))
	growCap := c.treg("ivgc")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 1, i64 %s\n", growCap, capZero, capDouble))
	needGrow := c.treg("ivng")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, %s\n", needGrow, lenG, capG))
	newLen := c.treg("ivnl")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", newLen, lenG))
	// srcPtr / idxClamp2 / headBytes / restBytes / dstRestOff 在**入口块**算出：
	// 入口块支配所有后继块，故 grow 与 fast 两条路径都能安全引用
	// （同 emitBuiltinVecPush 的做法）。
	srcPtr := dataG
	idxLo := c.treg("ivil")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", idxLo, idx))
	idxClamp := c.treg("ivic")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", idxClamp, idxLo, idx))
	idxHi := c.treg("ivih")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, %s\n", idxHi, idxClamp, lenG))
	idxClamp2 := c.treg("ivic2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", idxClamp2, idxHi, lenG, idxClamp))
	// 头段 [0..idx) 与尾段 [idx..len) 的位元组数；尾段要整体右移一个步长。
	headBytes := c.treg("ivhb")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", headBytes, idxClamp2, stride))
	restCount := c.treg("ivrc")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, %s\n", restCount, lenG, idxClamp2))
	restBytes := c.treg("ivrb")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", restBytes, restCount, stride))
	dstRestOff := c.treg("ivdr")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, %s\n", dstRestOff, headBytes, stride))
	// 元素的深拷贝（%str-long → str_clone，%vec → vecDeepClone）与缓冲无关，
	// 在分支前做一次，两条路径共用克隆后的 elemV。
	// Owned-string element: clone before storing into the vec (same reasoning
	// as emitBuiltinVecPush — a by-value store shares the temp's buffer, which
	// the temp's drop would free out from under the vec element).
	if elemLL == "%str-long" {
		cl := c.treg("ivc2")
		c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_clone(%%str-long %s)\n", cl, elemV))
		elemV = cl
	}
	// A %vec element (a nested slice, e.g. `outer.insert(0, inner)` with
	// `outer [][]i64`) would otherwise be stored by value, sharing the inserted
	// slice's backing buffer with the temp it came from. The temp's drop frees
	// that buffer out from under the vec element — the exact UAF / double-free
	// the PUSH path (the `elemLL == "%vec"` branch in emitBuiltinVecPush) and the
	// assignment path (emitIndexStore's `elemT == "%vec" && valT == "%vec"`
	// branch) already guard against. This is the third and last of the three
	// by-value element writes (vec.push / vec.insert / v[i] = x) that
	// cloneStructElemLeaves names, and insert was the one that never got the
	// clone — so insert aliased nested slices while push and assignment gave
	// the container its own copy.
	//
	// T is the RECEIVER's element's element type. For `outer [][]i64` the
	// receiver's element is `[]i64`, so T is `i64`, and vecDeepClone(`i64`, 0)
	// copies the inserted slice's buffer (its elements are i64) — which is
	// exactly the clone the push path performs with vecElemTypeID(elem). We
	// derive T from the receiver's RAW type (rawTypeOf, already used by
	// elemInfoOfVec just above and resolved in every emit context) rather than
	// from the inserted value's type, so this path does not depend on the full
	// analysis/drop-insertion pass poppingulating the value's LocalTypes — the
	// clone and the matching free (emitDrop's sliceElemTypeOfRaw) cannot drift
	// apart. vecDeepClone specialises on T and recurses for nested slices.
	if elemLL == "%vec" {
		raw := strings.TrimPrefix(c.rawTypeOf(recv), "[]")
		raw = ty.StripOptionRaw(raw)
		if et := c.sliceElemTypeOfRaw(raw); et != NoType {
			if cl := c.vecDeepClone(et, 0); cl != "" {
				cv := c.treg("ivcv")
				c.sb.WriteString(fmt.Sprintf("  %s = call %%vec %s(%%vec %s)\n", cv, cl, elemV))
				elemV = cv
			}
		}
	}
	// A tagged enum is stored by value, so its live variant must be cloned
	// before either insert branch stores it. Clone once into compiler-owned
	// staging storage; the subsequent aggregate loads transfer that private
	// payload into the vector without another destructor for the staging slot.
	if elemT == elemLL && c.taggedEnumTypeByLLVM(elemLL) != nil {
		if et := c.taggedEnumTypeByLLVM(elemLL); et != nil && c.mod.enumPayloadCloneable(et) {
			if ei := c.mod.TaggedEnums[et.Raw]; ei != nil {
				c.emitEnumCloneHelper(ei, elemLL)
				if srcAddr := c.addrOfValue(inst.Args[2], elemLL, elemV); srcAddr != "" {
					c.loadSeq++
					tmp := fmt.Sprintf("%%ivct.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = alloca %s\n", tmp, elemLL)
					c.loadSeq++
					src := fmt.Sprintf("%%ivcs.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to %s*\n", src, srcAddr, elemLL)
					fmt.Fprintf(c.sb, "  call void @%s(%s* %s, %s* %s)\n",
						enumCloneName(elemLL), elemLL, tmp, elemLL, src)
					c.loadSeq++
					cloned := fmt.Sprintf("%%ivcv.%d", c.loadSeq)
					fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", cloned, elemLL, elemLL, tmp)
					elemV = cloned
				}
			}
		}
	}
	//
	// ⚠️ O(N) → 摊还 O(1) 修正（2026-10-21）：重分配（alloc + memcpy + release）
	// **只能**在 len==cap 时发生，与 emitBuiltinVecPush 的不变量对齐。
	//
	// 原本这段是**直线程**：每次 insert 都无条件
	// `nolang_rc_alloc(newCap*stride)` + 两次 memcpy（拷满整个缓冲）+
	// `nolang_free(旧)`。于是即便 len<cap（还有空位），也把既有的 len 个元素
	// 整體搬一遍 ⇒ N 次 insert 总拷贝 Σlen = N²/2 ⇒ **O(N²)**。
	//
	// 现在：满 → grow（cap×2）；未满 → **原地**后移尾部 + 写入，零分配零释放。
	//
	// 内存安全性（与 push 同一套论证）：
	//   - fast 路径不分配也不释放，引用计数天然平衡；
	//   - 原地后移写在**已分配容量内**（最大下标 len < cap），属界内写入；
	//   - 别名各方各自的 {len,cap,data} 描述符按值拷贝，被别名容器的逻辑内容
	//     （下标 0..len-1）不受影响；
	//   - grow 路径的 release 由 insertBorrowRetains 的 retain 兜底（见 push）。
	lGrow := c.label("vigrow")
	lFast := c.label("vifast")
	lJoin := c.label("vijoin")
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", needGrow, lGrow, lFast))

	// ── grow 路径：满 → 新缓冲 cap*2（空则 1）、搬旧内容、release 旧缓冲 ──
	c.sb.WriteString(fmt.Sprintf("%s:\n", lGrow))
	growSz := c.treg("ivgsz")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", growSz, growCap, stride))
	newBufG := c.treg("ivnbg")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", newBufG, growSz))
	// 头段 [0..idx)
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", newBufG, srcPtr, headBytes))
	// 尾段 [idx..len) → [idx+1..len+1)。新旧缓冲不重叠，用 memcpy。
	srcRestG := c.treg("ivsrg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", srcRestG, srcPtr, headBytes))
	dstRestG := c.treg("ivdrg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", dstRestG, newBufG, dstRestOff))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dstRestG, srcRestG, restBytes))
	// 写入新元素。位置 idx 与尾段的目标区 [idx+1..len] 不重叠，故先后皆可；
	// 放在尾段之后是为了与 fast 路径保持同一次序，便于对照。
	ebaseG := c.treg("ivebg")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %s*\n", ebaseG, newBufG, elemLL))
	eptrG := c.treg("ivepg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", eptrG, elemLL, elemLL, ebaseG, idxClamp2))
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, elemV, elemLL, eptrG))
	// Same by-value sharing as emitBuiltinVecPush — see cloneStructElemLeaves.
	c.cloneStructElemLeaves(eptrG, elemLL)
	// Release the old buffer; see emitBuiltinVecPush for why this is
	// unconditional (the borrow read retained it, so this is a release).
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", srcPtr))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lJoin))

	// ── fast 路径：未满（len < cap）→ 原地后移尾部 + 写入，零分配零释放 ──
	//
	// ⚠️ 必须用 **memmove** 而不是 memcpy：src/dst 落在**同一个**缓冲内且相差
	// 一个步长（dst = src + stride），区域重叠；memcpy 对重叠区域是未定义行为
	// （opt 可能按 16 位元组宽度整塊搬，寫出重複元素）。
	c.sb.WriteString(fmt.Sprintf("%s:\n", lFast))
	srcRestF := c.treg("ivsrf")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", srcRestF, srcPtr, headBytes))
	dstRestF := c.treg("ivdrf")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", dstRestF, srcPtr, dstRestOff))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memmove.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dstRestF, srcRestF, restBytes))
	// 后移**之后**才写入新元素：位置 idx 是尾段的**源**而非目标，
	// 先写会被尾段搬到 idx+1，原来的元素则丢失。
	ebaseF := c.treg("ivebf")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %s*\n", ebaseF, srcPtr, elemLL))
	eptrF := c.treg("ivepf")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", eptrF, elemLL, elemLL, ebaseF, idxClamp2))
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, elemV, elemLL, eptrF))
	c.cloneStructElemLeaves(eptrF, elemLL)
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lJoin))

	// ── join：汇聚「缓冲指针」与「新容量」，后续逻辑不变 ──
	c.sb.WriteString(fmt.Sprintf("%s:\n", lJoin))
	newBuf := c.treg("ivnb")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i8* [ %s, %%%s ], [ %s, %%%s ]\n",
		newBuf, newBufG, lGrow, srcPtr, lFast))
	newCap := c.treg("ivnc")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ %s, %%%s ], [ %s, %%%s ]\n",
		newCap, growCap, lGrow, capG, lFast))
	s2 := c.vecFromParts(newLen, newCap, newBuf)
	c.sb.WriteString(fmt.Sprintf("  store %%vec %s, %%vec* %s\n", s2, slot))
	return nil
}

// emitBuiltinVecRemove lowers `vec.remove(idx)`: copy [0..idx) and [idx+1..len)
// around the removed element, free the old buffer, and return the element.
// idx is clamped to [0, len]; newLen = max(0, len-1).
func (c *codegen) emitBuiltinVecRemove(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("64t1vgh6", "vec.remove: needs receiver, index")
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("p1ujpxwi", "vec.remove: no receiver slot")
	}
	elemLL, stride := c.elemInfoOfVec(recv)
	idxT, idxV := c.loadVal(inst.Args[1])
	idx := idxV
	if r := c.coerce(idxT, idxV, "i64"); r != "" {
		idx = r
	}
	vv := c.treg("rmv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	dataG := c.treg("rmd")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", dataG, vv))
	base := dataG
	eptr := c.treg("rmep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i64 %s\n", eptr, elemLL, elemLL, base, idx))
	removed := c.treg("rmrv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", removed, elemLL, elemLL, eptr))
	if inst.Dst > NoVal {
		if ds := c.valSlot[inst.Dst]; ds != "" {
			c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, removed, elemLL, ds))
		}
	}
	z := c.treg("rmz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, 0\n", z, lenG))
	dec := c.treg("rmd2")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", dec, lenG))
	newLen := c.treg("rmnl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", newLen, z, dec))
	srcPtr := dataG
	sz := c.treg("rmsz")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", sz, newLen, stride))
	newBuf := c.treg("rmnb")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", newBuf, sz))
	idxLo := c.treg("rmil")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", idxLo, idx))
	idxClamp := c.treg("rmic")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", idxClamp, idxLo, idx))
	idxHi := c.treg("rmih")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, %s\n", idxHi, idxClamp, lenG))
	idxClamp2 := c.treg("rmic2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", idxClamp2, idxHi, lenG, idxClamp))
	bytes1 := c.treg("rmb1")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", bytes1, idxClamp2, stride))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", newBuf, srcPtr, bytes1))
	restCount := c.treg("rmrc")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, %s\n", restCount, dec, idxClamp2))
	restNeg := c.treg("rmrn")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", restNeg, restCount))
	restCountC := c.treg("rmrcc")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", restCountC, restNeg, restCount))
	restBytes := c.treg("rmrb")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", restBytes, restCountC, stride))
	srcRestIdx := c.treg("rmsri")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", srcRestIdx, idxClamp2))
	srcRestOff := c.treg("rmsr")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", srcRestOff, srcRestIdx, stride))
	srcRest := c.treg("rmsr2")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", srcRest, srcPtr, srcRestOff))
	dstRestOff := c.treg("rmdr")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", dstRestOff, idxClamp2, stride))
	dstRest := c.treg("rmdr2")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", dstRest, newBuf, dstRestOff))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", dstRest, srcRest, restBytes))
	// Release the old buffer; see emitBuiltinVecPush for why this is
	// unconditional (the borrow read retained it, so this is a release).
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", srcPtr))
	s2 := c.vecFromParts(newLen, newLen, newBuf)
	c.sb.WriteString(fmt.Sprintf("  store %%vec %s, %%vec* %s\n", s2, slot))
	return nil
}

// emitBuiltinVecSort lowers `[]t.asc`/`[]t.desc` (forward vec-sort-asc/vec-sort-desc):
// a stable in-place sort over the backing buffer. Slices shorter than 32 elements
// use insertion sort (no scratch allocation); larger ones use bottom-up merge
// sort with one temporary buffer of len*stride bytes (@nolang_rc_alloc /
// @nolang_free), giving O(n log n) worst-case time. Elements are moved by typed
// load/store rather than retain/release, so ownership is preserved for any
// element type (including %str-long). len/cap/data are unchanged. asc=true
// yields ascending order.
func (c *codegen) emitBuiltinVecSort(inst *Inst, asc bool) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("iykbgab6", "vec.sort: needs receiver")
	}
	recv := inst.Args[0]
	slot, _ := c.resolveReceiverSlot(recv, inst)
	if slot == "" {
		return i18n.Errorf("0coyzo4x", "vec.sort: no receiver slot")
	}
	elemLL, stride := c.elemInfoOfVec(recv)
	vv := c.treg("stv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%vec, %%vec* %s\n", vv, slot))
	lenG := c.hdrFieldI64("%vec", vv, 0)
	base := c.treg("std")
	c.sb.WriteString(fmt.Sprintf("  %s = extractvalue %%vec %s, 2\n", base, vv))

	// Typed pointer to element buf[idx] (buf is either base or the merge scratch).
	elemPtr := func(buf, idx string) string {
		off := c.treg("mso")
		c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", off, idx, stride))
		raw := c.treg("msp")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", raw, buf, off))
		typed := c.treg("mst")
		c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %s*\n", typed, raw, elemLL))
		return typed
	}
	// True when left must be ordered after right; strict comparison keeps equal
	// elements in their original relative order (stable).
	greater := func(left, right string) string {
		if asc {
			return c.emitLessThan(right, left, elemLL)
		}
		return c.emitLessThan(left, right, elemLL)
	}

	small := c.treg("sts")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, 32\n", small, lenG))
	lInsertInit := c.label("sii")
	lInsertOuterHead := c.label("sio")
	lInsertInnerInit := c.label("siin")
	lInsertInnerHead := c.label("sih")
	lInsertCmp := c.label("sic")
	lInsertShift := c.label("sis")
	lInsertStore := c.label("sist")
	lInsertOuterLatch := c.label("sil")
	lWidthInit := c.label("smwi")
	lWidthHead := c.label("smwh")
	lWidthEnd := c.label("smwe")
	lLeftInit := c.label("smli")
	lLeftHead := c.label("smlh")
	lLeftBody := c.label("smlb")
	lMergeInit := c.label("smmi")
	lMergeHead := c.label("smmh")
	lMergePick := c.label("smmp")
	lMergeCmp := c.label("smmc")
	lCompare := c.label("smcp")
	lTakeLeft := c.label("smtl")
	lTakeRight := c.label("smtr")
	lLeftLatch := c.label("smll")
	lFree := c.label("smf")
	lDone := c.label("smd")

	// Pre-allocate loop register names referenced by forward phi nodes.
	iInc := c.treg("stii")
	jDec := c.treg("stjd")
	iiNextL := c.treg("smil")
	jjNextR := c.treg("smjr")
	kkNextL := c.treg("smkl")
	kkNextR := c.treg("smkr")
	leftNext := c.treg("smln")
	widthNext := c.treg("smwn")

	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", small, lInsertInit, lWidthInit))

	// Small slice: insertion sort (stable, in-place, no heap allocation).
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertInit))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lInsertOuterHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertOuterHead))
	iPhi := c.treg("sti")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ 1, %%%s ], [ %s, %%%s ]\n", iPhi, lInsertInit, iInc, lInsertOuterLatch))
	iDone := c.treg("stid")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp uge i64 %s, %s\n", iDone, iPhi, lenG))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", iDone, lDone, lInsertInnerInit))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertInnerInit))
	keyPtr := elemPtr(base, iPhi)
	key := c.treg("stk")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", key, elemLL, elemLL, keyPtr))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lInsertInnerHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertInnerHead))
	jPhi := c.treg("stj")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ %s, %%%s ], [ %s, %%%s ]\n", jPhi, iPhi, lInsertInnerInit, jDec, lInsertShift))
	jPos := c.treg("stjp2")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ugt i64 %s, 0\n", jPos, jPhi))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", jPos, lInsertCmp, lInsertStore))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertCmp))
	jm1 := c.treg("stjm")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", jm1, jPhi))
	prevPtr := elemPtr(base, jm1)
	prev := c.treg("stpv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", prev, elemLL, elemLL, prevPtr))
	shiftCond := greater(prev, key)
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", shiftCond, lInsertShift, lInsertStore))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertShift))
	dstPtr := elemPtr(base, jPhi)
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, prev, elemLL, dstPtr))
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", jDec, jPhi))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lInsertInnerHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertStore))
	storePtr := elemPtr(base, jPhi)
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, key, elemLL, storePtr))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lInsertOuterLatch))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lInsertOuterLatch))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", iInc, iPhi))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lInsertOuterHead))

	// Large slice: bottom-up merge sort. Each width pass merges buf[..] into
	// base[..] (src and dst are disjoint), then copies base back into buf.
	c.sb.WriteString(fmt.Sprintf("%s:\n", lWidthInit))
	bytes := c.treg("smby")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, %s\n", bytes, lenG, stride))
	buf := c.treg("smbuf")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, bytes))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", buf, base, bytes))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lWidthHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lWidthHead))
	widthPhi := c.treg("smw")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ 1, %%%s ], [ %s, %%%s ]\n", widthPhi, lWidthInit, widthNext, lWidthEnd))
	wDone := c.treg("smwd")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp uge i64 %s, %s\n", wDone, widthPhi, lenG))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", wDone, lFree, lLeftInit))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lLeftInit))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lLeftHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lLeftHead))
	leftPhi := c.treg("sml")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ 0, %%%s ], [ %s, %%%s ]\n", leftPhi, lLeftInit, leftNext, lLeftLatch))
	twoW := c.treg("smtw")
	c.sb.WriteString(fmt.Sprintf("  %s = shl i64 %s, 1\n", twoW, widthPhi))
	leftEnd := c.treg("smld")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp uge i64 %s, %s\n", leftEnd, leftPhi, lenG))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", leftEnd, lWidthEnd, lLeftBody))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lLeftBody))
	midRaw := c.treg("smmr")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, %s\n", midRaw, leftPhi, widthPhi))
	midOvf := c.treg("smmo")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ugt i64 %s, %s\n", midOvf, midRaw, lenG))
	mid := c.treg("smmid")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", mid, midOvf, lenG, midRaw))
	rightRaw := c.treg("smrr")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, %s\n", rightRaw, leftPhi, twoW))
	rightOvf := c.treg("smro")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ugt i64 %s, %s\n", rightOvf, rightRaw, lenG))
	right := c.treg("smright")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", right, rightOvf, lenG, rightRaw))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lMergeInit))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lMergeInit))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lMergeHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lMergeHead))
	ii := c.treg("smi")
	jj := c.treg("smj")
	kk := c.treg("smk")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ %s, %%%s ], [ %s, %%%s ], [ %s, %%%s ]\n", ii, leftPhi, lMergeInit, iiNextL, lTakeLeft, ii, lTakeRight))
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ %s, %%%s ], [ %s, %%%s ], [ %s, %%%s ]\n", jj, mid, lMergeInit, jj, lTakeLeft, jjNextR, lTakeRight))
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ %s, %%%s ], [ %s, %%%s ], [ %s, %%%s ]\n", kk, leftPhi, lMergeInit, kkNextL, lTakeLeft, kkNextR, lTakeRight))
	kDone := c.treg("smkd")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp uge i64 %s, %s\n", kDone, kk, right))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", kDone, lLeftLatch, lMergePick))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lMergePick))
	jEnd := c.treg("smje")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp uge i64 %s, %s\n", jEnd, jj, right))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", jEnd, lTakeLeft, lMergeCmp))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lMergeCmp))
	iEnd := c.treg("smie")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp uge i64 %s, %s\n", iEnd, ii, mid))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", iEnd, lTakeRight, lCompare))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lCompare))
	cmpLPtr := elemPtr(buf, ii)
	cmpL := c.treg("smlv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", cmpL, elemLL, elemLL, cmpLPtr))
	cmpRPtr := elemPtr(buf, jj)
	cmpR := c.treg("smrv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", cmpR, elemLL, elemLL, cmpRPtr))
	pickRight := greater(cmpL, cmpR)
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", pickRight, lTakeRight, lTakeLeft))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lTakeLeft))
	lvPtr := elemPtr(buf, ii)
	lv := c.treg("smvl")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", lv, elemLL, elemLL, lvPtr))
	ldPtr := elemPtr(base, kk)
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, lv, elemLL, ldPtr))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", iiNextL, ii))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", kkNextL, kk))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lMergeHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lTakeRight))
	rvPtr := elemPtr(buf, jj)
	rv := c.treg("smvr")
	c.sb.WriteString(fmt.Sprintf("  %s = load %s, %s* %s\n", rv, elemLL, elemLL, rvPtr))
	rdPtr := elemPtr(base, kk)
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", elemLL, rv, elemLL, rdPtr))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", jjNextR, jj))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", kkNextR, kk))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lMergeHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lLeftLatch))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, %s\n", leftNext, leftPhi, twoW))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lLeftHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lWidthEnd))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", buf, base, bytes))
	c.sb.WriteString(fmt.Sprintf("  %s = shl i64 %s, 1\n", widthNext, widthPhi))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lWidthHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lFree))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", buf))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lDone))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lDone))
	return nil
}

// unameBufGeometry returns the C-side layout of struct utsname for goos: the
// width of one field, the number of fields uname(2) actually writes, the total
// buffer size we must alloca, and the offsets of the five fields os.utsname
// adopts.
//
// Linux/glibc (and the kernel's struct new_utsname copied out by uname(2)) has
// SIX 65-byte fields — sysname, nodename, release, version, machine and the GNU
// extension domainname — so copy_to_user writes 6*65 = 390 bytes regardless of
// how many fields the caller reads back. Allocating only the five exposed
// fields (325 bytes) is a 65-byte stack overflow: silent on linux/arm64, but on
// x86_64 (CI's ubuntu-latest) it clobbers neighbouring locals / the return
// address, which is the SIGSEGV in test-std/src/unix.no — its `u = os.uname()`
// guard shares the frame with the socket path used by fs.remove() afterwards.
//
// macOS has exactly five 256-byte fields, and the Windows shim writes the same
// five-field layout.
func unameBufGeometry(goos string) (fieldLen, fieldCount, totalSize int64, offsets [5]int64) {
	fieldLen, fieldCount = 256, 5
	if goos == "linux" {
		fieldLen, fieldCount = 65, 6
	}
	totalSize = fieldLen * fieldCount
	offsets = [5]int64{0, fieldLen, fieldLen * 2, fieldLen * 3, fieldLen * 4}
	return
}

// emitBuiltinUname lowers `os.uname()` -> utsname. The C struct utsname is a
// packed array of NUL-terminated char fields, each _UTSNAME_LENGTH bytes wide
// (256 on macOS, 65 on Linux). macOS has five fields; Linux/glibc and the
// kernel's struct new_utsname have SIX (the extra domainname), so the buffer
// handed to uname(2) must cover all six even though os.utsname only exposes
// five. We alloca the C buffer, call uname(buf), then adopt each of the first
// five fields as an owned %str-long via @str_from_cstr and store it into the
// result %utsname struct. This mirrors the legacy call_stdlib.go uname inliner.
func (c *codegen) emitBuiltinUname(inst *Inst) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("mv6ox1tw", "uname: no result slot")
	}
	// The result struct is registered under its module-qualified name
	// (e.g. os.utsname -> %os_utsname); resolve it from the collected struct
	// fields rather than ptype, which only sees the unqualified result type
	// "utsname" and would miss the lookup.
	dstLT := c.structLLVMType("utsname")
	if dstLT == "" {
		return i18n.Errorf("9ru0tpwh", "uname: utsname struct type not collected")
	}

	_, _, totalSize, offsets := unameBufGeometry(targetGOOS())

	// Windows has no uname(2): the prelude shim nolang.win_uname fills the same
	// five-field layout (256 bytes each) from Win32 facts (see
	// builtin_win_shims.go). The buffer geometry matches the shim exactly.
	unameFn := "uname"
	if targetGOOS() == "windows" {
		unameFn = "nolang.win_uname"
	}
	c.decl(fmt.Sprintf("declare i32 @%s(i8*)", unameFn))

	unBuf := c.treg("unbuf")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [%d x i8]\n", unBuf, totalSize))
	unBufPtr := c.treg("unbufp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [%d x i8], [%d x i8]* %s, i64 0, i64 0\n", unBufPtr, totalSize, totalSize, unBuf))
	unRet := c.treg("unret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @%s(i8* %s)\n", unRet, unameFn, unBufPtr))

	for i := 0; i < 5; i++ {
		fldGEP := c.treg("unfld")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [%d x i8], [%d x i8]* %s, i64 0, i64 %d\n", fldGEP, totalSize, totalSize, unBuf, offsets[i]))
		strReg := c.treg("unstr")
		c.sb.WriteString(fmt.Sprintf("  %s = call %%str-long @str_from_cstr(i8* %s)\n", strReg, fldGEP))
		dstGEP := c.treg("undst")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %s, %s* %s, i32 0, i32 %d\n", dstGEP, dstLT, dstLT, dstSlot, i))
		c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", strReg, dstGEP))
	}
	return nil
}

// emitBuiltinNetIcmpOpen lowers `net.net-icmp-open()` -> fd i64: create an ICMP
// socket for ping.
//
//	macOS / Linux: socket(AF_INET, SOCK_DGRAM=2, IPPROTO_ICMP=1) — unprivileged.
//	               On Linux this is the "ping socket", gated by
//	               net.ipv4.ping_group_range (0 2147483647 on Ubuntu / GH runners).
//	Other:         socket(AF_INET, SOCK_RAW=3, IPPROTO_ICMP=1).
//
// Why Linux no longer uses SOCK_RAW: it needs CAP_NET_RAW, so unprivileged CI
// runners got fd=-1 and lost every ping assertion. Even with CAP_NET_RAW it
// does not work: a RAW IPPROTO_ICMP socket receives our own outgoing Echo
// Request (type=8) before the reply, and ping-once's single recvfrom treats
// that as a failure. There is no working fallback to preserve, so a host that
// denies the DGRAM ping socket simply gets fd=-1 and the test suite SKIPs.
//
// Returns the fd (>=0 on success, -1 on error). The OS-specific sockType is
// chosen at codegen time from the compilation target (see targetGOOS in
// platform.go).
func (c *codegen) emitBuiltinNetIcmpOpen(inst *Inst) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("amiajbn5", "net-icmp-open: no result slot")
	}
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	sockType := int32(3) // SOCK_RAW (other targets)
	if goos := targetGOOS(); goos == "darwin" || goos == "linux" {
		sockType = 2 // SOCK_DGRAM (unprivileged ICMP)
	}
	c.decl("declare i32 @socket(i32, i32, i32)")
	sock := c.treg("icmp.sock")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @socket(i32 2, i32 %d, i32 1)\n", sock, sockType))
	fd := c.treg("icmp.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", fd, sock))
	if dstLT != "i64" {
		if r := c.coerce("i64", fd, dstLT); r != "" {
			fd = r
		}
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, fd, dstLT, dstSlot))
	return nil
}

// emitBuiltinWinWsaStartup lowers `os.win-wsa-startup()` -> bool: calls
// WSAStartup(MAKEWORD(2,2)=514, &WSAData) and reports success when the
// return code is 0. A stack [512 x i8] satisfies the >=408-byte WSADATA
// layout, so the lowering has no module-global dependency. The only call
// site in std/net is guarded by `#{win-*}`, so this runs on Windows targets
// only; on other platforms Winsock does not exist and it stores false.
func (c *codegen) emitBuiltinWinWsaStartup(inst *Inst) error {
	if inst.Dst <= NoVal {
		return nil
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("rw998t51", "win-wsa-startup: no result slot")
	}
	if targetGOOS() != "windows" {
		if v := c.coerce("i1", "false", dstLT); v != "" {
			c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
		}
		return nil
	}
	c.decl("declare i32 @WSAStartup(i16, i8*)")
	buf := c.treg("wsa.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [512 x i8]\n", buf))
	bufp := c.treg("wsa.bufp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [512 x i8], [512 x i8]* %s, i64 0, i64 0\n", bufp, buf))
	rc := c.treg("wsa.rc")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @WSAStartup(i16 514, i8* %s)\n", rc, bufp))
	ok := c.treg("wsa.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", ok, rc))
	v := c.coerce("i1", ok, dstLT)
	if v == "" {
		return i18n.Errorf("998pp6wy", "win-wsa-startup: cannot coerce i1 to %s", dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetDial lowers `net.net-dial(host, port)` -> fd i64: create a TCP
// client connection. Performs socket(AF_INET, SOCK_STREAM, 0) +
// getaddrinfo(host) (which resolves DNS hostnames — not just IP literals,
// unlike the old inet_pton path) + connect. The returned sockaddr_in's
// sin_port is overwritten with htons(port) since we pass a NULL service to
// getaddrinfo. On getaddrinfo failure the fd is -1; the higher layers
// (dns.dial) fall back to their own resolver or report the error.
func (c *codegen) emitBuiltinNetDial(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("8ndov8z0", "net-dial: needs (host, port)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("2u2o0e24", "net-dial: no result slot")
	}
	hostPtr := c.cstrOf(inst.Args[0])
	if hostPtr == "" {
		return i18n.Errorf("l9lio3b1", "net-dial: cannot marshal host as C string")
	}
	_, portReg := c.loadVal(inst.Args[1])

	c.decl("declare i32 @socket(i32, i32, i32)")
	c.decl("declare i32 @connect(i32, i8*, i32)")
	c.decl("declare i32 @getaddrinfo(i8*, i8*, %struct.addrinfo*, %struct.addrinfo**)")
	c.decl("declare void @freeaddrinfo(%struct.addrinfo*)")

	// ai_addr field index inside struct addrinfo differs by platform (both are
	// 48 bytes; only the field ORDER differs):
	//   glibc (linux):  ..., ai_addrlen, ai_addr, ai_canonname, ai_next  -> ai_addr @5
	//   macOS (darwin): ..., ai_addrlen, ai_canonname, ai_addr, ai_next -> ai_addr @6
	aiAddrIdx := 5
	if targetGOOS() == "darwin" {
		aiAddrIdx = 6
	}

	// socket(AF_INET=2, SOCK_STREAM=1, 0)
	sock := c.treg("netd.sock")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @socket(i32 2, i32 1, i32 0)\n", sock))

	// connect(2) 没有超时参数：对端被防火墙静默丢弃（黑洞）时，内核只会按
	// SYN 重传预算干等 —— Linux 默认 tcp_syn_retries=6 约 127 秒。这一等还会
	// 被放大：dns.dial 失败后会换 IP 再连一次，TLS 1.3 协商失败后
	// connect-12 还会重新 dial 一次，于是一次 git ls-remote 能拖到十几分钟。
	// 2026-12-13 nohub 的 CI「同步清单」就是这么挂了 6 小时：macOS 采样栈停在
	// dns_dial -> __connect（3867/3867 个样本）。
	// 这里在 connect 之前用 setsockopt 把 TCP 层连接超时压到几秒，
	// 让"连不上"表现为快速失败而不是长时间挂起。
	if goos := targetGOOS(); goos == "darwin" || goos == "linux" {
		c.decl("declare i32 @setsockopt(i32, i32, i32, i8*, i32)")
		// 两边都是 IPPROTO_TCP = 6，但选项名与语义不同：
		//   darwin: TCP_CONNECTIONTIMEOUT = 0x20，值单位「秒」
		//   linux : TCP_SYNCNT = 7，值是 SYN 重传次数（2 ⇒ 约 7 秒放弃）
		optName := "32"
		optVal := fmt.Sprintf("%d", netConnectTimeoutSeconds)
		if goos == "linux" {
			optName = "7"
			optVal = "2"
		}
		cto := c.treg("netd.cto")
		c.sb.WriteString(fmt.Sprintf("  %s = alloca i32\n", cto))
		c.sb.WriteString(fmt.Sprintf("  store i32 %s, i32* %s\n", optVal, cto))
		c.sb.WriteString(fmt.Sprintf("  call i32 @setsockopt(i32 %s, i32 6, i32 %s, i8* %s, i32 4)\n", sock, optName, cto))
	}

	// hints.addrinfo: ai_family=AF_INET(2), ai_socktype=SOCK_STREAM(1), rest 0
	hints := c.treg("netd.hints")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca %%struct.addrinfo\n", hints))
	hintsI8 := c.treg("netd.hintsi8")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast %%struct.addrinfo* %s to i8*\n", hintsI8, hints))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 48, i1 0)\n", hintsI8))
	hintsFam := c.treg("netd.hfam")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%struct.addrinfo, %%struct.addrinfo* %s, i64 0, i32 1\n", hintsFam, hints))
	c.sb.WriteString(fmt.Sprintf("  store i32 2, i32* %s\n", hintsFam))
	hintsType := c.treg("netd.htype")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%struct.addrinfo, %%struct.addrinfo* %s, i64 0, i32 2\n", hintsType, hints))
	c.sb.WriteString(fmt.Sprintf("  store i32 1, i32* %s\n", hintsType))

	// res = addrinfo**
	resPtr := c.treg("netd.res")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca %%struct.addrinfo*\n", resPtr))

	// gai = getaddrinfo(host, NULL, &hints, &res)
	gai := c.treg("netd.gai")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @getaddrinfo(i8* %s, i8* null, %%struct.addrinfo* %s, %%struct.addrinfo** %s)\n",
		gai, hostPtr, hints, resPtr))
	// host C string is no longer needed
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", hostPtr))

	// sin_port = htons(port) = ((port & 0xff) << 8) | ((port >> 8) & 0xff)
	plo := c.treg("netd.plo")
	c.sb.WriteString(fmt.Sprintf("  %s = and i64 %s, 255\n", plo, portReg))
	plo8 := c.treg("netd.plo8")
	c.sb.WriteString(fmt.Sprintf("  %s = shl i64 %s, 8\n", plo8, plo))
	phiv := c.treg("netd.phiv")
	c.sb.WriteString(fmt.Sprintf("  %s = lshr i64 %s, 8\n", phiv, portReg))
	phi8 := c.treg("netd.phi8")
	c.sb.WriteString(fmt.Sprintf("  %s = and i64 %s, 255\n", phi8, phiv))
	pnet := c.treg("netd.pnet")
	c.sb.WriteString(fmt.Sprintf("  %s = or i64 %s, %s\n", pnet, plo8, phi8))
	pnet16 := c.treg("netd.pnet16")
	c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i16\n", pnet16, pnet))

	// branch: only dereference *res when getaddrinfo succeeded
	gaiOk := c.treg("netd.gaiok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", gaiOk, gai))
	okBlk := c.label("netd.ok")
	failBlk := c.label("netd.fail")
	doneBlk := c.label("netd.done")
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", gaiOk, okBlk, failBlk))

	c.sb.WriteString(okBlk + ":\n")
	resv := c.treg("netd.resv")
	c.sb.WriteString(fmt.Sprintf("  %s = load %%struct.addrinfo*, %%struct.addrinfo** %s\n", resv, resPtr))
	aiAddrGep := c.treg("netd.aiaddrg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%struct.addrinfo, %%struct.addrinfo* %s, i64 0, i32 %d\n", aiAddrGep, resv, aiAddrIdx))
	aiAddr := c.treg("netd.aiaddr")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** %s\n", aiAddr, aiAddrGep))
	// overwrite sin_port (offset 2 in sockaddr_in) with htons(port)
	portGEP := c.treg("netd.portg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 2\n", portGEP, aiAddr))
	portGEP16 := c.treg("netd.portg16")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i16*\n", portGEP16, portGEP))
	c.sb.WriteString(fmt.Sprintf("  store i16 %s, i16* %s\n", pnet16, portGEP16))
	conn := c.treg("netd.conn")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @connect(i32 %s, i8* %s, i32 16)\n", conn, sock, aiAddr))
	c.sb.WriteString(fmt.Sprintf("  call void @freeaddrinfo(%%struct.addrinfo* %s)\n", resv))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneBlk))

	c.sb.WriteString(failBlk + ":\n")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", doneBlk))

	c.sb.WriteString(doneBlk + ":\n")
	connPhi := c.treg("netd.connphi")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i32 [ %s, %%%s ], [ -1, %%%s ]\n", connPhi, conn, okBlk, failBlk))

	// fd = (socket ok && connect ok) ? socket : -1
	sockOk := c.treg("netd.sok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", sockOk, sock))
	sock64 := c.treg("netd.s64")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", sock64, sock))
	s1 := c.treg("netd.s1")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", s1, sockOk, sock64))
	connOk := c.treg("netd.cok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", connOk, connPhi))
	fd := c.treg("netd.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", fd, connOk, s1))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", fd, dstSlot))
	return nil
}

// emitBuiltinNetListen lowers `net.net-listen(host, port)` -> fd i64: create a
// TCP listening socket. Performs socket(AF_INET, SOCK_STREAM, 0) +
// setsockopt(SO_REUSEADDR) + bind + listen, mirroring the legacy backend
// (build/llvm/call_stdlib.go net-listen). The sockaddr_in layout is OS-specific
// exactly as in emitBuiltinNetDial. Returns -1 if any step fails.
func (c *codegen) emitBuiltinNetListen(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("w6xtqb7k", "net-listen: needs (host, port)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("2g4xt4m5", "net-listen: no result slot")
	}
	hostPtr := c.cstrOf(inst.Args[0])
	if hostPtr == "" {
		return i18n.Errorf("45y022ur", "net-listen: cannot marshal host as C string")
	}
	_, portReg := c.loadVal(inst.Args[1])

	darwin := targetGOOS() == "darwin"
	familyOff := int64(0)
	if darwin {
		familyOff = 1
	}
	portOff := int64(2)
	addrOff := int64(4)
	solSocket := int32(1) // Linux SOL_SOCKET
	if darwin {
		solSocket = 65535 // macOS SOL_SOCKET
	}

	c.decl("declare i32 @socket(i32, i32, i32)")
	c.decl("declare i32 @setsockopt(i32, i32, i32, i8*, i32)")
	c.decl("declare i32 @bind(i32, i8*, i32)")
	c.decl("declare i32 @listen(i32, i32)")
	c.decl("declare i32 @inet_pton(i32, i8*, i8*)")

	sock := c.treg("netl.sock")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @socket(i32 2, i32 1, i32 0)\n", sock))

	// SO_REUSEADDR = 1, so a restarted server can rebind a port in TIME_WAIT.
	reuse := c.treg("netl.reuse")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32\n", reuse))
	c.sb.WriteString(fmt.Sprintf("  store i32 1, i32* %s\n", reuse))
	reuseP := c.treg("netl.reusep")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i32* %s to i8*\n", reuseP, reuse))
	c.sb.WriteString(fmt.Sprintf("  call i32 @setsockopt(i32 %s, i32 %d, i32 4, i8* %s, i32 4)\n", sock, solSocket, reuseP))

	addr := c.treg("netl.addr")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [16 x i8]\n", addr))
	addrp := c.treg("netl.addrp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", addrp, addr))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 16, i1 0)\n", addrp))

	if darwin {
		lenGEP := c.treg("netl.leng")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", lenGEP, addr))
		c.sb.WriteString(fmt.Sprintf("  store i8 16, i8* %s\n", lenGEP))
	}
	famGEP := c.treg("netl.famg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 %d\n", famGEP, addr, familyOff))
	c.sb.WriteString(fmt.Sprintf("  store i8 2, i8* %s\n", famGEP))

	// sin_port = htons(port)
	plo := c.treg("netl.plo")
	c.sb.WriteString(fmt.Sprintf("  %s = and i64 %s, 255\n", plo, portReg))
	plo8 := c.treg("netl.plo8")
	c.sb.WriteString(fmt.Sprintf("  %s = shl i64 %s, 8\n", plo8, plo))
	phi := c.treg("netl.phi")
	c.sb.WriteString(fmt.Sprintf("  %s = lshr i64 %s, 8\n", phi, portReg))
	phi8 := c.treg("netl.phi8")
	c.sb.WriteString(fmt.Sprintf("  %s = and i64 %s, 255\n", phi8, phi))
	pnet := c.treg("netl.pnet")
	c.sb.WriteString(fmt.Sprintf("  %s = or i64 %s, %s\n", pnet, plo8, phi8))
	pnet16 := c.treg("netl.pnet16")
	c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i16\n", pnet16, pnet))
	portGEP := c.treg("netl.portg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 %d\n", portGEP, addr, portOff))
	c.sb.WriteString(fmt.Sprintf("  store i16 %s, i16* %s\n", pnet16, portGEP))

	addrGEP := c.treg("netl.addrg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 %d\n", addrGEP, addr, addrOff))
	pton := c.treg("netl.pton")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @inet_pton(i32 2, i8* %s, i8* %s)\n", pton, hostPtr, addrGEP))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", hostPtr))

	bindRet := c.treg("netl.bind")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @bind(i32 %s, i8* %s, i32 16)\n", bindRet, sock, addrp))
	listenRet := c.treg("netl.listen")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @listen(i32 %s, i32 128)\n", listenRet, sock))

	sockOk := c.treg("netl.sok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", sockOk, sock))
	sock64 := c.treg("netl.s64")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", sock64, sock))
	s1 := c.treg("netl.s1")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", s1, sockOk, sock64))
	ptonOk := c.treg("netl.pok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i32 %s, 0\n", ptonOk, pton))
	s2 := c.treg("netl.s2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", s2, ptonOk, s1))
	bindOk := c.treg("netl.bok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", bindOk, bindRet))
	s3 := c.treg("netl.s3")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", s3, bindOk, s2))
	listenOk := c.treg("netl.lok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", listenOk, listenRet))
	fd := c.treg("netl.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", fd, listenOk, s3))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", fd, dstSlot))
	return nil
}

// emitBuiltinNetAccept lowers `net.net-accept(listen-fd)` -> fd i64: accept one
// pending TCP connection. Mirrors the legacy backend (build/llvm/
// call_stdlib.go net-accept): accept(2) into a 16-byte sockaddr buffer with an
// in/out addrlen, sign-extended to i64 (-1 on error).
func (c *codegen) emitBuiltinNetAccept(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("dphrcd1a", "net-accept: needs (listen-fd)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("kxikdkzu", "net-accept: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	c.decl("declare i32 @accept(i32, i8*, i32*)")
	addr := c.treg("neta.addr")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [16 x i8]\n", addr))
	addrp := c.treg("neta.addrp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", addrp, addr))
	alen := c.treg("neta.len")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32\n", alen))
	c.sb.WriteString(fmt.Sprintf("  store i32 16, i32* %s\n", alen))
	ret := c.treg("neta.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @accept(i32 %s, i8* %s, i32* %s)\n", ret, fdReg, addrp, alen))
	fd := c.treg("neta.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", fd, ret))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", fd, dstSlot))
	return nil
}

// emitBuiltinNetUdpOpen lowers `net.net-udp-open()` -> fd i64: create a UDP
// socket via socket(AF_INET, SOCK_DGRAM=2, 0). Mirrors the legacy backend
// (build/llvm/call_stdlib.go net-udp-open).
func (c *codegen) emitBuiltinNetUdpOpen(inst *Inst) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("gdrnjrtu", "net-udp-open: no result slot")
	}
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	c.decl("declare i32 @socket(i32, i32, i32)")
	sock := c.treg("netu.sock")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @socket(i32 2, i32 2, i32 0)\n", sock))
	fd := c.treg("netu.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", fd, sock))
	if dstLT != "i64" {
		if r := c.coerce("i64", fd, dstLT); r != "" {
			fd = r
		}
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, fd, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetSend lowers `net.net-send(fd, data, n)` -> written i64: a direct
// send(2) on the connected socket. data is a str/[]byte; its data pointer is
// passed with the explicit length n (no NUL termination required). Mirrors the
// legacy backend (build/llvm/call_stdlib.go net-send).
func (c *codegen) emitBuiltinNetSend(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("f091hn1f", "net-send: needs (fd, data, n)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("k72ohub0", "net-send: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	dataPtr := c.dataPtrOf(inst.Args[1])
	if dataPtr == "" {
		return i18n.Errorf("r315uabz", "net-send: cannot take data pointer of arg 1")
	}
	_, nReg := c.loadVal(inst.Args[2])
	c.decl("declare i64 @send(i32, i8*, i64, i32)")
	ret := c.treg("nets")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @send(i32 %s, i8* %s, i64 %s, i32 0)\n", ret, fdReg, dataPtr, nReg))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", ret, dstSlot))
	return nil
}

// emitBuiltinNetSendNb lowers `net.send-nb(fd, data, n)` -> written i64:
// send(2) with MSG_DONTWAIT so the call can never block.
//
// 契约与 net-recv-nb / net-accept-nb 一致：
//
//	>= 0 = 实际写出字节数（可能短写，调用方必须自己推进偏移）
//	  -1 = 硬错误（对端已关 / EPIPE / EBADF）
//	  -2 = 暂时写不出去（EAGAIN），队列留着，等 poll 报 POLLOUT 再来
//
// 为什么要有这个原语，而不是「poll 报可写之后再阻塞 send」：POLLOUT 只保证
// 「至少还能写 1 字节」，不保证能写完一整帧。帧比内核剩余空间大时，阻塞 send
// 会把整个事件循环卡在这一次写里 —— 而此时本进程可能正被对端等着转发它自己
// 的回执，一次卡顿就升级成环内死锁。所以写侧必须非阻塞 + 自己排队。
//
// MSG_DONTWAIT 的平台值：Linux 0x40，Darwin 0x80（Darwin 的 0x40 是
// MSG_WAITALL，写进去就变成「等到全写完」的阻塞调用）。
func (c *codegen) emitBuiltinNetSendNb(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("n5bwsend", "net-send-nb: needs (fd, data, n)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("n5bwslot", "net-send-nb: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	dataPtr := c.dataPtrOf(inst.Args[1])
	if dataPtr == "" {
		return i18n.Errorf("n5bwdata", "net-send-nb: cannot take data pointer of arg 1")
	}
	msgDontWait := "64"
	if targetGOOS() == "darwin" {
		msgDontWait = "128"
	}
	_, nReg := c.loadVal(inst.Args[2])
	c.decl("declare i64 @send(i32, i8*, i64, i32)")
	ret := c.treg("netsnb")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @send(i32 %s, i8* %s, i64 %s, i32 %s)\n", ret, fdReg, dataPtr, nReg, msgDontWait))

	// EAGAIN/EWOULDBLOCK 折成 -2：与 -1（硬错误）分开，否则「队列留着下次再写」
	// 和「对端已经没了」在调用方看来是同一件事。macOS EAGAIN=35，Linux 11。
	efn := c.errnoFnName()
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	ePtr := c.treg("sndnb.ep")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ePtr, efn))
	eagain := "35"
	if targetGOOS() == "linux" {
		eagain = "11"
	}
	isErr := c.treg("sndnb.err")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, -1\n", isErr, ret))
	en := c.treg("sndnb.en")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", en, ePtr))
	isAgain := c.treg("sndnb.again")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, %s\n", isAgain, en, eagain))
	wouldBlock := c.treg("sndnb.wb")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", wouldBlock, isErr, isAgain))
	res := c.treg("sndnb.res")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 -2, i64 %s\n", res, wouldBlock, ret))
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	if cv := c.coerce("i64", res, dstLT); cv != "" {
		res = cv
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, res, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetRecv lowers `net.net-recv(fd, buf, n)` -> read-n i64: a direct
// recv(2) into buf's data buffer. Mirrors the legacy backend (build/llvm/
// call_stdlib.go net-recv). The received byte count is the result; the Nolang
// string length is NOT updated (matching legacy recv on a fixed buffer).
func (c *codegen) emitBuiltinNetRecv(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("nkozcyi4", "net-recv: needs (fd, buf, n)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("g6aool5a", "net-recv: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	bufPtr := c.dataPtrOf(inst.Args[1])
	if bufPtr == "" {
		return i18n.Errorf("ap403a8m", "net-recv: cannot take data pointer of arg 1")
	}
	_, nReg := c.loadVal(inst.Args[2])
	c.decl("declare i64 @recv(i32, i8*, i64, i32)")
	ret := c.treg("netr")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @recv(i32 %s, i8* %s, i64 %s, i32 0)\n", ret, fdReg, bufPtr, nReg))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", ret, dstSlot))
	return nil
}

// emitBuiltinNetSocketPair lowers `net.net-socketpair()` -> (a, b): a direct
// socketpair(2) on AF_UNIX / SOCK_STREAM.
//
// 为什么用 socketpair 而不是两根 pipe：pipe 是单向的，全双工要 4 个 fd、
// 每端两个 poll 项；socketpair 每端一个 fd，日后要传 fd（SCM_RIGHTS）也
// 不必换传输层。
//
// 两个 fd 都带 FD_CLOEXEC：Actor 会 fork+exec 出子进程，父链路的 fd 若漏进
// 孙子进程，一个已经死掉的 Actor 的 socket 就被永久持有、poll 永远可读，
// 整个事件循环空转。macOS 的 socketpair 不接受 Linux 的 SOCK_CLOEXEC 标志
// 位，所以统一走 fcntl；在失败时的 fd（-1）上调用只是 EBADF，无害。
// fcntlSetfdCallLine renders the `fcntl(fd, F_SETFD, FD_CLOEXEC)` call emitted by
// net.socketpair.
//
// It exists as a function instead of an inline fmt.Sprintf so that a unit test
// can assert the variadic spelling directly, without rebuilding a whole module
// through the buildin path (socketpair_cloexec_test.go). Reverting the call site
// to the plain `call i32 @fcntl(...)` form silently writes stack garbage into
// the descriptor's flags, so this is worth pinning down.
func fcntlSetfdCallLine(fd string) string {
	typ := variadicCallType("fcntl", "i32", []string{"i32", "i32", "i32"})
	if typ == "" {
		typ = "i32"
	}
	return fmt.Sprintf("  call %s @fcntl(i32 %s, i32 2, i32 1)\n", typ, fd)
}

// emitBuiltinNetSocketPair emits `net.socketpair` (sockType 1 = SOCK_STREAM) and
// `net.socketpair-dgram` (sockType 2 = SOCK_DGRAM). Everything else is identical,
// including the FD_CLOEXEC flag — a socket the callee did not hand to a child must
// not leak into one, and `pr` inheriting a descriptor is an explicit act, not a
// side effect of fork(2).
func (c *codegen) emitBuiltinNetSocketPair(inst *Inst, sockType int) error {
	if len(inst.Results) < 2 {
		return c.failAbort(inst, codegenTraceID, "net-socketpair: needs two result slots")
	}
	sv := c.treg("sp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [2 x i32]\n", sv))
	sv0 := c.treg("sp0")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [2 x i32], [2 x i32]* %s, i64 0, i64 0\n", sv0, sv))
	c.decl("declare i32 @socketpair(i32, i32, i32, i32*)")
	c.decl("declare i32 @fcntl(i32, i32, i32)")
	// AF_UNIX=1, protocol=0 —— 这三个常量 darwin 与 linux 相同；SOCK_STREAM=1，
	// SOCK_DGRAM=2 亦然（区别只在 Linux 的 SOCK_CLOEXEC 位不在这里拼，由下面
	// 的 fcntl 统一设）。
	ret := c.treg("spr")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @socketpair(i32 1, i32 %d, i32 0, i32* %s)\n", ret, sockType, sv0))
	ok := c.treg("spok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", ok, ret))
	a := c.treg("spa")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", a, sv0))
	sv1 := c.treg("sp1")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [2 x i32], [2 x i32]* %s, i64 0, i64 1\n", sv1, sv))
	b := c.treg("spb")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", b, sv1))
	// 失败时两端都给 -1：调用方只需检查 a >= 0，不用记第二条规则。
	a2 := c.treg("spa2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i32 %s, i32 -1\n", a2, ok, a))
	b2 := c.treg("spb2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i32 %s, i32 -1\n", b2, ok, b))
	// F_SETFD=2, FD_CLOEXEC=1（darwin 与 linux 相同）。
	//
	// fcntl 是变参函数（int fcntl(int, int, ...)），c.decl 已把声明重写成
	// `declare i32 @fcntl(i32, i32, ...)`，所以调用点也必须拼出 `(i32, i32, ...)`：
	// 否则 LLVM 按定长调用生成代码，第三个参数走 x2 寄存器，而 libc 的 va_arg
	// 在 Apple ARM64 上从栈读（见 net-accept-nb 那段注释）—— 落到 F_SETFD 里的
	// 是栈垃圾。
	//
	// 这个 bug 的后果比「标志没设上」严重得多：实测第一次调用垃圾恰好为 0
	// （CLOEXEC 未设，行为正常），第二次为 3（含非法位 bit1），而 macOS 内核对
	// 带非法 flags 的 fd 在 fork 时**不复制给子进程** —— 子进程出生即缺这两个
	// fd，child-boot 的 dup2 全 EBADF，父进程只看到 EPIPE。症状看起来像 Actor
	// 的 fd 交接坏了，实际是这里一次性写坏了 fd 的 flags。
	for _, fd := range []string{a2, b2} {
		c.sb.WriteString(fcntlSetfdCallLine(fd))
	}
	for i, v := range []string{a2, b2} {
		w := c.treg("spw")
		c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", w, v))
		if err := c.storeResult(inst, i, w, "i64"); err != nil {
			return err
		}
	}
	return nil
}

// emitBuiltinNetPoll lowers `net.poll(fds, events, timeout-ms)` -> (idx, revents):
// a poll(2) over the fds in `fds`, waiting at most timeout-ms for any of the
// per-fd events in `events`.
//
// 语义：
//
//	idx     = 第一个就绪项在 fds 里的下标；-1 = 超时；-2 = poll 出错 / 两数组不等长
//	revents = 该项的 revents 位（POLLIN=1 / POLLOUT=4 / POLLERR=8 / POLLHUP=16 / POLLNVAL=32）
//
// 为什么返回「下标」而不是 fd：调用方（Actor 事件循环）几乎总要把就绪项映射
// 回自己的表（父链路 / 子 Actor 表），返回下标省掉一次线性查找；返回 fd 的话
// 同一个 fd 在表里出现两次就分不清是哪一项。
//
// 为什么 events 是**逐 fd** 的数组，而不是一个全局掩码：Actor 事件循环要对
// 所有链路等 POLLIN，但只对「出站队列非空」的那几条等 POLLOUT。若用一个全局
// 掩码，就得给空闲链路也挂 POLLOUT，而可写几乎恒为真 —— poll 立即返回、循环
// 空转，CPU 打满。逐 fd 掩码是唯一能表达「这条链路我只关心可读」的形状。
//
// events 与 fds 必须等长；不等长按错误返回（-2），绝不按较短的那个读——
// 那是一次越界读，而越界的来源是调用方 bug，不是对端输入。
//
// nfds_t 在两个平台上宽度不同（darwin: unsigned int，linux: unsigned long），
// 必须按目标平台选，否则 x86-64 上高位垃圾会让 poll 读越界。
func (c *codegen) emitBuiltinNetPoll(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "net-poll: unsupported on windows")
	}
	if len(inst.Results) < 2 {
		return c.failAbort(inst, codegenTraceID, "net-poll: needs two result slots")
	}
	fdsV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	evV, err := c.argIndex(inst, 1)
	if err != nil {
		return err
	}
	timeoutReg, err := c.marshalScalar(inst, 2, "i32")
	if err != nil {
		return err
	}
	lt, _ := c.ptype(fdsV)
	if lt != "%vec" {
		return c.failAbort(inst, codegenTraceID, "net-poll: fds must be []i64, got %s", lt)
	}
	slot := c.valSlot[fdsV]
	if slot == "" {
		return c.failAbort(inst, codegenTraceID, "net-poll: fds has no slot")
	}
	evLT, _ := c.ptype(evV)
	if evLT != "%vec" {
		return c.failAbort(inst, codegenTraceID, "net-poll: events must be []i64, got %s", evLT)
	}
	evSlot := c.valSlot[evV]
	if evSlot == "" {
		return c.failAbort(inst, codegenTraceID, "net-poll: events has no slot")
	}

	// n = len(fds); data = (i64*) fds.data
	lg := c.treg("poll.lg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lg, slot))
	l32 := c.treg("poll.l32")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", l32, lg))
	n := c.treg("poll.n")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", n, l32))
	dptr := c.vecLoadData(slot)

	// en = len(events); edata = (i64*) events.data
	elg := c.treg("poll.elg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", elg, evSlot))
	el32 := c.treg("poll.el32")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", el32, elg))
	en := c.treg("poll.en")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", en, el32))
	edptr := c.vecLoadData(evSlot)

	// 结果槽先建：等长检查的早退与正常汇合走同一个出口。MIR 无 phi，跨块的
	// 值一律落 alloca，所以两个结果在这里就分配好，初值就是「错误」。
	idxp := c.treg("poll.idxp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", idxp))
	c.sb.WriteString(fmt.Sprintf("  store i64 -2, i64* %s\n", idxp))
	revp := c.treg("poll.revp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", revp))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", revp))

	endL := c.label("poll.end")
	fillCond := c.label("poll.fill.cond")

	// pfd = alloca %pollfd, n —— 动态 alloca：n 是运行期值，且整函数只此一次，
	// 不会在循环里累积栈帧。
	//
	// 必须在等长分支**之前**分配：alloca 若落在分支之后，它所在的块就成了
	// 不可达块，fillCond / 扫描块里的每次使用都会报 "Instruction does not
	// dominate all uses"（llc 直接失败）。
	pfd := c.treg("poll.pfd")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca %%pollfd, i64 %s\n", pfd, n))
	ip := c.treg("poll.ip")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", ip))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", ip))

	sameLen := c.treg("poll.samelen")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, %s\n", sameLen, n, en))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", sameLen, fillCond, endL))

	// 填充循环：pfd[i] = { fds[i], events[i], 0 }
	fillBody := c.label("poll.fill.body")
	fillDone := c.label("poll.fill.done")
	c.sb.WriteString(fillCond + ":\n")
	iv := c.treg("poll.iv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", iv, ip))
	ic := c.treg("poll.ic")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", ic, iv, n))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", ic, fillBody, fillDone))
	c.sb.WriteString(fillBody + ":\n")
	ep := c.treg("poll.ep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr %%pollfd, %%pollfd* %s, i64 %s\n", ep, pfd, iv))
	fdsp := c.treg("poll.fdsp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i64, i64* %s, i64 %s\n", fdsp, dptr, iv))
	fdv := c.treg("poll.fdv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", fdv, fdsp))
	fd32 := c.treg("poll.fd32")
	c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i32\n", fd32, fdv))
	epfd := c.treg("poll.epfd")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%pollfd, %%pollfd* %s, i32 0, i32 0\n", epfd, ep))
	c.sb.WriteString(fmt.Sprintf("  store i32 %s, i32* %s\n", fd32, epfd))
	epev := c.treg("poll.epev")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%pollfd, %%pollfd* %s, i32 0, i32 1\n", epev, ep))
	evsp := c.treg("poll.evsp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i64, i64* %s, i64 %s\n", evsp, edptr, iv))
	evv := c.treg("poll.evv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", evv, evsp))
	ev16 := c.treg("poll.ev16")
	c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i16\n", ev16, evv))
	c.sb.WriteString(fmt.Sprintf("  store i16 %s, i16* %s\n", ev16, epev))
	eprev := c.treg("poll.eprev")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%pollfd, %%pollfd* %s, i32 0, i32 2\n", eprev, ep))
	c.sb.WriteString(fmt.Sprintf("  store i16 0, i16* %s\n", eprev))
	inext := c.treg("poll.inext")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", inext, iv))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", inext, ip))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", fillCond))
	c.sb.WriteString(fillDone + ":\n")

	// nfds_t 宽度按目标平台选。
	nfdsTy := "i64"
	if targetGOOS() == "darwin" {
		nfdsTy = "i32"
	}
	c.decl(fmt.Sprintf("declare i32 @poll(%%pollfd*, %s, i32)", nfdsTy))
	nArg := n
	if nfdsTy == "i32" {
		n32 := c.treg("poll.n32")
		c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i32\n", n32, n))
		nArg = n32
	}
	ret := c.treg("poll.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @poll(%%pollfd* %s, %s %s, i32 %s)\n", ret, pfd, nfdsTy, nArg, timeoutReg))

	// 三条出口（错误 / 超时 / 就绪）在 endL 合流，读一次 idxp/revp 即可。
	negL := c.label("poll.neg")
	zeroL := c.label("poll.zero")
	timeoutL := c.label("poll.timeout")
	scanL := c.label("poll.scan")

	negC := c.treg("poll.negc")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i32 %s, 0\n", negC, ret))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", negC, negL, zeroL))
	c.sb.WriteString(negL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", endL))
	c.sb.WriteString(zeroL + ":\n")
	zeroC := c.treg("poll.zeroc")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", zeroC, ret))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", zeroC, timeoutL, scanL))
	c.sb.WriteString(timeoutL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  store i64 -1, i64* %s\n", idxp))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", endL))

	// 扫描：找第一个 revents != 0 的项
	c.sb.WriteString(scanL + ":\n")
	jp := c.treg("poll.jp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", jp))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", jp))
	scanCond := c.label("poll.scan.cond")
	scanBody := c.label("poll.scan.body")
	scanNext := c.label("poll.scan.next")
	foundL := c.label("poll.found")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", scanCond))
	c.sb.WriteString(scanCond + ":\n")
	jv := c.treg("poll.jv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", jv, jp))
	jc := c.treg("poll.jc")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", jc, jv, n))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", jc, scanBody, endL))
	c.sb.WriteString(scanBody + ":\n")
	jep := c.treg("poll.jep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr %%pollfd, %%pollfd* %s, i64 %s\n", jep, pfd, jv))
	jrevp := c.treg("poll.jrevp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%pollfd, %%pollfd* %s, i32 0, i32 2\n", jrevp, jep))
	jrev := c.treg("poll.jrev")
	c.sb.WriteString(fmt.Sprintf("  %s = load i16, i16* %s\n", jrev, jrevp))
	jnz := c.treg("poll.jnz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i16 %s, 0\n", jnz, jrev))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", jnz, foundL, scanNext))
	c.sb.WriteString(scanNext + ":\n")
	jn := c.treg("poll.jn")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", jn, jv))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", jn, jp))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", scanCond))
	c.sb.WriteString(foundL + ":\n")
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", jv, idxp))
	jrev64 := c.treg("poll.jrev64")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i16 %s to i64\n", jrev64, jrev))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", jrev64, revp))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", endL))

	c.sb.WriteString(endL + ":\n")
	idxV := c.treg("poll.idx")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", idxV, idxp))
	revV := c.treg("poll.rev")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", revV, revp))
	if err := c.storeResult(inst, 0, idxV, "i64"); err != nil {
		return err
	}
	return c.storeResult(inst, 1, revV, "i64")
}

// emitBuiltinNetAcceptNb lowers `net.net-accept-nb(fd)` -> fd i64: a
// non-blocking accept. Legacy routes this through the runtime helper
// @nolang_net_accept_nb (build/llvm/decl.go); MIR emits the equivalent inline:
// accept(2) with the listen socket switched to O_NONBLOCK beforehand, so a
// pending-connection-free poll returns -2 (EWOULDBLOCK) instead of blocking the
// cooperative scheduler. Returns >=0 client fd, -2 = would block, -1 = error.
func (c *codegen) emitBuiltinNetAcceptNb(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("4g7bz9oy", "net-accept-nb: needs (listen-fd)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("081adx9q", "net-accept-nb: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	c.decl("declare i32 @fcntl(i32, i32, i32)")
	c.decl("declare i32 @accept(i32, i8*, i32*)")
	// errno is read through the platform pointer (mirrors emitBuiltinGetErrno);
	// @.mir.errno is not a defined symbol in this runtime.
	efn := c.errnoFnName()
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	ePtr0 := c.treg("netanb.ep")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ePtr0, efn))
	// fcntl(fd, F_SETFL=4, O_NONBLOCK) — macOS 0x0004, Linux 0x800
	nb := "4"
	if targetGOOS() == "linux" {
		nb = "2048"
	}
	// fcntl is VARIADIC (int fcntl(int, int, ...)). c.decl() rewrites the
	// declaration to `declare i32 @fcntl(i32, i32, ...)`, so the CALL SITE must
	// spell the variadic type out too — otherwise LLVM's textual parser builds a
	// non-variadic call and llc passes the third argument in a register while
	// libc's va_arg reads it from the stack (AAPCS64/Apple ARM64 passes variadic
	// arguments on the stack). The O_NONBLOCK flag then arrives as garbage and
	// F_SETFL clobbers the descriptor's flags instead of just adding O_NONBLOCK.
	c.sb.WriteString(fmt.Sprintf("  call i32 (i32, i32, ...) @fcntl(i32 %s, i32 4, i32 %s)\n", fdReg, nb))
	addr := c.treg("netanb.addr")
	addrp := c.treg("netanb.addrp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [16 x i8]\n", addr))
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", addrp, addr))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.p0i8.i64(i8* %s, i8 0, i64 16, i1 false)\n", addrp))
	alen := c.treg("netanb.alen")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32\n", alen))
	c.sb.WriteString(fmt.Sprintf("  store i32 16, i32* %s\n", alen))
	ret := c.treg("netanb.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @accept(i32 %s, i8* %s, i32* %s)\n", ret, fdReg, addrp, alen))
	// -1 with EAGAIN/EWOULDBLOCK -> -2 (would block). macOS EAGAIN=35,
	// Linux EAGAIN=11.
	eagain := "35"
	if targetGOOS() == "linux" {
		eagain = "11"
	}
	isErr := c.treg("netanb.iserr")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, -1\n", isErr, ret))
	en := c.treg("netanb.en")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", en, ePtr0))
	isAgain := c.treg("netanb.again")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, %s\n", isAgain, en, eagain))
	wouldBlock := c.treg("netanb.wb")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", wouldBlock, isErr, isAgain))
	fd := c.treg("netanb.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", fd, ret))
	r := c.treg("netanb.res")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 -2, i64 %s\n", r, wouldBlock, fd))
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	if cv := c.coerce("i64", r, dstLT); cv != "" {
		r = cv
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, r, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetRecvNb lowers `net.net-recv-nb(fd, buf, n)` -> read-n i64:
// recv(2) with MSG_DONTWAIT so the call never blocks. The flag value is
// platform-specific: Linux MSG_DONTWAIT = 0x40, Darwin MSG_DONTWAIT = 0x80.
// (Darwin's 0x40 is MSG_WAITALL, so passing 64 there makes recv block until
// the whole buffer is filled — which silently turns this builtin into a
// blocking receive and hangs non-blocking pollers.)
func (c *codegen) emitBuiltinNetRecvNb(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("xsstot9b", "net-recv-nb: needs (fd, buf, n)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("tt8f2dmd", "net-recv-nb: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	bufPtr := c.dataPtrOf(inst.Args[1])
	if bufPtr == "" {
		return i18n.Errorf("0z120eni", "net-recv-nb: cannot take data pointer of arg 1")
	}
	msgDontWait := "64"
	if targetGOOS() == "darwin" {
		msgDontWait = "128"
	}
	_, nReg := c.loadVal(inst.Args[2])
	c.decl("declare i64 @recv(i32, i8*, i64, i32)")
	ret := c.treg("netrnb")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @recv(i32 %s, i8* %s, i64 %s, i32 %s)\n", ret, fdReg, bufPtr, nReg, msgDontWait))
	// Under MSG_DONTWAIT a temporarily-empty socket returns -1 with
	// errno=EAGAIN/EWOULDBLOCK.  Net-recv-nb's contract promises -2 for
	// "would block" and -1 only for a hard error, so fold the transient
	// EAGAIN into -2 here.  macOS EAGAIN=35, Linux EAGAIN=11.  errno is
	// read through the platform pointer (mirrors emitBuiltinGetErrno).
	efn := c.errnoFnName()
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	ePtr := c.treg("recbnb.ep")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ePtr, efn))
	eagain := "35"
	if targetGOOS() == "linux" {
		eagain = "11"
	}
	isErr := c.treg("recbnb.err")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, -1\n", isErr, ret))
	en := c.treg("recbnb.en")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", en, ePtr))
	isAgain := c.treg("recbnb.again")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, %s\n", isAgain, en, eagain))
	wouldBlock := c.treg("recbnb.wb")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", wouldBlock, isErr, isAgain))
	res := c.treg("recbnb.res")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 -2, i64 %s\n", res, wouldBlock, ret))
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	if cv := c.coerce("i64", res, dstLT); cv != "" {
		res = cv
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, res, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetUdpSendTo lowers `net.net-udp-sendto(fd, data, n, host, port)`
// -> written i64: sendto(2) to a sockaddr_in built exactly like
// emitBuiltinNetDial's. Returns -1 when the host is not an IP literal.
func (c *codegen) emitBuiltinNetUdpSendTo(inst *Inst) error {
	if len(inst.Args) < 5 {
		return i18n.Errorf("yjq43ui5", "net-udp-sendto: needs (fd, data, n, host, port)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("pzdpmlto", "net-udp-sendto: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	dataPtr := c.dataPtrOf(inst.Args[1])
	if dataPtr == "" {
		return i18n.Errorf("7h2kezo7", "net-udp-sendto: cannot take data pointer of arg 1")
	}
	_, nReg := c.loadVal(inst.Args[2])
	hostPtr := c.cstrOf(inst.Args[3])
	if hostPtr == "" {
		return i18n.Errorf("gir1e4fn", "net-udp-sendto: cannot marshal host as C string")
	}
	_, portReg := c.loadVal(inst.Args[4])

	// Build sockaddr_in exactly like emitBuiltinNetDial: 16 zeroed bytes with
	// (darwin) sin_len@0, sin_family@0|1 = AF_INET, sin_port@2 = htons(port)
	// and sin_addr@4 filled by inet_pton.
	darwin := targetGOOS() == "darwin"
	familyOff := int64(0)
	if darwin {
		familyOff = 1
	}
	addr := c.treg("netus.addr")
	addrp := c.treg("netus.addrp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [16 x i8]\n", addr))
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", addrp, addr))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.p0i8.i64(i8* %s, i8 0, i64 16, i1 false)\n", addrp))
	if darwin {
		lenGEP := c.treg("netus.leng")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", lenGEP, addr))
		c.sb.WriteString(fmt.Sprintf("  store i8 16, i8* %s\n", lenGEP))
	}
	famGEP := c.treg("netus.famg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 %d\n", famGEP, addr, familyOff))
	c.sb.WriteString(fmt.Sprintf("  store i8 2, i8* %s\n", famGEP))
	plo := c.treg("netus.plo")
	c.sb.WriteString(fmt.Sprintf("  %s = and i64 %s, 255\n", plo, portReg))
	plo8 := c.treg("netus.plo8")
	c.sb.WriteString(fmt.Sprintf("  %s = shl i64 %s, 8\n", plo8, plo))
	phi := c.treg("netus.phi")
	c.sb.WriteString(fmt.Sprintf("  %s = lshr i64 %s, 8\n", phi, portReg))
	phi8 := c.treg("netus.phi8")
	c.sb.WriteString(fmt.Sprintf("  %s = and i64 %s, 255\n", phi8, phi))
	pnet := c.treg("netus.pnet")
	c.sb.WriteString(fmt.Sprintf("  %s = or i64 %s, %s\n", pnet, plo8, phi8))
	pnet16 := c.treg("netus.pnet16")
	c.sb.WriteString(fmt.Sprintf("  %s = trunc i64 %s to i16\n", pnet16, pnet))
	portGEP := c.treg("netus.portg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 2\n", portGEP, addr))
	c.sb.WriteString(fmt.Sprintf("  store i16 %s, i16* %s\n", pnet16, portGEP))
	addrGEP := c.treg("netus.addrg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 4\n", addrGEP, addr))
	c.decl("declare i32 @inet_pton(i32, i8*, i8*)")
	pton := c.treg("netus.pton")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @inet_pton(i32 2, i8* %s, i8* %s)\n", pton, hostPtr, addrGEP))

	c.decl("declare i64 @sendto(i32, i8*, i64, i32, i8*, i32)")
	ret := c.treg("netus")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @sendto(i32 %s, i8* %s, i64 %s, i32 0, i8* %s, i32 16)\n",
		ret, fdReg, dataPtr, nReg, addrp))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", hostPtr))
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	if cv := c.coerce("i64", ret, dstLT); cv != "" {
		ret = cv
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, ret, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetUdpRecvFrom lowers `net.net-udp-recvfrom(fd, buf, n)` ->
// read-n i64: recvfrom(2) with a scratch sockaddr the caller ignores.
func (c *codegen) emitBuiltinNetUdpRecvFrom(inst *Inst) error {
	if len(inst.Args) < 3 {
		return i18n.Errorf("pgh2eoft", "net-udp-recvfrom: needs (fd, buf, n)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("bvxzv6u0", "net-udp-recvfrom: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	bufPtr := c.dataPtrOf(inst.Args[1])
	if bufPtr == "" {
		return i18n.Errorf("viuznngf", "net-udp-recvfrom: cannot take data pointer of arg 1")
	}
	_, nReg := c.loadVal(inst.Args[2])
	c.decl("declare i64 @recvfrom(i32, i8*, i64, i32, i8*, i32*)")
	addr := c.treg("netur.addr")
	addrp := c.treg("netur.addrp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [16 x i8]\n", addr))
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", addrp, addr))
	alen := c.treg("netur.alen")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32\n", alen))
	c.sb.WriteString(fmt.Sprintf("  store i32 16, i32* %s\n", alen))
	ret := c.treg("netur")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @recvfrom(i32 %s, i8* %s, i64 %s, i32 0, i8* %s, i32* %s)\n",
		ret, fdReg, bufPtr, nReg, addrp, alen))
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	if cv := c.coerce("i64", ret, dstLT); cv != "" {
		ret = cv
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, ret, dstLT, dstSlot))
	return nil
}

// emitBuiltinNetSetRecvTimeout lowers `net.net-set-recv-timeout(fd, ms)` ->
// ok i64: sets SO_RCVTIMEO via setsockopt(2), mirroring the legacy inliner
// (build/llvm/call_stdlib.go net-set-recv-timeout). Returns the raw
// setsockopt result sign-extended to i64 (0 = success, -1 = error).
//
// struct timeval is 16 bytes on 64-bit; the platform differs only in the
// SOL_SOCKET / SO_RCVTIMEO constants:
//
//	darwin: SOL_SOCKET=0xFFFF (65535), SO_RCVTIMEO=0x1006 (4102)
//	linux : SOL_SOCKET=1,              SO_RCVTIMEO=20
func (c *codegen) emitBuiltinNetSetRecvTimeout(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("wk2mop5d", "net-set-recv-timeout: needs (fd, timeout-ms)")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("fh3ukes8", "net-set-recv-timeout: no result slot")
	}
	fdReg, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	_, msReg := c.loadVal(inst.Args[1])

	c.decl("declare i32 @setsockopt(i32, i32, i32, i8*, i32)")
	tv := c.treg("netto.tv")
	tvp := c.treg("netto.tvptr")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [16 x i8]\n", tv))
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [16 x i8], [16 x i8]* %s, i64 0, i64 0\n", tvp, tv))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.p0i8.i64(i8* %s, i8 0, i64 16, i1 false)\n", tvp))

	sec := c.treg("netto.sec")
	c.sb.WriteString(fmt.Sprintf("  %s = sdiv i64 %s, 1000\n", sec, msReg))
	rem := c.treg("netto.rem")
	c.sb.WriteString(fmt.Sprintf("  %s = srem i64 %s, 1000\n", rem, msReg))
	usec := c.treg("netto.usec")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 1000\n", usec, rem))

	secg := c.treg("netto.secg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 0\n", secg, tvp))
	secc := c.treg("netto.secc")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i64*\n", secc, secg))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", sec, secc))

	usg := c.treg("netto.usg")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 8\n", usg, tvp))
	usc := c.treg("netto.usc")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i64*\n", usc, usg))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", usec, usc))

	solSocket := "65535"
	soRcvtimeo := "4102"
	if targetGOOS() == "linux" {
		solSocket = "1"
		soRcvtimeo = "20"
	}
	ret := c.treg("netto.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @setsockopt(i32 %s, i32 %s, i32 %s, i8* %s, i32 16)\n",
		ret, fdReg, solSocket, soRcvtimeo, tvp))
	ext := c.treg("netto.ext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext, ret))
	dstLT, _ := c.ptype(inst.Dst)
	if dstLT == "" {
		dstLT = "i64"
	}
	if r := c.coerce("i64", ext, dstLT); r != "" {
		ext = r
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, ext, dstLT, dstSlot))
	return nil
}

// emitBuiltinReadFile lowers `fs.read-file(path)` -> []byte: open the file,
// measure it with lseek, malloc a buffer, read it in one shot and close the fd.
// The result is a %vec {len, cap, data} whose data field is the malloc'd buffer
// (kept as an integer, like every other MIR slice), so the caller's drop /
// vec_free releases it. Any failure (open, lseek, read) yields an EMPTY slice
// rather than a negative length — a negative len would be read back as a huge
// unsigned count and cause buffer overreads. This mirrors the legacy
// call_stdlib.go read-file inliner, which also clamps to 0 on failure.
func (c *codegen) emitBuiltinReadFile(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("fxhkwtho", "read-file: needs path")
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("tdouxx03", "read-file: no result slot")
	}
	if dstLT != "%vec" && dstLT != "%str-long" {
		return i18n.Errorf("e1i8566c", "read-file: result type %s is not a slice or string", dstLT)
	}
	pathV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	pathPtr := c.cstrOf(pathV)
	if pathPtr == "" {
		return i18n.Errorf("1b3u924y", "read-file: cannot marshal path as C string")
	}

	// NOTE: `open` is variadic (`int open(const char*, int, ...)`) and c.decl()
	// normalises every declaration of it to `@open(i8*, i32, ...)`, so spelling
	// the variadic type at the call site is NOT a redefinition — it is required
	// to get the AAPCS64 varargs ABI right (see the note in emitClibCall). The
	// third argument is the creation mode, unused with O_RDONLY, but it still
	// has to be passed the way the callee reads it.
	c.decl("declare i32 @open(i8*, i32, i32)")
	c.decl("declare i64 @lseek(i32, i64, i32)")
	c.decl("declare i64 @read(i32, i8*, i64)")
	c.decl("declare i32 @close(i32)")

	fd := c.treg("rf.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 (i8*, i32, ...) @open(i8* %s, i32 0, i32 0)\n", fd, pathPtr))
	openOk := c.treg("rf.fdok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", openOk, fd))
	end := c.treg("rf.end")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @lseek(i32 %s, i64 0, i32 2)\n", end, fd))
	c.sb.WriteString(fmt.Sprintf("  call i64 @lseek(i32 %s, i64 0, i32 0)\n", fd))
	szOk := c.treg("rf.szok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, 0\n", szOk, end))
	sz := c.treg("rf.sz")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", sz, szOk, end))
	buf := c.treg("rf.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, sz))
	nr := c.treg("rf.n")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @read(i32 %s, i8* %s, i64 %s)\n", nr, fd, buf, sz))
	c.sb.WriteString(fmt.Sprintf("  call i32 @close(i32 %s)\n", fd))
	readOk := c.treg("rf.nok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, 0\n", readOk, nr))
	allOk := c.treg("rf.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", allOk, openOk, readOk))
	ln := c.treg("rf.len")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", ln, allOk, nr))

	if dstLT == "%vec" {
		// Legacy API: fs.read-file returns a []byte (a %vec
		// { u32 len, u32 cap, i64 data-as-i64 }).
		lenGEP := c.treg("rf.lgep")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lenGEP, dstSlot))
		c.vecHeaderStoreI64(lenGEP, ln)
		capGEP := c.treg("rf.cgep")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 1\n", capGEP, dstSlot))
		c.vecHeaderStoreI64(capGEP, ln)
		c.vecStoreData(dstSlot, buf)
		return nil
	}
	// New API: fs.read-file returns a str. Reinterpret the malloc'd buffer as a
	// %str-long { u32 len, u32 cap, i8* data } (the data field is a real pointer,
	// not a ptrtoint'd i64 like %vec). The buffer is heap-owned via @malloc and
	// must NOT be freed here; it becomes the string's owned storage.
	strLenGEP := c.treg("rf.sl")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 0\n", strLenGEP, dstSlot))
	c.strHeaderStoreI64(strLenGEP, ln)
	strCapGEP := c.treg("rf.sc")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 1\n", strCapGEP, dstSlot))
	c.strHeaderStoreI64(strCapGEP, ln)
	strDataGEP := c.treg("rf.sd")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", strDataGEP, dstSlot))
	c.sb.WriteString(fmt.Sprintf("  store i8* %s, i8** %s\n", buf, strDataGEP))
	return nil
}

// emitBuiltinWriteFile lowers `write-file(path, data)` -> ok bool.
// Mirrors the legacy call_stdlib.go write-file inliner: open with
// O_WRONLY|O_CREAT|O_TRUNC, write(fd, data, len), close(fd), ok = (written == len).
func (c *codegen) emitBuiltinWriteFile(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("8haww14h", "write-file: needs path and data")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("oxgtqeo0", "write-file: no result slot")
	}
	pathV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	pathPtr := c.cstrOf(pathV)
	if pathPtr == "" {
		return i18n.Errorf("66ybjsus", "write-file: cannot marshal path as C string")
	}

	// Extract len and data pointer from the data argument. Historically this
	// assumed the argument is always a %vec and relied on %vec/%str-long being
	// layout-identical 24-byte triples. With the 16-byte %str-long
	// { u32 len, u32 cap, i8* data } that pun is invalid: a %vec GEP reads
	// field 0 as i64 (len+cap packed) and field 2 at byte offset 16 (past the
	// descriptor). Branch on the real argument type instead.
	dataSlot := c.valSlot[inst.Args[1]]
	dlt, _ := c.ptype(inst.Args[1])
	if dataSlot == "" {
		return i18n.Errorf("gx02j37c", "write-file: data arg has no slot (func %s, arg type %s)", c.curFuncNameForFail(), dlt)
	}
	var wfLen, dataPtrCast string
	if dlt == "%str-long" {
		lenGEP := c.treg("wf.slg")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 0\n", lenGEP, dataSlot))
		wfLen = c.strHeaderLoadI64(lenGEP)
		dataGEP := c.treg("wf.sdg")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 2\n", dataGEP, dataSlot))
		dataPtrCast = c.treg("wf.sdp")
		c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** %s\n", dataPtrCast, dataGEP))
	} else {
		lenGEP := c.treg("wf.lgep")
		c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lenGEP, dataSlot))
		wfLen = c.vecHeaderLoadI64(lenGEP)
		dataPtrCast = c.vecLoadData(dataSlot)
	}

	c.decl("declare i32 @open(i8*, i32, i32)")
	c.decl(writeDecl())
	c.decl("declare i32 @close(i32)")

	// open(path, O_WRONLY|O_CREAT|O_TRUNC, 0644=420)
	// macOS: 1 | 512 | 1024 = 1537; Linux: 1 | 64 | 512 = 577
	openFlags := 1537
	if targetGOOS() == "linux" {
		openFlags = 577
	}
	fd := c.treg("wf.fd")
	// VARIADIC call type is mandatory here — see the note in emitClibCall.
	// Without it the creation mode is passed in x2 while libc's va_arg reads it
	// from the stack, so every file write-file created ended up with garbage
	// permissions (observed: 0000), which made the follow-up fs.open-read fail
	// with EACCES and regressed tests/mem-safety/bug15-read-dowhile-copyfile.no
	// from 5/5 PASS to 3/5.
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 (i8*, i32, ...) @open(i8* %s, i32 %d, i32 420)\n", fd, pathPtr, openFlags))
	openOk := c.treg("wf.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", openOk, fd))

	// write(fd, data, len)
	wr := c.treg("wf.wr")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @nolang_write(i32 %s, i8* %s, i64 %s)\n", wr, fd, dataPtrCast, wfLen))
	// If open failed, use -1 for write result
	wrSel := c.treg("wf.wrs")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 -1\n", wrSel, openOk, wr))

	// close(fd)
	c.sb.WriteString(fmt.Sprintf("  call i32 @close(i32 %s)\n", fd))

	// ok = (written == len)
	cmp := c.treg("wf.cmp")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i64 %s, %s\n", cmp, wrSel, wfLen))
	c.sb.WriteString(fmt.Sprintf("  store i1 %s, i1* %s\n", cmp, dstSlot))
	return nil
}

// emitBuiltinReadDir lowers `read-dir(dirp)` -> (name str, ok bool).
// Mirrors the legacy call_stdlib.go read-dir inliner: readdir(dirp) returns
// a dirent* (NULL = no more entries); d_name is at offset 21 on macOS.
// The name is strlen'd, malloc'd, and memcpy'd into an owned %str-long.
func (c *codegen) emitBuiltinReadDir(inst *Inst) error {
	if len(inst.Args) < 1 {
		return i18n.Errorf("lrj1csgo", "read-dir: needs dirp")
	}
	// result 0 = name (?str): nil when readdir returns NULL. ok (entry != NULL)
	// becomes the option tag; the entry name is the inline %str-long payload.
	_ = c.valSlot[inst.Results[0]]

	dirpV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	dirpT, dirpVal := c.loadVal(dirpV)
	_ = dirpT

	c.decl("declare i8* @readdir(i8*)")
	// strlen is already declared globally by codegen.go

	// inttoptr i64 to i8* (DIR*)
	dirpPtr := c.treg("rd.dp")
	c.sb.WriteString(fmt.Sprintf("  %s = inttoptr i64 %s to i8*\n", dirpPtr, dirpVal))

	// readdir(dirp)
	entry := c.treg("rd.ent")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @readdir(i8* %s)\n", entry, dirpPtr))

	// ok = (entry != NULL)
	okReg := c.treg("rd.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i8* %s, null\n", okReg, entry))

	// d_name at offset 21 on macOS (d_ino(8) + d_seekoff(8) + d_reclen(2)
	// + d_namlen(2) + d_type(1) = 21). Linux: d_ino(8) + d_off(8) +
	// d_reclen(2) + d_type(1) = 19.
	dnameOff := int64(21)
	if targetGOOS() == "linux" {
		dnameOff = 19
	}
	nameGep := c.treg("rd.ng")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %d\n", nameGep, entry, dnameOff))

	// Select: if not NULL, use d_name pointer; otherwise use empty string global
	c.global(`@.str.empty = private unnamed_addr constant [1 x i8] c"\00"`)
	emptyPtr := c.treg("rd.ep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [1 x i8], [1 x i8]* @.str.empty, i64 0, i64 0\n", emptyPtr))
	safeName := c.treg("rd.sn")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8* %s, i8* %s\n", safeName, okReg, nameGep, emptyPtr))

	// strlen on the safe pointer
	lenReg := c.treg("rd.len")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @strlen(i8* %s)\n", lenReg, safeName))

	// malloc(len + 1) and memcpy (readdir returns static memory)
	bufSize := c.treg("rd.bs")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", bufSize, lenReg))
	nameBuf := c.treg("rd.nb")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", nameBuf, bufSize))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 %s, i1 false)\n", nameBuf, safeName, bufSize))

	// Fold (name, ok) into a ?str option: tag 0 when the entry exists, tag 1
	// (nil) otherwise, payload = the owned %str-long built from the copied name.
	sr := c.buildStrLongReg(lenReg, lenReg, nameBuf)
	return c.storeOptionFromPairStr(inst, sr, okReg)
}

// emitBuiltinStrTruncate lowers `str.truncate(n)` — set len = max(0, min(len, n))
// in-place on the receiver's %str-long {len, cap, data}. cap and data pointer
// are unchanged. Mirrors the legacy genForwardFunc "str-truncate" case.
func (c *codegen) emitBuiltinStrTruncate(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("h4vlfsi9", "str-truncate: needs receiver and n")
	}
	recvSlot, _ := c.resolveReceiverSlot(inst.Args[0], inst)
	if recvSlot == "" {
		return i18n.Errorf("cpefnxwk", "str-truncate: receiver has no slot")
	}
	nT, nV := c.loadVal(inst.Args[1])
	n := c.coerce(nT, nV, "i64")
	if n == "" {
		n = nV
	}

	// Load current len
	lenGEP := c.treg("st.lgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%str-long, %%str-long* %s, i32 0, i32 0\n", lenGEP, recvSlot))
	curLen := c.strHeaderLoadI64(lenGEP)

	// newLen = min(curLen, max(0, n))
	// clamp n to >= 0
	zero := c.treg("st.z")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", zero, n))
	clampedN := c.treg("st.cn")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", clampedN, zero, n))
	// min(curLen, clampedN)
	ltCmp := c.treg("st.lt")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", ltCmp, curLen, clampedN))
	newLen := c.treg("st.nl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", newLen, ltCmp, curLen, clampedN))

	// Store new len
	c.strHeaderStoreI64(lenGEP, newLen)
	return nil
}

// emitBuiltinUtime lowers `os.utime(path, atime, mtime)` -> ok bool. The C
// entry point is utimes(2), which takes a struct timeval[2]; tv_sec holds the
// Unix seconds and tv_usec is zeroed. icmp eq ret 0 yields the success bool,
// matching the legacy call_stdlib.go utime inliner.
func (c *codegen) emitBuiltinUtime(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "utime: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Args) < 3 {
		return i18n.Errorf("ippfc6p4", "utime: needs path, atime, mtime")
	}
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return i18n.Errorf("4scfdhhp", "utime: no result slot")
	}
	pathV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	pathPtr := c.cstrOf(pathV)
	if pathPtr == "" {
		return i18n.Errorf("bsaaq6j7", "utime: cannot marshal path as C string")
	}
	atimeT, atimeV := c.loadVal(inst.Args[1])
	atime := c.coerce(atimeT, atimeV, "i64")
	if atime == "" {
		atime = "0"
	}
	mtimeT, mtimeV := c.loadVal(inst.Args[2])
	mtime := c.coerce(mtimeT, mtimeV, "i64")
	if mtime == "" {
		mtime = "0"
	}

	c.decl("declare i32 @utimes(i8*, i8*)")

	utBuf := c.treg("utbuf")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [32 x i8]\n", utBuf))
	atimeGEP := c.treg("utat")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [32 x i8], [32 x i8]* %s, i64 0, i64 0\n", atimeGEP, utBuf))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", atime, atimeGEP))
	usec0GEP := c.treg("utus0")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [32 x i8], [32 x i8]* %s, i64 0, i64 8\n", usec0GEP, utBuf))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", usec0GEP))
	mtimeGEP := c.treg("utmt")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [32 x i8], [32 x i8]* %s, i64 0, i64 16\n", mtimeGEP, utBuf))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", mtime, mtimeGEP))
	usec1GEP := c.treg("utus1")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [32 x i8], [32 x i8]* %s, i64 0, i64 24\n", usec1GEP, utBuf))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", usec1GEP))
	timesPtr := c.treg("uttimes")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [32 x i8], [32 x i8]* %s, i64 0, i64 0\n", timesPtr, utBuf))
	utRet := c.treg("utret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @utimes(i8* %s, i8* %s)\n", utRet, pathPtr, timesPtr))
	cmp := c.treg("utcmp")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", cmp, utRet))
	c.sb.WriteString(fmt.Sprintf("  store i1 %s, i1* %s\n", cmp, dstSlot))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", pathPtr))
	return nil
}

// errnoFnName returns the platform-specific C function that yields a pointer to
// the thread-local errno. macOS/BSD use __error(); glibc uses __errno_location;
// MSVCRT uses _errno(). The choice follows the COMPILATION TARGET, not the
// host, so a darwin binary built on a Linux runner links against __error.
func (c *codegen) errnoFnName() string {
	switch targetGOOS() {
	case "linux":
		return "__errno_location"
	case "windows":
		return "_errno"
	}
	return "__error"
}

// emitBuiltinGetPriority lowers `os.get-priority(which, who)` -> prio ?i64.
// getpriority(2) returns the negated priority on success but -1 on *both* success
// and failure, so the only reliable success signal is errno == 0: clear errno,
// call getpriority, then ok = (errno == 0). This mirrors call_stdlib.go exactly.
// The (prio, ok) pair collapses into a `?i64` option (tag 0 = ok, tag 1 = nil).
func (c *codegen) emitBuiltinGetPriority(inst *Inst) error {
	if len(inst.Args) < 2 {
		return i18n.Errorf("pyo62z10", "get-priority: needs which, who")
	}
	which, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	who, err := c.marshalScalar(inst, 1, "i32")
	if err != nil {
		return err
	}
	efn := c.errnoFnName()
	// Windows has no getpriority(2): the prelude shim nolang.win_getpriority
	// maps GetPriorityClass to a nice value and reports failure through
	// _errno, which is exactly the contract the errno-clear + errno==0 check
	// below already implements.
	gpFn := "getpriority"
	if targetGOOS() == "windows" {
		gpFn = "nolang.win_getpriority"
	}
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	c.decl(fmt.Sprintf("declare i32 @%s(i32, i32)", gpFn))
	ePtr := c.treg("gp.err")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ePtr, efn))
	c.sb.WriteString(fmt.Sprintf("  store i32 0, i32* %s\n", ePtr))
	ret := c.treg("gp.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @%s(i32 %s, i32 %s)\n", ret, gpFn, which, who))
	ext := c.treg("gp.ext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext, ret))
	eLoad := c.treg("gp.eld")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", eLoad, ePtr))
	ok := c.treg("gp.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", ok, eLoad))
	return c.storeOptionFromPair(inst, ext, ok)
}

// emitBuiltinGetErrno lowers `os.get-errno()` -> i64 (the last errno value from
// the C library). Mirrors call.go's get-errno case: resolve the platform errno
// pointer (__error on macOS/BSD, __errno_location on glibc) and load+sext the
// i32 to i64. Single-result builtin, so only inst.Results[0] is filled.
func (c *codegen) emitBuiltinGetErrno(inst *Inst) error {
	efn := c.errnoFnName()
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	ePtr := c.treg("ge.err")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ePtr, efn))
	eLoad := c.treg("ge.eld")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", eLoad, ePtr))
	ext := c.treg("ge.ext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext, eLoad))
	return c.storeResult(inst, 0, ext, "i64")
}

// emitBuiltinArgsList lowers `os.args()` (ForwardFunc args-list): all
// command-line arguments (including the program name) as `[]str`. It reads the
// @nolang_argc / @nolang_argv globals captured in the C entry prologue (see
// emitEntry), adopts each NUL-terminated argv[i] as an owned %str-long
// (strLongFromBuffer semantics: malloc strlen+1 then memcpy), and stores the
// %vec { len, cap, data } into the result slot. Element stride is 16 bytes —
// sizeof(%str-long) — matching the `str -> %str-long, 16` invariant used by the
// vec mutators. The vec owns the element buffers; MIR's deep-container drop
// frees them with the same stride.
func (c *codegen) emitBuiltinArgsList(inst *Inst) error {
	lt, ok := c.resultType(inst, 0)
	if !ok {
		return nil
	}
	if lt != "%vec" {
		return i18n.Errorf("5jqh5cf2", "builtin %s: []str result expected %%vec slot, got %s", inst.Sym, lt)
	}
	slot := c.valSlot[inst.Results[0]]
	if slot == "" {
		return i18n.Errorf("4oy26jat", "builtin %s: result 0 has no slot", inst.Sym)
	}
	// strlen is already declared by the MIR prelude (see codegen.go).

	// n = argc (i32 -> i64, zero when the entry never captured it).
	ac32 := c.treg("al.ac32")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* @nolang_argc\n", ac32))
	nRaw := c.treg("al.n")
	c.sb.WriteString(fmt.Sprintf("  %s = zext i32 %s to i64\n", nRaw, ac32))
	isNil := c.treg("al.nil")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8** null, @nolang_argv\n", isNil))
	n := c.treg("al.n2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", n, isNil, nRaw))

	// Backing store: argc * 16 bytes of %str-long elements.
	bytes := c.treg("al.bytes")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 16\n", bytes, n))
	heap := c.treg("al.heap")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", heap, bytes))

	// argv base as an integer (null-safe: clamped to 0 so never dereferenced
	// when the entry never captured argv — select cannot take an inline
	// bitcast operand, hence the ptrtoint/inttoptr round-trip).
	avBase := c.treg("al.av")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8**, i8*** @nolang_argv\n", avBase))
	avI := c.treg("al.avI")
	c.sb.WriteString(fmt.Sprintf("  %s = ptrtoint i8** %s to i64\n", avI, avBase))
	avZI := c.treg("al.avZ")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", avZI, isNil, avI))
	av := c.treg("al.av2")
	c.sb.WriteString(fmt.Sprintf("  %s = inttoptr i64 %s to i8*\n", av, avZI))

	// Fill loop: heap[i] = strLongFromBuffer(argv[i]). Same straight-into-body
	// loop shape as emitBuiltinGetGroups (labels via c.label, counter in an
	// alloca).
	ip := c.treg("al.ip")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", ip))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", ip))
	condL := c.label("al.cond")
	bodyL := c.label("al.body")
	endL := c.label("al.end")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", condL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", condL))
	i := c.treg("al.i")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", i, ip))
	more := c.treg("al.more")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, %s\n", more, i, n))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", more, bodyL, endL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", bodyL))
	// p = argv[i] (NULL maps to the empty-string global, as in args-get).
	slotSz := c.treg("al.sz")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 8\n", slotSz, i))
	sPtr := c.treg("al.sp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", sPtr, av, slotSz))
	spi := c.treg("al.spi")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i8**\n", spi, sPtr))
	argp := c.treg("al.ag")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** %s\n", argp, spi))
	cmpN := c.treg("al.nz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i8* %s, null\n", cmpN, argp))
	safeP := c.treg("al.sp2")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8* %s, i8* %s\n", safeP, cmpN, argp, c.emptyStrGlobal()))
	lenR := c.treg("al.len")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @strlen(i8* %s)\n", lenR, safeP))
	strV := c.strLongFromBuffer(safeP, lenR)
	// Store the %str-long element at heap + i*16.
	elemOff := c.treg("al.eo")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 16\n", elemOff, i))
	elemPtr := c.treg("al.ep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", elemPtr, heap, elemOff))
	elemSL := c.treg("al.esl")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to %%str-long*\n", elemSL, elemPtr))
	c.sb.WriteString(fmt.Sprintf("  store %%str-long %s, %%str-long* %s\n", strV, elemSL))
	i1 := c.treg("al.i1")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", i1, i))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", i1, ip))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", condL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", endL))

	// %vec { len, cap, data }
	lenGEP := c.treg("al.lgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lenGEP, slot))
	c.vecHeaderStoreI64(lenGEP, n)
	capGEP := c.treg("al.cgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 1\n", capGEP, slot))
	c.vecHeaderStoreI64(capGEP, n)
	c.vecStoreData(slot, heap)
	return nil
}

// emitBuiltinArgsGet lowers `os.arg(i)` (ForwardFunc args-get): the i-th
// command-line argument as a `?str` option. It reads @nolang_argc for the bound
// and @nolang_argv (both captured in the C entry prologue, see emitEntry). When
// 0 <= idx < argc the option is ok (tag 0) with the NUL-terminated argv[idx]
// adopted as an owned %str-long inline payload; otherwise it is nil (tag 1) with
// a zeroed payload. The option drop frees the inline str buffer unconditionally
// (see emitOptionDrop's %str-long arm), so the always-built buffer stays exactly
// one owner regardless of tag.
func (c *codegen) emitBuiltinArgsGet(inst *Inst) error {
	lt, ok := c.resultType(inst, 0)
	if !ok {
		return nil
	}
	if !isOptionType(lt) {
		return i18n.Errorf("vgljm585", "builtin %s: ?str result expected %%option slot, got %s", inst.Sym, lt)
	}
	slot := c.valSlot[inst.Results[0]]
	if slot == "" {
		return i18n.Errorf("4oy26jat", "builtin %s: result 0 has no slot", inst.Sym)
	}
	idxT, idxV := c.loadVal(inst.Args[0])
	idx := c.coerce(idxT, idxV, "i64")

	// inrange = (0 <= idx < argc). argc is read from @nolang_argc (i32).
	ac32 := c.treg("agc")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* @nolang_argc\n", ac32))
	argc := c.treg("agc64")
	c.sb.WriteString(fmt.Sprintf("  %s = zext i32 %s to i64\n", argc, ac32))
	ge0 := c.treg("agge")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, 0\n", ge0, idx))
	ltAc := c.treg("aglt")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, %s\n", ltAc, idx, argc))
	inr := c.treg("agin")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", inr, ge0, ltAc))

	// Clamp the index to 0 (argv[0], always present) when out of range so the
	// load never dereferences past the vector; the tag below still marks nil.
	safeIdx := c.treg("agsi")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", safeIdx, inr, idx))
	av := c.treg("agv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8**, i8*** @nolang_argv\n", av))
	gep := c.treg("agp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8*, i8** %s, i64 %s\n", gep, av, safeIdx))
	argp := c.treg("aga")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** %s\n", argp, gep))
	// Map a NULL argv (entry never captured it) to the empty string so
	// strlen/memcpy stay in-bounds.
	cmpN := c.treg("agn")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i8* %s, null\n", cmpN, argp))
	safeP := c.treg("ags")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8* %s, i8* %s\n", safeP, cmpN, argp, c.emptyStrGlobal()))

	// Adopt the (possibly empty) C string as an owned %str-long value.
	lenR := c.treg("agl")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @strlen(i8* %s)\n", lenR, safeP))
	strV := c.strLongFromBuffer(safeP, lenR)

	// Build the option: zero + tag 0, store the inline str payload, then
	// overwrite the discriminant with nil (tag 1) when out of range.
	c.optStoreTag(slot, "%str-long", 0)
	c.optStoreInlinePayload(slot, "%str-long", "%str-long", strV)
	tagR := c.treg("agtag")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 1\n", tagR, inr))
	c.optStoreTagValue(slot, "%str-long", tagR)
	return nil
}

// getGroupsCap is the number of supplementary group slots the scratch buffer
// offers getgroups(2). The POSIX floor is NGROUPS_MAX (16); every real system
// allows far more (macOS 16 by default, Linux 65536). 256 is comfortably above
// any realistic membership list while keeping the stack buffer at 1 KiB.
const getGroupsCap = 256

// emitBuiltinGetGroups lowers `os.getgroups()` -> (gids []i64, n i64).
//
// POSIX `getgroups(int gidsetsize, gid_t list[])` fills a caller buffer with
// gid_t values (u32 on both macOS and Linux) and returns how many it wrote, or
// -1 on error. Nolang's builtin exposes them as an `[]i64`, so the u32 values
// must be widened into 8-byte slots — the one step that makes this more than a
// table entry in forward_call.go, which has no "adopt a C-filled buffer as a
// widened slice" result kind.
//
// The emitted shape:
//
//	buf  = alloca [256 x i32]              ; scratch for the C call
//	n32  = call i32 @getgroups(256, buf)   ; -1 -> 0
//	heap = malloc(n * 8); memset(heap, 0)  ; the slice's backing store
//	loop i < n: heap[i] = sext(buf[i])     ; widen u32 -> i64
//	store %vec { n, n, ptrtoint(heap) } -> result 0
//	store n -> result 1
//
// The widen loop is emitted straight into the current function body. That is
// safe because MIR emits a block's instructions and only then its terminator
// (see emitFunc/emitBlock), so the `br` below ends the surrounding block and the
// label starts a fresh one; the block's own terminator then closes the tail.
// The loop counter lives in an alloca rather than a phi so no predecessor label
// has to be known here.
func (c *codegen) emitBuiltinGetGroups(inst *Inst) error {
	if targetGOOS() == "windows" {
		// No getgroups(2); the builtin is only declared for POSIX platforms
		// (see the platform guards in std/os.no).
		return c.failAbort(inst, codegenTraceID, "getgroups: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Results) < 2 {
		return i18n.Errorf("wk4p8399", "getgroups: needs 2 results (gids, n)")
	}
	gidsSlot := c.valSlot[inst.Results[0]]
	nSlot := c.valSlot[inst.Results[1]]
	if gidsSlot == "" || nSlot == "" {
		return i18n.Errorf("16jxgazk", "getgroups: missing result slot")
	}

	c.decl("declare i32 @getgroups(i32, i8*)")
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")

	// --- scratch buffer + the C call -------------------------------------
	buf := c.treg("gg.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [%d x i32]\n", buf, getGroupsCap))
	bp := c.treg("gg.bp")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast [%d x i32]* %s to i8*\n", bp, getGroupsCap, buf))
	n32 := c.treg("gg.n32")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @getgroups(i32 %d, i8* %s)\n", n32, getGroupsCap, bp))

	// --- clamp -1 (error) to 0 -------------------------------------------
	n := c.treg("gg.n")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", n, n32))
	neg := c.treg("gg.neg")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", neg, n))
	cnt := c.treg("gg.cnt")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", cnt, neg, n))

	// --- backing store for the []i64 --------------------------------------
	bytes := c.treg("gg.bytes")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 8\n", bytes, cnt))
	heap := c.treg("gg.heap")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", heap, bytes))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", heap, bytes))

	// --- widen loop --------------------------------------------------------
	ip := c.treg("gg.ip")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", ip))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", ip))

	// Labels are emitted through `%%%s` (the format adds the '%'), so they must
	// come from c.label (bare name). Using c.treg here — which already returns a
	// '%'-prefixed name — produced `br label %%gg.wcond<N>`, an IR parse error
	// ("expected value token") on the first module that materialized getgroups.
	condL := c.label("gg.wcond")
	bodyL := c.label("gg.wbody")
	endL := c.label("gg.wend")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", condL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", condL))
	i := c.treg("gg.i")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", i, ip))
	more := c.treg("gg.more")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, %s\n", more, i, cnt))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", more, bodyL, endL))

	c.sb.WriteString(fmt.Sprintf("%s:\n", bodyL))
	sp := c.treg("gg.sp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr [%d x i32], [%d x i32]* %s, i64 0, i64 %s\n", sp, getGroupsCap, getGroupsCap, buf, i))
	sv := c.treg("gg.sv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", sv, sp))
	wv := c.treg("gg.wv")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", wv, sv))
	off := c.treg("gg.off")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 8\n", off, i))
	dp := c.treg("gg.dp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", dp, heap, off))
	dpi := c.treg("gg.dpi")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i64*\n", dpi, dp))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", wv, dpi))
	i1 := c.treg("gg.i1")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", i1, i))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", i1, ip))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", condL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", endL))

	// --- build the %vec { len, cap, data } ---------------------------------
	lenGEP := c.treg("gg.lgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lenGEP, gidsSlot))
	c.vecHeaderStoreI64(lenGEP, cnt)
	capGEP := c.treg("gg.cgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 1\n", capGEP, gidsSlot))
	c.vecHeaderStoreI64(capGEP, cnt)
	c.vecStoreData(gidsSlot, heap)

	// --- count result ------------------------------------------------------
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", cnt, nSlot))
	return nil
}

// emitBuiltinGetGrouplist lowers `os.getgrouplist(user str, basegid i64)` ->
// (gids []i64, n i64).
//
// This is how `id` derives the FULL group membership from the directory (the
// passwd/group databases) — getgroups(2) alone is not enough, because macOS
// caps the process credential set at 16 groups, so directory-only memberships
// (e.g. com.apple.access_remote_ae) are invisible to it while `id` prints them.
//
//	int getgrouplist(const char *user, int basegid, int *groups, int *ngroups)
//	(Linux: gid_t == u32, same width; the buffer element type is i32 on both)
//
// `*ngroups` is IN/OUT: capacity on entry, number written on exit — so the count
// is read back from the out-param, NOT the return value. basegid is always
// present at index 0. A capacity of getGroupsCap truncates an oversized
// membership (the same trade-off getgroups makes); the count is clamped to
// [0, getGroupsCap] so the widen loop can never read past the stack buffer.
func (c *codegen) emitBuiltinGetGrouplist(inst *Inst) error {
	if targetGOOS() == "windows" {
		// No getgrouplist(3); the builtin is only declared for POSIX platforms
		// (see the platform guards in std/os.no).
		return c.failAbort(inst, codegenTraceID, "getgrouplist: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Results) < 2 {
		return i18n.Errorf("6xq3uson", "getgrouplist: needs 2 results (gids, n)")
	}
	gidsSlot := c.valSlot[inst.Results[0]]
	nSlot := c.valSlot[inst.Results[1]]
	if gidsSlot == "" || nSlot == "" {
		return i18n.Errorf("puql0oxg", "getgrouplist: missing result slot")
	}

	userV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	ucstr := c.cstrOf(userV)
	if ucstr == "" {
		return i18n.Errorf("3xcxajan", "getgrouplist: cannot marshal arg 0 as C string")
	}
	basegid, err := c.marshalScalar(inst, 1, "i32")
	if err != nil {
		return i18n.Errorf("hr4y7owq", "getgrouplist: %v", err)
	}

	c.decl("declare i32 @getgrouplist(i8*, i32, i8*, i32*)")
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")
	c.decl("declare void @free(i8*)")

	// --- scratch groups buffer + the in/out ngroups cell -----------------
	buf := c.treg("gl.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [%d x i32]\n", buf, getGroupsCap))
	bp := c.treg("gl.bp")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast [%d x i32]* %s to i8*\n", bp, getGroupsCap, buf))
	ngp := c.treg("gl.ngp")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32\n", ngp))
	c.sb.WriteString(fmt.Sprintf("  store i32 %d, i32* %s\n", getGroupsCap, ngp))

	// the C return is informational (success/too-small); the count lives in *ngp.
	c.sb.WriteString(fmt.Sprintf("  call i32 @getgrouplist(i8* %s, i32 %s, i8* %s, i32* %s)\n", ucstr, basegid, bp, ngp))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", ucstr))

	// --- n = clamp(*ngp, [0, getGroupsCap]) ------------------------------
	nraw32 := c.treg("gl.nraw32")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", nraw32, ngp))
	nraw := c.treg("gl.nraw")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", nraw, nraw32))
	neg := c.treg("gl.neg")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", neg, nraw))
	ge0 := c.treg("gl.ge0")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 0, i64 %s\n", ge0, neg, nraw))
	tooBig := c.treg("gl.big")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ugt i64 %s, %d\n", tooBig, ge0, getGroupsCap))
	cnt := c.treg("gl.cnt")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %d, i64 %s\n", cnt, tooBig, getGroupsCap, ge0))

	// --- backing store for the []i64 -------------------------------------
	bytes := c.treg("gl.bytes")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 8\n", bytes, cnt))
	heap := c.treg("gl.heap")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", heap, bytes))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 %s, i1 false)\n", heap, bytes))

	// --- widen loop: i32 groups[i] -> i64 heap[i] ------------------------
	ip := c.treg("gl.ip")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", ip))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", ip))
	condL := c.label("gl.wcond")
	bodyL := c.label("gl.wbody")
	endL := c.label("gl.wend")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", condL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", condL))
	i := c.treg("gl.i")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", i, ip))
	more := c.treg("gl.more")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, %s\n", more, i, cnt))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", more, bodyL, endL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", bodyL))
	sp := c.treg("gl.sp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr [%d x i32], [%d x i32]* %s, i64 0, i64 %s\n", sp, getGroupsCap, getGroupsCap, buf, i))
	sv := c.treg("gl.sv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", sv, sp))
	wv := c.treg("gl.wv")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", wv, sv))
	off := c.treg("gl.off")
	c.sb.WriteString(fmt.Sprintf("  %s = mul i64 %s, 8\n", off, i))
	dp := c.treg("gl.dp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", dp, heap, off))
	dpi := c.treg("gl.dpi")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i64*\n", dpi, dp))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", wv, dpi))
	i1 := c.treg("gl.i1")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", i1, i))
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", i1, ip))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", condL))
	c.sb.WriteString(fmt.Sprintf("%s:\n", endL))

	// --- build the %vec { len, cap, data } -------------------------------
	lenGEP := c.treg("gl.lgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 0\n", lenGEP, gidsSlot))
	c.vecHeaderStoreI64(lenGEP, cnt)
	capGEP := c.treg("gl.cgep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds %%vec, %%vec* %s, i32 0, i32 1\n", capGEP, gidsSlot))
	c.vecHeaderStoreI64(capGEP, cnt)
	c.vecStoreData(gidsSlot, heap)

	// --- count result ----------------------------------------------------
	c.sb.WriteString(fmt.Sprintf("  store i64 %s, i64* %s\n", cnt, nSlot))
	return nil
}

// emitBuiltinSyslog lowers `syslog(priority i64, msg str)` -> void.
//
// POSIX syslog(3) is variadic — `void syslog(int priority, const char *format,
// ...)` — so the Nolang two-argument builtin cannot be expressed as a plain
// cCallSpec (forward_call.go has no variadic form). The message is passed as the
// single vararg under a "%s" format, which is the exact shape the legacy LLVM
// backend emitted (@.str.fmt + `getelementptr`). Passing `msg` as the format
// itself would make a stray '%' in the message undefined behaviour.
//
// The emitted shape:
//
//	%p = trunc i64 <priority> to i32
//	%m = call i8* @str_cstr(%str-long <msg>)   ; NUL-terminated heap copy
//	call void @syslog(i32 %p, i8* @.mir.syslog.fmt, i8* %m)
//	call void @free(i8* %m)
func (c *codegen) emitBuiltinSyslog(inst *Inst) error {
	if targetGOOS() == "windows" {
		// No syslog(3) on Windows; the builtin is only declared for POSIX
		// platforms (see the platform guards in std/os.no).
		return c.failAbort(inst, codegenTraceID, "syslog: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	prio, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return i18n.Errorf("nmxs8sop", "syslog: %v", err)
	}
	msgV, err := c.argIndex(inst, 1)
	if err != nil {
		return err
	}
	msg := c.cstrOf(msgV)
	if msg == "" {
		return i18n.Errorf("1lg2qpwf", "syslog: cannot marshal arg 1 as C string")
	}

	c.decl("declare void @syslog(i32, i8*, ...)")
	c.global("@.mir.syslog.fmt = private unnamed_addr constant [3 x i8] c\"%s\\00\"")
	c.sb.WriteString(fmt.Sprintf(
		"  call void @syslog(i32 %s, i8* getelementptr inbounds ([3 x i8], [3 x i8]* @.mir.syslog.fmt, i64 0, i64 0), i8* %s)\n",
		prio, msg))
	// str_cstr hands back a malloc'd copy; release it now that C is done.
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", msg))
	return nil
}

// curFuncNameForFail returns the current function's name for diagnostics, or
// "?" when the codegen is not inside a function (defensive: the builtin
// emitters only run while a body is being emitted).
func (c *codegen) curFuncNameForFail() string {
	if f := c.mod.Func(c.cf); f != nil {
		return f.Name
	}
	return "?"
}

// emitBuiltinGetLine lowers `fs.get-line()` (ForwardFunc read-stdin-line): read
// one line from stdin into a freshly malloc'd 4096-byte buffer via fgets(3),
// strip a trailing '\n', and return a single `?str` (matching std/fs.no's
// `(line ?str)` declaration). The fgets result decides the tag: ok -> tag 0
// with an owned %str-long payload, EOF -> tag 1 (nil). Mirrors
// emitBuiltinSysctl's storeOptionFromPairStr path.
//
// The buffer is released on EOF right here. A nil option's drop never visits
// its payload, so leaving the malloc'd buffer inside it would leak 4096 bytes
// per EOF — a real leak now that `while line != nil` actually terminates.
// Both the payload pointer and the free pointer are selected branchlessly;
// nolang_free(NULL) is a no-op.
func (c *codegen) emitBuiltinGetLine(inst *Inst) error {
	if len(inst.Results) < 1 || inst.Results[0] <= NoVal {
		if inst.Dst <= NoVal {
			return c.failAbort(inst, codegenTraceID, "get-line: no result slot")
		}
	}
	// The stdin FILE* is picked from the COMPILATION TARGET (targetGOOS), not
	// the host — a darwin binary produced on a Linux runner must reference
	// __stdinp or the link dies on undefined _stdin.
	//   - Linux/glibc: the `stdin` data symbol (i8**)
	//   - macOS/BSD:   `__stdinp` (i8**)
	//   - Windows/UCRT: NO stdin data symbol at all — the CRT only exports the
	//     accessor __acrt_iob_func(0) -> FILE* (see zig's bundled mingw
	//     api-ms-win-crt-stdio def); a __stdinp reference dies in lld-link with
	//     "undefined symbol: __stdinp".
	c.decl("declare i8* @fgets(i8*, i32, i8*)")
	c.decl("declare void @llvm.memset.p0i8.i64(i8*, i8, i64, i1)")

	// buf = malloc(4096); memset(buf, 0, 4096) so a NULL (EOF) read leaves a
	// valid, zeroed buffer and the branchless strip below never touches
	// uninitialized memory.
	buf := c.treg("gl.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 4096)\n", buf))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memset.p0i8.i64(i8* %s, i8 0, i64 4096, i1 false)\n", buf))
	stdinReg := c.treg("gl.stdin")
	if targetGOOS() == "windows" {
		c.decl("declare i8* @__acrt_iob_func(i32)")
		c.sb.WriteString(fmt.Sprintf("  %s = call i8* @__acrt_iob_func(i32 0)\n", stdinReg))
	} else {
		stdinSym := "@__stdinp"
		if targetGOOS() == "linux" {
			stdinSym = "@stdin"
		}
		c.global(stdinSym + " = external global i8*")
		c.sb.WriteString(fmt.Sprintf("  %s = load i8*, i8** %s\n", stdinReg, stdinSym))
	}
	fgetsReg := c.treg("gl.fgets")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @fgets(i8* %s, i32 4096, i8* %s)\n", fgetsReg, buf, stdinReg))
	ok := c.treg("gl.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i8* %s, null\n", ok, fgetsReg))
	lenReg := c.treg("gl.len")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @strlen(i8* %s)\n", lenReg, buf))

	// Branchless trailing-newline strip. The byte beyond newLen is never read
	// (the %str-long length caps it), so the buffer itself need not be mutated;
	// we only shorten newLen when the last byte is '\n'. (The buffer is zeroed,
	// so reading it when len == 0 is safe; the result is discarded via select.)
	hasLen := c.treg("gl.has")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, 0\n", hasLen, lenReg))
	sub1 := c.treg("gl.sub1")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", sub1, lenReg))
	lastIdx := c.treg("gl.lidx")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", lastIdx, hasLen, sub1))
	nlPtr := c.treg("gl.nlptr")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i8, i8* %s, i64 %s\n", nlPtr, buf, lastIdx))
	lastByte := c.treg("gl.nlb")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8, i8* %s\n", lastByte, nlPtr))
	isNL := c.treg("gl.isnl")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8 %s, 10\n", isNL, lastByte))
	isNLz64 := c.treg("gl.isnlz64")
	c.sb.WriteString(fmt.Sprintf("  %s = zext i1 %s to i64\n", isNLz64, isNL))
	newLenRaw := c.treg("gl.nlr")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, %s\n", newLenRaw, lenReg, isNLz64))
	// newLen = len - (newline ? 1 : 0), guarded to 0 when len == 0.
	newLen := c.treg("gl.nl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", newLen, hasLen, newLenRaw))

	// Adopt the malloc'd buffer as an owned %str-long {len, cap=len, data}.
	// On EOF release it and pass a NULL payload: the nil option's drop skips
	// its payload, so the buffer must not stay inside it. nolang_free(NULL) is
	// a no-op, which keeps this free branchless.
	dataSel := c.treg("gl.data")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8* %s, i8* null\n", dataSel, ok, buf))
	freeSel := c.treg("gl.free")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8* null, i8* %s\n", freeSel, ok, buf))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", freeSel))
	sr := c.buildStrLongReg(newLen, newLen, dataSel)
	return c.storeOptionFromPairStr(inst, sr, ok)
}

// emitBuiltinSysctl lowers `os.sysctl(name)` -> val ?str on macOS/BSD
// via sysctlbyname(3). Two calls: first with NULL buf to learn the size, then
// malloc(size+1) and refill. ok = (second call returned 0) collapses into the
// option tag (0 = ok, 1 = nil). The value adopts the
// malloc'd buffer as an owned %str-long (len = returned size, cap = size+1),
// matching call_stdlib.go's scLen2/scBufSize2 usage so the printed value agrees.
func (c *codegen) emitBuiltinSysctl(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "sysctl: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Args) < 1 {
		return i18n.Errorf("ceuorcf6", "sysctl: needs a name")
	}
	nameV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	namePtr := c.cstrOf(nameV)
	if namePtr == "" {
		return i18n.Errorf("l90oz2gr", "sysctl: cannot marshal name as C string")
	}
	// Linux glibc has no sysctlbyname(3) (the legacy sysctl(2) syscall is
	// deprecated and removed from glibc), so calling it would leave an undefined
	// `sysctlbyname` symbol and fail the link on ubuntu. Route Linux to the
	// procfs mirror instead; macOS/BSD keep sysctlbyname.
	if targetGOOS() == "linux" {
		return c.emitSysctlProcfs(inst, namePtr)
	}
	c.decl("declare i32 @sysctlbyname(i8*, i8*, i64*, i8*, i64)")
	lenBuf := c.treg("sc.len")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i64\n", lenBuf))
	c.sb.WriteString(fmt.Sprintf("  store i64 0, i64* %s\n", lenBuf))
	ret1 := c.treg("sc.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @sysctlbyname(i8* %s, i8* null, i64* %s, i8* null, i64 0)\n", ret1, namePtr, lenBuf))
	sz := c.treg("sc.sz")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", sz, lenBuf))
	capR := c.treg("sc.cap")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", capR, sz))
	buf := c.treg("sc.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, capR))
	ret2 := c.treg("sc.ret2")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @sysctlbyname(i8* %s, i8* %s, i64* %s, i8* null, i64 0)\n", ret2, namePtr, buf, lenBuf))
	cmp2 := c.treg("sc.cmp2")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 0\n", cmp2, ret2))
	len2 := c.treg("sc.len2")
	c.sb.WriteString(fmt.Sprintf("  %s = load i64, i64* %s\n", len2, lenBuf))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", namePtr))
	sr := c.buildStrLongReg(len2, capR, buf)
	return c.storeOptionFromPairStr(inst, sr, cmp2)
}

// emitSysctlProcfs lowers os.sysctl(name) on Linux, where glibc has no
// sysctlbyname(3). It maps the dotted BSD-style name onto the procfs mirror
// (/proc/sys/<name with '.' rewritten to '/'>) and reads the whole file, which
// is exactly the behaviour the std os.sysctl doc comment promises for Linux
// ("Linux 上 /proc/sys 對應"). A name with no procfs entry (most hw.* / kern.*
// BSD keys) fails to open and yields nil (?str tag 1), the same shape the macOS
// path returns when sysctlbyname is non-zero, so callers keep their existing
// nil handling. namePtr is the runtime NUL-terminated C string produced by
// cstrOf; it is freed here.
func (c *codegen) emitSysctlProcfs(inst *Inst, namePtr string) error {
	c.decl("declare i32 @open(i8*, i32, i32)")
	c.decl("declare i64 @lseek(i32, i64, i32)")
	c.decl("declare i64 @read(i32, i8*, i64)")
	c.decl("declare i32 @close(i32)")

	// path = "/proc/sys/" ++ name('.'->'/') ++ '\0'. The 10-byte prefix is
	// memcpy'd from a module constant; the name is copied byte-by-byte with '.'
	// (46) rewritten to '/' (47).
	c.global(`@.mir.sysctl.proc = private constant [10 x i8] c"/proc/sys/"`)
	prefixPtr := c.treg("scp.pf")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds [10 x i8], [10 x i8]* @.mir.sysctl.proc, i64 0, i64 0\n", prefixPtr))
	nlen := c.treg("scp.nl")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @strlen(i8* %s)\n", nlen, namePtr))
	total := c.treg("scp.tt")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 11\n", total, nlen)) // 10 prefix + NUL + slack
	pathBuf := c.treg("scp.pb")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", pathBuf, total))
	c.sb.WriteString(fmt.Sprintf("  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %s, i8* %s, i64 10, i1 false)\n", pathBuf, prefixPtr))

	lPh := c.label("scp.ph")
	lHead := c.label("scp.h")
	lWork := c.label("scp.w")
	lTail := c.label("scp.t")
	lDone := c.label("scp.d")
	iNext := c.treg("scp.n")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lPh))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lPh))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lHead))
	iR := c.treg("scp.i")
	c.sb.WriteString(fmt.Sprintf("  %s = phi i64 [ 0, %%%s ], [ %s, %%%s ]\n", iR, lPh, iNext, lTail))
	cond := c.treg("scp.c")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ult i64 %s, %s\n", cond, iR, nlen))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", cond, lWork, lDone))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lWork))
	sp := c.treg("scp.sp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", sp, namePtr, iR))
	b := c.treg("scp.b")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8, i8* %s\n", b, sp))
	isDot := c.treg("scp.dot")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8 %s, 46\n", isDot, b))
	slash := c.treg("scp.sl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i8 47, i8 %s\n", slash, isDot, b))
	di := c.treg("scp.di")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 10\n", di, iR))
	dp := c.treg("scp.dp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", dp, pathBuf, di))
	c.sb.WriteString(fmt.Sprintf("  store i8 %s, i8* %s\n", slash, dp))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lTail))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lTail))
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", iNext, iR))
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", lHead))
	c.sb.WriteString(fmt.Sprintf("%s:\n", lDone))

	// NUL-terminate, then open the procfs path. open() copies the path into the
	// kernel, so both the path buffer and the str_cstr name buffer are released
	// right after the call.
	nulI := c.treg("scp.ni")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 10\n", nulI, nlen))
	nulP := c.treg("scp.np")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", nulP, pathBuf, nulI))
	c.sb.WriteString(fmt.Sprintf("  store i8 0, i8* %s\n", nulP))
	fd := c.treg("scp.fd")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 (i8*, i32, ...) @open(i8* %s, i32 0, i32 0)\n", fd, pathBuf))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", pathBuf))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", namePtr))
	fdok := c.treg("scp.fdok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i32 %s, 0\n", fdok, fd))
	end := c.treg("scp.end")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @lseek(i32 %s, i64 0, i32 2)\n", end, fd))
	c.sb.WriteString(fmt.Sprintf("  call i64 @lseek(i32 %s, i64 0, i32 0)\n", fd))
	szok := c.treg("scp.szok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, 0\n", szok, end))
	sz := c.treg("scp.sz")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", sz, szok, end))
	// Allocate sz+1 so the trailing-newline probe below never reads out of bounds
	// when the file is empty (sz == 0).
	allocSz := c.treg("scp.asz")
	c.sb.WriteString(fmt.Sprintf("  %s = add i64 %s, 1\n", allocSz, sz))
	buf := c.treg("scp.buf")
	c.sb.WriteString(fmt.Sprintf("  %s = call i8* @nolang_rc_alloc(i64 %s)\n", buf, allocSz))
	nr := c.treg("scp.nr")
	c.sb.WriteString(fmt.Sprintf("  %s = call i64 @read(i32 %s, i8* %s, i64 %s)\n", nr, fd, buf, sz))
	c.sb.WriteString(fmt.Sprintf("  call i32 @close(i32 %s)\n", fd))
	nrok := c.treg("scp.nrok")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sge i64 %s, 0\n", nrok, nr))
	allOk := c.treg("scp.ok")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", allOk, fdok, nrok))
	rawLen := c.treg("scp.rl")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", rawLen, allOk, nr))

	// Trim a single trailing '\n' (procfs values are newline-terminated). The
	// probe index is clamped to 0 when empty so the load stays in bounds; hasNl
	// is false there, so the value is discarded.
	hasNl := c.treg("scp.hn")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sgt i64 %s, 0\n", hasNl, rawLen))
	lastI := c.treg("scp.li")
	c.sb.WriteString(fmt.Sprintf("  %s = sub i64 %s, 1\n", lastI, rawLen))
	probeI := c.treg("scp.pi")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 0\n", probeI, hasNl, lastI))
	probeP := c.treg("scp.pp")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr i8, i8* %s, i64 %s\n", probeP, buf, probeI))
	lb := c.treg("scp.lb")
	c.sb.WriteString(fmt.Sprintf("  %s = load i8, i8* %s\n", lb, probeP))
	isNl := c.treg("scp.isnl")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i8 %s, 10\n", isNl, lb))
	doTrim := c.treg("scp.dt")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", doTrim, hasNl, isNl))
	effLen := c.treg("scp.el")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 %s, i64 %s\n", effLen, doTrim, lastI, rawLen))

	sr := c.buildStrLongReg(effLen, effLen, buf)
	return c.storeOptionFromPairStr(inst, sr, allOk)
}

// storeRawStr builds an owned %str-long {len, cap, data} directly into the slot
// of result i, bypassing a NUL-terminated copy. Used when the backing bytes are
// already heap-owned (e.g. a freshly malloc'd sysctl buffer). The drop pass frees
// the data pointer exactly like any other owned %str-long result.
func (c *codegen) storeRawStr(inst *Inst, i int, lenReg, capReg, dataReg string) error {
	lt, ok := c.resultType(inst, i)
	if !ok {
		return nil
	}
	if lt != "%str-long" {
		return i18n.Errorf("vm9uj5g4", "builtin %s: raw str stored into %s slot", inst.Sym, lt)
	}
	slot := c.valSlot[inst.Results[i]]
	if slot == "" {
		return i18n.Errorf("ztlqshll", "builtin %s: result %d has no slot", inst.Sym, i)
	}
	lg := c.treg("rsl")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr %%str-long, %%str-long* %s, i32 0, i32 0\n", lg, slot))
	c.strHeaderStoreI64(lg, lenReg)
	cg := c.treg("rsc")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr %%str-long, %%str-long* %s, i32 0, i32 1\n", cg, slot))
	c.strHeaderStoreI64(cg, capReg)
	dg := c.treg("rsd")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr %%str-long, %%str-long* %s, i32 0, i32 2\n", dg, slot))
	c.sb.WriteString(fmt.Sprintf("  store i8* %s, i8** %s\n", dataReg, dg))
	return nil
}

// decodeWaitStatus emits the IR that turns a libc wait status word into the
// value `process.waitpid` reports, and returns the register holding it (i32,
// 0..255 range):
//
//	WIFSIGNALED(status) -> 128 + (status & 0x7f)   ; the shell's $? convention
//	otherwise           -> (status >> 8) & 0xFF    ; WEXITSTATUS
//
// Why the signal arm exists: without it a child killed by SIGKILL (status word
// 0x0009) decoded to (0x0009 >> 8) & 0xFF == 0, i.e. "exited cleanly". That
// made `process.wait`, `p.force-kill()` followed by `p.wait()`, and
// `task-group.wait-all` all report a killed child as a success — the tests
// used to assert exactly that wrong value, which is where it was noticed.
//
// 128+signo is the POSIX shell convention, so `code == 0` still means "clean
// exit" and `code > 128` means "died on a signal". The usual caveat applies: a
// child may itself exit with 128+signo, so the two remain indistinguishable —
// the alternative (a negative encoding) collides with the -1 that already means
// "waitpid itself failed".
//
// WIFSTOPPED (low 7 bits == 0x7f) is excluded: a stopped child has not died,
// and plain waitpid without WUNTRACED never reports it anyway.
//
// The alloca must already hold the status word; the caller zeroes it before the
// libc call so a failed wait cannot decode garbage (see emitBuiltinWaitpid).
func (c *codegen) decodeWaitStatus(st, tag string) string {
	ld := c.treg(tag + ".st")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", ld, st))
	sig := c.treg(tag + ".sig")
	c.sb.WriteString(fmt.Sprintf("  %s = and i32 %s, 127\n", sig, ld))
	sh := c.treg(tag + ".sh")
	c.sb.WriteString(fmt.Sprintf("  %s = lshr i32 %s, 8\n", sh, ld))
	ex := c.treg(tag + ".ex")
	c.sb.WriteString(fmt.Sprintf("  %s = and i32 %s, 255\n", ex, sh))
	nz := c.treg(tag + ".sig-nz")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i32 %s, 0\n", nz, sig))
	ns := c.treg(tag + ".sig-nstop")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp ne i32 %s, 127\n", ns, sig))
	killed := c.treg(tag + ".killed")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", killed, nz, ns))
	sc := c.treg(tag + ".sig-code")
	c.sb.WriteString(fmt.Sprintf("  %s = add i32 %s, 128\n", sc, sig))
	code := c.treg(tag + ".code")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i32 %s, i32 %s\n", code, killed, sc, ex))
	return code
}

// emitBuiltinWaitpid lowers `process.waitpid(pid, options)` -> status i64.
// The status word is decoded by decodeWaitStatus (signal deaths become
// 128+signo); a failed waitpid reports -1.
func (c *codegen) emitBuiltinWaitpid(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "waitpid: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Args) < 2 {
		return i18n.Errorf("cldvfmqx", "waitpid: needs pid, options")
	}
	pid, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	opt, err := c.marshalScalar(inst, 1, "i32")
	if err != nil {
		return err
	}
	c.decl("declare i32 @waitpid(i32, i32*, i32)")
	efn := c.errnoFnName()
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	st := c.treg("wp.st")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32, align 4\n", st))
	retSlot := c.treg("wp.retslot")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32, align 4\n", retSlot))
	loopL := c.label("wp.loop")
	doneL := c.label("wp.done")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", loopL))
	c.sb.WriteString(loopL + ":\n")
	// Zero the out-parameter BEFORE the call. libc waitpid does not write it on
	// failure (ECHILD / EINTR / bad pid), and reading it then would be a read of
	// an uninitialised alloca — which optimises to poison and, in practice, made
	// `process-waitpid` report exit code 0 for a pid that was never waited on.
	// That silently turned "wait failed" into "child exited cleanly".
	c.sb.WriteString(fmt.Sprintf("  store i32 0, i32* %s\n", st))
	ret := c.treg("wp.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @waitpid(i32 %s, i32* %s, i32 %s)\n", ret, pid, st, opt))
	c.sb.WriteString(fmt.Sprintf("  store i32 %s, i32* %s\n", ret, retSlot))
	// EINTR (a signal arrived while blocked in waitpid) is a retry, not a
	// failure: reporting -1 there would make a parent think the wait itself
	// broke. EINTR == 4 on both Linux and Darwin.
	neg := c.treg("wp.neg")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i32 %s, 0\n", neg, ret))
	ep := c.treg("wp.errp")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ep, efn))
	ev := c.treg("wp.errv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", ev, ep))
	eintr := c.treg("wp.eintr")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 4\n", eintr, ev))
	retry := c.treg("wp.retry")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", retry, neg, eintr))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", retry, loopL, doneL))
	c.sb.WriteString(doneL + ":\n")
	retLoad := c.treg("wp.retload")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", retLoad, retSlot))
	// A negative return means waitpid itself failed and st was not updated.
	// Report -1 instead of decoding whatever stale value st holds, matching the
	// process.waitpid-nohang contract and process.shell's documented `-1`.
	rext := c.treg("wp.retext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", rext, retLoad))
	fail := c.treg("wp.fail")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i64 %s, 0\n", fail, rext))
	code := c.decodeWaitStatus(st, "wp")
	ext := c.treg("wp.ext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext, code))
	res := c.treg("wp.result")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 -1, i64 %s\n", res, fail, ext))
	return c.storeResult(inst, 0, res, "i64")
}

// emitBuiltinPipe lowers `process.pipe()` -> i64, packing the two file
// descriptors as `(read_fd << 32) | write_fd` — the exact encoding
// call_stdlib.go's process-pipe produces, so the Nolang side can unpack it with
// a shift/mask pair.
//
// Needed for std/process.no's POSIX `cmd`: it creates up to three pipes this
// way (stdout, stderr, stdin), so without it every process test failed at
// "unsupported builtin process-pipe" once the platform filter stopped resolving
// `process.cmd` to its Win32 body.
func (c *codegen) emitBuiltinPipe(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "pipe: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	c.decl("declare i32 @pipe(i32*)")
	fds := c.treg("pp.fds")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca [2 x i32]\n", fds))
	ret := c.treg("pp.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @pipe(i32* %s)\n", ret, fds))
	gep0 := c.treg("pp.gep0")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr [2 x i32], [2 x i32]* %s, i64 0, i64 0\n", gep0, fds))
	fd0 := c.treg("pp.fd0")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", fd0, gep0))
	gep1 := c.treg("pp.gep1")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr [2 x i32], [2 x i32]* %s, i64 0, i64 1\n", gep1, fds))
	fd1 := c.treg("pp.fd1")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", fd1, gep1))
	ext0 := c.treg("pp.ext0")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext0, fd0))
	ext1 := c.treg("pp.ext1")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext1, fd1))
	shl := c.treg("pp.shl")
	c.sb.WriteString(fmt.Sprintf("  %s = shl i64 %s, 32\n", shl, ext0))
	pack := c.treg("pp.pack")
	c.sb.WriteString(fmt.Sprintf("  %s = or i64 %s, %s\n", pack, shl, ext1))
	return c.storeResult(inst, 0, pack, "i64")
}

// emitBuiltinWaitpidNohang lowers `process.waitpid-nohang(pid)` -> i64: -1
// while the child is still running (waitpid returns <= 0), otherwise the exit
// code. Mirrors call_stdlib.go process-waitpid-nohang, including the WNOHANG=1
// option so the poll never blocks.
func (c *codegen) emitBuiltinWaitpidNohang(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "waitpid-nohang: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Args) < 1 {
		return i18n.Errorf("kjxtslvr", "waitpid-nohang: needs pid")
	}
	pid, err := c.marshalScalar(inst, 0, "i32")
	if err != nil {
		return err
	}
	c.decl("declare i32 @waitpid(i32, i32*, i32)")
	efn := c.errnoFnName()
	c.decl(fmt.Sprintf("declare i32* @%s()", efn))
	st := c.treg("wn.st")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32, align 4\n", st))
	retSlot := c.treg("wn.retslot")
	c.sb.WriteString(fmt.Sprintf("  %s = alloca i32, align 4\n", retSlot))
	loopL := c.label("wn.loop")
	doneL := c.label("wn.done")
	c.sb.WriteString(fmt.Sprintf("  br label %%%s\n", loopL))
	c.sb.WriteString(loopL + ":\n")
	// Same reason as emitBuiltinWaitpid: on failure libc leaves st untouched, and
	// the select below only masks the result — the uninitialised load would still
	// be UB. Zero it first. Retry on EINTR (4) rather than reporting "still running".
	c.sb.WriteString(fmt.Sprintf("  store i32 0, i32* %s\n", st))
	ret := c.treg("wn.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 @waitpid(i32 %s, i32* %s, i32 1)\n", ret, pid, st))
	c.sb.WriteString(fmt.Sprintf("  store i32 %s, i32* %s\n", ret, retSlot))
	neg := c.treg("wn.neg")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp slt i32 %s, 0\n", neg, ret))
	ep := c.treg("wn.errp")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32* @%s()\n", ep, efn))
	ev := c.treg("wn.errv")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", ev, ep))
	eintr := c.treg("wn.eintr")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp eq i32 %s, 4\n", eintr, ev))
	retry := c.treg("wn.retry")
	c.sb.WriteString(fmt.Sprintf("  %s = and i1 %s, %s\n", retry, neg, eintr))
	c.sb.WriteString(fmt.Sprintf("  br i1 %s, label %%%s, label %%%s\n", retry, loopL, doneL))
	c.sb.WriteString(doneL + ":\n")
	retLoad := c.treg("wn.retload")
	c.sb.WriteString(fmt.Sprintf("  %s = load i32, i32* %s\n", retLoad, retSlot))
	rext := c.treg("wn.retext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", rext, retLoad))
	still := c.treg("wn.still")
	c.sb.WriteString(fmt.Sprintf("  %s = icmp sle i64 %s, 0\n", still, rext))
	code := c.decodeWaitStatus(st, "wn")
	cext := c.treg("wn.codeext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", cext, code))
	res := c.treg("wn.result")
	c.sb.WriteString(fmt.Sprintf("  %s = select i1 %s, i64 -1, i64 %s\n", res, still, cext))
	return c.storeResult(inst, 0, res, "i64")
}

// emitBuiltinExecShell lowers `process.exec-shell(cmd)` -> replaces the current
// process image with `sh -c cmd` via execlp(3). It returns only on failure
// (parent never sees a usable value because the child's image is replaced); the
// Nolang `spawn` uses it inside the child branch and calls exit(127) after,
// so the result is ignored. The "sh" and "-c" literals are emitted as private
// module constants.
func (c *codegen) emitBuiltinExecShell(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "exec-shell: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Args) < 1 {
		return i18n.Errorf("wigbiu9z", "exec-shell: needs a command")
	}
	cmdV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	cmdPtr := c.cstrOf(cmdV)
	if cmdPtr == "" {
		return i18n.Errorf("cotvjhmy", "exec-shell: cannot marshal command as C string")
	}
	c.global("@.mir.str.sh = private constant [3 x i8] c\"sh\\00\"")
	c.global("@.mir.str.dashc = private constant [3 x i8] c\"-c\\00\"")
	c.decl("declare i32 @execlp(i8*, i8*, ...)") // variadic
	sh := "getelementptr inbounds ([3 x i8], [3 x i8]* @.mir.str.sh, i64 0, i64 0)"
	dc := "getelementptr inbounds ([3 x i8], [3 x i8]* @.mir.str.dashc, i64 0, i64 0)"
	ret := c.treg("es.ret")
	c.sb.WriteString(fmt.Sprintf("  %s = call i32 (i8*, i8*, ...) @execlp(i8* %s, i8* %s, i8* %s, i8* %s, i8* null)\n", ret, sh, sh, dc, cmdPtr))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", cmdPtr))
	return nil
}

// emitBuiltinProcessExec lowers `process.process-exec(prog, arg)` -> i64.
//
// It replaces the current process image with `prog arg` via
// execlp(prog, prog, arg, NULL) — the exact shape the legacy LLVM backend
// emitted (build/llvm/call_stdlib.go "process-exec"). execlp(3) returns only on
// failure (errno), which the Nolang builtin reports as an i64, so the i32 result
// is sign-extended. The two NUL-terminated copies are freed before the store:
// on success the image is gone, but the allocator release must still be emitted
// for the failure path.
func (c *codegen) emitBuiltinProcessExec(inst *Inst) error {
	if targetGOOS() == "windows" {
		return c.failAbort(inst, codegenTraceID, "process-exec: unsupported on windows in func %s", c.curFuncNameForFail())
	}
	if len(inst.Args) < 2 {
		return i18n.Errorf("e7yptvje", "process-exec: needs (prog, arg)")
	}
	progV, err := c.argIndex(inst, 0)
	if err != nil {
		return err
	}
	argV, err := c.argIndex(inst, 1)
	if err != nil {
		return err
	}
	prog := c.cstrOf(progV)
	if prog == "" {
		return i18n.Errorf("td8qfehr", "process-exec: cannot marshal prog as C string")
	}
	arg := c.cstrOf(argV)
	if arg == "" {
		return i18n.Errorf("n00utq2q", "process-exec: cannot marshal arg as C string")
	}
	c.decl("declare i32 @execlp(i8*, i8*, ...)") // variadic
	ret := c.treg("pe.ret")
	c.sb.WriteString(fmt.Sprintf(
		"  %s = call i32 (i8*, i8*, ...) @execlp(i8* %s, i8* %s, i8* %s, i8* null)\n",
		ret, prog, prog, arg))
	ext := c.treg("pe.ext")
	c.sb.WriteString(fmt.Sprintf("  %s = sext i32 %s to i64\n", ext, ret))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", prog))
	c.sb.WriteString(fmt.Sprintf("  call void @nolang_free(i8* %s)\n", arg))
	return c.storeResult(inst, 0, ext, "i64")
}
