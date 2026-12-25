// process_capture.go — `pr { ... }` 的捕获检查 + `it.id()` 的编译期折叠。
//
// 为什么这些事全在 parser 的 LowerSurface 里：`pr` 本身就是 parser 期糖
// （expandProcessSpawns 把它展开成 fork 序列），块体在那一刻才被提升成顶层
// 函数。捕获集合、捕获名、块内对捕获名的写入，都是「展开」这一步的输入 ——
// 挪到 checker 就得把糖 AST 再重建一遍，而 checker 拿到的已经是展开后的树。
//
// 三条诊断对应设计稿 §2.4 的四条规则（第 1、2 条合并成一条 `acsnap01`）：
//
//	acsnap01  值语义之外的型别不能进快照（chan / map / 指针 / 借用 / actor / fn）
//	acfrzn01  捕获名在块内只读（fork 冻结的是快照，写只会落在要消失的副本上）
//	acglb01   块内不得引用可写的模块级变量（CoW 之后每个进程一份）
//
// `ipc.ep` 不需要特例：它是 `{ f i64, kind i64 }` 的 struct，按值语义自然通过。
package parser

import (
	"reflect"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/ty"
)

// ---- it.id() ----

// isItIDCall reports whether ce 是 `it.id()`（无实参）。
//
// 只认**调用**形态：`it.id`（不带括号）在别处是 match 的占位符属性，
// 保留原样让下游报「未定义」比在这里猜更诚实。
func isItIDCall(ce *CallExpression) bool {
	if ce == nil || len(ce.Arguments) != 0 {
		return false
	}
	dot, ok := ce.Function.(*DotExpression)
	if !ok || dot.Property != "id" {
		return false
	}
	id, ok := dot.Receiver.(*Identifier)
	return ok && id.Value == "it"
}

// foldItIDCalls 把 v 子树里的 `it.id()` 全部替换成整数字面量 id。
//
// 为什么是「替换成字面量」而不是运行期取号：任务 id 是**组内序号**，组内
// 第几个任务在编译期就完全确定（设计稿 §7.2「每组一个从 1 起的计数器，
// co / pr 共用同一个组的计数」）。折叠成常量还有两个额外好处：子进程里
// 一个字都不用算；同一组内的 id 天然唯一且稳定，不受调度顺序影响。
//
// 走反射而不是手写递归：`it.id()` 可以出现在任何表达式位置（赋值右值、
// 实参、二元运算、下标……），手写分支等于把 AST 的形状抄一遍，AST 一加
// 节点就漏。这里只需要两种能力：认出那个调用、把**持有它的那个接口字段**
// 换掉 —— 后者正是 reflect 的 Set，前提是字段可寻址。
func foldItIDCalls(v reflect.Value, id int64) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		// Ptr.Elem 恒可寻址：这是整条反射链能 Set 的根。
		foldItIDCalls(v.Elem(), id)
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		if ce, ok := v.Interface().(*CallExpression); ok && isItIDCall(ce) {
			// 只有「从指针链走下来」的接口槽才可写；接口里取出的值本身
			// 不可寻址（v.Elem() 是只读副本），所以不可写时保持原样 ——
			// 那种情况只可能是 AST 被别处按值持有，本轮不改它。
			if v.CanSet() {
				v.Set(reflect.ValueOf(&IntegerLiteral{Token: ce.Token, Value: id}))
			}
			return
		}
		foldItIDCalls(v.Elem(), id)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanInterface() {
				foldItIDCalls(f, id)
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			foldItIDCalls(v.Index(i), id)
		}
	}
}

// ---- it.id() 的孤儿检查 ----

