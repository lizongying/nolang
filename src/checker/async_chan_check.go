// async_chan_check.go — 异步上下文中的阻塞通道调用与 try-recv 轮询检测。
//
// 背景（.agents/specs/async-th-channel.md §4）：
//
//  1. `th` 内统一使用异步执行模型，`co` / `th` 目标经无色 `-async` 单态化成为
//     可挂起协程；源码没有 `async` 关键字，异步性完全由调用图推断。
//  2. channel 只提供异步 `recv()` / `send()`；阻塞式 `ch <- v`、
//     `<- ch: { ... }`、阻塞版 `recv-timeout()` 不允许出现在异步上下文中。
//  3. `try-recv()` 已弃用（wysk312n）；无挂起点的轮询循环额外报 trypol01。
//
// checker 在合并 AST 层看不到 HIR 的 asyncColored 结果，因此以 `co` / `th`
// spawn 根 + `-async` 推断产物为种子，复用 spawnCallGraph.reachableFrom 做
// 传递闭包，包装函数无法绕过。诊断由 lint.go 包装为 HINT / WARNING，不改
// 运行期、不阻断既有合法代码（按黄金法则先统计再迁移）。
package checker

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

const (
	asyncChanBlockTraceID = "asychblk"
	tryRecvPollTraceID    = "trypol01"
)

// ValidateAsyncChanCalls 返回异步上下文中的阻塞通道操作与 try-recv 轮询诊断。
func ValidateAsyncChanCalls(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	graph := newSpawnCallGraph(program)
	if graph.size() == 0 {
		return nil
	}
	v := &asyncChanValidator{
		program: program,
		graph:   graph,
		roots:  map[*parser.FunctionDefinition]bool{},
		bodies: map[*parser.BlockStatement]bool{},
		seen:   map[string]bool{},
	}
	// 种子 1：所有 `co` / `th` spawn 目标与块形态 spawn 的 body。
	parser.WalkProgramNodes(program, func(n parser.Node) {
		co, ok := n.(*parser.CoExpression)
		if !ok {
			return
		}
		if call, ok := co.Call.(*parser.CallExpression); ok {
			for _, ref := range graph.resolve(call.Function, "", "") {
				v.roots[ref.fd] = true
			}
		}
		if fl, ok := co.Call.(*parser.FunctionLiteral); ok && fl.Body != nil {
			v.bodies[fl.Body] = true
		}
	})
	// 种子 2：推断产物 `-async` 克隆（可能来自顶层直调的可挂起函数，无显式 co/th）。
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok && strings.HasSuffix(fd.Name, "-async") {
			v.roots[fd] = true
		}
	}
	// 传递闭包：包装函数可达的阻塞调用同样命中。
	for fd := range v.roots {
		if fd == nil {
			continue
		}
		graph.forEachReachable(spawnFuncRef{fd: fd}, func(cur spawnFuncRef) {
			if cur.fd != nil && cur.fd.Body != nil {
				v.bodies[cur.fd.Body] = true
			}
		})
	}
	for body := range v.bodies {
		v.scanBody(body)
	}
	// try-recv 轮询检测面向所有循环（不只异步上下文）：try-recv 已整体弃用，
	// 无挂起点的忙等循环在同步代码里同样会饿死协作调度器。
	parser.WalkProgramNodes(program, func(n parser.Node) {
		if fs, ok := n.(*parser.ForStatement); ok {
			v.checkTryRecvPoll(fs)
		}
	})
	return v.results
}

type asyncChanValidator struct {
	program *parser.Program
	graph   *spawnCallGraph
	roots   map[*parser.FunctionDefinition]bool
	bodies  map[*parser.BlockStatement]bool
	seen    map[string]bool
	results []ValidateResult
}

func (v *asyncChanValidator) add(tok lexer.Token, node parser.Node, id, msg string) {
	key := fmt.Sprintf("%s:%s:%d:%d", id, semSourceFile(v.program, node), tok.Line, tok.Column)
	if v.seen[key] {
		return
	}
	v.seen[key] = true
	v.results = append(v.results, ValidateResult{
		TraceID: id,
		File:    semSourceFile(v.program, node),
		Line:    tok.Line,
		Column:  tok.Column,
		Message: msg,
	})
}

func (v *asyncChanValidator) scanBody(body *parser.BlockStatement) {
	if body == nil {
		return
	}
	walkASTNodes(reflect.ValueOf(body), func(n parser.Node) bool {
		switch s := n.(type) {
		case *parser.ChanSendStatement:
			v.add(s.Token, s, asyncChanBlockTraceID, i18n.T("asychblk",
				"blocking channel operation is forbidden in an async context (reached from a co/th spawn); use async ch.recv() / ch.send() instead"))
		case *parser.ForStatement:
			if s.IterRange != nil && s.IterRange.IsChan && !s.IterRange.IsSelect {
				v.add(s.Token, s, asyncChanBlockTraceID, i18n.T("asychblk",
					"blocking channel operation is forbidden in an async context (reached from a co/th spawn); use async ch.recv() / ch.send() instead"))
			}
		case *parser.CallExpression:
			if isBlockingChanRecvTimeout(s) {
				v.add(s.Token, s, asyncChanBlockTraceID, i18n.T("asychblk",
					"blocking channel operation is forbidden in an async context (reached from a co/th spawn); use async ch.recv() / ch.send() instead"))
			}
		}
		return true
	}, map[parser.Node]bool{})
}

// isBlockingChanRecvTimeout 识别 `ch.recv-timeout(ms)` 形态（兼容限定名调用）。
func isBlockingChanRecvTimeout(call *parser.CallExpression) bool {
	if call == nil {
		return false
	}
	switch f := call.Function.(type) {
	case *parser.DotExpression:
		return f.Property == "recv-timeout"
	case *parser.Identifier:
		return f.Value == "chan.recv-timeout" || strings.HasSuffix(f.Value, ".chan.recv-timeout")
	}
	return false
}

// checkTryRecvPoll 报告「循环内全部通道消费仅靠 try-recv() 且无挂起点」的忙等。
func (v *asyncChanValidator) checkTryRecvPoll(fs *parser.ForStatement) {
	if fs == nil || fs.Body == nil || (fs.IterRange != nil && fs.IterRange.IsChan) {
		return
	}
	hasTryRecv := false
	hasSuspend := false
	walkASTNodes(reflect.ValueOf(fs.Body), func(n parser.Node) bool {
		switch s := n.(type) {
		case *parser.ChanSendStatement:
			hasSuspend = true
		case *parser.ForStatement:
			if s.IterRange != nil && (s.IterRange.IsChan || s.IterRange.IsSelect) {
				hasSuspend = true
			}
		case *parser.CallExpression:
			switch prop := callPropertyName(s); prop {
			case "try-recv":
				hasTryRecv = true
			case "recv", "send", "recv-timeout", "async-yield", "sleep-ms", "select":
				hasSuspend = true
			}
		}
		return true
	}, map[parser.Node]bool{})
	if hasTryRecv && !hasSuspend {
		v.add(fs.Token, fs, tryRecvPollTraceID, i18n.T("trypol01",
			"try-recv() busy-wait loop without a suspension point; use async recv() or select() instead"))
	}
}

func callPropertyName(call *parser.CallExpression) string {
	if call == nil {
		return ""
	}
	switch f := call.Function.(type) {
	case *parser.DotExpression:
		return f.Property
	case *parser.Identifier:
		if i := strings.LastIndex(f.Value, "."); i >= 0 {
			return f.Value[i+1:]
		}
		return f.Value
	}
	return ""
}
