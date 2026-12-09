package build

// Actor 入口守卫注入（P1-c）。
//
// 设计正典：docs/design/nolang-actor.md §4.2。合成 main 的第一条语句是
//
//	actor.boot() -> return
//
// 命中 `--nolang-actor=<id>` 时 boot 接管进程（握手 → 事件循环 → exit），
// 于是顶层语句一条都不跑——这是「Actor 必须自足」的由来。未命中时只多一次
// argv 扫描。
//
// 门控（无 #{actor} 不生成）不是优化，是正确性要求：这条守卫会让编译单元
// 无条件依赖 std/actor（进而 actor-proc / actor-wire / net / process），
// 给一个完全不用 Actor 的程序加上整套运行时。所以只在该单元真的定义了
// #{actor} 类型时才注入。

import (
	"fmt"
	"os"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// actorBootGuardSrc 是注入用的守卫语句源码。
//
// 写成源码再 parse，而不是手工构造 AST：语句形状（ExpressionStatement 包
// IfExpression，Condition 是 CallExpression）由 parser 保证。手工拼装一旦
// parser 改了降糖形状就会静默错位，而这条守卫的失败方式是「worker 照常跑完
// 顶层语句」——最难在测试里发现的错误。
//
// 🔴 调用的是**生成函数** `actor-worker-main`，不是 std 的 `actor.boot`：
// 守卫在 validateEntryProgram **之后**才注入（那时才知道合并后有哪些
// #{actor} 类型），而 worker 主循环必须按类型号分派到具体的 decode 函数，
// 那份分派表只能由编译器生成。std 的 `actor.boot` 保留给「用户手动引导」
// 场景（不含派发），两者不冲突。
const actorBootGuardSrc = "actor-worker-main() -> return\n"

// programDeclaresActor 判断程序中是否定义了 `#{actor}` 结构体。
//
// 只看类型定义，不看 `actor.*` 调用：一个没有 #{actor} 类型却调用 actor.spawn
// 的程序本来就编不过（spawn 需要类型号），没必要为它注入守卫。
func programDeclaresActor(prog *parser.Program) bool {
	if prog == nil {
		return false
	}
	for _, st := range prog.Statements {
		sd, ok := st.(*parser.StructDefinition)
		if !ok {
			continue
		}
		for _, a := range sd.GetAnnotations() {
			if a != nil && a.Key == "actor" {
				return true
			}
		}
	}
	return false
}

// parseActorBootGuard 解析出守卫语句。
func parseActorBootGuard() (parser.Statement, error) {
	p := parser.New(lexer.NewCached("__actor-boot-guard.no", actorBootGuardSrc))
	prog := p.ParseProgram()
	if len(prog.Errors) > 0 {
		return nil, fmt.Errorf("internal: actor boot guard does not parse: %v", prog.Errors)
	}
	if len(prog.Statements) == 0 {
		return nil, fmt.Errorf("internal: actor boot guard produced no statement")
	}
	return prog.Statements[0], nil
}

// injectActorBootGuard 在合并程序的顶层语句最前面插入守卫。
//
// 调用时机必须在 loadStdModulesOnDemand 之前：守卫里的 `actor.boot()` 是
// std 模块引用扫描的唯一线索，晚于它就没人去加载 std/actor 了。
//
// 插在 index 0 而不是 append：合成 main 按 pkg.Top 顺序 inline 顶层语句，
// 守卫必须是第一条。定义类节点（KStructDef 等）不参与 inline，所以插在它们
// 前面不影响任何布局。
func (a *compileAssembly) injectActorBootGuard() error {
	if a.actorGuardInjected {
		return nil
	}
	// 診斷開關：關掉注入以便反向驗證「守衛真的在起作用」——沒有它就只能
	// 靠讀 IR 猜。與 NOLANG_NO_OUT_BORROW 同款，只在排障時使用。
	if os.Getenv("NOLANG_NO_ACTOR_BOOT_GUARD") != "" {
		return nil
	}
	if !programDeclaresActor(a.merged) && !programDeclaresActor(a.program) {
		return nil
	}
	guard, err := parseActorBootGuard()
	if err != nil {
		return err
	}
	stmts := make([]parser.Statement, 0, len(a.merged.Statements)+1)
	stmts = append(stmts, guard)
	stmts = append(stmts, a.merged.Statements...)
	a.merged.Statements = stmts
	a.actorGuardInjected = true
	return nil
}