// checkOrphanItIDs 报告降糖结束后仍然活着的 `it.id()`。
//
// 折叠（foldGroupItIDs）只走「组的直接子语句里的块体」，块体之外的
// `it.id()` 一个都折不到，会一路活到 codegen 变成
//
//	print-task:4:16: [ERROR] nolang-codegen: unknown callee it.id in func print-task
//
// 那条错误既不说 `it` 是什么，也不说它为什么不能在这儿 —— 用户手里只有
// 「我明明在别处写过 it.id()」。`it.id()` 是**组内序号**（设计稿 §7.2），
// 序号由「第几个任务」决定；一个普通函数不知道自己会被哪个位置调用，
// 也就不可能有序号。所以在降糖期把它换成一句能看懂的话。
//
// 两处刻意不报（宁可漏报，也不误报别人的 `it`）：
//
//   - 函数自己绑定了 `it`：`it = box{...}` 之后 `it.id()` 就是这个值的
//     正常方法调用（`it` 不是保留字，实测 `it = 5` 可编译）；
//   - 长在 match 臂体里：`ok -> { ... }` 的 `it` 是匹配到的值，同理。
func (p *Parser) checkOrphanItIDs(program *Program) {
	if program == nil {
		return
	}
	for _, st := range program.Statements {
		fn, ok := st.(*FunctionDefinition)
		if !ok || fn.Body == nil {
			continue
		}
		// 先找调用点：绝大多数函数一个都没有，一次反射遍历就结束（绑定扫描
		// 是第二次遍历，只在真的有 `it.id()` 时才付）。`no build` 会对每个
		// 函数都走这里，顺序反过来等于给整棵 AST 加了一趟白跑。
		var calls []*CallExpression
		walkItIDCalls(reflect.ValueOf(fn.Body), func(ce *CallExpression) {
			calls = append(calls, ce)
		})
		if len(calls) == 0 {
			continue
		}
		if functionBindsIt(fn) {
			continue
		}
		for _, ce := range calls {
			p.errorf(ce.Token, "acitid01", "E_AC_ORPHAN_IT_ID",
				"'it.id()' is only a task id inside a 'pr { ... }' / 'co { ... }' block: the id is the task's position in its group and is fixed at compile time, so a plain function has no position of its own — pass the id in as a parameter")
		}
	}
}

// functionBindsIt 判断函数自己有没有一个叫 `it` 的绑定。
//
// 只看形参 / 结果参数 / 局部 let：这三处出现了 `it`，这个名字就是用户的东西，
// 检查必须放手。找不到就说明函数里的 `it` 只可能来自任务上下文（块体），
// 而块体早已折叠 —— 剩下的 `it.id()` 就是孤儿。
func functionBindsIt(fn *FunctionDefinition) bool {
	for _, ps := range [][]*Parameter{fn.Parameters, fn.Results} {
		for _, pr := range ps {
			if pr != nil && pr.Name == "it" {
				return true
			}
		}
	}
	found := false
	walkValue(reflect.ValueOf(fn.Body), func(n Node) {
		if ls, ok := n.(*LetStatement); ok && ls.Name != nil && ls.Name.Value == "it" {
			found = true
		}
	}, map[Node]bool{})
	return found
}

// walkItIDCalls 遍历 v 子树，把每个 `it.id()` 交给 visit。
//
// 与 foldItIDCalls 一样走反射：`it.id()` 能出现在任何表达式位置，手写分支
// 等于把 AST 形状抄一遍。两处刻意不同：
//
//   - 不 Set，只报告，所以不需要可寻址性；
//   - 遇到 MatchArm 整个跳过 —— 臂体的 `it` 是匹配值，`it.id()` 在那儿是
//     正常方法调用（见 checkOrphanItIDs 的说明）。跳过发生在**类型**上，
//     与臂内写了几层块无关。
func walkItIDCalls(v reflect.Value, visit func(*CallExpression)) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface:
		if v.IsNil() {
			return
		}
		if v.Kind() == reflect.Interface {
			if ce, ok := v.Interface().(*CallExpression); ok && isItIDCall(ce) {
				visit(ce)
				return
			}
		}
		walkItIDCalls(v.Elem(), visit)
	case reflect.Struct:
		if v.Type() == matchArmType {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanInterface() {
				walkItIDCalls(f, visit)
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			walkItIDCalls(v.Index(i), visit)
		}
	}
}

