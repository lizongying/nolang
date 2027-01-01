package main

import (
	"fmt"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// cacheCommand implements `no cache` — management of the on-disk user AST
// cache (~/.cache/nolang/ast, overridable via $NOLANG_AST_CACHE_DIR).
//
// Why this exists: the cache key is
//
//	sha256(parse-time salt ‖ SrcSigKey ‖ source content)
//
// (parser.UserASTCache.KeyFor), the salt carries checker.StdSigKey, and
// SrcSigKey is the same content signature of every file listed in
// src/hash.noml (the std library AND the compiler's own sources; see
// build.(*Transpiler).astCacheSalt). So a `no` built via `make` re-keys
// itself whenever the compiler or std changes: old blobs stop being hit
// automatically, and no manual cleaning is required. `no cache clear` is only
// an escape hatch (hand-rolled binaries, entries written by a compiler that
// predates SrcSigKey); `no cache stat` shows what is on disk.
func cacheCommand(args []string) {
	sub := "help"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "stat":
		if parser.UserASTCacheOff() {
			fmt.Println(i18n.P("evesyggh", "AST cache: disabled (NOLANG_AST_CACHE_OFF is set)"))
			return
		}
		st := parser.UserASTCacheStats()
		fmt.Printf(i18n.P("icfe5o5a", "AST cache directory: %s\n"), st.Dir)
		fmt.Printf(i18n.P("82hkddyo", "Entries: %d\n"), st.Entries)
		fmt.Printf(i18n.P("u9kq06kz", "Total size: %d bytes\n"), st.Bytes)
		fmt.Printf(i18n.P("6709xe69", "Source signature (SrcSigKey): %s\n"), parser.SrcSigKey)
	case "clear":
		n, err := parser.UserASTCacheClear()
		if err != nil {
			fmt.Printf(i18n.P("fftzl9dl", "clear failed: %v\n"), err)
			return
		}
		fmt.Printf(i18n.P("6m53s6q8", "Removed %d cache entries.\n"), n)
	default:
		fmt.Println(i18n.P("ksvya88a", "Usage: no cache <stat|clear>"))
		fmt.Println(i18n.P("t2fwnrfi", "  stat   show cache location, entry count, size and source signature"))
		fmt.Println(i18n.P("e7xfrsz0", "  clear  remove all cached AST blobs (escape hatch for suspected stale entries)"))
		fmt.Println(i18n.P("t8440cno", "Env: NOLANG_AST_CACHE_OFF=1 disables the cache; NOLANG_AST_CACHE_DIR overrides the directory."))
		fmt.Println(i18n.P("gskcg79t", "Note: the cache key carries the whole-source signature (SrcSigKey) — any compiler/std source change re-keys everything automatically."))
	}
}
