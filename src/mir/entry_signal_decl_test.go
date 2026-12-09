package mir

import (
	"fmt"
	"strings"
	"testing"
)

// 🔴 2026-12-08：`test-std` 全量套件里唯一一片红是 test-std/src/os.no ——
// `os.ll:14581:13: error: invalid redefinition of function 'signal'`，整档链接
// 失败（128 档通过 / 7574 断言 0 红，就这一档 FAILBUILD）。
//
// 根因：为了在入口忽略 SIGPIPE（actor 往已死的对端 cast 必须拿到 EPIPE 而不是
// 被信号杀掉），emitEntryGlobals 手写了
//
//	declare void (i32)* @signal(i32, void (i32)*)
//
// 但 `os.signal` 是 CLibCall 内建，它的**调用点**也会经 c.decl 发射自己的声明
//
//	declare i64 @signal(i32, i64)
//
// c.decl 的去重键是**整行文本**，签名不同就折不掉；LLVM 解析器对同名函数的
// 两份声明一律报 "invalid redefinition of function"（注意：**连完全相同的两份
// `declare` 也不允许**，llvm-as 同样报错——所以不能指望「重复声明无害」）。
// 于是「用了 os.signal」的模块必然炸，而绝大多数模块不用它，缺陷就藏了很久。
//
// 本测试钉住两件事：
//  1. 入口注入的声明必须与内建发射的声明**逐字一致**（因此能折成一条）；
//  2. 两条都走 c.decl 时，extDeclOrder 里只剩一条 @signal。
func TestSignalIgnoreDeclCollapsesWithOSSignalBuiltin(t *testing.T) {
	bm, _, ok := lookupBuiltin("os.signal")
	if !ok || bm == nil || bm.CLibCall == nil {
		t.Fatal("os.signal must resolve to a CLibCall builtin (src/builtin/os.go)")
	}
	fn, argTypes, _ := clibResolve(bm.CLibCall)
	declArgs := make([]string, 0, len(argTypes))
	for _, at := range argTypes {
		declArgs = append(declArgs, clibLLVMType(at))
	}
	builtinDecl := fmt.Sprintf("declare %s @%s(%s)",
		clibLLVMType(bm.CLibCall.RetType), fn, strings.Join(declArgs, ", "))

	if builtinDecl != signalIgnoreDecl {
		t.Fatalf("entry SIGPIPE decl drifted from the os.signal builtin decl:\n"+
			"  entry:   %s\n  builtin: %s\n"+
			"they must be byte-identical, otherwise c.decl cannot collapse them and "+
			"any module calling os.signal fails with \"invalid redefinition of "+
			"function 'signal'\"", signalIgnoreDecl, builtinDecl)
	}

	// Both declarations land in the same module when the program calls os.signal.
	c := &codegen{}
	c.decl(signalIgnoreDecl)
	c.decl(builtinDecl)
	if len(c.extDeclOrder) != 1 {
		t.Fatalf("expected exactly one @signal declaration, got %d: %v",
			len(c.extDeclOrder), c.extDeclOrder)
	}
	if n := strings.Count(c.extDeclOrder[0], "@signal"); n != 1 {
		t.Fatalf("declared line must mention @signal once, got %d: %s", n, c.extDeclOrder[0])
	}
}