var matchArmType = reflect.TypeOf(MatchArm{})

// ---- 模块级可写名 ----

// isModuleLevelName 判断 name 是不是「模块级数据」的拼法。
//
// 判据是**整名不含任何小写**（docs: 全局变量/常量必须全大写）。`BUF` /
// `_BUF` / `LIMIT` 是；`Buf` / `buf` / `_cache` 都不是 —— 后两者是局部，
// `Buf` 虽然首字母大写但按语言的命名四档仍然只是局部。
func isModuleLevelName(name string) bool {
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

// collectWritableModules 扫一遍程序，得出「可写的模块级名字」集合。
//
// 语言没有 `const` 关键字，常量性不是声明属性而是**使用事实**：顶层
// `LIMIT = 8` 只有这一条声明，它就是常量；一旦某处再写 `LIMIT = 9`，
// 它就是可写状态。所以判据只能是「有没有第二个写点」。
//
// 两个来源：
//  1. 同名顶层 let 出现多次 —— 第一条是注册点，后面每条都是赋值（与 MIR
//     侧 firstTopLet 的约定一致）。
//  2. 任何赋值语句（`X = ` / `X ?= ` / `X[i] = `）的目标是模块级名。
func (p *Parser) collectWritableModules(prog *Program) {
	out := map[string]bool{}
	if prog == nil {
		p.acWritableGlobals = out
		return
	}
	topLets := map[string]int{}
	topPtr := map[*LetStatement]bool{}
	for _, st := range prog.Statements {
		ls, ok := st.(*LetStatement)
		if !ok || ls.Name == nil {
			continue
		}
		topPtr[ls] = true
		if isModuleLevelName(ls.Name.Value) {
			topLets[ls.Name.Value]++
		}
	}
	for name, n := range topLets {
		if n > 1 {
			out[name] = true
		}
	}
	mark := func(e Expression) {
		if id := leftMostIdent(e); id != nil && isModuleLevelName(id.Value) {
			out[id.Value] = true
		}
	}
	walkNodes(prog, func(n interface{}) {
		switch s := n.(type) {
		case *LetStatement:
			// 函数体 / 块里的 `X = ...`：AST 上也是 LetStatement（重复赋值与
			// 重复声明的区分在 build 层），但大写名写的是模块存储，不是新局部。
			if !topPtr[s] && s.Name != nil && isModuleLevelName(s.Name.Value) {
				out[s.Name.Value] = true
			}
		case *MultiAssignStatement:
			for _, t := range s.Targets {
				mark(t)
			}
		case *AssignExpression:
			mark(s.Left)
		case *UnwrapAssignStatement:
			if s.Name != nil && isModuleLevelName(s.Name.Value) {
				out[s.Name.Value] = true
			}
			mark(s.Target)
		}
	})
	p.acWritableGlobals = out
}

// posBefore 比较两个源码位置（同檔内）。行优先，同行比列。
func posBefore(a, b lexer.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}

// outerBindingsBefore 返回「在这个位置之前，父函数已经有的绑定名」。
//
// 这是 eacfrzn01 唯一可靠的判据：`x = 1` 在 AST 上恒为 LetStatement（首次
// 声明与重复赋值同一个节点），所以「这次写的是父侧 x 还是块内新 x」只能靠
// 位置分。FuncVarTypes 是函数级全集，分不出先后 —— 拿它判会把 t-block 里
// `body, st = ipc.recv(...)` 误报成写父侧的 body/st（父函数后半段确实有同名
// 局部，但那时 pr 早就跑完了）。
func outerBindingsBefore(fn *FunctionDefinition, at lexer.Position) map[string]bool {
	out := map[string]bool{}
	if fn == nil {
		return out
	}
	for _, prm := range fn.Parameters {
		if prm != nil && prm.Name != "" {
			out[prm.Name] = true
		}
	}
	for _, r := range fn.Results {
		if r != nil && r.Name != "" {
			out[r.Name] = true
		}
	}
	walkNodes(fn.Body, func(n interface{}) {
		switch s := n.(type) {
		case *LetStatement:
			if s.Name != nil && posBefore(s.Pos(), at) {
				out[s.Name.Value] = true
			}
		case *MultiAssignStatement:
			if !posBefore(s.Pos(), at) {
				return
			}
			for _, t := range s.Targets {
				if id := leftMostIdent(t); id != nil {
					out[id.Value] = true
				}
			}
		}
	})
	return out
}

// leftMostIdent 取赋值目标最左侧的标识符：`X` / `X[i]` / `X.f` 都给出 X。
// 索引与字段路径命中的都是同一块模块存储，必须一并算作写点。
func leftMostIdent(e Expression) *Identifier {
	for i := 0; i < 16; i++ {
		switch x := e.(type) {
		case *Identifier:
			return x
		case *IndexExpression:
			e = x.Left
		case *DotExpression:
			e = x.Receiver
		default:
			return nil
		}
	}
	return nil
}

// ---- 捕获检查 ----

// selfTypeOfFunc 返回方法定义的接收者型别；非方法、或接收者槽没有型别时返回空。
//
// 接收者槽是 `Results[0]` 那个名为 `self` 的参数（decl.go 的
// finalizeMethodSelf 统一建出来的，显式/隐式两种写法都在这一位）。
func selfTypeOfFunc(fn *FunctionDefinition) string {
	if fn == nil || !fn.IsMethodDef || len(fn.Results) == 0 {
		return ""
	}
	if r := fn.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
		return r.Type.String()
	}
	return ""
}

