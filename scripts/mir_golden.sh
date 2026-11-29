#!/usr/bin/env bash
# MIR behavioural-golden freeze / compare.
#
# WHY THIS EXISTS
# ---------------
# `MATCH` / `DIVERGE` / `MIR_GAP` (see scripts/mir_sweep_fast.sh) derive *all* of
# their information from a second backend: the run of the same file under
# NOLANG_MIR=0 (legacy). Once the legacy backend (src/build/llvm/) is deleted
# that comparison becomes impossible, and with it the only automatic detector for
# the DIVERGE class — two backends both exiting 0 while producing DIFFERENT
# output. That class is not hypothetical: §13.3.13 #77 (platform-variant
# filtering in script mode) was exactly a DIVERGE-class bug, invisible to a
# single-backend "did it exit 0?" scan.
#
# So before removing legacy we freeze its behaviour into a compact fingerprint
# file, and afterwards compare the remaining backend against that frozen file.
#
# FINGERPRINT
# -----------
# One TSV line per corpus file:  <rc> <sha256-of-stdout> <path>
# stdout only — the hash must be stable, and stderr embeds temp paths that
# differ every run. rc is kept because a "golden ok -> now fails" transition
# (the REGRESS bucket) is the post-deletion analogue of MIR_GAP.
#
# WHAT rc=124 MEANS — and why the timeout is 300s, not 90s
# -------------------------------------------------------
# 124 is "the harness's own alarm fired", i.e. "no verdict". It is NOT a
# property of the file. Three very different things land there:
#   (a) genuine infinite loop        -> 124 at ANY timeout. The corpus used to
#       carry one on purpose: tests/for2.no was `{} (true)`. It has since
#       been commented out (2026-09-22) — deliberately, and it should stay out:
#       a file that stalls for the full 300s on EVERY sweep is a real cost, and
#       the alarm only bounds the damage, it does not remove it. If this class
#       ever needs a marker again, put it somewhere the corpus sweep does not
#       walk (tests/ is swept wholesale) or cover it with a unit test.
#   (b) slow-but-finite compile      -> 124 only below its cost
#   (c) contention                  -> 124 when -P parallelism starves the box
# (c) is not hypothetical, it is measured: tests/parse-min.no takes
# 32.9s / rc=0 run alone, yet recorded **124** in the frozen mir-baseline
# because the sweep runs 8 builds at once and LLVM opt is CPU-bound. Its
# fingerprint hash is the empty-stdout hash, which is the tell: a program
# that prints instantly never got to run.
#
# The consequence is worse than a wrong number: a file that times out cannot
# report a *behaviour* regression. The two json/parse cases compile in
# 111-120s and then FAIL AT RUNTIME (rc=1) — invisible as long as they sit
# above the cap, visible the moment they sit below it. So the cap is set at
# 300s and the job count lowered: the oracle exists to be accurate, and it is
# run by hand after backend changes, not in a loop.
#   MIR_GOLDEN_TIMEOUT=<sec>   (default 300) raise to separate (b) from (a)
#   MIR_GOLDEN_JOBS=<n>        (default 4)   lower to reduce (c)
#   MIR_GOLDEN_GLOB=<glob>     (default '*.no') run ONLY a subset of the corpus.
#
#     MIR_GOLDEN_GLOB='test-str*.no' GOLDEN=tests/golden/mir-baseline.tsv scripts/mir_golden.sh
#
#   The subset flag exists because a full pass costs minutes, and cost is the
#   only reason this oracle ever gets skipped. Comparing only the files your
#   change could plausibly touch turns it into a seconds-scale check you will
#   actually run. It is a FILTER, not a different oracle: the golden is still
#   the same file, the buckets mean the same thing, and files outside the glob
#   are simply not reported (they are not "SAME", they are unmeasured). Do the
#   full pass before declaring a change neutral.
#
# USAGE
#   GOLDEN=tests/golden/mir-baseline.tsv GOLDEN_MIR=default scripts/mir_golden.sh -update
#   GOLDEN=tests/golden/mir-baseline.tsv scripts/mir_golden.sh
#
# ⚠️ The -update line used to read `scripts/mir_golden.sh -update mir-baseline.tsv`.
# That was WRONG and dangerous: there is no positional argument — the path comes
# from $GOLDEN only — so the trailing `mir-baseline.tsv` was silently ignored and
# $GOLDEN fell back to its default, legacy-baseline.tsv. Following the documented
# command would therefore OVERWRITE the semantic oracle with a default-backend
# capture, and (because the label is derived from the basename) that file would
# then describe itself as a legacy capture while holding MIR output. Fixed here,
# and closed off by the "never -update a *legacy* golden" guard below.
#
# legacy-baseline.tsv can NO LONGER be regenerated (see the guards below) — it is
# a historical artefact, and that is the point of keeping it.
#
# Two goldens are worth keeping:
#   tests/golden/legacy-baseline.tsv  (GOLDEN_MIR=0)
#       what the pure legacy backend computes. The SEMANTIC oracle. Frozen
#       2026-09-16, before src/build/llvm/ was deleted — NOT regenerable (see
#       the -update guard). Beware: the
#       legacy backend is broken on ~19% of the corpus (it cannot even compile
#       `print(1+2)` — the `%addopt.final` option-not-unwrapped bug), so its
#       rc!=0 entries mean "no reference available here", not "expected failure".
#   tests/golden/mir-baseline.tsv     (GOLDEN_MIR=default)
#       what the default backend computes TODAY. The REGRESSION oracle: after
#       the legacy deletion this is the only thing that can tell you a change
#       made output worse.
#
# The compare mode is the replacement for the second backend in the sweep: it is
# always run with whatever `no` builds today (no NOLANG_MIR forced), so it keeps
# working after the legacy path is gone.
# Toolchain: put the project's LLVM (Homebrew) FIRST and otherwise INHERIT PATH.
#
# WHY not "/usr/bin:...": /usr/bin/clang can be older than the macOS SDK on the
# box (the MEASURED FAILURE block in mir_golden.sh records clang 17 + SDK 27),
# and forcing it to the front is exactly what produced
#   ld: tapi error: malformed file ... unknown architecture arm64e.x1-macos
# An explicit Homebrew LLVM is the toolchain this project builds against, so it
# wins; when it is absent PATH is left untouched.
if [ -d /opt/homebrew/opt/llvm/bin ]; then
  export PATH="/opt/homebrew/opt/llvm/bin:$PATH"
