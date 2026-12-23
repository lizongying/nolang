// spawn_hierarchy.go — `co` / `th` 调用形态目标函数体的 spawn 层级校验。
//
// 规则（2026-12-23）：co 下不能再 th、pr；th 下不能 pr。
//
// parser/spawn_scope.go 管的是**词法块嵌套**（`co { ... }` / `th { ... }` 里
// 直接写 th / pr）。调用形态 `co f()` / `th f()` 的目标函数体是另一份源码，
// 里面可以自己开 `awy { ... }` 组；若那组里出现 th / pr，就等价于在 co / th
// 的执行体里派生了更重的边界，组尾等待会阻塞协作调度器或产生多线程 fork。
// 本 pass 在 checker 层拦下这类跨函数写法，报与 parser 同一组诊断与原因。
//
// 只查**直接目标函数体**，不做跨函数传递闭包：调用链更深的 spawn 由各自
// 函数自身的 `co` / `th` 节点触发另一轮检查（见用户裁定的「块嵌套 +
// 直接目标函数」范围）。
package checker

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

type targetSpawnKind uint8

const (
	targetCo targetSpawnKind = iota + 1
	targetTh
)

// ValidateSpawnHierarchy checks the body of every function targeted by a
// call-form `co f(...)` or `th f(...)`.
func ValidateSpawnHierarchy(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	byName := map[string][]*parser.FunctionDefinition{}
	byBase := map[string][]*parser.FunctionDefinition{}
	add := func(fd *parser.FunctionDefinition) {
		if fd == nil || fd.Body == nil {
			return
		}
		byName[fd.Name] = append(byName[fd.Name], fd)
		if i := strings.LastIndex(fd.Name, "."); i >= 0 {
			base := fd.Name[i+1:]
			byBase[base] = append(byBase[base], fd)
		}
	}
	for _, stmt := range program.Statements {
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			add(s)
		case *parser.LetStatement:
			if fl, ok := s.Value.(*parser.FunctionLiteral); ok && s.Name != nil {
				add(&parser.FunctionDefinition{
					Name:          s.Name.Value,
					FuncSignature: fl.FuncSignature,
					Body:          fl.Body,
				})
			}
		}
	}
	if len(byName) == 0 {
		return nil
	}

	var results []ValidateResult
	seen := map[string]bool{}
	parser.WalkProgramNodes(program, func(n parser.Node) {
		co, ok := n.(*parser.CoExpression)
		if !ok {
			return
		}
		call, ok := co.Call.(*parser.CallExpression)
		if !ok {
			return // 块形态由 parser 的词法作用域栈校验
		}
		kind := targetCo
		if co.IsThread {
			kind = targetTh
		}
		for _, fd := range resolveCoCallee(call.Function, byName, byBase) {
			for _, r := range checkSpawnTargetBody(fd.Body, kind) {
				key := fmt.Sprintf("%s:%d:%d", r.TraceID, r.Line, r.Column)
				if !seen[key] {
					seen[key] = true
					results = append(results, r)
				}
			}
		}
	})
	return results
}

func checkSpawnTargetBody(body *parser.BlockStatement, parent targetSpawnKind) []ValidateResult {
	var results []ValidateResult
	reportPr := func(tok lexer.Token) {
		if parent == targetCo {
			results = append(results, spawnHierarchyDiag(tok.Line, tok.Column, "c0prnest"))
		} else if parent == targetTh {
			results = append(results, spawnHierarchyDiag(tok.Line, tok.Column, "thprnest"))
		}
	}
	walkASTNodes(reflect.ValueOf(body), func(n parser.Node) bool {
		switch s := n.(type) {
		case *parser.CoExpression:
			if parent == targetCo && s.IsThread {
				results = append(results, spawnHierarchyDiag(s.Token.Line, s.Token.Column, "c0thnest"))
			}
			return false // 内部节点由 parser 词法栈或外层 WalkProgramNodes 另行处理
		case *parser.CallExpression:
			// `pr` 在 parser 期已降糖为 process.process-fork()，保留了原 pr 的 Token。
			// checker 看到的是降糖后的树，故以该合成调用识别跨函数写法里的 pr。
			if isLoweredProcessFork(s) {
				reportPr(s.Token)
			}
		case *parser.ProcessSpawnStatement:
			// SkipLowering 路径下尚未展开的原始节点。
			reportPr(s.Token)
			return false
		}
		return true
	}, map[parser.Node]bool{})
	return results
}

func isLoweredProcessFork(call *parser.CallExpression) bool {
	dot, ok := call.Function.(*parser.DotExpression)
	if !ok || dot.Property != "process-fork" {
		return false
	}
	recv, ok := dot.Receiver.(*parser.Identifier)
	return ok && recv.Value == "process"
}

func spawnHierarchyDiag(line, col int, id string) ValidateResult {
	var msg string
	// i18n.T 要求字面量 ID 与字面量默认文案，供 msgscan 抽取进 en.noml。
	switch id {
	case "c0thnest":
		msg = i18n.T("c0thnest",
			"'th' cannot be spawned inside a 'co' coroutine: 'th' is a real OS thread joined at the group tail, and blocking that thread would stall the cooperative scheduler; put 'th' directly in the 'awy { ... }' group instead")
	case "c0prnest":
		msg = i18n.T("c0prnest",
			"'pr' cannot be spawned inside a 'co' coroutine: 'pr' forks a child process and waits for it at the group tail, which would block the cooperative scheduler and clone its state into the child; put 'pr' directly in the 'awy { ... }' group instead")
	case "thprnest":
		msg = i18n.T("thprnest",
			"'pr' cannot be spawned inside a 'th' OS thread: fork from a multithreaded process leaves only the calling thread alive in the child with locks left inconsistent; put 'pr' directly in the 'awy { ... }' group instead")
	}
	return ValidateResult{
		TraceID: id,
		Line:    line,
		Column:  col,
		Message: msg,
	}
}

// walkASTNodes visits AST nodes in v depth-first. Returning false from visit
// stops descending into that node's children (used at spawn boundaries).
func walkASTNodes(v reflect.Value, visit func(parser.Node) bool, onPath map[parser.Node]bool) {
	switch v.Kind() {
	case reflect.Invalid:
		return
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		walkASTNodes(v.Elem(), visit, onPath)
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		if v.CanInterface() {
			if n, ok := v.Interface().(parser.Node); ok {
				if onPath[n] {
					return
				}
				onPath[n] = true
				keep := visit(n)
				if keep {
					walkASTNodes(v.Elem(), visit, onPath)
				}
				delete(onPath, n)
				return
			}
		}
		walkASTNodes(v.Elem(), visit, onPath)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).CanInterface() {
				walkASTNodes(v.Field(i), visit, onPath)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walkASTNodes(v.Index(i), visit, onPath)
		}
	}
}