// checkProcessCaptureBlock 收集 `pr { ... }` 的捕获并跑三条检查，返回可用的
// 捕获参数表（调用方拿它生成 `__acN(caps)`）。
//
// fn 是包住这个块的函数定义，at 是 `pr` token 的位置。两者一起用来算
// 「块开始之前父侧已经有哪些绑定」：那张表的用途是区分「块内写的是父侧
// 变量」与「块内自己新声明了一个同名局部」——后者在 t-block 那种写法里
// 到处都是（`body, st = ipc.recv(...)`），而且父函数后半段可能也有同名的
// 局部，只看名字集合必然误报。
func (p *Parser) checkProcessCaptureBlock(body *BlockStatement, curFunc string, fn *FunctionDefinition, at lexer.Token) []*Parameter {
	caps := p.closureCaptures(body, curFunc, selfTypeOfFunc(fn))
	if p.sem == nil {
		return caps
	}
	outer := outerBindingsBefore(fn, posFromToken(at))
	// 接收者（方法体的 `self`）不用在这里补：方法定义的 Results[0] 恒为 `self`，
	// outerBindingsBefore 已经把 Results 收进 outer，所以块里 `.n = ...` 照旧
	// 命中 acfrzn01（写进要消失的副本）。

	// ① eacsnap01：只有值语义型别能进快照。
	for _, c := range caps {
		t, ok := p.sem.FuncVarTypeRef(curFunc, c.Name)
		if !ok || p.isSnapshotType(t, 0) {
			continue
		}
		p.errorf(c.Token, "acsnap01", "E_AC_CAPTURE_SNAPSHOT",
			"'%s' has type '%s' and cannot be frozen into a snapshot: 'pr { ... }' runs in a separate process, so only value types (int, float, byte, bool, str, []T, [N]T, struct, option, ipc.ep) may be captured",
			c.Name, t.Raw())
	}

	// ② eacfrzn01：块内对捕获名的写入。
	//
	// 判据要精确到「这条语句是**写**，不是块内新声明」，否则 `pr { body, st =
	// ipc.recv(b, 3000) }` 会被当成写父侧的 body/st —— 它俩在块内是首次绑定，
	// 父函数里同名局部出现在 pr **之后**，两者毫无关系。
	//
	// 现在这套判据建立在一条语言事实上：`x = ...` 无论首次还是重复，AST 上
	// 都是 LetStatement（重复赋值与重复声明的区分在 build 层）。所以「写」与
	// 「声明」在这里只能靠**位置**分：目标名在 pr 之前就有父侧绑定 ⇒ 这次
	// 赋值写的是父侧那个变量 ⇒ 违规；否则它是块内新局部 ⇒ 放行。
	//
	// 覆盖四种写入形态：`x = ...`（LetStatement / 单目标 MultiAssign）、
	// `a, b = f()`（多目标，两个名字都要查）、`x.f = ...` / `x[i] = ...`
	//（AssignExpression）、`x ?= ...`（读-改-写）。
	reportedWrite := map[string]bool{}
	reportWrite := func(id *Identifier) {
		if id == nil || !outer[id.Value] || reportedWrite[id.Value] {
			return
		}
		reportedWrite[id.Value] = true
		p.errorf(id.Token, "acfrzn01", "E_AC_CAPTURE_READONLY",
			"'%s' is captured by 'pr { ... }' and is read-only inside the block: fork freezes a snapshot, so a write here would be lost when the child exits",
			id.Value)
	}
	walkNodes(body, func(n interface{}) {
		switch s := n.(type) {
		case *LetStatement:
			reportWrite(s.Name)
		case *MultiAssignStatement:
			for _, t := range s.Targets {
				reportWrite(leftMostIdent(t))
			}
		case *AssignExpression:
			reportWrite(leftMostIdent(s.Left))
		case *UnwrapAssignStatement:
			reportWrite(s.Name)
			reportWrite(leftMostIdent(s.Target))
		case *CallExpression:
			// 可变方法调用同样是对捕获的原地修改：`xs.push(1)`、`box.mutate()`。
			// 方法名要带接收者型别查（`Box.inc`），裸方法名分不清是哪个型别的。
			d, ok := s.Function.(*DotExpression)
			if !ok || d == nil || d.Property == "" {
				break
			}
			root := leftMostIdent(d.Receiver)
			if root == nil || !outer[root.Value] {
				break
			}
			mut := builtinMutatingCaptureMethods[d.Property]
			if !mut {
				if rt := p.prExprTypeString(d.Receiver, curFunc, fn, selfTypeOfFunc(fn)); rt != "" {
					mut = p.isSelfMutableMethod(rt, d.Property)
				}
			}
			if mut {
				reportWrite(root)
			}
		}
	})

	// ③ eacglb01：块内引用可写的模块级变量。
	//
	// 常量放行（读常量在哪个进程里都一样）；可写的不行 —— CoW 之后每个
	// 进程一份，改一边另一边不知道，而且这份差异永远无法观察、无法修复。
	reportedGlobal := map[string]bool{}
	walkNodes(body, func(n interface{}) {
		id, ok := n.(*Identifier)
		if !ok || reportedGlobal[id.Value] {
			return
		}
		if !p.acWritableGlobals[id.Value] || outer[id.Value] {
			return
		}
		reportedGlobal[id.Value] = true
		p.errorf(id.Token, "acglb001", "E_AC_CAPTURE_GLOBAL",
			"'%s' is a writable module-level variable and cannot be used inside 'pr { ... }': after fork each process holds its own copy, so writes in the child are invisible to the parent (declare it as a constant, or pass the value through the capture)",
			id.Value)
	})
	return caps
}

