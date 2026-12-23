// thread_capture.go — `th` 引入的外部变量安全规则。
//
// 规则（2026-12-23）：`th` 引入的外部变量只能是以下两类之一：
//
//  1. 线程安全类型：`atomic.word` / `sync.mutex` / `sync.rwlock` / `sync.cond` /
//     `chan[T]`。这些类型跨 `th` 传参或块捕获时，深拷贝后仍指向同一份受同步
//     保护的内部状态（原子地址 / 运行时通道句柄），可以在多个线程间安全共享。
//  2. 只读的：
//     - `th { ... }` 捕获的外层局部（含方法接收者 `self`、外层参数）：块内只读，
//     不做赋值、字段/下标写入或可变方法调用 —— 捕获值是 spawn 边界的副本，
//     写只落在副本上、父侧看不见；
//     - 模块级变量：整个程序里没有写点（常量），读它在哪个线程里都一样。
//
// 违反分两条诊断：
//
//	thcapw01  th { ... } 块内写入一个非线程安全类型的捕获变量
//	thcapg01  th 块或 th 调用形态的目标函数体引用了可写且非线程安全类型的
//	          模块级变量
//
// 只查**直接**目标函数体，不做跨函数传递闭包（与 ValidateSpawnHierarchy 同一
// 范围口径）：块形态看块体，调用形态看被调函数体本身。
//
// 已知边界：`try-lock` / `atomic.load` 这类读-改-写原语通过函数参数接收对象，
// 不在「写捕获」的赋值/可变方法形态里；安全类型白名单按型别拼写判定，不穿透
// 用户自定义 struct 的字段。若用户 struct 只包了锁/原子字却没有出现在白名单，
// 会被保守地判为非线程安全（请显式捕获其 atomic/sync 部件）。
package checker

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// thWritableGlobals 是「按来源文件分组的可写模块级变量名」表。
// 合并后的 program 横跨 std 与用户模块，同名大写全局（如 BUF / DATA）可能
// 各自属于不同模块；按文件分组避免把 std 的可写全局误算到用户模块头上。
type thWritableGlobals map[string]map[string]bool

// ValidateThreadCapture 检查每个 `th` spawn 引入的外部变量是否安全。
func ValidateThreadCapture(program *parser.Program, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	v := &thCaptureValidator{
		program:        program,
		view:           view,
		mutableMethods: collectMutableMethods(program),
		seen:           map[string]bool{},
	}
	v.writable = collectThreadWritableGlobals(program, v.mutableMethods)
	v.indexFuncs()

	for _, stmt := range program.Statements {
		file := semSourceFile(program, stmt)
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			if s.Body == nil {
				continue
			}
			v.checkFuncBody(file, s.Name, s.Parameters, s.Results, threadSelfType(s.Results), s.Body)
		case *parser.LetStatement:
			if fl, ok := s.Value.(*parser.FunctionLiteral); ok && s.Name != nil && fl.Body != nil {
				v.checkFuncBody(file, s.Name.Value, fl.Parameters, fl.Results, threadSelfType(fl.Results), fl.Body)
				continue
			}
			v.checkTopLevelStmt(file, stmt)
		default:
			v.checkTopLevelStmt(file, stmt)
		}
	}
	return v.results
}

type thCaptureValidator struct {
	program        *parser.Program
	view           *THIRView
	writable       thWritableGlobals
	mutableMethods map[string]bool
	seen           map[string]bool
	results        []ValidateResult

	// byName / byBase 是 `th f()` 调用形态的目标函数索引（含方法与非方法，
	// 与 spawn_hierarchy 的 resolveCoCallee 同一口径），每个条目带自己的来源文件。
	byName map[string][]thFuncRef
	byBase map[string][]thFuncRef
}

type thFuncRef struct {
	fd   *parser.FunctionDefinition
	file string
}

// threadSafeRawType 判断型别拼写是否线程安全。
//
// 这几个类型的共同点：跨 `th` 传参 / 块捕获时，值拷贝后仍指向同一份内部共享
// 状态（atomic.word 的 p 地址、sync.* 内嵌的 atomic.word、chan[T] 的运行时
// 句柄）。其它类型（包括用户 struct、切片、str）在 spawn 边界被深拷贝，写只
// 落在副本上。
func threadSafeRawType(raw string) bool {
	raw = strings.TrimSpace(raw)
	switch raw {
	case "atomic.word", "sync.mutex", "sync.rwlock", "sync.cond":
		return true
	}
	return strings.HasPrefix(raw, "chan[")
}

