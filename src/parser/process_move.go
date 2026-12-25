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
// 判据：只有裸 `ipc.ep` 是移动的 fd；str / []T 等快照值、`[]ipc.ep` 与含 ep
// 字段的 struct 容器、非标识符实参（`h.e` / `eps[0]` / 调用结果）交出去之后
// 父侧仍持有自己的副本，不在此列。交出点按与 expandOneProcess 同一口径算
// （prMoveNames），保证「诊断认为交出去的」与「真的交出去的」是同一批名字。
package parser

import (
	"reflect"
	"sort"

	"github.com/lizongying/nolang/lexer"
)

const (
	movedEventBranchStart = iota // 进入嵌套块：保存当前 moved 快照
	movedEventHandover           // pr 交出端点
	movedEventRebind             // 重新赋值，端点重新有效
	movedEventRead               // 读取端点
	movedEventBranchEnd          // 离开嵌套块：恢复进入时的 moved 快照
)

// movedEventPriority 决定同一源码位置上的事件先后：块头最先、块尾最后，
// 普通事件居中（同优先级按 seq 保持稳定顺序）。
func movedEventPriority(kind int) int {
	switch kind {
	case movedEventBranchStart:
		return 0
	case movedEventBranchEnd:
		return 2
	default:
		return 1
	}
}

type movedEndpointEvent struct {
	line, col int
	kind      int
	name      string
	tok       lexer.Token
	seq       int
	branchID  int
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

	// pass 0：嵌套函数（FunctionDefinition / FunctionLiteral）是另一个作用域，
	// 整棵跳过；其中的 pr 由各自函数自己的检查负责。
	skip := map[Node]bool{}
	markSkip := func(n Node) {
		walkValue(reflect.ValueOf(n), func(child Node) {
			skip[child] = true
		}, map[Node]bool{})
	}
	walkValue(reflect.ValueOf(fn.Body), func(n Node) {
		switch n.(type) {
		case *FunctionDefinition, *FunctionLiteral:
			markSkip(n)
		}
	}, map[Node]bool{})

	// pass 1：找所有未跳过的 pr，记下按移动语义交出的 ep 名字，并把 pr 的
	// 子树整体标记跳过。块体里的 `ipc.send(b, ...)` 是**子进程**在用捕获，
	// 合法；调用形态的实参是交出点本身，也不能当成父侧读取。
	var handovers []movedEndpointEvent
	walkValue(reflect.ValueOf(fn.Body), func(n Node) {
		if skip[n] {
			return
		}
		as, ok := n.(*ProcessSpawnStatement)
		if !ok || as == nil {
			return
		}
		var caps []*Parameter
		if as.Body != nil {
			caps = p.closureCaptures(as.Body, curFunc, selfTypeOfFunc(fn))
		}
		for _, name := range p.prMoveNames(as, curFunc, fn, caps) {
			handovers = append(handovers, movedEndpointEvent{
				line: as.Token.Line, col: as.Token.Column,
				kind: movedEventHandover, name: name, tok: as.Token,
			})
		}
		markSkip(as)
	}, map[Node]bool{})

	if len(handovers) == 0 {
		return
	}

	// pass 2：按源码顺序收集读 / 重绑 / 块边界事件。
	// 只有**裸标识符**重绑才算重新有效：`b.f = x` / `b[i] = x` 没有换掉 b 的
	// fd（反而还在读 b），不得当成 rebind —— 这是旧实现 leftMostIdent 的漏网。
	writeTargets := map[*Identifier]bool{}
	var events []movedEndpointEvent
	seq := 0
	addEvent := func(kind int, name string, tok lexer.Token, line, col, branchID int) {
		seq++
		events = append(events, movedEndpointEvent{
			line: line, col: col, kind: kind, name: name, tok: tok, seq: seq, branchID: branchID,
		})
	}
	addRebind := func(id *Identifier) {
		if id == nil || id.Value == "" {
			return
		}
		writeTargets[id] = true
		addEvent(movedEventRebind, id.Value, id.Token, id.Token.Line, id.Token.Column, 0)
	}
	branchSeq := 0
	walkValue(reflect.ValueOf(fn.Body), func(n Node) {
		if skip[n] {
			return
		}
		switch s := n.(type) {
		case *BlockStatement:
			// 分支作用域：进入块时快照 moved，离开块时恢复。块内的 rebind
			// 不能解除块外的 moved（块可能不执行）；块内的 handover（深层
			// pr 本就非法）也不外泄。`awy` 组块不算分支 —— 组内交接在组
			// 结束后仍然失效（TestMovedEndpointAfterGroupRejected）。
			if s != fn.Body && !s.IsAwaitGroup {
				branchSeq++
				id := branchSeq
				pos := s.Pos()
				end := s.EndPos()
				addEvent(movedEventBranchStart, "", lexer.Token{Line: pos.Line, Column: pos.Column}, pos.Line, pos.Column, id)
				addEvent(movedEventBranchEnd, "", lexer.Token{Line: end.Line, Column: end.Column}, end.Line, end.Column, id)
			}
		case *LetStatement:
			addRebind(s.Name)
		case *MultiAssignStatement:
			for _, t := range s.Targets {
				if id, ok := t.(*Identifier); ok {
					addRebind(id)
				}
			}
		case *AssignExpression:
			if id, ok := s.Left.(*Identifier); ok {
				addRebind(id)
			}
		case *UnwrapAssignStatement:
			addRebind(s.Name)
			if id, ok := s.Target.(*Identifier); ok {
				addRebind(id)
			}
		case *Identifier:
			if !writeTargets[s] && s.Value != "" {
				addEvent(movedEventRead, s.Value, s.Token, s.Token.Line, s.Token.Column, 0)
			}
		}
	}, map[Node]bool{})

	for i := range handovers {
		seq++
		handovers[i].seq = seq
		events = append(events, handovers[i])
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].line != events[j].line {
			return events[i].line < events[j].line
		}
		if events[i].col != events[j].col {
			return events[i].col < events[j].col
		}
		pi, pj := movedEventPriority(events[i].kind), movedEventPriority(events[j].kind)
		if pi != pj {
			return pi < pj
		}
		return events[i].seq < events[j].seq
	})

	moved := map[string]bool{}
	reported := map[string]bool{}
	type movedFrame struct {
		id    int
		saved map[string]bool
	}
	var stack []movedFrame
	cloneMoved := func() map[string]bool {
		cp := make(map[string]bool, len(moved))
		for k, v := range moved {
			if v {
				cp[k] = true
			}
		}
		return cp
	}
	for _, e := range events {
		switch e.kind {
		case movedEventBranchStart:
			stack = append(stack, movedFrame{id: e.branchID, saved: cloneMoved()})
		case movedEventBranchEnd:
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].id == e.branchID {
					moved = stack[i].saved
					stack = stack[:i]
					break
				}
			}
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

// prHandoverEndpoints 返回这条 pr 按移动语义交出的 ep 名字。
// 口径与 expandOneProcess / expandProcessGroup 逐字一致（共用 prMoveNames）。
func prHandoverEndpoints(p *Parser, as *ProcessSpawnStatement, curFunc string, fn *FunctionDefinition) []string {
	if p == nil || as == nil {
		return nil
	}
	var caps []*Parameter
	if as.Body != nil {
		caps = p.closureCaptures(as.Body, curFunc, selfTypeOfFunc(fn))
	}
	return p.prMoveNames(as, curFunc, fn, caps)
}
