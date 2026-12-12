// process_move.go — `pr` 交出端点后的父侧 use-after-move 诊断（设计稿 §3.6）。
//
// `parent-drop(keep)` 关掉的是父侧那份 fd，而变量里留下的 `f` 还是旧值 ——
// 内核可能已经把它分配给别的文件。所以交出去的端点按**移动**语义用：父侧
// 此后再读就是 use-after-move（自连、误关无辜 fd），且不会报错，只能靠
// 编译器在降糖期拦下。
//
// 为什么在 parser 而不是 checker：`pr` 是 parser 期糖，checker 拿到的已经是
// 展开后的树，交出动作只剩一个合成的 `parent-drop` 调用，认不出「用户把哪
// 个名字交出去了」。只有降糖这一刻还同时握着 pr 节点与 sem 型别表。
//
// 判据：只有 `ipc.ep` 是 fd，str / []T 等快照值交出去之后父侧副本仍有效。
// 交出点按与 expandOneProcess 相同的口径算（调用形态看实参型别，块形态看
// 捕获型别），保证「诊断认为交出去的」与「真的交出去的」是同一批名字。
package parser

import (
	"reflect"
	"sort"

	"github.com/lizongying/nolang/lexer"
)

const (
	movedEventHandover = iota // pr 交出端点
	movedEventRebind          // 重新赋值，端点重新有效
	movedEventRead            // 读取端点
)

type movedEndpointEvent struct {
	line, col int
	kind      int
	name      string
	tok       lexer.Token
}

// checkMovedEndpointUses 扫一个函数：`pr` 交出的 ep 名字，在交出之后到
// 重新赋值之前，父侧不得读取。
//
// 必须在 expandProcessGroup 改写函数体**之前**跑 —— 改完之后 pr 节点已经
// 换成 fork 序列，交出点无从辨认。调用方是 expandProcessSpawns 的
// FunctionDefinition 分支。
func (p *Parser) checkMovedEndpointUses(fn *FunctionDefinition) {
	if p == nil || p.sem == nil || fn == nil || fn.Body == nil {
		return
	}
	curFunc := fn.Name

	// pass 1：找所有 pr，记下交出的 ep 名字，并把 pr 的子树整体标记跳过。
	// 块体里的 `ipc.send(b, ...)` 是**子进程**在用捕获，合法；调用形态的实参
	// 是交出点本身，也不能当成父侧读取。
	skip := map[Node]bool{}
	var handovers []movedEndpointEvent
	walkValue(reflect.ValueOf(fn.Body), func(n Node) {
		as, ok := n.(*ProcessSpawnStatement)
		if !ok {
			return
		}
		for _, c := range prHandoverEndpoints(p, as, curFunc, fn) {
			handovers = append(handovers, movedEndpointEvent{
				line: as.Token.Line, col: as.Token.Column,
				kind: movedEventHandover, name: c, tok: as.Token,
			})
		}
		walkValue(reflect.ValueOf(as), func(child Node) {
			skip[child] = true
		}, map[Node]bool{})
	}, map[Node]bool{})

	if len(handovers) == 0 {
		return
	}

	// pass 2：按源码顺序收集三种事件。写目标的 Identifier 不当成读取，
	// 并把该名字标记为「重新有效」。
	writeTargets := map[*Identifier]bool{}
	var events []movedEndpointEvent
	addRebind := func(id *Identifier) {
		if id == nil || id.Value == "" {
			return
		}
		writeTargets[id] = true
		events = append(events, movedEndpointEvent{
			line: id.Token.Line, col: id.Token.Column,
			kind: movedEventRebind, name: id.Value, tok: id.Token,
		})
	}
	walkValue(reflect.ValueOf(fn.Body), func(n Node) {
		if skip[n] {
			return
		}
		switch s := n.(type) {
		case *LetStatement:
			addRebind(s.Name)
		case *MultiAssignStatement:
			for _, t := range s.Targets {
				addRebind(leftMostIdent(t))
			}
		case *AssignExpression:
			addRebind(leftMostIdent(s.Left))
		case *UnwrapAssignStatement:
			addRebind(s.Name)
			addRebind(leftMostIdent(s.Target))
		case *Identifier:
			if !writeTargets[s] && s.Value != "" {
				events = append(events, movedEndpointEvent{
					line: s.Token.Line, col: s.Token.Column,
					kind: movedEventRead, name: s.Value, tok: s.Token,
				})
			}
		}
	}, map[Node]bool{})

	events = append(events, handovers...)
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].line != events[j].line {
			return events[i].line < events[j].line
		}
		return events[i].col < events[j].col
	})

	moved := map[string]bool{}
	reported := map[string]bool{}
	for _, e := range events {
		switch e.kind {
		case movedEventHandover:
			moved[e.name] = true
		case movedEventRebind:
			delete(moved, e.name)
		case movedEventRead:
			if !moved[e.name] || reported[e.name] {
				continue
			}
			// 每个名字每函数只报一次：同一条语句里的多次读（比如
			// `ipc.send(b, b.f)`）是同一个错误，重复打只会淹掉别的信息。
			reported[e.name] = true
			p.errorf(e.tok, "acmved01", "E_AC_MOVED_ENDPOINT",
				"'%s' was handed to a child process by 'pr' and is no longer valid in the parent: fork closes the parent's copy, so reading it here uses a stale descriptor; keep the other endpoint for the parent, or rebind '%s' to a fresh endpoint before reading it",
				e.name, e.name)
		}
	}
}

// prHandoverEndpoints 返回这条 pr 真正交给子进程的 ep 名字。
// 口径与 expandOneProcess 的 ②「端点交接」逐字一致：调用形态从实参筛型别，
// 块形态从捕获筛型别。两处若分叉，诊断就会漏报或误报。
func prHandoverEndpoints(p *Parser, as *ProcessSpawnStatement, curFunc string, fn *FunctionDefinition) []string {
	var out []string
	isEndpoint := func(value string) bool {
		t, hit := p.funcVarType(curFunc, value)
		return hit && t == "ipc.ep"
	}
	if as.Body != nil {
		for _, c := range p.closureCaptures(as.Body, curFunc, selfTypeOfFunc(fn)) {
			if c.Type != nil && c.Type.String() == "ipc.ep" {
				out = append(out, c.Name)
			}
		}
		return out
	}
	ce, ok := as.Call.(*CallExpression)
	if !ok {
		return out
	}
	for _, a := range ce.Arguments {
		id, ok := a.(*Identifier)
		if ok && id.Value != "" && isEndpoint(id.Value) {
			out = append(out, id.Value)
		}
	}
	return out
}