// threadSelfType 取方法接收者（Results[0] 名为 self）的声明型别。
func threadSelfType(results []*parser.Parameter) string {
	if len(results) == 0 || results[0] == nil {
		return ""
	}
	if results[0].Name == "self" && results[0].Type != nil {
		return results[0].Type.String()
	}
	return ""
}

func threadPosBefore(a, b lexer.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}

// threadIsModuleLevelName 与 parser/process_capture.go 的 isModuleLevelName
// 同判据：整名不含小写且至少一个大写。
func threadIsModuleLevelName(name string) bool {
	if name == "" {
		return false
	}
	hasUpper := false
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z':
			return false
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		}
	}
	return hasUpper
}

// threadLeftMostIdent 取赋值目标最左侧的标识符：X / X[i] / X.f 都给 X。
func threadLeftMostIdent(e parser.Expression) *parser.Identifier {
	for i := 0; i < 16; i++ {
		switch x := e.(type) {
		case *parser.Identifier:
			return x
		case *parser.IndexExpression:
			e = x.Left
		case *parser.DotExpression:
			e = x.Receiver
		case *parser.GroupedExpression:
			e = x.Expression
		default:
			return nil
		}
	}
	return nil
}

func threadWalkStmt(stmt parser.Statement, visit func(parser.Node)) {
	if stmt == nil || visit == nil {
		return
	}
	parser.WalkProgramNodes(&parser.Program{Statements: []parser.Statement{stmt}}, visit)
}

func threadWalkBody(body *parser.BlockStatement, visit func(parser.Node)) {
	if body == nil || visit == nil {
		return
	}
	threadWalkStmt(body, visit)
}

// collectThreadWritableGlobals 收集「可写模块级变量」集合（按来源文件分组）。
//
// 语言没有 const；常量性是使用事实：同名顶层 let 只出现一次、且没有任何
// 赋值/下标/字段写入或可变方法调用，才算只读。比 parser.collectWritableModules
// 多覆盖了可变方法调用（`BUF.push(...)`）与嵌套路径。
func collectThreadWritableGlobals(program *parser.Program, mutable map[string]bool) thWritableGlobals {
	out := thWritableGlobals{}
	ensure := func(file string) map[string]bool {
		m := out[file]
		if m == nil {
			m = map[string]bool{}
			out[file] = m
		}
		return m
	}
	topLets := map[string]map[string]int{}
	topPtr := map[*parser.LetStatement]bool{}
	for _, stmt := range program.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok || ls == nil {
			continue
		}
		topPtr[ls] = true
		if ls.Name == nil || !threadIsModuleLevelName(ls.Name.Value) {
			continue
		}
		file := semSourceFile(program, stmt)
		m := topLets[file]
		if m == nil {
			m = map[string]int{}
			topLets[file] = m
		}
		m[ls.Name.Value]++
	}
	for file, m := range topLets {
		for name, n := range m {
			if n > 1 {
				ensure(file)[name] = true
			}
		}
	}
	mark := func(file string, e parser.Expression) {
		if id := threadLeftMostIdent(e); id != nil && threadIsModuleLevelName(id.Value) {
			ensure(file)[id.Value] = true
		}
	}
	for _, stmt := range program.Statements {
		file := semSourceFile(program, stmt)
		threadWalkStmt(stmt, func(n parser.Node) {
			switch s := n.(type) {
			case *parser.LetStatement:
				if !topPtr[s] && s.Name != nil && threadIsModuleLevelName(s.Name.Value) {
					ensure(file)[s.Name.Value] = true
				}
			case *parser.MultiAssignStatement:
				for _, t := range s.Targets {
					mark(file, t)
				}
			case *parser.AssignExpression:
				mark(file, s.Left)
			case *parser.UnwrapAssignStatement:
				if s.Name != nil && threadIsModuleLevelName(s.Name.Value) {
					ensure(file)[s.Name.Value] = true
				}
				mark(file, s.Target)
			case *parser.CallExpression:
				if d, ok := s.Function.(*parser.DotExpression); ok && d != nil &&
					isMutatingMethodName(d.Property, mutable) {
					if id := threadLeftMostIdent(d.Receiver); id != nil && threadIsModuleLevelName(id.Value) {
						ensure(file)[id.Value] = true
					}
				}
				if id, ok := s.Function.(*parser.Identifier); ok && id != nil &&
					len(s.Arguments) > 0 && isMutatingMethodName(id.Value, mutable) {
					if arg := threadLeftMostIdent(s.Arguments[0]); arg != nil && threadIsModuleLevelName(arg.Value) {
						ensure(file)[arg.Value] = true
					}
				}
			}
		})
	}
	return out
}

