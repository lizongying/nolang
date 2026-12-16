#!/usr/bin/env python3
"""compiler_eval.py — SHS(自举) vs Go 编译器差距评价体系的采集器。

规格：.agents/specs/shs-go-compiler-eval.md
设计原则：可复现、会失败、诚实（不可比一律 UNAVAILABLE，不报假的 0 分/PASS）。

四层指标：
  L0 可编译性   rc / unsupported 构造 / coverage
  L1 IR 结构差异 opcode 总变差距离 + 结构比值向量（禁逐字节 diff）
  L2 编译速度   交替 min-of-N，输出比值 + 噪声标记
  L3 峰值内存   参考层，/usr/bin/time -l

用法示例：
  python3 scripts/compiler_eval.py --corpus tests/wasi-hello.no --runs 5
  python3 scripts/compiler_eval.py --corpus tests --limit 20 --runs 5 --out /tmp/ce
  python3 scripts/compiler_eval.py --self-test            # GO 当 SUT，应全 CLOSE / speedup≈1
"""
import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import time
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
GO_DEFAULT = ROOT / "bin" / "no"
SHS_DEFAULT = ROOT / "compiler" / "dist" / "compiler"
ENV = dict(os.environ)
ENV["PATH"] = "/opt/homebrew/bin:/opt/homebrew/opt/llvm/bin:" + ENV.get("PATH", "")

EMPTY_SHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

# opcode 归一到 20 类（其余归 other）；类型名/全局名不进直方图（避免命名差异污染）。
OPCODE_CLASSES = [
    "call", "br", "ret", "load", "store", "alloca", "icmp", "fcmp",
    "add", "sub", "mul", "div", "rem", "and", "or", "xor", "shl", "shr",
    "phi", "select", "cmp", "cast", "mem", "other",
]
OP_MAP = {
    "sdiv": "div", "udiv": "div", "fdiv": "div",
    "srem": "rem", "urem": "rem", "frem": "rem",
    "lshr": "shr", "ashr": "shr",
    "zext": "cast", "sext": "cast", "trunc": "cast", "bitcast": "cast",
    "ptrtoint": "cast", "inttoptr": "cast", "fpext": "cast", "fptrunc": "cast",
    "sitofp": "cast", "fptosi": "cast",
    "getelementptr": "cast", "extractvalue": "cast", "insertvalue": "cast",
    "memcpy": "mem", "memset": "mem", "memmove": "mem",
}
LABEL_RE = re.compile(r"^([A-Za-z_.$][A-Za-z0-9_.$-]*):")
DEFINE_RE = re.compile(r"^define\b")
TYPE_RE = re.compile(r"^%[^=]*?\s*=\s*type\b")
GLOBAL_RE = re.compile(r"^@[A-Za-z_]")
INSTR_RE = re.compile(r"^\s+([a-z][a-z0-9_]*)\b")
UNSUP_RE = re.compile(r"unsupported constructs:\s*(\d+)")
UNSUP_ITEM_RE = re.compile(r"^\s+([A-Za-z][A-Za-z0-9]*)\s+x(\d+)\s*$", re.M)
DROPPED_RE = re.compile(r"dropped\s+(\d+)")


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def mtime_s(path):
    try:
        return time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(os.path.getmtime(path)))
    except OSError:
        return "NA"


def run_capture(argv, timeout, env=ENV):
    """执行一次命令，返回 (rc, elapsed_ns, stdout, stderr)。rc=124 表示超时。"""
    t0 = time.time_ns()
    try:
        p = subprocess.run(argv, capture_output=True, timeout=timeout, env=env, cwd=str(ROOT))
        rc = p.returncode
        out, err = p.stdout, p.stderr
    except subprocess.TimeoutExpired:
        rc, out, err = 124, b"", b"TIMEOUT"
    elapsed = time.time_ns() - t0
    return rc, elapsed, out.decode("utf-8", "replace"), err.decode("utf-8", "replace")


def binary_identity(binpath, label):
    rc, _, out, err = run_capture([str(binpath), "version"], 15)
    ver = (out + err).strip().splitlines()
    ver = ver[0] if ver else "NA"
    return {
        "label": label,
        "path": str(binpath),
        "sha256": sha256(binpath) if binpath.exists() else "MISSING",
        "mtime": mtime_s(binpath) if binpath.exists() else "NA",
        "version": ver,
        "version_rc": rc,
    }


