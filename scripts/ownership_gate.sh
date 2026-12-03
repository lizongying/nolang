#!/usr/bin/env bash
# Ownership gate: run every selected test twice, once with the default option
# payload layout and once with every non-trivial payload forced to a heap box.
# With no explicit paths this covers ALL of tests/mem-safety/*.no; use
# OWNERSHIP_GATE_LIMIT=N for a quick local subset.
#
# The point is not stdout alone. A leak can produce byte-identical stdout, so
# this gate compares BOTH runs' stdout and checks peak RSS for each. MIR drop
# counts are covered by the Go tests in src/mir (see ownership_matrix_test.go
# and transfer_peel_test.go); this script covers the emitted binary.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

NO="${NO:-./bin/no}"
OUT="${OWNERSHIP_GATE_OUT:-tmp/ownership-gate}"
RSS_LIMIT_KB="${OWNERSHIP_RSS_LIMIT_KB:-131072}"

if [[ ! -x "$NO" ]]; then
  echo "missing compiler binary: $NO (run make no)" >&2
  exit 1
fi

if (($# > 0)); then
  files=("$@")
else
  # Default to the WHOLE mem-safety corpus (54 files as of 2026-12-02). A leak
  # can produce byte-identical stdout, so coverage is the point: every owned
  # payload shape must be compared under both layouts. A new .no file in the
  # directory is picked up automatically — no gate edit required.
  files=(tests/mem-safety/*.no)
  # Local smoke runs can cap the corpus without weakening the CI gate:
  #   OWNERSHIP_GATE_LIMIT=5 scripts/ownership_gate.sh
  # Passing paths explicitly still wins over this env var.
  if [[ -n "${OWNERSHIP_GATE_LIMIT:-}" ]]; then
    if ! [[ "$OWNERSHIP_GATE_LIMIT" =~ ^[1-9][0-9]*$ ]]; then
      echo "OWNERSHIP_GATE_LIMIT must be a positive integer" >&2
      exit 1
    fi
    files=("${files[@]:0:OWNERSHIP_GATE_LIMIT}")
  fi
fi

rm -rf "$OUT"
mkdir -p "$OUT"

if [[ "$(uname -s)" == Darwin ]]; then
  time_args=(-l)
  extract_rss='awk "/maximum resident set size/ {print \$1}"'
else
  time_args=(-v)
  extract_rss='awk -F: "/Maximum resident set size/ {gsub(/ /, \"\", \$2); print \$2}"'
fi

for src in "${files[@]}"; do
  if [[ ! -f "$src" ]]; then
    echo "missing test: $src" >&2
    exit 1
  fi
  tag="$(basename "$src" .no)"
  default_bin="$OUT/${tag}.default"
  boxed_bin="$OUT/${tag}.boxed"
  default_out="$OUT/${tag}.default.out"
  boxed_out="$OUT/${tag}.boxed.out"
  default_time="$OUT/${tag}.default.time"
  boxed_time="$OUT/${tag}.boxed.time"

  for mode in default boxed; do
    if [[ "$mode" == default ]]; then
      bin="$default_bin"
      stdout="$default_out"
      time_file="$default_time"
      build_args=()
    else
      bin="$boxed_bin"
      stdout="$boxed_out"
      time_file="$boxed_time"
    fi

    echo "build[$mode] $src"
    if [[ "$mode" == boxed ]]; then
      "$NO" build --option-payload-inline-threshold=8 -o "$bin" "$src" >/dev/null
    else
      "$NO" build -o "$bin" "$src" >/dev/null
    fi

    echo "run[$mode]   $src"
    /usr/bin/time -o "$time_file" "${time_args[@]}" "$bin" >"$stdout"

    rss="$(eval "$extract_rss" "$time_file")"
    if [[ "$(uname -s)" == Darwin && -n "${rss:-}" ]]; then
      # macOS reports this field in bytes; the limit and the Linux field are KB.
      rss=$((rss / 1024))
    fi
    if [[ -z "${rss:-}" ]]; then
      echo "could not read peak RSS for $src ($mode)" >&2
      exit 1
    fi
    if ((rss > RSS_LIMIT_KB)); then
      echo "RSS regression: $src ($mode) used ${rss}KB, limit ${RSS_LIMIT_KB}KB" >&2
      exit 1
    fi
    echo "rss[$mode]   ${rss}KB"
  done

  if ! diff -u "$default_out" "$boxed_out" >"$OUT/${tag}.diff"; then
    echo "stdout differs between default and boxed layouts for $src" >&2
    cat "$OUT/${tag}.diff" >&2
    exit 1
  fi
done

echo "ownership gate: ${#files[@]} file(s) passed at default and boxed layouts"
