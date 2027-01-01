package fmtflow

import (
	"strings"
	"testing"

	nfmt "github.com/lizongying/nolang/fmt"
)

// TestFormatRemovesRedundantAnnotations 驗證共用管線的預設行為：可省的標註
// （named type / slice）被移除，不可省的（定長陣列 / map 字面值）保留。
func TestFormatRemovesRedundantAnnotations(t *testing.T) {
	src := "f = () () {\n    k []byte = b()\n    a [3]i64 = [1, 2, 3]\n    m [str]i64 = { 'a': 1 }\n}\n" +
		"b = () (r []byte) {\n    r = []\n}\n"
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	if strings.Contains(out, "k []byte") || !strings.Contains(out, "k = b()") {
		t.Fatalf("slice annotation must be removed:\n%s", out)
	}
	if !strings.Contains(out, "a [3]i64") || !strings.Contains(out, "m [str]i64") {
		t.Fatalf("load-bearing annotations must stay:\n%s", out)
	}
}

// TestFormatRemovesMatchItAnnotation 驗證 `i i64 = it` 的標註被視為冗餘移除：
// match 臂內 `it` 的載荷型別由主語推斷（`i = it` 本身可推得 i64）。
func TestFormatRemovesMatchItAnnotation(t *testing.T) {
	src := "f = () () {\n    v ?i64 = g()\n    v: {\n        ok -> {\n            i i64 = it\n            print(i)\n        }\n\n        -> {\n        }\n    }\n}\n" +
		"g = () (r ?i64) {\n    r = 0\n}\n"
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	if !strings.Contains(out, "i = it") || strings.Contains(out, "i i64 = it") {
		t.Fatalf("match-arm it annotation should be removed:\n%s", out)
	}
}

// TestFormatRemovesRedundantAnnotationInNestedBlocks 驗證表面 AST（fmt 走
// SkipLowering，還原 *SurfaceMatch）下，條件臂 / 值 match 臂 / 塊 match 臂 /
// 函式字面值 / 迴圈 / co / pr 區塊裡的冗餘標註都會被移除。
func TestFormatRemovesRedundantAnnotationInNestedBlocks(t *testing.T) {
	src := "f = (x i64) () {\n" +
		"    true -> {\n" +
		"        a1 str = ''\n" +
		"    }\n" +
		"    x: {\n" +
		"        1 -> {\n" +
		"            a2 str = ''\n" +
		"        }\n" +
		"\n" +
		"        -> {\n" +
		"        }\n" +
		"    }\n" +
		"    {\n" +
		"        base = 'x'\n" +
		"    }: {\n" +
		"        -> {\n" +
		"            a3 str = ''\n" +
		"        }\n" +
		"    }\n" +
		"    lit = () {\n" +
		"        a4 str = ''\n" +
		"    }\n" +
		"    awy {\n" +
		"        co {\n" +
		"            a5 str = ''\n" +
		"        }\n" +
		"        pr {\n" +
		"            a6 str = ''\n" +
		"        }\n" +
		"    }\n" +
		"    i <- [0..3): {\n" +
		"        a7 str = ''\n" +
		"    }\n" +
		"}\n"
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	for _, name := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7"} {
		if strings.Contains(out, name+" str") || !strings.Contains(out, name+" = ''") {
			t.Errorf("nested redundant annotation %s not removed:\n%s", name, out)
		}
	}
}

// TestFormatRemovesRedundantAnnotationInLoop 驗證迴圈體內的冗餘標註
// 也會被移除（舊版冗余檢查未下鑽 *parser.ForStatement，
// src/std/args.no 的 `arg str = ”` 因此被漏掉）。
func TestFormatRemovesRedundantAnnotationInLoop(t *testing.T) {
	src := "f = () () {\n    i <- [0..3): {\n        arg str = ''\n    }\n}\n"
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	if strings.Contains(out, "arg str") || !strings.Contains(out, "arg = ''") {
		t.Fatalf("loop-body redundant annotation must be removed:\n%s", out)
	}
}