def ir_metrics(llpath):
    """从一份 .ll 提取结构指标；返回 None 表示文件不存在/空。"""
    p = Path(llpath)
    if not p.exists() or p.stat().st_size == 0:
        return None
    text = p.read_text(encoding="utf-8", errors="replace")
    lines = text.splitlines()
    defines = sum(1 for ln in lines if DEFINE_RE.match(ln))
    types = sum(1 for ln in lines if TYPE_RE.match(ln))
    globals_ = sum(1 for ln in lines if GLOBAL_RE.match(ln))
    blocks = 0
    hist = Counter()
    for ln in lines:
        if LABEL_RE.match(ln):
            blocks += 1
        m = INSTR_RE.match(ln)
        if m:
            op = m.group(1)
            op = OP_MAP.get(op, op)
            if op not in OPCODE_CLASSES:
                op = "other"
            hist[op] += 1
    instrs = sum(hist.values())
    return {
        "bytes": p.stat().st_size,
        "lines": len(lines),
        "defines": defines,
        "blocks": blocks,
        "types": types,
        "globals": globals_,
        "instrs": instrs,
        "hist": dict(hist),
    }


def tv_distance(h_go, h_shs):
    """两 opcode 分布的总变差距离，0=同分布，1=完全不重叠。"""
    a, b = sum(h_go.values()), sum(h_shs.values())
    if a == 0 or b == 0:
        return None
    keys = set(h_go) | set(h_shs)
    return 0.5 * sum(abs(h_go.get(k, 0) / a - h_shs.get(k, 0) / b) for k in keys)


def ratio(shs, go):
    if go == 0:
        return None
    return shs / go


def load_avg():
    try:
        return open("/proc/loadavg").read().split()[0]
    except Exception:
        try:
            out = subprocess.run(["uptime"], capture_output=True, timeout=5, env=ENV).stdout.decode()
            m = re.search(r"load averages?:\s*([\d.]+)", out)
            return m.group(1) if m else "NA"
        except Exception:
            return "NA"


def collect_corpus(corpus_args, glob, limit):
    files = []
    for arg in corpus_args:
        p = Path(arg)
        if not p.is_absolute():
            p = ROOT / p
        if p.is_file():
            files.append(p)
        elif p.is_dir():
            files.extend(x for x in p.rglob(glob) if x.is_file())
    files = sorted(set(files), key=lambda x: str(x.relative_to(ROOT)) if str(x).startswith(str(ROOT)) else str(x))
    if limit > 0:
        files = files[:limit]
    return files


def rel(p):
    try:
        return str(p.relative_to(ROOT))
    except ValueError:
        return str(p)


def build_cmd(binary, out, src, want_ir):
    cmd = [str(binary), "build"]
    if want_ir:
        cmd.append("-v")
    cmd += ["-o", str(out), str(src)]
    return cmd


