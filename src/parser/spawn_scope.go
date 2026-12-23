// spawn_scope.go — `co` / `th` / `pr` 的层级约束与词法作用域。
//
// 并发组 `awy { ... }` 内三种 spawn 平级，但 **spawn 体内部不可再往下派生**
// 更重的执行边界（2026-12-23）：
//
//	co 下不能再 th、pr
//	th 下不能 pr
//
// 原因是组尾等待会阻塞所在执行体：
//   - `co` 是 -async 单态化的协作协程，跑在协作调度器上。`th` 的组尾
//     `pthread_join` 会阻塞那条 OS 线程，连带卡死调度器上所有其他协程；
//     `pr` 的组尾 `task-group.wait-all` 同样阻塞调度器，且 `fork` 会把
//     协程调度器状态复制进子进程。
//   - `th` 是真 OS 线程。`pr` 走 `fork`，多线程进程 fork 后子进程只剩调用
//     线程存活，锁与其他线程状态不一致；`pr` 的组尾 wait-all 也挂在 `awy`
//     组上，而不是线程里。
//
// 本文件只管**词法嵌套**（`co { ... }` / `th { ... }` 块体里的 spawn）。
// 调用形态的目标函数体（`co f()` / `th f()` 中 f 内部开 awy 组起 th / pr）
// 由 checker 的 ValidateSpawnHierarchy 检查。
package parser

import "github.com/lizongying/nolang/lexer"

type spawnKind uint8

const (
	spawnCo spawnKind = iota + 1
	spawnTh
	spawnPr
)

// reportNestedSpawn 按当前词法 spawn 块栈检查 kind 是否被禁，禁则报带具体
// 原因的诊断；返回 true 表示已报，调用方不再报泛化的「只能在 awy 组内」。
//
// 三个 errorf 的字面量 ID 与文案供 msgscan 抽进 en.noml。
func (p *Parser) reportNestedSpawn(tok lexer.Token, kind spawnKind) bool {
	for i := len(p.spawnScopes) - 1; i >= 0; i-- {
		switch p.spawnScopes[i] {
		case spawnCo:
			if kind == spawnTh {
				p.errorf(tok, "c0thnest", "E_CO_TH_NESTED",
					"'th' cannot be spawned inside a 'co' coroutine: 'th' is a real OS thread joined at the group tail, and blocking that thread would stall the cooperative scheduler; put 'th' directly in the 'awy { ... }' group instead")
				return true
			}
			if kind == spawnPr {
				p.errorf(tok, "c0prnest", "E_CO_PR_NESTED",
					"'pr' cannot be spawned inside a 'co' coroutine: 'pr' forks a child process and waits for it at the group tail, which would block the cooperative scheduler and clone its state into the child; put 'pr' directly in the 'awy { ... }' group instead")
				return true
			}
		case spawnTh:
			if kind == spawnPr {
				p.errorf(tok, "thprnest", "E_TH_PR_NESTED",
					"'pr' cannot be spawned inside a 'th' OS thread: fork from a multithreaded process leaves only the calling thread alive in the child with locks left inconsistent; put 'pr' directly in the 'awy { ... }' group instead")
				return true
			}
		}
	}
	return false
}

// resetGroupContext 保存并归零协程组深度与 spawn 词法栈，供函数体解析使用。
// 函数体是独立执行边界，不是外层 spawn 块的词法延续；defer 返回的闭包负责恢复。
func (p *Parser) resetGroupContext() func() {
	savedDepth := p.awaitGroupDepth
	savedScopes := p.spawnScopes
	p.awaitGroupDepth = 0
	p.spawnScopes = nil
	return func() {
		p.awaitGroupDepth = savedDepth
		p.spawnScopes = savedScopes
	}
}

// withSpawnScope 在一个 spawn 块体（`co { ... }` / `th { ... }` / `pr { ... }`）
// 的解析期间压入该层的 kind。块体不是外层 `awy` 组的直接语句，故组深度归零。
func (p *Parser) withSpawnScope(kind spawnKind, parse func() *BlockStatement) *BlockStatement {
	savedDepth := p.awaitGroupDepth
	savedScopes := p.spawnScopes
	p.awaitGroupDepth = 0
	p.spawnScopes = append(append([]spawnKind(nil), savedScopes...), kind)
	body := parse()
	p.awaitGroupDepth = savedDepth
	p.spawnScopes = savedScopes
	return body
}
