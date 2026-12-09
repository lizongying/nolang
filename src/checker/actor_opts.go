package checker

// actor_opts.go — `actor.opts` 里「已声明、但运行时从不读」的字段报错。
//
// 为什么需要它：`actor.opts` 在 P1 一次性把所有阶段的字段都声明了出来，
// 当时的理由写在 src/std/actor.no 的注释里 —— 「用户写了 opts 却被静默忽略，
// 比字段不存在编译失败难查得多」。但声明之后，真正被生成代码读走的只有
// call-timeout-ms / restart / restart-max 三项（见 src/build/actor_codec.go
// 的 buildActorSpawnSource）。
//
// 于是这三个字段落在最坏的位置：**checker 接受、运行时无视、没有任何输出**。
// 用户写 `actor.opts{mailbox-bytes: 1 << 20}` 是想限住那个 Actor 的信箱
// （背压的边界），实际拿到的仍是模块常量 64 MiB；写 `env` / `dir` 是想让
// 子进程在特定环境与工作目录里跑，实际子进程继承父进程的。这三者都不是
// 「暂时没实现」，而是**已经承诺过语义、却静默不生效**，所以报硬错误。
//
// 反过来的那一半同样重要：`name` / `register` 是 P5/P6 的预留位，
// 它们「现在写不报错」是有意的（`ac` 的配置块要能一次写全，tests/actor-ac.no
// 也明确钉住 `it.register` 不报错）。把它们一起报错会把「预留」变成
// 「不可写」，那是另一种失真。
//
// ⚠️ P5 之后 `at` 与 `addr` 都**生效**了（生成的 spawn 会读它们，见
// buildActorSpawnSource 的远程分支与子节点分支），`addr` 的生效入口不再是
// 「顶层 actor.node」那一个 —— `opts{addr}` 现在真的会让那个 Actor 独占一个
// 地址、成为一个节点。两者都不在本表里。
//
// 但「生效」不等于「什么组合都成立」：`restart` 与这两条链路互斥，见
// aopt3c3c 的注释。
//
// 所以这里的判据不是「有没有实现」，而是「写了会不会让人误判行为已生效」：
// 前三个会（背压 / 环境 / 工作目录都是用户可感知的语义），后两个不会
// （连不上网络、注册不上会立刻暴露）。

