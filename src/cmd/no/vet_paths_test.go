package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	nbuild "github.com/lizongying/nolang/build"
)

// writeVetProbe 在 dir 下写一个 .no 檔並返回其路徑。
func writeVetProbe(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// lintsMention 報告 all 中是否有任何一條診斷指向 path（按 Clean 後的前綴匹配，
// 因為 vetPath 用遍歷到的路徑原樣回報）。
func lintsMention(all []nbuild.LintResult, path string) bool {
	want := filepath.Clean(path)
	for _, r := range all {
		if filepath.Clean(r.File) == want && len(r.Lints) > 0 {
			return true
		}
	}
	return false
}

// TestVetAllPathsVisitsEveryPath 釘住 `no vet a b c` 的多路徑契約：**每個**路徑
// 都要驗證。
//
// 缺陷本體：舊版 vetCommand 只取 fs.Args()[0]，其餘路徑被靜默忽略——
// `no vet src/std example test` 因此只閘了 src/std（CI build.yml 一直這樣調
// 用），example / test 從未被覆蓋；單獨跑 `no vet example test` 立刻露出 6 條
// 既有 error。這裡的第一個路徑乾淨、第二個帶語法錯誤：若實作只看第一個，
// 斷言會失敗且總診斷數為 0。
func TestVetAllPathsVisitsEveryPath(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	writeVetProbe(t, dirA, "a-ok.no", "x = 1\nprint(x)\n")
	bad := writeVetProbe(t, dirB, "b-bad.no", "y = (((\n")

	all, failed := vetAllPaths([]string{dirA, dirB}, nbuild.BuildOptions{})
	if failed {
		t.Fatalf("vetAllPaths reported a fatal failure for two existing directories")
	}
	if !lintsMention(all, bad) {
		t.Fatalf("the SECOND path was not validated: `no vet <clean-dir> <bad-dir>` produced no diagnostic "+
			"for %s (results=%v) — the multi-arg case must visit every path, not just the first", bad, all)
	}
}

// TestVetAllPathsKeepsGoingAfterFatalError：某個路徑 fatal（不存在）不該中止其餘
// 路徑的驗證 —— 否則「第一個參數拼錯」會靜默跳過後面所有路徑，正是舊缺陷的
// 另一種形態。返回值必須同時報告「有失敗」與後續路徑的診斷。
func TestVetAllPathsKeepsGoingAfterFatalError(t *testing.T) {
	dir := t.TempDir()
	bad := writeVetProbe(t, dir, "b-bad.no", "y = (((\n")

	all, failed := vetAllPaths([]string{filepath.Join(dir, "does-not-exist"), dir}, nbuild.BuildOptions{})
	if !failed {
		t.Fatalf("vetAllPaths did not report the missing path as a failure")
	}
	if !lintsMention(all, bad) {
		t.Fatalf("a fatal error on the FIRST path swallowed the rest: no diagnostic for %s "+
			"(results=%v)", bad, all)
	}
}

// TestVetAllPathsMergesBothPathsWithErrors：兩個路徑都帶錯誤時，兩邊的診斷都要
// 出現（不是只有第一邊）。這是最貼近 CI 的失敗模式：std 乾淨時 example 的錯
// 才會浮出來。
func TestVetAllPathsMergesBothPathsWithErrors(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := writeVetProbe(t, dirA, "a-bad.no", "x = (((\n")
	b := writeVetProbe(t, dirB, "b-bad.no", "y = (((\n")

	all, failed := vetAllPaths([]string{dirA, dirB}, nbuild.BuildOptions{})
	if failed {
		t.Fatalf("vetAllPaths reported a fatal failure for two existing directories")
	}
	if !lintsMention(all, a) || !lintsMention(all, b) {
		var files []string
		for _, r := range all {
			files = append(files, r.File)
		}
		t.Fatalf("diagnostics from both paths were not merged (got files=%v, want %s and %s)",
			files, filepath.Base(a), filepath.Base(b))
	}
}

// TestVetUsageMentionsEveryPath：CLI 文案必須說明可以給多個路徑，否則「只驗
// 第一個」的舊行為被修好後仍然是個陷阱（使用者會以為多給的路徑生效）。
//
// 斷言落在源碼文本上而不是 i18n.P 的返回值：i18n 會按 LANG 選翻譯，跑測試的
// 機器不一定是英文環境。en 目錄與源碼一致由 i18n/catalog 的 gate_test 保證。
func TestVetUsageMentionsEveryPath(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !strings.Contains(string(src), `"Usage: no vet [--strict] [--json] [<file|dir> ...]"`) {
		t.Errorf("the vet usage line does not document multiple paths: " +
			`want "Usage: no vet [--strict] [--json] [<file|dir> ...]" in src/cmd/no/main.go`)
	}
}
