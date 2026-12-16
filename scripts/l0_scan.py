#!/usr/bin/env python3
"""L0 可编译性全量扫描：对每档调用 SHS/GO 编译器一次，统计 rc 与 unsupported 构造频次。

用途：给出自举链在 full corpus 上的真实 coverage 全貌与能力缺口画像（哪一族构造最该先补）。
只做 L0（可编译性），不测 IR/速度——那是对 both_ok 档才有意义的重层。

输出：
  - l0-full.tsv    每档一行：path  go_rc  shs_rc  shs_unsup  constructs
  - l0-full.json   汇总：coverage、按构造聚合的缺口频次
  - 终端打印摘要

用法：
  python3 scripts/l0_scan.py \
      --go bin/no --shs tmp/compiler-eval-bin/noc-s179b \
      --corpus tests --out tmp/l0-full
"""
import argparse
import concurrent.futures
import json
import os
import re
import subprocess
import time
from collections import Counter
from pathlib import Path

UNSUP_RE = re.compile(r"unsupported constructs:\s*(\d+)")
CONSTRUCT_RE = re.compile(r"\b([A-Z][A-Za-z]+)\s+x(\d+)")
TIMEOUT = 60
PATH_ENV = "/opt/homebrew/bin:/opt/homebrew/opt/llvm/bin:" + os.environ.get("PATH", "")


def build_one(binary: Path, src: Path, out: Path) -> tuple[int, str, str]:
    try:
        p = subprocess.run(
            [str(binary), "build", "-o", str(out), str(src)],
            capture_output=True, text=True, timeout=TIMEOUT,
            env={**os.environ, "PATH": PATH_ENV},
        )
        return p.returncode, p.stdout, p.stderr
    except subprocess.TimeoutExpired:
        return 124, "", "TIMEOUT"
    except Exception as e:
        return -1, "", str(e)


def scan_side(binary: Path, files: list[Path], tag: str, workers: int, out_dir: Path):
    """返回 dict[relpath] -> (rc, unsup_count, constructs Counter)。"""
    result = {}

    def work(f: Path):
        out = out_dir / f"{tag}-{f.stem}"
        rc, _, err = build_one(binary, f, out)
        unb = 0
        ctr = Counter()
        if rc != 0:
            m = UNSUP_RE.search(err)
            if m:
                unb = int(m.group(1))
            for cm in CONSTRUCT_RE.finditer(err):
                ctr[cm.group(1)] += int(cm.group(2))
        return f, rc, unb, ctr

    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as ex:
        for f, rc, unb, ctr in ex.map(work, files):
            result[str(f)] = (rc, unb, ctr)
    return result


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go", required=True)
    ap.add_argument("--shs", required=True)
    ap.add_argument("--corpus", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--workers", type=int, default=4)
    args = ap.parse_args()

    go = Path(args.go).resolve()
    shs = Path(args.shs).resolve()
    corpus = Path(args.corpus).resolve()
    out_dir = Path(args.out)
    out_dir.mkdir(parents=True, exist_ok=True)

    files = sorted(
        f for f in corpus.glob("*.no")
        if f.is_file() and not f.name.startswith("_")
    )
    print(f"corpus: {len(files)} files; go={go.name} shs={shs.name}")

    def ident(p: Path) -> str:
        import hashlib
        return hashlib.sha256(p.read_bytes()).hexdigest()[:16]

    go_id, shs_id = ident(go), ident(shs)
    t0 = time.time()
    go_r = scan_side(go, files, "go", args.workers, out_dir)
    shs_r = scan_side(shs, files, "shs", args.workers, out_dir)
    elapsed = time.time() - t0

    rows = []
    go_ok = shs_ok = both_ok = 0
    gap_counter = Counter()
    for f in files:
        key = str(f)
        grc, _, _ = go_r[key]
        src, src_unsup, sctr = shs_r[key]
        go_ok += grc == 0
        shs_ok += src == 0
        both_ok += (grc == 0 and src == 0)
        if src != 0 and grc == 0:  # 只统计 Go 能编、SHS 不能编的真实缺口
            gap_counter.update(sctr)
        rows.append({
            "path": key, "go_rc": grc, "shs_rc": src,
            "shs_unsup": src_unsup,
            "constructs": dict(sctr),
        })

    with (out_dir / "l0-full.tsv").open("w") as fh:
        fh.write("path\tgo_rc\tshs_rc\tshs_unsup\tconstructs\n")
        for r in rows:
            c = ",".join(f"{k}x{v}" for k, v in sorted(r["constructs"].items()))
            fh.write(f"{r['path']}\t{r['go_rc']}\t{r['shs_rc']}\t{r['shs_unsup']}\t{c}\n")

    summary = {
        "corpus_size": len(files),
        "go_id": go_id, "shs_id": shs_id,
        "go_ok": go_ok, "shs_ok": shs_ok, "both_ok": both_ok,
        "coverage": round(shs_ok / len(files), 4) if files else 0,
        "elapsed_s": round(elapsed, 1),
        "gap_constructs": dict(gap_counter.most_common()),
    }
    (out_dir / "l0-full.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2))

    print(f"\n=== L0 FULL SUMMARY ===")
    print(f"  corpus      = {len(files)}")
    print(f"  GO ok       = {go_ok}/{len(files)}")
    print(f"  SHS ok      = {shs_ok}/{len(files)}  coverage={summary['coverage']:.1%}")
    print(f"  both ok     = {both_ok}/{len(files)}")
    print(f"  elapsed     = {elapsed:.1f}s")
    print(f"  identities  = go:{go_id} shs:{shs_id}")
    print(f"  gap constructs (Go-ok & SHS-fail):")
    for k, v in gap_counter.most_common(15):
        print(f"    {k:24s} {v}")
    print(f"\n输出: {out_dir}/l0-full.tsv  {out_dir}/l0-full.json")


if __name__ == "__main__":
    main()
