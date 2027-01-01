package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// ─────────────────────────────────────────────────────────────────────────────
// cbdecln1 —— `#{c}` 块一次只绑定一个 extern 声明。
//
// `#{c}` 注解只作用于紧随其后的一条声明。若在同一块里继续写第二个
// `name = (params) (results)`，语句分派会把它解析成**具名函数类型别名**
//（别名里的参数名无意义），extern 从未注册，呼叫端只在很后面收到一句
// 莫名的 "unknown callee" [m1rcg000]。ParseProgram 收尾的
// checkExternBlockSolo 必须在源头（别名所在行列）给出指向真正问题的诊断。
// 判据收窄到「参数/回传带名字」：裸类型的 `f = (i64) (i64)` 是合法类型
// 别名，紧跟 extern 也不得误报。
// ─────────────────────────────────────────────────────────────────────────────

func externDiagSrc(t *testing.T, src string) []string {
	t.Helper()
	p := New(lexer.New(src))
	p.ParseProgram()
	var ids []string
	for _, e := range p.Errors() {
		if m := diagIDRe.FindStringSubmatch(e); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

func TestExternSecondDeclInBlockGetsClearDiagnostic(t *testing.T) {
	src := "#{c}\n_getpid = () (v i64)\n_strlen2 = (s str) (n i64)\n"
	ids := externDiagSrc(t, src)
	if !hasErrorID(ids, "cbdecln1") {
		t.Fatalf("errors %v, want cbdecln1 (second extern in one `#{c}` block)", ids)
	}
	// 诊断必须点名别名与修法，而不是留给下游 unknown callee
	p := New(lexer.New(src))
	p.ParseProgram()
	found := false
	for _, e := range p.Errors() {
		if strings.Contains(e, "_strlen2") && strings.Contains(e, "own `#{c}` block") {
			found = true
		}
	}
	if !found {
		t.Fatalf("diagnostic should name the stray declaration and the fix, got %v", p.Errors())
	}
}

func TestBareFunctionTypeAliasAfterExternNotFlagged(t *testing.T) {
	// 裸类型（参数/回传无名字）是合法的具名函数类型别名，紧跟 extern 不误报
	src := "#{c}\n_getpid = () (v i64)\n\nhandler = (i64, str) (i64)\n"
	for _, e := range pErrors(t, src) {
		if strings.Contains(e, "cbdecln1") || strings.Contains(e, "second extern") {
			t.Fatalf("bare function type alias must not be flagged: %s", e)
		}
	}
}

func TestExternSeparateBlocksStillLegal(t *testing.T) {
	// 每个 extern 独立 `#{c}` 块：正常形态，不得有 cbdecln1
	src := "#{c}\n_getpid = () (v i64)\n\n#{c}\n_strlen2 = (s str) (n i64)\n"
	for _, e := range pErrors(t, src) {
		if strings.Contains(e, "cbdecln1") {
			t.Fatalf("separate `#{c}` blocks are legal, got: %s", e)
		}
	}
}

func pErrors(t *testing.T, src string) []string {
	t.Helper()
	p := New(lexer.New(src))
	p.ParseProgram()
	return p.Errors()
}
