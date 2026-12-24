#!/usr/bin/env python3
"""Coroutine benchmark: Go / Rust(tokio) / Nolang(no).

Two workloads, all single-threaded flavors:
  yield : 50 tasks x 2000 `yield` calls (100k scheduler yields)
  http  : 4 workers x 150 GETs against a local HTTP server with 5ms latency

Run: python3 bench/coroutine/run.py [rounds]
"""
import os
import statistics
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, '..', '..'))
NO = os.path.join(ROOT, 'bin', 'no')
ROUNDS = int(sys.argv[1]) if len(sys.argv) > 1 else 5
ENV = dict(os.environ)
ENV['GOMAXPROCS'] = '1'
ENV['PATH'] = '/opt/homebrew/opt/llvm/bin:/opt/homebrew/bin:' + ENV.get('PATH', '')


def run(cmd, cwd=None):
    return subprocess.run(cmd, cwd=cwd, env=ENV, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True)


def build():
    steps = [
        ([NO, 'build', '-o', os.path.join(HERE, 'yield-no'), os.path.join(HERE, 'yield.no')], ROOT),
        ([NO, 'build', '-o', os.path.join(HERE, 'http-no'), os.path.join(HERE, 'http-conc.no')], ROOT),
        (['go', 'build', '-o', os.path.join(HERE, 'yield-go'), os.path.join(HERE, 'yield.go')], ROOT),
        (['go', 'build', '-o', os.path.join(HERE, 'http-go'), os.path.join(HERE, 'http_conc.go')], ROOT),
        (['cargo', 'build', '--release', '--quiet'], os.path.join(HERE, 'rust')),
    ]
    for cmd, cwd in steps:
        p = run(cmd, cwd)
        if p.returncode != 0:
            print('build failed:', ' '.join(cmd))
            print(p.stdout, p.stderr)
            sys.exit(1)


def one(cmd, key):
    p = run(cmd)
    if p.returncode != 0:
        raise SystemExit('run failed: %s\n%s' % (' '.join(cmd), p.stderr))
    for tok in p.stdout.split():
        if tok.startswith(key):
            return int(tok.split('=')[1])
    raise SystemExit('bad output from %s: %r' % (' '.join(cmd), p.stdout))


def bench(label, cmds, key, unit):
    rows = {}
    for r in range(ROUNDS):
        for name, cmd in cmds:
            rows.setdefault(name, []).append(one(cmd, key))
    print('\n== %s (%s) ==' % (label, unit))
    print('%-6s %s' % ('lang', 'median'))
    out = {}
    for name, vals in rows.items():
        med = int(statistics.median(vals))
        out[name] = med
        print('%-6s %d%s   runs=%s' % (name, med, unit, vals))
    return out


def main():
    build()
    rust = os.path.join(HERE, 'rust', 'target', 'release')

    bench('coroutine yield: 50 tasks x 2000 yields', [
        ('go', [os.path.join(HERE, 'yield-go')]),
        ('rust', [os.path.join(rust, 'yield_bench')]),
        ('no', [os.path.join(HERE, 'yield-no')]),
    ], 'us=', 'us')

    srv = subprocess.Popen(['python3', os.path.join(HERE, 'server.py')],
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        time.sleep(0.8)
        bench('coroutine HTTP: 4 workers x 150 reqs, 5ms latency', [
            ('go', [os.path.join(HERE, 'http-go')]),
            ('rust', [os.path.join(rust, 'http_conc')]),
            ('no', [os.path.join(HERE, 'http-no')]),
        ], 'ms=', 'ms')
    finally:
        srv.terminate()
        srv.wait()


if __name__ == '__main__':
    main()