// isSnapshotType 判断 t 能不能作为 `fork` 的快照值。
//
// 「能」的标准不是「能不能拷贝」，而是**拷贝之后还有没有共享可变状态**：
// chan 拷贝出来是两个句柄指向同一个队列（「恰好一个读者拿到」就废了），
// 指针/借用拷贝出来仍然指向同一块内存（子进程里那块内存还会被 CoW 拆开，
// 两边各写各的，比不拷贝更糟），map 是堆上的可写容器，actor 是句柄。
//
// 查不到型别（nil / Invalid）与查不到字段表的 Named 一律放行：误报会把
// 本来正确的代码拦下来，而这个检查的收益远不值得那种代价。
func (p *Parser) isSnapshotType(t *ty.Type, depth int) bool {
	if t == nil || depth > 8 {
		return true
	}
	// 别名先解到实体：`fd` → i64 这种别名应当按 i64 算用。
	if t.Under != nil {
		t = t.Under
	}
	switch t.Kind {
	case ty.Invalid, ty.Void, ty.No, ty.Bool, ty.Int, ty.Float, ty.Char, ty.Str, ty.Txt:
		return true
	case ty.Slice, ty.Array, ty.Option, ty.Map:
		// map 单列：它的元素虽然是值语义，容器本身是堆上的可写共享状态。
		if t.Kind == ty.Map {
			return false
		}
		return p.isSnapshotType(t.Elem, depth+1)
	case ty.Named:
		return p.isSnapshotStruct(t.Name, depth)
	case ty.Chan, ty.Func, ty.Ptr, ty.View, ty.Union:
		return false
	}
	return true
}

