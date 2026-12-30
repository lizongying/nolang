// spawn_callgraph.go — `co` / `th` 跨函数分析的共享调用图。
//
// 2026-12-30：原先 ValidateSpawnHierarchy 与 ValidateThreadCapture 都只查
// `co f()` / `th f()` 的**直接**目标函数体，包装函数（`f` 再调 `g`）可以绕过
// 检查，但运行时 `th` 仍会在 OS 线程里触达 `g` 的可写全局或嵌套 spawn，
// 数据竞争 / 死锁依旧存在。本文件为两个 pass 提供同一份全程序调用图与
// 传递闭包（含递归环保护、按函数缓存调用边），使包装函数无法绕过。
//
// 边界：只索引顶层 FunctionDefinition 与顶层 LetStatement 绑定的
// FunctionLiteral；不解析函数指针间接调用、闭包逃逸后的动态调用，也不跨
// 未知外部函数（builtin / extern / 跨模块未合并）推断。文件作用域的可写全局
// 表仍按每条函数自己的来源文件查询，避免不同模块同名全局互相污染。
package checker

import (
	"reflect"
	"strings"

	"github.com/lizongying/nolang/parser"
)

// spawnFuncRef 带来源文件的函数定义引用。
type spawnFuncRef struct {
	fd   *parser.FunctionDefinition
	file string
}

// spawnCallGraph 是全程序函数索引 + 惰性调用边 + 可达闭包。
type spawnCallGraph struct {
	program   *parser.Program
	byName    map[string][]spawnFuncRef
	byBase    map[string][]spawnFuncRef
	edges     map[*parser.FunctionDefinition][]spawnFuncRef
	reachable map[*parser.FunctionDefinition][]spawnFuncRef
}

func newSpawnCallGraph(program *parser.Program) *spawnCallGraph {
	g := &spawnCallGraph{
		program:   program,
		byName:    map[string][]spawnFuncRef{},
		byBase:    map[string][]spawnFuncRef{},
		edges:     map[*parser.FunctionDefinition][]spawnFuncRef{},
		reachable: map[*parser.FunctionDefinition][]spawnFuncRef{},
	}
	if program == nil {
		return g
	}
	add := func(fd *parser.FunctionDefinition, file string) {
		if fd == nil || fd.Body == nil {
			return
		}
		ref := spawnFuncRef{fd: fd, file: file}
		g.byName[fd.Name] = append(g.byName[fd.Name], ref)
		if i := strings.LastIndex(fd.Name, "."); i >= 0 {
			g.byBase[fd.Name[i+1:]] = append(g.byBase[fd.Name[i+1:]], ref)
		}
	}
	for _, stmt := range program.Statements {
		file := semSourceFile(program, stmt)
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			add(s, file)
		case *parser.LetStatement:
			if fl, ok := s.Value.(*parser.FunctionLiteral); ok && s.Name != nil {
				add(&parser.FunctionDefinition{
					Name:          s.Name.Value,
					FuncSignature: fl.FuncSignature,
					Body:          fl.Body,
				}, file)
			}
		}
	}
	return g
}

func (g *spawnCallGraph) size() int { return len(g.byName) }

// resolve 把调用表达式映射到可能的函数定义集合：
//
//	f(...)      -> byName["f"]
//	recv.m(...) -> 先按 recv 的声明型别精确命中 T.m，其次 mod.m，最后按基名 m 兜底
//
// 与 spawn_hierarchy 的 resolveCoCallee / thread_capture 的 resolveCallees
// 同一口径，并统一了类型感知解析以减少同名方法带来的误报边。
func (g *spawnCallGraph) resolve(fn parser.Expression, curFunc, selfType string) []spawnFuncRef {
	switch f := fn.(type) {
	case *parser.Identifier:
		return g.byName[f.Value]
	case *parser.DotExpression:
		if recv, ok := f.Receiver.(*parser.Identifier); ok {
			if raw := g.varType(curFunc, selfType, recv.Value); raw != "" {
				if refs := g.byName[raw+"."+f.Property]; len(refs) > 0 {
					return refs
				}
			}
			if refs := g.byName[recv.Value+"."+f.Property]; len(refs) > 0 {
				return refs
			}
		}
		return g.byBase[f.Property]
	}
	return nil
}

func (g *spawnCallGraph) varType(curFunc, selfType, name string) string {
	if name == "self" && selfType != "" {
		return selfType
	}
	if g.program != nil && g.program.Sem != nil {
		if raw, ok := g.program.Sem.FuncVarType(curFunc, name); ok && raw != "" {
			return raw
		}
		if t, ok := g.program.Sem.FuncVarTypeRef(curFunc, name); ok && t != nil && t.Raw() != "" {
			return t.Raw()
		}
	}
	return ""
}

// calleesOf 返回 fd 函数体内直接调用的函数（按指针去重，结果缓存）。
func (g *spawnCallGraph) calleesOf(fd *parser.FunctionDefinition) []spawnFuncRef {
	if fd == nil || fd.Body == nil {
		return nil
	}
	if cached, ok := g.edges[fd]; ok {
		return cached
	}
	selfType := threadSelfType(fd.Results)
	var out []spawnFuncRef
	seen := map[*parser.FunctionDefinition]bool{}
	walkASTNodes(reflect.ValueOf(fd.Body), func(n parser.Node) bool {
		call, ok := n.(*parser.CallExpression)
		if !ok {
			return true
		}
		for _, ref := range g.resolve(call.Function, fd.Name, selfType) {
			if ref.fd == nil || seen[ref.fd] {
				continue
			}
			seen[ref.fd] = true
			out = append(out, ref)
		}
		return true
	}, map[parser.Node]bool{})
	g.edges[fd] = out
	return out
}

// reachableFrom 返回 root 及其所有传递可达函数（含 root 自己），按 root 缓存。
// 每个函数只入列一次，天然免疫递归 / 互递归环；重复的 spawn 直接复用缓存，
// 全程序多个 spawn 的总代价从 O(spawns × (V+E)) 降为 O(V+E) 加遍历诊断。
func (g *spawnCallGraph) reachableFrom(root spawnFuncRef) []spawnFuncRef {
	if root.fd == nil || root.fd.Body == nil {
		return nil
	}
	if cached, ok := g.reachable[root.fd]; ok {
		return cached
	}
	visited := map[*parser.FunctionDefinition]bool{root.fd: true}
	queue := []spawnFuncRef{root}
	var out []spawnFuncRef
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		out = append(out, cur)
		for _, next := range g.calleesOf(cur.fd) {
			if visited[next.fd] {
				continue
			}
			visited[next.fd] = true
			queue = append(queue, next)
		}
	}
	g.reachable[root.fd] = out
	return out
}

// forEachReachable 广度优先遍历 root 及其所有传递可达的函数（含 root 自己）。
func (g *spawnCallGraph) forEachReachable(root spawnFuncRef, visit func(spawnFuncRef)) {
	for _, ref := range g.reachableFrom(root) {
		visit(ref)
	}
}