func (v *thCaptureValidator) indexFuncs() {
	v.byName = map[string][]thFuncRef{}
	v.byBase = map[string][]thFuncRef{}
	add := func(fd *parser.FunctionDefinition, file string) {
		if fd == nil || fd.Body == nil {
			return
		}
		v.byName[fd.Name] = append(v.byName[fd.Name], thFuncRef{fd: fd, file: file})
		if i := strings.LastIndex(fd.Name, "."); i >= 0 {
			base := fd.Name[i+1:]
			v.byBase[base] = append(v.byBase[base], thFuncRef{fd: fd, file: file})
		}
	}
	for _, stmt := range v.program.Statements {
		file := semSourceFile(v.program, stmt)
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			add(s, file)
		case *parser.LetStatement:
			if fl, ok := s.Value.(*parser.FunctionLiteral); ok && s.Name != nil && fl.Body != nil {
				add(&parser.FunctionDefinition{
					Name:          s.Name.Value,
					FuncSignature: fl.FuncSignature,
					Body:          fl.Body,
				}, file)
			}
		}
	}
}

func (v *thCaptureValidator) resolveCallees(fn parser.Expression, curFunc, selfType string) []thFuncRef {
	switch f := fn.(type) {
	case *parser.Identifier:
		return v.byName[f.Value]
	case *parser.DotExpression:
		if recv, ok := f.Receiver.(*parser.Identifier); ok {
			// 先按接收者声明型别精确命中（`box.inc`），避免同名方法跨型别
			// 误把别的型别的函数体也算进来。
			if raw := v.localVarType(curFunc, selfType, recv.Value, recv); raw != "" {
				if refs := v.byName[raw+"."+f.Property]; len(refs) > 0 {
					return refs
				}
			}
			if refs := v.byName[recv.Value+"."+f.Property]; len(refs) > 0 {
				return refs
			}
		}
		return v.byBase[f.Property]
	}
	return nil
}

// checkTopLevelStmt 处理不在任何函数定义里的顶层语句（若有顶层 th）。
func (v *thCaptureValidator) checkTopLevelStmt(file string, stmt parser.Statement) {
	outer := map[string]bool{}
	threadWalkStmt(stmt, func(n parser.Node) {
		co, ok := n.(*parser.CoExpression)
		if !ok || !co.IsThread {
			return
		}
		v.checkSpawn(file, "", outer, "", stmt, co)
	})
}

// checkFuncBody 检查一个函数体里的所有 `th` spawn，并递归进入体内的嵌套
// 函数字面量（其内部 spawn 仍按外层函数上下文查型别，与 lowering 的 curFunc
// 口径一致）。
func (v *thCaptureValidator) checkFuncBody(file, curFunc string, params, results []*parser.Parameter, selfType string, body *parser.BlockStatement) {
	if body == nil {
		return
	}
	threadWalkBody(body, func(n parser.Node) {
		co, ok := n.(*parser.CoExpression)
		if !ok || !co.IsThread {
			return
		}
		outer := threadOuterBindingsBefore(params, results, body, lexer.Position{Line: co.Token.Line, Column: co.Token.Column})
		v.checkSpawn(file, curFunc, outer, selfType, body, co)
	})
}

// threadOuterBindingsBefore 返回在 th 位置之前、外层函数已绑定的名字集合：
// 参数、结果（含方法接收者 self）、此前声明的局部（Let / MultiAssign）以及
// 循环变量。与 pr 捕获检查的 outerBindingsBefore 同一口径。
func threadOuterBindingsBefore(params, results []*parser.Parameter, body *parser.BlockStatement, at lexer.Position) map[string]bool {
	out := map[string]bool{}
	for _, p := range params {
		if p != nil && p.Name != "" {
			out[p.Name] = true
		}
	}
	for _, r := range results {
		if r != nil && r.Name != "" {
			out[r.Name] = true
		}
	}
	threadWalkBody(body, func(n parser.Node) {
		switch s := n.(type) {
		case *parser.LetStatement:
			if s.Name != nil && s.Name.Value != "" && threadPosBefore(s.Pos(), at) {
				out[s.Name.Value] = true
			}
		case *parser.MultiAssignStatement:
			if threadPosBefore(s.Pos(), at) {
				for _, t := range s.Targets {
					if id := threadLeftMostIdent(t); id != nil {
						out[id.Value] = true
					}
				}
			}
		case *parser.ForStatement:
			if s.IterRange != nil && s.IterRange.Variable != "" && threadPosBefore(s.Pos(), at) {
				out[s.IterRange.Variable] = true
			}
		}
	})
	return out
}