fi
cd /Users/lizongying/IdeaProjects/no || exit 1

NO=${NO:-./bin/no}
GOLDEN=${GOLDEN:-tests/golden/legacy-baseline.tsv}
GOLDEN_MIR=${GOLDEN_MIR:-0}
# GOLDEN_OUT: where `-update` WRITES. Defaults to $GOLDEN (overwrite in place).
#
# Set it to a scratch path to stage a re-freeze instead of applying it:
#
#   GOLDEN_OUT=/tmp/mir-baseline.candidate.tsv GOLDEN_MIR=default \
#     GOLDEN=tests/golden/mir-baseline.tsv scripts/mir_golden.sh -update
#   diff tests/golden/mir-baseline.tsv /tmp/mir-baseline.candidate.tsv
#
# WHY: a re-freeze is the one operation here that destroys evidence — it
# replaces "what the backend used to compute" with "what it computes now", so
# any regression baked in by the change being measured becomes invisible
# forever. Staging it makes the diff reviewable before it lands, and costs one
# extra command.
GOLDEN_OUT=${GOLDEN_OUT:-$GOLDEN}
WORKDIR=/tmp/mir_golden
# 300s, not 90s: see the "WHAT rc=124 MEANS" block above. At 90s the three
# json/parse files never yield a verdict, so their rc=1 runtime failure (the
# thing a regression oracle exists to catch) is structurally unobservable.
TMO=${MIR_GOLDEN_TIMEOUT:-300}
JOBS=${MIR_GOLDEN_JOBS:-4}
GLOB=${MIR_GOLDEN_GLOB:-'*.no'}
# Files whose stdout is legitimately NONDETERMINISTIC, so a hash mismatch is
# not evidence of a regression. They are reported as UNSTABLE rather than
# DIVERGE: DIVERGE must stay a clean signal, and an entry that can never match
# would otherwise print on every single run and train the reader to ignore it.
#
# Each entry needs a REASON, or the list becomes a place to hide breakage.
#
# CURRENT ENTRIES (both added 2026-11-28; see docs §119／§131／§133):
#
#   tests/number.no
#     Prints `'abc'.to-i64()` — the integer value of a string literal's
#     ADDRESS (tests/number.no:171), so one stdout line varies run to run
#     (~4.3e9). Inherent to the program, not a defect. Tracker: docs
#     Residual ⑪ (§119 measured it: 17/17 runs differ, exactly one line).
#     No upstream bug id exists yet; do NOT invent one.
#   tests/number-3.no
#     Same family: prints `some(<address>)` on three lines (17/17 runs differ).
#     Tracker: same Residual ⑪.
#
# The list used to be EMPTY, deliberately. It was introduced (round 42) with
# exactly one entry:
#
#   tests/mem-safety/str-concat-leak.no
#     #85: printed 0..775 MB of garbage with rc=0, because `print('item' +
#     i.to-str())` in a count-for lowered the concat's right operand to `undef`
#     (byte count varied run to run, so the hash could not be frozen). The note
#     here said "Remove it once #85 is fixed."
#
# Round 43 added the loadVal guard, so the file now FAILS TO COMPILE (rc=1,
# deterministic, empty stdout) instead of printing an unpredictable amount of
# rubbish. Its fingerprint is therefore freezable again and the entry has been
# removed. Keep it that way: should the guard ever be reverted, the hash
# mismatch that reappears is a CORRECT DIVERGE signal for a real bug — not
# noise to be suppressed.
#
# What changed on 2026-11-28: Residual ⑪ was closed on the L4 side (§131 added
# `L4_UNSTABLE`), and leaving THIS list empty meant every mir-golden compare
# printed a permanent DIVERGE=2 (`number*.no`) — the exact failure mode this
# mechanism exists to prevent. Hence the same two files are now listed here.
#
# Only keep an entry while ALL of these hold: (a) a concrete reason is written
# above; (b) it has a tracker reference — a bug number OR a docs residual that
# names it; (c) the nondeterminism is *inherent* to the program, not a symptom
# of a defect; (d) the file's rc=0 hash genuinely cannot match the golden.
# If a fix makes the output deterministic, remove the entry — the returning
# DIVERGE would then be a correct signal.
UNSTABLE=${MIR_GOLDEN_UNSTABLE-"tests/number.no tests/number-3.no"}
MODE="compare"
[ "$1" = "-update" ] && MODE="update"

