#!/usr/bin/env python3
"""L0 可编译性全量扫描：对每档调用 SHS/GO 编译器一次，统计 rc 与 unsupported 构造频次。

用途：给出自举链在 full corpus 上的真实 coverage 全貌与能力缺口画像（哪一族构造最该先补）。
L0+ 扩展：对双方都编过的档（both_ok）实际运行二进制并比对 stdout，揪出
"rc=0 但输出错"的假绿（例：cond-loop-flag 的 false→0）。这是**可选**增强：
--no-run 可退回纯 L0（只判 rc），旧脚本读取前 5 列完全兼容。

输出：
  - l0-full.tsv    每档一行：path  go_rc  shs_rc  shs_unsup  constructs
                    L0+ 追加三列：go_run_rc  shs_run_rc  stdout_match（--no-run 时为 -）
  - l0-run.tsv     L0+ 运行比对明细：path  go_rc  shs_rc  go_run_rc  shs_run_rc  stdout_match  note
  - l0-full.json   汇总：coverage（rc 口径）、true_coverage（stdout 对齐口径）、
                    false_green 清单、按构造聚合的缺口频次
  - 终端打印摘要

用法：
  python3 scripts/l0_scan.py \
      --go bin/no --shs tmp/compiler-eval-bin/noc-s189 \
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
CONSTRUCT_RE = re.compile(r"\b([A-Z][A-Za-z]+)\s*x(\d+)")
BUILD_TIMEOUT = 60
RUN_TIMEOUT = 10
PATH_ENV = "/opt/homebrew/bin:/opt/homebrew/opt/llvm/bin:" + os.environ.get("PATH", "")


def build_one(binary: Path, src: Path, out: Path) -> tuple[int, str, str]:
    try:
        p = subprocess.run(
            [str(binary), "build", "-o", str(out), str(src)],
            capture_output=True, text=True, timeout=BUILD_TIMEOUT,
            env={**os.environ, "PATH": PATH_ENV},
        )
        return p.returncode, p.stdout, p.stderr
    except subprocess.TimeoutExpired:
        return 124, "", "TIMEOUT"
    except Exception as e:
        return -1, "", str(e)


def run_one(exe: Path, cwd: Path) -> tuple[int, str, str]:
    """运行已构建的可执行文件，返回 (rc, stdout, note)。超时记 124 且 note=TIMEOUT。"""
    if not exe.is_file():
        return -1, "", "NO-BINARY"
    try:
        p = subprocess.run(
            [str(exe)], capture_output=True, text=True, timeout=RUN_TIMEOUT,
            cwd=str(cwd), env={**os.environ, "PATH": PATH_ENV},
        )
        note = ""
        if p.returncode != 0:
            note = f"run_rc={p.returncode}"
        return p.returncode, p.stdout, note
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


def compare_runs(files: list[Path], out_dir: Path, shs_r: dict, go_r: dict,
                 workers: int) -> dict[str, dict]:
    """对双方都编过的档运行二进制并比对 stdout。返回 dict[relpath] -> 比对结果。"""
    targets = [f for f in files if go_r[str(f)][0] == 0 and shs_r[str(f)][0] == 0]

    abs_out = out_dir.resolve()

    def work(f: Path):
        key = str(f)
        gexe = abs_out / f"go-{f.stem}"
        sexe = abs_out / f"shs-{f.stem}"
        grc, gout, gnote = run_one(gexe, abs_out)
        src, sout, snote = run_one(sexe, abs_out)
        match = (grc == src == 0 and gout == sout)
        return key, {
            "go_run_rc": grc, "shs_run_rc": src,
            "stdout_match": int(match),
            "note": (gnote + ("; " if gnote and snote else "") + snote).strip(),
            "go_out": gout, "shs_out": sout,
        }

    result = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as ex:
        for key, info in ex.map(work, targets):
            result[key] = info
    return result


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go", required=True)
    ap.add_argument("--shs", required=True)
    ap.add_argument("--corpus", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--workers", type=int, default=4)
    ap.add_argument("--no-run", action="store_true",
                    help="退回纯 L0：不运行二进制、不比对 stdout")
    ap.add_argument("--run-only", action="store_true",
                    help="跳过 build，直接复用 out_dir 里已构建的二进制做运行比对")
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
    print(f"corpus: {len(files)} files; go={go.name} shs={shs.name} run={not args.no_run}")

    def ident(p: Path) -> str:
        import hashlib
        return hashlib.sha256(p.read_bytes()).hexdigest()[:16]

    go_id, shs_id = ident(go), ident(shs)
    t0 = time.time()
    if args.run_only:
        # 从已有 l0-full.tsv 读回 rc/unsup/constructs，跳过 build
        go_r, shs_r = {}, {}
        tsv = out_dir / "l0-full.tsv"
        with tsv.open() as fh:
            next(fh, None)
            for line in fh:
                p = line.rstrip("\n").split("\t")
                key = p[0]
                ctr = Counter()
                for cm in CONSTRUCT_RE.finditer(p[4] if len(p) > 4 else ""):
                    ctr[cm.group(1)] += int(cm.group(2))
                unsup = int(p[3]) if len(p) > 3 and p[3].isdigit() else 0
                go_r[key] = (int(p[1]), unsup, ctr)
                shs_r[key] = (int(p[2]), unsup, ctr)
        print(f"run-only: loaded rc from {tsv}")
    else:
        go_r = scan_side(go, files, "go", args.workers, out_dir)
        shs_r = scan_side(shs, files, "shs", args.workers, out_dir)
    run_r = {} if args.no_run else compare_runs(files, out_dir, shs_r, go_r, args.workers)
    elapsed = time.time() - t0

    rows = []
    go_ok = shs_ok = both_ok = 0
    gap_counter = Counter()
    false_green = []
    run_checked = stdout_ok = 0
    for f in files:
        key = str(f)
        grc, _, _ = go_r[key]
        src, src_unsup, sctr = shs_r[key]
        go_ok += grc == 0
        shs_ok += src == 0
        both_ok += (grc == 0 and src == 0)
        if src != 0 and grc == 0:  # 只统计 Go 能编、SHS 不能编的真实缺口
            gap_counter.update(sctr)

        ri = run_r.get(key)
        if ri is None:
            grun, srun, sm = "-", "-", "-"
        else:
            run_checked += 1
            grun, srun, sm = ri["go_run_rc"], ri["shs_run_rc"], ri["stdout_match"]
            stdout_ok += sm
            if not sm and grc == 0 and src == 0:
                false_green.append({
                    "path": key, "go_out": ri["go_out"], "shs_out": ri["shs_out"],
                    "note": ri["note"],
                })

        rows.append({
            "path": key, "go_rc": grc, "shs_rc": src,
            "shs_unsup": src_unsup, "constructs": dict(sctr),
            "go_run_rc": grun, "shs_run_rc": srun, "stdout_match": sm,
        })

    with (out_dir / "l0-full.tsv").open("w") as fh:
        fh.write("path\tgo_rc\tshs_rc\tshs_unsup\tconstructs\tgo_run_rc\tshs_run_rc\tstdout_match\n")
        for r in rows:
            c = ",".join(f"{k}x{v}" for k, v in sorted(r["constructs"].items()))
            fh.write(
                f"{r['path']}\t{r['go_rc']}\t{r['shs_rc']}\t{r['shs_unsup']}\t{c}\t"
                f"{r['go_run_rc']}\t{r['shs_run_rc']}\t{r['stdout_match']}\n"
            )

    with (out_dir / "l0-run.tsv").open("w") as fh:
        fh.write("path\tgo_rc\tshs_rc\tgo_run_rc\tshs_run_rc\tstdout_match\tnote\n")
        for r in rows:
            if r["stdout_match"] == "-":
                continue
            note = run_r[r["path"]]["note"]
            fh.write(
                f"{r['path']}\t{r['go_rc']}\t{r['shs_rc']}\t{r['go_run_rc']}\t"
                f"{r['shs_run_rc']}\t{r['stdout_match']}\t{note}\n"
            )

    true_cov = round(stdout_ok / len(files), 4) if files else 0
    summary = {
        "corpus_size": len(files),
        "go_id": go_id, "shs_id": shs_id,
        "go_ok": go_ok, "shs_ok": shs_ok, "both_ok": both_ok,
        "coverage": round(shs_ok / len(files), 4) if files else 0,
        "run_checked": run_checked, "stdout_ok": stdout_ok,
        "true_coverage": true_cov,
        "false_green": false_green,
        "elapsed_s": round(elapsed, 1),
        "gap_constructs": dict(gap_counter.most_common()),
    }
    (out_dir / "l0-full.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2))

    print(f"\n=== L0 FULL SUMMARY ===")
    print(f"  corpus      = {len(files)}")
    print(f"  GO ok       = {go_ok}/{len(files)}")
    print(f"  SHS ok      = {shs_ok}/{len(files)}  coverage(rc)={summary['coverage']:.1%}")
    print(f"  both ok(rc) = {both_ok}/{len(files)}")
    if run_r:
        print(f"  run checked = {run_checked}")
        print(f"  stdout ok   = {stdout_ok}/{len(files)}  true_coverage={true_cov:.1%}")
        print(f"  false green = {len(false_green)}")
        for fg in false_green:
            print(f"    ! {Path(fg['path']).name}: {fg['note']}")
    print(f"  elapsed     = {elapsed:.1f}s")
    print(f"  identities  = go:{go_id} shs:{shs_id}")
    print(f"  gap constructs (Go-ok & SHS-fail):")
    for k, v in gap_counter.most_common(15):
        print(f"    {k:24s} {v}")
    print(f"\n输出: {out_dir}/l0-full.tsv  {out_dir}/l0-run.tsv  {out_dir}/l0-full.json")


if __name__ == "__main__":
    main()