import (
	"fmt"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// actorOptsUnconsumed 是「已声明但运行时从不读」的字段集。
//
// 加字段时请同步改三处：src/std/actor.no 的注释、本表、
// docs/design/nolang-actor.md §2.3。删字段（某个阶段落地）时从本表移除即可。
var actorOptsUnconsumed = map[string]string{
	// mailbox-bytes 要走 HELLO 才能到子进程（信箱是进程内单例，现在读的是
	// actor-pump 的模块常量 MAILBOX-BYTES）。见设计 §5.5 与 P4 待办。
	"mailbox-bytes": "the mailbox limit is a per-process constant today",
	// env / dir 是 child-boot 的 exec 环境，P2 只落了 opts 的字段声明。
	"env": "child processes inherit the parent environment",
	"dir": "child processes start in the parent working directory",
}

// ValidateActorOpts 报出 `actor.opts{...}` 里被静默忽略的字段，以及两条
// 互斥的链路要求同时出现。
//
// 只看**字面量**：`o = actor.opts{...}` 之后传变量给 spawn 的写法，字面量
// 本身仍在树里，所以变量路径也覆盖得到（这是按字面量而非按 spawn 实参定位的
// 理由 —— 后者会漏掉先赋给变量再用的写法）。
//
// 只认全名 `actor.opts`：`opts` 是 std 里很常见的短名（bufio.writer 之类），
// 裸名匹配会误伤用户自己的结构体。
func ValidateActorOpts(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var out []ValidateResult
	seen := map[string]bool{}
	parser.WalkProgramNodes(program, func(n parser.Node) {
		sl, ok := n.(*parser.StructLiteral)
		if !ok || sl == nil || sl.Type != "actor.opts" {
			return
		}
		var atField, addrField, restartField *parser.StructField
		for _, f := range sl.Fields {
			if f == nil {
				continue
			}
			if f.Name == "at" {
				atField = f
			}
			if f.Name == "addr" {
				addrField = f
			}
			if f.Name == "restart" {
				restartField = f
			}
			why, bad := actorOptsUnconsumed[f.Name]
			if !bad {
				continue
			}
			line, col := f.Token.Line, f.Token.Column
			key := fmt.Sprintf("%d:%d:%s", line, col, f.Name)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ValidateResult{
				Line:    line,
				Column:  col,
				File:    semSourceFile(program, n),
				TraceID: "aopt1a1a",
				Message: i18n.T("aopt1a1a",
					"actor.opts field %q is declared but not consumed by the runtime yet: setting it has no effect (%s)",
					f.Name, why),
			})
		}

		// at 与 addr 是两条**互相排斥**的链路要求（设计 §2.7）：一个 Actor
		// 要么在远端节点上拉起（`at`），要么自己独立成一个节点（`addr`）。
		// 同时给两个时没有任何一条能同时满足 —— 所以不管运行时怎么选，都
		// 有一半意图被静默丢掉。
		//
		// 判据是「字段出现」而不是「值非空」：`at: ''` 这种显式置空是罕见的
		// 写法，而为了它去解字段表达式（字符串字面量 / 变量 / 拼接）会把一条
		// 一眼能看懂的规则变成一个只能半覆盖的静态分析。宁可让显式置空的写法
		// 报一次错，也不要让「两个字段都写了」这种更常见的误解漏过去。
		if atField != nil && addrField != nil {
			line, col := atField.Token.Line, atField.Token.Column
			key := fmt.Sprintf("%d:%d:at+addr", line, col)
			if !seen[key] {
				seen[key] = true
				out = append(out, ValidateResult{
					Line:    line,
					Column:  col,
					File:    semSourceFile(program, n),
					TraceID: "aopt2b2b",
					Message: i18n.T("aopt2b2b",
						"actor.opts cannot set both at and addr: an Actor either starts on a remote node (at) or becomes its own node (addr)"),
				})
			}
		}
		// restart 与这两条链路互斥（aopt3c3c）：`at` 的父在另一个节点，
		// `addr` 的子节点要重新 dial —— 两种情形的「重拉」都不在发起者的
		// 进程里发生，那条链路也就没人重新建立。写了 `restart: on-failure`
		// 却拿到一个永远不重拉的子，正是这一档要防的误判。
		if (atField != nil || addrField != nil) && restartField != nil && !actorOptsRestartIsNever(restartField.Value) {
			line, col := restartField.Token.Line, restartField.Token.Column
			key := fmt.Sprintf("%d:%d:restart+link", line, col)
			if !seen[key] {
				seen[key] = true
				out = append(out, ValidateResult{
					Line:    line,
					Column:  col,
					File:    semSourceFile(program, n),
					TraceID: "aopt3c3c",
					Message: i18n.T("aopt3c3c",
						"actor.opts cannot combine restart with at or addr: supervision and respawn live in the creating process, and it does not own a remote node link (write restart: never to silence this)"),
				})
			}
		}
	})
	return out
}

// actorOptsRestartIsNever 判断 `restart` 的**字面量**取值是否为 never。
//
// 只看字面量：`restart: r`（变量）一律按「可能不是 never」处理 —— 静态分析
// 到这里就停，比假装能解开变量更诚实。代价是把变量路径误报成错误；而修法
// （写成字面量）比「默默不重拉」便宜得多。
func actorOptsRestartIsNever(v parser.Expression) bool {
	id, ok := v.(*parser.Identifier)
	if !ok || id == nil {
		return false
	}
	return id.Value == "never"
}
