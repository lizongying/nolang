package build

// process_fork_target_test.go — `pr` 在 windows / wasi 目标上的编译期护栏（`eacpsx01`）。
//
// 缺口（2026-12-11 实测）：`pr` 的降糖产物第一句是 `process.process-fork()`。
// windows 目标一路走到 `lld-link: undefined symbol: fork`，wasi 在链接期才炸
// （playground 里表现为实例化失败）—— 两种都看不出是用户哪一行 `pr` 引起的。
// 设计稿 §7.8 早已把这个未决项写成「编译报错（eacpsx01）」，但 `grep eacpsx01`
// 在实现里零命中，即从未落地。
//
// 这些测试钉两头：**该报的报**（windows / wasi 上的 `pr`、手写的 fork 调用），
// **不该报的不报**（POSIX 目标、纯 `co` 组、std 自己的裸名 `process-fork`）。

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// parseForForkGate 解析一段源码并跑完 Surface 降糖（`pr` 此时已不在树里，
// 只剩 fork 调用 —— 这正是生产路径上 validateMergedProgram 看到的形态）。
func parseForForkGate(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		t.Fatalf("parse errors: %v", p.Errors())
	}
	return prog
}

// forkGateTraceIDs 取出护栏命中的全部 TraceID。
func forkGateTraceIDs(t *testing.T, prog *parser.Program, goos string) []string {
	t.Helper()
	err := validateProcessForkTarget(prog, goos)
	if err == nil {
		return nil
	}
	de, ok := err.(*DiagnosticError)
	if !ok {
		t.Fatalf("validateProcessForkTarget returned %T, want *DiagnosticError", err)
	}
	ids := make([]string, 0, len(de.Lints))
	for _, l := range de.Lints {
		ids = append(ids, l.TraceID)
	}
	return ids
}

const forkGateSpawnSrc = `# std/process

worker = (ep i64) {
    print(ep)
}

t-go = () {
    awy {
        pr worker(1)
    }
}
t-go()`

// 该报：`pr` 落在两个没有 fork(2) 的目标上。
func TestProcessForkGateRejectsPrOnWindowsAndWasi(t *testing.T) {
	prog := parseForForkGate(t, forkGateSpawnSrc)
	for _, goos := range []string{"windows", "wasi"} {
		ids := forkGateTraceIDs(t, prog, goos)
		if len(ids) != 1 {
			t.Fatalf("%s: got %d diagnostics (%v), want exactly 1 eacpsx01", goos, len(ids), ids)
		}
		if ids[0] != "eacpsx01" {
			t.Errorf("%s: trace id = %q, want eacpsx01", goos, ids[0])
		}
	}
}

// 不该报：POSIX 目标（以及「未指定目标」这种不判平台的状态）。
func TestProcessForkGateAcceptsPosixTargets(t *testing.T) {
	prog := parseForForkGate(t, forkGateSpawnSrc)
	for _, goos := range []string{"", "darwin", "linux"} {
		if ids := forkGateTraceIDs(t, prog, goos); len(ids) != 0 {
			t.Errorf("goos=%q: unexpected diagnostics %v", goos, ids)
		}
	}
}

// 不该报：纯 `co` 组没有进程，组尾连 wait-all 都不长。
func TestProcessForkGateIgnoresCoOnlyGroup(t *testing.T) {
	prog := parseForForkGate(t, `t-co = () {
    awy {
        co {
            print(1)
        }
    }
}
t-co()`)
	for _, goos := range []string{"windows", "wasi"} {
		if ids := forkGateTraceIDs(t, prog, goos); len(ids) != 0 {
			t.Errorf("%s: co-only group produced %v, want none", goos, ids)
		}
	}
}

// 该报：手写 `process.process-fork()` —— 这个目标上它就是不可用，报在这里
// 比报在链接器友好。
func TestProcessForkGateCatchesHandWrittenFork(t *testing.T) {
	prog := parseForForkGate(t, `# std/process

t-raw = () {
    pid = process.process-fork()
    print(pid)
}
t-raw()`)
	ids := forkGateTraceIDs(t, prog, "wasi")
	if len(ids) != 1 || ids[0] != "eacpsx01" {
		t.Fatalf("hand-written process.process-fork: got %v, want one eacpsx01", ids)
	}
}

// 不该报：std 自己的 `spawn` 用的是**裸名** `process-fork()`，而它有两份平台
// 变体（POSIX / Win32）同时存在于合并后的树里。把裸名也算进判据，windows
// 目标会把「只用 Win32 后端」的程序一起误杀。
func TestProcessForkGateIgnoresBareNameInsideStd(t *testing.T) {
	prog := parseForForkGate(t, `# std/process

t-bare = () {
    pid = process-spawn('echo hi')
    print(pid)
}
t-bare()`)
	for _, goos := range []string{"windows", "wasi"} {
		if ids := forkGateTraceIDs(t, prog, goos); len(ids) != 0 {
			t.Errorf("%s: bare process-fork usage produced %v, want none", goos, ids)
		}
	}
}

// 诊断必须指向**用户写的 `pr` 那一行**：降糖给每条合成语句用的都是原 `pr`
// 的 token，这是「不改 AST 也能报准位置」的全部依据。
func TestProcessForkGatePointsAtPrLine(t *testing.T) {
	prog := parseForForkGate(t, forkGateSpawnSrc)
	err := validateProcessForkTarget(prog, "windows")
	de, ok := err.(*DiagnosticError)
	if !ok || len(de.Lints) != 1 {
		t.Fatalf("want one DiagnosticError lint, got %T %v", err, err)
	}
	// forkGateSpawnSrc 里 `pr worker(1)` 在第 9 行（`# std/process` 是第 1 行，
	// 中间两处空行），缩进 8 列后 `pr` 从第 9 列起。
	if got := de.Lints[0].Line; got != 9 {
		t.Errorf("diagnostic line = %d, want 9 (the `pr` line)", got)
	}
	if got := de.Lints[0].Column; got != 9 {
		t.Errorf("diagnostic column = %d, want 9 (the `pr` token)", got)
	}
	if !strings.Contains(de.Lints[0].Message, "fork(2)") {
		t.Errorf("message %q should name fork(2) — that is the fact the user needs", de.Lints[0].Message)
	}
}