// checkSpawn 分发块形态 / 调用形态。
func (v *thCaptureValidator) checkSpawn(file, curFunc string, outer map[string]bool, selfType string, _ parser.Statement, co *parser.CoExpression) {
	switch callee := co.Call.(type) {
	case *parser.FunctionLiteral:
		v.checkBlock(file, curFunc, outer, selfType, callee.Body)
	case *parser.CallExpression:
		for _, ref := range v.resolveCallees(callee.Function, curFunc, selfType) {
			v.checkTargetBodyGlobals(ref.file, ref.fd)
		}
	}
}

// checkBlock 检查 `th { ... }` 块体：
//   - 对外层绑定的写入（非线程安全型别）-> thcapw01
//   - 引用的可写模块级变量（非线程安全型别）-> thcapg01
func (v *thCaptureValidator) checkBlock(file, curFunc string, outer map[string]bool, selfType string, body *parser.BlockStatement) {
	if body == nil {
		return
	}
	// 块内自己声明的局部：遮蔽外层同名绑定，不算外部引入（与 closureCaptures
	// 同一口径；写外层同名变量的形态由外层写检查单独覆盖）。
	local := map[string]bool{}
	threadWalkBody(body, func(n parser.Node) {
		switch s := n.(type) {
		case *parser.LetStatement:
			if s.Name != nil {
				local[s.Name.Value] = true
			}
		case *parser.MultiAssignStatement:
			for _, t := range s.Targets {
				if id, ok := t.(*parser.Identifier); ok && id.Value != "" {
					local[id.Value] = true
				}
			}
		}
	})

	written := map[string]bool{}
	reportWrite := func(id *parser.Identifier) {
		if id == nil || id.Value == "" || !outer[id.Value] {
			return
		}
		name := id.Value
		raw := v.localVarType(curFunc, selfType, name, id)
		if raw == "" || threadSafeRawType(raw) {
			return
		}
		if written[name] {
			return
		}
		written[name] = true
		v.addDiag("thcapw01", id.Token, i18n.T("thcapw01",
			"'%s' has type '%s' and is written inside 'th { ... }': a captured variable is copied at the thread boundary, so the write only changes this thread's private copy; share mutable state through atomic.word / sync.mutex / sync.rwlock / sync.cond / chan[T], or keep the captured variable read-only",
			name, raw))
	}

	threadWalkBody(body, func(n parser.Node) {
		switch s := n.(type) {
		case *parser.LetStatement:
			reportWrite(s.Name)
		case *parser.MultiAssignStatement:
			for _, t := range s.Targets {
				reportWrite(threadLeftMostIdent(t))
			}
		case *parser.AssignExpression:
			reportWrite(threadLeftMostIdent(s.Left))
		case *parser.UnwrapAssignStatement:
			reportWrite(s.Name)
			reportWrite(threadLeftMostIdent(s.Target))
		case *parser.CallExpression:
			// 可变方法调用同样是对捕获的原地修改：`xs.push(1)`、`box.mutate()`。
			// 方法名要带接收者型别查（`box.inc` / `sync.mutex.lock`），裸方法名
			// 无法判断是不是 (self) 方法。
			if d, ok := s.Function.(*parser.DotExpression); ok && d != nil {
				if recv := threadLeftMostIdent(d.Receiver); recv != nil && outer[recv.Value] {
					raw := v.localVarType(curFunc, selfType, recv.Value, recv)
					if isMutatingMethodName(raw+"."+d.Property, v.mutableMethods) {
						reportWrite(recv)
					}
				}
			}
			if id, ok := s.Function.(*parser.Identifier); ok && id != nil &&
				len(s.Arguments) > 0 && isMutatingMethodName(id.Value, v.mutableMethods) {
				reportWrite(threadLeftMostIdent(s.Arguments[0]))
			}
		}
	})

	// 可写模块级变量引用：只读常量放行；可写的必须是线程安全型别。
	reportedGlobal := map[string]bool{}
	threadWalkBody(body, func(n parser.Node) {
		id, ok := n.(*parser.Identifier)
		if !ok || id == nil || id.Value == "" {
			return
		}
		name := id.Value
		if !v.globalWritable(file, name) || outer[name] {
			return
		}
		if reportedGlobal[name] {
			return
		}
		if name == "self" {
			return
		}
		raw := v.globalType(name, id)
		if threadSafeRawType(raw) {
			return
		}
		reportedGlobal[name] = true
		typ := raw
		if typ == "" {
			typ = "unknown"
		}
		v.addDiag("thcapg01", id.Token, i18n.T("thcapg01",
			"'%s' is a writable module-level variable (type '%s') used inside 'th': OS threads share module storage, so a mutable global must be a thread-safe type (atomic.word, sync.mutex/rwlock/cond, chan[T]) or read-only; move the state into a thread-safe value or declare it constant",
			name, typ))
	})
}

