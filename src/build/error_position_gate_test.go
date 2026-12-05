//go:build !wasm

package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// errorPositionGateSource is the fixture for TestErrorPositionDoesNotDrift.
//
// Every probe prints a marker immediately BEFORE an operation that can fail, so
// the printed sequence is a precise trace of how far execution got. A probe that
// stops at its first failure prints exactly the markers up to that point; the
// markers after it must never appear.
//
// Capacities are deliberately larger than the lengths (cap 8 / len 2 and 3), so
// an out-of-range subscript still lands inside the ALLOCATED buffer. The bounds
// check is then the only thing that can stop it — the fixture never relies on an
// out-of-bounds read happening to hit an unreadable page.
const errorPositionGateSource = `max1 = (x i64) (out ?i64) {
    out ?= x + 1
}

; A: the bounds check fails first -> the overflow must never run
oob-then-ovf = () (out ?i64) {
    v []i64 = with-cap(8)
    v.push(1)
    v.push(2)
    print('A1')
    x ?= v[5]
    print('A2')
    y ?= max1(9223372036854775807)
    print('A3')
    out = x + y
}

; B: the overflow fails first -> the bounds check must never run
ovf-then-oob = () (out ?i64) {
    v []i64 = with-cap(8)
    v.push(1)
    v.push(2)
    print('B1')
    y ?= max1(9223372036854775807)
    print('B2')
    x ?= v[5]
    print('B3')
    out = x + y
}

; C: out-of-range subscript in a loop -> stops on the len-th iteration
loop-oob = () (out ?i64) {
    v []i64 = with-cap(8)
    v.push(10)
    v.push(20)
    v.push(30)
    s = 0
    i <- [0..6): {
        print('C{i}')
        x ?= v[i]
        s ?= s + x
    }
    out = s
}

; D: overflow in a loop -> stops on the iteration that overflows
loop-ovf = () (out ?i64) {
    n = 2305843009213693952
    i <- [0..4): {
        print('D{i}')
        n ?= n * 2
    }
    out = n
}

; E: a callee that already failed -> the next call must never run
fa = () (out ?i64) {
    print('E-a')
    out = err('A')
}

fb = () (out ?i64) {
    print('E-b')
    out = err('B')
}

no-next-call = () (out ?i64) {
    x ?= fa()
    y ?= fb()
    out = x + y
}

oob-then-ovf(): {
    ok -> print('A=ok')

    -> print('A=err')
}

ovf-then-oob(): {
    ok -> print('B=ok')

    -> print('B=err')
}

loop-oob(): {
    ok -> print('C=ok')

    -> print('C=err')
}

loop-ovf(): {
    ok -> print('D=ok')

    -> print('D=err')
}

no-next-call(): {
    ok -> print('E=ok')

    -> print('E=err')
}
`

// errorPositionGateWant is the exact stdout of errorPositionGateSource on a
// correct build. It is the whole assertion: if the failure point of any probe
// moves, a marker appears or disappears and the string comparison fails.
//
//	A1 -> A=err                 (v[5] out of range at len 2)
//	B1 -> B=err                 (i64 overflow at max)
//	C0..C3 -> C=err             (i = 3 is the first index >= len 3)
//	D0 D1 -> D=err              (2^62 * 2 overflows on the 2nd iteration)
//	E-a -> E=err                (fb() never runs after fa() failed)
const errorPositionGateWant = `A1
A=err
B1
B=err
C0
C1
C2
C3
C=err
D0
D1
D=err
E-a
E=err
`

