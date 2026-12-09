#!/usr/bin/env python3
import re
import subprocess
import statistics
import sys

import os

BENCH = os.environ.get('BENCH_BIN') or os.path.join(
    os.path.dirname(os.path.abspath(__file__)), '..', '..', 'tmp', 'p4', 'bench')
RUNS = int(sys.argv[1]) if len(sys.argv) > 1 else 5

# metric -> list of p50 samples (us)
p50 = {}
# metric -> list of rate samples
rate = {}
# encode metric -> list of per-byte (0.1ns)
enc = {}
# cast -> per-item us
cast = {}


def add(d, k, v):
    d.setdefault(k, []).append(v)


for _ in range(RUNS):
    out = subprocess.run([BENCH], capture_output=True, text=True).stdout
    label = None
    for line in out.splitlines():
        s = line.strip()
        m = re.match(r'^(fork|spawn|call|cast)', s)
        if m and 'n=' not in s and '预校验' not in s:
            label = s
            continue
        if s.startswith('n='):
            kv = dict(x.split('=') for x in s.split() if '=' in x)
            if label is None or 'p50' not in kv:
                mc = re.match(r'^n=\d+ ok=1 批耗时=\d+ns 每条≈(\d+)us', s)
                if mc and 'cast' in (label or ''):
                    add(cast, label, int(mc.group(1)))
                continue
            add(p50, label, int(kv['p50'].rstrip('us')))
            add(rate, label, int(kv['rate'].rstrip('/s')))
        me = re.match(r'^encode (\d+)B: n=\d+ 每条=(\d+)ns 每字节=(\d+)/10', s)
        if me:
            add(enc, int(me.group(1)), int(me.group(3)))
        mc = re.match(r'^n=(\d+) ok=1 批耗时=\d+ns 每条≈(\d+)us', s)
        if mc and label and label.startswith('cast'):
            add(cast, label, int(mc.group(2)))

print(f'# 采样 {RUNS} 轮\n')
print('| 指标 | p50 中位数 | p50 最小 | p50 最大 | rate 中位数 |')
print('|---|---|---|---|---|')
for k in p50:
    v = p50[k]
    r = rate[k]
    print(f'| {k} | {statistics.median(v)} us | {min(v)} us | {max(v)} us | {statistics.median(r)}/s |')

if enc:
    print('\n| 载荷 | 每字节成本（0.1ns）中位数 | 约 MB/s |')
    print('|---|---|---|')
    for k in sorted(enc):
        v = statistics.median(enc[k])
        mbps = 10000 / v if v else 0
        print(f'| {k} B | {v} | {mbps:.0f} |')

if cast:
    print('\n| 批吞吐指标 | 每条 us 中位数 |')
    print('|---|---|')
    for k in cast:
        print(f'| {k} | {statistics.median(cast[k])} us |')
