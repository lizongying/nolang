#!/usr/bin/env bash
# ASan gate: compile each mem-safety test to LLVM IR, add the `sanitize_address`
# function attribute to every define, link with ASan, and run. This is the
# runtime ground truth for double-free / use-after-free that MIR-level probes
# can only approximate (and, for slot-reuse shapes, FALSELY report).
#
# Why the attribute injection is mandatory (scripts/asan_instrument.py):
# `clang -x ir -fsanitize=address x.ll` does NOT instrument `.ll` input — only
# libc interceptors stay active. UAF loads/stores are missed. Adding the
# attribute per define makes clang actually instrument the function bodies.
#
# With no explicit paths this covers ALL of tests/mem-safety/*.no; use
# ASAN_GATE_LIMIT=N for a quick local subset.
set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

NO="${NO:-./bin/no}"
CLANG="${CLANG:-clang}"
INSTRUMENT="scripts/asan_instrument.py"
OUT="${ASAN_GATE_OUT:-tmp/asan-gate}"
LIMIT="${ASAN_GATE_LIMIT:-}"

if [[ ! -x "$NO" ]]; then
  echo "missing compiler binary: $NO (run make no)" >&2
  exit 1
fi
if [[ ! -f "$INSTRUMENT" ]]; then
  echo "missing instrumenter: $INSTRUMENT" >&2
  exit 1
fi

mkdir -p "$OUT"

if (($# > 0)); then
  files=("$@")
else
  files=(tests/mem-safety/*.no)
fi
if [[ -n "$LIMIT" ]]; then
  if [[ ! "$LIMIT" =~ ^[1-9][0-9]*$ ]]; then
    echo "ASAN_GATE_LIMIT must be a positive integer, got: $LIMIT" >&2
    exit 1
  fi
  files=("${files[@]:0:LIMIT}")
fi

pass=0
fail=0
for f in "${files[@]}"; do
  base="$(basename "$f" .no)"
  bin="$OUT/$base.bin"
  # `no build -v -o <bin>` writes the IR as <bin>.ll (not <base>.ll).
  ll="$bin.ll"
  instr="$OUT/$base.instr.ll"

  if ! "$NO" build -v -o "$bin" "$f" >"$OUT/$base.build.log" 2>&1; then
    echo "FAIL(build) $base — see $OUT/$base.build.log"
    fail=$((fail + 1))
    continue
  fi
  # `no build -v` writes <out>.ll next to the binary.
  if [[ ! -f "$ll" ]]; then
    echo "FAIL(no-ir) $base — expected $ll"
    fail=$((fail + 1))
    continue
  fi
  if ! python3 "$INSTRUMENT" "$ll" "$instr" >"$OUT/$base.instr.log" 2>&1; then
    echo "FAIL(instrument) $base — see $OUT/$base.instr.log"
    fail=$((fail + 1))
    continue
  fi
  if ! "$CLANG" -x ir "$instr" -fsanitize=address -o "$bin" >"$OUT/$base.clang.log" 2>&1; then
    echo "FAIL(asan-link) $base — see $OUT/$base.clang.log"
    fail=$((fail + 1))
    continue
  fi
  if ASAN_OPTIONS=detect_leaks=0:abort_on_error=1 "$bin" >"$OUT/$base.run.log" 2>&1; then
    echo "PASS $base"
    pass=$((pass + 1))
  else
    echo "FAIL(run) $base — ASan report in $OUT/$base.run.log"
    fail=$((fail + 1))
  fi
done

echo "ASAN_GATE: pass=$pass fail=$fail total=$((pass + fail))"
[[ $fail -eq 0 ]]