# GUARD: never re-freeze the legacy oracle from a machine that has no legacy
# backend. `src/build/llvm/` is deleted, so `NOLANG_MIR=0` is now a hard error
# — an `-update` with GOLDEN_MIR=0 would write a "capture" in which every one
# of the 422 files exits non-zero, silently destroying the only record of what
# legacy actually computed (the SEMANTIC oracle) and leaving a file that looks
# like a legitimate baseline. There is no override on purpose: if the legacy
# backend is ever reinstated, that change should also remove this guard.
if [ "$MODE" = "update" ] && [ "$GOLDEN_MIR" != "default" ]; then
  echo "ERROR: refusing to re-freeze a non-default oracle (GOLDEN_MIR=$GOLDEN_MIR)." >&2
  echo "       The legacy backend (NOLANG_MIR=0) no longer exists and is a hard" >&2
  echo "       error, so this capture would be all-fail garbage. The existing" >&2
  echo "       legacy-baseline.tsv is a historical artefact — keep it read-only." >&2
  echo "       To capture the CURRENT backend use: GOLDEN_MIR=default $0 -update <file>" >&2
  exit 2
fi

# GUARD 2: never -update a file whose NAME says "legacy", whatever GOLDEN_MIR is.
# The guard above only blocks `GOLDEN_MIR=0`. A plain
# `GOLDEN_MIR=default scripts/mir_golden.sh -update` with $GOLDEN left at its
# default would still land on legacy-baseline.tsv and overwrite the semantic
# oracle with a *default-backend* capture — worse than the case above, because
# the file is then mislabelled as a legacy capture (the label is derived from the
# basename, see the compare mode) and every later semantic comparison becomes
# self-referential. The name is the only marker of intent we have; honour it.
# Checked against the DESTINATION too (see GOLDEN_OUT): staging a capture into
# /tmp/legacy-whatever.tsv is the same mistake wearing a different path.
for _dst in "$GOLDEN" "$GOLDEN_OUT"; do
  case "$(basename "$_dst")" in
    *legacy*)
      echo "ERROR: refusing to overwrite '$_dst' — its name marks it as the" >&2
      echo "       captured LEGACY backend, which can no longer be produced." >&2
      echo "       Capture the current backend into mir-baseline.tsv instead:" >&2
      echo "         GOLDEN=tests/golden/mir-baseline.tsv GOLDEN_MIR=default $0 -update" >&2
      exit 2 ;;
  esac
