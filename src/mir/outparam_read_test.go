package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// The gate under test: a callee that reads a writable out-parameter before
// writing any part of it depends on the caller's stored value, so it MUST get a
// borrowed slot. When the call site cannot lend one (destination of a different
// type, or the destination is also an argument) lowering used to fall back to a
// zeroed %cres plus copy-back, which silently changed the meaning of the
// program: the callee read a blank slot and then overwrote the caller's value
// with its no-op result. Measured before the gate:
//
//	g = () (r []byte) { n = r.len(); r = with-cap-len(n, n) }
//	src []byte = [1,2,3,4]
//	src = g()        -> len 4   (borrowed)
//	o ?[]byte = g()  -> len 0   (fallback: r saw a zeroed temp)
//
// These cases pin BOTH directions, so the gate cannot rot into "always on"
// (which would reject working code) or "always off" (which would ship the
// silently-wrong program).

// readsOutBeforeWriteSrc: `peek` reads its out-parameter first; `derive` writes
// the whole value before reading it. The second is the control that proves the
// analysis looks at the callee body instead of flagging every out-parameter.
const readsOutBeforeWriteSrc = `peek = () (r []byte) {
    n = r.len()
    r = with-cap-len(n, n)
}

derive = () (r []byte) {
    r = with-cap-len(2, 2)
    n = r.len()
    r = with-cap-len(n, n)
}
`

// outParamDiagKinds returns the kinds of every lower diagnostic mentioning name.
func outParamDiagKinds(diags []LowerDiag) []string {
	var out []string
	for _, d := range diags {
		if d.Kind == "outparam" {
			out = append(out, d.Msg)
		}
	}
	return out
}

func lowerSrcForDiag(t *testing.T, src string) []LowerDiag {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	pkg := parser.ASTToHIR(prog)
	if pkg == nil {
		t.Fatal("ASTToHIR returned nil")
	}
	_, _, diags := LowerHIR(pkg, nil)
	return diags
}

// TestOutParamReadDifferentTargetTypeFails pins the case the gate exists for:
// an existing destination of a different type cannot be borrowed.
func TestOutParamReadDifferentTargetTypeFails(t *testing.T) {
	src := readsOutBeforeWriteSrc + `
o ?[]byte = nil
o = peek()
print(o.len())
`
	diags := outParamDiagKinds(lowerSrcForDiag(t, src))
	if len(diags) == 0 {
		t.Fatal("no outparam diagnostic: `o ?[]byte = peek()` must be refused, " +
			"because the callee would read a zeroed temporary instead of o's value")
	}
	if !strings.Contains(diags[0], "peek") {
		t.Errorf("diagnostic does not name the callee: %q", diags[0])
	}
}

// TestOutParamReadAliasedTargetFails pins `z = f(z)`: same type, still no borrow.
func TestOutParamReadAliasedTargetFails(t *testing.T) {
	src := `taker = (x []byte) (r []byte) {
    n = r.len()
    r = with-cap-len(n, n)
}

src []byte = [1, 2, 3, 4]
src = taker(src)
print(src.len())
`
	diags := outParamDiagKinds(lowerSrcForDiag(t, src))
	if len(diags) == 0 {
		t.Fatal("no outparam diagnostic: `src = taker(src)` must be refused, " +
			"because the slot cannot be lent while it is also an argument")
	}
}

// TestOutParamReadBorrowedSucceeds is the negative control: the ordinary
// lend-the-slot call must stay legal, and a callee that writes before reading
// must stay legal on every path.
func TestOutParamReadBorrowedSucceeds(t *testing.T) {
	src := readsOutBeforeWriteSrc + `
src []byte = [1, 2, 3, 4]
src = peek()
print(src.len())
dst []byte = [1, 2]
dst = derive()
print(dst.len())
`
	if diags := outParamDiagKinds(lowerSrcForDiag(t, src)); len(diags) > 0 {
		t.Fatalf("unexpected outparam diagnostic: %q", diags[0])
	}
}

// The tests below pin the three judgements that decide "does this read really
// depend on the caller's stored value". Each pair uses the SAME call site
// (alias: `d = f(d)`, which can never lend), so the only variable is the
// callee's body — a test can therefore only pass by analysing that body.