// checkTargetBodyGlobals 检查 `th f(...)` 目标函数体直接引用的可写模块级变量。
// 目标函数自身的形参 / 局部遮蔽同名全局。
func (v *thCaptureValidator) checkTargetBodyGlobals(file string, fd *parser.FunctionDefinition) {
	if fd == nil || fd.Body == nil {
		return
	}
	local := map[string]bool{}
	for _, p := range fd.Parameters {
		if p != nil && p.Name != "" {
			local[p.Name] = true
		}
	}
	for _, r := range fd.Results {
		if r != nil && r.Name != "" {
			local[r.Name] = true
		}
	}
	threadWalkBody(fd.Body, func(n parser.Node) {
		switch s := n.(type) {
		case *parser.LetStatement:
			if s.Name != nil {
				local[s.Name.Value] = true
			}
		case *parser.MultiAssignStatement:
			for _, t := range s.Targets {
				if id, ok := t.(*parser.Identifier); ok && id.Value != "" {
					local[id.Value] = true
				}
			}
		case *parser.ForStatement:
			if s.IterRange != nil && s.IterRange.Variable != "" {
				local[s.IterRange.Variable] = true
			}
		}
	})
	reported := map[string]bool{}
	threadWalkBody(fd.Body, func(n parser.Node) {
		id, ok := n.(*parser.Identifier)
		if !ok || id == nil || id.Value == "" {
			return
		}
		name := id.Value
		if local[name] || !v.globalWritable(file, name) || reported[name] {
			return
		}
		raw := v.globalType(name, id)
		if threadSafeRawType(raw) {
			return
		}
		reported[name] = true
		typ := raw
		if typ == "" {
			typ = "unknown"
		}
		v.addDiag("thcapg01", id.Token, i18n.T("thcapg01",
			"'%s' is a writable module-level variable (type '%s') used inside 'th': OS threads share module storage, so a mutable global must be a thread-safe type (atomic.word, sync.mutex/rwlock/cond, chan[T]) or read-only; move the state into a thread-safe value or declare it constant",
			name, typ))
	})
}

func (v *thCaptureValidator) globalWritable(file, name string) bool {
	if v == nil || v.writable == nil {
		return false
	}
	return v.writable[file][name]
}

func (v *thCaptureValidator) localVarType(curFunc, selfType, name string, id *parser.Identifier) string {
	if name == "self" && selfType != "" {
		return selfType
	}
	if sem := v.program.Sem; sem != nil {
		if raw, ok := sem.FuncVarType(curFunc, name); ok && raw != "" {
			return raw
		}
		if t, ok := sem.FuncVarTypeRef(curFunc, name); ok && t != nil && t.Raw() != "" {
			return t.Raw()
		}
	}
	if v.view != nil && id != nil {
		if raw := v.view.ExprTypeOf(id); raw != "" {
			return raw
		}
	}
	return ""
}

func (v *thCaptureValidator) globalType(name string, id *parser.Identifier) string {
	if sem := v.program.Sem; sem != nil {
		if raw, ok := sem.VarType(name); ok && raw != "" {
			return raw
		}
		if t, ok := sem.VarTypeRef(name); ok && t != nil && t.Raw() != "" {
			return t.Raw()
		}
	}
	if v.view != nil && id != nil {
		if raw := v.view.ExprTypeOf(id); raw != "" {
			return raw
		}
	}
	return ""
}

func (v *thCaptureValidator) addDiag(id string, tok lexer.Token, msg string) {
	key := fmt.Sprintf("%s:%d:%d", id, tok.Line, tok.Column)
	if v.seen[key] {
		return
	}
	v.seen[key] = true
	v.results = append(v.results, ValidateResult{
		TraceID: id,
		Line:    tok.Line,
		Column:  tok.Column,
		Message: msg,
	})
}
