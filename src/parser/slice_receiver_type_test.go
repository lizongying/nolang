package parser

// R4 regression: `buf[a..b).to-str()` used to silently bind no `it` in a
// value-position match and return ''. Two independent causes:
//   1. resolveReceiverType had no *SliceExpression case, so the method's ?str
//      return was never inferred.
//   2. returnTypeFromCallExpr converted EVERY `[`-prefixed receiver to
//      `hashmap-K-V`, including `[]T` (slice) and `[N]T` (array). `[]byte`
//      became `hashmap--byte` and "[]byte.to-str" was never found.
// Fixing only (1) leaves (2) masking it, so both are pinned here.

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

func TestSliceReceiverTypeInference(t *testing.T) {
	src := `
buf []byte = 'abcdef'.to-bytes()
x = buf[1..4).to-str(): {
    ok -> it
    -> 'FALLBACK'
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if prog == nil || len(p.Errors()) > 0 {
		t.Fatalf("parse failed: %v", p.Errors())
	}

	// A parser-only test has no std blob; inject the signatures that the
	// real build gets from src/std/byte.no and src/std/arr.no.
	if p.funcSignatures == nil {
		p.funcSignatures = map[string][]string{}
	}
	p.funcSignatures["[]byte.to-str"] = []string{"?str"}
	p.funcSignatures["[4]byte.to-str"] = []string{"str"}

	var sliceRecv *SliceExpression
	var toStrCall *CallExpression
	WalkProgramNodes(prog, func(n Node) {
		ce, ok := n.(*CallExpression)
		if !ok {
			return
		}
		de, ok := ce.Function.(*DotExpression)
		if !ok || de.Property != "to-str" {
			return
		}
		if se, ok := de.Receiver.(*SliceExpression); ok {
			sliceRecv, toStrCall = se, ce
		}
	})
	if sliceRecv == nil || toStrCall == nil {
		t.Fatal("slice receiver `buf[1..4).to-str()` not found in AST")
	}

	// Cause (1): SliceExpression resolves to the sliced container's type.
	if got := p.resolveReceiverType(sliceRecv); got != "[]byte" {
		t.Fatalf("resolveReceiverType(slice) = %q, want []byte", got)
	}

	// Cause (2): []T must NOT be rewritten to hashmap--T.
	if got := p.returnTypeFromCallExpr(toStrCall); got != "?str" {
		t.Fatalf("returnTypeFromCallExpr(slice.to-str) = %q, want ?str", got)
	}
}

func TestArrayReceiverNotMistakenForMap(t *testing.T) {
	// A fixed array's `[N]T` also starts with `[` but must stay as-is:
	// turning it into `hashmap-4-byte` loses `[4]byte.to-str`.
	src := `
arr [4]byte
y = arr[0..2).to-str()
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if prog == nil || len(p.Errors()) > 0 {
		t.Fatalf("parse failed: %v", p.Errors())
	}
	if p.funcSignatures == nil {
		p.funcSignatures = map[string][]string{}
	}
	p.funcSignatures["[4]byte.to-str"] = []string{"str"}

	var call *CallExpression
	WalkProgramNodes(prog, func(n Node) {
		ce, ok := n.(*CallExpression)
		if !ok {
			return
		}
		if de, ok := ce.Function.(*DotExpression); ok && de.Property == "to-str" {
			if _, ok := de.Receiver.(*SliceExpression); ok {
				call = ce
			}
		}
	})
	if call == nil {
		t.Fatal("array slice receiver call not found in AST")
	}
	if got := p.returnTypeFromCallExpr(call); got != "str" {
		t.Fatalf("returnTypeFromCallExpr([4]byte slice .to-str) = %q, want str", got)
	}
}
