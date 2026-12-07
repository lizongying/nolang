#!/usr/bin/env python3
"""Cross-program performance A/B harness for the Nolang compiler.

Why this exists (see .agents/plans/nolang-bench-performance-parity.md §26):
a single benchmark program cannot tell a real compiler win from a code-layout
lottery. Measured on noleetcode, inlining one unrelated 38-instruction helper
moved bubble-sort by +18% without touching its code path. This harness builds a
CORPUS of independent programs with two compiler binaries, interleaves their
runs, and compares min-of-N wall time per program plus the geomean of ratios.

Usage:
    python3 scripts/perf_corpus.py --base bin/no --cand /path/to/other/no
    python3 scripts/perf_corpus.py --base bin/no                  # absolute only

Exit status is 0 unless a build/run fails; it never fails on a regression,
because a corpus run is a measurement to read, not a gate.
"""

import argparse
import glob
import math
import statistics
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Compute-heavy standalone files. Kept short on purpose: the corpus measures
# codegen quality across MANY independent layouts, not any one algorithm's
# asymptotic cost. Add a file here only when it builds and runs standalone.
DEFAULT_FILES = [
    "tests/call-heavy.no",
    "tests/crypto.no",
    "tests/sha.no",
    "tests/json.no",
    "tests/str.no",
    "tests/aes-vectors.no",
    "tests/bounds-len-loop.no",
    "tests/loop-test.no",
    "tests/std-hash.no",
    "tests/str-push.no",
    "tests/strconv.no",
    "tests/vec-struct-writeback-field.no",
    "tests/arr.no",
    "tests/arr-more.no",
    "tests/byte.no",
    "tests/chain-copy.no",
    "tests/enum-owning-str.no",
    "tests/json-more.no",
    "tests/crypto-more.no",
    "tests/sha-more.no",
    "tests/str-more.no",
    "tests/tls13-crypto.no",
    "tests/alloc-zero-init.no",
    "tests/map.no",
]


def run(cmd, **kw):
    return subprocess.run(cmd, cwd=ROOT, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT, **kw)


def build(compiler, rel, out):
    p = run([str(compiler), "build", "-o", str(out), rel])
    if p.returncode != 0:
        print(f"BUILD FAIL {compiler} {rel}:\n{p.stdout.decode(errors='replace')[-2000:]}",
              file=sys.stderr)
        return False
    return True


def elapsed(binary):
    t0 = time.perf_counter_ns()
    p = run([str(binary)], timeout=120)
    dt = time.perf_counter_ns() - t0
    if p.returncode != 0:
        raise RuntimeError(f"run failed rc={p.returncode}: "
                           f"{p.stdout.decode(errors='replace')[-1000:]}")
    return dt


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True, help="baseline compiler binary")
    ap.add_argument("--cand", help="candidate compiler binary (omit for absolute timings)")
    ap.add_argument("--reps", type=int, default=21)
    ap.add_argument("--out", default="tmp/perf-corpus")
    ap.add_argument("--files", nargs="*", help="override the curated file list")
    ap.add_argument("--pattern", help="glob pattern, e.g. 'tests/*.no'")
    args = ap.parse_args()

    if args.pattern:
        files = sorted(str(Path(p).relative_to(ROOT))
                       for p in glob.glob(str(ROOT / args.pattern)))
    elif args.files:
        files = args.files
    else:
        files = DEFAULT_FILES

    compilers = {"base": Path(args.base).resolve()}
    if args.cand:
        compilers["cand"] = Path(args.cand).resolve()

    outdir = ROOT / args.out
    outdir.mkdir(parents=True, exist_ok=True)
    bins = {}
    for tag, comp in compilers.items():
        for rel in files:
            name = Path(rel).stem
            dest = outdir / tag / f"{name}.bin"
            dest.parent.mkdir(parents=True, exist_ok=True)
            if not build(comp, rel, dest):
                return 1
            bins[(tag, rel)] = dest

    # Interleave: every repetition visits every (tag, file) pair, so drift in
    # machine load hits both compilers equally instead of favouring one.
    samples = {key: [] for key in bins}
    for _ in range(args.reps):
        for rel in files:
            for tag in compilers:
                samples[(tag, rel)].append(elapsed(bins[(tag, rel)]))

    print(f"# perf corpus: {len(files)} programs, {args.reps} interleaved reps, "
          f"min-of-N wall time\n")
    if args.cand:
        print("| program | base (ms) | cand (ms) | cand/base |")
        print("| --- | ---: | ---: | ---: |")
    else:
        print("| program | base (ms) |")
        print("| --- | ---: |")
    ratios = []
    for rel in files:
        b = min(samples[("base", rel)])
        if args.cand:
            c = min(samples[("cand", rel)])
            r = c / b
            ratios.append(r)
            print(f"| {rel} | {b/1e6:.3f} | {c/1e6:.3f} | {r:.3f}x |")
        else:
            print(f"| {rel} | {b/1e6:.3f} |")
    if ratios:
        gm = math.exp(statistics.fmean(math.log(r) for r in ratios))
        wins = sum(1 for r in ratios if r < 1.0)
        print(f"\ngeomean cand/base = **{gm:.3f}x** ({wins}/{len(ratios)} programs faster)")
        print("Read the spread too: one program moving >10% while its callee is "
              "not on its path is the layout lottery (§26.4), not a result.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
