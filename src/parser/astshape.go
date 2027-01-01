package parser

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"reflect"
	"sync"
)

// ASTShapeFingerprint is a structural fingerprint of the AST type graph that
// gob actually serializes (parser.Program + every concrete node type in
// gobNodeTypes). It hashes exported field NAMES and TYPE structure only —
// never values — computed by a reflect walk with a recursion guard.
//
// Purpose: closing the last silent-staleness window of the Tier-0 std AST
// blob. The blob's other two stamps (Config = parse config fingerprint;
// StdKey = full source hash) both fail only when the GENERATOR re-runs, which
// is decided by the build. If a parser source change lands while `make gen`
// is skipped (mtime lies: cp, interrupted runs), a binary can relink with a
// blob baked by the OLD parser: Config and StdKey then match each other (both
// stale-consistent) and a structurally changed gob graph silently decodes
// missing fields as zero values. The shape stamp is computed from the CURRENT
// binary's own types at load time, so any structural drift is rejected loudly.
//
// Cost: one reflect walk over a few hundred node types per process,
// memoized by sync.Once (sub-millisecond).
var (
	astShapeOnce  sync.Once
	astShapeValue string
)

func ASTShapeFingerprint() string {
	astShapeOnce.Do(func() {
		h := sha256.New()
		seen := make(map[reflect.Type]bool)
		seeds := []reflect.Type{
			reflect.TypeOf(&Program{}),
			reflect.TypeOf(CachedProgram{}),
		}
		for _, n := range gobNodeTypes {
			seeds = append(seeds, reflect.TypeOf(n))
		}
		for _, t := range seeds {
			writeASTShape(h, t, seen)
		}
		astShapeValue = hex.EncodeToString(h.Sum(nil))
	})
	return astShapeValue
}

// writeASTShape appends a canonical structural encoding of t to h. Struct
// bodies recurse over EXPORTED fields only (gob serializes exported fields,
// matched by name at decode time, so an unexported field cannot change what a
// blob restores and must not trigger false staleness). Interface-typed fields
// record the interface identity; the concrete types behind them are covered
// by the seed list (every gob-registered node type is a root of the walk).
func writeASTShape(h io.Writer, t reflect.Type, seen map[reflect.Type]bool) {
	switch t.Kind() {
	case reflect.Pointer:
		h.Write([]byte("*"))
		writeASTShape(h, t.Elem(), seen)
	case reflect.Slice:
		h.Write([]byte("[]"))
		writeASTShape(h, t.Elem(), seen)
	case reflect.Array:
		fmt.Fprintf(h, "[%d]", t.Len())
		writeASTShape(h, t.Elem(), seen)
	case reflect.Map:
		h.Write([]byte("map["))
		writeASTShape(h, t.Key(), seen)
		h.Write([]byte("]"))
		writeASTShape(h, t.Elem(), seen)
	case reflect.Interface, reflect.Chan, reflect.Func:
		// Interface: identity only; concrete implementations are walked as
		// seeds. Chan/Func: signature identity is enough.
		fmt.Fprintf(h, "%s;", t.String())
	case reflect.Struct:
		if seen[t] {
			fmt.Fprintf(h, "rec:%s;", t.String())
			return
		}
		seen[t] = true
		fmt.Fprintf(h, "struct %s{", t.String())
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" || f.Tag.Get("gob") == "-" {
				continue // unexported / gob-excluded: never serialized
			}
			fmt.Fprintf(h, "%s:", f.Name)
			writeASTShape(h, f.Type, seen)
			h.Write([]byte(";"))
		}
		h.Write([]byte("}"))
	default:
		fmt.Fprintf(h, "%s;", t.String()) // basic kinds: string, int, bool, ...
	}
}