// TestOutParamReadFixedArrayElementAllowed pins the `fixed` judgement: a
// `[N]T` result parameter lives entirely inside the slot, so reading an element
// of the zeroed temporary yields a plain zero instead of dereferencing a null
// buffer. The place-match store below reads the element before storing it, and
// std code (blake2.b, argon2.blake-g) is written exactly this way.
func TestOutParamReadFixedArrayElementAllowed(t *testing.T) {
	src := `bump = (x [16]u32) (h [16]u32) {
    h[0]: {
        ok -> it = x[0]
        -> _
    }
    n = h[0]
    h[1]: {
        ok -> it = n
        -> _
    }
}

d [16]u32
d = bump(d)
print(d[0])
`
	if diags := outParamDiagKinds(lowerSrcForDiag(t, src)); len(diags) > 0 {
		t.Fatalf("unexpected outparam diagnostic: %q\nfixed-size array elements live "+
			"in the slot, so an element read on a zeroed temporary is a plain zero", diags[0])
	}
}

// TestOutParamReadSliceElementFails is the fixed-array control: the identical
// body over a slice must be refused, because `h[0]` on an unbuilt slice needs
// the caller's buffer, not a zero.
func TestOutParamReadSliceElementFails(t *testing.T) {
	src := `bump-s = (x []u32) (h []u32) {
    h[0]: {
        ok -> it = x[0]
        -> _
    }
    n = h[0]
    h[1]: {
        ok -> it = n
        -> _
    }
}

d []u32 = with-len(16)
d = bump-s(d)
print(d[0])
`
	if diags := outParamDiagKinds(lowerSrcForDiag(t, src)); len(diags) == 0 {
		t.Fatal("no outparam diagnostic: an element read on an unbuilt slice needs the " +
			"caller's buffer, so the slot really does have to be lent")
	}
}

// TestOutParamReadBranchMergeFails pins the intersection rule: a result
// parameter assigned on only one path is NOT defined after the merge, so a
// later read can still see the caller's zero.
func TestOutParamReadBranchMergeFails(t *testing.T) {
	src := `half = (x []byte) (r []byte) {
    x.len() > 0 -> {
        r = with-cap-len(1, 1)
    }
    n = r.len()
    r = with-cap-len(n, n)
}

src []byte = [1, 2, 3]
src = half(src)
print(src.len())
`
	if diags := outParamDiagKinds(lowerSrcForDiag(t, src)); len(diags) == 0 {
		t.Fatal("no outparam diagnostic: `r` is assigned on the then-path only, so the " +
			"read after the merge may still see the caller's zero")
	}
}

// TestOutParamReadBranchMergeBothSucceeds is the merge control: once BOTH
// surviving paths assign the whole value, the read is callee-internal.
//
// It doubles as the regression test for the catch-all arm: the parser desugars
// `-> { }` into `if 1 { }` (parser/lowering.go), and treating that like a real
// two-way branch intersected its assignment with a dead path, so this very
// shape was refused as read-before-write while it is in fact built first.
func TestOutParamReadBranchMergeBothSucceeds(t *testing.T) {
	src := `both = (x []byte) (r []byte) {
    {
        x.len() > 0 -> {
            r = with-cap-len(1, 1)
        }

        -> {
            r = with-cap-len(2, 2)
        }
    }
    n = r.len()
    r = with-cap-len(n, n)
}

src []byte = [1, 2, 3]
src = both(src)
print(src.len())
`
	if diags := outParamDiagKinds(lowerSrcForDiag(t, src)); len(diags) > 0 {
		t.Fatalf("unexpected outparam diagnostic: %q\nboth branches assign r, so the "+
			"read after the merge is entirely callee-internal", diags[0])
	}
}

// TestOutParamReadFieldStoreThenReadAllowed pins the `fields` judgement: the
// first statement addresses `r.n` (a store), so the later `r.n` read takes a
// value the callee itself wrote. This is `from-i64` / `div-mod` in std, and it
// is what keeps the gate from rejecting `out.sign = -1` as its first line.
func TestOutParamReadFieldStoreThenReadAllowed(t *testing.T) {
	src := `box {
    n i64
    m i64
}

peek-field = (b box) (r box) {
    r.n = b.n
    m = r.n
    r.m = m
}

d box
d = peek-field(d)
print(d.n)
`
	if diags := outParamDiagKinds(lowerSrcForDiag(t, src)); len(diags) > 0 {
		t.Fatalf("unexpected outparam diagnostic: %q\nthe field is stored before it is "+
			"read, so the read comes from the callee's own write", diags[0])
	}
}