def main():
    ap = argparse.ArgumentParser(description="SHS vs Go compiler evaluation harness")
    ap.add_argument("--go", default=str(GO_DEFAULT))
    ap.add_argument("--shs", default=str(SHS_DEFAULT))
    ap.add_argument("--corpus", nargs="+", default=["tests/wasi-hello.no"])
    ap.add_argument("--glob", default="*.no")
    ap.add_argument("--limit", type=int, default=0)
    ap.add_argument("--runs", type=int, default=5, help="交替重复次数，各取最小 (L2)")
    ap.add_argument("--timeout", type=int, default=120, help="单次 build 超时（秒）")
    ap.add_argument("--out", default=None, help="输出目录（默认 tmp/compiler-eval）")
    ap.add_argument("--self-test", action="store_true", help="SUT:=GO，校验 harness 无假阴性")
    ap.add_argument("--skip-l3", action="store_true", help="跳过峰值内存测量")
    args = ap.parse_args()

    go = Path(args.go)
    shs = Path(go if args.self_test else args.shs).resolve()
    go = go.resolve()
    # self-test 时 SUT 也是 GO 二进制：GO 只有带 -v 才产 .ll，故 SUT 侧也需 -v。
    # 正常评价时 SHS 恒产 .ll，不加 -v（加了会被当文件名）。
    shs_want_ir = args.self_test
    workdir = Path(args.out) if args.out else ROOT / "tmp" / "compiler-eval"
    workdir.mkdir(parents=True, exist_ok=True)
    runs = max(1, args.runs)

    if not go.exists():
        print(f"ERROR: GO binary 不存在: {go}", file=sys.stderr)
        return 2
    if not shs.exists():
        print(f"ERROR: SHS binary 不存在: {shs}", file=sys.stderr)
        return 2

    ident_go = binary_identity(go, "GO/CTL")
    ident_shs = binary_identity(shs, "SHS/SELFT" if args.self_test else "SHS/SUT")
    files = collect_corpus(args.corpus, args.glob, args.limit)
    print(f"=== compiler_eval {'[SELF-TEST] ' if args.self_test else ''}===")
    print(f"GO : {ident_go['version']}  {ident_go['sha256'][:16]}  mtime={ident_go['mtime']}")
    print(f"SHS: {ident_shs['version']}  {ident_shs['sha256'][:16]}  mtime={ident_shs['mtime']}")
    print(f"corpus={args.corpus} glob={args.glob} limit={args.limit} files={len(files)} runs={runs}")
    print(f"load(avg)={load_avg()}  timeout={args.timeout}s\n")
    if not files:
        print("ERROR: 语料为空", file=sys.stderr)
        return 2

    l0, l1, l2, l3 = [], [], [], []
    unbearable = 0
    for f in files:
        stem = re.sub(r"[^A-Za-z0-9_.-]", "_", rel(f))
        go_out = workdir / f"go_{stem}"
        shs_out = workdir / f"shs_{stem}"
        for p in (go_out, shs_out):
            for suffix in ("", ".ll", "_opt.ll"):
                q = Path(str(p) + suffix)
                if q.exists():
                    q.unlink()

        # ---- L0 + L1：各跑一次带 IR 的 build ----
        rc_go, _, out_go, err_go = run_capture(build_cmd(go, go_out, f, True), args.timeout)
        rc_shs, _, out_shs, err_shs = run_capture(build_cmd(shs, shs_out, f, shs_want_ir), args.timeout)
        unb = int(m.group(1)) if rc_shs and (m := UNSUP_RE.search(err_shs)) else 0
        dropped = int(m.group(1)) if rc_shs and (m := DROPPED_RE.search(err_shs)) else 0
        # 构造画像：SHS 编不过时，具体缺哪些语言构造（这是「差距在哪」的直接证据）。
        unsup_items = {name: int(cnt) for name, cnt in UNSUP_ITEM_RE.findall(err_shs)} if rc_shs else {}
        if rc_go == 124 or rc_shs == 124:
            verdict = "TIMEOUT"
        elif rc_go != 0:
            verdict = "GO-FAIL(not oracle)"  # 该档从所有层剔除
        elif rc_shs != 0:
            verdict = "SHS-UNSUP" if unb else "SHS-FAIL"
        else:
            verdict = "BOTH-OK"
        l0.append({
            "path": rel(f), "go_rc": rc_go, "shs_rc": rc_shs,
            "unsupported": unb, "dropped": dropped, "verdict": verdict,
            "unsup_items": "; ".join(f"{k}x{v}" for k, v in sorted(unsup_items.items())),
        })

        if verdict == "BOTH-OK":
            mgo = ir_metrics(str(go_out) + ".ll")
            mshs = ir_metrics(str(shs_out) + ".ll")
            if mgo is None or mshs is None:
                l1.append({"path": rel(f), "verdict": "UNAVAILABLE(empty-IR)"})
            else:
                d = tv_distance(mgo["hist"], mshs["hist"])
                vec = {k: ratio(mshs[k], mgo[k]) for k in ("defines", "blocks", "instrs", "types", "globals")}
                close = (d is not None and d <= 0.05
                         and vec["defines"] is not None and 0.8 <= vec["defines"] <= 1.2)
                l1.append({
                    "path": rel(f), "d_op": None if d is None else round(d, 4),
                    **{f"r_{k}": (None if v is None else round(v, 3)) for k, v in vec.items()},
                    "defines_go": mgo["defines"], "defines_shs": mshs["defines"],
                    "instrs_go": mgo["instrs"], "instrs_shs": mshs["instrs"],
                    "verdict": "IR-SHAPE-CLOSE" if close else "IR-SHAPE-DIVERGE",
                })

                # ---- L2：交替 min-of-N（只量 build 主命令，不写额外文件）----
                tgo, tshs = [], []
                for i in range(runs):
                    order = [(go, go_out, tgo, True), (shs, shs_out, tshs, shs_want_ir)] if i % 2 == 0 else [
                        (shs, shs_out, tshs, shs_want_ir), (go, go_out, tgo, True)]
                    for binary, out, bucket, wir in order:
                        rc, el, _, _ = run_capture(build_cmd(binary, out, f, wir), args.timeout)
                        if rc == 0:
                            bucket.append(el / 1e6)
                if tgo and tshs:
                    gmin, smin = min(tgo), min(tshs)
                    noisy = (max(tgo) / max(gmin, 0.001) > 2) or (max(tshs) / max(smin, 0.001) > 2)
                    l2.append({
                        "path": rel(f), "t_go_min_ms": round(gmin, 1), "t_shs_min_ms": round(smin, 1),
                        "speedup": round(gmin / smin, 3) if smin else None,
                        "noisy": noisy,
                    })

                # ---- L3：峰值 RSS（参考层）----
                if not args.skip_l3:
                    rss = {}
                    for binary in (go, shs):
                        rc, _, _, err = run_capture(
                            ["/usr/bin/time", "-l", str(binary), "build", "-o",
                             str(workdir / f"rss_{binary.name}_{stem}"), str(f)], args.timeout)
                        m = re.search(r"(\d+)\s+maximum resident set size", err)
                        rss[binary.name] = int(m.group(1)) / (1024 * 1024) if m else None
                    if rss.get(go.name) and rss.get(shs.name):
                        l3.append({
                            "path": rel(f),
                            "rss_go_mb": round(rss[go.name], 1), "rss_shs_mb": round(rss[shs.name], 1),
                            "ratio": round(rss[shs.name] / rss[go.name], 3),
                        })
        print(f"  {rel(f):42s} {verdict}")

    # ---- 汇总 + 防护 ----
    ident_go_end = binary_identity(go, "GO/CTL")
    ident_shs_end = binary_identity(shs, "SHS/SUT")
    drift = (ident_go_end["sha256"] != ident_go["sha256"]
             or ident_shs_end["sha256"] != ident_shs["sha256"])

    go_ok = sum(1 for x in l0 if x["go_rc"] == 0)
    shs_ok = sum(1 for x in l0 if x["shs_rc"] == 0)
    both_ok = sum(1 for x in l0 if x["verdict"] == "BOTH-OK")
    coverage = ratio(shs_ok, go_ok)
    speedups = sorted(x["speedup"] for x in l2 if x["speedup"] is not None)
    dops = sorted(x["d_op"] for x in l1 if x.get("d_op") is not None)
    close = sum(1 for x in l1 if x["verdict"] == "IR-SHAPE-CLOSE")
    diverge = sum(1 for x in l1 if x["verdict"] == "IR-SHAPE-DIVERGE")
    noisy = sum(1 for x in l2 if x["noisy"])

    def median(xs):
        if not xs:
            return None
        n = len(xs)
        return xs[n // 2] if n % 2 else (xs[n // 2 - 1] + xs[n // 2]) / 2

    unb_counter = Counter()
    construct_counter = Counter()  # 按语言构造聚合：SHS 还差哪些能力
    construct_files = Counter()
    for x in l0:
        if x["unsupported"]:
            unb_counter[x["unsupported"]] += 1
        for item in x.get("unsup_items", "").split("; "):
            if not item or "x" not in item:
                continue
            name, _, cnt = item.rpartition("x")
            if name and cnt.isdigit():
                construct_counter[name] += int(cnt)
                construct_files[name] += 1

    def pct(x):
        return "NA" if x is None else f"{x:.1%}"

    # 退出码与整体判定
    if drift:
        overall, result = 3, "VOID(binary-drift)"
    elif go_ok == 0:
        overall, result = 3, "VOID(oracle-all-fail)"
    elif shs_ok == 0:
        overall, result = 1, "MASS-NOOP"
    elif both_ok == 0:
        overall, result = 4, "INCOMPLETE(no comparable corpus)"
    elif args.self_test and (close != len(l1) or (speedups and abs(median(speedups) - 1.0) > 0.5)):
        overall, result = 3, "SELF-TEST-FAIL"
    else:
        overall, result = 0, "PASS(data-collected)"

    summary = {
        "identities": [ident_go, ident_shs],
        "self_test": args.self_test,
        "load_avg": load_avg(),
        "files": len(files), "go_ok": go_ok, "shs_ok": shs_ok, "both_ok": both_ok,
        "coverage": coverage, "drift": drift,
        "L0": {"go_ok": go_ok, "shs_ok": shs_ok, "both_ok": both_ok,
               "coverage": coverage, "unsupported_hist": dict(unb_counter),
               "missing_constructs": dict(construct_counter),
               "missing_construct_files": dict(construct_files)},
        "L1": {"close": close, "diverge": diverge, "d_op_median": median(dops), "d_op_min": dops[0] if dops else None},
        "L2": {"samples": len(speedups), "speedup_median": median(speedups),
               "speedup_min": speedups[0] if speedups else None,
               "speedup_max": speedups[-1] if speedups else None, "noisy": noisy},
        "L3": {"samples": len(l3), "rss_ratio_median": median(sorted(x["ratio"] for x in l3 if x["ratio"]))},
        "result": result,
    }

    # 落盘 TSV + JSON + 可读报告
    def dump_tsv(name, rows, fields):
        with (workdir / name).open("w") as fh:
            fh.write("\t".join(fields) + "\n")
            for r in rows:
                fh.write("\t".join("" if r.get(k) is None else str(r.get(k)) for k in fields) + "\n")

    dump_tsv("L0.tsv", l0, ["path", "go_rc", "shs_rc", "unsupported", "dropped", "unsup_items", "verdict"])
    dump_tsv("L1.tsv", l1, ["path", "d_op", "r_defines", "r_blocks", "r_instrs", "r_types",
                            "r_globals", "defines_go", "defines_shs", "instrs_go", "instrs_shs", "verdict"])
    dump_tsv("L2.tsv", l2, ["path", "t_go_min_ms", "t_shs_min_ms", "speedup", "noisy"])
    dump_tsv("L3.tsv", l3, ["path", "rss_go_mb", "rss_shs_mb", "ratio"])
    (workdir / "summary.json").write_text(json.dumps(summary, indent=2, ensure_ascii=False))

    lines = [
        "# 自举编译器 vs Go 编译器 — 评价报告",
        "",
        f"- GO : {ident_go['version']}  `{ident_go['sha256'][:16]}`  mtime={ident_go['mtime']}",
        f"- SHS: {ident_shs['version']}  `{ident_shs['sha256'][:16]}`  mtime={ident_shs['mtime']}",
        f"- 语料 {len(files)} 份；both_ok={both_ok}；load(avg)={summary['load_avg']}",
        "",
        "## L0 可编译性",
        f"- GO 成功 {go_ok}/{len(files)}；SHS 成功 {shs_ok}/{len(files)}；coverage = {pct(coverage)}",
        f"- unsupported 次数分布：{dict(unb_counter)}",
        "- 能力缺口画像（SHS 还不认识的语言构造，次数 / 涉及档数）：",
        *[f"  - {name}: {cnt} 次 / {construct_files[name]} 档"
          for name, cnt in construct_counter.most_common()],
        "",
        "## L1 IR 结构差异（仅 both_ok；不做逐字节 diff）",
        f"- IR-SHAPE-CLOSE {close} / DIVERGE {diverge}；d_op 中位数 {summary['L1']['d_op_median']}",
        "- 初始阈值 d_op≤0.05 且 0.8≤r_defines≤1.2 —— 需在基线校准，非验收线。",
        "",
        "## L2 编译速度（交替 min-of-N；比值>1 表示 SHS 更快）",
        f"- speedup 中位数 {summary['L2']['speedup_median']}（min {summary['L2']['speedup_min']}, max {summary['L2']['speedup_max']}）；NOISY {noisy} 档",
        "- ⚠️ 不可比声明：GO 侧含 std blob 解析 + 签名表；SHS 侧无 std 签名表，只降级 libc builtin。",
        "  端到端比值主要反映前处理差异，不是后端 codegen 优劣；要评纯 codegen 需无 std 配对语料。",
        "",
        "## L3 峰值内存（参考层，不设 PASS/FAIL）",
        f"- 样本 {len(l3)}；rss(SHS/GO) 中位数 {summary['L3']['rss_ratio_median']}",
        "",
        f"## 结论：**{result}**",
        "",
        f"明细见 {workdir}/L0.tsv L1.tsv L2.tsv L3.tsv；结构化摘要见 summary.json。",
    ]
    (workdir / "report.md").write_text("\n".join(lines))

    print("\n=== SUMMARY ===")
    print(f"  L0 coverage            = {pct(coverage)}  (go_ok={go_ok} shs_ok={shs_ok} both_ok={both_ok})")
    if construct_counter:
        print(f"  L0 missing constructs  = {dict(construct_counter.most_common())}")
    print(f"  L1 IR close/diverge    = {close}/{diverge}  d_op_median={summary['L1']['d_op_median']}")
    print(f"  L2 speedup median      = {summary['L2']['speedup_median']}  noisy={noisy}")
    print(f"  L3 rss ratio median    = {summary['L3']['rss_ratio_median']}")
    print(f"  binary drift           = {drift}")
    print(f"RESULT: {result}")
    print(f"\n报告: {workdir}/report.md")
    return overall


if __name__ == "__main__":
    sys.exit(main())