// TestErrorPositionDoesNotDrift pins WHERE a failing operation is reported.
//
// The rule being defended: if `a`, `b`, `c` are three operations that can each
// fail, a program that fails at `a` must keep failing at `a`. An optimisation is
// allowed to make the check cheaper, to sink it into a cold block, to prove it
// away when the index is provably in range — but it must never let execution
// reach `b` (or `c`) before the error surfaces, and it must never delete the
// error entirely.
//
// This is a real failure mode, not a hypothetical: every backend optimisation
// that touches control flow around a check — hoisting a load above it, folding
// the comparison, sinking the err-arm, reordering two checks — can silently
// change which operation reports first. The output would stay "an error", which
// no exit-code test can distinguish, while the user-visible diagnostic moves to
// a line that did not actually fail.
//
// The matrix runs the same fixture under every optimisation knob that can move
// code: the MIR optimiser (off / 1 / 3) and the LLVM level (-O0 / -O2 / -O3).
// Every configuration must produce byte-identical output. That is the point —
// the gate is not "does it still fail", it is "does it still fail in the same
// place".
func TestErrorPositionDoesNotDrift(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}

	configs := []struct {
		name string
		env  map[string]string
	}{
		{"default", nil},
		{"mir-opt-1", map[string]string{"NOLANG_MIR_OPT": "1"}},
		{"mir-opt-3", map[string]string{"NOLANG_MIR_OPT": "3"}},
		{"llvm-O0", map[string]string{"NOLANG_OPT_LEVEL": "-O0"}},
		{"llvm-O3", map[string]string{"NOLANG_OPT_LEVEL": "-O3"}},
	}

	ws := t.TempDir()
	main := filepath.Join(ws, "gate.no")
	if err := os.WriteFile(main, []byte(errorPositionGateSource), 0o644); err != nil {
		t.Fatal(err)
	}

	// The AST cache is content-addressed, so a stale entry from a different
	// configuration would silently reuse the other config's tree. Off for the
	// whole matrix.
	t.Setenv("NOLANG_AST_CACHE_OFF", "1")

	for _, c := range configs {
		t.Run(c.name, func(t *testing.T) {
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			// Unset the knobs this config does not set, so a previous subtest's
			// value cannot leak through the process environment.
			for _, k := range []string{"NOLANG_MIR_OPT", "NOLANG_OPT_LEVEL"} {
				if _, ok := c.env[k]; !ok {
					t.Setenv(k, "")
				}
			}

			bin := filepath.Join(ws, "gate-"+c.name+".bin")
			if _, err := BuildFile(main, BuildOptions{CC: "clang", Output: bin}); err != nil {
				t.Fatalf("BuildFile failed: %v", err)
			}
			out, err := exec.Command(bin).CombinedOutput()
			if err != nil {
				t.Fatalf("running %s: %v\n%s", bin, err, out)
			}
			if got := string(out); got != errorPositionGateWant {
				t.Fatalf("error position drifted under %s.\nwant:\n%s\ngot:\n%s",
					c.name, errorPositionGateWant, got)
			}
		})
	}
}

// TestUnsafeMovesOnlyTheBoundsCheck pins the SCOPE of `-unsafe`, which is the
// other half of "the error position must not move": an opt-in escape hatch is
// allowed to move a position, but only the documented one.
//
// `-unsafe` removes the range comparisons and nothing else. So on the same
// fixture:
//
//   - A (bounds first) must now get PAST the subscript and die on the overflow
//     that follows — A2 appears, and the probe still ends in err.
//   - B (overflow first) must be unchanged: the overflow is not a bounds check.
//   - C (loop bounds) must run all six iterations and succeed.
//   - D (loop overflow) must be unchanged.
//   - E (callee error) must be unchanged.
//
// This is also the regression test for the dead-switch bug: `-unsafe` used to
// stop at a Transpiler field, so `no build -unsafe` emitted IR byte-identical to
// a plain build and this fixture printed the default output. The A2 marker is
// exactly what that bug made disappear.
func TestUnsafeMovesOnlyTheBoundsCheck(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}

	ws := t.TempDir()
	main := filepath.Join(ws, "gate.no")
	if err := os.WriteFile(main, []byte(errorPositionGateSource), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOLANG_AST_CACHE_OFF", "1")
	t.Setenv("NOLANG_MIR_OPT", "")
	t.Setenv("NOLANG_OPT_LEVEL", "")

	bin := filepath.Join(ws, "gate-unsafe.bin")
	if _, err := BuildFile(main, BuildOptions{CC: "clang", Output: bin, NoBoundsCheck: true}); err != nil {
		t.Fatalf("BuildFile -unsafe failed: %v", err)
	}
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("running %s: %v\n%s", bin, err, out)
	}

	const want = `A1
A2
A=err
B1
B=err
C0
C1
C2
C3
C4
C5
C=ok
D0
D1
D=err
E-a
E=err
`
	if got := string(out); got != want {
		t.Fatalf("-unsafe changed more than the bounds checks.\nwant:\n%s\ngot:\n%s", want, got)
	}
	// Explicitly assert the marker the dead-switch bug used to swallow, so a
	// future regression names itself instead of just diffing two blobs.
	if !strings.Contains(string(out), "A2") {
		t.Fatalf("-unsafe did not elide the bounds check: A2 missing, `x ?= v[5]` still failed")
	}
	if !strings.Contains(string(out), "A=err") {
		t.Fatalf("-unsafe elided the OVERFLOW check too: A did not fail at max1()")
	}
}