// TestFormatHonoursLoopStyle 驗證 loopStyle 一路傳到渲染器（B1 的回歸點：
// 過去主動改寫路徑硬編碼 prefix，`-loop-style=suffix` 靜默失效）。
func TestFormatHonoursLoopStyle(t *testing.T) {
	src := "f = () () {\n    3 * {\n        print('x')\n    }\n}\n"
	out, _ := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStyleSuffix))
	if !strings.Contains(out, "} * 3") {
		t.Fatalf("suffix loop style lost in the shared pipeline:\n%s", out)
	}
}

// TestFormatBaseCloneMatchesFreshParse 驗證「複用快照 AST 的深拷貝」與
// 「自己 fresh parse」產出一致 —— 這是 LSP 省掉一次 parse 的前提。
func TestFormatBaseCloneMatchesFreshParse(t *testing.T) {
	src := "f = () () {\n    s = 'a' + 'b'\n    x str = ''\n}\n"
	base, perrs := nfmt.ParseSourceWithConfig(src, nfmt.ParseConfig{})
	if len(perrs) > 0 || base == nil {
		t.Fatalf("base parse: %v", perrs)
	}
	fresh, _ := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	opt := DefaultOptions(nfmt.LoopStylePrefix)
	opt.Base = base
	cloned, _ := Format(src, nfmt.ParseConfig{}, opt)
	if fresh != cloned {
		t.Fatalf("clone path diverged from fresh parse:\nfresh:\n%s\nclone:\n%s", fresh, cloned)
	}
	// base 不得被就地改寫（FixStringConcatOperators 會改樹）。
	if again := nfmt.FormatProgram(base, src); !strings.Contains(again, "'a' + 'b'") {
		t.Fatalf("base AST was mutated by the rewrite pass:\n%s", again)
	}
}

// TestFormatFallsBackOnParseError 驗證解析失敗時退回純排版並回報錯誤
// （CLI 靠這個 perrs 拒絕寫檔）。
func TestFormatFallsBackOnParseError(t *testing.T) {
	src := "f = () {\n    x = (\n}\n"
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) == 0 {
		t.Fatal("expected parse errors to be reported")
	}
	if out == "" {
		t.Fatal("fallback must still produce output")
	}
}

// TestFormatRejectsSelfMutation 驗證 fmt 與 vet 共用 self 可寫性判定：
// 方法沒宣告 (self) 卻寫欄位時，Format 必須回報錯誤且不改寫原始碼。
func TestFormatRejectsSelfMutation(t *testing.T) {
	src := `point {
    x i64
}
point.bump = () {
    .x = 1
}
`
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) == 0 {
		t.Fatal("expected self-mutation to be reported by fmt")
	}
	if !strings.Contains(errs[0], "point.bump") || !strings.Contains(errs[0], "'(self)'") {
		t.Fatalf("unexpected self-mutation message: %q", errs[0])
	}
	if out != src {
		t.Fatalf("invalid code must not be rewritten:\ngot:  %q\nwant: %q", out, src)
	}
}

// TestFormatAcceptsReadOnlySelf 確保只讀 self 不被 fmt 誤報。
func TestFormatAcceptsReadOnlySelf(t *testing.T) {
	src := `point {
    x i64
}
point.getx = () (out i64) {
    out = .x
}
`
	out, errs := Format(src, nfmt.ParseConfig{}, DefaultOptions(nfmt.LoopStylePrefix))
	if len(errs) > 0 {
		t.Fatalf("read-only self must be accepted, got: %v", errs)
	}
	if !strings.Contains(out, "out = .x") {
		t.Fatalf("read-only method was mangled:\n%s", out)
	}
}

// TestFormatAllSwitchesOffIsPureFormat 驗證三個開關全關時完全不解析、
// 直接走純排版（LSP 的 rewrite=false）。
func TestFormatAllSwitchesOffIsPureFormat(t *testing.T) {
	src := "f = () () {\n    x str = ''\n}\n"
	got, errs := Format(src, nfmt.ParseConfig{}, Options{LoopStyle: nfmt.LoopStylePrefix})
	want, _ := nfmt.FormatFileWithConfig(src, nfmt.ParseConfig{}, nfmt.LoopStylePrefix)
	if got != want || len(errs) > 0 {
		t.Fatalf("pure format mismatch:\ngot:  %q\nwant: %q\nerrs: %v", got, want, errs)
	}
	if strings.Contains(got, "x = ''") {
		t.Fatal("rewrite switches are off; annotations must not be removed")
	}
}
