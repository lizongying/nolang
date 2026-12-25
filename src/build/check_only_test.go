package build

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCheckOnlyWritesNoArtifacts pins the contract of `no build --check`: the
// full compile pipeline runs (so codegen errors still surface), but the output
// directory, binary, C header and JS/WASM sidecars are never created.
//
// The test uses a temporary package directory and an explicit -o path in a
// fresh subdirectory, so any write the check path forgot lands somewhere the
// assertions can see it.
func TestCheckOnlyWritesNoArtifacts(t *testing.T) {
	skipWithoutStdSigKey(t)

	dir := t.TempDir()
	src := filepath.Join(dir, "main.no")
	if err := os.WriteFile(src, []byte("x i64 = 1\nprint(x)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// -o points at a subdirectory that does NOT exist. A normal build would
	// create it; --check must not.
	out := filepath.Join(dir, "would-be", "app")

	outPath, err := BuildFile(src, BuildOptions{CC: "clang", Output: out, CheckOnly: true})
	if err != nil {
		t.Fatalf("--check on a valid source failed: %v", err)
	}
	if outPath != "" {
		t.Fatalf("--check returned an artifact path %q; must be empty", outPath)
	}
	if _, err := os.Stat(filepath.Dir(out)); !os.IsNotExist(err) {
		t.Fatalf("--check created the output directory %s", filepath.Dir(out))
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("--check wrote the output binary %s", out)
	}
}

// TestCheckOnlyStillReportsCompileErrors is the anti-vacuity counterpart: a
// check that silently skipped compilation would pass every source. Here the
// codegen/checker must still reject a bad program with a diagnostic.
func TestCheckOnlyStillReportsCompileErrors(t *testing.T) {
	skipWithoutStdSigKey(t)

	dir := t.TempDir()
	src := filepath.Join(dir, "main.no")
	if err := os.WriteFile(src, []byte("x i64 = \n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := BuildFile(src, BuildOptions{CC: "clang", CheckOnly: true})
	if err == nil {
		t.Fatal("--check accepted a source with a syntax error; compilation was skipped")
	}
	if !strings.Contains(err.Error(), "not defined") && !strings.Contains(err.Error(), "expected") {
		t.Fatalf("--check error lost the diagnostic: %v", err)
	}
}

// TestCheckOnlyJSWritesNoArtifacts covers the JS backend path, where codegen
// produces a string rather than IR but the write guard is a different branch.
func TestCheckOnlyJSWritesNoArtifacts(t *testing.T) {
	skipWithoutStdSigKey(t)

	dir := t.TempDir()
	src := filepath.Join(dir, "main.no")
	if err := os.WriteFile(src, []byte("x i64 = 1\nprint(x)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "would-be", "app.js")

	outPath, err := buildJSBackend(src, BuildOptions{CheckOnly: true, Output: out})
	if err != nil {
		t.Fatalf("--check --js on a valid source failed: %v", err)
	}
	if outPath != "" {
		t.Fatalf("--check --js returned an artifact path %q; must be empty", outPath)
	}
	if _, err := os.Stat(filepath.Dir(out)); !os.IsNotExist(err) {
		t.Fatalf("--check --js created the output directory %s", filepath.Dir(out))
	}
}

// TestDeletedHelperUndefinedCallReportedWithWarmASTCache 钉住 r43：
// 删除 helper 定义后残留的调用必须在 --check 与正常编译（no test / no run 共用
// 的管线）两条路径上稳定报 [4bek3xc6]，不能因 Tier-1 磁盘 AST 缓存命中而漏报。
//
// 缓存目录优先隔离到 t.TempDir()；parser.DefaultUserASTCache 是 sync.Once
// 单例（同包先跑的测试可能已锁定别的目录），故源码带唯一注释标记避免跨测试
// 键碰撞。首轮写盘、删 helper 后按新源码键编译，正是历史上「增量缓存/符号
// 残留」导致漏报的触发条件。
func TestDeletedHelperUndefinedCallReportedWithWarmASTCache(t *testing.T) {
	skipWithoutStdSigKey(t)
	t.Setenv("NOLANG_AST_CACHE_DIR", t.TempDir())
	t.Setenv("NOLANG_AST_CACHE_OFF", "")
	marker := fmt.Sprintf("; r43-cache-probe %s %d\n", t.Name(), time.Now().UnixNano())

	dir := t.TempDir()
	src := filepath.Join(dir, "main.no")
	good := marker + "sub-str = (s str, lo i64, hi i64) (out str, e ?no) {\n" +
		"    out = 'a'\n" +
		"}\n" +
		"f = () (out str, e ?no) {\n" +
		"    out, _ = sub-str('abcd', 0, 1)\n" +
		"}\n" +
		"g = () {\n" +
		"    v, _ = f()\n" +
		"    print('v=[{v}]')\n" +
		"}\n" +
		"g()\n"
	if err := os.WriteFile(src, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildFile(src, BuildOptions{CheckOnly: true}); err != nil {
		t.Fatalf("--check on valid helper call failed (cache warm-up): %v", err)
	}

	// 删掉 helper 定义，留下未改的调用点（保留同一 marker，保证两轮只在定义上分叉）。
	bad := marker + "f = () (out str, e ?no) {\n" +
		"    out, _ = sub-str('abcd', 0, 1)\n" +
		"}\n" +
		"g = () {\n" +
		"    v, _ = f()\n" +
		"    print('v=[{v}]')\n" +
		"}\n" +
		"g()\n"
	if err := os.WriteFile(src, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		opts BuildOptions
	}{
		{"check", BuildOptions{CheckOnly: true}},
		{"build", BuildOptions{Output: filepath.Join(dir, "out")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildFile(src, tc.opts)
			if err == nil {
				t.Fatalf("%s tolerated undefined call 'sub-str' after helper deletion", tc.name)
			}
			msg := err.Error()
			if !strings.Contains(msg, "4bek3xc6") {
				t.Fatalf("%s reported an unexpected diagnostic instead of [4bek3xc6]: %v", tc.name, err)
			}
			if !strings.Contains(msg, "'sub-str' is not defined") {
				t.Fatalf("%s lost the undefined callee name: %v", tc.name, err)
			}
		})
	}
}