done

# In COMPARE mode the backend under test is ALWAYS the current default — the
# golden file is the only thing that differs between a "semantic" run (vs the
# frozen legacy) and a "regression" run (vs the frozen default). Forcing
# NOLANG_MIR here would be a trap: after the legacy backend is deleted,
# `NOLANG_MIR=0` makes every single corpus file exit non-zero, which reads as
# "389 regressions" instead of "the harness is asking for a deleted backend".
# Only -update needs GOLDEN_MIR, to decide what to *capture*.
FORCE_MIR=""
# Unreachable since the -update guard above (it exits for any GOLDEN_MIR other
# than "default"), kept because it is the mechanism `fingerprint_one` still
# reads: empty means "the current default backend". The legacy capture path is
# intentionally gone, not forgotten.
if [ "$MODE" = "update" ] && [ "$GOLDEN_MIR" != "default" ]; then
  FORCE_MIR="$GOLDEN_MIR"
fi

mkdir -p "$WORKDIR" "$(dirname "$GOLDEN")"
rm -f "$WORKDIR"/*.txt "$WORKDIR"/*.out

# run_to <seconds> <cmd...> — alarm-based timeout with process-group kill.
#
# The naive `perl -e 'alarm shift; exec @ARGV'` only signals the DIRECT child:
# on expiry perl dies but the exec'd process (plus anything it spawned — clang,
# the compiled program, a `no run` grandchild) keeps running detached. Here the
# child gets its OWN process group (setpgid; macOS ships no `setsid`) and expiry
# does `kill -KILL -$pgid`, nuking the whole tree. Exit 142 on expiry.
run_to() {
  perl -MPOSIX -e '
    my $t = shift;
    my $pid = fork();
    exit 127 unless defined $pid;
    if ($pid == 0) { POSIX::setpgid(0, 0); exec @ARGV; exit 127; }
    my $timedout = 0;
    $SIG{ALRM} = sub {
      $timedout = 1;
      kill("-KILL", $pid);
      kill("KILL", $pid);
    };
    alarm $t;
    waitpid($pid, 0);
    alarm 0;
    my $st = $?;
    exit 142 if $timedout;
    exit(($st & 127) ? 128 + ($st & 127) : ($st >> 8));
  ' "$@"
}

# sha_of <file> — portable sha256 of a file's contents (macOS has shasum).
sha_of() {
  shasum -a 256 "$1" 2>/dev/null | awk '{print $1}'
}

# fingerprint_one — emit "<rc> <sha256> <path>" for one corpus file.
#
# $FORCE_MIR selects which backend is captured (empty = current default):
#   0        NOLANG_MIR=0 — the true (pure) legacy backend. This is the
#            SEMANTIC oracle: what legacy actually computes. Note it is broken
#            on ~19% of the corpus (rc=1), so it is not a pass/fail reference
#            for those files. Only meaningful for -update, since the backend no
#            longer exists after the deletion.
#   (empty)  no NOLANG_MIR set — the current default backend. The REGRESSION
#            oracle: after the legacy deletion this is the only thing that can
#            tell you a change made output worse.
fingerprint_one() {
  local f="$1"
  local tmp="$WORKDIR/$(echo "$f" | tr '/' '_').out"
  local rc
  if [ -z "$FORCE_MIR" ]; then
    run_to "$TMO" "$NO" run "$f" >"$tmp" 2>/dev/null
  else
    run_to "$TMO" env NOLANG_MIR="$FORCE_MIR" "$NO" run "$f" >"$tmp" 2>/dev/null
  fi
  rc=$?
  # Timeout is reported as rc 124/142; normalise to 124 so the fingerprint does
  # not depend on which wrapper fired.
  if [ "$rc" = "142" ]; then rc=124; fi
  local h
  h=$(sha_of "$tmp")
  [ -z "$h" ] && h="e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
  echo "$rc $h $f" >> "$WORKDIR/fp.txt"
  rm -f "$tmp"
}
export -f fingerprint_one run_to sha_of
export NO WORKDIR TMO MODE GOLDEN_MIR FORCE_MIR

# ── PRE-FLIGHT LINK SMOKE TEST ───────────────────────────────────────────────
#
# WHY: every number this script prints rests on one assumption — that
# `$NO run <file>` can turn source into a RUNNING BINARY. When the C toolchain
# cannot link, every corpus file exits non-zero with EMPTY stdout, and the
# report renders that as hundreds of REGRESS/DIVERGE lines, i.e. "your backend
# change broke everything".
#
# The dangerous part is the reflex that follows: reaching for `-update` to make
# the noise stop. That would freeze an all-fail capture over a good oracle and
# leave no trace of what the backend really computed. So fail BEFORE the sweep,
# with the actual cause.
#
# (The pollution guard below would also trip on a dead linker, but it blames
# "the compiler is printing to stdout" — a wrong diagnosis — and it only runs
# when a golden file exists. This check is unconditional and specific.)
#
# MEASURED FAILURE (2026-09-22): CommandLineTools was updated to 27.0 (clang
# 21, SDK MacOSX27.0) while xcode-select still pointed at Xcode.app 26.2
# (clang 17). /usr/bin/clang therefore paired clang 17 with SDK-27 .tbd files:
#     ld: tapi error: malformed file ... unknown architecture arm64e.x1-macos
# Fix EITHER side of that mismatch — a toolchain that matches the SDK:
#     export DEVELOPER_DIR=/Library/Developer/CommandLineTools
#     sudo xcode-select -s /Library/Developer/CommandLineTools   (permanent)
# or an SDK the old clang can parse:
#     export SDKROOT=/Library/Developer/CommandLineTools/SDKs/MacOSX26.5.sdk
printf 'print(1)\n' > "$WORKDIR/smoke.no"
run_to 120 "$NO" run "$WORKDIR/smoke.no" >"$WORKDIR/smoke.out" 2>"$WORKDIR/smoke.err"
smoke_rc=$?
smoke_out=$(cat "$WORKDIR/smoke.out" 2>/dev/null)
if [ "$smoke_rc" != 0 ] || [ "$smoke_out" != "1" ]; then
  echo "ERROR: link smoke test failed — '$NO run' produced no working binary." >&2
  echo "       rc=$smoke_rc stdout='$smoke_out'" >&2
  echo >&2
  echo "       Nothing below would mean anything: every corpus file would exit" >&2
  echo "       non-zero with empty stdout and read as a mass regression. Do NOT" >&2
  echo "       'fix' this with -update — that would freeze the breakage as the" >&2
  echo "       baseline. Fix the toolchain first. Last stderr lines:" >&2
  tail -5 "$WORKDIR/smoke.err" >&2
  echo >&2
  echo "       On macOS, the usual cause is an SDK/toolchain version mismatch" >&2
  echo "       (clang from one Xcode, SDK from another). Check:" >&2
  echo "         xcode-select -p ; xcrun --show-sdk-path ; clang --version" >&2
  echo "       then either point DEVELOPER_DIR at the matching toolchain or set" >&2
  echo "       SDKROOT to an SDK that clang can parse (both verified working)." >&2
  rm -f "$WORKDIR/smoke.no" "$WORKDIR/smoke.out" "$WORKDIR/smoke.err"
  exit 4
fi
rm -f "$WORKDIR/smoke.no" "$WORKDIR/smoke.out" "$WORKDIR/smoke.err"

# ── PRE-FLIGHT POLLUTION GUARD ───────────────────────────────────────────────
#
# WHY: the fingerprint is "<rc> <sha256-of-stdout> <path>" and fingerprint_one
# redirects with `>"$tmp" 2>/dev/null` — STDERR is discarded, STDOUT IS NOT. So
# a stray `fmt.Printf("DEBUG ...")` anywhere in the compiler is captured into
# every program's stdout and therefore into every fingerprint.
#
# The failure does not look like a failure. It looks like this:
#
#     SAME=      0
#     DIVERGE=   409
#     REGRESS=   3      <- unchanged
#     IMPROVED=  6      <- unchanged
#
# Every rc=0 file "diverges", including files whose program output is EMPTY.
# The rc column stays correct, which is what makes the report look credible.
# It cost a 7-minute pass plus a second 7-minute pass to disprove.
#
# DETECTOR, generic on purpose: the golden itself says which files produced
# empty stdout at rc=0, so take one and require it to STILL produce empty
# stdout. No hardcoded paths, nothing to maintain as the corpus grows, and it
# works in -update mode too (where freezing polluted output would destroy the
# oracle rather than merely misreport it).
EMPTY_SHA=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
if [ ! -x "$NO" ]; then
  echo "ERROR: no executable at NO=$NO — build it first ('make no')." >&2
  exit 4
fi
if [ -f "$GOLDEN" ]; then
  # Pick the FIRST such entry that STILL EXISTS ON DISK. The golden is a frozen
  # artefact and the corpus is not: 160 of its 327 entries were deleted by later
  # corpus pruning, and `tests/1-test.no` (rc=0, empty stdout) is one of them.
  # Running `no run` on a missing path exits non-zero with empty stdout, so a
  # naive `exit` on the first match made the guard fire on EVERY invocation —
  # a permanent, self-inflicted "stdout pollution" false positive that blocks
  # all -update re-freezes. Measured 2026-11-11.
  probe=$(awk -v e="$EMPTY_SHA" '$1=="0" && $2==e {print $3}' "$GOLDEN" \
    | while IFS= read -r p; do
        if [ -f "$p" ]; then printf '%s\n' "$p"; break; fi
      done)
  if [ -n "$probe" ]; then
    run_to 120 "$NO" run "$probe" >"$WORKDIR/pollution.probe" 2>/dev/null
    prc=$?
    ph=$(sha_of "$WORKDIR/pollution.probe"); [ -z "$ph" ] && ph="$EMPTY_SHA"
    if [ "$prc" != 0 ] || [ "$ph" != "$EMPTY_SHA" ]; then
      echo "ERROR: stdout pollution guard tripped on '$probe'." >&2
      echo "       The golden records rc=0 with EMPTY stdout; got rc=$prc sha=$ph" >&2
      echo >&2
      echo "       Almost certainly the compiler is printing to stdout — a leftover" >&2
      echo "       fmt.Printf/println in src/. This harness discards stderr but not" >&2
      echo "       stdout, so every fingerprint would shift and the run below would" >&2
      echo "       report ~all rc=0 files as DIVERGE. Not a real regression." >&2
      echo >&2
      echo "       Also check: was $NO rebuilt underneath you mid-run?" >&2
      rm -f "$WORKDIR/pollution.probe"
      exit 4
    fi
    rm -f "$WORKDIR/pollution.probe"
  fi
fi
# ── END POLLUTION GUARD ──────────────────────────────────────────────────────

find tests -name "$GLOB" -print0 | xargs -0 -P "$JOBS" -I{} bash -c 'fingerprint_one "$@"' _ {}
if [ "$GLOB" != '*.no' ]; then
  echo "(subset run: MIR_GOLDEN_GLOB=$GLOB — files outside the glob are UNMEASURED, not SAME)"
fi

sort -k3 "$WORKDIR/fp.txt" > "$WORKDIR/fp.sorted.tsv"

if [ "$MODE" = "update" ]; then
  # GUARD 3: never freeze from a SUBSET run. `cp fp.sorted.tsv $GOLDEN` replaces
  # the whole file, so a filtered pass would leave an oracle containing only the
  # files in the glob — every other entry silently gone, and the next full
  # compare would call all of them NEW while reporting zero regressions. The
  # failure is quiet and looks like a clean run. Surgical edits to single lines
  # are the supported way to refresh a few entries.
  if [ "$GLOB" != '*.no' ]; then
    echo "ERROR: refusing '-update' with MIR_GOLDEN_GLOB=$GLOB." >&2
    echo "       The capture would contain ONLY the matching files and overwrite" >&2
    echo "       the whole golden with it. Re-run without MIR_GOLDEN_GLOB." >&2
    exit 2
  fi
  cp "$WORKDIR/fp.sorted.tsv" "$GOLDEN_OUT"
  echo "=== GOLDEN FROZEN ==="
  echo "file: $GOLDEN_OUT"
  echo "entries: $(wc -l < "$GOLDEN_OUT" | tr -d ' ')"
  echo "rc=0 entries: $(awk '$1==0' "$GOLDEN_OUT" | wc -l | tr -d ' ')"
  echo "rc!=0 entries: $(awk '$1!=0' "$GOLDEN_OUT" | wc -l | tr -d ' ')"
  if [ "$GOLDEN_OUT" != "$GOLDEN" ]; then
    echo ""
    echo "STAGED (GOLDEN_OUT != GOLDEN) — nothing in the repo was touched."
    echo "Review it before it becomes the oracle:"
    echo "  diff $GOLDEN $GOLDEN_OUT"
    echo "  diff $GOLDEN $GOLDEN_OUT | grep -c '^<'   # entries that changed/vanished"
    echo "Apply only once the diff is explained:"
    echo "  cp $GOLDEN_OUT $GOLDEN"
  fi
  exit 0
fi

if [ ! -f "$GOLDEN" ]; then
  echo "ERROR: golden file $GOLDEN not found — run '$0 -update' first" >&2
  exit 2
fi

# join golden (rc/hash) with current (rc/hash) on the path column (field 3)
join -1 3 -2 3 -o 0,1.1,1.2,2.1,2.2 -t' ' \
  <(sort -k3 "$GOLDEN") "$WORKDIR/fp.sorted.tsv" > "$WORKDIR/join.txt" 2>/dev/null

: > "$WORKDIR/c_same.txt"; : > "$WORKDIR/c_diverge.txt"; : > "$WORKDIR/c_regress.txt"
: > "$WORKDIR/c_improved.txt"; : > "$WORKDIR/c_bothfail.txt"; : > "$WORKDIR/c_new.txt"
: > "$WORKDIR/c_unstable.txt"

while read -r path grc gh nrc nh; do
  if [ "$grc" = "0" ] && [ "$nrc" = "0" ]; then
    if [ "$gh" = "$nh" ]; then echo "$path" >> "$WORKDIR/c_same.txt"
    else
      case " $UNSTABLE " in
        *" $path "*) echo "$path" >> "$WORKDIR/c_unstable.txt" ;;
        *)           echo "$path" >> "$WORKDIR/c_diverge.txt" ;;
      esac
    fi
  elif [ "$grc" = "0" ] && [ "$nrc" != "0" ]; then
    echo "$path (now rc=$nrc)" >> "$WORKDIR/c_regress.txt"
  elif [ "$grc" != "0" ] && [ "$nrc" = "0" ]; then
    echo "$path (was rc=$grc)" >> "$WORKDIR/c_improved.txt"
  else
    echo "$path" >> "$WORKDIR/c_bothfail.txt"
  fi
done < "$WORKDIR/join.txt"

# files present now but absent from the golden (newly added tests)
cut -d' ' -f3 "$WORKDIR/fp.sorted.tsv" | sort > "$WORKDIR/now.paths"
cut -d' ' -f3 "$GOLDEN" | sort > "$WORKDIR/gold.paths"
comm -23 "$WORKDIR/now.paths" "$WORKDIR/gold.paths" > "$WORKDIR/c_new.txt"

cnt() { wc -l < "$1" | tr -d ' '; }

# Label the golden by what it actually froze, not by a hardcoded guess: the
# compare mode always runs the CURRENT default backend, so a legacy golden is a
# semantic check and a default golden is a regression check.
case "$(basename "$GOLDEN")" in
  *legacy*) GOLDEN_LABEL="frozen legacy backend (NOLANG_MIR=0)" ;;
  *)        GOLDEN_LABEL="frozen default backend" ;;
esac
echo "=== GOLDEN COMPARE (current default backend vs $GOLDEN_LABEL) ==="
echo "golden: $GOLDEN ($(cnt "$WORKDIR/gold.paths") entries)"
echo
echo "SAME=      $(cnt "$WORKDIR/c_same.txt")"
echo "DIVERGE=   $(cnt "$WORKDIR/c_diverge.txt")"
echo "UNSTABLE=  $(cnt "$WORKDIR/c_unstable.txt")     (known-nondeterministic output — see \$MIR_GOLDEN_UNSTABLE)"
echo "REGRESS=   $(cnt "$WORKDIR/c_regress.txt")     (golden ok -> now fails)"
echo "IMPROVED=  $(cnt "$WORKDIR/c_improved.txt")     (golden failed -> now ok)"
echo "BOTH_FAIL= $(cnt "$WORKDIR/c_bothfail.txt")"
echo "NEW=       $(cnt "$WORKDIR/c_new.txt")     (not in golden)"
for b in diverge unstable regress improved new; do
  if [ -s "$WORKDIR/c_$b.txt" ]; then
    # macOS ships bash 3.2 — `${b^^}` (uppercase expansion) is a bash 4 feature
    # and aborts the script with "bad substitution". Use tr instead.
    echo ""
    echo "=== $(echo "$b" | tr 'a-z' 'A-Z') ==="
    sort "$WORKDIR/c_$b.txt"
  fi
done