// isSnapshotStruct 检查具名类型的每个字段是否也都是值语义。
// 字段表查不到（跨模块 struct 未注入 / 枚举 / newtype）时放行。
func (p *Parser) isSnapshotStruct(name string, depth int) bool {
	if name == "" {
		return true
	}
	fields := p.structFieldTable(name)
	if len(fields) == 0 {
		return true
	}
	for _, ft := range fields {
		if !p.isSnapshotType(tyPool.Parse(ft), depth+1) {
			return false
		}
	}
	return true
}

// builtinMutatingCaptureMethods 是无需 .no 定义的内建可变方法：它们原地修改
// 接收者（push 增长、fill 改位元组）。与 checker 的 builtinMutatingMethods 同集。
var builtinMutatingCaptureMethods = map[string]bool{
	"push": true, "push-str": true, "push-txt": true,
	"fill": true, "fill-range": true,
}

// isSelfMutableMethod 判断 (recvType, method) 是否对应程序里声明的 (self) 可变方法。
// 方法全名可能是 `Box.inc` 或 `mod.Box.inc`；接收者型别也可能带模块前缀。
func (p *Parser) isSelfMutableMethod(recvType, method string) bool {
	if p == nil || p.prog == nil || method == "" {
		return false
	}
	rt := prTypeBare(recvType)
	if rt == "" {
		return false
	}
	for _, st := range p.prog.Statements {
		fd, ok := st.(*FunctionDefinition)
		if !ok || fd == nil || !fd.SelfMutable || !fd.IsMethodDef {
			continue
		}
		i := strings.LastIndex(fd.Name, ".")
		if i <= 0 || fd.Name[i+1:] != method {
			continue
		}
		typ := fd.Name[:i]
		if typ == rt || strings.HasSuffix(typ, "."+rt) {
			return true
		}
	}
	return false
}

// structFieldTable 按名字找 struct 字段表，允许模块限定名逐层剥前缀
// （`ipc.ep` 在 std blob 里可能登记成 `ep`，反之亦然）。
func (p *Parser) structFieldTable(name string) map[string]string {
	if f, ok := p.structFields[name]; ok {
		return f
	}
	if f, ok := p.externStructFields[name]; ok {
		return f
	}
	for n := name; ; {
		i := strings.IndexByte(n, '.')
		if i <= 0 {
			break
		}
		n = n[i+1:]
		if f, ok := p.structFields[n]; ok {
			return f
		}
		if f, ok := p.externStructFields[n]; ok {
			return f
		}
	}
	return nil
}
